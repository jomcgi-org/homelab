package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
	"github.com/jomcgi/homelab/projects/factory/discord/turnplace"
)

const noteNames = " note_set note_get note_list note_delete"

// fakeNotes is a NoteStore in memory, with the scopes of archive.Store.
type fakeNotes struct {
	rows   []archive.NoteRecord
	limits []int
	calls  int
	err    error
	// after runs at the end of the next call that succeeds, and only then.
	after func()
}

func (s *fakeNotes) done() {
	if run := s.after; run != nil {
		s.after = nil
		run()
	}
}

func (s *fakeNotes) index(guildID, channelID string, private bool, name string) int {
	return slices.IndexFunc(s.rows, func(r archive.NoteRecord) bool {
		return r.GuildID == guildID && r.Private == private && (!private || r.ChannelID == channelID) && strings.EqualFold(r.Name, name)
	})
}

func (s *fakeNotes) SetNote(_ context.Context, n archive.NoteRecord, maxNotes int) (archive.NoteRecord, bool, error) {
	s.calls++
	s.limits = append(s.limits, maxNotes)
	if s.err != nil {
		return archive.NoteRecord{}, false, s.err
	}
	defer s.done()
	n.UpdatedAt = time.Date(2026, 12, 1, 9, 0, s.calls, 0, time.UTC)
	i := s.index(n.GuildID, n.ChannelID, n.Private, n.Name)
	if i < 0 {
		s.rows = append(s.rows, n)
		return n, true, nil
	}
	n.CreatorID, n.ChannelID = s.rows[i].CreatorID, s.rows[i].ChannelID
	s.rows[i] = n
	return n, false, nil
}

func (s *fakeNotes) GetNote(_ context.Context, guildID, channelID string, private bool, name, scope string) (archive.NoteRecord, error) {
	s.calls++
	if s.err != nil {
		return archive.NoteRecord{}, s.err
	}
	defer s.done()
	if private && scope != "server" {
		if i := s.index(guildID, channelID, true, name); i >= 0 {
			return s.rows[i], nil
		}
	}
	if scope != "channel" {
		if i := s.index(guildID, channelID, false, name); i >= 0 {
			return s.rows[i], nil
		}
	}
	return archive.NoteRecord{}, archive.ErrNoteNotFound
}

func (s *fakeNotes) ListNotes(_ context.Context, guildID, channelID string, private bool) ([]archive.NoteSummary, error) {
	s.calls++
	defer s.done()
	var out []archive.NoteSummary
	for _, r := range s.rows {
		if r.GuildID == guildID && (!r.Private || private && r.ChannelID == channelID) {
			out = append(out, archive.NoteSummary{Name: r.Name, Private: r.Private, CreatorID: r.CreatorID, UpdatedBy: r.UpdatedBy, UpdatedAt: r.UpdatedAt, Bytes: len(r.Body)})
		}
	}
	return out, s.err
}

func (s *fakeNotes) DeleteNote(_ context.Context, guildID, channelID string, private bool, name, actorID string, operator bool) (archive.NoteRecord, error) {
	s.calls++
	i := s.index(guildID, channelID, private, name)
	switch {
	case s.err != nil:
		return archive.NoteRecord{}, s.err
	case i < 0:
		return archive.NoteRecord{}, archive.ErrNoteNotFound
	case s.rows[i].CreatorID != actorID && !operator:
		return archive.NoteRecord{}, archive.ErrNoteForbidden
	}
	row := s.rows[i]
	s.rows = slices.Delete(s.rows, i, i+1)
	return row, nil
}

type noteFixture struct {
	*toolFixture
	notes *fakeNotes
}

func newNotes(t *testing.T) *noteFixture {
	t.Helper()
	f := &noteFixture{newTools(t), &fakeNotes{}}
	f.b.Notes = f.notes
	return f
}

// as runs one tool for an author in the place that the bridge now gives a channel
// of server A.
func (f *noteFixture) as(t *testing.T, channel, author string, operator bool, tool, args string) string {
	t.Helper()
	place, scope, _ := f.b.Places.turnScope(placeGuildA, channel)
	ctx := withToolTurn(withTurnPlace(t.Context(), place), toolTurn{
		guildID: placeGuildA, channelID: channel, authorID: author, operator: operator, scope: scope,
	})
	out, refused := f.b.turnTools(ctx).call(ctx, tool, args)
	if refused != nil {
		return refused.reason
	}
	return toolResult(out)
}

