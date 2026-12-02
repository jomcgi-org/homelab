package dispatch_test

import (
	"fmt"
	"testing"
	"time"
)

// TestTriageQueueAdmitsTopRankedReadyRuns bounds first admissions to the
// top ranked ready runs, counting only runs that pass every other check,
// including when the index is stale.
func TestTriageQueueAdmitsTopRankedReadyRuns(t *testing.T) {
	for _, stale := range []bool{false, true} {
		t.Run(fmt.Sprint("stale=", stale), func(t *testing.T) {
			v := newEnv(t)
			v.e.Release()
			v.cfg.Agents[0].Concurrency = 1
			v.cfg.TriageQueue = 1
			v.e = v.engine("triage-queue")
			v.queuedRun(1, 101, "HL-1", "", "")
			v.queuedRun(2, 102, "HL-2", "", v.clk.Now().AddDate(0, 0, 1).Format(time.DateOnly))
			v.queuedRun(3, 103, "HL-3", "", "")
			v.queuedRun(4, 104, "HL-4", "", "")
			v.dependency(104, 901, "HL-901", 2)
			refreshed := "now()"
			if stale {
				refreshed = "'2026-11-12T00:00:00Z'"
			}
			if _, err := v.st.DB.Exec(`INSERT INTO triage_index(issue_key,issue_id,title,status,description_sha256,rank,refreshed_at)
 VALUES ('HL-4',104,'t','Todo','h',1,` + refreshed + `),('HL-3',103,'t','Todo','h',2,` + refreshed + `),('HL-1',101,'t','Todo','h',3,` + refreshed + `),('HL-2',102,'t','Todo','h',4,` + refreshed + `)`); err != nil {
				t.Fatal(err)
			}
			v.claimed(1, 2, 3, 4)
			if _, err := v.st.DB.Exec(`UPDATE run SET created_at=$1 WHERE id=1`, v.clk.Now().AddDate(0, 0, -8)); err != nil {
				t.Fatal(err)
			}
			rest := []int64{1, 2, 3}
			var order []int64
			for len(rest) > 0 {
				next := v.admitted(rest...)
				// Blocked runs take no place; once the blocker is done, only
				// the top ranked ready run passes and the rest wait.
				if len(order) == 0 {
					v.held(4)
					if r := v.run(2); r.HoldReason != "Waiting for a place in the top 1 ready issues of the triage rank." {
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
			if fmt.Sprint(order) != want {
				t.Fatalf("order = %v, want %s", order, want)
			}
		})
	}
}

func TestUnindexedDueRunTakesFreeSlotBeforeIndexedRun(t *testing.T) {
	v := oneSlotEnv(t)
	v.queuedRun(1, 101, "HL-1", "", "")
	v.queuedRun(2, 102, "HL-2", "", v.clk.Now().AddDate(0, 0, 1).Format(time.DateOnly))
	if _, err := v.st.DB.Exec(`INSERT INTO triage_index(issue_key,issue_id,title,status,description_sha256,rank)
 VALUES ('HL-1',101,'t','Todo','h',1)`); err != nil {
		t.Fatal(err)
	}
	v.claimed(1, 2)
	if got := v.admitted(1, 2); got != 2 {
		t.Fatalf("first admission = %d, want unindexed due run 2", got)
	}
	if got := v.admitted(1); got != 1 {
		t.Fatalf("next admission = %d, want indexed run 1", got)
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
