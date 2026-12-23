package migrations_test

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
)

// ownerDB opens a new migrated database as its owner.
func ownerDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// TestStoryboardDeliveryPrivileges checks what the publisher login reads of a
// delivery: a revert only for a HOME issue that is not withheld, and no table
// behind the view.
func TestStoryboardDeliveryPrivileges(t *testing.T) {
	db := ownerDB(t)
	_, err := db.Exec(`
		INSERT INTO repo_binding (name, owner, repo, base_branch, itsaplan_project,
			kagent_namespace, kagent_agent, branch_prefix, max_engineering_retries)
		VALUES ('homelab', 'org', 'homelab', 'main', 'HOME', 'factory', 'coder', 'factory/', 2);
		INSERT INTO work_item (binding_name, issue_id, issue_key, branch, agent_key,
			kagent_namespace, kagent_agent)
		VALUES ('homelab', 213, 'HOME-213', 'factory/HOME-213', 'coder', 'factory', 'coder')`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
        INSERT INTO work_item (binding_name, issue_id, issue_key, branch, agent_key, kagent_namespace, kagent_agent)
        VALUES ('homelab', 214, 'HOME-214', 'factory/HOME-214', 'coder', 'factory', 'coder');
        INSERT INTO pull_request (work_item_id, number, node_id, head_sha, state, merged_at)
        SELECT id, issue_id, issue_key, 'head', 'merged', now() FROM work_item WHERE issue_id IN (213,214);
        INSERT INTO work_item (binding_name, issue_id, issue_key, branch, agent_key, kagent_namespace, kagent_agent)
        SELECT 'homelab', n, k, k, 'coder', 'factory', 'coder'
        FROM (VALUES (215,'HUB-215'), (216,'INTSEC-216'), (217,'HOME-217')) AS hidden(n,k);
        INSERT INTO pull_request (work_item_id, number, node_id, head_sha, state, merged_at)
        SELECT id, issue_id, issue_key, 'head', 'merged', now() FROM work_item WHERE issue_id BETWEEN 215 AND 217;
        INSERT INTO factory_private.issue_withheld (issue_key, issue_id, withheld)
        SELECT issue_key, issue_id, issue_id=217 FROM work_item WHERE issue_id BETWEEN 213 AND 217;
        UPDATE delivery_outcome SET reverted_at = merged_at + interval '1 hour' WHERE number BETWEEN 215 AND 217;
        UPDATE delivery_outcome SET reverted_at = merged_at + interval '3 hours' WHERE number = 213`)
	if err != nil {
		t.Fatal(err)
	}
	reader := pgtest.AsRole(t, db, "factory_storyboard")
	var matched int
	if err := reader.QueryRow(`SELECT count(*) FROM public.storyboard_delivery
		WHERE issue_id BETWEEN 215 AND 217 AND reverted_at IS NULL`).Scan(&matched); err != nil || matched != 3 {
		t.Fatalf("withheld outcomes masked = %d, error = %v", matched, err)
	}
	if err := reader.QueryRow(`SELECT count(*) FROM public.storyboard_delivery
        WHERE (issue_id = 213 AND reverted_at = merged_at + interval '3 hours')
           OR (issue_id = 214 AND reverted_at IS NULL AND merged_at IS NOT NULL)`).Scan(&matched); err != nil || matched != 2 {
		t.Fatalf("matching delivery outcomes = %d, error = %v", matched, err)
	}
	var project, issue string
	if err := reader.QueryRow(`SELECT itsaplan_project, issue_key FROM public.storyboard_delivery
		WHERE issue_id = 213`).Scan(&project, &issue); err != nil {
		t.Fatal(err)
	}
	if project != "HOME" || issue != "HOME-213" {
		t.Fatalf("unexpected projection: %q %q", project, issue)
	}
	for _, query := range []string{
		"SELECT prompt FROM public.run",
		"SELECT state FROM public.task_transcript",
		"SELECT * FROM public.work_item",
		"UPDATE public.work_item SET review_rounds = 1 WHERE issue_id = 213",
		"DELETE FROM public.run",
	} {
		_, err := reader.Exec(query)
		var state interface{ SQLState() string }
		if !errors.As(err, &state) || state.SQLState() != "42501" {
			t.Errorf("%s: got %v, want insufficient_privilege (42501)", query, err)
		}
	}
}

// storyboardJournal encodes a journal as factory v1 stored it.
func storyboardJournal(t *testing.T, events ...map[string]string) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"events": events, "historyEvents": len(events)})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func storyboardContent(id, delta string) map[string]string {
	return map[string]string{"type": "TEXT_MESSAGE_CONTENT", "messageId": id, "delta": delta}
}

func storyboardRow(project string, issue int64, session, task, finished string, attempt, first int, text string) string {
	return fmt.Sprintf("%s %d %s %s %s %d %d %q", project, issue, session, task, finished, attempt, first, text)
}

// storyboardMessages reads the view as the publisher login, in the
// publisher's order.
func storyboardMessages(t *testing.T, reader *sql.DB) []string {
	t.Helper()
	rows, err := reader.Query(`SELECT itsaplan_project, issue_id, session_id, task_id,
			finished_at, journal_attempt, first_event, text
		FROM public.storyboard_prose_messages
		ORDER BY session_id, finished_at, task_id, journal_attempt, first_event`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var project, session, task, text string
		var issue int64
		var attempt, first int
		var finished time.Time
		if err := rows.Scan(&project, &issue, &session, &task, &finished, &attempt, &first, &text); err != nil {
			t.Fatal(err)
		}
		out = append(out, storyboardRow(project, issue, session, task,
			finished.UTC().Format(time.RFC3339), attempt, first, text))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestStoryboardMessages checks which journal text the publisher login can
// read: assistant messages of completed tasks that the HOME binding's own
// agent ran, and nothing from another project or the security agent.
func TestStoryboardMessages(t *testing.T) {
	db := ownerDB(t)
	if _, err := db.Exec(`
		INSERT INTO repo_binding (name, owner, repo, base_branch, itsaplan_project,
			kagent_namespace, kagent_agent, branch_prefix, max_engineering_retries)
		VALUES ('homelab', 'org', 'homelab', 'main', 'HOME', 'factory-r-homelab', 'homelab-codex', 'factory/', 2),
			('private', 'org', 'private', 'main', 'PRIV', 'factory-r-homelab', 'homelab-codex', 'factory/', 2);
		INSERT INTO work_item (binding_name, issue_id, issue_key, branch, agent_key,
			kagent_namespace, kagent_agent, session_id)
		VALUES ('homelab', 213, 'HOME-213', 'factory/HOME-213', 'homelab-codex', 'factory-r-homelab', 'homelab-codex', 'session'),
			('private', 300, 'PRIV-300', 'factory/PRIV-300', 'homelab-codex', 'factory-r-homelab', 'homelab-codex', 'session');
		INSERT INTO run (id, agent_key, work_item_id, trigger, prompt, system_prompt, attempt, state)
		SELECT CASE issue_id WHEN 213 THEN 414 ELSE 415 END, 'homelab-codex', id, 'initial', '', '', 1, 'closed'
		FROM work_item;
		INSERT INTO delivery_attempt (run_id, seq, run_attempt, work_item_epoch, decision_id, kind,
			message_id, kagent_namespace, kagent_agent, context_id, task_id, state, writer_epoch,
			kagent_outcome, finished_at)
		SELECT run, n, 1, 1, 'decision-' || run || '-' || n, 'initial', 'message-' || run || '-' || n, namespace, agent, session,
			task, state, 1, outcome, finished::timestamptz
		FROM (VALUES
			(414, 1, 'factory-r-homelab', 'homelab-codex', 'session', 'finished', 'completed', 'TASK_STATE_COMPLETED', '2026-11-02T12:00:00Z'),
			-- A later attempt for the same task must not repeat its text.
			(414, 2, 'factory-r-homelab', 'homelab-codex', 'session', 'finished', 'completed', 'TASK_STATE_COMPLETED', '2026-11-02T13:00:00Z'),
			(414, 3, 'factory-r-homelab', 'homelab-codex', 'session', 'waiting', 'completed', 'TASK_STATE_INPUT_REQUIRED', '2026-11-02T12:00:00Z'),
			(414, 4, 'factory-r-homelab', 'homelab-codex', 'old', 'stale', 'completed', 'TASK_STATE_COMPLETED', '2026-11-02T10:00:00Z'),
			(414, 5, 'factory-r-homelab', 'homelab-codex', 'session', 'running', 'accepted', NULL, NULL),
			(414, 6, 'factory-r-homelab', 'homelab-codex', 'session', 'legacy', 'completed', NULL, '2026-11-02T12:00:00Z'),
			-- The security agent (HOME-235) and another agent in the binding's namespace.
			(414, 7, 'factory-intsec', 'audit', 'session', 'audit', 'completed', 'TASK_STATE_COMPLETED', '2026-11-02T12:00:00Z'),
			(414, 8, 'factory-r-homelab', 'homelab-other', 'session', 'other', 'completed', 'TASK_STATE_COMPLETED', '2026-11-02T12:00:00Z'),
			-- A private project's task with the same session and task IDs.
			(415, 1, 'factory-r-homelab', 'homelab-codex', 'session', 'finished', 'completed', 'TASK_STATE_COMPLETED', '2026-11-02T12:00:00Z')
		) AS cases(run, n, namespace, agent, session, task, state, outcome, finished)`); err != nil {
		t.Fatal(err)
	}
	reader := pgtest.AsRole(t, db, "factory_storyboard")
	if got := storyboardMessages(t, reader); len(got) != 0 {
		t.Fatalf("messages without journals: %v", got)
	}
	// A completed prose segment must match the cursor for this task.
	artifactMessage := func(id string) string {
		return fmt.Sprintf("artifact/%x", sha256.Sum256([]byte("finished\x00"+id)))
	}
	finished, err := json.Marshal(map[string]any{
		"artifactText": true,
		"artifacts": []map[string]any{
			{"id": "prose", "closed": true},
			{"id": "still-open", "closed": false},
		},
		"events": []map[string]string{
			{"type": "TEXT_MESSAGE_START", "messageId": "m1", "role": "assistant"},
			storyboardContent("m1", "Coded "),
			storyboardContent(artifactMessage("missing"), "Unmatched text"),
			storyboardContent("m2", "a\x00b\\u0000"),
			storyboardContent("m3", "Second reply"),
			storyboardContent("m1", "it"),
			{"type": "TEXT_MESSAGE_END", "messageId": "m1"},
			{"type": "TEXT_MESSAGE_START", "messageId": artifactMessage("prose"), "role": "assistant"},
			storyboardContent(artifactMessage("prose"), "Codex prose "),
			storyboardContent(artifactMessage("still-open"), "Unfinished text"),
			{"type": "TOOL_CALL_RESULT", "messageId": artifactMessage("prose"), "delta": "Tool data"},
			storyboardContent(artifactMessage("prose"), "segment"),
			{"type": "TEXT_MESSAGE_END", "messageId": artifactMessage("prose")},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range []struct {
		run     int
		attempt int
		task    string
		state   []byte
	}{
		{414, 1, "finished", finished},
		{414, 2, "finished", []byte(`{"events":null}`)},
		{414, 1, "waiting", storyboardJournal(t, storyboardContent("w", "Waiting reply"))},
		{414, 1, "stale", storyboardJournal(t, storyboardContent("s", "Old session reply"))},
		{414, 1, "running", storyboardJournal(t, storyboardContent("r", "Running reply"))},
		{414, 1, "legacy", storyboardJournal(t, storyboardContent("l", "Legacy reply"))},
		{414, 1, "audit", storyboardJournal(t, storyboardContent("a", "Security finding"))},
		{414, 1, "other", storyboardJournal(t, storyboardContent("o", "Other agent reply"))},
		{415, 1, "finished", storyboardJournal(t, storyboardContent("p", "Private project reply"))},
	} {
		if _, err := db.Exec(`INSERT INTO task_transcript (run_id, attempt, task_id, base_offset, state)
			VALUES ($1, $2, $3, 0, $4)`, j.run, j.attempt, j.task, j.state); err != nil {
			t.Fatal(err)
		}
	}
	const done = "2026-11-02T12:00:00Z"
	want := []string{
		storyboardRow("HOME", 213, "old", "stale", "2026-11-02T10:00:00Z", 1, 1, "Old session reply"),
		storyboardRow("HOME", 213, "session", "finished", done, 1, 2, "Coded it"),
		storyboardRow("HOME", 213, "session", "finished", done, 1, 4, "a\ufffdb\\u0000"),
		storyboardRow("HOME", 213, "session", "finished", done, 1, 5, "Second reply"),
		storyboardRow("HOME", 213, "session", "finished", done, 1, 9, "Codex prose segment"),
	}
	got := storyboardMessages(t, reader)
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("messages =\n%s\nwant\n%s", got, want)
	}
	var previousProse int
	if err := reader.QueryRow(`SELECT count(*) FROM public.storyboard_messages WHERE text = 'Codex prose segment'`).Scan(&previousProse); err != nil || previousProse != 0 {
		t.Fatalf("previous publisher's view includes prose: %d, %v", previousProse, err)
	}

	for _, name := range []string{"storyboard_approved_message", "storyboard_tasks", "storyboard_task_messages"} {
		var exists bool
		if err := db.QueryRow(`SELECT to_regclass('public.' || $1) IS NOT NULL`, name).Scan(&exists); err != nil || exists {
			t.Fatalf("%s exists: %t (%v)", name, exists, err)
		}
	}
	// Another login cannot read the view, and the publisher login reads
	// neither the journal nor the tables behind the view.
	var refusal interface{ SQLState() string }
	unrelated := pgtest.AsRole(t, db, "factory_reaper")
	if _, err := unrelated.Exec("SELECT * FROM public.storyboard_prose_messages"); !errors.As(err, &refusal) || refusal.SQLState() != "42501" {
		t.Fatalf("unrelated role read of storyboard_prose_messages: %v", err)
	}
	for _, query := range []string{
		"SELECT state FROM public.task_transcript",
		"SELECT context_id FROM public.delivery_attempt",
		"SELECT prompt FROM public.run",
		"SELECT * FROM public.repo_binding",
		"INSERT INTO public.task_transcript (run_id, attempt, task_id, base_offset, state) VALUES (415, 2, 'x', 0, '\\x7b7d')",
	} {
		if _, err := reader.Exec(query); !errors.As(err, &refusal) || refusal.SQLState() != "42501" {
			t.Errorf("%s: got %v, want insufficient_privilege (42501)", query, err)
		}
	}
}

// TestStoryboardMessagesSurviveSessionRelease removes the session of a done
// work item, as factory v1 did before it deleted the session. The view
// matches the attempt's session, so the text stays published.
func TestStoryboardMessagesSurviveSessionRelease(t *testing.T) {
	db := ownerDB(t)
	if _, err := db.Exec(`
		INSERT INTO repo_binding (name, owner, repo, base_branch, itsaplan_project,
			kagent_namespace, kagent_agent, branch_prefix, max_engineering_retries)
		VALUES ('homelab', 'org', 'homelab', 'main', 'HOME', 'factory', 'coder', 'factory/', 2);
		INSERT INTO work_item (binding_name, issue_id, issue_key, branch, agent_key,
			kagent_namespace, kagent_agent, session_id, state)
		VALUES ('homelab', 4, 'HOME-4', 'factory/HOME-4', 'coder', 'factory', 'coder', 's''1', 'done');
		INSERT INTO run (id, agent_key, work_item_id, trigger, prompt, system_prompt, attempt, state)
		SELECT 4, 'coder', id, 'initial', '', '', 1, 'closed' FROM work_item WHERE issue_id = 4;
		INSERT INTO delivery_attempt (run_id, seq, run_attempt, work_item_epoch, decision_id, kind,
			message_id, kagent_namespace, kagent_agent, context_id, task_id, state, writer_epoch,
			kagent_outcome, finished_at)
		VALUES (4, 1, 1, 1, 'decision-4', 'initial', 'message-4', 'factory', 'coder', 's''1', 't',
			'completed', 1, 'TASK_STATE_COMPLETED', '2026-11-02T12:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO task_transcript (run_id, attempt, task_id, base_offset, state)
		VALUES (4, 1, 't', 0, $1)`, storyboardJournal(t, storyboardContent("m1", "Ca"), storyboardContent("m1", "fé"))); err != nil {
		t.Fatal(err)
	}
	reader := pgtest.AsRole(t, db, "factory_storyboard")
	want := fmt.Sprint([]string{storyboardRow("HOME", 4, "s'1", "t", "2026-11-02T12:00:00Z", 1, 1, "Café")})
	if got := storyboardMessages(t, reader); fmt.Sprint(got) != want {
		t.Fatalf("messages before release = %v, want %v", got, want)
	}
	if _, err := db.Exec(`UPDATE work_item SET session_id = NULL WHERE issue_id = 4`); err != nil {
		t.Fatal(err)
	}
	if got := storyboardMessages(t, reader); fmt.Sprint(got) != want {
		t.Fatalf("messages after release = %v, want %v", got, want)
	}
}

// TestStoryboardReviews checks what the publisher login reads of PR titles
// and reviewer verdicts (HOME-965): HOME rows only, through the views.
func TestStoryboardReviews(t *testing.T) {
	db := ownerDB(t)
	if _, err := db.Exec(`
		INSERT INTO repo_binding (name, owner, repo, base_branch, itsaplan_project,
			kagent_namespace, kagent_agent, branch_prefix, max_engineering_retries)
		VALUES ('homelab', 'org', 'homelab', 'main', 'HOME', 'factory-r-homelab', 'homelab-codex', 'factory/', 2),
			('private', 'org', 'private', 'main', 'PRIV', 'factory-r-homelab', 'homelab-codex', 'factory/', 2);
		INSERT INTO work_item (binding_name, issue_id, issue_key, branch, agent_key,
			kagent_namespace, kagent_agent, recuts)
		VALUES ('homelab', 213, 'HOME-213', 'factory/HOME-213', 'homelab-codex', 'factory-r-homelab', 'homelab-codex', 0),
			('homelab', 214, 'HOME-214', 'factory/HOME-214', 'homelab-codex', 'factory-r-homelab', 'homelab-codex', 1),
			('private', 300, 'PRIV-300', 'factory/PRIV-300', 'homelab-codex', 'factory-r-homelab', 'homelab-codex', 0);
		INSERT INTO pull_request (work_item_id, number, node_id, head_sha, state, title, created_at)
		SELECT id, issue_id + 8000, 'node-' || issue_id, 'head-' || issue_id, 'open', 'Title ' || issue_id, '2026-11-02T12:00:00Z'
		FROM work_item;
		INSERT INTO review_verdict (pull_request_id, head_sha, number, conclusion, title, summary, completed_at)
		SELECT pr.id, v.head, pr.number, v.conclusion, v.title, v.summary, v.at::timestamptz
		FROM (VALUES (213, 'head-213-0', 'success', 'Rerun', 'Fixed', '2026-11-02T13:30:00Z'),
				(213, 'head-213-1', 'success', 'Verdict success', 'Findings of 213', '2026-11-02T14:00:00Z'),
				(213, 'head-213-2', 'success', 'Verdict success', 'Rebased', '2026-11-02T15:00:00Z'),
				(214, 'head-214-0', 'failure', 'Verdict failure', 'Findings of 214', '2026-11-02T13:00:00Z'),
				(214, 'head-214-1', 'success', 'Verdict success', 'Findings of 214', '2026-11-02T14:00:00Z'),
				(300, 'head-300-0', 'failure', 'Verdict failure', 'Findings of 300', '2026-11-02T13:00:00Z')
			) AS v (issue, head, conclusion, title, summary, at)
		JOIN work_item AS item ON item.issue_id = v.issue
		JOIN pull_request AS pr ON pr.work_item_id = item.id`); err != nil {
		t.Fatal(err)
	}
	// The rounds (HOME-1074). HOME-213: a review round on head-213-0 at
	// 13:10, then a rebase round at 14:30. HOME-214: a review round before
	// the first verdict, then a re-cut at 13:30. PRIV-300: a review round
	// that its view rows never show.
	if _, err := db.Exec(`
		INSERT INTO run (id, origin, work_item_id, agent_key, trigger, prompt, system_prompt, attempt, state,
			round_head_sha, created_at)
		SELECT 9000 + row_number() OVER (), 'connector', item.id, 'homelab-codex', r.trigger, '', '', 1, 'closed',
			r.head, r.at::timestamptz
		FROM (VALUES (213, 'review', 'head-213-0', '2026-11-02T13:10:00Z'),
				(213, 'rebase', 'head-213-1', '2026-11-02T14:30:00Z'),
				(214, 'review', 'head-214-old', '2026-11-02T12:00:00Z'),
				(214, 'recut', 'head-214-0', '2026-11-02T13:30:00Z'),
				(300, 'review', 'head-300-0', '2026-11-02T13:10:00Z')) AS r (issue, trigger, head, at)
		JOIN work_item AS item ON item.issue_id = r.issue`); err != nil {
		t.Fatal(err)
	}

	reader := pgtest.AsRole(t, db, "factory_storyboard")
	var got []string
	rows, err := reader.Query(`SELECT itsaplan_project, issue_id, pr_number, coalesce(title, ''), opened_at
		FROM public.storyboard_pull_requests ORDER BY issue_id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var project, title string
		var issue, number int64
		var opened sql.NullTime
		if err := rows.Scan(&project, &issue, &number, &title, &opened); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s %d %d %s %v", project, issue, number, title, opened.Valid))
	}
	rows.Close()
	// A re-cut work item's row has no opening time.
	want := []string{"HOME 213 8213 Title 213 true", "HOME 214 8214 Title 214 false"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("pull requests = %v, want %v", got, want)
	}
	got = nil
	rows, err = reader.Query(`SELECT itsaplan_project, issue_id, pr_number, head_sha, conclusion, title,
			summary, completed_at, review_round
		FROM public.storyboard_reviews ORDER BY issue_id, completed_at`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var project, head, conclusion, title, summary string
		var issue, number, round int64
		var completed time.Time
		if err := rows.Scan(&project, &issue, &number, &head, &conclusion, &title, &summary, &completed, &round); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s %d %d %s %s %q %q %s round %d", project, issue, number, head, conclusion,
			title, summary, completed.UTC().Format(time.RFC3339), round))
	}
	rows.Close()
	// A verdict on head-213-0 after its round started keeps round 1, and the
	// rebase head keeps the round of the head before it. HOME-214 counts the
	// round before its first verdict, and the re-cut starts again at round 1.
	want = []string{
		`HOME 213 8213 head-213-0 success "Rerun" "Fixed" 2026-11-02T13:30:00Z round 1`,
		`HOME 213 8213 head-213-1 success "Verdict success" "Findings of 213" 2026-11-02T14:00:00Z round 2`,
		`HOME 213 8213 head-213-2 success "Verdict success" "Rebased" 2026-11-02T15:00:00Z round 2`,
		`HOME 214 8214 head-214-0 failure "Verdict failure" "Findings of 214" 2026-11-02T13:00:00Z round 2`,
		`HOME 214 8214 head-214-1 success "Verdict success" "Findings of 214" 2026-11-02T14:00:00Z round 1`,
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("reviews =\n%s\nwant\n%s", got, want)
	}
	// The publisher login reads no table behind the views, and another
	// login cannot read the views.
	var refusal interface{ SQLState() string }
	for _, query := range []string{
		"SELECT summary FROM public.review_verdict",
		"SELECT title FROM public.pull_request",
		"SELECT trigger FROM public.run",
	} {
		if _, err := reader.Exec(query); !errors.As(err, &refusal) || refusal.SQLState() != "42501" {
			t.Errorf("%s: got %v, want insufficient_privilege (42501)", query, err)
		}
	}
	unrelated := pgtest.AsRole(t, db, "factory_reaper")
	for _, view := range []string{"storyboard_pull_requests", "storyboard_reviews"} {
		if _, err := unrelated.Exec("SELECT * FROM public." + view); !errors.As(err, &refusal) || refusal.SQLState() != "42501" {
			t.Errorf("unrelated role read of %s: %v", view, err)
		}
	}
}

