package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/actions/scaleset"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type fakeJIT struct {
	mu    sync.Mutex
	names []string
}

func (f *fakeJIT) GenerateJitRunnerConfig(_ context.Context, setting *scaleset.RunnerScaleSetJitRunnerSetting, _ int) (*scaleset.RunnerScaleSetJitRunnerConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.names = append(f.names, setting.Name)
	return &scaleset.RunnerScaleSetJitRunnerConfig{
		EncodedJITConfig: base64.StdEncoding.EncodeToString([]byte(`{".runner":"{}"}`)),
	}, nil
}

type fakeSession struct {
	acquired []int64
}

func (f *fakeSession) GetMessage(context.Context, int, int) (*scaleset.RunnerScaleSetMessage, error) {
	return nil, nil
}
func (f *fakeSession) DeleteMessage(context.Context, int) error { return nil }
func (f *fakeSession) AcquireJobs(_ context.Context, ids []int64) ([]int64, error) {
	f.acquired = append(f.acquired, ids...)
	return ids, nil
}

func (f *fakeSession) Session() scaleset.RunnerScaleSetSession {
	return scaleset.RunnerScaleSetSession{}
}

type fakeSubstrate struct {
	mu          sync.Mutex
	seedTpl     string
	spawned     []string
	deleted     []string
	active      map[string]bool
	exited      []string
	capacityCap int
}

func (f *fakeSubstrate) ActiveSeedTemplate(context.Context) (string, error) {
	return f.seedTpl, nil
}

func (f *fakeSubstrate) SpawnRunner(_ context.Context, actorName, _ string, _ string) (time.Duration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.capacityCap > 0 && len(f.active) >= f.capacityCap {
		return 0, fmt.Errorf("resume actor %s: %w", actorName, status.Error(codes.ResourceExhausted, "no worker has room for the actor"))
	}
	f.spawned = append(f.spawned, actorName)
	if f.active == nil {
		f.active = make(map[string]bool)
	}
	f.active[actorName] = true
	return 320 * time.Millisecond, nil
}

func (f *fakeSubstrate) DeleteRunner(_ context.Context, actorName string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, actorName)
	delete(f.active, actorName)
	return nil
}

func (f *fakeSubstrate) ListActiveRunners(context.Context) (map[string]bool, []string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]bool, len(f.active))
	for k, v := range f.active {
		out[k] = v
	}
	return out, append([]string(nil), f.exited...), nil
}

func TestScalerLifecycleAcquireForkCompleteReap(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxRunners = 2
	jit := &fakeJIT{}
	sess := &fakeSession{}
	sub := &fakeSubstrate{seedTpl: "bazel-rbe-abcdef012345"}
	metrics := NewMetrics()

	scaler := NewScaler(42, cfg, jit, sess, sub, metrics, nil)

	// 1. JobAvailable + TotalAssignedJobs=1 -> acquires job and forks 1 child.
	err := scaler.Scale(context.Background(), &scaleset.RunnerScaleSetMessage{
		JobAvailableMessages: []*scaleset.JobAvailable{{JobMessageBase: scaleset.JobMessageBase{RunnerRequestID: 101}}},
		Statistics:           &scaleset.RunnerScaleSetStatistic{TotalAssignedJobs: 1},
	})
	if err != nil {
		t.Fatalf("Scale(up) error: %v", err)
	}
	if len(sess.acquired) != 1 || sess.acquired[0] != 101 {
		t.Fatalf("expected AcquireJobs([101]), got %v", sess.acquired)
	}
	if len(sub.spawned) != 1 {
		t.Fatalf("expected 1 spawned runner, got %v", sub.spawned)
	}
	runnerName := sub.spawned[0]

	// 2. JobStarted for tracked and untracked runner (must not panic).
	err = scaler.Scale(context.Background(), &scaleset.RunnerScaleSetMessage{
		JobStartedMessages: []*scaleset.JobStarted{
			{JobMessageBase: scaleset.JobMessageBase{RunnerRequestID: 101, JobID: "j1"}, RunnerName: runnerName},
			{JobMessageBase: scaleset.JobMessageBase{RunnerRequestID: 999, JobID: "j-old"}, RunnerName: "gh-bazel-unknown"},
		},
	})
	if err != nil {
		t.Fatalf("Scale(started) error: %v", err)
	}

	// 3. JobCompleted removes runner and deletes actor (even for untracked prefixed runner).
	err = scaler.Scale(context.Background(), &scaleset.RunnerScaleSetMessage{
		JobCompletedMessages: []*scaleset.JobCompleted{
			{JobMessageBase: scaleset.JobMessageBase{RunnerRequestID: 101, JobID: "j1"}, RunnerName: runnerName, Result: "succeeded"},
			{JobMessageBase: scaleset.JobMessageBase{RunnerRequestID: 999, JobID: "j-old"}, RunnerName: "gh-bazel-old", Result: "canceled"},
		},
		Statistics: &scaleset.RunnerScaleSetStatistic{TotalAssignedJobs: 0},
	})
	if err != nil {
		t.Fatalf("Scale(completed) error: %v", err)
	}
	if len(sub.deleted) != 2 || sub.deleted[0] != runnerName || sub.deleted[1] != "gh-bazel-old" {
		t.Fatalf("expected deletes for %s and gh-bazel-old, got %v", runnerName, sub.deleted)
	}

	// 4. MaxRunners cap respected even when TotalAssignedJobs=10.
	err = scaler.Scale(context.Background(), &scaleset.RunnerScaleSetMessage{
		Statistics: &scaleset.RunnerScaleSetStatistic{TotalAssignedJobs: 10},
	})
	if err != nil {
		t.Fatalf("Scale(cap) error: %v", err)
	}
	if len(sub.spawned) != 3 { // 1 earlier + 2 capped now
		t.Fatalf("expected total 3 spawned (capped at MaxRunners=2), got %d", len(sub.spawned))
	}

	// 5. Reap cleans exited actors and reconciles missing actors out of local map.
	sub.exited = []string{"gh-bazel-crashed"}
	delete(sub.active, sub.spawned[1])
	scaler.Reap(context.Background())
	if len(scaler.runners) != 1 {
		t.Fatalf("expected 1 remaining tracked runner after reap, got %d", len(scaler.runners))
	}

	// 6. Shutdown deletes remaining tracked actor.
	scaler.Shutdown(context.Background())
	if len(scaler.runners) != 0 {
		t.Fatalf("expected 0 runners after Shutdown, got %d", len(scaler.runners))
	}
}

