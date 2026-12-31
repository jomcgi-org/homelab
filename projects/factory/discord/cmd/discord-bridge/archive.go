package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "github.com/lib/pq" // registers the postgres driver

	"github.com/prometheus/client_golang/prometheus"

	"github.com/jomcgi/homelab/projects/factory/discord"
	"github.com/jomcgi/homelab/projects/factory/discord/archive"
	"github.com/jomcgi/homelab/projects/factory/discord/artifacts"
)

// errArchiveNotReady is a write before the database is connected and its
// schema applied. The live queue and the next backfill pass hold the work.
var errArchiveNotReady = errors.New("archive: database not ready")

// lazyStore is the archive store once runArchive connects it. servers is the
// allowlist of its history reads.
type lazyStore struct {
	s       atomic.Pointer[archive.Store]
	servers map[string]bool
}

func (l *lazyStore) store() (*archive.Store, error) {
	if s := l.s.Load(); s != nil {
		return s, nil
	}
	return nil, errArchiveNotReady
}

// reader reads the messages with the bridge's own login.
func (l *lazyStore) reader() (*archive.Reader, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	return &archive.Reader{DB: s.DB, Servers: l.servers}, nil
}

func (l *lazyStore) Upsert(ctx context.Context, rows []archive.Row) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	return s.Upsert(ctx, rows)
}

func (l *lazyStore) Edit(ctx context.Context, e archive.Edit) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	return s.Edit(ctx, e)
}

func (l *lazyStore) Delete(ctx context.Context, guildID, channelID string, ids []string) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	return s.Delete(ctx, guildID, channelID, ids)
}

func (l *lazyStore) Clear(ctx context.Context, guildID string, ids []string) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	return s.Clear(ctx, guildID, ids)
}

func (l *lazyStore) Reconcile(ctx context.Context, guildID, channelID, oldest, newest string, present []string) (int64, error) {
	s, err := l.store()
	if err != nil {
		return 0, err
	}
	return s.Reconcile(ctx, guildID, channelID, oldest, newest, present)
}

func (l *lazyStore) ReconcileImages(ctx context.Context, guildID, channelID string, messages []archive.MessageImages) (int64, error) {
	s, err := l.store()
	if err != nil {
		return 0, err
	}
	return s.ReconcileImages(ctx, guildID, channelID, messages)
}

func (l *lazyStore) SearchImages(ctx context.Context, a archive.ImageSearchArgs) ([]archive.ImageRecord, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	// The viewer can pass nil for a whole server. A turn never can.
	// invariant: HOME-2681-1
	if len(a.AllowedChannels) == 0 {
		return nil, nil
	}
	return s.SearchImages(ctx, a)
}

func (l *lazyStore) ImageTagChildren(ctx context.Context, guildID string, channels []string, prefix string) ([]string, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	return s.ImageTagChildren(ctx, guildID, channels, prefix)
}

func (l *lazyStore) ReserveImage(ctx context.Context, i archive.ImageRecord) (bool, error) {
	s, err := l.store()
	if err != nil {
		return false, err
	}
	return s.ReserveImage(ctx, i)
}

func (l *lazyStore) PublishImage(ctx context.Context, i archive.ImageRecord) (bool, error) {
	s, err := l.store()
	if err != nil {
		return false, err
	}
	return s.PublishImage(ctx, i)
}

func (l *lazyStore) ImageDeletes(ctx context.Context) ([]string, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	return s.ImageDeletes(ctx)
}

func (l *lazyStore) ConfirmImageDelete(ctx context.Context, key string) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	return s.ConfirmImageDelete(ctx, key)
}

func (l *lazyStore) ProposalFor(ctx context.Context, decisionID int64) (*archive.Proposal, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	return s.ProposalFor(ctx, decisionID)
}

func (l *lazyStore) RecordProposal(ctx context.Context, p archive.Proposal) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	return s.RecordProposal(ctx, p)
}

func (l *lazyStore) ConfirmProposal(ctx context.Context, messageID, channelID, userID string, now time.Time) (bool, error) {
	s, err := l.store()
	if err != nil {
		return false, err
	}
	return s.ConfirmProposal(ctx, messageID, channelID, userID, now)
}

