package observe

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
)

const (
	homelabAtespace = "discord-1501965852042330302"
	glovesAtespace  = "discord-unsafe"
)

type atespaceVerifier struct{ atespace string }

func (v atespaceVerifier) Verify(context.Context, string) (actorjwt.Identity, error) {
	return actorjwt.Identity{Subject: "actor/" + v.atespace + "/session-x", Atespace: v.atespace}, nil
}

// factorySQL migrates a database, records one homelab and one gloves-off
// request and two Codex calls as the connector, and returns the tools'
// logins: bosun_reader for normal callers, bosun_gloves_reader for the
// gloves-off atespace.
func factorySQL(t *testing.T) (*FactorySQL, string) {
	t.Helper()
	dsn := pgtest.NewDB(t)
	owner, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { owner.Close() })
	if _, err := owner.Exec(`
INSERT INTO bosun_request(guild_id,channel_id,message_id,author_id,title,description)
 VALUES ('1','2','3','4','Normal request','From the homelab agent.');
INSERT INTO bosun_request(guild_id,channel_id,message_id,author_id,title,description,agent)
 VALUES ('1','2','5','4','Gloves request','From the gloves-off agent.','gloves-off');
INSERT INTO codex_call(id,atespace,session_id,actor_uid,started_at) VALUES
 (1,'factory-r-homelab','s','u','2026-12-01T10:05:00Z'),(2,'factory-r-homelab','s','u','2026-12-01T20:05:00Z');
INSERT INTO codex_usage(call_id,response_id,input_tokens,cached_input_tokens,output_tokens) VALUES
 (1,'r1',1000,460,5),(2,'r2',1000,920,5);
CREATE TABLE big_text (name text PRIMARY KEY, v text NOT NULL);
INSERT INTO big_text VALUES ('3k', repeat('x', 3000)), ('5k', repeat('x', 5000)),
 ('100k', repeat('x', 100000)), ('16m', repeat('x', 16 << 20));`); err != nil {
		t.Fatal(err)
	}
	var name string
	if err := owner.QueryRow(`SELECT current_database()`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	port := regexp.MustCompile(`port=(\d+)`).FindStringSubmatch(dsn)[1]
	login := func(role string) *FactoryDB {
		return &FactoryDB{BaseURL: "postgres://" + role + "@127.0.0.1:" + port + "/postgres?sslmode=disable", ReadTimeout: 5 * time.Second}
	}
	f := &FactorySQL{
		Normal: login("bosun_reader"), GlovesOff: login("bosun_gloves_reader"),
		GlovesOffAtespaces: []string{glovesAtespace}, Databases: []string{name},
	}
	normal, gloves := f.Normal, f.GlovesOff
	t.Cleanup(func() { normal.Close(); gloves.Close() })
	return f, name
}

func titles(t *testing.T, f *FactorySQL, atespace, db, query string) []string {
	t.Helper()
	out, err := f.SQL(context.Background(), atespace, SQLArgs{Database: db, Query: query})
	if err != nil {
		t.Fatalf("%s as %s: %v", query, atespace, err)
	}
	var got []string
	for _, r := range out.Rows {
		got = append(got, r[0].(string))
	}
	return got
}

