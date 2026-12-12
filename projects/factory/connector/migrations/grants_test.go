package migrations_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
	"github.com/jomcgi/homelab/projects/factory/connector/migrations"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

// TestMigrationsRunBeforeTheReaderLoginsExist covers a rollout in which the
// connector migrates before CloudNativePG creates factory_sql's logins
// (HOME-1170, HOME-1163): the migrations succeed, and GrantReaders grants once the
// logins exist, by default on later tables too, and makes no change after.
func TestMigrationsRunBeforeTheReaderLoginsExist(t *testing.T) {
	ctx := context.Background()
	// The test login is the server's superuser.
	dsn := strings.Replace(pgtest.NewDB(t), "user=factory_connector", "user=test", 1)
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	// factory_reader (HOME-1163) also gets its embargo row policies.
	readers := []string{"bosun_reader", "bosun_gloves_reader", "factory_reader"}
	// Renamed, so the template's grants stay with the old logins.
	for _, r := range readers {
		if _, err := admin.Exec(fmt.Sprintf(`ALTER ROLE %s RENAME TO %s_away`, r, r)); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, r := range readers {
			_, _ = admin.Exec(fmt.Sprintf(`DROP ROLE IF EXISTS %s`, r))
			_, _ = admin.Exec(fmt.Sprintf(`ALTER ROLE %s_away RENAME TO %s`, r, r))
		}
	})
	if _, err := admin.Exec(`CREATE DATABASE no_readers OWNER factory_connector`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(`DROP DATABASE no_readers WITH (FORCE)`) })
	owner, err := sql.Open("postgres", strings.Replace(dsnFor(dsn, "no_readers"), "user=test", "user=factory_connector", 1))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()

	if err := migrations.Apply(ctx, owner); err != nil {
		t.Fatalf("migrate without the readers: %v", err)
	}
	if made, err := migrations.GrantReaders(ctx, owner); err != nil || made != 0 {
		t.Fatalf("grants without the readers = %d, %v", made, err)
	}

	for _, r := range readers {
		if _, err := admin.Exec(fmt.Sprintf(`CREATE ROLE %s LOGIN NOINHERIT`, r)); err != nil {
			t.Fatal(err)
		}
	}
	// Two grants for each Bosun login: SELECT on the tables, and the
	// default privilege; schema USAGE comes from PUBLIC already.
	// factory_reader (HOME-1163) gets its embargo and per-table grants.
	if made, err := migrations.GrantReaders(ctx, owner); err != nil || made <= 2*2+17 {
		t.Fatalf("grants = %d, %v", made, err)
	}
	var policies int
	if err := owner.QueryRow(`SELECT count(*) FROM pg_policies
 WHERE policyname = 'factory_reader_embargo' AND 'factory_reader' = ANY (roles)`).Scan(&policies); err != nil || policies != 17 {
		t.Fatalf("factory_reader embargo policies = %d, %v", policies, err)
	}
	if made, err := migrations.GrantReaders(ctx, owner); err != nil || made != 0 {
		t.Fatalf("repeat grants = %d, %v", made, err)
	}
	if _, err := owner.Exec(`CREATE TABLE later (n int); INSERT INTO later VALUES (1)`); err != nil {
		t.Fatal(err)
	}
	for _, r := range readers {
		reader, err := sql.Open("postgres", strings.Replace(dsnFor(dsn, "no_readers"), "user=test", "user="+r, 1))
		if err != nil {
			t.Fatal(err)
		}
		var n int
		if err := reader.QueryRow(`SELECT count(*) FROM codex_usage`).Scan(&n); err != nil {
			t.Errorf("%s reads codex_usage: %v", r, err)
		}
		if r == "factory_reader" {
			// The allowlist (HOME-1163) refuses an unclassified table.
			if err := reader.QueryRow(`SELECT n FROM later`).Scan(&n); err == nil || !strings.Contains(err.Error(), "42501") {
				t.Errorf("factory_reader reads a later table: %d, %v", n, err)
			}
		} else if err := reader.QueryRow(`SELECT n FROM later`).Scan(&n); err != nil || n != 1 {
			t.Errorf("%s reads a later table: %d, %v", r, n, err)
		}
		if _, err := reader.Exec(`INSERT INTO later VALUES (2)`); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("%s writes: %v", r, err)
		}
		reader.Close()
	}
}

