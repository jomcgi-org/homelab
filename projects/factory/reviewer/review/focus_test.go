package review

import (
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
	got := mergeSnapshot(old, part, &Focus{PRs: map[int]bool{2: true, 3: true}})
	if len(got.Waiting) != 3 || got.Waiting[0].PullRequest != 1 || got.Waiting[1].Head != other.Head || got.Waiting[2].PullRequest != 3 || got.Waiting[2].Position != 3 {
		t.Fatalf("waiting = %+v", got.Waiting)
	}
	if len(got.QuotaHeld) != 0 || !got.ObservedAt.Equal(part.ObservedAt) || got.Complete {
		t.Fatalf("merged = %+v; a merged snapshot is never complete", got)
	}
	// A new head of a waiting PR replaces the old head's entry.
	newHead := QueueSnapshot{ObservedAt: time.Unix(3, 0), Waiting: []QueueEntry{{PullRequest: 1, Head: "a2", Position: 1}}}
	if again := mergeSnapshot(got, newHead, &Focus{Heads: map[string]bool{"a2": true}}); again.Complete || len(again.Waiting) != 3 || again.Waiting[0].Head != other.Head || again.Waiting[1].PullRequest != 3 || again.Waiting[2].Head != "a2" {
		t.Fatalf("new head = %+v", again.Waiting)
	}
	// A first focused pass after a restart observes, but not completely.
	if first := mergeSnapshot(QueueSnapshot{}, part, &Focus{PRs: map[int]bool{3: true}}); first.ObservedAt.IsZero() || first.Complete {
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