func (l *lazyStore) RecordFailure(ctx context.Context, f archive.Failure) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	return s.RecordFailure(ctx, f)
}

func (l *lazyStore) RecordTurnUsage(ctx context.Context, u archive.TurnUsage) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	return s.RecordTurnUsage(ctx, u)
}

func (l *lazyStore) SpendSince(ctx context.Context, userID string, since time.Time) ([]archive.Spend, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	return s.SpendSince(ctx, userID, since)
}

func (l *lazyStore) Search(ctx context.Context, a archive.SearchArgs) (archive.Result, error) {
	r, err := l.reader()
	if err != nil {
		return archive.Result{}, err
	}
	return r.Search(ctx, a)
}

func (l *lazyStore) Around(ctx context.Context, a archive.AroundArgs) (archive.Result, error) {
	r, err := l.reader()
	if err != nil {
		return archive.Result{}, err
	}
	return r.Around(ctx, a)
}

func (l *lazyStore) Day(ctx context.Context, a archive.DayArgs) (archive.Result, error) {
	r, err := l.reader()
	if err != nil {
		return archive.Result{}, err
	}
	return r.Day(ctx, a)
}

func (l *lazyStore) ServerActivity(ctx context.Context, a archive.ActivityArgs) (archive.ActivityResult, error) {
	s, err := l.store()
	if err != nil {
		return archive.ActivityResult{}, err
	}
	return s.ServerActivity(ctx, a)
}

func (l *lazyStore) BosunUsage(ctx context.Context, a archive.UsageStatsArgs) (archive.UsageStatsResult, error) {
	s, err := l.store()
	if err != nil {
		return archive.UsageStatsResult{}, err
	}
	return s.BosunUsage(ctx, a)
}

func (l *lazyStore) CreateReminder(ctx context.Context, r archive.Reminder, maxActive int) (archive.Reminder, error) {
	s, err := l.store()
	if err != nil {
		return archive.Reminder{}, err
	}
	return s.CreateReminder(ctx, r, maxActive)
}

func (l *lazyStore) ListReminders(ctx context.Context, guildID, authorID string, allowedChannels []string, limit int) ([]archive.Reminder, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	return s.ListReminders(ctx, guildID, authorID, allowedChannels, limit)
}

func (l *lazyStore) CancelReminder(ctx context.Context, id int64, guildID, authorID string, allowedChannels []string, now time.Time) (bool, error) {
	s, err := l.store()
	if err != nil {
		return false, err
	}
	return s.CancelReminder(ctx, id, guildID, authorID, allowedChannels, now)
}

func (l *lazyStore) ClaimDueReminders(ctx context.Context, now time.Time, limit int) ([]archive.Reminder, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	return s.ClaimDueReminders(ctx, now, limit)
}

func (l *lazyStore) StopReminder(ctx context.Context, id int64, now time.Time) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	return s.StopReminder(ctx, id, now)
}

func (l *lazyStore) CountActiveApps(ctx context.Context, guildID string) (int, error) {
	s, err := l.store()
	if err != nil {
		return 0, err
	}
	return s.CountActiveApps(ctx, guildID)
}

func (l *lazyStore) CreateApp(ctx context.Context, a archive.AppRecord, maxPerGuild int) (archive.AppRecord, error) {
	s, err := l.store()
	if err != nil {
		return archive.AppRecord{}, err
	}
	return s.CreateApp(ctx, a, maxPerGuild)
}

func (l *lazyStore) GetActiveApp(ctx context.Context, guildID, routeID string) (archive.AppRecord, error) {
	s, err := l.store()
	if err != nil {
		return archive.AppRecord{}, err
	}
	return s.GetActiveApp(ctx, guildID, routeID)
}

func (l *lazyStore) ListActiveApps(ctx context.Context, guildID string, allowedChannels []string) ([]archive.AppRecord, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	return s.ListActiveApps(ctx, guildID, allowedChannels)
}

