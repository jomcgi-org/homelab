// invariant: HOME-193-1

package workflows_test

import (
	"context"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

// The invariants of pr_review.tla, on the real PRReviewWorkflow and the real
// review-apply activities with their HTTP clients:
//
//   - IdleIsCurrent, GoalSettled, CheckCatchesUp: the check is right when the run waits or
//     ended, and some reconcile passes after the last change
//     (reviewWorld.settled, reviewWorld.reconciles).
//   - PassIsEarned, ChangesHaveDefect: what a check may say
//     (reviewWorld.postCheck).
//   - HoldShows: what the check may say while a turn runs
//     (reviewWorld.holdShows).
//   - ReviewedOnce, GoalOnce, TurnsBounded, ChecksFirst: the turns that the factory pays for
//     (reviewWorld.startModel).
//   - TurnKept: what may cancel a turn (reviewWorld.stopTurn).
//   - IdleIsCheap: a reconcile pass costs no read of a PR that did not change
//     (reviewWorld.start).
//   - SlotFreed: no round leaves a row in the admission
//     (reviewWorld.slotFreed).

// reviewSteps are what happens when the run starts an activity for the nth
// time ("<activity> <n>"), before or after the nth call to a dependency
// ("<call> <n>", "after <call> <n>"), when the run rests for the nth time
// ("rest <n>"), and after the nth end of a run ("end <n>").
type reviewSteps map[string]func(*reviewWorld)

func (steps reviewSteps) play(w *reviewWorld) {
	run := func(event string, nth int) bool {
		key := fmt.Sprintf("%s %d", event, nth)
		step := steps[key]
		if step != nil {
			delete(steps, key)
			step(w)
		}
		return step != nil
	}
	w.onStart = func(activity string, nth, attempt int) {
		if attempt == 1 {
			run(activity, nth)
		}
	}
	w.onCall = func(call string, nth int) { run(call, nth) }
	w.onServed = func(call string, nth int) { run("after "+call, nth) }
	w.onIdle = func(nth int) bool { return run("rest", nth) }
	w.onEnd = func(nth int) { run("end", nth) }
	w.play()
	for key := range steps {
		w.broken("the trace did not reach %q", key)
	}
}

// late and lost say what happens to the webhooks of a step.
func late(step func(*reviewWorld)) func(*reviewWorld) { return hooked("late", step) }
func lost(step func(*reviewWorld)) func(*reviewWorld) { return hooked("lost", step) }

func hooked(how string, step func(*reviewWorld)) func(*reviewWorld) {
	return func(w *reviewWorld) {
		w.how = how
		step(w)
		w.how = ""
	}
}

func inTurn(steps ...func(*reviewWorld)) func(*reviewWorld) {
	return func(w *reviewWorld) {
		for _, step := range steps {
			step(w)
		}
	}
}

func arrives(w *reviewWorld) { w.arrives(0) }

func labels(on bool) func(*reviewWorld) { return func(w *reviewWorld) { w.labels(on) } }

// waitsFor says what the check and the number of turns must be now.
func waitsFor(verdict string, turns int) func(*reviewWorld) {
	return func(w *reviewWorld) {
		if got := w.shows(); got != verdict || w.models != turns {
			w.broken("the check says %q after %d turns, want %q after %d", got, w.models, verdict, turns)
		}
	}
}

func pushesHead(w *reviewWorld) { w.pushes("") }

// The invariant files that a head can weaken.
const rootInvariants, appInvariants = "INVARIANTS.yaml", "app/INVARIANTS.yaml"

// weakHead makes the first head weaken an invariant.
func weakHead(w *reviewWorld) { w.weak[w.head] = appInvariants }

// gives returns the results in order, and then clean reviews.
func gives(results ...string) func(turn int) string {
	return func(turn int) string {
		if turn > len(results) {
			return "clean"
		}
		return results[turn-1]
	}
}

// failsCalls fails calls from to until of those that an activity makes.
func failsCalls(activity, call string, from, until int) func(*reviewWorld) {
	return func(w *reviewWorld) {
		n := 0
		w.fault = func(name string, _ int) callFault {
			if name == call && (w.act == activity || activity == "") {
				if n++; n >= from && n <= until {
					return callRefused
				}
			}
			return callOK
		}
	}
}

func outageOf(activity string, attempts int) func(*reviewWorld) {
	return func(w *reviewWorld) { w.down(activity, 1, attempts) }
}

// githubDown fails each call to GitHub for d.
func githubDown(d time.Duration) func(*reviewWorld) {
	return func(w *reviewWorld) {
		until := w.clock.Add(d)
		w.fault = func(call string, _ int) callFault {
			if strings.HasPrefix(call, "github.") && w.now().Before(until) {
				return callRefused
			}
			return callOK
		}
	}
}

// modelDown makes each turn that starts in the next d end with an error of the
// model provider.
func modelDown(d time.Duration) func(*reviewWorld) {
	return func(w *reviewWorld) {
		until := w.clock.Add(d)
		w.model = func(int) string {
			if w.now().Before(until) {
				return "exits"
			}
			return "clean"
		}
	}
}

// refusesModels makes the verifier refuse each run, also that of a stored
// review.
func refusesModels(w *reviewWorld) {
	w.refusing = true
	clear(w.truth)
}

func showsGroupsAfter(d time.Duration) func(*reviewWorld) {
	return func(w *reviewWorld) { w.slow = d }
}

func changesFiles(files ...worldFile) func(*reviewWorld) {
	return func(w *reviewWorld) { w.files = files }
}

// noDiff is a file that GitHub shows without its diff.
var noDiff = worldFile{path: "charts/app-1.0.0.tgz", data: []byte{0x1f, 0x8b}, noDiff: true}

func manyFiles(n int) []worldFile {
	files := make([]worldFile, n)
	for i := range files {
		files[i] = worldFile{path: fmt.Sprintf("projects/factory/v2/worker/generated/file-%03d.go", i), data: []byte("package generated")}
	}
	return files
}

func restarts(w *reviewWorld) { w.env.SetContinueAsNewSuggested(true) }

// Each trace is TLC's counterexample for one Bug constant of pr_review.tla, or
// a second way to the same broken protocol.
func TestPRReviewReplay(t *testing.T) {
	const (
		approved = review.VerdictApproved
		changes  = review.VerdictChangesRequested
		gated    = review.VerdictWaitingHumanGate
	)
	for _, tr := range []struct {
		name  string
		late  bool // CI passes a head after the first round, and not at once
		setup func(*reviewWorld)
		steps reviewSteps
		model func(turn int) string
		want  string // what the check says at the end
		turns int    // the turns that the factory paid for
	}{
		{name: "the review of a head that passes CI later", late: true, want: approved, turns: 1},
		{name: "restarts/the run continues as new after each round", want: approved, turns: 2, model: gives("partial"), steps: reviewSteps{
			"PrepareReview 1": restarts,
			"PrepareReview 2": restarts,
			"PrepareReview 3": restarts,
		}},
		{name: "the verifier refuses the stored review in the next run", want: approved, turns: 2, model: gives("proved"), steps: reviewSteps{
			"rest 1": (*reviewWorld).closes,
			"end 1":  inTurn((*reviewWorld).reopens, refusesModels),
		}},

		{name: "fails_outage/GitHub is down for a read of the PR", want: approved, turns: 1, setup: outageOf("PrepareReview", 3)},
		{name: "fails_outage/no actor starts", want: approved, turns: 1, setup: outageOf("CreateActor", 3)},
		{name: "fails_outage/factory-artifacts does not take the prompt", want: approved, turns: 1, setup: outageOf("StageReviewInputs", 3)},
		{name: "fails_outage/GitHub is down for a minute at the publish", want: approved, turns: 1, setup: outageOf("VerifyAndPublishReview", 5)},
		{name: "fails_outage/GitHub is down for three hours", want: approved, turns: 1, setup: githubDown(3 * time.Hour)},
		{name: "fails_outage/the PR changes 400 files", want: approved, turns: 1, setup: changesFiles(manyFiles(400)...)},

		{name: "unbounded_turns/four turns open a part of the files", want: approved, turns: 5, model: gives("partial", "partial", "partial", "partial")},
		{name: "unbounded_turns/the PR adds a chart archive", want: approved, turns: 1, setup: changesFiles(noDiff)},
		{name: "silent_end/no turn gives a report", want: review.VerdictNoReport, turns: 5, model: gives("partial", "broken", "fails", "partial", "partial", "partial")},
		{name: "silent_end/each turn takes too long", want: review.VerdictNoReport, turns: 5, model: gives("hangs", "hangs", "hangs", "hangs", "hangs", "hangs")},
		{name: "silent_end/the model provider is down for twelve hours", want: approved, turns: 15, setup: modelDown(12 * time.Hour)},

		{name: "drops_input/a person edits the body during the turn", want: approved, turns: 2, steps: reviewSteps{
			"AwaitTurnCommit 1": (*reviewWorld).edits,
		}},
		{name: "drops_input/a person comments during the turn, and the webhook gets lost", want: approved, turns: 2, steps: reviewSteps{
			"AwaitTurnCommit 1": lost((*reviewWorld).remarksOn),
		}},
		{name: "drops_input/a trusted person adds and edits a comment on the same head", want: approved, turns: 3, steps: reviewSteps{
			"rest 1": inTurn(waitsFor(approved, 1), (*reviewWorld).remarksOn),
			"rest 2": inTurn(waitsFor(approved, 2), (*reviewWorld).editsRemark),
		}},
		{name: "drops_input/a person edits the body during the publish", want: approved, turns: 2, steps: reviewSteps{
			"after github.pr 3": (*reviewWorld).edits,
		}},
		{name: "stages_newer_input/a bot edits the body before the prompt is there", want: approved, turns: 1, steps: reviewSteps{
			"StageReviewInputs 1": (*reviewWorld).edits,
		}},

		{name: "hold_rereviews/a person removes the label for the next run", want: approved, turns: 1, setup: func(w *reviewWorld) { w.label = true }, steps: reviewSteps{
			"rest 1": (*reviewWorld).closes,
			"end 1":  inTurn((*reviewWorld).reopens, labels(false)),
		}},
		{name: "hold_rereviews/a person approves a weaker invariant for the next run", want: approved, turns: 1, setup: weakHead, steps: reviewSteps{
			"rest 1": (*reviewWorld).closes,
			"end 1":  inTurn((*reviewWorld).reopens, (*reviewWorld).approves),
		}},
		{name: "hold_rereviews/CI posts the diff of the charts", want: approved, turns: 1, steps: reviewSteps{
			"rest 1": (*reviewWorld).postsHelmDiff,
		}},
		{name: "misses_review/factory-artifacts is down when the next run reads the review", want: approved, turns: 1, setup: failsCalls("PrepareReview", "artifacts.fetch", 2, 2), steps: reviewSteps{
			"rest 1": (*reviewWorld).closes,
			"end 1":  (*reviewWorld).reopens,
		}},
		{name: "forgets_turn/factory-artifacts is down when the run stores the review", want: approved, turns: 1, setup: failsCalls("", "artifacts.save", 1, 3), steps: reviewSteps{
			"rest 1": (*reviewWorld).closes,
			"end 1":  (*reviewWorld).reopens,
		}},
		{name: "forgets_turn/the run continues as new before it stores the review", want: approved, turns: 1, setup: failsCalls("", "artifacts.save", 1, 3), steps: reviewSteps{
			"VerifyAndPublishReview 1": restarts,
		}},
		{name: "forgets_model/the run publishes the review again", want: changes, turns: 1, model: gives("model")},

		{name: "opens_gate/a read of the invariants fails", want: gated, turns: 1, setup: func(w *reviewWorld) {
			weakHead(w)
			w.green[w.head] = true
			failsCalls("VerifyAndPublishReview", "github.file", 2, 2)(w)
		}},
		{name: "opens_gate/the PR weakens an invariant of the root file", want: gated, turns: 1, setup: func(w *reviewWorld) {
			w.weak[w.head], w.green[w.head] = rootInvariants, true
		}},
		{name: "opens_gate/a turn does not open a file without a diff", want: approved, turns: 2, model: gives("skips"), setup: func(w *reviewWorld) {
			w.green[w.head] = true
			changesFiles(noDiff)(w)
		}},
		{name: "opens_gate/a changed file does not get to the workspace", want: approved, turns: 1, setup: func(w *reviewWorld) {
			w.green[w.head] = true
			failsCalls("StageReviewInputs", "github.file", 3, 3)(w)
		}},
		{name: "late_hold/a person holds a queued PR and edits its body", late: true, want: gated, turns: 2, steps: reviewSteps{
			"rest 1": (*reviewWorld).passes,
			"rest 2": (*reviewWorld).queues,
			"rest 3": inTurn(lost(labels(true)), (*reviewWorld).edits),
		}},
		{name: "late_hold/a person holds a queued PR during its next turn", late: true, want: gated, turns: 2, steps: reviewSteps{
			"rest 1":              (*reviewWorld).passes,
			"rest 2":              (*reviewWorld).queues,
			"rest 3":              (*reviewWorld).edits,
			"AcquireReviewSlot 2": labels(true),
		}},
		{name: "late_hold/GitHub refuses the check of the merge group three times", late: true, want: gated, turns: 2, setup: func(w *reviewWorld) {
			w.takes = 12 * time.Minute
			failsCalls("VerifyAndPublishReview", "github.check.write", 4, 6)(w)
		}, steps: reviewSteps{
			"rest 1":              (*reviewWorld).passes,
			"rest 2":              (*reviewWorld).queues,
			"rest 3":              (*reviewWorld).edits,
			"AcquireReviewSlot 2": labels(true),
		}},
		{name: "late_hold/GitHub refuses the check of the merge group before the turn", late: true, want: gated, turns: 2, setup: failsCalls("VerifyAndPublishReview", "github.check.write", 4, 6), steps: reviewSteps{
			"rest 1": (*reviewWorld).passes,
			"rest 2": (*reviewWorld).queues,
			"rest 3": inTurn(lost(labels(true)), (*reviewWorld).edits),
		}},
		{name: "late_hold/a person holds the PR while the run waits to try a turn again", late: true, want: gated, turns: 3, model: gives("clean", "partial"), steps: reviewSteps{
			"rest 1":          (*reviewWorld).passes,
			"rest 2":          (*reviewWorld).edits,
			"PrepareReview 4": labels(true),
			"PrepareReview 5": func(w *reviewWorld) { w.closed("the run waits") },
		}},
		{name: "late_hold/a person holds a queued PR in the pause after an outage", late: true, want: gated, turns: 2, setup: func(w *reviewWorld) {
			for nth := 4; nth <= 7; nth++ {
				w.down("PrepareReview", nth, 3)
			}
		}, steps: reviewSteps{
			"rest 1": (*reviewWorld).passes,
			"rest 2": (*reviewWorld).queues,
			"rest 3": (*reviewWorld).edits,
			"PrepareReview 7": func(w *reviewWorld) { // the next pause is 4 minutes
				w.after(time.Minute, func() { w.labels(true) })
				w.after(2*time.Minute, func() { w.closed("the outage ended") })
			},
		}},
		{name: "blames_author/the model verifier is down", want: approved, turns: 1, model: gives("proved"), setup: failsCalls("", "model.verify", 1, 1)},
		{name: "blames_author/GitHub is down for a file of the model", want: approved, turns: 1, model: gives("proved"), setup: failsCalls("VerifyAndPublishReview", "github.file", 1, 1)},

		{name: "stale_head/a late webhook names the old head", want: approved, turns: 2, steps: reviewSteps{
			"AwaitTurnCommit 1": inTurn(late((*reviewWorld).edits), pushesHead),
			"AwaitTurnCommit 2": arrives,
		}},
		{name: "stale_head/the run continues as new before the late webhook", want: approved, turns: 2, steps: reviewSteps{
			"AwaitTurnCommit 1": inTurn(late((*reviewWorld).edits), pushesHead, restarts),
			"AwaitTurnCommit 2": arrives,
		}},
		{name: "sticky_close/a person closes the PR and opens it again", want: approved, turns: 2, steps: reviewSteps{
			"AwaitTurnCommit 1": inTurn((*reviewWorld).closes, (*reviewWorld).reopens),
		}},
		{name: "sticky_close/the webhook of the close comes after the next push", want: approved, turns: 2, steps: reviewSteps{
			"rest 1": inTurn(late((*reviewWorld).closes), (*reviewWorld).reopens, pushesHead, arrives),
		}},
		{name: "undrained_end/a person opens the PR again after the run read it", want: approved, turns: 2, steps: reviewSteps{
			"rest 1":            inTurn(late((*reviewWorld).edits), lost((*reviewWorld).closes), arrives),
			"after github.pr 5": (*reviewWorld).reopens,
		}},

		{name: "polls_ci_only/the webhook of an approval gets lost", want: approved, turns: 1, setup: weakHead, steps: reviewSteps{
			"rest 1": lost((*reviewWorld).approves),
		}},
		{name: "polls_ci_only/the webhook of a draft that is ready gets lost", want: approved, turns: 1, setup: func(w *reviewWorld) { w.state = "draft" }, steps: reviewSteps{
			"rest 1": lost((*reviewWorld).readies),
		}},
		{name: "polls_ci_only/the webhook of the checks gets lost", late: true, want: approved, turns: 1, steps: reviewSteps{
			"rest 1": lost((*reviewWorld).passes),
		}},

		{name: "a person makes a PR that waits for its checks a draft", late: true, want: approved, turns: 1, steps: reviewSteps{
			"rest 1": (*reviewWorld).drafts,
			"rest 2": inTurn(),
		}},

		{name: "skips_ci/a head fails CI, and the next one passes", late: true, want: approved, turns: 1, steps: reviewSteps{
			"rest 1": pushesHead,
			"rest 2": inTurn(), // a reconcile pass reads the checks again
		}},

		{name: "trusts_record/the turn of an attested head ends before the checks", late: true, want: approved, turns: 1, setup: (*reviewWorld).attests, steps: reviewSteps{
			"rest 1": waitsFor(review.VerdictWaitingCI, 1),
		}},
		{name: "trusts_record/a person holds an attested head", late: true, want: gated, turns: 1, setup: func(w *reviewWorld) {
			w.attests()
			w.label = true
		}},
		{name: "trusts_record/the webhook of the checks gets lost", late: true, want: approved, turns: 1, setup: (*reviewWorld).attests, steps: reviewSteps{
			"rest 1": lost((*reviewWorld).passes),
		}},
		{name: "skips_ci/the lookup of the record fails", late: true, want: approved, turns: 1, setup: func(w *reviewWorld) {
			w.attests()
			failsCalls("PrepareReview", "artifacts.ci", 1, 1)(w)
		}, steps: reviewSteps{
			"rest 1": waitsFor("nothing", 0),
		}},
		{name: "skips_ci/the head after an attested one has no record", late: true, want: approved, turns: 2, setup: (*reviewWorld).attests, steps: reviewSteps{
			"rest 1": func(w *reviewWorld) {
				w.records = false
				w.pushes("")
				w.records = true
			},
			"rest 2": waitsFor("nothing", 1),
		}},

		{name: "later head/the reviewer says that the finding of the last head is fixed", want: approved, turns: 2, model: gives("defects"), steps: reviewSteps{
			"rest 1": pushesHead,
		}},
		{name: "later head/the report leaves out the finding of the last head", want: changes, turns: 2, model: gives("defects", "forgets"), steps: reviewSteps{
			"rest 1": pushesHead,
		}},
		{name: "later head/the next run knows the finding of the last head", want: changes, turns: 2, model: gives("defects", "forgets"), steps: reviewSteps{
			"rest 1": (*reviewWorld).closes,
			"end 1":  inTurn((*reviewWorld).reopens, pushesHead),
		}},

		{name: "leaks_slot/factory-artifacts is down when the turn ends", want: approved, turns: 1, setup: failsCalls("", "slot.release", 1, 5)},
		{name: "leaks_slot/factory-artifacts is down when a push cancels the turn", want: approved, turns: 2, setup: failsCalls("", "slot.release", 1, 5), steps: reviewSteps{
			"AwaitTurnCommit 1": pushesHead,
		}},

		{name: "misses_group/the webhook of a merge group gets lost", late: true, want: approved, turns: 1, steps: reviewSteps{
			"rest 1": (*reviewWorld).passes,
			"rest 2": lost((*reviewWorld).queues),
		}},
		{name: "misses_group/GitHub shows the commit of a group after the last attempt", late: true, want: approved, turns: 1, setup: showsGroupsAfter(5 * time.Minute), steps: reviewSteps{
			"rest 1": (*reviewWorld).passes,
			"rest 2": (*reviewWorld).queues,
		}},
		{name: "late_group/GitHub shows the commit of a new group late", late: true, want: approved, turns: 1, setup: showsGroupsAfter(5 * time.Second), steps: reviewSteps{
			"rest 1": (*reviewWorld).passes,
			"rest 2": (*reviewWorld).queues,
		}},
		{name: "late_group/an old group asks for its check after the next one", late: true, want: approved, turns: 1, steps: reviewSteps{
			"rest 1": (*reviewWorld).passes,
			"rest 2": inTurn(late((*reviewWorld).queues), (*reviewWorld).leavesQueue, (*reviewWorld).queues, arrives),
		}},
		{name: "late_group/GitHub does not have the old group that asks for its check", late: true, want: approved, turns: 1, setup: func(w *reviewWorld) { w.prunes = true }, steps: reviewSteps{
			"rest 1": (*reviewWorld).passes,
			"rest 2": inTurn(late((*reviewWorld).queues), (*reviewWorld).leavesQueue, (*reviewWorld).queues, arrives),
		}},
		{name: "late_group/a person holds the PR after an old group asked for its check", late: true, want: gated, turns: 1, steps: reviewSteps{
			"rest 1": (*reviewWorld).passes,
			"rest 2": inTurn(late((*reviewWorld).queues), (*reviewWorld).leavesQueue, (*reviewWorld).queues),
			"rest 3": arrives,
			"rest 4": labels(true),
		}},
		{name: "late_group/a person holds the PR during a turn, and an old group asked last", late: true, want: gated, turns: 2, steps: reviewSteps{
			"rest 1":              (*reviewWorld).passes,
			"rest 2":              inTurn(late((*reviewWorld).queues), (*reviewWorld).leavesQueue, (*reviewWorld).queues),
			"rest 3":              arrives,
			"rest 4":              (*reviewWorld).edits,
			"AcquireReviewSlot 2": labels(true),
		}},
		{name: "late_group/the end of a group comes after the start of the next one", late: true, want: approved, turns: 1, steps: reviewSteps{
			"rest 1":                   (*reviewWorld).passes,
			"rest 2":                   (*reviewWorld).queues,
			"VerifyAndPublishReview 2": inTurn(late((*reviewWorld).leavesQueue), (*reviewWorld).queues, arrives),
		}},
		{name: "late_group/GitHub does not have the commit of an ended group", late: true, want: approved, turns: 1, setup: func(w *reviewWorld) { w.prunes = true }, steps: reviewSteps{
			"rest 1":                   (*reviewWorld).passes,
			"rest 2":                   (*reviewWorld).queues,
			"VerifyAndPublishReview 2": (*reviewWorld).leavesQueue,
		}},
		{name: "late_group/a person holds a PR whose group has its check", late: true, want: gated, turns: 1, steps: reviewSteps{
			"rest 1": (*reviewWorld).passes,
			"rest 2": (*reviewWorld).queues,
			"rest 3": labels(true),
		}},
		{name: "late_group/the end of a group comes after the check of the next one", late: true, want: gated, turns: 1, steps: reviewSteps{
			"rest 1": (*reviewWorld).passes,
			"rest 2": (*reviewWorld).queues,
			"rest 3": inTurn(late((*reviewWorld).leavesQueue), (*reviewWorld).queues),
			"rest 4": inTurn(arrives, labels(true)),
		}},
	} {
		t.Run(tr.name, func(t *testing.T) {
			w := newReviewWorld(t)
			w.model = tr.model
			if !tr.late {
				w.passesAtOnce()
			}
			if tr.setup != nil {
				tr.setup(w)
			}
			tr.steps.play(w)
			if got := w.shows(); got != tr.want || w.models != tr.turns {
				w.broken("the check says %q after %d turns, want %q after %d", got, w.models, tr.want, tr.turns)
			}
			w.check(t)
		})
	}
}

// While the provider is out of quota the run starts no turn that cannot work, and
// the check blames no turn. The PR is the only caller of the broker here, so its
// own probes must end the warning (HOME-2778).
func TestPRReviewWaitsForQuota(t *testing.T) {
	warns := func(d time.Duration) func(*reviewWorld) { return func(w *reviewWorld) { w.warns(d) } }
	for _, tr := range []struct {
		name         string
		setup        func(*reviewWorld)
		steps        reviewSteps
		turns, slots int
		reads        int // of the PR at most: a reconcile pass costs none
	}{
		{name: "the warning ends before the first probe", setup: warns(10 * time.Minute), turns: 1, slots: 1, reads: 5},
		{name: "four probes find the warning, more than the turns without a report", setup: warns(145 * time.Minute), turns: 5, slots: 5, reads: 13},
		{name: "the warning starts while the turn waits for its slot", steps: reviewSteps{
			"AcquireReviewSlot 1": warns(10 * time.Minute),
		}, turns: 1, slots: 2, reads: 6},
		{name: "the warning starts during the turn", setup: func(w *reviewWorld) {
			w.model = func(turn int) string {
				if turn == 1 {
					w.after(time.Minute, func() { w.warns(10 * time.Minute) })
					return "shed"
				}
				return "clean"
			}
		}, turns: 2, slots: 2, reads: 6},
		{name: "a push during the wait", setup: warns(10 * time.Minute), steps: reviewSteps{
			"rest 1": pushesHead,
		}, turns: 1, slots: 1, reads: 6},
		{name: "the run continues as new during the wait", setup: warns(10 * time.Minute), steps: reviewSteps{
			"PrepareReview 1": restarts,
		}, turns: 1, slots: 1, reads: 6},
		{name: "a stored review needs no quota", steps: reviewSteps{
			"rest 1": (*reviewWorld).closes,
			"end 1":  inTurn((*reviewWorld).reopens, warns(100*time.Hour)),
		}, turns: 1, slots: 1, reads: 8},
	} {
		t.Run(tr.name, func(t *testing.T) {
			w := newReviewWorld(t)
			w.passesAtOnce()
			if tr.setup != nil {
				tr.setup(w)
			}
			tr.steps.play(w)
			if got := w.shows(); got != review.VerdictApproved || w.models != tr.turns || w.started["AcquireReviewSlot"] != tr.slots {
				w.broken("the check says %q after %d turns and %d slots, want %q after %d and %d",
					got, w.models, w.started["AcquireReviewSlot"], review.VerdictApproved, tr.turns, tr.slots)
			}
			if reads := w.started["PrepareReview"]; reads > tr.reads {
				w.broken("the run read the PR %d times, want at most %d", reads, tr.reads)
			}
			for _, c := range w.checks {
				if review.CheckVerdict(&c) == review.VerdictNoReport {
					w.broken("the check of %.7s blames a turn: %s", c.HeadSHA, c.Summary)
				}
			}
			w.check(t)
		})
	}
}

// While Claude has no quota, the warm Codex seed reviews the head at once. Its
// review stays when Claude has quota again (HOME-2786).
func TestPRReviewFallsBackToCodex(t *testing.T) {
	const claudeSeed, codexSeed = "reviewer-v2-systrap-claude-r4", "reviewer-v2-systrap-r4"
	warns := func(w *reviewWorld) { w.warns(100 * time.Hour) }
	claudeIsBack := func(w *reviewWorld) { w.warned = false }
	for _, tr := range []struct {
		name  string
		setup func(*reviewWorld)
		steps reviewSteps
		seeds []string // of the turns
	}{
		{name: "Claude has quota", seeds: []string{claudeSeed}},
		{name: "Claude has none", setup: warns, seeds: []string{codexSeed}},
		{name: "the warning starts while the turn waits for its slot", steps: reviewSteps{
			"AcquireReviewSlot 1": warns,
		}, seeds: []string{claudeSeed, codexSeed}},
		{name: "the warning starts during the turn", setup: func(w *reviewWorld) {
			w.model = func(turn int) string {
				if turn == 1 {
					w.after(time.Minute, func() { warns(w) })
					return "shed"
				}
				return "clean"
			}
		}, seeds: []string{claudeSeed, codexSeed}},
		{name: "Claude has quota again before the publish", setup: func(w *reviewWorld) {
			warns(w)
			w.down("VerifyAndPublishReview", 1, 10)
		}, steps: reviewSteps{"VerifyAndPublishReview 1": claudeIsBack}, seeds: []string{codexSeed}},
		{name: "Claude has quota again after the review", setup: warns, steps: reviewSteps{
			"rest 1": inTurn(claudeIsBack, (*reviewWorld).closes),
			"end 1":  (*reviewWorld).reopens,
		}, seeds: []string{codexSeed}},
		{name: "a new head after Claude has quota again", setup: warns, steps: reviewSteps{
			"rest 1": inTurn(claudeIsBack, pushesHead),
		}, seeds: []string{codexSeed, claudeSeed}},
		{name: "the Codex turn gives no report", setup: func(w *reviewWorld) {
			warns(w)
			w.model = gives("partial")
		}, seeds: []string{codexSeed, codexSeed}},
	} {
		t.Run(tr.name, func(t *testing.T) {
			w := newReviewWorld(t)
			w.passesAtOnce()
			w.spare = true
			if tr.setup != nil {
				tr.setup(w)
			}
			tr.steps.play(w)
			if got := w.shows(); got != review.VerdictApproved || !slices.Equal(w.seeds, tr.seeds) {
				w.broken("the check says %q after turns on %v, want %q after %v", got, w.seeds, review.VerdictApproved, tr.seeds)
			}
			w.check(t)
		})
	}
}

// A turn that failed for another reason counts, also when a quota warning starts
// before the run reads the quota. The third one shows in the check, and the next
// turn waits (HOME-2778).
func TestPRReviewCountsAFailureBeforeAWarning(t *testing.T) {
	for _, failure := range []string{"fails", "exits"} {
		for warnedTurn := 1; warnedTurn <= 3; warnedTurn++ {
			t.Run(fmt.Sprintf("%s, and the warning starts in turn %d", failure, warnedTurn), func(t *testing.T) {
				w := newReviewWorld(t)
				w.passesAtOnce()
				w.model = func(turn int) string {
					if turn == warnedTurn {
						w.after(time.Minute, func() { w.warns(10 * time.Minute) })
					}
					if turn <= 3 {
						return failure
					}
					return "clean"
				}
				reviewSteps{}.play(w)
				blamed := slices.ContainsFunc(w.checks, func(c review.CheckRun) bool {
					return review.CheckVerdict(&c) == review.VerdictNoReport
				})
				if got := w.shows(); !blamed || got != review.VerdictApproved || w.models != 4 {
					w.broken("the check says %q after %d turns, and it named the failures: %t", got, w.models, blamed)
				}
				w.check(t)
			})
		}
	}
}

// reviewCalls are the calls that a review can lose.
var reviewCalls = []string{
	"github.pr", "github.files", "github.comments", "github.reviews", "github.checks", "github.statuses",
	"github.compare", "github.tree", "github.file", "github.pulls", "github.check.write", "github.comment.write",
	"artifacts.put", "artifacts.get", "artifacts.fetch", "artifacts.save", "model.verify",
	"slot.acquire", "slot.release", "slot.cancel", "grant.reserve", "grant.revoke", "actor.create", "turn.await",
}

// The simulation picks the changes of the PR, what happens to their webhooks,
// the results of the turns and the faults from a seed. After its budget is
// spent the PR rests, and its check must become right.
func TestPRReviewSimulation(t *testing.T) {
	const seeds = 600
	ends := map[string]int{}
	for seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			w := playReviewSeed(t, int64(seed))
			w.check(t)
			ends[w.shows()]++
			if seed%20 == 0 {
				if again := playReviewSeed(t, int64(seed)); !slices.Equal(w.trace, again.trace) {
					t.Errorf("the seed gave two traces:\n%s\n\n%s", strings.Join(w.trace, "\n"), strings.Join(again.trace, "\n"))
				}
			}
		})
	}
	t.Logf("the checks say %v", ends)
}

