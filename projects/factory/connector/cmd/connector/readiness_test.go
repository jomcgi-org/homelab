package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/config"
	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
	"github.com/jomcgi/homelab/projects/factory/connector/metrics"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/client-go/rest"
)

func TestReadyOnlyOnceTheConnectorCanTakeOver(t *testing.T) {
	var r readiness
	code := func() int {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		return w.Code
	}
	for _, step := range []struct {
		phase int32
		want  int
	}{
		// Config loaded, migrations not yet applied: a rollout must wait.
		{phaseStarting, http.StatusServiceUnavailable},
		// A fresh install waits for keys the bootstrap writes after health.
		{phaseWaitingKeys, http.StatusOK},
		{phaseStarting, http.StatusServiceUnavailable},
		{phaseStandby, http.StatusOK},
		{phaseWriter, http.StatusOK},
	} {
		r.set(step.phase)
		if got := code(); got != step.want {
			t.Fatalf("phase %d: /readyz = %d, want %d", step.phase, got, step.want)
		}
	}
}

func TestAcquisitionErrorWithdrawsStandbyReadiness(t *testing.T) {
	var r readiness
	failure := errors.New("binding write failed")
	for _, step := range []struct {
		ok   bool
		err  error
		want int
	}{
		{false, failure, http.StatusServiceUnavailable},
		{false, nil, http.StatusOK},
		{false, failure, http.StatusServiceUnavailable},
		{true, nil, http.StatusOK},
	} {
		r.acquired(step.ok, step.err)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, nil)
		if w.Code != step.want {
			t.Fatalf("acquire (%t, %v): /readyz = %d, want %d", step.ok, step.err, w.Code, step.want)
		}
	}
}

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

const startupConfig = `
coordinator: {key: coordinator, apiKeyFile: /missing/coordinator}
agents: [{key: coder, apiKeyFile: /missing/coder}]
bindings:
  - name: repo
    owner: org
    repo: repo
    baseBranch: main
    itsaplanProject: HL
    kagentNamespace: factory
    kagentAgent: coder
    agents: [coder]
    runtime: {model: test-model, reasoningEffort: high, arm: control}
`

func TestRunStopsAfterMountedRouteReplacement(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(startupConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FACTORY_CONNECTOR_CONFIG", path)
	t.Setenv("FACTORY_CONNECTOR_METRICS_ADDR", "127.0.0.1:0")
	// A missing local socket holds startup in its cancellable migration retry.
	t.Setenv("FACTORY_CONNECTOR_DATABASE_URL", "host="+dir+" dbname=factory sslmode=disable")
	t.Setenv("FACTORY_CONNECTOR_ITSAPLAN_URL", "http://localhost")
	t.Setenv("FACTORY_CONNECTOR_KAGENT_URL", "http://localhost")
	t.Setenv("FACTORY_CONNECTOR_KAGENT_GRPC", "localhost:8083")
	t.Setenv("FACTORY_CONNECTOR_KAGENT_AUTHORITY", "test")
	started := make(chan struct{}, 1)
	log := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.MessageKey && a.Value.String() == "migrations failed; retrying" {
				select {
				case started <- struct{}{}:
				default:
				}
			}
			return a
		},
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	done := make(chan struct{})
	var runErr error
	go func() {
		defer close(done)
		runErr = run(ctx, log)
	}()
	defer func() { cancel(); <-done }()
	select {
	case <-started:
	case <-done:
		t.Fatalf("connector stopped before replacement: %v", runErr)
	case <-ctx.Done():
		t.Fatal("connector did not reach migration retry")
	}
	next := strings.Replace(startupConfig, "kagentAgent: coder", "kagentAgent: factory-agents", 1)
	if err := os.WriteFile(path+".new", []byte(next), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	<-done
	if ctx.Err() != nil || !errors.Is(runErr, context.Canceled) {
		t.Fatalf("mounted route replacement: run returned %v, parent context %v", runErr, ctx.Err())
	}
}

func TestStartupFailureBeforeHandoff(t *testing.T) {
	st, err := store.Open(pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.DB.Close()
	old, err := st.TryAcquireWriter(context.Background(), "old")
	if err != nil || old == nil {
		t.Fatalf("old writer: %v", err)
	}
	defer old.Release()

	for _, tc := range []struct{ name, extra, want string }{
		{"binding", "    maxEngineeringRetries: -1", "maxEngineeringRetries"},
		{"schedule", "plannerSchedules:\n  - {name: audit, namespace: audit:check, issueTitle: audit, instructions: check, minInterval: 1h, cooldown: 1h, perRun: 1, maxPerDay: 2147483648, maxPerWeek: 1, maxDelegatedPerDay: 1}", "integer range"},
		{"kube", "", "cluster config unavailable"},
		{"verifier", "", "task pin verifier"},
		{"keys", "", "missing itsaplan API keys"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FACTORY_TASK_PIN_ACTOR_ISSUER", "")
			if tc.name == "verifier" {
				t.Setenv("FACTORY_TASK_PIN_ACTOR_ISSUER", ":invalid")
			}
			cluster := func() (*rest.Config, error) {
				if tc.name == "kube" {
					return nil, errors.New(tc.want)
				}
				return &rest.Config{Host: "https://localhost"}, nil
			}
			var ready readiness
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			f, err := config.Parse([]byte(startupConfig + tc.extra))
			if err == nil {
				cfg := &config.Config{File: *f, KagentGRPCTarget: "localhost:8083"}
				err = superviseWriter(ctx, slog.Default(), 0, func(cursor digestCursor) error {
					return runWriter(ctx, slog.Default(), cfg, st, metrics.New(prometheus.NewRegistry()), nil, nil, cursor, &ready, cluster)
				})
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("startup returned %v, want %s", err, tc.want)
			}
			w := httptest.NewRecorder()
			ready.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
			if w.Code != http.StatusServiceUnavailable {
				t.Fatalf("readyz = %d", w.Code)
			}
		})
	}
}
