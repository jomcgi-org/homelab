package workflows_test

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	deliverySeeds = 600
	// The first 512 seeds cover every subset of the nine faults. Sample
	// ContinueAsNew and a second run independently of those nine bits.
	deliveryFaultBits = 9
)

var deliveryFaults = []string{
	"refuse", "lost", "ci", "remove", "main", "push", "hold", "author", "review", "continue", "second",
}

type deliveryCase struct {
	seed   int64
	faults []string
}

// Keep swarm selection separate from play. Replaying the printed subset
// must consume exactly the same draws as deriving it.
func deliveryCases(lookup func(string) (string, bool)) ([]deliveryCase, error) {
	first, count := int64(0), deliverySeeds
	if raw, set := lookup("SIM_SEED"); set {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("SIM_SEED: %w", err)
		}
		first, count = n, 1
	}
	raw, override := lookup("SIM_FAULTS")
	var selected []string
	if override && raw != "none" {
		for name := range strings.SplitSeq(raw, ",") {
			if !slices.Contains(deliveryFaults, name) || slices.Contains(selected, name) {
				return nil, fmt.Errorf("SIM_FAULTS: unknown or repeated class %q", name)
			}
			selected = append(selected, name)
		}
	}
	cases := make([]deliveryCase, count)
	for i := range cases {
		c := &cases[i]
		c.seed = first + int64(i)
		if override {
			c.faults = selected
			continue
		}
		rng := rand.New(rand.NewPCG(uint64(c.seed), 0))
		for bit, name := range deliveryFaults {
			on := c.seed&(1<<bit) != 0
			if bit >= deliveryFaultBits {
				on = rng.IntN(2) == 1
			}
			if on {
				c.faults = append(c.faults, name)
			}
		}
	}
	return cases, nil
}

func (c deliveryCase) report(w *itemWorld) string {
	faults := strings.Join(c.faults, ",")
	if faults == "" {
		faults = "none"
	}
	return fmt.Sprintf("SIM_SEED=%d SIM_FAULTS='%s' go test ./projects/factory/v2/worker/workflows -run '^TestWorkItemDeliverySimulation$' -count=1 -v\n%s\ntrace:\n%s",
		c.seed, faults, w.violation, strings.Join(w.trace, "\n"))
}

func TestWorkItemDeliverySimulation(t *testing.T) {
	cases, err := deliveryCases(os.LookupEnv)
	if err != nil {
		t.Fatal(err)
	}
	ends := map[string]int{}
	for _, c := range cases {
		t.Run(fmt.Sprintf("seed=%d", c.seed), func(t *testing.T) {
			w := newItemWorld(t)
			end, err := c.play(w)
			if err != nil {
				t.Fatal(err)
			}
			ends[end]++
			if len(cases) == 1 {
				t.Log(c.report(w))
			} else if c.seed%20 == 0 {
				again := newItemWorld(t)
				if _, err := c.play(again); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(w.trace, again.trace) {
					t.Errorf("Determinism: the seed gave two traces\n%s\nsecond trace:\n%s", c.report(w), strings.Join(again.trace, "\n"))
				}
			}
		})
	}
	t.Logf("the runs ended as %v", ends)
}

// deliveryCalls are the calls that a delivery can lose.
var deliveryCalls = []string{
	"fence.reserve", "fence.settle", "fence.get", "guard.push", "github.find", "github.create",
	"github.update", "github.get", "github.ref", "github.enqueue", "tracker.gate", "tracker.receipt",
	"tracker.complete", "artifacts.get", "artifacts.put", "slot.acquire", "actor.resume",
}

