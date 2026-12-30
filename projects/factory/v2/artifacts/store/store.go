// Package store implements PostgreSQL persistence for factory-artifacts and
// factory-artifacts-intsec under Row-Level Security.
package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/wake"
)

var (
	ErrNotFound      = errors.New("not found")
	ErrConflict      = errors.New("conflict")
	ErrGrantInactive = errors.New("grant inactive")
	ErrInvalidInput  = errors.New("invalid input")
	ErrMissingBlob   = errors.New("missing blob")
)

// InputRef names one input artifact an actor may read via /v1/inputs/{name}.
type InputRef struct {
	Name   string `json:"name"`
	S3Key  string `json:"s3_key"`
	SHA256 string `json:"sha256,omitempty"`
	Path   string `json:"path,omitempty"`
}

// Grant mirrors factory_v2.turn_grant.
type Grant struct {
	TurnID              string          `json:"turn_id"`
	WorkflowID          string          `json:"workflow_id"`
	TurnSeq             int             `json:"turn_seq"`
	Atespace            string          `json:"atespace"`
	PoolNamespace       string          `json:"pool_namespace"`
	PoolName            string          `json:"pool_name"`
	ActorName           string          `json:"actor_name"`
	ActorUID            string          `json:"actor_uid"`
	Generation          int64           `json:"generation"`
	State               string          `json:"state"`
	Role                string          `json:"role"`
	ModelAllowlist      []string        `json:"model_allowlist"`
	TaskPin             string          `json:"task_pin"`
	InputKeys           []InputRef      `json:"input_keys"`
	Assignment          json.RawMessage `json:"assignment,omitempty"`
	OutputPrefix        string          `json:"output_prefix"`
	MaxConcurrency      int             `json:"max_concurrency"`
	ActiveCalls         int             `json:"active_calls"`
	MaxSpendMicros      int64           `json:"max_spend_micros"`
	ReservedSpendMicros int64           `json:"reserved_spend_micros"`
	SettledSpendMicros  int64           `json:"settled_spend_micros"`
	CreatedAt           time.Time       `json:"created_at"`
	ActivatedAt         *time.Time      `json:"activated_at,omitempty"`
	ExpiresAt           time.Time       `json:"expires_at"`
	RevokedAt           *time.Time      `json:"revoked_at,omitempty"`
	LastProgressAt      *time.Time      `json:"last_progress_at,omitempty"`
	LastProgressStatus  string          `json:"last_progress_status,omitempty"`
	AbortGeneration     int64           `json:"abort_generation"`
}

// ReserveGrantParams describes a new turn grant reservation.
type ReserveGrantParams struct {
	TurnID         string
	WorkflowID     string
	TurnSeq        int
	Atespace       string
	PoolNamespace  string
	PoolName       string
	ActorName      string
	Generation     int64
	Role           string
	ModelAllowlist []string
	TaskPin        string
	InputKeys      []InputRef
	Assignment     json.RawMessage
	OutputPrefix   string
	MaxConcurrency int
	MaxSpendMicros int64
	ExpiresAt      time.Time
}

// Blob mirrors factory_v2.turn_blob.
type Blob struct {
	TurnID    string    `json:"turn_id"`
	Name      string    `json:"name"`
	S3Key     string    `json:"s3_key"`
	SHA256    string    `json:"sha256"`
	SizeBytes int64     `json:"size_bytes"`
	CreatedAt time.Time `json:"created_at"`
}

// Commit mirrors factory_v2.turn_commit.
type Commit struct {
	TurnID         string          `json:"turn_id"`
	ManifestSHA256 string          `json:"manifest_sha256"`
	ManifestJSON   json.RawMessage `json:"manifest_json"`
	CommittedAt    time.Time       `json:"committed_at"`
}

