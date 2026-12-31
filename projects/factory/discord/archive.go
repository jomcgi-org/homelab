package discord

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

// ArchiveStore writes the verbatim message archive (archive.Store).
type ArchiveStore interface {
	Upsert(ctx context.Context, rows []archive.Row) error
	Edit(ctx context.Context, e archive.Edit) error
	Delete(ctx context.Context, guildID, channelID string, ids []string) error
	Clear(ctx context.Context, guildID string, ids []string) error
	Reconcile(ctx context.Context, guildID, channelID, oldest, newest string, present []string) (int64, error)
}

// Archive bounds.
const (
	defaultArchiveQueue = 2048
	archiveBatch        = 200
	archiveRetryWait    = 2 * time.Second
	archiveRetries      = 3
	// archiveSettle is how old an archived message must be before a history
	// read that does not return it shows that it is gone.
	archiveSettle = 5 * time.Minute
)

// Archiver keeps the verbatim archive of the allowlisted servers (HOME-909):
// every conversation message, Bosun's own included, with edits and deletes.
// Live gateway events go through a bounded queue, so Event never blocks the
// gateway's reader; the history backfill writes each page it reads (Page).
// Joe's operator channels, their threads and his ticket threads are never
// archived, as they are never ingested.
type Archiver struct {
	Store  ArchiveStore
	Places *Places
	Config Config
	// IncludeBots keeps other bots' and webhooks' messages; Bosun's are
	// always kept.
	IncludeBots bool
	Log         *slog.Logger
	Metrics     *ArchiveMetrics
	// Queue bounds the live events waiting to be written.
	Queue int
	// Now is the clock; time.Now when nil.
	Now func() time.Time
	// Unsafe names Joe's unsafe mode turns (HOME-938, the Bridge); nil
	// names none. Unsafe turns and their replies are never archived.
	Unsafe UnsafeMarks
	// Tickets names the operator ticket threads, which are never archived.
	Tickets *TicketThreads
	// ImageIndex copies open-channel images. A nil index leaves only placeholders.
	ImageIndex *ImageIndex

	mu    sync.Mutex
	botID string
	once  sync.Once
	ops   chan archiveOp
	// unsafe holds the messages that an unsafe mode reply answers, which a
	// later (older) backfill page or a live edit must not archive.
	unsafe map[string]bool
}

// ArchiveForgetter removes a message's live archive row (Bridge.Archive).
type ArchiveForgetter interface {
	Forget(guildID, channelID, id string)
}

// Forget clears the archive row of a message that the provider's filter
// refused (HOME-938) and keeps a later backfill page or edit from writing it
// again. It never blocks: a full queue drops the delete and logs it.
func (a *Archiver) Forget(guildID, channelID, id string) {
	if a == nil || id == "" {
		return
	}
	a.mu.Lock()
	if a.unsafe == nil || len(a.unsafe) >= maxArchiveUnsafe {
		a.unsafe = map[string]bool{}
	}
	a.unsafe[id] = true
	a.mu.Unlock()
	select {
	case a.queue() <- archiveOp{del: &archiveDelete{guildID: guildID, channelID: channelID, ids: []string{id}}}:
	default:
		a.Metrics.dropped()
		a.warn("archive queue full; refused message not cleared", "message", id)
	}
}

// UnsafeMarks names unsafe mode turns (Bridge.UnsafeTurn, unsafe.go).
type UnsafeMarks interface {
	// UnsafeTurn decides whether a live message is an unsafe turn.
	UnsafeTurn(m Message) bool
	// UnsafeMessage reports a message already decided an unsafe turn.
	UnsafeMessage(id string) bool
}

// maxArchiveUnsafe bounds Archiver.unsafe; past it the set starts again.
const maxArchiveUnsafe = 4096

// skipUnsafe reports whether m is an unsafe mode turn or reply. With live,
// a message of Joe's is decided now; a backfill page only reads decisions.
func (a *Archiver) skipUnsafe(m HistoryMessage, live bool) bool {
	if ref := blockedReplyRef(m, a.bot()); ref != "" {
		// Bosun's plain blocked reply is kept; the refused message it
		// answers is not archived again by a backfill page.
		a.mu.Lock()
		if a.unsafe == nil || len(a.unsafe) >= maxArchiveUnsafe {
			a.unsafe = map[string]bool{}
		}
		a.unsafe[ref] = true
		a.mu.Unlock()
		return false
	}
	if ref, ok := unsafeReplyRef(m, a.bot()); ok {
		a.mu.Lock()
		if a.unsafe == nil || len(a.unsafe) >= maxArchiveUnsafe {
			a.unsafe = map[string]bool{}
		}
		if ref != "" {
			a.unsafe[ref] = true
		}
		a.mu.Unlock()
		return true
	}
	a.mu.Lock()
	skip := a.unsafe[m.ID]
	a.mu.Unlock()
	if skip || a.Unsafe == nil {
		return skip
	}
	if live {
		return a.Unsafe.UnsafeTurn(m.Message)
	}
	return a.Unsafe.UnsafeMessage(m.ID)
}

