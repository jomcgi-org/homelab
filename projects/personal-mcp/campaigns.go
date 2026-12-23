package personalmcp

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"
)

const (
	// DefaultSessionLimit bounds the sessions returned by campaign_sessions.
	DefaultSessionLimit = 50
	// MaxSessionLimit is the upper bound for campaign_sessions.limit.
	MaxSessionLimit = 200
	// maxCampaignFilter is the longest campaign argument, in characters.
	maxCampaignFilter = 200
	// maxCampaignConns bounds the open connections to Grimoire's database.
	maxCampaignConns = 2
	// campaignTimeout is the time that PostgreSQL gives one query.
	campaignTimeout = 10 * time.Second
)

// campaignSessionsQuery names each column, so a column that the view gains
// later stays out of the answers until a review adds it here. left() bounds
// the bytes of a name before the database sends it.
const campaignSessionsQuery = `SELECT left(campaign, 200), started_at, ended_at
FROM reporting.campaign_sessions
WHERE ($1 = '' OR strpos(lower(campaign), lower($1)) > 0)
  AND ($2::timestamptz IS NULL OR started_at >= $2)
ORDER BY started_at DESC, campaign
LIMIT $3`

// CampaignReader reads the view reporting.campaign_sessions of Grimoire's
// database. Its login can select from this view and nothing else.
type CampaignReader struct {
	db      *sql.DB
	timeout time.Duration
}

// OpenCampaigns returns a reader for the PostgreSQL URL dsn. It opens no
// connection, so the Home Assistant tools start while the database is away.
func OpenCampaigns(dsn string) (*CampaignReader, error) {
	connector, err := pq.NewConnector(dsn)
	if err != nil {
		// The driver's message can contain the URL, and with it the password.
		return nil, errors.New("not a valid PostgreSQL URL")
	}
	return newCampaignReader(connector), nil
}

func newCampaignReader(connector driver.Connector) *CampaignReader {
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(maxCampaignConns)
	db.SetConnMaxIdleTime(5 * time.Minute)
	return &CampaignReader{db: db, timeout: campaignTimeout}
}

// CampaignSessionsArgs filters the sessions returned by campaign_sessions.
type CampaignSessionsArgs struct {
	Campaign string `json:"campaign"`
	Since    string `json:"since"`
	Limit    *int   `json:"limit"`
}

// CampaignSession is one game session. EndedAt is nil while it runs.
type CampaignSession struct {
	Campaign  string     `json:"campaign"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
}

// CampaignSessionsResult is the response of campaign_sessions.
type CampaignSessionsResult struct {
	Sessions  []CampaignSession `json:"sessions"`
	Returned  int               `json:"returned"`
	Truncated bool              `json:"truncated"`
}

func (r CampaignSessionsResult) keep(n int) any {
	r.Truncated = r.Truncated || len(r.Sessions) > n
	r.Sessions = firstRows(r.Sessions, n)
	r.Returned = len(r.Sessions)
	return r
}

// Sessions returns the matching sessions, newest first. The query runs in a
// read-only transaction with a statement timeout.
func (c *CampaignReader) Sessions(ctx context.Context, args CampaignSessionsArgs) (CampaignSessionsResult, error) {
	campaign := strings.TrimSpace(args.Campaign)
	if utf8.RuneCountInString(campaign) > maxCampaignFilter {
		return CampaignSessionsResult{}, &ParamError{"campaign", fmt.Sprintf("must be at most %d characters", maxCampaignFilter)}
	}
	var since *time.Time
	if s := strings.TrimSpace(args.Since); s != "" {
		day, err := time.Parse(time.DateOnly, s)
		if err != nil {
			return CampaignSessionsResult{}, &ParamError{"since", "must be a date such as 2026-01-31"}
		}
		since = &day
	}
	limit := DefaultSessionLimit
	if args.Limit != nil {
		limit = *args.Limit
	}
	if limit < 1 || limit > MaxSessionLimit {
		return CampaignSessionsResult{}, &ParamError{"limit", fmt.Sprintf("must be between 1 and %d", MaxSessionLimit)}
	}

	// The context ends the call when the database does not answer at all. It
	// leaves PostgreSQL a fifth more time, so its own timeout comes first.
	ctx, cancel := context.WithTimeout(ctx, c.timeout*6/5)
	defer cancel()
	tx, err := c.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return CampaignSessionsResult{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("SET LOCAL statement_timeout = %d", c.timeout.Milliseconds())); err != nil {
		return CampaignSessionsResult{}, err
	}
	// One row above the limit shows that more sessions match.
	rows, err := tx.QueryContext(ctx, campaignSessionsQuery, campaign, since, limit+1)
	if err != nil {
		return CampaignSessionsResult{}, err
	}
	defer rows.Close()
	sessions := make([]CampaignSession, 0)
	for rows.Next() {
		var (
			s     CampaignSession
			ended sql.NullTime
		)
		if err := rows.Scan(&s.Campaign, &s.StartedAt, &ended); err != nil {
			return CampaignSessionsResult{}, err
		}
		s.StartedAt = s.StartedAt.UTC().Truncate(time.Second)
		if ended.Valid {
			end := ended.Time.UTC().Truncate(time.Second)
			s.EndedAt = &end
		}
		sessions = append(sessions, s)
	}
	if err := rows.Err(); err != nil {
		return CampaignSessionsResult{}, err
	}
	truncated := len(sessions) > limit
	if truncated {
		sessions = sessions[:limit]
	}
	return CampaignSessionsResult{Sessions: sessions, Truncated: truncated}, nil
}
