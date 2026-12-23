package personalmcp

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
)

// viewColumns are the columns of the test view. dm_notes stands for a private
// column that no answer may contain.
var viewColumns = []string{"campaign", "started_at", "ended_at", "dm_notes"}

const privateNote = "the harbourmaster is the villain"

// viewDB is a database/sql driver with one view and one connection at a time
// per caller. Like PostgreSQL it returns the columns that a query names, cuts
// a column inside left() and applies the limit. It does not filter or sort.
type viewDB struct {
	rows  [][]driver.Value
	err   error
	stall bool // the query waits until its context ends
	log   []string
	args  []driver.Value
}

func (v *viewDB) Connect(context.Context) (driver.Conn, error) { return viewConn{v}, nil }
func (v *viewDB) Driver() driver.Driver                        { return nil }

type viewConn struct{ v *viewDB }

func (c viewConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not supported") }
func (c viewConn) Begin() (driver.Tx, error)           { return nil, errors.New("not supported") }
func (c viewConn) Close() error                        { return nil }

func (c viewConn) BeginTx(_ context.Context, opts driver.TxOptions) (driver.Tx, error) {
	c.v.log = append(c.v.log, fmt.Sprintf("BEGIN read_only=%t", opts.ReadOnly))
	return c, nil
}

func (c viewConn) Commit() error {
	c.v.log = append(c.v.log, "COMMIT")
	return nil
}

func (c viewConn) Rollback() error {
	c.v.log = append(c.v.log, "ROLLBACK")
	return nil
}

func (c viewConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.v.log = append(c.v.log, query)
	return driver.ResultNoRows, nil
}

var (
	fromView   = regexp.MustCompile(`(?s)^SELECT (.+?)\s+FROM reporting\.campaign_sessions\s`)
	selectItem = regexp.MustCompile(`left\((\w+), (\d+)\)|(\w+|\*)`)
)

func (c viewConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.v.log = append(c.v.log, query)
	c.v.args = nil
	for _, a := range args {
		c.v.args = append(c.v.args, a.Value)
	}
	if c.v.stall {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if c.v.err != nil {
		return nil, c.v.err
	}
	list := fromView.FindStringSubmatch(query)
	if list == nil {
		return nil, fmt.Errorf("query reads something other than the view: %s", query)
	}
	out := &viewRows{}
	var take []func([]driver.Value) driver.Value
	for _, item := range selectItem.FindAllStringSubmatch(list[1], -1) {
		names := []string{item[1] + item[3]}
		if names[0] == "*" {
			names = viewColumns
		}
		for _, name := range names {
			i := slices.Index(viewColumns, name)
			if i < 0 {
				return nil, fmt.Errorf("column %q does not exist", name)
			}
			width, _ := strconv.Atoi(item[2])
			out.columns = append(out.columns, name)
			take = append(take, func(row []driver.Value) driver.Value {
				if s, ok := row[i].(string); ok && width > 0 && utf8.RuneCountInString(s) > width {
					return string([]rune(s)[:width])
				}
				return row[i]
			})
		}
	}
	limit := int(args[len(args)-1].Value.(int64))
	for _, row := range c.v.rows[:min(limit, len(c.v.rows))] {
		vals := make([]driver.Value, len(take))
		for i, f := range take {
			vals[i] = f(row)
		}
		out.rows = append(out.rows, vals)
	}
	return out, nil
}

type viewRows struct {
	columns []string
	rows    [][]driver.Value
}

func (r *viewRows) Columns() []string { return r.columns }
func (r *viewRows) Close() error      { return nil }

func (r *viewRows) Next(dest []driver.Value) error {
	if len(r.rows) == 0 {
		return io.EOF
	}
	copy(dest, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}

func sessionRow(campaign, started string, ended any) []driver.Value {
	at := func(v string) time.Time {
		parsed, err := time.Parse(time.RFC3339Nano, v)
		if err != nil {
			panic(err)
		}
		return parsed
	}
	row := []driver.Value{campaign, at(started), nil, privateNote}
	if s, ok := ended.(string); ok {
		row[2] = at(s)
	}
	return row
}

func campaignHandler(t *testing.T, v *viewDB) *Handler {
	t.Helper()
	campaigns := newCampaignReader(v)
	t.Cleanup(func() { _ = campaigns.db.Close() })
	return &Handler{
		Reader:    &Reader{},
		Campaigns: campaigns,
		Verifier:  stubVerifier{id: actorjwt.Identity{Subject: "actor/test/s1", Atespace: "test"}},
		Log:       testLogger(),
	}
}

func callCampaignSessions(t *testing.T, h *Handler, arguments string) (string, bool, []byte) {
	t.Helper()
	rec := callMCP(t, h, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"campaign_sessions","arguments":`+arguments+`}}`, nil)
	text, isError := decodeToolCall(t, rec)
	return text, isError, rec.Body.Bytes()
}

// sessionStatements are all statements of one campaign_sessions call.
var sessionStatements = []string{
	"BEGIN read_only=true",
	"SET LOCAL statement_timeout = 10000",
	campaignSessionsQuery,
	"ROLLBACK",
}

func TestCampaignSessionsAnswer(t *testing.T) {
	v := &viewDB{rows: [][]driver.Value{
		sessionRow("Harbour", "2026-12-01T19:00:00.25+01:00", nil),
		sessionRow("Harbour", "2026-11-24T19:00:00Z", "2026-11-24T22:40:30.9Z"),
	}}
	h := campaignHandler(t, v)

	text, isError, raw := callCampaignSessions(t, h, `{"campaign":" harbour ","since":"2026-01-31","limit":5}`)
	if isError {
		t.Fatalf("unexpected tool error: %s", text)
	}
	const want = `{"returned":2,"sessions":[` +
		`{"campaign":"Harbour","started_at":"2026-12-01T18:00:00Z"},` +
		`{"campaign":"Harbour","ended_at":"2026-11-24T22:40:30Z","started_at":"2026-11-24T19:00:00Z"}],"truncated":false}`
	if text != want {
		t.Errorf("text = %s\nwant   %s", text, want)
	}
	var env struct {
		Result struct {
			StructuredContent json.RawMessage `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatal(err)
	}
	if got := string(env.Result.StructuredContent); got != want {
		t.Errorf("structuredContent = %s\nwant                %s", got, want)
	}
	if bytes.Contains(raw, []byte(privateNote)) {
		t.Error("the answer contains a private column")
	}

	if !slices.Equal(v.log, sessionStatements) {
		t.Errorf("statements = %q\nwant         %q", v.log, sessionStatements)
	}
	// The filters are bound values, and one extra row shows a cut answer.
	wantArgs := []driver.Value{"harbour", time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC), int64(6)}
	if !reflect.DeepEqual(v.args, wantArgs) {
		t.Errorf("arguments = %v, want %v", v.args, wantArgs)
	}
}