func playReviewSeed(t *testing.T, seed int64) *reviewWorld {
	rng := rand.New(rand.NewSource(seed))
	oneIn := func(n int) bool { return rng.Intn(n) == 0 }
	pick := func(from ...string) string { return from[rng.Intn(len(from))] }
	w := newReviewWorld(t)
	weakens := func(n int) string {
		if oneIn(n) {
			return pick(rootInvariants, appInvariants)
		}
		return ""
	}
	w.weak[w.head], w.label, w.prunes = weakens(6), oneIn(8), oneIn(2)
	w.slow = []time.Duration{0, 0, 0, 5 * time.Second, 5 * time.Minute}[rng.Intn(5)]
	w.closing, w.takes = pick("", "", "late", "lost"), time.Duration(1+rng.Intn(14))*time.Minute
	if oneIn(4) {
		w.files = []worldFile{noDiff}
	}
	if seed%7 == 3 { // it takes nothing from rng, so the other seeds keep their traces
		w.warns(time.Duration(seed%50) * 5 * time.Minute)
		w.spare = seed%2 == 0
	}
	if seed%5 == 2 {
		w.attests()
	}
	if oneIn(2) {
		w.passesAtOnce()
	}
	budget, changes, faults, outages := 10+rng.Intn(60), rng.Intn(9), rng.Intn(6), rng.Intn(3)
	weak := pick(reviewCalls...)
	if w.records && seed%3 == 0 {
		weak = "artifacts.ci"
	}
	spent := func() bool { return w.starts > budget }

	bad := rng.Intn(6)
	w.model = func(int) string {
		if bad > 0 && oneIn(2) {
			bad--
			return pick("partial", "skips", "broken", "fails", "exits", "hangs")
		}
		return pick("clean", "clean", "clean", "proved", "defects", "model")
	}
	w.fault = func(call string, _ int) callFault {
		// The test environment ends an activity after 10 attempts.
		if faults == 0 || w.attempt > 9 || spent() || !oneIn(60) && (call != weak || oneIn(2)) {
			return callOK
		}
		faults--
		return []callFault{callRefused, callLost}[rng.Intn(2)]
	}
	change := func() bool {
		if changes == 0 || spent() {
			return false
		}
		changes--
		w.how = pick("", "", "late", "lost")
		defer func() { w.how = "" }()
		passes := w.conclusion(w.head) == review.ConclusionSuccess
		switch n := rng.Intn(17); {
		case w.state == "closed":
			w.reopens()
		case n > 13 && passes && !w.label:
			w.labels(true)
			w.edits()
		case n < 3:
			w.pushes(weakens(5))
		case n < 5:
			w.edits()
		case n == 5:
			w.remarksOn()
		case n == 6:
			w.postsHelmDiff()
		case n == 7:
			w.labels(!w.label)
		case n == 8 && w.approved == w.head:
			w.dismisses()
		case n == 8:
			w.approves()
		case n == 9:
			w.closes()
		case n == 10 && w.state == "open":
			w.drafts()
		case n == 10:
			w.readies()
		case w.group != "":
			if w.leavesQueue(); oneIn(2) && passes {
				w.how = pick("", "", "late", "lost")
				w.queues()
			}
		case w.state == "open" && passes:
			w.queues()
		case !w.green[w.head]:
			w.passes()
		}
		return true
	}
	arrive := func() bool {
		if len(w.wire) == 0 {
			return false
		}
		w.arrives(rng.Intn(len(w.wire)))
		return true
	}
	w.onStart = func(activity string, nth, attempt int) {
		if attempt > 1 || spent() {
			return
		}
		w.env.SetContinueAsNewSuggested(oneIn(6))
		if outages > 0 && oneIn(12) {
			outages--
			w.down(activity, nth, 1+rng.Intn(9))
			w.dark = true
		}
		if oneIn(5) {
			change()
		}
		if oneIn(4) {
			arrive()
		}
	}
	w.onServed = func(string, int) {
		switch rng.Intn(120) {
		case 0:
			change()
		case 1:
			arrive()
		}
	}
	w.onIdle = func(int) bool { return !oneIn(4) && change() || oneIn(3) && arrive() }
	w.onEnd = func(int) {
		if oneIn(2) {
			change()
		}
	}
	w.play()
	return w
}

