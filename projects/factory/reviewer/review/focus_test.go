package review

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
)

var sha8 = strings.Repeat("8", 40)

func addPR8(h *harness) {
	h.gh.addPR(&fakePR{Number: 8, Title: "feat(factory): add y", Head: sha8, Files: []github.PullRequestFile{
		{Path: "projects/factory/z.go", Status: "modified", Additions: 1},
	}})
}

func TestFocusedTickReadsOnlyFocusedPRs(t *testing.T) {
	h := newPR7Harness(t)
	addPR8(h)
	e, ctx, _ := h.start()
	failIf(t, !e.TickFocus(ctx, Focus{PRs: map[int]bool{8: true}}), "the focused tick was incomplete")
	eventually(t, "PR 8's review task", func() bool { return h.taskOn(8, sha8, 1) != "" })
	failIf(t, h.gh.check(shaA) != nil, "a tick focused on PR 8 reviewed PR 7")
	failIf(t, h.gh.countCalls("GET /repos/"+testRepo+"/commits/"+shaA+"/check-runs") != 0, "a tick focused on PR 8 read PR 7's checks")
	// A head SHA focuses its PR too: a CI check event names only the commit.
	failIf(t, !e.TickFocus(ctx, Focus{Heads: map[string]bool{shaA: true}}), "the head-focused tick was incomplete")
	eventually(t, "PR 7's review task", func() bool { return h.taskOn(7, shaA, 1) != "" })
}

func TestFocusedTickDefersOtherMergeGroups(t *testing.T) {
	h := newPR7Harness(t)
	e, ctx, _ := startPassedReview(t, h)
	addPR8(h)
	h.gh.withLock(func() {
		h.gh.queue = []github.MergeQueueEntry{{State: "AWAITING_CHECKS", HeadCommit: "mg-7", Number: 7, PRHeadSHA: shaA}}
	})
	// PR 7's review state is not read in this pass, so its group must not fail.
	e.TickFocus(ctx, Focus{PRs: map[int]bool{8: true}})
	failIf(t, h.gh.check("mg-7") != nil, "an unfocused PR's merge group was concluded: %+v", h.gh.check("mg-7"))
	e.TickFocus(ctx, Focus{Heads: map[string]bool{shaA: true}})
	group := h.gh.check("mg-7")
	failIf(t, group == nil || group.Conclusion != ConclusionSuccess, "the focused PR's merge group = %+v", group)
}

func TestFreedSlotStartsTheWaitingHead(t *testing.T) {
	h := newPR7Harness(t)
	addPR8(h)
	h.cfg.Concurrency = 1
	e, ctx, _ := h.start()
	e.TickFocus(ctx, Focus{PRs: map[int]bool{7: true, 8: true}})
	var first, waiting int
	var firstSHA string
	eventually(t, "one review task", func() bool {
		if task := h.taskOn(7, shaA, 1); task != "" {
			first, waiting, firstSHA = 7, 8, shaA
			return true
		}
		if task := h.taskOn(8, sha8, 1); task != "" {
			first, waiting, firstSHA = 8, 7, sha8
			return true
		}
		return false
	})
	waitingSHA := map[int]string{7: shaA, 8: sha8}[waiting]
	failIf(t, h.taskOn(waiting, waitingSHA, 1) != "", "both heads started with one slot")
	h.k.finish(h.taskOn(first, firstSHA, 1), kagent.StateCompleted, report(t, passing))
	select {
	case <-e.SlotFreed():
	case <-ctx.Done():
	}
	eventually(t, "the review slot to free", func() bool { return testutil.ToFloat64(h.m.InFlight) == 0 })
	f := e.Freed()
	failIf(t, !f.Heads[firstSHA] || !f.Heads[waitingSHA], "Freed = %+v, want the ended head and the waiting head", f)
	e.TickFocus(ctx, f)
	eventually(t, "the waiting head's review task", func() bool { return h.taskOn(waiting, waitingSHA, 1) != "" })
	failIf(t, e.Freed().Heads[waitingSHA], "a started head stayed in the backlog")
}