// setAccess opens or closes a channel of server A for its members.
func (f *noteFixture) setAccess(channel string, open bool) {
	overwrites := `{"id":"` + placeGuildA + `","allow":"0","deny":"1024"}`
	if open {
		overwrites = ""
	}
	f.b.Places.Apply("CHANNEL_UPDATE", json.RawMessage(`{"id":"`+channel+`","guild_id":"`+placeGuildA+`","type":0,"permission_overwrites":[`+overwrites+`]}`))
}

func hasNoteTool(names string) bool { return strings.Contains(names, "note_") }

// invariant: HOME-2799-8
func TestOnlyAKnownPlaceGetsTheNoteTools(t *testing.T) {
	for name, c := range map[string]struct {
		channel string
		change  func(f *noteFixture)
		want    bool
	}{
		"open":            {openA, nil, true},
		"thread":          {threadA, nil, true},
		"private":         {closedA, nil, true},
		"unknown channel": {missingA, nil, false},
		"no channel ID":   {"", nil, false},
		"no store":        {openA, func(f *noteFixture) { f.b.Notes = nil }, false},
		"no places":       {openA, func(f *noteFixture) { f.b.Places = &Places{} }, false},
	} {
		f := newNotes(t)
		if c.change != nil {
			c.change(f)
		}
		sent := f.turn(t, c.channel, says("done"))
		if names := sent[0].allTools(t); strings.Contains(names, noteNames) != c.want || hasNoteTool(names) != c.want {
			t.Errorf("%s: tools %q, want notes %t", name, names, c.want)
		}
		sent = f.turn(t, c.channel, loads("notes"), says("done"))
		if names := toolNames(sent[len(sent)-1]); strings.Contains(names, noteNames) != c.want || hasNoteTool(names) != c.want {
			t.Errorf("%s: tools %q after loading, want notes %t", name, names, c.want)
		}
		for _, tool := range sent[len(sent)-1].Tools {
			schema := string(tool.Function.Parameters)
			if strings.HasPrefix(tool.Function.Name, "note_") && (!json.Valid(tool.Function.Parameters) || !strings.Contains(schema, `"additionalProperties":false`)) {
				t.Errorf("%s: schema %s", tool.Function.Name, schema)
			}
		}
	}

	f := newNotes(t)
	turn := toolTurn{guildID: placeGuildA, channelID: openA, authorID: "u1", scope: RecallScope{channels: []string{openA}}}
	change := func(c func(*toolTurn)) toolTurn { x := turn; c(&x); return x }
	open := openPlaceA()
	for name, c := range map[string]struct {
		turn  toolTurn
		place *turnplace.Place
		want  bool
	}{
		"same place":    {turn, &open, true},
		"no place":      {turn, nil, false},
		"empty place":   {turn, &turnplace.Place{}, false},
		"other server":  {turn, &turnplace.Place{Server: placeGuildB, Channel: openA}, false},
		"other channel": {turn, &turnplace.Place{Server: placeGuildA, Channel: openA2}, false},
		"no scope":      {change(func(x *toolTurn) { x.scope = RecallScope{} }), &open, false},
		"no author":     {change(func(x *toolTurn) { x.authorID = "" }), &open, false},
		"no server":     {change(func(x *toolTurn) { x.guildID = "" }), &turnplace.Place{Channel: openA}, false},
		"no channel":    {change(func(x *toolTurn) { x.channelID = "" }), &turnplace.Place{Server: placeGuildA}, false},
	} {
		ctx := withToolTurn(t.Context(), c.turn)
		if c.place != nil {
			ctx = withTurnPlace(ctx, *c.place)
		}
		if got := f.b.turnTools(ctx).has("note_get"); got != c.want {
			t.Errorf("%s: notes %t, want %t", name, got, c.want)
		}
	}
}

