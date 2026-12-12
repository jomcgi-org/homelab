package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/jomcgi/homelab/projects/factory/reviewer/review"
)

const ownApp = 77

type memStore struct {
	replies map[replyTarget]int64
	reads   int
	mu      sync.Mutex
	rows    []fact
	saved   int64
}

func (s *memStore) pendingReplies(context.Context) (map[replyTarget]int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	return maps.Clone(s.replies), nil
}

func (s *memStore) replyReads() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

func (s *memStore) setReply(pr int, id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.replies[replyTarget{"org/repo", pr}] = id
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
	replyPoll chan time.Time
	wake      chan *pq.Notification
	reconcile chan time.Time
	stop      func()
}

func start(t *testing.T, eng waker, st *memStore) wakeRun {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := wakeRun{replyPoll: make(chan time.Time, 1), wake: make(chan *pq.Notification, 8), reconcile: make(chan time.Time, 1)}
	done := make(chan error, 1)
	go func() {
		done <- consume(ctx, eng, st, r.wake, r.reconcile, r.replyPoll, ownApp, "review-bot[bot]", newWakeMetrics(prometheus.NewRegistry()), slog.New(slog.DiscardHandler))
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

func TestGoalReplyWakesOnlyItsPR(t *testing.T) {
	eng := newFakeEngine()
	r := start(t, eng, &memStore{})
	r.wake <- &pq.Notification{Channel: "factory_goal_reply", Extra: "org/repo#7"}
	waitFor(t, "goal reply focused pass", func() bool {
		_, f, _ := eng.state()
		return len(f) == 1 && len(f[0].ByRepository) == 1 && len(f[0].ByRepository["org/repo"]) == 1 && f[0].ByRepository["org/repo"][7]
	})
}

type blockedReconcile struct {
	*fakeEngine
	started chan struct{}
	resumed chan struct{}
}

func (e *blockedReconcile) OpenPRs(context.Context) ([]int, bool) { return nil, false }

func (e *blockedReconcile) Reconcile(ctx context.Context) bool {
	select {
	case <-e.started:
		close(e.resumed)
		return true
	default:
		close(e.started)
		<-ctx.Done()
		return false
	}
}

func TestGoalReplyInterruptsFullReconcile(t *testing.T) {
	eng := &blockedReconcile{newFakeEngine(), make(chan struct{}), make(chan struct{})}
	r := start(t, eng, &memStore{})
	select {
	case <-eng.started:
	case <-time.After(5 * time.Second):
		t.Fatal("full reconcile did not start")
	}
	r.wake <- &pq.Notification{Channel: "factory_goal_reply", Extra: "org/repo#7"}
	select {
	case <-eng.resumed:
	case <-time.After(5 * time.Second):
		t.Fatal("reply did not interrupt and resume the full reconcile")
	}
	_, f, _ := eng.state()
	if len(f) != 1 || len(f[0].ByRepository["org/repo"]) != 1 || !f[0].ByRepository["org/repo"][7] {
		t.Fatalf("focused passes: %v", f)
	}
}

type blockedGoalReply struct {
	*fakeEngine
	started chan struct{}
}

func (e *blockedGoalReply) TickFocus(ctx context.Context, f review.Focus) bool {
	if f.ByRepository["org/repo"][7] {
		select {
		case <-e.started:
		default:
			close(e.started)
			<-ctx.Done()
			return false
		}
	}
	return e.fakeEngine.TickFocus(ctx, f)
}

func TestSecondGoalReplyInterruptsFirst(t *testing.T) {
	e := &blockedGoalReply{newFakeEngine(), make(chan struct{})}
	r := start(t, e, &memStore{})
	r.wake <- &pq.Notification{Channel: "factory_goal_reply", Extra: "org/repo#7"}
	select {
	case <-e.started:
	case <-time.After(5 * time.Second):
		t.Fatal("first goal reply did not start")
	}
	r.wake <- &pq.Notification{Channel: "factory_goal_reply", Extra: "org/repo#8"}
	waitFor(t, "second reply and resumed first reply", func() bool {
		_, passes, _ := e.state()
		return len(passes) == 2 && passes[0].ByRepository["org/repo"][8] && passes[1].ByRepository["org/repo"][7]
	})
}

func TestMissedGoalReplyInterruptsReconcile(t *testing.T) {
	eng := &blockedReconcile{newFakeEngine(), make(chan struct{}), make(chan struct{})}
	st := &memStore{replies: map[replyTarget]int64{{"org/repo", 7}: 42}}
	r := start(t, eng, st)
	select {
	case <-eng.started:
	case <-time.After(5 * time.Second):
		t.Fatal("full reconcile did not start")
	}
	r.replyPoll <- time.Now()
	waitFor(t, "focused replay without notification", func() bool {
		_, passes, _ := eng.state()
		rows, _ := st.pendingReplies(context.Background())
		return rows[replyTarget{"org/repo", 7}] == 42 && len(passes) == 1 && passes[0].ByRepository["org/repo"][7]
	})
	// The row stays until the check names the reply's revision. The same
	// delivery does not wake again; a new one does.
	reads := st.replyReads()
	r.replyPoll <- time.Now()
	waitFor(t, "second poll", func() bool { return st.replyReads() > reads })
	st.setReply(7, 43)
	r.replyPoll <- time.Now()
	waitFor(t, "wake for the new delivery", func() bool {
		_, passes, _ := eng.state()
		return len(passes) == 2 && passes[1].ByRepository["org/repo"][7]
	})
}

// stuckReconcile blocks every full pass until it is cancelled or released,
// and counts the cancelled ones.
type stuckReconcile struct {
	*fakeEngine
	started   chan struct{}
	release   chan struct{}
	cancelled int
}

func (e *stuckReconcile) OpenPRs(context.Context) ([]int, bool) { return nil, false }

func (e *stuckReconcile) Reconcile(ctx context.Context) bool {
	select {
	case e.started <- struct{}{}:
	default:
	}
	select {
	case <-ctx.Done():
		e.mu.Lock()
		e.cancelled++
		e.mu.Unlock()
		return false
	case <-e.release:
		return true
	}
}

func (e *stuckReconcile) cancels() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cancelled
}

// A reply row that never clears (say, an overdue late reply) wakes its PR
// once. Later polls must not cancel the full reconcile again.
func TestStuckReplyRowDoesNotRepeatTheWake(t *testing.T) {
	eng := &stuckReconcile{fakeEngine: newFakeEngine(), started: make(chan struct{}, 4), release: make(chan struct{})}
	// An abandoned ambiguous send remains eligible for one last attempt.
	eng.incomplete = true
	st := &memStore{replies: map[replyTarget]int64{{"org/repo", 7}: -42}}
	r := start(t, eng, st)
	waitStart := func(what string) {
		t.Helper()
		select {
		case <-eng.started:
		case <-time.After(5 * time.Second):
			t.Fatal(what)
		}
	}
	waitStart("full reconcile did not start")
	r.replyPoll <- time.Now()
	waitStart("full reconcile did not resume after the reply pass")
	if n := eng.cancels(); n != 1 {
		t.Fatalf("reconcile cancelled %d times by the first wake, want 1", n)
	}
	// The row stays. Each poll after the reply pass reads it again.
	for range 5 {
		reads := st.replyReads()
		r.replyPoll <- time.Now()
		waitFor(t, "poll", func() bool { return st.replyReads() > reads })
	}
	// The loop reads the next poll only after it handled the previous one.
	reads := st.replyReads()
	r.replyPoll <- time.Now()
	waitFor(t, "last poll", func() bool { return st.replyReads() > reads })
	if n := eng.cancels(); n != 1 {
		t.Fatalf("stuck reply row cancelled the reconcile %d times, want 1", n)
	}
	if _, passes, _ := eng.state(); len(passes) != 1 || !passes[0].ByRepository["org/repo"][7] {
		t.Fatalf("focused passes: %v, want one pass for PR 7", passes)
	}
	close(eng.release)
}

// The peer polls during the POST. Another repository's reply scan remains
// blocked until the target delivery becomes discoverable and interrupts it.
type busyReplyPeer struct {
	*blockedReconcile
	t *testing.T
}

func (e *busyReplyPeer) TickFocus(ctx context.Context, f review.Focus) bool {
	if f.ByRepository["other/repo"][1] {
		if err := os.WriteFile(os.Getenv("GOAL_REPLY_TEST_POLLED"), nil, 0o600); err != nil {
			e.t.Error(err)
		}
		<-ctx.Done()
		return false
	}
	return e.fakeEngine.TickFocus(ctx, f)
}

func TestPostedReplyWakePeer(t *testing.T) {
	dsn := os.Getenv("GOAL_REPLY_TEST_DSN")
	if dsn == "" {
		t.Skip("started by the dispatch replay test")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng := &busyReplyPeer{&blockedReconcile{newFakeEngine(), make(chan struct{}), make(chan struct{})}, t}
	seen := false
	eng.onTick = func(f review.Focus) {
		if f.ByRepository["jomcgi-org/homelab"][1] {
			if _, err := os.Stat(os.Getenv("GOAL_REPLY_TEST_POLLED")); err != nil {
				t.Error("target focused before competing discovery")
			}
			seen = true
			cancel()
		}
	}
	poll := time.NewTicker(goalReplyPollInterval)
	defer poll.Stop()
	consume(ctx, eng, pgFacts{db}, nil, nil, poll.C, ownApp, "review-bot", newWakeMetrics(prometheus.NewRegistry()), slog.New(slog.DiscardHandler))
	if !seen {
		t.Fatal("focused pass missed posted reply")
	}
}

func TestOnePollStartsFocusForAllReadyReplies(t *testing.T) {
	eng := newFakeEngine()
	started := make(chan review.Focus, 1)
	release := make(chan struct{})
	var first sync.Once
	eng.onTick = func(f review.Focus) {
		first.Do(func() {
			started <- f
			<-release
		})
	}
	st := &memStore{replies: map[replyTarget]int64{
		{"org/one", 7}: 41, {"org/one", 8}: 42, {"org/two", 7}: -43,
	}}
	r := start(t, eng, st)
	defer close(release)
	r.replyPoll <- time.Now()
	select {
	case f := <-started:
		if !f.ByRepository["org/one"][7] || !f.ByRepository["org/one"][8] || !f.ByRepository["org/two"][7] || f.ByRepository["org/two"][8] {
			t.Fatalf("first pass targets %v", f.ByRepository)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("poll did not start a focused pass")
	}
}

func TestConsumeReturnsShutdownError(t *testing.T) {
	for _, tc := range []struct {
		name string
		ctx  func() (context.Context, context.CancelFunc)
		want error
	}{
		{"cancelled", func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx, cancel
		}, context.Canceled},
		{"expired deadline", func() (context.Context, context.CancelFunc) {
			return context.WithDeadline(context.Background(), time.Unix(0, 0))
		}, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := tc.ctx()
			defer cancel()
			err := consume(ctx, newFakeEngine(), &memStore{}, nil, nil, nil, ownApp, "review-bot", newWakeMetrics(prometheus.NewRegistry()), slog.New(slog.DiscardHandler))
			if !errors.Is(err, tc.want) {
				t.Fatalf("consume returned %v, want %v", err, tc.want)
			}
		})
	}
}
