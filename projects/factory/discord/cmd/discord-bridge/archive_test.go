package main

import (
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/jomcgi/homelab/projects/factory/discord"
	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

// The tools of a turn can call the archive before its database is connected.
func TestTheArchiveToolsWaitForTheDatabase(t *testing.T) {
	t.Setenv("ARCHIVE_DATABASE_URL_FILE", "")
	if a, s := newArchive(slog.New(slog.DiscardHandler), discord.Config{}, nil, prometheus.NewRegistry()); a != nil || s != nil {
		t.Error("an archive without a database")
	}
	t.Setenv("ARCHIVE_DATABASE_URL_FILE", "/missing")
	_, s := newArchive(slog.New(slog.DiscardHandler), discord.Config{Guilds: map[string]discord.Guild{"1": {}}}, nil, prometheus.NewRegistry())
	var (
		_ discord.HistoryReader = s
		_ discord.ReminderStore = s
		_ discord.StatsReader   = s
		_ discord.NoteStore     = s
		_ discord.TicketStore   = s
		_ discord.ImageStore    = s
		_ discord.ImageReader   = s
	)
	ctx := t.Context()
	for name, call := range map[string]func() error{
		"search":        func() error { _, err := s.Search(ctx, archive.SearchArgs{}); return err },
		"around":        func() error { _, err := s.Around(ctx, archive.AroundArgs{}); return err },
		"day":           func() error { _, err := s.Day(ctx, archive.DayArgs{}); return err },
		"activity":      func() error { _, err := s.ServerActivity(ctx, archive.ActivityArgs{}); return err },
		"usage":         func() error { _, err := s.BosunUsage(ctx, archive.UsageStatsArgs{}); return err },
		"create":        func() error { _, err := s.CreateReminder(ctx, archive.Reminder{}, 1); return err },
		"list":          func() error { _, err := s.ListReminders(ctx, "1", "2", []string{"3"}, 1); return err },
		"cancel":        func() error { _, err := s.CancelReminder(ctx, 1, "1", "2", []string{"3"}, time.Now()); return err },
		"claim":         func() error { _, err := s.ClaimDueReminders(ctx, time.Now(), 1); return err },
		"stop":          func() error { return s.StopReminder(ctx, 1, time.Now()) },
		"count apps":    func() error { _, err := s.CountActiveApps(ctx, "1"); return err },
		"create app":    func() error { _, err := s.CreateApp(ctx, archive.AppRecord{}, 1); return err },
		"get app":       func() error { _, err := s.GetActiveApp(ctx, "1", "a"); return err },
		"list apps":     func() error { _, err := s.ListActiveApps(ctx, "1", []string{"3"}); return err },
		"list all apps": func() error { _, err := s.ListAllActiveApps(ctx, "1"); return err },
		"touch app":     func() error { _, err := s.TouchApp(ctx, "1", "a", ""); return err },
		"delete app":    func() error { return s.MarkAppDeleted(ctx, "1", "a") },
		"set note":      func() error { _, _, err := s.SetNote(ctx, archive.NoteRecord{}, 1); return err },
		"get note":      func() error { _, err := s.GetNote(ctx, "1", "3", false, "a", ""); return err },
		"list notes":    func() error { _, err := s.ListNotes(ctx, "1", "3", false); return err },
		"delete note":   func() error { _, err := s.DeleteNote(ctx, "1", "3", false, "a", "2", false); return err },
		"image sync":    func() error { _, err := s.ReconcileImages(ctx, "1", "2", nil); return err },
		"image search":  func() error { _, err := s.SearchImages(ctx, archive.ImageSearchArgs{}); return err },
		"image tags":    func() error { _, err := s.ImageTagChildren(ctx, "1", nil, ""); return err },
		"reserve image": func() error { _, err := s.ReserveImage(ctx, archive.ImageRecord{}); return err },
		"publish image": func() error { _, err := s.PublishImage(ctx, archive.ImageRecord{}); return err },
		"image deletes": func() error { _, err := s.ImageDeletes(ctx); return err },
		"image deleted": func() error { return s.ConfirmImageDelete(ctx, "a.jpg") },
		"save ticket":   func() error { _, err := s.SaveTicketThread(ctx, archive.TicketThread{}); return err },
	} {
		if err := call(); !errors.Is(err, errArchiveNotReady) {
			t.Errorf("%s: %v", name, err)
		}
	}
	s.s.Store(&archive.Store{})
	if images, err := s.SearchImages(ctx, archive.ImageSearchArgs{GuildID: "1501965852042330302"}); err != nil || len(images) != 0 {
		t.Errorf("image search without channels: %v, %v", images, err)
	}
	if r, err := s.reader(); err != nil || len(r.Servers) != 1 || !r.Servers["1"] {
		t.Errorf("reader %+v, %v", r, err)
	}
}

func TestImageIndexUsesTheMountedBucket(t *testing.T) {
	a := &discord.Archiver{}
	store, fetcher := &lazyStore{}, &discord.ImageFetcher{}
	t.Setenv("IMAGE_INDEX_S3_DIR", "")
	if err := wireImageIndex(a, store, fetcher); err != nil || a.ImageIndex != nil {
		t.Fatalf("index with no Secret: %v, %v", a.ImageIndex, err)
	}
	dir := t.TempDir()
	t.Setenv("IMAGE_INDEX_S3_DIR", dir)
	write := func(key, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, key), []byte(value+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	seen := make(chan string, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bosun-images/1/2/3/4.jpg" {
			t.Errorf("object path %q", r.URL.Path)
		}
		if r.Method == http.MethodPut && r.Header.Get("Content-Type") != "image/jpeg" {
			t.Errorf("content type %q", r.Header.Get("Content-Type"))
		}
		seen <- r.Method + " " + r.Header.Get("Authorization")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte("copy"))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	write("AWS_ENDPOINT_URL", server.URL)
	write("AWS_REGION", "garage")
	write("AWS_ACCESS_KEY_ID", "first")
	write("AWS_SECRET_ACCESS_KEY", "test-secret")
	write("BUCKET", "bosun-artifacts")
	if err := wireImageIndex(a, store, fetcher); err == nil || a.ImageIndex != nil {
		t.Fatal("accepted a different bucket")
	}
	write("BUCKET", "bosun-images")
	if err := wireImageIndex(nil, nil, fetcher); err == nil {
		t.Fatal("index without a message archive")
	}
	if err := wireImageIndex(a, store, fetcher); err != nil || a.ImageIndex == nil {
		t.Fatalf("index with a mounted key: %v", err)
	}
	bucket := imageBucket(dir)
	if err := bucket.Put(t.Context(), "1/2/3/4.jpg", []byte("copy"), "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	write("AWS_ACCESS_KEY_ID", "second")
	if data, err := bucket.Get(t.Context(), "1/2/3/4.jpg"); err != nil || string(data) != "copy" {
		t.Fatalf("GET = %q, %v", data, err)
	}
	if err := bucket.Delete(t.Context(), "1/2/3/4.jpg"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"PUT AWS4-HMAC-SHA256 Credential=first/", "GET AWS4-HMAC-SHA256 Credential=second/", "DELETE AWS4-HMAC-SHA256 Credential=second/"} {
		if got := <-seen; !strings.HasPrefix(got, want) {
			t.Errorf("request %q, want prefix %q", got, want)
		}
	}
}
