package discord

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

type fakeArchive struct {
	mu         sync.Mutex
	rows       []archive.Row
	edits      []archive.Edit
	deletes    [][]string
	clears     [][]string
	present    []string
	reconciles [][2]string
	fail       int
	onUpsert   func()
}

func (f *fakeArchive) Upsert(_ context.Context, rows []archive.Row) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail > 0 {
		f.fail--
		return errors.New("down")
	}
	f.rows = append(f.rows, rows...)
	if f.onUpsert != nil {
		f.onUpsert()
	}
	return nil
}

func (f *fakeArchive) Edit(_ context.Context, e archive.Edit) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.edits = append(f.edits, e)
	return nil
}

func (f *fakeArchive) Delete(_ context.Context, _, _ string, ids []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletes = append(f.deletes, ids)
	return nil
}

func (f *fakeArchive) Clear(_ context.Context, _ string, ids []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clears = append(f.clears, ids)
	return nil
}

func (f *fakeArchive) Reconcile(_ context.Context, _, _, oldest, newest string, present []string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.present = present
	f.reconciles = append(f.reconciles, [2]string{oldest, newest})
	return 1, nil
}

const (
	arcGuild    = "1501965852042330302"
	arcOpGuild  = "1290668195249917964"
	arcChannel  = "1501965852042331000"
	arcOperator = "1575140752776757368"
	arcOpThread = "1575140752776757999"
	arcOpOther  = "1290668195249917000"
	arcBot      = "1501965852042339000"
)

func newTestArchiver(store *fakeArchive) *Archiver {
	places := &Places{}
	guild := func(id string, channels ...Channel) json.RawMessage {
		b, _ := json.Marshal(map[string]any{"id": id, "name": "s", "channels": channels})
		return b
	}
	places.Apply("GUILD_CREATE", guild(arcGuild, Channel{ID: arcChannel, Name: "general", Type: 0}))
	places.Apply("GUILD_CREATE", guild(arcOpGuild,
		Channel{ID: arcOperator, Name: "factory", Type: 0},
		Channel{ID: arcOpThread, Name: "session", Type: 11, ParentID: arcOperator},
		Channel{ID: arcOpOther, Name: "chat", Type: 0}))
	a := &Archiver{
		Store:  store,
		Places: places,
		Config: Config{
			Guilds:   map[string]Guild{arcGuild: {Ingest: true}, arcOpGuild: {Ingest: true}},
			Operator: Operator{Guild: arcOpGuild, Channels: []string{arcOperator}},
		},
		Metrics: NewArchiveMetrics(nil),
		Queue:   4,
	}
	a.SetBot(User{ID: arcBot})
	return a
}

func archiveEvent(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func drain(a *Archiver) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a.Run(ctx) // A cancelled Run writes what is queued, then returns.
}

