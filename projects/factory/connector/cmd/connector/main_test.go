package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/config"
	"github.com/jomcgi/homelab/projects/factory/connector/dispatch"
	"github.com/jomcgi/homelab/projects/factory/connector/metrics"
	"github.com/jomcgi/homelab/projects/factory/connector/notify"
	"github.com/jomcgi/homelab/projects/factory/connector/planner"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
	"github.com/prometheus/client_golang/prometheus"
)

func TestFailedDispatchScrapePreservesOutage(t *testing.T) {
	reg := prometheus.NewRegistry()
	metrics.New(reg).ItsaplanUnavailable.WithLabelValues("admissions").Set(1)
	handler := scrapeHandler(reg, func(ctx context.Context, snap *metrics.DispatchSnapshot) error {
		snap.BusyRuns.WithLabelValues("coder").Set(3)
		return errors.New("query timed out")
	})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	body := response.Body.String()
	if response.Code != 200 || !strings.Contains(body, `factory_connector_itsaplan_unavailable{phase="admissions"} 1`) || !strings.Contains(body, "factory_connector_dispatch_collection_success 0") {
		t.Fatalf("missing scrape health or outage metric: %d %s", response.Code, body)
	}
	for _, name := range []string{"busy_runs", "dispatched_runs", "runnable_runs"} {
		if strings.Contains(body, "factory_connector_"+name) {
			t.Errorf("failed scrape exposed %s", name)
		}
	}
}

func TestWriterLossStartsAnotherSession(t *testing.T) {
	calls := 0
	posts := 0
	fatal := errors.New("configuration error")
	err := superviseWriter(context.Background(), slog.Default(), 0, func(cursor digestCursor) error {
		// Both epochs see the day pending: the first loses ownership before acknowledgment.
		if err := cursor.deliver(context.Background(), "2026-12-04", []string{"one", "two"}, func(context.Context, string) error {
			posts++
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		calls++
		if calls == 1 {
			return errors.Join(store.ErrNotWriter, errors.New("connection closed"))
		}
		return fatal
	})
	if posts != 2 {
		t.Fatalf("posted %d chunks across writer epochs, want 2", posts)
	}
	if calls != 2 || err != fatal {
		t.Fatalf("writer ran %d times and returned %v", calls, err)
	}
}

func TestNotifyOnlyTriageDigestCutover(t *testing.T) {
	for _, tc := range []struct {
		name     string
		schedule planner.Schedule
		cutover  bool
	}{
		{name: "absent"},
		{name: "unrelated", schedule: planner.Schedule{Name: "triage", Cron: "35 0 * * *", Prompt: "triage"}},
		{name: "staged", schedule: planner.Schedule{Name: "delivery-retrospective"}},
		{name: "runnable", schedule: planner.Schedule{Name: "delivery-retrospective", Cron: "35 0 * * *", Prompt: "summarize deliveries"}, cutover: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{NotifyURL: "http://notify"}
			if tc.schedule.Name != "" {
				cfg.File.PlannerSchedules = []planner.Schedule{tc.schedule}
			}
			eng := dispatch.New(dispatch.Config{PlannerSchedules: cfg.File.PlannerSchedules}, nil, nil, nil, nil, nil, nil, nil)
			sendErr := errors.New("retry")
			configureTriageDigest(eng, cfg, nil, func(_ context.Context, level string, text notify.Text) error {
				want := notify.Text{Key: "triage-digest/2026-12-04", KeyDate: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC), Title: "Scheduled agent digest", Status: "succeeded", Count: 9999, Link: "https://factory-plan.jomcgi.dev/issue/42"}
				if level != "info" || text != want {
					t.Fatalf("unexpected %s digest %+v", level, text)
				}
				return sendErr
			})
			if tc.cutover {
				if eng.NotifyTriageDigest != nil {
					t.Fatal("legacy digest still enabled after cutover")
				}
				return
			}
			if eng.NotifyTriageDigest == nil {
				t.Fatal("missing notify-only digest")
			}
			if err := eng.NotifyTriageDigest(context.Background(), dispatch.TriageDigest{Day: "2026-12-04", IssueID: 42, Changes: 10000}); err != sendErr {
				t.Fatalf("send error = %v", err)
			}
		})
	}
}

func TestStartupConfigErrors(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	path := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("FACTORY_CONNECTOR_CONFIG", path)
	if err := run(t.Context(), slog.Default()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("startup with missing config returned %v", err)
	}
	for _, tc := range []struct{ name, contents, want string }{
		{"empty", "", "config: EOF"},
		{"multiple documents", "{}\n---\n{}\n", "expected a single YAML document"},
		{"missing coordinator", "{}", "coordinator key and apiKeyFile are required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.contents), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := run(t.Context(), slog.Default()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("startup returned %v, want %q", err, tc.want)
			}
		})
	}
}

func TestConfigWatcherAcrossMountReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	const original = "coordinator: {key: coordinator, apiKeyFile: /unused}\n"
	write := func(contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(original)
	env := map[string]string{
		"FACTORY_CONNECTOR_CONFIG": path, "FACTORY_CONNECTOR_DATABASE_URL": "unused",
		"FACTORY_CONNECTOR_ITSAPLAN_URL": "unused", "FACTORY_CONNECTOR_KAGENT_URL": "unused",
		"FACTORY_CONNECTOR_KAGENT_GRPC": "unused", "FACTORY_CONNECTOR_KAGENT_AUTHORITY": "unused",
	}
	cfg, err := config.Load(func(name string) string { return env[name] })
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var restarts int
		go cfg.WatchFile(ctx, time.Second, func() { restarts++ })
		synctest.Wait()
		check := func(want int) {
			t.Helper()
			time.Sleep(2 * time.Second)
			synctest.Wait()
			if restarts != want {
				t.Fatalf("restart requests = %d, want %d", restarts, want)
			}
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		check(0)
		write(original)
		check(0)
		write(original + "# updated\n")
		check(1)
		check(1)
	})
}
