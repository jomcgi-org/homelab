package discord

import (
	"bytes"
	"context"
	"errors"
	"image/jpeg"
	"log/slog"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

type testImageStore struct {
	reconciled []archive.MessageImages
	reserved   map[string]bool
	rows       []archive.ImageRecord
	objects    map[string]TurnImage
	stored     chan struct{}
	putErr     error
	getErr     error
	gets       int
	due        []string
	deleted    []string
	onDelete   func() error
}

func (s *testImageStore) ReconcileImages(_ context.Context, guild, channel string, messages []archive.MessageImages) (int64, error) {
	s.reconciled = append(s.reconciled, messages...)
	var removed int64
	for _, m := range messages {
		s.rows = slices.DeleteFunc(s.rows, func(i archive.ImageRecord) bool {
			if i.GuildID != guild || i.ChannelID != channel || i.MessageID != m.MessageID ||
				m.Keys == nil || slices.Contains(m.Keys, i.ObjectKey) {
				return false
			}
			s.due = append(s.due, i.ObjectKey)
			removed++
			return true
		})
	}
	return removed, nil
}

func (s *testImageStore) ReserveImage(_ context.Context, i archive.ImageRecord) (bool, error) {
	if s.reserved[i.ObjectKey] {
		return false, nil
	}
	s.reserved[i.ObjectKey] = true
	return true, nil
}

func (s *testImageStore) PublishImage(_ context.Context, i archive.ImageRecord) (bool, error) {
	s.rows = append(s.rows, i)
	s.stored <- struct{}{}
	return true, nil
}

func (s *testImageStore) ImageDeletes(context.Context) ([]string, error) {
	return slices.Clone(s.due), nil
}

func (s *testImageStore) ConfirmImageDelete(_ context.Context, key string) error {
	s.due = slices.DeleteFunc(s.due, func(k string) bool { return k == key })
	return nil
}

func (s *testImageStore) Put(_ context.Context, key string, data []byte, media string) error {
	if s.putErr != nil {
		return s.putErr
	}
	s.objects[key] = TurnImage{Data: data, MediaType: media}
	return nil
}

func (s *testImageStore) Get(_ context.Context, key string) ([]byte, error) {
	s.gets++
	return s.objects[key].Data, s.getErr
}

func (s *testImageStore) Delete(_ context.Context, key string) error {
	s.deleted = append(s.deleted, key)
	return s.onDelete()
}

func testImageIndex(t *testing.T) (*Archiver, *testImageStore, *discordCDN) {
	t.Helper()
	a := newTestArchiver(&fakeArchive{})
	placeEvents(a.Places)
	a.Config.Guilds = map[string]Guild{placeGuildA: {Ingest: true, History: true}}
	s := &testImageStore{reserved: map[string]bool{}, objects: map[string]TurnImage{}, stored: make(chan struct{}, 10)}
	cdn := &discordCDN{files: map[string]cdnFile{
		"media.discordapp.net/attachments/1/2/a.png": {contentType: "image/png", body: pngOf(t, 1600, 800)},
		"cdn.discordapp.com/attachments/1/2/b.png":   {contentType: "image/png", body: pngOf(t, 40, 80)},
	}}
	a.ImageIndex = NewImageIndex(s, s, &ImageFetcher{HTTP: cdn.client(t)})
	return a, s, cdn
}

func imageMessage(channel string) HistoryMessage {
	file := photo("a.png", 3200, 2400)
	file.ID, file.ContentType = "1501965852042340011", "image/png"
	return HistoryMessage{
		Message: Message{
			ID: "1501965852042340010", GuildID: placeGuildA, ChannelID: channel,
			Author: User{ID: "1501965852042339999", Username: "sam"}, Content: "The coast",
		},
		Attachments: []Attachment{file},
	}
}

func TestIndexLiveImagesAndHistory(t *testing.T) {
	a, s, cdn := testImageIndex(t)
	m := imageMessage(openA)
	second := photo("b.png", 40, 80)
	second.ID, second.Filename = "1501965852042340012", m.Attachments[0].Filename
	m.Attachments = append(m.Attachments, second, Attachment{ID: "3", ContentType: "text/plain"})
	raw := archiveEvent(t, m)
	// Discord sends attachment snowflakes as strings. Reply layouts use numbers.
	raw = bytes.Replace(raw, []byte(`"id":1501965852042340011`), []byte(`"id":"1501965852042340011"`), 1)
	a.Event("MESSAGE_CREATE", raw)
	if len(cdn.seen) != 0 {
		t.Fatal("gateway reader downloaded an attachment")
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.Run(ctx)
	}()
	for range 2 {
		select {
		case <-s.stored:
		case <-time.After(5 * time.Second):
			stop()
			<-done
			t.Fatal("live images did not reach the index")
		}
	}
	stop()
	<-done
	if len(s.rows) != 2 || len(s.objects) != 2 || len(cdn.seen) != 3 {
		t.Fatalf("rows %d, objects %d, requests %v", len(s.rows), len(s.objects), cdn.seen)
	}
	q := cdn.seen[0].Query()
	if q.Get("width") != "1280" || q.Get("height") != "960" || q.Get("format") != "jpeg" || q.Get("hm") != "c" {
		t.Fatalf("proxy query %v", q)
	}
	for j, i := range s.rows {
		key := placeGuildA + "/" + openA + "/" + m.ID + "/" + m.Attachments[j].ID.String() + ".jpg"
		if i.ObjectKey != key || i.Status != "pending" || i.Caption != "The coast" || i.AuthorID != m.Author.ID ||
			i.AuthorName != "sam" || i.MessageID != m.ID || i.ChannelID != openA || i.GuildID != placeGuildA {
			t.Fatalf("index row %+v", i)
		}
		obj := s.objects[key]
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(obj.Data))
		want := [][2]int{{1280, 640}, {40, 80}}[j]
		if err != nil || obj.MediaType != "image/jpeg" || len(obj.Data) > MaxImageBytes ||
			cfg.Width != i.Width || cfg.Height != i.Height || [2]int{i.Width, i.Height} != want {
			t.Fatalf("copy %d: %dx%d, %s, %v", j, cfg.Width, cfg.Height, obj.MediaType, err)
		}
	}

	// An actual HOME-836 pass sees the live message and a new, older one.
	older := imageMessage(openA)
	older.ID, older.GuildID = "1501965852042340009", "" // REST omits guild_id.
	src := &fakeHistory{
		channels: map[string][]Channel{placeGuildA: {{ID: openA}}},
		messages: map[string][]HistoryMessage{openA: {m, older}},
	}
	im := newImporter(src, &fakeDocs{}, a.Config.Guilds)
	im.Archive, im.Places = a, a.Places
	b := &Backfill{Importer: im, Log: slog.New(slog.DiscardHandler)}
	b.pass(t.Context())
	b.pass(t.Context())
	if len(s.rows) != 3 || s.rows[2].MessageID != older.ID || len(s.objects) != 3 || len(cdn.seen) != 4 {
		t.Fatalf("after two passes: rows %+v, objects %d, requests %v", s.rows, len(s.objects), cdn.seen)
	}
}

