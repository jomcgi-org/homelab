package metrics

import (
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
	if n, err := testutil.GatherAndCount(reg, "factory_connector_activation_verdicts_total"); err != nil || n != 1 {
		t.Fatalf("registered verdict series = %d, %v", n, err)
	}
}
