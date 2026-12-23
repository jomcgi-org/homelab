package discord

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeHistory serves channels newest first, in pages of two.
type fakeHistory struct {
	channels  map[string][]Channel
	threads   map[string][]Channel
	messages  map[string][]HistoryMessage // newest first
	forbidden map[string]bool
	broken    map[string]bool // channels whose history read fails
	status    int             // of a broken channel's answer; 0 is HTTP 502
}

func (f *fakeHistory) GuildChannels(_ context.Context, g string) ([]Channel, error) {
	return f.channels[g], nil
}

func (f *fakeHistory) Threads(_ context.Context, g string, _ []Channel) ([]Channel, error) {
	return f.threads[g], nil
}

func (f *fakeHistory) MessagesBefore(_ context.Context, c, before string) ([]HistoryMessage, error) {
	if f.forbidden[c] {
		return nil, &HTTPError{Status: http.StatusForbidden}
	}
	if f.broken[c] {
		return nil, &HTTPError{Status: cmp.Or(f.status, http.StatusBadGateway)}
	}
	all := f.messages[c]
	start := 0
	if before != "" {
		for i, m := range all {
			if m.ID == before {
				start = i + 1
			}
		}
	}
	end := min(start+2, len(all))
	return all[start:end], nil
}

// MessagesAfter serves the channel's oldest page: the walk asks for no other.
func (f *fakeHistory) MessagesAfter(_ context.Context, c, _ string) ([]HistoryMessage, error) {
	all := f.messages[c]
	return all[max(len(all)-2, 0):], nil
}

func (f *fakeHistory) ReadsHistory(_ context.Context, c string) (bool, error) {
	return !f.forbidden[c], nil
}

type fakeDocs struct {
	mu                   sync.Mutex
	docs                 map[string]RetainItem // guild/document ID
	lists, reads, writes int
}

// put stores a document as an earlier bridge left it.
func (f *fakeDocs) put(g, id, channel, text string) {
	item := NewRetain(channel, day(1, 0), text)
	item.DocumentID = id
	_ = f.RetainDocument(context.Background(), g, item)
}

func (f *fakeDocs) ChannelDocuments(_ context.Context, g, channel string, offset int) ([]StoredDocument, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists++
	var out []StoredDocument
	for k, item := range f.docs {
		if id, ok := strings.CutPrefix(k, g+"/"); ok && slices.Contains(item.Tags, "channel:"+channel) {
			out = append(out, StoredDocument{ID: id, Hash: fmt.Sprintf("%x", sha256.Sum256([]byte(item.Content)))})
		}
	}
	slices.SortFunc(out, func(a, b StoredDocument) int { return strings.Compare(a.ID, b.ID) })
	return out[min(offset, len(out)):min(offset+500, len(out))], nil
}

func (f *fakeDocs) DocumentText(_ context.Context, g, id string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return f.docs[g+"/"+id].Content, nil
}

func (f *fakeDocs) DeleteDocument(_ context.Context, g, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes++
	delete(f.docs, g+"/"+id)
	return nil
}

// hindsightDeletes is what Hindsight 1.2.1 deletes from a text: control
// characters, and each attachment mark that the document does not own, also one
// over some lines.
var hindsightDeletes = regexp.MustCompile("[\\x00-\\x08\\x0b\\x0c\\x0e-\\x1f\\x7f]|⟦hs-att:[^⟧]*⟧")

func (f *fakeDocs) RetainDocument(_ context.Context, g string, item RetainItem) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes++
	item.Content = hindsightDeletes.ReplaceAllString(item.Content, "")
	if f.docs == nil {
		f.docs = map[string]RetainItem{}
	}
	f.docs[g+"/"+item.DocumentID] = item
	return nil
}