// invariant: HOME-2799-8
func TestAnOpenChannelKeepsNotesOfTheServer(t *testing.T) {
	f := newNotes(t)
	if got := f.call(t, openA, "note_set", appArgs("name", " Boat Plan ", "body", "# Boat\n- one <b>&</b>\n")); got != `{"bytes":22,"created":true,"name":"Boat Plan","scope":"server"}` {
		t.Fatalf("set: %s", got)
	}
	want := archive.NoteRecord{
		GuildID: placeGuildA, ChannelID: openA, Name: "Boat Plan", Body: "# Boat\n- one <b>&</b>\n", CreatorID: "u1", UpdatedBy: "u1",
	}
	got := f.notes.rows[0]
	if got.UpdatedAt = (time.Time{}); got != want || f.notes.limits[0] != 100 {
		t.Errorf("stored %+v with limit %d", got, f.notes.limits[0])
	}
	if got := f.as(t, openA2, "u2", false, "note_set", appArgs("name", "boat plan", "body", "two")); got != `{"bytes":3,"created":false,"name":"boat plan","scope":"server"}` {
		t.Errorf("change: %s", got)
	}
	note := `"note":"` + notesUntrustedNote + `"`
	for _, args := range []string{`{"name":"BOAT PLAN"}`, `{"name":"boat plan","scope":"server"}`} {
		if got := f.call(t, threadA, "note_get", args); got != `{"body":"two","bytes":3,"name":"boat plan",`+note+`,"scope":"server","updated_at":"2026-12-01T09:00:02Z"}` {
			t.Errorf("get %s: %s", args, got)
		}
	}
	if got := f.call(t, openA2, "note_list", ""); got != `{`+note+`,"notes":[{"name":"boat plan","scope":"server","updated_at":"2026-12-01T09:00:02Z","bytes":3}]}` {
		t.Errorf("list: %s", got)
	}
	if got := f.call(t, openA, "note_delete", `{"name":"boat plan"}`); got != `{"deleted":true,"name":"boat plan","scope":"server"}` {
		t.Errorf("delete: %s", got)
	}
	if got := f.call(t, openA, "note_list", "{}"); !strings.Contains(got, `"notes":[]`) || !strings.Contains(got, note) {
		t.Errorf("empty list: %s", got)
	}
	if got := f.call(t, openA, "note_get", `{"name":"boat plan"}`); got != `{"error":"`+errNoteNotFound.text+`"}` {
		t.Errorf("get after the delete: %s", got)
	}
}

// A private channel reads the notes of the server and changes only its own.
// invariant: HOME-2799-8
func TestAPrivateChannelKeepsItsOwnNotes(t *testing.T) {
	f := newNotes(t)
	set := func(channel, name, body string) string {
		return f.as(t, channel, "u1", false, "note_set", appArgs("name", name, "body", body))
	}
	get := func(channel, name, scope string) string {
		t.Helper()
		got := f.as(t, channel, "u1", false, "note_get", appArgs("name", name, "scope", scope))
		var out struct{ Body, Scope, Note string }
		if json.Unmarshal([]byte(got), &out) != nil {
			return got
		}
		if out.Note != notesUntrustedNote {
			t.Errorf("%s: no untrusted note", got)
		}
		return out.Scope + ":" + out.Body
	}
	set(openA, "plan", "open text")
	if got := get(closedA, "plan", ""); got != "server:open text" {
		t.Errorf("a private channel reads %s", got)
	}
	if got := f.as(t, closedA, "u1", true, "note_delete", `{"name":"plan"}`); got != "not_found" {
		t.Errorf("a private channel deletes an open note: %s", got)
	}
	if got := set(closedA, "Plan", "private text"); got != `{"bytes":12,"created":true,"name":"Plan","scope":"channel"}` {
		t.Fatalf("private set: %s", got)
	}
	if row := f.notes.rows[1]; !row.Private || row.ChannelID != closedA || f.notes.limits[1] != 50 {
		t.Errorf("stored %+v with limit %d", row, f.notes.limits[1])
	}
	set(closedA, "secret", "private text")
	check := func(when string, cases [][4]string) {
		t.Helper()
		for _, c := range cases {
			if got := get(c[0], c[1], c[2]); got != c[3] {
				t.Errorf("%s: get %q in %s: %s, want %s", when, c[1:3], c[0], got, c[3])
			}
		}
	}
	list := func(channel string) string {
		var out struct{ Notes []noteItem }
		got := f.as(t, channel, "u1", true, "note_list", "{}")
		if err := json.Unmarshal([]byte(got), &out); err != nil || strings.Contains(got, "text\"") {
			t.Errorf("list: %s", got)
		}
		var names []string
		for _, n := range out.Notes {
			names = append(names, n.Scope+":"+n.Name)
		}
		return strings.Join(names, " ")
	}
	check("closed", [][4]string{
		{closedA, "plan", "", "channel:private text"},
		{closedA, "plan", "channel", "channel:private text"},
		{closedA, "plan", "server", "server:open text"},
		{closedThrA, "plan", "", "server:open text"},
		{closedThrA, "secret", "", "not_found"},
		{openA, "plan", "", "server:open text"},
		{openA, "plan", "channel", "not_found"},
		{openA, "secret", "", "not_found"},
	})
	for channel, want := range map[string]string{openA: "server:plan", closedA: "server:plan channel:Plan channel:secret", closedThrA: "server:plan"} {
		if got := list(channel); got != want {
			t.Errorf("list in %s: %q, want %q", channel, got, want)
		}
	}

	// The channel opens. Its private notes stay hidden, also for Joe.
	f.setAccess(closedA, true)
	check("opened", [][4]string{
		{closedA, "plan", "", "server:open text"},
		{closedA, "plan", "channel", "not_found"},
		{closedA, "secret", "", "not_found"},
		{closedA, "secret", "server", "not_found"},
	})
	if got := list(closedA); got != "server:plan" {
		t.Errorf("list in the opened channel: %q", got)
	}
	if got := f.as(t, closedA, "u1", true, "note_delete", `{"name":"secret"}`); got != "not_found" {
		t.Errorf("delete in the opened channel: %s", got)
	}
	if got := set(closedA, "secret", "now open"); !strings.Contains(got, `"created":true`) || !strings.Contains(got, `"scope":"server"`) {
		t.Errorf("set in the opened channel: %s", got)
	}
	f.setAccess(closedA, false)
	check("closed again", [][4]string{{closedA, "secret", "", "channel:private text"}, {openA, "secret", "", "server:now open"}})
}

