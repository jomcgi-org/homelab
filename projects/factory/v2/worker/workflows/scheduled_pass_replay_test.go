package workflows_test

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/intsec"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
)

// The invariants of scheduled_pass.tla, on the real ScheduledPassWorkflow, its
// real activities in both trust domains, the real sweep and the real reconcile
// of the schedule:
//
//   - PauseHolds: a rollout keeps the pause of a person (passWorld.rollsOut).
//   - CancelStops: what a run does after the cancel (passWorld.start,
//     passWorld.ends).
//   - RunKept: when a step may give up (passWorld.answered, passWorld.ends).
//   - PaidIsApplied: no run ends with a good bundle that it did not apply
//     (passWorld.settles).
//   - OneTicket: the turns and the tickets of a finding (passWorld.assigned,
//     passWorld.CreateNeutralIssue).
//   - TurnKept: the grant and the actor of a turn stay until it ends
//     (passWorld.DeleteActor, passWorld.works, passWorld.finishes).
//   - WorkerFreed: the worker is free before the run waits for the apply
//     (passWorld.start, passWorld.settles).
//   - OrphanSwept: a private run sweeps before it prepares its turn
//     (passWorld.start).
//   - EachRunEnds: the schedule has a limit for a run that is stuck
//     (passWorld.attempts), and it ends no run that works (passWorld.ends).
//   - WorkGoesOn: the pass has a good run when the trouble ends
//     (passWorld.play).
//
// Two more are only here. TurnsBounded: a firing keeps to its number of turns and
// to their time (passWorld.assigned, passWorld.answered). RejectHasNoEffect: a
// bundle that is not complete changes nothing (passWorld.writes).

// passSteps are what happens at the nth start of a wait of the run ("<wait>
// <n>", passStep), at the nth commit of a model ("commit <n>"), at the nth
// firing ("firing <n>"), and before the nth call to a service ("<call> <n>").
type passSteps map[string]func(*passWorld)

func (steps passSteps) play(w *passWorld, firings int) {
	run := func(event string, nth int) {
		key := fmt.Sprintf("%s %d", event, nth)
		if step := steps[key]; step != nil {
			delete(steps, key)
			step(w)
		}
	}
	w.onStep, w.onCall = run, run
	w.play(firings)
	for key := range steps {
		w.broken("the trace did not reach %q", key)
	}
}

func passDoes(steps ...func(*passWorld)) func(*passWorld) {
	return func(w *passWorld) {
		for _, step := range steps {
			step(w)
		}
	}
}

func breaks(service string, d time.Duration) func(*passWorld) {
	return func(w *passWorld) { w.breaks(service, d) }
}

// after runs a step d after the start of a wait.
func after(d time.Duration, step func(*passWorld)) func(*passWorld) {
	return func(w *passWorld) { w.after(d, func() { step(w) }) }
}

func sweeps(d time.Duration) func(*passWorld) { return func(w *passWorld) { w.sweeps(d) } }

func passPauses(on bool) func(*passWorld) { return func(w *passWorld) { w.pauses(on) } }

func rollsOut(paused bool) func(*passWorld) { return func(w *passWorld) { w.rollsOut(paused) } }

// sticks takes away each worker that can run the workflow, and lags takes it
// away for d. Both come after the present wait.
func sticks(w *passWorld) { w.hang = w.pc }

func lags(d time.Duration) func(*passWorld) { return func(w *passWorld) { w.late = d } }

// dies ends the worker of the present attempt, before its answer.
func dies(w *passWorld) { w.dies = w.pc }

// each does step at the first start of each wait.
func each(step func(*passWorld), waits ...string) passSteps {
	steps := passSteps{}
	for _, wait := range waits {
		steps[wait+" 1"] = step
	}
	return steps
}