func (f *fakeDocs) ids() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k := range f.docs {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func msg(id, user string, at time.Time, text string) HistoryMessage {
	return HistoryMessage{Message: Message{ID: id, Author: User{ID: user, Username: user}, Content: text, Timestamp: at}}
}

func day(d, h int) time.Time { return time.Date(2026, 11, d, h, 0, 0, 0, time.UTC) }

func newImporter(src *fakeHistory, docs *fakeDocs, guilds map[string]Guild) *Importer {
	return &Importer{
		Source: src, Store: docs, Config: Config{Guilds: guilds}, BotID: "bosun",
		Workers: 2, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now: func() time.Time { return day(17, 21) },
	}
}

func history() *fakeHistory {
	bot := msg("m6", "alertbot", day(16, 9), "disk full")
	bot.Author.Bot = true
	hook := msg("m7", "hook", day(16, 9), "deployed")
	hook.WebhookID = "w"
	// Discord's own message about a new thread has the thread's name.
	system := msg("m8", "cy", day(16, 9), "plans")
	system.Type = 18
	// Bosun's replies are Components V2: empty content, a text display.
	bosun := msg("m4", "bosun", day(16, 11), "")
	bosun.Author.Bot = true
	bosun.Components = []Component{{Type: 17, Components: []Component{{Type: componentText, Content: "the code word is heron"}}}}
	pic := msg("m3", "bo", day(15, 22), "")
	pic.Attachments = []Attachment{{Filename: "boat.png"}}
	return &fakeHistory{
		channels: map[string][]Channel{
			"g1": {{ID: "c1", Name: "general", Type: 0}, {ID: "v1", Name: "voice", Type: 2}},
			"g2": {{ID: "c9", Name: "other", Type: 0}},
		},
		threads: map[string][]Channel{"g1": {{ID: "t1", Name: "plans", Type: 11, ParentID: "c1"}}},
		messages: map[string][]HistoryMessage{
			// Newest first, as Discord returns them.
			"c1": {
				msg("m9", "ann", day(17, 8), "today's message is the bridge's"),
				bosun, bot, hook, system,
				msg("m5", "ann", day(16, 10), "what is the code word?"),
				pic,
				msg("m2", "ann", day(15, 21), "first"),
			},
			"t1": {msg("t2", "cy", day(14, 12), "thread reply")},
			"c9": {msg("x1", "dee", day(14, 12), "another server")},
		},
	}
}

func TestImportStoresOneChronologicalDocumentPerChannelDay(t *testing.T) {
	docs := &fakeDocs{}
	im := newImporter(history(), docs, map[string]Guild{"g1": {History: true}, "g2": {}})
	im.Places = &Places{}
	stats, err := im.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := im.Places.Snapshot().Guilds["g1"].Channels["t1"]; got != "plans" {
		t.Errorf("the archived thread has the name %q", got)
	}
	want := []string{"g1/discord:c1:2026-11-15:history", "g1/discord:c1:2026-11-16:history", "g1/discord:t1:2026-11-14:history"}
	if got := docs.ids(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("documents = %v, want %v (no day of today, none from a server without history)", got, want)
	}
	d16 := docs.docs["g1/discord:c1:2026-11-16:history"]
	if d16.Content != "ann (2026-11-16T10:00:00Z): what is the code word?\nbosun (2026-11-16T11:00:00Z): the code word is heron" {
		t.Errorf("content = %q: oldest first; other bots, webhooks and system messages left out; Bosun kept", d16.Content)
	}
	if d16.UpdateMode != "replace" || d16.Context != "Discord #general" || d16.Timestamp != "2026-11-16T10:00:00Z" ||
		fmt.Sprint(d16.Tags) != "[channel:c1]" || fmt.Sprint(d16.ObservationScopes) != "[[channel:c1]]" {
		t.Errorf("document = %+v", d16)
	}
	if got := docs.docs["g1/discord:c1:2026-11-15:history"].Content; !strings.HasSuffix(got, "bo (2026-11-15T22:00:00Z):  [attachment: boat.png]") {
		t.Errorf("attachment line = %q", got)
	}
	if stats.Retained != 3 || stats.Channels != 2 {
		t.Errorf("stats = %+v", stats)
	}
	// A second run stores nothing new and reads no text.
	docs.reads = 0
	stats, err = newImporter(history(), docs, map[string]Guild{"g1": {History: true}}).Run(context.Background())
	if err != nil || stats.Retained != 0 || stats.Skipped != 3 || len(docs.ids()) != 3 || docs.reads != 0 {
		t.Fatalf("second run = %+v, %v, %d documents, %d reads", stats, err, len(docs.ids()), docs.reads)
	}
}

// The live bridge stores the last messages of a day after midnight, so a pass
// in that time would store them twice.
func TestImportWaitsForTheEndOfADay(t *testing.T) {
	for _, tc := range []struct {
		now  time.Time
		want int
	}{{day(17, 0).Add(maxHold + defaultIngestWindow), 1}, {day(17, 2), 2}} {
		docs := &fakeDocs{}
		im := newImporter(history(), docs, map[string]Guild{"g1": {History: true}})
		im.Now = func() time.Time { return tc.now }
		if _, err := im.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, id := range docs.ids() {
			if strings.HasPrefix(id, "g1/discord:c1:") {
				n++
			}
		}
		if n != tc.want {
			t.Errorf("at %s: %q, want %d days", tc.now.Format("15:04"), docs.ids(), tc.want)
		}
	}
}

func TestImportFiltersChannelsCapsAndSkipsUnreadableChannels(t *testing.T) {
	// A channel list admits only listed IDs, as the live bridge does: a
	// thread of a listed channel needs its own entry.
	docs := &fakeDocs{}
	src := history()
	src.channels["g1"] = append(src.channels["g1"], Channel{ID: "c2", Name: "secret", Type: 0})
	src.messages["c2"] = []HistoryMessage{msg("s1", "ann", day(10, 1), "hidden")}
	if _, err := newImporter(src, docs, map[string]Guild{"g1": {History: true, Channels: []string{"c1"}}}).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, id := range docs.ids() {
		if strings.Contains(id, "c2") || strings.Contains(id, "t1") {
			t.Fatalf("unlisted channel or thread imported: %v", docs.ids())
		}
	}
	docs = &fakeDocs{}
	if _, err := newImporter(history(), docs, map[string]Guild{"g1": {History: true, Channels: []string{"c1", "t1"}}}).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(docs.ids(), "g1/discord:t1:2026-11-14:history") {
		t.Fatalf("a listed thread was not imported: %v", docs.ids())
	}
	// The cap stops the run; the next run continues.
	docs = &fakeDocs{}
	im := newImporter(history(), docs, map[string]Guild{"g1": {History: true}})
	im.MaxDocuments, im.Workers = 1, 1
	stats, err := im.Run(context.Background())
	if !errors.Is(err, ErrCapped) || !stats.Capped || len(docs.ids()) != 1 || strings.Count(err.Error(), "cap") != 1 {
		t.Fatalf("capped run = %+v, %v, %v", stats, err, docs.ids())
	}
	im = newImporter(history(), docs, map[string]Guild{"g1": {History: true}})
	if _, err := im.Run(context.Background()); err != nil || len(docs.ids()) != 3 {
		t.Fatalf("continued run = %v, %v", err, docs.ids())
	}
	// A channel the bot cannot read is skipped.
	src = history()
	src.forbidden = map[string]bool{"c1": true}
	docs = &fakeDocs{}
	if stats, err := newImporter(src, docs, map[string]Guild{"g1": {History: true}}).Run(context.Background()); err != nil || stats.Partial != 1 || fmt.Sprint(docs.ids()) != "[g1/discord:t1:2026-11-14:history]" {
		t.Fatalf("forbidden channel run = %+v, %v, %v", stats, err, docs.ids())
	}
	// IncludeBots keeps other bots and webhooks.
	docs = &fakeDocs{}
	im = newImporter(history(), docs, map[string]Guild{"g1": {History: true}})
	im.IncludeBots = true
	if _, err := im.Run(context.Background()); err != nil || !strings.Contains(docs.docs["g1/discord:c1:2026-11-16:history"].Content, "alertbot") {
		t.Fatalf("include bots = %v, %+v", err, docs.docs["g1/discord:c1:2026-11-16:history"])
	}
}

// A channel that fails leaves the others to the run. The third one stops it:
// Discord or the store is down.
func TestImportGoesOnAfterAFailedChannel(t *testing.T) {
	docs := &fakeDocs{}
	src := history()
	src.broken = map[string]bool{"c1": true}
	im := newImporter(src, docs, map[string]Guild{"g1": {History: true}})
	im.Workers = 1
	stats, err := im.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "channel c1") || stats.Capped {
		t.Fatalf("run with a failed channel = %+v, %v", stats, err)
	}
	if got := docs.ids(); !slices.Equal(got, []string{"g1/discord:t1:2026-11-14:history"}) {
		t.Fatalf("documents = %v, want the thread behind the failed channel", got)
	}

	src = &fakeHistory{channels: map[string][]Channel{}, broken: map[string]bool{}}
	for n := range 12 {
		id := fmt.Sprint("b", n)
		src.channels["g1"] = append(src.channels["g1"], Channel{ID: id})
		src.broken[id] = true
	}
	counted := &countingHistory{fakeHistory: src}
	im = newImporter(src, docs, map[string]Guild{"g1": {History: true}})
	im.Source, im.Workers = counted, 1
	if _, err := im.Run(context.Background()); err == nil || strings.Count(err.Error(), "HTTP 502") != 3 ||
		!strings.Contains(err.Error(), "9 of 12 channels are left") || errors.Is(err, context.Canceled) {
		t.Fatalf("run without Discord = %v, want 3 failures and 9 channels left", err)
	}
	if counted.calls != 5 { // Channels, threads and 3 channels.
		t.Errorf("Discord calls = %d, want 5", counted.calls)
	}

	// An answer that Discord refuses for one channel is no outage.
	src.status = http.StatusNotFound
	if _, err := im.Run(context.Background()); err == nil || strings.Count(err.Error(), "HTTP 404") != 12 || strings.Contains(err.Error(), "left") {
		t.Fatalf("run with refused channels = %v, want 12 failures and no channel left", err)
	}
	src.status = 0

	// Failures between good channels are no outage.
	for _, id := range []string{"b2", "b5", "b8", "b11"} {
		delete(src.broken, id)
	}
	if _, err := im.Run(context.Background()); err == nil || strings.Count(err.Error(), "HTTP 502") != 8 || strings.Contains(err.Error(), "left") {
		t.Fatalf("run with some failures = %v, want 8 failures and no channel left", err)
	}
}