func TestFocusedPassMergesItsQueueEntries(t *testing.T) {
	other := QueueEntry{Repository: "other/repo", PullRequest: 1, Head: "other", Position: 3}
	old := QueueSnapshot{ObservedAt: time.Unix(1, 0), Complete: true, Waiting: []QueueEntry{
		{PullRequest: 1, Head: "a", Position: 1}, {PullRequest: 2, Head: "b", Position: 2}, other,
	}, QuotaHeld: []QueueEntry{{PullRequest: 2, Head: "b"}}}
	part := QueueSnapshot{ObservedAt: time.Unix(2, 0), Complete: true, Waiting: []QueueEntry{{PullRequest: 3, Head: "c", Position: 1}}}
	got := mergeSnapshot(old, part, &Focus{PRs: map[int]bool{2: true, 3: true}}, nil, nil)
	if len(got.Waiting) != 3 || got.Waiting[0].PullRequest != 1 || got.Waiting[1].Head != other.Head || got.Waiting[2].PullRequest != 3 || got.Waiting[2].Position != 3 {
		t.Fatalf("waiting = %+v", got.Waiting)
	}
	if len(got.QuotaHeld) != 0 || !got.ObservedAt.Equal(part.ObservedAt) || got.Complete {
		t.Fatalf("merged = %+v; a merged snapshot is never complete", got)
	}
	// A new head of a waiting PR replaces the old head's entry.
	newHead := QueueSnapshot{ObservedAt: time.Unix(3, 0), Waiting: []QueueEntry{{PullRequest: 1, Head: "a2", Position: 1}}}
	if again := mergeSnapshot(got, newHead, &Focus{Heads: map[string]bool{"a2": true}}, nil, nil); again.Complete || len(again.Waiting) != 3 || again.Waiting[0].Head != other.Head || again.Waiting[1].PullRequest != 3 || again.Waiting[2].Head != "a2" {
		t.Fatalf("new head = %+v", again.Waiting)
	}
	// A first focused pass after a restart observes, but not completely.
	if first := mergeSnapshot(QueueSnapshot{}, part, &Focus{PRs: map[int]bool{3: true}}, nil, nil); first.ObservedAt.IsZero() || first.Complete {
		t.Fatalf("first = %+v", first)
	}
}

func TestOpenPRsListsNewestFirst(t *testing.T) {
	h := newPR7Harness(t)
	addPR8(h)
	e, ctx, _ := h.start()
	got, ok := e.OpenPRs(ctx)
	failIf(t, !ok || len(got) != 2 || got[0] != 8 || got[1] != 7, "OpenPRs = %v %v, want [8 7] true", got, ok)
}

// Route requests by binding, including GraphQL requests that share a URL.
type queueTestTokens struct {
	reviewerTokens
	secondRepo string
}

func (tokens queueTestTokens) Token(ctx context.Context, repo string) (string, error) {
	if repo == tokens.secondRepo {
		return "second-reviewer", nil
	}
	return tokens.reviewerTokens.Token(ctx, repo)
}

func TestFocusedHeadUpdateAcrossRepositories(t *testing.T) {
	h := newPR7Harness(t)
	h.cfg.Concurrency = 1
	h.cfg.Timeout = time.Hour
	second := h.cfg.Bindings[0]
	second.Name, second.Repo = "other", "other"
	h.cfg.Bindings = append(h.cfg.Bindings, second)
	other, _ := newFakeGitHub(t)

	// Each fake serves a single repository at testRepo. Route both API
	// forms so each binding reads its own PRs and checks.
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer second-reviewer" {
			r.Header.Set("Authorization", "Bearer ghs_reviewer")
			r.URL.Path = strings.Replace(r.URL.Path, "/repos/"+second.repo()+"/", "/repos/"+testRepo+"/", 1)
			other.ServeHTTP(w, r)
			return
		}
		h.gh.ServeHTTP(w, r)
	}))
	t.Cleanup(h.srv.Close)
	e, ctx, _ := h.start()
	e.gh.(*github.Client).Tokens = queueTestTokens{secondRepo: second.repo()}
	runReview(t, h, e, ctx, 7, shaA)
	addPR8(h)
	otherHead := sha40('c')
	other.addPR(&fakePR{Number: 8, Head: otherHead})

	check := func(complete bool, firstRepo, firstHead, nextRepo, nextHead string) {
		t.Helper()
		q := e.QueueSnapshot()
		if q.Complete != complete || len(q.Waiting) != 2 {
			t.Fatalf("snapshot = %+v, want complete=%t and two waiting heads", q, complete)
		}
		for i, want := range []QueueEntry{
			{Repository: firstRepo, Head: firstHead}, {Repository: nextRepo, Head: nextHead},
		} {
			got := q.Waiting[i]
			if got.Repository != want.Repository || got.PullRequest != 8 || got.Head != want.Head || (complete && got.Position != i+1) {
				t.Fatalf("waiting[%d] = %+v, want %s#8 at %s (complete=%t)", i, got, want.Repository, want.Head, complete)
			}
		}
	}
	e.Tick(ctx)
	check(true, testRepo, sha8, second.repo(), otherHead)
	newHead := sha40('b')
	h.gh.push(8, newHead)
	if !e.TickFocus(ctx, Focus{Heads: map[string]bool{newHead: true}}) {
		t.Fatal("focused head read failed")
	}
	check(false, second.repo(), otherHead, testRepo, newHead)
	e.Tick(ctx)
	check(true, testRepo, newHead, second.repo(), otherHead)
}

