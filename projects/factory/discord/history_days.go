package discord

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// StoredDocument is a document of a server's bank.
type StoredDocument struct {
	ID string `json:"id"`
	// Hash is the hexadecimal SHA-256 of the text.
	Hash string `json:"content_hash"`
}

// documentsPage is how many documents one list call returns.
const documentsPage = 500

// Outcomes of a channel-day document in a backfill pass.
const (
	dayRetained = "retained" // a day that the bank did not hold
	dayRepaired = "repaired" // a stored day that differed from Discord
	dayRemoved  = "removed"  // a stored day with no message left
	daySkipped  = "skipped"  // a stored day that needed no change
)

// bosunName names Bosun in the entries that the live bridge writes, with the
// time when the turn ended. The import writes a message of Bosun as any other
// message, with the bot's Discord username.
const bosunName = "Bosun"

// ownDelay is the longest time from a message of Bosun, posted while its turn
// runs, to the entry of the turn's answer.
const ownDelay = 20 * time.Minute

// unposted is an entry whose answer has no message in the channel: it is in a
// new thread, or it has only actions (Actions.Tags).
var unposted = regexp.MustCompile(`(?:^|\n(?:  )?)\[thread: [^\n]*$|^\[(?:reacted: |pinned|research )[^\n]*$`)

// memoryEntry is one message in a channel-day document:
//
//	ann (2026-11-16T10:00:00Z): what is the code word?
func memoryEntry(name string, at time.Time, text string) string {
	return name + " (" + at.UTC().Format(time.RFC3339) + "): " + entryText(text)
}

// entryText indents the later lines of a message. Without that, a message
// could hold a line that reads as an entry of another person.
func entryText(text string) string { return storable(indentLines.Replace(text)) }

var indentLines = strings.NewReplacer("\r\n", "\n  ", "\n", "\n  ", "\r", "\n  ", "\u2028", "\n  ", "\u2029", "\n  ")

// storable is text without what Hindsight removes before it stores a text:
// control characters, and each of its own attachment marks with all that
// follows up to the end of the mark. So a stored text stays as it was sent.
func storable(text string) string {
	text = strings.Map(func(r rune) rune {
		if r < ' ' && r != '\n' && r != '\t' || r == 0x7f {
			return -1
		}
		return r
	}, text)
	return strings.ReplaceAll(text, "⟦hs-att:", "[hs-att:")
}

// dayEntry is one entry of a stored channel-day document.
type dayEntry struct {
	name, at, text string
	line           string // The entry as stored.
}

// says reports whether the entry has a message's text. An older entry can hold
// it without the indents.
func (e dayEntry) says(text string) bool {
	return e.text == entryText(text) || e.text == storable(text)
}

// lostName is what Places.Resolve writes for a name that Discord does not give.
var lostName = regexp.MustCompile(`([@#])unknown-(?:user|role|channel)`)

// knows reports whether the entry has a message's text with names that Discord
// does not give now, such as the name of a deleted channel.
func (e dayEntry) knows(text string) bool {
	text = regexp.QuoteMeta(entryText(text))
	names := lostName.ReplaceAllString(text, `${1}.+`)
	return names != text && regexp.MustCompile("^"+names+"$").MatchString(e.text)
}

var entryStart = regexp.MustCompile(`(?m)^(\S.*?) \((\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ)\): `)

// dayEntries splits the document of a day. Text before the first entry is an
// entry without a time. A time of another day is quoted text, not an entry.
func dayEntries(doc string, day time.Time) []dayEntry {
	date := day.Format(time.DateOnly)
	var starts [][]int
	for _, s := range entryStart.FindAllStringSubmatchIndex(doc, -1) {
		if strings.HasPrefix(doc[s[4]:s[5]], date) {
			starts = append(starts, s)
		}
	}
	first := len(doc)
	if len(starts) > 0 {
		first = starts[0][0]
	}
	var out []dayEntry
	if first > 0 {
		out = append(out, dayEntry{line: strings.TrimSuffix(doc[:first], "\n")})
	}
	for i, s := range starts {
		end := len(doc)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		line := strings.TrimSuffix(doc[s[0]:end], "\n")
		out = append(out, dayEntry{name: doc[s[2]:s[3]], at: doc[s[4]:s[5]], text: line[s[1]-s[0]:], line: line})
	}
	return out
}

