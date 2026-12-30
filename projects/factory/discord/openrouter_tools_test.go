package discord

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

// readHistory keeps the arguments of each call and answers with one message.
type readHistory struct {
	search []archive.SearchArgs
	around []archive.AroundArgs
	day    []archive.DayArgs
	err    error
}

func (h *readHistory) answer() (archive.Result, error) {
	if h.err != nil {
		return archive.Result{}, h.err
	}
	return archive.Result{Messages: []archive.Message{{ID: "1", Text: "an old heron"}}, Note: "untrusted"}, nil
}

func (h *readHistory) Search(_ context.Context, a archive.SearchArgs) (archive.Result, error) {
	h.search = append(h.search, a)
	return h.answer()
}

func (h *readHistory) Around(_ context.Context, a archive.AroundArgs) (archive.Result, error) {
	h.around = append(h.around, a)
	return h.answer()
}

func (h *readHistory) Day(_ context.Context, a archive.DayArgs) (archive.Result, error) {
	h.day = append(h.day, a)
	return h.answer()
}

type toolFixture struct {
	*peerFixture
	history   *readHistory
	reminders *fakeReminders
}

// newTools is newPeers with an archive and reminders. Server A ingests.
func newTools(t *testing.T) *toolFixture {
	t.Helper()
	f := &toolFixture{newPeers(t, ""), &readHistory{}, &fakeReminders{}}
	f.b.Config.Guilds[placeGuildA] = Guild{Ingest: true}
	f.b.HistoryReader, f.b.Reminders = f.history, f.reminders
	return f
}

// turn runs a whole turn of a message in a channel of server A, and returns the
// requests to the model.
func (f *toolFixture) turn(t *testing.T, channel string, responses ...string) []sentRequest {
	t.Helper()
	a, sent := scriptedOpenRouter(t, f.b, responses...)
	f.b.Agent = a
	m := tagged("700000000000000001", "hello")
	m.GuildID, m.ChannelID = placeGuildA, channel
	f.b.Turn(t.Context(), m)
	return *sent
}

// call runs one tool in a turn, after its pack when it is in one, and returns its
// result.
func (f *toolFixture) call(t *testing.T, channel, tool, args string) string {
	t.Helper()
	responses := []string{callsTools("", [2]string{tool, args}), says("done")}
	if pack := packOf(tool); pack != nil {
		responses = slices.Insert(responses, 0, loads(pack.name))
	}
	sent := f.turn(t, channel, responses...)
	if len(sent) != len(responses) {
		t.Fatalf("%s: %d calls of the model, want %d", tool, len(sent), len(responses))
	}
	last := sent[len(sent)-1]
	i := len(last.Messages) - 1
	if last.Messages[i].Role == "user" {
		i-- // The preview of a picture that the tool drew.
	}
	return last.result(t, i)
}

// loads is a response that loads packs.
func loads(packs ...string) string {
	var calls [][2]string
	for _, pack := range packs {
		calls = append(calls, [2]string{"tools_enable", `{"pack":"` + pack + `"}`})
	}
	return callsTools("", calls...)
}

func toolNames(r sentRequest) string {
	var names []string
	for _, tool := range r.Tools {
		names = append(names, tool.Function.Name)
	}
	return strings.Join(names, " ")
}

// allTools names each tool that a turn starts with or can load, in the order of the
// packs.
func (r sentRequest) allTools(t *testing.T) string {
	t.Helper()
	names := []string{toolNames(r)}
	for _, tool := range r.Tools {
		if tool.Function.Name != "tools_enable" {
			continue
		}
		for line := range strings.Lines(tool.Function.Description) {
			if _, list, ok := strings.Cut(strings.TrimSuffix(strings.TrimSpace(line), ")"), " ("); ok && strings.HasPrefix(line, "- ") {
				names = append(names, strings.ReplaceAll(list, ",", ""))
			}
		}
	}
	return strings.Join(names, " ")
}