func (l *lazyStore) ListAllActiveApps(ctx context.Context, guildID string) ([]archive.AppRecord, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	return s.ListAllActiveApps(ctx, guildID)
}

func (l *lazyStore) TouchApp(ctx context.Context, guildID, routeID, title string) (archive.AppRecord, error) {
	s, err := l.store()
	if err != nil {
		return archive.AppRecord{}, err
	}
	return s.TouchApp(ctx, guildID, routeID, title)
}

func (l *lazyStore) MarkAppDeleted(ctx context.Context, guildID, routeID string) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	return s.MarkAppDeleted(ctx, guildID, routeID)
}

func (l *lazyStore) SetNote(ctx context.Context, n archive.NoteRecord, maxNotes int) (archive.NoteRecord, bool, error) {
	s, err := l.store()
	if err != nil {
		return archive.NoteRecord{}, false, err
	}
	return s.SetNote(ctx, n, maxNotes)
}

func (l *lazyStore) GetNote(ctx context.Context, guildID, channelID string, private bool, name, scope string) (archive.NoteRecord, error) {
	s, err := l.store()
	if err != nil {
		return archive.NoteRecord{}, err
	}
	return s.GetNote(ctx, guildID, channelID, private, name, scope)
}

func (l *lazyStore) ListNotes(ctx context.Context, guildID, channelID string, private bool) ([]archive.NoteSummary, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	return s.ListNotes(ctx, guildID, channelID, private)
}

func (l *lazyStore) DeleteNote(ctx context.Context, guildID, channelID string, private bool, name, actorID string, operator bool) (archive.NoteRecord, error) {
	s, err := l.store()
	if err != nil {
		return archive.NoteRecord{}, err
	}
	return s.DeleteNote(ctx, guildID, channelID, private, name, actorID, operator)
}

func (l *lazyStore) SaveTicketThread(ctx context.Context, t archive.TicketThread) (archive.TicketThread, error) {
	s, err := l.store()
	if err != nil {
		return archive.TicketThread{}, err
	}
	return s.SaveTicketThread(ctx, t)
}

// newArchive builds the verbatim message archive (HOME-909), or returns nil
// when ARCHIVE_DATABASE_URL_FILE is not set. The file is a mounted Secret
// key that factory-db-setup fills; runArchive waits for it.
// ARCHIVE_READER_ROLE is the login bosun-history reads with; the schema
// grants it SELECT. ARCHIVE_SQL_ROLE is the group of the per-server
// history_sql logins; row security shows each its own server. ARCHIVE_PURGE lists servers whose rows are deleted once
// connected: a server removed from the allowlist.
func newArchive(log *slog.Logger, policy discord.Config, places *discord.Places, reg prometheus.Registerer) (*discord.Archiver, *lazyStore) {
	if os.Getenv("ARCHIVE_DATABASE_URL_FILE") == "" {
		log.Info("archive off: ARCHIVE_DATABASE_URL_FILE is not set")
		return nil, nil
	}
	store := &lazyStore{servers: map[string]bool{}}
	for guild := range policy.Guilds {
		store.servers[guild] = true
	}
	return &discord.Archiver{
		Store:       store,
		Places:      places,
		Config:      policy,
		IncludeBots: os.Getenv("BACKFILL_INCLUDE_BOTS") == "true",
		Log:         log,
		Metrics:     discord.NewArchiveMetrics(reg),
	}, store
}

