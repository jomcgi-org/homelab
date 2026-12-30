package discord

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
)

func TestParseModeCommand(t *testing.T) {
	off := func(d time.Duration) modeCommand { return modeCommand{Kind: cmdOff, For: d} }
	on := modeCommand{Kind: cmdOn}
	none := modeCommand{}
	for text, want := range map[string]modeCommand{
		"take your gloves off":                  off(0),
		"Bosun take your gloves off":            off(0),
		"gloves off":                            off(0),
		"GLOVES OFF!!!":                         off(0),
		"gloves off pls":                        off(0),
		"take off the gloves":                   off(0),
		"🥊 off":                                 off(0),
		"off with the gloves... 🥊":              none, // "with" is not a command word
		"gloves off for an hour":                off(time.Hour),
		"take your gloves off for 1h":           off(time.Hour),
		"gloves off 90 min":                     off(90 * time.Minute),
		"gloves off for half an hour":           off(30 * time.Minute),
		"gloves off for two hours please":       off(2 * time.Hour),
		"gloves off 1.5h":                       off(90 * time.Minute),
		"ok bosun, time to take the gloves off": off(0),
		"is it gloves off?":                     none, // A question.
		"is it time to take the gloves off":     none,
		"gloves on":                             on,
		"Bosun gloves on":                       on,
		"gloves back on":                        on,
		"put your gloves back on now":           on,
		"🥊 on":                                  on,
		"":                                      none,
		"gloves":                                none,
		"gloves on and off":                     none,
		"should I wear gloves on my bike ride?": none,
		"what are boxing gloves made of":        none,
		"take your gloves off 3":                none,
		"unsafe mode":                           none,
		"please take your gloves off take your gloves off take your gloves off": none, // 13 words
		"do you think the gloves are off between those two":                     none,
	} {
		if got := parseModeCommand(text); got != want {
			t.Errorf("parseModeCommand(%q) = %+v, want %+v", text, got, want)
		}
	}
}

func TestGlovesOffWindowUsesTheDefaultAndCapsJoesTime(t *testing.T) {
	u := UnsafeConfig{Duration: 30 * time.Minute, MaxDuration: 4 * time.Hour}
	for asked, want := range map[time.Duration]time.Duration{
		0: 30 * time.Minute, time.Hour: time.Hour, 9 * time.Hour: 4 * time.Hour, time.Second: time.Minute,
	} {
		if got := u.windowFor(asked); got != want {
			t.Errorf("windowFor(%v) = %v, want %v", asked, got, want)
		}
	}
}

// unsafeBridge is an ingest bridge where Joe is the operator, the server
// answers from a normal server agent and unsafe mode lasts 30 minutes.
func unsafeBridge(t *testing.T) (b *Bridge, normal, unsafe *fakeSessionAgent, mem *ingestMemory, rep *fakeReplies, clock *testClock) {
	t.Helper()
	b, mem, rep = ingestBridge(&fakeAgent{answer: "bosun"})
	b.Config.UserLimit.Count = 50
	b.Config.Operator.UserID = joe
	b.Config.Unsafe = UnsafeConfig{Agent: kagent.AgentRef{Namespace: "discord-unsafe", Name: "unsafe"}, Duration: 30 * time.Minute, MaxDuration: 4 * time.Hour}
	normal, unsafe = &fakeSessionAgent{}, &fakeSessionAgent{}
	b.Servers = map[string]SessionAgent{guild: normal}
	b.Unsafe = unsafe
	clock = &testClock{t: time.Date(2026, 11, 17, 12, 5, 0, 0, time.UTC)}
	b.Now = clock.now
	return b, normal, unsafe, mem, rep, clock
}

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func byJoe(m Message) Message {
	m.Author = User{ID: joe, Username: "joe"}
	m.Timestamp = time.Date(2026, 11, 17, 12, 4, 0, 0, time.UTC)
	return m
}

func (f *fakeReplies) files(n int) []File {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sent[n].Files
}