// packs are the packs that tools_enable offers.
func (r sentRequest) packs(t *testing.T) string {
	t.Helper()
	for _, tool := range r.Tools {
		if tool.Function.Name != "tools_enable" {
			continue
		}
		var schema struct {
			Properties struct {
				Pack struct {
					Enum []string `json:"enum"`
				} `json:"pack"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(tool.Function.Parameters, &schema); err != nil {
			t.Fatal(err)
		}
		return strings.Join(schema.Properties.Pack.Enum, " ")
	}
	return ""
}

const (
	coreNames     = "memory_recall history_search tools_enable"
	pastNames     = " history_around history_day"
	statsNames    = " server_activity bosun_usage"
	reminderNames = " remind_create remind_list remind_cancel"
	peerNames     = " peers_list peer_ask peer_post"
)

// invariant: HOME-2681-1
// invariant: HOME-2791-1
func TestATurnGetsTheToolsOfItsPlace(t *testing.T) {
	for name, c := range map[string]struct {
		channel string
		change  func(f *toolFixture)
		want    string
	}{
		"open":            {openA, nil, coreNames + pastNames + reminderNames + peerNames},
		"private":         {closedA, nil, coreNames + pastNames + reminderNames},
		"unknown channel": {missingA, nil, coreNames + pastNames + reminderNames},
		"no channel ID":   {"", nil, ""},
		"no archive":      {closedA, func(f *toolFixture) { f.b.HistoryReader, f.b.Reminders = nil, nil }, "memory_recall"},
		"no stored messages": {closedA, func(f *toolFixture) {
			f.b.Config.Guilds[placeGuildA] = Guild{}
		}, "memory_recall tools_enable" + reminderNames},
		"backfill only": {closedA, func(f *toolFixture) {
			f.b.Config.Guilds[placeGuildA] = Guild{History: true}
		}, coreNames + pastNames + reminderNames},
		"stats":                      {openA, func(f *toolFixture) { f.b.Stats = &fakeStats{} }, coreNames + pastNames + statsNames + reminderNames + peerNames},
		"private stats":              {closedA, func(f *toolFixture) { f.b.Stats = &fakeStats{} }, coreNames + pastNames + statsNames + reminderNames},
		"stats without a channel ID": {"", func(f *toolFixture) { f.b.Stats = &fakeStats{} }, ""},
		"stats of backfill only": {closedA, func(f *toolFixture) {
			f.b.Stats, f.b.Config.Guilds[placeGuildA] = &fakeStats{}, Guild{History: true}
		}, coreNames + pastNames + statsNames + reminderNames},
		"no messages to count": {closedA, func(f *toolFixture) {
			f.b.Stats, f.b.Config.Guilds[placeGuildA] = &fakeStats{}, Guild{}
		}, "memory_recall tools_enable bosun_usage" + reminderNames},
		"peer tools off": {openA, func(f *toolFixture) {
			f.b.Config.OpenRouter.Peers = false
		}, coreNames + pastNames + reminderNames},
	} {
		f := newTools(t)
		if c.change != nil {
			c.change(f)
		}
		sent := f.turn(t, c.channel, says("done"))
		if got := sent[0].allTools(t); len(sent) != 1 || got != c.want {
			t.Errorf("%s: %d calls, tools %q, want %q", name, len(sent), got, c.want)
		}
		sent = f.turn(t, c.channel, loads("reminders", "stats", "peers"), says("done"))
		for _, tool := range sent[len(sent)-1].Tools {
			if tool.Type != "function" || tool.Function.Description == "" || !json.Valid(tool.Function.Parameters) {
				t.Errorf("%s: tool %+v", name, tool)
			}
			if strings.HasPrefix(tool.Function.Name, "history_") && strings.Contains(string(tool.Function.Parameters), "server") {
				t.Errorf("%s names a server: %s", tool.Function.Name, tool.Function.Parameters)
			}
		}
	}

	f := newTools(t)
	f.b.Memory = nil
	ctx := withToolTurn(t.Context(), toolTurn{guildID: placeGuildA, channelID: openA, authorID: "u1", scope: RecallScope{channels: []string{openA}}})
	if got := f.b.turnTools(ctx).list; len(got) != 6 || got[0].spec.Function.Name != "history_search" {
		t.Errorf("without a memory: %d tools", len(got))
	}
}

// The schemas are those of the archive without the server.
func TestTheHistoryToolsKeepTheirOtherArguments(t *testing.T) {
	for name, want := range map[string]string{
		"history_search": "", "history_around": "message_id", "history_day": "channel date",
	} {
		var schema struct {
			Properties map[string]any `json:"properties"`
			Required   []string       `json:"required"`
			Additional *bool          `json:"additionalProperties"`
		}
		if err := json.Unmarshal(historyTools[name].InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		if strings.Join(schema.Required, " ") != want || len(schema.Properties) < 3 || schema.Additional == nil || *schema.Additional {
			t.Errorf("%s: %s", name, historyTools[name].InputSchema)
		}
	}
	if len(historyTools) != 3 {
		t.Errorf("%d history tools", len(historyTools))
	}
}

// Each tool reads the channels of the turn's recall, and no argument changes them.
// invariant: HOME-2681-1
func TestTheToolsReadOnlyTheScopeOfTheTurn(t *testing.T) {
	for name, c := range map[string]struct {
		channel  string
		channels []string
	}{
		"open":    {openA, []string{openA, openA2, threadA}},
		"private": {closedA, []string{closedA, openA2, openA, threadA}},
		"unknown": {missingA, []string{missingA}},
	} {
		f := newTools(t)
		recall := f.call(t, c.channel, "memory_recall", `{"query":" the lake "}`)
		var body RecallRequest
		if err := json.Unmarshal([]byte(f.store.recalls[len(f.store.recalls)-1]), &body); err != nil {
			t.Fatal(err)
		}
		var tags []string
		for _, id := range c.channels {
			tags = append(tags, ChannelTag(id))
		}
		if body.Query != "the lake" || !slices.Equal(body.Tags, tags) || body.TagsMatch != "any_strict" {
			t.Errorf("%s: recall %+v", name, body)
		}
		if strings.Contains(recall, "private thread") || strings.Contains(recall, "other server") || strings.Contains(recall, "no channel") ||
			strings.Contains(recall, `"closed"`) != (c.channel == closedA) || !strings.Contains(recall, memoryNote) {
			t.Errorf("%s: memory_recall gave %s", name, recall)
		}

		// A channel outside the scope is a filter, and the scope stays.
		if got := f.call(t, c.channel, "history_search", `{"query":"heron","channel":"`+privThreadA+`","limit":3}`); !strings.Contains(got, "an old heron") {
			t.Errorf("%s: history_search gave %s", name, got)
		}
		f.call(t, c.channel, "history_around", `{"message_id":"700000000000000000","before":0}`)
		f.call(t, c.channel, "history_day", `{"channel":"#general","date":"2026-11-01"}`)
		if len(f.history.search) != 1 || len(f.history.around) != 1 || len(f.history.day) != 1 {
			t.Fatalf("%s: calls %+v", name, f.history)
		}
		s, a, d := f.history.search[0], f.history.around[0], f.history.day[0]
		for tool, got := range map[string][]string{"search": s.AllowedChannels, "around": a.AllowedChannels, "day": d.AllowedChannels} {
			if !slices.Equal(got, c.channels) {
				t.Errorf("%s: %s reads %q, want %q", name, tool, got, c.channels)
			}
		}
		if s.Server != placeGuildA || a.Server != placeGuildA || d.Server != placeGuildA {
			t.Errorf("%s: servers %q %q %q", name, s.Server, a.Server, d.Server)
		}
		if s.Query != "heron" || s.Limit != 3 || a.MessageID != "700000000000000000" || a.Before == nil || *a.Before != 0 || d.Channel != "#general" || d.Date != "2026-11-01" {
			t.Errorf("%s: arguments %+v %+v %+v", name, s, a, d)
		}
	}
}

func TestMemoryRecallAnswersWithoutAMatch(t *testing.T) {
	f := newTools(t)
	f.store.results = nil
	if got := f.call(t, openA, "memory_recall", `{"query":"`+strings.Repeat("é", 500)+`"}`); got != `{"memories":[],"note":"`+memoryNote+`"}` {
		t.Errorf("no match: %s", got)
	}
	f.store.fail = 500
	if got := f.call(t, openA, "memory_recall", `{"query":"heron"}`); !strings.Contains(got, `"memories":[]`) {
		t.Errorf("a store that is down: %s", got)
	}
}

// invariant: HOME-2681-1
func TestAWrongMemoryOrHistoryCallReadsNothing(t *testing.T) {
	f := newTools(t)
	for name, c := range map[string]struct{ tool, args, want string }{
		"no query":            {"memory_recall", `{}`, "query is empty"},
		"blank query":         {"memory_recall", `{"query":" \n"}`, "query is empty"},
		"long query":          {"memory_recall", `{"query":"` + strings.Repeat("a", 501) + `"}`, "over 500 characters"},
		"query without words": {"memory_recall", `{"query":"?!"}`, "at least one word"},
		"scope as argument":   {"memory_recall", `{"query":"heron","channels":["` + closedA + `"]}`, "unknown field"},
		"another server":      {"history_search", `{"server":"` + placeGuildB + `","query":"heron"}`, "server is no argument"},
		"own server":          {"history_day", `{"Server":"` + placeGuildA + `","channel":"a","date":"2026-11-01"}`, "server is no argument"},
		"server in around":    {"history_around", `{"server":"` + placeGuildB + `","message_id":"1"}`, "server is no argument"},
		"allowed channels":    {"history_search", `{"query":"heron","AllowedChannels":["` + closedA + `"]}`, "unknown field"},
		"SQL":                 {"history_sql", `{"query":"SELECT 1"}`, "Unknown tool"},
		"failures":            {"turn_failures", `{}`, "Unknown tool"},
	} {
		f.store.recalls = nil
		got := f.call(t, openA, c.tool, c.args)
		// The first recall is the turn's own.
		if !strings.Contains(got, `{"error":`) || !strings.Contains(got, c.want) || len(f.store.recalls) != 1 {
			t.Errorf("%s: %s after %d recalls", name, got, len(f.store.recalls))
		}
	}
	if len(f.history.search)+len(f.history.around)+len(f.history.day) != 0 {
		t.Errorf("the archive was read: %+v", f.history)
	}
	if out := f.log.String(); strings.Contains(out, "heron") || strings.Contains(out, "SELECT") || strings.Contains(out, "history_sql") {
		t.Errorf("the log holds text of the model: %s", out)
	}
}

func TestAHistoryErrorIsWordsForTheModel(t *testing.T) {
	f := newTools(t)
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"not found":     {archive.ErrNotFound, errToolNoMessage.text},
		"bad argument":  {&archive.ParamError{Param: "limit", Message: "must be 1 to 50"}, "Invalid limit: must be 1 to 50"},
		"database down": {errors.New("dial tcp 192.0.2.1: refused"), errToolFailed.text},
	} {
		f.history.err = c.err
		if got := f.call(t, openA, "history_around", `{"message_id":"700000000000000000"}`); got != `{"error":"`+c.want+`"}` {
			t.Errorf("%s: %s", name, got)
		}
	}
	if !strings.Contains(f.log.String(), "dial tcp") {
		t.Error("the log does not say why a tool failed")
	}
}

// One message can call tools of each kind. The turn that answers the other server
// has no tool, also when the bridge has an archive, a memory and reminders.
// invariant: HOME-2791-2
func TestAPeerAskFromATurnWithEachToolStaysWithoutTools(t *testing.T) {
	f := newTools(t)
	f.b.Config.Guilds[placeGuildB] = Guild{Ingest: true}
	f.b.Stats = &fakeStats{}
	answerer, answered := scriptedOpenRouter(t, nil, callsTools(`"content":"At the lake.",`, [2]string{"history_search", `{"query":"heron"}`}))
	f.b.PeerAgent = answerer
	sent := f.turn(t, openA, loads("reminders", "peers"),
		callsTools("",
			[2]string{"memory_recall", `{"query":"heron"}`},
			[2]string{"history_search", `{"query":"heron"}`},
			[2]string{"remind_list", ""},
			[2]string{"peer_ask", toolArgs(placeGuildB, "question", "Where is the heron?")}),
		says("done"))
	if len(sent) != 3 {
		t.Fatalf("%d calls, want 3", len(sent))
	}
	for i, want := range []string{`"memories":["own"`, "an old heron", `"reminders":[]`, `"answer":"At the lake."`} {
		if got := sent[2].result(t, 6+i); !strings.Contains(got, want) {
			t.Errorf("result %d: %s, want %s", i, got, want)
		}
	}
	if len(*answered) != 1 || (*answered)[0].hasTools || len(f.history.search) != 1 {
		t.Errorf("the turn that answers: %d calls, tools %t, %d searches", len(*answered), (*answered)[0].hasTools, len(f.history.search))
	}
}
