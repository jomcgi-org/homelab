package review

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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
	if admitted.Load() != 8 {
		t.Fatalf("admitted %d checks, want 8", admitted.Load())
	}
	// A review whose context ends while it waits fails; it never passes.
	e.modelSlot <- struct{}{}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := e.verifyModelRuns(ctx, &e.cfg.Bindings[0], shaA, runs); err == nil {
		t.Fatal("a review that never reached the checker verified its runs")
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
