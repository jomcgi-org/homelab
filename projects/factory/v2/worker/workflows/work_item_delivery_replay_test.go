package workflows_test

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
)

// The invariants of work_item_delivery.tla, on the real WorkItemWorkflow and
// the real author-apply activities:
//
//   - RoundHasCause, RoundsBounded: each author round after the first publish
//     answers a fact about the PR's head, and there are at most two. Each other
//     author turn fixes a finding of the review before the push
//     (itemWorld.beginTurn).
//   - NoFutileRequeue, QueuedIsReady: what the merge queue gets
//     (worldGitHub.EnqueuePullRequest).
//   - WaitHasOwner: the run does not wait for a PR that only the run can move
//     (itemWorld.start).
//   - NoLostCommit: no push removes a commit of a person
//     (worldGitHub.PushBareRepo).
//   - EndIsKnown, RunSurvives: how the run ends (itemWorld.ended).
//   - RunEnds: the run ends when CI, the queue and people go on
//     (itemWorld.start, worldMaxStarts).

// deliverySteps are what the environment does when the run starts an activity
// for the nth time. The key is "<activity> <n>". At each read of the PR that
// has no step, the environment brings the PR one step closer to its merge.
type deliverySteps map[string]func(*itemWorld)

func (steps deliverySteps) play(w *itemWorld) {
	w.onStart = func(activity string, nth, attempt int) {
		step := steps[fmt.Sprintf("%s %d", activity, nth)]
		switch {
		case attempt > 1:
		case step != nil:
			step(w)
		case activity == "CheckDeliveryStatus":
			w.goesOn()
		}
	}
}

func checks(result string) func(*itemWorld) {
	return func(w *itemWorld) { w.finishChecks(result) }
}

func removes(reason string, ci bool) func(*itemWorld) {
	return func(w *itemWorld) { w.queueRemoves(reason, ci) }
}

func pushes(by string, update bool) func(*itemWorld) {
	return func(w *itemWorld) { w.pushes(by, update) }
}

// atAttempt runs a step before attempt n of the first run of an activity.
func atAttempt(activity string, n int, step, setup func(*itemWorld)) func(*itemWorld) {
	return func(w *itemWorld) {
		setup(w)
		play := w.onStart
		w.onStart = func(name string, nth, attempt int) {
			play(name, nth, attempt)
			if name == activity && nth == 1 && attempt == n {
				step(w)
			}
		}
	}
}

func holds(kind string) func(*itemWorld) {
	return func(w *itemWorld) { w.holds(kind) }
}

func nothing(*itemWorld) {}

// noRoom keeps the pool full from the nth actor on.
func noRoom(n int) func(*itemWorld) {
	return func(w *itemWorld) {
		w.fault = func(c string, _ int) callFault {
			if c == "actor.resume" && w.started["ResumeActor"] >= n {
				return callRefused
			}
			return callOK
		}
	}
}

// lose drops the first n answers of a call.
func lose(call string, n int) func(*itemWorld) {
	return func(w *itemWorld) {
		w.fault = func(c string, nth int) callFault {
			if c == call && nth <= n {
				return callLost
			}
			return callOK
		}
	}
}

// refuse fails the first n calls.
func refuse(call string, n int) func(*itemWorld) {
	return func(w *itemWorld) {
		w.fault = func(c string, nth int) callFault {
			if c == call && nth <= n {
				return callRefused
			}
			return callOK
		}
	}
}

