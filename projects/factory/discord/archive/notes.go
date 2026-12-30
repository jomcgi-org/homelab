package archive

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Notes (HOME-2799). A member asks Bosun to keep a short text under a name
// (discord/note_tools.go). A note has one of two scopes, which never mix:
//
//	open     private = false    one set for the server, whatever channel wrote it
//	private  private = true     one set for each channel that not every member reads
//
// Each scope has its own unique index, its own limit and its own lock. So a name
// or a full set in a private channel never shows in an open one. A delete removes
// the row, so no text of a deleted note stays.
//
// lower() of the database compares names. The database has the C locale, so only
// A to Z match their small letters: "Plan" is "plan", but "ÉTÉ" is not "été".
//
// Only the bridge (owner) sees the table: the reader login, the connector's login
// and the per-server history_sql logins get no grant on it.

// NoteSchema creates the table. Each statement is safe to run again.
// invariant: HOME-2799-8
const NoteSchema = `
CREATE TABLE IF NOT EXISTS discord_note (
	id         bigserial PRIMARY KEY,
	guild_id   bigint NOT NULL,
	channel_id bigint NOT NULL,
	private    boolean NOT NULL,
	name       text NOT NULL,
	body       text NOT NULL,
	creator_id bigint NOT NULL,
	updated_by bigint NOT NULL,
	created_at timestamptz NOT NULL DEFAULT now(),
	updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS discord_note_open_name ON discord_note (guild_id, lower(name))
	WHERE NOT private;
CREATE UNIQUE INDEX IF NOT EXISTS discord_note_private_name ON discord_note (guild_id, channel_id, lower(name))
	WHERE private;
CREATE INDEX IF NOT EXISTS discord_note_updated ON discord_note (guild_id, updated_at DESC);
`

// The scopes that GetNote takes. An empty scope takes the note of the channel
// first, and then that of the server.
const (
	NoteScopeServer  = "server"
	NoteScopeChannel = "channel"
)

var (
	// ErrNoteLimit is a scope that has no room for another note.
	ErrNoteLimit = errors.New("archive: too many notes")
	// ErrNoteForbidden is a delete by a member who did not create the note.
	ErrNoteForbidden = errors.New("archive: only the creator deletes a note")
	// ErrNoteNotFound is a note that the caller's scope does not have. It is an
	// ErrNotFound.
	ErrNoteNotFound = fmt.Errorf("%w: no note with this name", ErrNotFound)
)

// NoteRecord is one note. The Discord IDs are snowflakes as decimal text. ID and
// the times come from the database.
type NoteRecord struct {
	ID                 int64
	GuildID, ChannelID string
	// Private is a note of a channel that not every member can read. It never
	// changes, so a private note stays private when its channel opens.
	Private              bool
	Name, Body           string
	CreatorID, UpdatedBy string
	CreatedAt, UpdatedAt time.Time
}

// NoteSummary is a note without its body.
type NoteSummary struct {
	Name                 string
	Private              bool
	CreatorID, UpdatedBy string
	UpdatedAt            time.Time
	// Bytes is the size of the body.
	Bytes int
}

const noteColumns = `id, guild_id::text, channel_id::text, private, name, body,
	creator_id::text, updated_by::text, created_at, updated_at`

// noteInScope matches the notes of exactly one scope. Its arguments are
// the server, whether the scope is private, and the channel, which counts only
// for a private one.
// invariant: HOME-2799-8
const noteInScope = `guild_id = $1::bigint AND private = $2::boolean
	AND (NOT $2::boolean OR channel_id = $3::bigint)`

func scanNote(row interface{ Scan(...any) error }) (NoteRecord, error) {
	var n NoteRecord
	err := row.Scan(&n.ID, &n.GuildID, &n.ChannelID, &n.Private, &n.Name, &n.Body,
		&n.CreatorID, &n.UpdatedBy, &n.CreatedAt, &n.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return NoteRecord{}, ErrNoteNotFound
	}
	if err != nil {
		return NoteRecord{}, err
	}
	n.CreatedAt, n.UpdatedAt = n.CreatedAt.UTC(), n.UpdatedAt.UTC()
	return n, nil
}

func checkNotePlace(guildID, channelID string) error {
	if !snowflake(guildID) || !snowflake(channelID) {
		return errors.New("archive: a note needs a server and a channel")
	}
	return nil
}

var errNoteName = errors.New("archive: a note needs a name")

// noteLock names the lock of the scope of n.
func noteLock(n NoteRecord) string {
	if n.Private {
		return "discord_note:private:" + n.GuildID + ":" + n.ChannelID
	}
	return "discord_note:open:" + n.GuildID
}

