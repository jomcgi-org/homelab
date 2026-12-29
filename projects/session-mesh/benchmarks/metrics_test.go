package main

import (
	"fmt"
	"math"
	"testing"
)

// The metrics of experiment.yaml in envoy-module. evaluation.ParseMetrics reads
// them from stdout, and each name must be there exactly one time.
const (
	warmFastPathMetric   = "warm_fast_path_p99_us"
	warmCookiePathMetric = "warm_cookie_path_p99_us"
)

// logMetrics prints the p99 of the two warm paths, after summarize.
func logMetrics(t testing.TB, bearer, cookie distribution) {
	t.Helper()
	for _, m := range []struct {
		name string
		d    distribution
	}{{warmFastPathMetric, bearer}, {warmCookiePathMetric, cookie}} {
		t.Log(metricLine(m.name, m.d))
	}
}

func metricLine(name string, d distribution) string {
	return fmt.Sprintf("METRIC %s=%.0f", name, math.Round(d.P99Ms*1000))
}