func TestArchiverLiveEvents(t *testing.T) {
	store := &fakeArchive{}
	a := newTestArchiver(store)
	msg := func(guild, channel, id string, author map[string]any, content string) json.RawMessage {
		return archiveEvent(t, map[string]any{
			"id": id, "guild_id": guild, "channel_id": channel, "type": 0, "author": author,
			"content": content, "timestamp": "2026-11-27T10:00:00Z",
			"attachments": []map[string]string{{"filename": "plan.pdf"}},
		})
	}
	joe := map[string]any{"id": "1501965852042339999", "username": "joe", "global_name": "Joe"}
	a.Event("MESSAGE_CREATE", msg(arcGuild, arcChannel, "1501965852042340001", joe, "hi <#"+arcChannel+">"))
	// Bosun's own reply is kept and marked; another bot's is not.
	a.Event("MESSAGE_CREATE", msg(arcGuild, arcChannel, "1501965852042340002", map[string]any{"id": arcBot, "username": "bosun", "bot": true}, "answer"))
	a.Event("MESSAGE_CREATE", msg(arcGuild, arcChannel, "1501965852042340003", map[string]any{"id": "7", "username": "other", "bot": true}, "spam"))
	drain(a)
	// Operator channels, their threads and unknown channels in the
	// operator's server are never archived; its other channels are.
	a.Event("MESSAGE_CREATE", msg(arcOpGuild, arcOperator, "1290668195249918001", joe, "private"))
	a.Event("MESSAGE_CREATE", msg(arcOpGuild, arcOpThread, "1290668195249918002", joe, "private"))
	a.Event("MESSAGE_CREATE", msg(arcOpGuild, "1290668195249917555", "1290668195249918003", joe, "unknown thread"))
	a.Event("MESSAGE_CREATE", msg(arcOpGuild, arcOpOther, "1290668195249918004", joe, "public"))
	// A server off the allowlist.
	a.Event("MESSAGE_CREATE", msg("999999999999999999", arcChannel, "1501965852042340005", joe, "elsewhere"))
	drain(a)
	if len(store.rows) != 3 {
		t.Fatalf("rows: %+v", store.rows)
	}
	first := store.rows[0]
	if first.Content != "hi #general [attachment: plan.pdf]" || first.AuthorName != "joe (Joe)" || first.ChannelName != "general" || first.Bosun {
		t.Fatalf("first row: %+v", first)
	}
	if !store.rows[1].Bosun || store.rows[1].Content != "answer [attachment: plan.pdf]" {
		t.Fatalf("Bosun's row: %+v", store.rows[1])
	}
	if store.rows[2].Content != "public [attachment: plan.pdf]" {
		t.Fatalf("operator server row: %+v", store.rows[2])
	}

	edited := "2026-11-27T11:00:00Z"
	a.Event("MESSAGE_UPDATE", archiveEvent(t, map[string]any{
		"id": "1501965852042340001", "guild_id": arcGuild, "channel_id": arcChannel,
		"type": 0, "author": joe, "content": "hi again", "edited_timestamp": edited,
	}))
	// An embed unfurl is not an edit.
	a.Event("MESSAGE_UPDATE", archiveEvent(t, map[string]any{"id": "1501965852042340001", "guild_id": arcGuild, "channel_id": arcChannel, "embeds": []any{map[string]any{}}}))
	a.Event("MESSAGE_DELETE", archiveEvent(t, map[string]any{"id": "1501965852042340001", "guild_id": arcGuild, "channel_id": arcChannel}))
	a.Event("MESSAGE_DELETE_BULK", archiveEvent(t, map[string]any{"ids": []string{"1", "2"}, "guild_id": arcGuild, "channel_id": arcChannel}))
	drain(a)
	// In an operator channel, or an unknown channel of the operator's server,
	// an edit is not stored. A delete clears a held row and leaves no
	// tombstone.
	for _, c := range []string{arcOperator, arcOpThread, "1290668195249917555"} {
		a.Event("MESSAGE_UPDATE", archiveEvent(t, map[string]any{
			"id": "1290668195249918001", "guild_id": arcOpGuild, "channel_id": c,
			"type": 0, "author": joe, "content": "private again", "edited_timestamp": edited,
		}))
	}
	a.Event("MESSAGE_DELETE", archiveEvent(t, map[string]any{"id": "1290668195249918001", "guild_id": arcOpGuild, "channel_id": arcOperator}))
	// A server off the allowlist.
	a.Event("MESSAGE_DELETE", archiveEvent(t, map[string]any{"id": "1501965852042340005", "guild_id": "999999999999999999", "channel_id": arcChannel}))
	drain(a)
	if len(store.edits) != 1 || store.edits[0].Content != "hi again" || store.edits[0].EditedAt.Format(time.RFC3339) != edited {
		t.Fatalf("edits: %+v", store.edits)
	}
	if len(store.deletes) != 2 || store.deletes[0][0] != "1501965852042340001" || len(store.deletes[1]) != 2 {
		t.Fatalf("deletes: %+v", store.deletes)
	}
	if len(store.clears) != 1 || store.clears[0][0] != "1290668195249918001" {
		t.Fatalf("clears: %+v", store.clears)
	}
}

