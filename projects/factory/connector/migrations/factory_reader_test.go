package migrations_test

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
	"github.com/jomcgi/homelab/projects/factory/connector/migrations"
)

func names(t *testing.T, db *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := db.Query(query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

// TestEveryRelationIsClassified is the catalog guard for factory_reader
// (HOME-1163). Every factory_connector relation is in the reviewed
// allowlist factory_reader_relations, and every entry exists; each one
// listed under a row policy has it; and the login holds a privilege on
// exactly the allowed relations, no default privilege, and is a member of
// no role. A new table or view fails here until someone classifies it;
// until then the provision withholds it.
func TestEveryRelationIsClassified(t *testing.T) {
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, c := range []struct{ what, query string }{
		{"relations not in factory_reader_relations", `SELECT c.relname FROM pg_class c
 JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
   AND c.relname NOT IN (SELECT relname FROM public.factory_reader_relations()) ORDER BY 1`},
		{"factory_reader_relations entries with no relation", `SELECT l.relname FROM public.factory_reader_relations() AS l
 WHERE to_regclass('public.' || quote_ident(l.relname)) IS NULL ORDER BY 1`},
		{"embargo policy entries without factory_reader's effective policy", `SELECT l.relname FROM public.factory_reader_relations() AS l
 WHERE l.rule = 'embargo policy'
   AND NOT public.factory_reader_policy_effective(('public.' || quote_ident(l.relname))::regclass, 'factory_reader')
 ORDER BY 1`},
		{"embargo policy entries without a reviewed rule, or rules without an entry", `SELECT coalesce(l.relname, r.tbl) FROM
 (SELECT relname FROM public.factory_reader_relations() WHERE rule = 'embargo policy') AS l
 FULL JOIN public.factory_reader_rules() AS r ON r.tbl = l.relname
 WHERE l.relname IS NULL OR r.tbl IS NULL ORDER BY 1`},
		{"relations factory_reader may use outside the allowlist, in any non-system schema", `SELECT n.nspname || '.' || c.relname FROM pg_class c
 JOIN pg_namespace n ON n.oid = c.relnamespace
 LEFT JOIN public.factory_reader_relations() AS l ON n.nspname = 'public' AND l.relname = c.relname
 WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
   AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp\_%'
   AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
   AND (l.rule IS NULL OR l.rule = 'withheld')
   AND (has_any_column_privilege('factory_reader', c.oid, 'SELECT, INSERT, UPDATE, REFERENCES')
        OR has_table_privilege('factory_reader', c.oid, 'DELETE, TRUNCATE, TRIGGER')) ORDER BY 1`},
		{"allowlisted relations factory_reader cannot read", `SELECT l.relname FROM public.factory_reader_relations() AS l
 WHERE l.rule <> 'withheld'
   AND NOT has_table_privilege('factory_reader', ('public.' || quote_ident(l.relname))::regclass, 'SELECT') ORDER BY 1`},
		{"default privileges for factory_reader", `SELECT d.defaclobjtype::text FROM pg_default_acl d, aclexplode(d.defaclacl) a
 WHERE a.grantee = 'factory_reader'::regrole`},
		{"roles factory_reader is a member of", `SELECT m.roleid::regrole::text FROM pg_auth_members m
 WHERE m.member = 'factory_reader'::regrole`},
	} {
		if got := names(t, db, c.query); len(got) != 0 {
			t.Errorf("%s: %v", c.what, got)
		}
	}
}

// TestALaterMigrationLeavesNothingUnfiltered covers a later migration that
// replaces a withheld view, adds a table with an issue column and a view
// over it, and grants factory_reader those and a table in a schema of its
// own (HOME-1163). applyOne runs ProvisionReaders in the migration's
// transaction, so at commit factory_reader reads none of them.
func TestALaterMigrationLeavesNothingUnfiltered(t *testing.T) {
	ctx := context.Background()
	dsn := pgtest.NewDB(t)
	owner, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if _, err := owner.Exec(`INSERT INTO bosun_request
 (guild_id, channel_id, message_id, author_id, title, description, issue_id, issue_key, state)
 VALUES ('1', '2', '10', '4', 'visible', 'd', 1, 'HOME-1', 'filed'),
        ('1', '2', '11', '4', 'hidden', 'd', 7, 'INTSEC-7', 'filed')`); err != nil {
		t.Fatal(err)
	}
	tx, err := owner.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	if _, err := tx.Exec(`CREATE OR REPLACE VIEW public.bosun_request_status WITH (security_barrier = true) AS
SELECT r.id, r.guild_id, r.channel_id, r.message_id, r.title, r.state,
       r.issue_key, r.column_name, r.created_at, r.filed_at, r.finished_at,
       r.replied_at, item.state AS work_state, pr.number AS pr_number,
       pr.state AS pr_state, pr.merged_at
FROM public.bosun_request AS r
LEFT JOIN public.work_item AS item ON item.issue_id = r.issue_id
LEFT JOIN public.pull_request AS pr ON pr.work_item_id = item.id
WHERE r.agent = 'homelab'
   OR session_user IN ('factory_connector', 'factory_bosun_requests', 'bosun_gloves_reader');
CREATE TABLE later_issue (issue_key text);
INSERT INTO later_issue VALUES ('INTSEC-9');
CREATE VIEW later_view AS SELECT title FROM bosun_request;
CREATE SCHEMA later_private;
CREATE TABLE later_private.secret (issue_key text);
INSERT INTO later_private.secret VALUES ('INTSEC-9');
GRANT SELECT ON bosun_request_status, later_issue, later_view TO factory_reader;
GRANT USAGE ON SCHEMA later_private TO factory_reader;
GRANT SELECT ON later_private.secret TO factory_reader;
GRANT SELECT (issue_key) ON later_private.secret TO factory_reader`); err != nil {
		t.Fatal(err)
	}
	if made, err := migrations.ProvisionReaders(ctx, tx); err != nil || made == 0 {
		t.Fatalf("provision in the migration = %d, %v", made, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	reader, err := sql.Open("postgres", strings.Replace(dsn, "user=factory_connector", "user=factory_reader", 1))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	// Each loses the grants the migration gave, in any schema.
	for _, rel := range []string{"bosun_request_status", "later_issue", "later_view", "later_private.secret"} {
		var n int
		if err := reader.QueryRow(`SELECT count(*) FROM ` + rel).Scan(&n); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("factory_reader reads %s: %d, %v", rel, n, err)
		}
	}
	// bosun_reader still reads every homelab request through the view.
	normal, err := sql.Open("postgres", strings.Replace(dsn, "user=factory_connector", "user=bosun_reader", 1))
	if err != nil {
		t.Fatal(err)
	}
	defer normal.Close()
	if got := names(t, normal, `SELECT title FROM bosun_request_status ORDER BY id`); strings.Join(got, ",") != "visible,hidden" {
		t.Errorf("bosun_reader reads bosun_request_status = %v", got)
	}
}

// linkQuery lists, for each embargo-policy table, every column that links a
// row to another table a policy must check: a foreign key to work_item,
// run, delivery_attempt, pull_request, codex_call or joe_decision; an
// integer column named like one; or the table's own id when it is a
// delivery-chain table. Each row has the table's factory_reader policy qual.
const linkQuery = `SELECT l.relname::text, a.attname::text,
       coalesce(fk.target, CASE WHEN a.attname = 'id' THEN l.relname::text
                                WHEN a.attname ~ '(^|_)run_id$' THEN 'run'
                                WHEN a.attname ~ 'attempt_id$' THEN 'delivery_attempt'
                                ELSE 'work_item' END),
       coalesce(p.qual, '')
 FROM public.factory_reader_relations() AS l
 JOIN pg_class AS c ON c.relname = l.relname AND c.relnamespace = 'public'::regnamespace
 JOIN pg_attribute AS a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
 LEFT JOIN LATERAL (SELECT ft.relname::text AS target FROM pg_constraint AS k
   JOIN pg_class AS ft ON ft.oid = k.confrelid
   WHERE k.conrelid = c.oid AND k.contype = 'f' AND k.conkey = ARRAY[a.attnum]
     AND ft.relname IN ('work_item', 'run', 'delivery_attempt', 'pull_request', 'codex_call', 'joe_decision')) AS fk ON true
 LEFT JOIN pg_policies AS p ON p.schemaname = 'public' AND p.tablename = l.relname
   AND p.policyname = 'factory_reader_embargo'
 WHERE l.rule = 'embargo policy'
   AND (fk.target IS NOT NULL
        OR (a.attname = 'id' AND l.relname IN ('work_item', 'run', 'delivery_attempt'))
        OR (a.atttypid IN ('int8'::regtype, 'int4'::regtype)
            AND (a.attname ~ '(^|_)run_id$' OR a.attname ~ 'attempt_id$' OR a.attname IN ('work_item_id', 'work_id'))))
 ORDER BY 1, 2`

// linkCheck is the test, as PostgreSQL prints it, that a policy must apply
// to a link column (%[1]s) for each linked table.
var linkCheck = map[string]string{
	"work_item":        `%[1]s IN \( SELECT factory_reader_visible_work_items\(\)`,
	"run":              `%[1]s IN \( SELECT factory_reader_visible_runs\(\)`,
	"delivery_attempt": `%[1]s IN \( SELECT factory_reader_visible_attempts\(\)`,
	"pull_request": `%[1]s IN \( SELECT p\.id\s+FROM pull_request p\s+WHERE \(p\.work_item_id IN \( SELECT ` +
		`factory_reader_visible_work_items\(\)`,
	"codex_call":   `factory_reader_call_attempt\(%[1]s\) IN \( SELECT factory_reader_visible_attempts\(\)`,
	"joe_decision": `EXISTS \( SELECT 1\s+FROM joe_decision d\s+WHERE \(d\.id = (\w+\.)?%[1]s\)`,
}

// coveredByOwnSet are parent links that a delivery-chain table's own set
// checks: factory_reader_visible_work_items requires the turn and synced
// attempts to be the work item's own, factory_reader_visible_runs takes only
// runs of visible work items, and factory_reader_visible_attempts only
// attempts of visible runs. The policy tests the row's id against that set.
var coveredByOwnSet = map[string]bool{
	"work_item.turn_attempt_id":   true,
	"work_item.synced_attempt_id": true,
	"run.work_item_id":            true,
	"delivery_attempt.run_id":     true,
}

// notAFactoryLink is the reviewed allowlist of integer columns, by exact
// table.column, whose name matches a run link but that point at no factory
// table, each with its reason. Only these skip the run check; any other
// column named like a run link still needs it.
// TestEveryLinkUsesTheVisibilityPredicate checks that each entry exists
// and has no foreign key.
var notAFactoryLink = map[string]string{
	"planner_run.itsaplan_run_id": "itsaplan's agent run ID (HOME-1169), not a factory run",
}

// splitTop splits s at sep where no parenthesis is open.
func splitTop(s, sep string) []string {
	var out []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
		}
		if depth == 0 && strings.HasPrefix(s[i:], sep) {
			out = append(out, s[start:i])
			start = i + len(sep)
			i += len(sep) - 1
		}
	}
	return append(out, s[start:])
}

// unwrap strips parentheses that enclose all of s.
func unwrap(s string) string {
	for {
		s = strings.TrimSpace(s)
		if !strings.HasPrefix(s, "(") || !strings.HasSuffix(s, ")") {
			return s
		}
		depth := 0
		for i := 0; i < len(s); i++ {
			if s[i] == '(' {
				depth++
			} else if s[i] == ')' {
				depth--
			}
			if depth == 0 && i < len(s)-1 {
				return s
			}
		}
		s = s[1 : len(s)-1]
	}
}

// guarded reports whether qual applies check to column as a top-level
// conjunct: the check alone, or "column IS NULL OR check". A check under
// any other OR, or under NOT, does not count.
func guarded(qual, column, check string) bool {
	call := regexp.MustCompile(`^` + fmt.Sprintf(check, `(\w+\.)?`+regexp.QuoteMeta(column)))
	isNull := regexp.MustCompile(`^(\w+\.)?` + regexp.QuoteMeta(column) + ` IS NULL$`)
	for _, conjunct := range splitTop(unwrap(qual), " AND ") {
		parts := splitTop(unwrap(conjunct), " OR ")
		switch {
		case len(parts) == 1 && call.MatchString(unwrap(parts[0])):
			return true
		case len(parts) == 2 && isNull.MatchString(unwrap(parts[0])) && call.MatchString(unwrap(parts[1])):
			return true
		}
	}
	return false
}

type querier interface {
	Query(string, ...any) (*sql.Rows, error)
}

// unguardedLinks returns each link column whose policy does not apply the
// matching check to it, and the number of link columns seen.
func unguardedLinks(t *testing.T, q querier) ([]string, int) {
	t.Helper()
	rows, err := q.Query(linkQuery)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var bad []string
	seen := 0
	for rows.Next() {
		var table, column, target, qual string
		if err := rows.Scan(&table, &column, &target, &qual); err != nil {
			t.Fatal(err)
		}
		seen++
		if coveredByOwnSet[table+"."+column] && guarded(qual, "id", linkCheck[table]) {
			continue
		}
		if _, ok := notAFactoryLink[table+"."+column]; ok && target == "run" {
			continue
		}
		check, ok := linkCheck[target]
		if !ok || !guarded(qual, column, check) {
			bad = append(bad, table+"."+column+" needs the "+target+" check")
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return bad, seen
}

// TestEveryLinkUsesTheVisibilityPredicate is HOME-1163's catalog guard for
// the delivery chain: every factory_reader policy that follows a column to
// a work item, run or attempt tests it against the matching set
// (factory_reader_visible_work_items, _runs or _attempts), as a top-level
// condition, never under OR (except "column IS NULL OR") or NOT, and never
// a local check. Links to a pull request, a Codex call or Joe's decision go
// through their own checks. A policy that drops one fails here.
func TestEveryLinkUsesTheVisibilityPredicate(t *testing.T) {
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	bad, seen := unguardedLinks(t, db)
	if len(bad) != 0 {
		t.Errorf("policies that skip a visibility check: %v", bad)
	}
	for link, reason := range notAFactoryLink {
		table, column, _ := strings.Cut(link, ".")
		if reason == "" {
			t.Errorf("%s has no reason", link)
		}
		if got := names(t, db, `SELECT a.attname::text FROM pg_attribute AS a
 WHERE a.attrelid = ('public.' || $1)::regclass AND a.attname = $2 AND NOT a.attisdropped
   AND a.atttypid IN ('int8'::regtype, 'int4'::regtype)`, table, column); len(got) != 1 {
			t.Errorf("%s is no integer column; remove it from notAFactoryLink", link)
		}
		if got := names(t, db, `SELECT k.conname::text FROM pg_constraint AS k
 JOIN pg_attribute AS a ON a.attrelid = k.conrelid AND a.attnum = ANY (k.conkey)
 WHERE k.contype = 'f' AND k.conrelid = ('public.' || $1)::regclass AND a.attname = $2`, table, column); len(got) != 0 {
			t.Errorf("%s has foreign keys %v; it is a factory link", link, got)
		}
	}
	// Another run link on the same table still needs the run check: the
	// allowlist names exact columns.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`ALTER TABLE public.planner_run ADD COLUMN retry_run_id bigint`); err != nil {
		t.Fatal(err)
	}
	if bad, _ := unguardedLinks(t, tx); strings.Join(bad, ",") != "planner_run.retry_run_id needs the run check" {
		t.Errorf("guard with a new planner_run run link = %v", bad)
	}
	_ = tx.Rollback()
	// The links this store has today: work_item.id, turn and synced
	// attempts; run.id, work_item_id; delivery_attempt.id, run_id;
	// codex_call.delivery_attempt_id; codex_usage.call_id; the work_item_id
	// of pull_request, delivery_outcome and merge_lesson; review_verdict's
	// and review_event's pull_request_id; review_event.round_run_id;
	// triage_action.overrides.
	if seen < 16 {
		t.Errorf("saw %d link columns, want at least 16", seen)
	}
	// The guard catches a local run check, and the run check under OR.
	for _, c := range []struct{ policy, want string }{
		{
			`round_run_id IS NULL OR EXISTS (SELECT 1 FROM public.run AS r WHERE r.id = round_run_id)`,
			"review_event.pull_request_id needs the pull_request check,review_event.round_run_id needs the run check",
		},
		{
			`pull_request_id IN (SELECT p.id FROM public.pull_request AS p WHERE p.work_item_id IN (SELECT public.factory_reader_visible_work_items()))
 AND (true OR round_run_id IN (SELECT public.factory_reader_visible_runs()))`,
			"review_event.round_run_id needs the run check",
		},
	} {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`ALTER POLICY factory_reader_embargo ON public.review_event USING (` + c.policy + `)`); err != nil {
			t.Fatal(err)
		}
		if bad, _ := unguardedLinks(t, tx); strings.Join(bad, ",") != c.want {
			t.Errorf("guard on %q = %v", c.policy, bad)
		}
		_ = tx.Rollback()
	}
}

// reviewedColumns is every column factory_reader may read, per allowed
// table, as reviewed for HOME-1163 (the audit table in PR #9098 says which
// short text each row policy scans). A new column fails
// TestReadableColumnsAreReviewed until someone adds it here and, when it
// holds free text, to the table's text scan.
var reviewedColumns = map[string]string{
	"codex_call":       "id atespace session_id actor_uid delivery_attempt_id started_at",
	"codex_usage":      "call_id response_id input_tokens cached_input_tokens output_tokens model service_tier",
	"delivery_attempt": "id run_id seq run_attempt work_item_epoch decision_id kind message_id kagent_namespace kagent_agent context_id task_id state error_class error evidence_uri writer_epoch issues first_sent_at sent_at finished_at context event_count event_at tool_running rendered_prompt guidance_system_prompt model reasoning_effort arm base_sha prompt_hash task_class execution_possible kagent_outcome actual_start_sha start_mismatch placement_waits analysis_main_sha reverted_at",
	"delivery_outcome": "node_id work_item_id number arm task_class guidance_version first_build_minutes rework_minutes review_rounds ci_fix_rounds tokens time_held merged_at merge_sha abandoned reverted_at checked_until metrics_recorded retry_at scan_until",
	"joe_decision":     "id issue_key field new_value rationale old_value guild_id channel_id message_id author_id joe_words verified_at confirmed_at proposal_message_id issue_id field_written_at state refusal attempts retries next_attempt_at proposed_at created_at applied_at note_quote_verified",
	"merge_lesson":     "work_item_id head_sha lesson",
	"planner_proposal": "run_id fingerprint disposition reserved_at closed_at issue_key reproducible title description priority create_started next_attempt filing_stopped issue_id outcome_checked_at",
	// HOME-1169: free text is final_message (a row with it is hidden),
	// failure (shown only as the connector's own message) and the snapshots
	// (copies without entries that name a hidden issue; every key they
	// still name is checked on each read).
	"planner_run":             "run_id schedule started_at finished_at input_tokens output_tokens dropped deduplicated final_message processed itsaplan_run_id itsaplan_attempt trigger message_id context_id task_id send_started_at send_attempts heartbeat_at failure report_status reported_at report_attempts report_after session_deleted_at delete_attempts triage_snapshot named_keys input_snapshot",
	"planner_tracker_attempt": "run_id fingerprint operation resource writer_epoch attempts last_attempt refusals",
	"planner_schedule":        "name namespace ceiling min_interval cooldown per_run low_yield issue_title instructions enabled prompt max_per_day max_per_week max_delegated_per_day decay_enabled",
	"pull_request":            "id work_item_id number node_id head_sha merge_queue_state state created_at updated_at url polled_at enqueued_head_sha ejected_head_sha merge_commit_sha merged_at merge_group_sha human_gate_polled_at held_since held_duration title",
	"repo_binding":            "name owner repo base_branch itsaplan_project kagent_namespace kagent_agent branch_prefix max_engineering_retries updated_at review_merges_since",
	"review_event":            "id pull_request_id github_node_id commit_sha author kind disposition created_at source round_run_id",
	"review_verdict":          "pull_request_id head_sha number conclusion title summary completed_at",
	"run":                     "id agent_key work_item_id issue_id issue_key trigger prompt system_prompt attempt state event_attempt event_offset event_task_id event_task_base last_heartbeat_at seen_visible closed_reason created_at updated_at origin round_head_sha stopped_reason hold_reason hold_since admission_stops input_tokens cached_input_tokens output_tokens provenance_required guidance_system_prompt model reasoning_effort arm base_sha prompt_hash task_class reviewer_message_id outcome_node queue_ci_fix admission_held reviewer_context_id reviewer_task_id",
	"triage_action":           "id run_id op target args reason state_before result attempts applied_at overrides",
	"triage_index":            "issue_key issue_id title priority status blocked_by description_sha256 size summary summary_sha256 rank refreshed_at",
	"work_item":               "id binding_name issue_id issue_key branch agent_key kagent_namespace kagent_agent session_id session_generation epoch engineering_retries state blocked_class blocked_reason created_at updated_at review_rounds turn_attempt_id synced_attempt_id stopped_reason stopped_by stops caller_identity rebase_rounds split_rounds first_arm ci_fix_rounds escalated pr_create_check_at recuts recut_pr recut_head recut_closed granted_rounds",
}

// TestReadableColumnsAreReviewed is the column snapshot for factory_reader
// (HOME-1163): the columns it can read in each allowed table are exactly
// reviewedColumns.
func TestReadableColumnsAreReviewed(t *testing.T) {
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT c.relname::text, string_agg(a.attname::text, ' ' ORDER BY a.attnum)
 FROM public.factory_reader_relations() AS l
 JOIN pg_class AS c ON c.relname = l.relname AND c.relnamespace = 'public'::regnamespace
 JOIN pg_attribute AS a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
 WHERE l.rule <> 'withheld' AND has_column_privilege('factory_reader', c.oid, a.attnum, 'SELECT')
 GROUP BY 1 ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var table, columns string
		if err := rows.Scan(&table, &columns); err != nil {
			t.Fatal(err)
		}
		got[table] = columns
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for table, columns := range got {
		if reviewedColumns[table] != columns {
			t.Errorf("factory_reader reads %s columns %q, reviewed %q", table, columns, reviewedColumns[table])
		}
	}
	for table := range reviewedColumns {
		if _, ok := got[table]; !ok {
			t.Errorf("factory_reader reads no column of reviewed table %s", table)
		}
	}
}

// scaleSeed is a factory-db of today's size and more: 5,000 work items (one
// in fifty INTSEC), 15,000 runs, 30,000 attempts (one in ten with an error
// that names version strings), 30,000 Codex calls with usage, a PR per
// work item, and (HOME-1169) 600 triage planner runs, each with an Index of
// 588 open issues, one in sixty about INTSEC-50, and a proposal with a
// GetIssue call per run.
const scaleSeed = `
INSERT INTO repo_binding (name, owner, repo, base_branch, itsaplan_project, kagent_namespace, kagent_agent, branch_prefix, max_engineering_retries)
 VALUES ('homelab', 'org', 'homelab', 'main', 'HOME', 'factory-r-homelab', 'homelab-codex', 'factory/', 2),
  ('intsec', 'org', 'intsec', 'main', 'INTSEC', 'factory-intsec', 'audit', 'factory/', 2);
INSERT INTO work_item (id, binding_name, issue_id, issue_key, branch, agent_key, kagent_namespace, kagent_agent, session_id, blocked_reason)
 SELECT g, CASE WHEN g % 50 = 0 THEN 'intsec' ELSE 'homelab' END, g,
        CASE WHEN g % 50 = 0 THEN 'INTSEC-' ELSE 'HOME-' END || g, 'factory/x' || g, 'homelab-codex',
        CASE WHEN g % 50 = 0 THEN 'factory-intsec' ELSE 'factory-r-homelab' END, 'homelab-codex', 's' || g,
        'waiting on review of HOME-' || (g + 1)
 FROM generate_series(1, 5000) AS g;
INSERT INTO run (id, agent_key, work_item_id, issue_id, issue_key, trigger, prompt, system_prompt, attempt, state, closed_reason, created_at)
 SELECT g, 'homelab-codex', w.id, w.issue_id, w.issue_key, 'initial', 'prompt', '', 1, 'closed', 'done',
        now() - make_interval(mins => g)
 FROM generate_series(1, 15000) AS g JOIN work_item AS w ON w.id = 1 + (g % 5000);
INSERT INTO delivery_attempt (id, run_id, seq, run_attempt, work_item_epoch, decision_id, kind, message_id,
  kagent_namespace, kagent_agent, context_id, task_id, state, writer_epoch, error, finished_at)
 SELECT g, r.id, 1 + (g - 1) / 15000, 1, 1, 'd' || g, CASE WHEN g <= 15000 THEN 'initial' ELSE 'continuation' END,
        'm' || g, w.kagent_namespace, w.kagent_agent, 'ctx' || g, 't' || g, 'completed', 1,
        CASE WHEN g % 10 = 0 THEN 'exit status 1 after UTF-8 and SHA-256 steps' END, now() - make_interval(secs => g)
 FROM generate_series(1, 30000) AS g JOIN run AS r ON r.id = 1 + ((g - 1) % 15000) JOIN work_item AS w ON w.id = r.work_item_id;
INSERT INTO codex_call (id, atespace, session_id, actor_uid, started_at, delivery_attempt_id)
 SELECT a.id, a.kagent_namespace, lower(a.context_id), 'u', now() - make_interval(secs => a.id), a.id FROM delivery_attempt AS a;
INSERT INTO codex_usage (call_id, response_id, input_tokens, cached_input_tokens, output_tokens, model)
 SELECT id, 'r' || id, 100, 50, 10, 'gpt' FROM codex_call;
INSERT INTO pull_request (id, work_item_id, number, node_id, head_sha, state, created_at, title)
 SELECT id, id, id, 'n' || id, 'h', 'merged', now(), 'feat: change ' || id FROM work_item;
` + plannerScaleSeed + `
ANALYZE work_item, run, delivery_attempt, codex_call, codex_usage, pull_request, repo_binding, planner_run, planner_tracker_attempt;
`

// plannerScaleSeed records 600 planner runs as the trigger leaves them
// after redaction, with the trigger off: redacting each copy at insert
// would make the seed slow. Each Index lists HOME-1 to HOME-600 but the
// INTSEC work items' numbers.
const plannerScaleSeed = `
ALTER TABLE planner_run DISABLE TRIGGER planner_run_named_keys;
INSERT INTO planner_schedule (name, namespace, ceiling, min_interval, cooldown, per_run) VALUES ('triage', 'homelab:triage', 'backlog', '1h', '1h', 5);
INSERT INTO planner_run (run_id, schedule, started_at, finished_at, triage_snapshot, named_keys)
 SELECT 'p' || g, 'triage', now() - make_interval(hours => g), now() - make_interval(hours => g),
        jsonb_build_object('Index', (SELECT jsonb_agg(jsonb_build_array('HOME-' || k, 'title ' || k, 'Todo'))
                                     FROM generate_series(1, 600) AS k WHERE k % 50 <> 0),
                           'Board', jsonb_build_object(CASE WHEN g % 60 = 0 THEN 'INTSEC-50' ELSE 'HOME-' || (1 + g % 49) END, '{}'::jsonb)),
        ARRAY(SELECT 'HOME-' || k FROM generate_series(1, 600) AS k WHERE k % 50 <> 0)
          || CASE WHEN g % 60 = 0 THEN 'INTSEC-50' ELSE 'HOME-' || (1 + g % 49) END
 FROM generate_series(1, 600) AS g;
INSERT INTO factory_private.planner_snapshot (run_id, triage, keys) SELECT run_id, triage_snapshot, named_keys FROM planner_run;
ALTER TABLE planner_run ENABLE TRIGGER planner_run_named_keys;
INSERT INTO planner_proposal (run_id, fingerprint, disposition, issue_key, title)
 SELECT 'p' || g, 'homelab:triage:fp' || g, 'backlog', 'HOME-' || (10000 + g), 'proposal' FROM generate_series(1, 600) AS g;
INSERT INTO planner_tracker_attempt (run_id, fingerprint, operation, resource, writer_epoch)
 SELECT 'p' || g, 'homelab:triage:fp' || g, 'GetIssue', g::text, 1 FROM generate_series(1, 600) AS g;
`

// TestFactoryReaderQueriesFinishWithinTheTimeout covers the row policies'
// cost (HOME-1163): with 15,000 runs, the whole-table counts and the hour
// and day aggregates an agent runs on run, delivery_attempt and
// codex_usage finish within factory-observe's 10 s statement timeout. The
// visibility sets are built once per statement; a per-row check took 35 s
// for the run count, and the planner set took 34 s before its CTEs were
// materialized. Measured on a loaded factory node: each under 2 s.
func TestFactoryReaderQueriesFinishWithinTheTimeout(t *testing.T) {
	dsn := pgtest.NewDB(t)
	owner, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if _, err := owner.Exec(scaleSeed); err != nil {
		t.Fatal(err)
	}
	reader, err := sql.Open("postgres", strings.Replace(dsn, "user=factory_connector", "user=factory_reader", 1))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	reader.SetMaxOpenConns(1)
	if _, err := reader.Exec(`SET statement_timeout = '10s'`); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]int{
		`SELECT count(*) FROM run`:              14700,
		`SELECT count(*) FROM delivery_attempt`: 29400,
		`SELECT count(*) FROM codex_usage`:      29400,
		`SELECT count(*) FROM work_item`:        4900,
		// HOME-1169: not the 10 runs about INTSEC-50; and of the GetIssue
		// calls, also not those for an INTSEC work item's issue ID.
		`SELECT count(*) FROM planner_run`:                                                                             590,
		`SELECT count(*) FROM planner_tracker_attempt`:                                                                 580,
		`SELECT count(*) FROM (SELECT date_trunc('hour', created_at), count(*) FROM run GROUP BY 1) AS h`:              -1,
		`SELECT count(*) FROM (SELECT date_trunc('day', finished_at), count(*) FROM delivery_attempt GROUP BY 1) AS d`: -1,
		`SELECT count(*) FROM (SELECT date_trunc('day', c.started_at), sum(u.input_tokens), sum(u.cached_input_tokens)
 FROM codex_usage AS u JOIN codex_call AS c ON c.id = u.call_id GROUP BY 1) AS u`: -1,
	} {
		start := time.Now()
		var n int
		if err := reader.QueryRow(q).Scan(&n); err != nil {
			t.Errorf("%s: %v after %s", q, err, time.Since(start))
			continue
		}
		t.Logf("%s: %d rows in %s", q, n, time.Since(start))
		if want >= 0 && n != want {
			t.Errorf("%s = %d, want %d", q, n, want)
		}
	}
}

