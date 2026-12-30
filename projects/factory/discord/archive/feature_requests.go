package archive

import (
	"context"
	"database/sql"
	"errors"
	"sync"

	"github.com/lib/pq"
)

// No reader gets a grant on this mapping between Discord and the tracker.
const FeatureRequestSchema = `
CREATE TABLE IF NOT EXISTS discord_feature_request (
 id bigserial PRIMARY KEY, guild_id bigint NOT NULL, channel_id bigint NOT NULL,
 message_id bigint NOT NULL UNIQUE, thread_id bigint, author_id bigint NOT NULL,
 title text NOT NULL, issue_id bigint NOT NULL, issue_key text NOT NULL,
 last_state text NOT NULL DEFAULT 'pending',
 created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS discord_feature_request_recent ON discord_feature_request(guild_id, created_at);
`

type FeatureRequest struct {
	AlreadyLogged bool   `json:"-"`
	ID            int64  `json:"request_id"`
	GuildID       string `json:"-"`
	ChannelID     string `json:"-"`
	MessageID     string `json:"-"`
	ThreadID      string `json:"-"`
	AuthorID      string `json:"-"`
	Title         string `json:"title"`
	IssueID       int64  `json:"-"`
	IssueKey      string `json:"issue_key"`
	LastState     string `json:"status"`
}

var ErrRequestQuota = errors.New("request limit reached")

// The bridge has one writer per guild. Serialize quota checks without
// reserving a database connection while the tracker handles a request.
var requestLocks sync.Map // configured guild ID -> *sync.Mutex

func (s *Store) CreateFeatureRequest(ctx context.Context, r FeatureRequest, operator bool, create func(context.Context) (int64, string, error)) (FeatureRequest, error) {
	lock, _ := requestLocks.LoadOrStore(r.GuildID, new(sync.Mutex))
	mu := lock.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	existing, err := s.requests(ctx, "message_id=$1", r.MessageID)
	if err != nil {
		return r, err
	}
	if len(existing) != 0 {
		existing[0].AlreadyLogged = true
		return existing[0], nil
	}
	var total, author int
	if err = s.DB.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE author_id=$2)
 FROM discord_feature_request WHERE guild_id=$1 AND created_at>now()-interval '24 hours'`, r.GuildID, r.AuthorID).Scan(&total, &author); err != nil {
		return r, err
	}
	if total >= 10 || (!operator && author >= 3) {
		return r, ErrRequestQuota
	}
	r.IssueID, r.IssueKey, err = create(ctx)
	if err != nil {
		return r, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return r, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1::bigint)", r.GuildID); err != nil {
		return r, err
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO discord_feature_request(guild_id,channel_id,message_id,author_id,title,issue_id,issue_key)
 VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT (message_id) DO NOTHING RETURNING id,last_state`, r.GuildID, r.ChannelID, r.MessageID, r.AuthorID, r.Title, r.IssueID, r.IssueKey).Scan(&r.ID, &r.LastState)
	if errors.Is(err, sql.ErrNoRows) {
		r.AlreadyLogged = true
		err = tx.QueryRowContext(ctx, `SELECT id,guild_id,channel_id,coalesce(thread_id::text,''),author_id,title,issue_id,issue_key,last_state FROM discord_feature_request WHERE message_id=$1`, r.MessageID).Scan(&r.ID, &r.GuildID, &r.ChannelID, &r.ThreadID, &r.AuthorID, &r.Title, &r.IssueID, &r.IssueKey, &r.LastState)
	}
	if err != nil {
		return r, err
	}
	return r, tx.Commit()
}

func (s *Store) requests(ctx context.Context, filter string, args ...any) ([]FeatureRequest, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id,guild_id,channel_id,message_id,coalesce(thread_id::text,''),author_id,title,issue_id,issue_key,last_state FROM discord_feature_request WHERE `+filter, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FeatureRequest{}
	for rows.Next() {
		var r FeatureRequest
		if err := rows.Scan(&r.ID, &r.GuildID, &r.ChannelID, &r.MessageID, &r.ThreadID, &r.AuthorID, &r.Title, &r.IssueID, &r.IssueKey, &r.LastState); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) ListFeatureRequests(ctx context.Context, guild string, channels []string, limit int) ([]FeatureRequest, error) {
	return s.requests(ctx, "guild_id=$1 AND channel_id=ANY($2::bigint[]) ORDER BY id DESC LIMIT $3", guild, pq.Array(channels), limit)
}

func (s *Store) OpenFeatureRequests(ctx context.Context, guilds []string) ([]FeatureRequest, error) {
	return s.requests(ctx, "guild_id=ANY($1::bigint[]) AND last_state NOT IN ('done','declined','closed') ORDER BY id", pq.Array(guilds))
}

func (s *Store) UpdateFeatureRequestState(ctx context.Context, id int64, thread, state string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE discord_feature_request SET thread_id=nullif($2,'')::bigint,last_state=$3,updated_at=now()
 WHERE id=$1 AND last_state <> 'closed'`, id, thread, state)
	return err
}

// GetFeatureRequest uses the same scope as request_status, without its page limit.
// invariant: HOME-2838-1
func (s *Store) GetFeatureRequest(ctx context.Context, id int64, guild string, channels []string) (FeatureRequest, error) {
	rows, err := s.requests(ctx, "id=$1 AND guild_id=$2 AND channel_id=ANY($3::bigint[])", id, guild, pq.Array(channels))
	if err != nil {
		return FeatureRequest{}, err
	}
	if len(rows) == 0 {
		return FeatureRequest{}, ErrNotFound
	}
	return rows[0], nil
}

// SaveFeatureRequestEdit records a successful tracker write. Never reopen a
// row that the follow-up worker closed while the tracker call was in flight.
func (s *Store) SaveFeatureRequestEdit(ctx context.Context, r FeatureRequest) error {
	result, err := s.DB.ExecContext(ctx, `UPDATE discord_feature_request SET title=$2,last_state=$3,updated_at=now()
 WHERE id=$1 AND last_state='pending'`, r.ID, r.Title, r.LastState)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}
