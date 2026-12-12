package metrics

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// The merge queue alert uses increase(), which cannot see the first
// increment of a series that did not exist before it. The needs-person
// removal series must exist at zero from startup.
func TestQueueRemovalNeedsPersonSeriesStartAtZero(t *testing.T) {
	m := New(prometheus.NewRegistry())
	for _, reason := range []string{"failed_checks", "merge_conflict", "invalid_merge_commit", "manual", "merged", "unread", "other"} {
		for _, action := range []string{"capped", "round_limit"} {
			if got := testutil.ToFloat64(m.QueueRemovals.WithLabelValues(reason, action)); got != 0 {
				t.Fatalf("%s/%s = %v, want 0", reason, action, got)
			}
		}
	}
	if got := testutil.CollectAndCount(m.QueueRemovals); got != 14 {
		t.Fatalf("QueueRemovals series at startup = %d, want 14", got)
	}
}

func TestActivationVerdicts(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := New(reg)
	m.ActivationVerdicts.WithLabelValues("partial").Inc()
	const expected = `# HELP factory_connector_activation_verdicts_total Recognized verdicts on activation turns completed without a pull request.
# TYPE factory_connector_activation_verdicts_total counter
factory_connector_activation_verdicts_total{verdict="partial"} 1
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(expected), "factory_connector_activation_verdicts_total"); err != nil {
		t.Fatal(err)
	}
}

func TestAcceptedSendBaselinesAfterRestart(t *testing.T) {
	const family = "factory_connector_sends_total"
	const baseline = `# HELP factory_connector_sends_total kagent sends by kind (initial, continuation) and outcome (accepted, ambiguous, not_accepted, not_found, reissued).
# TYPE factory_connector_sends_total counter
factory_connector_sends_total{kind="initial",outcome="accepted"} 0
factory_connector_sends_total{kind="continuation",outcome="accepted"} 0
`
	old := New(prometheus.NewRegistry())
	old.Sends.WithLabelValues("initial", "accepted").Inc()
	old.Sends.WithLabelValues("initial", "ambiguous").Inc()

	for _, tc := range []struct {
		name string
		reg  *prometheus.Registry
	}{
		{"unregistered", nil},
		{"registered", prometheus.NewPedanticRegistry()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			if tc.reg == nil {
				fresh := New(nil)
				err = testutil.CollectAndCompare(fresh.Sends, strings.NewReader(baseline), family)
			} else {
				New(tc.reg)
				err = testutil.GatherAndCompare(tc.reg, strings.NewReader(baseline), family)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := testutil.ToFloat64(old.Sends.WithLabelValues("initial", "accepted")); got != 1 {
				t.Fatalf("previous instance accepted sends = %v, want 1", got)
			}
		})
	}
}
