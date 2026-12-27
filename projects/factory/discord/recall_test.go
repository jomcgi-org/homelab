package discord

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// recallStore is a memory store that ignores the filter of a recall: it answers
// each one with the same results, or with an error that repeats the request.
type recallStore struct {
	mu       sync.Mutex
	recalls  []string // The body of each recall.
	retained []RetainItem
	results  []map[string]any
	fail     int
}

func (s *recallStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !strings.HasSuffix(r.URL.Path, "/memories/recall") {
		if strings.HasSuffix(r.URL.Path, "/memories") {
			var req struct {
				Items []RetainItem `json:"items"`
			}
			_ = json.Unmarshal(body, &req)
			s.retained = append(s.retained, req.Items...)
		}
		_, _ = io.WriteString(w, `{}`)
		return
	}
	s.recalls = append(s.recalls, string(body))
	if s.fail != 0 {
		http.Error(w, string(body), s.fail)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"results": s.results})
}

const recallQuestion = "where is the heron?"

// recallTurns is a bridge on a store and the servers of placeEvents. run runs one
// turn and returns the bodies of its recalls and the memories in its prompt.
func recallTurns(t *testing.T) (b *Bridge, store *recallStore, out *bytes.Buffer, run func(guild, channel string) (recalls, memories []string)) {
	t.Helper()
	store, out = &recallStore{}, &bytes.Buffer{}
	srv := httptest.NewServer(store)
	t.Cleanup(srv.Close)
	agent := &fakeAgent{answer: "ok"}
	b, _, rep := newBridge(agent)
	b.Memory = &Hindsight{BaseURL: srv.URL, Key: key, RecallTokens: 2000}
	b.Places, b.Log = &Places{}, slog.New(slog.NewTextHandler(out, nil))
	placeEvents(b.Places)
	n := 0
	run = func(guild, channel string) ([]string, []string) {
		t.Helper()
		n++
		store.recalls, store.retained = nil, nil
		m := tagged(fmt.Sprint(n), recallQuestion)
		m.GuildID, m.ChannelID = guild, channel
		b.Turn(t.Context(), m)
		if len(agent.prompts) != n || len(rep.sent) != n {
			t.Fatalf("turn %d: %d prompts and %d answers", n, len(agent.prompts), len(rep.sent))
		}
		return store.recalls, promptMemories(t, agent.prompts[n-1])
	}
	return b, store, out, run
}

func promptMemories(t *testing.T, prompt string) []string {
	t.Helper()
	var data struct {
		Memories []string `json:"memories"`
	}
	if err := json.Unmarshal([]byte(prompt[strings.Index(prompt, "{"):]), &data); err != nil {
		t.Fatal(err)
	}
	return data.Memories
}

// recallBody is the request for the given channels, in order.
func recallBody(channels ...string) string {
	return `{"query":"` + recallQuestion + `","max_tokens":2000,"tags":["channel:` + strings.Join(channels, `","channel:`) + `"],"tags_match":"any_strict"}`
}

// memoriesOf gives one memory for each kind of tags.
func memoriesOf() []map[string]any {
	item := func(text string, tags ...string) map[string]any {
		return map[string]any{"text": text, "tags": tags}
	}
	return []map[string]any{
		item("own", "channel:"+openA),
		item("own fact", "channel:"+openA, "kind:remembered"),
		item("open", "channel:"+openA2),
		item("open thread", "channel:"+threadA),
		item("two open", "channel:"+openA, "channel:"+openA2),
		item("closed", "channel:"+closedA),
		item("closed thread", "channel:"+closedThrA),
		item("private thread", "channel:"+privThreadA),
		item("not known", "channel:"+unknownA),
		item("other server", "channel:"+openB),
		item("open and closed", "channel:"+openA, "channel:"+closedA),
		item("no channel", "kind:remembered"),
		item("no tags"),
		{"text": "no tag list"},
	}
}

// recallLines are the log lines of the recalls, from the kind of scope on.
func recallLines(out *bytes.Buffer) (lines []string) {
	for line := range strings.Lines(out.String()) {
		if _, rest, ok := strings.Cut(line, "msg=recalled "); ok {
			lines = append(lines, strings.TrimSpace(rest[strings.Index(rest, "scope="):]))
		}
	}
	return lines
}