func TestImageEditsAndBackfillReconcileAttachments(t *testing.T) {
	for _, source := range []string{"live", "backfill"} {
		t.Run(source, func(t *testing.T) {
			a, s, cdn := testImageIndex(t)
			m := imageMessage(openA)
			second := m.Attachments[0]
			second.ID = "1501965852042340012"
			m.Attachments = append(m.Attachments, second)
			a.Page(t.Context(), placeGuildA, Channel{ID: openA}, "", []HistoryMessage{m})
			keep, remove := s.rows[0].ObjectKey, s.rows[1].ObjectKey
			update := func() {
				if source == "backfill" {
					a.Page(t.Context(), placeGuildA, Channel{ID: openA}, "", []HistoryMessage{m})
					return
				}
				a.Event("MESSAGE_UPDATE", archiveEvent(t, m))
				a.apply(t.Context(), <-a.queue())
				for len(a.ImageIndex.live) > 0 {
					a.indexImage(t.Context(), <-a.ImageIndex.live, "live")
				}
			}
			// Ignore any wake from the initial page.
			select {
			case <-a.ImageIndex.cleanup:
			default:
			}
			at := time.Now().UTC()
			m.Content, m.Attachments, m.Edited = "Cliffs", m.Attachments[:1], &at
			update()
			state := s.reconciled[len(s.reconciled)-1]
			if state.MessageID != m.ID || state.EditedAt == nil || !state.EditedAt.Equal(at) ||
				state.Caption == nil || *state.Caption != "Cliffs" || !slices.Equal(state.Keys, []string{keep}) ||
				!slices.Equal(s.due, []string{remove}) || len(a.ImageIndex.cleanup) != 1 {
				t.Fatalf("edit %+v, deletes %q", state, s.due)
			}
			next := at.Add(time.Second)
			m.Content, m.Attachments, m.Edited = "", []Attachment{}, &next
			update()
			if len(s.rows) != 0 || !slices.Equal(s.due, []string{remove, keep}) || len(cdn.seen) != 2 {
				t.Fatalf("rows %+v, deletes %q, requests %v", s.rows, s.due, cdn.seen)
			}
		})
	}
}

