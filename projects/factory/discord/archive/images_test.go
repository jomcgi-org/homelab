package archive

import (
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
)

const imageViewer = "factory_discord_image_viewer"

func imageRow(key string) ImageRecord {
	return ImageRecord{
		GuildID: guild, ChannelID: general, MessageID: id(1), AuthorID: joe, AuthorName: "Joseph",
		Caption: "Lighthouse", ObjectKey: key, Width: 640, Height: 480,
	}
}

func createImage(t *testing.T, s *Store, i ImageRecord) ImageRecord {
	t.Helper()
	got, err := s.CreateImage(t.Context(), i)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestImageCRUD(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	i := imageRow("one.jpg")
	got := createImage(t, s, i)
	if got.ID == 0 || got.Status != "pending" || len(got.Tags) != 0 {
		t.Fatalf("new image: %+v", got)
	}
	if _, err := s.CreateImage(ctx, i); err == nil {
		t.Fatal("two rows for the same object")
	}
	// Two images can belong to one message.
	second := createImage(t, s, imageRow("two.jpg"))
	if second.ID == got.ID {
		t.Fatal("images share an ID")
	}
	i.ID, i.Status = got.ID, "ready"
	i.Caption, i.Summary, i.OCRText = "Coast", "Boats in the harbour", "Pier 9"
	i.Tags = []string{"places/sea", "transport/boat"}
	if updated, err := s.UpdateImage(ctx, i); err != nil || !reflect.DeepEqual(updated, i) {
		t.Fatalf("update: %+v, %v", updated, err)
	}
	wrong := i
	wrong.GuildID, wrong.Caption = other, "wrong server"
	if _, err := s.UpdateImage(ctx, wrong); !errors.Is(err, ErrNotFound) {
		t.Errorf("update in another server: %v", err)
	}
	if _, err := s.GetImage(ctx, other, i.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("get in another server: %v", err)
	}
	if _, err := s.DeleteImage(ctx, other, i.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete in another server: %v", err)
	}
	if got, err := s.GetImage(ctx, guild, i.ID); err != nil || !reflect.DeepEqual(got, i) {
		t.Fatalf("get: %+v, %v", got, err)
	}
	if deleted, err := s.DeleteImage(ctx, guild, i.ID); err != nil || deleted.ObjectKey != i.ObjectKey {
		t.Fatalf("delete: %+v, %v", deleted, err)
	}
	if _, err := s.GetImage(ctx, guild, i.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("get after delete: %v", err)
	}
	if _, err := s.GetImage(ctx, guild, second.ID); err != nil {
		t.Errorf("other image of the message: %v", err)
	}
}

func TestImageSearch(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	viewer := &Store{DB: pgtest.AsRole(t, s.DB, imageViewer)}
	i := createImage(t, s, imageRow("coast.jpg"))
	j := imageRow("hill.jpg")
	j.ChannelID, j.MessageID, j.Caption = random, id(2), "Highland"
	j.Tags = []string{"places/seattle"}
	createImage(t, s, j)
	k := imageRow("another.jpg")
	k.GuildID = other
	createImage(t, s, k)

	var indexed bool
	if err := s.DB.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT FROM pg_indexes WHERE tablename = 'discord_image'
		AND indexdef LIKE '% USING gin (search_tsv)%')`).Scan(&indexed); err != nil || !indexed {
		t.Fatalf("GIN index on search_tsv: %t, %v", indexed, err)
	}

	check := func(a ImageSearchArgs, want ...string) {
		t.Helper()
		a.GuildID = guild
		results, err := viewer.SearchImages(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, r := range results {
			keys = append(keys, r.ObjectKey)
		}
		if !slices.Equal(keys, want) {
			t.Errorf("search %+v: got %q, want %q", a, keys, want)
		}
	}
	check(ImageSearchArgs{Query: "lighthouse"}, "coast.jpg")
	check(ImageSearchArgs{Limit: 1}, "hill.jpg")
	check(ImageSearchArgs{AllowedChannels: []string{general}}, "coast.jpg")
	check(ImageSearchArgs{AllowedChannels: []string{}})
	check(ImageSearchArgs{Query: "lighthouse", AllowedChannels: []string{random}})

	i.Status, i.Caption, i.Summary, i.OCRText = "ready", "Harbour", "Fishing boats", "PORTSMOUTH"
	i.Tags = []string{"places/sea/channel", "weather/fog"}
	if _, err := s.UpdateImage(ctx, i); err != nil {
		t.Fatal(err)
	}
	check(ImageSearchArgs{Query: "lighthouse"})
	for _, q := range []string{"harbour", "boat", "portsmouth", "fog", "sea", "fishing portsmouth"} {
		check(ImageSearchArgs{Query: q}, "coast.jpg")
	}
	check(ImageSearchArgs{Tag: "places"}, "hill.jpg", "coast.jpg")
	check(ImageSearchArgs{Tag: "places/sea"}, "coast.jpg")
	check(ImageSearchArgs{Tag: "places/sea/channel"}, "coast.jpg")
	check(ImageSearchArgs{Tag: "places/%"})
	check(ImageSearchArgs{Tag: "places/seattle", Query: "harbour"})
	if _, err := s.Purge(ctx, guild); err != nil {
		t.Fatal(err)
	}
	check(ImageSearchArgs{})
	remaining, err := viewer.SearchImages(ctx, ImageSearchArgs{GuildID: other})
	if err != nil || len(remaining) != 1 || remaining[0].ObjectKey != k.ObjectKey {
		t.Fatalf("other server after purge: %+v, %v", remaining, err)
	}
}

// The viewer can page through attachments on the same message, but cannot
// use an image ID or a cursor to cross the current channel or server boundary.
// invariant: HOME-2855-1
func TestGalleryImageScopeAndPaging(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	viewer := &Store{DB: pgtest.AsRole(t, s.DB, imageViewer)}
	first := createImage(t, s, imageRow("a"))
	last := createImage(t, s, imageRow("b"))
	older := imageRow("c")
	older.MessageID = id(0)
	createImage(t, s, older)
	// Discord IDs had 18 digits until 2022. They still sort by number.
	oldest := older
	oldest.ObjectKey, oldest.MessageID = "d", "999999999999999999"
	createImage(t, s, oldest)
	hidden := older
	hidden.ObjectKey, hidden.ChannelID = "private", random
	createImage(t, s, hidden)
	allowed := []string{general}
	for _, tc := range []struct {
		guild    string
		channels []string
	}{{other, allowed}, {guild, nil}, {guild, []string{}}, {guild, []string{random}}} {
		if _, err := viewer.OpenImage(ctx, tc.guild, tc.channels, first.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("lookup outside %v: %v", tc, err)
		}
	}
	if got, err := viewer.OpenImage(ctx, guild, allowed, first.ID); err != nil || got.ObjectKey != "a" {
		t.Fatalf("open image: %+v, %v", got, err)
	}
	a := ImageSearchArgs{GuildID: guild, AllowedChannels: allowed, Query: "lighthouse", BeforeMessage: last.MessageID, BeforeID: last.ID}
	rows, err := viewer.SearchImages(ctx, a)
	if err != nil || len(rows) != 3 || rows[0].ID != first.ID || rows[1].ObjectKey != "c" || rows[2].ObjectKey != "d" {
		t.Fatalf("page after newest attachment: %+v, %v", rows, err)
	}
	a.BeforeMessage = ""
	var param *ParamError
	if _, err := viewer.SearchImages(ctx, a); !errors.As(err, &param) {
		t.Fatalf("incomplete cursor: %v", err)
	}
}

// A count must not reveal images in a channel or server outside the list.
// invariant: HOME-2855-1
func TestImageChannelCounts(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	viewer := &Store{DB: pgtest.AsRole(t, s.DB, imageViewer)}
	for _, i := range []struct{ key, guild, channel string }{
		{"a", guild, general}, {"b", guild, general}, {"c", guild, random}, {"d", other, general},
	} {
		row := imageRow(i.key)
		row.GuildID, row.ChannelID = i.guild, i.channel
		createImage(t, s, row)
	}
	const empty = "1501965852042339999"
	for _, tc := range []struct {
		guild    string
		channels []string
		want     map[string]int
	}{
		{guild, []string{general, random, empty}, map[string]int{general: 2, random: 1}},
		{guild, []string{general}, map[string]int{general: 2}},
		{other, []string{general, random}, map[string]int{general: 1}},
		{guild, []string{empty}, map[string]int{}},
		{guild, []string{}, map[string]int{}},
		{guild, nil, map[string]int{}},
	} {
		got, err := viewer.ImageChannelCounts(ctx, tc.guild, tc.channels)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("counts in %s %q: got %v, %v, want %v", tc.guild, tc.channels, got, err, tc.want)
		}
	}
	for _, server := range []string{"", "server"} {
		if _, err := viewer.ImageChannelCounts(ctx, server, []string{general}); err == nil {
			t.Errorf("counts for server %q: want an error", server)
		}
	}
	// An empty list must return before it uses the database.
	if got, err := (&Store{}).ImageChannelCounts(ctx, guild, nil); err != nil || len(got) != 0 {
		t.Errorf("empty list: %v, %v", got, err)
	}
}

func TestImageViewerReadsOnlyImages(t *testing.T) {
	s, r, ro := setup(t)
	ctx := t.Context()
	i := createImage(t, s, imageRow("one.jpg"))
	// A migration repairs excess rights without replacing stored images.
	if _, err := s.DB.ExecContext(ctx, `GRANT UPDATE ON discord_image TO factory_discord_image_viewer`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, s.DB, reader, sqlGroup, JoeReader{Role: joeRole, UserID: joe}); err != nil {
		t.Fatal(err)
	}
	db := pgtest.AsRole(t, s.DB, imageViewer)
	viewer := &Store{DB: db}
	if got, err := viewer.GetImage(ctx, guild, i.ID); err != nil || !reflect.DeepEqual(got, i) {
		t.Fatalf("viewer read: %+v, %v", got, err)
	}
	denied := func(db *sql.DB, statement string) {
		t.Helper()
		_, err := db.ExecContext(ctx, statement)
		assertPermissionDenied(t, statement, err)
	}
	for _, table := range []string{
		"discord_message", "discord_turn_failure", "discord_turn_usage", "discord_reminder",
		"discord_feature_request", "discord_ticket_thread", "discord_decision_proposal",
		"bosun_app", "discord_note", "discord_image_object", "discord_image_tag_budget",
		"discord_image_tag_merge_run",
	} {
		denied(db, "SELECT * FROM "+table)
	}
	denied(db, "INSERT INTO discord_image DEFAULT VALUES")
	denied(db, "UPDATE discord_image SET caption = 'changed'")
	denied(db, "DELETE FROM discord_image")
	denied(db, "TRUNCATE discord_image")
	for _, otherReader := range []*sql.DB{ro, r.SQLDB[guild], pgtest.AsRole(t, s.DB, joeRole)} {
		denied(otherReader, "SELECT * FROM discord_image")
	}
}

func TestIndexImagesOnceAndDeleteWithMessages(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	seed(t, s)
	add := func(minute int, key string) ImageRecord {
		t.Helper()
		i := imageRow(key)
		i.MessageID = id(minute)
		if ok, err := s.ReserveImage(ctx, i); !ok || err != nil {
			t.Fatalf("reserve %q: %v, %v", key, ok, err)
		}
		if ok, err := s.ReserveImage(ctx, i); ok || err != nil {
			t.Fatalf("second in-flight upload %q: %v, %v", key, ok, err)
		}
		if ok, err := s.PublishImage(ctx, i); !ok || err != nil {
			t.Fatalf("publish %q: %v, %v", key, ok, err)
		}
		return i
	}
	first := add(1, "a.jpg")
	add(1, "b.jpg")
	add(2, "c.jpg")
	add(3, "d.jpg")
	check := func(wantRows int, wantDeletes ...string) []ImageRecord {
		t.Helper()
		rows, err := s.SearchImages(ctx, ImageSearchArgs{GuildID: guild})
		if err != nil || len(rows) != wantRows {
			t.Fatalf("rows %+v, %v, want %d", rows, err, wantRows)
		}
		keys, err := s.ImageDeletes(ctx)
		slices.Sort(keys)
		if err != nil || !slices.Equal(keys, wantDeletes) {
			t.Fatalf("delete keys %q, %v, want %q", keys, err, wantDeletes)
		}
		return rows
	}
	rows := check(4)
	i := rows[3]
	if i.Status != "pending" || i.ObjectKey != first.ObjectKey || i.Width != first.Width || i.Caption != first.Caption {
		t.Fatalf("pending row %+v", i)
	}
	i.Status, i.Summary = "ready", "boat"
	if _, err := s.UpdateImage(ctx, i); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ReserveImage(ctx, first); ok || err != nil {
		t.Fatalf("repeat reservation %v, %v", ok, err)
	}
	if ok, err := s.PublishImage(ctx, first); ok || err != nil {
		t.Fatalf("repeat publish %v, %v", ok, err)
	}
	if got := check(4)[3]; got.Status != "ready" || got.Summary != "boat" {
		t.Fatalf("replay lost classification: %+v", got)
	}

	if err := s.Delete(ctx, guild, general, []string{id(1)}); err != nil {
		t.Fatal(err)
	}
	check(2, "a.jpg", "b.jpg")
	if err := s.ConfirmImageDelete(ctx, first.ObjectKey); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ReserveImage(ctx, first); ok || err != nil {
		t.Fatalf("stale history restored a deleted image: %v, %v", ok, err)
	}
	if err := s.Clear(ctx, guild, []string{id(2)}); err != nil {
		t.Fatal(err)
	}
	check(1, "b.jpg", "c.jpg")
	if _, err := s.Reconcile(ctx, guild, general, id(3), id(3), nil); err != nil {
		t.Fatal(err)
	}
	check(0, "b.jpg", "c.jpg", "d.jpg")
}

func TestImageReconciliationKeepsOnlyTheCurrentRevision(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	seed(t, s)
	keep := imageRow("keep.jpg")
	keep.Status, keep.Summary = "ready", "boat"
	keep = createImage(t, s, keep)
	createImage(t, s, imageRow("removed.jpg"))
	unchanged := imageRow("other.jpg")
	unchanged.MessageID, unchanged.Caption = id(2), "Other"
	createImage(t, s, unchanged)
	inFlight := imageRow("upload.jpg")
	if ok, err := s.ReserveImage(ctx, inFlight); !ok || err != nil {
		t.Fatalf("reserve: %v, %v", ok, err)
	}
	at := day.Add(time.Hour)
	caption := "Harbour"
	if err := s.Edit(ctx, Edit{ID: id(1), GuildID: guild, Content: caption, EditedAt: at}); err != nil {
		t.Fatal(err)
	}
	reconcile := func(want int64, messages ...MessageImages) {
		t.Helper()
		if got, err := s.ReconcileImages(ctx, guild, general, messages); got != want || err != nil {
			t.Fatalf("removed %d, want %d: %v", got, want, err)
		}
	}
	current := MessageImages{MessageID: id(1), EditedAt: &at, Caption: &caption, Keys: []string{keep.ObjectKey}}
	reconcile(1, current)
	reconcile(0, current)
	if ok, err := s.PublishImage(ctx, inFlight); ok || err != nil {
		t.Fatalf("published a superseded upload: %v, %v", ok, err)
	}
	if ok, err := s.ReserveImage(ctx, imageRow("late.jpg")); ok || err != nil {
		t.Fatalf("reserved a stale job: %v, %v", ok, err)
	}
	// A stale page must neither remove a retained image nor restore old text.
	reconcile(0, MessageImages{MessageID: id(1), Caption: &keep.Caption, Keys: []string{}})
	got, err := s.GetImage(ctx, guild, keep.ID)
	if err != nil || got.Caption != caption || got.Status != "ready" || got.Summary != "boat" {
		t.Fatalf("retained image %+v, %v", got, err)
	}
	if rows, err := s.SearchImages(ctx, ImageSearchArgs{GuildID: guild, Query: "lighthouse"}); err != nil || len(rows) != 0 {
		t.Fatalf("old caption still searchable: %+v, %v", rows, err)
	}
	if keys, err := s.ImageDeletes(ctx); err != nil || !slices.Equal(keys, []string{"removed.jpg"}) {
		t.Fatalf("deletes %q, %v", keys, err)
	}
	// A page repairs missed edits, including removal of the last image.
	r := row(1, general, "joe", "Updated")
	r.EditedAt = at.Add(time.Minute)
	if err := s.Upsert(ctx, []Row{r}); err != nil {
		t.Fatal(err)
	}
	reconcile(1, MessageImages{MessageID: r.ID, EditedAt: &r.EditedAt, Keys: []string{}},
		MessageImages{MessageID: id(2), Caption: &r.Content})
	rows, err := s.SearchImages(ctx, ImageSearchArgs{GuildID: guild})
	if err != nil || len(rows) != 1 || rows[0].ObjectKey != unchanged.ObjectKey || rows[0].Caption != r.Content {
		t.Fatalf("page left %+v, %v", rows, err)
	}
}

func TestImageDeleteDuringUpload(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	seed(t, s)
	i := imageRow("interrupted.jpg")
	if ok, err := s.ReserveImage(ctx, i); !ok || err != nil {
		t.Fatalf("reserve: %v, %v", ok, err)
	}
	if err := s.Delete(ctx, guild, general, []string{i.MessageID}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.PublishImage(ctx, i); ok || err != nil {
		t.Fatalf("published over a tombstone: %v, %v", ok, err)
	}
	if _, err := s.DB.ExecContext(ctx, "UPDATE discord_image_object SET delete_after = now() WHERE delete_after IS NOT NULL"); err != nil {
		t.Fatal(err)
	}
	if keys, err := s.ImageDeletes(ctx); err != nil || !slices.Equal(keys, []string{i.ObjectKey}) {
		t.Fatalf("abandoned upload missing from cleanup: %q, %v", keys, err)
	}
}

// Identical content in another channel or server cannot contribute even a
// tag name. One image can contribute several paths with the same parent.
// invariant: HOME-2681-1
func TestScopedImageSearchAndTagChildren(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	viewer := &Store{DB: pgtest.AsRole(t, s.DB, imageViewer)}
	add := func(key, server, channel string, minute int, tags ...string) {
		i := imageRow(key)
		i.GuildID, i.ChannelID, i.MessageID, i.Tags = server, channel, id(minute), tags
		i.Summary, i.OCRText = "Fishing boats", "PORTSMOUTH"
		if minute == 1 {
			i.AuthorID, i.AuthorName = samID, "Sam"
		}
		createImage(t, s, i)
	}
	add("other", other, general, 5, "places/sea/secret", "other/server")
	add("hidden", guild, random, 6, "places/sea/hidden", "other/channel")
	add("previous", guild, general, -1, "places/sea")
	add("match", guild, general, 0, "places/sea/channel", "places/sea/coast", "weather/fog")
	add("city", guild, general, 1, "places/seattle")
	add("next", guild, general, 1440, "places/sea/channel")
	allowed := []string{general}
	check := func(a ImageSearchArgs, want ...string) {
		t.Helper()
		a.GuildID, a.AllowedChannels = guild, allowed
		got, err := viewer.SearchImages(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, i := range got {
			keys = append(keys, i.ObjectKey)
		}
		if !slices.Equal(keys, want) {
			t.Errorf("search %+v: got %q, want %q", a, keys, want)
		}
	}
	check(ImageSearchArgs{Query: "boat portsmouth", Tag: "places/sea", Author: joe, From: "2026-11-20", To: "2026-11-20"}, "match")
	check(ImageSearchArgs{Tag: "places/sea"}, "next", "match", "previous")
	check(ImageSearchArgs{Author: "@sAM"}, "city")
	check(ImageSearchArgs{Author: "sePH", From: "2026-11-20T01:00:00+01:00", To: "2026-11-20T00:01:00Z"}, "match")
	check(ImageSearchArgs{Author: "%"})
	check(ImageSearchArgs{From: "2026-11-20T00:00:00.0001Z", To: "2026-11-20T00:01:00Z"})
	for _, a := range []ImageSearchArgs{{From: "bad"}, {To: "9999-01-01"}, {From: "2026-11-21", To: "2026-11-20"}} {
		a.GuildID, a.AllowedChannels = guild, allowed
		var param *ParamError
		if _, err := viewer.SearchImages(ctx, a); !errors.As(err, &param) {
			t.Errorf("search %+v: %v, want a parameter error", a, err)
		}
	}

	paths := func(channels []string, prefix string, want ...string) {
		t.Helper()
		got, err := viewer.ImageTagChildren(ctx, guild, channels, prefix)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("children of %q in %q: got %q, %v, want %q", prefix, channels, got, err, want)
		}
	}
	paths(allowed, "", "places", "weather")
	paths(allowed, "places", "places/sea", "places/seattle")
	paths(allowed, "places/sea", "places/sea/channel", "places/sea/coast")
	paths(allowed, "places/sea/channel")
	paths(allowed, "places/se")
	paths(allowed, "places/%")
	paths([]string{}, "")
	paths(nil, "")
}

// A channel match widens the text match, never the scope.
// invariant: HOME-2855-1
func TestImageSearchMatchesNamedChannels(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	viewer := &Store{DB: pgtest.AsRole(t, s.DB, imageViewer)}
	const closed = "1501965852042339999"
	for n, i := range []struct{ key, guild, channel, caption string }{
		{"cat", guild, general, "Cat"},
		{"memes-cat", guild, random, "Cat"},
		{"memes-dog", guild, random, "Dog"},
		{"text", guild, general, "Memes about a cat"},
		{"closed", guild, closed, "Memes about a cat"},
		{"foreign", other, random, "Memes about a cat"},
	} {
		row := imageRow(i.key)
		row.GuildID, row.ChannelID, row.Caption, row.MessageID = i.guild, i.channel, i.caption, id(n)
		createImage(t, s, row)
	}
	allowed, memes := []string{general, random}, []string{random}
	for _, tc := range []struct {
		name string
		a    ImageSearchArgs
		want []string
	}{
		{"text only", ImageSearchArgs{Query: "memes"}, []string{"text"}},
		{"whole query", ImageSearchArgs{Query: "memes", MatchChannels: memes}, []string{"text", "memes-dog", "memes-cat"}},
		{"word and text", ImageSearchArgs{Query: "memes cat", ChannelQueries: []ChannelQuery{{memes, "cat"}}}, []string{"text", "memes-cat"}},
		{
			"both",
			ImageSearchArgs{Query: "memes cat", MatchChannels: []string{general}, ChannelQueries: []ChannelQuery{{memes, "dog"}}},
			[]string{"text", "memes-dog", "cat"},
		},
		{"with a date", ImageSearchArgs{Query: "memes", MatchChannels: memes, To: "2026-11-19"}, nil},
		{"with a cursor", ImageSearchArgs{Query: "memes", MatchChannels: memes, BeforeMessage: id(2), BeforeID: 1}, []string{"memes-cat"}},
	} {
		tc.a.GuildID, tc.a.AllowedChannels = guild, allowed
		rows, err := viewer.SearchImages(ctx, tc.a)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var keys []string
		for _, r := range rows {
			keys = append(keys, r.ObjectKey)
		}
		if !slices.Equal(keys, tc.want) {
			t.Errorf("%s: got %q, want %q", tc.name, keys, tc.want)
		}
	}
	for name, a := range map[string]ImageSearchArgs{
		"closed channel":    {AllowedChannels: allowed, MatchChannels: []string{random, closed}},
		"closed in a query": {AllowedChannels: allowed, ChannelQueries: []ChannelQuery{{[]string{closed}, "cat"}}},
		"no scope":          {MatchChannels: memes},
		"empty scope":       {AllowedChannels: []string{}, MatchChannels: memes},
		"too many queries":  {AllowedChannels: allowed, ChannelQueries: make([]ChannelQuery, MaxChannelQueries+1)},
	} {
		a.GuildID, a.Query = guild, "memes"
		if rows, err := viewer.SearchImages(ctx, a); err == nil {
			t.Errorf("%s: accepted, %+v", name, rows)
		}
	}
}