// channelDays makes the stored days of one channel match Discord.
type channelDays struct {
	im       *Importer
	guildID  string
	channel  Channel
	today    time.Time         // The first day that is not finished.
	docs     map[string]string // The channel's documents: ID to text hash.
	read     map[string]bool   // Days with messages, by live document ID.
	answered map[string]bool   // Messages that a message of Bosun answers.
	refused  []error           // Documents that the store refuses.
	broken   int               // Documents that failed with HTTP 500.
	stats    ImportStats
}

// load lists the channel's documents once.
func (d *channelDays) load(ctx context.Context) error {
	if d.docs != nil {
		return nil
	}
	docs := map[string]string{}
	for offset := 0; ; offset += documentsPage {
		if err := d.im.pace(ctx); err != nil {
			return err
		}
		page, err := d.im.Store.ChannelDocuments(ctx, d.guildID, d.channel.ID, offset)
		if err != nil {
			return err
		}
		for _, doc := range page {
			docs[doc.ID] = doc.Hash
		}
		if len(page) < documentsPage {
			d.docs = docs
			return nil
		}
	}
}

// skip keeps the failure of one document for the end of the walk, so that one
// bad day does not hide the days behind it. Any other failure ends the walk.
func (d *channelDays) skip(ctx context.Context, err error) error {
	var se *StatusError
	switch {
	case !errors.As(err, &se):
		return err
	case se.Status == http.StatusInternalServerError:
		// Also the answer for a text that the model's provider refuses. More
		// than one or two in a channel are an outage.
		if d.broken++; d.broken == maxFailedChannels {
			return err
		}
	case transient(ctx, err):
		return err
	}
	d.refused = append(d.refused, fmt.Errorf("%w: %w", errAlone, err))
	return nil
}

// store makes the memory hold one finished day as Discord has it. lines are
// its conversation, newest first.
func (d *channelDays) store(ctx context.Context, day time.Time, lines []HistoryMessage) error {
	if err := d.load(ctx); err != nil {
		return err
	}
	live, history := DocumentID(d.channel.ID, day), HistoryDocumentID(d.channel.ID, day)
	d.read[live] = true
	_, hasLive := d.docs[live]
	_, hasHistory := d.docs[history]
	// full must hold each message of the day. Before IngestSince, the live
	// document holds only tagged turns.
	full := history
	if hasLive && !hasHistory && d.im.Config.Guilds[d.guildID].ingestedLive(day) {
		full = live
	}
	for _, id := range []string{history, live} {
		if _, ok := d.docs[id]; !ok && id != full {
			continue
		}
		if err := d.skip(ctx, d.update(ctx, id, day, lines, id == full)); err != nil {
			return err
		}
	}
	return nil
}

// finish updates the finished days without a message. Only a walk that read
// the whole channel may call it.
func (d *channelDays) finish(ctx context.Context) error {
	if err := d.load(ctx); err != nil {
		return err
	}
	for _, id := range slices.Sorted(maps.Keys(d.docs)) {
		day, ok := documentDay(d.channel.ID, id)
		if !ok || !day.Before(d.today) || d.read[DocumentID(d.channel.ID, day)] {
			continue
		}
		if err := d.skip(ctx, d.update(ctx, id, day, nil, false)); err != nil {
			return err
		}
	}
	return nil
}