// invariant: HOME-2799-8
func TestOnlyTheCreatorOrJoeDeletesANote(t *testing.T) {
	for _, channel := range []string{openA, closedA} {
		f := newNotes(t)
		for _, name := range []string{"one", "two"} {
			f.as(t, channel, "u1", false, "note_set", appArgs("name", name, "body", "x"))
		}
		if got := f.as(t, channel, "u2", false, "note_delete", `{"name":"one"}`); got != "forbidden" || len(f.notes.rows) != 2 {
			t.Errorf("another member: %s", got)
		}
		if got := f.as(t, channel, "u1", false, "note_delete", `{"name":"ONE"}`); !strings.Contains(got, `"deleted":true`) {
			t.Errorf("the creator: %s", got)
		}
		if got := f.as(t, channel, "u3", true, "note_delete", `{"name":"two"}`); !strings.Contains(got, `"deleted":true`) || len(f.notes.rows) != 0 {
			t.Errorf("Joe: %s", got)
		}
	}
}

// invariant: HOME-2799-8
func TestTheTextOfANoteIsSanitized(t *testing.T) {
	f := newNotes(t)
	hidden := "a\u202Eb\u200Bc\U000E0041\U000E0042\u0007\u009Bd\uFEFF\r\n\t- tab\n\n**bold** `code`\n"
	f.as(t, openA, "u1", false, "note_set", appArgs("name", "n", "body", hidden))
	if want := "abcd\n\t- tab\n\n**bold** `code`\n"; len(f.notes.rows) != 1 || f.notes.rows[0].Body != want {
		t.Fatalf("stored %+v", f.notes.rows)
	}
	// The indentation of a list and of code has a meaning, so each space stays.
	const markdown = "# Plan\n\n- one\n  - two\n    - three\n\n\n    if a  {\n\t\tb()\n    }\n"
	f.as(t, openA, "u1", false, "note_set", appArgs("name", "n", "body", "  "+strings.NewReplacer(
		"two", "t\U000E0041\U000E0042wo", "    - ", "  \u00A0\u3000- \u202E", "\n", "\r\n",
	).Replace(markdown)))
	if got := f.notes.rows[0].Body; got != "  "+markdown {
		t.Errorf("stored Markdown %q, want %q", got, "  "+markdown)
	}
	for name, c := range map[string]struct{ body, want string }{
		"at the limit":          {strings.Repeat("é", MaxNoteBytes/2), `"bytes":8192`},
		"over the limit":        {strings.Repeat("a", MaxNoteBytes+1), "text_too_long"},
		"over with hidden text": {strings.Repeat("a", MaxNoteBytes-1) + "\u200B", "text_too_long"},
		"over with spaces":      {"a" + strings.Repeat(" ", MaxNoteBytes), "text_too_long"},
		"empty":                 {"", "empty_text"},
		"only hidden text":      {"\u200B\u202E \n\U000E0041", "empty_text"},
		"NUL":                   {"a\x00b", "bad_arguments"},
	} {
		f.notes.rows = nil
		got := f.as(t, openA, "u1", false, "note_set", appArgs("name", "n", "body", c.body))
		if !strings.Contains(got, c.want) || (len(f.notes.rows) == 1) != strings.HasPrefix(c.want, `"`) {
			t.Errorf("%s: %s", name, got)
		}
	}
}