func TestArchiverDropsWhenTheQueueIsFull(t *testing.T) {
	store := &fakeArchive{}
	a := newTestArchiver(store)
	for i := range 6 {
		a.Event("MESSAGE_DELETE", archiveEvent(t, map[string]any{"id": snowflakeAt(time.Now(), i), "guild_id": arcGuild, "channel_id": arcChannel}))
	}
	if got := testutil.ToFloat64(a.Metrics.Dropped); got != 2 {
		t.Fatalf("dropped %v, want 2", got)
	}
	drain(a)
	if len(store.deletes) != 4 {
		t.Fatalf("deletes %d", len(store.deletes))
	}
}

func TestArchiverPage(t *testing.T) {
	store := &fakeArchive{}
	a := newTestArchiver(store)
	read := archive.SnowflakeTime("1501965852042340010").Add(time.Hour)
	a.Now = func() time.Time { return read }
	c := Channel{ID: arcChannel, Name: "general", ParentID: "1501965852042330000"} // Its category.
	page := []HistoryMessage{
		{Message: Message{ID: "1501965852042340010", Author: User{ID: "5", Username: "sam"}, Content: "newest"}},
		{Message: Message{ID: "1501965852042340009", Author: User{ID: "5", Username: "sam"}, Type: 7}}, // a join
		{
			Message:    Message{ID: "1501965852042340008", Author: User{ID: arcBot, Username: "bosun", Bot: true}},
			Components: []Component{{Type: componentText, Content: "a reply"}},
		},
	}
	a.Page(context.Background(), arcGuild, c, "", page)
	a.Page(context.Background(), arcGuild, c, "1501965852042340100", page)
	if len(store.rows) != 4 || store.rows[1].Content != "a reply" || !store.rows[1].Bosun || store.rows[1].ThreadParentID != "" {
		t.Fatalf("rows: %+v", store.rows)
	}
	// The newest page reconciles up to a few minutes before the read, so it
	// covers a deleted newest message; a later page up to just before its
	// cursor.
	want := [][2]string{{"1501965852042340008", archive.IDAt(read.Add(-5 * time.Minute))}, {"1501965852042340008", "1501965852042340099"}}
	if len(store.reconciles) != 2 || store.reconciles[0] != want[0] || store.reconciles[1] != want[1] {
		t.Fatalf("reconciles: %v", store.reconciles)
	}
	a.Page(context.Background(), arcGuild, Channel{ID: "1501965852042331001", ParentID: arcChannel, Type: 11}, "1501965852042340100", page[2:])
	if got := store.rows[4]; got.ThreadParentID != arcChannel {
		t.Fatalf("a thread's row: %+v", got)
	}
	store.rows, store.reconciles = store.rows[:4], store.reconciles[:2]
	// An operator channel's page is not archived, and its start is not
	// reconciled.
	a.Page(context.Background(), arcOpGuild, Channel{ID: arcOpThread, ParentID: arcOperator, Type: 11}, "", page)
	a.Start(context.Background(), arcOpGuild, Channel{ID: arcOpThread, ParentID: arcOperator, Type: 11}, "")
	if len(store.rows) != 4 || len(store.reconciles) != 2 {
		t.Fatalf("operator page archived: %+v, %v", store.rows, store.reconciles)
	}
	// A failed write skips the reconcile, so nothing is marked deleted on a
	// page that was not stored.
	store.fail = 1
	a.Page(context.Background(), arcGuild, c, "", page)
	if len(store.reconciles) != 2 {
		t.Fatalf("reconciled after a failed write: %v", store.reconciles)
	}
	// A message sent just before the read is not missing. The time counts from
	// the read: here the write takes an hour.
	at := archive.SnowflakeTime("1501965852042340010")
	a.Now = func() time.Time { return at }
	store.onUpsert = func() { at = at.Add(time.Hour) }
	a.Page(context.Background(), arcGuild, c, "", page)
	if got := store.reconciles[2]; got != [2]string{"1501965852042340008", archive.IDAt(at.Add(-65 * time.Minute))} {
		t.Fatalf("reconcile of a page just written: %v", got)
	}
}

// partHistory is a fakeHistory whose answers a test replaces.
type partHistory struct {
	*fakeHistory
	before func(before string) ([]HistoryMessage, error)
	first  func() ([]HistoryMessage, error)
	reads  func(channelID string) (bool, error)
}

