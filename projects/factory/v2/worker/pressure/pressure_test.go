package pressure

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestEvaluate(t *testing.T) {
	for _, tc := range []struct {
		name  string
		nodes []NodeSample
		quota float64
		want  Level
	}{
		{"at limits", []NodeSample{{"a", .85, false}}, .80, LevelNormal},
		{"one node", []NodeSample{{"a", .92, false}}, .80, LevelShedElastic},
		{"duplicate node", []NodeSample{{"a", .86, false}, {"a", .87, false}}, 0, LevelShedElastic},
		{"two nodes", []NodeSample{{"a", .86, false}, {"b", .87, false}}, 0, LevelShedDelivery},
		{"severe RAM", []NodeSample{{"a", .921, false}}, .81, LevelShedDelivery},
		{"disk", []NodeSample{{"a", 0, true}}, 0, LevelShedDelivery},
		{"quota", nil, .90, LevelShedElastic},
		{"severe quota", nil, .901, LevelShedDelivery},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Evaluate(Input{Nodes: tc.nodes, Buckets: []BucketSample{{"b", tc.quota}}})
			if got.Level != tc.want || got.Degraded || got.Level.ShedsElastic() != (tc.want != LevelNormal) || got.Level.ShedsDelivery() != (tc.want == LevelShedDelivery) {
				t.Fatal(got)
			}
		})
	}
	if got := Evaluate(Input{Nodes: []NodeSample{{"a", .7, false}}, Thresholds: &Thresholds{.6, .65, .8, .9}}); got.Level.Severity() != 2 {
		t.Fatal(got)
	}
}

func TestPrometheus(t *testing.T) {
	for _, tc := range []struct {
		level, degraded string
		want            Snapshot
		fail            bool
	}{
		{"0", "0", Snapshot{LevelNormal, false}, false},
		{"1", "0", Snapshot{LevelShedElastic, false}, false},
		{"2", "1", Snapshot{LevelShedDelivery, true}, false},
		{"NaN", "0", Snapshot{LevelNormal, true}, true},
		{"error", "", Snapshot{LevelNormal, true}, true},
		{"empty", "", Snapshot{LevelNormal, true}, true},
	} {
		t.Run(tc.level, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/query" || r.URL.Query().Get("query") != `{__name__=~"cluster_pressure_level|cluster_pressure_degraded"}` {
					t.Error(r.URL)
				}
				switch tc.level {
				case "error":
					w.WriteHeader(503)
				case "empty":
					fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[]}}`)
				default:
					fmt.Fprintf(w, `{"status":"success","data":{"resultType":"vector","result":[
						{"metric":{"__name__":"cluster_pressure_degraded"},"value":[0,"%s"]},
						{"metric":{"__name__":"cluster_pressure_level"},"value":[0,"%s"]}]}}`, tc.degraded, tc.level)
				}
			}))
			defer srv.Close()
			got, err := (PrometheusProvider{URL: srv.URL}).Read(t.Context())
			if got != tc.want || (err != nil) != tc.fail {
				t.Fatal(got, err)
			}
		})
	}
}

// Run the production rules at each Go threshold and the next representable
// fraction above it. Unit capacities avoid rounding a ratio across a boundary.
func TestPromQLMatchesEvaluate(t *testing.T) {
	tool := os.Getenv("PROMTOOL")
	if tool == "" {
		var err error
		if tool, err = exec.LookPath("promtool"); err != nil {
			t.Skip("Bazel supplies promtool")
		}
	}
	if !filepath.IsAbs(tool) && os.Getenv("TEST_SRCDIR") != "" {
		tool = filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), tool)
	}
	rules, err := filepath.Abs("../../../../home-cluster/platform/prometheus/resources/rules/home-cluster/cluster-pressure.yml")
	if err != nil {
		t.Fatal(err)
	}
	var suite strings.Builder
	fmt.Fprintf(&suite, "rule_files: [%q]\nevaluation_interval: 1m\ntests:\n", rules)
	check := func(a, b, quota float64, disk int) {
		want := Evaluate(Input{
			Nodes:   []NodeSample{{"a", a, disk == 1}, {"b", b, false}},
			Buckets: []BucketSample{{"cache", quota}},
		})
		fmt.Fprintf(&suite, `- name: "RAM %g %g quota %g disk %d"
  interval: 1m
  input_series:
    - {series: 'node_memory_working_set_bytes{job="kubelet-resource",node="a"}', values: '%[1]g'}
    - {series: 'node_memory_working_set_bytes{job="kubelet-resource",node="b"}', values: '%[2]g'}
    - {series: 'machine_memory_bytes{job="kubelet-cadvisor",node="a"}', values: '1'}
    - {series: 'machine_memory_bytes{job="kubelet-cadvisor",node="b"}', values: '1'}
    - {series: 'garage_bucket_usage{job="garage-bootstrap",bucket="cache"}', values: '%[3]g'}
    - {series: 'garage_bucket_quota{job="garage-bootstrap",bucket="cache"}', values: '1'}
    - {series: 'push_time_seconds{job="garage-bootstrap"}', values: '0'}
    - {series: 'kube_node_status_condition{job="kube-state-metrics",node="a",condition="DiskPressure",status="true"}', values: '%[4]d'}
  promql_expr_test:
    - expr: cluster_pressure_level
      eval_time: 0m
      exp_samples: [{labels: cluster_pressure_level, value: %[5]d}]
`, a, b, quota, disk, want.Level.Severity())
	}
	thresholds := defaultThresholds()
	for _, v := range []float64{thresholds.RAM, thresholds.SevereRAM} {
		check(v, 0, 0, 0)
		check(math.Nextafter(v, 1), 0, 0, 0)
	}
	for _, v := range []float64{thresholds.Quota, thresholds.SevereQuota} {
		check(0, 0, v, 0)
		check(0, 0, math.Nextafter(v, 1), 0)
	}
	hot := math.Nextafter(thresholds.RAM, 1)
	check(hot, thresholds.RAM, 0, 0)
	check(hot, hot, 0, 0)
	check(0, 0, 0, 1)
	file := filepath.Join(t.TempDir(), "parity.yml")
	if err := os.WriteFile(file, []byte(suite.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(tool, "test", "rules", file).CombinedOutput(); err != nil {
		t.Fatalf("promtool: %v: %s", err, output)
	}
}
