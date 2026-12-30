package archive

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
)

func openNote(channel, author, name, body string) NoteRecord {
	return NoteRecord{GuildID: guild, ChannelID: channel, Name: name, Body: body, CreatorID: author, UpdatedBy: author}
}

func privateNote(channel, author, name, body string) NoteRecord {
	n := openNote(channel, author, name, body)
	n.Private = true
	return n
}

func setNote(t *testing.T, s *Store, n NoteRecord, wantNew bool) NoteRecord {
	t.Helper()
	got, created, err := s.SetNote(t.Context(), n, 100)
	if err != nil || created != wantNew {
		t.Fatalf("set: created %t (%v), want %t", created, err, wantNew)
	}
	return got
}

// noteNames lists what a caller can read, with a * after a private note.
func noteNames(t *testing.T, s *Store, guildID, channel string, private bool) string {
	t.Helper()
	notes, err := s.ListNotes(t.Context(), guildID, channel, private)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, n := range notes {
		if n.Private {
			n.Name += "*"
		}
		out = append(out, n.Name)
	}
	return strings.Join(out, ",")
}

// noteBodyOf is the body that a caller reads, or "none".
func noteBodyOf(t *testing.T, s *Store, channel string, private bool, name, scope string) string {
	t.Helper()
	n, err := s.GetNote(t.Context(), guild, channel, private, name, scope)
	if errors.Is(err, ErrNoteNotFound) && errors.Is(err, ErrNotFound) && n == (NoteRecord{}) {
		return "none"
	}
	if err != nil {
		t.Fatal(err)
	}
	return n.Body
}

