package workflows_test

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"
)

// The invariants of work_item_stop.tla, on the real WorkItemWorkflow and the
// real author-apply activities:
//
//   - NoWriteAfterStop: no push, PR or enqueue starts after the run accepted a
//     stop, and none passes a fence that is newer than the run
//     (itemWorld.start, worldGitHub.write).
//   - StopSettled: after an accepted stop no run ends before the fence is up,
//     and none leaves an open or a queued PR (itemWorld.ended).
//   - StopReported: the run that accepted the stop ends as stopped
//     (itemWorld.ended).
//   - StopEnds: the run ends. The test environment fails a run that waits for
//     nothing.

// loseThePR stops the item while the PR opens. No attempt of the publish gets
// GitHub's answer, and the first call of the compensation to read fails.
func loseThePR(w *itemWorld, stop func(*itemWorld), read string) {
	w.onStart = func(activity string, nth, attempt int) {
		if activity == "PublishVerifiedBundle" && nth == 1 && attempt == 1 {
			stop(w)
		}
		w.fault = func(call string, _ int) callFault {
			switch {
			case activity == "PublishVerifiedBundle" && call == "github.create":
				return callLost
			case activity == "PublishVerifiedBundle" && call == "github.find" && w.calls["github.create"] > 0,
				activity == "CompensateStop" && attempt == 1 && call == read:
				return callRefused
			}
			return callOK
		}
	}
}

// Each trace is TLC's counterexample for one Bug constant of
// work_item_stop.tla, or a second way to the same broken protocol.
func TestWorkItemStopReplay(t *testing.T) {
	stops := map[string]func(*itemWorld){
		"signal": (*itemWorld).stopBySignal,
		"update": (*itemWorld).stopByUpdate,
	}
	traces := []struct {
		name string
		runs int
		play func(w *itemWorld, stop func(*itemWorld))
		want string // the end of the last run
	}{
		{name: "deaf_backoff/stop during the wait before a re-queue", play: func(w *itemWorld, stop func(*itemWorld)) {
			w.onStart = func(activity string, nth, _ int) {
				switch {
				case activity == "CheckDeliveryStatus" && nth == 1:
					w.finishChecks("green")
				case activity == "CheckDeliveryStatus" && nth == 2:
					w.queueRemoves("failed_checks", false)
					w.after(time.Minute, func() { stop(w) })
				}
			}
		}},
		{name: "unread_stop/stop while the run reads a green PR", play: func(w *itemWorld, stop func(*itemWorld)) {
			w.onStart = func(activity string, nth, _ int) {
				if activity == "CheckDeliveryStatus" && nth == 1 {
					w.finishChecks("green")
					stop(w)
				}
			}
		}},
		{name: "dropped_stop/stop while the publish meets an outage", play: func(w *itemWorld, stop func(*itemWorld)) {
			w.onStart = func(activity string, nth, attempt int) {
				if activity == "PublishVerifiedBundle" && nth == 1 && attempt == 1 {
					stop(w)
				}
			}
			w.down("PublishVerifiedBundle", 1, 3)
		}},
		{name: "dropped_stop/stop while a person closes the PR", play: func(w *itemWorld, stop func(*itemWorld)) {
			w.onStart = func(activity string, nth, _ int) {
				if activity == "CheckDeliveryStatus" && nth == 1 {
					w.personCloses()
					stop(w)
				}
			}
		}},
		{name: "dropped_stop/stop while the queue merges the PR", play: func(w *itemWorld, stop func(*itemWorld)) {
			w.onStart = func(activity string, nth, _ int) {
				switch {
				case activity == "CheckDeliveryStatus" && nth == 1:
					w.finishChecks("green")
				case activity == "CheckDeliveryStatus" && nth == 2:
					w.queueMerges()
					stop(w)
				}
			}
		}},
		{name: "dropped_stop/stop while the run files the receipt of an empty turn", play: func(w *itemWorld, stop func(*itemWorld)) {
			w.author = func(int) string { return "empty" }
			w.onStart = func(activity string, nth, _ int) {
				if activity == "RecordTrackerReceipt" && nth == 1 {
					stop(w)
				}
			}
		}},
		{name: "gives_up/the fence is down for nine attempts", play: func(w *itemWorld, stop func(*itemWorld)) {
			w.onStart = func(activity string, nth, attempt int) {
				if activity == "AwaitTurnCommit" && nth == 1 && attempt == 1 {
					stop(w)
				}
			}
			w.down("RecordStopGeneration", 1, 9)
		}},
		{name: "gives_up/GitHub is down for nine attempts of the compensation", play: func(w *itemWorld, stop func(*itemWorld)) {
			w.onStart = func(activity string, nth, _ int) {
				if activity == "CheckDeliveryStatus" && nth == 1 {
					w.after(time.Second, func() { stop(w) })
				}
			}
			w.down("CompensateStop", 1, 9)
		}},
		{name: "blind_settle/the run never got the PR number and one lookup fails", play: func(w *itemWorld, stop func(*itemWorld)) {
			loseThePR(w, stop, "github.find")
		}},
		{name: "blind_settle/the run never got the PR number and one read of the intents fails", play: func(w *itemWorld, stop func(*itemWorld)) {
			loseThePR(w, stop, "fence.get")
		}},
		{name: "undrained_continue/stop during a wait before the run continues as new", play: func(w *itemWorld, stop func(*itemWorld)) {
			w.onStart = func(activity string, nth, _ int) {
				if activity == "CheckDeliveryStatus" && nth == 1 {
					w.env.SetContinueAsNewSuggested(true)
					w.after(time.Second, func() { stop(w) })
				}
			}
		}},
		{name: "undrained_continue/stop while a decide handler holds the run back", play: func(w *itemWorld, stop func(*itemWorld)) {
			w.onStart = func(activity string, nth, attempt int) {
				switch {
				case activity == "CheckDeliveryStatus" && nth == 1:
					w.env.SetContinueAsNewSuggested(true)
					w.after(29*time.Second, w.decides) // the next poll is at 30 s
				case activity == "RecordTrackerReceipt" && nth == 1 && attempt == 2:
					stop(w)
				}
			}
			w.down("RecordTrackerReceipt", 1, 1)
		}},
		{name: "no_fence/a stopped item runs again", runs: 2, play: func(w *itemWorld, stop func(*itemWorld)) {
			w.onStart = func(activity string, nth, _ int) {
				if activity == "CheckDeliveryStatus" && nth == 1 {
					w.after(time.Second, func() { stop(w) })
				}
			}
		}},
	}
	for _, tr := range traces {
		for kind, stop := range stops {
			t.Run(tr.name+"/"+kind, func(t *testing.T) {
				w := newItemWorld(t)
				tr.play(w, stop)
				var last itemRun
				for range max(tr.runs, 1) {
					last = w.run(w.input())
				}
				if !w.accepted {
					t.Fatalf("the trace stopped nothing:\n%s", strings.Join(w.trace, "\n"))
				}
				if last.err != nil || last.result.Status != "stopped" {
					w.broken("the last run ended as %q (error: %v), want stopped", last.result.Status, last.err)
				}
				w.check(t)
			})
		}
	}
}