func TestImageEditDistinguishesMissingAndEmptyFields(t *testing.T) {
	a, s, _ := testImageIndex(t)
	m := imageMessage(openA)
	event := map[string]any{
		"id": m.ID, "guild_id": placeGuildA, "channel_id": openA,
		"edited_timestamp": time.Now().UTC(), "content": "",
	}
	a.Event("MESSAGE_UPDATE", archiveEvent(t, event))
	a.apply(t.Context(), <-a.queue())
	delete(event, "content")
	event["attachments"] = []Attachment{}
	a.Event("MESSAGE_UPDATE", archiveEvent(t, event))
	a.apply(t.Context(), <-a.queue())
	first, second := s.reconciled[0], s.reconciled[1]
	if first.Caption == nil || *first.Caption != "" || first.Keys != nil ||
		second.Caption != nil || second.Keys == nil || len(second.Keys) != 0 {
		t.Fatalf("partial edits %+v", s.reconciled)
	}
}

// invariant: HOME-2580-2
// invariant: HOME-2526-1
func TestIndexNeverReadsClosedImages(t *testing.T) {
	a, s, cdn := testImageIndex(t)
	exercise := func(channel string) {
		t.Helper()
		m := imageMessage(channel)
		a.Event("MESSAGE_CREATE", archiveEvent(t, m))
		at := time.Now()
		m.Edited = &at
		a.Event("MESSAGE_UPDATE", archiveEvent(t, m))
		for len(a.queue()) > 0 {
			a.apply(t.Context(), <-a.queue())
		}
		if len(a.ImageIndex.live) != 0 {
			t.Fatalf("queued a live image in %s", channel)
		}
		c, _, _ := a.Places.channelIn(placeGuildA, channel)
		c.ID = channel
		a.Page(t.Context(), placeGuildA, c, "", []HistoryMessage{m})
		if len(cdn.seen)+len(s.reserved)+len(s.objects)+len(s.rows)+len(s.reconciled) != 0 {
			t.Fatalf("processed a closed image in %s", channel)
		}
	}
	for _, id := range []string{closedA, adultA, privThreadA, closedThrA, missingA, unknownA, orphanA} {
		exercise(id)
	}
	a.Config.Operator = Operator{Guild: placeGuildA, Channels: []string{openA}}
	exercise(openA)
	exercise(threadA)
	a.Config.Operator = Operator{}
	a.Places.disconnected()
	exercise(openA)
	a.Places.Apply("READY", nil)
	exercise(openA) // Stale permissions until GUILD_CREATE.
}

