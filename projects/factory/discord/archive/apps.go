package archive

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"
)

// Bosun apps (HOME-2798). The bridge writes one row for each live app that a
// member asked Bosun to make (discord/apps.go). A row is active until its app is
// deleted. It says who may change the app, so it holds the channel of the turn
// that made it.
//
// Only the bridge (owner) sees the table: the reader login, the connector's login
// and the per-server history_sql logins get no grant on it.

// AppSchema creates the table. Each statement is safe to run again.
const AppSchema = `
CREATE TABLE IF NOT EXISTS bosun_app (
	id         bigserial PRIMARY KEY,
	route_id   text NOT NULL UNIQUE,
	hostname   text NOT NULL,
	actor_name text NOT NULL UNIQUE,
	actor_uid  text NOT NULL,
	guild_id   bigint NOT NULL,
	channel_id bigint NOT NULL,
	private    boolean NOT NULL,
	creator_id bigint NOT NULL,
	title      text NOT NULL,
	created_at timestamptz NOT NULL DEFAULT now(),
	updated_at timestamptz NOT NULL DEFAULT now(),
	deleted_at timestamptz
);
CREATE INDEX IF NOT EXISTS bosun_app_active ON bosun_app (guild_id, updated_at DESC)
	WHERE deleted_at IS NULL;
`

var (
	// ErrAppLimit is a server that has no room for another active app.
	ErrAppLimit = errors.New("archive: too many active apps")
	// ErrAppNotFound is an app that the server does not have, or had before its
	// delete. It is an ErrNotFound.
	ErrAppNotFound = fmt.Errorf("%w: no active app with this route", ErrNotFound)
)

// AppRecord is one app. The Discord IDs are snowflakes as decimal text. ID and
// the times come from the database.
type AppRecord struct {
	ID                            int64
	RouteID, Hostname             string
	ActorName, ActorUID           string
	GuildID, ChannelID, CreatorID string
	// Private is an app of a channel that not every member can read. It never
	// changes, so an update cannot open the app to more people.
	Private              bool
	Title                string
	CreatedAt, UpdatedAt time.Time
}

const appColumns = `id, route_id, hostname, actor_name, actor_uid, guild_id::text, channel_id::text,
	private, creator_id::text, title, created_at, updated_at`

func scanApp(row interface{ Scan(...any) error }) (AppRecord, error) {
	var a AppRecord
	err := row.Scan(&a.ID, &a.RouteID, &a.Hostname, &a.ActorName, &a.ActorUID, &a.GuildID, &a.ChannelID,
		&a.Private, &a.CreatorID, &a.Title, &a.CreatedAt, &a.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return AppRecord{}, ErrAppNotFound
	}
	if err != nil {
		return AppRecord{}, err
	}
	a.CreatedAt, a.UpdatedAt = a.CreatedAt.UTC(), a.UpdatedAt.UTC()
	return a, nil
}

const countActiveApps = `SELECT count(*) FROM bosun_app WHERE guild_id = $1::bigint AND deleted_at IS NULL`

// CountActiveApps counts the active apps of a server. It takes no lock, so only
// CreateApp decides about the limit.
func (s *Store) CountActiveApps(ctx context.Context, guildID string) (n int, err error) {
	err = s.DB.QueryRowContext(ctx, countActiveApps, guildID).Scan(&n)
	return n, err
}

