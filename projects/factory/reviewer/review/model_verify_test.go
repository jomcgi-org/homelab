package review

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/reviewer/metrics"
	"github.com/prometheus/client_golang/prometheus"
)

// modelSidecar stands in for model-server: one check at a time, 503 when
// busy, and a receipt from the reply function for each admitted request.
func modelSidecar(t *testing.T, delay time.Duration, reply func(req modelRun) (int, modelRun)) (string, *atomic.Int32) {
	t.Helper()
	var busy, admitted atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !busy.CompareAndSwap(0, 1) {
			http.Error(w, "Checker busy", http.StatusServiceUnavailable)
			return
		}
		defer busy.Store(0)
		admitted.Add(1)
		var req struct{ Head, Mode, Config, Input string }
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		time.Sleep(delay)
		code, receipt := reply(modelRun{Head: req.Head, Mode: req.Mode, Config: req.Config, Input: req.Input})
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(receipt)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &admitted
}

func modelEngine(t *testing.T, url string) *Engine {
	h := newHarness(t)
	h.gh.headFiles = map[string]string{
		shaA + ":projects/factory/connector/specs/work_item_writer.tla": "---- MODULE work_item_writer ----\n====\n",
		shaA + ":projects/factory/connector/specs/work_item_writer.cfg": "INIT Init\n",
	}
	for path, content := range h.gh.headFiles {
		if !strings.HasPrefix(path, shaA+":") {
			continue
		}
		h.gh.headFiles[strings.Replace(path, shaA, shaB, 1)] = content
	}
	h.cfg.ModelChecks = true
	h.cfg.modelVerifierURL = url
	return h.engine()
}

const verifiedTrace = "W3sic3RhdGUiOnsieCI6MH19XQ==" // [{"state":{"x":0}}]

func violation(run modelRun) (int, modelRun) {
	run.Status, run.Invariant, run.Trace = "violation", "Safe", verifiedTrace
	return http.StatusOK, run
}

// The agent's copy of a trace is not evidence: the sidecar's is published.
func TestModelVerifierPublishesSidecarTrace(t *testing.T) {
	url, _ := modelSidecar(t, 0, violation)
	e := modelEngine(t, url)
	claimed := modelRun{Head: shaA, Mode: "check", Config: "work_item_writer.cfg", Status: "violation", Invariant: "Safe", Trace: "W3sic3RhdGUiOnsieCI6MX19XQ=="}
	got, err := e.verifyModelRuns(t.Context(), &e.cfg.Bindings[0], shaA, []modelRun{claimed})
	if err != nil || len(got) != 1 || got[0].Trace != verifiedTrace {
		t.Fatalf("verified = %+v, %v; want the sidecar's trace", got, err)
	}
	r := Report{ModelRuns: got, SimulationHead: shaA}
	if err := r.applyModelRuns(shaA, nil); err != nil || len(r.Findings) != 1 || !strings.Contains(r.Findings[0].Detail, verifiedTrace) {
		t.Fatalf("published %+v, %v; want the sidecar's trace", r.Findings, err)
	}
	for name, lie := range map[string]modelRun{
		"status":    {Head: shaA, Mode: "check", Config: "work_item_writer.cfg", Status: "complete"},
		"invariant": {Head: shaA, Mode: "check", Config: "work_item_writer.cfg", Status: "violation", Invariant: "Other"},
		"stale":     {Head: shaB, Mode: "check", Config: "work_item_writer.cfg", Status: "violation", Invariant: "Safe"},
	} {
		if _, err := e.verifyModelRuns(t.Context(), &e.cfg.Bindings[0], shaA, []modelRun{lie}); err == nil {
			t.Errorf("%s: accepted a receipt the sidecar contradicts", name)
		}
	}
}

// Busy, incomplete (OOM, timeout, truncated) and unreachable checkers are
// failures; none of them yields verified evidence.
func TestModelVerifierFailureIsNeverAPass(t *testing.T) {
	complete := modelRun{Head: shaA, Mode: "check", Config: "work_item_writer.cfg", Status: "complete"}
	for name, reply := range map[string]func(modelRun) (int, modelRun){
		"busy":       func(r modelRun) (int, modelRun) { return http.StatusServiceUnavailable, r },
		"incomplete": func(r modelRun) (int, modelRun) { return http.StatusUnprocessableEntity, r },
		"truncated":  func(r modelRun) (int, modelRun) { return http.StatusOK, modelRun{} },
		"no trace":   func(r modelRun) (int, modelRun) { r.Status = "complete"; r.Trace = "W10="; return http.StatusOK, r },
	} {
		url, _ := modelSidecar(t, 0, reply)
		e := modelEngine(t, url)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		got, err := e.verifyModelRuns(ctx, &e.cfg.Bindings[0], shaA, []modelRun{complete})
		cancel()
		if err == nil || got != nil {
			t.Errorf("%s: verified %+v", name, got)
		}
	}
	e := modelEngine(t, "http://127.0.0.1:1")
	if _, err := e.verifyModelRuns(t.Context(), &e.cfg.Bindings[0], shaA, []modelRun{complete}); err == nil {
		t.Error("unreachable checker verified a run")
	}
}