// play spends a finite budget on faults. The environment then lets CI and
// the queue finish and releases holds.
func (c deliveryCase) play(w *itemWorld) (string, error) {
	rng := rand.New(rand.NewPCG(uint64(c.seed), 1))
	enabled := func(name string) bool { return slices.Contains(c.faults, name) }
	w.author = func(turn int) string {
		if turn == 1 || !enabled("author") {
			return "changes"
		}
		return []string{"changes", "changes", "changes", "changes", "changes", "refused", "fails", "empty", "timeout"}[rng.IntN(9)]
	}
	w.review = func(int) string {
		if !enabled("review") {
			return "clean"
		}
		return []string{"clean", "clean", "clean", "defect", "defect", "no report", "exit 1", "fails"}[rng.IntN(8)]
	}
	budget, acts, moves := 20+rng.IntN(60), rng.IntN(4), rng.IntN(3)
	faults, weak := rng.IntN(8), deliveryCalls[rng.IntN(len(deliveryCalls))]
	var failures []callFault
	if enabled("refuse") {
		failures = append(failures, callRefused)
	}
	if enabled("lost") {
		failures = append(failures, callLost)
	}
	w.fault = func(call string, _ int) callFault {
		if len(failures) == 0 || faults == 0 || rng.IntN(8) != 0 && (call != weak || rng.IntN(2) == 0) {
			return callOK
		}
		faults--
		return failures[rng.IntN(len(failures))]
	}
	act := func(f func()) {
		if acts > 0 && w.openPR() != nil {
			acts--
			f()
		}
	}
	step := func(call string) {
		switch rng.IntN(12) {
		case 0, 1, 2:
			if enabled("ci") && rng.IntN(4) == 0 {
				w.finishChecks("red")
			} else {
				w.finishChecks("green")
			}
		case 3:
			w.queueLands()
		case 4:
			w.mergeShows()
		case 5:
			if !enabled("remove") {
				return
			}
			reason := []string{"failed_checks", "timed_out", "invalid_merge_commit", "manual"}[rng.IntN(4)]
			w.queueRemoves(reason, reason == "failed_checks" && enabled("ci") && rng.IntN(2) == 0)
		case 6:
			if pr := w.openPR(); enabled("main") && pr != nil && !pr.landing && moves > 0 {
				moves--
				w.mainMoves()
				w.computes(rng.IntN(3))
			}
		case 7:
			if !enabled("push") {
				return
			}
			act(func() { w.pushes([]string{"formatter", "person"}[rng.IntN(2)], rng.IntN(3) == 0) })
		case 8:
			// The enqueue names the head and no hold, so nobody holds the PR
			// between its read and its mutation (README.md).
			if enabled("hold") && call != "fence.reserve" && call != "github.enqueue" {
				act(func() { w.holds([]string{"asked", "person"}[rng.IntN(2)]) })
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
		w.env.SetContinueAsNewSuggested(enabled("continue") && rng.IntN(6) == 0)
	}
	w.onCall = func(call string, _ int) {
		if starts <= budget && rng.IntN(6) == 0 {
			step(call)
		}
	}
	in := w.input()
	in.SkipPrePushReview = false
	run := w.run(in)
	if enabled("second") && w.violation == "" && run.err == nil && w.openPR() != nil && rng.IntN(2) == 0 {
		// A person starts the item again, and its PR is still open.
		budget, starts = 20+rng.IntN(60), 0
		faults, acts, moves = rng.IntN(4), rng.IntN(3), rng.IntN(2)
		in.BaseSHA = w.mainSHA()
		run = w.run(in)
	}
	if w.violation != "" || w.t.Failed() {
		return "", errors.New(c.report(w))
	}
	if run.err != nil {
		return "failed", nil // before the first patch (see itemWorld.ended)
	}
	return run.result.Status, nil
}

type deliveryEnv map[string]string

func (e deliveryEnv) lookup(key string) (string, bool) {
	value, set := e[key]
	return value, set
}

func TestDeliverySwarm(t *testing.T) {
	cases, err := deliveryCases(deliveryEnv{}.lookup)
	if err != nil || len(cases) != 600 {
		t.Fatalf("default seeds: got %d cases, error %v", len(cases), err)
	}
	subsets := map[string]bool{}
	for i, c := range cases {
		if c.seed != int64(i) {
			t.Fatalf("case %d has seed %d", i, c.seed)
		}
		var subset []string
		for _, name := range deliveryFaults[:deliveryFaultBits] {
			if slices.Contains(c.faults, name) {
				subset = append(subset, name)
			}
		}
		subsets[strings.Join(subset, ",")] = true
	}
	if len(subsets) != 512 {
		t.Fatalf("the default seeds cover %d of 512 fault subsets", len(subsets))
	}
	for _, env := range []deliveryEnv{
		{"SIM_SEED": ""}, {"SIM_SEED": "bad"}, {"SIM_SEED": "9223372036854775808"},
		{"SIM_FAULTS": ""}, {"SIM_FAULTS": "lost,unknown"}, {"SIM_FAULTS": "ci,"},
		{"SIM_FAULTS": "hold,hold"}, {"SIM_FAULTS": "none,push"},
	} {
		if _, err := deliveryCases(env.lookup); err == nil {
			t.Errorf("accepted invalid settings %v", env)
		}
	}
	none, err := deliveryCases(deliveryEnv{"SIM_SEED": "-1", "SIM_FAULTS": "none"}.lookup)
	if err != nil || len(none) != 1 || none[0].seed != -1 || len(none[0].faults) != 0 {
		t.Fatalf("wanted one run without faults, got %v, error %v", none, err)
	}
}

// A seed from CI must replay with the explicit subset from its failure report.
func TestDeliverySeedReplay(t *testing.T) {
	env := deliveryEnv{"SIM_SEED": "511"}
	play := func() (deliveryCase, *itemWorld) {
		t.Helper()
		cases, err := deliveryCases(env.lookup)
		if err != nil || len(cases) != 1 || cases[0].seed != 511 {
			t.Fatalf("wanted seed 511, got %d cases, error %v", len(cases), err)
		}
		w := newItemWorld(t)
		if _, err := cases[0].play(w); err != nil {
			t.Fatal(err)
		}
		return cases[0], w
	}
	c, first := play()
	env["SIM_FAULTS"] = strings.Join(c.faults, ",")
	_, again := play()
	if !slices.Equal(first.trace, again.trace) {
		t.Fatalf("Determinism: two traces\n%s\n%s", c.report(first), c.report(again))
	}
	env["SIM_FAULTS"] = "none"
	off, quiet := play()
	if len(off.faults) != 0 || slices.Equal(first.trace, quiet.trace) {
		t.Fatalf("the override did not disable faults\n%s", off.report(quiet))
	}
}

func TestDeliveryStepFailure(t *testing.T) {
	c := deliveryCase{seed: 17, faults: []string{"ci", "continue"}}
	w := newItemWorld(t)
	// Break the bound for one dependency call. The activity returns with
	// the original state, so an end-of-activity check alone would miss it.
	commit := w.commit
	w.commit = func(id string) error {
		if w.turns == 0 {
			_ = w.call("broken.turn", func() error {
				w.fixes = 99
				return nil
			})
			w.fixes = 0
		}
		return commit(id)
	}
	_, err := c.play(w)
	if err == nil || w.fixes != 0 {
		t.Fatal("the simulator missed a transient violation")
	}
	for _, want := range []string{
		"SIM_SEED=17 SIM_FAULTS='ci,continue'",
		"go test ./projects/factory/v2/worker/workflows -run '^TestWorkItemDeliverySimulation$'",
		"RoundsBounded", "trace:\nrun:", "VIOLATION:",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("report lacks %q: %v", want, err)
		}
	}
}
