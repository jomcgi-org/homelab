package dispatch_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/reviewer/reviewsim"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
	"github.com/jomcgi/homelab/projects/factory/reviewer/review"
)

var faults = [...]string{"lost_reply", "worker_death", "suspend_wedge", "quota_hang", "tracker_rate_limit", "dropped_pr_webhook"}

// Replay one schedule with:
//
//	bazel test //projects/factory/connector/dispatch:dispatch_test --test_filter='^TestSeededDispatch$/^seed_3_quota_hang$' --test_output=all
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

// quiet_turn is a turn that stops reporting with no other fault. Only the
// progress lease recovers it, so the mutant that removes the lease fails.
func TestSeededDispatchLeaseMutant(t *testing.T) {
	if err := simulateDispatch(t, 3, "quiet_turn", false, func() {}); err != nil {
		t.Fatal(err)
	}
	if err := simulateDispatch(t, 3, "quiet_turn", true, func() {}); err == nil {
		t.Fatal("unleased quiet turn escaped the bound")
	}
}

func simulateDispatch(t *testing.T, seed int, fault string, mutant bool, sample func()) error {
	rng := rand.New(rand.NewSource(int64(seed)))
	v := newDeliveryEnv(t)
	quota := &fakeQuota{}
	if mutant || fault == "quota_hang" {
		v.e.Release()
		if mutant {
			// Remove the progress deadline throughout the simulated horizon.
			v.cfg.ProgressLease = 365 * 24 * time.Hour
		}
		if fault == "quota_hang" {
			// The broker reads the grant exhausted until the recovery time.
			quota.set(github.QuotaReading{Exhausted: true, ReceivedAt: v.clk.Now()})
			v.cfg.Quota = quota
		}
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
			if fault == "quota_hang" && v.clk.Now().Sub(start) >= recovery {
				quota.set(github.QuotaReading{ReceivedAt: v.clk.Now()})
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
		if (v.run(1).State == store.RunClosed && (fault != "dropped_pr_webhook" || v.work(101).State == store.WorkStopped)) || ownedHold(v) {
			if fault == "quota_hang" && quota.count() == 0 {
				return fmt.Errorf("seed %d quota_hang ended without reading the quota", seed)
			}
			w := v.work(101)
			t.Logf("seed %d %s: run=%s work=%s blocked=%q after %s, %d quota reads", seed, fault, v.run(1).State, w.State, w.BlockedClass, v.clk.Now().Sub(start), quota.count())
			return nil
		}
	}
	return fmt.Errorf("seed %d %s exceeded 90m: run=%s work=%s", seed, fault, v.run(1).State, v.work(101).State)
}

// ownedHold reports a work item that waits on a named owner with a
// recorded reason, such as a credential or quota block. It is a valid
// bounded outcome: the owner, not the connector, moves it next.
func ownedHold(v *env) bool {
	w := v.work(101)
	return w.State == store.WorkBlocked && w.BlockedClass != ""
}

// Each seed starts at admission. A model report and the checkpoint recovered
// from the previous check feed the same assessment used by the reviewer.
func TestSeededReviewDelivery(t *testing.T) {
	for seed, fault := range []string{"round_cap", "stale_approval", "failed_batch", "stop_queued", "owned_hold"} {
		t.Run(fmt.Sprintf("seed_%d_%s", seed, fault), func(t *testing.T) {
			if err := simulateReview(t, seed, fault, false); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSeededReviewCarriedFindingMutant(t *testing.T) {
	const seed = 17
	if err := simulateReview(t, seed, "fix", false); err != nil {
		t.Fatal(err)
	}
	first := simulateReview(t, seed, "fix", true)
	if !errors.Is(first, errTerminalBound) {
		t.Fatalf("expected the carried finding at the terminal bound, got %v", first)
	}
	replay := simulateReview(t, seed, "fix", true)
	if !errors.Is(replay, errTerminalBound) || first.Error() != replay.Error() {
		t.Fatalf("seed %d: first failure %v, replay %v", seed, first, replay)
	}
}

// Start the actual reviewer test binary with its fake GitHub and fake model.
func reviewPeer(t *testing.T) func(reviewsim.Poll) reviewsim.Check {
	t.Helper()
	path := filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), os.Getenv("REVIEW_PEER"))
	cmd := exec.Command(path, "-test.run=^TestConnectorReviewPeer$")
	// The peer runs one named test regardless of the parent dispatch shard.
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return key == "TEST_TOTAL_SHARDS" || key == "TEST_SHARD_INDEX" || key == "TEST_SHARD_STATUS_FILE"
	})
	cmd.Env = append(env, "CONNECTOR_REVIEW_PEER=1")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.ExtraFiles = []*os.File{writer}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	t.Cleanup(func() {
		input.Close()
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
		output.Close()
	})
	send, receive := json.NewEncoder(input), json.NewDecoder(output)
	return func(p reviewsim.Poll) reviewsim.Check {
		t.Helper()
		if err := send.Encode(p); err != nil {
			t.Fatal(err)
		}
		var c reviewsim.Check
		if err := receive.Decode(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
}

var errTerminalBound = errors.New("terminal bound with carried main.go:correctness")

func simulateReview(t *testing.T, seed int, fault string, mutant bool) error {
	t.Helper()
	v := newDeliveryEnv(t)
	v.cfg.Bindings[0].Review.DeferAtReviewCap = fault == "round_cap"
	v.e.Release()
	v.e = v.engine("connector-a")
	head := fmt.Sprintf("%040x", 1)
	v.deliverHead("fix(test): deliver work", head)
	pollReview := reviewPeer(t)
	rng := rand.New(rand.NewSource(int64(seed)))
	finding := review.Finding{ID: "main.go:correctness", Title: "Missing check", Severity: review.SeverityMedium, Path: "main.go", Line: 1}
	var check reviewsim.Check
	var trace []string
	if fault == "failed_batch" {
		// A second, independently queued PR shares the first synthetic head.
		v.gh.push("peer", "peer-sha", "fix(test): independent change")
		peer, err := v.gh.CreatePullRequest(v.ctx, "example-org/homelab", github.NewPullRequest{Head: "peer", Base: "main"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := v.gh.EnqueueReviewedPullRequest(v.ctx, peer.HeadRepo, peer.NodeID, peer.HeadSHA, peer.BaseRef); err != nil {
			t.Fatal(err)
		}
	}
	batchFailed := false
	capObserved := false
	for step := range 10 {
		report := review.Report{Summary: "Scripted review", Findings: []review.Finding{}}
		if step == 0 || fault == "round_cap" {
			report.Findings = []review.Finding{finding}
		} else {
			report.Previous = []review.Previous{{ID: finding.ID, Status: review.StatusFixed, Note: "Checked on the new head."}}
		}
		reply, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		request := reviewsim.Poll{Head: head, Body: v.gh.PRs()[0].body, Reply: reply, Gated: fault == "stale_approval" || fault == "owned_hold", RetainBlocker: mutant}
		if request.Gated && step == 0 {
			request.Approval = head
		}
		publish := func() {
			check = pollReview(request)
			v.gh.check(head, "semgrep-review", 200, check.Conclusion)
			v.gh.summarize(head, "semgrep-review", check.Summary)
		}
		v.gh.check(head, "test", 100, "success")
		publish()
		if fault == "stale_approval" && step == 1 {
			v.poll()
			if check.Conclusion != "failure" || v.gh.queued(1) || len(v.rounds()) != 1 {
				t.Fatal("stale approval escaped the human hold")
			}
			request.Approval = head
			publish()
		}
		capObserved = capObserved || check.Capped
		v.poll()
		trace = append(trace, fmt.Sprintf("%s/%s/%s", head, check.Conclusion, v.work(101).State))
		// A human-only check identifies who can clear the hold. The item
		// waits for that approval in review, outside an active revision run.
		humanHeld := v.work(101).State == store.WorkReview && check.Conclusion == "failure" &&
			strings.Contains(check.Summary, humanHold) && strings.Contains(check.Summary, "jomcgi")
		if fault == "owned_hold" && step == 1 {
			if !humanHeld || v.gh.queued(1) || len(v.rounds()) != 1 {
				t.Fatalf("expected the revised head to wait for its human approver: %v", trace)
			}
		}
		if !v.gh.queued(1) && (humanHeld || ownedHold(v)) {
			return nil
		}
		if v.gh.queued(1) {
			group := "batch-" + head
			var batch []int
			for _, pr := range v.gh.PRs() {
				if v.gh.queued(pr.pr.Number) {
					batch = append(batch, pr.pr.Number)
					v.gh.mergeGroup(pr.pr.Number, group)
				}
			}
			v.poll()
			switch {
			case fault == "failed_batch" && !batchFailed:
				v.gh.check(group, "test", 100, "failure")
				if len(batch) != 2 {
					t.Fatalf("failed group members = %v, want both PRs", batch)
				}
				for _, pr := range batch {
					v.gh.eject(pr)
				}
				batchFailed = true
				v.poll()
			case fault == "stop_queued":
				v.its.moveTo(101, 4, "")
				v.poll()
				if v.work(101).State != store.WorkStopped || v.gh.queued(1) || len(v.gh.Dequeues()) != 1 {
					t.Fatal("stopped item retained queue membership")
				}
				return nil
			default:
				v.gh.green(group)
				for _, pr := range batch {
					v.gh.merge(pr, group)
				}
				v.poll()
				if v.work(101).State != store.WorkDone || (fault == "round_cap" && !capObserved) {
					t.Fatalf("unexpected merge outcome: %v", trace)
				}
				return nil
			}
		}
		if v.work(101).State == store.WorkActive {
			round, err := v.st.LastRound(v.ctx, v.work(101).ID)
			if err != nil {
				t.Fatal(err)
			}
			if round == nil || round.State == store.RunClosed {
				return fmt.Errorf("seed %d waiting on a closed or absent run: %v", seed, trace)
			}
			head = fmt.Sprintf("%032x%08x", step+2, rng.Uint32())
			v.gh.push("factory/HL-7", head, "fix(test): revise")
			v.kg.finish(v.kg.lastTask(), kagent.StateCompleted, "done", nil)
			v.clk.Advance(5 * time.Second)
			v.tick(v.e)
		}
	}
	if slices.Contains(check.Blocking, finding.ID) {
		return fmt.Errorf("%w: seed %d %v", errTerminalBound, seed, trace)
	}
	return fmt.Errorf("seed %d ended without merge, refusal or owned hold: %v", seed, trace)
}
