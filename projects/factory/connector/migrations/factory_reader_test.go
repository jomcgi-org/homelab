package migrations_test

import (
	"context"
	"database/sql"
	"sort"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
	"github.com/jomcgi/homelab/projects/factory/connector/migrations"
)

// issueColumns name an issue, or a row that hangs from one: a table with any
// of them can hold an embargoed row (HOME-1163).
var issueColumns = []string{
	"issue_key", "issue_id", "work_item_id", "work_id", "run_id", "round_run_id",
	"pull_request_id", "attempt_id", "delivery_attempt_id", "target_attempt_id",
	"call_id", "gate_id", "binding_name", "target", "namespace", "kagent_namespace", "atespace",
}

// notEmbargoed are the tables with such a column that factory_reader reads
// with no embargo policy, and why none of their rows is embargoed work.
var notEmbargoed = map[string]string{
	"planner_schedule":        "schedule config: its namespace is the planner's",
	"planner_run":             "planner runs over the HOME board; run_id is the planner's own ID",
	"planner_tracker_attempt": "the planner's tracker writes into HOME; run_id is a planner run",
}

// unfilteredViews are the owner-run views with no embargo filter that
// factory_reader may read, and why they show no embargoed row. Every other
// unfiltered view is unreadable to it; the HOME storyboard views stay so
// until #9106 filters them.
var unfilteredViews = map[string]string{
	"arm_delivery_results": "aggregates pr_delivery_results, which filters",
	"triage_run":           "planner runs: no issue key or text",
}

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

// TestEveryIssueTableCarriesTheEmbargo is the catalog guard for
// factory_reader (HOME-1163): every table with an issue column carries its
// embargo policy, and every owner-run view it reads filters for it, unless
// the lists above say why not. A new table or view fails here until
// factory_reader_provision covers it or the list names it; until then the
// provision withholds it from the login.
func TestEveryIssueTableCarriesTheEmbargo(t *testing.T) {
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	uncovered := names(t, db, `SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p')
   AND EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attnum > 0
               AND NOT a.attisdropped AND a.attname = ANY ($1))
   AND NOT EXISTS (SELECT 1 FROM pg_policies p WHERE p.schemaname = 'public' AND p.tablename = c.relname
                   AND p.policyname = 'factory_reader_embargo' AND 'factory_reader' = ANY (p.roles))
 ORDER BY 1`, "{"+strings.Join(issueColumns, ",")+"}")
	var listed []string
	for name := range notEmbargoed {
		listed = append(listed, name)
	}
	sort.Strings(listed)
	if strings.Join(uncovered, ",") != strings.Join(listed, ",") {
		t.Errorf("tables with an issue column and no factory_reader embargo = %v, want only %v", uncovered, listed)
	}
	unfiltered := names(t, db, `SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname = 'public' AND c.relkind IN ('v', 'm')
   AND NOT public.factory_reader_view_filters(c.oid)
   AND has_table_privilege('factory_reader', c.oid, 'SELECT') ORDER BY 1`)
	listed = listed[:0]
	for name := range unfilteredViews {
		listed = append(listed, name)
	}
	sort.Strings(listed)
	if strings.Join(unfiltered, ",") != strings.Join(listed, ",") {
		t.Errorf("views factory_reader reads without the embargo filter = %v, want only %v", unfiltered, listed)
	}
	// Each filtered view is a security_barrier view, so no caller predicate
	// runs before its filter.
	open := names(t, db, `SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname = 'public' AND c.relkind = 'v'
   AND position('factory_reader_embargo_applies' IN pg_get_viewdef(c.oid)) > 0
   AND NOT coalesce('security_barrier=true' = ANY (c.reloptions), false) ORDER BY 1`)
	if len(open) != 0 {
		t.Errorf("filtered views without security_barrier: %v", open)
	}
}

// TestALaterMigrationLeavesNothingUnfiltered covers a later migration that
// replaces a wrapped view with its unfiltered text and adds a table with an
// issue column and a view over it (HOME-1163). applyOne runs
// ProvisionReaders in the migration's transaction, so at commit the view
// filters again and factory_reader cannot read the new table or view.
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
CREATE VIEW later_view AS SELECT title FROM bosun_request`); err != nil {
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
	if got := names(t, reader, `SELECT title FROM bosun_request_status ORDER BY id`); strings.Join(got, ",") != "visible" {
		t.Errorf("factory_reader reads bosun_request_status = %v", got)
	}
	for _, rel := range []string{"later_issue", "later_view"} {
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
