package discord

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

// Joe's decision confirmations (HOME-963, Joe's decision of 2026-11-30).
// bosun-requests records a triage decision; DecisionProposals posts its
// exact proposal (archive.ProposalText) as a reply to Joe's message, records
// it in the archive and adds ✅ itself, so Joe confirms with one tap.
// HandleReaction records Joe's own ✅ on it. The connector applies the
// decision only after it reads that confirmation from the archive.
//
//	bosun-requests --GET /proposals--> bridge --post, record, ✅--> Discord
//	Joe ✅ --gateway--> bridge --ConfirmProposal--> archive --> connector

// ProposalStore is the archive side; archive.Store implements it.
type ProposalStore interface {
	ProposalFor(ctx context.Context, decisionID int64) (*archive.Proposal, error)
	RecordProposal(ctx context.Context, p archive.Proposal) error
	ConfirmProposal(ctx context.Context, messageID, channelID, userID string, now time.Time) (bool, error)
}

// DecisionProposals polls bosun-requests for decisions to propose.
type DecisionProposals struct {
	URL     string // DISCORD_REQUESTS_URL, the bosun-requests Service
	HTTP    *http.Client
	REST    *REST
	Store   ProposalStore
	Allowed func(guild string) bool
	Every   time.Duration
	Log     *slog.Logger
}

// DecisionProposal is one decision to propose, as bosun-requests lists it.
type DecisionProposal struct {
	ID      int64  `json:"decision_id"`
	Guild   string `json:"guild_id"`
	Channel string `json:"channel_id"`
	Message string `json:"message_id"`
	Issue   string `json:"issue"`
	Field   string `json:"field"`
	Value   string `json:"value"`
}

// Run polls until ctx ends.
func (q *DecisionProposals) Run(ctx context.Context) {
	every := q.Every
	if every <= 0 {
		every = 15 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := q.Poll(ctx); err != nil && ctx.Err() == nil {
			q.Log.WarnContext(ctx, "decision proposals failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Poll posts each listed proposal once. A proposal for a server that is not
// allowlisted, or for a channel in another server, is not posted; it is
// marked posted, so Joe's ✅ never comes and the connector refuses the
// decision when it expires.
func (q *DecisionProposals) Poll(ctx context.Context) error {
	api := &RequestReplies{URL: q.URL, HTTP: q.HTTP}
	var list struct {
		Proposals []DecisionProposal `json:"proposals"`
	}
	if err := api.do(ctx, http.MethodGet, "/proposals", &list); err != nil {
		return err
	}
	for _, p := range list.Proposals {
		l := q.Log.With("decision", p.ID, "guild", p.Guild, "channel", p.Channel)
		ack := func() error {
			return api.do(ctx, http.MethodPost, "/proposals/"+strconv.FormatInt(p.ID, 10)+"/posted", nil)
		}
		skip := ""
		if q.Allowed == nil || !q.Allowed(p.Guild) {
			skip = "server not allowlisted"
		} else if guild, err := q.REST.ChannelGuild(ctx, p.Channel); permanent(err) {
			skip = "channel unreadable: " + err.Error()
		} else if err != nil {
			return err
		} else if guild != p.Guild {
			skip = "channel is in another server"
		}
		if skip != "" {
			l.WarnContext(ctx, "decision proposal skipped", "reason", skip)
			if err := ack(); err != nil {
				return err
			}
			continue
		}
		// A proposal posted before a lost acknowledgement is not posted again.
		if _, err := q.Store.ProposalFor(ctx, p.ID); err == nil {
			if err := ack(); err != nil {
				return err
			}
			continue
		} else if err != archive.ErrNoProposal {
			return err
		}
		text := archive.ProposalText(p.ID, p.Issue, p.Field, p.Value)
		hash := sha256.Sum256([]byte("bosun-decision/" + strconv.FormatInt(p.ID, 10)))
		reply := NewReply(text, p.Message)
		reply.Nonce, reply.EnforceNonce = hex.EncodeToString(hash[:12]), true
		id, err := q.REST.Post(ctx, p.Channel, reply)
		if permanent(err) {
			l.WarnContext(ctx, "decision proposal refused", "error", err)
			if err := ack(); err != nil {
				return err
			}
			continue
		} else if err != nil {
			return err
		}
		// Recorded before the bot's ✅, so Joe's ✅ always finds it.
		if err := q.Store.RecordProposal(ctx, archive.Proposal{MessageID: id, SourceID: p.Message, DecisionID: p.ID, GuildID: p.Guild, ChannelID: p.Channel, Text: text}); err != nil {
			return err
		}
		// One tap for Joe. The bot's own reaction never confirms.
		if err := q.REST.React(ctx, p.Channel, id, shareConfirm); err != nil {
			l.WarnContext(ctx, "decision proposal react failed", "error", err)
		}
		if err := ack(); err != nil {
			return err
		}
		l.InfoContext(ctx, "decision proposed", "proposal", id)
	}
	return nil
}

// confirmProposal records Joe's ✅ on a decision proposal. It reports
// whether the message is a proposal.
func (b *Bridge) confirmProposal(ctx context.Context, r ReactionAdd) bool {
	if b.Proposals == nil {
		return false
	}
	ok, err := b.Proposals.ConfirmProposal(ctx, r.MessageID, r.ChannelID, r.UserID, b.now())
	if err != nil {
		b.Log.WarnContext(ctx, "decision confirmation failed", "message", r.MessageID, "error", err)
		return false
	}
	if ok {
		b.Log.InfoContext(ctx, "decision confirmed", "message", r.MessageID, "channel", r.ChannelID)
	}
	return ok
}