// Each trace is TLC's counterexample for one Bug constant of
// work_item_delivery.tla, or a second way to the same broken protocol.
func TestWorkItemDeliveryReplay(t *testing.T) {
	const completed, needsHuman = "completed", "needs_human"
	turnFails := func(outcome string) func(int) string {
		return func(turn int) string {
			if turn == 2 {
				return outcome
			}
			return "changes"
		}
	}
	reviewed := func(first string) func(int) string {
		return func(n int) string {
			if n == 1 {
				return first
			}
			return "clean"
		}
	}
	for _, tr := range []struct {
		name   string
		steps  deliverySteps
		author func(turn int) string
		review func(n int) string // the reviews before the push, or nil for none
		setup  func(*itemWorld)
		want   string // the end of the run
		rounds int    // the author rounds after the first publish
	}{
		{name: "restarts/the run continues as new while CI runs", want: completed, steps: deliverySteps{
			"CheckDeliveryStatus 1": func(w *itemWorld) { w.env.SetContinueAsNewSuggested(true) },
		}},
		{name: "rereads_removal/the queue removes a head and the round answers it", want: completed, rounds: 1, steps: deliverySteps{
			"CheckDeliveryStatus 1": checks("green"),
			"CheckDeliveryStatus 2": removes("failed_checks", true),
			"CheckDeliveryStatus 3": nothing,
		}},
		{name: "landing_round/the merge shows two reads after the entry is gone", want: completed, steps: deliverySteps{
			"CheckDeliveryStatus 1": checks("green"),
			"CheckDeliveryStatus 2": (*itemWorld).queueLands,
			"CheckDeliveryStatus 3": nothing,
		}},
		{name: "pinned_base/the head conflicts in the queue", want: completed, rounds: 1, steps: deliverySteps{
			"CheckDeliveryStatus 1": checks("green"),
			"CheckDeliveryStatus 2": func(w *itemWorld) { w.mainMoves(); w.queueRemoves("merge_conflict", false) },
		}},
		{name: "requeues_red/CI fails on the merge of a head that the run queued again", want: completed, rounds: 1, steps: deliverySteps{
			"CheckDeliveryStatus 1": checks("green"),
			"CheckDeliveryStatus 2": removes("failed_checks", false),
			"CheckDeliveryStatus 3": removes("failed_checks", true),
		}},
		{name: "uncapped_queue/a person removes each head", want: needsHuman, rounds: 2, steps: deliverySteps{
			"CheckDeliveryStatus 2": removes("manual", false),
			"CheckDeliveryStatus 4": removes("manual", false),
			"CheckDeliveryStatus 6": removes("manual", false),
		}},
		{name: "ignores_red/a required check fails", want: completed, rounds: 1, steps: deliverySteps{
			"CheckDeliveryStatus 1": checks("red"),
		}},
		{name: "ignores_conflict/main conflicts before the run queues the head", want: completed, rounds: 1, steps: deliverySteps{
			"CheckDeliveryStatus 1": (*itemWorld).mainMoves,
		}},
		{name: "ignores_conflict/GitHub needs two reads to compute the conflict", want: completed, rounds: 1, steps: deliverySteps{
			"CheckDeliveryStatus 1": func(w *itemWorld) { w.finishChecks("green"); w.mainMoves(); w.computes(2) },
		}},
		{name: "keeps_head/the formatter pushes while CI runs", want: completed, steps: deliverySteps{
			"CheckDeliveryStatus 1": pushes("formatter", false),
		}},
		{name: "keeps_head/the formatter pushes while the PR is in the queue", want: completed, steps: deliverySteps{
			"CheckDeliveryStatus 2": pushes("formatter", false),
		}},
		{name: "blind_create/the answer of the create is lost", want: completed, setup: lose("github.create", 1)},
		{
			name: "blind_create/a person pushes before the publish finds its PR", want: needsHuman,
			setup: atAttempt("PublishVerifiedBundle", 2, pushes("person", false), lose("github.create", 1)),
		},
		{name: "blind_create/a person closes the PR during a round", want: "closed", rounds: 1, steps: deliverySteps{
			"CheckDeliveryStatus 1": checks("red"),
			"AwaitTurnCommit 2":     (*itemWorld).personCloses,
		}},
		{name: "aborts_push/the push fails once", want: completed, setup: refuse("guard.push", 1)},
		{name: "aborts_push/GitHub fails during a push, and the guard calls it a refusal", want: completed, setup: func(w *itemWorld) {
			w.faults = 1
		}},
		{name: "aborts_push/GitHub is down for nine attempts of the publish", want: completed, setup: func(w *itemWorld) {
			w.down("PublishVerifiedBundle", 1, 3)
			w.down("PublishVerifiedBundle", 2, 3)
			w.down("PublishVerifiedBundle", 3, 3)
		}},
		{name: "fails_poll/GitHub is down for a read of the PR", want: completed, setup: func(w *itemWorld) {
			w.down("CheckDeliveryStatus", 1, 3)
		}},
		{name: "fails_turn/the actor of a later round fails", want: completed, rounds: 2, author: turnFails("fails"), steps: deliverySteps{
			"CheckDeliveryStatus 1": checks("red"),
		}},
		{name: "fails_turn/the guard refuses the patch of a later round", want: needsHuman, rounds: 1, author: turnFails("refused"), steps: deliverySteps{
			"CheckDeliveryStatus 1": checks("red"),
		}},
		{name: "fails_turn/the guard refuses the first patch", want: needsHuman, author: func(int) string { return "refused" }},
		{name: "fails_turn/factory-artifacts is down when the run reads the patch", want: completed, setup: func(w *itemWorld) {
			w.down("InspectAuthorTurn", 1, 3)
		}},
		{name: "silent_park/a later round has no patch", want: needsHuman, rounds: 1, author: turnFails("empty"), steps: deliverySteps{
			"CheckDeliveryStatus 1": checks("red"),
		}},
		{name: "silent_park/a later round has no time left", want: needsHuman, rounds: 1, author: turnFails("timeout"), steps: deliverySteps{
			"CheckDeliveryStatus 1": checks("red"),
		}},
		{name: "silent_report/the tracker is down when the PR merged", want: completed, setup: func(w *itemWorld) {
			w.down("RecordTrackerReceipt", 1, 3)
		}},
		{name: "silent_report/the tracker is down at the cap", want: needsHuman, rounds: 2, steps: deliverySteps{
			"CheckDeliveryStatus 1": checks("red"),
			"CheckDeliveryStatus 2": checks("red"),
			"CheckDeliveryStatus 3": checks("red"),
		}, setup: func(w *itemWorld) {
			w.down("RecordTrackerReceipt", 1, 3)
		}},
		{name: "no_lease/a person pushes during a round", want: completed, rounds: 1, steps: deliverySteps{
			"CheckDeliveryStatus 1": checks("red"),
			"AwaitTurnCommit 2":     pushes("person", false),
		}},
		{name: "no_lease/a check fails on the commit of a person", want: needsHuman, steps: deliverySteps{
			"CheckDeliveryStatus 1": func(w *itemWorld) { w.pushes("person", true); w.finishChecks("red") },
		}},
		{name: "blind_enqueue/a writer asks for changes after the read", want: completed, rounds: 1, steps: deliverySteps{
			"EnqueuePullRequest 1": holds("asked"),
		}},
		{name: "blind_enqueue/a person holds the PR after the read", want: completed, steps: deliverySteps{
			"EnqueuePullRequest 1": holds("person"),
		}},
		{name: "blind_enqueue/the answer of the enqueue is lost", want: completed, setup: lose("github.enqueue", 1)},
		{
			name: "blind_enqueue/the queue removes the head after the answer is lost", want: completed, rounds: 1,
			setup: atAttempt("EnqueuePullRequest", 2, removes("failed_checks", true), lose("github.enqueue", 1)),
		},
		{name: "fails_review/no worker is free for the review before the push", want: completed, review: reviewed("clean"), setup: noRoom(2)},
		{name: "fails_review/the actor of the review before the push fails", want: completed, review: reviewed("fails")},
		{name: "fails_review/the review of a later round fails", want: completed, rounds: 1, steps: deliverySteps{
			"CheckDeliveryStatus 1": checks("red"),
		}, review: func(n int) string {
			return []string{"clean", "fails"}[min(n, 2)-1]
		}},
		{name: "blames_author/the provider refuses the calls of the review before the push", want: completed, review: reviewed("exit 1")},
		{name: "blames_author/the review before the push ends without a report", want: completed, review: reviewed("no report")},
		{name: "drops_patch/the turn that fixes a finding fails", want: completed, review: reviewed("defect"), author: turnFails("fails")},
		{name: "drops_patch/the turn that fixes a finding has no time left", want: completed, review: reviewed("defect"), author: turnFails("timeout")},
	} {
		t.Run(tr.name, func(t *testing.T) {
			w := newItemWorld(t)
			w.author, w.review = tr.author, tr.review
			tr.steps.play(w)
			if tr.setup != nil {
				tr.setup(w)
			}
			in := w.input()
			in.SkipPrePushReview = tr.review == nil
			run := w.run(in)
			if run.err != nil || run.result.Status != tr.want || w.rounds-1 != tr.rounds {
				w.broken("the run ended as %q after %d rounds (error: %v), want %q after %d", run.result.Status, w.rounds-1, run.err, tr.want, tr.rounds)
			}
			w.check(t)
		})
	}
}

