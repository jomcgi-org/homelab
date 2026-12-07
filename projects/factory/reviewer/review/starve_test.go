package review

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// HOME-1728: with every slot busy and high-priority heads arriving, a
// low-priority head must still start once it has waited StarveAfter.
func TestStarvedHeadStartsBeforePriority(t *testing.T) {
	for _, tc := range []struct {
		name string
		wait time.Duration
		want []int
	}{
		{name: "below the bound keeps priority order", wait: 40 * time.Minute, want: []int{3, 2, 1, 4}},
		{name: "past the bound goes first", wait: 50 * time.Minute, want: []int{1, 3, 2, 4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 12, 4, 15, 29, 0, 0, time.UTC)
			e := New(Config{Now: func() time.Time { return now }}, nil, nil, nil, nil)
			b := &Binding{Name: "homelab", BaseBranch: "main"}
			pr := func(n int) github.PullRequest {
				return github.PullRequest{Number: n, BaseRef: "main", HeadSHA: strings.Repeat(string(rune('a'+n)), 40)}
			}
			e.noteWaiting(b, []github.PullRequest{pr(1)}, true)
			now = now.Add(tc.wait)
			e.noteWaiting(b, []github.PullRequest{pr(1), pr(2), pr(3), pr(4)}, true)
			start := []candidate{{pr: pr(4)}, {pr: pr(2)}, {pr: pr(3)}, {pr: pr(1)}}
			e.prioritize(b, start, map[int]string{1: "low", 2: "high", 3: "urgent", 4: "low"})
			var got []int
			for _, c := range start {
				got = append(got, c.pr.Number)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("start order = %v, want %v", got, tc.want)
			}
		})
	}
}

// Among starved heads, the longest wait goes first, whatever the priority.
func TestStarvedHeadsStartOldestFirst(t *testing.T) {
	now := time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC)
	e := New(Config{Now: func() time.Time { return now }}, nil, nil, nil, nil)
	b := &Binding{Name: "homelab", BaseBranch: "main"}
	low := github.PullRequest{Number: 9, BaseRef: "main", HeadSHA: strings.Repeat("a", 40)}
	high := github.PullRequest{Number: 1, BaseRef: "main", HeadSHA: strings.Repeat("b", 40)}
	e.noteWaiting(b, []github.PullRequest{low}, true)
	now = now.Add(10 * time.Minute)
	e.noteWaiting(b, []github.PullRequest{low, high}, true)
	now = now.Add(time.Hour)
	start := []candidate{{pr: high}, {pr: low}}
	e.prioritize(b, start, map[int]string{1: "urgent", 9: "low"})
	if start[0].pr.Number != 9 {
		t.Fatalf("first start = %d, want the older starved head 9", start[0].pr.Number)
	}
}