// The checks of a head cost time, and a review costs quota. So no turn starts
// while a required check fails or runs. An older worker started one, and the
// replay of its history must start it too (HOME-2529).
func TestPRReviewWaitsForTheRequiredChecks(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version workflow.Version
		pending bool
		slots   int
	}{
		{"a check fails or runs", 1, true, 0},
		{"the checks passed", 1, false, 1},
		{"the history of an older worker", workflow.DefaultVersion, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, runnerActs, reviewActs := newGuardedPRReviewEnv(t)
			if tc.pending {
				env.OnGetVersion("pr-review-after-checks", workflow.DefaultVersion, workflow.Version(1)).Return(tc.version)
			}
			reads := 0
			env.OnActivity(reviewActs.PrepareReview, mock.Anything, mock.Anything).Return(
				func(context.Context, review.PrepareReviewInput) (review.PrepareReviewResult, error) {
					reads++
					res := review.PrepareReviewResult{Action: review.ActionReview, HeadSHA: "head", BasisHash: "basis"}
					if tc.pending {
						res.PendingRequiredChecks = []string{"pr-checks"}
					}
					return res, nil
				})
			slots := 0
			env.OnActivity(runnerActs.AcquireReviewSlot, mock.Anything, mock.Anything).Return(
				func(context.Context, activities.AcquireReviewSlotInput) (activities.AcquireReviewSlotResult, error) {
					slots++
					env.CancelWorkflow()
					return activities.AcquireReviewSlotResult{}, context.Canceled
				})
			env.OnActivity(runnerActs.CancelReviewSlot, mock.Anything, mock.Anything).Return(nil)
			// The reconcile pass has no newer updated_at, and still wakes the run.
			env.RegisterDelayedCallback(func() {
				env.SignalWorkflow(workflows.SignalPRHeadUpdated, workflows.PRHeadSignal{HeadSHA: "head", EventKind: "pull_request", Action: "reconcile"})
			}, 10*time.Minute)
			env.RegisterDelayedCallback(env.CancelWorkflow, 20*time.Minute)
			env.ExecuteWorkflow(workflows.PRReviewWorkflow, workflows.PRReviewInput{Owner: "o", Repo: "r", PRNumber: 1, HeadSHA: "head"})
			if slots != tc.slots || slots == 0 && reads != 2 {
				t.Errorf("the run took %d slots after %d reads, want %d", slots, reads, tc.slots)
			}
		})
	}
}

