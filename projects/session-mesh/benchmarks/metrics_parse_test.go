package main

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var metricPattern = regexp.MustCompile(`(?:^|\s)METRIC ([a-z][a-z0-9_]{0,63})=(\S+)\s*$`)

// parseMetrics has the rules of the evaluator that runs experiment.yaml, so keep
// it equal to evaluation.ParseMetrics there. Each wanted metric is there exactly
// one time, at the end of a line, with a finite value.
func parseMetrics(output []byte, want []string) (map[string]float64, error) {
	wanted := make(map[string]bool, len(want))
	for _, name := range want {
		wanted[name] = true
	}
	got := make(map[string]float64, len(want))
	for line := range bytes.Lines(output) {
		m := metricPattern.FindSubmatch(line)
		if m == nil || !wanted[string(m[1])] {
			continue
		}
		name := string(m[1])
		if _, twice := got[name]; twice {
			return nil, fmt.Errorf("the benchmark printed metric %s more than one time", name)
		}
		value, err := strconv.ParseFloat(string(m[2]), 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
			return nil, fmt.Errorf("metric %s has the bad value %q", name, m[2])
		}
		got[name] = value
	}
	for _, name := range want {
		if _, ok := got[name]; !ok {
			return nil, fmt.Errorf("the benchmark did not print metric %s", name)
		}
	}
	return got, nil
}

func TestParseMetricsRejectsBadOutput(t *testing.T) {
	want := []string{"p99_us", "cut_ms"}
	good := "noise\n    loopback_test.go:12: METRIC p99_us=142.8\nMETRIC cut_ms=3e1\nMETRIC other=1\nMETRIC other=2\n"
	got, err := parseMetrics([]byte(good), want)
	if err != nil || got["p99_us"] != 142.8 || got["cut_ms"] != 30 || len(got) != 2 {
		t.Fatalf("got %v, err = %v", got, err)
	}
	for name, out := range map[string]string{
		"missing":       "METRIC p99_us=1\n",
		"repeated":      good + "METRIC p99_us=1\n",
		"not finite":    "METRIC p99_us=NaN\nMETRIC cut_ms=1\n",
		"no number":     "METRIC p99_us=fast\nMETRIC cut_ms=1\n",
		"text after it": strings.Replace(good, "142.8", "142.8 us", 1),
		"empty":         "",
	} {
		if got, err := parseMetrics([]byte(out), want); err == nil {
			t.Errorf("%s: got %v, want an error", name, got)
		}
	}
}

// TestEvaluatorReadsMetrics reads what a verbose test prints, with the rules of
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
	got, err := parseMetrics(out.Bytes(), []string{warmFastPathMetric, warmCookiePathMetric})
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
	got, err := parseMetrics(out, []string{warmFastPathMetric, warmCookiePathMetric})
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