// update makes one document hold its day as Discord has it.
func (d *channelDays) update(ctx context.Context, id string, day time.Time, lines []HistoryMessage, full bool) error {
	hash, stored := d.docs[id]
	text := d.current("", day, lines, false, true)
	if !stored && text == "" {
		return nil
	}
	var all []string
	for _, m := range lines {
		all = append(all, m.ID, d.text(m), strconv.FormatBool(d.unsure(m)))
	}
	discord := textHash(strings.Join(all, "\n"))
	if stored && (hash == textHash(text) || d.im.isRight(id, hash+discord)) {
		d.count(daySkipped)
		return nil
	}
	outcome, doc := dayRetained, ""
	if stored {
		var err error
		if doc, err = d.im.text(ctx, d.guildID, id); err != nil {
			return err
		}
		outcome = dayRepaired
		text = d.current(doc, day, lines, !strings.HasSuffix(id, ":history"), full)
		if doc == "" || text == doc {
			d.im.setRight(id, hash+discord)
			d.count(daySkipped)
			return nil
		}
	}
	if text == "" {
		outcome = dayRemoved
		if err := d.remove(ctx, id); err != nil {
			return err
		}
	} else {
		sent := "sent " + textHash(text) + discord
		again := d.im.isRight(id, sent)
		if err := d.write(ctx, id, day, text); err != nil {
			return err
		}
		// The store can keep a text in another form. That is right too, or
		// each pass would write it again. It can also skip the write, or get
		// more lines of the live bridge. Then the next pass writes once more.
		kept, err := d.im.text(ctx, d.guildID, id)
		switch {
		case err != nil:
		case again || kept != doc && len(dayEntries(kept, day)) == len(dayEntries(text, day)):
			d.im.setRight(id, textHash(kept)+discord)
		default:
			d.im.setRight(id, sent)
		}
	}
	if stored && d.im.Log != nil {
		d.im.Log.InfoContext(ctx, "memory day "+outcome, "guild", d.guildID, "document", id,
			"entries", len(dayEntries(text, day)), "before", len(dayEntries(doc, day)))
	}
	d.count(outcome)
	return nil
}

// current is a stored day as Discord has it now. It is doc while the messages
// are the same, so a new name of a person or a channel causes no write. live
// is a document of the live bridge, which leaves out some messages. Only a
// full document gets the messages that it does not have.
func (d *channelDays) current(doc string, day time.Time, lines []HistoryMessage, live, full bool) string {
	var own, people []dayEntry
	for _, e := range dayEntries(doc, day) {
		if e.at == "" || live && e.name == bosunName {
			own = append(own, e)
		} else {
			people = append(people, e)
		}
	}
	var posts, said []HistoryMessage // Oldest first.
	for _, m := range slices.Backward(lines) {
		switch {
		case live && m.Author.ID == d.im.BotID:
			posts = append(posts, m)
		case !live || blank(m) || d.liveText(m) != "":
			said = append(said, m) // Not only files, or only a mention of Bosun.
		}
	}
	out := posted(own, posts)
	now, same, hidden := d.compare(people, said, full)
	if hidden || same && len(out) == len(own) {
		return doc
	}
	out = append(out, now...)
	slices.SortStableFunc(out, func(a, b dayEntry) int { return strings.Compare(a.at, b.at) })
	entries := make([]string, len(out))
	for i, e := range out {
		entries[i] = e.line
	}
	return storable(strings.Join(entries, "\n"))
}