// TestFactorySQLKeepsGlovesOffRowsFromTheNormalAgent covers HOME-938's
// one-way rule in factory_sql: the normal login never reads a gloves-off
// request, through the table or its status view; the gloves-off login
// reads both rows.
func TestFactorySQLKeepsGlovesOffRowsFromTheNormalAgent(t *testing.T) {
	f, db := factorySQL(t)
	for _, q := range []string{
		`SELECT title FROM bosun_request ORDER BY id`,
		`SELECT title FROM bosun_request_status ORDER BY id`,
	} {
		if got := titles(t, f, homelabAtespace, db, q); strings.Join(got, ",") != "Normal request" {
			t.Errorf("normal %s = %v", q, got)
		}
		if got := titles(t, f, glovesAtespace, db, q); strings.Join(got, ",") != "Normal request,Gloves request" {
			t.Errorf("gloves-off %s = %v", q, got)
		}
	}
	// The status view filters before a caller's predicate: one that fails
	// on the gloves-off title never sees it. The divisor depends on the row,
	// so the planner cannot fold it to a constant error.
	if got := titles(t, f, homelabAtespace, db, `SELECT title FROM bosun_request_status
 WHERE CASE WHEN title = 'Gloves request' THEN 1 / (length(title) - length(title)) ELSE 1 END = 1`); strings.Join(got, ",") != "Normal request" {
		t.Errorf("leaky predicate = %v", got)
	}
	// Neither login reads password verifiers or sampled column values.
	ownerURL := strings.Replace(f.Normal.BaseURL, "bosun_reader@", "factory_connector@", 1)
	owner, err := sql.Open("postgres", strings.Replace(ownerURL, "/postgres?", "/"+db+"?", 1))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if _, err := owner.Exec(`ANALYZE bosun_request`); err != nil {
		t.Fatal(err)
	}
	var se *SQLError
	for _, space := range []string{homelabAtespace, glovesAtespace} {
		for _, q := range []string{
			`SELECT rolname, rolpassword FROM pg_authid`,
			`SELECT stavalues1::text FROM pg_statistic`,
		} {
			if _, err := f.SQL(context.Background(), space, SQLArgs{Database: db, Query: q}); !errors.As(err, &se) || !strings.Contains(se.Message, "permission denied") {
				t.Errorf("%s %s: %v", space, q, err)
			}
		}
	}
	// An atespace outside the gloves-off list reads as the normal agent.
	if got := titles(t, f, "", db, `SELECT title FROM bosun_request`); len(got) != 1 {
		t.Errorf("unknown caller = %v", got)
	}
	// Without a gloves-off login, gloves-off callers get nothing.
	f.GlovesOff = nil
	var pe *ParamError
	if _, err := f.SQL(context.Background(), glovesAtespace, SQLArgs{Database: db, Query: `SELECT 1`}); !errors.As(err, &pe) {
		t.Errorf("no gloves-off login: %v", err)
	}
}

