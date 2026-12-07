package dispatch_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

// Replay of the merge queue model (specs/merge_queue/merge_queue.tla)
// against the real engine, its Postgres store and the fake GitHub, kagent
// and clock. Each step is a model action; "Connector" is three polls, which
// run every enabled connector action. After every step the harness checks
// the model's invariants on the implementation's state:
//
//   - RequeueBounded: at most queueRequeueCap (2) re-queue keys per head.
//   - QueuedHeadGreen: a queued head has both required checks green.
//   - StoppedNeverEnqueued: no enqueue after the work item stopped.
//   - NoSilentPark: a live work item in review at its removed head, with no
//     round running, has raised the alert metric.
//
// The bar_head trace is the counterexample TLC prints for the protocol
// before HOME-1513 (merge_queue_bug_bar_head.cfg). It passes here because
// the engine now surfaces the park.

// MergeQueueRemoval serves the removal that removeFromQueue recorded.
func (g *fakeGitHub) MergeQueueRemoval(_ context.Context, _ string, number int) (*github.MergeQueueRemoval, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls++
	if r := g.removals[number]; r != nil {
		c := *r
		return &c, nil
	}
	return nil, nil
}

// removeFromQueue is the model's QueueRemove: GitHub drops the entry with a
// reason. The removal time is the engine's clock.
func (g *fakeGitHub) removeFromQueue(pr int, reason string, at time.Time) {
	g.eject(pr)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.removals == nil {
		g.removals = map[int]*github.MergeQueueRemoval{}
	}
	g.removals[pr] = &github.MergeQueueRemoval{Reason: reason, At: at}
}

func (g *fakeGitHub) headOf(pr int) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.byNumber(pr)
	g.sync(p)
	return p.pr.HeadSHA
}

func (g *fakeGitHub) greenOn(sha string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	ok := map[string]bool{}
	for _, c := range g.checks[sha] {
		ok[c.Name] = c.Status == "completed" && c.Conclusion == "success"
	}
	return ok["test"] && ok["semgrep-review"]
}

type queueReplay struct {
	enqueuesAtStop int // -1 until the work item stops
}

func (q *queueReplay) check(v *env, action string) {
	v.t.Helper()
	var n int
	if err := v.st.DB.QueryRow(`SELECT coalesce(max(c), 0) FROM (
		SELECT count(*) AS c FROM outbox WHERE dedupe_key LIKE 'comment/requeue/%'
		GROUP BY regexp_replace(dedupe_key, '/[0-9]+$', '')) per_head`).Scan(&n); err != nil {
		v.t.Fatal(err)
	}
	if n > 2 {
		v.t.Fatalf("after %s: RequeueBounded: %d re-queues of one head", action, n)
	}
	if v.gh.queued(1) {
		if head := v.gh.headOf(1); !v.gh.greenOn(head) {
			v.t.Fatalf("after %s: QueuedHeadGreen: head %s is queued without green checks", action, head)
		}
	}
	w := v.work(101)
	if w.State == store.WorkStopped && q.enqueuesAtStop < 0 {
		q.enqueuesAtStop = len(v.gh.Enqueues())
	}
	if q.enqueuesAtStop >= 0 && len(v.gh.Enqueues()) > q.enqueuesAtStop {
		v.t.Fatalf("after %s: StoppedNeverEnqueued: enqueues %v after the stop", action, v.gh.Enqueues())
	}
	pr, err := v.st.PullRequestFor(v.ctx, w.ID)
	if err != nil {
		v.t.Fatal(err)
	}
	if w.State == store.WorkReview && pr != nil && pr.EjectedHeadSHA != "" && pr.EjectedHeadSHA == v.gh.headOf(1) &&
		!v.gh.queued(1) && surfaced(v) == 0 {
		v.t.Fatalf("after %s: NoSilentPark: PR parked at removed head %s with no alert", action, pr.EjectedHeadSHA)
	}
}

// surfaced sums the metrics the alert FactoryMergeQueueNeedsPerson reads.
func surfaced(v *env) float64 {
	n := testutil.ToFloat64(v.m.QueueParks)
	for _, reason := range []string{"failed_checks", "merge_conflict", "invalid_merge_commit", "other", "unread", "manual"} {
		n += testutil.ToFloat64(v.m.QueueRemovals.WithLabelValues(reason, "capped"))
		n += testutil.ToFloat64(v.m.QueueRemovals.WithLabelValues(reason, "round_limit"))
	}
	return n
}

func step(name string, do func(v *env)) replayStep { return replayStep{name, do} }

