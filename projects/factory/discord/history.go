package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

// Channel is the subset of a Discord channel or thread the import reads.
type Channel struct {
	NSFW     bool   `json:"nsfw,omitempty"`
	ID       string `json:"id"`
	Name     string `json:"name"`
	Type     int    `json:"type"`
	ParentID string `json:"parent_id"`
	// LastMessageID is the channel's newest message; the catch-up reads
	// only channels with a recent one.
	LastMessageID string `json:"last_message_id,omitempty"`
}

// Channels whose history the import reads: text, announcement, and
// announcement, public and private threads (forum and media posts are public
// threads). The bot sees a private thread only when it is a member.
var historyChannelTypes = map[int]bool{0: true, 5: true, 10: true, 11: true, 12: true}

// Parents whose archived public threads the import lists: text,
// announcement, forum and media channels.
var threadParentTypes = map[int]bool{0: true, 5: true, 15: true, 16: true}

// Message types that are conversation: default and reply. Joins, pins and
// other system messages are left out.
var conversationTypes = map[int]bool{0: true, 19: true}

// Attachment is a message attachment. The image index uses the stable ID
// for the object key. The signed download URLs expire and stay in memory.
type Attachment struct {
	ID          json.Number `json:"id,omitempty"` // A quoted snowflake from Discord or a numeric upload index.
	Filename    string      `json:"filename"`
	ContentType string      `json:"content_type,omitempty"`
	URL         string      `json:"url,omitempty"`
	ProxyURL    string      `json:"proxy_url,omitempty"`
	Size        int64       `json:"size,omitempty"`
	Width       int         `json:"width,omitempty"`
	Height      int         `json:"height,omitempty"`
}

// Components V2 types that hold media or files: a thumbnail holds an image,
// and a file holds a file.
const (
	componentThumbnail = 11
	componentFile      = 13
)

// Component is a message component; containers and sections nest others.
type Component struct {
	Disabled   bool           `json:"disabled,omitempty"`
	CustomID   string         `json:"custom_id,omitempty"`
	Type       int            `json:"type"`
	Content    string         `json:"content"`
	Components []Component    `json:"components"`
	Accessory  *Component     `json:"accessory,omitempty"`
	Items      []ComponentMed `json:"items,omitempty"`
	Media      *MediaRef      `json:"media,omitempty"`
	File       *MediaRef      `json:"file,omitempty"`
}

// ComponentMed is one media gallery item.
type ComponentMed struct {
	Media MediaRef `json:"media"`
}

// MediaRef is a component's media: an attachment://name or a URL.
type MediaRef struct {
	URL string `json:"url"`
}

// mediaName is a media's file name, never its URL: a URL is not passed on
// to fetch.
func mediaName(r MediaRef) string {
	u := r.URL
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		u = u[:i]
	}
	if i := strings.LastIndex(u, "/"); i >= 0 {
		u = u[i+1:]
	}
	u = strings.TrimPrefix(u, "attachment:")
	if u == "" {
		return "image"
	}
	return clipRunes(u, 80)
}

// componentsText is the text of Components V2 components, in order: text
// displays as text, gallery items and thumbnails as [image: name], files
// as [file: name]. It walks containers, sections and their accessories.
// names collects the files that the components show.
func componentsText(cs []Component, names map[string]bool) string {
	var parts []string
	var walk func([]Component)
	media := func(kind string, r MediaRef) {
		n := mediaName(r)
		if names != nil {
			names[n] = true
		}
		parts = append(parts, "["+kind+": "+n+"]")
	}
	walk = func(cs []Component) {
		for _, c := range cs {
			switch c.Type {
			case componentText:
				if t := strings.TrimSpace(c.Content); t != "" {
					parts = append(parts, t)
				}
			case componentGallery:
				for _, it := range c.Items {
					media("image", it.Media)
				}
			case componentThumbnail:
				if c.Media != nil {
					media("image", *c.Media)
				}
			case componentFile:
				if c.File != nil {
					media("file", *c.File)
				}
			}
			walk(c.Components)
			if c.Accessory != nil {
				walk([]Component{*c.Accessory})
			}
		}
	}
	walk(cs)
	return strings.Join(parts, "\n")
}

