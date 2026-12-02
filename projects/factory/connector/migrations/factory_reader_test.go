package migrations_test

import (
	"context"
	"database/sql"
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
// listed under a row policy or a filtering view meets that rule; and the
// login holds a privilege on exactly the allowed relations and no default
// privilege. A new table or view fails here until someone classifies it;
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
		{"embargo policy entries without factory_reader's policy", `SELECT l.relname FROM public.factory_reader_relations() AS l
 WHERE l.rule = 'embargo policy' AND NOT EXISTS (SELECT 1 FROM pg_policies p WHERE p.schemaname = 'public'
   AND p.tablename = l.relname AND p.policyname = 'factory_reader_embargo' AND 'factory_reader' = ANY (p.roles))
 ORDER BY 1`},
		{"filtered view entries that do not filter", `SELECT l.relname FROM public.factory_reader_relations() AS l
 WHERE l.rule = 'filtered view' AND NOT public.factory_reader_view_filters(('public.' || quote_ident(l.relname))::regclass)
 ORDER BY 1`},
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
	} {
		if got := names(t, db, c.query); len(got) != 0 {
			t.Errorf("%s: %v", c.what, got)
		}
	}
}

// TestALaterMigrationLeavesNothingUnfiltered covers a later migration that
// replaces a wrapped view with its unfiltered text, adds a table with an
// issue column and a view over it, and grants factory_reader a table in a
// schema of its own (HOME-1163). applyOne runs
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
CREATE VIEW later_view AS SELECT title FROM bosun_request;
CREATE SCHEMA later_private;
CREATE TABLE later_private.secret (issue_key text);
INSERT INTO later_private.secret VALUES ('INTSEC-9');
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
	if got := names(t, reader, `SELECT title FROM bosun_request_status ORDER BY id`); strings.Join(got, ",") != "visible" {
		t.Errorf("factory_reader reads bosun_request_status = %v", got)
	}
	// A table in another schema loses even the grants the migration gave.
	for _, rel := range []string{"later_issue", "later_view", "later_private.secret"} {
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