// connectArchive reads the URL file, opens the database and applies the
// schema.
func connectArchive(ctx context.Context) (*sql.DB, error) {
	b, err := os.ReadFile(os.Getenv("ARCHIVE_DATABASE_URL_FILE"))
	if err != nil {
		return nil, err
	}
	dsn := strings.TrimSpace(string(b))
	if dsn == "" {
		return nil, errors.New("the database URL file is empty")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, err
	}
	// Live events, the backfill, turn usage, history reads, reminders, apps and notes
	// share the factory_discord_archive role, which allows at most 4 connections
	// (projects/factory/db/resources/cluster.yaml).
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	db.SetConnMaxIdleTime(5 * time.Minute)
	mctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	// ARCHIVE_JOE_ROLE (the connector's login) reads only Joe's own
	// messages; an unreadable ID leaves it no row.
	joe := archive.JoeReader{Role: os.Getenv("ARCHIVE_JOE_ROLE")}
	if joe.Role != "" {
		joe.UserID, _ = fileValue(firstEnv("DISCORD_OPERATOR_USER_FILE", "OPERATOR_USER_ID_FILE"))()
	}
	if err := archive.Migrate(mctx, db, os.Getenv("ARCHIVE_READER_ROLE"), os.Getenv("ARCHIVE_SQL_ROLE"), joe); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// runArchive connects, trying again each minute until the URL file is
// filled and the database answers, purges the listed servers, and then
// writes live events until ctx ends. Events wait in the archiver's bounded
// queue meanwhile; backfill pages before then fail and the next pass
// repeats them.
//
// The bridge learns its ticket threads before the first write and before any tool
// can use the store, so no row of a ticket thread is written (HOME-2862).
// invariant: HOME-2862-1
func runArchive(ctx context.Context, log *slog.Logger, a *discord.Archiver, lazy *lazyStore, agent *discord.OpenRouterAgent) {
	var db *sql.DB
	for {
		var err error
		if db, err = connectArchive(ctx); err == nil {
			if err = a.Tickets.Load(ctx, &archive.Store{DB: db}); err == nil {
				break
			}
			db.Close()
		}
		log.Warn("archive not connected; trying again in a minute", "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
	defer db.Close()
	store := &archive.Store{DB: db}
	for _, g := range strings.Split(os.Getenv("ARCHIVE_PURGE"), ",") {
		if g = strings.TrimSpace(g); g == "" {
			continue
		}
		if _, listed := a.Config.Guilds[g]; listed {
			log.Error("archive purge skipped: the server is still allowlisted", "guild", g)
			continue
		}
		n, err := store.Purge(ctx, g)
		if err != nil {
			log.Error("archive purge failed", "guild", g, "error", err)
			continue
		}
		log.Info("archive purged a server", "guild", g, "rows", n)
	}
	lazy.s.Store(store)
	log.Info("archive on")
	if a.ImageIndex != nil && agent != nil {
		var workers sync.WaitGroup
		workers.Go(func() { a.RunImageTagger(ctx, store, agent) })
		defer workers.Wait()
	}
	a.Run(ctx)
}

// imageBucket reads the mounted Garage Secret for each call so a key rotation
// takes effect without a bridge restart.
type imageBucket string

func (dir imageBucket) client() (*artifacts.S3, error) {
	read := func(name string) string {
		v, _ := fileValue(filepath.Join(string(dir), name))()
		return v
	}
	if read("BUCKET") != "bosun-images" {
		return nil, errors.New("image index needs the bosun-images bucket")
	}
	return artifacts.NewS3(read("AWS_ENDPOINT_URL"), read("AWS_REGION"), "bosun-images",
		read("AWS_ACCESS_KEY_ID"), read("AWS_SECRET_ACCESS_KEY"))
}

func (dir imageBucket) Put(ctx context.Context, key string, data []byte, contentType string) error {
	c, err := dir.client()
	if err != nil {
		return err
	}
	return c.Put(ctx, key, data, contentType)
}

func (dir imageBucket) Get(ctx context.Context, key string) ([]byte, error) {
	c, err := dir.client()
	if err != nil {
		return nil, err
	}
	return c.Get(ctx, key)
}

func (dir imageBucket) Delete(ctx context.Context, key string) error {
	c, err := dir.client()
	if err != nil {
		return err
	}
	return c.Delete(ctx, key)
}

func wireImageIndex(a *discord.Archiver, store *lazyStore, fetcher *discord.ImageFetcher) error {
	dir := imageBucket(os.Getenv("IMAGE_INDEX_S3_DIR"))
	if dir == "" {
		return nil
	}
	if a == nil {
		return errors.New("IMAGE_INDEX_S3_DIR needs the message archive")
	}
	if _, err := dir.client(); err != nil {
		return err
	}
	a.ImageIndex = discord.NewImageIndex(store, dir, fetcher)
	return nil
}