// ManifestBlobRef is one blob entry verified during POST /v1/commit.
type ManifestBlobRef struct {
	Name      string `json:"name"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
}

// PoolKey identifies a WorkerPool for HPA demand metrics.
type PoolKey struct {
	PoolNamespace string
	PoolName      string
}

// Store accesses factory_v2 tables using the configured role's connection.
type Store struct {
	DB *sql.DB
	// Wakes tells the waiters of this process that a turn or a review slot
	// changed. ListenWakes adds the changes that other replicas commit.
	Wakes wake.Hub
}

const grantColumns = `
	turn_id, workflow_id, turn_seq, atespace, pool_namespace, pool_name,
	actor_name, actor_uid, generation, state, role, model_allowlist, task_pin,
	input_keys, assignment, output_prefix, max_concurrency, active_calls,
	max_spend_micros, reserved_spend_micros, settled_spend_micros,
	created_at, activated_at, expires_at, revoked_at,
	last_progress_at, last_progress_status, abort_generation`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanGrant(r rowScanner) (Grant, error) {
	var g Grant
	var inputJSON, assignmentJSON []byte
	var activatedAt, revokedAt, lastProgressAt sql.NullTime
	err := r.Scan(
		&g.TurnID, &g.WorkflowID, &g.TurnSeq, &g.Atespace, &g.PoolNamespace, &g.PoolName,
		&g.ActorName, &g.ActorUID, &g.Generation, &g.State, &g.Role, pq.Array(&g.ModelAllowlist), &g.TaskPin,
		&inputJSON, &assignmentJSON, &g.OutputPrefix, &g.MaxConcurrency, &g.ActiveCalls,
		&g.MaxSpendMicros, &g.ReservedSpendMicros, &g.SettledSpendMicros,
		&g.CreatedAt, &activatedAt, &g.ExpiresAt, &revokedAt,
		&lastProgressAt, &g.LastProgressStatus, &g.AbortGeneration,
	)
	if err != nil {
		return Grant{}, err
	}
	if g.ModelAllowlist == nil {
		g.ModelAllowlist = []string{}
	}
	if len(inputJSON) > 0 {
		if err := json.Unmarshal(inputJSON, &g.InputKeys); err != nil {
			return Grant{}, fmt.Errorf("unmarshal input_keys: %w", err)
		}
	}
	if g.InputKeys == nil {
		g.InputKeys = []InputRef{}
	}
	if len(bytes.TrimSpace(assignmentJSON)) > 0 {
		g.Assignment = append(json.RawMessage(nil), assignmentJSON...)
	} else {
		g.Assignment = json.RawMessage(`{}`)
	}
	if activatedAt.Valid {
		t := activatedAt.Time
		g.ActivatedAt = &t
	}
	if revokedAt.Valid {
		t := revokedAt.Time
		g.RevokedAt = &t
	}
	if lastProgressAt.Valid {
		t := lastProgressAt.Time
		g.LastProgressAt = &t
	}
	return g, nil
}

// ReserveGrant persists a deterministic turn grant in 'reserved' state.
// Retrying with the same turn_id and identical parameters returns (grant, false, nil);
// any parameter mismatch returns ErrConflict.
func (s *Store) ReserveGrant(ctx context.Context, p ReserveGrantParams) (Grant, bool, error) {
	if p.TurnID == "" || p.WorkflowID == "" || p.Atespace == "" || p.PoolNamespace == "" ||
		p.PoolName == "" || p.ActorName == "" || p.Role == "" || p.OutputPrefix == "" || p.ExpiresAt.IsZero() {
		return Grant{}, false, ErrInvalidInput
	}
	if p.Generation <= 0 {
		p.Generation = 1
	}
	if p.ModelAllowlist == nil {
		p.ModelAllowlist = []string{}
	}
	if p.InputKeys == nil {
		p.InputKeys = []InputRef{}
	}
	assignmentRaw := bytes.TrimSpace(p.Assignment)
	if len(assignmentRaw) == 0 || bytes.Equal(assignmentRaw, []byte("null")) {
		assignmentRaw = []byte(`{}`)
	}
	var assignmentObj map[string]any
	if err := json.Unmarshal(assignmentRaw, &assignmentObj); err != nil || assignmentObj == nil {
		return Grant{}, false, ErrInvalidInput
	}
	p.Assignment = assignmentRaw

	inputJSON, err := json.Marshal(p.InputKeys)
	if err != nil {
		return Grant{}, false, fmt.Errorf("marshal input_keys: %w", err)
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Grant{}, false, err
	}
	defer tx.Rollback() //nolint:errcheck

	existing, err := scanGrant(tx.QueryRowContext(ctx,
		`SELECT `+grantColumns+` FROM factory_v2.turn_grant WHERE turn_id = $1 FOR UPDATE`, p.TurnID))
	if err == nil {
		if !sameReservation(existing, p) {
			return Grant{}, false, ErrConflict
		}
		if err := tx.Commit(); err != nil {
			return Grant{}, false, err
		}
		return existing, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Grant{}, false, err
	}

	created, err := scanGrant(tx.QueryRowContext(ctx, `
		INSERT INTO factory_v2.turn_grant (
			turn_id, workflow_id, turn_seq, atespace, pool_namespace, pool_name,
			actor_name, generation, state, role, model_allowlist, task_pin,
			input_keys, assignment, output_prefix, max_concurrency, max_spend_micros, expires_at
		) VALUES (
			$1, $2, $3, $4, $5, $6,
			$7, $8, 'reserved', $9, $10, $11,
			$12::jsonb, $13::jsonb, $14, $15, $16, $17
		) RETURNING `+grantColumns,
		p.TurnID, p.WorkflowID, p.TurnSeq, p.Atespace, p.PoolNamespace, p.PoolName,
		p.ActorName, p.Generation, p.Role, pq.Array(p.ModelAllowlist), p.TaskPin,
		string(inputJSON), string(p.Assignment), p.OutputPrefix, p.MaxConcurrency, p.MaxSpendMicros, p.ExpiresAt.UTC(),
	))
	if err != nil {
		var pgErr *pq.Error
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return Grant{}, false, ErrConflict
		}
		return Grant{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Grant{}, false, err
	}
	return created, true, nil
}

func sameReservation(g Grant, p ReserveGrantParams) bool {
	if g.WorkflowID != p.WorkflowID ||
		g.TurnSeq != p.TurnSeq ||
		g.Atespace != p.Atespace ||
		g.PoolNamespace != p.PoolNamespace ||
		g.PoolName != p.PoolName ||
		g.ActorName != p.ActorName ||
		g.Generation != p.Generation ||
		g.Role != p.Role ||
		g.TaskPin != p.TaskPin ||
		g.OutputPrefix != p.OutputPrefix ||
		g.MaxConcurrency != p.MaxConcurrency ||
		g.MaxSpendMicros != p.MaxSpendMicros {
		return false
	}
	if !slices.Equal(g.ModelAllowlist, p.ModelAllowlist) {
		return false
	}
	if !slices.Equal(g.InputKeys, p.InputKeys) {
		return false
	}
	return jsonEqual(g.Assignment, p.Assignment)
}

func jsonEqual(a, b json.RawMessage) bool {
	var va, vb any
	if err := json.Unmarshal(a, &va); err != nil {
		return false
	}
	if err := json.Unmarshal(b, &vb); err != nil {
		return false
	}
	return reflect.DeepEqual(va, vb)
}

// RequestInputPrefix starts the name of each input that a workflow adds for a
// later turn of a resident actor, such as requests/0002/prompt.md.
const RequestInputPrefix = "requests/"

// takesInput reports whether the grant can get a new input. The inputs of the
// first turn are fixed when the actor starts. A later request goes to an actor
// that runs or is parked.
func (g Grant) takesInput(name string) bool {
	open := g.State == "reserved" || (g.State == "active" && strings.HasPrefix(name, RequestInputPrefix))
	return open && g.RevokedAt == nil && g.ExpiresAt.After(time.Now())
}

// AddInputKey uploads a staged input object and appends ref to the input_keys
// list of a reserved grant, or of an active grant for a later request. Identical
// retries (same name, s3_key, sha256) return (grant, false, nil) without
// re-uploading; conflicting digests and other grants return ErrConflict.
//
// A later request clears last_progress_at, so the grant is pending demand again
// until its actor reports progress. A parked actor has no worker, and its pool
// can be at zero. The prompt of the request comes last, and it wakes an actor that
// waits for a request in the grace window of its park.
func (s *Store) AddInputKey(ctx context.Context, turnID string, ref InputRef, upload func(context.Context) error) (Grant, bool, error) {
	if turnID == "" || ref.Name == "" || ref.S3Key == "" {
		return Grant{}, false, ErrInvalidInput
	}
	g, err := scanGrant(s.DB.QueryRowContext(ctx,
		`SELECT `+grantColumns+` FROM factory_v2.turn_grant WHERE turn_id = $1`, turnID))
	if errors.Is(err, sql.ErrNoRows) {
		return Grant{}, false, ErrNotFound
	}
	if err != nil {
		return Grant{}, false, err
	}
	for _, existing := range g.InputKeys {
		if existing.Name == ref.Name {
			if existing.S3Key == ref.S3Key && existing.SHA256 == ref.SHA256 {
				return g, false, nil
			}
			return Grant{}, false, ErrConflict
		}
	}
	if !g.takesInput(ref.Name) {
		return Grant{}, false, ErrConflict
	}

	if err := upload(ctx); err != nil {
		return Grant{}, false, err
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Grant{}, false, err
	}
	defer tx.Rollback() //nolint:errcheck

	locked, err := scanGrant(tx.QueryRowContext(ctx,
		`SELECT `+grantColumns+` FROM factory_v2.turn_grant WHERE turn_id = $1 FOR UPDATE`, turnID))
	if errors.Is(err, sql.ErrNoRows) {
		return Grant{}, false, ErrNotFound
	}
	if err != nil {
		return Grant{}, false, err
	}
	for _, existing := range locked.InputKeys {
		if existing.Name == ref.Name {
			if existing.S3Key == ref.S3Key && existing.SHA256 == ref.SHA256 {
				if err := tx.Commit(); err != nil {
					return Grant{}, false, err
				}
				return locked, false, nil
			}
			return Grant{}, false, ErrConflict
		}
	}
	if !locked.takesInput(ref.Name) {
		return Grant{}, false, ErrConflict
	}

	nextInputs := append(append([]InputRef(nil), locked.InputKeys...), ref)
	encoded, err := json.Marshal(nextInputs)
	if err != nil {
		return Grant{}, false, fmt.Errorf("marshal input_keys: %w", err)
	}
	updated, err := scanGrant(tx.QueryRowContext(ctx, `
		UPDATE factory_v2.turn_grant
		SET input_keys = $2::jsonb,
		    last_progress_at = CASE WHEN state = 'active' THEN NULL ELSE last_progress_at END
		WHERE turn_id = $1
		RETURNING `+grantColumns, turnID, string(encoded)))
	if err != nil {
		return Grant{}, false, err
	}
	_, isRequest := wake.Request(ref.Name)
	if isRequest {
		if err := notifyTurn(ctx, tx, turnID); err != nil {
			return Grant{}, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Grant{}, false, err
	}
	if isRequest {
		s.Wakes.Publish(wake.TurnTopic(turnID))
	}
	return updated, true, nil
}

// ActivateGrant records a non-empty actor_uid and transitions reserved -> active.
func (s *Store) ActivateGrant(ctx context.Context, turnID, actorUID string) (Grant, error) {
	return s.ActivateGrantWithActor(ctx, turnID, actorUID, "")
}

// ActivateGrantWithActor records a non-empty actor_uid and transitions reserved -> active.
// If actorName is non-empty, it must match the reserved grant's actor_name.
func (s *Store) ActivateGrantWithActor(ctx context.Context, turnID, actorUID, actorName string) (Grant, error) {
	if turnID == "" || strings.TrimSpace(actorUID) == "" {
		return Grant{}, ErrInvalidInput
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Grant{}, err
	}
	defer tx.Rollback() //nolint:errcheck

	g, err := scanGrant(tx.QueryRowContext(ctx,
		`SELECT `+grantColumns+` FROM factory_v2.turn_grant WHERE turn_id = $1 FOR UPDATE`, turnID))
	if errors.Is(err, sql.ErrNoRows) {
		return Grant{}, ErrNotFound
	}
	if err != nil {
		return Grant{}, err
	}
	if actorName != "" && g.ActorName != actorName {
		return Grant{}, ErrConflict
	}
	if g.State == "active" && g.ActorUID == actorUID && g.RevokedAt == nil {
		if err := tx.Commit(); err != nil {
			return Grant{}, err
		}
		return g, nil
	}
	if g.State != "reserved" || g.RevokedAt != nil || !g.ExpiresAt.After(time.Now()) {
		return Grant{}, ErrConflict
	}

	updated, err := scanGrant(tx.QueryRowContext(ctx, `
		UPDATE factory_v2.turn_grant
		SET actor_uid = $2,
		    state = 'active',
		    activated_at = now()
		WHERE turn_id = $1
		RETURNING `+grantColumns, turnID, actorUID))
	if err != nil {
		var pgErr *pq.Error
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return Grant{}, ErrConflict
		}
		return Grant{}, err
	}
	if err := tx.Commit(); err != nil {
		return Grant{}, err
	}
	return updated, nil
}

// RevokeGrant immediately revokes a grant.
func (s *Store) RevokeGrant(ctx context.Context, turnID string) (Grant, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Grant{}, err
	}
	defer tx.Rollback() //nolint:errcheck

	g, err := scanGrant(tx.QueryRowContext(ctx,
		`SELECT `+grantColumns+` FROM factory_v2.turn_grant WHERE turn_id = $1 FOR UPDATE`, turnID))
	if errors.Is(err, sql.ErrNoRows) {
		return Grant{}, ErrNotFound
	}
	if err != nil {
		return Grant{}, err
	}
	if g.State == "revoked" {
		if err := tx.Commit(); err != nil {
			return Grant{}, err
		}
		return g, nil
	}
	updated, err := scanGrant(tx.QueryRowContext(ctx, `
		UPDATE factory_v2.turn_grant
		SET state = 'revoked',
		    revoked_at = COALESCE(revoked_at, now())
		WHERE turn_id = $1
		RETURNING `+grantColumns, turnID))
	if err != nil {
		return Grant{}, err
	}
	if err := notifyTurn(ctx, tx, turnID); err != nil {
		return Grant{}, err
	}
	if err := tx.Commit(); err != nil {
		return Grant{}, err
	}
	s.Wakes.Publish(wake.TurnTopic(turnID))
	return updated, nil
}

// AbortGrantTurn raises the abort generation of an active grant to generation.
// The caller read generation-1 before, so a retry after a lost answer changes
// nothing and never aborts the next turn of the actor. Another value returns
// ErrConflict, and a grant that is not active returns ErrGrantInactive.
func (s *Store) AbortGrantTurn(ctx context.Context, turnID string, generation int64) (Grant, error) {
	if turnID == "" || generation < 1 {
		return Grant{}, ErrInvalidInput
	}
	updated, err := scanGrant(s.DB.QueryRowContext(ctx, `
		UPDATE factory_v2.turn_grant
		SET abort_generation = $2::bigint
		WHERE turn_id = $1
		  AND state = 'active'
		  AND revoked_at IS NULL
		  AND expires_at > now()
		  AND abort_generation IN ($2::bigint, $2::bigint - 1)
		RETURNING `+grantColumns, turnID, generation))
	if !errors.Is(err, sql.ErrNoRows) {
		return updated, err
	}
	g, _, _, err := s.GetGrant(ctx, turnID)
	if err != nil {
		return Grant{}, err
	}
	if g.State != "active" || g.RevokedAt != nil || !g.ExpiresAt.After(time.Now()) {
		return Grant{}, ErrGrantInactive
	}
	return Grant{}, ErrConflict
}

// GetGrant returns the grant, its recorded blobs, and its commit receipt if any.
func (s *Store) GetGrant(ctx context.Context, turnID string) (Grant, []Blob, *Commit, error) {
	g, err := scanGrant(s.DB.QueryRowContext(ctx,
		`SELECT `+grantColumns+` FROM factory_v2.turn_grant WHERE turn_id = $1`, turnID))
	if errors.Is(err, sql.ErrNoRows) {
		return Grant{}, nil, nil, ErrNotFound
	}
	if err != nil {
		return Grant{}, nil, nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT turn_id, name, s3_key, sha256, size_bytes, created_at
		FROM factory_v2.turn_blob
		WHERE turn_id = $1
		ORDER BY name`, turnID)
	if err != nil {
		return Grant{}, nil, nil, err
	}
	defer rows.Close()
	blobs := []Blob{}
	for rows.Next() {
		var b Blob
		if err := rows.Scan(&b.TurnID, &b.Name, &b.S3Key, &b.SHA256, &b.SizeBytes, &b.CreatedAt); err != nil {
			return Grant{}, nil, nil, err
		}
		blobs = append(blobs, b)
	}
	if err := rows.Err(); err != nil {
		return Grant{}, nil, nil, err
	}

	var c Commit
	var raw []byte
	err = s.DB.QueryRowContext(ctx, `
		SELECT turn_id, manifest_sha256, manifest_json, committed_at
		FROM factory_v2.turn_commit
		WHERE turn_id = $1`, turnID).Scan(&c.TurnID, &c.ManifestSHA256, &raw, &c.CommittedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return g, blobs, nil, nil
	}
	if err != nil {
		return Grant{}, nil, nil, err
	}
	c.ManifestJSON = json.RawMessage(raw)
	return g, blobs, &c, nil
}