// compare pairs the entries with the messages of the same second, one to one.
// now are the entries that the document must have: of the messages with an
// entry, and in a full document of each other one. same means that the stored
// entries have the text of the messages. hidden is a day whose messages Discord
// does not show to the bot now, so that nobody can write it again.
func (d *channelDays) compare(entries []dayEntry, said []HistoryMessage, full bool) (now []dayEntry, same, hidden bool) {
	bySecond := map[string][]int{}
	for i, m := range said {
		bySecond[second(m)] = append(bySecond[second(m)], i)
	}
	stored := make([]*dayEntry, len(said))
	take := func(fits func(dayEntry, HistoryMessage) bool) (taken bool) {
		var rest []dayEntry
		for _, e := range entries {
			n := slices.IndexFunc(bySecond[e.at], func(i int) bool { return stored[i] == nil && fits(e, said[i]) })
			if n < 0 {
				rest = append(rest, e)
				continue
			}
			stored[bySecond[e.at][n]], taken = &e, true
		}
		entries = rest
		return taken
	}
	take(func(e dayEntry, m HistoryMessage) bool { return e.says(d.text(m)) || e.says(d.liveText(m)) })
	knows := func(e dayEntry, m HistoryMessage) bool {
		return m.Edited == nil && (e.knows(d.text(m)) || e.knows(d.liveText(m)))
	}
	take(knows)
	named := func(e dayEntry, m HistoryMessage) bool { return e.name == m.Author.Username && !blank(m) }
	// Another text of a message that nobody edited: a name in it changed. Bosun
	// edits its answer while it writes it.
	take(func(e dayEntry, m HistoryMessage) bool {
		return named(e, m) && (m.Edited == nil || m.Author.ID == d.im.BotID)
	})
	edited := take(named)
	// While Discord shows the text of another message, one without text has
	// none: it is a forward, a sticker or a poll. Without the Message Content
	// intent, it shows only the text of Bosun and of the messages that tag it.
	shown := slices.ContainsFunc(said, func(m HistoryMessage) bool {
		return !blank(m) && m.Author.ID != d.im.BotID && !m.MentionsUser(d.im.BotID)
	})
	hidden = !shown && take(func(_ dayEntry, m HistoryMessage) bool { return blank(m) })
	same = !edited && len(entries) == 0
	for i, m := range said {
		e := dayEntry{at: second(m), line: memoryEntry(m.Author.Username, SentAt(m.Message), d.text(m))}
		switch old := stored[i]; {
		case old == nil && (!full || blank(m) || d.unsure(m)):
			continue
		case old == nil:
			same = false
		case knows(*old, m):
			e.line = m.Author.Username + strings.TrimPrefix(old.line, old.name)
		}
		now = append(now, e)
	}
	return now, same, hidden
}

// unsure reports whether the provider's filter can have refused m: it tags
// Bosun, and no message of Bosun answers it. The live bridge keeps a refused
// message out of the memory (settleIngest), so a pass does not add it.
func (d *channelDays) unsure(m HistoryMessage) bool {
	return m.Author.ID != d.im.BotID && (m.MentionsUser(d.im.BotID) || m.RepliesTo(d.im.BotID)) && !d.answered[m.ID]
}

// posted returns the entries of Bosun that Discord still has. An entry has the
// time when its turn ended, and its text can differ from the message, where a
// table is an image. So each message proves one entry: first one with an equal
// text, then one that ended in the second of the message or later, and at last
// one that ended up to a minute before it, because the clocks can differ.
// The message of an entry just after midnight can be on the day before.
func posted(own []dayEntry, posts []HistoryMessage) []dayEntry {
	keep := make([]bool, len(own))
	for i, e := range own {
		keep[i] = e.at == "" || unposted.MatchString(e.text)
	}
	for _, round := range []struct {
		equal bool
		late  time.Duration
	}{{true, time.Minute}, {false, time.Second}, {false, time.Minute}} {
		for i, e := range own {
			if keep[i] {
				continue
			}
			at, _ := time.Parse(time.RFC3339, e.at)
			n := slices.IndexFunc(posts, func(m HistoryMessage) bool {
				t := SentAt(m.Message)
				return at.Sub(t) <= ownDelay && t.Before(at.Add(round.late)) && (!round.equal || e.says(m.Text()))
			})
			if n >= 0 {
				posts = slices.Delete(posts, n, n+1)
			}
			keep[i] = n >= 0 || !round.equal && at.Sub(at.Truncate(24*time.Hour)) < ownDelay
		}
	}
	var out []dayEntry
	for i, e := range own {
		if keep[i] {
			out = append(out, e)
		}
	}
	return out
}

// second is when a message was sent, as its entry has it.
func second(m HistoryMessage) string { return SentAt(m.Message).UTC().Format(time.RFC3339) }

// blank reports whether a message has nothing to store. It is a poll or a
// forwarded message, or Discord does not show its text to the bot.
func blank(m HistoryMessage) bool { return m.Text() == "" && len(m.Attachments) == 0 }