// invariant: HOME-2799-8
func TestAChangedNoteKeepsItsCreator(t *testing.T) {
	s, _, _ := setup(t)
	want := openNote(general, joe, "Boat Plan", "é one")
	first := setNote(t, s, want, true)
	if first.ID == 0 || first.CreatedAt.IsZero() || !first.UpdatedAt.Equal(first.CreatedAt) {
		t.Errorf("no ID or time: %+v", first)
	}
	want.ID, want.CreatedAt, want.UpdatedAt = first.ID, first.CreatedAt, first.UpdatedAt
	if first != want {
		t.Errorf("stored %+v, want %+v", first, want)
	}

	// Another member, another open channel and another case: the same note.
	second := setNote(t, s, openNote(random, sam, "boat plan", "two"), false)
	want.Name, want.Body, want.UpdatedBy, want.UpdatedAt = "boat plan", "two", sam, second.UpdatedAt
	if second != want || !second.UpdatedAt.After(first.UpdatedAt) {
		t.Errorf("changed %+v, want %+v", second, want)
	}
	for _, name := range []string{"boat plan", "BOAT PLAN", "Boat Plan"} {
		if got, err := s.GetNote(t.Context(), guild, thread, false, name, ""); err != nil || got != second {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	notes, err := s.ListNotes(t.Context(), guild, thread, false)
	if err != nil || len(notes) != 1 || notes[0] != (NoteSummary{Name: "boat plan", CreatorID: joe, UpdatedBy: sam, UpdatedAt: second.UpdatedAt, Bytes: 3}) {
		t.Errorf("list %+v, %v", notes, err)
	}
	setNote(t, s, openNote(general, joe, "accents", "é"), true)
	if notes, err = s.ListNotes(t.Context(), guild, thread, false); err != nil || len(notes) != 2 || notes[0].Name != "accents" || notes[0].Bytes != 2 {
		t.Errorf("the size is not in bytes, or the last change is not first: %+v, %v", notes, err)
	}

	elsewhere := openNote(general, joe, "boat plan", "another server")
	elsewhere.GuildID = other
	setNote(t, s, elsewhere, true)
	if got := noteBodyOf(t, s, general, false, "boat plan", ""); got != "two" {
		t.Errorf("after a note of another server: %q", got)
	}
	if got := noteNames(t, s, other, general, false); got != "boat plan" {
		t.Errorf("the other server lists %q", got)
	}
}

// One name in the server and in two private channels gives three notes, and no
// caller learns of a note outside its scopes.
// invariant: HOME-2799-8
func TestOpenAndPrivateNotesNeverMix(t *testing.T) {
	s, _, _ := setup(t)
	setNote(t, s, privateNote(random, joe, "plan", "of random"), true)
	setNote(t, s, openNote(general, joe, "Plan", "of the server"), true)
	setNote(t, s, privateNote(thread, sam, "PLAN", "of the thread"), true)
	setNote(t, s, privateNote(random, joe, "only random", "x"), true)

	for _, c := range []struct {
		channel     string
		private     bool
		name, scope string
		want        string
	}{
		{general, false, "plan", "", "of the server"},
		{general, false, "plan", "server", "of the server"},
		{general, false, "plan", "channel", "none"},
		{general, false, "only random", "", "none"},
		{random, true, "plan", "", "of random"},
		{random, true, "plan", "channel", "of random"},
		{random, true, "plan", "server", "of the server"},
		{random, true, "only random", "server", "none"},
		{thread, true, "plan", "", "of the thread"},
		{thread, true, "only random", "", "none"},
		{thread, true, "only random", "channel", "none"},
		// A private channel without a note of its own reads that of the server.
		{general, true, "plan", "", "of the server"},
		{general, true, "plan", "channel", "none"},
		// The private channel opened: its notes stay hidden, also there.
		{random, false, "plan", "", "of the server"},
		{random, false, "plan", "server", "of the server"},
		{random, false, "plan", "channel", "none"},
		{random, false, "only random", "", "none"},
		{random, false, "only random", "channel", "none"},
	} {
		if got := noteBodyOf(t, s, c.channel, c.private, c.name, c.scope); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
	}
	for _, c := range []struct {
		channel string
		private bool
		want    string
	}{
		{general, false, "Plan"},
		{random, false, "Plan"},
		{random, true, "only random*,Plan,plan*"},
		{thread, true, "PLAN*,Plan"},
		{general, true, "Plan"},
	} {
		if got := noteNames(t, s, guild, c.channel, c.private); got != c.want {
			t.Errorf("%s, private %t: %q, want %q", c.channel, c.private, got, c.want)
		}
	}

	// A write stays in its scope too.
	setNote(t, s, privateNote(random, sam, "Plan", "new of random"), false)
	setNote(t, s, openNote(random, sam, "only random", "open now"), true)
	for want, got := range map[string]string{
		"of the server": noteBodyOf(t, s, general, false, "plan", ""),
		"of the thread": noteBodyOf(t, s, thread, true, "plan", ""),
		"new of random": noteBodyOf(t, s, random, true, "plan", ""),
		"x":             noteBodyOf(t, s, random, true, "only random", ""),
		"open now":      noteBodyOf(t, s, random, false, "only random", ""),
	} {
		if got != want {
			t.Errorf("after the writes: %q, want %q", got, want)
		}
	}
}

// invariant: HOME-2799-8
func TestOnlyTheCreatorOrTheOperatorDeletesANote(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	setNote(t, s, openNote(general, joe, "plan", "open"), true)
	setNote(t, s, openNote(general, sam, "plan", "open 2"), false) // sam changed it, and joe created it.
	setNote(t, s, privateNote(random, joe, "plan", "private"), true)
	setNote(t, s, privateNote(random, joe, "secret", "private"), true)

	for name, c := range map[string]struct {
		channel     string
		private     bool
		note, actor string
		operator    bool
		want        error
	}{
		"another member":                 {general, false, "plan", sam, false, ErrNoteForbidden},
		"another member of the channel":  {random, true, "plan", sam, false, ErrNoteForbidden},
		"unknown name":                   {general, false, "nope", joe, true, ErrNoteNotFound},
		"private note from an open one":  {general, false, "secret", joe, true, ErrNoteNotFound},
		"private note, the channel open": {random, false, "secret", joe, true, ErrNoteNotFound},
		"another private channel":        {thread, true, "secret", joe, true, ErrNoteNotFound},
		"open note from a private one":   {thread, true, "plan", joe, true, ErrNoteNotFound},
	} {
		if n, err := s.DeleteNote(ctx, guild, c.channel, c.private, c.note, c.actor, c.operator); !errors.Is(err, c.want) || n != (NoteRecord{}) {
			t.Errorf("%s: %+v, %v", name, n, err)
		}
	}
	if _, err := s.DeleteNote(ctx, other, general, false, "plan", joe, true); !errors.Is(err, ErrNoteNotFound) {
		t.Errorf("another server: %v", err)
	}
	if got := noteNames(t, s, guild, random, true); got != "secret*,plan*,plan" {
		t.Fatalf("a refused delete changed the notes: %q", got)
	}

	// The creator deletes in another case, and the operator any note.
	if n, err := s.DeleteNote(ctx, guild, random, true, "PLAN", joe, false); err != nil || !n.Private || n.Name != "plan" {
		t.Errorf("the creator: %+v, %v", n, err)
	}
	if n, err := s.DeleteNote(ctx, guild, random, true, "secret", sam, true); err != nil || n.Body != "private" {
		t.Errorf("the operator: %+v, %v", n, err)
	}
	if got := noteNames(t, s, guild, random, true); got != "plan" {
		t.Errorf("left %q", got)
	}
	if _, err := s.DeleteNote(ctx, guild, general, false, "plan", joe, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteNote(ctx, guild, general, false, "plan", joe, false); !errors.Is(err, ErrNoteNotFound) {
		t.Errorf("a second delete: %v", err)
	}
	// No row and so no text of a deleted note stays.
	var rows int
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM discord_note`).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("%d rows after the deletes, %v", rows, err)
	}
	// The name is free, and its next creator is another member.
	if n := setNote(t, s, openNote(general, sam, "Plan", "again"), true); n.CreatorID != sam {
		t.Errorf("again %+v", n)
	}
	if got := noteBodyOf(t, s, general, false, "plan", ""); got != "again" {
		t.Errorf("read %q", got)
	}
}

// invariant: HOME-2799-8
func TestTheNoteLimitsAreSeparate(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	fill := func(n NoteRecord, limit int) {
		t.Helper()
		for i := range limit {
			n.Name = fmt.Sprintf("note %d", i)
			if _, created, err := s.SetNote(ctx, n, limit); err != nil || !created {
				t.Fatalf("note %d: %t, %v", i, created, err)
			}
		}
		n.Name = "one more"
		if got, created, err := s.SetNote(ctx, n, limit); !errors.Is(err, ErrNoteLimit) || created || got != (NoteRecord{}) {
			t.Errorf("private %t, over the limit: %+v, %t, %v", n.Private, got, created, err)
		}
		// A change needs no room.
		n.Name, n.Body = "NOTE 0", "changed"
		if got, created, err := s.SetNote(ctx, n, limit); err != nil || created || got.Body != "changed" {
			t.Errorf("private %t, a change at the limit: %+v, %t, %v", n.Private, got, created, err)
		}
	}
	fill(openNote(general, joe, "", "x"), 100)
	fill(privateNote(random, joe, "", "x"), 50)
	fill(privateNote(thread, joe, "", "x"), 50)
	elsewhere := openNote(general, joe, "a", "x")
	elsewhere.GuildID = other
	if _, _, err := s.SetNote(ctx, elsewhere, 100); err != nil {
		t.Errorf("another server: %v", err)
	}
	// A deleted note leaves room for one.
	if _, err := s.DeleteNote(ctx, guild, random, true, "note 1", joe, false); err != nil {
		t.Fatal(err)
	}
	for i, want := range []error{nil, ErrNoteLimit} {
		if _, _, err := s.SetNote(ctx, privateNote(random, joe, fmt.Sprintf("new %d", i), "x"), 50); !errors.Is(err, want) {
			t.Errorf("new %d: %v", i, err)
		}
	}
	if _, _, err := s.SetNote(ctx, openNote(general, joe, "new", "x"), 100); !errors.Is(err, ErrNoteLimit) {
		t.Errorf("a delete in a private channel made room in the server: %v", err)
	}
}

// Calls at once pass neither the limit nor the unique name together.
// invariant: HOME-2799-8
func TestNotesOfCallsAtOnce(t *testing.T) {
	s, _, _ := setup(t)
	for _, base := range []NoteRecord{openNote(general, joe, "", "x"), privateNote(random, joe, "", "x")} {
		run := func(name func(i int) string, limit int) (created, full int) {
			var (
				wg sync.WaitGroup
				mu sync.Mutex
			)
			for i := range 8 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					n := base
					n.Name = name(i)
					_, isNew, err := s.SetNote(t.Context(), n, limit)
					mu.Lock()
					defer mu.Unlock()
					switch {
					case errors.Is(err, ErrNoteLimit):
						full++
					case err != nil:
						t.Error(err)
					case isNew:
						created++
					}
				}()
			}
			wg.Wait()
			return created, full
		}
		if created, full := run(func(int) string { return "same" }, 3); created != 1 || full != 0 {
			t.Errorf("private %t: one name gave %d notes, %d refused", base.Private, created, full)
		}
		if created, full := run(func(i int) string { return fmt.Sprintf("n%d", i) }, 3); created != 2 || full != 6 {
			t.Errorf("private %t: %d created, %d refused, want 2 and 6", base.Private, created, full)
		}
	}
}

// A delete that meets a write either removes the row or finds none. The write then
// changes the row or makes a new one, and is never lost or doubled.
// invariant: HOME-2799-8
func TestAWriteAndADeleteAtOnce(t *testing.T) {
	s, _, _ := setup(t)
	for _, base := range []NoteRecord{openNote(general, joe, "plan", "x"), privateNote(random, joe, "plan", "x")} {
		var (
			wg               sync.WaitGroup
			created, deleted atomic.Int64
		)
		for range 4 {
			wg.Add(2)
			go func() {
				defer wg.Done()
				for i := range 20 {
					n := base
					n.Body = fmt.Sprintf("text %d", i)
					saved, isNew, err := s.SetNote(t.Context(), n, 1)
					if err != nil || saved.Body != n.Body {
						t.Errorf("private %t: set gave %+v, %v", base.Private, saved, err)
					}
					if isNew {
						created.Add(1)
					}
				}
			}()
			go func() {
				defer wg.Done()
				for range 20 {
					n, err := s.DeleteNote(t.Context(), guild, base.ChannelID, base.Private, "PLAN", joe, false)
					switch {
					case err == nil && n.Name == "plan":
						deleted.Add(1)
					case !errors.Is(err, ErrNoteNotFound):
						t.Errorf("private %t: delete gave %+v, %v", base.Private, n, err)
					}
				}
			}()
		}
		wg.Wait()
		var left int64
		if err := s.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM discord_note WHERE private = $1`, base.Private).Scan(&left); err != nil {
			t.Fatal(err)
		}
		if left > 1 || created.Load()-deleted.Load() != left {
			t.Errorf("private %t: %d created, %d deleted, %d left", base.Private, created.Load(), deleted.Load(), left)
		}
	}
}

// The database has the C locale, as in the cluster. So its lower() folds only A to
// Z, and it compares the other characters byte by byte.
func TestANoteNameOutsideASCII(t *testing.T) {
	s, _, _ := setup(t)
	setNote(t, s, openNote(general, joe, "Été Plan", "accent"), true)
	setNote(t, s, openNote(general, joe, "東京", "city"), true)
	for name, want := range map[string]string{
		"Été Plan":       "accent",
		"Été PLAN":       "accent", // A to Z fold.
		"été plan":       "none",   // É does not.
		"Ete Plan":       "none",
		"E\u0301té Plan": "none", // The same letter as two characters.
		"東京":             "city",
	} {
		if got := noteBodyOf(t, s, general, false, name, ""); got != want {
			t.Errorf("%+q: %q, want %q", name, got, want)
		}
	}
	// So the two are two notes, and each delete takes its own.
	setNote(t, s, openNote(general, joe, "été plan", "small"), true)
	setNote(t, s, openNote(general, joe, "Été plan", "changed"), false)
	if _, err := s.DeleteNote(t.Context(), guild, general, false, "ÉTÉ PLAN", joe, false); !errors.Is(err, ErrNoteNotFound) {
		t.Errorf("delete in capitals: %v", err)
	}
	if n, err := s.DeleteNote(t.Context(), guild, general, false, "Été PLAN", joe, false); err != nil || n.Body != "changed" {
		t.Errorf("delete: %+v, %v", n, err)
	}
	if got := noteNames(t, s, guild, general, false); got != "été plan,東京" {
		t.Errorf("left %q", got)
	}
}

func TestABadNoteCallIsRefused(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	setNote(t, s, openNote(general, joe, "plan", "x"), true)
	for name, change := range map[string]func(n *NoteRecord){
		"no server":     func(n *NoteRecord) { n.GuildID = "" },
		"no channel":    func(n *NoteRecord) { n.ChannelID = "general" },
		"no creator":    func(n *NoteRecord) { n.CreatorID = "" },
		"no changed by": func(n *NoteRecord) { n.UpdatedBy = "joe" },
		"no name":       func(n *NoteRecord) { n.Name = "" },
		"no body":       func(n *NoteRecord) { n.Body = "" },
	} {
		n := openNote(general, joe, "plan", "changed")
		change(&n)
		if _, _, err := s.SetNote(ctx, n, 100); err == nil || errors.Is(err, ErrNoteLimit) {
			t.Errorf("set, %s: %v", name, err)
		}
	}
	for name, c := range map[string]struct{ guild, channel, note, scope, actor string }{
		"no server":  {"", general, "plan", "", joe},
		"no channel": {guild, "", "plan", "", joe},
		"no name":    {guild, general, "", "", joe},
		"bad scope":  {guild, general, "plan", "private", joe},
		"no actor":   {guild, general, "plan", "", ""},
	} {
		if name != "no actor" {
			if _, err := s.GetNote(ctx, c.guild, c.channel, true, c.note, c.scope); err == nil || errors.Is(err, ErrNotFound) {
				t.Errorf("get, %s: %v", name, err)
			}
		}
		if name != "bad scope" {
			if _, err := s.DeleteNote(ctx, c.guild, c.channel, false, c.note, c.actor, true); err == nil || errors.Is(err, ErrNotFound) {
				t.Errorf("delete, %s: %v", name, err)
			}
		}
	}
	for _, c := range [][2]string{{"", general}, {guild, ""}} {
		if _, err := s.ListNotes(ctx, c[0], c[1], true); err == nil {
			t.Errorf("a list of %q", c)
		}
	}
	if got := noteBodyOf(t, s, general, false, "plan", ""); got != "x" {
		t.Errorf("the note is now %q", got)
	}
}

func TestAPurgeRemovesTheNotesOfTheServer(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	setNote(t, s, openNote(general, joe, "stays", "x"), true)
	for i, n := range []NoteRecord{openNote(general, joe, "a", "x"), openNote(general, joe, "deleted", "x"), privateNote(random, joe, "a", "x")} {
		n.GuildID = other
		setNote(t, s, n, true)
		if i == 1 {
			if _, err := s.DeleteNote(ctx, other, general, false, "deleted", joe, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := s.Purge(ctx, other); err != nil {
		t.Fatal(err)
	}
	var left string
	if err := s.DB.QueryRowContext(ctx, `SELECT string_agg(name, ',') FROM discord_note`).Scan(&left); err != nil || left != "stays" {
		t.Errorf("after the purge: %q, %v", left, err)
	}
}

// invariant: HOME-2799-8
func TestOnlyTheOwnerReadsNotes(t *testing.T) {
	s, r, ro := setup(t)
	setNote(t, s, privateNote(general, joe, "secret", "x"), true)
	for name, db := range map[string]*sql.DB{"reader": ro, "history_sql": r.SQLDB[guild], "connector": pgtest.AsRole(t, s.DB, joeRole)} {
		var n int
		if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM discord_note`).Scan(&n); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("the %s login read the notes: %v", name, err)
		}
	}
}
