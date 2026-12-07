package dispatch

import (
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/acceptance"
)

func TestScheduledGoalReasons(t *testing.T) {
	for _, id := range []string{"PLANNER-1", "TRIAGE-1"} {
		checks := []acceptance.Criterion{{ID: id}}
		if got := scheduledGoalReason(checks, id, 1); !strings.Contains(got, id+" not_met") {
			t.Fatal(got)
		}
		if got := scheduledGoalReason(checks, id, 0); got != "" {
			t.Fatal(got)
		}
		if got := scheduledGoalReason(nil, id, 1); got != "" {
			t.Fatal(got)
		}
	}
}
