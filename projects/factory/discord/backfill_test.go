package discord

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// failingHistory fails a server's channel list while fail is set.
type failingHistory struct {
	*fakeHistory
	mu   sync.Mutex
	fail map[string]bool
}

func (f *failingHistory) GuildChannels(ctx context.Context, g string) ([]Channel, error) {
	f.mu.Lock()
	bad := f.fail[g]
	f.mu.Unlock()
	if bad {
		return nil, errors.New("discord: HTTP 500")
	}
	return f.fakeHistory.GuildChannels(ctx, g)
}

func (f *failingHistory) set(g string, bad bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[g] = bad
}

// clock is the Backfill's fake wait: each call to After reports the end of
// a pass on waits, and the next pass starts on a send to ticks.
type clock struct {
	waits chan time.Duration
	ticks chan time.Time
}

func newClock() *clock {
	return &clock{waits: make(chan time.Duration, 1), ticks: make(chan time.Time)}
}

func (c *clock) After(d time.Duration) <-chan time.Time {
	c.waits <- d
	return c.ticks
}

func (c *clock) passEnded(t *testing.T) time.Duration {
	t.Helper()
	select {
	case d := <-c.waits:
		return d
	case <-time.After(5 * time.Second):
		t.Fatal("no backfill pass ended")
		return 0
	}
}

type backfillRig struct {
	src     *failingHistory
	docs    *fakeDocs
	metrics *BackfillMetrics
	clock   *clock
	b       *Backfill
	ready   chan struct{}
	done    chan struct{}
	cancel  context.CancelFunc
}

func newBackfillRig(t *testing.T, guilds map[string]Guild) *backfillRig {
	t.Helper()
	src := history()
	src.messages["c9"] = append(src.messages["c9"], msg("x0", "dee", day(13, 12), "older"))
	r := &backfillRig{
		src:     &failingHistory{fakeHistory: src, fail: map[string]bool{}},
		docs:    &fakeDocs{},
		metrics: NewBackfillMetrics(prometheus.NewRegistry()),
		clock:   newClock(),
		ready:   make(chan struct{}),
		done:    make(chan struct{}),
	}
	im := newImporter(src, r.docs, guilds)
	im.Source = r.src
	im.Workers = 1
	r.b = &Backfill{
		Importer: im, Interval: 3 * time.Hour, Metrics: r.metrics,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), After: r.clock.After,
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	go func() {
		defer close(r.done)
		r.b.Run(ctx, r.ready)
	}()
	t.Cleanup(func() {
		cancel()
		<-r.done
	})
	return r
}

func (r *backfillRig) count(vec *prometheus.CounterVec, labels ...string) int {
	return int(testutil.ToFloat64(vec.WithLabelValues(labels...)))
}

func TestBackfillRunsAfterReadyThenEachInterval(t *testing.T) {
	r := newBackfillRig(t, map[string]Guild{"g1": {History: true}, "g2": {History: true}})
	// Nothing runs before the gateway is ready.
	time.Sleep(20 * time.Millisecond)
	if ids := r.docs.ids(); len(ids) != 0 {
		t.Fatalf("documents before ready: %v", ids)
	}
	close(r.ready)
	if d := r.clock.passEnded(t); d != 3*time.Hour {
		t.Errorf("wait after a pass = %v, want the interval", d)
	}
	want := []string{
		"g1/discord:c1:2026-11-15:history", "g1/discord:c1:2026-11-16:history", "g1/discord:t1:2026-11-14:history",
		"g2/discord:c9:2026-11-13:history", "g2/discord:c9:2026-11-14:history",
	}
	if got := r.docs.ids(); !slices.Equal(got, want) {
		t.Fatalf("documents = %v, want %v", got, want)
	}
	if r.count(r.metrics.Documents, "g1", "retained") != 3 || r.count(r.metrics.Passes, "success") != 1 {
		t.Errorf("first pass metrics: g1 retained %d, passes %d",
			r.count(r.metrics.Documents, "g1", "retained"), r.count(r.metrics.Passes, "success"))
	}
	if v := testutil.ToFloat64(r.metrics.CaughtUp.WithLabelValues("g1")); v != 0 {
		t.Errorf("caught up after a pass that retained = %v, want 0", v)
	}
	if testutil.ToFloat64(r.metrics.LastFinished) == 0 {
		t.Error("last pass finish time not set")
	}

	// A new day finished: the next pass stores only it and skips the rest.
	r.src.messages["c1"] = append([]HistoryMessage{msg("m10", "ann", day(18, 8), "today")}, r.src.messages["c1"]...)
	r.b.Importer.Now = func() time.Time { return day(18, 21) }
	r.clock.ticks <- time.Time{}
	r.clock.passEnded(t)
	if !slices.Contains(r.docs.ids(), "g1/discord:c1:2026-11-17:history") || len(r.docs.ids()) != 6 {
		t.Fatalf("second pass documents = %v", r.docs.ids())
	}
	if got := r.count(r.metrics.Documents, "g1", "skipped"); got != 3 {
		t.Errorf("g1 skipped = %d, want the 3 stored days", got)
	}
	if v := testutil.ToFloat64(r.metrics.CaughtUp.WithLabelValues("g2")); v != 1 {
		t.Errorf("g2 caught up = %v, want 1: its pass retained nothing", v)
	}

	// Cancel stops the loop while it waits.
	r.cancel()
	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
		t.Fatal("backfill did not stop on cancel")
	}
}