// The channel of the turn is first, then the open channels and the open threads,
// each from new to old. The store does not filter here, so the bridge does.
// invariant: HOME-2681-1
func TestATurnInAnOpenChannelRecallsOnlyOpenChannels(t *testing.T) {
	_, store, out, run := recallTurns(t)
	store.results = memoriesOf()
	open := []string{"own", "own fact", "open", "open thread", "two open"}
	for _, c := range []struct {
		channel string
		scope   []string
	}{
		{openA, []string{openA, openA2, threadA}},
		{openA2, []string{openA2, openA, threadA}},
		{threadA, []string{threadA, openA2, openA}},
	} {
		out.Reset()
		recalls, memories := run(placeGuildA, c.channel)
		if want := []string{recallBody(c.scope...)}; !slices.Equal(recalls, want) {
			t.Errorf("%s: recalls %s\nwant %s", c.channel, recalls, want)
		}
		if !slices.Equal(memories, open) {
			t.Errorf("%s: memories %q, want %q", c.channel, memories, open)
		}
		if got, want := recallLines(out), []string{"scope=open tags=3 found=14 removed=9"}; !slices.Equal(got, want) {
			t.Errorf("%s: log %q, want %q", c.channel, got, want)
		}
		for _, secret := range append(c.scope[1:], recallQuestion, "private thread", "own fact") {
			if strings.Contains(out.String(), secret) {
				t.Errorf("%s: the log has %q:\n%s", c.channel, secret, out)
			}
		}
	}
	// A scope has the channels of its own server only.
	if recalls, memories := run(placeGuildB, openB); !slices.Equal(recalls, []string{recallBody(openB)}) || !slices.Equal(memories, []string{"other server"}) {
		t.Errorf("another server: recalls %s, memories %q", recalls, memories)
	}
}

// The store ignores the filter. A thread keeps its own tag even when its
// parent is private, and a private channel cannot read its threads.
// invariant: HOME-2681-1
func TestAPrivateTurnRecallsOnlyItsChannelAndOpenChannels(t *testing.T) {
	b, store, out, run := recallTurns(t)
	const privateInClosed = "311111111111111122"
	b.Places.Apply("THREAD_CREATE", json.RawMessage(`{"id":"`+privateInClosed+`","guild_id":"`+placeGuildA+`","type":12,"parent_id":"`+closedA+`"}`))
	store.results = append(memoriesOf(),
		map[string]any{"text": "adult", "tags": []string{"channel:" + adultA}},
		map[string]any{"text": "private in closed", "tags": []string{"channel:" + privateInClosed}},
		map[string]any{"text": "two private", "tags": []string{"channel:" + closedA, "channel:" + adultA}},
	)
	open := []string{"own", "own fact", "open", "open thread", "two open"}
	for channel, own := range map[string][]string{
		closedA:         {"closed", "open and closed"},
		closedThrA:      {"closed thread"},
		privThreadA:     {"private thread"},
		privateInClosed: {"private in closed"},
		adultA:          {"adult"},
	} {
		out.Reset()
		recalls, memories := run(placeGuildA, channel)
		if want := []string{recallBody(channel, openA2, openA, threadA)}; !slices.Equal(recalls, want) {
			t.Errorf("%s: recalls %s, want %s", channel, recalls, want)
		}
		want := slices.Concat(open, own)
		if !slices.Equal(memories, want) {
			t.Errorf("%s: memories %q, want %q", channel, memories, want)
		}
		line := fmt.Sprintf("scope=private tags=4 found=%d removed=%d", len(store.results), len(store.results)-len(want))
		if got := recallLines(out); !slices.Equal(got, []string{line}) {
			t.Errorf("%s: log %q, want %q", channel, got, line)
		}
		if len(store.retained) != 1 || !slices.Equal(store.retained[0].Tags, []string{"channel:" + channel}) {
			t.Errorf("%s: retained %+v", channel, store.retained)
		}
	}
	// If every channel requires a role, even a private turn reads only its own.
	b.Places.Apply("GUILD_ROLE_UPDATE", json.RawMessage(`{"guild_id":"`+placeGuildA+`","role":{"id":"`+placeGuildA+`","permissions":"0"}}`))
	recalls, memories := run(placeGuildA, closedA)
	if !slices.Equal(recalls, []string{recallBody(closedA)}) || !slices.Equal(memories, []string{"closed"}) {
		t.Errorf("no open channels: recalls %s, memories %q", recalls, memories)
	}
}