// TestAMigrationMayDropAColumnAPolicyNames covers a later migration that
// drops a column a reader rule names (HOME-1163). A policy depends on each
// column it uses, so RunMigration drops the reader's policies first and
// provisions them again after the SQL, in the same transaction. When the
// migration also removes the column from the rule, it commits with the
// policy made again without it; when a rule still names the column, the
// migration fails and the old policy stays.
func TestAMigrationMayDropAColumnAPolicyNames(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	effective := func() bool {
		t.Helper()
		var ok bool
		if err := db.QueryRow(`SELECT public.factory_reader_policy_effective('public.run'::regclass, 'factory_reader')`).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	migrate := func(body string) error {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback() //nolint:errcheck // no-op after commit
		if err := migrations.RunMigration(ctx, tx, body); err != nil {
			return err
		}
		return tx.Commit()
	}
	// A rule that still names the dropped column fails the migration.
	if err := migrate(`ALTER TABLE run DROP COLUMN hold_reason`); err == nil || !strings.Contains(err.Error(), "hold_reason") {
		t.Fatalf("migration that drops a column a rule names: %v", err)
	}
	if !effective() {
		t.Fatal("the failed migration left run without its embargo policy")
	}
	// The same drop with the rule updated in the migration commits.
	var rules string
	if err := db.QueryRow(`SELECT pg_get_functiondef('public.factory_reader_rules()'::regprocedure)`).Scan(&rules); err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(rules, "closed_reason, hold_reason)", "closed_reason)", 1)
	if updated == rules {
		t.Fatal("run rule does not name hold_reason")
	}
	if err := migrate(updated + ";\nALTER TABLE run DROP COLUMN hold_reason"); err != nil {
		t.Fatalf("migration that drops the column and its rule: %v", err)
	}
	if !effective() {
		t.Fatal("run has no effective embargo policy after the migration")
	}
	var qual string
	if err := db.QueryRow(`SELECT qual FROM pg_policies WHERE tablename = 'run' AND policyname = 'factory_reader_embargo'`).Scan(&qual); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(qual, "hold_reason") || !strings.Contains(qual, "closed_reason") {
		t.Errorf("run policy after the migration = %s", qual)
	}
}

// TestFactoryReaderReadsNoPrivateRelation covers HOME-1169's private
// schema, which TestEveryRelationIsClassified does not list because it is
// outside public: the withheld flags and the full planner snapshots. No
// factory_sql login may use the schema or hold a privilege on any relation
// in it.
func TestFactoryReaderReadsNoPrivateRelation(t *testing.T) {
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, login := range []string{"factory_reader", "bosun_reader", "bosun_gloves_reader"} {
		got := names(t, db, `SELECT c.relname FROM pg_class c
 WHERE c.relnamespace = 'factory_private'::regnamespace AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
   AND (has_any_column_privilege($1, c.oid, 'SELECT, INSERT, UPDATE, REFERENCES')
        OR has_table_privilege($1, c.oid, 'DELETE, TRUNCATE, TRIGGER')) ORDER BY 1`, login)
		if len(got) != 0 {
			t.Errorf("%s holds privileges on factory_private relations %v", login, got)
		}
		var usage bool
		if err := db.QueryRow(`SELECT has_schema_privilege($1, 'factory_private', 'USAGE')`, login).Scan(&usage); err != nil || usage {
			t.Errorf("%s uses factory_private: %v, %v", login, usage, err)
		}
	}
	private := names(t, db, `SELECT c.relname FROM pg_class c
 WHERE c.relnamespace = 'factory_private'::regnamespace AND c.relkind = 'r' ORDER BY 1`)
	if strings.Join(private, ",") != "issue_withheld,planner_snapshot" {
		t.Errorf("factory_private tables = %v", private)
	}
}

// TestAFlagChangeOnlyMarksSnapshotsStale covers the cost of a flag write
// (HOME-1169): the connector writes flags in its writer transaction, so a
// write must not redact planner history there. With 600 triage runs, each
// naming 600 issues, a first published sync, a reason or issue ID change,
// and a flag on a key no run names (HOME-1, a prefix of the named keys)
// mark nothing; a flag on a named key marks the runs that name it, and
// each statement takes well under a second. The connector then redacts
// them in batches (factory_reader_redact_stale).
func TestAFlagChangeOnlyMarksSnapshotsStale(t *testing.T) {
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
ALTER TABLE planner_run DISABLE TRIGGER planner_run_named_keys;
INSERT INTO planner_schedule (name, namespace, ceiling, min_interval, cooldown, per_run) VALUES ('triage', 'homelab:triage', 'backlog', '1h', '1h', 5);
INSERT INTO planner_run (run_id, schedule, started_at, finished_at, triage_snapshot, named_keys)
 SELECT 'p' || g, 'triage', now(), now(),
        jsonb_build_object('Index', (SELECT jsonb_agg(jsonb_build_array('HOME-' || k, 'title ' || k, 'Todo')) FROM generate_series(1000, 1599) AS k)),
        ARRAY(SELECT 'HOME-' || k FROM generate_series(1000, 1599) AS k)
 FROM generate_series(1, 600) AS g;
INSERT INTO factory_private.planner_snapshot (run_id, triage, keys) SELECT run_id, triage_snapshot, named_keys FROM planner_run;
ALTER TABLE planner_run ENABLE TRIGGER planner_run_named_keys;
ANALYZE factory_private.planner_snapshot`); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what, query string
		stale       int
	}{
		{"first sync, all published", `INSERT INTO factory_private.issue_withheld (issue_key, issue_id, withheld)
 SELECT 'HOME-' || k, k, false FROM generate_series(1, 1599) AS k`, 0},
		{"reason only", `UPDATE factory_private.issue_withheld SET reason = 'archived'`, 0},
		{"issue ID only", `UPDATE factory_private.issue_withheld SET issue_id = issue_id + 1`, 0},
		{"flag on a key no run names", `UPDATE factory_private.issue_withheld SET withheld = true WHERE issue_key = 'HOME-1'`, 0},
		{"flag on a named key", `UPDATE factory_private.issue_withheld SET withheld = true WHERE issue_key = 'HOME-1100'`, 600},
	} {
		start := time.Now()
		if _, err := db.Exec(c.query); err != nil {
			t.Fatalf("%s: %v", c.what, err)
		}
		took := time.Since(start)
		t.Logf("%s: %s", c.what, took)
		if took > time.Second {
			t.Errorf("%s took %s", c.what, took)
		}
		var stale int
		if err := db.QueryRow(`SELECT count(*) FROM factory_private.planner_snapshot WHERE stale`).Scan(&stale); err != nil || stale != c.stale {
			t.Errorf("%s: %d stale snapshots, want %d: %v", c.what, stale, c.stale, err)
		}
	}
	// One batch redacts ten runs from their full copies.
	start := time.Now()
	var done int
	if err := db.QueryRow(`SELECT public.factory_reader_redact_stale(10)`).Scan(&done); err != nil || done != 10 {
		t.Fatalf("redacted %d: %v", done, err)
	}
	t.Logf("redact 10 runs: %s", time.Since(start))
	var named, copied, stale int
	if err := db.QueryRow(`SELECT count(*) FILTER (WHERE 'HOME-1100' = ANY (p.named_keys)),
 count(*) FILTER (WHERE p.triage_snapshot::text ~ 'HOME-1100'), count(*) FILTER (WHERE s.stale)
 FROM planner_run AS p JOIN factory_private.planner_snapshot AS s ON s.run_id = p.run_id`).Scan(&named, &copied, &stale); err != nil {
		t.Fatal(err)
	}
	if named != 590 || copied != 590 || stale != 590 {
		t.Errorf("after one batch: %d runs name HOME-1100, %d copies hold it, %d stale; want 590 each", named, copied, stale)
	}
}
