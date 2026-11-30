package requests

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"
)

// Joe's triage decisions (HOME-386, Joe's decision of 2026-11-30): from his
// own Discord turn, Joe sets a priority, pins a rank, defers, cancels or
// notes an open HOME issue that is not In Progress, each with a rationale.
// This store inserts one joe_decision row. Its Discord IDs are a claim:
// the connector checks in the message archive that Joe wrote the message
// and confirmed the bridge's exact proposal with ✅ (HOME-963), then writes it to
// itsaplan as joesessions and records the old value
// (connector/dispatch/joe_decisions.go). Only the connector holds that
// account's password.

// Bounds match the joe_decision table's checks.
const (
	MaxRationale = 2000
	// MaxNote is below the table's 2000: the proposal quotes the note in
	// full and must fit one Discord message.
	MaxNote = 1500
	// recentDecisions is how many decisions decision_status lists.
	recentDecisions = 10
)

var (
	issueKey = regexp.MustCompile(`^HOME-[1-9][0-9]{0,8}$`)
	position = regexp.MustCompile(`^(top|bottom|[1-9][0-9]{0,2})$`)
)

// ErrInProgress is a decision on an issue that is In Progress.
var ErrInProgress = errors.New("requests: the issue is In Progress")

// Decision is what the decision tools return for one decision.
type Decision struct {
	ID       int64      `json:"decision_id"`
	Issue    string     `json:"issue"`
	IssueURL string     `json:"issue_url"`
	Field    string     `json:"field"`
	Value    string     `json:"value"`
	Old      string     `json:"old_value,omitempty"`
	State    string     `json:"state"`
	Refusal  string     `json:"refusal,omitempty"`
	Created  time.Time  `json:"created_at"`
	Applied  *time.Time `json:"applied_at,omitempty"`
}

// Decide records one decision per Discord message, issue and field: a
// second call in the same turn returns the first decision. now sets the
// earliest defer date.
func (s *Store) Decide(ctx context.Context, o Origin, issue, field, value, rationale string, now time.Time) (*Decision, error) {
	issue = strings.ToUpper(strings.TrimSpace(issue))
	if !issueKey.MatchString(issue) {
		return nil, &ParamError{"issue", "must be a HOME issue key such as HOME-42"}
	}
	if strings.TrimSpace(rationale) == "" || utf8.RuneCountInString(rationale) > MaxRationale {
		return nil, &ParamError{"rationale", "must be 1 to " + strconv.Itoa(MaxRationale) + " characters"}
	}
	switch field {
	case "priority":
		if value != "urgent" && value != "high" && value != "medium" && value != "low" {
			return nil, &ParamError{"priority", "must be urgent, high, medium or low"}
		}
	case "rank":
		if !position.MatchString(value) {
			return nil, &ParamError{"position", "must be top, bottom or a position from 1 to 999"}
		}
	case "defer":
		d, err := time.Parse(time.DateOnly, value)
		if err != nil || !d.After(now.UTC()) {
			return nil, &ParamError{"until", "must be a later date as YYYY-MM-DD (UTC)"}
		}
	case "cancel":
		value = "canceled"
	case "note":
		if strings.TrimSpace(value) == "" || utf8.RuneCountInString(value) > MaxNote {
			return nil, &ParamError{"note", "must be 1 to " + strconv.Itoa(MaxNote) + " characters"}
		}
	default:
		return nil, &ParamError{"field", "unknown"}
	}
	// The triage index has the issue's column as of the last snapshot; the
	// connector checks again before it writes.
	var status string
	err := s.DB.QueryRowContext(ctx, `SELECT status FROM triage_index WHERE issue_key = $1`, issue).Scan(&status)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if strings.EqualFold(strings.TrimSpace(status), "in progress") {
		return nil, ErrInProgress
	}
	var id int64
	err = s.DB.QueryRowContext(ctx, `INSERT INTO joe_decision (issue_key, field, new_value, rationale, guild_id, channel_id, message_id, author_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT (message_id, issue_key, field) DO NOTHING RETURNING id`,
		issue, field, value, rationale, o.Guild, o.Channel, o.Message, o.Author).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		err = s.DB.QueryRowContext(ctx, `SELECT id FROM joe_decision WHERE message_id = $1 AND issue_key = $2 AND field = $3`,
			o.Message, issue, field).Scan(&id)
	}
	if err != nil {
		return nil, err
	}
	return s.Decision(ctx, id)
}

// Decision returns one decision.
func (s *Store) Decision(ctx context.Context, id int64) (*Decision, error) {
	out, err := s.decisions(ctx, `WHERE id = $1`, id)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, ErrNoDecision
	}
	return &out[0], nil
}

// ErrNoDecision is an unknown decision ID.
var ErrNoDecision = errors.New("requests: no such decision")

// Decisions returns Joe's latest decisions, newest first.
func (s *Store) Decisions(ctx context.Context) ([]Decision, error) {
	return s.decisions(ctx, `ORDER BY id DESC LIMIT `+strconv.Itoa(recentDecisions))
}

func (s *Store) decisions(ctx context.Context, tail string, args ...any) ([]Decision, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, issue_key, field, new_value, coalesce(old_value, ''), state, coalesce(refusal, ''), created_at, applied_at
		FROM joe_decision `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Decision{}
	for rows.Next() {
		var d Decision
		var applied sql.NullTime
		if err := rows.Scan(&d.ID, &d.Issue, &d.Field, &d.Value, &d.Old, &d.State, &d.Refusal, &d.Created, &applied); err != nil {
			return nil, err
		}
		if applied.Valid {
			d.Applied = &applied.Time
		}
		d.IssueURL = "https://factory-plan.jomcgi.dev/factory/issue/" + d.Issue
		out = append(out, d)
	}
	return out, rows.Err()
}

// Proposal is one decision whose proposal the bridge has not posted: the
// bridge replies to Joe's message with archive.ProposalText and adds ✅
// (HOME-963). Joe's ✅ on it confirms the decision.
type Proposal struct {
	ID      int64  `json:"decision_id"`
	Guild   string `json:"guild_id"`
	Channel string `json:"channel_id"`
	Message string `json:"message_id"`
	Issue   string `json:"issue"`
	Field   string `json:"field"`
	Value   string `json:"value"`
}

// maxProposals bounds one poll; proposalWindow is how long after the
// decision the bridge may still post it. Joe then has
// archive.ProposalWindow to confirm, inside the connector's wait.
const (
	maxProposals   = 20
	proposalWindow = "1 hour"
)

// Unproposed lists pending decisions of the servers whose proposal is not
// posted, oldest first.
func (s *Store) Unproposed(ctx context.Context, servers []string) ([]Proposal, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, guild_id, channel_id, message_id, issue_key, field, new_value FROM joe_decision
		WHERE state = 'pending' AND proposed_at IS NULL AND guild_id = ANY($1) AND created_at > now() - interval '`+proposalWindow+`'
		ORDER BY id LIMIT `+strconv.Itoa(maxProposals), pq.Array(servers))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Proposal{}
	for rows.Next() {
		var p Proposal
		if err := rows.Scan(&p.ID, &p.Guild, &p.Channel, &p.Message, &p.Issue, &p.Field, &p.Value); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// MarkProposed records that the bridge posted a decision's proposal.
func (s *Store) MarkProposed(ctx context.Context, id int64) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE joe_decision SET proposed_at = now() WHERE id = $1 AND proposed_at IS NULL`, id)
	return err
}
