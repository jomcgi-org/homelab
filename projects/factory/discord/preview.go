package discord

import (
	"context"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Editor changes and deletes the bot's own messages. A Replier that is one
// shows a server agent's answer while it is written (HOME-909, Joe
// 2026-12-02): the live message.
type Editor interface {
	Edit(ctx context.Context, channelID, messageID string, reply Reply) error
	Delete(ctx context.Context, channelID, messageID string) error
}

// Live message timing. The first post waits for previewDelay of text, so a
// short answer posts once; later edits come at most once per previewEvery,
// under Discord's limit of five edits per five seconds in a channel.
const (
	previewDelay = time.Second
	previewEvery = time.Second
)

// liveMarker ends each version of a live message; the finished reply has
// none. A bridge that dies mid-turn leaves the marker, so restart catch-up
// knows the message was never answered (IsLiveReply).
const liveMarker = "-# writing…"

// processStart is when this bridge started. Restart catch-up deletes only
// unfinished live messages from before it: a newer one is a turn running
// now.
var processStart = time.Now()

// liveVersion is one version of a live message: text clipped so that the
// marker, and the gloves-off footer for a non-zero end, always fit.
func liveVersion(text string, end time.Time) string {
	room := maxReplyChars - utf8.RuneCountInString(liveMarker) - 2
	if !end.IsZero() {
		room -= utf8.RuneCountInString(unsafeFooter(end)) + 2
	}
	if runes := []rune(text); len(runes) > room {
		text = string(runes[:room-1]) + "…"
	}
	return withFooter(text+"\n\n"+liveMarker, end)
}

// IsLiveReply reports whether text is an unfinished live message.
func IsLiveReply(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == liveMarker {
			return true
		}
	}
	return false
}

type progressKey struct{}

// withProgress makes a streaming agent call fn with the turn's text so far
// each time it grows.
func withProgress(ctx context.Context, fn func(string)) context.Context {
	return context.WithValue(ctx, progressKey{}, fn)
}

func progressOf(ctx context.Context) func(string) {
	fn, _ := ctx.Value(progressKey{}).(func(string))
	return fn
}

type typingKey struct{}

// stopTyping ends the channel worker's typing indicator for this turn.
func stopTyping(ctx context.Context) {
	if stop, ok := ctx.Value(typingKey{}).(func()); ok {
		stop()
	}
}

// svgStart is an <svg tag being written at the end of a partial answer.
var svgStart = regexp.MustCompile(`(?i)<(?:s|sv|svg(?:\s[^>]*)?>?)?\s*$`)

// PreviewText is the part of a partial answer that the live message shows.
// A block the bridge acts on or draws (actions, polls, diagrams) never
// shows: the final answer does what it says. An SVG never shows. An unclosed
// fenced block, or a fence still being written, waits until it closes.
func PreviewText(answer string) string {
	answer = dropSVGMarks(markSVGs(answer))
	for _, block := range []*regexp.Regexp{actionBlock, pollBlock, visualBlock} {
		answer = block.ReplaceAllString(answer, "")
	}
	answer = dropWrapped(answer)
	if strings.Count(answer, "```")%2 == 1 {
		answer = answer[:strings.LastIndex(answer, "```")]
	}
	if trimmed := strings.TrimRight(answer, "`"); len(answer)-len(trimmed) < 3 {
		// One or two backticks at the end can be a fence being written.
		answer = trimmed
	}
	answer = svgStart.ReplaceAllString(answer, "")
	return strings.TrimSpace(answer)
}

// livePreview posts a reply to m when its text first shows, and edits it
// as the text grows. finish stops it and returns the message's ID for the
// final answer. A failed post or edit ends the preview: the final delivery
// still posts the whole answer.
type livePreview struct {
	ctx     context.Context
	editor  Editor
	actor   Actor
	log     *slog.Logger
	channel string
	replyTo string
	// footer is a gloves-off window's end: every version carries the
	// gloves-off footer, as its final reply does (HOME-938).
	footer       time.Time
	delay, every time.Duration
	now          func() time.Time

	mu      sync.Mutex
	latest  string
	firstAt time.Time
	wake    chan struct{}
	stop    chan struct{}
	done    chan struct{}
	// id is the posted message; edits counts its edits.
	id    string
	shown string
	edits int
}