// A person starts an item again after its run ended. The tracker has the
// records of the first run, and refuses another text under one of their keys.
func TestWorkItemDeliveryStartsAgain(t *testing.T) {
	at := func(activity string, step func(*itemWorld)) func(*itemWorld, string) {
		return func(w *itemWorld, started string) {
			if started == activity {
				step(w)
			}
		}
	}
	red := at("CheckDeliveryStatus", checks("red"))
	for _, tr := range []struct {
		name   string
		author func(turn int) string
		step   func(w *itemWorld, started string) // before each activity
		want   string
		keys   int // the records of both runs in the tracker
	}{
		{name: "each run reaches the cap", step: red, want: "needs_human", keys: 2},
		{name: "the queue drops each head", want: "needs_human", keys: 2, step: at("CheckDeliveryStatus", func(w *itemWorld) {
			if w.openPR().queued {
				w.queueRemoves("failed_checks", false)
			} else {
				w.finishChecks("green")
			}
		})},
		{name: "the guard refuses each patch", want: "needs_human", keys: 2, step: at("PublishVerifiedBundle", func(w *itemWorld) {
			for sha := range w.commits {
				w.refused[sha] = true
			}
		})},
		{name: "a person pushes in each run", want: "needs_human", keys: 2, step: func(w *itemWorld, started string) {
			if started == "CheckDeliveryStatus" || started == "ReserveGrant" {
				w.pushes("person", false)
				w.finishChecks("red")
			}
		}},
		{name: "a later round of each run has no patch", step: red, want: "needs_human", keys: 4, author: func(turn int) string {
			return []string{"empty", "changes"}[turn%2]
		}},
		{name: "no run has a patch", want: "empty_patch", keys: 2, author: func(int) string { return "empty" }},
	} {
		t.Run(tr.name, func(t *testing.T) {
			w := newItemWorld(t)
			w.author = tr.author
			w.onStart = func(activity string, _, attempt int) {
				if tr.step != nil && attempt == 1 {
					tr.step(w, activity)
				}
			}
			for range 2 {
				if run := w.run(w.input()); run.err != nil || run.result.Status != tr.want {
					w.broken("the run ended as %q (error: %v), want %q", run.result.Status, run.err, tr.want)
				}
			}
			if len(w.keys) != tr.keys {
				w.broken("the tracker has %d records, want %d", len(w.keys), tr.keys)
			}
			w.check(t)
		})
	}
}

