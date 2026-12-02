package main

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

// A failed pass counts but keeps the last success, so the age that
// FactoryReaperFailing reads grows while a loop keeps failing.
func TestReaperPassHealthKeepsTheLastSuccess(t *testing.T) {
	start := time.Unix(1_000, 0)
	h := newPassHealth(start)
	for _, loop := range reaperLoops {
		if got := testutil.ToFloat64(h.last.WithLabelValues(loop)); got != 1_000 {
			t.Fatalf("%s last success before any pass = %v, want the process start", loop, got)
		}
	}
	h.observe("scan", "ok", time.Unix(2_000, 0))
	h.observe("scan", "error", time.Unix(3_000, 0))
	h.observe("scan", "standby", time.Unix(3_100, 0))
	h.observe("census", "error", time.Unix(3_200, 0))
	for _, c := range []struct {
		loop string
		want float64
	}{{"scan", 2_000}, {"census", 1_000}} {
		if got := testutil.ToFloat64(h.last.WithLabelValues(c.loop)); got != c.want {
			t.Fatalf("%s last success = %v, want %v", c.loop, got, c.want)
		}
	}
	for _, c := range []struct {
		loop, result string
		want         float64
	}{{"scan", "ok", 1}, {"scan", "error", 1}, {"scan", "standby", 1}, {"scan", "waiting", 0}, {"census", "error", 1}, {"census", "ok", 0}} {
		if got := testutil.ToFloat64(h.passes.WithLabelValues(c.loop, c.result)); got != c.want {
			t.Fatalf("passes{%s,%s} = %v, want %v", c.loop, c.result, got, c.want)
		}
	}
}