// invariant: HOME-2799-8
func TestTheNameOfANoteIsSafe(t *testing.T) {
	f := newNotes(t)
	for _, name := range []string{"a", "Boat plan", "recipes/soup.v2", "été_1-b", "東京", strings.Repeat("é", 64), " \tx\n"} {
		if got := f.as(t, openA, "u1", false, "note_set", appArgs("name", name, "body", "x")); !strings.Contains(got, `"created":true`) {
			t.Errorf("%q: %s", name, got)
		}
	}
	calls := f.notes.calls
	for name, want := range map[string]string{
		"": "empty_text", " \n": "empty_text", strings.Repeat("a", 65): "text_too_long",
		"a\nb": "", "a\tb": "", "a\x00b": "", "a\u200Bb": "", "a\u202Eb": "", "a\U000E0041b": "", "a\u3164b": "", "\u115Fa": "",
		"a  b": "", "a\u00A0b": "", "a..b": "", "../a": "", "a/../b": "", "a//b": "", "/a": "", "a/": "", ".a": "", "a-": "", "_a": "",
		"a<b": "", "a@b": "", "a`b": "", "a:b": "", `a\b`: "", "a*b": "", "🚤": "",
	} {
		if want == "" {
			want = "bad_arguments"
		}
		for _, tool := range []string{"note_set", "note_get", "note_delete"} {
			args := appArgs("name", name)
			if tool == "note_set" {
				args = appArgs("name", name, "body", "x")
			}
			if got := f.as(t, openA, "u1", false, tool, args); got != want {
				t.Errorf("%s %+q: %s, want %s", tool, name, got, want)
			}
		}
	}
	if f.notes.calls != calls {
		t.Error("a refused name reached the store")
	}
}

// invariant: HOME-2799-8
func TestTheNoteToolsTakeOnlyTheirExactArguments(t *testing.T) {
	f := newNotes(t)
	for _, c := range [][2]string{
		{"note_set", `{"Name":"a","body":"x"}`},
		{"note_set", `{"name":"a","BODY":"x"}`},
		{"note_set", `{"name":"a","body":"x","Body":"y"}`},
		{"note_set", `{"name":"a","body":"x","scope":"server"}`},
		{"note_set", `{"name":"a","body":"x","guild_id":"` + placeGuildB + `"}`},
		{"note_set", `{"name":"a","body":["x"]}`},
		{"note_set", `{"name":1,"body":"x"}`},
		{"note_set", "{\"name\":\"a\",\"body\":\"\xff\"}"},
		{"note_set", `null`},
		{"note_set", `[]`},
		{"note_set", `{"name":"a","body":"x"} {}`},
		{"note_set", `{"name":"a","body":null}`},
		{"note_set", `{"name":null,"body":"x"}`},
		{"note_get", `{"name":"a","scope":null}`},
		{"note_get", `{"name":"a","scope": null }`},
		{"note_delete", `{"name":null}`},
		{"note_get", `{"NAME":"a"}`},
		{"note_get", `{"name":"a","Scope":"server"}`},
		{"note_get", `{"name":"a","scope":"private"}`},
		{"note_get", `{"name":"a","scope":"Server"}`},
		{"note_get", `{"name":"a","channel":"` + closedA + `"}`},
		{"note_list", `{"scope":"server"}`},
		{"note_list", `{"private":true}`},
		{"note_delete", `{"nAme":"a"}`},
		{"note_delete", `{"name":"a","scope":"server"}`},
	} {
		if got := f.as(t, closedA, "u1", false, c[0], c[1]); got != "bad_arguments" {
			t.Errorf("%s %s: %s", c[0], c[1], got)
		}
	}
	if f.notes.calls != 0 {
		t.Error("a refused call reached the store")
	}
}

func TestANoteErrorIsWordsForTheModel(t *testing.T) {
	f := newNotes(t)
	set := appArgs("name", "a", "body", "x")
	f.notes.err = archive.ErrNoteLimit
	for channel, want := range map[string]string{openA: "This server has 100 notes", closedA: "This channel has 50 notes"} {
		if got := f.call(t, channel, "note_set", set); !strings.Contains(got, `{"error":"`+want) {
			t.Errorf("limit: %s", got)
		}
	}
}