// Concurrent reviews queue for the one checker slot instead of failing on
// its busy reply, and each gets its own complete receipt.
func TestModelVerifierQueuesConcurrentReviews(t *testing.T) {
	url, admitted := modelSidecar(t, 100*time.Millisecond, func(r modelRun) (int, modelRun) {
		r.Status = "complete"
		return http.StatusOK, r
	})
	e := modelEngine(t, url)
	runs := []modelRun{
		{Head: shaA, Mode: "check", Config: "work_item_writer.cfg", Status: "complete"},
		{Head: shaA, Mode: "simulate", Config: "work_item_writer.cfg", Status: "complete"},
	}
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Go(func() {
			got, err := e.verifyModelRuns(t.Context(), &e.cfg.Bindings[0], shaA, runs)
			if err == nil && len(got) != len(runs) {
				t.Error("short receipt set")
			}
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("queued review failed: %v", err)
		}
	}
	if admitted.Load() != 2 {
		t.Fatalf("admitted %d checks, want 2", admitted.Load())
	}
	// A review whose context ends while it waits fails; it never passes.
	e.modelSlot <- struct{}{}
	if _, err := e.verifyModelRuns(t.Context(), &e.cfg.Bindings[0], shaA, runs); err != nil {
		t.Fatal(err)
	}
	e.modelQueueTimeout = 50 * time.Millisecond
	miss := modelRun{Head: shaB, Mode: "check", Config: "work_item_writer.cfg"}
	if _, err := e.verifyModelRuns(t.Context(), &e.cfg.Bindings[0], shaB, []modelRun{miss}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("a review that never reached the checker verified its runs")
	}
}

func TestCheckerQueueWaitMetric(t *testing.T) {
	url, _ := modelSidecar(t, 0, func(run modelRun) (int, modelRun) { run.Status = "complete"; return http.StatusOK, run })
	e := modelEngine(t, url)
	registry := prometheus.NewRegistry()
	e.m = metrics.New(registry)
	verify := func(head string) error {
		_, err := e.verifyModelRuns(t.Context(), &e.cfg.Bindings[0], head, []modelRun{{Head: head, Mode: "check", Config: "work_item_writer.cfg"}})
		return err
	}
	if err := verify(shaA); err != nil {
		t.Fatal(err)
	}
	e.modelSlot <- struct{}{}
	e.modelQueueTimeout = 20 * time.Millisecond
	if err := verify(shaA); err != nil {
		t.Fatal(err)
	}
	if err := verify(shaB); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting head returned %v", err)
	}
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() == "factory_reviewer_checker_queue_wait_seconds" {
			h := family.GetMetric()[0].GetHistogram()
			if h.GetSampleCount() != 2 || h.GetSampleSum() < e.modelQueueTimeout.Seconds() {
				t.Fatalf("got %d waits totaling %g seconds, want an admission and a timeout", h.GetSampleCount(), h.GetSampleSum())
			}
			return
		}
	}
	t.Fatal("checker queue wait histogram missing from registry")
}

// Scale the wait in this integration test so CI need not hold a slot for minutes.
func TestCheckerWaitsForDifferentHead(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	url, admitted := modelSidecar(t, 0, func(run modelRun) (int, modelRun) {
		if run.Head == shaA {
			close(entered)
			<-release
		}
		run.Status = "complete"
		return http.StatusOK, run
	})
	e := modelEngine(t, url)
	if e.modelQueueTimeout <= 2*modelCheckTimeout {
		t.Fatal("queue deadline must cover sidecar admission and execution")
	}
	verify := func(head string) error {
		_, err := e.verifyModelRuns(t.Context(), &e.cfg.Bindings[0], head, []modelRun{{Head: head, Mode: "check", Config: "work_item_writer.cfg"}})
		return err
	}
	first := make(chan error, 1)
	go func() { first <- verify(shaA) }()
	select {
	case <-entered:
	case err := <-first:
		t.Fatalf("first head failed before admission: %v", err)
	}
	time.AfterFunc(100*time.Millisecond, func() { close(release) })
	if err := verify(shaB); err != nil {
		t.Fatal(err)
	}
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if admitted.Load() != 2 {
		t.Fatalf("admitted %d checks, want both heads", admitted.Load())
	}
}