func (p *partHistory) MessagesBefore(ctx context.Context, c, before string) ([]HistoryMessage, error) {
	if p.before != nil {
		return p.before(before)
	}
	return p.fakeHistory.MessagesBefore(ctx, c, before)
}

func (p *partHistory) MessagesAfter(ctx context.Context, c, after string) ([]HistoryMessage, error) {
	if after != "0" {
		return nil, errors.New("the walk asked for messages after " + after)
	}
	if p.first != nil {
		return p.first()
	}
	return p.fakeHistory.MessagesAfter(ctx, c, after)
}

func (p *partHistory) ReadsHistory(ctx context.Context, c string) (bool, error) {
	if p.reads != nil {
		return p.reads(c)
	}
	return p.fakeHistory.ReadsHistory(ctx, c)
}

// emptyThen answers the first read with no message, and the next ones with page
// and err.
func emptyThen(page []HistoryMessage, err error) func(string) ([]HistoryMessage, error) {
	reads := 0
	return func(string) ([]HistoryMessage, error) {
		if reads++; reads == 1 {
			return nil, nil
		}
		return page, err
	}
}

// A walk clears the archived messages older than the channel's first one, and
// those of an emptied channel, only when Discord shows that it read the whole
// channel. Without the permission to read the history, Discord returns an
// empty page, and the archive must keep its messages.
func TestBackfillClearsTheArchiveBeforeAChannelsStart(t *testing.T) {
	const id0, id1, id2, id3 = "1501965852042340000", "1501965852042340001", "1501965852042340002", "1501965852042340003"
	const arcParent = "1501965852042330000" // The category of the channel.
	now := day(17, 21)
	page := []HistoryMessage{msg(id3, "ann", day(15, 3), "c"), msg(id2, "ann", day(15, 2), "b"), msg(id1, "ann", day(15, 1), "a")}
	status := func(code int, body string) error { return &HTTPError{Status: code, Body: body} }
	settled := archive.IDAt(now.Add(-5 * time.Minute))
	for _, tc := range []struct {
		name     string
		messages []HistoryMessage
		last     string
		thread   bool
		src      partHistory
		want     string // the newest ID that Start covers; empty: no Start
		wantErr  bool
	}{
		{name: "whole channel", messages: page, last: id3, want: id0},
		{name: "older messages remain", messages: page, last: id3, src: partHistory{
			before: func(before string) ([]HistoryMessage, error) {
				if before == "" {
					return page[:2], nil
				}
				return nil, nil
			},
		}},
		{name: "permission lost in the walk", messages: page, last: id3, src: partHistory{
			first: func() ([]HistoryMessage, error) { return nil, nil },
		}},
		{name: "first page forbidden", messages: page, last: id3, src: partHistory{
			first: func() ([]HistoryMessage, error) { return nil, status(http.StatusForbidden, "") },
		}},
		{name: "first message deleted since", messages: page, last: id3, src: partHistory{
			first: func() ([]HistoryMessage, error) { return page[:2], nil },
		}},
		{name: "first page fails", messages: page, last: id3, wantErr: true, src: partHistory{
			first: func() ([]HistoryMessage, error) { return nil, status(http.StatusBadGateway, "") },
		}},
		{name: "emptied channel", last: id3, want: settled},
		{name: "emptied thread", last: id3, thread: true, want: settled, src: partHistory{
			reads: func(c string) (bool, error) { return c == arcParent, nil },
		}},
		{name: "new channel", src: partHistory{
			reads: func(string) (bool, error) { return false, errors.New("a call for a channel that never held a message") },
		}},
		{name: "history not allowed", messages: page, last: id3, src: partHistory{
			before: func(string) ([]HistoryMessage, error) { return nil, nil },
			reads:  func(string) (bool, error) { return false, nil },
		}},
		{name: "permission check fails", last: id3, wantErr: true, src: partHistory{
			reads: func(string) (bool, error) { return false, status(http.StatusBadGateway, "") },
		}},
		{name: "permission back after the walk", messages: page, last: id3, src: partHistory{
			before: emptyThen(page, nil),
		}},
		{name: "second look fails", messages: page, last: id3, wantErr: true, src: partHistory{
			before: emptyThen(nil, status(http.StatusBadGateway, "")),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := tc.src
			c := Channel{ID: arcChannel, Name: "general", LastMessageID: tc.last, ParentID: arcParent}
			if tc.thread {
				c.Type = 11
			}
			src.fakeHistory = &fakeHistory{
				channels: map[string][]Channel{arcGuild: {c}},
				messages: map[string][]HistoryMessage{arcChannel: tc.messages},
			}
			store := &fakeArchive{}
			im := newImporter(src.fakeHistory, &fakeDocs{}, map[string]Guild{arcGuild: {History: true}})
			im.Source = &src
			im.Archive = newTestArchiver(store)
			im.Archive.Now = func() time.Time { return now }
			_, err := im.Run(context.Background())
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want error %v", err, tc.wantErr)
			}
			var got string
			for _, r := range store.reconciles {
				if r[0] == "" {
					got = r[1]
				}
			}
			if got != tc.want {
				t.Errorf("start reconciled up to %q, want %q (%v)", got, tc.want, store.reconciles)
			}
		})
	}
}

