package main

import (
	"errors"
	"log/slog"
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
		"save ticket":   func() error { _, err := s.SaveTicketThread(ctx, archive.TicketThread{}); return err },
	} {
		if err := call(); !errors.Is(err, errArchiveNotReady) {
			t.Errorf("%s: %v", name, err)
		}
	}
	s.s.Store(&archive.Store{})
	if r, err := s.reader(); err != nil || len(r.Servers) != 1 || !r.Servers["1"] {
		t.Errorf("reader %+v, %v", r, err)
	}
}