// text is a message's text as the import writes it.
func (d *channelDays) text(m HistoryMessage) string {
	d.im.Places.Learn(d.guildID, m.Message.Users()...)
	text := d.im.Places.Resolve(d.guildID, m.Text(), m.Mentions)
	for _, a := range m.Attachments {
		text += " [attachment: " + a.Filename + "]"
	}
	return text
}

// liveText is a message's text as the live bridge writes it (Bridge.ingest).
// It is empty for a message that the bridge leaves out.
func (d *channelDays) liveText(m HistoryMessage) string {
	return d.im.Places.Resolve(d.guildID, stripMention(m.Content, d.im.BotID), m.Mentions)
}

// write replaces a document. It counts as one of the run's MaxDocuments.
func (d *channelDays) write(ctx context.Context, id string, day time.Time, text string) error {
	if err := d.im.reserve(); err != nil {
		return err
	}
	at := day
	for _, e := range dayEntries(text, day) {
		if t, err := time.Parse(time.RFC3339, e.at); err == nil {
			at = t
			break
		}
	}
	item := NewRetain(d.channel.ID, at, text)
	item.DocumentID = id
	item.UpdateMode = "replace"
	item.Context = "Discord #" + d.channel.Name
	return d.im.retain(ctx, d.guildID, item)
}

func (d *channelDays) remove(ctx context.Context, id string) error {
	if err := d.im.pace(ctx); err != nil {
		return err
	}
	return d.im.Store.DeleteDocument(ctx, d.guildID, id)
}

func (d *channelDays) count(outcome string) {
	switch outcome {
	case dayRetained:
		d.stats.Retained++
	case dayRepaired:
		d.stats.Repaired++
	case dayRemoved:
		d.stats.Removed++
	default:
		d.stats.Skipped++
	}
	if d.im.Observe != nil {
		d.im.Observe(d.guildID, outcome)
	}
}

func textHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// documentDay is the day of a channel-day document, live or imported.
func documentDay(channelID, id string) (time.Time, bool) {
	rest, ok := strings.CutPrefix(id, "discord:"+channelID+":")
	day, err := time.Parse(time.DateOnly, strings.TrimSuffix(rest, ":history"))
	return day, ok && err == nil
}

// ChannelDocuments lists up to documentsPage documents of a channel, from
// offset, newest first.
func (h *Hindsight) ChannelDocuments(ctx context.Context, guildID, channelID string, offset int) ([]StoredDocument, error) {
	if err := h.ensureBank(ctx, guildID); err != nil {
		return nil, err
	}
	// In order of creation, so a write during the listing hides none.
	q := url.Values{
		"tags": {ChannelTag(channelID)}, "tags_match": {"any_strict"}, "time_field": {"created_at"},
		"limit": {strconv.Itoa(documentsPage)}, "offset": {strconv.Itoa(offset)},
	}
	var out struct {
		Items []StoredDocument `json:"items"`
	}
	err := h.call(ctx, http.MethodGet, "/v1/default/banks/"+BankID(guildID)+"/documents?"+q.Encode(), nil, &out)
	return out.Items, err
}

// DocumentText is a document's text: empty when the bank holds no such
// document or keeps no text.
func (h *Hindsight) DocumentText(ctx context.Context, guildID, documentID string) (string, error) {
	var out struct {
		Text string `json:"original_text"`
	}
	err := h.document(ctx, http.MethodGet, guildID, documentID, &out)
	return out.Text, err
}

// DeleteDocument deletes a document and the memories from it.
func (h *Hindsight) DeleteDocument(ctx context.Context, guildID, documentID string) error {
	return h.document(ctx, http.MethodDelete, guildID, documentID, nil)
}

// document calls one document. A document that does not exist is no error.
func (h *Hindsight) document(ctx context.Context, method, guildID, documentID string, out any) error {
	if err := h.ensureBank(ctx, guildID); err != nil {
		return err
	}
	err := h.call(ctx, method, "/v1/default/banks/"+BankID(guildID)+"/documents/"+url.PathEscape(documentID), nil, out)
	var se *StatusError
	if errors.As(err, &se) && se.Status == http.StatusNotFound {
		return nil
	}
	return err
}