type archiveOp struct {
	images    []archiveImage
	imageEdit *archive.MessageImages
	channelID string
	rows      []archive.Row
	edit      *archive.Edit
	del       *archiveDelete
}

type archiveDelete struct {
	guildID, channelID string
	ids                []string
	// heldOnly clears rows the archive holds and adds no tombstone.
	heldOnly bool
}

// SetBot records Bosun's user, from READY.
func (a *Archiver) SetBot(u User) {
	a.mu.Lock()
	a.botID = u.ID
	a.mu.Unlock()
}

func (a *Archiver) bot() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.botID
}

func (a *Archiver) queue() chan archiveOp {
	a.once.Do(func() { a.ops = make(chan archiveOp, orInt(a.Queue, defaultArchiveQueue)) })
	return a.ops
}

// Event takes one gateway dispatch. It decodes and queues, and never blocks:
// when the queue is full the event is dropped and counted. A missed create
// comes back with the next backfill pass, and so does a missed delete
// (Reconcile).
func (a *Archiver) Event(t string, data json.RawMessage) {
	if a == nil {
		return
	}
	var op archiveOp
	switch t {
	case "MESSAGE_CREATE":
		var m HistoryMessage
		if json.Unmarshal(data, &m) != nil || !a.live(m.GuildID) {
			return
		}
		place := a.Places.Lookup(m.GuildID, m.ChannelID)
		parent, known := a.Places.parentOf(m.GuildID, m.ChannelID)
		if !a.admit(m.GuildID, m.ChannelID, parent, known) || a.skipUnsafe(m, true) {
			return
		}
		r, ok := a.row(m.GuildID, Channel{ID: m.ChannelID, Name: place.Channel.Name, ParentID: parent}, m)
		if !ok {
			return
		}
		op.rows = []archive.Row{r}
		op.images = a.imageJobs(r, m)
	case "MESSAGE_UPDATE":
		// Discord sends partial updates. Distinguish an omitted caption
		// from a caption that the author cleared.
		var update struct {
			HistoryMessage
			Content *string `json:"content"`
		}
		if json.Unmarshal(data, &update) != nil || update.Edited == nil || update.GuildID == "" {
			return // Not an edit: an embed unfurl or a pin.
		}
		m := update.HistoryMessage
		if update.Content != nil {
			m.Content = *update.Content
		}
		// New text is stored only where a create is.
		parent, known := a.Places.parentOf(m.GuildID, m.ChannelID)
		if !a.admit(m.GuildID, m.ChannelID, parent, known) || a.skipUnsafe(m, false) {
			return
		}
		op.edit = &archive.Edit{ID: m.ID, GuildID: m.GuildID, Content: a.text(m.GuildID, m), EditedAt: *m.Edited}
		if a.ImageIndex != nil && a.openForImages(m.GuildID, m.ChannelID) {
			state := a.messageImages(m.GuildID, m.ChannelID, m)
			if update.Content == nil && m.Components == nil {
				state.Caption = nil
			}
			if m.Attachments == nil {
				state.Keys = nil
			}
			op.channelID, op.imageEdit = m.ChannelID, &state
			if state.Caption != nil && a.live(m.GuildID) && hasImageAttachment(m.Attachments) {
				if r, ok := a.row(m.GuildID, Channel{ID: m.ChannelID}, m); ok {
					op.images = a.imageJobs(r, m)
				}
			}
		}
	case "MESSAGE_DELETE", "MESSAGE_DELETE_BULK":
		var d struct {
			ID        string   `json:"id"`
			IDs       []string `json:"ids"`
			ChannelID string   `json:"channel_id"`
			GuildID   string   `json:"guild_id"`
		}
		if json.Unmarshal(data, &d) != nil {
			return
		}
		if _, ok := a.Config.Guilds[d.GuildID]; !ok {
			return
		}
		// A delete leaves a tombstone only where a create is archived, so no
		// new row names an operator or unlisted channel. Elsewhere it clears
		// the text of a row the archive holds.
		parent, known := a.Places.parentOf(d.GuildID, d.ChannelID)
		heldOnly := !a.admit(d.GuildID, d.ChannelID, parent, known)
		ids := d.IDs
		if d.ID != "" {
			ids = append(ids, d.ID)
		}
		op.del = &archiveDelete{guildID: d.GuildID, channelID: d.ChannelID, ids: ids, heldOnly: heldOnly}
	default:
		return
	}
	select {
	case a.queue() <- op:
	default:
		a.Metrics.dropped()
		a.warn("archive queue full; event dropped", "event", t)
	}
}