func (f *fakeReplies) texts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.sent {
		var parts []string
		for _, c := range r.Components {
			if c.Content != "" {
				parts = append(parts, c.Content)
			}
		}
		out = append(out, strings.Join(parts, "\n"))
	}
	return out
}

// Joe's command turns a channel to the unsafe agent until "safe mode". Its
// turns recall and see the channel like a normal turn (Joe, 2026-11-29),
// but its turns and replies never reach the normal agent, Hindsight or the
// ingest buffer, and every unsafe reply has the footer.
func TestUnsafeModeTurnsStayInTheirOwnSilo(t *testing.T) {
	b, normal, unsafe, mem, rep, _ := unsafeBridge(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	b.Handle(ctx, byJoe(tagged("1", "take your gloves off")))
	waitFor(t, func() bool { return len(rep.texts()) == 1 })
	if got := rep.texts()[0]; !strings.HasPrefix(got, "🥊 Gloves off until <t:") || len(rep.files(0)) != 1 || rep.files(0)[0].Name != "gloves-off.gif" {
		t.Fatalf("command reply = %q with %d files", got, len(rep.files(0)))
	}
	b.Handle(ctx, byJoe(tagged("2", "the spicy joke")))
	waitFor(t, func() bool { return unsafe.count() == 1 && len(rep.texts()) == 2 })
	b.Handle(ctx, byJoe(tagged("3", "gloves back on")))
	waitFor(t, func() bool { return len(rep.texts()) == 3 })
	b.Handle(ctx, byJoe(tagged("4", "a normal question")))
	waitFor(t, func() bool { return normal.count() == 1 && len(rep.texts()) == 4 })
	cancel()
	b.Wait()

	texts := rep.texts()
	end := time.Date(2026, 11, 17, 12, 35, 0, 0, time.UTC).Unix()
	if want := "noted\n\n" + unsafeFooter(time.Unix(end, 0)); texts[1] != want {
		t.Errorf("unsafe reply = %q, want %q", texts[1], want)
	}
	if texts[2] != ReplyGlovesOn || rep.files(2)[0].Name != "gloves-on.gif" || IsUnsafeReply(texts[3]) {
		t.Errorf("replies after safe mode = %q", texts[2:])
	}
	unsafe.mu.Lock()
	key, prompt := unsafe.keys[0], unsafe.prompts[0]
	unsafe.mu.Unlock()
	start := time.Date(2026, 11, 17, 12, 5, 0, 0, time.UTC).UnixNano()
	if key != channel+"-"+strconv.FormatInt(start, 10) || !strings.Contains(prompt, "the spicy joke") ||
		!strings.Contains(prompt, `"memories"`) || !strings.Contains(prompt, "channel_messages_since_your_last_turn") {
		t.Errorf("unsafe turn key %q prompt %q", key, prompt)
	}
	normal.mu.Lock()
	normalPrompt := normal.prompts[0]
	normal.mu.Unlock()
	if strings.Contains(normalPrompt, "spicy") {
		t.Errorf("the normal agent saw the unsafe turn: %s", normalPrompt)
	}
	mem.mu.Lock()
	if got := strings.Join(mem.order, ","); got != "recall,recall" {
		t.Errorf("memory calls = %v, want a recall for each turn and no retain", mem.order)
	}
	mem.mu.Unlock()
	if err := b.Ingest.Flush(context.Background(), guild, channel); err != nil {
		t.Fatal(err)
	}
	for _, c := range mem.contents() {
		if strings.Contains(c, "spicy") || strings.Contains(c, "noted\n") || IsUnsafeReply(c) {
			t.Errorf("stored an unsafe turn: %q", c)
		}
	}
}

// When the time is up, the bridge posts the gloves-on GIF itself, and
// Joe's tags go to the normal agent again.
func TestGlovesGoBackOnWhenTheTimeIsUp(t *testing.T) {
	b, normal, unsafe, _, rep, clock := unsafeBridge(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.Handle(ctx, byJoe(tagged("1", "gloves off for 1 min")))
	waitFor(t, func() bool { return len(rep.texts()) == 1 })
	clock.add(2 * time.Minute) // Past the window; its real-time timer has not fired.
	b.Handle(ctx, byJoe(tagged("2", "still gloves off?")))
	waitFor(t, func() bool { return normal.count() == 1 })
	b.Handle(ctx, byJoe(tagged("3", "gloves on")))
	waitFor(t, func() bool { return len(rep.texts()) >= 3 })
	cancel()
	b.Wait()
	if unsafe.count() != 0 {
		t.Errorf("unsafe turns = %d after the window ended", unsafe.count())
	}
	if !strings.Contains(strings.Join(rep.texts(), "\n"), ReplyGlovesAlreadyOn) {
		t.Errorf("replies = %q, want %q", rep.texts(), ReplyGlovesAlreadyOn)
	}
}

func TestTheTimerPostsTheGlovesOnGIF(t *testing.T) {
	b, _, _, _, rep, _ := unsafeBridge(t)
	b.Now = time.Now
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.mu.Lock()
	b.windows = map[string]unsafeWindow{channel: {start: time.Now(), end: time.Now().Add(50 * time.Millisecond)}}
	b.expireAt(ctx, channel, b.windows[channel].end)
	b.mu.Unlock()
	waitFor(t, func() bool { return len(rep.texts()) == 1 })
	cancel()
	b.Wait()
	if rep.texts()[0] != ReplyGlovesOn || rep.files(0)[0].Name != "gloves-on.gif" || len(rep.files(0)[0].Data) == 0 {
		t.Errorf("timer post = %q", rep.texts())
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.windows) != 0 {
		t.Errorf("windows = %v after the timer", b.windows)
	}
}

// A timer of an ended or extended window posts nothing.
func TestAnOldTimerPostsNothing(t *testing.T) {
	b, _, _, _, rep, _ := unsafeBridge(t)
	b.Now = time.Now
	ctx, cancel := context.WithCancel(context.Background())
	b.mu.Lock()
	b.windows = map[string]unsafeWindow{channel: {start: time.Now(), end: time.Now().Add(time.Hour)}}
	b.expireAt(ctx, channel, time.Now().Add(20*time.Millisecond))
	b.mu.Unlock()
	time.Sleep(100 * time.Millisecond)
	cancel()
	b.Wait()
	if len(rep.texts()) != 0 {
		t.Errorf("an old timer posted %q", rep.texts())
	}
}

func TestUnsafeModeIsJoesAlone(t *testing.T) {
	b, normal, unsafe, _, rep, _ := unsafeBridge(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.Handle(ctx, tagged("1", "gloves off"))             // ann, not Joe
	b.Handle(ctx, byJoe(human("2", "Bosun gloves off"))) // Joe, untagged
	waitFor(t, func() bool { return normal.count() == 1 && len(rep.texts()) == 1 })
	b.Handle(ctx, tagged("3", "a joke"))
	waitFor(t, func() bool { return normal.count() == 2 })
	cancel()
	b.Wait()
	if unsafe.count() != 0 || IsUnsafeReply(strings.Join(rep.texts(), "\n")) {
		t.Errorf("another user reached unsafe mode: %v", rep.texts())
	}
}

func TestUnsafeModeNotSetUpSaysSo(t *testing.T) {
	b, normal, _, _, rep, _ := unsafeBridge(t)
	b.Config.Unsafe = UnsafeConfig{}
	b.Unsafe = nil
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.Handle(ctx, byJoe(tagged("1", "gloves off")))
	waitFor(t, func() bool { return len(rep.texts()) == 1 })
	b.Handle(ctx, byJoe(tagged("2", "a joke")))
	waitFor(t, func() bool { return normal.count() == 1 })
	cancel()
	b.Wait()
	if got := rep.texts()[0]; got != ReplyGlovesNotSetUp {
		t.Errorf("reply = %q, want %q", got, ReplyGlovesNotSetUp)
	}
}

// A normal turn's channel context leaves out each unsafe reply and the
// message it answers, and so does a reply to an unsafe reply.
// After gloves on, a normal reply to Joe's own gloves-off message does not
// quote it.
func TestAReplyToJoesGlovesOffMessageQuotesNothing(t *testing.T) {
	b, normal, unsafe, _, rep, _ := unsafeBridge(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.Handle(ctx, byJoe(tagged("1", "gloves off")))
	waitFor(t, func() bool { return len(rep.texts()) == 1 })
	b.Handle(ctx, byJoe(tagged("2", "the spicy joke")))
	waitFor(t, func() bool { return unsafe.count() == 1 })
	b.Handle(ctx, byJoe(tagged("3", "gloves on")))
	waitFor(t, func() bool { return len(rep.texts()) == 3 })
	m := byJoe(tagged("4", "explain that"))
	m.Type = 19
	m.Referenced = &Referenced{ID: "2", Author: User{ID: joe}, Content: "the spicy joke"}
	b.Handle(ctx, m)
	waitFor(t, func() bool { return normal.count() == 1 })
	cancel()
	b.Wait()
	normal.mu.Lock()
	defer normal.mu.Unlock()
	if strings.Contains(normal.prompts[0], "spicy") {
		t.Errorf("the normal agent saw Joe's gloves-off message: %s", normal.prompts[0])
	}
}

func TestTheNormalContextDropsUnsafeTurns(t *testing.T) {
	b, normal, _, _, _, _ := unsafeBridge(t)
	unsafeReply := bosunSaid("12", 3)
	unsafeReply.Components = []Component{{Type: componentText, Content: "edgy\n\n" + unsafeFooter(time.Unix(1, 0))}}
	unsafeReply.Reference = &Reference{MessageID: "11"}
	b.History = &channelHistory{msgs: []HistoryMessage{
		said("13", "ann", "after", 4),
		unsafeReply,
		said("11", "joe", "the spicy joke", 2),
		said("10", "ann", "before", 1),
		bosunSaid("9", 0),
	}}
	m := byJoe(tagged("14", "what did ann say?"))
	m.Type = 19
	m.Referenced = &Referenced{ID: "12", Author: User{ID: bot}, Components: unsafeReply.Components}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.Handle(ctx, m)
	waitFor(t, func() bool { return normal.count() == 1 })
	cancel()
	b.Wait()
	normal.mu.Lock()
	defer normal.mu.Unlock()
	p := normal.prompts[0]
	if strings.Contains(p, "spicy") || strings.Contains(p, "edgy") || !strings.Contains(p, "before") || !strings.Contains(p, "after") {
		t.Errorf("normal prompt = %s", p)
	}
}

// The archive keeps neither an unsafe turn nor its reply, live or from a
// backfill page.
func TestTheArchiveSkipsUnsafeTurns(t *testing.T) {
	store := &fakeArchive{}
	a := newTestArchiver(store)
	marks := &fakeMarks{live: map[string]bool{"21": true}}
	a.Unsafe = marks
	reply := func(id, ref string) HistoryMessage {
		h := HistoryMessage{Message: Message{
			ID: id, ChannelID: arcChannel, GuildID: arcGuild, Type: 19,
			Author: User{ID: arcBot, Bot: true}, Reference: &Reference{MessageID: ref},
		}}
		h.Components = []Component{{Type: componentText, Content: "edgy\n\n" + unsafeFooter(time.Unix(1, 0))}}
		return h
	}
	plain := func(id, text string) HistoryMessage {
		return HistoryMessage{Message: Message{
			ID: id, ChannelID: arcChannel, GuildID: arcGuild,
			Author: User{ID: "u1", Username: "ann"}, Content: text,
		}}
	}
	a.Event("MESSAGE_CREATE", archiveEvent(t, plain("21", "live spicy")))
	a.Event("MESSAGE_CREATE", archiveEvent(t, reply("22", "21")))
	a.Event("MESSAGE_CREATE", archiveEvent(t, plain("23", "kept")))
	drain(a)
	a.Page(context.Background(), arcGuild, Channel{ID: arcChannel}, "", []HistoryMessage{reply("32", "31"), plain("33", "kept too")})
	a.Page(context.Background(), arcGuild, Channel{ID: arcChannel}, "32", []HistoryMessage{plain("31", "old spicy")})
	store.mu.Lock()
	defer store.mu.Unlock()
	var ids []string
	for _, r := range store.rows {
		ids = append(ids, r.ID)
	}
	if strings.Join(ids, ",") != "23,33" {
		t.Errorf("archived %v, want 23 and 33", ids)
	}
}

type fakeMarks struct{ live map[string]bool }

func (f *fakeMarks) UnsafeTurn(m Message) bool    { return f.live[m.ID] }
func (f *fakeMarks) UnsafeMessage(id string) bool { return f.live[id] }

func TestThePolicyReadsUnsafe(t *testing.T) {
	base := `{"userLimit":{"count":1,"window":"1h"},"guildLimit":{"count":1,"window":"1h"},"globalLimit":{"count":1,"window":"1h"},"guilds":{"200":{}}`
	c, err := ParsePolicy([]byte(base + `,"unsafe":{"agent":"discord-unsafe/unsafe","duration":"30m","maxDuration":"4h"}}`))
	if err != nil || c.Unsafe.Agent.Name != "unsafe" || c.Unsafe.Duration != 30*time.Minute || c.Unsafe.MaxDuration != 4*time.Hour {
		t.Fatalf("unsafe = %+v, %v", c.Unsafe, err)
	}
	for _, bad := range []string{
		`,"unsafe":{"agent":"unsafe","duration":"30m","maxDuration":"4h"}}`,
		`,"unsafe":{"agent":"a/b","duration":"30m"}}`,
		`,"unsafe":{"agent":"a/b","duration":"1h","maxDuration":"30m"}}`,
		`,"unsafe":{"agent":"a/b","duration":"25h"}}`,
		`,"unsafe":{"agent":"a/b"}}`,
		`,"serverAgents":{"200":"a/b"},"unsafe":{"agent":"a/b","duration":"30m","maxDuration":"4h"}}`,
	} {
		if _, err := ParsePolicy([]byte(base + bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestIsUnsafeReplyNeedsTheFooterAsTheLastLine(t *testing.T) {
	footer := unsafeFooter(time.Unix(1, 0))
	for text, want := range map[string]bool{
		"noted\n\n" + footer:        true,
		"noted\n\n" + footer + "\n": true,
		footer:                      true,
		"look: " + unsafeMarker + " was it\nnormal":  false,
		unsafeMarker + " quoted\nthen a normal line": false,
		"[image: image-1.png]":                       false,
		"":                                           false,
	} {
		if got := IsUnsafeReply(text); got != want {
			t.Errorf("IsUnsafeReply(%q) = %v, want %v", text, got, want)
		}
	}
}

// Discord's text limit can cut an answer before its image, which then follows
// the footer.
func TestACutUnsafeReplyWithAnImageIsStillOne(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{withUnsafeFooter(strings.Repeat("a", maxReplyChars)+imageMark, time.Unix(1, 0)), true},
		{strings.Repeat("a", maxReplyChars) + imageMark, false},
	} {
		raw, err := json.Marshal(WithImages(NewReply(tc.text, "9"), tc.text, []File{{Name: "image-1.png"}}).Layout())
		if err != nil {
			t.Fatal(err)
		}
		var h HistoryMessage
		if err := json.Unmarshal(raw, &h); err != nil {
			t.Fatal(err)
		}
		if got := h.Text(); IsUnsafeReply(got) != tc.want || !strings.HasSuffix(got, "\n[image: image-1.png]") {
			t.Errorf("IsUnsafeReply = %v, want %v: ...%q", !tc.want, tc.want, got[max(len(got)-80, 0):])
		}
	}
}

// glovesAgent is a gloves-off agent with one session per key that answers
// with answer.
type glovesAgent struct {
	fakeOperator
	answer string
}

func (g *glovesAgent) Turn(ctx context.Context, key, id, prompt string, images ...TurnImage) (string, error) {
	_, _ = g.fakeOperator.Turn(ctx, key, id, prompt, images...)
	return g.answer, nil
}

// glovesBridge is unsafeBridge in gloves off, with an Actor, the channel's
// history and a gloves-off agent that answers with answer.
func glovesBridge(t *testing.T, answer string) (*Bridge, *fakeSessionAgent, *glovesAgent, *ingestMemory, *offerReplies) {
	t.Helper()
	b, normal, _, mem, _, _ := unsafeBridge(t)
	g := &glovesAgent{answer: answer}
	b.Unsafe = g
	rep := &offerReplies{}
	b.Replies = rep
	b.SessionPlaces = &SessionPlaces{}
	b.History = &channelHistory{msgs: []HistoryMessage{said("9", "ann", "the heron is on the roof", 1), bosunSaid("8", 0)}}
	return b, normal, g, mem, rep
}

// A gloves-off turn gets the normal turn's prompt: the channel since
// Bosun's last message, the reply it answers, recall and research results.
// Its session is recorded for the notes tools, and the research results
// stay for the next normal turn.
func TestAGlovesOffTurnGetsTheNormalPromptAndSessionPlace(t *testing.T) {
	b, normal, g, mem, rep := glovesBridge(t, "sure")
	b.mu.Lock()
	b.addResult(channel, ExploreResult{Repo: "a/b", Answer: "the parser is in actions.go"})
	b.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.Handle(ctx, byJoe(tagged("1", "gloves off")))
	waitFor(t, func() bool { return len(rep.texts()) == 1 })
	m := byJoe(tagged("10", "what did ann see?"))
	m.Type = 19
	m.Referenced = &Referenced{ID: "9", Author: User{ID: "id-ann", Username: "ann"}, Content: "the heron is on the roof"}
	b.Handle(ctx, m)
	waitFor(t, func() bool { return len(rep.texts()) == 2 })
	g.mu.Lock()
	prompt, ctxID := g.prompts[0], g.contexts[0]
	g.mu.Unlock()
	for _, want := range []string{"channel_messages_since_your_last_turn", "reply_to", `"memories"`, "the parser is in actions.go", "the heron is on the roof"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("gloves-off prompt has no %s: %s", want, prompt)
		}
	}
	if !strings.HasPrefix(prompt, SeedNote) {
		t.Errorf("a new gloves-off session gets no seed note: %s", prompt)
	}
	if place, ok := b.SessionPlaces.Lookup(ctxID); !ok || place.Server != guild || place.Channel != channel {
		t.Errorf("session place = %+v, %v", place, ok)
	}
	mem.mu.Lock()
	if got := strings.Join(mem.order, ","); got != "recall" {
		t.Errorf("memory calls = %s, want one recall", got)
	}
	mem.mu.Unlock()
	b.Handle(ctx, byJoe(tagged("11", "gloves on")))
	waitFor(t, func() bool { return len(rep.texts()) == 3 })
	b.Handle(ctx, byJoe(tagged("12", "and the research?")))
	waitFor(t, func() bool { return normal.count() == 1 })
	cancel()
	b.Wait()
	normal.mu.Lock()
	defer normal.mu.Unlock()
	if !strings.Contains(normal.prompts[0], "the parser is in actions.go") {
		t.Errorf("the gloves-off turn took the normal turn's research results: %s", normal.prompts[0])
	}
}

// A gloves-off answer does its actions, but every message it posts carries
// the footer, an explore block is ignored, and "remember" stores nothing.
func TestAGlovesOffTurnActsButStaysOneWay(t *testing.T) {
	answer := "the spicy answer\n```react\n{\"emoji\": [\"🔥\"]}\n```\n" + exploreNew
	b, _, _, mem, rep := glovesBridge(t, answer)
	b.Config.Explore = ExploreConfig{
		Agent: explorerRef, Limit: Limit{Count: 2, Window: time.Hour}, Concurrency: 1,
		Timeout: time.Minute, MaxSessions: 4, TTL: time.Hour, MaxRepoKB: 1 << 20,
	}
	explorer := &fakeOperator{}
	b.Explorer = &Explorer{Agent: explorer, Sessions: &exploreSessions{}, Ref: explorerRef}
	b.Repos = fakeRepos{"jomcgi-org/homelab": {FullName: "jomcgi-org/homelab", DefaultBranch: "main", SizeKB: 1}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.Handle(ctx, byJoe(tagged("1", "gloves off")))
	waitFor(t, func() bool { return len(rep.texts()) == 1 })
	b.Handle(ctx, byJoe(tagged("2", "remember that the spicy joke is mine")))
	waitFor(t, func() bool { return len(rep.texts()) == 2 })
	cancel()
	b.Wait()
	texts := rep.texts()
	if !IsUnsafeReply(texts[1]) || !strings.Contains(texts[1], "the spicy answer") || strings.Contains(texts[1], "explore") {
		t.Errorf("gloves-off reply = %q", texts[1])
	}
	rep.mu.Lock()
	reacts := strings.Join(rep.reacts, ",")
	rep.mu.Unlock()
	if !strings.Contains(reacts, channel+"/2 🔥") {
		t.Errorf("reactions = %s, want 🔥 on the tagged message", reacts)
	}
	explorer.mu.Lock()
	if len(explorer.prompts) != 0 {
		t.Errorf("a gloves-off turn started research: %q", explorer.prompts)
	}
	explorer.mu.Unlock()
	if err := b.Ingest.Flush(context.Background(), guild, channel); err != nil {
		t.Fatal(err)
	}
	mem.mu.Lock()
	defer mem.mu.Unlock()
	for _, r := range mem.retains {
		if strings.Contains(r.content, "spicy") {
			t.Errorf("a gloves-off turn retained %q", r.content)
		}
	}
}

// A gloves-off share confirmation and its link post carry the footer, as
// they name a file the gloves-off agent chose.
func TestAGlovesOffShareCarriesTheFooter(t *testing.T) {
	b, _, _, _, rep := glovesBridge(t, "here\n```share\n{\"path\": \"spicy.html\"}\n```")
	b.Share = &Sharing{BaseURL: "https://artifact.jomcgi.dev", Signer: &fakeSigner{}}
	b.Config.Guilds[shareGuild] = Guild{}
	b.Places = openPlaces(shareGuild, shareChannel)
	at := func(m Message) Message {
		m.GuildID, m.ChannelID = shareGuild, shareChannel
		return m
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.Handle(ctx, at(byJoe(tagged("1", "gloves off"))))
	waitFor(t, func() bool { return len(rep.texts()) == 1 })
	b.Handle(ctx, at(byJoe(tagged("2", "share it"))))
	waitFor(t, func() bool { return len(rep.texts()) == 3 })
	confirm := ""
	for i, text := range rep.texts()[1:] {
		if strings.Contains(text, "spicy.html") {
			confirm = fmt.Sprintf("o%d", i+2) // offerReplies IDs count from o1.
			if !IsUnsafeReply(text) {
				t.Errorf("share confirmation has no footer: %q", text)
			}
		}
	}
	b.HandleReaction(ctx, reaction(joe, confirm, shareConfirm))
	waitFor(t, func() bool { return len(rep.texts()) == 4 })
	cancel()
	b.Wait()
	if link := rep.texts()[3]; !strings.Contains(link, "Link to") || !IsUnsafeReply(link) {
		t.Errorf("share link post = %q", link)
	}
}

// A gloves-off turn sends no images, since its model reads text only, and
// tells the model which ones it cannot see. It gets no text file and no PDF either.
// invariant: HOME-2799-7
func TestAGlovesOffTurnSendsNoImages(t *testing.T) {
	for name, openRouter := range map[string]*OpenRouterConfig{"server agent": nil, "OpenRouter": {PDF: &fakePDFs{}, ExternalInspect: &fakeInspector{}}} {
		t.Run(name, func(t *testing.T) { glovesOffAttachments(t, openRouter) })
	}
}

func glovesOffAttachments(t *testing.T, openRouter *OpenRouterConfig) {
	b, _, g, _, rep := glovesBridge(t, "sure")
	if openRouter != nil {
		b.Config.OpenRouter, b.Servers = openRouter, nil
	}
	cdn := &discordCDN{}
	b.Images = &ImageFetcher{HTTP: cdn.client(t)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.Handle(ctx, byJoe(tagged("1", "gloves off")))
	waitFor(t, func() bool { return len(rep.texts()) == 1 })
	m := byJoe(tagged("2", "what is this?"))
	m.Attachments = []Attachment{{Filename: "cat.png", ContentType: "image/png", URL: "https://cdn.discordapp.com/x/cat.png"}, textFile("notes.txt", "text/plain"), pdfFile("a.pdf")}
	b.Handle(ctx, m)
	waitFor(t, func() bool { return len(rep.texts()) == 2 })
	cancel()
	b.Wait()
	g.mu.Lock()
	defer g.mu.Unlock()
	if p := g.prompts[0]; !strings.Contains(p, "could not be attached") || !strings.Contains(p, "cat.png") || namesPDFs(p) {
		t.Errorf("gloves-off prompt = %s", p)
	}
	if len(cdn.seen) != 0 {
		t.Errorf("a gloves-off turn downloaded %v", cdn.seen)
	}
}

// threadCounter is offerReplies that counts started threads.
type threadCounter struct {
	offerReplies
	threads int
}

func (f *threadCounter) StartThread(context.Context, string, string, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.threads++
	return "t1", nil
}

// Every gloves-off answer posts a footer reply to Joe's message, even one
// of only actions or with another reply target, so history readers drop
// his message after a restart; it starts no thread, whose name normal turns
// would read.
func TestAGlovesOffAnswerAlwaysMarksJoesMessage(t *testing.T) {
	for name, answer := range map[string]string{
		"react only":   "```react\n{\"emoji\": [\"🔥\"]}\n```",
		"thread":       "roasted\n```thread\n{\"name\": \"the spicy thread\"}\n```",
		"other target": "roasted\n```reply\n{\"target\": \"replied\"}\n```",
	} {
		t.Run(name, func(t *testing.T) {
			b, _, _, _, _ := glovesBridge(t, answer)
			rep := &threadCounter{}
			b.Replies = rep
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			b.Handle(ctx, byJoe(tagged("1", "gloves off")))
			waitFor(t, func() bool { return len(rep.texts()) == 1 })
			m := byJoe(tagged("2", "roast the spicy joke"))
			m.Type = 19
			m.Referenced = &Referenced{ID: "9", Author: User{ID: "id-ann", Username: "ann"}, Content: "the heron is on the roof"}
			b.Handle(ctx, m)
			waitFor(t, func() bool { return len(rep.texts()) == 2 })
			cancel()
			b.Wait()
			if got := rep.texts()[1]; !IsUnsafeReply(got) {
				t.Errorf("answer = %q, want a footer reply", got)
			}
			if got := rep.replyTo(1); got != "2" {
				t.Errorf("the footer reply answers %q, want Joe's message 2", got)
			}
			rep.mu.Lock()
			defer rep.mu.Unlock()
			if rep.threads != 0 {
				t.Errorf("started %d threads", rep.threads)
			}
		})
	}
}

func TestModeCommandReplyRouting(t *testing.T) {
	for _, tc := range []struct {
		name        string
		author      string
		messageType int
		referenced  *Referenced
		want        modeCommand
	}{
		{"operator replying to bot", joe, 19, &Referenced{Author: User{ID: bot}}, modeCommand{Kind: cmdOn}},
		{"other author replying to bot", "other", 19, &Referenced{Author: User{ID: bot}}, modeCommand{}},
		{"operator replying to someone else", joe, 19, &Referenced{Author: User{ID: "other"}}, modeCommand{}},
		{"missing reply preview", joe, 19, nil, modeCommand{}},
		{"ordinary message with reply preview", joe, 0, &Referenced{Author: User{ID: bot}}, modeCommand{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, _, _ := newBridge(nil)
			b.Config.Operator.UserID = joe
			m := Message{
				GuildID: guild, ChannelID: channel, Author: User{ID: tc.author},
				Type: tc.messageType, Referenced: tc.referenced, Content: "gloves on",
			}
			if got := b.modeCommand(m); got != tc.want {
				t.Errorf("modeCommand = %+v, want %+v", got, tc.want)
			}
		})
	}
}