// A run of an older worker replays with this code, and its history has an end or
// an author round where a new run publishes the patch. So it keeps these steps.
func TestWorkItemDeliveryKeepsAnOlderRun(t *testing.T) {
	for _, tr := range []struct {
		review, author string // the first review, and the second author turn
		want           string // the end of the run, or "" when it fails
		turns          int
	}{
		{review: "fails", turns: 1},
		{review: "exit 1", author: "changes", want: "completed", turns: 2},
		{review: "defect", author: "fails", turns: 2},
		{review: "defect", author: "timeout", want: "timed_out", turns: 2},
	} {
		t.Run(tr.review+" "+tr.author, func(t *testing.T) {
			w := newItemWorld(t)
			w.older = "work-item-publishes-patch"
			w.review = func(n int) string { return []string{tr.review, "clean"}[min(n, 2)-1] }
			w.author = func(turn int) string { return []string{"changes", tr.author}[min(turn, 2)-1] }
			deliverySteps{}.play(w)
			in := w.input()
			in.SkipPrePushReview = false
			if run := w.run(in); run.result.Status != tr.want || (run.err != nil) != (tr.want == "") || w.turns != tr.turns {
				t.Errorf("the run ended as %q after %d author turns (error: %v)\ntrace:\n%s", run.result.Status, w.turns, run.err, strings.Join(w.trace, "\n"))
			}
		})
	}
}

// deliveryCalls are the calls that a delivery can lose.
var deliveryCalls = []string{
	"fence.reserve", "fence.settle", "fence.get", "guard.push", "github.find", "github.create",
	"github.update", "github.get", "github.ref", "github.enqueue", "tracker.gate", "tracker.receipt",
	"tracker.complete", "artifacts.get", "artifacts.put", "slot.acquire", "actor.resume",
}

