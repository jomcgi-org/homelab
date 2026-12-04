package dispatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
	"github.com/jomcgi/homelab/projects/factory/connector/planner"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

func TestConcurrentTriageRunsShareOrderingBudgetWithinEachRun(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.DB.Close()
	writer, err := st.TryAcquireWriter(ctx, "triage")
	if err != nil || writer == nil {
		t.Fatalf("writer: %v", err)
	}
	defer writer.Release()
	_, err = st.DB.Exec(`INSERT INTO planner_schedule(name,namespace,ceiling,min_interval,cooldown,per_run)
 VALUES ('triage','homelab:factory','backlog','1h','1h',1);
 INSERT INTO planner_run(run_id,schedule,finished_at) VALUES ('one','triage',now()),('two','triage',now())`)
	if err != nil {
		t.Fatal(err)
	}
	targets := map[string]json.RawMessage{}
	var actions []planner.Action
	for i := range 12 {
		key := fmt.Sprintf("HOME-%d", i+1)
		targets[key] = json.RawMessage(`{"priority":"low"}`)
		a := planner.Action{Target: key, Op: "set_priority", Reason: "r", Args: json.RawMessage(`{"priority":"high"}`)}
		if i%2 == 1 {
			a.Op = "move"
			a.Args = json.RawMessage(`{"position":2}`)
		}
		actions = append(actions, a)
		for _, op := range []string{"cancel", "delegate", "split"} {
			actions = append(actions, planner.Action{Op: op, Target: key, Reason: "r", Args: json.RawMessage(`{}`)})
		}
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, run := range []string{"one", "two"} {
		go func() {
			<-start
			results <- writer.Tx(ctx, func(tx *sql.Tx) error {
				_, err := recordTriageActions(ctx, tx, run, actions, []string{"move", "set_priority", "split", "delegate", "cancel"}, triageSnapshot{}, targets, time.Now())
				return err
			})
		}()
	}
	close(start)
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	for _, run := range []string{"one", "two"} {
		for group, limit := range map[string]int{"ordering": 10, "split": 2, "delegate": 4, "cancel": 3} {
			var pending, limited int
			err := st.DB.QueryRow(`SELECT count(*) FILTER(WHERE result='pending'),count(*) FILTER(WHERE result='refused' AND failed_check='run_limit')
 FROM triage_action WHERE run_id=$1 AND CASE WHEN op IN ('move','set_priority') THEN 'ordering' ELSE op END=$2`, run, group).Scan(&pending, &limited)
			if err != nil || pending != limit || limited != 12-limit {
				t.Errorf("%s/%s: %d pending, %d limited: %v", run, group, pending, limited, err)
			}
		}
	}
}

func TestLegacyHomePrioritySchedule(t *testing.T) {
	e := Engine{cfg: Config{PlannerSchedules: []planner.Schedule{{}}}}
	s := &e.cfg.PlannerSchedules[0]
	s.Name, s.Namespace = "triage", "homelab:factory"
	s.Actions = []string{"set_priority", "move"}
	s.ApplyActions = nil
	if got := e.scheduleApplyActions("triage"); len(got) != 1 || got[0] != "set_priority" {
		t.Fatalf("legacy writes: %v", got)
	}
	s.ApplyActions = []string{}
	if len(e.scheduleApplyActions("triage")) != 0 {
		t.Fatal("empty list enabled writes")
	}
	s.ApplyActions = nil
	s.Actions = []string{"move"}
	if len(e.scheduleApplyActions("triage")) != 0 {
		t.Fatal("removed priority enabled writes")
	}
}