func gatherGauge(t *testing.T, m *Metrics, metricName, source string) float64 {
	t.Helper()
	fams, err := m.registry.Gather()
	if err != nil {
		t.Fatalf("Gather(): %v", err)
	}
	for _, fam := range fams {
		if fam.GetName() != metricName {
			continue
		}
		for _, metric := range fam.GetMetric() {
			if source == "" {
				return metric.GetGauge().GetValue()
			}
			for _, lp := range metric.GetLabel() {
				if lp.GetName() == "source" && lp.GetValue() == source {
					return metric.GetGauge().GetValue()
				}
			}
		}
	}
	t.Fatalf("metric %s (source=%q) not found", metricName, source)
	return 0
}

func TestScalerKeepsActiveRunnersOnResourceExhausted(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxRunners = 4
	jit := &fakeJIT{}
	sess := &fakeSession{}
	sub := &fakeSubstrate{
		seedTpl:     "bazel-rbe-gs-abcdef012345",
		capacityCap: 2,
	}
	metrics := NewMetrics()
	scaler := NewScaler(42, cfg, jit, sess, sub, metrics, nil)

	// Idle initializes actors=0, pending=0, spare=0 so prometheus-adapter has all series.
	if got := gatherGauge(t, metrics, "factory_worker_pool_demand", "actors"); got != 0 {
		t.Fatalf("idle actors demand = %v, want 0", got)
	}
	if got := gatherGauge(t, metrics, "factory_worker_pool_demand", "pending"); got != 0 {
		t.Fatalf("idle pending demand = %v, want 0", got)
	}
	if got := gatherGauge(t, metrics, "factory_worker_pool_spare", ""); got != 0 {
		t.Fatalf("idle spare = %v, want 0", got)
	}

	err := scaler.Scale(context.Background(), &scaleset.RunnerScaleSetMessage{
		Statistics: &scaleset.RunnerScaleSetStatistic{TotalAssignedJobs: 4},
	})
	if err != nil {
		t.Fatalf("Scale() should return nil on ResourceExhausted backpressure, got %v", err)
	}
	if len(sub.spawned) != 2 {
		t.Fatalf("expected 2 active runners spawned before capacity cap, got %d", len(sub.spawned))
	}
	if len(sub.deleted) != 0 {
		t.Fatalf("expected no active runners deleted on capacity backpressure, got %v", sub.deleted)
	}
	// 2 active runners fit on 1 worker; 2 more desired runners request 1 pending worker (total 2).
	if got := gatherGauge(t, metrics, "factory_worker_pool_demand", "actors"); got != 1 {
		t.Fatalf("actors demand = %v, want 1", got)
	}
	if got := gatherGauge(t, metrics, "factory_worker_pool_demand", "pending"); got != 1 {
		t.Fatalf("pending demand = %v, want 1", got)
	}

	// Shutdown clears demand back to zero.
	scaler.Shutdown(context.Background())
	if got := gatherGauge(t, metrics, "factory_worker_pool_demand", "actors"); got != 0 {
		t.Fatalf("post-shutdown actors demand = %v, want 0", got)
	}
	if got := gatherGauge(t, metrics, "factory_worker_pool_demand", "pending"); got != 0 {
		t.Fatalf("post-shutdown pending demand = %v, want 0", got)
	}
}

func TestMetricsHealthzReadyz(t *testing.T) {
	m := NewMetrics()
	h := m.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/healthz = %d, want 200", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("/readyz before ready = %d, want 503", rec.Code)
	}

	m.SetReady(true)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/readyz after ready = %d, want 200", rec.Code)
	}
}