// live reports whether a server's live messages are archived: it is
// allowlisted and ingests, so the gateway sends every message's text.
func (a *Archiver) live(guildID string) bool {
	g, ok := a.Config.Guilds[guildID]
	return ok && g.Ingest
}

// admit reports whether a channel's messages are archived. A server's channel
// list admits only listed IDs, as Bridge.Accept does. In the operator's
// server, a channel whose parent is unknown is not archived: it could be an
// operator thread.
func (a *Archiver) admit(guildID, channelID, parentID string, known bool) bool {
	g, ok := a.Config.Guilds[guildID]
	if !ok {
		return false
	}
	if len(g.Channels) > 0 && !contains(g.Channels, channelID) {
		return false
	}
	// invariant: HOME-2862-1
	if a.Tickets.Has(channelID) {
		return false
	}
	// invariant: HOME-2526-1
	o := a.Config.Operator
	if o.enabled() && guildID == o.Guild && !known {
		return false
	}
	return !o.covers(guildID, channelID, parentID)
}

// row makes the archive row of one message, or reports that it is not
// archived: a system message, another bot's or a webhook's (unless
// IncludeBots), or an empty message with no edit to apply.
func (a *Archiver) row(guildID string, c Channel, m HistoryMessage) (archive.Row, bool) {
	if !conversationTypes[m.Type] || m.ID == "" {
		return archive.Row{}, false
	}
	bot := a.bot()
	bosun := bot != "" && m.Author.ID == bot
	if (m.Author.Bot || m.WebhookID != "") && !bosun && !a.IncludeBots {
		return archive.Row{}, false
	}
	text := a.text(guildID, m)
	// An edit can remove the final attachment and its caption. Keep that
	// revision so a history pass can clear the old display copy.
	if text == "" && (m.Edited == nil || a.ImageIndex == nil) {
		return archive.Row{}, false
	}
	author := m.Author
	if m.Member != nil {
		author.Member = m.Member
	}
	r := archive.Row{
		ID: m.ID, GuildID: guildID, ChannelID: c.ID, ChannelName: c.Name, ThreadParentID: c.ParentID,
		AuthorID: author.ID, AuthorName: strings.TrimPrefix(mentionName(author), "@"),
		AuthorBot: author.Bot || m.WebhookID != "", Bosun: bosun,
		SentAt: SentAt(m.Message), Content: text,
	}
	if m.Edited != nil {
		r.EditedAt = *m.Edited
	}
	if m.Type == 19 && m.Referenced != nil {
		r.ReplyTo = m.Referenced.ID
	}
	return r, true
}

// text is a message's archived text: its text with mentions named, then a
// placeholder for each attachment, embed and sticker, and for a forward.
func (a *Archiver) text(guildID string, m HistoryMessage) string {
	a.Places.Learn(guildID, m.Message.Users()...)
	var parts []string
	if s := a.Places.Resolve(guildID, m.Text(), m.Mentions); s != "" {
		parts = append(parts, s)
	}
	if m.Forwarded() {
		parts = append(parts, "[forwarded message]")
	}
	for _, at := range m.Attachments {
		parts = append(parts, "[attachment: "+at.Filename+"]")
	}
	for _, e := range m.Embeds {
		if e.Title != "" {
			parts = append(parts, "[embed: "+e.Title+"]")
		} else {
			parts = append(parts, "[embed]")
		}
	}
	for _, s := range m.Stickers {
		parts = append(parts, "[sticker: "+s.Name+"]")
	}
	return strings.Join(parts, " ")
}