// GUILD_CREATE comes after READY: a pass waits for it, so stored text names
// channels. A server that never comes fails and stores nothing.
func TestBackfillWaitsForTheServersNames(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after int // the wait that GUILD_CREATE ends; 0: it never comes
		waits int
		want  string
	}{
		{"server arrives", 3, 3, "ann (2026-11-15T09:00:00Z): see #plans"},
		{"server never arrives", 0, 30, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := &fakeHistory{
				channels: map[string][]Channel{"g1": {{ID: "c1", Name: "general"}}},
				messages: map[string][]HistoryMessage{"c1": {msg("m1", "ann", day(15, 9), "see <#77>")}},
			}
			docs := &fakeDocs{}
			im := newImporter(src, docs, map[string]Guild{"g1": {History: true}})
			im.Places = &Places{}
			im.Places.Learn("g1", User{ID: "ann", Username: "ann"}) // A message comes before the server.
			waits := 0
			im.Sleep = func(context.Context, time.Duration) error {
				if waits++; waits == tc.after {
					im.Places.Apply("GUILD_CREATE", []byte(`{"id": "g1", "name": "s", "channels": [{"id": "77", "name": "plans"}]}`))
				}
				return nil
			}
			var log strings.Builder
			b := &Backfill{Importer: im, Log: slog.New(slog.NewTextHandler(&log, nil))}
			b.pass(context.Background())
			if got := docs.docs["g1/discord:c1:2026-11-15:history"].Content; got != tc.want || waits != tc.waits {
				t.Errorf("stored %q after %d waits, want %q after %d", got, waits, tc.want, tc.waits)
			}
			if failed := strings.Contains(log.String(), "failed=true"); failed != (tc.want == "") {
				t.Errorf("log = %s", log.String())
			}
		})
	}
}

func TestBackfillSurvivesAFailingServer(t *testing.T) {
	r := newBackfillRig(t, map[string]Guild{"g1": {History: true}, "g2": {History: true}})
	r.src.set("g1", true)
	close(r.ready)
	r.clock.passEnded(t)
	// g2 still imports in the failed pass.
	if got := r.docs.ids(); !slices.Equal(got, []string{"g2/discord:c9:2026-11-13:history", "g2/discord:c9:2026-11-14:history"}) {
		t.Fatalf("documents after a failed server = %v", got)
	}
	if r.count(r.metrics.Passes, "failure") != 1 {
		t.Errorf("failed passes = %d, want 1", r.count(r.metrics.Passes, "failure"))
	}
	r.src.set("g1", false)
	r.clock.ticks <- time.Time{}
	r.clock.passEnded(t)
	if len(r.docs.ids()) != 5 || r.count(r.metrics.Passes, "success") != 1 {
		t.Fatalf("retry pass: documents %v, successes %d", r.docs.ids(), r.count(r.metrics.Passes, "success"))
	}
}

func TestBackfillSkipsDaysTheIngestorStored(t *testing.T) {
	r := newBackfillRig(t, map[string]Guild{
		"g1": {History: true, Ingest: true, IngestSince: "2026-11-16"},
		"g2": {History: true},
	})
	// g1: a tagged turn's live document on 2026-11-15, before ingestSince,
	// and the ingestor's on 2026-11-16. g2 (no ingest): a tagged turn.
	_ = r.docs.RetainDocument(context.Background(), "g1", NewRetain("c1", day(15, 10), "ann: tagged"))
	_ = r.docs.RetainDocument(context.Background(), "g1", NewRetain("c1", day(16, 10), "ann: ingested"))
	_ = r.docs.RetainDocument(context.Background(), "g2", NewRetain("c9", day(14, 10), "dee: tagged"))
	close(r.ready)
	r.clock.passEnded(t)
	ids := r.docs.ids()
	if !slices.Contains(ids, "g1/discord:c1:2026-11-15:history") {
		t.Errorf("a day before ingestSince lost its full history: %v", ids)
	}
	if slices.Contains(ids, "g1/discord:c1:2026-11-16:history") {
		t.Errorf("an ingested day was imported again: %v", ids)
	}
	if !slices.Contains(ids, "g2/discord:c9:2026-11-14:history") {
		t.Errorf("a server without ingest lost its day: %v", ids)
	}
	// Without ingestSince the live document is never trusted.
	if (Guild{Ingest: true}).ingestedLive(day(16, 0)) {
		t.Error("ingest without ingestSince skipped a day")
	}
}

type panickingDocs struct{ fakeDocs }

