package dispatch

import (
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/acceptance"
	"github.com/jomcgi/homelab/projects/factory/connector/planner"
)

func TestScheduledGoalReasons(t *testing.T) {
	for _, id := range []string{"PLANNER-1", "TRIAGE-1"} {
		checks := []acceptance.Criterion{{ID: id}}
		if got := scheduledGoalReason(checks, id, 1); !strings.Contains(got, id+" not_met") {
			t.Fatal(got)
		}
		reasons := map[planner.RejectionReason]int{
			planner.RejectInvalidFingerprint: 2,
			planner.RejectMissingFields:      1,
		}
		want := id + " not_met: 3 rejected result entries (invalid_fingerprint=2, missing_fields=1)"
		if got := scheduledGoalReason(checks, id, 3, reasons); got != want {
			t.Fatalf("scheduledGoalReason = %q, want %q", got, want)
		}
		if got := scheduledGoalReason(checks, id, 0, reasons); got != "" {
			t.Fatal(got)
		}
		if got := scheduledGoalReason(nil, id, 1, reasons); got != "" {
			t.Fatal(got)
		}
	}
}