// TestStoryboardRunUsage verifies public.storyboard_run_usage isolation:
// factory_storyboard sees only non-withheld HOME runs (including
// connector-owned revision runs and unmeasured NULL runs), never withheld,
// unrecorded, non-HOME, cross-issue or security-namespace runs, and never
// holds direct privileges on the underlying tables.
func TestStoryboardRunUsage(t *testing.T) {
	db := ownerDB(t)
	if _, err := db.Exec(`
		INSERT INTO repo_binding (name, owner, repo, base_branch, itsaplan_project,
			kagent_namespace, kagent_agent, branch_prefix, max_engineering_retries)
		VALUES ('homelab', 'org', 'homelab', 'main', 'HOME', 'factory-r-homelab', 'homelab-codex', 'factory/', 2),
			('private', 'org', 'private', 'main', 'PRIV', 'factory-r-homelab', 'homelab-codex', 'factory/', 2),
			('intsec', 'org', 'intsec', 'main', 'INTSEC', 'factory-intsec', 'audit', 'factory/', 2);
		INSERT INTO work_item (binding_name, issue_id, issue_key, branch, agent_key,
			kagent_namespace, kagent_agent)
		VALUES ('homelab', 213, 'HOME-213', 'factory/HOME-213', 'homelab-codex', 'factory-r-homelab', 'homelab-codex'),
			('homelab', 214, 'HOME-214', 'factory/HOME-214', 'homelab-codex', 'factory-r-homelab', 'homelab-codex'),
			('homelab', 215, 'HOME-215', 'factory/HOME-215', 'homelab-codex', 'factory-r-homelab', 'homelab-codex'),
			('homelab', 216, 'HUB-216', 'factory/HUB-216', 'homelab-codex', 'factory-r-homelab', 'homelab-codex'),
			('private', 300, 'PRIV-300', 'factory/PRIV-300', 'homelab-codex', 'factory-r-homelab', 'homelab-codex'),
			('intsec', 400, 'INTSEC-400', 'factory/INTSEC-400', 'audit', 'factory-intsec', 'audit');
		-- HOME-213 is published; HOME-214 is withheld; HOME-215 has no row yet
		-- (fail-closed); HUB-216 and PRIV-300 are marked not withheld to prove
		-- project and key filters still exclude them.
		INSERT INTO factory_private.issue_withheld (issue_key, issue_id, withheld, reason)
		VALUES ('HOME-213', 213, false, ''),
			('HOME-214', 214, true, 'label:security'),
			('HUB-216', 216, false, ''),
			('PRIV-300', 300, false, '');
		-- Published HOME-213 runs: measured itsaplan run, measured connector
		-- revision run (negative id, NULL issue_id/issue_key), unmeasured open
		-- run, run linked by issue_id with NULL work_item_id, cross-issue run
		-- (excluded), and a run with a factory-intsec attempt (excluded).
		INSERT INTO run (id, origin, agent_key, work_item_id, issue_id, issue_key, trigger,
			prompt, system_prompt, attempt, state, model, arm,
			input_tokens, cached_input_tokens, output_tokens, created_at, updated_at)
		SELECT r.id, r.origin, 'homelab-codex',
			CASE WHEN r.link_work_item THEN w.id END,
			r.run_issue_id, r.run_issue_key, r.trigger,
			'secret prompt', 'secret system', 1, r.state, r.model, r.arm,
			r.in_tok, r.cached_tok, r.out_tok, r.created::timestamptz, r.updated::timestamptz
		FROM (VALUES
			(101, 'itsaplan', true, 213, 213::bigint, 'HOME-213', 'initial', 'closed', 'gpt-6.2', 'control', 1000::bigint, 400::bigint, 120::bigint, '2026-11-02T10:00:00Z', '2026-11-02T10:15:00Z'),
			(-1, 'connector', true, 213, NULL::bigint, NULL::text, 'review', 'closed', 'gpt-6.2', 'candidate', 500::bigint, 250::bigint, 60::bigint, '2026-11-02T11:00:00Z', '2026-11-02T11:10:00Z'),
			(102, 'itsaplan', true, 213, 213::bigint, 'HOME-213', 'initial', 'dispatched', NULL::text, NULL::text, NULL::bigint, NULL::bigint, NULL::bigint, '2026-11-02T12:00:00Z', '2026-11-02T12:05:00Z'),
			(103, 'itsaplan', false, 213, 213::bigint, 'HOME-213', 'initial', 'closed', 'gpt-6.2', 'control', 200::bigint, 0::bigint, 20::bigint, '2026-11-02T13:00:00Z', '2026-11-02T13:05:00Z'),
			(104, 'itsaplan', true, 213, 214::bigint, 'HOME-214', 'initial', 'closed', 'gpt-6.2', 'control', 999::bigint, 0::bigint, 99::bigint, '2026-11-02T14:00:00Z', '2026-11-02T14:05:00Z'),
			(105, 'itsaplan', true, 213, 213::bigint, 'HOME-213', 'initial', 'closed', 'gpt-6.2', 'control', 888::bigint, 0::bigint, 88::bigint, '2026-11-02T15:00:00Z', '2026-11-02T15:05:00Z'),
			(201, 'itsaplan', true, 214, 214::bigint, 'HOME-214', 'initial', 'closed', 'gpt-6.2', 'control', 700::bigint, 100::bigint, 70::bigint, '2026-11-02T10:00:00Z', '2026-11-02T10:05:00Z'),
			(202, 'itsaplan', true, 215, 215::bigint, 'HOME-215', 'initial', 'closed', 'gpt-6.2', 'control', 700::bigint, 100::bigint, 70::bigint, '2026-11-02T10:00:00Z', '2026-11-02T10:05:00Z'),
			(203, 'itsaplan', true, 216, 216::bigint, 'HUB-216', 'initial', 'closed', 'gpt-6.2', 'control', 700::bigint, 100::bigint, 70::bigint, '2026-11-02T10:00:00Z', '2026-11-02T10:05:00Z'),
			(301, 'itsaplan', true, 300, 300::bigint, 'PRIV-300', 'initial', 'closed', 'gpt-6.2', 'control', 700::bigint, 100::bigint, 70::bigint, '2026-11-02T10:00:00Z', '2026-11-02T10:05:00Z'),
			(401, 'itsaplan', true, 400, 400::bigint, 'INTSEC-400', 'initial', 'closed', 'gpt-6.2', 'control', 700::bigint, 100::bigint, 70::bigint, '2026-11-02T10:00:00Z', '2026-11-02T10:05:00Z')
		) AS r (id, origin, link_work_item, work_issue, run_issue_id, run_issue_key, trigger, state, model, arm, in_tok, cached_tok, out_tok, created, updated)
		JOIN work_item AS w ON w.issue_id = r.work_issue;
		-- Security-namespace attempt hides run 105.
		INSERT INTO delivery_attempt (run_id, seq, run_attempt, work_item_epoch, decision_id, kind,
			message_id, kagent_namespace, kagent_agent, state, writer_epoch)
		VALUES (105, 1, 1, 1, 'd-105', 'initial', 'm-105', 'factory-intsec', 'audit', 'completed', 1);
		-- Reviewer run must not appear even with a HOME issue_key.
		INSERT INTO run (id, origin, agent_key, issue_key, trigger, prompt, system_prompt, attempt, state,
			input_tokens, cached_input_tokens, output_tokens)
		VALUES (-2, 'reviewer', 'reviewer', 'HOME-213', 'reviewer', '', '', 1, 'closed', 50, 10, 5)`); err != nil {
		t.Fatal(err)
	}

	var hasBarrier bool
	if err := db.QueryRow(`SELECT 'security_barrier=true' = ANY (coalesce(reloptions, '{}'))
		FROM pg_class WHERE oid = 'public.storyboard_run_usage'::regclass`).Scan(&hasBarrier); err != nil || !hasBarrier {
		t.Fatalf("storyboard_run_usage security_barrier = %t, %v", hasBarrier, err)
	}

	reader := pgtest.AsRole(t, db, "factory_storyboard")
	readAll := func() []string {
		t.Helper()
		rows, err := reader.Query(`SELECT itsaplan_project, issue_id, run_id, origin, model, arm,
				input_tokens, cached_input_tokens, output_tokens, created_at, closed_at
			FROM public.storyboard_run_usage
			ORDER BY created_at, run_id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var project, origin string
			var issueID, runID int64
			var model, arm sql.NullString
			var inTok, cachedTok, outTok sql.NullInt64
			var created time.Time
			var closed sql.NullTime
			if err := rows.Scan(&project, &issueID, &runID, &origin, &model, &arm,
				&inTok, &cachedTok, &outTok, &created, &closed); err != nil {
				t.Fatal(err)
			}
			fmtInt := func(v sql.NullInt64) string {
				if !v.Valid {
					return "NULL"
				}
				return fmt.Sprintf("%d", v.Int64)
			}
			fmtStr := func(v sql.NullString) string {
				if !v.Valid {
					return "NULL"
				}
				return v.String
			}
			closedStr := "NULL"
			if closed.Valid {
				closedStr = closed.Time.UTC().Format(time.RFC3339)
			}
			out = append(out, fmt.Sprintf("%s %d %d %s %s %s %s/%s/%s %s %s",
				project, issueID, runID, origin, fmtStr(model), fmtStr(arm),
				fmtInt(inTok), fmtInt(cachedTok), fmtInt(outTok),
				created.UTC().Format(time.RFC3339), closedStr))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}

	want := []string{
		"HOME 213 101 itsaplan gpt-6.2 control 1000/400/120 2026-11-02T10:00:00Z 2026-11-02T10:15:00Z",
		"HOME 213 -1 connector gpt-6.2 candidate 500/250/60 2026-11-02T11:00:00Z 2026-11-02T11:10:00Z",
		"HOME 213 102 itsaplan NULL NULL NULL/NULL/NULL 2026-11-02T12:00:00Z NULL",
		"HOME 213 103 itsaplan gpt-6.2 control 200/0/20 2026-11-02T13:00:00Z 2026-11-02T13:05:00Z",
	}
	if got := readAll(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("storyboard_run_usage =\n%s\nwant\n%s", got, want)
	}

	// Withholding HOME-213 immediately removes its runs from the view.
	if _, err := db.Exec(`UPDATE factory_private.issue_withheld SET withheld = true, reason = 'label:private' WHERE issue_key = 'HOME-213'`); err != nil {
		t.Fatal(err)
	}
	if got := readAll(); len(got) != 0 {
		t.Fatalf("storyboard_run_usage after withholding HOME-213 = %v, want empty", got)
	}

	// factory_storyboard cannot read underlying tables or write to the view.
	var refusal interface{ SQLState() string }
	for _, query := range []string{
		"SELECT * FROM public.run",
		"SELECT * FROM public.work_item",
		"SELECT * FROM public.codex_call",
		"SELECT * FROM public.codex_usage",
		"SELECT * FROM public.repo_binding",
		"SELECT * FROM factory_private.issue_withheld",
	} {
		if _, err := reader.Exec(query); !errors.As(err, &refusal) || refusal.SQLState() != "42501" {
			t.Errorf("%s: got %v, want insufficient_privilege (42501)", query, err)
		}
	}
	var canWrite bool
	if err := db.QueryRow(`SELECT has_table_privilege('factory_storyboard', 'public.storyboard_run_usage', 'INSERT, UPDATE, DELETE, TRUNCATE')`).Scan(&canWrite); err != nil || canWrite {
		t.Errorf("factory_storyboard write privilege on storyboard_run_usage = %t, %v", canWrite, err)
	}
	if _, err := reader.Exec("DELETE FROM public.storyboard_run_usage"); err == nil {
		t.Error("DELETE FROM public.storyboard_run_usage succeeded, want error")
	}

	// Other restricted logins cannot read the view.
	for _, role := range []string{"factory_reaper", "factory_reader"} {
		other := pgtest.AsRole(t, db, role)
		if _, err := other.Exec("SELECT * FROM public.storyboard_run_usage"); !errors.As(err, &refusal) || refusal.SQLState() != "42501" {
			t.Errorf("%s read of storyboard_run_usage: got %v, want insufficient_privilege (42501)", role, err)
		}
	}
}