func (p *panickingDocs) RetainDocument(context.Context, string, RetainItem) error {
	panic("store broke")
}

// A panic in a worker fails the run; it does not end the process.
func TestImportTurnsAWorkerPanicIntoAnError(t *testing.T) {
	im := newImporter(history(), nil, map[string]Guild{"g1": {History: true}})
	im.Store = &panickingDocs{}
	im.Workers = 1
	_, err := im.RunGuild(context.Background(), "g1")
	if err == nil || !strings.Contains(err.Error(), "panic: store broke") {
		t.Fatalf("err = %v, want the panic as an error", err)
	}
}

func TestParsePolicyChecksIngestSince(t *testing.T) {
	base := `"userLimit":{"count":1,"window":"1h"},"guildLimit":{"count":1,"window":"1h"},"globalLimit":{"count":1,"window":"1h"}`
	if _, err := ParsePolicy([]byte(`{"guilds":{"1":{"ingest":true,"ingestSince":"2026-11-26"}},` + base + `}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := ParsePolicy([]byte(`{"guilds":{"1":{"ingest":true,"ingestSince":"26/11/2026"}},` + base + `}`)); err == nil {
		t.Error("a bad ingestSince was accepted")
	}
}

// Every Discord read and Hindsight call waits for Pace first.
func TestBackfillPacesEveryCall(t *testing.T) {
	src := history()
	src.channels["g1"] = append(src.channels["g1"], Channel{ID: "c3", Name: "emptied", LastMessageID: "gone"})
	docs := &countingDocs{}
	docs.put("g1", "discord:c1:2026-11-16", "c1", "ann (2026-11-16T10:00:01Z): deleted\nann (2026-11-16T10:00:00Z): kept")
	docs.put("g1", "discord:c3:2026-11-16", "c3", "ann (2026-11-16T10:00:00Z): deleted")
	im := newImporter(src, nil, map[string]Guild{"g1": {History: true}})
	im.Store = docs
	im.Workers = 1
	counted := &countingHistory{fakeHistory: src}
	im.Source = counted
	var paces int
	im.Pace = func(ctx context.Context) error {
		paces++
		return ctx.Err()
	}
	if _, err := im.RunGuild(context.Background(), "g1"); err != nil {
		t.Fatal(err)
	}
	calls := counted.calls + docs.calls
	if calls == 0 || paces != calls {
		t.Errorf("paces = %d, calls = %d: each call needs one pace", paces, calls)
	}
	// Two older texts, and the text of each of four writes.
	if docs.lists != 3 || docs.reads != 6 || docs.writes != 7 {
		t.Errorf("%d lists, %d reads and %d writes: not each kind of call was counted", docs.lists, docs.reads, docs.writes)
	}
	// A pace that fails (the pass is cancelled) stops the run.
	im.Pace = func(context.Context) error { return context.Canceled }
	if _, err := im.RunGuild(context.Background(), "g1"); !errors.Is(err, context.Canceled) {
		t.Errorf("run with a failing pace = %v", err)
	}
	if _, err := im.RunGuild(context.Background(), "g9"); err == nil {
		t.Error("a server without history ran")
	}
}

type countingHistory struct {
	*fakeHistory
	calls int
}

func (c *countingHistory) GuildChannels(ctx context.Context, g string) ([]Channel, error) {
	c.calls++
	return c.fakeHistory.GuildChannels(ctx, g)
}

func (c *countingHistory) Threads(ctx context.Context, g string, ch []Channel) ([]Channel, error) {
	c.calls++
	return c.fakeHistory.Threads(ctx, g, ch)
}

func (c *countingHistory) MessagesBefore(ctx context.Context, ch, before string) ([]HistoryMessage, error) {
	c.calls++
	return c.fakeHistory.MessagesBefore(ctx, ch, before)
}

func (c *countingHistory) MessagesAfter(ctx context.Context, ch, after string) ([]HistoryMessage, error) {
	c.calls++
	return c.fakeHistory.MessagesAfter(ctx, ch, after)
}

func (c *countingHistory) ReadsHistory(ctx context.Context, ch string) (bool, error) {
	c.calls++
	return c.fakeHistory.ReadsHistory(ctx, ch)
}

type countingDocs struct {
	fakeDocs
	calls int
}

func (c *countingDocs) ChannelDocuments(ctx context.Context, g, ch string, offset int) ([]StoredDocument, error) {
	c.calls++
	return c.fakeDocs.ChannelDocuments(ctx, g, ch, offset)
}

func (c *countingDocs) DocumentText(ctx context.Context, g, id string) (string, error) {
	c.calls++
	return c.fakeDocs.DocumentText(ctx, g, id)
}

func (c *countingDocs) DeleteDocument(ctx context.Context, g, id string) error {
	c.calls++
	return c.fakeDocs.DeleteDocument(ctx, g, id)
}

func (c *countingDocs) RetainDocument(ctx context.Context, g string, item RetainItem) error {
	c.calls++
	return c.fakeDocs.RetainDocument(ctx, g, item)
}