// dsnFor names another database in a key-value connection string.
func dsnFor(dsn, database string) string {
	fields := strings.Fields(dsn)
	for i, f := range fields {
		if strings.HasPrefix(f, "dbname=") {
			fields[i] = "dbname=" + database
		}
	}
	return strings.Join(fields, " ")
}

// An operator's table in public that another role owns must not stop the
// migrations or the periodic grants: the connector cannot grant on it
// (HOME-1684 crash loop, ops_pushguard_unstick_20261203). Unowned lists it.
func TestMigrationsSkipARelationAnotherRoleOwns(t *testing.T) {
	ctx := context.Background()
	dsn := strings.Replace(pgtest.NewDB(t), "user=factory_connector", "user=test", 1)
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	if _, err := admin.Exec(`CREATE DATABASE foreign_table OWNER factory_connector`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(`DROP DATABASE foreign_table WITH (FORCE)`) })
	// The superuser owns this table, as an operator's break-glass copy would.
	op, err := sql.Open("postgres", dsnFor(dsn, "foreign_table"))
	if err != nil {
		t.Fatal(err)
	}
	defer op.Close()
	if _, err := op.Exec(`CREATE TABLE public.ops_copy (id int)`); err != nil {
		t.Fatal(err)
	}
	owner, err := sql.Open("postgres", strings.Replace(dsnFor(dsn, "foreign_table"), "user=test", "user=factory_connector", 1))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()

	if err := migrations.Apply(ctx, owner); err != nil {
		t.Fatalf("migrate beside another role's table: %v", err)
	}
	if _, err := migrations.GrantReaders(ctx, owner); err != nil {
		t.Fatalf("grants beside another role's table: %v", err)
	}
	unowned, err := migrations.Unowned(ctx, owner)
	if err != nil || len(unowned) != 1 || unowned[0] != "ops_copy" {
		t.Fatalf("unowned = %v, %v", unowned, err)
	}
	var granted bool
	if err := op.QueryRow(`SELECT has_table_privilege('bosun_reader', 'public.ops_copy', 'SELECT')`).Scan(&granted); err != nil || granted {
		t.Fatalf("bosun_reader on another role's table = %t, %v", granted, err)
	}
}

// Production recorded HOME-1684 with the body that grants on every relation,
// so the fix ships as a later version. Simulate that state: old body in
// place, HOME-1750 not yet applied, then an operator's table appears.
func TestSkipUnownedReachesADatabaseThatAppliedHOME1684(t *testing.T) {
	ctx := context.Background()
	dsn := strings.Replace(pgtest.NewDB(t), "user=factory_connector", "user=test", 1)
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	if _, err := admin.Exec(`CREATE DATABASE applied_1684 OWNER factory_connector`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(`DROP DATABASE applied_1684 WITH (FORCE)`) })
	op, err := sql.Open("postgres", dsnFor(dsn, "applied_1684"))
	if err != nil {
		t.Fatal(err)
	}
	defer op.Close()
	owner, err := sql.Open("postgres", strings.Replace(dsnFor(dsn, "applied_1684"), "user=test", "user=factory_connector", 1))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if err := migrations.Apply(ctx, owner); err != nil {
		t.Fatal(err)
	}
	// Roll back to production's state: the unfiltered body, HOME-1750 unrecorded.
	old, err := migrations.Body("HOME-1684_planner_reader_columns")
	if err != nil {
		t.Fatal(err)
	}
	old = strings.Replace(old, "\n          AND has_table_privilege(current_user, c.oid, 'SELECT WITH GRANT OPTION');", "\n;", 1)
	if strings.Contains(old, "WITH GRANT OPTION") {
		t.Fatal("could not rebuild the production body")
	}
	if _, err := owner.Exec(old); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(`DELETE FROM schema_migrations WHERE version = 'HOME-1750_reader_grants_skip_unowned'`); err != nil {
		t.Fatal(err)
	}
	if _, err := op.Exec(`CREATE TABLE public.ops_copy (id int)`); err != nil {
		t.Fatal(err)
	}
	if _, err := migrations.GrantReaders(ctx, owner); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("production body beside another role's table = %v, want permission denied", err)
	}
	if err := migrations.Apply(ctx, owner); err != nil {
		t.Fatalf("HOME-1750 on a database that applied HOME-1684: %v", err)
	}
	if _, err := migrations.GrantReaders(ctx, owner); err != nil {
		t.Fatalf("grants after HOME-1750: %v", err)
	}
}