// LookupActorGrant finds the grant bound to (atespace, actorUID, actorName).
// Empty actorUID always fails closed with ErrNotFound.
func (s *Store) LookupActorGrant(ctx context.Context, atespace, actorUID, actorName string) (Grant, error) {
	if atespace == "" || actorUID == "" || actorName == "" {
		return Grant{}, ErrNotFound
	}
	g, err := scanGrant(s.DB.QueryRowContext(ctx, `
		SELECT `+grantColumns+`
		FROM factory_v2.turn_grant
		WHERE atespace = $1 AND actor_uid = $2 AND actor_name = $3`,
		atespace, actorUID, actorName))
	if errors.Is(err, sql.ErrNoRows) {
		return Grant{}, ErrNotFound
	}
	return g, err
}

// RecordProgress records a heartbeat/status update for an active grant and
// returns its abort generation.
func (s *Store) RecordProgress(ctx context.Context, turnID, status string) (int64, error) {
	var abortGeneration int64
	err := s.DB.QueryRowContext(ctx, `
		UPDATE factory_v2.turn_grant
		SET last_progress_at = now(),
		    last_progress_status = $2
		WHERE turn_id = $1
		  AND state = 'active'
		  AND revoked_at IS NULL
		  AND expires_at > now()
		RETURNING abort_generation`, turnID, status).Scan(&abortGeneration)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrGrantInactive
	}
	return abortGeneration, err
}