// TestCampaignSessionsBindsSQLText sends SQL in the one free-text filter. The
// statements must not change, and the database must get the text as a value.
func TestCampaignSessionsBindsSQLText(t *testing.T) {
	for _, filter := range []string{
		`' OR 1=1 --`,
		`x') > 0; DROP TABLE campaign; --`,
		`$1 UNION SELECT dm_notes, now(), now() FROM campaign`,
		`\'; COMMIT; SET default_transaction_read_only = off; --`,
	} {
		t.Run(filter, func(t *testing.T) {
			v := &viewDB{}
			arguments, err := json.Marshal(CampaignSessionsArgs{Campaign: filter})
			if err != nil {
				t.Fatal(err)
			}
			if text, isError, _ := callCampaignSessions(t, campaignHandler(t, v), string(arguments)); isError {
				t.Fatalf("unexpected tool error: %s", text)
			}
			if !slices.Equal(v.log, sessionStatements) {
				t.Errorf("statements = %q\nwant         %q", v.log, sessionStatements)
			}
			if len(v.args) != 3 || v.args[0] != filter {
				t.Errorf("arguments = %q, want the filter as the first of three", v.args)
			}
		})
	}
}

func TestCampaignSessionsNeedsADatabase(t *testing.T) {
	list := func(h *Handler) []string {
		var out struct {
			Result struct {
				Tools []Tool `json:"tools"`
			} `json:"result"`
		}
		rec := callMCP(t, h, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, nil)
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tool := range out.Result.Tools {
			if tool.Annotations["readOnlyHint"] != true || tool.Annotations["destructiveHint"] != false {
				t.Errorf("tool %s is not marked read-only", tool.Name)
			}
			names = append(names, tool.Name)
		}
		return names
	}
	instructed := func(h *Handler) bool {
		rec := callMCP(t, h, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`, nil)
		return strings.Contains(rec.Body.String(), "campaign_sessions")
	}
	home := []string{"home_state", "heating_status", "home_faults"}

	with := campaignHandler(t, &viewDB{})
	if got := list(with); !slices.Equal(got, append(slices.Clone(home), "campaign_sessions")) {
		t.Errorf("tools with a database = %q", got)
	}
	if !instructed(with) {
		t.Error("the instructions do not name campaign_sessions")
	}

	without := &Handler{Reader: &Reader{}, Verifier: stubVerifier{}, Log: testLogger()}
	if got := list(without); !slices.Equal(got, home) {
		t.Errorf("tools without a database = %q", got)
	}
	if instructed(without) {
		t.Error("the instructions name campaign_sessions without a database")
	}
	if text, isError, _ := callCampaignSessions(t, without, `{}`); !isError || text != "Unknown tool: campaign_sessions" {
		t.Errorf("call without a database = %q (isError %v)", text, isError)
	}
}

func TestCampaignSessionsRefusesArguments(t *testing.T) {
	v := &viewDB{}
	h := campaignHandler(t, v)
	for _, tc := range []struct{ name, arguments, want string }{
		{"zero limit", `{"limit":0}`, "Invalid limit: must be between 1 and 200"},
		{"limit above the maximum", `{"limit":201}`, "Invalid limit: must be between 1 and 200"},
		{"time instead of a date", `{"since":"2026-01-31T10:00:00Z"}`, "Invalid since: must be a date such as 2026-01-31"},
		{"impossible date", `{"since":"2026-02-30"}`, "Invalid since: must be a date such as 2026-01-31"},
		{"SQL after a date", `{"since":"2026-01-31'; SELECT 1"}`, "Invalid since: must be a date such as 2026-01-31"},
		{"long campaign", `{"campaign":"` + strings.Repeat("é", 201) + `"}`, "Invalid campaign: must be at most 200 characters"},
		{"unknown argument", `{"query":"SELECT 1"}`, `Invalid arguments: unknown field "query"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if text, isError, _ := callCampaignSessions(t, h, tc.arguments); !isError || text != tc.want {
				t.Fatalf("answer = %q (isError %v), want %q", text, isError, tc.want)
			}
		})
	}
	for _, arguments := range []string{`{"limit":"5"}`, `{"limit":1.5}`, `{"campaign":["Harbour"]}`, `{"since":20260131}`, `[]`} {
		if text, isError, _ := callCampaignSessions(t, h, arguments); !isError || !strings.HasPrefix(text, "Invalid arguments: ") {
			t.Errorf("%s: answer = %q (isError %v), want invalid arguments", arguments, text, isError)
		}
	}
	if len(v.log) != 0 {
		t.Errorf("a refused call reached the database: %q", v.log)
	}
}

