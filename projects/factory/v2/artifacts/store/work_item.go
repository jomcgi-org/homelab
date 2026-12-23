// invariant: HOME-138-1

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	WorkItemStateActive      = "active"
	WorkItemStateStopped     = "stopped"
	WorkItemStateCompleted   = "completed"
	WorkItemStateCompensated = "compensated"

	IntentStatusReserved    = "reserved"
	IntentStatusSettled     = "settled"
	IntentStatusCompensated = "compensated"
	IntentStatusAborted     = "aborted"
)

// ErrStaleGeneration indicates an external write intent was attempted under a
// stop_generation that no longer matches the work item's current generation.
var ErrStaleGeneration = errors.New("stale generation")

// WorkItemGeneration mirrors factory_v2.work_item_generation.
type WorkItemGeneration struct {
	WorkItemKey    string    `json:"work_item_key"`
	StopGeneration int64     `json:"stop_generation"`
	State          string    `json:"state"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// ExternalWriteIntent mirrors factory_v2.external_write_intent.
type ExternalWriteIntent struct {
	IntentID       string     `json:"intent_id"`
	WorkItemKey    string     `json:"work_item_key"`
	StopGeneration int64      `json:"stop_generation"`
	ActionKind     string     `json:"action_kind"`
	PayloadDigest  string     `json:"payload_digest"`
	Status         string     `json:"status"`
	ExternalID     string     `json:"external_id,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	SettledAt      *time.Time `json:"settled_at,omitempty"`
}

// WorkItemState bundles a work item's current stop generation and external write intents.
type WorkItemState struct {
	Generation WorkItemGeneration    `json:"generation"`
	Intents    []ExternalWriteIntent `json:"intents"`
}

// ReserveWriteIntentParams describes an external write intent reservation fenced
// by the caller's observed stop_generation.
type ReserveWriteIntentParams struct {
	IntentID               string
	WorkItemKey            string
	ExpectedStopGeneration int64
	ActionKind             string
	PayloadDigest          string
}

// SettleWriteIntentParams transitions a reserved (or settled) external write intent.
type SettleWriteIntentParams struct {
	IntentID    string
	WorkItemKey string
	Status      string
	ExternalID  string
}

const workItemGenerationColumns = `work_item_key, stop_generation, state, updated_at`

const externalWriteIntentColumns = `
	intent_id, work_item_key, stop_generation, action_kind,
	payload_digest, status, external_id, created_at, settled_at`

func scanWorkItemGeneration(r rowScanner) (WorkItemGeneration, error) {
	var g WorkItemGeneration
	if err := r.Scan(&g.WorkItemKey, &g.StopGeneration, &g.State, &g.UpdatedAt); err != nil {
		return WorkItemGeneration{}, err
	}
	return g, nil
}

func scanExternalWriteIntent(r rowScanner) (ExternalWriteIntent, error) {
	var it ExternalWriteIntent
	var settledAt sql.NullTime
	if err := r.Scan(
		&it.IntentID, &it.WorkItemKey, &it.StopGeneration, &it.ActionKind,
		&it.PayloadDigest, &it.Status, &it.ExternalID, &it.CreatedAt, &settledAt,
	); err != nil {
		return ExternalWriteIntent{}, err
	}
	if settledAt.Valid {
		t := settledAt.Time
		it.SettledAt = &t
	}
	return it, nil
}

// StopWorkItem atomically increments stop_generation for workItemKey and marks
// its state as stopped so any concurrent or stale external write intent fails
// closed with ErrStaleGeneration (HOME-138-1).
func (s *Store) StopWorkItem(ctx context.Context, workItemKey string) (WorkItemGeneration, error) {
	key := strings.TrimSpace(workItemKey)
	if key == "" {
		return WorkItemGeneration{}, ErrInvalidInput
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return WorkItemGeneration{}, err
	}
	defer tx.Rollback() //nolint:errcheck

	if _, err := tx.ExecContext(ctx,
		`SELECT pg_advisory_xact_lock(hashtext('work_item_state:' || $1))`, key,
	); err != nil {
		return WorkItemGeneration{}, fmt.Errorf("lock work item: %w", err)
	}

	gen, err := scanWorkItemGeneration(tx.QueryRowContext(ctx, `
		INSERT INTO factory_v2.work_item_generation (work_item_key, stop_generation, state, updated_at)
		VALUES ($1, 1, 'stopped', now())
		ON CONFLICT (work_item_key) DO UPDATE SET
			stop_generation = factory_v2.work_item_generation.stop_generation + 1,
			state = 'stopped',
			updated_at = now()
		RETURNING `+workItemGenerationColumns, key,
	))
	if err != nil {
		return WorkItemGeneration{}, err
	}
	if err := tx.Commit(); err != nil {
		return WorkItemGeneration{}, err
	}
	return gen, nil
}