// Page archives one page of a channel's history, newest first as Discord
// returns it. before is the cursor the page was read with: empty for the
// newest page. Archived messages from the page's oldest message up to the
// cursor that Discord did not return are marked deleted, so a delete the
// gateway missed is caught on the next pass. The newest page also covers the
// messages after its first one, up to settled. Errors only log: the archive
// never stops the memory backfill.
func (a *Archiver) Page(ctx context.Context, guildID string, c Channel, before string, page []HistoryMessage) {
	if a == nil || len(page) == 0 || !a.admit(guildID, c.ID, c.ParentID, true) {
		return
	}
	if !threadTypes[c.Type] {
		c.ParentID = "" // The channel's category.
	}
	newest := a.settled() // Before the write, which can take long.
	if before != "" {
		newest = archive.PrevID(before)
	}
	var rows []archive.Row
	var images []archiveImage
	var states []archive.MessageImages
	index := a.ImageIndex != nil && !c.NSFW && c.Type != privateThread && a.openForImages(guildID, c.ID)
	present := make([]string, 0, len(page))
	for _, m := range page {
		if a.skipUnsafe(m, false) {
			continue
		}
		present = append(present, m.ID)
		if r, ok := a.row(guildID, c, m); ok {
			rows = append(rows, r)
			if index && (m.GuildID == "" || m.GuildID == guildID) && (m.ChannelID == "" || m.ChannelID == c.ID) {
				states = append(states, a.messageImages(guildID, c.ID, m))
				images = append(images, a.imageJobs(r, m)...)
			}
		}
	}
	if err := a.Store.Upsert(ctx, rows); err != nil {
		a.Metrics.failed("backfill", "upsert")
		a.warn("archive backfill write failed", "guild", guildID, "channel", c.ID, "error", err)
		return
	}
	a.Metrics.wrote("backfill", "upsert", len(rows))
	a.reconcile(ctx, guildID, c, page[len(page)-1].ID, newest, present)
	a.reconcileImages(ctx, "backfill", guildID, c.ID, states)
	for _, job := range images {
		a.indexImage(ctx, job, "backfill")
	}
}

// Start marks deleted the archived messages that are older than oldest, the
// channel's first message on Discord. The Importer calls it when its walk
// read the whole channel. An empty oldest is a channel with no message.
func (a *Archiver) Start(ctx context.Context, guildID string, c Channel, oldest string) {
	if a == nil || !a.admit(guildID, c.ID, c.ParentID, true) {
		return
	}
	newest := a.settled()
	if oldest != "" {
		newest = archive.PrevID(oldest)
	}
	a.reconcile(ctx, guildID, c, "", newest, nil)
}

func (a *Archiver) reconcile(ctx context.Context, guildID string, c Channel, oldest, newest string, present []string) {
	n, err := a.Store.Reconcile(ctx, guildID, c.ID, oldest, newest, present)
	if err != nil {
		a.Metrics.failed("backfill", "reconcile")
		a.warn("archive reconcile failed", "guild", guildID, "channel", c.ID, "error", err)
		return
	}
	a.Metrics.wrote("backfill", "reconcile", int(n))
	if n > 0 {
		a.ImageIndex.wakeCleanup()
	}
	if n > 0 && a.Log != nil {
		a.Log.Info("archive messages cleared, because Discord no longer returns them",
			"guild", guildID, "channel", c.ID, "messages", n)
	}
}

// settled is the newest message ID that a history read must return: a
// message sent during or after the read is not missing.
func (a *Archiver) settled() string {
	now := time.Now
	if a.Now != nil {
		now = a.Now
	}
	return archive.IDAt(now().Add(-archiveSettle))
}

// Run writes queued live events until ctx ends, then for at most a few
// seconds more. Consecutive creates go in one batch.
func (a *Archiver) Run(ctx context.Context) {
	if a.ImageIndex != nil {
		var workers sync.WaitGroup
		workers.Go(func() { a.runImages(ctx) })
		workers.Go(func() { a.runImageCleanup(ctx) })
		defer workers.Wait()
	}
	q := a.queue()
	for {
		select {
		case <-ctx.Done():
			final, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			for {
				select {
				case op := <-q:
					a.apply(final, op)
				default:
					return
				}
			}
		case op := <-q:
			// Gather the creates waiting behind this one; an edit or delete
			// ends the batch, so the order holds.
			var pending *archiveOp
		gather:
			for op.rows != nil && len(op.rows) < archiveBatch {
				select {
				case next := <-q:
					if next.rows != nil {
						op.rows = append(op.rows, next.rows...)
						op.images = append(op.images, next.images...)
						continue
					}
					pending = &next
					break gather
				default:
					break gather
				}
			}
			a.apply(ctx, op)
			if pending != nil {
				a.apply(ctx, *pending)
			}
		}
	}
}