// Without the permission, Discord refuses the list of archived threads.
func TestRESTReadsHistory(t *testing.T) {
	status := http.StatusOK
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Method + " " + r.URL.RequestURI()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"threads": [], "has_more": false}`))
	}))
	defer srv.Close()
	r := &REST{Base: srv.URL, Token: func() (string, error) { return "t", nil }}
	for _, tc := range []struct {
		status      int
		ok, wantErr bool
	}{{http.StatusOK, true, false}, {http.StatusForbidden, false, false}, {http.StatusNotFound, false, false}, {http.StatusBadGateway, false, true}} {
		status = tc.status
		if ok, err := r.ReadsHistory(context.Background(), "c1"); ok != tc.ok || (err != nil) != tc.wantErr {
			t.Errorf("HTTP %d: %v, %v", tc.status, ok, err)
		}
	}
	if got != "GET /channels/c1/threads/archived/public?limit=100" {
		t.Errorf("call = %q", got)
	}
}

// Only a list without a message is an empty page.
func TestRESTReadsAnEmptyPage(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
	defer srv.Close()
	r := &REST{Base: srv.URL, Token: func() (string, error) { return "t", nil }}
	for _, tc := range []struct {
		body    string
		wantErr bool
	}{{"[]", false}, {"", true}, {"null", true}, {"{}", true}} {
		body = tc.body
		before, err := r.MessagesBefore(context.Background(), "c1", "")
		after, aerr := r.MessagesAfter(context.Background(), "c1", "0")
		if len(before)+len(after) != 0 || (err != nil) != tc.wantErr || (aerr != nil) != tc.wantErr {
			t.Errorf("%q: %v, %v; %v, %v", tc.body, before, err, after, aerr)
		}
	}
}

// The log names the channel of cleared messages, and how many they are.
func TestTheArchiveLogsWhatABackfillClears(t *testing.T) {
	var log strings.Builder
	a := newTestArchiver(&fakeArchive{})
	a.Log = slog.New(slog.NewTextHandler(&log, nil))
	a.Start(context.Background(), arcGuild, Channel{ID: arcChannel}, "")
	if got := log.String(); !strings.Contains(got, "archive messages cleared") || !strings.Contains(got, "channel="+arcChannel+" messages=1") {
		t.Errorf("log = %s", got)
	}
}

// A page of 100 long messages is over 1 MiB.
func TestRESTReadsALargePage(t *testing.T) {
	page, err := json.Marshal(slices.Repeat([]map[string]string{{"id": "1", "content": strings.Repeat("🐦", 4000)}}, 100))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(page) }))
	defer srv.Close()
	r := &REST{Base: srv.URL, Token: func() (string, error) { return "t", nil }}
	if got, err := r.MessagesBefore(context.Background(), "c1", ""); err != nil || len(got) != 100 {
		t.Errorf("%d messages, %v", len(got), err)
	}
}