// The gauges count only starved heads with green required checks and no
// running review, so they stay at zero while ordering can still heal.
func TestStarvedHeadsGaugeCountsGreenWaitingHeads(t *testing.T) {
	h := newHarness(t)
	h.cfg.Bindings[0].ReviewAfterChecks = true
	now := time.Date(2026, 12, 4, 15, 29, 0, 0, time.UTC)
	h.cfg.Now = func() time.Time { return now }
	shaRed, shaFresh := strings.Repeat("c", 40), strings.Repeat("d", 40)
	h.gh.setStatus(shaA, "pr-checks", "success", ciCreator)
	h.gh.setStatus(shaRed, "pr-checks", "failure", ciCreator)
	h.gh.setStatus(shaFresh, "pr-checks", "success", ciCreator)
	e := h.engine()
	b := &e.cfg.Bindings[0]
	green := github.PullRequest{Number: 1, BaseRef: "main", HeadSHA: shaA}
	red := github.PullRequest{Number: 2, BaseRef: "main", HeadSHA: shaRed}
	fresh := github.PullRequest{Number: 3, BaseRef: "main", HeadSHA: shaFresh}
	e.noteWaiting(b, []github.PullRequest{green, red}, true)
	now = now.Add(30 * time.Minute)
	e.noteWaiting(b, []github.PullRequest{green, red, fresh}, true)
	now = now.Add(20 * time.Minute)
	start := []candidate{{pr: green}, {pr: red}, {pr: fresh}}
	e.observeStarved(context.Background(), b, start)
	if got := testutil.ToFloat64(h.m.StarvedHeads.WithLabelValues("homelab")); got != 1 {
		t.Fatalf("starved heads = %v, want 1 (only the green head past the bound)", got)
	}
	if got := testutil.ToFloat64(h.m.OldestStarvedSeconds.WithLabelValues("homelab")); got != (50 * time.Minute).Seconds() {
		t.Fatalf("oldest starved wait = %vs, want 3000s", got)
	}
	// observeStarved reuses begin's read of this poll instead of reading again.
	e.checksRead[headKey{b.Name, shaRed}] = true
	e.observeStarved(context.Background(), b, start)
	if got := testutil.ToFloat64(h.m.StarvedHeads.WithLabelValues("homelab")); got != 2 {
		t.Fatalf("starved heads with begin's green read = %v, want 2", got)
	}
	// The read lasts one poll: the next pass reads the red head again.
	e.observeStarved(context.Background(), b, start)
	if got := testutil.ToFloat64(h.m.StarvedHeads.WithLabelValues("homelab")); got != 1 {
		t.Fatalf("starved heads after the poll = %v, want 1", got)
	}
	// A running review is not starved.
	e.inflight[headKey{b.Name, shaA}] = &running{number: 1, done: make(chan struct{})}
	e.observeStarved(context.Background(), b, start)
	if got := testutil.ToFloat64(h.m.StarvedHeads.WithLabelValues("homelab")); got != 0 {
		t.Fatalf("starved heads with the review running = %v, want 0", got)
	}
	if got := testutil.ToFloat64(h.m.OldestStarvedSeconds.WithLabelValues("homelab")); got != 0 {
		t.Fatalf("oldest starved wait with the review running = %v, want 0", got)
	}
}

// Between full passes, a focused pass drops a counted head once its review
// runs or its PR moves to another head, so a healed wait clears the alert
// without waiting for the next full pass (HOME-1728).
func TestStarvedHeadsRefreshBetweenFullPasses(t *testing.T) {
	h := newHarness(t)
	h.cfg.Bindings[0].ReviewAfterChecks = true
	now := time.Date(2026, 12, 4, 15, 29, 0, 0, time.UTC)
	h.cfg.Now = func() time.Time { return now }
	shaB := strings.Repeat("b", 40)
	h.gh.setStatus(shaA, "pr-checks", "success", ciCreator)
	h.gh.setStatus(shaB, "pr-checks", "success", ciCreator)
	e := h.engine()
	b := &e.cfg.Bindings[0]
	one := github.PullRequest{Number: 1, BaseRef: "main", HeadSHA: shaA}
	two := github.PullRequest{Number: 2, BaseRef: "main", HeadSHA: shaB}
	e.noteWaiting(b, []github.PullRequest{one, two}, true)
	now = now.Add(time.Hour)
	e.observeStarved(context.Background(), b, []candidate{{pr: one}, {pr: two}})
	gauge := func() float64 { return testutil.ToFloat64(h.m.StarvedHeads.WithLabelValues("homelab")) }
	if got := gauge(); got != 2 {
		t.Fatalf("starved heads after the full pass = %v, want 2", got)
	}
	// PR 1's review starts.
	e.inflight[headKey{b.Name, shaA}] = &running{number: 1, done: make(chan struct{})}
	e.refreshStarved(b)
	if got := gauge(); got != 1 {
		t.Fatalf("starved heads after PR 1 started = %v, want 1", got)
	}
	// PR 2 moves to a new head, which starts a new wait.
	two.HeadSHA = strings.Repeat("c", 40)
	e.noteWaiting(b, []github.PullRequest{one, two}, true)
	e.refreshStarved(b)
	if got := gauge(); got != 0 {
		t.Fatalf("starved heads after PR 2 moved = %v, want 0", got)
	}
	if got := testutil.ToFloat64(h.m.OldestStarvedSeconds.WithLabelValues("homelab")); got != 0 {
		t.Fatalf("oldest starved wait = %v, want 0", got)
	}
}
