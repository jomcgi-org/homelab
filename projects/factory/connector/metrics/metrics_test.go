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
