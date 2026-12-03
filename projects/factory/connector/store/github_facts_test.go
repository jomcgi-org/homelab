package store_test

import (
	"context"
	"testing"
	"time"
)

// Webhook facts make the named owned PRs due for a poll, move the
// connector's checkpoint, and replay nothing once consumed (HOME-1096).
func TestGitHubFactsWakeOwnedPRs(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	head5, head6, group := "5555555555555555555555555555555555555555", "6666666666666666666666666666666666666666", "9999999999999999999999999999999999999999"
	_, err := st.DB.Exec(`
	INSERT INTO repo_binding(name,owner,repo,base_branch,itsaplan_project,kagent_namespace,kagent_agent,branch_prefix,max_engineering_retries)
	VALUES ('b','org','repo','main','HOME','ns','coder','factory/',1);
	INSERT INTO work_item(id,binding_name,issue_id,issue_key,branch,agent_key,kagent_namespace,kagent_agent)
	SELECT i,'b',i,'HOME-'||i,'branch'||i,'coder','ns','coder' FROM generate_series(1,4) i;`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.DB.Exec(`INSERT INTO pull_request(work_item_id,number,node_id,head_sha,state,polled_at,human_gate_polled_at,merge_group_sha) VALUES
		(1,5,'pr5',$1,'open',now(),now(),NULL),
		(2,6,'pr6',$2,'open',now(),NULL,NULL),
		(3,7,'pr7','7777777777777777777777777777777777777777','open',now(),now(),$3),
		(4,8,'pr8','8888888888888888888888888888888888888888','open',now(),now(),NULL);`, head5, head6, group)
	if err != nil {
		t.Fatal(err)
	}
	fact := func(kind, key, data string) {
		t.Helper()
		_, err := st.DB.Exec(`INSERT INTO github_fact(repository,kind,object_key,source_version,fact,refresh,change_version)
			VALUES (1,$1,$2,1,$3,false,nextval('github_change'))`, kind, key, data)
		if err != nil {
			t.Fatal(err)
		}
	}
	fact("pull_request_review", `[5,"`+head5+`",1]`, `{"state":"approved"}`)
	fact("check_run", `["`+head6+`",2]`, `{"status":"completed","app":1}`)
	fact("merge_group", `["`+group+`"]`, `{"action":"checks_requested"}`)
	fact("push", `["refs/heads/main"]`, `{"head":"x"}`)

	now := time.Now()
	const poll, gap = 2 * time.Minute, 15 * time.Second
	// A PR polled just now becomes due gap after that poll, not at once.
	due := now.Add(-poll).Add(gap)
	w, err := st.WakeFromGitHubFacts(ctx, now, poll, gap, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if w.Facts != 4 || w.PRs != 3 || w.More() || len(w.Received) != 4 {
		t.Fatalf("woken = %+v", w)
	}
	rows, err := st.DB.Query(`SELECT number, polled_at <= $1, human_gate_polled_at IS NULL OR human_gate_polled_at <= $1 FROM pull_request ORDER BY number`, due)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int]bool{5: true, 6: true, 7: true, 8: false}
	for rows.Next() {
		var n int
		var polled, gate bool
		if err := rows.Scan(&n, &polled, &gate); err != nil {
			t.Fatal(err)
		}
		if polled != want[n] || gate != want[n] {
			t.Errorf("PR %d due = %v/%v, want %v", n, polled, gate, want[n])
		}
	}
	rows.Close()
	var cp int64
	if err := st.DB.QueryRow(`SELECT change_version FROM github_consumer_checkpoint WHERE consumer='connector'`).Scan(&cp); err != nil || cp != w.Last {
		t.Fatalf("checkpoint %d, want %d (%v)", cp, w.Last, err)
	}
	before := map[int]time.Time{}
	prs, _ := st.DB.Query(`SELECT number, polled_at FROM pull_request`)
	for prs.Next() {
		var n int
		var at time.Time
		_ = prs.Scan(&n, &at)
		before[n] = at
	}
	prs.Close()
	// A second fact about a moved PR does not move it again.
	fact("status", `["`+head5+`","lint","bot"]`, `{"state":"success"}`)
	if w, err := st.WakeFromGitHubFacts(ctx, now, poll, gap, 1000); err != nil || w.Facts != 1 || w.PRs != 0 {
		t.Fatalf("a moved PR moved again: %+v %v", w, err)
	}
	var at5 time.Time
	if err := st.DB.QueryRow(`SELECT polled_at FROM pull_request WHERE number = 5`).Scan(&at5); err != nil || !at5.Equal(before[5]) {
		t.Fatalf("PR 5 polled_at %v, want %v (%v)", at5, before[5], err)
	}
	if err := st.DB.QueryRow(`SELECT change_version FROM github_consumer_checkpoint WHERE consumer='connector'`).Scan(&w.Last); err != nil {
		t.Fatal(err)
	}
	again, err := st.WakeFromGitHubFacts(ctx, now, poll, gap, 1000)
	if err != nil || again.Facts != 0 || again.PRs != 0 {
		t.Fatalf("a consumed fact replayed: %+v %v", again, err)
	}
	// A full batch reports that more may wait.
	fact("status", `["`+head5+`","ci","bot"]`, `{"state":"success"}`)
	fact("status", `["`+head6+`","ci","bot"]`, `{"state":"success"}`)
	if w, err := st.WakeFromGitHubFacts(ctx, now, poll, gap, 1); err != nil || w.Facts != 1 || !w.More() {
		t.Fatalf("batch of 1 = %+v %v", w, err)
	}
}