func TestServedQueueAcrossReconcileRetry(t *testing.T) {
	h := newPR7Harness(t)
	second := h.cfg.Bindings[0]
	second.Name, second.BaseBranch = "release", "release"
	h.cfg.Bindings = append(h.cfg.Bindings, second)
	h.cfg.Concurrency = 1
	h.cfg.Timeout = time.Hour
	e, ctx, stop := h.start()
	task := runReview(t, h, e, ctx, 7, shaA)
	eventually(t, "task recorded for restart", func() bool { return RecordedTask(h.gh.check(shaA).Summary).ID == task })
	stop()
	e, ctx, _ = h.start()
	addPR8(h)
	serve := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		e.ServeQueue(w, httptest.NewRequest(http.MethodGet, QueuePath, nil))
		return w
	}
	check := func(head string, complete bool) {
		t.Helper()
		w := serve()
		var q QueueSnapshot
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &q) != nil {
			t.Fatalf("queue HTTP %d: %s", w.Code, w.Body)
		}
		if q.Complete != complete || len(q.Waiting) != 1 || len(q.QuotaHeld) != 0 || q.Waiting[0].PullRequest != 8 || q.Waiting[0].Head != head || (complete && q.Waiting[0].Position != 1) {
			t.Fatalf("queue = %+v, want PR 8 at %s, complete=%t", q, head, complete)
		}
	}
	if w := serve(); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("cold queue status = %d", w.Code)
	}
	focus := Focus{PRs: map[int]bool{7: true, 8: true}}
	failIf(t, !e.TickFocus(ctx, focus), "restart pass failed")
	check(sha8, false)
	call := "GET /repos/" + testRepo + "/commits/" + sha8 + "/check-runs"
	h.gh.failWith(call, http.StatusForbidden)
	failIf(t, e.TickFocus(ctx, Focus{PRs: map[int]bool{8: true}}), "failed read acknowledged")
	check(sha8, false)
	h.gh.failWith(call, 0)
	h.gh.withLock(func() { h.gh.prs[8].Head = shaB })
	failIf(t, !e.TickFocus(ctx, Focus{Heads: map[string]bool{shaB: true}}), "retry failed")
	check(shaB, false)
	e.Tick(ctx)
	check(shaB, true)
}

func TestMixedFocusedQueueReads(t *testing.T) {
	entries := []QueueEntry{{Repository: testRepo, PullRequest: 7}, {Repository: testRepo, PullRequest: 8}}
	old := QueueSnapshot{Waiting: entries, QuotaHeld: entries}
	focus := Focus{PRs: map[int]bool{7: true, 8: true}}
	got := mergeSnapshot(old, QueueSnapshot{}, &focus, nil, map[string]map[int]bool{testRepo: {8: true}})
	for _, group := range [][]QueueEntry{got.Waiting, got.QuotaHeld} {
		if len(group) != 1 || group[0].PullRequest != 8 {
			t.Fatalf("mixed read retained %+v", group)
		}
	}
}