// When the bridge does not know who can read the channel, its answer can go to
// each member. A closed channel gets the same scope then.
// invariant: HOME-2681-1
func TestATurnWithNoPlaceRecallsOnlyItsChannel(t *testing.T) {
	send := func(event, data string) func(*Bridge) {
		return func(b *Bridge) { b.Places.Apply(event, json.RawMessage(data)) }
	}
	remove := send("CHANNEL_DELETE", `{"id":"`+openA+`","guild_id":"`+placeGuildA+`","type":0}`)
	for name, c := range map[string]struct {
		channel string
		change  func(*Bridge)
		reason  string
	}{
		"the gateway ended":           {openA, func(b *Bridge) { b.Places.disconnected() }, "no_session"},
		"no session, closed channel":  {closedA, func(b *Bridge) { b.Places.disconnected() }, "no_session"},
		"no cache":                    {openA, func(b *Bridge) { b.Places = nil }, "no_session"},
		"READY without the server":    {openA, send("READY", `{}`), "server_not_sent"},
		"an outage":                   {openA, send("GUILD_DELETE", `{"id":"`+placeGuildA+`","unavailable":true}`), "server_not_sent"},
		"the server is gone":          {openA, send("GUILD_DELETE", `{"id":"`+placeGuildA+`"}`), "server_not_sent"},
		"a channel not in the cache":  {openA, remove, "channel_not_known"},
		"a thread without its parent": {threadA, remove, "channel_not_known"},
		"no permissions sent":         {unknownA, func(*Bridge) {}, "channel_not_known"},
	} {
		t.Run(name, func(t *testing.T) {
			b, store, out, run := recallTurns(t)
			store.results = []map[string]any{
				{"text": "own", "tags": []string{"channel:" + c.channel}},
				{"text": "another", "tags": []string{"channel:" + openA2}},
				{"text": "both", "tags": []string{"channel:" + c.channel, "channel:" + openA2}},
			}
			c.change(b)
			recalls, memories := run(placeGuildA, c.channel)
			if want := []string{recallBody(c.channel)}; !slices.Equal(recalls, want) {
				t.Errorf("recalls %s, want %s", recalls, want)
			}
			if !slices.Equal(memories, []string{"own"}) {
				t.Errorf("memories %q, want its own only", memories)
			}
			if !strings.Contains(out.String(), "reason="+c.reason) {
				t.Errorf("no reason %s in the log:\n%s", c.reason, out)
			}
			if got, want := recallLines(out), []string{"scope=own tags=1 found=3 removed=2"}; !slices.Equal(got, want) {
				t.Errorf("log %q, want %q", got, want)
			}
		})
	}
}

// The scope is what the gateway last said, so a channel leaves it with its
// threads when it closes, and a thread leaves it when it is deleted.
// invariant: HOME-2681-1
func TestAChannelThatClosesLeavesTheScope(t *testing.T) {
	b, store, _, run := recallTurns(t)
	store.results = memoriesOf()
	apply := func(event, data string) { b.Places.Apply(event, json.RawMessage(data)) }
	check := func(step string, scope, want []string) {
		t.Helper()
		recalls, memories := run(placeGuildA, openA2)
		if body := []string{recallBody(scope...)}; !slices.Equal(recalls, body) || !slices.Equal(memories, want) {
			t.Errorf("%s: recalls %s, memories %q\nwant %s, %q", step, recalls, memories, body, want)
		}
	}
	check("open", []string{openA2, openA, threadA}, []string{"own", "own fact", "open", "open thread", "two open"})
	apply("THREAD_DELETE", `{"id":"`+threadA+`","guild_id":"`+placeGuildA+`","type":11}`)
	check("the thread is gone", []string{openA2, openA}, []string{"own", "own fact", "open", "two open"})
	apply("THREAD_CREATE", `{"id":"`+threadA+`","guild_id":"`+placeGuildA+`","type":11,"parent_id":"`+openA+`"}`)
	apply("CHANNEL_UPDATE", `{"id":"`+openA+`","guild_id":"`+placeGuildA+`","type":0,"permission_overwrites":[{"id":"399999999999999999","allow":"0","deny":"1024"}]}`)
	check("the channel closed", []string{openA2}, []string{"open"})
}

// A turn without a channel ID has no channel to recall from. It sends nothing to
// the store: a recall without tags would read the whole bank.
// invariant: HOME-2681-1
func TestAnEmptyScopeSendsNoRecall(t *testing.T) {
	b, store, out, run := recallTurns(t)
	store.results = memoriesOf()
	check := func() {
		t.Helper()
		out.Reset()
		if recalls, memories := run(placeGuildA, ""); len(recalls) != 0 || len(memories) != 0 {
			t.Errorf("recalls %s, memories %q", recalls, memories)
		}
		if got, want := recallLines(out), []string{"scope=own tags=0 found=0 removed=0"}; !slices.Equal(got, want) {
			t.Errorf("log %q, want %q", got, want)
		}
	}
	check()
	// Even a malformed private channel in the cache must not open a recall.
	b.Places.Apply("GUILD_CREATE", json.RawMessage(`{"id":"`+placeGuildA+`",`+fmt.Sprintf(placeRoles, placeGuildA)+`,"channels":[
		{"id":"","type":0,"nsfw":true,"permission_overwrites":[]},
		{"id":"`+openA+`","type":0,"permission_overwrites":[]}]}`))
	check()
}