// apply writes one op, and tries again after a failure. A write that still
// fails is dropped and counted.
func (a *Archiver) apply(ctx context.Context, op archiveOp) {
	if op = a.withoutTickets(op); op.rows != nil && len(op.rows) == 0 {
		return
	}
	kind, n := "upsert", len(op.rows)
	write := func() error { return a.Store.Upsert(ctx, op.rows) }
	switch {
	case op.edit != nil:
		kind, n = "edit", 1
		write = func() error { return a.Store.Edit(ctx, *op.edit) }
	case op.del != nil:
		kind, n = "delete", len(op.del.ids)
		write = func() error {
			if op.del.heldOnly {
				return a.Store.Clear(ctx, op.del.guildID, op.del.ids)
			}
			return a.Store.Delete(ctx, op.del.guildID, op.del.channelID, op.del.ids)
		}
	}
	wait := archiveRetryWait
	for attempt := 0; ; attempt++ {
		err := write()
		if err == nil {
			a.Metrics.wrote("live", kind, n)
			if op.del != nil {
				a.ImageIndex.wakeCleanup()
			}
			if op.imageEdit != nil {
				a.reconcileImages(ctx, "live", op.edit.GuildID, op.channelID, []archive.MessageImages{*op.imageEdit})
			}
			for _, job := range op.images {
				select {
				case a.ImageIndex.live <- job:
				default:
					a.Metrics.imageFailed("live", "queue")
					a.warn("image queue full", "message", job.record.MessageID)
				}
			}
			return
		}
		if attempt == archiveRetries || sleep(ctx, wait) != nil {
			a.Metrics.failed("live", kind)
			a.warn("archive write failed; dropped", "op", kind, "error", err)
			return
		}
		wait *= 2
	}
}

// withoutTickets checks an op again for ticket threads. Event can run before the
// bridge has read the ticket threads. Run starts after that.
// invariant: HOME-2862-1
func (a *Archiver) withoutTickets(op archiveOp) archiveOp {
	op.rows = slices.DeleteFunc(op.rows, func(r archive.Row) bool { return a.Tickets.Has(r.ChannelID) })
	if op.del != nil && a.Tickets.Has(op.del.channelID) {
		del := *op.del
		del.heldOnly = true // No tombstone names the thread.
		op.del = &del
	}
	return op
}

func (a *Archiver) warn(msg string, args ...any) {
	if a.Log != nil {
		a.Log.Warn(msg, args...)
	}
}

// parentOf returns a cached channel's thread parent, and whether the channel
// is cached.
func (p *Places) parentOf(guildID, channelID string) (string, bool) {
	if p == nil {
		return "", false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	pg, ok := p.guilds[guildID]
	if !ok {
		return "", false
	}
	c, ok := pg.channels[channelID]
	if !ok {
		return "", false
	}
	if threadTypes[c.Type] {
		return c.ParentID, true
	}
	return "", true
}

// ArchiveMetrics is the archive's Prometheus metrics. Labels take fixed
// values only.
type ArchiveMetrics struct {
	Rows          *prometheus.CounterVec // source, op
	Failures      *prometheus.CounterVec // source, op
	ImageFailures *prometheus.CounterVec // source, stage
	Dropped       prometheus.Counter
}

// NewArchiveMetrics registers the metrics with reg; a nil reg leaves them
// unregistered.
func NewArchiveMetrics(reg prometheus.Registerer) *ArchiveMetrics {
	m := &ArchiveMetrics{
		Rows: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_discord_archive_rows_total",
			Help: "Archive rows written, by source (live, backfill, tagger) and op (upsert, edit, delete, reconcile, image, tagged).",
		}, []string{"source", "op"}),
		Failures: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_discord_archive_failures_total",
			Help: "Archive writes that failed, by source and op. A failed live write is dropped after its retries.",
		}, []string{"source", "op"}),
		// BosunArchiveWritesLost counts every live archive failure. A failed
		// display copy leaves the archived message intact.
		ImageFailures: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_discord_image_failures_total",
			Help: "Discord image index failures by source and stage.",
		}, []string{"source", "stage"}),
		Dropped: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "factory_discord_archive_dropped_total",
			Help: "Live gateway events dropped because the archive queue was full.",
		}),
	}
	if reg != nil {
		reg.MustRegister(m.Rows, m.Failures, m.ImageFailures, m.Dropped)
	}
	return m
}

func (m *ArchiveMetrics) wrote(source, op string, n int) {
	if m != nil && n > 0 {
		m.Rows.WithLabelValues(source, op).Add(float64(n))
	}
}

func (m *ArchiveMetrics) failed(source, op string) {
	if m != nil {
		m.Failures.WithLabelValues(source, op).Inc()
	}
}

func (m *ArchiveMetrics) imageFailed(source, stage string) {
	if m != nil {
		m.ImageFailures.WithLabelValues(source, stage).Inc()
	}
}

func (m *ArchiveMetrics) dropped() {
	if m != nil {
		m.Dropped.Inc()
	}
}