func TestConsumersRaceForPR(t *testing.T) {
	h := newPR7Harness(t)
	first, firstCtx, _ := h.start()
	second, secondCtx, _ := h.start()
	var held atomic.Bool
	var misses atomic.Int32
	claim := func(_ context.Context, repo string, number int, head string) (func(), bool) {
		if repo != testRepo || number != 7 || head != shaA {
			t.Errorf("unexpected claim %s #%d %s", repo, number, head)
		}
		if !held.CompareAndSwap(false, true) {
			misses.Add(1)
			return nil, false
		}
		return func() { held.Store(false) }, true
	}
	first.ClaimPR, second.ClaimPR = claim, claim
	start := make(chan struct{})
	done := make(chan struct{}, 2)
	for e, ctx := range map[*Engine]context.Context{first: firstCtx, second: secondCtx} {
		go func() {
			<-start
			e.TickFocus(ctx, Focus{PRs: map[int]bool{7: true}})
			done <- struct{}{}
		}()
	}
	close(start)
	<-done
	<-done
	eventually(t, "winning review", func() bool { return h.taskOn(7, shaA, 1) != "" })
	if !held.Load() || misses.Load() != 1 {
		t.Fatalf("claim held = %v, misses = %d", held.Load(), misses.Load())
	}
	if got := h.gh.countCalls("POST /repos/" + testRepo + "/check-runs"); got != 1 {
		t.Fatalf("created %d checks", got)
	}
	h.k.finish(h.taskOn(7, shaA, 1), kagent.StateCompleted, report(t, passing))
	eventually(t, "claim released", func() bool { return !held.Load() })
}

func TestFocusedClaimContentionRetries(t *testing.T) {
	h := newPR7Harness(t)
	e, ctx, _ := h.start()
	available := false
	e.ClaimPR = func(context.Context, string, int, string) (func(), bool) { return func() {}, available }
	f := Focus{PRs: map[int]bool{7: true}}
	if e.TickFocus(ctx, f) || h.gh.check(shaA) != nil {
		t.Fatal("busy PR was covered")
	}
	available = true
	if !e.TickFocus(ctx, f) {
		t.Fatal("retry did not cover the released PR")
	}
	eventually(t, "retried review", func() bool { return h.taskOn(7, shaA, 1) != "" })
}

type pendingCheck struct{ GitHub }

func (p pendingCheck) UpdateCheckRun(ctx context.Context, _ string, _ int64, _ github.CheckRunWrite) (*github.CheckRun, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(time.Second):
		return nil, nil
	}
}

func TestClaimDeadlineCancelsDispatchedCheck(t *testing.T) {
	// The probe succeeded, then the backend disappeared. No heartbeat or
	// worker cancellation is needed to end a pending client request.
	e := Engine{gh: pendingCheck{}, ClaimSession: context.Background(), ClaimWriteTimeout: 20 * time.Millisecond, VerifyClaimSession: func(context.Context) error { return nil }}
	_, err := e.updateCheckRun(context.Background(), "org/repo", 1, github.CheckRunWrite{})
	if err != context.DeadlineExceeded {
		t.Fatalf("pending check returned %v", err)
	}
}

func TestFullQueueIdentifiesClaimOnlyGap(t *testing.T) {
	h := newPR7Harness(t)
	e, ctx, _ := h.start()
	e.ClaimPR = func(context.Context, string, int, string) (func(), bool) { return nil, false }
	if e.Reconcile(ctx) {
		t.Fatal("uncovered local pass reported complete")
	}
	q := e.QueueSnapshot()
	want := ActiveReview{Repository: testRepo, PullRequest: 7, Head: shaA}
	if q.Complete || !q.OnlyClaimGaps || len(q.SkippedClaims) != 1 || q.SkippedClaims[0] != want {
		t.Fatalf("claim coverage = %+v", q)
	}
}

func TestUnreadSharedHeadDoesNotCertifyPeerGap(t *testing.T) {
	h := newPR7Harness(t)
	h.gh.addPR(&fakePR{Number: 8, Title: "also uses head", Head: shaA})
	e, ctx, _ := h.start()
	e.ClaimPR = func(context.Context, string, int, string) (func(), bool) { return func() {}, true }
	path := "GET /repos/" + testRepo + "/commits/" + shaA + "/check-runs"
	h.gh.failWith(path, http.StatusBadGateway)
	if e.Reconcile(ctx) {
		t.Fatal("failed shared-head read covered full queue")
	}
	q := e.QueueSnapshot()
	if q.Complete || q.OnlyClaimGaps || len(q.ObservedHeads) != 0 {
		t.Fatalf("unread shared head certified queue: %+v", q)
	}
	f := Focus{PRs: map[int]bool{7: true, 8: true}}
	if e.TickFocus(ctx, f) {
		t.Fatal("unread shared head skipped focused retry")
	}
	h.gh.failWith(path, 0)
	if !e.TickFocus(ctx, f) {
		t.Fatal("shared head not covered after retry")
	}
}