func TestValidModelRunRejectsInputOutsideConform(t *testing.T) {
	for _, run := range []modelRun{
		{Head: shaA, Mode: "check", Config: "work_item_writer.cfg", Input: "x/../../y"},
		{Head: shaA, Mode: "simulate", Config: "work_item_writer.cfg", Input: "a b"},
	} {
		if validModelRun(shaA, run) {
			t.Errorf("%s run with input %q is valid", run.Mode, run.Input)
		}
	}
	if !validModelRun(shaA, modelRun{Head: shaA, Mode: "check", Config: "work_item_writer.cfg"}) {
		t.Error("check run without input is invalid")
	}
}

// modelHarness is PR 7 changing the writer model, with a fake sidecar.
func modelHarness(t *testing.T, reply func(modelRun) (int, modelRun)) (*harness, *sync.Map) {
	t.Helper()
	var asked sync.Map
	url, _ := modelSidecar(t, 0, func(r modelRun) (int, modelRun) {
		asked.Store(modelKey(r), true)
		return reply(r)
	})
	h := newHarness(t)
	h.cfg.ModelChecks = true
	h.cfg.modelVerifierURL = url
	h.gh.headFiles = map[string]string{
		shaA + ":projects/factory/connector/specs/work_item_writer.tla": "---- MODULE work_item_writer ----\n====\n",
		shaA + ":projects/factory/connector/specs/work_item_writer.cfg": "INIT Init\n",
	}
	h.gh.addPR(&fakePR{Number: 7, Head: shaA, Title: "Change writer", Files: []github.PullRequestFile{
		{Path: "projects/factory/connector/specs/work_item_writer.tla", Status: "modified"},
	}})
	return h, &asked
}

// modelRound answers every review attempt on shaA with r until the check
// completes; an incomplete verification starts another attempt.
func modelRound(t *testing.T, h *harness, r Report) *fakeCheck {
	t.Helper()
	e, ctx, stop := h.start()
	defer stop()
	reply := report(t, r)
	runReview(t, h, e, ctx, 7, shaA)
	eventually(t, "completed review", func() bool {
		h.k.finishOpen(kagent.StateCompleted, reply)
		return h.gh.check(shaA).Status == "completed"
	})
	e.Wait()
	return h.gh.check(shaA)
}

// The service derives the required runs from the diff. A report without
// model_runs still gets sidecar receipts and a verified counterexample.
func TestServiceRunsModelChecksTheAgentDidNotReport(t *testing.T) {
	h, asked := modelHarness(t, violation)
	c := modelRound(t, h, Report{Summary: "Looks fine", Findings: []Finding{}})
	for _, key := range []string{"check/work_item_writer.cfg/", "simulate/work_item_writer.cfg/"} {
		if _, ok := asked.Load(key); !ok {
			t.Errorf("the sidecar did not run %s", key)
		}
	}
	st, ok := LoadState(c.Text)
	id := "projects/factory/connector/specs/work_item_writer.tla:check-work_item_writer"
	if !ok || c.Conclusion != ConclusionFailure || !hasID(st.Previous(), id) ||
		!strings.Contains(c.Summary, "Replay: factory-model "+shaA+" check --config work_item_writer.cfg") {
		t.Fatalf("conclusion %s, summary:\n%s", c.Conclusion, c.Summary)
	}
	if len(st.ModelFindings) != 2 || st.ModelDigest != modelFindingsDigest(st.ModelFindings) || strings.Contains(st.ModelFindings[0].Detail, verifiedTrace) {
		t.Fatalf("stored model findings %+v, digest %s", st.ModelFindings, st.ModelDigest)
	}
}

// An agent receipt the sidecar contradicts still fails the review.
func TestContradictedAgentReceiptStillFails(t *testing.T) {
	h, _ := modelHarness(t, violation)
	lie := modelRun{Head: shaA, Mode: "check", Config: "work_item_writer.cfg", Status: "complete"}
	c := modelRound(t, h, Report{Summary: "Checked", Findings: []Finding{}, ModelRuns: []modelRun{lie}})
	if c.Conclusion == ConclusionSuccess || !strings.Contains(c.Summary, "independent model verification") {
		t.Fatalf("conclusion %s, summary:\n%s", c.Conclusion, c.Summary)
	}
}