// Postgres quotes the values of a row in its errors.
// invariant: HOME-2799-8
func TestAStoreErrorShowsNoTextOfANote(t *testing.T) {
	const name, body = "heron", "ospreys"
	text := `pq: duplicate key: Key (guild_id, lower(name))=(1, ` + name + `), row (1, ` + body + `)`
	for _, c := range []struct {
		err  error
		want *toolError
	}{
		{errors.New(text), errNoteUnavailable},
		{fmt.Errorf("%s: %w", text, context.DeadlineExceeded), errNoteTimeout},
		{fmt.Errorf("%s: %w", text, context.Canceled), errNoteTimeout},
		{fmt.Errorf("%s: %w", text, archive.ErrNotFound), errNoteUnavailable},
		{&archive.ParamError{}, errNoteUnavailable},
	} {
		f := newNotes(t)
		f.notes.err = c.err
		for tool, args := range map[string]string{
			"note_set": appArgs("name", name, "body", body), "note_get": appArgs("name", name), "note_list": "{}", "note_delete": appArgs("name", name),
		} {
			f.log.Reset()
			got := f.call(t, openA, tool, args)
			if got != `{"error":"`+c.want.text+`"}` {
				t.Errorf("%s, %T: %s", tool, c.err, got)
			}
			out := f.log.String()
			for _, secret := range []string{name, body, "duplicate"} {
				if strings.Contains(got+out, secret) {
					t.Errorf("%s: %q shows in %s\n%s", tool, secret, got, out)
				}
			}
			for _, want := range []string{"tool=" + tool + " reason=" + c.want.reason, "error_type="} {
				if !strings.Contains(out, want) {
					t.Errorf("%s: no %q in %s", tool, want, out)
				}
			}
		}
	}
}

// Each call checks the place again, so a turn that began in a private channel
// touches no note after the channel opens.
// invariant: HOME-2799-8
func TestAChangedPlaceEndsTheNotesOfTheTurn(t *testing.T) {
	calls := map[string]string{
		"note_set": appArgs("name", "plan", "body", "changed"), "note_get": `{"name":"plan"}`, "note_list": "{}", "note_delete": `{"name":"plan"}`,
	}
	for tool, args := range calls {
		f := newNotes(t)
		f.notes.after = func() { f.setAccess(closedA, true) }
		sent := f.turn(t, closedA, loads("notes"),
			callsTools("", [2]string{"note_set", appArgs("name", "plan", "body", "private text")}), callsTools("", [2]string{tool, args}), says("done"))
		if len(sent) != 4 {
			t.Fatalf("%s: %d calls of the model", tool, len(sent))
		}
		if got := sent[2].result(t, 5); !strings.Contains(got, `"scope":"channel"`) {
			t.Errorf("%s: the first call gave %s", tool, got)
		}
		if got := sent[3].result(t, 7); got != `{"error":"`+errNotePlace.text+`"}` {
			t.Errorf("%s after the channel opened: %s", tool, got)
		}
		if f.notes.calls != 1 || len(f.notes.rows) != 1 || f.notes.rows[0].Body != "private text" {
			t.Errorf("%s: %d calls of the store, rows %+v", tool, f.notes.calls, f.notes.rows)
		}
		if !strings.Contains(f.log.String(), "reason=place_changed") {
			t.Errorf("%s: log %s", tool, f.log)
		}
	}

	for name, c := range map[string]struct {
		channel string
		change  func(f *noteFixture)
		want    bool
	}{
		"no change":       {closedA, func(*noteFixture) {}, true},
		"opened":          {closedA, func(f *noteFixture) { f.setAccess(closedA, true) }, false},
		"closed":          {openA, func(f *noteFixture) { f.setAccess(openA, false) }, false},
		"no session":      {closedA, func(f *noteFixture) { f.b.Places.disconnected() }, false},
		"deleted":         {closedA, func(f *noteFixture) { f.b.Places.markChannelDeleted(placeGuildA, closedA) }, false},
		"another channel": {closedA, func(f *noteFixture) { f.setAccess(openA, false) }, true},
		"opened, closed":  {closedA, func(f *noteFixture) { f.setAccess(closedA, true); f.setAccess(closedA, false) }, true},
	} {
		f := newNotes(t)
		place, scope, _ := f.b.Places.turnScope(placeGuildA, c.channel)
		ctx := withToolTurn(withTurnPlace(t.Context(), place), toolTurn{guildID: placeGuildA, channelID: c.channel, authorID: "u1", scope: scope})
		tools := f.b.turnTools(ctx)
		c.change(f)
		for tool, args := range calls {
			_, refused := tools.call(ctx, tool, args)
			if got := refused != errNotePlace; got != c.want {
				t.Errorf("%s, %s: refused %v", name, tool, refused)
			}
		}
		if got := f.notes.calls != 0; got != c.want {
			t.Errorf("%s: %d calls of the store", name, f.notes.calls)
		}
	}
}

