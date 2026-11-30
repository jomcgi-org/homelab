package archive

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Joe's triage decisions (HOME-386, HOME-963): bosun-requests records a
// decision; the bridge posts its proposal as a bot message, records it here
// and adds ✅ itself, so Joe confirms with one tap. When Joe's own Discord
// user ID adds ✅ to that message, the bridge records the confirmation. The
// connector reads this table with its archive login and applies a decision
// only when the confirmed text is exactly ProposalText of the decision. The
// bridge writes every row; bosun-requests never reaches this database.
const ProposalSchema = `
CREATE TABLE IF NOT EXISTS discord_decision_proposal (
	message_id   bigint PRIMARY KEY,
	decision_id  bigint NOT NULL UNIQUE,
	-- Joe's message the proposal replies to: the decision's source.
	source_id    bigint NOT NULL,
	guild_id     bigint NOT NULL,
	channel_id   bigint NOT NULL,
	text         text NOT NULL,
	posted_at    timestamptz NOT NULL DEFAULT now(),
	confirmed_by bigint,
	confirmed_at timestamptz,
	CHECK ((confirmed_by IS NULL) = (confirmed_at IS NULL))
);
`

// ProposalWindow is how long a proposal waits for Joe's ✅.
const ProposalWindow = 24 * time.Hour

// ProposalText is the exact proposal for one decision. The decision ID
// binds Joe's ✅ to one row; the issue, action and value are what he sees.
// A note's proposal holds the note's exact text, and the connector posts
// only that confirmed text.
func ProposalText(decisionID int64, issue, field, value string) string {
	var ask string
	switch field {
	case "priority":
		ask = fmt.Sprintf("set %s priority to %s", issue, value)
	case "rank":
		switch value {
		case "top", "bottom":
			ask = fmt.Sprintf("pin %s to the %s of the triage rank", issue, value)
		default:
			ask = fmt.Sprintf("pin %s to rank %s", issue, value)
		}
	case "defer":
		ask = fmt.Sprintf("defer %s to %s", issue, value)
	case "cancel":
		ask = fmt.Sprintf("cancel %s", issue)
	case "note":
		ask = fmt.Sprintf("add note to %s: '%s'", issue, value)
	default:
		ask = fmt.Sprintf("%s %s %s", field, issue, value)
	}
	return fmt.Sprintf("Decision %d: %s?\nJoe, tap ✅ on this message within %d hours to apply it.",
		decisionID, ask, int(ProposalWindow/time.Hour))
}

// Proposal is one posted proposal and its confirmation, if any.
type Proposal struct {
	MessageID, GuildID, ChannelID string
	// SourceID is Joe's message the proposal replies to.
	SourceID   string
	DecisionID int64
	Text       string
	PostedAt   time.Time
	// ConfirmedBy is Joe's user ID when he added ✅; empty until then.
	ConfirmedBy string
	ConfirmedAt time.Time
}

// ErrNoProposal is a decision with no posted proposal.
var ErrNoProposal = errors.New("archive: no proposal for this decision")

// RecordProposal stores a posted proposal. A repeat for the same message
// changes nothing.
func (s *Store) RecordProposal(ctx context.Context, p Proposal) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO discord_decision_proposal (message_id, decision_id, source_id, guild_id, channel_id, text)
		VALUES ($1::bigint, $2, $3::bigint, $4::bigint, $5::bigint, $6) ON CONFLICT (message_id) DO NOTHING`,
		p.MessageID, p.DecisionID, p.SourceID, p.GuildID, p.ChannelID, p.Text)
	return err
}

// ProposalFor returns the proposal of a decision, or ErrNoProposal.
func ProposalFor(ctx context.Context, db *sql.DB, decisionID int64) (*Proposal, error) {
	var p Proposal
	var by sql.NullString
	var at sql.NullTime
	err := db.QueryRowContext(ctx, `SELECT message_id::text, source_id::text, guild_id::text, channel_id::text, decision_id, text, posted_at,
		confirmed_by::text, confirmed_at FROM discord_decision_proposal WHERE decision_id = $1`, decisionID).
		Scan(&p.MessageID, &p.SourceID, &p.GuildID, &p.ChannelID, &p.DecisionID, &p.Text, &p.PostedAt, &by, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoProposal
	}
	if err != nil {
		return nil, err
	}
	p.ConfirmedBy, p.ConfirmedAt = by.String, at.Time
	return &p, nil
}

// ProposalFor returns the proposal of a decision, or ErrNoProposal.
func (s *Store) ProposalFor(ctx context.Context, decisionID int64) (*Proposal, error) {
	return ProposalFor(ctx, s.DB, decisionID)
}

// ConfirmProposal records Joe's ✅ on a proposal message in its channel,
// once, within ProposalWindow of its posting. The caller has checked that
// userID is Joe's and not the bot's. It reports whether the message is a
// proposal; a late or repeated ✅ changes nothing.
func (s *Store) ConfirmProposal(ctx context.Context, messageID, channelID, userID string, now time.Time) (bool, error) {
	for _, id := range []string{messageID, channelID, userID} {
		if _, err := strconv.ParseInt(id, 10, 64); err != nil || strings.Trim(id, "0123456789") != "" {
			return false, nil
		}
	}
	var found bool
	err := s.DB.QueryRowContext(ctx, `WITH p AS (SELECT message_id FROM discord_decision_proposal WHERE message_id = $1::bigint AND channel_id = $2::bigint),
		c AS (UPDATE discord_decision_proposal SET confirmed_by = $3::bigint, confirmed_at = $4
			WHERE message_id = $1::bigint AND channel_id = $2::bigint AND confirmed_at IS NULL AND posted_at > $4::timestamptz - $5 * interval '1 second' RETURNING 1)
		SELECT EXISTS (SELECT FROM p)`, messageID, channelID, userID, now, int64(ProposalWindow/time.Second)).Scan(&found)
	return found, err
}