func TestOutboxReaderColumns(t *testing.T) {
	dsn := pgtest.NewDB(t)
	owner, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if _, err := owner.Exec(`GRANT SELECT (last_error) ON outbox TO bosun_reader, bosun_gloves_reader;
 DELETE FROM schema_migrations WHERE version = 'HOME-1770_outbox_error_grants'`); err != nil {
		t.Fatal(err)
	}
	if err := migrations.Apply(context.Background(), owner); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("../../../home-cluster/platform/grafana/resources/runbooks/FactoryItsaplanOutage.json")
	if err != nil {
		t.Fatal(err)
	}
	var runbook struct{ Steps string }
	if err := json.Unmarshal(data, &runbook); err != nil {
		t.Fatal(err)
	}
	queries := regexp.MustCompile(`(?im)^select\s+[^;]*?\sfrom\s+outbox\b[^;]*;`).FindAllString(runbook.Steps, -1)
	if len(queries) != 1 {
		t.Fatalf("expected one outbox query in outage runbook, got %d", len(queries))
	}
	for _, kind := range []string{"manual_goal_feedback", "comment"} {
		if _, err := owner.Exec(`INSERT INTO outbox (kind, dedupe_key, unavailable_since, payload) VALUES ($1, $1, now(), '{"body":"fixture"}')`, kind); err != nil {
			t.Fatal(err)
		}
	}
	for _, role := range []string{"bosun_reader", "bosun_gloves_reader"} {
		reader := pgtest.AsRole(t, owner, role)
		var state interface{ SQLState() string }
		if _, err := reader.Exec(`SELECT payload FROM outbox`); !errors.As(err, &state) || state.SQLState() != "42501" {
			t.Errorf("%s payload read: %v", role, err)
		}
		if _, err := reader.Exec(`SELECT last_error FROM outbox`); !errors.As(err, &state) || state.SQLState() != "42501" {
			t.Errorf("%s last_error read: %v", role, err)
		}
		rows, err := reader.Query(queries[0])
		if err != nil {
			t.Fatal(err)
		}
		var pending int
		for rows.Next() {
			pending++
		}
		if err := rows.Err(); err != nil || pending != 2 {
			t.Errorf("%s pending deliveries = %d, %v", role, pending, err)
		}
		rows.Close()
	}
}

func TestPlannerConversationReaderGrants(t *testing.T) {
	owner, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if _, err := owner.Exec(`INSERT INTO planner_schedule(name, namespace, ceiling, min_interval, cooldown, per_run)
		VALUES ('reader-test', 'test', 'joe', '1 hour', '1 day', 1)`); err != nil {
		t.Fatal(err)
	}
	var opening, continuation string
	err = owner.QueryRow(`INSERT INTO planner_run(run_id, schedule, opening_message, continuation)
		VALUES ('run', 'reader-test', 'private-opening-1684', 'private-reply-1684') RETURNING opening_message, continuation`).Scan(&opening, &continuation)
	if err != nil || opening != "private-opening-1684" || continuation != "private-reply-1684" {
		t.Fatalf("connector round trip = %q, %q, %v", opening, continuation, err)
	}
	if _, err := migrations.GrantReaders(context.Background(), owner); err != nil {
		t.Fatal(err)
	}
	testConfirmedPlannerHistory(t, owner)
	for _, role := range []string{"bosun_reader", "bosun_gloves_reader"} {
		t.Run(role, func(t *testing.T) {
			reader := pgtest.AsRole(t, owner, role)
			if mismatch := plannerReaderSurfaceMismatch(t, reader); mismatch != "" {
				t.Error(mismatch)
			}
			var id string
			if err := reader.QueryRow(`SELECT run_id FROM planner_run WHERE schedule='reader-test'
				AND started_at IS NOT NULL AND finished_at IS NULL`).Scan(&id); err != nil || id != "run" {
				t.Fatalf("read run metadata = %q, %v", id, err)
			}
			for _, column := range []string{"opening_message", "continuation"} {
				_, err := reader.Exec("SELECT " + column + " FROM planner_run")
				var state interface{ SQLState() string }
				if !errors.As(err, &state) || state.SQLState() != "42501" {
					t.Errorf("select %s = %v, want insufficient privilege", column, err)
				}
			}
		})
	}
}

