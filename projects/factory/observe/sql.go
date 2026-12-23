package observe

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"
)

// Bounds of factory_sql and factory_schema.
const (
	DefaultSQLRows = 100
	MaxSQLRows     = 500
	MaxSQLQuery    = 8000
	MaxSQLCell     = 2000
	// maxSQLBytes bounds the cells one answer reads; past it the rest is
	// truncated. The handler's text cap still applies after it.
	maxSQLBytes = 1 << 20
	// maxSQLError bounds PostgreSQL's error text, which can echo a value.
	maxSQLError       = 1000
	DefaultSQLTimeout = 10 * time.Second
	maxSchemaRows     = 500
)

// ArchiveDatabase is the Discord message archive. Its per-server logins and
// row security stay its only readers.
const ArchiveDatabase = "factory_discord_archive"

// FactoryV2Database is the Factory v2 PostgreSQL database (HOME-1728).
const FactoryV2Database = "factory_v2"

// FactoryV2Relations are the reviewed read-only factory_v2 views/tables
// exposed via factory_schema and factory_sql (HOME-1728).
var FactoryV2Relations = []string{
	"review_admission",
	"review_candidate",
	"review_shadow_diff",
	"turn_commit",
	"turn_grant",
}

// RefusedDatabases are never read with factory_sql: the archive, and
// itsaplan, which holds better-auth session tokens in plain text.
// factory-db's pg_hba also rejects both logins there.
var RefusedDatabases = []string{ArchiveDatabase, "itsaplan"}

// DefaultSQLReadTimeout bounds each read from PostgreSQL. lib/pq reads only
// part of an error longer than 30,000 bytes, which leaves the connection
// out of step: its next read, such as the ROLLBACK reply, would wait
// forever. The deadline fails that read instead; the statement timeout
// ends every slower query first.
const DefaultSQLReadTimeout = 20 * time.Second

// FactoryDB opens one read-only login's connections to factory-db's
// databases. BaseURL is the login's connection string; Host replaces its
// host, such as the replicas' read-only service.
type FactoryDB struct {
	BaseURL string
	// URLFile, when set, holds the connection string in place of BaseURL.
	// It is read on first use per database, then the *sql.DB is cached; a
	// missing or empty file is read again on the next call, so a Secret
	// filled after start-up still takes effect.
	URLFile string
	Host    string
	// ReadTimeout bounds each read; zero is DefaultSQLReadTimeout.
	ReadTimeout time.Duration
	// Ready, when set, is a SQL boolean that each call checks first, on the
	// connection it reads from (the replica). False refuses the call, so a
	// login never reads before its row security is in place there.
	Ready string
	// ReadyByDatabase overrides Ready for specific databases (such as
	// factory_v2).
	ReadyByDatabase map[string]string

	mu  sync.Mutex
	dbs map[string]*sql.DB
}

func (f *FactoryDB) open(database string) (*sql.DB, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if db, ok := f.dbs[database]; ok {
		return db, nil
	}
	base := f.BaseURL
	if f.URLFile != "" {
		b, err := os.ReadFile(f.URLFile)
		if base = strings.TrimSpace(string(b)); err != nil || base == "" {
			return nil, &ParamError{"tool", "factory_sql's database login is not ready yet; try again in a few minutes"}
		}
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "postgres" && u.Scheme != "postgresql" {
		return nil, fmt.Errorf("factory_sql connection string is not a postgres URL")
	}
	if f.Host != "" {
		port := u.Port()
		u.Host = f.Host
		if port != "" {
			u.Host += ":" + port
		}
	}
	u.Path = "/" + database
	connector, err := pq.NewConnector(u.String())
	if err != nil {
		return nil, fmt.Errorf("factory_sql connection string is not valid")
	}
	timeout := f.ReadTimeout
	if timeout <= 0 {
		timeout = DefaultSQLReadTimeout
	}
	connector.Dialer(deadlineDialer{timeout: timeout})
	db := sql.OpenDB(connector)
	// A new connection for each call: a query's session settings never
	// reach the next one.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(0)
	if f.dbs == nil {
		f.dbs = map[string]*sql.DB{}
	}
	f.dbs[database] = db
	return db, nil
}

// deadlineDialer gives each connection a read deadline before every read.
type deadlineDialer struct {
	timeout time.Duration
}

func (d deadlineDialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, address)
}

func (d deadlineDialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return d.DialContext(ctx, network, address)
}

func (d deadlineDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return deadlineConn{Conn: c, timeout: d.timeout}, nil
}

type deadlineConn struct {
	net.Conn
	timeout time.Duration
}

