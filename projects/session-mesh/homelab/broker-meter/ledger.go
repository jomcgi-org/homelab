// invariant: FACT-12
package main

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/lib/pq"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

//go:embed schema.sql
var schema string

// LedgerStore commits the mesh state and FACT-12 call in the same transaction.
// The callback must not publish an acknowledgement or send events.
type LedgerStore interface {
	update(context.Context, func(ledgerTx) error) error
	deliver(context.Context, string, UsageSink) (bool, error)
	snapshot(context.Context) (ledgerSnapshot, error)
}

// ledgerSnapshot is the state that one metrics scrape reports.
type ledgerSnapshot struct {
	accounts        []accountState
	active, pending int64
}

type accountState struct {
	path                      string
	funded, used, dailyBudget int64
	refilledAt                time.Time
}

type ledgerTx interface {
	read(kind, id string, dst any) (bool, error)
	write(kind, id string, value any, retain time.Time, lease *time.Time) error
	adjust(path string, delta int64) error
	// ensureUserAccount opens the account of a user below an atespace. It
	// reports false for an atespace without a default user budget.
	ensureUserAccount(tenant, atespace, user string) (bool, error)
	// reserve holds the units on the turn grant and returns its turn ID.
	// Incurred work needs no slot and no open grant.
	reserve(id string, actor actorjwt.Identity, provider, model string, micros int64, incurred bool) (string, error)
	settle(id string, micros int64, uncertain bool) error
	due(now time.Time) ([]string, error)
	prune(now time.Time) error
	// refill tops up each budgeted account once per UTC day and returns the
	// number of accounts that it topped up.
	refill(now time.Time) (int, error)
	// move commits one budget move with its audit record, or returns the
	// receipt of the same request ID.
	move(m budgetMove) (budgetReceipt, error)
	// balance reports false for an account that does not exist.
	balance(path string) (accountBalance, bool, error)
}

const (
	retention   = 24 * time.Hour
	expiryBatch = 64
	// checkViolation is the SQLSTATE of a failed CHECK constraint.
	checkViolation = "23514"
)

type postgresLedger struct{ db *sql.DB }

type postgresTx struct {
	ctx context.Context
	tx  *sql.Tx
}

func (s postgresLedger) update(ctx context.Context, fn func(ledgerTx) error) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return unavailable
	}
	defer tx.Rollback()
	// Serialize even absent keys across replicas. Take a fresh READ COMMITTED
	// snapshot after acquiring the lock. Bound the wait with the RPC deadline.
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(798423501201)`); err != nil {
		return unavailable
	}
	if err = fn(postgresTx{ctx, tx}); err != nil {
		if status.Code(err) == codes.Unknown {
			return unavailable
		}
		return err
	}
	if tx.Commit() != nil {
		return unavailable
	}
	return nil
}

func (t postgresTx) read(kind, id string, dst any) (bool, error) {
	var data []byte
	err := t.tx.QueryRowContext(t.ctx, `SELECT body FROM factory_v2.mesh_meter_records WHERE kind=$1 AND id=$2`, kind, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(data, dst)
}

func (t postgresTx) write(kind, id string, value any, retain time.Time, lease *time.Time) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO factory_v2.mesh_meter_records(kind,id,body,retain_until,lease_until,delivered)
 VALUES($1,$2,$3,$4,$5,$1 <> 'event') ON CONFLICT(kind,id) DO UPDATE SET
 body=EXCLUDED.body,retain_until=EXCLUDED.retain_until,lease_until=EXCLUDED.lease_until`, kind, id, string(data), retain, lease)
	return err
}

func (t postgresTx) adjust(path string, delta int64) error {
	res, err := t.tx.ExecContext(t.ctx, `UPDATE factory_v2.mesh_meter_accounts SET used=used+$2
 WHERE path=$1 AND $2 BETWEEN -used AND funded-used`, path, delta)
	// The table refuses a debit of units that the account gave to its children.
	// The statement does not name the column, so this binary can run before the
	// migration that adds it.
	if e := (*pq.Error)(nil); errors.As(err, &e) && e.Code == checkViolation {
		return refusedAccount(path)
	}
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return refusedAccount(path)
	}
	return nil
}

// The function owns the default budget, because the meter role has no INSERT on
// the accounts.
func (t postgresTx) ensureUserAccount(tenant, atespace, user string) (bool, error) {
	var ok bool
	err := t.tx.QueryRowContext(t.ctx, `SELECT factory_v2.mesh_meter_ensure_user_account($1,$2,$3)`, tenant, atespace, user).Scan(&ok)
	return ok, err
}