// slips fails calls from to until to a service, or loses their answers.
func slips(call string, from, until int, how callFault) func(*passWorld) {
	return func(w *passWorld) {
		before := w.slip
		w.slip = func(name string, nth int) callFault {
			if name == call && nth >= from && nth <= until {
				return how
			}
			if before != nil {
				return before(name, nth)
			}
			return callOK
		}
	}
}

func modelGives(work time.Duration, results ...string) func(*passWorld) {
	return func(w *passWorld) {
		w.model = func(turn int) (string, time.Duration) { return results[min(turn, len(results))-1], work }
	}
}

// evicts crashes the actor of the turn.
func evicts(w *passWorld) { w.crashes(w.turn) }

func auditTakes(turns int) func(*passWorld) { return func(w *passWorld) { w.audits = turns } }

func verdicts(of ...string) func(*passWorld) {
	return func(w *passWorld) { w.verdict = func(turn int) string { return of[min(turn, len(of))-1] } }
}

// deletes removes a finding from the tracker.
func deletes(id int64) func(*passWorld) { return func(w *passWorld) { w.deletes(w.finding(id)) } }

// refuses makes the tracker refuse each comment on a finding, or take them again.
func refuses(id int64, on bool) func(*passWorld) {
	return func(w *passWorld) { w.finding(id).refused = on }
}