// The simulation picks the environment's steps and the faults from a seed.
// After its budget is spent, the environment brings the PR to its merge, and
// the run must end.
func TestWorkItemDeliverySimulation(t *testing.T) {
	const seeds = 600
	ends := map[string]int{}
	for seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			w, end := playDeliverySeed(t, int64(seed))
			w.check(t)
			ends[end]++
			if seed%20 == 0 {
				if again, _ := playDeliverySeed(t, int64(seed)); !slices.Equal(w.trace, again.trace) {
					t.Errorf("the seed gave two traces:\n%s\n\n%s", strings.Join(w.trace, "\n"), strings.Join(again.trace, "\n"))
				}
			}
		})
	}
	t.Logf("the runs ended as %v", ends)
}

func playDeliverySeed(t *testing.T, seed int64) (*itemWorld, string) {
	rng := rand.New(rand.NewSource(seed))
	w := newItemWorld(t)
	w.author = func(turn int) string {
		if turn == 1 {
			return "changes"
		}
		return []string{"changes", "changes", "changes", "changes", "changes", "refused", "fails", "empty", "timeout"}[rng.Intn(9)]
	}
	w.review = func(int) string {
		return []string{"clean", "clean", "clean", "defect", "defect", "no report", "exit 1", "fails"}[rng.Intn(8)]
	}
	budget, acts, moves := 20+rng.Intn(60), rng.Intn(4), rng.Intn(3)
	faults, weak := rng.Intn(8), deliveryCalls[rng.Intn(len(deliveryCalls))]
	w.fault = func(call string, _ int) callFault {
		if faults == 0 || rng.Intn(8) != 0 && (call != weak || rng.Intn(2) == 0) {
			return callOK
		}
		faults--
		return []callFault{callRefused, callLost}[rng.Intn(2)]
	}
	act := func(f func()) {
		if acts > 0 && w.openPR() != nil {
			acts--
			f()
		}
	}
	step := func(call string) {
		switch rng.Intn(12) {
		case 0, 1, 2:
			w.finishChecks([]string{"green", "green", "green", "red"}[rng.Intn(4)])
		case 3:
			w.queueLands()
		case 4:
			w.mergeShows()
		case 5:
			reason := []string{"failed_checks", "timed_out", "invalid_merge_commit", "manual"}[rng.Intn(4)]
			w.queueRemoves(reason, reason == "failed_checks" && rng.Intn(2) == 0)
		case 6:
			if pr := w.openPR(); pr != nil && !pr.landing && moves > 0 {
				moves--
				w.mainMoves()
				w.computes(rng.Intn(3))
			}
		case 7:
			act(func() { w.pushes([]string{"formatter", "person"}[rng.Intn(2)], rng.Intn(3) == 0) })
		case 8:
			// The enqueue names the head and no hold, so nobody holds the PR
			// between its read and its mutation (README.md).
			if call != "fence.reserve" && call != "github.enqueue" {
				act(func() { w.holds([]string{"asked", "person"}[rng.Intn(2)]) })
			}
		case 9:
			w.releases()
		}
	}
	starts := 0
	w.onStart = func(activity string, _, _ int) {
		if starts++; starts > budget {
			faults, acts, moves = 0, 0, 0
			if activity == "CheckDeliveryStatus" {
				w.goesOn()
			}
			return
		}
		step("")
		w.env.SetContinueAsNewSuggested(rng.Intn(6) == 0)
	}
	w.onCall = func(call string, _ int) {
		if starts <= budget && rng.Intn(6) == 0 {
			step(call)
		}
	}
	in := w.input()
	in.SkipPrePushReview = false
	run := w.run(in)
	if run.err == nil && w.openPR() != nil && rng.Intn(2) == 0 {
		// A person starts the item again, and its PR is still open.
		budget, starts = 20+rng.Intn(60), 0
		faults, acts, moves = rng.Intn(4), rng.Intn(3), rng.Intn(2)
		in.BaseSHA = w.mainSHA()
		run = w.run(in)
	}
	if run.err != nil {
		return w, "failed"
	}
	return w, run.result.Status
}
