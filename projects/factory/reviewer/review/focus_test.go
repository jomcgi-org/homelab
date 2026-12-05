package review

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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

	// Both repositories have a new head for PR 8. A ticket wake names
	// only the second repository, so the first observation must survive.
	firstPush, secondPush := sha40('d'), sha40('e')
	h.gh.push(8, firstPush)
	other.push(8, secondPush)
	if !e.TickFocus(ctx, Focus{ByRepository: map[string]map[int]bool{second.repo(): {8: true}}}) {
		t.Fatal("repository-scoped reply pass was incomplete")
	}
	check(false, testRepo, newHead, second.repo(), secondPush)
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

func TestClosedAfterListingGetsNoNewCheck(t *testing.T) {
	h := newPR7Harness(t)
	h.gh.closeAfterPage = [2]int{1, 7}
	e, ctx, _ := h.start()
	e.TickFocus(ctx, Focus{PRs: map[int]bool{7: true}})
	failIf(t, h.gh.check(shaA) != nil, "created a check after closure")
}

// Hold the discovery pass in its queue read after it has launched workers.
type blockedMergeGroupRead struct {
	GitHub
	started chan struct{}
}

func (g *blockedMergeGroupRead) MergeGroupHeads(ctx context.Context, _, _ string) (map[string]bool, error) {
	close(g.started)
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestInterruptedDiscoveryWorkerCompletesOriginalCheck(t *testing.T) {
	h := newPR7Harness(t)
	e, service, _ := h.start()
	queue := &blockedMergeGroupRead{GitHub: e.gh, started: make(chan struct{})}
	e.gh = queue
	scan, interrupt := ScanContext(service)
	defer interrupt()
	result := make(chan bool, 1)
	go func() { result <- e.Reconcile(scan) }()

	select {
	case <-queue.started:
	case <-time.After(5 * time.Second):
		t.Fatal("discovery did not reach the queue read")
	}
	var task string
	eventually(t, "the scan's review task", func() bool {
		task = h.taskOn(7, shaA, 1)
		return task != ""
	})
	checkID := h.gh.check(shaA).ID
	interrupt()
	select {
	case complete := <-result:
		if complete {
			t.Fatal("interrupted discovery reported a complete scan")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("discovery did not stop")
	}

	h.k.finish(task, kagent.StateCompleted, report(t, passing))
	eventually(t, "the original worker to publish its result", func() bool {
		c := h.gh.check(shaA)
		return c != nil && c.ID == checkID && c.Conclusion == ConclusionSuccess
	})
}
