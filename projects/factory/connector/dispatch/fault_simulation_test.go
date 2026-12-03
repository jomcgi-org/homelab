package dispatch_test

import (
	"fmt"
	"math/rand"
	"runtime"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

var faults = [...]string{"lost_reply", "worker_death", "suspend_wedge", "quota_hang", "tracker_rate_limit", "dropped_pr_webhook"}

// Replay one schedule with:
//
// bazel test //projects/factory/connector/dispatch:dispatch_test --test_filter=x27^TestSeededDispatch$/^seed_3_quota_hang$x27 --test_output=all
func TestSeededDispatch(t *testing.T) {
	start := time.Now()
	var count int
	var peak uint64
	sample := func() { var m runtime.MemStats; runtime.ReadMemStats(&m); peak = max(peak, m.HeapAlloc) }
	for seed := range 2 * len(faults) {
		fault := faults[seed%len(faults)]
		t.Run(fmt.Sprintf("seed_%d_%s", seed, fault), func(t *testing.T) {
			count++
			if err := simulateDispatch(t, seed, fault, false, sample); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Logf("%.2f seeds/s, sampled peak Go heap %d bytes", float64(count)/time.Since(start).Seconds(), peak)
}

func TestSeededDispatchLeaseMutant(t *testing.T) {
	if err := simulateDispatch(t, 3, "quota_hang", true, func() {}); err == nil {
		t.Fatal("unleased quiet turn escaped the bound")
	}
}

func simulateDispatch(t *testing.T, seed int, fault string, mutant bool, sample func()) error {
	rng := rand.New(rand.NewSource(int64(seed)))
	v := newDeliveryEnv(t)
	if mutant {
		// Remove the progress deadline throughout the simulated horizon.
		v.e.Release()
		v.cfg.ProgressLease = 365 * 24 * time.Hour
		v.e = v.engine("connector-a")
	}
	var wedgedSession string
	if fault == "dropped_pr_webhook" {
		v.delivered()
		v.gh.close(1) // No event is delivered. Polling must discover the close.
	} else {
		if fault == "lost_reply" {
			loseReply.do(v)
		}
		claimRun(1, "coder").do(v)
		v.tick(v.e)
		task := v.kg.lastTask()
		switch fault {
		case "worker_death":
			v.kg.tool(task, "build", kagent.PartToolCall)
			v.kg.hung = true
		case "suspend_wedge":
			wedgedSession = v.latest(1).ContextID
			if wedgedSession == "" {
				t.Fatal("suspend wedge requires an accepted session")
			}
			v.kg.hung = true
			v.kg.forceErr = kagent.ErrSessionUnrecoverable
		case "tracker_rate_limit":
			for range 1 + rng.Intn(3) {
				v.its.resultErr = append(v.its.resultErr, &itsaplan.HTTPError{Status: 429})
			}
		}
	}
	recovery := time.Duration(40+rng.Intn(6)) * time.Minute
	start := v.clk.Now()
	for v.clk.Now().Sub(start) < 90*time.Minute {
		if fault != "dropped_pr_webhook" {
			task := v.kg.lastTask()
			if fault == "worker_death" && len(v.kg.Forced()) > 0 {
				v.kg.hung = false
			}
			if fault == "suspend_wedge" && v.kg.hung && v.clk.Now().Sub(start) >= recovery {
				v.kg.hung = false
				v.kg.crash(wedgedSession)
			}
			if v.kg.Executions() > 1 || fault == "tracker_rate_limit" || fault == "lost_reply" {
				if v.kg.state(task) == kagent.StateWorking {
					v.kg.hung = false
					v.gh.push("factory/HL-1", "sha-1", "fix(test): finish work")
					v.kg.finish(task, kagent.StateCompleted, "done", nil)
				}
			}
		}
		v.clk.Advance(time.Duration(25+rng.Intn(25)) * time.Second)
		v.tick(v.e)
		sample()
		if v.run(1).State == store.RunClosed && (fault != "dropped_pr_webhook" || v.work(101).State == store.WorkStopped) {
			return nil
		}
	}
	return fmt.Errorf("seed %d %s exceeded 90m: run=%s work=%s", seed, fault, v.run(1).State, v.work(101).State)
}