// Reaction is the subset of a message reaction the bridge reads: Me marks
// the bot's own.
type Reaction struct {
	Me bool `json:"me"`
}

// HistoryMessage is a message read from a channel's history.
type HistoryMessage struct {
	Message
	Attachments []Attachment     `json:"attachments"`
	Components  []Component      `json:"components"`
	Embeds      []HistoryEmbed   `json:"embeds"`
	Stickers    []HistorySticker `json:"sticker_items"`
	// Edited is when the message was last edited; nil when never.
	Edited *time.Time `json:"edited_timestamp"`
	// Thread is the thread started from the message, if any.
	Thread    *Channel   `json:"thread,omitempty"`
	Reactions []Reaction `json:"reactions,omitempty"`
}

// Text is a message's text: its content, or for a Components V2 message,
// such as Bosun's replies (NewReply), its text displays and media
// (componentsText).
func (m HistoryMessage) Text() string {
	if s := strings.TrimSpace(m.Content); s != "" {
		return s
	}
	return componentsText(m.Components, nil)
}

// HistoryDocumentID is an imported channel-day's document. It is apart from
// the live bridge's (DocumentID), so a day the bridge appended to before the
// import still gets its full history.
func HistoryDocumentID(channelID string, day time.Time) string {
	return DocumentID(channelID, day) + ":history"
}

// GuildChannels lists a server's channels.
func (r *REST) GuildChannels(ctx context.Context, guildID string) ([]Channel, error) {
	var out []Channel
	err := r.do(ctx, http.MethodGet, "/guilds/"+guildID+"/channels", nil, &out)
	return out, err
}

// Threads lists a server's active threads and each history channel's
// archived public threads.
func (r *REST) Threads(ctx context.Context, guildID string, channels []Channel) ([]Channel, error) {
	out, err := r.ActiveThreads(ctx, guildID)
	if err != nil {
		return nil, err
	}
	for _, c := range channels {
		if !threadParentTypes[c.Type] {
			continue
		}
		before := ""
		for {
			var page struct {
				Threads []struct {
					Channel
					Metadata struct {
						ArchiveTimestamp string `json:"archive_timestamp"`
					} `json:"thread_metadata"`
				} `json:"threads"`
				HasMore bool `json:"has_more"`
			}
			q := url.Values{"limit": {"100"}}
			if before != "" {
				q.Set("before", before)
			}
			err := r.do(ctx, http.MethodGet, "/channels/"+c.ID+"/threads/archived/public?"+q.Encode(), nil, &page)
			var he *HTTPError
			if errors.As(err, &he) && he.Status == http.StatusForbidden {
				break // A channel the bot cannot read.
			}
			if err != nil {
				return nil, err
			}
			for _, t := range page.Threads {
				out = append(out, t.Channel)
				before = t.Metadata.ArchiveTimestamp
			}
			if !page.HasMore || len(page.Threads) == 0 {
				break
			}
		}
	}
	return out, nil
}

// ActiveThreads lists a server's active threads.
func (r *REST) ActiveThreads(ctx context.Context, guildID string) ([]Channel, error) {
	var active struct {
		Threads []Channel `json:"threads"`
	}
	err := r.do(ctx, http.MethodGet, "/guilds/"+guildID+"/threads/active", nil, &active)
	return active.Threads, err
}

// MessagesAfter reads up to 100 messages newer than after, in the order
// Discord returns them.
func (r *REST) MessagesAfter(ctx context.Context, channelID, after string) ([]HistoryMessage, error) {
	return r.messages(ctx, channelID, url.Values{"limit": {"100"}, "after": {after}})
}

// MessagesBefore reads up to 100 messages older than before, newest first;
// an empty before starts at the newest.
func (r *REST) MessagesBefore(ctx context.Context, channelID, before string) ([]HistoryMessage, error) {
	q := url.Values{"limit": {"100"}}
	if before != "" {
		q.Set("before", before)
	}
	return r.messages(ctx, channelID, q)
}

// messages reads one page. An answer without a list is an error, because an
// empty page can show that a channel holds no message (Importer.whole).
func (r *REST) messages(ctx context.Context, channelID string, q url.Values) ([]HistoryMessage, error) {
	var out []HistoryMessage
	err := r.do(ctx, http.MethodGet, "/channels/"+channelID+"/messages?"+q.Encode(), nil, &out)
	if err == nil && out == nil {
		err = errors.New("discord: an answer without a list of messages")
	}
	return out, err
}