var (
	connector = step("Connector", func(v *env) { v.poll(); v.poll(); v.poll() })
	ciGreen   = step("CIDone(green)+ReviewDone(green)", func(v *env) { v.gh.green(v.gh.headOf(1)) })
	enqueue   = step("Enqueue", func(v *env) {
		v.poll()
		if !v.gh.queued(1) {
			v.t.Fatalf("Enqueue: head %s is not queued; enqueues %v", v.gh.headOf(1), v.gh.Enqueues())
		}
	})
	groupInfra = step("MergeGroup(reviewer fails)", func(v *env) {
		v.gh.mergeGroup(1, "group-"+v.gh.headOf(1))
		v.poll()
		v.gh.check("group-"+v.gh.headOf(1), "test", 100, "success")
		v.gh.check("group-"+v.gh.headOf(1), "semgrep-review", 200, "failure")
	})
	groupCI = step("MergeGroup(CI fails)", func(v *env) {
		v.gh.mergeGroup(1, "group-"+v.gh.headOf(1))
		v.poll()
		v.gh.check("group-"+v.gh.headOf(1), "test", 100, "failure")
	})
	queueMerge = step("QueueMerge", func(v *env) { v.gh.merge(1, "merge-"+v.gh.headOf(1)) })
	baseMoves  = step("BaseMoves", func(v *env) { v.gh.conflict(1) })
	// The head still conflicts after main moves again (HOME-1817).
	baseMovesPastConflict = step("BaseMovesPastConflict", func(v *env) { v.gh.mainMoves(1, "main-2") })
	coderIdle             = step("CoderIdle", func(v *env) {
		v.kg.finish(v.kg.lastTask(), kagent.StateCompleted, "No change.", nil)
	})
	stop = step("Stop", func(v *env) {
		if _, err := v.st.StopIssue(v.ctx, "HL-7", "operator stop", "joe"); err != nil {
			v.t.Fatal(err)
		}
	})
	backoff = func(d time.Duration) replayStep {
		return step("Backoff(+"+d.String()+")", func(v *env) { v.clk.Advance(d) })
	}
)

func queueRemove(reason string) replayStep {
	return step("QueueRemove("+reason+")", func(v *env) { v.gh.removeFromQueue(1, reason, v.clk.Now()) })
}

func push(sha string) replayStep {
	return step("Push("+sha+")", func(v *env) { v.gh.push("factory/HL-7", sha, "fix: "+sha) })
}

func coderPush(sha string) replayStep {
	return step("CoderPush("+sha+")", func(v *env) {
		v.gh.push("factory/HL-7", sha, "fix: "+sha)
		v.kg.finish(v.kg.lastTask(), kagent.StateCompleted, "Pushed factory/HL-7.", nil)
	})
}

func expect(name string, ok func(v *env) bool) replayStep {
	return step("Assert("+name+")", func(v *env) {
		v.t.Helper()
		if !ok(v) {
			v.t.Fatalf("%s: enqueues %v, work item %+v, rounds %d", name, v.gh.Enqueues(), v.work(101), len(v.rounds()))
		}
	})
}

func enqueues(n int) replayStep {
	return expect("enqueues", func(v *env) bool { return len(v.gh.Enqueues()) == n })
}

func lastRound(trigger, text string) replayStep {
	return expect("round "+trigger, func(v *env) bool {
		r := v.rounds()
		return len(r) > 0 && r[0].Trigger == trigger && strings.Contains(r[0].Prompt, text)
	})
}

func removals(reason, action string, n float64) replayStep {
	return expect("removals "+reason+"/"+action, func(v *env) bool {
		return testutil.ToFloat64(v.m.QueueRemovals.WithLabelValues(reason, action)) == n
	})
}