// Query each accessible application relation through its readable columns so
// a view that copies either private fixture value also fails this test.
func plannerReaderSurfaceMismatch(t *testing.T, reader *sql.DB) string {
	t.Helper()
	// Neither Bosun login needs sequence SELECT, currval or nextval.
	var sequences string
	if err := reader.QueryRow(`SELECT coalesce(string_agg(format('%I.%I',n.nspname,c.relname), ', '), '')
 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
 AND has_schema_privilege(n.oid,'USAGE') AND CASE WHEN c.relkind='S' THEN has_sequence_privilege(c.oid,'SELECT,USAGE,UPDATE') ELSE false END`).Scan(&sequences); err != nil || sequences != "" {
		t.Fatalf("unexpected sequence access %q, err=%v", sequences, err)
	}
	rows, err := reader.Query(`SELECT n.nspname, c.relname, format('%I.%I', n.nspname, c.relname),
 string_agg(quote_ident(a.attname), ', ' ORDER BY a.attname),
 string_agg(a.attname, ' ' ORDER BY a.attname COLLATE "C")
 FROM pg_namespace n JOIN pg_class c ON c.relnamespace=n.oid
 JOIN pg_attribute a ON a.attrelid=c.oid
 WHERE n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
 AND c.relkind IN ('r','p','v','m','f') AND a.attnum > 0 AND NOT a.attisdropped
 AND has_schema_privilege(n.oid,'USAGE') AND has_column_privilege(c.oid,a.attnum,'SELECT')
 GROUP BY n.nspname,c.relname ORDER BY n.nspname COLLATE "C",c.relname COLLATE "C"`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	const plannerColumns = "context_id conversation deduplicated delete_attempts dropped failure final_message finished_at heartbeat_at input_snapshot input_tokens itsaplan_attempt itsaplan_run_id message_id output_tokens processed reply_deadline reply_event_id report_after report_attempts report_status reported_at run_id schedule send_attempts send_started_at session_deleted_at started_at task_id triage_snapshot trigger"
	found := false
	var seenPublic []string
	for rows.Next() {
		var schema, name, relation, projection, names string
		if err := rows.Scan(&schema, &name, &relation, &projection, &names); err != nil {
			t.Fatal(err)
		}
		if schema != "public" {
			t.Errorf("unexpected readable relation %s", relation)
		} else {
			seenPublic = append(seenPublic, name)
		}
		if name == "planner_run" && schema == "public" {
			found = true
			if names != plannerColumns {
				t.Errorf("planner_run readable columns = %s", names)
			}
		}
		var leaked bool
		err := reader.QueryRow("SELECT EXISTS (SELECT FROM (SELECT "+projection+" FROM "+relation+") AS r WHERE strpos(row_to_json(r)::text,$1)>0 OR strpos(row_to_json(r)::text,$2)>0)", "private-opening-1684", "private-reply-1684").Scan(&leaked)
		if err != nil || leaked {
			t.Errorf("scan %s for conversation text: leaked=%t, err=%v", relation, leaked, err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	const publicRelations = `accepted_actor_call activation_followup admission_read alert_ticket arm_delivery_results
assessment bosun_request bosun_request_status cancellation ci_head codex_call codex_usage
deferred_fence delivery_attempt delivery_outcome delivery_read escape_scan escaped_defect
fix_verdict github_consumer_checkpoint github_fact github_receipt goal_reply_wake grant_block hold_ruling human_gate_attempt
human_gate_issue joe_decision merge_lesson notify_attempt outbox outbox_kind
pending_merge_review planner_pending planner_proposal planner_run planner_run_history planner_schedule planner_tracker_attempt planner_tracker_history
pr_delivery_results pull_request quota_read reaper_writer recovery_hold renovate_attempt
renovate_major repo_binding review_event review_verdict run schema_migrations
scoped_worker_fence session_deletion session_merge session_merge_scan status_read
stopped_pr_attempt storyboard_delivery storyboard_messages storyboard_prose_messages
storyboard_pull_requests storyboard_reviews storyboard_run_usage task_metadata_read task_transcript triage_action
triage_card triage_digest triage_index triage_override triage_read triage_report triage_run unassigned_worker_loss
work_item worker_deletion worker_fence worker_pool_capacity writer`
	if !found {
		t.Error("planner_run missing from readable relations")
	}
	return inventoryMismatch(seenPublic, strings.Fields(publicRelations))
}

func inventoryMismatch(seenPublic, want []string) string {
	if slices.Equal(seenPublic, want) {
		return ""
	}
	var added, missing []string
	for _, name := range seenPublic {
		if !slices.Contains(want, name) {
			added = append(added, name)
		}
	}
	for _, name := range want {
		if !slices.Contains(seenPublic, name) {
			missing = append(missing, name)
		}
	}
	return fmt.Sprintf("readable public inventory mismatch: added %v, missing %v", added, missing)
}

func TestInventoryMismatch(t *testing.T) {
	owner, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	// Renaming preserves the grants and produces both kinds of drift.
	if _, err := owner.Exec("ALTER TABLE triage_report RENAME TO renamed_report"); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"bosun_reader", "bosun_gloves_reader"} {
		t.Run(role, func(t *testing.T) {
			got := plannerReaderSurfaceMismatch(t, pgtest.AsRole(t, owner, role))
			if got != "readable public inventory mismatch: added [renamed_report], missing [triage_report]" {
				t.Fatalf("unexpected diagnostic %q", got)
			}
		})
	}
}

func testConfirmedPlannerHistory(t *testing.T, owner *sql.DB) {
	t.Helper()
	write := func(query string) {
		t.Helper()
		if _, err := owner.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	reader := pgtest.AsRole(t, owner, "factory_reader")
	var protected int
	if err := reader.QueryRow(`SELECT count(*) FROM pg_catalog.pg_class
		WHERE oid IN ('public.planner_run_history'::regclass, 'public.planner_tracker_history'::regclass)
		AND relkind='r' AND public.factory_reader_policy_effective(oid, current_user)`).Scan(&protected); err != nil || protected != 2 {
		t.Fatalf("planner history tables with effective reader policies = %d, %v", protected, err)
	}
	check := func(want int) {
		t.Helper()
		for _, relation := range []string{"planner_run_history", "planner_proposal", "planner_tracker_history"} {
			var got int
			err := reader.QueryRow("SELECT count(*) FROM " + relation + " WHERE run_id='itsaplan-900'").Scan(&got)
			if err != nil || got != want {
				t.Fatalf("%s count = %d, want %d: %v", relation, got, want, err)
			}
		}
	}
	write(`INSERT INTO planner_run(run_id,itsaplan_run_id,schedule,finished_at) VALUES ('itsaplan-900',900,'reader-test',now());
		INSERT INTO planner_proposal(run_id,fingerprint,disposition,issue_key,issue_id)
		VALUES ('itsaplan-900','proposal','joe','HOME-22',22);
		INSERT INTO planner_tracker_attempt(run_id,fingerprint,operation,resource,writer_epoch)
		VALUES ('itsaplan-900','proposal','GetIssue','22',1)`)
	check(0)
	write(`INSERT INTO factory_private.issue_withheld(issue_key,issue_id,withheld) VALUES ('HOME-22',22,false)`)
	check(1)
	// Holding either projection against writers must not block maintenance of
	// the other. A second connection exercises both lock directions.
	for _, pair := range []struct{ locked, update string }{
		{"planner_run_history", "UPDATE planner_tracker_attempt SET attempts=2 WHERE run_id='itsaplan-900'"},
		{"planner_tracker_history", "UPDATE planner_run SET output_tokens=42 WHERE run_id='itsaplan-900'"},
	} {
		func() {
			tx, err := owner.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.Exec("LOCK TABLE " + pair.locked + " IN EXCLUSIVE MODE"); err != nil {
				t.Fatal(err)
			}
			write("SET LOCAL lock_timeout='1s'; " + pair.update)
		}()
	}
	var current bool
	if err := reader.QueryRow(`SELECT r.output_tokens=42 AND a.attempts=2 FROM planner_run_history r
		JOIN planner_tracker_history a USING(run_id) WHERE r.run_id='itsaplan-900'`).Scan(&current); err != nil || !current {
		t.Fatalf("projection did not follow source updates: %v", err)
	}
	write(`UPDATE planner_tracker_attempt SET resource='23' WHERE run_id='itsaplan-900'`)
	check(0)
	write(`UPDATE planner_tracker_attempt SET resource='22' WHERE run_id='itsaplan-900'`)
	check(1)
	// Session creation can return the planner request ID with a ctx- prefix.
	// This digest starts with a digit, which looks like an issue number.
	write(`UPDATE planner_run SET context_id='ctx-planner-' ||
		encode(sha256(convert_to(run_id,'UTF8')), 'hex') WHERE run_id='itsaplan-900'`)
	check(1)
	write(`UPDATE planner_run SET context_id='ctx-planner-3-HOME-999' WHERE run_id='itsaplan-900'`)
	check(0)
	write(`UPDATE planner_run SET context_id=NULL WHERE run_id='itsaplan-900'`)
	write(`UPDATE factory_private.issue_withheld SET withheld=true WHERE issue_id=22`)
	check(0)
	write(`UPDATE factory_private.issue_withheld SET withheld=false WHERE issue_id=22;
		UPDATE planner_run SET input_snapshot='{"private":"original"}' WHERE run_id='itsaplan-900'`)
	check(0)
	// Reapply the migration over populated history and roll back its transaction.
	// Both the candidate schema and the previous schema must see the full snapshot.
	ctx := context.Background()
	tx, err := owner.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := migrations.DropReaderPolicies(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`DROP FUNCTION factory_private.sync_planner_run_history(), factory_private.sync_planner_tracker_history() CASCADE;
		DROP TABLE planner_tracker_history, planner_run_history;
		DROP FUNCTION factory_private.planner_run_visible(text), factory_private.planner_text_confirmed(text);
		DROP FUNCTION factory_reader_relations();
		ALTER FUNCTION factory_reader_base_relations() RENAME TO factory_reader_relations`); err != nil {
		t.Fatal(err)
	}
	body, err := migrations.Body("HOME-1413_planner_history")
	if err != nil {
		t.Fatal(err)
	}
	if err := migrations.RunMigration(ctx, tx, body); err != nil {
		t.Fatal(err)
	}
	var preserved bool
	if err := tx.QueryRow(`SELECT input_snapshot = '{"private":"original"}'::jsonb FROM planner_run WHERE run_id='itsaplan-900'`).Scan(&preserved); err != nil || !preserved {
		t.Fatalf("migration changed connector snapshot: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var original string
	if err := owner.QueryRow(`SELECT input_snapshot->>'private' FROM planner_run WHERE run_id='itsaplan-900'`).Scan(&original); err != nil || original != "original" {
		t.Fatalf("connector snapshot = %q, %v", original, err)
	}
}

func TestApplyFillsLedgerGapOnce(t *testing.T) {
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const version = "HOME-1718_outbox_first_attempt"
	if _, err := db.Exec("ALTER TABLE outbox DROP COLUMN first_attempt_at"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DELETE FROM schema_migrations WHERE version = $1", version); err != nil {
		t.Fatal(err)
	}
	for pass := 1; pass <= 2; pass++ {
		if err := migrations.Apply(context.Background(), db); err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		// Resolving the restored column also checks that Apply ran the body.
		if _, err := db.Exec("SELECT first_attempt_at FROM outbox LIMIT 0"); err != nil {
			t.Fatal(err)
		}
		var recorded bool
		if err := db.QueryRow("SELECT EXISTS (SELECT FROM schema_migrations WHERE version = $1)", version).Scan(&recorded); err != nil || !recorded {
			t.Fatalf("pass %d recorded = %v, err = %v", pass, recorded, err)
		}
	}
}

func TestInventoryMismatchBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name       string
		seen, want []string
		message    string
	}{
		{"empty", nil, []string{}, ""},
		{"unexpected only", []string{"a", "b"}, nil, "readable public inventory mismatch: added [a b], missing []"},
		{"missing only", nil, []string{"a", "b"}, "readable public inventory mismatch: added [], missing [a b]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := inventoryMismatch(tc.seen, tc.want); got != tc.message {
				t.Errorf("got %q, want %q", got, tc.message)
			}
		})
	}
}