// An answer that can hold a private note goes only to a channel that is private.
// invariant: HOME-2799-8
func TestAnOpenedChannelGetsNoAnswerWithAPrivateNote(t *testing.T) {
	const answer = "The plan is ospreys."
	open := func(f *noteFixture) { f.setAccess(closedA, true) }
	get := [2]string{"note_get", `{"name":"plan"}`}
	list := [2]string{"note_list", "{}"}
	for name, c := range map[string]struct {
		private bool // Whether the note that the turn finds is private.
		call    [2]string
		after   func(f *noteFixture)
		posts   bool
	}{
		"reads, then it opens":           {true, get, open, false},
		"lists, then it opens":           {true, list, open, false},
		"reads, then the session ends":   {true, get, func(f *noteFixture) { f.b.Places.disconnected() }, false},
		"reads, and it stays private":    {true, get, nil, true},
		"reads an open note, then opens": {false, get, open, true},
		"lists open notes, then opens":   {false, list, open, true},
		"writes, then it opens":          {true, [2]string{"note_set", appArgs("name", "plan", "body", "x")}, open, true},
	} {
		f := newNotes(t)
		memory := &fakeMemory{}
		f.b.Memory, f.b.Config.Guilds[placeGuildA] = memory, Guild{}
		f.notes.rows = []archive.NoteRecord{{GuildID: placeGuildA, ChannelID: closedA, Private: c.private, Name: "plan", Body: "ospreys", CreatorID: "u1"}}
		if c.after != nil {
			f.notes.after = func() { c.after(f) }
		}
		// The action is part of the answer too.
		sent := f.turn(t, closedA, loads("notes"), callsTools("", c.call), says(answer+`\n`+"```react"+`\n{\"emoji\":[\"👍\"]}\n`+"```"))
		if len(sent) != 3 || f.notes.calls != 1 {
			t.Fatalf("%s: %d calls of the model, %d of the store", name, len(sent), f.notes.calls)
		}
		posted, kept, out := strings.Join(f.posts.bodies, "\n"), strings.Join(memory.retained, "\n"), f.log.String()
		if c.posts {
			if !strings.Contains(posted, answer) || !strings.Contains(kept, answer) || strings.Contains(posted, ReplyChannelOpened) {
				t.Errorf("%s: posted %s, retained %s", name, posted, kept)
			}
			continue
		}
		if len(f.posts.bodies) != 1 || !strings.Contains(posted, ReplyChannelOpened) || strings.Contains(posted, "ospreys") || kept != "" {
			t.Errorf("%s: posted %s to %q, retained %s", name, posted, f.posts.paths, kept)
		}
		if !strings.Contains(out, "reason=channel_opened") || !strings.Contains(out, "outcome=withheld") || strings.Contains(out, "ospreys") {
			t.Errorf("%s: log %s", name, out)
		}
	}
}

// invariant: HOME-2799-8
func TestTheLogHoldsNoTextOfANote(t *testing.T) {
	f := newNotes(t)
	f.b.Memory = nil
	for _, channel := range []string{openA, closedA} {
		f.as(t, channel, "u1", false, "note_set", appArgs("name", "heron", "body", "ospreys"))
		f.as(t, channel, "u1", false, "note_get", `{"name":"heron"}`)
		f.as(t, channel, "u1", false, "note_list", `{}`)
		f.as(t, channel, "u2", false, "note_delete", `{"name":"heron"}`)
		f.as(t, channel, "u1", false, "note_set", appArgs("name", "heron!", "body", "ospreys"))
		f.as(t, channel, "u1", false, "note_set", `{"name":"heron","ospreys":"x"}`)
		f.as(t, channel, "u1", false, "note_delete", `{"name":"heron"}`)
		f.as(t, channel, "u1", false, "note_get", `{"name":"heron"}`)
	}
	out := f.log.String()
	if strings.Contains(out, "heron") || strings.Contains(out, "ospreys") {
		t.Errorf("the log holds text of a note: %s", out)
	}
	for _, want := range []string{
		"tool=note_set scope=server created=true bytes=7", "tool=note_set scope=channel created=true bytes=7", "tool=note_get scope=channel bytes=7",
		"tool=note_list scope=server count=1", "tool=note_delete scope=server deleted=true", "reason=forbidden", "reason=not_found", "reason=bad_arguments",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %s", want, out)
		}
	}
}