// The operator's channels and their threads are never imported, as the live
// bridge never ingests them.
func TestImportLeavesOutTheOperatorChannels(t *testing.T) {
	src := history()
	src.channels["g1"] = append(src.channels["g1"], Channel{ID: "op", Name: "factory", Type: 0})
	src.threads["g1"] = append(src.threads["g1"], Channel{ID: "op-t", Name: "session", Type: 11, ParentID: "op"})
	src.messages["op"] = []HistoryMessage{msg("o1", "joe", day(14, 1), "a private plan")}
	src.messages["op-t"] = []HistoryMessage{msg("o2", "joe", day(14, 1), "a private plan")}
	docs := &fakeDocs{}
	im := newImporter(src, docs, map[string]Guild{"g1": {History: true}})
	im.Config.Operator = Operator{Guild: "g1", Channels: []string{"op"}}
	if _, err := im.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{"g1/discord:c1:2026-11-15:history", "g1/discord:c1:2026-11-16:history", "g1/discord:t1:2026-11-14:history"}
	if got := docs.ids(); !slices.Equal(got, want) {
		t.Fatalf("documents = %v, want %v", got, want)
	}
}

// A live bridge document for a day does not stop that day's import: the
// two documents have different IDs.
func TestImportIsApartFromLiveDocuments(t *testing.T) {
	docs := &fakeDocs{}
	_ = docs.RetainDocument(context.Background(), "g1", NewRetain("c1", day(16, 10), "ann: tagged exchange"))
	if _, err := newImporter(history(), docs, map[string]Guild{"g1": {History: true}}).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(docs.ids(), "g1/discord:c1:2026-11-16:history") || !slices.Contains(docs.ids(), "g1/discord:c1:2026-11-16") {
		t.Fatalf("documents = %v: the live document and the day's import must both exist", docs.ids())
	}
}

