package migrations_test

import (
	"context"
	"database/sql"
	"regexp"
	"strings"
	"testing"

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
// row to a work item, run or attempt (a foreign key to work_item, run or
// delivery_attempt; an integer column named like one; or the table's own
// id when it is one of those three), with the predicate it needs and the
// table's factory_reader policy qual.
const linkQuery = `SELECT l.relname::text, a.attname::text,
       CASE coalesce(fk.target, CASE WHEN a.attname = 'id' THEN l.relname::text
                                     WHEN a.attname ~ '(^|_)run_id$' THEN 'run'
                                     WHEN a.attname ~ 'attempt_id$' THEN 'delivery_attempt'
                                     ELSE 'work_item' END)
            WHEN 'work_item' THEN 'factory_reader_work_item_visible'
            WHEN 'run' THEN 'factory_reader_run_visible'
            ELSE 'factory_reader_attempt_visible' END,
       coalesce(p.qual, '')
 FROM public.factory_reader_relations() AS l
 JOIN pg_class AS c ON c.relname = l.relname AND c.relnamespace = 'public'::regnamespace
 JOIN pg_attribute AS a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
 LEFT JOIN LATERAL (SELECT ft.relname::text AS target FROM pg_constraint AS k
   JOIN pg_class AS ft ON ft.oid = k.confrelid
   WHERE k.conrelid = c.oid AND k.contype = 'f' AND k.conkey = ARRAY[a.attnum]
     AND ft.relname IN ('work_item', 'run', 'delivery_attempt')) AS fk ON true
 LEFT JOIN pg_policies AS p ON p.schemaname = 'public' AND p.tablename = l.relname
   AND p.policyname = 'factory_reader_embargo'
 WHERE l.rule = 'embargo policy'
   AND (fk.target IS NOT NULL
        OR (a.attname = 'id' AND l.relname IN ('work_item', 'run', 'delivery_attempt'))
        OR (a.atttypid IN ('int8'::regtype, 'int4'::regtype)
            AND (a.attname ~ '(^|_)run_id$' OR a.attname ~ 'attempt_id$' OR a.attname IN ('work_item_id', 'work_id'))))
 ORDER BY 1, 2`

type querier interface {
	Query(string, ...any) (*sql.Rows, error)
}

// unguardedLinks returns each link column whose policy does not call its
// predicate on it, and the number of link columns seen.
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
		var table, column, predicate, qual string
		if err := rows.Scan(&table, &column, &predicate, &qual); err != nil {
			t.Fatal(err)
		}
		seen++
		call := regexp.MustCompile(predicate + `\((\w+\.)?` + regexp.QuoteMeta(column) + `\)`)
		if !call.MatchString(qual) {
			bad = append(bad, table+"."+column+" needs "+predicate)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return bad, seen
}

// TestEveryLinkUsesTheVisibilityPredicate is HOME-1163's catalog guard for
// the delivery chain: every factory_reader policy that follows a column to
// a work item, run or attempt calls the matching predicate
// (factory_reader_work_item_visible, factory_reader_run_visible or
// factory_reader_attempt_visible) on that column, never a local check. A
// policy that drops the call fails here.
func TestEveryLinkUsesTheVisibilityPredicate(t *testing.T) {
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	bad, seen := unguardedLinks(t, db)
	if len(bad) != 0 {
		t.Errorf("policies that skip a visibility predicate: %v", bad)
	}
	// The links this store has today: work_item.id, turn and synced
	// attempts; run.id, work_item_id; delivery_attempt.id, run_id;
	// codex_call.delivery_attempt_id; the work_item_id of pull_request,
	// delivery_outcome and merge_lesson; review_event.round_run_id.
	if seen < 12 {
		t.Errorf("saw %d link columns, want at least 12", seen)
	}
	// The guard catches a policy that follows round_run_id without the run
	// predicate.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback() //nolint:errcheck // the change is only for this check
	if _, err := tx.Exec(`ALTER POLICY factory_reader_embargo ON public.review_event
 USING (round_run_id IS NULL OR EXISTS (SELECT 1 FROM public.run AS r WHERE r.id = round_run_id))`); err != nil {
		t.Fatal(err)
	}
	if bad, _ := unguardedLinks(t, tx); strings.Join(bad, ",") != "review_event.round_run_id needs factory_reader_run_visible" {
		t.Errorf("guard on a local run check = %v", bad)
	}
}
