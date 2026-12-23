package migrations_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
)

// enqueue adds an outbox row as factory v1 did. A run ID of 0 stores NULL.
func enqueue(t *testing.T, owner *sql.DB, kind, dedupe string, runID int64, payload any) {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(`INSERT INTO outbox (kind, dedupe_key, run_id, payload)
 VALUES ($1, $2, nullif($3::bigint, 0), $4)`, kind, dedupe, runID, body); err != nil {
		t.Fatal(err)
	}
}

// TestOutboxLinkVisibility checks which outbox rows Bosun's logins read
// (HOME-1663): no row that names a withheld issue through its run, its
// payload, its dedupe key, its error text or the links of a merged PR.
func TestOutboxLinkVisibility(t *testing.T) {
	owner := ownerDB(t)
	if _, err := owner.Exec(`INSERT INTO repo_binding (name, owner, repo, base_branch, itsaplan_project, kagent_namespace, kagent_agent, branch_prefix, max_engineering_retries)
 VALUES ('home', 'org', 'home', 'main', 'HOME', 'factory-r-home', 'coder', 'factory/', 2);
INSERT INTO work_item (id, binding_name, issue_id, issue_key, branch, agent_key, kagent_namespace, kagent_agent, session_id)
 SELECT i, 'home', i, 'HOME-' || i, 'factory/' || i, 'coder', 'factory-r-home', 'coder', 's' || i
 FROM unnest(ARRAY[1,2,4,5]) AS i;
INSERT INTO session_merge (binding_name, number, issue_key, pr_url, seen_at)
 VALUES ('home', 10, '', 'https://example.org/pull/10', now()),
        ('home', 10, 'HOME-2', 'https://example.org/pull/10', now()),
        ('home', 11, 'HOME-2', 'https://example.org/pull/11', now());
INSERT INTO session_merge (binding_name, number, issue_key, pr_url, seen_at)
 VALUES ('home', 11, '', 'https://example.org/pull/11', now());
INSERT INTO factory_private.session_merge_links (binding_name, number, linked_issue_keys)
 VALUES ('home', 10, ARRAY['HOME-2']), ('home', 11, ARRAY['HOME-2']);
UPDATE factory_private.session_merge_links SET linked_issue_ids = ARRAY['3'] WHERE number = 10;
INSERT INTO session_merge (binding_name, number, issue_key, pr_url, seen_at)
 VALUES ('home',21,'','https://example.org/pull/21',now()), ('home',22,'','https://example.org/pull/22',now());
INSERT INTO factory_private.session_merge_links (binding_name,number,linked_issue_keys)
 VALUES ('home',21,'{}'), ('home',22,'{}');
INSERT INTO factory_private.issue_withheld (issue_key, issue_id, withheld)
 VALUES ('HOME-1', 1, true), ('HOME-2', 2, false), ('OTHER-3', 3, true);
INSERT INTO run (id, agent_key, work_item_id, issue_id, issue_key, trigger, prompt, system_prompt, attempt, state)
 SELECT id, agent_key, id, issue_id, issue_key, 'initial', 'prompt', '', 1, 'closed' FROM work_item WHERE id IN (1,2);
INSERT INTO run (id, agent_key, work_item_id, issue_id, issue_key, trigger, prompt, system_prompt, attempt, state)
 VALUES (3,'coder',4,1,'HOME-4','initial','prompt','',2,'closed'),
        (4,'coder',5,5,'HOME-1','initial','prompt','',3,'closed');
INSERT INTO session_merge (binding_name, number, issue_key, followup_key, followup_id, pr_url, seen_at)
 VALUES ('home',12,'HOME-1',NULL,NULL,'closing',now()), ('home',13,'HOME-2','HOME-1',1,'followup',now()),
        ('home',12,'',NULL,NULL,'closing',now()), ('home',13,'',NULL,NULL,'followup',now());
INSERT INTO factory_private.session_merge_links (binding_name,number,linked_issue_keys)
 VALUES ('home',12,'{}'), ('home',13,'{}');
INSERT INTO pull_request (work_item_id, number, node_id, head_sha, state)
 VALUES (1,21,'n1','h1','merged'), (2,22,'n2','h2','merged'), (4,10,'n4','h4','merged')`); err != nil {
		t.Fatal(err)
	}
	kinds := []string{
		"activation", "issue_reviewing", "issue_done", "issue_tags",
		"comment", "deferred_start", "manual_goal_feedback", "session_merge",
	}
	for _, kind := range kinds {
		for id, key := range map[int64]string{1: "HOME-1", 2: "HOME-2"} {
			for _, field := range []string{"run_id", "workId", "issueId", "issueKey"} {
				var runID int64
				payload := map[string]any{}
				switch field {
				case "run_id":
					runID = id
				case "issueKey":
					payload[field] = key
				default:
					payload[field] = id
				}
				enqueue(t, owner, kind, fmt.Sprintf("fixture/%d/%s/%s", id, kind, field), runID, payload)
			}
		}
	}
	for _, fixture := range []struct {
		kind, dedupe string
		payload      any
	}{
		{"comment", "assessment-result/1/parent", map[string]any{"issueId": 2}},
		{"comment", "assessment-result/2/parent", map[string]any{"body": "HOME-1"}},
		{"deferred_start", "deferred/1/date", map[string]any{"IssueID": 2}},
		{"deferred_start", "deferred/2/date", map[string]any{"IssueID": 1}},
		{"session_merge", "session-merge/home/10/HOME-2", map[string]any{"issueKey": "HOME-2", "binding": "home", "number": 10, "prUrl": "https://example.org/pull/10"}},
		{"session_merge", "fixture/2/visible-pr", map[string]any{"issueKey": "HOME-2", "binding": "home", "number": 11, "prUrl": "https://example.org/pull/11"}},
		{"activation", "activation-done/2/1", map[string]any{"issueId": 2}},
		{"activation", "observe-hidden", map[string]any{"issueId": 2, "followupId": 1}},
		{"activation", "complete-hidden", map[string]any{"complete": map[string]int{"issueId": 2, "activationChild": 1}}},
		{"comment", "assessment-result/3/parent", map[string]any{}},
		{"comment", "assessment-result/4/parent", map[string]any{}},
		{"manual_goal_feedback", "manual-goal-feedback/2/1", map[string]any{"proof": map[string]any{"request": map[string]any{"repository": "org/home", "pullRequest": 10}}}},
		{"manual_goal_feedback", "manual-goal-feedback/2/2", map[string]any{"issueId": 2, "proof": map[string]any{"request": map[string]any{"repository": "org/home", "pullRequest": 21}}}},
		{"manual_goal_feedback", "fixture/2/owned-pr", map[string]any{"issueId": 2, "proof": map[string]any{"request": map[string]any{"repository": "org/home", "pullRequest": 22}}}},
		{"manual_goal_feedback", "manual-assessment", map[string]any{"assessment": "2/org/home/10/head/1/digest/1"}},
		{"manual_goal_feedback", "fixture/2/manual", map[string]any{"assessment": "2/org/home/11/head/1/digest/1"}},
		{"manual_goal_feedback", "manual-hidden", map[string]any{"proof": map[string]any{"request": map[string]string{"issue": "HOME-1"}}}},
		{"retain", "retain-hidden", map[string]any{"items": []any{map[string]any{"tags": []string{"issue:HOME-1"}}}}},
	} {
		enqueue(t, owner, fixture.kind, fixture.dedupe, 0, fixture.payload)
	}
	for _, prefix := range []string{"session-merge", "session-merge-activated", "session-merge-activation-issue", "session-merge-followup"} {
		for _, number := range []int{10, 11, 12} {
			key := fmt.Sprintf("comment/%s/home/%d/HOME-2", prefix, number)
			payload := map[string]any{"issueId": 2, "body": fmt.Sprintf("https://example.org/pull/%d", number)}
			enqueue(t, owner, "comment", key, 0, payload)
		}
	}
	if _, err := owner.Exec(`INSERT INTO outbox (kind, dedupe_key, payload, abandoned_at, last_error)
 VALUES ('activation','abandoned-visible-parent','{"issueId":2}', now(), 'open follow-up HOME-1')`); err != nil {
		t.Fatal(err)
	}
	for _, login := range []string{"bosun_reader", "bosun_gloves_reader"} {
		db := pgtest.AsRole(t, owner, login)
		var exposed bool
		if err := db.QueryRow(`SELECT EXISTS (SELECT FROM public.session_merge m
			WHERE m.number IN (10,12,13,21))`).Scan(&exposed); err != nil || exposed {
			t.Fatalf("%s direct session_merge read: exposed=%t, err=%v", login, exposed, err)
		}
		if err := db.QueryRow(`SELECT EXISTS (SELECT FROM public.session_merge WHERE number=22 AND issue_key='')`).Scan(&exposed); err != nil || !exposed {
			t.Fatalf("%s visible owner marker: visible=%t, err=%v", login, exposed, err)
		}
		err := db.QueryRow(`SELECT 'OTHER-3' = ANY(linked_issue_keys)
			FROM factory_private.session_merge_links WHERE binding_name = 'home' AND number = 10`).Scan(&exposed)
		var pgErr interface{ SQLState() string }
		if !errors.As(err, &pgErr) || pgErr.SQLState() != "42501" {
			t.Fatalf("%s private scan read: want insufficient_privilege, got %v", login, err)
		}

		// The owner can consult the relation inventory. Evaluate privileges for
		// the reader explicitly, including column-only access. A view over
		// outbox would need its own row tests because it can run as its owner.
		rows, err := owner.Query(`WITH RECURSIVE outbox_views(oid) AS (
 SELECT 'public.outbox'::regclass::oid
 UNION
 SELECT rw.ev_class FROM outbox_views v JOIN pg_depend d
 ON d.refclassid = 'pg_class'::regclass AND d.refobjid = v.oid
 JOIN pg_rewrite rw ON d.classid = 'pg_rewrite'::regclass AND rw.oid = d.objid
 )
 SELECT n.nspname, c.relname FROM pg_class c
 JOIN pg_namespace n ON n.oid = c.relnamespace
 LEFT JOIN public.factory_reader_relations() l ON n.nspname = 'public' AND l.relname = c.relname
 WHERE n.nspname NOT IN ('pg_catalog','information_schema')
 AND has_schema_privilege($1::name,n.oid,'USAGE') AND CASE
 WHEN c.relkind = 'S' THEN has_sequence_privilege($1::name,c.oid,'SELECT,USAGE')
 WHEN c.relkind IN ('r','p','v','m','f') THEN has_table_privilege($1::name,c.oid,'SELECT')
 OR has_any_column_privilege($1::name,c.oid,'SELECT') ELSE false END
 AND (l.relname IS NULL OR (c.oid IN (SELECT oid FROM outbox_views)
 AND c.oid <> 'public.outbox'::regclass))`, login)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var schema, name string
			if err := rows.Scan(&schema, &name); err != nil {
				t.Fatal(err)
			}
			t.Errorf("%s reads unclassified relation or untested outbox view %s.%s", login, schema, name)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		var hidden, visible int
		err = db.QueryRow(`SELECT count(*) FILTER (WHERE dedupe_key NOT LIKE 'fixture/2/%' AND dedupe_key NOT LIKE 'comment/%/home/11/HOME-2'),
 count(*) FILTER (WHERE dedupe_key LIKE 'fixture/2/%' OR dedupe_key LIKE 'comment/%/home/11/HOME-2') FROM outbox`).Scan(&hidden, &visible)
		if err != nil || hidden != 0 || visible != 4*len(kinds)+7 {
			t.Errorf("%s reads %d withheld and %d visible rows, err = %v", login, hidden, visible, err)
		}
		// The stored PR title can change after its merge scan.
		if _, err := owner.Exec("UPDATE pull_request SET title='HOME-1' WHERE number=22"); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow("SELECT EXISTS (SELECT FROM outbox WHERE dedupe_key='fixture/2/owned-pr')").Scan(&exposed); err != nil || exposed {
			t.Fatalf("%s reads feedback for a withheld PR title: exposed=%t, err=%v", login, exposed, err)
		}
		if _, err := owner.Exec("UPDATE pull_request SET title='visible' WHERE number=22"); err != nil {
			t.Fatal(err)
		}
	}
}

