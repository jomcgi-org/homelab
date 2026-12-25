package main

import (
	"cmp"
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"github.com/lib/pq"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

//go:embed schema.sql
var meterSchema string

type postgresStore struct {
	db        *sql.DB
	bucketPct uint64
}

// database/sql rejects uint64 arguments above MaxInt64. Pass decimal text
// to NUMERIC and scan directly back into uint64.
func decimal(n uint64) string { return strconv.FormatUint(n, 10) }

func newPostgresServer(dsn string, f fixture) (*server, error) {
	// Validate and combine repeated fixture entries exactly as in memory.
	seed, err := newServer(f)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(16)
	db.SetMaxIdleConns(16)
	p := &postgresStore{db: db, bucketPct: seed.bucketPct}
	err = p.transact(context.Background(), func(t *meterTx) error {
		// Serialize CREATE TABLE IF NOT EXISTS across simultaneous starts.
		if _, err := t.ExecContext(t.ctx, "SELECT pg_advisory_xact_lock(71650, 1)"); err != nil {
			return err
		}
		if _, err := t.ExecContext(t.ctx, meterSchema); err != nil {
			return err
		}
		if err := t.migrateClaims(); err != nil {
			return err
		}
		for _, k := range slices.SortedFunc(maps.Keys(seed.accounts), compareKeys) {
			a := seed.accounts[k]
			if _, err := t.ExecContext(t.ctx, `INSERT INTO mesh_meter_accounts
                (path, unit_kind, strategy, funded, outstanding_cap)
                VALUES ($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`,
				k.path, k.unit, a.strategy, decimal(a.funded), decimal(a.cap)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return &server{now: time.Now, store: p}, nil
}

// Each transaction runs the same ledger transitions as the memory adapter,
// on just the locked rows. Discard the working set after commit or rollback.
// Lock order is request ID, reservations, token claims, accounts, events, CPU.
// READ COMMITTED gives each waiting locker the latest committed row.
type meterTx struct {
	*sql.Tx
	ctx context.Context
	*ledger
}

func (p *postgresStore) transact(ctx context.Context, fn func(*meterTx) error) error {
	tx, err := p.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err == nil {
		defer tx.Rollback()
		err = fn(&meterTx{Tx: tx, ctx: ctx, ledger: newLedger(p.bucketPct)})
		if err == nil {
			err = tx.Commit()
		}
	}
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return status.FromContextError(ctx.Err()).Err()
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	log.Printf("meter transaction: %v", err)
	return unavailable
}

func compareKeys(a, b accountKey) int {
	if n := cmp.Compare(a.path, b.path); n != 0 {
		return n
	}
	return cmp.Compare(a.unit, b.unit)
}

func (t *meterTx) lockAccounts(keys []accountKey, create bool) error {
	slices.SortFunc(keys, compareKeys)
	keys = slices.Compact(keys)
	paths, units := make([]string, len(keys)), make([]string, len(keys))
	for i, k := range keys {
		paths[i], units[i] = k.path, k.unit
	}
	args := []any{pq.Array(paths), pq.Array(units)}
	if create {
		// Missing postpaid prefixes track debits but grant no rights. Failed
		// admission rolls back both these placeholders and any new claim.
		if _, err := t.ExecContext(t.ctx, `INSERT INTO mesh_meter_accounts(path,unit_kind)
            SELECT * FROM unnest($1::text[], $2::text[])
            ON CONFLICT DO NOTHING`, args...); err != nil {
			return err
		}
	}
	rows, err := t.QueryContext(t.ctx, `SELECT path,unit_kind,strategy,funded,outstanding_cap,outstanding,used,spent
        FROM mesh_meter_accounts WHERE (path,unit_kind) IN
            (SELECT * FROM unnest($1::text[], $2::text[]))
        ORDER BY path,unit_kind FOR UPDATE`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var k accountKey
		a := new(account)
		if err := rows.Scan(&k.path, &k.unit, &a.strategy, &a.funded, &a.cap, &a.outstanding, &a.used, &a.spent); err != nil {
			return err
		}
		t.accounts[k] = a
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(t.accounts) != len(keys) {
		return errors.New("missing meter account")
	}
	return nil
}

// The old single counter can be migrated only when its reservations agree
// on the payer, basis and dimension. Never guess how to split a legacy hold.
func (t *meterTx) migrateClaims() error {
	var legacy bool
	if err := t.QueryRowContext(t.ctx, `SELECT EXISTS(SELECT 1 FROM pg_attribute
		WHERE attrelid='mesh_meter_jti_claims'::regclass AND attname='jti_cap' AND NOT attisdropped)`).Scan(&legacy); err != nil || !legacy {
		return err
	}
	rows, err := t.QueryContext(t.ctx, `SELECT jti,request_pb FROM mesh_meter_reservations WHERE jti IS NOT NULL`)
	if err != nil {
		return err
	}
	defer rows.Close()
	owners := make(map[string]*claim)
	units := make(map[string]string)
	for rows.Next() {
		var id string
		var data []byte
		if err := rows.Scan(&id, &data); err != nil {
			return err
		}
		req := new(meshv1.ReserveRequest)
		if err := proto.Unmarshal(data, req); err != nil {
			return err
		}
		keys, err := accountKeys(req.Subjects, req.UnitKind)
		if err != nil {
			return err
		}
		c, err := newClaim(req, keys[len(keys)-1].path)
		if err != nil {
			return err
		}
		if prev := owners[id]; prev != nil && (!prev.matches(c) || units[id] != req.UnitKind) {
			return errors.New("ambiguous legacy meter claim")
		}
		owners[id], units[id] = c, req.UnitKind
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for id, c := range owners {
		if _, err := t.ExecContext(t.ctx, `UPDATE mesh_meter_jti_claims SET subject_path=$2,basis_hash=$3 WHERE jti=$1`, id, c.path, c.basis); err != nil {
			return err
		}
		if _, err := t.ExecContext(t.ctx, `INSERT INTO mesh_meter_limits(jti,unit_kind,has_cap,jti_cap,used,spent)
			SELECT jti,$2,has_cap,jti_cap,used,spent FROM mesh_meter_jti_claims WHERE jti=$1`, id, units[id]); err != nil {
			return err
		}
	}
	_, err = t.ExecContext(t.ctx, `ALTER TABLE mesh_meter_jti_claims
		ALTER COLUMN subject_path SET NOT NULL, ALTER COLUMN basis_hash SET NOT NULL,
		DROP COLUMN has_cap, DROP COLUMN jti_cap, DROP COLUMN used, DROP COLUMN spent`)
	return err
}

func (t *meterTx) lockClaims(ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := t.QueryContext(t.ctx, `SELECT jti,holder_id,request_hash,subject_path,basis_hash
		FROM mesh_meter_jti_claims WHERE jti=ANY($1) ORDER BY jti FOR UPDATE`, pq.Array(ids))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		c := &claim{limits: make(map[string]*budget)}
		if err := rows.Scan(&id, &c.holder, &c.hash, &c.path, &c.basis); err != nil {
			return err
		}
		t.claims[id] = c
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// The owner lock also serializes creation of a new unit counter.
	rows, err = t.QueryContext(t.ctx, `SELECT jti,unit_kind,has_cap,jti_cap,used,spent
		FROM mesh_meter_limits WHERE jti=ANY($1) ORDER BY jti,unit_kind FOR UPDATE`, pq.Array(ids))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, unit string
		var hasCap bool
		var cap uint64
		c := new(budget)
		if err := rows.Scan(&id, &unit, &hasCap, &cap, &c.used, &c.spent); err != nil {
			return err
		}
		if hasCap {
			c.cap = &cap
		}
		t.claims[id].limits[unit] = c
	}
	return rows.Err()
}

func (t *meterTx) saveBalances() error {
	for id, owner := range t.claims {
		for unit, c := range owner.limits {
			var cap uint64
			if c.cap != nil {
				cap = *c.cap
			}
			if _, err := t.ExecContext(t.ctx, `INSERT INTO mesh_meter_limits(jti,unit_kind,has_cap,jti_cap,used,spent)
				VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (jti,unit_kind)
				DO UPDATE SET used=EXCLUDED.used, spent=EXCLUDED.spent`, id, unit, c.cap != nil, decimal(cap), decimal(c.used), decimal(c.spent)); err != nil {
				return err
			}
		}
	}
	for k, a := range t.accounts {
		if _, err := t.ExecContext(t.ctx, `UPDATE mesh_meter_accounts SET strategy=$3, funded=$4,
            outstanding_cap=$5, outstanding=$6, used=$7, spent=$8 WHERE path=$1 AND unit_kind=$2`,
			k.path, k.unit, a.strategy, decimal(a.funded), decimal(a.cap), decimal(a.outstanding), decimal(a.used), decimal(a.spent)); err != nil {
			return err
		}
	}
	return nil
}

func (p *postgresStore) fund(ctx context.Context, spec accountSpec) error {
	keys, err := accountKeys(spec.Subjects, spec.UnitKind)
	if err != nil {
		return err
	}
	return p.transact(ctx, func(t *meterTx) error {
		if err := t.lockAccounts(keys[len(keys)-1:], true); err != nil {
			return err
		}
		if err := t.addAccount(spec); err != nil {
			return status.Error(codes.InvalidArgument, err.Error())
		}
		return t.saveBalances()
	})
}

func (p *postgresStore) reserveAt(ctx context.Context, req *meshv1.ReserveRequest, now time.Time) (*meshv1.ReserveResponse, error) {
	if err := validateReserve(req); err != nil {
		return nil, err
	}
	keys, err := accountKeys(req.GetSubjects(), req.GetUnitKind())
	if err != nil {
		return nil, err
	}
	paths := make([]string, len(keys))
	for i, k := range keys {
		paths[i] = k.path
	}
	// Commit expiry even if admission fails. A token can span unit kinds.
	if err := p.sweepForReserve(ctx, now, paths, req.UnitKind, req.Jti); err != nil {
		return nil, err
	}
	var out *meshv1.ReserveResponse
	err = p.transact(ctx, func(t *meterTx) error {
		// Lock even a currently absent request ID. A hash collision only
		// serializes two requests. Identity still uses the complete string.
		if _, err := t.ExecContext(t.ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", req.RequestId); err != nil {
			return err
		}
		var fingerprint, original []byte
		err := t.QueryRowContext(t.ctx, `SELECT request_pb,original_pb FROM mesh_meter_reservations
            WHERE request_id=$1`, req.RequestId).Scan(&fingerprint, &original)
		if err == nil {
			r := &reservation{request: new(meshv1.ReserveRequest), original: new(meshv1.ReserveResponse)}
			if err := proto.Unmarshal(fingerprint, r.request); err != nil {
				return err
			}
			if err := proto.Unmarshal(original, r.original); err != nil {
				return err
			}
			t.requests[req.RequestId] = r
			out, err = t.reserve(req, now)
			return err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if req.Jti != nil {
			c, err := newClaim(req, keys[len(keys)-1].path)
			if err != nil {
				return err
			}
			if _, err := t.ExecContext(t.ctx, `INSERT INTO mesh_meter_jti_claims
                (jti,holder_id,request_hash,subject_path,basis_hash) VALUES ($1,$2,$3,$4,$5)
                ON CONFLICT DO NOTHING`, *req.Jti, c.holder, c.hash, c.path, c.basis); err != nil {
				return err
			}
			if err := t.lockClaims([]string{*req.Jti}); err != nil {
				return err
			}
		}
		if err := t.lockAccounts(keys, true); err != nil {
			return err
		}
		out, err = t.reserve(req, now)
		if err != nil {
			return err
		}
		if err := t.saveBalances(); err != nil {
			return err
		}
		r := t.requests[req.RequestId]
		fingerprint, err = proto.Marshal(r.request)
		if err != nil {
			return err
		}
		original, err = proto.Marshal(r.original)
		if err != nil {
			return err
		}
		_, err = t.ExecContext(t.ctx, `INSERT INTO mesh_meter_reservations
            (reservation_id,request_id,request_pb,original_pb,unit_kind,account_paths,jti,
             epoch,expires_at,expires_submicro,ttl_ns)
            VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
			out.ReservationId, req.RequestId, fingerprint, original, req.UnitKind, pq.Array(paths), req.Jti,
			decimal(r.epoch), r.expires.Truncate(time.Microsecond), r.expires.Nanosecond()%1000, int64(r.ttl))
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (t *meterTx) lockReservation(id string) (*reservation, error) {
	if err := t.lockReservations("reservation_id=$1 FOR UPDATE", id); err != nil {
		return nil, err
	}
	r := t.reservations[id]
	if r == nil {
		return nil, unknownReservation
	}
	return r, nil
}

// Lock the entire expiry batch before locking its shared claims and prefixes.
// This keeps the same global lock order for a sweep and a single settlement.
func (t *meterTx) lockReservations(selection string, args ...any) error {
	rows, err := t.QueryContext(t.ctx, `SELECT original_pb,unit_kind,account_paths,jti,epoch,seq,spent,
        authorized,unresolved_json,expires_at,expires_submicro,ttl_ns,final,COALESCE(held,authorized),amounts_json,attempt_epoch,expired,last_hash
        FROM mesh_meter_reservations WHERE `+selection, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var keys []accountKey
	var ids []string
	prefixes := make(map[*reservation][]accountKey)
	for rows.Next() {
		r := &reservation{original: new(meshv1.ReserveResponse), request: new(meshv1.ReserveRequest)}
		var original []byte
		var unresolved, amounts string
		var paths []string
		var submicro int
		if err := rows.Scan(&original, &r.request.UnitKind, pq.Array(&paths), &r.request.Jti, &r.epoch, &r.seq,
			&r.spent, &r.authorized, &unresolved, &r.expires, &submicro, &r.ttl, &r.final, &r.held, &amounts, &r.attemptEpoch, &r.expired, &r.lastHash); err != nil {
			return err
		}
		if err := proto.Unmarshal(original, r.original); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(unresolved), &r.unresolved); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(amounts), &r.amounts); err != nil {
			return err
		}
		r.expires = r.expires.Add(time.Duration(submicro))
		if r.request.Jti != nil {
			ids = append(ids, *r.request.Jti)
		}
		if len(paths) == 0 {
			return errors.New("missing reservation subject path")
		}
		r.subjectPath = paths[len(paths)-1]
		for _, path := range paths {
			k := accountKey{path, r.request.UnitKind}
			keys = append(keys, k)
			prefixes[r] = append(prefixes[r], k)
		}
		t.reservations[r.original.ReservationId] = r
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(t.reservations) == 0 {
		return nil
	}
	if err := t.lockClaims(ids); err != nil {
		return err
	}
	if err := t.lockAccounts(keys, false); err != nil {
		return err
	}
	for r, keys := range prefixes {
		if r.request.Jti != nil {
			c := t.claims[*r.request.Jti]
			if c == nil || c.limits[r.request.UnitKind] == nil {
				return errors.New("missing token limit")
			}
			r.claim = c.limits[r.request.UnitKind]
		}
		for _, k := range keys {
			r.accounts = append(r.accounts, t.accounts[k])
		}
	}
	return nil
}

func (t *meterTx) saveReservations() error {
	if err := t.saveBalances(); err != nil {
		return err
	}
	for id, r := range t.reservations {
		amounts, err := json.Marshal(r.amounts)
		if err != nil {
			return err
		}
		unresolved, err := json.Marshal(r.unresolved)
		if err != nil {
			return err
		}
		if _, err := t.ExecContext(t.ctx, `UPDATE mesh_meter_reservations SET epoch=$2,seq=$3,spent=$4,
            authorized=$5,unresolved_json=$6,expires_at=$7,expires_submicro=$8,final=$9,held=$10,amounts_json=$11,attempt_epoch=$12,expired=$13,last_hash=$14
            WHERE reservation_id=$1`, id, decimal(r.epoch), decimal(r.seq), decimal(r.spent), decimal(r.authorized),
			string(unresolved), r.expires.Truncate(time.Microsecond), r.expires.Nanosecond()%1000, r.final, decimal(r.held), string(amounts), decimal(r.attemptEpoch), r.expired, r.lastHash); err != nil {
			return err
		}
	}
	return nil
}

func (p *postgresStore) settleAt(ctx context.Context, req *meshv1.SettleRequest, clock func() time.Time) (*meshv1.SettleResponse, error) {
	if !opaque(req.GetReservationId()) {
		return nil, invalidSettlement
	}
	var out *meshv1.SettleResponse
	var resultErr error
	err := p.transact(ctx, func(t *meterTx) error {
		r, err := t.lockReservation(req.GetReservationId())
		if err != nil {
			return err
		}
		now := clock()
		expired := !r.final && !now.Before(r.expires)
		out, resultErr = t.settle(req, now)
		// An expired lease must close even on rejection. A fenced attempt
		// may also have committed a charge despite the rejected epoch.
		if resultErr != nil && !expired && len(t.events) == 0 {
			return resultErr
		}
		if err := t.saveReservations(); err != nil {
			return err
		}
		return t.saveEvents()
	})
	if err != nil {
		return nil, err
	}
	return out, resultErr
}

func (p *postgresStore) fence(ctx context.Context, id string) (uint64, error) {
	var epoch uint64
	err := p.transact(ctx, func(t *meterTx) error {
		err := t.QueryRowContext(t.ctx, `UPDATE mesh_meter_reservations SET epoch=epoch+1
            WHERE reservation_id=$1 RETURNING epoch`, id).Scan(&epoch)
		if errors.Is(err, sql.ErrNoRows) {
			return unknownReservation
		}
		return err
	})
	return epoch, err
}

const (
	lockInOrder = " ORDER BY reservation_id FOR UPDATE"
	due         = "NOT final AND (expires_at,expires_submicro) <= ($1,$2)"
)

func (p *postgresStore) expireReservations(ctx context.Context, id string) error {
	if id == "" {
		return p.expire(ctx, "NOT final"+lockInOrder)
	}
	return p.transact(ctx, func(t *meterTx) error {
		r, err := t.lockReservation(id)
		if err != nil {
			return err
		}
		t.expire(r)
		return t.saveReservations()
	})
}

func (p *postgresStore) sweep(ctx context.Context, now time.Time) error {
	return p.expire(ctx, due+lockInOrder, now.Truncate(time.Microsecond), now.Nanosecond()%1000)
}

func (p *postgresStore) sweepForReserve(ctx context.Context, now time.Time, paths []string, unit string, jti *string) error {
	scope := "(account_paths && $3 AND unit_kind = $4)"
	args := []any{now.Truncate(time.Microsecond), now.Nanosecond() % 1000, pq.Array(paths), unit}
	if jti != nil {
		scope += " OR jti = $5"
		args = append(args, *jti)
	}
	return p.expire(ctx, due+" AND ("+scope+")"+lockInOrder, args...)
}

func (p *postgresStore) sweepBatch(ctx context.Context, now time.Time, limit int) error {
	return p.expire(ctx, due+" ORDER BY reservation_id LIMIT $3 FOR UPDATE SKIP LOCKED",
		now.Truncate(time.Microsecond), now.Nanosecond()%1000, limit)
}

func (p *postgresStore) runSweeper(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			// SKIP LOCKED only covers reservations. Bound waits for shared
			// claims and accounts so a stalled batch releases its locks.
			batch, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := p.sweepBatch(batch, now, 128)
			cancel()
			if err != nil && ctx.Err() == nil {
				log.Printf("meter expiry batch: %v", err)
			}
		}
	}
}

func (p *postgresStore) expire(ctx context.Context, selection string, args ...any) error {
	return p.transact(ctx, func(t *meterTx) error {
		if err := t.lockReservations(selection, args...); err != nil {
			return err
		}
		for _, r := range t.reservations {
			t.expire(r)
		}
		return t.saveReservations()
	})
}

func (p *postgresStore) emitUsage(ctx context.Context, events []*meshv1.UsageEvent) error {
	return p.transact(ctx, func(t *meterTx) error {
		if err := t.record(events); err != nil {
			return err
		}
		return t.saveEvents()
	})
}

func (t *meterTx) saveEvents() error {
	// Only newly inserted events contribute to the maximum. A duplicate
	// event carrying different CPU data must leave the rollup unchanged.
	cpu := make(map[string]uint64)
	for _, id := range slices.Sorted(maps.Keys(t.events)) {
		event := t.events[id]
		data, err := proto.Marshal(event)
		if err != nil {
			return err
		}
		res, err := t.ExecContext(t.ctx, `INSERT INTO mesh_meter_usage_events(usage_event_id,attempt_id,event_pb)
            VALUES ($1,$2,$3) ON CONFLICT (usage_event_id) DO NOTHING`, id, event.AttemptId, data)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if infra := event.GetInfra(); n != 0 && infra != nil {
			key := url.QueryEscape(event.ActorUid) + ":" + url.QueryEscape(event.ActivationId)
			cpu[key] = max(cpu[key], infra.CpuMs)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(cpu)) {
		if _, err := t.ExecContext(t.ctx, `INSERT INTO mesh_meter_infra_cpu(activation_key,max_cpu_ms)
            VALUES ($1,$2) ON CONFLICT (activation_key) DO UPDATE
            SET max_cpu_ms=GREATEST(mesh_meter_infra_cpu.max_cpu_ms,EXCLUDED.max_cpu_ms)`,
			key, decimal(cpu[key])); err != nil {
			return err
		}
	}
	return nil
}

func (p *postgresStore) snapshotAt(ctx context.Context, now time.Time) (snapshot, error) {
	if err := p.sweep(ctx, now); err != nil {
		return snapshot{}, err
	}
	out := snapshot{
		Balances: map[string]json.Number{}, TotalDebited: map[string]uint64{},
		JTISpent: map[string]uint64{}, InfraCPU: map[string]uint64{}, UsageEventIDs: []string{},
	}
	err := p.transact(ctx, func(t *meterTx) error {
		// One statement gives every projection the same MVCC snapshot.
		rows, err := t.QueryContext(t.ctx, `SELECT 'account',path||'|'||unit_kind,(funded-used)::text,spent FROM mesh_meter_accounts
            UNION ALL SELECT 'claim',CASE WHEN count(*) OVER (PARTITION BY jti)>1 THEN jti||'|'||unit_kind ELSE jti END,'',spent FROM mesh_meter_limits
            UNION ALL SELECT 'cpu',activation_key,'',max_cpu_ms FROM mesh_meter_infra_cpu
            UNION ALL SELECT 'event',usage_event_id,'',0 FROM mesh_meter_usage_events
            UNION ALL SELECT 'active','','',count(*) FROM mesh_meter_reservations WHERE NOT final`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var kind, key, balance string
			var value uint64
			if err := rows.Scan(&kind, &key, &balance, &value); err != nil {
				return err
			}
			switch kind {
			case "account":
				out.Balances[key] = json.Number(balance)
				out.TotalDebited[key] = value
			case "claim":
				out.JTISpent[key] = value
			case "cpu":
				out.InfraCPU[key] = value
			case "event":
				out.UsageEventIDs = append(out.UsageEventIDs, key)
			case "active":
				out.ActiveReservations = int(value)
			}
		}
		return rows.Err()
	})
	slices.Sort(out.UsageEventIDs)
	out.UsageEventCount = len(out.UsageEventIDs)
	return out, err
}
