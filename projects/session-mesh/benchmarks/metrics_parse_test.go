package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

// TestEvaluatorReadsMetrics reads what a verbose test prints, with the parser of
// the evaluator.
func TestEvaluatorReadsMetrics(t *testing.T) {
	bearer, cookie := distribution{}, distribution{}
	for us := range int64(200) {
		bearer.RawUS = append(bearer.RawUS, us+1)
		cookie.RawUS = append(cookie.RawUS, us+301)
	}
	bearer.summarize()
	cookie.summarize()

	var out bytes.Buffer
	for _, line := range []string{
		"    loopback_test.go:1: LATENCY D: Slice 2, cached bearer        p50=0.100 p95=0.190 p99=0.198 ms",
		"    metrics_test.go:1: " + metricLine(warmFastPathMetric, bearer),
		"    metrics_test.go:1: " + metricLine(warmCookiePathMetric, cookie),
	} {
		fmt.Fprintln(&out, line)
	}
	got, err := evaluation.ParseMetrics(out.Bytes(), []string{warmFastPathMetric, warmCookiePathMetric})
	if err != nil {
		t.Fatal(err)
	}
	if got[warmFastPathMetric] != 198 || got[warmCookiePathMetric] != 498 {
		t.Fatalf("metrics = %v", got)
	}
}

// TestVerboseLogIsParsable checks the real prefix that go test gives to a line.
func TestVerboseLogIsParsable(t *testing.T) {
	out, err := exec.Command(os.Args[0], "-test.v", "-test.run=^TestLogMetricsHelper$").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	got, err := evaluation.ParseMetrics(out, []string{warmFastPathMetric, warmCookiePathMetric})
	if err != nil || got[warmFastPathMetric] != 7 || got[warmCookiePathMetric] != 9 {
		t.Fatalf("metrics = %v, err = %v, output:\n%s", got, err, out)
	}
}

func TestLogMetricsHelper(t *testing.T) {
	if !testing.Verbose() {
		t.Skip("TestVerboseLogIsParsable runs it")
	}
	logMetrics(t, distribution{P99Ms: 0.007}, distribution{P99Ms: 0.009})
}
