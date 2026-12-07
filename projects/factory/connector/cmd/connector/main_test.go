package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/metrics"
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