// CreateApp stores a and returns it with its ID and times, or ErrAppLimit when
// its server has maxPerGuild active apps. A lock for each server keeps two calls
// at once from passing the limit together.
// invariant: HOME-2798-2
func (s *Store) CreateApp(ctx context.Context, a AppRecord, maxPerGuild int) (AppRecord, error) {
	if !snowflake(a.GuildID) || !snowflake(a.ChannelID) || !snowflake(a.CreatorID) {
		return AppRecord{}, errors.New("archive: an app needs a server, a channel and a creator")
	}
	if a.RouteID == "" || a.Hostname == "" || a.ActorName == "" || a.ActorUID == "" || a.Title == "" {
		return AppRecord{}, errors.New("archive: an app needs a route, an actor and a title")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return AppRecord{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "bosun_app:"+a.GuildID); err != nil {
		return AppRecord{}, err
	}
	var active int
	if err := tx.QueryRowContext(ctx, countActiveApps, a.GuildID).Scan(&active); err != nil {
		return AppRecord{}, err
	}
	if active >= maxPerGuild {
		return AppRecord{}, ErrAppLimit
	}
	stored, err := scanApp(tx.QueryRowContext(ctx, `
INSERT INTO bosun_app (route_id, hostname, actor_name, actor_uid, guild_id, channel_id, private, creator_id, title)
VALUES ($1, $2, $3, $4, $5::bigint, $6::bigint, $7, $8::bigint, $9)
RETURNING `+appColumns,
		a.RouteID, a.Hostname, a.ActorName, a.ActorUID, a.GuildID, a.ChannelID, a.Private, a.CreatorID, a.Title))
	if err != nil {
		return AppRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return AppRecord{}, err
	}
	return stored, nil
}

// GetActiveApp returns an active app of a server, or ErrAppNotFound. The caller
// checks its channel.
func (s *Store) GetActiveApp(ctx context.Context, guildID, routeID string) (AppRecord, error) {
	return scanApp(s.DB.QueryRowContext(ctx, `
SELECT `+appColumns+` FROM bosun_app
WHERE guild_id = $1::bigint AND route_id = $2 AND deleted_at IS NULL`, guildID, routeID))
}

// ListActiveApps returns the active apps of a server that were made in the
// allowed channels, the last changed one first.
// invariant: HOME-2798-2
func (s *Store) ListActiveApps(ctx context.Context, guildID string, allowedChannels []string) ([]AppRecord, error) {
	if len(allowedChannels) == 0 {
		return nil, nil
	}
	rows, err := s.DB.QueryContext(ctx, `
SELECT `+appColumns+` FROM bosun_app
WHERE guild_id = $1::bigint AND channel_id = ANY ($2::bigint[]) AND deleted_at IS NULL
ORDER BY updated_at DESC, id DESC`, guildID, pq.Array(allowedChannels))
	return scanApps(rows, err)
}

// ListAllActiveApps returns the active apps of a server, the last changed one
// first, also those of private and deleted channels. The caller decides who may
// see them.
// invariant: HOME-2798-2
func (s *Store) ListAllActiveApps(ctx context.Context, guildID string) ([]AppRecord, error) {
	rows, err := s.DB.QueryContext(ctx, `
SELECT `+appColumns+` FROM bosun_app
WHERE guild_id = $1::bigint AND deleted_at IS NULL
ORDER BY updated_at DESC, id DESC`, guildID)
	return scanApps(rows, err)
}

func scanApps(rows *sql.Rows, err error) ([]AppRecord, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AppRecord
	for rows.Next() {
		a, err := scanApp(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// TouchApp records a change of an active app, and its new title unless title is
// empty. It returns ErrAppNotFound when the app was deleted meanwhile.
func (s *Store) TouchApp(ctx context.Context, guildID, routeID, title string) (AppRecord, error) {
	return scanApp(s.DB.QueryRowContext(ctx, `
UPDATE bosun_app SET updated_at = now(), title = COALESCE(NULLIF($3, ''), title)
WHERE guild_id = $1::bigint AND route_id = $2 AND deleted_at IS NULL
RETURNING `+appColumns, guildID, routeID, title))
}

// MarkAppDeleted ends an active app, or returns ErrAppNotFound.
func (s *Store) MarkAppDeleted(ctx context.Context, guildID, routeID string) error {
	res, err := s.DB.ExecContext(ctx, `
UPDATE bosun_app SET deleted_at = now()
WHERE guild_id = $1::bigint AND route_id = $2 AND deleted_at IS NULL`, guildID, routeID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		err = ErrAppNotFound
	}
	return err
}

// migrateApps applies AppSchema.
func migrateApps(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, AppSchema); err != nil {
		return fmt.Errorf("app schema: %w", err)
	}
	return nil
}