// Each trace is TLC's counterexample for one Bug constant of
// scheduled_pass.tla, or a second way to the same broken protocol.
func TestScheduledPassReplay(t *testing.T) {
	const planner, triage, audit = schedules.PassDocumentationDrift, schedules.PassIntsecTriage, schedules.PassIntsecAudit
	cancels := (*passWorld).cancels
	for _, tr := range []struct {
		name  string
		only  string // the pass. The default is one pass of each trust domain
		setup func(*passWorld)
		steps passSteps
		want  string // the end of each firing, and its model turns
	}{
		{name: "unpauses/a rollout comes after the pause of a person", want: "completed 1, paused 0, completed 1", steps: passSteps{
			"firing 2": passDoes(passPauses(true), rollsOut(false)),
			"firing 3": passDoes(passPauses(false), rollsOut(false), (*passWorld).finds),
		}},
		{name: "unpauses/the chart pauses the schedule and resumes it", want: "paused 0, completed 1", steps: passSteps{
			"firing 1": rollsOut(true),
			"firing 2": rollsOut(false),
		}},
		{name: "unpauses/the chart pauses and resumes a schedule that a person paused", want: "paused 0, completed 1", steps: passSteps{
			"firing 1": passDoes(passPauses(true), rollsOut(true), rollsOut(false)),
			"firing 2": passPauses(false),
		}},

		{name: "fails_outage/the tracker is down before the turn", want: "completed 1", steps: passSteps{
			"prepare 1": breaks("tracker", 3*time.Hour),
		}},
		{name: "fails_outage/factory-artifacts is down for the grant", want: "completed 1", steps: passSteps{
			"reserve 1": breaks("artifacts", 40*time.Minute),
		}},
		{name: "fails_outage/factory-artifacts is down for the input", want: "completed 1", steps: passSteps{
			"stage 1": breaks("artifacts", 40*time.Minute),
		}},
		{name: "fails_outage/Agent Substrate is down for the actor", want: "completed 1", steps: passSteps{
			"create 1": breaks("ate", 40*time.Minute),
		}},
		{name: "fails_outage/each service is down for 20 minutes", want: "completed 1", steps: passSteps{
			"activate 1": breaks("artifacts", 20*time.Minute),
			"egress 1":   breaks("ate", 20*time.Minute),
			"apply 1":    passDoes(breaks("artifacts", 20*time.Minute), breaks("tracker", 40*time.Minute)),
		}},
		{name: "fails_outage/an outage is longer than the window of the turn", want: "failed 0", steps: passSteps{
			"create 1": breaks("ate", 3*time.Hour),
		}},
		{name: "fails_outage/the worker of each step dies", want: "completed 1", steps: each(dies,
			"prepare", "reserve", "stage", "create", "activate", "egress", "resume", "model", "revoke", "delete", "apply",
		)},
		{name: "fails_outage/each answer comes late", want: "completed 1", steps: each(lags(7*time.Minute),
			"prepare", "reserve", "stage", "create", "activate", "egress", "resume", "model", "revoke", "delete", "apply",
		)},
		{name: "fails_outage/the model ends before the run knows of its start", want: "completed 1", setup: slips("ate.resume", 1, 1, callLost), steps: passSteps{
			"ate.resume 2": breaks("ate", 30*time.Minute),
		}},

		{name: "short_placement/another pass has the worker for 40 minutes", want: "completed 1", steps: passSteps{
			"resume 1": breaks("pool", 40*time.Minute),
		}},
		{name: "short_placement/the pool is full for hours", want: "failed 0", steps: passSteps{
			"resume 1": breaks("pool", 3*time.Hour),
		}},
		{name: "short_placement/the start has the last seconds of the window", want: "completed 1", steps: passSteps{
			"create 1": breaks("ate", 59*time.Minute+45*time.Second),
		}},

		{name: "misreads_exit/the actor crashes after the commit, and factory-artifacts is down", want: "completed 1", steps: passSteps{
			"commit 1": passDoes(evicts, breaks("artifacts", 5*time.Minute)),
		}},
		{name: "misreads_exit/a sweep deletes the actor, and factory-artifacts goes down", want: "completed 1", steps: passSteps{
			"commit 1": passDoes(sweeps(0), after(time.Second/2, breaks("artifacts", 5*time.Minute))),
		}},
		{name: "misreads_exit/the upload ends after the time of the turn", want: "completed 1", setup: func(w *passWorld) {
			modelGives(time.Duration(w.pass.MaxTurnSeconds)*time.Second+5*time.Minute, "good")(w)
		}},

		{name: "deaf_to_cancel/the tracker is down", want: "cancelled 0", steps: passSteps{
			"prepare 1": passDoes(breaks("tracker", 2*time.Hour), after(10*time.Minute, cancels)),
		}},
		{name: "deaf_to_cancel/the run waits for a worker", want: "cancelled 0", steps: passSteps{
			"resume 1": passDoes(breaks("pool", 80*time.Second), after(5*time.Second, cancels)),
		}},
		{name: "deaf_to_cancel/the model works", want: "cancelled 1", steps: passSteps{
			"model 1": after(2*time.Minute, cancels),
		}},
		{name: "deaf_to_cancel/a private run sweeps", only: triage, want: "cancelled 0", steps: passSteps{
			"sweep 1": cancels,
		}},
		{name: "deaf_to_cancel/the firing has more turns", only: audit, setup: auditTakes(3), want: "cancelled 1", steps: passSteps{
			"reserve 2": passDoes(breaks("artifacts", 5*time.Minute), after(time.Minute, cancels), after(2*time.Minute, cancels)),
		}},
		{name: "deaf_to_cancel/the run does not know that its model works", want: "cancelled 1", setup: slips("ate.resume", 1, 1, callLost), steps: passSteps{
			"ate.resume 2": cancels,
		}},

		{name: "cancel_drops_paid/the signal comes after the commit", want: "completed 1", steps: passSteps{
			"revoke 1": cancels,
		}},
		{name: "cancel_drops_paid/the tracker is down for the apply", want: "completed 1", steps: passSteps{
			"apply 1": passDoes(breaks("tracker", 3*time.Hour), after(time.Hour, cancels)),
		}},
		{name: "cancel_drops_paid/the firing has more turns", only: audit, setup: auditTakes(3), want: "completed 2", steps: passSteps{
			"apply 2": cancels,
		}},

		{name: "drops_paid_turn/the tracker is down for six hours", want: "completed 1", steps: passSteps{
			"apply 1": breaks("tracker", 6*time.Hour),
		}},
		{name: "drops_paid_turn/the tracker goes down after the new ticket", only: triage, want: "completed 1", steps: passSteps{
			"tracker.comment 2": breaks("tracker", 6*time.Hour),
		}},
		{name: "drops_paid_turn/five attempts fail in the apply", only: triage, want: "completed 1", setup: passDoes(
			slips("tracker.file", 1, 1, callLost), slips("tracker.find", 3, 6, callRefused),
		)},
		{name: "drops_paid_turn/a person deletes a finding", only: triage, setup: (*passWorld).finds, want: "completed 1", steps: passSteps{
			"model 1": deletes(1),
		}},
		{name: "drops_paid_turn/the tracker refuses one of two findings", only: triage, setup: (*passWorld).finds, want: "failed 1, completed 1", steps: passSteps{
			"apply 1":  refuses(1, true),
			"firing 2": refuses(1, false),
		}},

		{name: "rewrites_record/the tracker goes down between two findings", only: triage, setup: passDoes((*passWorld).finds, verdicts(intsec.VerdictReal)), want: "completed 1", steps: passSteps{
			"tracker.comment 3": breaks("tracker", 10*time.Minute),
		}},

		{name: "files_blind/the answer for the new ticket gets lost", only: triage, want: "completed 1", setup: slips("tracker.file", 1, 1, callLost)},
		{name: "files_blind/the answer for the record gets lost", only: triage, want: "completed 1", setup: slips("tracker.comment", 2, 2, callLost)},
		{name: "files_by_verdict/the run ends between the ticket and its record", only: triage, setup: verdicts(intsec.VerdictReal, intsec.VerdictSecret), want: "failed 1, completed 1", steps: passSteps{
			"tracker.comment 2": passDoes(breaks("tracker", time.Hour), after(10*time.Minute, (*passWorld).stops)),
		}},
		{name: "files_by_verdict/a run is stuck between the ticket and its record", only: triage, setup: verdicts(intsec.VerdictReal, intsec.VerdictSecret), want: "stuck 1, completed 1", steps: passSteps{
			"apply 1":           sticks,
			"tracker.comment 2": breaks("tracker", time.Hour),
		}},

		{name: "blind_to_record/the finding has its record", only: triage, want: "completed 1, skipped 0"},
		{name: "blind_to_record/a second finding comes", only: triage, want: "completed 1, completed 1", steps: passSteps{
			"firing 2": (*passWorld).finds,
		}},

		{name: "short_grant/a turn takes all its time", only: audit, setup: modelGives(59*time.Minute, "good"), want: "completed 1", steps: passSteps{
			"resume 1": breaks("pool", 80*time.Second),
		}},
		{name: "short_grant/a long turn starts late", only: audit, setup: modelGives(55*time.Minute, "good"), want: "completed 1", steps: passSteps{
			"resume 1": breaks("pool", 50*time.Minute),
			"model 1":  after(50*time.Minute, sweeps(0)),
		}},
		{name: "short_grant/two waits before the turn", only: audit, setup: modelGives(59*time.Minute, "good"), want: "failed 0", steps: passSteps{
			"create 1": breaks("ate", 40*time.Minute),
			"resume 1": breaks("pool", 40*time.Minute),
		}},
		{name: "short_grant/no worker runs the workflow for two hours", only: audit, setup: modelGives(59*time.Minute, "good"), want: "failed 0", steps: passSteps{
			"reserve 1": lags(2 * time.Hour),
		}},

		{name: "stale_sweep/the actor starts between the two reads of a sweep", want: "completed 1", steps: passSteps{
			"prepare 1": sweeps(5 * time.Minute),
			"resume 1":  breaks("pool", 10*time.Minute),
		}},
		{name: "stale_sweep/a sweep comes before the grant is active", want: "completed 1", steps: passSteps{
			"create 1": passDoes(lags(5*time.Minute), after(3*time.Minute, sweeps(0))),
		}},

		{name: "applies_first/the tracker is down after the turn", want: "completed 1", steps: passSteps{
			"apply 1": breaks("tracker", 2*time.Minute),
		}},
		{name: "applies_first/Agent Substrate is down for hours after the turn", want: "completed 1", steps: passSteps{
			"delete 1": breaks("ate", 3*time.Hour),
		}},

		{name: "unswept/a run that is stuck leaves its actor", want: "stuck 1, completed 1", steps: passSteps{
			"model 1": sticks,
		}},
		{name: "unswept/an outage of Agent Substrate ends seconds after the sweep starts", only: audit, setup: auditTakes(2), want: "completed 2", steps: passSteps{
			"delete 1": breaks("ate", 11*time.Minute),
		}},
		{name: "unswept/a cleanup that fails leaves its actor", only: triage, want: "failed 1, completed 1", setup: modelGives(5*time.Minute, "fails", "good"), steps: passSteps{
			"delete 1": breaks("ate", 30*time.Minute),
		}},
		{name: "unswept/the sweep fails", only: triage, want: "completed 1", steps: passSteps{
			"sweep 1": breaks("artifacts", 10*time.Minute),
		}},
		{name: "unswept/the answer for the grant gets lost before an outage", want: "failed 0", setup: slips("artifacts.reserve", 1, 1, callLost), steps: passSteps{
			"artifacts.reserve 2": breaks("artifacts", 65*time.Minute),
		}},

		{name: "a bundle that is not complete has no effect", only: triage, want: "failed 1, failed 1, failed 1, completed 1", setup: passDoes(
			(*passWorld).finds, modelGives(5*time.Minute, "bad", "bad", "bad", "good"),
		)},
		{name: "a firing keeps to its number of turns", only: audit, setup: auditTakes(100), want: "completed 8"},
		{name: "a model gives no bundle", want: "failed 1, failed 1", setup: modelGives(5*time.Minute, "fails", "hangs", "good")},
		{name: "a turn loses its actor or its grant", want: "failed 1, failed 1, completed 1", setup: modelGives(5*time.Minute, "evicted", "revoked", "good")},
		{name: "a run is stuck at its apply", only: planner, want: "stuck 1, completed 1", steps: passSteps{
			"apply 1": sticks,
		}},
		{name: "both services are down for the cleanup of a cancelled turn", want: "cancelled 1", steps: passSteps{
			"model 1": after(2*time.Minute, passDoes(cancels, breaks("artifacts", 4*time.Minute), breaks("ate", 9*time.Minute))),
		}},
		{name: "the start of an actor crashes it", want: "failed 1, completed 1", setup: modelGives(5*time.Minute, "crashes", "good")},
		{name: "a cancelled model stops when factory-artifacts is down", want: "cancelled 1", steps: passSteps{
			"model 1": after(2*time.Minute, passDoes(breaks("artifacts", 5*time.Minute), cancels)),
		}},
		{name: "a cancel of the run in Temporal frees the worker", want: "failed 1", steps: passSteps{
			"model 1": after(2*time.Minute, (*passWorld).stops),
		}},
		{name: "a cancel of the run in Temporal comes in its cleanup", want: "failed 1, completed 1", steps: passSteps{
			"delete 1": passDoes(breaks("ate", 5*time.Minute), after(time.Minute, (*passWorld).stops)),
		}},
		{name: "the provider has no quota", only: planner, want: "skipped 0", setup: func(w *passWorld) { w.quota = false }},
	} {
		passes := []string{planner, triage}
		if tr.only != "" {
			passes = []string{tr.only}
		}
		for _, pass := range passes {
			t.Run(tr.name+"/"+pass, func(t *testing.T) {
				w := newPassWorld(t, pass)
				w.finds()
				if tr.setup != nil {
					tr.setup(w)
				}
				steps := passSteps{}
				for key, step := range tr.steps {
					steps[key] = step
				}
				firings := strings.Count(tr.want, ",") + 1
				steps.play(w, firings)
				if got := strings.Join(w.results[:min(len(w.results), firings)], ", "); got != tr.want {
					w.broken("the firings end with %q, want %q", got, tr.want)
				}
				w.check(t)
			})
		}
	}
}

