package homemanager

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// The keys of the advisory locks: one for migrations and one for writers.
const (
	migrationLock = 0x686f6d65_0001
	writeLock     = 0x686f6d65_0002
)

type pgStore struct{ pool *pgxpool.Pool }

// OpenPostgres prepares the pool. It does not wait for the database.
func OpenPostgres(ctx context.Context, dsn string) (*pgStore, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse DATABASE_URL: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &pgStore{pool}, nil
}

func (s *pgStore) Close() { s.pool.Close() }

func (s *pgStore) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Migrate applies the files that this database does not have, in one
// transaction. The lock makes a second replica wait and then find nothing to do.
func (s *pgStore) Migrate(ctx context.Context) error {
	names, err := fs.Glob(migrationFiles, "migrations/*.sql")
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1)", int64(migrationLock)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			create schema if not exists home;
			create table if not exists home.schema_migrations (
				name text primary key,
				applied_at timestamptz not null default now()
			)`); err != nil {
			return err
		}
		for _, name := range names {
			var applied bool
			if err := tx.QueryRow(ctx,
				"select exists (select 1 from home.schema_migrations where name = $1)", name).Scan(&applied); err != nil {
				return err
			}
			if applied {
				continue
			}
			sql, err := migrationFiles.ReadFile(name)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			if _, err := tx.Exec(ctx, "insert into home.schema_migrations (name) values ($1)", name); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *pgStore) Read(ctx context.Context, fn func(Tx) error) error {
	return pgx.BeginTxFunc(ctx, s.pool,
		pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
		func(tx pgx.Tx) error { return fn(pgTx{tx}) })
}

func (s *pgStore) Write(ctx context.Context, fn func(Tx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1)", int64(writeLock)); err != nil {
			return err
		}
		return fn(pgTx{tx})
	})
}

type pgTx struct{ tx pgx.Tx }

func (t pgTx) exec(ctx context.Context, sql string, args ...any) error {
	_, err := t.tx.Exec(ctx, sql, args...)
	return err
}

// collect runs a query and scans each row.
func collect[T any](ctx context.Context, t pgTx, scan func(pgx.Row) (T, error), sql string, args ...any) ([]T, error) {
	rows, err := t.tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (T, error) { return scan(row) })
	if out == nil {
		out = []T{}
	}
	return out, err
}

func one[T any](what string, row T, err error) (T, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return row, notFound(what)
	}
	return row, err
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	return ptr(t.UTC())
}

const areaColumns = "id::text, name, sort_order, created_at"

func scanArea(row pgx.Row) (Area, error) {
	var a Area
	err := row.Scan(&a.ID, &a.Name, &a.SortOrder, &a.CreatedAt)
	a.CreatedAt = a.CreatedAt.UTC()
	return a, err
}

func (t pgTx) Areas(ctx context.Context) ([]Area, error) {
	return collect(ctx, t, scanArea, "select "+areaColumns+" from home.areas order by sort_order, name")
}

func (t pgTx) Area(ctx context.Context, id string) (Area, error) {
	a, err := scanArea(t.tx.QueryRow(ctx, "select "+areaColumns+" from home.areas where id = $1::text::uuid", id))
	return one("area", a, err)
}

func (t pgTx) PutArea(ctx context.Context, a Area) error {
	return t.exec(ctx, `
		insert into home.areas (id, name, sort_order, created_at)
		values ($1::text::uuid, $2, $3, $4)
		on conflict (id) do update set name = excluded.name, sort_order = excluded.sort_order`,
		a.ID, a.Name, a.SortOrder, a.CreatedAt)
}

func (t pgTx) DeleteArea(ctx context.Context, id string) error {
	return t.exec(ctx, "delete from home.areas where id = $1::text::uuid", id)
}

const taskColumns = `id::text, title, description, area_id::text, status, owner, execution_mode,
	urgency, impact, effort_minutes, cost_min_pence, cost_max_pence, actual_cost_pence,
	due_date::text, target_date::text, remind_at, recurrence_days, blocked_by_id::text,
	spawned_task_id::text, completed_at, created_by, updated_by, created_at, updated_at`

func scanTask(row pgx.Row) (Task, error) {
	var t Task
	err := row.Scan(&t.ID, &t.Title, &t.Description, &t.AreaID, &t.Status, &t.Owner, &t.ExecutionMode,
		&t.Urgency, &t.Impact, &t.EffortMinutes, &t.CostMinPence, &t.CostMaxPence, &t.ActualCostPence,
		&t.DueDate, &t.TargetDate, &t.RemindAt, &t.RecurrenceDays, &t.BlockedByID,
		&t.SpawnedTaskID, &t.CompletedAt, &t.CreatedBy, &t.UpdatedBy, &t.CreatedAt, &t.UpdatedAt)
	t.RemindAt, t.CompletedAt = utc(t.RemindAt), utc(t.CompletedAt)
	t.CreatedAt, t.UpdatedAt = t.CreatedAt.UTC(), t.UpdatedAt.UTC()
	return t, err
}

func (t pgTx) Tasks(ctx context.Context) ([]Task, error) {
	return collect(ctx, t, scanTask, "select "+taskColumns+" from home.tasks order by created_at, id")
}

func (t pgTx) Task(ctx context.Context, id string) (Task, error) {
	task, err := scanTask(t.tx.QueryRow(ctx, "select "+taskColumns+" from home.tasks where id = $1::text::uuid", id))
	return one("task", task, err)
}

func (t pgTx) PutTask(ctx context.Context, k Task) error {
	return t.exec(ctx, `
		insert into home.tasks (
			id, title, description, area_id, status, owner, execution_mode,
			urgency, impact, effort_minutes, cost_min_pence, cost_max_pence, actual_cost_pence,
			due_date, target_date, remind_at, recurrence_days, blocked_by_id,
			spawned_task_id, completed_at, created_by, updated_by, created_at, updated_at)
		values ($1::text::uuid, $2, $3, $4::text::uuid, $5, $6, $7, $8, $9, $10, $11, $12, $13,
			$14::text::date, $15::text::date, $16, $17, $18::text::uuid,
			$19::text::uuid, $20, $21, $22, $23, $24)
		on conflict (id) do update set
			title = excluded.title, description = excluded.description, area_id = excluded.area_id,
			status = excluded.status, owner = excluded.owner, execution_mode = excluded.execution_mode,
			urgency = excluded.urgency, impact = excluded.impact, effort_minutes = excluded.effort_minutes,
			cost_min_pence = excluded.cost_min_pence, cost_max_pence = excluded.cost_max_pence,
			actual_cost_pence = excluded.actual_cost_pence, due_date = excluded.due_date,
			target_date = excluded.target_date, remind_at = excluded.remind_at,
			recurrence_days = excluded.recurrence_days, blocked_by_id = excluded.blocked_by_id,
			spawned_task_id = excluded.spawned_task_id, completed_at = excluded.completed_at, updated_by = excluded.updated_by,
			updated_at = excluded.updated_at`,
		k.ID, k.Title, k.Description, k.AreaID, k.Status, k.Owner, k.ExecutionMode,
		k.Urgency, k.Impact, k.EffortMinutes, k.CostMinPence, k.CostMaxPence, k.ActualCostPence,
		k.DueDate, k.TargetDate, k.RemindAt, k.RecurrenceDays, k.BlockedByID,
		k.SpawnedTaskID, k.CompletedAt, k.CreatedBy, k.UpdatedBy, k.CreatedAt, k.UpdatedAt)
}

func (t pgTx) DeleteTask(ctx context.Context, id string) error {
	return t.exec(ctx, "delete from home.tasks where id = $1::text::uuid", id)
}

func (t pgTx) AddActivity(ctx context.Context, a Activity) error {
	return t.exec(ctx, `
		insert into home.activity_log (id, batch_id, actor_sub, actor_name, action, entity_type,
			entity_id, summary, before_json, after_json, created_at)
		values ($1::text::uuid, $2::text::uuid, $3, $4, $5, $6, $7::text::uuid, $8,
			$9::text::jsonb, $10::text::jsonb, $11)`,
		a.ID, a.BatchID, a.ActorSub, a.ActorName, a.Action, a.EntityType, a.EntityID, a.Summary,
		jsonText(a.Before), jsonText(a.After), a.CreatedAt)
}

func jsonText(raw json.RawMessage) *string {
	if raw == nil {
		return nil
	}
	return ptr(string(raw))
}

func scanActivity(row pgx.Row) (Activity, error) {
	var a Activity
	var before, after *string
	err := row.Scan(&a.ID, &a.BatchID, &a.ActorSub, &a.ActorName, &a.Action, &a.EntityType,
		&a.EntityID, &a.Summary, &before, &after, &a.UndoneAt, &a.CreatedAt)
	if before != nil {
		a.Before = json.RawMessage(*before)
	}
	if after != nil {
		a.After = json.RawMessage(*after)
	}
	a.UndoneAt, a.CreatedAt = utc(a.UndoneAt), a.CreatedAt.UTC()
	return a, err
}

func (t pgTx) Activities(ctx context.Context, f ActivityFilter) ([]Activity, error) {
	var limit *int
	if f.Limit > 0 {
		limit = &f.Limit
	}
	return collect(ctx, t, scanActivity, `
		select id::text, batch_id::text, actor_sub, actor_name, action, entity_type,
			entity_id::text, summary, before_json::text, after_json::text, undone_at, created_at
		from home.activity_log
		where ($1::text = '' or id::text = $1)
			and ($2::text[] is null or batch_id = any($2::text[]::uuid[]))
		order by created_at desc, id desc
		limit $3`, f.ID, f.BatchIDs, limit)
}

func (t pgTx) MarkUndone(ctx context.Context, id string, at time.Time) error {
	return t.exec(ctx, "update home.activity_log set undone_at = $2 where id = $1::text::uuid", id, at)
}

func (t pgTx) Setting(ctx context.Context, key string) (string, error) {
	var value string
	err := t.tx.QueryRow(ctx, "select value from home.settings where key = $1", key).Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return value, err
}

func (t pgTx) PutSetting(ctx context.Context, key, value string) error {
	return t.exec(ctx, `insert into home.settings (key, value) values ($1, $2)
		on conflict (key) do update set value = excluded.value`, key, value)
}

func (t pgTx) AddChatMessage(ctx context.Context, m ChatMessage) error {
	calls, err := json.Marshal(m.ToolCalls)
	if err != nil {
		return err
	}
	return t.exec(ctx, `
		insert into home.chat_messages (id, thread_id, role, author_sub, author_name, content,
			tool_calls_json, batch_id, model, created_at)
		values ($1::text::uuid, $2::text::uuid, $3, $4, $5, $6, $7::text::jsonb, $8::text::uuid, $9, $10)`,
		m.ID, m.ThreadID, m.Role, m.AuthorSub, m.AuthorName, m.Content, string(calls), m.BatchID, m.Model, m.CreatedAt)
}

func scanChatMessage(row pgx.Row) (ChatMessage, error) {
	var m ChatMessage
	var calls string
	if err := row.Scan(&m.ID, &m.ThreadID, &m.Role, &m.AuthorSub, &m.AuthorName, &m.Content,
		&calls, &m.BatchID, &m.Model, &m.CreatedAt); err != nil {
		return m, err
	}
	m.CreatedAt = m.CreatedAt.UTC()
	return m, json.Unmarshal([]byte(calls), &m.ToolCalls)
}

func (t pgTx) ChatMessages(ctx context.Context, threadID string, limit int) ([]ChatMessage, error) {
	return collect(ctx, t, scanChatMessage, `
		select id::text, thread_id::text, role, author_sub, author_name, content,
			tool_calls_json::text, batch_id::text, model, created_at
		from (select * from home.chat_messages where thread_id = $1::text::uuid
			order by created_at desc limit $2) as newest
		order by created_at`, threadID, limit)
}

func (t pgTx) AddCalendarToken(ctx context.Context, k CalendarToken) error {
	return t.exec(ctx, `
		insert into home.calendar_tokens (id, label, token_hash, created_by, created_at)
		values ($1::text::uuid, $2, $3, $4, $5)`, k.ID, k.Label, k.Hash, k.CreatedBy, k.CreatedAt)
}

func (t pgTx) CalendarTokens(ctx context.Context) ([]CalendarToken, error) {
	return collect(ctx, t, func(row pgx.Row) (CalendarToken, error) {
		var k CalendarToken
		err := row.Scan(&k.ID, &k.Label, &k.CreatedBy, &k.CreatedAt)
		k.CreatedAt = k.CreatedAt.UTC()
		return k, err
	}, "select id::text, label, created_by, created_at from home.calendar_tokens where revoked_at is null order by created_at")
}

func (t pgTx) RevokeCalendarToken(ctx context.Context, id string, at time.Time) error {
	tag, err := t.tx.Exec(ctx,
		"update home.calendar_tokens set revoked_at = $2 where id = $1::text::uuid and revoked_at is null", id, at)
	if err == nil && tag.RowsAffected() == 0 {
		return notFound("calendar link")
	}
	return err
}

func (t pgTx) CalendarTokenActive(ctx context.Context, hash string) (bool, error) {
	var active bool
	err := t.tx.QueryRow(ctx,
		"select exists (select 1 from home.calendar_tokens where token_hash = $1 and revoked_at is null)", hash).Scan(&active)
	return active, err
}