// Threads come from every parent that holds them, text, announcement, forum
// and media, and active private threads the bot can see are kept.
func TestThreadsListEveryParentKind(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		switch {
		case r.URL.Path == "/guilds/g1/threads/active":
			_, _ = w.Write([]byte(`{"threads":[{"id":"p1","type":12,"parent_id":"c1"}]}`))
		case strings.HasPrefix(r.URL.Path, "/channels/f1/"):
			_, _ = w.Write([]byte(`{"threads":[{"id":"post1","type":11,"parent_id":"f1","thread_metadata":{"archive_timestamp":"2026-11-01T00:00:00Z"}}],"has_more":false}`))
		default:
			_, _ = w.Write([]byte(`{"threads":[],"has_more":false}`))
		}
	}))
	defer srv.Close()
	r := &REST{Base: srv.URL, Token: func() (string, error) { return "t", nil }}
	got, err := r.Threads(context.Background(), "g1", []Channel{
		{ID: "c1", Type: 0}, {ID: "f1", Type: 15}, {ID: "m1", Type: 16}, {ID: "v1", Type: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, c := range got {
		ids = append(ids, c.ID)
	}
	if fmt.Sprint(ids) != "[p1 post1]" {
		t.Errorf("threads = %v", ids)
	}
	want := "/guilds/g1/threads/active /channels/c1/threads/archived/public /channels/f1/threads/archived/public /channels/m1/threads/archived/public"
	if strings.Join(paths, " ") != want {
		t.Errorf("paths = %v", paths)
	}
	if !historyChannelTypes[12] {
		t.Error("private threads are not imported")
	}
}

// flakyDocs fails the first retains of each document, as a slow Hindsight
// does, and can store the document anyway (a client timeout that the server
// finished).
type flakyDocs struct {
	fakeDocs
	failures    int
	err         error
	storeAnyway bool
	calls       map[string]int
}

func (f *flakyDocs) RetainDocument(ctx context.Context, g string, item RetainItem) error {
	f.mu.Lock()
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[item.DocumentID]++
	n := f.calls[item.DocumentID]
	f.mu.Unlock()
	if n <= f.failures {
		if f.storeAnyway {
			_ = f.fakeDocs.RetainDocument(ctx, g, item)
		}
		return f.err
	}
	return f.fakeDocs.RetainDocument(ctx, g, item)
}

func TestImportRetriesTransientRetainFailures(t *testing.T) {
	timeout := fmt.Errorf("Post: %w", context.DeadlineExceeded)
	cases := []struct {
		name      string
		docs      *flakyDocs
		retries   int
		wantErr   bool
		wantCalls int
	}{
		{"timeout then success", &flakyDocs{failures: 2, err: timeout}, 4, false, 3},
		{"server finished the timed-out retain", &flakyDocs{failures: 1, err: timeout, storeAnyway: true}, 4, false, 1},
		{"5xx then success", &flakyDocs{failures: 2, err: &StatusError{Status: 503}}, 4, false, 3},
		{"retries run out", &flakyDocs{failures: 9, err: timeout}, 2, true, 3},
		{"HTTP 500 then success", &flakyDocs{failures: 1, err: &StatusError{Status: 500}}, 4, false, 2},
		{"HTTP 500 gets one more try", &flakyDocs{failures: 9, err: &StatusError{Status: 500}}, 4, true, 2},
		{"4xx is not retried", &flakyDocs{failures: 1, err: &StatusError{Status: 400}}, 4, true, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := &fakeHistory{
				channels: map[string][]Channel{"g1": {{ID: "c1", Name: "general"}}},
				messages: map[string][]HistoryMessage{"c1": {msg("m1", "ann", day(15, 9), "hello")}},
			}
			im := newImporter(src, nil, map[string]Guild{"g1": {History: true}})
			im.Store = tc.docs
			im.Workers = 1
			im.RetainRetries = tc.retries
			im.Backoff = time.Second
			var waits []time.Duration
			im.Sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
			_, err := im.Run(context.Background())
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want error %v", err, tc.wantErr)
			}
			id := HistoryDocumentID("c1", day(15, 0))
			if got := tc.docs.calls[id]; got != tc.wantCalls {
				t.Errorf("retain calls = %d, want %d", got, tc.wantCalls)
			}
			for i, w := range waits {
				if want := time.Second << i; w != want {
					t.Errorf("wait %d = %v, want %v", i, w, want)
				}
			}
			if !tc.wantErr && !slices.Contains(tc.docs.ids(), "g1/"+id) {
				t.Errorf("document %s not stored: %v", id, tc.docs.ids())
			}
		})
	}
}

func TestImportStopsRetryingWhenCancelled(t *testing.T) {
	src := &fakeHistory{
		channels: map[string][]Channel{"g1": {{ID: "c1", Name: "general"}}},
		messages: map[string][]HistoryMessage{"c1": {msg("m1", "ann", day(15, 9), "hello")}},
	}
	docs := &flakyDocs{failures: 9, err: fmt.Errorf("Post: %w", context.DeadlineExceeded)}
	im := newImporter(src, nil, map[string]Guild{"g1": {History: true}})
	im.Store = docs
	im.Workers = 1
	im.RetainRetries = 4
	ctx, cancel := context.WithCancel(context.Background())
	im.Sleep = func(context.Context, time.Duration) error { cancel(); return context.Canceled }
	if _, err := im.Run(ctx); err == nil {
		t.Fatal("cancelled run returned no error")
	}
	if got := docs.calls[HistoryDocumentID("c1", day(15, 0))]; got != 1 {
		t.Errorf("retain calls = %d, want 1", got)
	}
}