// ReadsHistory reports whether the bot may read a channel's message history.
// The list of archived threads needs that permission. A list of messages is
// only empty without it.
func (r *REST) ReadsHistory(ctx context.Context, channelID string) (bool, error) {
	err := r.do(ctx, http.MethodGet, "/channels/"+channelID+"/threads/archived/public?limit=100", nil, nil)
	var he *HTTPError
	if errors.As(err, &he) && he.Status < 500 {
		return false, nil
	}
	return err == nil, err
}

// HistorySource reads Discord history.
type HistorySource interface {
	GuildChannels(ctx context.Context, guildID string) ([]Channel, error)
	Threads(ctx context.Context, guildID string, channels []Channel) ([]Channel, error)
	MessagesBefore(ctx context.Context, channelID, before string) ([]HistoryMessage, error)
	MessagesAfter(ctx context.Context, channelID, after string) ([]HistoryMessage, error)
	ReadsHistory(ctx context.Context, channelID string) (bool, error)
}

// Documents holds the channel-day documents of a server's bank.
type Documents interface {
	// ChannelDocuments lists up to documentsPage documents, from offset.
	ChannelDocuments(ctx context.Context, guildID, channelID string, offset int) ([]StoredDocument, error)
	DocumentText(ctx context.Context, guildID, documentID string) (string, error)
	RetainDocument(ctx context.Context, guildID string, item RetainItem) error
	DeleteDocument(ctx context.Context, guildID, documentID string) error
}

// Importer replays allowlisted servers' Discord history into their banks
// (HOME-164): one document per channel and UTC day (HistoryDocumentID), with
// the live bridge's tag and observation scope, so history and live memory
// recall together. It makes each stored day match Discord (channelDays) and
// writes only a day that differs. Today is left to the live bridge.
type Importer struct {
	Source HistorySource
	Store  Documents
	// Places names the mentions in stored text: users from each message,
	// channels and roles from the gateway's cache. Nil names users only;
	// other mentions become unknown.
	Places *Places
	Config Config
	// BotID is Bosun's user: its replies are kept; other bots' and webhooks'
	// messages are left out unless IncludeBots.
	BotID       string
	IncludeBots bool
	// MaxDocuments bounds the documents one run retains, and so its spend.
	MaxDocuments int
	// Workers is how many channels import at once.
	Workers int
	// RetainRetries is how many more times a failed retain is tried when
	// the failure is transient: a timeout, a network error, HTTP 408, 429
	// or 5xx. HTTP 500 gets one more try, because it is also the answer for
	// a text that the model's provider refuses. Backoff is the first wait;
	// each later wait doubles it.
	RetainRetries int
	Backoff       time.Duration
	Log           *slog.Logger
	Now           func() time.Time
	// Sleep waits between retries; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
	// Pace, when set, runs before each Discord history read and each
	// Hindsight call, so a rate limit keeps the import from starving live
	// turns that share them.
	Pace func(ctx context.Context) error
	// Observe, when set, sees the outcome of each channel-day document.
	Observe func(guildID, outcome string)
	// Archive, when set, gets every page read, for the verbatim archive
	// (HOME-909). It never fails the import.
	Archive *Archiver
	// Tickets names the operator ticket threads, which are never imported.
	Tickets *TicketThreads

	mu     sync.Mutex
	writes int
	// right holds the documents that need no change: ID to the hashes of the
	// stored text and of the day in Discord. It saves a read of each live day
	// in each run. After a write that the store did not take, it holds the hash
	// of the text that was sent, with a mark.
	right map[string]string
}

// ImportStats counts what one run did.
type ImportStats struct {
	// Partial are the channels that the run could not read to their start.
	Channels, Partial                    int
	Retained, Repaired, Removed, Skipped int
	Capped                               bool
}

func (s *ImportStats) add(o ImportStats) {
	s.Channels += o.Channels
	s.Partial += o.Partial
	s.Retained += o.Retained
	s.Repaired += o.Repaired
	s.Removed += o.Removed
	s.Skipped += o.Skipped
}