// GetBlob returns one recorded blob for (turnID, name).
func (s *Store) GetBlob(ctx context.Context, turnID, name string) (Blob, error) {
	var b Blob
	err := s.DB.QueryRowContext(ctx, `
		SELECT turn_id, name, s3_key, sha256, size_bytes, created_at
		FROM factory_v2.turn_blob
		WHERE turn_id = $1 AND name = $2`, turnID, name).
		Scan(&b.TurnID, &b.Name, &b.S3Key, &b.SHA256, &b.SizeBytes, &b.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Blob{}, ErrNotFound
	}
	return b, err
}

// PutInternalBlob enforces write-once control-plane blob storage per (turnID, name)
// across reserved, active, and committed grant states (e.g. frozen_pr_body.md or
// base.bundle written by author-apply). Identical (sha256, sizeBytes) retries
// return (blob, false, nil); mismatches return ErrConflict without overwriting S3.
func (s *Store) PutInternalBlob(ctx context.Context, turnID, name, s3Key, sha256Hex string, sizeBytes int64, upload func(context.Context) error) (Blob, bool, error) {
	existing, err := s.GetBlob(ctx, turnID, name)
	if err == nil {
		if existing.SHA256 == sha256Hex && existing.SizeBytes == sizeBytes {
			return existing, false, nil
		}
		return Blob{}, false, ErrConflict
	}
	if !errors.Is(err, ErrNotFound) {
		return Blob{}, false, err
	}

	var exists bool
	if err := s.DB.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM factory_v2.turn_grant WHERE turn_id = $1)`, turnID).Scan(&exists); err != nil {
		return Blob{}, false, err
	}
	if !exists {
		return Blob{}, false, ErrNotFound
	}

	if err := upload(ctx); err != nil {
		return Blob{}, false, err
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Blob{}, false, err
	}
	defer tx.Rollback() //nolint:errcheck

	var cur Blob
	err = tx.QueryRowContext(ctx, `
		SELECT turn_id, name, s3_key, sha256, size_bytes, created_at
		FROM factory_v2.turn_blob
		WHERE turn_id = $1 AND name = $2`, turnID, name).
		Scan(&cur.TurnID, &cur.Name, &cur.S3Key, &cur.SHA256, &cur.SizeBytes, &cur.CreatedAt)
	if err == nil {
		if cur.SHA256 == sha256Hex && cur.SizeBytes == sizeBytes {
			if err := tx.Commit(); err != nil {
				return Blob{}, false, err
			}
			return cur, false, nil
		}
		return Blob{}, false, ErrConflict
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Blob{}, false, err
	}

	var inserted Blob
	err = tx.QueryRowContext(ctx, `
		INSERT INTO factory_v2.turn_blob (turn_id, name, s3_key, sha256, size_bytes)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING turn_id, name, s3_key, sha256, size_bytes, created_at`,
		turnID, name, s3Key, sha256Hex, sizeBytes).
		Scan(&inserted.TurnID, &inserted.Name, &inserted.S3Key, &inserted.SHA256, &inserted.SizeBytes, &inserted.CreatedAt)
	if err != nil {
		return Blob{}, false, err
	}
	_, endsWake := wake.Prefix(name)
	if endsWake {
		if err := notifyTurn(ctx, tx, turnID); err != nil {
			return Blob{}, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Blob{}, false, err
	}
	if endsWake {
		s.Wakes.Publish(wake.TurnTopic(turnID))
	}
	return inserted, true, nil
}

// PutBlob enforces write-once blob storage per (turnID, name).
// Identical (turnID, name, sha256, sizeBytes) retries return (blob, false, nil);
// mismatches return ErrConflict without overwriting S3.
func (s *Store) PutBlob(ctx context.Context, turnID, name, s3Key, sha256Hex string, sizeBytes int64, upload func(context.Context) error) (Blob, bool, error) {
	// Fast check before uploading to S3.
	existing, err := s.GetBlob(ctx, turnID, name)
	if err == nil {
		if existing.SHA256 == sha256Hex && existing.SizeBytes == sizeBytes {
			return existing, false, nil
		}
		return Blob{}, false, ErrConflict
	}
	if !errors.Is(err, ErrNotFound) {
		return Blob{}, false, err
	}

	// Verify grant is active before writing to object storage.
	var state string
	var revoked sql.NullTime
	var expires time.Time
	err = s.DB.QueryRowContext(ctx, `
		SELECT state, revoked_at, expires_at
		FROM factory_v2.turn_grant
		WHERE turn_id = $1`, turnID).Scan(&state, &revoked, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return Blob{}, false, ErrNotFound
	}
	if err != nil {
		return Blob{}, false, err
	}
	if state == "committed" {
		return Blob{}, false, ErrConflict
	}
	if state != "active" || revoked.Valid || !expires.After(time.Now()) {
		return Blob{}, false, ErrGrantInactive
	}

	if err := upload(ctx); err != nil {
		return Blob{}, false, err
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Blob{}, false, err
	}
	defer tx.Rollback() //nolint:errcheck

	err = tx.QueryRowContext(ctx, `
		SELECT state, revoked_at, expires_at
		FROM factory_v2.turn_grant
		WHERE turn_id = $1
		FOR UPDATE`, turnID).Scan(&state, &revoked, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return Blob{}, false, ErrNotFound
	}
	if err != nil {
		return Blob{}, false, err
	}
	if state == "committed" {
		return Blob{}, false, ErrConflict
	}
	if state != "active" || revoked.Valid || !expires.After(time.Now()) {
		return Blob{}, false, ErrGrantInactive
	}

	var cur Blob
	err = tx.QueryRowContext(ctx, `
		SELECT turn_id, name, s3_key, sha256, size_bytes, created_at
		FROM factory_v2.turn_blob
		WHERE turn_id = $1 AND name = $2`, turnID, name).
		Scan(&cur.TurnID, &cur.Name, &cur.S3Key, &cur.SHA256, &cur.SizeBytes, &cur.CreatedAt)
	if err == nil {
		if cur.SHA256 == sha256Hex && cur.SizeBytes == sizeBytes {
			if err := tx.Commit(); err != nil {
				return Blob{}, false, err
			}
			return cur, false, nil
		}
		return Blob{}, false, ErrConflict
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Blob{}, false, err
	}

	var inserted Blob
	err = tx.QueryRowContext(ctx, `
		INSERT INTO factory_v2.turn_blob (turn_id, name, s3_key, sha256, size_bytes)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING turn_id, name, s3_key, sha256, size_bytes, created_at`,
		turnID, name, s3Key, sha256Hex, sizeBytes).
		Scan(&inserted.TurnID, &inserted.Name, &inserted.S3Key, &inserted.SHA256, &inserted.SizeBytes, &inserted.CreatedAt)
	if err != nil {
		return Blob{}, false, err
	}
	_, endsWake := wake.Prefix(name)
	if endsWake {
		if err := notifyTurn(ctx, tx, turnID); err != nil {
			return Blob{}, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Blob{}, false, err
	}
	if endsWake {
		s.Wakes.Publish(wake.TurnTopic(turnID))
	}
	return inserted, true, nil
}

// CommitTurn performs a single-winner commit for turnID in one DB transaction,
// verifying every manifest-referenced blob exists in turn_blob with matching
// SHA-256, uploading manifest.json to object storage, and marking the grant
// committed. Identical retries return (commit, false, nil); mismatches return
// ErrConflict.
func (s *Store) CommitTurn(ctx context.Context, turnID, manifestSHA256 string, manifestRaw []byte, requiredBlobs []ManifestBlobRef, upload func(context.Context) error) (Commit, bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Commit{}, false, err
	}
	defer tx.Rollback() //nolint:errcheck

	var state string
	var revoked sql.NullTime
	var expires time.Time
	err = tx.QueryRowContext(ctx, `
		SELECT state, revoked_at, expires_at
		FROM factory_v2.turn_grant
		WHERE turn_id = $1
		FOR UPDATE`, turnID).Scan(&state, &revoked, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return Commit{}, false, ErrNotFound
	}
	if err != nil {
		return Commit{}, false, err
	}

	// Single-winner check: if already committed, compare manifest digest.
	var existing Commit
	var existingRaw []byte
	err = tx.QueryRowContext(ctx, `
		SELECT turn_id, manifest_sha256, manifest_json, committed_at
		FROM factory_v2.turn_commit
		WHERE turn_id = $1`, turnID).Scan(&existing.TurnID, &existing.ManifestSHA256, &existingRaw, &existing.CommittedAt)
	if err == nil {
		existing.ManifestJSON = json.RawMessage(existingRaw)
		if existing.ManifestSHA256 == manifestSHA256 {
			if err := tx.Commit(); err != nil {
				return Commit{}, false, err
			}
			return existing, false, nil
		}
		return Commit{}, false, ErrConflict
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Commit{}, false, err
	}

	if state != "active" || revoked.Valid || !expires.After(time.Now()) {
		return Commit{}, false, ErrGrantInactive
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT name, sha256, size_bytes
		FROM factory_v2.turn_blob
		WHERE turn_id = $1`, turnID)
	if err != nil {
		return Commit{}, false, err
	}
	recorded := make(map[string]Blob)
	for rows.Next() {
		var b Blob
		if err := rows.Scan(&b.Name, &b.SHA256, &b.SizeBytes); err != nil {
			rows.Close()
			return Commit{}, false, err
		}
		recorded[b.Name] = b
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return Commit{}, false, err
	}
	rows.Close()

	for _, ref := range requiredBlobs {
		b, ok := recorded[ref.Name]
		if !ok {
			return Commit{}, false, fmt.Errorf("%w: %s", ErrMissingBlob, ref.Name)
		}
		if !strings.EqualFold(b.SHA256, ref.SHA256) {
			return Commit{}, false, fmt.Errorf("%w: blob %s sha256 mismatch", ErrConflict, ref.Name)
		}
		if ref.SizeBytes > 0 && b.SizeBytes != ref.SizeBytes {
			return Commit{}, false, fmt.Errorf("%w: blob %s size mismatch", ErrConflict, ref.Name)
		}
	}

	if err := upload(ctx); err != nil {
		return Commit{}, false, err
	}

	var committed Commit
	var outRaw []byte
	err = tx.QueryRowContext(ctx, `
		INSERT INTO factory_v2.turn_commit (turn_id, manifest_sha256, manifest_json)
		VALUES ($1, $2, $3::jsonb)
		RETURNING turn_id, manifest_sha256, manifest_json, committed_at`,
		turnID, manifestSHA256, string(manifestRaw)).
		Scan(&committed.TurnID, &committed.ManifestSHA256, &outRaw, &committed.CommittedAt)
	if err != nil {
		return Commit{}, false, err
	}
	committed.ManifestJSON = json.RawMessage(outRaw)

	if _, err := tx.ExecContext(ctx, `
		UPDATE factory_v2.turn_grant
		SET state = 'committed'
		WHERE turn_id = $1`, turnID); err != nil {
		return Commit{}, false, err
	}
	if err := notifyTurn(ctx, tx, turnID); err != nil {
		return Commit{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Commit{}, false, err
	}
	s.Wakes.Publish(wake.TurnTopic(turnID))
	return committed, true, nil
}