func (c deadlineConn) Read(b []byte) (int, error) {
	if err := c.Conn.SetReadDeadline(time.Now().Add(c.timeout)); err != nil {
		return 0, err
	}
	return c.Conn.Read(b)
}

// Close closes every opened database.
func (f *FactoryDB) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, db := range f.dbs {
		db.Close()
	}
}

// FactorySQL holds the factory_sql logins. The caller's verified atespace
// picks one, never a tool argument: GlovesOff atespaces read with the
// gloves-off login, Factory atespaces (the factory's coder, reviewer and
// planner agents, HOME-1163) with factory_reader, and every other caller
// with Normal. Row security keeps Normal and Factory from gloves-off rows
// (HOME-938), and Factory from embargoed security work.
type FactorySQL struct {
	Normal    *FactoryDB
	GlovesOff *FactoryDB
	Factory   *FactoryDB
	// GlovesOffAtespaces are the gloves-off agent's atespaces.
	GlovesOffAtespaces []string
	// FactoryAtespaces are the factory agents' atespaces (Reader's list).
	FactoryAtespaces []string
	// Databases are the databases a call may name.
	Databases []string
	// Timeout bounds each statement; zero is DefaultSQLTimeout.
	Timeout time.Duration
}

// conn is one call's connection pool and the login's readiness check.
type conn struct {
	db    *sql.DB
	ready string
}

func (f *FactorySQL) db(atespace, database string) (conn, error) {
	if contains(RefusedDatabases, database) {
		return conn{}, &ParamError{"database", database + " is not readable with factory_sql"}
	}
	if !contains(f.Databases, database) {
		return conn{}, &ParamError{"database", "must be one of " + strings.Join(f.Databases, ", ")}
	}
	login := f.Normal
	switch {
	case contains(f.GlovesOffAtespaces, atespace):
		login = f.GlovesOff
		if login == nil {
			return conn{}, &ParamError{"tool", "factory_sql has no gloves-off login on this server"}
		}
	case contains(f.FactoryAtespaces, atespace):
		login = f.Factory
		if login == nil {
			return conn{}, &ParamError{"tool", "factory_sql has no factory agent login on this server"}
		}
	}
	db, err := login.open(database)
	ready := login.Ready
	if r, ok := login.ReadyByDatabase[database]; ok {
		ready = r
	} else if login == f.Factory && database == FactoryV2Database && login.Ready == FactoryReaderReady {
		ready = FactoryV2ReaderReady
	}
	return conn{db: db, ready: ready}, err
}

// FactoryReaderReady is factory_reader's readiness check (HOME-1163). The
// connector's factory_reader_provision has made the login's embargo row
// policies, in the same transaction as its grants, and the connection's
// server has replayed them. In every non-system schema the login holds:
//   - no table or column privilege on a relation outside the reviewed public
//     allowlist (factory_reader_relations), withheld ones included, or on a
//     relation owned by a role other than the database owner, which the
//     provision cannot secure;
//   - no privilege but SELECT on an allowed relation;
//   - no superuser or BYPASSRLS attribute, either of which skips row
//     security;
//   - SELECT on an allowed embargo-policy table only while that table has
//     its effective embargo policy (factory_reader_policy_effective: row
//     security on, and a RESTRICTIVE policy for SELECT or ALL that binds
//     only the login and carries the reviewed rule's qual).
const FactoryReaderReady = `public.factory_reader_policy_effective('public.work_item'::regclass, session_user)
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = session_user AND (rolsuper OR rolbypassrls))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
 LEFT JOIN public.factory_reader_relations() AS l
   ON n.nspname = 'public' AND l.relname = c.relname AND l.rule <> 'withheld'
   AND c.relowner = (SELECT datdba FROM pg_catalog.pg_database WHERE datname = current_database())
 WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
 AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp\_%'
 AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
 AND ((l.rule IS NULL
       AND (has_any_column_privilege(c.oid, 'SELECT, INSERT, UPDATE, REFERENCES')
            OR has_table_privilege(c.oid, 'DELETE, TRUNCATE, TRIGGER')))
   OR (l.rule IS NOT NULL
       AND (has_any_column_privilege(c.oid, 'INSERT, UPDATE, REFERENCES')
            OR has_table_privilege(c.oid, 'INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER')))
   OR (l.rule = 'embargo policy' AND has_any_column_privilege(c.oid, 'SELECT')
       AND NOT public.factory_reader_policy_effective(c.oid, session_user))))`

