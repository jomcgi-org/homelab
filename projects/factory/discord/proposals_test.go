package discord

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

// fakeProposals is the archive side of decision confirmations.
type fakeProposals struct {
	mu        sync.Mutex
	props     map[int64]archive.Proposal
	confirmed map[string]string
}

func (f *fakeProposals) ProposalFor(_ context.Context, id int64) (*archive.Proposal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p, ok := f.props[id]; ok {
		return &p, nil
	}
	return nil, archive.ErrNoProposal
}

func (f *fakeProposals) RecordProposal(_ context.Context, p archive.Proposal) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.props[p.DecisionID] = p
	return nil
}

func (f *fakeProposals) ConfirmProposal(_ context.Context, messageID, channelID, userID string, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.props {
		if p.MessageID == messageID && p.ChannelID == channelID {
			if _, done := f.confirmed[messageID]; !done {
				f.confirmed[messageID] = userID
			}
			return true, nil
		}
	}
	return false, nil
}

// TestDecisionProposalsPostOnceAndJoeConfirms covers HOME-963: the bridge
// replies to Joe's message with the exact proposal, records it, adds ✅
// itself and acknowledges; a repeat poll posts nothing. Only Joe's ✅
// confirms: the bot's own reaction and another user's do nothing.
func TestDecisionProposalsPostOnceAndJoeConfirms(t *testing.T) {
	var mu sync.Mutex
	var posts []Reply
	var reacts []string
	discordAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/channels/700" && r.Method == "GET":
			w.Write([]byte(`{"id":"700","guild_id":"100"}`))
		case r.URL.Path == "/channels/700/messages" && r.Method == "POST":
			var p Reply
			json.NewDecoder(r.Body).Decode(&p)
			posts = append(posts, p)
			w.Write([]byte(`{"id":"5000"}`))
		case r.Method == "PUT" && strings.HasPrefix(r.URL.Path, "/channels/700/messages/5000/reactions/"):
			reacts = append(reacts, r.URL.Path)
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected Discord call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer discordAPI.Close()
	var acks []string
	requestsAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == "GET" && r.URL.Path == "/proposals":
			if len(acks) > 0 {
				w.Write([]byte(`{"proposals":[]}`))
				return
			}
			w.Write([]byte(`{"proposals":[
				{"decision_id":42,"guild_id":"100","channel_id":"700","message_id":"800","issue":"HOME-5","field":"cancel","value":"canceled"},
				{"decision_id":43,"guild_id":"999","channel_id":"701","message_id":"801","issue":"HOME-6","field":"cancel","value":"canceled"}]}`))
		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/proposals/"):
			acks = append(acks, r.URL.Path)
			w.WriteHeader(204)
		default:
			w.WriteHeader(404)
		}
	}))
	defer requestsAPI.Close()
	store := &fakeProposals{props: map[int64]archive.Proposal{}, confirmed: map[string]string{}}
	q := &DecisionProposals{
		URL: requestsAPI.URL, REST: &REST{Base: discordAPI.URL, Token: func() (string, error) { return "bosun", nil }},
		Store: store, Allowed: func(g string) bool { return g == "100" },
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	for range 2 {
		if err := q.Poll(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	want := archive.ProposalText(42, "HOME-5", "cancel", "canceled")
	if len(posts) != 1 || !strings.Contains(postText(posts[0]), "Decision 42: cancel HOME-5?") ||
		posts[0].MessageReference == nil || posts[0].MessageReference.MessageID != "800" {
		t.Fatalf("posts = %+v", posts)
	}
	if p := store.props[42]; p.MessageID != "5000" || p.SourceID != "800" || p.Text != want || p.ChannelID != "700" || p.GuildID != "100" {
		t.Fatalf("recorded = %+v", p)
	}
	if len(reacts) != 1 || strings.Join(acks, ",") != "/proposals/42/posted,/proposals/43/posted" {
		t.Fatalf("reacts = %v, acks = %v", reacts, acks)
	}

	b := &Bridge{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Proposals: store}
	b.Config.Operator.UserID = "1"
	react := func(user string) {
		r := ReactionAdd{UserID: user, ChannelID: "700", MessageID: "5000", GuildID: "100"}
		r.Emoji.Name = "✅"
		b.HandleReaction(context.Background(), r)
	}
	react("2") // another user
	if len(store.confirmed) != 0 {
		t.Fatalf("another user confirmed: %v", store.confirmed)
	}
	react("1")
	if store.confirmed["5000"] != "1" {
		t.Fatalf("Joe's ✅ not recorded: %v", store.confirmed)
	}
}

// postText is a reply's text parts.
func postText(r Reply) string {
	var b strings.Builder
	for _, c := range r.Components {
		b.WriteString(c.Content)
	}
	return b.String()
}