func TestIndexRechecksPermissionsAndRejectsBadCopies(t *testing.T) {
	a, s, cdn := testImageIndex(t)
	m := imageMessage(openA)
	a.Event("MESSAGE_CREATE", archiveEvent(t, m))
	a.apply(t.Context(), <-a.queue())
	a.Places.disconnected()
	a.indexImage(t.Context(), <-a.ImageIndex.live, "live")
	if len(cdn.seen)+len(s.reserved) != 0 {
		t.Fatal("fetched with stale permissions")
	}
	placeEvents(a.Places)
	bad := m.Attachments[0]
	bad.ID, bad.URL, bad.ProxyURL = "11", "http://cdn.discordapp.com/a", "https://other.example/a"
	broken := m.Attachments[0]
	broken.ID, broken.ProxyURL, broken.URL = "12", "https://media.discordapp.net/broken", ""
	cdn.files["media.discordapp.net/broken"] = cdnFile{contentType: "image/jpeg", body: []byte("bad")}
	m.Attachments = []Attachment{bad, broken}
	a.Page(t.Context(), placeGuildA, Channel{ID: openA}, "", []HistoryMessage{m})
	if len(cdn.seen) != 1 || cdn.seen[0].Path != "/broken" || len(s.objects)+len(s.rows) != 0 {
		t.Fatalf("bad downloads: %v, rows %v", cdn.seen, s.rows)
	}
	s.putErr = errors.New("bucket full")
	a.Page(t.Context(), placeGuildA, Channel{ID: openA}, "", []HistoryMessage{imageMessage(openA)})
	if len(cdn.seen) != 2 || len(s.rows) != 0 {
		t.Fatal("published after a failed PUT")
	}
}

func TestImageFailuresDoNotCountAsLostMessages(t *testing.T) {
	a, _, cdn := testImageIndex(t)
	a.ImageIndex.live = make(chan archiveImage, 1)
	cdn.files["media.discordapp.net/attachments/1/2/a.png"] = cdnFile{contentType: "image/png", body: []byte("bad")}
	for _, id := range []string{"1501965852042340010", "1501965852042340011"} {
		m := imageMessage(openA)
		m.ID = id
		a.Event("MESSAGE_CREATE", archiveEvent(t, m))
		a.apply(t.Context(), <-a.queue())
	}
	a.indexImage(t.Context(), <-a.ImageIndex.live, "live")
	for _, stage := range []string{"queue", "download"} {
		if got := testutil.ToFloat64(a.Metrics.ImageFailures.WithLabelValues("live", stage)); got != 1 {
			t.Errorf("%s failures = %v, want 1", stage, got)
		}
	}
	if testutil.CollectAndCount(a.Metrics.Failures) != 0 || testutil.ToFloat64(a.Metrics.Dropped) != 0 ||
		testutil.ToFloat64(a.Metrics.Rows.WithLabelValues("live", "upsert")) != 2 {
		t.Fatal("image failure counted as a lost archive write")
	}
}

func TestIndexStopsIfTheChannelClosesDuringDownload(t *testing.T) {
	for _, name := range []string{"a.png", "b.png"} {
		t.Run(name, func(t *testing.T) {
			a, s, cdn := testImageIndex(t)
			m := imageMessage(openA)
			file := photo(name, 800, 600)
			file.ID = m.Attachments[0].ID
			m.Attachments[0] = file
			client := a.ImageIndex.fetcher.HTTP
			transport := client.Transport
			client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				resp, err := transport.RoundTrip(r)
				a.Places.disconnected()
				return resp, err
			})
			a.Page(t.Context(), placeGuildA, Channel{ID: openA}, "", []HistoryMessage{m})
			// The proxy returns a picture for a.png and 404 for b.png.
			// Neither a PUT nor a fallback GET may follow.
			if len(cdn.seen) != 1 || len(s.objects)+len(s.rows) != 0 {
				t.Fatalf("requests %v, objects %d, rows %v", cdn.seen, len(s.objects), s.rows)
			}
		})
	}
}

func TestImageCleanupRetriesUnconfirmedDeletes(t *testing.T) {
	a, s, _ := testImageIndex(t)
	s.due = []string{"one.jpg", "two.jpg"}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.onDelete = func() error {
		switch len(s.deleted) {
		case 1:
			a.Event("MESSAGE_DELETE_BULK", archiveEvent(t, map[string]any{
				"ids": []string{"1", "2"}, "guild_id": placeGuildA, "channel_id": openA,
			}))
			a.apply(ctx, <-a.queue()) // Wake the retry without waiting a minute.
			return errors.New("Garage unavailable")
		case 3:
			cancel()
		}
		return nil
	}
	a.runImageCleanup(ctx)
	if !slices.Equal(s.deleted, []string{"one.jpg", "one.jpg", "two.jpg"}) || len(s.due) > 0 {
		t.Fatalf("deletes %v, still due %v", s.deleted, s.due)
	}
}