// worldCalls are the calls that a run of a stopped item can lose.
var worldCalls = []string{
	"fence.stop", "fence.reserve", "fence.settle", "fence.get",
	"guard.push", "github.find", "github.create", "github.get", "github.enqueue",
	"github.dequeue", "github.comment", "github.close", "tracker.decide", "tracker.comment",
}

// The simulation picks the environment's steps and the faults from a seed.
// Each seed stops the item once, at any activity or in any wait, while CI,
// the merge queue and people act and dependencies fail. One call of each seed
// fails more often than the others.
func TestWorkItemStopSimulation(t *testing.T) {
	const seeds = 600
	stopped := 0
	for seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			w := playStopSeed(t, int64(seed))
			w.check(t)
			if w.accepted {
				stopped++
			}
			if seed%20 == 0 {
				again := playStopSeed(t, int64(seed))
				if !slices.Equal(w.trace, again.trace) {
					t.Errorf("the seed gave two traces:\n%s\n\n%s", strings.Join(w.trace, "\n"), strings.Join(again.trace, "\n"))
				}
			}
		})
	}
	t.Logf("%d of %d seeds stopped the item before it ended", stopped, seeds)
}

func playStopSeed(t *testing.T, seed int64) *itemWorld {
	rng := rand.New(rand.NewSource(seed))
	w := newItemWorld(t)
	w.blocked = rng.Intn(6) == 0
	w.author = func(int) string {
		return []string{"changes", "changes", "changes", "changes", "changes", "changes", "empty", "timeout"}[rng.Intn(8)]
	}
	stop := []func(*itemWorld){(*itemWorld).stopBySignal, (*itemWorld).stopByUpdate}[rng.Intn(2)]
	at, wait := 10+rng.Intn(16), time.Duration(rng.Intn(3))*time.Duration(1+rng.Intn(400))*time.Second
	if rng.Intn(4) == 0 {
		at = 1 + rng.Intn(9) // during the admission or the author turn
	}
	faults, weak := rng.Intn(6), worldCalls[rng.Intn(len(worldCalls))]
	w.fault = func(call string, _ int) callFault {
		if faults == 0 || rng.Intn(8) != 0 && (call != weak || rng.Intn(2) == 0) {
			return callOK
		}
		faults--
		return []callFault{callRefused, callLost}[rng.Intn(2)]
	}
	starts, sent, decided := 0, false, false
	send := func() {
		if !sent {
			sent = true
			stop(w)
		}
	}
	w.onStart = func(activity string, _, attempt int) {
		starts++
		switch rng.Intn(8) {
		case 0, 1, 2:
			w.finishChecks([]string{"green", "green", "red"}[rng.Intn(3)])
		case 3:
			w.queueMerges()
		case 4:
			reason := []string{"failed_checks", "timed_out", "merge_conflict", "manual"}[rng.Intn(4)]
			w.queueRemoves(reason, reason == "failed_checks" && rng.Intn(2) == 0)
		case 5:
			if rng.Intn(6) == 0 {
				w.personCloses()
			}
		case 6:
			w.blocked = false
		case 7:
			if activity == "CheckDeliveryStatus" && !decided {
				decided = true
				w.after(time.Duration(1+rng.Intn(30))*time.Second, w.decides)
			}
		}
		w.env.SetContinueAsNewSuggested(rng.Intn(6) == 0)
		if starts >= at && (attempt == 1 || activity == "RecordTrackerReceipt") {
			if wait == 0 {
				send()
			} else if !sent {
				w.after(wait, send)
			}
		}
	}
	for range 3 {
		last := w.run(w.input())
		if last.err == nil && last.result.Status != "stopped" {
			break
		}
	}
	return w
}
