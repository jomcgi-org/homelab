package main

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/pgtest"

	"github.com/lib/pq"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/jomcgi/homelab/projects/factory/reviewer/review"
)

const ownApp = 77

type memStore struct {
	mu    sync.Mutex
	rows  []fact
	saved int64
}

func (s *memStore) add(kind string, key []any, data map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows = append(s.rows, fact{Kind: kind, Key: key, Data: data, Version: int64(len(s.rows) + 1), Received: time.Now()})
}

func (s *memStore) checkpoint(context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saved, nil
}

func (s *memStore) latest(context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return int64(len(s.rows)), nil
}

func (s *memStore) facts(_ context.Context, after int64, limit int) ([]fact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []fact
	for _, f := range s.rows {
		if f.Version > after && len(out) < limit {
			out = append(out, f)
		}
	}
	return out, nil
}

func (s *memStore) save(_ context.Context, v int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saved = max(s.saved, v)
	return nil
}

func (s *memStore) checkpointNow() int64 {
	v, _ := s.checkpoint(context.Background())
	return v
}

// fakeEngine records passes. github is state only a full pass reads, like
// a change whose webhook delivery was lost.
type fakeEngine struct {
	onTick     func(review.Focus)
	mu         sync.Mutex
	reconciles int
	focused    []review.Focus
	incomplete bool
	github     []int
	seen       map[int]bool
	freed      chan struct{}
}

func newFakeEngine() *fakeEngine {
	return &fakeEngine{seen: map[int]bool{}, freed: make(chan struct{}, 1)}
}

func (e *fakeEngine) Reconcile(context.Context) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.reconciles++
	for _, n := range e.github {
		e.seen[n] = true
	}
	return true
}

// OpenPRs starts a reconcile in chunks; it counts as a reconcile.
func (e *fakeEngine) OpenPRs(context.Context) ([]int, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.reconciles++
	return append([]int(nil), e.github...), true
}