// PendingDemandByPool returns the count of unexpired, unrevoked grants waiting
// for placement (reserved, or active before the actor reports its first
// progress heartbeat after the activation or a later request) grouped by (pool_namespace, pool_name) for HPA
// source="pending" metrics.
func (s *Store) PendingDemandByPool(ctx context.Context) (map[PoolKey]int64, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT pool_namespace, pool_name, count(*)
		FROM factory_v2.turn_grant
		WHERE (state = 'reserved' OR (state = 'active' AND last_progress_at IS NULL))
		  AND revoked_at IS NULL
		  AND expires_at > now()
		GROUP BY pool_namespace, pool_name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[PoolKey]int64)
	for rows.Next() {
		var key PoolKey
		var count int64
		if err := rows.Scan(&key.PoolNamespace, &key.PoolName, &count); err != nil {
			return nil, err
		}
		out[key] = count
	}
	return out, rows.Err()
}

// GrantSummary is the compact grant record used by SweepOrphanActors to
// verify live actor ownership without reading Substrate Postgres, by
// t3-ate-bridge to find the turn of an actor, and by author-apply to find the
// active turn of a workflow.
type GrantSummary struct {
	TurnID     string `json:"turn_id"`
	WorkflowID string `json:"workflow_id"`
	Atespace   string `json:"atespace"`
	ActorName  string `json:"actor_name"`
	ActorUID   string `json:"actor_uid,omitempty"`
	Generation int64  `json:"generation"`
	State      string `json:"state"`
}

