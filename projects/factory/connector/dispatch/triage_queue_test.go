package dispatch_test

import (
	"fmt"
	"testing"
)

// TestTriageQueueAdmitsTopRankedReadyRuns bounds first admissions to the
// top ranked ready runs, counting only runs that pass every other check,
// and falls back to the HOME-822 order when the index is stale.
func TestTriageQueueAdmitsTopRankedReadyRuns(t *testing.T) {
	for _, stale := range []bool{false, true} {
		t.Run(fmt.Sprint("stale=", stale), func(t *testing.T) {
			v := newEnv(t)
			v.e.Release()
			v.cfg.Agents[0].Concurrency = 1
			v.cfg.TriageQueue = 1
			v.e = v.engine("triage-queue")
			v.queuedRun(1, 101, "HL-1", "", "")
			v.queuedRun(2, 102, "HL-2", "", "")
			v.queuedRun(3, 103, "HL-3", "", "")
			refreshed := "now()"
			if stale {
				refreshed = "'2026-11-12T00:00:00Z'"
			}
			if _, err := v.st.DB.Exec(`INSERT INTO triage_index(issue_key,issue_id,title,status,description_sha256,rank,refreshed_at)
 VALUES ('HL-3',103,'t','Todo','h',1,` + refreshed + `),('HL-1',101,'t','Todo','h',2,` + refreshed + `),('HL-2',102,'t','Todo','h',3,` + refreshed + `)`); err != nil {
				t.Fatal(err)
			}
			v.claimed(1, 2, 3)
			rest := []int64{1, 2, 3}
			var order []int64
			for len(rest) > 0 {
				next := v.admitted(rest...)
				// Blocked runs take no place; once the blocker is done, only
				// the top ranked ready run passes and the rest wait.
				if len(order) == 0 {
					if r := v.run(2); stale == (r.HoldReason == "Waiting for a place in the top 1 ready issues of the triage rank.") {
						t.Fatalf("run 2 hold = %q", r.HoldReason)
					}
				}
				order = append(order, next)
				var left []int64
				for _, id := range rest {
					if id != next {
						left = append(left, id)
					}
				}
				rest = left
			}
			want := "[3 1 2]"
			if stale {
				want = "[1 2 3]"
			}
			if fmt.Sprint(order) != want {
				t.Fatalf("order = %v, want %s", order, want)
			}
		})
	}
}

// TestAdmissionWaitsForStartDate holds a run whose issue starts later.
func TestAdmissionWaitsForStartDate(t *testing.T) {
	v := newEnv(t)
	v.its.add(1, "coder", 101, "HL-1", "Deferred work.")
	v.its.mu.Lock()
	v.its.issues[101].StartDate = "2026-11-20"
	v.its.mu.Unlock()
	for range 3 {
		v.tick(v.e)
	}
	if r := v.run(1); r.HoldReason != "Waiting for the issue's start date, 2026-11-20." {
		t.Fatalf("hold = %q", r.HoldReason)
	}
}