// The list is cut from its end, so the channel of the turn stays, also when it is
// the oldest thread.
func TestALongScopeIsCut(t *testing.T) {
	b, store, out, run := recallTurns(t)
	thread := func(n int) string { return fmt.Sprintf("41111111111111%04d", n) }
	for n := range 1100 {
		b.Places.Apply("THREAD_CREATE", json.RawMessage(`{"id":"`+thread(n)+`","guild_id":"`+placeGuildA+`","type":11,"parent_id":"`+openA+`"}`))
	}
	for _, c := range []struct {
		channel, kind string
		total         int
	}{
		{thread(0), "open", 1103},
		{privThreadA, "private", 1104},
	} {
		out.Reset()
		scope := []string{c.channel, openA2, openA}
		for n := 1099; len(scope) < maxRecallTags; n-- {
			scope = append(scope, thread(n))
		}
		store.results = []map[string]any{
			{"text": "first", "tags": []string{"channel:" + c.channel}},
			{"text": "last", "tags": []string{"channel:" + scope[len(scope)-1]}},
			{"text": "cut", "tags": []string{"channel:" + thread(1)}},
			{"text": "mixed", "tags": []string{"channel:" + c.channel, "channel:" + thread(1)}},
			{"text": "closed", "tags": []string{"channel:" + closedA}},
		}
		recalls, memories := run(placeGuildA, c.channel)
		if want := []string{recallBody(scope...)}; !slices.Equal(recalls, want) {
			t.Errorf("%s: recalls %s\nwant %s", c.kind, recalls, want)
		}
		if !slices.Equal(memories, []string{"first", "last"}) {
			t.Errorf("%s: memories %q", c.kind, memories)
		}
		counts := fmt.Sprintf("scope=%s tags=1000 channels=%d\n", c.kind, c.total)
		if log := out.String(); strings.Count(log, "level=WARN") != 1 || !strings.Contains(log, counts) {
			t.Errorf("want one warning with %q, log:\n%s", counts, log)
		}
	}
}

// invariant: HOME-2681-1
func TestAFailedRecallNeverDropsTheFilter(t *testing.T) {
	for _, status := range []int{http.StatusUnprocessableEntity, http.StatusInternalServerError} {
		_, store, out, run := recallTurns(t)
		store.results, store.fail = memoriesOf(), status
		recalls, memories := run(placeGuildA, openA)
		if want := []string{recallBody(openA, openA2, threadA)}; !slices.Equal(recalls, want) || len(memories) != 0 {
			t.Errorf("%d: recalls %s, memories %q, want one recall %s", status, recalls, memories, want)
		}
		log := out.String()
		if !strings.Contains(log, `msg="recall failed"`) || !strings.Contains(log, fmt.Sprint("HTTP ", status)) {
			t.Errorf("%d: the log does not say why:\n%s", status, log)
		}
		// The store repeats the request in its error.
		if strings.Contains(log, recallQuestion) || strings.Contains(log, openA2) {
			t.Errorf("%d: the log has the request:\n%s", status, log)
		}
	}
}

// The scope follows the channel. A server agent and the gloves-off agent get the
// scope of the default agent.
// invariant: HOME-2681-1
func TestEachRunnerRecallsByTheChannel(t *testing.T) {
	for name, set := range map[string]func(*Bridge, *fakeSessionAgent, string){
		"server agent": func(b *Bridge, agent *fakeSessionAgent, _ string) {
			b.Servers = map[string]SessionAgent{placeGuildA: agent}
		},
		"gloves off": func(b *Bridge, agent *fakeSessionAgent, id string) {
			b.Unsafe = agent
			b.decided = map[string]unsafeDecision{id: {unsafe: true, window: unsafeWindow{end: b.now().Add(time.Hour)}, at: b.now()}}
		},
	} {
		for channel, want := range map[string]struct {
			body     string
			memories []string
		}{
			openA:    {recallBody(openA, openA2, threadA), []string{"own", "own fact", "open", "open thread", "two open"}},
			closedA:  {recallBody(closedA, openA2, openA, threadA), []string{"own", "own fact", "open", "open thread", "two open", "closed", "open and closed"}},
			unknownA: {recallBody(unknownA), []string{"not known"}},
		} {
			b, store, _, _ := recallTurns(t)
			store.results = memoriesOf()
			agent := &fakeSessionAgent{}
			set(b, agent, "1")
			m := tagged("1", recallQuestion)
			m.GuildID, m.ChannelID = placeGuildA, channel
			b.Turn(t.Context(), m)
			if len(agent.prompts) != 1 {
				t.Fatalf("%s, %s: %d turns", name, channel, len(agent.prompts))
			}
			if got := promptMemories(t, agent.prompts[0]); !slices.Equal(store.recalls, []string{want.body}) || !slices.Equal(got, want.memories) {
				t.Errorf("%s, %s: recalls %s, memories %q\nwant %s, %q", name, channel, store.recalls, got, want.body, want.memories)
			}
		}
	}
}
