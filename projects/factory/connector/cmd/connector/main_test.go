package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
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