// ErrCapped is a run that reached MaxDocuments; the next run continues.
var ErrCapped = errors.New("discord: import reached its document cap")

// errAlone marks a failure of one document or channel. It says nothing about
// the others.
var errAlone = errors.New("discord: one item failed")

// dayGrace is how long after its end a UTC day is still the live bridge's: it
// stores a day's last messages later, at most maxHold and a window. After an
// outage of Hindsight it can take longer, and the day can get both documents.
const dayGrace = 90 * time.Minute

// maxFailedChannels stops a run. One channel's failure leaves the others to
// the run, so a bad message or document does not hide the channels behind it.
// After this many transient ones in a row, Discord or the store is likely down.
const maxFailedChannels = 3

// HistoryGuilds lists the allowlisted servers marked for history, in order.
func (c Config) HistoryGuilds() []string {
	var out []string
	for id, g := range c.Guilds {
		if g.History {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// Run imports every allowlisted server marked for history.
func (im *Importer) Run(ctx context.Context) (ImportStats, error) {
	return im.run(ctx, im.Config.HistoryGuilds())
}

// RunGuild imports one allowlisted server marked for history.
func (im *Importer) RunGuild(ctx context.Context, guildID string) (ImportStats, error) {
	if g, ok := im.Config.Guilds[guildID]; !ok || !g.History {
		return ImportStats{}, fmt.Errorf("guild %s is not marked for history", guildID)
	}
	return im.run(ctx, []string{guildID})
}

// run imports guilds. MaxDocuments bounds each run.
func (im *Importer) run(ctx context.Context, guilds []string) (ImportStats, error) {
	var stats ImportStats
	im.mu.Lock()
	im.writes = 0
	im.mu.Unlock()
	today := im.now().UTC().Add(-dayGrace).Truncate(24 * time.Hour)
	type job struct {
		guildID string
		channel Channel
	}
	var jobs []job
	for _, gid := range guilds {
		g := im.Config.Guilds[gid]
		if err := im.pace(ctx); err != nil {
			return stats, err
		}
		channels, err := im.Source.GuildChannels(ctx, gid)
		if err != nil {
			return stats, fmt.Errorf("guild %s channels: %w", gid, err)
		}
		if err := im.pace(ctx); err != nil {
			return stats, err
		}
		threads, err := im.Source.Threads(ctx, gid, channels)
		if err != nil {
			return stats, fmt.Errorf("guild %s threads: %w", gid, err)
		}
		im.Places.AddThreads(gid, threads)
		for _, c := range append(channels, threads...) {
			if !historyChannelTypes[c.Type] {
				continue
			}
			// A channel list admits only listed IDs, threads included, as the
			// live bridge does (Bridge.Accept).
			if len(g.Channels) > 0 && !contains(g.Channels, c.ID) {
				continue
			}
			// The operator's channels and ticket threads stay out of the shared
			// memory, as in the live bridge (Bridge.operatorScope).
			// invariant: HOME-2526-1
			// invariant: HOME-2862-1
			if im.Config.Operator.covers(gid, c.ID, c.ParentID) || im.Tickets.Hides(c) {
				continue
			}
			jobs = append(jobs, job{gid, c})
		}
	}
	stats.Channels = len(jobs)
	work := make(chan job)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var failed []error
	walked, outages := 0, 0
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	for range max(im.Workers, 1) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range work {
				if runCtx.Err() != nil {
					continue
				}
				got, err := im.safeChannel(runCtx, j.guildID, j.channel, today)
				mu.Lock()
				stats.add(got)
				walked++
				if err != nil {
					failed = append(failed, err)
				}
				if transient(runCtx, err) {
					outages++
				} else {
					outages = 0
				}
				if errors.Is(err, ErrCapped) || outages >= maxFailedChannels {
					cancel()
				}
				mu.Unlock()
			}
		}()
	}
	for _, j := range jobs {
		select {
		case work <- j:
		case <-runCtx.Done():
		}
	}
	close(work)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return stats, err
	}
	if left := len(jobs) - walked; left > 0 {
		failed = append(failed, fmt.Errorf("%d of %d channels are left to the next run", left, len(jobs)))
	}
	err := errors.Join(failed...)
	stats.Capped = errors.Is(err, ErrCapped)
	return stats, err
}