// invariant: HOME-2813-1
// The goal answer names a private follow-up. It is absent from the PR, so
// the goal blocks. The next head meets the criterion.
func TestPRReviewPrivateGoal(t *testing.T) {
	w := newReviewWorld(t)
	w.passesAtOnce()
	w.linkGoal()
	w.goalModel = gives("defects")
	first := w.head
	reviewSteps{
		"rest 1": func(w *reviewWorld) {
			check := w.lastCheck(first)
			if check.Conclusion != review.ConclusionFailure || !strings.Contains(check.Summary, "HOME-4000:goal:criterion-1") ||
				!strings.Contains(check.Summary, "Comment on the PR") {
				t.Errorf("missing fixed goal finding: %+v", check)
			}
			w.pushes("")
		},
	}.play(w)
	w.check(t)
	if w.conclusion(w.head) != review.ConclusionSuccess || w.goals != 2 || w.models != 2 {
		t.Fatalf("wanted a new passing review of the next head, got %d code and %d goal turns: %+v", w.models, w.goals, w.checks)
	}
	if len(w.lines) != 0 {
		t.Error("a goal finding got a line comment")
	}
	checkPrivateReview(t, w)
}

func checkPrivateReview(t *testing.T, w *reviewWorld) {
	t.Helper()
	for _, body := range w.public {
		if strings.Contains(body, worldPrivate) {
			t.Error("private text in a public review write")
		}
	}
	for _, raw := range w.saved {
		if strings.Contains(string(raw), worldPrivate) || strings.Contains(string(raw), ":goal:") {
			t.Error("goal data in a code candidate")
		}
	}
}