// A sidecar failure on a service-derived run is never a pass.
func TestServiceModelRunFailureIsNeverAPass(t *testing.T) {
	for name, reply := range map[string]func(modelRun) (int, modelRun){
		"out of memory": func(r modelRun) (int, modelRun) { return http.StatusUnprocessableEntity, r },
		"no status":     func(r modelRun) (int, modelRun) { return http.StatusOK, r },
		"truncated":     func(r modelRun) (int, modelRun) { r.Status = "incomplete"; return http.StatusOK, r },
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := modelHarness(t, reply)
			h.gh.setStatus(shaA, "pr-checks", "success", ciCreator)
			c := modelRound(t, h, Report{Summary: "Looks fine", Findings: []Finding{}})
			if c.Conclusion == ConclusionSuccess {
				t.Fatalf("passed:\n%s", c.Summary)
			}
		})
	}
}

// Complete service-derived runs pass only with green exact-head PR CI.
func TestServiceModelRunsPassWithGreenCI(t *testing.T) {
	complete := func(r modelRun) (int, modelRun) { r.Status = "complete"; return http.StatusOK, r }
	h, _ := modelHarness(t, complete)
	if c := modelRound(t, h, Report{Summary: "Looks fine", Findings: []Finding{}}); c.Conclusion == ConclusionSuccess {
		t.Fatalf("passed without PR CI:\n%s", c.Summary)
	}
	h, _ = modelHarness(t, complete)
	h.gh.setStatus(shaA, "pr-checks", "success", ciCreator)
	if c := modelRound(t, h, Report{Summary: "Looks fine", Findings: []Finding{}}); c.Conclusion != ConclusionSuccess {
		t.Fatalf("conclusion %s:\n%s", c.Conclusion, c.Summary)
	}
}

// The deployment image test starts the verifier and runs this review against it.
// Before service-derived runs (f6efad6d3fca, engine.go:3939),
// the engine sent only the agent's ModelRuns to verifyModelRuns. The empty
// model-run list below therefore sent no requests. Both receipt assertions fail on
// that path even if the reviewer accidentally publishes a successful check.
func TestDeployedModelVerifier(t *testing.T) {
	endpoint := os.Getenv("CANARY_MODEL_SERVER")
	if endpoint == "" {
		t.Skip("run by the deployment image canary")
	}
	const spec = "projects/factory/connector/specs/work_item_writer"
	h := newHarness(t)
	h.cfg.ModelChecks = true
	target, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	var receipts sync.Map
	proxy.ModifyResponse = func(resp *http.Response) error {
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return err
		}
		resp.Body = io.NopCloser(bytes.NewReader(data))
		var receipt modelRun
		if resp.StatusCode == http.StatusOK && json.Unmarshal(data, &receipt) == nil && receipt.Head == shaA && receipt.Status == "complete" {
			receipts.Store(modelKey(receipt), true)
		}
		return nil
	}
	recorder := httptest.NewServer(proxy)
	defer recorder.Close()
	h.cfg.modelVerifierURL = recorder.URL
	h.gh.headFiles = map[string]string{
		shaA + ":" + spec + ".tla": "---- MODULE work_item_writer ----\nVARIABLE x\nInit == x = 0\nNext == x' = x\nSafe == x = 0\n====\n",
		shaA + ":" + spec + ".cfg": "INIT Init\nNEXT Next\nINVARIANT Safe\n",
	}
	h.gh.addPR(&fakePR{Number: 7, Head: shaA, Files: []github.PullRequestFile{{Path: spec + ".tla", Status: "modified"}}})
	h.gh.setStatus(shaA, "pr-checks", "success", ciCreator)
	check := modelRound(t, h, Report{Summary: "Reviewed", Findings: []Finding{}})
	for _, mode := range []string{"check", "simulate"} {
		if _, ok := receipts.Load(mode + "/work_item_writer.cfg/"); !ok {
			t.Errorf("missing completed %s receipt for %s", mode, shaA)
		}
	}
	state, ok := LoadState(check.Text)
	if check.SHA != shaA || check.Conclusion != ConclusionSuccess || !ok || state.ModelDigest == "" {
		t.Fatalf("review of %s: %s, %s", check.SHA, check.Conclusion, check.Summary)
	}
}
