package archive

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

const (
	guild    = "1501965852042330302"
	other    = "1290668195249917964"
	general  = "1501965852042331000"
	thread   = "1501965852042331001"
	random   = "1501965852042331002"
	joe      = "1501965852042339999"
	reader   = "factory_discord_archive_reader"
	sqlGroup = "factory_discord_sql"
	joeRole  = "factory_connector_archive"
)

var day = time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)

// id is a snowflake at day plus minutes, so IDs sort as times do.
func id(minutes int) string {
	ms := day.Add(time.Duration(minutes)*time.Minute).UnixMilli() - discordEpoch
	return strconv.FormatUint(uint64(ms)<<22, 10)
}

func row(minutes int, channel, author, content string) Row {
	return Row{
		ID: id(minutes), GuildID: guild, ChannelID: channel, ChannelName: map[string]string{general: "general", thread: "plans", random: "random"}[channel],
		AuthorID: map[string]string{"joe": joe}[author], AuthorName: author,
		SentAt: day.Add(time.Duration(minutes) * time.Minute), Content: content,
	}
}

// setup returns the owner's store and a reader on the read-only login.
func setup(t *testing.T) (*Store, *Reader, *sql.DB) {
	t.Helper()
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := Migrate(context.Background(), db, reader, sqlGroup, JoeReader{Role: joeRole, UserID: joe}); err != nil {
		t.Fatal(err)
	}
	// Again: the schema is safe to apply twice.
	if err := Migrate(context.Background(), db, reader, sqlGroup, JoeReader{Role: joeRole, UserID: joe}); err != nil {
		t.Fatal(err)
	}
	ro := pgtest.AsRole(t, db, reader)
	sqlDB := map[string]*sql.DB{
		guild: pgtest.AsRole(t, db, sqlGroup+"_"+guild),
		other: pgtest.AsRole(t, db, sqlGroup+"_"+other),
	}
	return &Store{DB: db}, &Reader{DB: ro, SQLDB: sqlDB, Servers: map[string]bool{guild: true, other: true}}, ro
}