func TestCampaignSessionsLimit(t *testing.T) {
	v := &viewDB{}
	for i := range 60 {
		v.rows = append(v.rows, sessionRow("Harbour", time.Date(2026, 1, 1+i, 19, 0, 0, 0, time.UTC).Format(time.RFC3339), nil))
	}
	h := campaignHandler(t, v)
	for _, tc := range []struct {
		arguments string
		returned  int
		truncated bool
	}{
		{`{}`, 50, true},
		{`{"limit":1}`, 1, true},
		{`{"limit":59}`, 59, true},
		{`{"limit":60}`, 60, false},
	} {
		text, isError, _ := callCampaignSessions(t, h, tc.arguments)
		var got CampaignSessionsResult
		if err := json.Unmarshal([]byte(text), &got); err != nil || isError {
			t.Fatalf("%s: answer = %s, error = %v", tc.arguments, text, err)
		}
		if len(got.Sessions) != tc.returned || got.Returned != tc.returned || got.Truncated != tc.truncated {
			t.Errorf("%s: %d sessions, returned %d, truncated %v; want %d, %d, %v",
				tc.arguments, len(got.Sessions), got.Returned, got.Truncated, tc.returned, tc.returned, tc.truncated)
		}
	}
}

func TestCampaignSessionsRedactsAndCaps(t *testing.T) {
	secret := "ghp_" + strings.Repeat("a1B2", 9)
	h := campaignHandler(t, &viewDB{rows: [][]driver.Value{sessionRow("Harbour "+secret, "2026-12-01T19:00:00Z", nil)}})
	text, isError, raw := callCampaignSessions(t, h, `{}`)
	if isError || !strings.Contains(text, `"campaign":"Harbour `+Redacted+`"`) || bytes.Contains(raw, []byte(secret)) {
		t.Errorf("a secret-shaped name is not redacted: %s", raw)
	}

	big := &viewDB{}
	for range MaxSessionLimit {
		big.rows = append(big.rows, sessionRow(strings.Repeat("é", 5000), "2026-12-01T19:00:00Z", nil))
	}
	text, isError, _ = callCampaignSessions(t, campaignHandler(t, big), `{"limit":200}`)
	var got CampaignSessionsResult
	if err := json.Unmarshal([]byte(text), &got); err != nil || isError {
		t.Fatalf("isError %v, error = %v", isError, err)
	}
	if n := len(got.Sessions); n == 0 || n == MaxSessionLimit || got.Returned != n || !got.Truncated {
		t.Errorf("cap: %d sessions, returned %d, truncated %v", n, got.Returned, got.Truncated)
	}
	if spare := DefaultMaxResponse - len(text); spare < 0 || spare > 500 {
		t.Errorf("text has %d bytes, want just below %d", len(text), DefaultMaxResponse)
	}
	if strings.Contains(text, strings.Repeat("é", 201)) {
		t.Error("the query does not bound the length of a campaign name")
	}
}