// Use the same SECURITY DEFINER functions as v2grants.Store. Its standalone
// methods use separate connections and cannot participate in this transaction.
func (t postgresTx) reserve(id string, actor actorjwt.Identity, provider, model string, micros int64, incurred bool) (string, error) {
	query := `SELECT allowed, reason, turn_id FROM factory_v2.broker_reserve_call($1,$2,$3,$4,$5,$6,$7)`
	if incurred {
		query = `SELECT allowed, reason, turn_id FROM factory_v2.broker_reserve_incurred($1,$2,$3,$4,$5,$6,$7)`
	}
	var allowed bool
	var reason, turnID string
	if err := t.tx.QueryRowContext(t.ctx, query,
		id, actor.Atespace, actor.ActorUID, actor.ActorName, provider, model, micros).Scan(&allowed, &reason, &turnID); err != nil {
		return "", err
	}
	if !allowed {
		return "", refusedGrant(reason)
	}
	return turnID, nil
}

func (t postgresTx) settle(id string, micros int64, uncertain bool) error {
	var closed bool
	err := t.tx.QueryRowContext(t.ctx, `SELECT factory_v2.broker_settle_call($1,$2,$3)`, id, micros, uncertain).Scan(&closed)
	if err != nil || !closed {
		return unavailable
	}
	return nil
}

func (t postgresTx) due(now time.Time) ([]string, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT id FROM factory_v2.mesh_meter_records
 WHERE lease_until <= $1 ORDER BY lease_until LIMIT $2`, now, expiryBatch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (t postgresTx) prune(now time.Time) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM factory_v2.mesh_meter_records WHERE (kind,id) IN (
 SELECT kind,id FROM factory_v2.mesh_meter_records WHERE delivered AND lease_until IS NULL AND retain_until <= $1
 ORDER BY retain_until LIMIT 1024)`, now)
	return err
}

func (t postgresTx) refill(now time.Time) (int, error) {
	var n int
	err := t.tx.QueryRowContext(t.ctx, `SELECT factory_v2.mesh_meter_refill_accounts($1)`, now).Scan(&n)
	return n, err
}

// The function owns the rules of a move, because the meter role has no UPDATE on
// funded or allocated.
func (t postgresTx) move(m budgetMove) (budgetReceipt, error) {
	var out budgetReceipt
	var outcome string
	var body []byte
	units := sql.NullInt64{Int64: m.units, Valid: m.op != opReclaim}
	if err := t.tx.QueryRowContext(t.ctx, `SELECT outcome,receipt FROM factory_v2.mesh_meter_move_budget($1,$2,$3,$4,$5,$6,$7)`,
		m.op, m.requestID, m.from, m.to, units, m.reason, m.caller).Scan(&outcome, &body); err != nil {
		return out, err
	}
	switch outcome {
	case "ok":
		return out, json.Unmarshal(body, &out)
	case "invalid":
		return out, invalidBudget
	case "conflict":
		return out, conflict
	case "missing":
		return out, unknownAccount
	case "insufficient":
		return out, overdrawn
	}
	return out, unavailable
}

func (t postgresTx) balance(path string) (accountBalance, bool, error) {
	a := accountBalance{Path: path}
	err := t.tx.QueryRowContext(t.ctx, `SELECT funded,used,allocated,daily_budget,refilled_at
 FROM factory_v2.mesh_meter_accounts WHERE path=$1`, path).Scan(&a.Funded, &a.Used, &a.Allocated, &a.DailyBudget, &a.RefilledAt)
	if errors.Is(err, sql.ErrNoRows) {
		return a, false, nil
	}
	return a, err == nil, err
}

// An account outside a zone or atespace can name an actor or a person, so the
// snapshot reports only the paths that end at a tenant, zone or atespace.
func (s postgresLedger) snapshot(ctx context.Context) (ledgerSnapshot, error) {
	var out ledgerSnapshot
	rows, err := s.db.QueryContext(ctx, `SELECT path,funded,used,daily_budget,refilled_at
 FROM factory_v2.mesh_meter_accounts WHERE path ~ '^tenant=[^/]+(/(zone|atespace)=[^/]+)*$' ORDER BY path`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var a accountState
		if err := rows.Scan(&a.path, &a.funded, &a.used, &a.dailyBudget, &a.refilledAt); err != nil {
			return out, err
		}
		out.accounts = append(out.accounts, a)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	err = s.db.QueryRowContext(ctx, `SELECT
 (SELECT COUNT(*) FROM factory_v2.mesh_meter_records WHERE lease_until IS NOT NULL),
 (SELECT COUNT(*) FROM factory_v2.mesh_meter_records WHERE kind='event' AND NOT delivered)`).Scan(&out.active, &out.pending)
	return out, err
}

// Lock only the pending row during the sink write. A competing replica or
// the immediate post-commit sender skips rows already in delivery.
func (s postgresLedger) deliver(ctx context.Context, id string, sink UsageSink) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var body []byte
	err = tx.QueryRowContext(ctx, `SELECT id,body FROM factory_v2.mesh_meter_records
        WHERE kind='event' AND NOT delivered AND ($1='' OR id=$1)
        ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED`, id).Scan(&id, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var record eventRecord
	if err := json.Unmarshal(body, &record); err != nil {
		return false, err
	}
	if err := sink(ctx, record.Event); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE factory_v2.mesh_meter_records SET delivered=TRUE
        WHERE kind='event' AND id=$1`, id); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