// FactoryV2ReaderReady is the factory_v2 readiness check for non-INTSEC
// read-only logins (HOME-1728, HOME-392-1). It verifies:
//   - no superuser or BYPASSRLS attribute;
//   - row security is enabled and forced on factory_v2.turn_grant and
//     factory_v2.turn_commit;
//   - an RLS policy on factory_v2.turn_grant binds session_user and enforces
//     the factory-intsec embargo, and no permissive policy weakens it;
//   - only SELECT privileges exist, and only on the reviewed factory_v2
//     relations (turn_grant, turn_commit, review_admission, review_shadow_diff,
//     review_candidate).
const FactoryV2ReaderReady = `NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = session_user AND (rolsuper OR rolbypassrls))
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
   WHERE n.nspname = 'factory_v2' AND c.relname = 'turn_grant' AND c.relrowsecurity AND c.relforcerowsecurity)
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
   WHERE n.nspname = 'factory_v2' AND c.relname = 'turn_commit' AND c.relrowsecurity AND c.relforcerowsecurity)
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_policies p
   WHERE p.schemaname = 'factory_v2' AND p.tablename = 'turn_grant'
     AND p.cmd IN ('SELECT', 'ALL') AND p.roles = ARRAY[session_user::name]
     AND coalesce(p.qual, '') ~* 'atespace\s*(<>|!=)\s*''factory-intsec''')
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_policies p
   WHERE p.schemaname = 'factory_v2' AND p.tablename = 'turn_grant'
     AND p.permissive = 'PERMISSIVE' AND p.cmd IN ('SELECT', 'ALL')
     AND (p.roles && ARRAY[session_user::name, 'public'::name])
     AND coalesce(p.qual, '') !~* 'atespace\s*(<>|!=)\s*''factory-intsec''')
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
   WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
     AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp\_%'
     AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
     AND ((NOT (n.nspname = 'factory_v2' AND c.relname IN ('turn_grant', 'turn_commit', 'review_admission', 'review_shadow_diff', 'review_candidate'))
           AND (has_any_column_privilege(c.oid, 'SELECT, INSERT, UPDATE, REFERENCES')
                OR has_table_privilege(c.oid, 'DELETE, TRUNCATE, TRIGGER')))
       OR (n.nspname = 'factory_v2' AND c.relname IN ('turn_grant', 'turn_commit', 'review_admission', 'review_shadow_diff', 'review_candidate')
           AND (has_any_column_privilege(c.oid, 'INSERT, UPDATE, REFERENCES')
                OR has_table_privilege(c.oid, 'INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER')))))`

// ErrNotReady refuses a call whose login's row security is not in place
// on the connection yet.
var ErrNotReady = &SQLError{Message: "factory_sql is not ready on this database: its row security is not in place yet"}

// readOnly runs fn in a READ ONLY transaction with a statement timeout.
func (f *FactorySQL) readOnly(ctx context.Context, c conn, fn func(*sql.Tx) error) error {
	timeout := f.Timeout
	if timeout <= 0 {
		timeout = DefaultSQLTimeout
	}
	tx, err := c.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // read-only; nothing to keep
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("SET LOCAL statement_timeout = %d", timeout.Milliseconds())); err != nil {
		return err
	}
	// Cells arrive as text; times read in UTC. A fixed offset needs no
	// time zone database, which some PostgreSQL builds lack.
	if _, err := tx.ExecContext(ctx, "SET LOCAL TIME ZONE INTERVAL '+00:00' HOUR TO MINUTE"); err != nil {
		return err
	}
	if c.ready != "" {
		var ok bool
		if err := tx.QueryRowContext(ctx, "SELECT "+c.ready).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return ErrNotReady
		}
	}
	return fn(tx)
}

// SQLArgs is one factory_sql call.
type SQLArgs struct {
	Database string `json:"database"`
	Query    string `json:"query"`
	Limit    int    `json:"limit,omitempty"`
}

// SQLResult is a query's columns and rows. Truncated means more rows
// exist than limit.
type SQLResult struct {
	Database  string   `json:"database"`
	Columns   []string `json:"columns"`
	Rows      [][]any  `json:"rows"`
	Truncated bool     `json:"truncated"`
}

// sqlStart is a query's first keyword, after comments and space.
var sqlStart = regexp.MustCompile(`(?is)^(?:\s+|--[^\n]*\n|/\*.*?\*/)*(select|with)\b`)

// sqlAllocators are the obvious functions that build a string as long as
// an integer argument; one call can allocate up to 1 GB in the replica's
// backend, whose pod has a 1 GiB memory limit. factory_sql refuses them by
// name, with comments read as space. This is a speed bump: a determined
// query (a doubling recursive CTE, string_agg, format padding, a U&
// identifier) can still exhaust the replica, which then restarts. Stock
// PostgreSQL has no per-backend memory cap; the risk is accepted as low.
var sqlAllocators = regexp.MustCompile(`(?is)(^|[^a-z0-9_$])"?(repeat|lpad|rpad)"?(\s|/\*.*?\*/)*\(`)

