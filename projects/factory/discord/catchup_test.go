package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
)

type catchUpSource struct {
	mu       sync.Mutex
	channels []Channel
	threads  []Channel
	messages map[string][]HistoryMessage
	reads    []string
}

func (f *catchUpSource) GuildChannels(context.Context, string) ([]Channel, error) {
	return f.channels, nil
}

func (f *catchUpSource) ActiveThreads(context.Context, string) ([]Channel, error) {
	return f.threads, nil
}

func (f *catchUpSource) MessagesAfter(_ context.Context, id, _ string) ([]HistoryMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, id)
	return f.messages[id], nil
}

// at is a snowflake sent at t, with n in its low bits.
func at(t time.Time, n int) string {
	id, _ := strconv.ParseUint(Snowflake(t), 10, 64)
	return strconv.FormatUint(id+uint64(n), 10)
}

// The catch-up answers Joe's unanswered tags in the window once, and
// nothing else: answered, old, untagged or other people's messages, and
// channels with no recent message.
func TestCatchUpAnswersJoesUnansweredTagsOnce(t *testing.T) {
	agent := &fakeAgent{answer: "ok"}
	b, _, _ := newBridge(agent)
	b.Config.Operator.UserID = "u1"
	b.Config.UserLimit = Limit{}
	now := b.now()
	joe := User{ID: "u1", Username: "joe"}
	msg := func(id string, author User, content string, mentions ...User) HistoryMessage {
		return HistoryMessage{Message: Message{ID: id, ChannelID: channel, Author: author, Content: content, Mentions: mentions}}
	}
	tag := "<@" + bot + "> "
	answered := msg(at(now.Add(-10*time.Minute), 1), joe, tag+"answered", User{ID: bot})
	reply := msg(at(now.Add(-9*time.Minute), 2), User{ID: bot, Bot: true}, "")
	reply.Reference = &Reference{MessageID: answered.ID}
	missed := msg(at(now.Add(-3*time.Minute), 3), joe, tag+"missed", User{ID: bot})
	threaded := msg(at(now.Add(-2*time.Minute), 4), joe, tag+"has a thread", User{ID: bot})
	threaded.Thread = &Channel{ID: "999"}
	reacted := msg(at(now.Add(-2*time.Minute), 8), joe, tag+"react to this", User{ID: bot})
	reacted.Reactions = []Reaction{{Me: true}}
	src := &catchUpSource{
		channels: []Channel{
			{ID: channel, Type: 0, LastMessageID: missed.ID},
			{ID: "quiet", Type: 0, LastMessageID: at(now.Add(-2*time.Hour), 0)},
			{ID: "voice", Type: 2, LastMessageID: missed.ID},
		},
		messages: map[string][]HistoryMessage{channel: {
			missed, threaded, reacted, reply, answered, // Any order.
			msg(at(now.Add(-20*time.Minute), 5), joe, tag+"too old", User{ID: bot}),
			msg(at(now.Add(-1*time.Minute), 6), User{ID: "u2"}, tag+"not joe", User{ID: bot}),
			msg(at(now.Add(-1*time.Minute), 7), joe, "no tag"),
		}},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if n := b.CatchUp(ctx, src, 15*time.Minute); n != 1 {
		t.Fatalf("catch-up turns = %d, want 1", n)
	}
	if got := waitTurns(agent, 1); got != 1 {
		t.Fatalf("turns = %d", got)
	}
	// A second pass and the gateway's own copy start nothing.
	if n := b.CatchUp(ctx, src, 15*time.Minute); n != 0 {
		t.Errorf("second catch-up turns = %d, want 0", n)
	}
	live := missed.Message
	live.GuildID = guild
	b.Handle(ctx, live)
	cancel()
	b.Wait()
	if len(agent.prompts) != 1 {
		t.Errorf("turns = %d, want 1", len(agent.prompts))
	}
	for _, id := range src.reads {
		if id != channel {
			t.Errorf("read channel %s, which has no recent message or is not text", id)
		}
	}
}

// The catch-up leaves out the operator's channels and their threads: a turn
// there would put the exchange in the server's shared memory.
func TestCatchUpLeavesOutTheOperatorChannels(t *testing.T) {
	b, _, _ := newBridge(&fakeAgent{answer: "ok"})
	b.Config.Operator = Operator{Guild: guild, Channels: []string{opChannel}, UserID: joe}
	recent := at(b.now().Add(-time.Minute), 1)
	src := &catchUpSource{
		channels: []Channel{{ID: opChannel, LastMessageID: recent}},
		threads:  []Channel{{ID: opThread, Type: 11, ParentID: opChannel, LastMessageID: recent}},
	}
	if n := b.CatchUp(context.Background(), src, 15*time.Minute); n != 0 || len(src.reads) != 0 {
		t.Errorf("turns = %d, reads = %v", n, src.reads)
	}
}

// Without Joe's user ID the catch-up reads nothing.
func TestCatchUpNeedsJoesID(t *testing.T) {
	b, _, _ := newBridge(&fakeAgent{})
	src := &catchUpSource{channels: []Channel{{ID: channel, LastMessageID: at(b.now(), 0)}}}
	if n := b.CatchUp(context.Background(), src, 15*time.Minute); n != 0 || len(src.reads) != 0 {
		t.Errorf("turns = %d, reads = %v", n, src.reads)
	}
}

// After a restart, Joe's tag sent while Bosun's notice says gloves off was
// on is not a normal turn (HOME-938). A "Gloves back on" notice ends that.
func TestCatchUpLeavesGlovesOffTagsUnanswered(t *testing.T) {
	for name, tc := range map[string]struct {
		glovesOn bool
		want     int
	}{"gloves off": {false, 0}, "gloves back on": {true, 1}} {
		t.Run(name, func(t *testing.T) {
			agent := &fakeAgent{answer: "ok"}
			b, _, _ := newBridge(agent)
			b.Config.Operator.UserID = "u1"
			b.Config.UserLimit = Limit{}
			b.Config.Unsafe = UnsafeConfig{Agent: unsafeRef, Duration: 30 * time.Minute, MaxDuration: 4 * time.Hour}
			now := b.now()
			bosun := func(id, text string) HistoryMessage {
				h := HistoryMessage{Message: Message{ID: id, ChannelID: channel, Author: User{ID: bot, Bot: true}}}
				h.Components = []Component{{Type: componentText, Content: text}}
				return h
			}
			// The notice is older than the catch-up window.
			notice := bosun(at(now.Add(-20*time.Minute), 1), fmt.Sprintf("🥊 Gloves off until <t:%d:R>: plain chat, no tools and no memory.", now.Add(10*time.Minute).Unix()))
			b.History = &channelHistory{msgs: []HistoryMessage{notice}}
			var after []HistoryMessage
			if tc.glovesOn {
				after = append(after, bosun(at(now.Add(-5*time.Minute), 2), ReplyGlovesOn))
			}
			joe := User{ID: "u1", Username: "joe"}
			tag := HistoryMessage{Message: Message{
				ID: at(now.Add(-3*time.Minute), 3), ChannelID: channel, Author: joe,
				Content: "<@" + bot + "> a joke", Mentions: []User{{ID: bot}},
			}}
			after = append(after, tag)
			src := &catchUpSource{
				channels: []Channel{{ID: channel, Type: 0, LastMessageID: tag.ID}},
				messages: map[string][]HistoryMessage{channel: after},
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if n := b.CatchUp(ctx, src, 15*time.Minute); n != tc.want {
				t.Errorf("catch-up turns = %d, want %d", n, tc.want)
			}
			cancel()
			b.Wait()
		})
	}
}

var unsafeRef = kagent.AgentRef{Namespace: "discord-unsafe", Name: "unsafe"}

// When the page before the window cannot be read, the channel gets no
// catch-up turn: a tag could be a gloves-off one (HOME-938).
func TestCatchUpFailsClosedWithoutTheEarlierPage(t *testing.T) {
	agent := &fakeAgent{answer: "ok"}
	b, _, _ := newBridge(agent)
	b.Config.Operator.UserID = "u1"
	b.Config.UserLimit = Limit{}
	b.Config.Unsafe = UnsafeConfig{Agent: unsafeRef, Duration: 30 * time.Minute, MaxDuration: 4 * time.Hour}
	b.History = &channelHistory{err: errors.New("discord down")}
	now := b.now()
	tag := HistoryMessage{Message: Message{
		ID: at(now.Add(-3*time.Minute), 3), ChannelID: channel,
		Author: User{ID: "u1", Username: "joe"}, Content: "<@" + bot + "> hi", Mentions: []User{{ID: bot}},
	}}
	src := &catchUpSource{
		channels: []Channel{{ID: channel, Type: 0, LastMessageID: tag.ID}},
		messages: map[string][]HistoryMessage{channel: {tag}},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if n := b.CatchUp(ctx, src, 15*time.Minute); n != 0 {
		t.Errorf("catch-up turns = %d, want 0", n)
	}
	cancel()
	b.Wait()
}

type pagedCatchUpSource struct {
	catchUpSource
	pages map[string][]HistoryMessage
}

func (f *pagedCatchUpSource) MessagesAfter(_ context.Context, id, after string) ([]HistoryMessage, error) {
	f.reads = append(f.reads, id)
	page, ok := f.pages[after]
	if !ok {
		return nil, fmt.Errorf("unexpected cursor %s", after)
	}
	return page, nil
}

func TestCatchUpSkipsTagWithReplyOnFourthPage(t *testing.T) {
	b, _, _ := newBridge(&fakeAgent{answer: "ok"})
	b.Config.Operator.UserID = "u1"
	now := b.now()
	messages := make([]HistoryMessage, 301)
	for i := range messages {
		messages[i].ID = at(now.Add(-time.Minute), i)
	}
	tag := &messages[0]
	tag.Author = User{ID: "u1"}
	tag.Content = "<@" + bot + "> hi"
	tag.Mentions = []User{{ID: bot}}
	reply := &messages[300]
	reply.Author = User{ID: bot, Bot: true}
	reply.Reference = &Reference{MessageID: tag.ID}

	src := &pagedCatchUpSource{
		catchUpSource: catchUpSource{channels: []Channel{{ID: channel, LastMessageID: reply.ID}}},
		pages: map[string][]HistoryMessage{
			Snowflake(now.Add(-CatchUpWindow)): messages[:100],
			messages[99].ID:                    messages[100:200],
			messages[199].ID:                   messages[200:300],
			messages[299].ID:                   messages[300:],
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	if n := b.CatchUp(ctx, src, CatchUpWindow); n != 0 || len(src.reads) != 3 {
		t.Errorf("queued %d turns in %d reads, want 0 turns in 3 reads", n, len(src.reads))
	}
	cancel()
	b.Wait()
}

// A live message that a dead bridge never finished does not answer its
// tag: catch-up deletes it and answers the tag again.
func TestCatchUpAnswersATagWithAnUnfinishedLiveMessage(t *testing.T) {
	agent := &fakeAgent{answer: "ok"}
	b, _, _ := newBridge(agent)
	rep := &liveReplies{}
	b.Replies = rep
	b.Config.Operator.UserID = "u1"
	b.Config.UserLimit = Limit{}
	now := b.now()
	joe := User{ID: "u1", Username: "joe"}
	tagged := HistoryMessage{Message: Message{ID: at(now.Add(-3*time.Minute), 1), ChannelID: channel, Author: joe, Content: "<@" + bot + "> long one", Mentions: []User{{ID: bot}}}}
	partial := HistoryMessage{Message: Message{ID: at(now.Add(-2*time.Minute), 2), ChannelID: channel, Author: User{ID: bot, Bot: true}, Content: "Half an answer\n\n" + liveMarker}}
	partial.Reference = &Reference{MessageID: tagged.ID}
	src := &catchUpSource{
		channels: []Channel{{ID: channel, Type: 0, LastMessageID: partial.ID}},
		messages: map[string][]HistoryMessage{channel: {tagged, partial}},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if n := b.CatchUp(ctx, src, 15*time.Minute); n != 1 {
		t.Fatalf("catch-up turns = %d, want 1", n)
	}
	if got := waitTurns(agent, 1); got != 1 {
		t.Fatalf("turns = %d", got)
	}
	cancel()
	b.Wait()
	rep.mu.Lock()
	defer rep.mu.Unlock()
	if len(rep.deletes) != 1 || rep.deletes[0] != partial.ID {
		t.Errorf("deletes %v, want the unfinished live message", rep.deletes)
	}
}

// A live message newer than this bridge belongs to a turn running now:
// catch-up keeps it and counts its tag as answered.
func TestCatchUpKeepsARunningTurnsLiveMessage(t *testing.T) {
	agent := &fakeAgent{answer: "ok"}
	b, _, _ := newBridge(agent)
	rep := &liveReplies{}
	b.Replies = rep
	b.Config.Operator.UserID = "u1"
	b.Config.UserLimit = Limit{}
	b.Now = time.Now
	now := b.now()
	joe := User{ID: "u1", Username: "joe"}
	tagged := HistoryMessage{Message: Message{ID: at(now.Add(-time.Second), 1), ChannelID: channel, Author: joe, Content: "<@" + bot + "> new one", Mentions: []User{{ID: bot}}}}
	running := HistoryMessage{Message: Message{ID: at(now, 2), ChannelID: channel, Author: User{ID: bot, Bot: true}, Content: "Half\n\n" + liveMarker}}
	running.Reference = &Reference{MessageID: tagged.ID}
	src := &catchUpSource{
		channels: []Channel{{ID: channel, Type: 0, LastMessageID: running.ID}},
		messages: map[string][]HistoryMessage{channel: {tagged, running}},
	}
	if n := b.CatchUp(context.Background(), src, 15*time.Minute); n != 0 {
		t.Fatalf("catch-up turns = %d, want 0", n)
	}
	if len(rep.deletes) != 0 {
		t.Errorf("deletes %v, want none", rep.deletes)
	}
}

// A message as Discord's REST API sends it keeps its files in a catch-up turn.
func TestCatchUpKeepsTheAttachments(t *testing.T) {
	b, _, _ := newBridge(&fakeAgent{})
	a, sent := scriptedOpenRouter(t, nil, says("done"))
	b.Agent, b.Config.OpenRouter = a, &OpenRouterConfig{}
	b.Config.Operator.UserID = "u1"
	cdn := textCDN(map[string]cdnFile{"notes.txt": {contentType: "text/plain", body: []byte("heron notes")}})
	cdn.files["media.discordapp.net/attachments/1/2/cat.jpg"] = cdnFile{contentType: "image/jpeg", body: []byte("cat")}
	b.Images = &ImageFetcher{HTTP: cdn.client(t)}

	id := at(b.now().Add(-time.Minute), 1)
	var page []HistoryMessage
	if err := json.Unmarshal([]byte(`[{
		"id": "`+id+`", "channel_id": "`+channel+`", "type": 0, "content": "<@`+bot+`> what is this?",
		"author": {"id": "u1", "username": "joe"}, "mentions": [{"id": "`+bot+`", "username": "bosun"}],
		"attachments": [
			{"id": "11", "filename": "cat.jpg", "content_type": "image/jpeg", "size": 3, "width": 10, "height": 10,
				"url": "https://cdn.discordapp.com/attachments/1/2/cat.jpg?ex=a", "proxy_url": "https://media.discordapp.net/attachments/1/2/cat.jpg?ex=a"},
			{"id": "12", "filename": "notes.txt", "content_type": "text/plain", "size": 11,
				"url": "https://cdn.discordapp.com/attachments/1/2/notes.txt?ex=a", "proxy_url": "https://media.discordapp.net/attachments/1/2/notes.txt?ex=a"}],
		"components": [], "embeds": [], "edited_timestamp": null}]`), &page); err != nil {
		t.Fatal(err)
	}
	src := &catchUpSource{
		channels: []Channel{{ID: channel, Type: 0, LastMessageID: id}},
		messages: map[string][]HistoryMessage{channel: page},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if n := b.CatchUp(ctx, src, CatchUpWindow); n != 1 {
		t.Fatalf("catch-up turns = %d, want 1", n)
	}
	if !b.Drain(10 * time.Second) {
		t.Fatal("the turn did not end")
	}
	cancel()
	b.Wait()
	if len(*sent) != 1 {
		t.Fatalf("%d model calls, want 1", len(*sent))
	}
	parts := promptParts(t, (*sent)[0])
	if len(parts) != 2 || parts[1].ImageURL == nil || parts[1].ImageURL.URL != "data:image/jpeg;base64,Y2F0" {
		t.Fatalf("parts = %+v", parts)
	}
	if want := `[{"filename":"notes.txt","content":"heron notes","truncated":false}]`; !strings.Contains(parts[0].Text, want) {
		t.Errorf("prompt has no %s: %s", want, parts[0].Text)
	}
}