func TestScheduledPassSimulation(t *testing.T) {
	const seeds = 600
	ends := map[string]int{}
	for seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			w := playPassSeed(t, int64(seed))
			w.check(t)
			for _, result := range w.results {
				ends[strings.Fields(result)[0]]++
			}
			if seed%20 == 0 {
				if again := playPassSeed(t, int64(seed)); !slices.Equal(w.trace, again.trace) {
					t.Errorf("the seed gave two traces:\n%s\n\n%s", strings.Join(w.trace, "\n"), strings.Join(again.trace, "\n"))
				}
			}
		})
	}
	t.Logf("the firings end with %v", ends)
}

func playPassSeed(t *testing.T, seed int64) *passWorld {
	rng := rand.New(rand.NewSource(seed))
	oneIn := func(n int) bool { return rng.Intn(n) == 0 }
	pick := func(from ...string) string { return from[rng.Intn(len(from))] }
	upTo := func(d time.Duration) time.Duration {
		return time.Duration(1+rng.Intn(int(d/time.Second))) * time.Second
	}
	w := newPassWorld(t, pick(schedules.PassDocumentationDrift, schedules.PassIntsecTriage, schedules.PassIntsecAudit))
	w.finds()

	turn := time.Duration(w.pass.MaxTurnSeconds) * time.Second
	w.model = func(int) (string, time.Duration) {
		result := "good"
		if oneIn(3) {
			result = pick("fails", "hangs", "crashes", "evicted", "revoked", "bad", "bad")
		}
		if result == "bad" && !w.private() { // no other apply checks the report
			result = "good"
		}
		return result, upTo(turn + 5*time.Minute)
	}
	w.verdict = func(int) string { return pick(intsec.VerdictReal, intsec.VerdictSecret, intsec.VerdictFalsePositive) }

	// The test environment ends an activity after 10 attempts. An outage takes 7.
	faults, met := rng.Intn(8), 0
	w.slip = func(string, int) callFault {
		if faults == 0 || met == 3 || !oneIn(15) {
			return callOK
		}
		faults--
		met++
		return []callFault{callRefused, callLost}[rng.Intn(2)]
	}
	troubles := rng.Intn(6)
	w.onStep = func(event string, _ int) {
		met = 0
		if event == "firing" {
			w.quota, w.audits = !oneIn(8), 1+rng.Intn(1+w.pass.MaxTurns)
			if oneIn(8) || w.wish && oneIn(2) {
				w.pauses(!w.wish)
			}
			if oneIn(3) {
				w.rollsOut(oneIn(5))
			}
			if oneIn(2) {
				w.finds()
			}
			return
		}
		if troubles == 0 || !oneIn(8) {
			return
		}
		troubles--
		switch rng.Intn(13) {
		case 0:
			w.breaks("artifacts", upTo(90*time.Minute))
		case 1:
			w.breaks("ate", upTo(90*time.Minute))
		case 2:
			w.breaks("tracker", upTo(passApplyPatience))
		case 3:
			w.breaks("pool", upTo(2*time.Hour))
		case 4:
			w.after(upTo(time.Hour), w.cancels)
		case 5:
			w.cancels()
		case 6:
			w.sweeps(upTo(30 * time.Minute))
		case 7:
			sticks(w)
		case 8:
			lags(upTo(3 * time.Hour))(w)
		case 9:
			met++
			dies(w)
		case 10:
			w.after(upTo(time.Hour), w.stops)
		case 11, 12:
			if len(w.findings) == 0 {
				return
			}
			finding := 1 + rng.Int63n(int64(len(w.findings)))
			if oneIn(2) {
				refuses(finding, oneIn(2))(w)
			} else if event != "reserve" && event != "stage" { // the run did not read it, or the turn has it
				deletes(finding)(w)
			}
		}
	}
	w.play(2 + rng.Intn(4))
	return w
}