// SQLError is a query PostgreSQL refused; the model may read its message.
type SQLError struct{ Message string }

func (e *SQLError) Error() string { return e.Message }

// SQL runs one SELECT or WITH query in a READ ONLY transaction, wrapped so
// PostgreSQL returns at most limit+1 rows, each cell cast to text and cut
// to MaxSQLCell+1 characters on the server. So one large value never
// reaches this process whole. The wrapper takes a bind parameter, so
// lib/pq uses the extended protocol, which runs exactly one statement.
func (f *FactorySQL) SQL(ctx context.Context, atespace string, a SQLArgs) (SQLResult, error) {
	c, err := f.db(atespace, a.Database)
	if err != nil {
		return SQLResult{}, err
	}
	limit := a.Limit
	if limit == 0 {
		limit = DefaultSQLRows
	}
	if limit < 1 || limit > MaxSQLRows {
		return SQLResult{}, &ParamError{"limit", fmt.Sprintf("must be 1 to %d", MaxSQLRows)}
	}
	q := strings.TrimSpace(a.Query)
	q = strings.TrimSpace(strings.TrimRight(q, "; \t\n"))
	if q == "" || len(q) > MaxSQLQuery {
		return SQLResult{}, &ParamError{"query", fmt.Sprintf("must be 1 to %d bytes", MaxSQLQuery)}
	}
	if !sqlStart.MatchString(q) {
		return SQLResult{}, &ParamError{"query", "must be one SELECT or WITH query"}
	}
	if strings.Contains(q, ";") {
		return SQLResult{}, &ParamError{"query", "must be one statement: no semicolons"}
	}
	if sqlAllocators.MatchString(q) {
		return SQLResult{}, &ParamError{"query", "must not call repeat, lpad or rpad: they can build strings of up to 1 GB"}
	}
	out := SQLResult{Database: a.Database, Columns: []string{}, Rows: [][]any{}}
	err = f.readOnly(ctx, c, func(tx *sql.Tx) error {
		// PostgreSQL parses the query alone first. A query that is only
		// complete inside the wrapper could change what the wrapper does.
		stmt, err := tx.PrepareContext(ctx, q)
		if err != nil {
			return err
		}
		stmt.Close()
		from := " FROM (\n" + q + "\n) AS factory_sql LIMIT $1"
		// The first pass reads only the column names.
		rows, err := tx.QueryContext(ctx, "SELECT *"+from, 0)
		if err != nil {
			return err
		}
		out.Columns, err = rows.Columns()
		rows.Close()
		if err != nil {
			return err
		}
		if len(out.Columns) == 0 {
			return &ParamError{"query", "must return at least one column"}
		}
		// The second pass names columns by position, so duplicate names
		// (a join's two ids, or SELECT 1, 2) stay apart.
		aliases := make([]string, len(out.Columns))
		cols := make([]string, len(out.Columns))
		for i := range out.Columns {
			aliases[i] = fmt.Sprintf("c%d", i+1)
			cols[i] = fmt.Sprintf(`left(CAST(factory_sql.c%d AS text), %d)`, i+1, MaxSQLCell+1)
		}
		rows, err = tx.QueryContext(ctx, "SELECT "+strings.Join(cols, ", ")+
			" FROM (\n"+q+"\n) AS factory_sql("+strings.Join(aliases, ", ")+") LIMIT $1", limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		read := 0
		for rows.Next() {
			if len(out.Rows) == limit || read > maxSQLBytes {
				out.Truncated = true
				break
			}
			vals := make([]any, len(out.Columns))
			ptrs := make([]any, len(vals))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				return err
			}
			for i, v := range vals {
				vals[i] = cell(v)
				if s, ok := vals[i].(string); ok {
					read += len(s)
				}
			}
			out.Rows = append(out.Rows, vals)
		}
		return rows.Err()
	})
	if err != nil {
		var pe *ParamError
		if errors.As(err, &pe) {
			return SQLResult{}, err
		}
		return SQLResult{}, pgError(err)
	}
	return out, nil
}

// pgError passes PostgreSQL's own refusal (syntax, permission, read-only,
// timeout) to the model; other failures stay backend errors.
func pgError(err error) error {
	var e interface{ Get(byte) string }
	if errors.As(err, &e) {
		msg := "PostgreSQL: " + e.Get('M')
		if len(msg) > maxSQLError {
			n := maxSQLError
			for n > 0 && !utf8.RuneStart(msg[n]) {
				n--
			}
			msg = msg[:n] + "…[cut]"
		}
		return &SQLError{Message: msg}
	}
	return err
}