// ReserveWriteIntent verifies that workItemKey's current stop_generation matches
// ExpectedStopGeneration and inserts a write-once external_write_intent row.
// Identical retries return (existing, false, nil); mismatched stop_generation
// returns ErrStaleGeneration; conflicting intent_id payloads return ErrConflict.
func (s *Store) ReserveWriteIntent(ctx context.Context, p ReserveWriteIntentParams) (ExternalWriteIntent, bool, error) {
	intentID := strings.TrimSpace(p.IntentID)
	key := strings.TrimSpace(p.WorkItemKey)
	actionKind := strings.TrimSpace(p.ActionKind)
	digest := strings.TrimSpace(p.PayloadDigest)
	if intentID == "" || key == "" || actionKind == "" || digest == "" || p.ExpectedStopGeneration < 0 {
		return ExternalWriteIntent{}, false, ErrInvalidInput
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return ExternalWriteIntent{}, false, err
	}
	defer tx.Rollback() //nolint:errcheck

	if _, err := tx.ExecContext(ctx,
		`SELECT pg_advisory_xact_lock(hashtext('work_item_state:' || $1))`, key,
	); err != nil {
		return ExternalWriteIntent{}, false, fmt.Errorf("lock work item: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO factory_v2.work_item_generation (work_item_key, stop_generation, state, updated_at)
		VALUES ($1, 0, 'active', now())
		ON CONFLICT (work_item_key) DO NOTHING`, key,
	); err != nil {
		return ExternalWriteIntent{}, false, err
	}

	gen, err := scanWorkItemGeneration(tx.QueryRowContext(ctx,
		`SELECT `+workItemGenerationColumns+` FROM factory_v2.work_item_generation WHERE work_item_key = $1 FOR UPDATE`,
		key,
	))
	if err != nil {
		return ExternalWriteIntent{}, false, err
	}

	existing, err := scanExternalWriteIntent(tx.QueryRowContext(ctx,
		`SELECT `+externalWriteIntentColumns+` FROM factory_v2.external_write_intent WHERE intent_id = $1 FOR UPDATE`,
		intentID,
	))
	switch {
	case err == nil:
		if existing.WorkItemKey != key ||
			existing.StopGeneration != p.ExpectedStopGeneration ||
			existing.ActionKind != actionKind ||
			existing.PayloadDigest != digest {
			return ExternalWriteIntent{}, false, ErrConflict
		}
		if gen.StopGeneration != p.ExpectedStopGeneration {
			return ExternalWriteIntent{}, false, ErrStaleGeneration
		}
		if err := tx.Commit(); err != nil {
			return ExternalWriteIntent{}, false, err
		}
		return existing, false, nil
	case errors.Is(err, sql.ErrNoRows):
	default:
		return ExternalWriteIntent{}, false, err
	}

	if gen.StopGeneration != p.ExpectedStopGeneration {
		return ExternalWriteIntent{}, false, ErrStaleGeneration
	}

	created, err := scanExternalWriteIntent(tx.QueryRowContext(ctx, `
		INSERT INTO factory_v2.external_write_intent (
			intent_id, work_item_key, stop_generation, action_kind, payload_digest, status
		) VALUES ($1, $2, $3, $4, $5, 'reserved')
		RETURNING `+externalWriteIntentColumns,
		intentID, key, p.ExpectedStopGeneration, actionKind, digest,
	))
	if err != nil {
		return ExternalWriteIntent{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return ExternalWriteIntent{}, false, err
	}
	return created, true, nil
}

// SettleWriteIntent marks an external write intent as settled, compensated, or aborted.
// Transitions allowed:
//   - reserved -> settled | compensated | aborted
//   - settled  -> compensated (for HOME-138-1 late-PR / late-enqueue stop compensation)
//
// Identical retries are idempotent; conflicting state transitions return ErrConflict.
func (s *Store) SettleWriteIntent(ctx context.Context, p SettleWriteIntentParams) (ExternalWriteIntent, error) {
	intentID := strings.TrimSpace(p.IntentID)
	key := strings.TrimSpace(p.WorkItemKey)
	targetStatus := strings.TrimSpace(p.Status)
	externalID := strings.TrimSpace(p.ExternalID)
	if intentID == "" || key == "" {
		return ExternalWriteIntent{}, ErrInvalidInput
	}
	switch targetStatus {
	case IntentStatusSettled, IntentStatusCompensated, IntentStatusAborted:
	default:
		return ExternalWriteIntent{}, ErrInvalidInput
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return ExternalWriteIntent{}, err
	}
	defer tx.Rollback() //nolint:errcheck

	if _, err := tx.ExecContext(ctx,
		`SELECT pg_advisory_xact_lock(hashtext('work_item_state:' || $1))`, key,
	); err != nil {
		return ExternalWriteIntent{}, fmt.Errorf("lock work item: %w", err)
	}

	cur, err := scanExternalWriteIntent(tx.QueryRowContext(ctx,
		`SELECT `+externalWriteIntentColumns+` FROM factory_v2.external_write_intent WHERE intent_id = $1 AND work_item_key = $2 FOR UPDATE`,
		intentID, key,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return ExternalWriteIntent{}, ErrNotFound
	}
	if err != nil {
		return ExternalWriteIntent{}, err
	}

	if cur.Status == targetStatus {
		if externalID != "" && cur.ExternalID != "" && cur.ExternalID != externalID {
			return ExternalWriteIntent{}, ErrConflict
		}
		if externalID != "" && cur.ExternalID == "" {
			updated, err := scanExternalWriteIntent(tx.QueryRowContext(ctx, `
				UPDATE factory_v2.external_write_intent
				SET external_id = $3
				WHERE intent_id = $1 AND work_item_key = $2
				RETURNING `+externalWriteIntentColumns,
				intentID, key, externalID,
			))
			if err != nil {
				return ExternalWriteIntent{}, err
			}
			if err := tx.Commit(); err != nil {
				return ExternalWriteIntent{}, err
			}
			return updated, nil
		}
		if err := tx.Commit(); err != nil {
			return ExternalWriteIntent{}, err
		}
		return cur, nil
	}

	allowed := cur.Status == IntentStatusReserved ||
		(cur.Status == IntentStatusSettled && targetStatus == IntentStatusCompensated)
	if !allowed {
		return ExternalWriteIntent{}, ErrConflict
	}

	nextExternalID := cur.ExternalID
	if externalID != "" {
		nextExternalID = externalID
	}

	updated, err := scanExternalWriteIntent(tx.QueryRowContext(ctx, `
		UPDATE factory_v2.external_write_intent
		SET status = $3,
		    external_id = $4,
		    settled_at = COALESCE(settled_at, now())
		WHERE intent_id = $1 AND work_item_key = $2
		RETURNING `+externalWriteIntentColumns,
		intentID, key, targetStatus, nextExternalID,
	))
	if err != nil {
		return ExternalWriteIntent{}, err
	}
	if err := tx.Commit(); err != nil {
		return ExternalWriteIntent{}, err
	}
	return updated, nil
}

// GetWorkItemState returns the current stop generation and all recorded external
// write intents for workItemKey.
func (s *Store) GetWorkItemState(ctx context.Context, workItemKey string) (WorkItemState, error) {
	key := strings.TrimSpace(workItemKey)
	if key == "" {
		return WorkItemState{}, ErrInvalidInput
	}
	gen, err := scanWorkItemGeneration(s.DB.QueryRowContext(ctx,
		`SELECT `+workItemGenerationColumns+` FROM factory_v2.work_item_generation WHERE work_item_key = $1`,
		key,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return WorkItemState{}, ErrNotFound
	}
	if err != nil {
		return WorkItemState{}, err
	}

	rows, err := s.DB.QueryContext(ctx, `
		SELECT `+externalWriteIntentColumns+`
		FROM factory_v2.external_write_intent
		WHERE work_item_key = $1
		ORDER BY created_at ASC, intent_id ASC`, key,
	)
	if err != nil {
		return WorkItemState{}, err
	}
	defer rows.Close()

	intents := []ExternalWriteIntent{}
	for rows.Next() {
		it, err := scanExternalWriteIntent(rows)
		if err != nil {
			return WorkItemState{}, err
		}
		intents = append(intents, it)
	}
	if err := rows.Err(); err != nil {
		return WorkItemState{}, err
	}
	return WorkItemState{
		Generation: gen,
		Intents:    intents,
	}, nil
}