// ListGrants returns the unexpired, unrevoked reserved/active grants of
// atespace. With an actorName it returns the grant of that actor in any state,
// because the actor of a committed turn can be deleted already. With a
// workflowID it returns only the grants of that workflow.
func (s *Store) ListGrants(ctx context.Context, atespace, actorName, workflowID string) ([]GrantSummary, error) {
	atespace = strings.TrimSpace(atespace)
	if atespace == "" {
		return nil, fmt.Errorf("%w: atespace is required", ErrInvalidInput)
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT turn_id, workflow_id, atespace, actor_name, COALESCE(actor_uid, ''), generation, state
		FROM factory_v2.turn_grant
		WHERE atespace = $1
		  AND (actor_name = $2
		       OR ($2 = ''
		           AND state IN ('reserved', 'active')
		           AND revoked_at IS NULL
		           AND expires_at > now()))
		  AND ($3 = '' OR workflow_id = $3)
		ORDER BY created_at DESC
		LIMIT 500`, atespace, strings.TrimSpace(actorName), strings.TrimSpace(workflowID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]GrantSummary, 0)
	for rows.Next() {
		var g GrantSummary
		if err := rows.Scan(&g.TurnID, &g.WorkflowID, &g.Atespace, &g.ActorName, &g.ActorUID, &g.Generation, &g.State); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}
