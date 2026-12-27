package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// Memory is the server memory the bridge reads before a turn and writes
// after it.
type Memory interface {
	Recall(ctx context.Context, guildID string, scope RecallScope, query string) (Recalled, error)
	Retain(ctx context.Context, guildID, channelID string, at time.Time, content string) error
}

// FactMemory is a Memory that stores an explicit fact as its own item
// (HOME-919). A Memory without it gets the fact through Retain.
type FactMemory interface {
	RetainFact(ctx context.Context, guildID, channelID, messageID string, at time.Time, content string) error
}

// RememberedTag marks a fact that Joe asked Bosun to remember (HOME-919).
const RememberedTag = "kind:remembered"

// Hindsight is the hindsight-discord REST API, called with the tenant key.
// Each server has its own bank (discord-<guild_id>, HOME-162 contract rule
// 8). Every retain carries its channel's tag. A recall reads the part of the
// bank that its RecallScope names. The bank, the tag and the scope come from
// the gateway, never from message text.
type Hindsight struct {
	BaseURL string
	Key     func() (string, error)
	HTTP    *http.Client
	// RecallTokens bounds the memories put into one turn.
	RecallTokens int

	mu    sync.Mutex
	banks map[string]bool
}

// BankID is a server's bank.
func BankID(guildID string) string { return "discord-" + guildID }

// ChannelTag is a channel's memory tag.
func ChannelTag(channelID string) string { return "channel:" + channelID }

// DocumentID is a channel's document for one UTC day, which the history
// import (HOME-164) writes too, so live and imported memory share a shape.
func DocumentID(channelID string, at time.Time) string {
	return "discord:" + channelID + ":" + at.UTC().Format(time.DateOnly)
}

// The kinds of a RecallScope. Each is a fixed word for the log.
const (
	scopeOpen    = "open"    // The channels that every member can read.
	scopePrivate = "private" // The channel of the turn and the open channels.
	scopeOwn     = "own"     // The channel of the turn.
)

// RecallScope is the part of a server's bank that a turn recalls
// (Places.turnScope). A scope without a channel reads nothing.
type RecallScope struct {
	kind string
	// channels are the channels and threads to read, the turn's own first.
	channels []string
}

// maxRecallTags bounds the channel tags of one recall.
const maxRecallTags = 1000

// allowedChannels limits both the request and the result check to the same
// channels. Without the turn's own channel, the scope permits nothing.
func (s RecallScope) allowedChannels() []string {
	if len(s.channels) == 0 || s.channels[0] == "" {
		return nil
	}
	return s.channels[:min(len(s.channels), maxRecallTags)]
}

// tags are the channel tags that a recall of the scope sends.
func (s RecallScope) tags() []string {
	ids := s.allowedChannels()
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, ChannelTag(id))
	}
	return out
}

// shows reports whether a memory with these tags is in the scope: it has a
// channel, and no channel outside the scope. The memory viewer has the same
// rule (hindsightview.Scope).
func (s RecallScope) shows(tags []string) bool {
	allowed := s.allowedChannels()
	shown := false
	for _, t := range tags {
		if id, ok := strings.CutPrefix(t, ChannelTag("")); ok {
			if !slices.Contains(allowed, id) {
				return false
			}
			shown = true
		}
	}
	return shown
}

// Recalled is what a recall gives a turn.
type Recalled struct {
	Memories []string
	// Found counts the results of the store, and Removed those of them that
	// were outside the scope.
	Found, Removed int
}