func (e *fakeEngine) TickFocus(_ context.Context, f review.Focus) bool {
	if e.onTick != nil {
		e.onTick(f)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.focused = append(e.focused, f)
	for n := range f.PRs {
		e.seen[n] = true
	}
	return !e.incomplete
}

func (e *fakeEngine) SlotFreed() <-chan struct{} { return e.freed }
func (e *fakeEngine) Freed() review.Focus {
	return review.Focus{Heads: map[string]bool{"cafe": true}}
}

func (e *fakeEngine) state() (reconciles int, focused []review.Focus, seen map[int]bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := map[int]bool{}
	for k, v := range e.seen {
		s[k] = v
	}
	return e.reconciles, append([]review.Focus(nil), e.focused...), s
}

type wakeRun struct {
	wake      chan *pq.Notification
	reconcile chan time.Time
	stop      func()
}

func start(t *testing.T, eng *fakeEngine, st *memStore) wakeRun {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := wakeRun{wake: make(chan *pq.Notification, 8), reconcile: make(chan time.Time, 1)}
	done := make(chan error, 1)
	go func() {
		done <- consume(ctx, eng, st, r.wake, r.reconcile, ownApp, "review-bot[bot]", newWakeMetrics(prometheus.NewRegistry()), slog.New(slog.DiscardHandler))
	}()
	var once sync.Once
	r.stop = func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
	t.Cleanup(r.stop)
	return r
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestFactWakesTheReviewerForItsPR(t *testing.T) {
	eng, st := newFakeEngine(), &memStore{}
	r := start(t, eng, st)
	waitFor(t, "the startup reconcile", func() bool { n, _, _ := eng.state(); return n == 1 })
	st.add("pull_request", []any{float64(7)}, map[string]any{"head": "aa"})
	st.add("status", []any{"bb", "ci", "builder"}, map[string]any{"state": "success"})
	r.wake <- nil
	waitFor(t, "a focused pass", func() bool { _, f, _ := eng.state(); return len(f) == 1 })
	reconciles, focused, _ := eng.state()
	if reconciles != 1 || !focused[0].PRs[7] || !focused[0].Heads["bb"] {
		t.Fatalf("reconciles %d, focus %+v", reconciles, focused)
	}
	waitFor(t, "the checkpoint", func() bool { return st.checkpointNow() == 2 })
	// A repeated notification with no new fact does no work.
	r.wake <- nil
	time.Sleep(2 * debounce)
	if _, f, _ := eng.state(); len(f) != 1 {
		t.Fatalf("a repeated notification ran %d focused passes", len(f))
	}
}

func TestOwnWritesDoNotWake(t *testing.T) {
	eng, st := newFakeEngine(), &memStore{}
	r := start(t, eng, st)
	waitFor(t, "the startup reconcile", func() bool { n, _, _ := eng.state(); return n == 1 })
	st.add("check_run", []any{"aa", float64(1)}, map[string]any{"app": float64(ownApp)})
	st.add("issue_comment", []any{float64(7), float64(2)}, map[string]any{"author": "review-bot[bot]"})
	r.wake <- nil
	waitFor(t, "the checkpoint", func() bool { return st.checkpointNow() == 2 })
	_, focused, _ := eng.state()
	for _, f := range focused {
		if !f.Empty() {
			t.Fatalf("own writes focused %+v", f)
		}
	}
}

func TestRestartReplaysFromTheCheckpoint(t *testing.T) {
	eng, st := newFakeEngine(), &memStore{}
	st.add("pull_request", []any{float64(7)}, nil)
	r := start(t, eng, st)
	waitFor(t, "the startup checkpoint", func() bool { return st.checkpointNow() == 1 })
	r.stop()
	// Changes committed while the reviewer was down.
	st.add("pull_request", []any{float64(8)}, nil)
	st.add("merge_group", []any{"cc"}, map[string]any{"action": "checks_requested", "pr": float64(9)})
	eng = newFakeEngine()
	eng.incomplete = true // the restart reconcile is complete, the focused pass is not
	saved := st.checkpointNow()
	start(t, eng, st)
	waitFor(t, "the restart reconcile", func() bool { n, _, _ := eng.state(); return n == 1 })
	// The startup reconcile covers rows committed before it, so the
	// checkpoint moves to them without a replay.
	waitFor(t, "the checkpoint after restart", func() bool { return st.checkpointNow() == 3 })
	if saved != 1 {
		t.Fatalf("checkpoint before restart = %d", saved)
	}
}

func TestReplayAfterAnIncompletePass(t *testing.T) {
	saved := unreadRetryAfter
	unreadRetryAfter = time.Hour // only the next fact retries
	t.Cleanup(func() { unreadRetryAfter = saved })
	eng, st := newFakeEngine(), &memStore{}
	r := start(t, eng, st)
	waitFor(t, "the startup reconcile", func() bool { n, _, _ := eng.state(); return n == 1 })
	eng.mu.Lock()
	eng.incomplete = true
	eng.mu.Unlock()
	st.add("pull_request_review", []any{float64(7), "aa", float64(3)}, nil)
	r.wake <- nil
	waitFor(t, "a focused pass", func() bool { _, f, _ := eng.state(); return len(f) == 1 })
	// The checkpoint moves on; PR 7 waits in memory.
	waitFor(t, "the checkpoint", func() bool { return st.checkpointNow() == 1 })
	st.add("pull_request", []any{float64(8)}, nil)
	r.wake <- nil
	waitFor(t, "the replay", func() bool { _, f, _ := eng.state(); return len(f) == 2 })
	_, focused, _ := eng.state()
	if !focused[1].PRs[7] || !focused[1].PRs[8] {
		t.Fatalf("the replay focused %+v, want PRs 7 and 8", focused[1])
	}
	// A PR that stays unreadable never hides newer facts.
	waitFor(t, "the checkpoint past the new fact", func() bool { return st.checkpointNow() == 2 })
}

func TestUnreadPRsAreRetried(t *testing.T) {
	saved := unreadRetryAfter
	unreadRetryAfter = 20 * time.Millisecond
	t.Cleanup(func() { unreadRetryAfter = saved })
	eng, st := newFakeEngine(), &memStore{}
	r := start(t, eng, st)
	waitFor(t, "the startup reconcile", func() bool { n, _, _ := eng.state(); return n == 1 })
	eng.mu.Lock()
	eng.incomplete = true
	eng.mu.Unlock()
	st.add("pull_request", []any{float64(7)}, nil)
	r.wake <- nil
	waitFor(t, "the first pass", func() bool { _, f, _ := eng.state(); return len(f) == 1 })
	eng.mu.Lock()
	eng.incomplete = false
	eng.mu.Unlock()
	waitFor(t, "a retry of PR 7", func() bool { _, f, _ := eng.state(); return len(f) == 2 && f[1].PRs[7] })
	time.Sleep(100 * time.Millisecond)
	if _, f, _ := eng.state(); len(f) != 2 {
		t.Fatalf("a complete retry was retried again: %d passes", len(f))
	}
}

func TestReconcileRecoversAMissedDelivery(t *testing.T) {
	eng, st := newFakeEngine(), &memStore{}
	r := start(t, eng, st)
	waitFor(t, "the startup reconcile", func() bool { n, _, _ := eng.state(); return n == 1 })
	// GitHub changed PR 9, but its webhook delivery never arrived: no fact,
	// no notification.
	eng.mu.Lock()
	eng.github = append(eng.github, 9)
	eng.mu.Unlock()
	time.Sleep(2 * debounce)
	if _, _, seen := eng.state(); seen[9] {
		t.Fatal("PR 9 was seen without a delivery or a reconcile")
	}
	r.reconcile <- time.Now()
	waitFor(t, "the reconcile to read PR 9", func() bool { _, _, seen := eng.state(); return seen[9] })
}

func TestUnmappedMergeGroupRunsAFullPass(t *testing.T) {
	eng, st := newFakeEngine(), &memStore{}
	r := start(t, eng, st)
	waitFor(t, "the startup reconcile", func() bool { n, _, _ := eng.state(); return n == 1 })
	st.add("merge_group", []any{"dd"}, map[string]any{"action": "checks_requested"})
	r.wake <- nil
	waitFor(t, "a full pass", func() bool { n, _, _ := eng.state(); return n == 2 })
}

func TestFreedSlotRunsAFocusedPass(t *testing.T) {
	eng, st := newFakeEngine(), &memStore{}
	start(t, eng, st)
	waitFor(t, "the startup reconcile", func() bool { n, _, _ := eng.state(); return n == 1 })
	eng.freed <- struct{}{}
	waitFor(t, "a freed pass", func() bool {
		_, f, _ := eng.state()
		return len(f) == 1 && f[0].Heads["cafe"]
	})
}

func TestFocusOfBatchesFacts(t *testing.T) {
	facts := []fact{
		{Kind: "check_run", Key: []any{"aa", float64(1)}, Data: map[string]any{"app": float64(5)}},
		{Kind: "merge_group", Key: []any{"mm"}, Data: map[string]any{"action": "destroyed"}},
		{Kind: "push", Key: []any{"refs/heads/main"}},
		{Kind: "issue_comment", Key: []any{float64(4), float64(9)}, Data: map[string]any{"author": "jomcgi"}},
	}
	f, full, groups := focusOf(facts, ownApp, "review-bot[bot]")
	if full || groups || !f.Heads["aa"] || !f.PRs[4] || len(f.PRs)+len(f.Heads) != 2 {
		t.Fatal(fmt.Sprintf("focus %+v full %v", f, full))
	}
}

func TestMergeGroupFactRetriesItsPR(t *testing.T) {
	saved := groupRetries
	groupRetries = []time.Duration{20 * time.Millisecond, 40 * time.Millisecond}
	t.Cleanup(func() { groupRetries = saved }) // after the consumer stops
	eng, st := newFakeEngine(), &memStore{}
	r := start(t, eng, st)
	waitFor(t, "the startup reconcile", func() bool { n, _, _ := eng.state(); return n == 1 })
	st.add("merge_group", []any{"ee"}, map[string]any{"action": "checks_requested", "pr": float64(12)})
	r.wake <- nil
	waitFor(t, "the fact pass and two retries", func() bool {
		_, f, _ := eng.state()
		n := 0
		for _, x := range f {
			if x.PRs[12] {
				n++
			}
		}
		return n == 3
	})
}

func TestReconcileRunsInChunksWithFactsBetween(t *testing.T) {
	eng, st := newFakeEngine(), &memStore{}
	for n := 1; n <= 2*reconcileChunk+1; n++ {
		eng.github = append(eng.github, n)
	}
	start(t, eng, st)
	waitFor(t, "three chunks", func() bool { _, f, _ := eng.state(); return len(f) == 3 })
	_, focused, seen := eng.state()
	if len(focused[0].PRs) != reconcileChunk || len(focused[2].PRs) != 1 || len(seen) != 2*reconcileChunk+1 {
		t.Fatalf("chunks %d/%d/%d, seen %d", len(focused[0].PRs), len(focused[1].PRs), len(focused[2].PRs), len(seen))
	}
}

func TestFactsAreHandledBetweenReconcileChunks(t *testing.T) {
	eng, st := newFakeEngine(), &memStore{}
	for n := 1; n <= 2*reconcileChunk; n++ {
		eng.github = append(eng.github, n)
	}
	// Facts committed before the reconcile are covered by it, not replayed.
	st.add("pull_request", []any{float64(5)}, nil)
	var r wakeRun
	var once sync.Once
	ready := make(chan struct{})
	eng.onTick = func(f review.Focus) {
		if f.PRs[1] {
			once.Do(func() {
				<-ready
				st.add("pull_request", []any{float64(99)}, nil)
				r.wake <- nil
			})
		}
	}
	r = start(t, eng, st)
	close(ready)
	waitFor(t, "two chunks and a fact pass", func() bool { _, f, _ := eng.state(); return len(f) == 3 })
	_, focused, _ := eng.state()
	if !focused[1].PRs[99] || len(focused[1].PRs) != 1 || !focused[2].PRs[reconcileChunk+1] {
		t.Fatalf("passes %v, want chunk 1, the new fact alone, then chunk 2", focused)
	}
	waitFor(t, "the checkpoint", func() bool { return st.checkpointNow() == 2 })
}

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

func TestClaimSurvivesContentionAndEndsWithBackend(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	session := func() *sql.Conn {
		c, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	const ttl = 2 * time.Second
	owner, err := newPGClaims(ctx, session(), cancel, ttl)
	if err != nil {
		t.Fatal(err)
	}
	peer, err := newPGClaims(ctx, session(), cancel, ttl)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := owner.try(ctx, "org/repo", 7, "abc"); !ok {
		t.Fatal("owner failed to claim")
	}
	for _, tc := range []struct {
		number int
		head   string
	}{{7, "abc"}, {7, "def"}, {8, "abc"}} {
		if _, ok := peer.try(ctx, "org/repo", tc.number, tc.head); ok {
			t.Fatal("overlapping claim")
		}
	}
	// Start a bounded write immediately before the owner loses its
	// backend. Its peer must defer until that write's deadline has passed.
	writeCtx, endWrite := context.WithTimeout(ctx, ttl/2)
	defer endWrite()
	if err := owner.renew(writeCtx); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err := owner.conn.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	var ended bool
	if err := peer.conn.QueryRowContext(ctx, "SELECT pg_terminate_backend($1, 5000)", pid).Scan(&ended); err != nil || !ended {
		t.Fatalf("terminate backend: %v, %v", ended, err)
	}
	if release, ok := peer.try(ctx, "org/repo", 7, "abc"); ok {
		release()
		t.Fatal("peer took over during the old write window")
	}
	start := time.Now()
	for {
		if release, ok := peer.try(ctx, "org/repo", 7, "abc"); ok {
			if writeCtx.Err() == nil {
				t.Fatal("takeover overlapped an admitted write")
			}
			release()
			break
		}
		if time.Since(start) > 2*ttl {
			t.Fatal("peer did not take over within one reconcile interval")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestExpiredClaimFencesStillConnectedOwner(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	replica := func() *pgClaims {
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		p, err := newPGClaims(ctx, conn, func() {}, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	owner, peer := replica(), replica()
	if _, ok := owner.try(ctx, "org/repo", 7, "abc"); !ok {
		t.Fatal("first claim refused")
	}
	// Advance database time for these rows without disconnecting the owner.
	if _, err := db.ExecContext(ctx, "UPDATE reviewer_claim SET expires_at=clock_timestamp() WHERE owner=$1", owner.owner); err != nil {
		t.Fatal(err)
	}
	release, ok := peer.try(ctx, "org/repo", 7, "abc")
	if !ok {
		t.Fatal("stalled session blocked takeover")
	}
	defer release()
	if err := owner.renew(ctx); err == nil {
		t.Fatal("expired owner could still send work")
	}
}

func TestQueueAcrossReplicas(t *testing.T) {
	active := review.ActiveReview{Repository: "org/repo", PullRequest: 7, Head: "aaa"}
	stale := review.QueueEntry{Repository: "org/repo", PullRequest: 7, Head: "aaa"}
	waiting := review.QueueEntry{Repository: "org/repo", PullRequest: 8, Head: "bbb", Position: 1}
	q := combineQueues([]review.QueueSnapshot{{Active: []review.ActiveReview{active}, Capacity: 2}, {Waiting: []review.QueueEntry{stale, waiting}, Capacity: 2}})
	if q.Capacity != 4 || q.InFlight != 1 || q.Active[0] != active || len(q.Waiting) != 1 || q.Waiting[0].PullRequest != 8 || q.Waiting[0].Position != 0 || q.Complete {
		t.Fatalf("combined queue: %+v", q)
	}
}

func TestCompleteEmptyPeerQueues(t *testing.T) {
	parts := []review.QueueSnapshot{{Complete: true, Capacity: 6}, {Complete: true, Capacity: 6}}
	q := combineQueues(parts)
	if !q.Complete || q.Capacity != 12 || q.InFlight != 0 || len(q.Waiting) != 0 {
		t.Fatalf("idle queue: %+v", q)
	}
	parts[1].Complete = false
	if combineQueues(parts).Complete {
		t.Fatal("incomplete observation reported complete")
	}
}