// TestOutboxHidesAMergeThatNamesAWithheldIssue covers the links that the merge
// scan stored for a PR: an issue key from the body or a commit, and an issue
// ID from a URL. One withheld link hides both rows of the merge.
func TestOutboxHidesAMergeThatNamesAWithheldIssue(t *testing.T) {
	owner := ownerDB(t)
	if _, err := owner.Exec(`INSERT INTO repo_binding (name, owner, repo, base_branch, itsaplan_project, kagent_namespace, kagent_agent, branch_prefix, max_engineering_retries)
 VALUES ('homelab', 'org', 'homelab', 'main', 'HOME', 'factory-r-homelab', 'coder', 'factory/', 2);
INSERT INTO session_merge (binding_name, number, issue_key, pr_url, seen_at)
 VALUES ('homelab', 50, '', 'https://example.org/pull/50', now()),
        ('homelab', 50, 'HOME-7', 'https://example.org/pull/50', now());
INSERT INTO factory_private.session_merge_links (binding_name, number, linked_issue_keys, linked_issue_ids)
 VALUES ('homelab', 50, ARRAY['HOME-7','OTHER-8','OTHER-9'], ARRAY['103'])`); err != nil {
		t.Fatal(err)
	}
	enqueue(t, owner, "session_merge", "session-merge/homelab/50/HOME-7", 0,
		map[string]any{"issueKey": "HOME-7", "binding": "homelab", "number": 50, "prUrl": "https://example.org/pull/50"})
	enqueue(t, owner, "comment", "comment/session-merge/homelab/50/HOME-7", 0,
		map[string]any{"issueId": 101, "body": "https://example.org/pull/50"})
	for _, login := range []string{"bosun_reader", "bosun_gloves_reader"} {
		reader := pgtest.AsRole(t, owner, login)
		for _, issue := range []struct {
			key string
			id  int64
		}{{"OTHER-8", 102}, {"OTHER-9", 104}, {"OTHER-10", 103}} {
			for _, withheld := range []bool{true, false} {
				if _, err := owner.Exec(`INSERT INTO factory_private.issue_withheld (issue_key, issue_id, withheld)
 VALUES ($1, $2, $3) ON CONFLICT (issue_key) DO UPDATE SET withheld = excluded.withheld`, issue.key, issue.id, withheld); err != nil {
					t.Fatal(err)
				}
				want := 2
				if withheld {
					want = 0
				}
				var rows int
				if err := reader.QueryRow(`SELECT count(*) FROM outbox`).Scan(&rows); err != nil || rows != want {
					t.Fatalf("%s with %s withheld=%t reads %d rows, want %d: %v", login, issue.key, withheld, rows, want, err)
				}
			}
		}
	}
}