// RecallRequest is the body of a recall. Hindsight reads the whole bank when it
// has no tags.
type RecallRequest struct {
	Query     string   `json:"query"`
	MaxTokens int      `json:"max_tokens,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	TagsMatch string   `json:"tags_match,omitempty"`
}

// RetainItem is one retained exchange.
type RetainItem struct {
	Content           string     `json:"content"`
	Context           string     `json:"context"`
	DocumentID        string     `json:"document_id"`
	UpdateMode        string     `json:"update_mode"`
	Timestamp         string     `json:"timestamp"`
	Tags              []string   `json:"tags"`
	ObservationScopes [][]string `json:"observation_scopes"`
}

// NewRecall builds the recall of a scope. A scope that reads nothing has no
// request, because one without tags reads the whole bank: ok is false then.
func NewRecall(scope RecallScope, query string, maxTokens int) (req RecallRequest, ok bool) {
	req = RecallRequest{Query: query, MaxTokens: maxTokens}
	if req.Tags = scope.tags(); len(req.Tags) == 0 {
		return RecallRequest{}, false
	}
	req.TagsMatch = "any_strict"
	return req, true
}

// NewRetain builds the retained exchange for a channel. Observations stay in
// the channel's scope, so consolidation never merges facts from two
// channels, and a recall finds them by the channel's tag.
func NewRetain(channelID string, at time.Time, content string) RetainItem {
	tag := ChannelTag(channelID)
	return RetainItem{
		Content:           content,
		Context:           "Discord channel " + channelID,
		DocumentID:        DocumentID(channelID, at),
		UpdateMode:        "append",
		Timestamp:         at.UTC().Format(time.RFC3339),
		Tags:              []string{tag},
		ObservationScopes: [][]string{{tag}},
	}
}

// NewFact builds the item for a fact that Joe asked Bosun to remember. It
// is its own document, keyed by the tagging message, so a repeat replaces
// it and the day's channel document is unchanged. Its observations stay in
// the channel's scope, as for an exchange.
func NewFact(channelID, messageID string, at time.Time, content string) RetainItem {
	item := NewRetain(channelID, at, content)
	item.Context = "Joe asked Bosun to remember this, in Discord channel " + channelID
	item.DocumentID = "discord:" + channelID + ":remembered:" + messageID
	item.UpdateMode = "replace"
	item.Tags = append(item.Tags, RememberedTag)
	return item
}

// Recall returns the memories of a scope of the server's bank for query. It
// checks the tags of each result again, because a fault in the store's filter
// would show a closed channel. A failed recall gives no memory.
// invariant: HOME-2681-1
func (h *Hindsight) Recall(ctx context.Context, guildID string, scope RecallScope, query string) (Recalled, error) {
	req, ok := NewRecall(scope, query, h.RecallTokens)
	if !ok {
		return Recalled{}, nil
	}
	if err := h.ensureBank(ctx, guildID); err != nil {
		return Recalled{}, err
	}
	var out struct {
		Results []struct {
			Text string   `json:"text"`
			Tags []string `json:"tags"`
		} `json:"results"`
	}
	if err := h.call(ctx, http.MethodPost, "/v1/default/banks/"+BankID(guildID)+"/memories/recall", req, &out); err != nil {
		var se *StatusError
		if errors.As(err, &se) {
			// The body can repeat the query and the tags, and the bridge logs err.
			err = fmt.Errorf("hindsight: recall: HTTP %d", se.Status)
		}
		return Recalled{}, err
	}
	got := Recalled{Memories: make([]string, 0, len(out.Results)), Found: len(out.Results)}
	for _, r := range out.Results {
		if scope.shows(r.Tags) {
			got.Memories = append(got.Memories, r.Text)
		}
	}
	got.Removed = got.Found - len(got.Memories)
	return got, nil
}

// Retain appends an exchange to the channel's document for the day. It
// waits until Hindsight has stored it, so the channel's next turn recalls it
// and a failed retain is an error, not a lost memory.
func (h *Hindsight) Retain(ctx context.Context, guildID, channelID string, at time.Time, content string) error {
	if err := h.ensureBank(ctx, guildID); err != nil {
		return err
	}
	body := map[string]any{"items": []RetainItem{NewRetain(channelID, at, content)}, "async": false}
	return h.call(ctx, http.MethodPost, "/v1/default/banks/"+BankID(guildID)+"/memories", body, nil)
}

// RetainFact stores a remembered fact in the server's bank and waits until
// Hindsight has stored it.
func (h *Hindsight) RetainFact(ctx context.Context, guildID, channelID, messageID string, at time.Time, content string) error {
	if err := h.ensureBank(ctx, guildID); err != nil {
		return err
	}
	body := map[string]any{"items": []RetainItem{NewFact(channelID, messageID, at, content)}, "async": false}
	return h.call(ctx, http.MethodPost, "/v1/default/banks/"+BankID(guildID)+"/memories", body, nil)
}

// ensureBank creates a server's bank once; PUT is idempotent.
func (h *Hindsight) ensureBank(ctx context.Context, guildID string) error {
	h.mu.Lock()
	done := h.banks[guildID]
	h.mu.Unlock()
	if done {
		return nil
	}
	if err := h.call(ctx, http.MethodPut, "/v1/default/banks/"+BankID(guildID), map[string]any{}, nil); err != nil {
		return err
	}
	h.mu.Lock()
	if h.banks == nil {
		h.banks = map[string]bool{}
	}
	h.banks[guildID] = true
	h.mu.Unlock()
	return nil
}

// StatusError is a non-2xx Hindsight answer.
type StatusError struct {
	Method, Path string
	Status       int
	Body         string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("hindsight: %s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Body)
}

func (h *Hindsight) call(ctx context.Context, method, path string, in, out any) error {
	key, err := h.Key()
	if err != nil {
		return fmt.Errorf("hindsight: tenant key: %w", err)
	}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.BaseURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := h.HTTP
	if client == nil {
		// A synchronous retain runs the LLM's extraction.
		client = &http.Client{Timeout: 3 * time.Minute}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &StatusError{Method: method, Path: path, Status: resp.StatusCode, Body: clip(string(data), 300)}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}