// newPreview returns nil when the Replier cannot post, edit and delete.
func (b *Bridge) newPreview(ctx context.Context, m Message, footer time.Time) *livePreview {
	actor, ok := b.Replies.(Actor)
	editor, ok2 := b.Replies.(Editor)
	if !ok || !ok2 {
		return nil
	}
	p := &livePreview{
		ctx: ctx, editor: editor, actor: actor, log: b.Log, channel: m.ChannelID, replyTo: m.ID,
		footer: footer, delay: previewDelay, every: previewEvery, now: time.Now,
		wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{}),
	}
	if b.previewTiming != nil {
		p.delay, p.every = b.previewTiming()
	}
	go p.run()
	return p
}

// update takes the answer so far. It never blocks the stream.
func (p *livePreview) update(answer string) {
	text := PreviewText(answer)
	p.mu.Lock()
	p.latest = text
	if text != "" && p.firstAt.IsZero() {
		p.firstAt = p.now()
	}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *livePreview) run() {
	defer close(p.done)
	var last time.Time
	for {
		select {
		case <-p.stop:
			return
		case <-p.ctx.Done():
			return
		case <-p.wake:
		}
		p.mu.Lock()
		due := p.firstAt.Add(p.delay)
		if p.id != "" {
			due = last.Add(p.every)
		}
		first := p.firstAt
		p.mu.Unlock()
		if first.IsZero() {
			continue
		}
		if wait := due.Sub(p.now()); wait > 0 {
			t := time.NewTimer(wait)
			select {
			case <-p.stop:
				t.Stop()
				return
			case <-p.ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
		}
		p.mu.Lock()
		text, id, shown := p.latest, p.id, p.shown
		p.mu.Unlock()
		if text == "" || text == shown {
			continue
		}
		reply := NewReply(liveVersion(text, p.footer), p.replyTo)
		if id == "" {
			// The typing indicator stops once text shows.
			stopTyping(p.ctx)
			posted, err := p.actor.Post(p.ctx, p.channel, reply)
			if err != nil || posted == "" {
				p.log.WarnContext(p.ctx, "live message not posted", "channel", p.channel, "error", err)
				return
			}
			p.mu.Lock()
			p.id, p.shown = posted, text
			p.mu.Unlock()
		} else {
			if err := p.editor.Edit(p.ctx, p.channel, id, reply); err != nil {
				p.log.WarnContext(p.ctx, "live message not edited", "channel", p.channel, "error", err)
				return
			}
			p.mu.Lock()
			p.shown = text
			p.edits++
			p.mu.Unlock()
		}
		last = p.now()
		// Text that came during the call waits for the next turn of the loop.
		p.mu.Lock()
		pending := p.latest != p.shown
		p.mu.Unlock()
		if pending {
			select {
			case p.wake <- struct{}{}:
			default:
			}
		}
	}
}

// finish stops the preview and returns the posted message's ID, or "".
func (p *livePreview) finish() (id string, edits int) {
	if p == nil {
		return "", 0
	}
	select {
	case <-p.stop:
	default:
		close(p.stop)
	}
	<-p.done
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.id, p.edits
}

// dropLive deletes a live message that the final answer does not reuse.
// Its own deadline lets a cancelled turn clean up too.
func (b *Bridge) dropLive(l *slog.Logger, channelID, id string) {
	if id == "" {
		return
	}
	editor, ok := b.Replies.(Editor)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := editor.Delete(ctx, channelID, id); err != nil {
		l.WarnContext(ctx, "live message not deleted", "channel", channelID, "message", id, "error", err)
	}
}