// TestFactorySQLReadsOnly covers the query bounds: one SELECT or WITH
// statement, no writes, a row cap, a statement timeout and the archive
// refused by name.
func TestFactorySQLReadsOnly(t *testing.T) {
	f, db := factorySQL(t)
	ctx := context.Background()

	out, err := f.SQL(ctx, homelabAtespace, SQLArgs{Database: db, Query: `-- cache hit by hour
WITH h AS (SELECT date_trunc('hour', c.started_at, 'UTC') AS hour, sum(u.cached_input_tokens) AS cached, sum(u.input_tokens) AS input
 FROM codex_call c JOIN codex_usage u ON u.call_id = c.id GROUP BY 1)
SELECT hour, round(100.0 * cached / input, 1) AS cache_hit_pct FROM h ORDER BY hour;`})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(out.Columns, ",") != "hour,cache_hit_pct" || len(out.Rows) != 2 || out.Truncated ||
		out.Rows[0][0] != "2026-12-01 10:00:00+00" || out.Rows[0][1] != "46.0" || out.Rows[1][1] != "92.0" {
		t.Fatalf("cache by hour = %+v", out)
	}
	// pgtest's database is SQL_ASCII, where left() counts bytes, so this
	// cut uses ASCII; factory-db's databases are UTF8.
	out, err = f.SQL(ctx, homelabAtespace, SQLArgs{Database: db, Query: `SELECT g, (SELECT v FROM big_text WHERE name = '3k') AS "big ""one""" FROM generate_series(1, 9) g`, Limit: 3})
	if err != nil || len(out.Rows) != 3 || !out.Truncated || out.Rows[0][0] != "1" ||
		out.Rows[0][1] != strings.Repeat("x", MaxSQLCell)+"…[cut]" || out.Columns[1] != `big "one"` {
		t.Fatalf("capped = %+v, %v", out, err)
	}
	// Duplicate column names stay apart: an unnamed SELECT 1, 2 and a
	// join's two ids.
	out, err = f.SQL(ctx, homelabAtespace, SQLArgs{Database: db, Query: `SELECT 1, 2`})
	if err != nil || strings.Join(out.Columns, ",") != "?column?,?column?" || out.Rows[0][0] != "1" || out.Rows[0][1] != "2" {
		t.Fatalf("duplicate names = %+v, %v", out, err)
	}
	out, err = f.SQL(ctx, homelabAtespace, SQLArgs{Database: db, Query: `SELECT a.id, a.title, b.id, b.title FROM bosun_request a JOIN bosun_request b ON b.id = a.id`})
	if err != nil || strings.Join(out.Columns, ",") != "id,title,id,title" || len(out.Rows) != 1 || out.Rows[0][3] != "Normal request" {
		t.Fatalf("join = %+v, %v", out, err)
	}
	// A 16 MiB value is cut on the server, never read whole.
	out, err = f.SQL(ctx, homelabAtespace, SQLArgs{Database: db, Query: `SELECT v::bytea AS b FROM big_text WHERE name = '16m'`})
	if err != nil || len(out.Rows[0][0].(string)) > 3*MaxSQLCell {
		t.Fatalf("large cell = %d, %v", len(out.Rows), err)
	}

	var pe *ParamError
	for _, a := range []SQLArgs{
		{Database: db, Query: `DELETE FROM bosun_request`},
		{Database: db, Query: `SELECT 1; DELETE FROM bosun_request`},
		{Database: db, Query: `SELECT 1) q; COMMIT; DELETE FROM bosun_request; SELECT (1`},
		{Database: db, Query: ""},
		{Database: db, Query: `SELECT 1`, Limit: MaxSQLRows + 1},
		{Database: "postgres", Query: `SELECT 1`},
		{Database: ArchiveDatabase, Query: `SELECT 1`},
		{Database: "itsaplan", Query: `SELECT 1`},
		// They allocate a string as long as their argument.
		{Database: db, Query: `SELECT repeat('x', 900000000)`},
		{Database: db, Query: `SELECT length(pg_catalog.LPAD('x', 900000000))`},
		{Database: db, Query: `SELECT "rpad" ('x', 900000000)`},
		{Database: db, Query: `SELECT repeat/* a comment */('x', 900000000)`},
	} {
		if _, err := f.SQL(ctx, homelabAtespace, a); !errors.As(err, &pe) {
			t.Errorf("%+v: %v", a, err)
		}
	}
	// PostgreSQL refuses writes inside a SELECT, and the gloves-off login has
	// no more power than the normal one.
	var se *SQLError
	for _, space := range []string{homelabAtespace, glovesAtespace} {
		for _, q := range []string{
			`WITH d AS (DELETE FROM bosun_request RETURNING id) SELECT * FROM d`,
			`SELECT set_config('transaction_read_only', 'off', true)`,
			// Complete only inside the wrapper, where it would skip the cell cut.
			"SELECT '1'::text\n" + `) AS factory_sql(c1) UNION ALL SELECT string_agg('x', '') FROM generate_series(1, 3000) UNION ALL SELECT '2'::text FROM (SELECT 1`,
		} {
			if _, err := f.SQL(ctx, space, SQLArgs{Database: db, Query: q}); !errors.As(err, &se) {
				t.Errorf("%s %s: %v", space, q, err)
			}
		}
	}
	// PostgreSQL's error text is capped: a cast error can echo a large value.
	if _, err := f.SQL(ctx, homelabAtespace, SQLArgs{Database: db, Query: `SELECT v::int FROM big_text WHERE name = '5k'`}); !errors.As(err, &se) ||
		len(se.Message) > maxSQLError+len("…[cut]") {
		t.Errorf("long error = %d bytes, %v", len(se.Message), err)
	}
	// lib/pq reads only part of an error over 30,000 bytes, so the connection
	// falls out of step. The read deadline ends the call, and the next call
	// gets a new connection.
	start := time.Now()
	if _, err := f.SQL(ctx, homelabAtespace, SQLArgs{Database: db, Query: `SELECT v::int FROM big_text WHERE name = '100k'`}); err == nil || time.Since(start) > 15*time.Second {
		t.Errorf("huge error = %v after %s", err, time.Since(start))
	}
	if got := titles(t, f, homelabAtespace, db, `SELECT 'after'`); strings.Join(got, ",") != "after" {
		t.Errorf("after a huge error = %v", got)
	}
	f.Timeout = 200 * time.Millisecond
	if _, err := f.SQL(ctx, homelabAtespace, SQLArgs{Database: db, Query: `SELECT pg_sleep(2)`}); !errors.As(err, &se) || !strings.Contains(se.Message, "statement timeout") {
		t.Errorf("timeout: %v", err)
	}
}