func TestPRReviewGoalAndLineComment(t *testing.T) {
	w := newReviewWorld(t)
	w.passesAtOnce()
	w.linkGoal()
	w.model, w.goalModel = gives("defects"), gives("defects")
	reviewSteps{"VerifyAndPublishReview 1": restarts}.play(w)
	w.check(t)
	if len(w.lines) == 0 || w.lines[0].FindingID != "a.go:bug" || w.envs < 2 || w.goals != 1 {
		t.Fatal("expected a code line comment and one goal turn across continue-as-new")
	}
	for _, line := range w.lines {
		if strings.Contains(line.FindingID, ":goal:") {
			t.Error("a goal finding got a line comment")
		}
	}
	for _, c := range w.comments {
		text, state, ok := strings.Cut(c.Body, "<!-- factory-review-v2:state ")
		if !ok || !strings.Contains(text, "criterion 1 not met") || strings.Contains(state, ":goal:") {
			t.Error("the public finding belongs in the comment text only")
		}
	}
	checkPrivateReview(t, w)
}

func TestPRReviewGoalReplay(t *testing.T) {
	editIssue := func(w *reviewWorld) {
		w.issue.Description += " (edited)"
		w.excused = true // staging can detect an obsolete digest
	}
	for _, tr := range []struct {
		name        string
		setup       func(*reviewWorld)
		steps       reviewSteps
		want        string
		code, goals int
	}{
		{"no issue", func(w *reviewWorld) { w.factoryPR = false }, nil, review.VerdictApproved, 1, 0},
		{"no list", func(w *reviewWorld) { w.issue.Description = "No criteria." }, nil, review.VerdictApproved, 1, 0},
		{"missing issue", func(w *reviewWorld) { w.issue = nil }, nil, review.VerdictChangesRequested, 1, 0},
		{"unreadable list", func(w *reviewWorld) { w.issue.Description = "Done when\n- <b>bad</b>" }, nil, review.VerdictChangesRequested, 1, 0},
		{"a trusted comment changes only the code input", nil, reviewSteps{"rest 1": (*reviewWorld).remarksOn}, review.VerdictApproved, 2, 1},
		{"a PR edit changes both inputs", nil, reviewSteps{"rest 1": (*reviewWorld).edits}, review.VerdictApproved, 2, 2},
		{"a PR comment wakes the edited goal with a stored review", nil, reviewSteps{
			"rest 1": inTurn(editIssue, func(w *reviewWorld) { w.comment("visitor", "please check") }),
		}, review.VerdictApproved, 1, 2},
		{"issue changed before staging", nil, reviewSteps{"StageGoalInputs 1": editIssue}, review.VerdictApproved, 1, 1},
		{
			"issue changed before publish", func(w *reviewWorld) { w.goalModel = gives("defects") },
			reviewSteps{"VerifyAndPublishReview 1": editIssue},
			review.VerdictApproved, 1, 2,
		},
		{"a push cancels the goal turn", nil, reviewSteps{
			"AwaitTurnCommit 2": func(w *reviewWorld) { w.after(time.Minute, func() { w.pushes("") }) },
		}, review.VerdictApproved, 2, 2},
		{"the goal waits for quota", nil, reviewSteps{
			"AcquireReviewSlot 2": func(w *reviewWorld) { w.warns(10 * time.Minute) },
		}, review.VerdictApproved, 1, 1},
		{"a refusal for quota does not count as a third invalid answer", func(w *reviewWorld) {
			w.goalModel = gives("broken", "partial", "shed")
		}, reviewSteps{
			"AwaitTurnCommit 4": func(w *reviewWorld) { w.after(time.Minute, func() { w.warns(10 * time.Minute) }) },
			"rest 1":            inTurn(), // leave the PR open for the broker's probe
		}, review.VerdictApproved, 1, 4},
		{"a stored review waits for CI before the goal", nil, reviewSteps{
			"rest 1": inTurn(editIssue, func(w *reviewWorld) { w.green[w.head] = false; w.comment("visitor", "check") }),
			"rest 2": (*reviewWorld).passes,
		}, review.VerdictApproved, 1, 2},
		{"a failed publish keeps both turns", outageOf("VerifyAndPublishReview", 10), nil, review.VerdictApproved, 1, 1},
		{
			"a rejected code report keeps the committed goal", func(w *reviewWorld) { w.model = gives("broken") },
			nil, review.VerdictApproved, 2, 1,
		},
		{
			"three goal turns without an answer", func(w *reviewWorld) { w.goalModel = gives("broken", "partial", "fails") },
			reviewSteps{"rest 1": (*reviewWorld).closes},
			review.VerdictNoReport, 1, 3,
		},
		{"three invalid answers with a stored code review", func(w *reviewWorld) {
			w.goalModel = gives("clean", "broken", "broken", "broken")
		}, reviewSteps{
			"rest 1": inTurn(editIssue, func(w *reviewWorld) { w.comment("visitor", "check again") }),
			"rest 2": (*reviewWorld).closes,
		}, review.VerdictNoReport, 1, 4},
	} {
		t.Run(tr.name, func(t *testing.T) {
			w := newReviewWorld(t)
			w.passesAtOnce()
			w.linkGoal()
			if tr.setup != nil {
				tr.setup(w)
			}
			tr.steps.play(w)
			if w.shows() != tr.want || w.models != tr.code || w.goals != tr.goals {
				w.broken("got %s, %d code and %d goal turns, want %s, %d and %d", w.shows(), w.models, w.goals, tr.want, tr.code, tr.goals)
			}
			if !w.factoryPR && (w.calls["tracker.issue"] != 0 || strings.Contains(strings.Join(w.public, ""), ":goal:")) {
				t.Error("a PR without an issue got a goal check")
			}
			if tr.want == review.VerdictNoReport && w.lastCheck(w.head).Title != "No review report" {
				t.Error("missing No review report check")
			}
			if tr.want == review.VerdictApproved {
				for _, c := range w.checks {
					if c.Conclusion != review.ConclusionSuccess {
						t.Error("published a stale or incomplete review")
					}
				}
			}
			checkPrivateReview(t, w)
			w.check(t)
		})
	}
}

func TestPRReviewTrackerOutage(t *testing.T) {
	for _, activity := range []string{"PrepareReview", "StageGoalInputs", "VerifyAndPublishReview"} {
		t.Run(activity, func(t *testing.T) {
			w := newReviewWorld(t)
			w.linkGoal()
			w.passesAtOnce()
			failsCalls(activity, "tracker.issue", 1, review.PublishAttempts)(w)
			reviewSteps{"PrepareReview 2": func(w *reviewWorld) {
				if len(w.public) != 0 {
					t.Error("published during a tracker outage")
				}
			}}.play(w)
			w.check(t)
			if w.shows() != review.VerdictApproved || w.models != 1 || w.goals != 1 {
				t.Error("expected a pass only after recovery, with no repeat of either model turn")
			}
		})
	}
}