// SetNote stores n in its own scope and reports whether it is new. A note with the
// same name there gets the new name, body and UpdatedBy, and keeps its creator,
// channel and CreatedAt. A new note gives ErrNoteLimit when the scope has maxNotes
// notes. A lock for each scope keeps two calls at once from
// passing the limit together.
// invariant: HOME-2799-8
func (s *Store) SetNote(ctx context.Context, n NoteRecord, maxNotes int) (saved NoteRecord, created bool, err error) {
	if err := checkNotePlace(n.GuildID, n.ChannelID); err != nil {
		return NoteRecord{}, false, err
	}
	if !snowflake(n.CreatorID) || !snowflake(n.UpdatedBy) {
		return NoteRecord{}, false, errors.New("archive: a note needs a creator and an author of its change")
	}
	if n.Name == "" || n.Body == "" {
		return NoteRecord{}, false, errors.New("archive: a note needs a name and a body")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return NoteRecord{}, false, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, noteLock(n)); err != nil {
		return NoteRecord{}, false, err
	}
	saved, err = scanNote(tx.QueryRowContext(ctx, `
UPDATE discord_note SET name = $4, body = $5, updated_by = $6::bigint, updated_at = now()
WHERE `+noteInScope+` AND lower(name) = lower($4)
RETURNING `+noteColumns, n.GuildID, n.Private, n.ChannelID, n.Name, n.Body, n.UpdatedBy))
	if errors.Is(err, ErrNoteNotFound) {
		created = true
		saved, err = createNote(ctx, tx, n, maxNotes)
	}
	if err != nil {
		return NoteRecord{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return NoteRecord{}, false, err
	}
	return saved, created, nil
}

// createNote adds n when its scope has room. The caller holds the lock.
func createNote(ctx context.Context, tx *sql.Tx, n NoteRecord, maxNotes int) (NoteRecord, error) {
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM discord_note WHERE `+noteInScope,
		n.GuildID, n.Private, n.ChannelID).Scan(&count); err != nil {
		return NoteRecord{}, err
	}
	if count >= maxNotes {
		return NoteRecord{}, ErrNoteLimit
	}
	return scanNote(tx.QueryRowContext(ctx, `
INSERT INTO discord_note (guild_id, private, channel_id, name, body, creator_id, updated_by)
VALUES ($1::bigint, $2, $3::bigint, $4, $5, $6::bigint, $7::bigint)
RETURNING `+noteColumns, n.GuildID, n.Private, n.ChannelID, n.Name, n.Body, n.CreatorID, n.UpdatedBy))
}

// GetNote returns a note by its name, in any case of A to Z, or ErrNoteNotFound.
// private says that the caller is in a private channel now. A caller in an open
// channel reads only open notes, so the notes of a private channel that opened
// stay hidden. A private caller also reads the notes of its own channel.
// invariant: HOME-2799-8
func (s *Store) GetNote(ctx context.Context, guildID, channelID string, private bool, name, scope string) (NoteRecord, error) {
	if err := checkNotePlace(guildID, channelID); err != nil {
		return NoteRecord{}, err
	}
	if name == "" {
		return NoteRecord{}, errNoteName
	}
	var scopes []bool // Whether each scope to read is private, in order.
	switch scope {
	case "":
		scopes = []bool{true, false}
	case NoteScopeChannel:
		scopes = []bool{true}
	case NoteScopeServer:
		scopes = []bool{false}
	default:
		return NoteRecord{}, errors.New("archive: unknown scope of a note")
	}
	for _, own := range scopes {
		if own && !private {
			continue
		}
		n, err := scanNote(s.DB.QueryRowContext(ctx, `
SELECT `+noteColumns+` FROM discord_note
WHERE `+noteInScope+` AND lower(name) = lower($4)`, guildID, own, channelID, name))
		if !errors.Is(err, ErrNoteNotFound) {
			return n, err
		}
	}
	return NoteRecord{}, ErrNoteNotFound
}

// ListNotes returns the notes that a caller can read, the last changed one
// first and without their bodies: the open ones of the server and, for a private
// caller, those of its own channel.
// invariant: HOME-2799-8
func (s *Store) ListNotes(ctx context.Context, guildID, channelID string, private bool) ([]NoteSummary, error) {
	if err := checkNotePlace(guildID, channelID); err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `
SELECT name, private, creator_id::text, updated_by::text, updated_at, octet_length(body) FROM discord_note
WHERE guild_id = $1::bigint AND (NOT private OR ($2::boolean AND channel_id = $3::bigint))
ORDER BY updated_at DESC, id DESC`, guildID, private, channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NoteSummary
	for rows.Next() {
		var n NoteSummary
		if err := rows.Scan(&n.Name, &n.Private, &n.CreatorID, &n.UpdatedBy, &n.UpdatedAt, &n.Bytes); err != nil {
			return nil, err
		}
		n.UpdatedAt = n.UpdatedAt.UTC()
		out = append(out, n)
	}
	return out, rows.Err()
}

// DeleteNote removes a note of the caller's own scope and returns it. A
// private caller never deletes an open note, and an open one never a private note:
// both give ErrNoteNotFound. Only the creator or the operator may delete, and
// anyone else gets ErrNoteForbidden.
// invariant: HOME-2799-8
func (s *Store) DeleteNote(ctx context.Context, guildID, channelID string, private bool, name, actorID string, operator bool) (NoteRecord, error) {
	if err := checkNotePlace(guildID, channelID); err != nil {
		return NoteRecord{}, err
	}
	if name == "" {
		return NoteRecord{}, errNoteName
	}
	if !snowflake(actorID) {
		return NoteRecord{}, errors.New("archive: the delete of a note needs an actor")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return NoteRecord{}, err
	}
	defer func() { _ = tx.Rollback() }()
	n, err := scanNote(tx.QueryRowContext(ctx, `
SELECT `+noteColumns+` FROM discord_note
WHERE `+noteInScope+` AND lower(name) = lower($4) FOR UPDATE`, guildID, private, channelID, name))
	if err != nil {
		return NoteRecord{}, err
	}
	if n.CreatorID != actorID && !operator {
		return NoteRecord{}, ErrNoteForbidden
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM discord_note WHERE id = $1`, n.ID); err != nil {
		return NoteRecord{}, err
	}
	return n, tx.Commit()
}

// migrateNotes applies NoteSchema.
func migrateNotes(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, NoteSchema); err != nil {
		return fmt.Errorf("note schema: %w", err)
	}
	return nil
}