// TestFactorySQLReadsTheLoginFileWhenItAppears covers a pod that starts
// before factory-db-setup fills the login Secret: calls fail until the
// mounted file holds a connection string, then work without a restart.
func TestFactorySQLReadsTheLoginFileWhenItAppears(t *testing.T) {
	f, db := factorySQL(t)
	file := filepath.Join(t.TempDir(), "DATABASE_URL")
	f.Normal = &FactoryDB{URLFile: file, ReadTimeout: 5 * time.Second}
	t.Cleanup(f.Normal.Close)
	var pe *ParamError
	if _, err := f.SQL(context.Background(), homelabAtespace, SQLArgs{Database: db, Query: `SELECT 1`}); !errors.As(err, &pe) {
		t.Fatalf("no file: %v", err)
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.SQL(context.Background(), homelabAtespace, SQLArgs{Database: db, Query: `SELECT 1`}); !errors.As(err, &pe) {
		t.Fatalf("empty file: %v", err)
	}
	if err := os.WriteFile(file, []byte(strings.Replace(f.GlovesOff.BaseURL, "bosun_gloves_reader@", "bosun_reader@", 1)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := titles(t, f, homelabAtespace, db, `SELECT title FROM bosun_request`); strings.Join(got, ",") != "Normal request" {
		t.Fatalf("after the file appears = %v", got)
	}
}

// TestFactorySchemaListsTablesAndColumns reads the live catalog.
func TestFactorySchemaListsTablesAndColumns(t *testing.T) {
	f, db := factorySQL(t)
	ctx := context.Background()
	out, err := f.Schema(ctx, homelabAtespace, SchemaArgs{Database: db})
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, x := range out.Tables {
		names[x.Schema+"."+x.Name] = x.Kind
	}
	if names["public.codex_usage"] != "table" || names["public.bosun_request_status"] != "view" || names["public.task_transcript"] == "" {
		t.Fatalf("tables = %v", names)
	}
	out, err = f.Schema(ctx, homelabAtespace, SchemaArgs{Database: db, Table: "codex_usage"})
	if err != nil {
		t.Fatal(err)
	}
	cols := map[string]string{}
	for _, c := range out.Columns {
		cols[c.Name] = c.Type
	}
	if cols["cached_input_tokens"] != "bigint" || cols["model"] != "text" {
		t.Fatalf("columns = %+v", out.Columns)
	}
	if _, err := f.Schema(ctx, homelabAtespace, SchemaArgs{Database: db, Table: "missing"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing table: %v", err)
	}
}

func TestPlannerSchemaForBosunReaders(t *testing.T) {
	f, db := factorySQL(t)
	for _, space := range []string{homelabAtespace, glovesAtespace} {
		t.Run(space, func(t *testing.T) {
			listing, err := f.Schema(context.Background(), space, SchemaArgs{Database: db})
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, table := range listing.Tables {
				if table.Schema == "public" && table.Name == "planner_run" {
					found = true
				}
			}
			if !found {
				t.Fatal("planner_run missing from schema listing")
			}
			desc, err := f.Schema(context.Background(), space, SchemaArgs{Database: db, Table: "planner_run"})
			if err != nil {
				t.Fatal(err)
			}
			columns := map[string]bool{}
			for _, c := range desc.Columns {
				columns[c.Name] = true
			}
			if !columns["run_id"] || columns["opening_message"] || columns["continuation"] {
				t.Fatalf("planner_run columns = %v", columns)
			}
		})
	}
}

// TestFactorySQLToolsFollowTheCaller drives the MCP handler: the tools are
// listed only with a login, and the verified atespace picks the login.
func TestFactorySQLToolsFollowTheCaller(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := &Handler{Reader: &Reader{}, Verifier: atespaceVerifier{homelabAtespace}, Log: log}
	_, out := call(t, h, "Bearer x", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	for _, tool := range out["result"].(map[string]any)["tools"].([]any) {
		if n := tool.(map[string]any)["name"]; n == "factory_sql" || n == "factory_schema" {
			t.Fatalf("%s listed without a login", n)
		}
	}
	f, db := factorySQL(t)
	h.Reader.SQL = f
	query := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"factory_sql","arguments":{"database":"` + db +
		`","query":"SELECT title FROM bosun_request"}}}`
	text := func(h *Handler, body string) string {
		_, out := call(t, h, "Bearer x", body)
		return out["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	}
	if got := text(h, query); !strings.Contains(got, "Normal request") || strings.Contains(got, "Gloves request") {
		t.Fatalf("normal caller = %s", got)
	}
	gloves := &Handler{Reader: h.Reader, Verifier: atespaceVerifier{glovesAtespace}, Log: log}
	if got := text(gloves, query); !strings.Contains(got, "Gloves request") {
		t.Fatalf("gloves-off caller = %s", got)
	}
	// No argument picks the login.
	if got := text(h, strings.Replace(query, `"query"`, `"login":"gloves","query"`, 1)); !strings.Contains(got, "Invalid arguments") {
		t.Fatalf("login argument = %s", got)
	}
	if got := text(h, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"factory_sql","arguments":{"database":"`+db+
		`","query":"SELECT nope FROM bosun_request"}}}`); !strings.Contains(got, `PostgreSQL: column "nope" does not exist`) {
		t.Fatalf("PostgreSQL error = %s", got)
	}
}

// TestCellCutsWholeCharacters cuts text by characters, never inside one.
func TestCellCutsWholeCharacters(t *testing.T) {
	long := strings.Repeat("é", MaxSQLCell+1)
	if got := cell([]byte(long)); got != strings.Repeat("é", MaxSQLCell)+"…[cut]" {
		t.Errorf("cut = %d bytes", len(got.(string)))
	}
	if got := cell([]byte{0xff, 0x00}); got != `\xff00` {
		t.Errorf("bytes = %v", got)
	}
	if got := cell(nil); got != nil {
		t.Errorf("null = %v", got)
	}
}

func TestRedactPasswordVerifiers(t *testing.T) {
	for _, s := range []string{
		"SCRAM-SHA-256$4096:c2FsdHNhbHQ=$U3RvcmVkS2V5U3RvcmVkS2V5:U2VydmVyS2V5U2VydmVyS2V5",
		"md5" + strings.Repeat("0a", 16),
	} {
		if got := Redact("x " + s + " y"); got != "x "+Redacted+" y" {
			t.Errorf("Redact(%q) = %q", s, got)
		}
	}
}

func TestFactorySchemaOutboxReaderColumns(t *testing.T) {
	f, db := factorySQL(t)
	for _, atespace := range []string{homelabAtespace, glovesAtespace} {
		t.Run(atespace, func(t *testing.T) {
			args := SchemaArgs{Database: db, Schema: "public"}
			out, err := f.Schema(context.Background(), atespace, args)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, table := range out.Tables {
				if table.Name == "outbox" {
					found = true
				}
			}
			if !found {
				t.Error("public.outbox missing from relation listing")
			}
			args.Table = "outbox"
			out, err = f.Schema(context.Background(), atespace, args)
			if err != nil {
				t.Fatal(err)
			}
			columns := map[string]bool{}
			for _, col := range out.Columns {
				columns[col.Name] = true
			}
			for _, name := range []string{"id", "unavailable_since", "delivered_at", "abandoned_at"} {
				if !columns[name] {
					t.Errorf("missing outbox column %q", name)
				}
			}
			if columns["last_error"] {
				t.Error("schema lists outbox.last_error")
			}
			if columns["payload"] {
				t.Error("schema lists outbox.payload")
			}
		})
	}
}

func TestSQLRejectsDatabaseBeforeOpeningLogin(t *testing.T) {
	f := FactorySQL{Normal: &FactoryDB{}, Databases: []string{"factory", ArchiveDatabase, "itsaplan"}}
	for _, db := range []string{"factory_other", "Factory", ArchiveDatabase, "itsaplan"} {
		_, err := f.SQL(t.Context(), homelabAtespace, SQLArgs{Database: db, Query: "SELECT 1"})
		var pe *ParamError
		if !errors.As(err, &pe) || pe.Param != "database" {
			t.Errorf("database %q: %v", db, err)
		}
	}
}