// safeChannel runs channel and turns a panic into an error, so a bad
// message or store fails the run instead of the process.
func (im *Importer) safeChannel(ctx context.Context, guildID string, c Channel, today time.Time) (stats ImportStats, err error) {
	defer func() {
		if r := recover(); r != nil {
			if im.Log != nil {
				im.Log.Error("history import panicked", "guild", guildID, "channel", c.ID,
					"panic", fmt.Sprint(r), "stack", string(debug.Stack()))
			}
			err = fmt.Errorf("channel %s: %w: panic: %v", c.ID, errAlone, r)
		}
	}()
	return im.channel(ctx, guildID, c, today)
}

// channel walks one channel's history newest first and makes the memory of
// each finished UTC day before today match it.
func (im *Importer) channel(ctx context.Context, guildID string, c Channel, today time.Time) (ImportStats, error) {
	days := channelDays{im: im, guildID: guildID, channel: c, today: today, read: map[string]bool{}, answered: map[string]bool{}}
	var day time.Time
	var lines []HistoryMessage
	flush := func() error {
		found := lines
		lines = nil
		if len(found) == 0 || !day.Before(today) {
			return nil
		}
		return days.store(ctx, day, found)
	}
	before := ""
	unsafe := map[string]bool{}
	for {
		if err := im.pace(ctx); err != nil {
			return days.stats, err
		}
		page, err := im.Source.MessagesBefore(ctx, c.ID, before)
		var he *HTTPError
		if errors.As(err, &he) && he.Status == http.StatusForbidden {
			days.stats.Partial++
			return days.stats, errors.Join(days.refused...) // A channel the bot cannot read.
		}
		if err != nil {
			return days.stats, fmt.Errorf("channel %s: %w", c.ID, err)
		}
		if len(page) == 0 {
			break
		}
		im.Archive.Page(ctx, guildID, c, before, page)
		for _, m := range page {
			before = m.ID
			if m.Author.ID == im.BotID && m.Reference != nil && !IsLiveReply(m.Text()) {
				days.answered[m.Reference.MessageID] = true
			}
			// Unsafe mode turns (HOME-938) are never remembered: the reply
			// and, on this or a later (older) page, the message it answers.
			if ref, ok := unsafeReplyRef(m, im.BotID); ok {
				unsafe[ref] = true
				continue
			}
			if ref := blockedReplyRef(m, im.BotID); ref != "" {
				// Bosun's plain blocked reply stays; the refused message it
				// answers, on this or a later page, is never remembered.
				unsafe[ref] = true
			}
			if unsafe[m.ID] || !im.keep(m) {
				continue
			}
			d := SentAt(m.Message).UTC().Truncate(24 * time.Hour)
			if !d.Equal(day) {
				if err := flush(); err != nil {
					return days.stats, err
				}
				day = d
			}
			lines = append(lines, m)
		}
	}
	whole, err := im.whole(ctx, c, before)
	if err != nil {
		return days.stats, fmt.Errorf("channel %s: %w", c.ID, err)
	}
	if !whole {
		if before != "" || c.LastMessageID != "" {
			days.stats.Partial++
		}
		return days.stats, errors.Join(days.refused...) // The oldest day can miss messages.
	}
	im.Archive.Start(ctx, guildID, c, before)
	if err := flush(); err != nil {
		return days.stats, err
	}
	if err := days.finish(ctx); err != nil {
		return days.stats, err
	}
	return days.stats, errors.Join(days.refused...)
}

// whole reports whether a walk that read down to oldest read the whole
// channel. An empty oldest is a walk that read no message. An empty page alone
// does not show the channel's start: Discord also returns one when the bot
// may not read the history.
func (im *Importer) whole(ctx context.Context, c Channel, oldest string) (bool, error) {
	if oldest == "" && c.LastMessageID == "" {
		return false, nil // Never held a message.
	}
	if err := im.pace(ctx); err != nil {
		return false, err
	}
	if oldest == "" {
		id := c.ID
		if threadTypes[c.Type] {
			id = c.ParentID // A thread has the permissions of its channel.
		}
		if ok, err := im.Source.ReadsHistory(ctx, id); err != nil || !ok {
			return false, err
		}
		// The permission can come back between the empty page and the check.
		if err := im.pace(ctx); err != nil {
			return false, err
		}
		again, err := im.Source.MessagesBefore(ctx, c.ID, "")
		return len(again) == 0, err
	}
	first, err := im.Source.MessagesAfter(ctx, c.ID, "0")
	var he *HTTPError
	if errors.As(err, &he) && he.Status == http.StatusForbidden {
		return false, nil
	}
	found := false
	for _, m := range first {
		if archive.Newer(oldest, m.ID) {
			return false, nil
		}
		found = found || m.ID == oldest
	}
	return found, err
}