func seed(t *testing.T, s *Store) {
	t.Helper()
	p := row(30, thread, "sam", "the plan for the cabin trip")
	p.ThreadParentID = general
	rows := []Row{
		row(1, general, "joe", "Morning! Who is running the migration today?"),
		row(2, general, "sam (Sammy)", "I migrated the database last night"),
		row(3, general, "joe", "Great, the dashboards look green"),
		row(4, random, "alex", "anyone watching the match"),
		p,
	}
	b := row(5, general, "bosun", "The migration finished at 02:10 UTC.")
	b.Bosun, b.AuthorBot = true, true
	rows = append(rows, b)
	if err := s.Upsert(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
	o := row(6, general, "joe", "migration in another server")
	o.GuildID = other
	if err := s.Upsert(context.Background(), []Row{o}); err != nil {
		t.Fatal(err)
	}
}

func texts(r Result) []string {
	var out []string
	for _, m := range r.Messages {
		out = append(out, m.Text)
	}
	return out
}

// The connector's login reads Joe's own messages only (HOME-386), in every
// server, and never Bosun's or another author's.
func TestJoeReaderSeesOnlyJoe(t *testing.T) {
	s, _, _ := setup(t)
	seed(t, s)
	db := pgtest.AsRole(t, s.DB, joeRole)
	rows, err := db.Query(`SELECT content FROM discord_message ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		got = append(got, c)
	}
	want := []string{"Morning! Who is running the migration today?", "Great, the dashboards look green", "migration in another server"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("joe reader rows = %q, want %q", got, want)
	}
	// Without Joe's ID the login reads nothing.
	if err := Migrate(context.Background(), s.DB, reader, sqlGroup, JoeReader{Role: joeRole}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM discord_message`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("joe reader without an ID: %d rows, %v", n, err)
	}
	// A role that does not exist yet is skipped.
	if err := Migrate(context.Background(), s.DB, reader, sqlGroup, JoeReader{Role: "factory_missing", UserID: joe}); err != nil {
		t.Fatal(err)
	}
}

func TestUpsertIsIdempotentAndKeepsTheNewestEdit(t *testing.T) {
	ctx := context.Background()
	s, r, _ := setup(t)
	first := row(1, general, "joe", "first text")
	for range 2 {
		if err := s.Upsert(ctx, []Row{first}); err != nil {
			t.Fatal(err)
		}
	}
	edited := first
	edited.Content, edited.EditedAt = "edited text", day.Add(time.Hour)
	// A repeat in one batch: the last row wins and the batch is not refused.
	if err := s.Upsert(ctx, []Row{first, edited, row(2, general, "sam", "second")}); err != nil {
		t.Fatal(err)
	}
	// A history page read before the edit arrives late: it must not undo it.
	if err := s.Upsert(ctx, []Row{first}); err != nil {
		t.Fatal(err)
	}
	got, err := r.Day(ctx, DayArgs{Server: guild, Channel: general, Date: "2026-11-20"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Messages) != 2 || got.Messages[0].Text != "edited text" || got.Messages[0].Edited == "" {
		t.Fatalf("got %+v", got.Messages)
	}
	if got.Messages[0].Link != "https://discord.com/channels/"+guild+"/"+general+"/"+first.ID {
		t.Fatalf("link %q", got.Messages[0].Link)
	}
}

// The gateway knows a member's name in the server and an archived thread's name.
// A history page that reads the message later does not.
func TestAHistoryPageKeepsWhatTheGatewayWrote(t *testing.T) {
	ctx := context.Background()
	s, _, _ := setup(t)
	live := row(1, thread, "sam (Sammy)", "ask @joe (Boss) in #plans")
	page := row(1, thread, "sam (Samuel)", "ask @joe (Joseph) in #unknown-channel")
	page.ChannelName, page.ThreadParentID = "new plans", general
	linked, edited, other, uncached := page, page, page, page
	linked.Content = live.Content + " [embed: Plans]"
	edited.Content, edited.EditedAt = "ask @joe (Joseph) tomorrow", day.Add(time.Hour)
	other.Content, other.EditedAt, other.ChannelName = "ask @joe tomorrow", edited.EditedAt, "old plans"
	uncached.Content, uncached.EditedAt = "ask @joe (Boss) today", day.Add(2*time.Hour)
	uncached.ChannelName, uncached.ThreadParentID = "", ""
	for n, step := range []struct {
		write Row
		want  string
	}{
		{live, "plans|||sam (Sammy)|ask @joe (Boss) in #plans"},
		{page, "new plans|" + general + "||sam (Sammy)|ask @joe (Boss) in #plans"},
		{linked, "new plans|" + general + "||sam (Sammy)|ask @joe (Boss) in #plans [embed: Plans]"},
		{live, "plans|" + general + "||sam (Sammy)|ask @joe (Boss) in #plans [embed: Plans]"},
		{edited, "new plans|" + general + "|01:00|sam (Sammy)|ask @joe (Joseph) tomorrow"},
		{other, "old plans|" + general + "|01:00|sam (Sammy)|ask @joe (Joseph) tomorrow"},
		{uncached, "old plans|" + general + "|02:00|sam (Sammy)|ask @joe (Boss) today"},
	} {
		if err := s.Upsert(ctx, []Row{step.write}); err != nil {
			t.Fatal(err)
		}
		var got string
		if err := s.DB.QueryRow(`SELECT concat_ws('|', channel_name, coalesce(thread_parent_id::text, ''),
			coalesce(to_char(edited_at AT TIME ZONE 'UTC', 'HH24:MI'), ''), author_name, content) FROM discord_message`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != step.want {
			t.Errorf("write %d: row %q, want %q", n+1, got, step.want)
		}
	}
	// Each pass reads every message, so it writes no row that stays the same.
	var version [3]string
	for n, repeat := range []Row{other, uncached, uncached} {
		if err := s.DB.QueryRow(`SELECT xmin::text FROM discord_message`).Scan(&version[n]); err != nil {
			t.Fatal(err)
		}
		if err := s.Upsert(ctx, []Row{repeat}); err != nil {
			t.Fatal(err)
		}
	}
	if version[0] != version[1] || version[1] != version[2] {
		t.Errorf("a repeat wrote the row again: versions %q", version)
	}
}

func TestEditAndDelete(t *testing.T) {
	ctx := context.Background()
	s, r, _ := setup(t)
	seed(t, s)
	if err := s.Edit(ctx, Edit{ID: id(3), GuildID: guild, Content: "Great, all green now", EditedAt: day.Add(2 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	// An older edit loses.
	if err := s.Edit(ctx, Edit{ID: id(3), GuildID: guild, Content: "stale", EditedAt: day.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	// An edit naming the wrong server changes nothing.
	if err := s.Edit(ctx, Edit{ID: id(1), GuildID: other, Content: "hijack", EditedAt: day.Add(3 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, guild, general, []string{id(2), id(9)}); err != nil {
		t.Fatal(err)
	}
	// The deleted message comes back, edited, from a page read before the delete.
	late := row(2, general, "sam", "I migrated the database last night")
	late.EditedAt = day.Add(time.Hour)
	if err := s.Upsert(ctx, []Row{late}); err != nil {
		t.Fatal(err)
	}
	// A message deleted before the archive saw it stays out.
	if err := s.Upsert(ctx, []Row{row(9, general, "sam", "secret")}); err != nil {
		t.Fatal(err)
	}
	// By ID: the tombstone has no channel name.
	got, err := r.Day(ctx, DayArgs{Server: guild, Channel: general, Date: "2026-11-20"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"Morning! Who is running the migration today?", "[deleted]", "Great, all green now",
		"The migration finished at 02:10 UTC.", "[deleted]",
	}
	if strings.Join(texts(got), "|") != strings.Join(want, "|") {
		t.Fatalf("got %q, want %q", texts(got), want)
	}
	var content string
	if err := s.DB.QueryRow(`SELECT content FROM discord_message WHERE id = $1::bigint`, id(2)).Scan(&content); err != nil || content != "" {
		t.Fatalf("deleted content kept: %q %v", content, err)
	}
	found, err := r.Search(ctx, SearchArgs{Server: guild, Query: "database"})
	if err != nil || len(found.Messages) != 0 {
		t.Fatalf("search found a deleted message: %+v %v", found.Messages, err)
	}
}

// Clear drops the text of a held message and adds no row for another.
func TestClearAddsNoTombstone(t *testing.T) {
	ctx := context.Background()
	s, r, _ := setup(t)
	seed(t, s)
	if err := s.Clear(ctx, guild, []string{id(2), id(9), "not an ID"}); err != nil {
		t.Fatal(err)
	}
	// Naming the wrong server changes nothing.
	if err := s.Clear(ctx, other, []string{id(1)}); err != nil {
		t.Fatal(err)
	}
	got, err := r.Day(ctx, DayArgs{Server: guild, Channel: general, Date: "2026-11-20"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"Morning! Who is running the migration today?", "[deleted]", "Great, the dashboards look green",
		"The migration finished at 02:10 UTC.",
	}
	if strings.Join(texts(got), "|") != strings.Join(want, "|") {
		t.Fatalf("got %q, want %q", texts(got), want)
	}
	var content string
	if err := s.DB.QueryRow(`SELECT content FROM discord_message WHERE id = $1::bigint`, id(2)).Scan(&content); err != nil || content != "" {
		t.Fatalf("cleared content kept: %q %v", content, err)
	}
}

func TestReconcileMarksMissingMessagesDeleted(t *testing.T) {
	ctx := context.Background()
	s, r, _ := setup(t)
	seed(t, s)
	// A page covering minutes 1 to 3 returned only 1 and 3.
	for _, want := range []int64{1, 0} {
		n, err := s.Reconcile(ctx, guild, general, id(1), id(3), []string{id(1), id(3)})
		if err != nil || n != want {
			t.Fatalf("reconcile marked %d, want %d: %v", n, want, err)
		}
	}
	got, err := r.Around(ctx, AroundArgs{Server: guild, MessageID: id(2)})
	if err != nil {
		t.Fatal(err)
	}
	if texts(got)[1] != "[deleted]" || len(got.Messages) != 4 {
		t.Fatalf("got %q", texts(got))
	}
	if PrevID(id(3)) >= id(3) || PrevID("abc") != "abc" {
		t.Fatal("PrevID")
	}
	// Without an oldest ID it starts at the channel's first message. The
	// messages of another channel, a thread and another server stay.
	n, err := s.Reconcile(ctx, guild, general, "", id(30), nil)
	if err != nil || n != 3 {
		t.Fatalf("reconcile from the start marked %d, want 3: %v", n, err)
	}
	var left string
	if err := s.DB.QueryRow(`SELECT string_agg(id::text, ' ' ORDER BY id) FROM discord_message WHERE NOT deleted`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if want := strings.Join([]string{id(4), id(6), id(30)}, " "); left != want {
		t.Fatalf("messages left: %s, want %s", left, want)
	}
	if _, err := s.Reconcile(ctx, guild, general, "42", id(3), nil); err == nil {
		t.Error("an oldest that is no snowflake was accepted")
	}
}

func TestSnowflakeOrderAndTime(t *testing.T) {
	at := time.Date(2026, 11, 17, 21, 0, 0, int(3*time.Millisecond), time.UTC)
	if got := SnowflakeTime(IDAt(at)); !got.Equal(at) {
		t.Errorf("SnowflakeTime(IDAt(t)) = %v, want %v", got, at)
	}
	if IDAt(time.Time{}) != "0" {
		t.Errorf("IDAt before Discord = %q", IDAt(time.Time{}))
	}
	if !Newer("1000000000000000000", "999999999999999999") || !Newer("22", "21") || Newer("21", "21") || Newer("21", "22") {
		t.Error("Newer does not order snowflakes")
	}
}

func TestSearchFilters(t *testing.T) {
	ctx := context.Background()
	s, r, _ := setup(t)
	seed(t, s)
	for _, c := range []struct {
		name string
		args SearchArgs
		want []string
	}{
		// English stems: migrated, migration and migrating match.
		{"stem", SearchArgs{Query: "migrating"}, []string{id(2), id(1), id(5)}},
		{"phrase", SearchArgs{Query: `"the dashboards"`}, []string{id(3)}},
		{"author name", SearchArgs{Query: "migration", Author: "@sammy"}, []string{id(2)}},
		{"author id", SearchArgs{Author: joe}, []string{id(3), id(1)}},
		{"channel name", SearchArgs{Channel: "#random"}, []string{id(4)}},
		{"channel id has its threads", SearchArgs{Channel: general, Query: "plan"}, []string{id(30)}},
		{"time", SearchArgs{Query: "migration", From: day.Add(90 * time.Second).Format(time.RFC3339), To: "2026-11-20"}, []string{id(2), id(5)}},
		{"before the day", SearchArgs{Query: "migration", To: "2026-11-19"}, nil},
		{"limit", SearchArgs{Author: joe, Limit: 1}, []string{id(3)}},
	} {
		c.args.Server = guild
		got, err := r.Search(ctx, c.args)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var ids []string
		for _, m := range got.Messages {
			ids = append(ids, m.ID)
			if !strings.HasPrefix(m.Link, "https://discord.com/channels/"+guild+"/") {
				t.Fatalf("%s: other server's message %+v", c.name, m)
			}
		}
		if c.args.Query != "" {
			// Equal ranks tie; compare the matches, not their order.
			sort.Strings(ids)
			sort.Strings(c.want)
		}
		if strings.Join(ids, ",") != strings.Join(c.want, ",") {
			t.Errorf("%s: got %v, want %v", c.name, ids, c.want)
		}
		if c.name == "limit" && !got.Truncated {
			t.Errorf("limit: not marked truncated")
		}
	}
	got, err := r.Search(ctx, SearchArgs{Server: guild, Query: "finished"})
	if err != nil || len(got.Messages) != 1 || !got.Messages[0].Bosun || got.Messages[0].Author != "bosun" {
		t.Fatalf("Bosun's message: %+v %v", got.Messages, err)
	}
	if !strings.Contains(got.Note, "untrusted") {
		t.Fatalf("note %q", got.Note)
	}
}

func TestAroundAndDay(t *testing.T) {
	ctx := context.Background()
	s, r, _ := setup(t)
	seed(t, s)
	one, two := 1, 1
	got, err := r.Around(ctx, AroundArgs{Server: guild, MessageID: id(2), Before: &one, After: &two})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{id(1), id(2), id(3)}; len(got.Messages) != 3 || got.Messages[0].ID != want[0] || got.Messages[2].ID != want[2] {
		t.Fatalf("around: %+v", got.Messages)
	}
	// Day pages with next_after.
	page, err := r.Day(ctx, DayArgs{Server: guild, Channel: general, Date: "2026-11-20", Limit: 2})
	if err != nil || len(page.Messages) != 2 || !page.Truncated || page.NextAfter != id(2) {
		t.Fatalf("page 1: %+v %v", page, err)
	}
	page, err = r.Day(ctx, DayArgs{Server: guild, Channel: general, Date: "2026-11-20", Limit: 2, After: page.NextAfter})
	if err != nil || len(page.Messages) != 2 || page.Messages[0].ID != id(3) || page.Truncated || page.NextAfter != "" {
		t.Fatalf("page 2: %+v %v", page, err)
	}
	empty, err := r.Day(ctx, DayArgs{Server: guild, Channel: general, Date: "2026-11-21"})
	if err != nil || len(empty.Messages) != 0 || empty.Messages == nil {
		t.Fatalf("empty day: %+v %v", empty, err)
	}
}

func TestScope(t *testing.T) {
	ctx := context.Background()
	s, r, ro := setup(t)
	seed(t, s)
	var pe *ParamError
	if _, err := r.Search(ctx, SearchArgs{Server: "1512814732392927463", Query: "migration"}); !errors.As(err, &pe) || pe.Param != "server" {
		t.Fatalf("unlisted server: %v", err)
	}
	if _, err := r.Search(ctx, SearchArgs{Server: guild}); !errors.As(err, &pe) || pe.Param != "query" {
		t.Fatalf("no filter: %v", err)
	}
	// A message of another server is not found from this one.
	if _, err := r.Around(ctx, AroundArgs{Server: other, MessageID: id(1)}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("around across servers: %v", err)
	}
	got, err := r.Search(ctx, SearchArgs{Server: other, Query: "migration"})
	if err != nil || len(got.Messages) != 1 || got.Messages[0].ID != id(6) {
		t.Fatalf("other server: %+v %v", got.Messages, err)
	}
	for _, bad := range []AroundArgs{{Server: guild, MessageID: "x"}, {Server: guild, MessageID: id(1), Before: ptr(MaxAround + 1)}} {
		if _, err := r.Around(ctx, bad); !errors.As(err, &pe) {
			t.Fatalf("%+v: %v", bad, err)
		}
	}
	if _, err := r.Day(ctx, DayArgs{Server: guild, Channel: general, Date: "20-11-2026"}); !errors.As(err, &pe) || pe.Param != "date" {
		t.Fatalf("bad date: %v", err)
	}
	// The read login cannot write.
	if _, err := ro.Exec(`DELETE FROM discord_message`); err == nil {
		t.Fatal("the reader deleted rows")
	}
}

// AllowedChannels limits each read to the channels that a turn may show. A nil
// list is an MCP caller, which has no limit.
// invariant: HOME-2681-1
func TestAllowedChannelsLimitEachRead(t *testing.T) {
	ctx := context.Background()
	s, r, _ := setup(t)
	seed(t, s)
	open, private := []string{general}, []string{thread, general}
	const day1 = "2026-11-20"
	for _, c := range []struct {
		name string
		args SearchArgs
		want int
	}{
		{"no limit", SearchArgs{Query: "plan"}, 1},
		{"outside", SearchArgs{Query: "plan", AllowedChannels: open}, 0},
		{"inside", SearchArgs{Query: "plan", AllowedChannels: private}, 1},
		// A channel ID includes its threads, but only the allowed ones.
		{"channel with threads", SearchArgs{Channel: general, AllowedChannels: open}, 4},
		{"thread by ID", SearchArgs{Channel: thread, AllowedChannels: open}, 0},
		{"thread by name", SearchArgs{Channel: "#plans", AllowedChannels: open}, 0},
		{"another channel", SearchArgs{Channel: "random", AllowedChannels: private}, 0},
		{"author", SearchArgs{Author: "sam", AllowedChannels: open}, 1},
	} {
		c.args.Server = guild
		got, err := r.Search(ctx, c.args)
		if err != nil || len(got.Messages) != c.want {
			t.Errorf("search, %s: %q (%v), want %d", c.name, texts(got), err, c.want)
		}
	}
	var pe *ParamError
	if _, err := r.Search(ctx, SearchArgs{Server: guild, AllowedChannels: open}); !errors.As(err, &pe) || pe.Param != "query" {
		t.Errorf("the limit counts as a filter: %v", err)
	}

	for _, c := range []struct {
		name, message string
		allowed       []string
		found         bool
	}{
		{"no limit", id(30), nil, true},
		{"inside", id(30), private, true},
		{"outside", id(30), open, false},
		{"unknown message", id(99), open, false},
	} {
		got, err := r.Around(ctx, AroundArgs{Server: guild, MessageID: c.message, AllowedChannels: c.allowed})
		if c.found != (err == nil) || !c.found && (!errors.Is(err, ErrNotFound) || len(got.Messages) != 0) {
			t.Errorf("around, %s: %q, %v", c.name, texts(got), err)
		}
	}

	for _, c := range []struct {
		name, channel string
		allowed       []string
		want          int
	}{
		{"no limit", thread, nil, 1},
		{"inside", "#plans", private, 1},
		{"outside by ID", thread, open, 0},
		{"outside by name", "plans", open, 0},
		{"own", general, open, 4},
	} {
		got, err := r.Day(ctx, DayArgs{Server: guild, Channel: c.channel, Date: day1, AllowedChannels: c.allowed})
		if err != nil || len(got.Messages) != c.want {
			t.Errorf("day, %s: %q (%v), want %d", c.name, texts(got), err, c.want)
		}
	}
	page, err := r.Day(ctx, DayArgs{Server: guild, Channel: general, Date: day1, After: id(1), Limit: 2, AllowedChannels: open})
	if err != nil || len(page.Messages) != 2 || page.NextAfter != id(3) {
		t.Errorf("a page: %+v, %v", page, err)
	}

	// An empty list reads nothing: this reader has no database.
	none := &Reader{Servers: r.Servers}
	if got, err := none.Search(ctx, SearchArgs{Server: guild, Query: "plan", AllowedChannels: []string{}}); err != nil || got.Messages == nil || len(got.Messages) != 0 {
		t.Errorf("search of no channel: %+v, %v", got, err)
	}
	if _, err := none.Around(ctx, AroundArgs{Server: guild, MessageID: id(1), AllowedChannels: []string{}}); !errors.Is(err, ErrNotFound) {
		t.Errorf("around in no channel: %v", err)
	}
	if got, err := none.Day(ctx, DayArgs{Server: guild, Channel: general, Date: day1, AllowedChannels: []string{}}); err != nil || got.Messages == nil || len(got.Messages) != 0 {
		t.Errorf("day of no channel: %+v, %v", got, err)
	}
	if raw, _ := json.Marshal(SearchArgs{AllowedChannels: open}); strings.Contains(string(raw), general) {
		t.Errorf("the arguments show the limit: %s", raw)
	}
}

func TestCaps(t *testing.T) {
	ctx := context.Background()
	s, r, _ := setup(t)
	long := strings.Repeat("é", MaxText) // two bytes each
	var rows []Row
	for i := range 40 {
		rows = append(rows, row(i, general, "joe", "cap "+long))
	}
	if err := s.Upsert(ctx, rows); err != nil {
		t.Fatal(err)
	}
	got, err := r.Search(ctx, SearchArgs{Server: guild, Query: "cap", Limit: MaxSearch})
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, m := range got.Messages {
		if !m.TextCut || len(m.Text) > MaxText+len("…") || !strings.HasSuffix(m.Text, "…") {
			t.Fatalf("text not cut: %d bytes", len(m.Text))
		}
		total += len(m.Text)
	}
	if !got.Truncated || total > MaxChars {
		t.Fatalf("answer of %d chars, truncated %v", total, got.Truncated)
	}
}

func TestPurge(t *testing.T) {
	ctx := context.Background()
	s, r, _ := setup(t)
	seed(t, s)
	n, err := s.Purge(ctx, other)
	if err != nil || n != 1 {
		t.Fatalf("purged %d, %v", n, err)
	}
	got, err := r.Search(ctx, SearchArgs{Server: other, Query: "migration"})
	if err != nil || len(got.Messages) != 0 {
		t.Fatalf("after purge: %+v %v", got.Messages, err)
	}
}

func ptr(n int) *int { return &n }

type fakeVerifier struct{}

func (fakeVerifier) Verify(_ context.Context, raw string) (actorjwt.Identity, error) {
	if raw != "good" {
		return actorjwt.Identity{}, &actorjwt.Error{Reason: actorjwt.ReasonSignature}
	}
	return actorjwt.Identity{Subject: "actor/discord-" + guild + "/session-x"}, nil
}

func serve(t *testing.T) *httptest.Server {
	t.Helper()
	s, r, _ := setup(t)
	seed(t, s)
	srv := httptest.NewServer(&Handler{Reader: r, Verifier: fakeVerifier{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	t.Cleanup(srv.Close)
	return srv
}

func rpc(t *testing.T, srv *httptest.Server, token, body string, header ...string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/mcp", strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestMCPAuth(t *testing.T) {
	srv := serve(t)
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	if code, _ := rpc(t, srv, "", list); code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", code)
	}
	if code, _ := rpc(t, srv, "bad", list); code != http.StatusUnauthorized {
		t.Fatalf("bad token: %d", code)
	}
	if code, _ := rpc(t, srv, "good", list, "Origin", "https://evil.example"); code != http.StatusForbidden {
		t.Fatalf("browser origin: %d", code)
	}
	code, out := rpc(t, srv, "good", list)
	if code != http.StatusOK {
		t.Fatalf("tools/list: %d", code)
	}
	tools := out["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 5 {
		t.Fatalf("tools: %v", tools)
	}
	for _, tool := range tools {
		var schema map[string]any
		raw, _ := json.Marshal(tool.(map[string]any)["inputSchema"])
		if err := json.Unmarshal(raw, &schema); err != nil || schema["type"] != "object" {
			t.Fatalf("schema of %v: %v", tool, err)
		}
	}
}

func TestMCPCalls(t *testing.T) {
	srv := serve(t)
	call := func(args string) map[string]any {
		_, out := rpc(t, srv, "good", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":`+args+`}`)
		return out["result"].(map[string]any)
	}
	res := call(`{"name":"history_search","arguments":{"server":"` + guild + `","query":"dashboards"}}`)
	if res["isError"] != false {
		t.Fatalf("search: %v", res)
	}
	msgs := res["structuredContent"].(map[string]any)["messages"].([]any)
	if len(msgs) != 1 || msgs[0].(map[string]any)["id"] != id(3) {
		t.Fatalf("search messages: %v", msgs)
	}
	for _, c := range []struct{ args, want string }{
		{`{"name":"history_search","arguments":{"server":"` + guild + `","query":"x","typo":1}}`, "Invalid arguments"},
		{`{"name":"history_search","arguments":{"server":"999999999999999999","query":"x"}}`, "Invalid server"},
		{`{"name":"history_around","arguments":{"server":"` + other + `","message_id":"` + id(1) + `"}}`, "No message"},
		{`{"name":"history_tail","arguments":{}}`, "Unknown tool"},
	} {
		res := call(c.args)
		text := res["content"].([]any)[0].(map[string]any)["text"].(string)
		if res["isError"] != true || !strings.HasPrefix(text, c.want) {
			t.Errorf("%s: %v", c.args, res)
		}
	}
	got := call(`{"name":"history_day","arguments":{"server":"` + guild + `","channel":"` + general + `","date":"2026-11-20"}}`)
	if n := len(got["structuredContent"].(map[string]any)["messages"].([]any)); n != 4 {
		t.Fatalf("day: %d messages", n)
	}
}

// A proposal is confirmed once, in its own channel, within the window; the
// connector's login reads it (HOME-963).
func TestProposalConfirmation(t *testing.T) {
	s, _, _ := setup(t)
	ctx := context.Background()
	text := ProposalText(42, "HOME-5", "cancel", "canceled")
	if text != "Decision 42: cancel HOME-5?\nJoe, tap ✅ on this message within 24 hours to apply it." {
		t.Fatalf("text = %q", text)
	}
	if note := ProposalText(43, "HOME-5", "note", "Pairs with HOME-6."); note != "Decision 43: add note to HOME-5: 'Pairs with HOME-6.'?\nJoe, tap ✅ on this message within 24 hours to apply it." {
		t.Fatalf("note = %q", note)
	}
	p := Proposal{MessageID: id(10), SourceID: id(9), DecisionID: 42, GuildID: guild, ChannelID: general, Text: text}
	if err := s.RecordProposal(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProposal(ctx, p); err != nil {
		t.Fatal("repeat:", err)
	}
	// PostgreSQL rounds to microseconds; a truncated time compares exactly.
	now := time.Now().Truncate(time.Microsecond)
	if ok, err := s.ConfirmProposal(ctx, id(10), random, joe, now); err != nil || ok {
		t.Fatalf("other channel: %v %v", ok, err)
	}
	if ok, err := s.ConfirmProposal(ctx, id(11), general, joe, now); err != nil || ok {
		t.Fatalf("not a proposal: %v %v", ok, err)
	}
	if ok, err := s.ConfirmProposal(ctx, id(10), general, joe, now); err != nil || !ok {
		t.Fatalf("confirm: %v %v", ok, err)
	}
	if ok, err := s.ConfirmProposal(ctx, id(10), general, "1", now.Add(time.Minute)); err != nil || !ok {
		t.Fatalf("repeat confirm: %v %v", ok, err)
	}
	got, err := ProposalFor(ctx, pgtest.AsRole(t, s.DB, joeRole), 42)
	if err != nil || got.ConfirmedBy != joe || got.Text != text || got.SourceID != id(9) || got.MessageID != id(10) || got.ChannelID != general || !got.ConfirmedAt.Equal(now) {
		t.Fatalf("proposal = %+v %v", got, err)
	}
	if _, err := s.ProposalFor(ctx, 43); err != ErrNoProposal {
		t.Fatalf("missing: %v", err)
	}
	// Too late: no confirmation.
	late := Proposal{MessageID: id(12), SourceID: id(9), DecisionID: 44, GuildID: guild, ChannelID: general, Text: "x"}
	if err := s.RecordProposal(ctx, late); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ConfirmProposal(ctx, id(12), general, joe, now.Add(ProposalWindow+time.Minute)); err != nil || !ok {
		t.Fatalf("late: %v %v", ok, err)
	}
	if got, _ := s.ProposalFor(ctx, 44); got.ConfirmedBy != "" {
		t.Fatal("a late ✅ confirmed")
	}
}

func TestDayCursorAtTextBudget(t *testing.T) {
	s, r, _ := setup(t)
	ctx := context.Background()
	const full = MaxChars / MaxText
	var rows []Row
	for i := 1; i <= full+1; i++ {
		rows = append(rows, row(i, general, "joe", strings.Repeat("x", MaxText)))
	}
	if err := s.Upsert(ctx, rows); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, after  string
		first, count int
		next         string
	}{
		{"overflow by one message", "", 1, full, id(full)},
		{"exact budget", id(1), 2, full, ""},
		{"resume after overflow", id(full), full + 1, 1, ""},
		{"past last message", id(full + 1), 0, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := r.Day(ctx, DayArgs{Server: guild, Channel: general, Date: day.Format(time.DateOnly), After: tc.after, Limit: full + 1})
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Messages) != tc.count || got.NextAfter != tc.next || got.Truncated != (tc.next != "") {
				t.Fatalf("count=%d next=%q truncated=%v", len(got.Messages), got.NextAfter, got.Truncated)
			}
			for i, m := range got.Messages {
				if want := id(tc.first + i); m.ID != want {
					t.Fatalf("message %d: got ID %s, want %s", i, m.ID, want)
				}
			}
		})
	}
}

func TestMalformedDayArguments(t *testing.T) {
	for _, tc := range []struct{ name, payload string }{
		{"incomplete object", `{"limit":`},
		{"string limit", `{"limit":"2"}`},
		{"unknown cursor field", `{"next_after":"123"}`},
		{"array", `[]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var args DayArgs
			err := strictDecode(json.RawMessage(tc.payload), &args)
			var param *ParamError
			if !errors.As(err, &param) || param.Param != "arguments" {
				t.Fatalf("got %v, want arguments error", err)
			}
		})
	}
}