// cell makes one text value JSON-ready: a string cut at MaxSQLCell
// characters, and bytes that are not UTF-8 as hex.
func cell(v any) any {
	switch x := v.(type) {
	case []byte:
		if utf8.Valid(x) {
			return cut(string(x))
		}
		return cut(`\x` + hex.EncodeToString(x))
	case string:
		return cut(x)
	case time.Time:
		return x.UTC().Format(time.RFC3339Nano)
	}
	return v
}

func cut(s string) string {
	if utf8.RuneCountInString(s) <= MaxSQLCell {
		return s
	}
	n := 0
	for i := range s {
		if n == MaxSQLCell {
			return s[:i] + "…[cut]"
		}
		n++
	}
	return s
}

// SchemaArgs is one factory_schema call. Without table it lists the
// readable tables and views; with table, that table's columns.
type SchemaArgs struct {
	Database string `json:"database"`
	Schema   string `json:"schema,omitempty"`
	Table    string `json:"table,omitempty"`
}

// SchemaTable is one readable relation.
type SchemaTable struct {
	Schema  string `json:"schema"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Rows    int64  `json:"approx_rows"`
	Comment string `json:"comment,omitempty"`
}

// SchemaColumn is one column of a table.
type SchemaColumn struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Nullable bool   `json:"nullable"`
	Comment  string `json:"comment,omitempty"`
}

// SchemaResult is factory_schema's answer.
type SchemaResult struct {
	Database string         `json:"database"`
	Tables   []SchemaTable  `json:"tables,omitempty"`
	Columns  []SchemaColumn `json:"columns,omitempty"`
}

// Schema reads the live catalog of one database: only relations the
// caller's login may SELECT, outside pg_catalog and information_schema.
func (f *FactorySQL) Schema(ctx context.Context, atespace string, a SchemaArgs) (SchemaResult, error) {
	c, err := f.db(atespace, a.Database)
	if err != nil {
		return SchemaResult{}, err
	}
	if len(a.Schema) > 63 || len(a.Table) > 63 {
		return SchemaResult{}, &ParamError{"table", "a PostgreSQL name is at most 63 bytes"}
	}
	out := SchemaResult{Database: a.Database}
	err = f.readOnly(ctx, c, func(tx *sql.Tx) error {
		if a.Table == "" {
			rows, err := tx.QueryContext(ctx, `SELECT n.nspname, c.relname,
 CASE c.relkind WHEN 'v' THEN 'view' WHEN 'm' THEN 'materialized view' WHEN 'f' THEN 'foreign table' ELSE 'table' END,
 greatest(c.reltuples, 0)::bigint, coalesce(obj_description(c.oid, 'pg_class'), '')
 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE c.relkind IN ('r', 'p', 'v', 'm', 'f') AND NOT c.relispartition
 AND n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg\_%'
 AND ($1 = '' OR n.nspname = $1) AND has_schema_privilege(n.oid, 'USAGE') AND has_any_column_privilege(c.oid, 'SELECT')
 ORDER BY 1, 2 LIMIT $2`, a.Schema, maxSchemaRows)
			if err != nil {
				return err
			}
			defer rows.Close()
			out.Tables = []SchemaTable{}
			for rows.Next() {
				var x SchemaTable
				if err := rows.Scan(&x.Schema, &x.Name, &x.Kind, &x.Rows, &x.Comment); err != nil {
					return err
				}
				out.Tables = append(out.Tables, x)
			}
			return rows.Err()
		}
		schema := a.Schema
		if schema == "" {
			if a.Database == FactoryV2Database {
				schema = "factory_v2"
			} else {
				schema = "public"
			}
		}
		rows, err := tx.QueryContext(ctx, `SELECT a.attname, format_type(a.atttypid, a.atttypmod), NOT a.attnotnull,
 coalesce(col_description(c.oid, a.attnum), '')
 FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname = $1 AND c.relname = $2 AND a.attnum > 0 AND NOT a.attisdropped
 AND has_schema_privilege(n.oid, 'USAGE') AND has_column_privilege(c.oid, a.attnum, 'SELECT') ORDER BY a.attnum`, schema, a.Table)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x SchemaColumn
			if err := rows.Scan(&x.Name, &x.Type, &x.Nullable, &x.Comment); err != nil {
				return err
			}
			out.Columns = append(out.Columns, x)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(out.Columns) == 0 {
			return ErrNotFound
		}
		return nil
	})
	if err != nil {
		return SchemaResult{}, pgError(err)
	}
	return out, nil
}