func TestCampaignSessionsThatJSONCannotEncode(t *testing.T) {
	h := campaignHandler(t, &viewDB{rows: [][]driver.Value{{"Harbour", time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), nil, privateNote}}})
	var logs bytes.Buffer
	h.Log = slog.New(slog.NewTextHandler(&logs, nil))
	if text, isError, _ := callCampaignSessions(t, h, `{}`); !isError || text != "Backend error; try again." {
		t.Errorf("answer = %q (isError %v)", text, isError)
	}
	if !strings.Contains(logs.String(), `level=ERROR msg="tool failed"`) || strings.Contains(logs.String(), "tool ok") {
		t.Errorf("log = %s", logs.String())
	}
}

func TestCampaignSessionsHidesDatabaseErrors(t *testing.T) {
	v := &viewDB{err: errors.New(`pq: password authentication failed for user "campaign_reader" password=hunter2hunter2`)}
	h := campaignHandler(t, v)
	var logs bytes.Buffer
	h.Log = slog.New(slog.NewTextHandler(&logs, nil))
	if text, isError, _ := callCampaignSessions(t, h, `{}`); !isError || text != "Backend error; try again." {
		t.Errorf("answer = %q (isError %v)", text, isError)
	}
	if !strings.Contains(logs.String(), "password authentication failed") || strings.Contains(logs.String(), "hunter2") {
		t.Errorf("log = %s", logs.String())
	}
	waitFree(t, h.Campaigns.db)
}

// waitFree waits until no connection is in use. database/sql rolls a
// transaction back in its own goroutine when the context ends.
func waitFree(t *testing.T, db *sql.DB) {
	t.Helper()
	for range 200 {
		if db.Stats().InUse == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("%d connections stay in use", db.Stats().InUse)
}

func TestCampaignSessionsBoundsWaiting(t *testing.T) {
	slow := campaignHandler(t, &viewDB{stall: true}).Campaigns
	slow.timeout = 50 * time.Millisecond
	if _, err := slow.Sessions(context.Background(), CampaignSessionsArgs{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("silent database: error = %v, want the deadline", err)
	}
	waitFree(t, slow.db)

	v := &viewDB{}
	busy := campaignHandler(t, v).Campaigns
	busy.timeout = 50 * time.Millisecond
	for range maxCampaignConns {
		conn, err := busy.db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
	}
	if _, err := busy.Sessions(context.Background(), CampaignSessionsArgs{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("busy pool: error = %v, want the deadline", err)
	}
	if len(v.log) != 0 {
		t.Errorf("a call without a free connection reached the database: %q", v.log)
	}
}

func TestOpenCampaigns(t *testing.T) {
	c, err := OpenCampaigns("postgres://campaign_reader:hunter2@db.example:5432/grimoire?sslmode=verify-full")
	if err != nil {
		t.Fatalf("OpenCampaigns() error = %v", err)
	}
	defer c.db.Close()
	if stats := c.db.Stats(); stats.MaxOpenConnections != maxCampaignConns || stats.OpenConnections != 0 {
		t.Errorf("pool = %+v, want at most %d connections and none open", stats, maxCampaignConns)
	}
	if _, err := OpenCampaigns("postgres://campaign_reader:hunter2@db.example:port/grimoire"); err == nil || err.Error() != "not a valid PostgreSQL URL" {
		t.Errorf("error = %v, want one that hides the URL", err)
	}
}