// keep reports whether a message belongs to the conversation.
func (im *Importer) keep(m HistoryMessage) bool {
	return conversationTypes[m.Type] &&
		(im.IncludeBots || m.Author.ID == im.BotID || !m.Author.Bot && m.WebhookID == "")
}

// reserve counts one write of the run.
func (im *Importer) reserve() error {
	im.mu.Lock()
	defer im.mu.Unlock()
	if im.MaxDocuments > 0 && im.writes >= im.MaxDocuments {
		return ErrCapped
	}
	im.writes++
	return nil
}

func (im *Importer) isRight(id, state string) bool {
	im.mu.Lock()
	defer im.mu.Unlock()
	return im.right[id] == state
}

func (im *Importer) setRight(id, state string) {
	im.mu.Lock()
	defer im.mu.Unlock()
	if im.right == nil {
		im.right = map[string]string{}
	}
	im.right[id] = state
}

// retain stores one document and tries again after a transient failure. A
// synchronous retain that timed out on the client can still finish on the
// server, so each retry first checks whether the document has the text. The
// retain replaces the document by ID, so a second write adds no duplicate.
func (im *Importer) retain(ctx context.Context, guildID string, item RetainItem) error {
	if err := im.pace(ctx); err != nil {
		return err
	}
	err := im.Store.RetainDocument(ctx, guildID, item)
	wait := im.Backoff
	for attempt := 1; attempt <= im.RetainRetries && transient(ctx, err); attempt++ {
		var se *StatusError
		if attempt > 1 && errors.As(err, &se) && se.Status == http.StatusInternalServerError {
			break
		}
		if im.Log != nil {
			im.Log.Warn("retain failed, trying again", "document", item.DocumentID,
				"attempt", attempt, "wait", wait.String(), "error", err)
		}
		if serr := im.sleep(ctx, wait); serr != nil {
			return err
		}
		wait *= 2
		stored, terr := im.text(ctx, guildID, item.DocumentID)
		if terr == nil && stored == item.Content {
			return nil
		}
		if perr := im.pace(ctx); perr != nil {
			return err
		}
		err = im.Store.RetainDocument(ctx, guildID, item)
	}
	return err
}

func (im *Importer) text(ctx context.Context, guildID, documentID string) (string, error) {
	if err := im.pace(ctx); err != nil {
		return "", err
	}
	return im.Store.DocumentText(ctx, guildID, documentID)
}

func (im *Importer) pace(ctx context.Context) error {
	if im.Pace == nil {
		return ctx.Err()
	}
	return im.Pace(ctx)
}

// transient reports whether a failure of Hindsight or Discord may pass on its
// own. A cancelled run is not transient.
func transient(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, errAlone) {
		return false
	}
	status := 0 // A client timeout or a network error.
	var se *StatusError
	var he *HTTPError
	if errors.As(err, &se) {
		status = se.Status
	} else if errors.As(err, &he) {
		status = he.Status
	}
	return status == 0 || status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500
}

func (im *Importer) sleep(ctx context.Context, d time.Duration) error {
	if im.Sleep != nil {
		return im.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (im *Importer) now() time.Time {
	if im.Now != nil {
		return im.Now()
	}
	return time.Now()
}

// RetainDocument stores one document and waits for it.
func (h *Hindsight) RetainDocument(ctx context.Context, guildID string, item RetainItem) error {
	if err := h.ensureBank(ctx, guildID); err != nil {
		return err
	}
	body := map[string]any{"items": []RetainItem{item}, "async": false}
	return h.call(ctx, http.MethodPost, "/v1/default/banks/"+BankID(guildID)+"/memories", body, nil)
}