// invariant: HOME-2799-8
func TestAnOperatorChannelHasNoNotes(t *testing.T) {
	f := newNotes(t)
	f.b.Config.Operator = Operator{Guild: placeGuildA, Channels: []string{openA, closedA}}
	for _, channel := range []string{openA, threadA, closedA, closedThrA, openA2} {
		for _, c := range [][2]string{
			{"note_set", appArgs("name", "a", "body", "x")}, {"note_get", `{"name":"a"}`}, {"note_list", "{}"}, {"note_delete", `{"name":"a"}`},
		} {
			got := f.as(t, channel, "u1", true, c[0], c[1])
			if refused := got == "operator_channel"; refused != (channel != openA2) {
				t.Errorf("%s in %s: %s", c[0], channel, got)
			}
		}
	}
	if f.notes.calls != 4 {
		t.Errorf("%d calls of the store, want the 4 of the last channel", f.notes.calls)
	}
}

// invariant: HOME-2791-2
// invariant: HOME-2799-8
func TestAPeerTurnGetsNoNoteTools(t *testing.T) {
	f := newNotes(t)
	answerer, answered := scriptedOpenRouter(t, nil, callsTools(`"content":"At the lake.",`, [2]string{"note_list", "{}"}))
	f.b.PeerAgent = answerer
	sent := f.turn(t, openA, loads("peers"), callsTools("", [2]string{"peer_ask", toolArgs(placeGuildB, "question", "Where is the heron?")}), says("done"))
	if got := sent[2].result(t, 5); !hasNoteTool(sent[0].allTools(t)) || !strings.Contains(got, `"answer":"At the lake."`) {
		t.Errorf("tools %q, peer_ask gave %s", sent[0].allTools(t), got)
	}
	if len(*answered) != 1 || (*answered)[0].hasTools || f.notes.calls != 0 {
		t.Errorf("%d calls, tools %t, %d calls of the store", len(*answered), (*answered)[0].hasTools, f.notes.calls)
	}
}

// invariant: HOME-2799-4
// invariant: HOME-2799-8
func TestAResearchRunGetsNoNoteTools(t *testing.T) {
	f := newFullResearch(t)
	notes := &fakeNotes{}
	f.b.Notes = notes
	var calls [][2]string
	for name := range strings.FieldsSeq(noteNames) {
		calls = append(calls, [2]string{name, "{}"})
	}
	sent := f.run(t, "1", callsTools("", calls...), says("done"))
	if len(sent) != 2 || hasNoteTool(toolNames(sent[0])) {
		t.Fatalf("%d calls, tools %q", len(sent), toolNames(sent[0]))
	}
	for i := range calls {
		if got := sent[1].result(t, 3+i); got != `{"error":"`+errToolUnknown.text+`"}` {
			t.Errorf("%s: %s", calls[i][0], got)
		}
	}
	if notes.calls != 0 {
		t.Errorf("%d calls of the store", notes.calls)
	}
}

// A gloves-off turn runs on an agent of its own, which has no tools of the bridge.
// invariant: HOME-2799-8
func TestAGlovesOffTurnGetsNoNoteTools(t *testing.T) {
	b, _, g, _, rep := glovesBridge(t, "sure")
	notes := &fakeNotes{}
	b.Notes, b.Servers, b.Config.OpenRouter = notes, nil, &OpenRouterConfig{}
	agent, sent := scriptedOpenRouter(t, b, callsTools("", [2]string{"note_list", "{}"}), says("done"))
	b.Agent = agent
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b.Handle(ctx, byJoe(tagged("1", "gloves off")))
	waitFor(t, func() bool { return len(rep.texts()) == 1 })
	b.Handle(ctx, byJoe(tagged("2", "save this as a note")))
	waitFor(t, func() bool { return len(rep.texts()) == 2 })
	cancel()
	b.Wait()
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.prompts) != 1 || len(*sent) != 0 || notes.calls != 0 {
		t.Errorf("%d gloves-off turns, %d calls of the default model, %d calls of the store", len(g.prompts), len(*sent), notes.calls)
	}
}

func TestTheNoteLimitsFitTheirMessages(t *testing.T) {
	if want := fmt.Sprintf("over %d bytes", 8192); !strings.Contains(errNoteTooLong.text, want) || MaxNoteBytes != 8192 || maxServerNotes != 100 || maxChannelNotes != 50 {
		t.Errorf("limits %d, %d, %d: %s", MaxNoteBytes, maxServerNotes, maxChannelNotes, errNoteTooLong.text)
	}
}