func TestMergeQueueModelReplay(t *testing.T) {
	start := seq(ciGreen, enqueue)
	for _, tc := range []struct {
		name  string
		trace []replayStep
	}{
		// Witness (NoMergeAfterRequeue): an infrastructure removal re-queues
		// the same head after the backoff, and it merges.
		{"requeue_then_merge", seq(start, groupInfra, queueRemove("failed_checks"),
			connector, enqueues(1), expect("still merging", func(v *env) bool { return v.work(101).State == store.WorkMerging }),
			backoff(5*time.Minute), connector, enqueues(2), removals("failed_checks", "requeued", 1),
			queueMerge, connector, expect("done", func(v *env) bool { return v.work(101).State == store.WorkDone }))},
		// A timeout or another queue-side reason is infrastructure too. The
		// third removal of one head passes the cap: alert, then a round.
		{"requeue_cap", seq(start, queueRemove("timed_out"), backoff(5*time.Minute), connector, enqueues(2),
			queueRemove("timed_out"), backoff(10*time.Minute), connector, enqueues(3),
			queueRemove("timed_out"), backoff(20*time.Minute), connector, enqueues(3),
			removals("other", "requeued", 2), removals("other", "capped", 1), lastRound("review", "merge queue"),
			coderIdle, connector, expect("parked", func(v *env) bool { return testutil.ToFloat64(v.m.QueueParks) == 1 }))},
		// #9276: invalid_merge_commit starts a rebase round that asks for one
		// commit; the new head is enqueued.
		{"invalid_merge_commit", seq(start, queueRemove("invalid_merge_commit"), connector, enqueues(1),
			lastRound("rebase", "git merge --squash sha-1"), removals("invalid_merge_commit", "rebase_round", 1),
			coderPush("sha-2"), ciGreen, connector, enqueues(2),
			expect("new head", func(v *env) bool { return v.gh.Enqueues()[1] == "sha-2" }))},
		{"merge_conflict", seq(start, baseMoves, queueRemove("merge_conflict"), connector, enqueues(1),
			lastRound("rebase", "--force-with-lease"), removals("merge_conflict", "rebase_round", 1),
			expect("one rebase round", func(v *env) bool { return v.work(101).RebaseRounds == 1 && len(v.rounds()) == 1 }))},
		// The rebase round pushes nothing and the PR parks. main moves past
		// the parked head, so the new head and base pair starts one more
		// rebase round (HOME-1817).
		{"conflict_after_base_moves", seq(start, baseMoves, queueRemove("merge_conflict"), connector, coderIdle, connector,
			expect("parked", func(v *env) bool { return testutil.ToFloat64(v.m.QueueParks) == 1 && len(v.rounds()) == 1 }),
			connector, expect("same pair parked", func(v *env) bool { return len(v.rounds()) == 1 }),
			baseMovesPastConflict, connector,
			expect("second rebase round", func(v *env) bool {
				r := v.rounds()
				return v.work(101).RebaseRounds == 2 && len(r) == 2 && r[0].Trigger == "rebase" && r[1].Trigger == "rebase" &&
					(strings.Contains(r[0].Prompt, "Rebase round 2") || strings.Contains(r[1].Prompt, "Rebase round 2"))
			}))},
		// A real CI failure in the merge group goes back to the coder.
		{"real_ci_failure", seq(start, groupCI, queueRemove("failed_checks"), connector, enqueues(1),
			lastRound("review", `Check "test": completed / failure`), removals("failed_checks", "review_round", 1))},
		// TLC's counterexample for Bug = "bar_head": a removed head, a round
		// that pushes nothing. The engine surfaces the park.
		{"bar_head_counterexample", seq(start, groupCI, queueRemove("failed_checks"), connector, coderIdle, connector,
			expect("parked", func(v *env) bool { return testutil.ToFloat64(v.m.QueueParks) == 1 }))},
		// A stop during the backoff wins: no re-queue.
		{"stop_during_backoff", seq(start, queueRemove("failed_checks"), connector, stop, backoff(10*time.Minute),
			connector, enqueues(1))},
		// The head moves during the backoff: the old head is never
		// re-queued, and the new head needs its own green checks.
		{"head_moved", seq(start, queueRemove("failed_checks"), connector, push("sha-2"), backoff(10*time.Minute),
			connector, enqueues(1), ciGreen, connector, enqueues(2),
			expect("new head", func(v *env) bool { return v.gh.Enqueues()[1] == "sha-2" }))},
		// The reviewer fails the new head: it never enters the queue.
		{"review_fails_new_head", seq(start, queueRemove("invalid_merge_commit"), connector, coderPush("sha-2"),
			step("CIDone(green)+ReviewDone(red)", func(v *env) {
				v.gh.check("sha-2", "test", 100, "success")
				v.gh.check("sha-2", "semgrep-review", 200, "failure")
			}), connector, enqueues(1))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := newDeliveryEnv(t)
			v.delivered()
			h := &queueReplay{enqueuesAtStop: -1}
			for _, s := range tc.trace {
				s.do(v)
				h.check(v, s.action)
			}
		})
	}
}

func TestConnectorWindowAdmission(t *testing.T) {
	for _, route := range []string{"initial", "requeue"} {
		for _, tc := range []struct {
			name, approval string
			remaining      time.Duration
			admit          bool
		}{
			{"current", "sha-1", time.Hour, true},
			{"missing", "", time.Hour, false},
			{"stale", "sha-0", time.Hour, false},
			{"expired", "sha-1", 0, false},
		} {
			t.Run(route+"/"+tc.name, func(t *testing.T) {
				v := newDeliveryEnv(t)
				v.delivered()
				v.gh.green("sha-1")
				prior := 0
				if route == "requeue" {
					enqueue.do(v)
					queueRemove("timed_out").do(v)
					backoff(5 * time.Minute).do(v)
					prior = 1
				}
				if tc.approval != "" {
					v.gh.review(1, "APPROVED", "jomcgi", tc.approval, "")
				}
				expiry := v.clk.Now().Add(tc.remaining).Unix()
				v.gh.mu.Lock()
				for i := range v.gh.checks["sha-1"] {
					c := &v.gh.checks["sha-1"][i]
					if c.Name == "semgrep-review" {
						c.Text = reviewText(fmt.Sprintf(`{"blocking":[],"window_expiry":%d}`, expiry))
					}
				}
				v.gh.mu.Unlock()
				connector.do(v)
				want := prior
				if tc.admit {
					want++
				}
				if got := len(v.gh.Enqueues()); got != want {
					t.Fatalf("enqueue count = %d, want %d", got, want)
				}
			})
		}
	}
}
