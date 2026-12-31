package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
	"github.com/jomcgi/homelab/projects/factory/discord/turnplace"
)

const testKey = "sk-or-test-key"

// leaked is text of a refused response. No error may hold it.
const leaked = "quoted prompt <@123>"

var deployedModel = OpenRouterConfig{
	Model: "qwen/qwen4-35b-a3b", SystemPrompt: "You are Bosun.", Reasoning: true,
	Provider: OpenRouterProvider{Only: []string{"primeintellect/flex"}, AllowFallbacks: new(bool)},
}

// openRouterFixture is an agent whose API is h.
func openRouterFixture(t *testing.T, c OpenRouterConfig, h http.HandlerFunc) *OpenRouterAgent {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	key := filepath.Join(t.TempDir(), "api-key")
	if err := os.WriteFile(key, []byte(" "+testKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &OpenRouterAgent{Config: c, BaseURL: srv.URL + "/api/v1/", KeyFile: key}
}

// answers is a handler that gives one fixed response.
func answers(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func turnWithRecord(a *OpenRouterAgent) (string, *turnRecord, error) {
	record := &turnRecord{}
	answer, err := a.Turn(context.WithValue(context.Background(), turnRecordKey{}, record), "99", "hello?")
	return answer, record, err
}

func TestAnOpenRouterTurnSendsThePinnedRequestAndCountsItsCost(t *testing.T) {
	var got map[string]any
	var header http.Header
	var path string
	a := openRouterFixture(t, deployedModel, func(w http.ResponseWriter, r *http.Request) {
		header, path = r.Header, r.Method+" "+r.URL.Path
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, `{"id":"gen-1","model":"qwen/qwen4-35b-a3b-07","choices":[{"finish_reason":"stop",
			"message":{"role":"assistant","content":" Hello. ","refusal":null,"reasoning":"private thoughts"}}],
			"usage":{"prompt_tokens":1200,"completion_tokens":300,"prompt_tokens_details":{"cached_tokens":1000},"cost":0.0000612}}`)
	})
	answer, record, err := turnWithRecord(a)
	if err != nil || answer != "Hello." {
		t.Fatalf("Turn = %q, %v", answer, err)
	}
	if path != "POST /api/v1/chat/completions" {
		t.Errorf("called %s", path)
	}
	for name, want := range map[string]string{
		"Authorization": "Bearer " + testKey, "Content-Type": "application/json",
		"HTTP-Referer": "https://bosun.jomcgi.dev", "X-Title": "Homelab Bosun",
	} {
		if header.Get(name) != want {
			t.Errorf("%s = %q, want %q", name, header.Get(name), want)
		}
	}
	want := map[string]any{
		"model": "qwen/qwen4-35b-a3b",
		"messages": []any{
			map[string]any{"role": "system", "content": "You are Bosun."},
			map[string]any{"role": "user", "content": "hello?"},
		},
		"max_tokens": 8192.0,
		"reasoning":  map[string]any{"enabled": true},
		"provider": map[string]any{
			"only": []any{"primeintellect/flex"}, "allow_fallbacks": false, "data_collection": "deny",
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("request = %v\nwant %v", got, want)
	}
	tokens := []slog.Attr{
		slog.Int64("input_tokens", 1200), slog.Int64("output_tokens", 300),
		slog.Int64("cache_read_tokens", 1000), slog.Int64("cost_micros", 62),
	}
	if record.model != "qwen/qwen4-35b-a3b" || record.costMicros != 62 || record.inputTokens != 1200 || record.outputTokens != 300 ||
		!slices.EqualFunc(record.tokens, tokens, slog.Attr.Equal) {
		t.Errorf("record = %+v", record)
	}
}

// invariant: HOME-2799-1
func TestEveryOpenRouterRequestDeniesDataCollection(t *testing.T) {
	// The policy has no field that could allow it.
	var c OpenRouterConfig
	if err := json.Unmarshal([]byte(`{"model":"m","systemPrompt":"s","maxTokens":7,
		"provider":{"dataCollection":"allow","data_collection":"allow","allowFallbacks":true}}`), &c); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]OpenRouterConfig{"allow": c, "no provider": {Model: "m", SystemPrompt: "s"}, "deployed": deployedModel} {
		body, err := json.Marshal(c.request("hi"))
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Provider map[string]any `json:"provider"`
		}
		if err := json.Unmarshal(body, &got); err != nil || got.Provider["data_collection"] != "deny" {
			t.Errorf("%s: provider = %v (%v)", name, got.Provider, err)
		}
	}
	// Only what the policy sets goes into the request.
	body, _ := json.Marshal(OpenRouterConfig{Model: "m", SystemPrompt: "s"}.request("hi"))
	for _, absent := range []string{"reasoning", "only", "allow_fallbacks"} {
		if strings.Contains(string(body), absent) {
			t.Errorf("request %s has %s", body, absent)
		}
	}
	if r := c.request("hi"); r.MaxTokens != 7 || !*r.Provider.AllowFallbacks {
		t.Errorf("request = %+v", r)
	}
}

func TestARefusedOpenRouterCallGivesAReasonAndNoText(t *testing.T) {
	refused := func(code int, more string) string {
		return fmt.Sprintf(`{"error":{"code":%d,"message":%q%s}}`, code, leaked, more)
	}
	choice := func(s string) string { return `{"choices":[` + s + `]}` }
	for name, c := range map[string]struct {
		status int
		body   string
		want   string
	}{
		"credits":              {402, refused(402, ""), FailCredits},
		"rate limit":           {429, refused(429, ""), FailRateLimit},
		"key refused":          {401, refused(401, ""), FailAgentUnavailable},
		"not permitted":        {403, refused(403, ""), FailAgentUnavailable},
		"moderation":           {403, refused(403, `,"metadata":{"reasons":["violence"],"flagged_input":"`+leaked+`"}`), FailPolicyBlock},
		"timeout":              {408, refused(408, ""), FailTimeout},
		"provider timeout":     {504, refused(504, ""), FailTimeout},
		"provider down":        {502, refused(502, ""), FailUpstreamError},
		"no provider":          {503, `<html>` + leaked, FailUpstreamError},
		"no endpoint":          {404, refused(404, ""), FailUnknown},
		"redirect":             {302, leaked, FailUnknown},
		"error in 200":         {200, refused(429, ""), FailRateLimit},
		"credits in 200":       {200, `{"error":{"code":"402","message":"` + leaked + `"}}`, FailCredits},
		"no code in 200":       {200, `{"error":{"message":"` + leaked + `"}}`, FailUpstreamError},
		"error in choice":      {200, choice(`{"finish_reason":"error","message":{"content":"` + leaked + `"},"error":{"code":503,"message":"` + leaked + `"}}`), FailUpstreamError},
		"finished with error":  {200, choice(`{"finish_reason":"error","message":{"content":"` + leaked + `"}}`), FailUpstreamError},
		"content filter":       {200, choice(`{"finish_reason":"content_filter","message":{"content":"` + leaked + `"}}`), FailPolicyBlock},
		"refusal":              {200, choice(`{"finish_reason":"stop","message":{"content":null,"refusal":"` + leaked + `"}}`), FailPolicyBlock},
		"refusal with content": {200, choice(`{"finish_reason":"stop","message":{"content":"` + leaked + `","refusal":"` + leaked + `"}}`), FailPolicyBlock},
		"no choice":            {200, choice(""), FailUpstreamError},
		"no JSON":              {200, leaked, FailUpstreamError},
		"no content":           {200, choice(`{"finish_reason":"stop","message":{"content":" "}}`), FailNoText},
		"reasoning used it up": {200, choice(`{"finish_reason":"length","message":{"content":null}}`), FailOutputLimit},
		"too large":            {200, `{"x":"` + strings.Repeat("a", maxOpenRouterBody) + `"}`, FailUpstreamError},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := turnWithRecord(openRouterFixture(t, deployedModel, answers(c.status, c.body)))
			if err == nil {
				t.Fatal("the turn has an answer")
			}
			reason, detail := ClassifyFailure(err)
			if reason != c.want {
				t.Errorf("reason = %s (%v), want %s", reason, err, c.want)
			}
			for _, s := range []string{err.Error(), detail} {
				if strings.Contains(s, "quoted") || strings.Contains(s, testKey) {
					t.Errorf("%q holds text of the response or the key", s)
				}
			}
		})
	}
}

// A refused answer is not in the reply, and the message leaves Discord's later
// context, Hindsight and the archive, also when the model wrote text beside the
// refusal.
func TestARefusalBesideTextBlocksTheMessage(t *testing.T) {
	b, mem, rep := newBridge(&fakeAgent{})
	b.Agent = openRouterFixture(t, deployedModel, answers(200,
		`{"choices":[{"finish_reason":"stop","message":{"content":"partial answer","refusal":"I cannot help with that."}}]}`))
	b.Turn(context.Background(), tagged("1", "hi"))
	if len(rep.sent) != 1 || replyText(rep.sent[0]) != ReplyBlocked || len(mem.retained) != 0 || !b.blockedID("1") {
		t.Errorf("sent %+v, retained %v, blocked %t", rep.sent, mem.retained, b.blockedID("1"))
	}
	// An empty refusal is no refusal.
	a := openRouterFixture(t, deployedModel, answers(200, `{"choices":[{"finish_reason":"stop","message":{"content":"Hello","refusal":" "}}]}`))
	if answer, _, err := turnWithRecord(a); err != nil || answer != "Hello" {
		t.Errorf("Turn = %q, %v", answer, err)
	}
}

func TestReasoningThatUsesTheOutputLimitSaysSo(t *testing.T) {
	c := deployedModel
	c.MaxTokens = 700
	_, _, err := turnWithRecord(openRouterFixture(t, c, answers(200, `{"choices":[{"finish_reason":"length","message":{"content":null,"reasoning":"hm"}}]}`)))
	const want = "task failed: finish_reason length: reasoning used the output limit of 700 tokens before an answer"
	if _, detail := ClassifyFailure(err); detail != want {
		t.Errorf("detail = %q, want %q", detail, want)
	}
}

// A redirect would send the key and the prompt to a place that the policy does
// not name.
func TestAnOpenRouterCallFollowsNoRedirect(t *testing.T) {
	calls := 0
	a := openRouterFixture(t, deployedModel, func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	})
	if _, _, err := turnWithRecord(a); err == nil || calls != 1 {
		t.Errorf("%d calls, error %v; want one call and an error", calls, err)
	}
}

func TestOpenRouterContentCanBeParts(t *testing.T) {
	a := openRouterFixture(t, deployedModel, answers(200, `{"choices":[{"finish_reason":"length","message":{"content":[{"type":"text","text":"Hel"},{"type":"text","text":"lo"}]}}]}`))
	if answer, _, err := turnWithRecord(a); err != nil || answer != "Hello" {
		t.Errorf("Turn = %q, %v", answer, err)
	}
}

func TestOpenRouterCost(t *testing.T) {
	const qwen = "qwen/qwen4-35b-a3b"
	usage := func(in, cached, out int64, cost float64) openRouterUsage {
		u := openRouterUsage{PromptTokens: in, CompletionTokens: out, Cost: cost}
		u.PromptDetails.CachedTokens = cached
		return u
	}
	for name, c := range map[string]struct {
		model string
		usage openRouterUsage
		want  int64
	}{
		"reported":                     {qwen, usage(1, 0, 1, 0.0000612), 62},
		"reported in whole micros":     {qwen, usage(1, 0, 1, 0.000057), 57},
		"reported below one micro":     {qwen, usage(1, 0, 1, 1e-9), 1},
		"reported for another model":   {"other", usage(1e6, 0, 0, 0.5), 500_000},
		"from the prices":              {qwen, usage(1_000_000, 0, 1_000_000, 0), 210_000},
		"cached input is cheaper":      {qwen, usage(1_000_000, 1_000_000, 0, 0), 1500},
		"more cached than input":       {qwen, usage(1000, 5000, 0, 0), 2},
		"negative counts":              {qwen, usage(-5, -5, -5, -1), 1},
		"unknown model":                {"other", usage(1_000_000, 0, 1_000_000, 0), 24_000_000},
		"unknown model, cached prompt": {"other", usage(1_000_000, 1_000_000, 0, 0), 4_000_000},
		"absurd cost":                  {qwen, usage(1, 0, 1, 1e300), maxCounted},
	} {
		if got := c.usage.costMicros(c.model); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
}

// A provider that got the request can bill it, whatever the bridge gets back.
func TestACallWithoutUsageCostsItsMost(t *testing.T) {
	stop := make(chan struct{})
	hang := openRouterFixture(t, deployedModel, func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-stop
	})
	t.Cleanup(func() { close(stop) })
	hang.Timeout = 200 * time.Millisecond
	_, record, err := turnWithRecord(hang)
	if reason, _ := ClassifyFailure(err); reason != FailTimeout {
		t.Errorf("reason = %s (%v)", reason, err)
	}
	// 8192 output tokens at $0.18 for a million are 1475 micro-dollars.
	if record.costMicros < 1475 || record.costMicros >= turnReserveMicros {
		t.Errorf("a call that timed out costs %d", record.costMicros)
	}
	if _, record, _ := turnWithRecord(openRouterFixture(t, deployedModel, answers(200, "{"))); record.costMicros < 1475 {
		t.Errorf("a call with a broken response costs %d", record.costMicros)
	}

	// A refused call and one that did not leave the bridge cost nothing.
	if _, record, _ := turnWithRecord(openRouterFixture(t, deployedModel, answers(503, "{}"))); record.costMicros != 0 {
		t.Errorf("a refused call costs %d", record.costMicros)
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	gone := openRouterFixture(t, deployedModel, nil)
	gone.BaseURL = closed.URL
	_, record, err = turnWithRecord(gone)
	if reason, _ := ClassifyFailure(err); reason != FailAgentUnavailable || record.costMicros != 0 {
		t.Errorf("no connection: reason %s, cost %d (%v)", reason, record.costMicros, err)
	}
}

func TestTheOpenRouterKeyIsReadForEachCall(t *testing.T) {
	var keys []string
	a := openRouterFixture(t, deployedModel, func(w http.ResponseWriter, r *http.Request) {
		keys = append(keys, r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	})
	for _, key := range []string{"first", "second"} {
		if err := os.WriteFile(a.KeyFile, []byte(key+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := turnWithRecord(a); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"Bearer first", "Bearer second"}; !slices.Equal(keys, want) {
		t.Errorf("keys = %q, want %q", keys, want)
	}
	for _, empty := range []bool{true, false} {
		if empty {
			_ = os.WriteFile(a.KeyFile, []byte(" \n"), 0o600)
		} else {
			_ = os.Remove(a.KeyFile)
		}
		if _, _, err := turnWithRecord(a); err == nil {
			t.Error("a turn ran without a key")
		} else if reason, _ := ClassifyFailure(err); reason != FailAgentUnavailable {
			t.Errorf("reason = %s (%v)", reason, err)
		}
	}
	if len(keys) != 2 {
		t.Errorf("%d calls, want none without a key", len(keys))
	}
}

func TestPolicyReadsOpenRouterAndCostLimits(t *testing.T) {
	const base = `{"guilds":{"1":{}},"userLimit":{"count":5,"window":"10m"},"guildLimit":{"count":30,"window":"1h"},"globalLimit":{"count":200,"window":"24h"}`
	c, err := ParsePolicy([]byte(base + `}`))
	if err != nil || c.OpenRouter != nil || c.UserCostLimit != (CostLimit{}) || c.GlobalCostLimit != (CostLimit{}) {
		t.Fatalf("a policy without them = %+v, %v", c, err)
	}
	c, err = ParsePolicy([]byte(base + `,"userCostLimit":{"micros":100000,"window":"24h"},"globalCostLimit":{"micros":1000000,"window":"12h"},
		"openrouter":{"model":"qwen/qwen4-35b-a3b","systemPrompt":"You are Bosun.","maxTokens":8192,"reasoning":true,
			"provider":{"only":["primeintellect/flex"],"allowFallbacks":false}}}`))
	if err != nil {
		t.Fatal(err)
	}
	want := deployedModel
	want.MaxTokens = 8192
	if !reflect.DeepEqual(c.OpenRouter, &want) {
		t.Errorf("openrouter = %+v, want %+v", c.OpenRouter, want)
	}
	if c.UserCostLimit != (CostLimit{100000, 24 * time.Hour}) || c.GlobalCostLimit != (CostLimit{1000000, 12 * time.Hour}) {
		t.Errorf("cost limits = %+v, %+v", c.UserCostLimit, c.GlobalCostLimit)
	}
	for bad, name := range map[string]string{
		`"openrouter":{}`: "openrouter: model",
		`"openrouter":{"model":" ","systemPrompt":"s"}`:                              "openrouter: model",
		`"openrouter":{"model":"m"}`:                                                 "openrouter: systemPrompt",
		`"openrouter":{"model":"m","systemPrompt":"s","maxTokens":-1}`:               "openrouter: maxTokens",
		`"openrouter":{"model":"m","systemPrompt":"s","provider":{"only":["a",""]}}`: "openrouter: provider.only",
		`"userCostLimit":{}`:                                                         "userCostLimit: micros",
		`"userCostLimit":{"micros":-1,"window":"24h"}`:                               "userCostLimit: micros",
		`"userCostLimit":{"micros":1}`:                                               "userCostLimit: bad window",
		`"globalCostLimit":{"micros":1,"window":"0s"}`:                               "globalCostLimit: bad window",
		`"globalCostLimit":{"micros":1,"window":"-1h"}`:                              "globalCostLimit: bad window",
		`"globalCostLimit":{"micros":1,"window":"2161h"}`:                            "globalCostLimit: window",
		`"globalCostLimit":{"micros":0.5,"window":"24h"}`:                            "policy:",
	} {
		if _, err := ParsePolicy([]byte(base + "," + bad + "}")); err == nil || !strings.HasPrefix(err.Error(), name) {
			t.Errorf("%s: %v, want an error of %q", bad, err, name)
		}
	}
}

const testReasoning = `[{"type":"reasoning.encrypted","data":"opaque","index":0}]`

// callsTools is a response that calls tools. Each call is a name and its
// arguments, and message has more fields of the message.
func callsTools(message string, calls ...[2]string) string {
	var list []string
	for i, c := range calls {
		args, _ := json.Marshal(c[1])
		list = append(list, fmt.Sprintf(`{"id":"c%d","type":"function","function":{"name":%q,"arguments":%s}}`, i, c[0], args))
	}
	return `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant",` + message + `"tool_calls":[` + strings.Join(list, ",") + `]}}],
		"usage":{"prompt_tokens":100,"completion_tokens":10,"prompt_tokens_details":{"cached_tokens":50},"cost":0.00001}}`
}

func says(text string) string {
	return `{"choices":[{"finish_reason":"stop","message":{"content":"` + text + `"}}],"usage":{"prompt_tokens":300,"completion_tokens":20,"cost":0.00002}}`
}

type sentRequest struct {
	Messages []struct {
		Role             string               `json:"role"`
		Content          json.RawMessage      `json:"content"`
		ToolCalls        []openRouterToolCall `json:"tool_calls"`
		ToolCallID       string               `json:"tool_call_id"`
		ReasoningDetails json.RawMessage      `json:"reasoning_details"`
	} `json:"messages"`
	Tools      []openRouterTool `json:"tools"`
	ToolChoice string           `json:"tool_choice"`
	Provider   struct {
		DataCollection string `json:"data_collection"`
	} `json:"provider"`
	hasTools bool
}

// result is the text of the tool result at index i.
func (r sentRequest) result(t *testing.T, i int) string {
	t.Helper()
	var text string
	if err := json.Unmarshal(r.Messages[i].Content, &text); err != nil || r.Messages[i].Role != "tool" {
		t.Fatalf("message %d is no tool result: %+v (%v)", i, r.Messages[i], err)
	}
	return text
}

// scriptedOpenRouter is an agent whose API gives the responses in order, and then the
// last one again. It keeps each request.
func scriptedOpenRouter(t *testing.T, tools *Bridge, responses ...string) (*OpenRouterAgent, *[]sentRequest) {
	t.Helper()
	var sent []sentRequest
	a := openRouterFixture(t, deployedModel, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req sentRequest
		if err := json.Unmarshal(body, &req); err != nil {
			t.Error(err)
		}
		req.hasTools = strings.Contains(string(body), `"tools":`)
		sent = append(sent, req)
		_, _ = io.WriteString(w, responses[min(len(sent), len(responses))-1])
	})
	a.Tools = tools
	return a, &sent
}

func openPlaceA() turnplace.Place { return turnplace.Place{Server: placeGuildA, Channel: openA} }

// peerTurn runs a turn of an open channel in server A that has only the pack of the
// peer tools.
func peerTurn(t *testing.T, a *OpenRouterAgent) (string, *turnRecord, error) {
	t.Helper()
	record := &turnRecord{}
	ctx := withTurnPlace(context.WithValue(t.Context(), turnRecordKey{}, record), openPlaceA())
	ctx = withToolTurn(ctx, toolTurn{guildID: placeGuildA, channelID: openA})
	answer, err := a.Turn(ctx, "99", "hello?")
	return answer, record, err
}

// The whole way: a member's message, two tool calls, the answer of the other
// server and the reply, with the cost of both turns on the member.
// invariant: HOME-2791-1
// invariant: HOME-2791-2
// invariant: HOME-2799-1
// invariant: HOME-2799-2
func TestAnOpenRouterTurnAsksALinkedServer(t *testing.T) {
	f := newPeers(t, "")
	asker, asked := scriptedOpenRouter(t, f.b, loads("peers"),
		callsTools(`"content":null,"reasoning_details":`+testReasoning+`,`, [2]string{"peers_list", ""}),
		callsTools(`"content":"","reasoning_details":null,`, [2]string{"peer_ask", toolArgs(placeGuildB, "question", "Where is the heron?")}),
		says("They saw it at the lake."))
	answerer, answered := scriptedOpenRouter(t, nil, says("At the lake."))
	f.b.Agent, f.b.PeerAgent = asker, answerer
	store := &fakeUsage{}
	f.b.Costs = NewCostLimiter(Config{UserCostLimit: CostLimit{100_000, 24 * time.Hour}, GlobalCostLimit: CostLimit{100_000, 24 * time.Hour}}, store, quiet)
	f.b.Costs.Now = f.b.Now
	if err := f.b.Costs.sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	m := tagged("1", "ask b about the heron")
	m.GuildID, m.ChannelID = placeGuildA, openA
	if ok, _ := f.b.Costs.Reserve(f.b.now(), m.ID, m.Author.ID, false); !ok {
		t.Fatal("no room for the turn")
	}
	f.b.Turn(t.Context(), m)

	if len(*asked) != 4 || len(*answered) != 1 {
		t.Fatalf("%d calls of the asker and %d of the answerer, want 4 and 1", len(*asked), len(*answered))
	}
	for i, r := range *asked {
		var names []string
		for _, tool := range r.Tools {
			names = append(names, tool.Function.Name)
			if tool.Type != "function" || tool.Function.Description == "" || !json.Valid(tool.Function.Parameters) {
				t.Errorf("tool %+v", tool)
			}
		}
		want := []string{"memory_recall", "tools_enable", "peers_list", "peer_ask", "peer_post"}
		if i == 0 {
			want = want[:2] // The model has not loaded the pack yet.
		}
		if !slices.Equal(names, want) || r.Provider.DataCollection != "deny" {
			t.Errorf("call %d: tools %q, data collection %q", i, names, r.Provider.DataCollection)
		}
	}
	if r := (*answered)[0]; r.hasTools || r.Provider.DataCollection != "deny" {
		t.Errorf("the turn that answers: tools %t, data collection %q", r.hasTools, r.Provider.DataCollection)
	}
	last := (*asked)[3]
	var roles []string
	for _, msg := range last.Messages {
		roles = append(roles, msg.Role)
	}
	if !slices.Equal(roles, []string{"system", "user", "assistant", "tool", "assistant", "tool", "assistant", "tool"}) {
		t.Fatalf("roles %q", roles)
	}
	first, second := last.Messages[4], last.Messages[6]
	if string(first.Content) != "null" || string(first.ReasoningDetails) != testReasoning || len(first.ToolCalls) != 1 ||
		first.ToolCalls[0].Type != "function" || first.ToolCalls[0].Function.Arguments != "{}" {
		t.Errorf("first tool call goes back as %+v", first)
	}
	if string(second.Content) != `""` || second.ReasoningDetails != nil {
		t.Errorf("second tool call goes back as %+v", second)
	}
	if id := last.Messages[5].ToolCallID; id == "" || id != first.ToolCalls[0].ID || !strings.Contains(last.result(t, 5), `"guild_id":"`+placeGuildB+`"`) {
		t.Errorf("peers_list gave %+v", last.Messages[5])
	}
	if got := last.result(t, 7); !strings.Contains(got, `"answer":"At the lake."`) || !strings.Contains(got, `"untrusted":true`) {
		t.Errorf("peer_ask gave %s", got)
	}
	if len(f.posts.bodies) == 0 || !strings.Contains(f.posts.bodies[len(f.posts.bodies)-1], "They saw it at the lake.") {
		t.Errorf("posts %q", f.posts.bodies)
	}

	if err := f.b.Costs.sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows := store.saved()
	if len(rows) != 2 || len(f.b.Costs.held) != 0 {
		t.Fatalf("rows %+v, held %+v", rows, f.b.Costs.held)
	}
	for i := range rows {
		if rows[i].AttemptID == "" {
			t.Error("a row has no attempt")
		}
		rows[i].AttemptID = ""
	}
	if !strings.HasPrefix(rows[0].MessageID, "peer-") {
		t.Errorf("the ask has message %q", rows[0].MessageID)
	}
	if want := (archive.TurnUsage{
		At: f.b.now(), UserID: "u1", GuildID: placeGuildB, MessageID: rows[0].MessageID, Kind: "peer_ask", Model: deployedModel.Model,
		InputTokens: 300, OutputTokens: 20, CostMicros: 20,
	}); rows[0] != want {
		t.Errorf("the ask cost %+v, want %+v", rows[0], want)
	}
	if want := (archive.TurnUsage{
		At: f.b.now(), UserID: "u1", GuildID: placeGuildA, ChannelID: openA, MessageID: "1", Kind: "turn", Model: deployedModel.Model,
		InputTokens: 600, OutputTokens: 50, CostMicros: 50,
	}); rows[1] != want {
		t.Errorf("the turn cost %+v, want %+v", rows[1], want)
	}

	// One sum for all calls, and no text.
	var line string
	for l := range strings.Lines(f.log.String()) {
		if strings.Contains(l, `msg="discord turn"`) {
			line = strings.TrimSpace(l)
		}
	}
	if !strings.HasSuffix(line, " input_tokens=600 output_tokens=50 cache_read_tokens=150 cost_micros=50") || strings.Count(line, "input_tokens") != 1 {
		t.Errorf("log line %q", line)
	}
	if out := f.log.String(); strings.Contains(out, "heron") || strings.Contains(out, "lake") {
		t.Errorf("the log holds text of the turn: %s", out)
	}
}

// invariant: HOME-2791-1
func TestOnlyAnOpenOpenRouterTurnOfALinkedServerGetsTools(t *testing.T) {
	f, off := newPeers(t, ""), newPeers(t, "")
	off.b.Config.OpenRouter.Peers = false
	place := func(p turnplace.Place) func(context.Context) context.Context {
		return func(ctx context.Context) context.Context { return withTurnPlace(ctx, p) }
	}
	for name, c := range map[string]struct {
		peers *Bridge
		in    func(context.Context) context.Context
		tools bool
	}{
		"open":                   {f.b, place(openPlaceA()), true},
		"private":                {f.b, place(turnplace.Place{Server: placeGuildA, Channel: closedA, Private: true}), false},
		"unknown place":          {f.b, place(turnplace.Place{}), false},
		"no place":               {f.b, func(ctx context.Context) context.Context { return ctx }, false},
		"a server without links": {f.b, place(turnplace.Place{Server: placeGuildC, Channel: openA}), false},
		"peer tools off":         {off.b, place(openPlaceA()), false},
		"no tools":               {nil, place(openPlaceA()), false},
	} {
		// A tool call that the turn may not make runs nothing.
		post := callsTools(`"content":"text",`, [2]string{"peer_post", toolArgs(placeGuildB, "message", "hi")})
		responses := []string{post, says("done")}
		if c.tools {
			responses = []string{loads("peers"), post, says("done")}
		}
		a, sent := scriptedOpenRouter(t, c.peers, responses...)
		var left time.Duration
		a.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			if end, ok := r.Context().Deadline(); ok && left == 0 {
				left = time.Until(end)
			}
			return http.DefaultTransport.RoundTrip(r)
		})}
		posts := len(f.posts.paths)
		answer, err := a.Turn(c.in(t.Context()), "99", "hi")
		want, calls, sentPosts, timeout := "text", 1, 0, 2*time.Minute
		if c.tools {
			want, calls, sentPosts, timeout = "done", 3, 1, 3*time.Minute
		}
		if err != nil || answer != want || len(*sent) != calls || (*sent)[0].hasTools != c.tools || len(f.posts.paths)-posts != sentPosts {
			t.Errorf("%s: %q, %v after %d calls, tools %t, %d posts", name, answer, err, len(*sent), (*sent)[0].hasTools, len(f.posts.paths)-posts)
		}
		if left > timeout || left < timeout-30*time.Second {
			t.Errorf("%s: the turn has %s, want %s", name, left, timeout)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTheLastCallOfAToolTurnForbidsTools(t *testing.T) {
	f := newPeers(t, "")
	a, sent := scriptedOpenRouter(t, f.b, loads("peers"), callsTools(`"content":"This is what I have.",`, [2]string{"peers_list", "{}"}))
	answer, record, err := peerTurn(t, a)
	if err != nil || answer != "This is what I have." || len(*sent) != 7 {
		t.Fatalf("%q, %v after %d calls", answer, err, len(*sent))
	}
	for i, r := range *sent {
		wantChoice := ""
		if i == 6 { // Six, and one for the pack.
			wantChoice = "none"
		}
		if !r.hasTools || r.ToolChoice != wantChoice || r.Provider.DataCollection != "deny" {
			t.Errorf("call %d: tools %t, tool_choice %q, data collection %q", i+1, r.hasTools, r.ToolChoice, r.Provider.DataCollection)
		}
	}
	if record.costMicros != 70 || record.inputTokens != 700 {
		t.Errorf("record %+v", record)
	}
}

func TestOneMessageRunsAtMostFourTools(t *testing.T) {
	f := newPeers(t, "")
	post := [2]string{"peer_post", toolArgs(placeGuildB, "message", "hi")}
	a, sent := scriptedOpenRouter(t, f.b, loads("peers"), callsTools("", post, post, post, post, post, post), says("done"))
	if answer, _, err := peerTurn(t, a); err != nil || answer != "done" {
		t.Fatalf("%q, %v", answer, err)
	}
	if len(f.posts.paths) != 4 {
		t.Errorf("%d posts, want 4", len(f.posts.paths))
	}
	r := (*sent)[2]
	if len(r.Messages) != 11 || len(r.Messages[4].ToolCalls) != 6 {
		t.Fatalf("messages %+v", r.Messages)
	}
	for i := range 6 {
		if got := r.result(t, 5+i); strings.Contains(got, `"error":"Not run`) != (i >= 4) || r.Messages[5+i].ToolCallID != r.Messages[4].ToolCalls[i].ID {
			t.Errorf("result %d: %s", i, got)
		}
	}
}

// Each wrong call gives the model an error, and the turn goes on. The log has
// only fixed words.
// invariant: HOME-2791-1
func TestAWrongToolCallGivesTheModelAnError(t *testing.T) {
	for name, c := range map[string]struct{ tool, args, sentBack, want, reason string }{
		"unknown tool":    {"heron_tool", `{}`, `{}`, "Unknown tool", "unknown_tool"},
		"broken JSON":     {"peer_ask", `{"guild":"heron`, `{}`, "Invalid arguments", "bad_arguments"},
		"no object":       {"peer_ask", `"heron"`, `{}`, "Invalid arguments", "bad_arguments"},
		"another source":  {"peer_ask", `{"guild":"heron","question":"hi","from_guild":"x"}`, `{"guild":"heron","question":"hi","from_guild":"x"}`, "unknown field", "bad_arguments"},
		"unlinked server": {"peer_ask", toolArgs("heron", "question", "hi"), toolArgs("heron", "question", "hi"), "not linked", "not_linked"},
	} {
		f := newPeers(t, "")
		a, sent := scriptedOpenRouter(t, f.b, loads("peers"), callsTools("", [2]string{c.tool, c.args}), says("done"))
		if answer, _, err := peerTurn(t, a); err != nil || answer != "done" {
			t.Errorf("%s: %q, %v", name, answer, err)
			continue
		}
		var got map[string]string
		if err := json.Unmarshal([]byte((*sent)[2].result(t, 5)), &got); err != nil || !strings.Contains(got["error"], c.want) {
			t.Errorf("%s: %v, %v", name, got, err)
		}
		if back := (*sent)[2].Messages[4].ToolCalls[0].Function.Arguments; back != c.sentBack {
			t.Errorf("%s: arguments go back as %s", name, back)
		}
		if out := f.log.String(); strings.Contains(out, "heron") || !strings.Contains(out, "reason="+c.reason) || !strings.Contains(out, "guild="+placeGuildA) {
			t.Errorf("%s: log %s", name, out)
		}
		if len(f.agent.prompts) != 0 {
			t.Errorf("%s: the ask ran", name)
		}
	}
}

func TestARefusalEndsAToolTurn(t *testing.T) {
	post := [2]string{"peer_post", toolArgs(placeGuildB, "message", "hi")}
	filtered := strings.Replace(callsTools(`"content":"`+leaked+`",`, post), `"tool_calls","message"`, `"content_filter","message"`, 1)
	for name, bad := range map[string]string{
		"refusal":        callsTools(`"content":"`+leaked+`","refusal":"`+leaked+`",`, post),
		"content filter": filtered,
	} {
		for step, responses := range map[int][]string{1: {bad}, 2: {loads("peers"), bad}} {
			f := newPeers(t, "")
			a, sent := scriptedOpenRouter(t, f.b, responses...)
			answer, record, err := peerTurn(t, a)
			if reason, _ := ClassifyFailure(err); err == nil || reason != FailPolicyBlock || answer != "" || strings.Contains(err.Error(), "quoted") {
				t.Errorf("%s in step %d: %q, %v", name, step, answer, err)
			}
			if len(*sent) != step || len(f.posts.paths) != 0 || record.costMicros != int64(10*step) {
				t.Errorf("%s in step %d: %d calls, %d posts, cost %d", name, step, len(*sent), len(f.posts.paths), record.costMicros)
			}
		}
	}
}

// A call without usage in a tool turn adds its highest cost to the known ones.
func TestAToolTurnSumsKnownAndEstimatedCosts(t *testing.T) {
	f := newPeers(t, "")
	a, _ := scriptedOpenRouter(t, f.b, loads("peers"), `{"choices":[{"message":{"content":"done"}}]}`)
	_, record, err := peerTurn(t, a)
	if err != nil {
		t.Fatal(err)
	}
	want := []slog.Attr{
		slog.Int64("input_tokens", 100), slog.Int64("output_tokens", 10), slog.Int64("cache_read_tokens", 50),
		slog.Int64("cost_micros", record.costMicros), slog.Bool("cost_estimated", true),
	}
	if record.costMicros < 10+1475 || !slices.EqualFunc(record.tokens, want, slog.Attr.Equal) {
		t.Errorf("cost %d, attributes %v", record.costMicros, record.tokens)
	}
}

func TestDuplicateToolCallIDDoesNotRunTwice(t *testing.T) {
	f := newPeers(t, "")
	postArgs, _ := json.Marshal(toolArgs(placeGuildB, "message", "hello"))
	// Call 0 and Call 1 share id "dup"; Call 2 has empty id while Call 3 claims "call_2_2".
	dupResp := fmt.Sprintf(`{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[
		{"id":"dup","type":"function","function":{"name":"peer_post","arguments":%s}},
		{"id":"dup","type":"function","function":{"name":"peer_post","arguments":%s}},
		{"id":"","type":"function","function":{"name":"peers_list","arguments":"{}"}},
		{"id":"call_2_2","type":"function","function":{"name":"peers_list","arguments":"{}"}}
	]}}],"usage":{"prompt_tokens":100,"completion_tokens":10,"cost":0.00001}}`, postArgs, postArgs)
	a, sent := scriptedOpenRouter(t, f.b, loads("peers"), dupResp, says("done"))
	if answer, _, err := peerTurn(t, a); err != nil || answer != "done" {
		t.Fatalf("%q, %v", answer, err)
	}
	if len(f.posts.paths) != 1 {
		t.Fatalf("%d posts, want 1 (duplicate call must not run)", len(f.posts.paths))
	}
	r := (*sent)[2]
	if len(r.Messages) != 9 || len(r.Messages[4].ToolCalls) != 4 {
		t.Fatalf("messages %+v", r.Messages)
	}
	ids := map[string]bool{}
	for i, tc := range r.Messages[4].ToolCalls {
		if tc.ID == "" || ids[tc.ID] {
			t.Errorf("tool call %d has empty or colliding id %q", i, tc.ID)
		}
		ids[tc.ID] = true
		if r.Messages[5+i].ToolCallID != tc.ID {
			t.Errorf("result %d id %q != call id %q", i, r.Messages[5+i].ToolCallID, tc.ID)
		}
	}
	if got := r.result(t, 6); !strings.Contains(got, `"error":"Duplicate tool call id`) {
		t.Errorf("duplicate call result = %s", got)
	}
	if got := r.result(t, 7); !strings.Contains(got, `"guild_id":"`+placeGuildB+`"`) {
		t.Errorf("empty-id call result = %s", got)
	}
	if got := r.result(t, 8); !strings.Contains(got, `"guild_id":"`+placeGuildB+`"`) {
		t.Errorf("colliding-id call result = %s", got)
	}
}

func TestExpiredTurnStopsDispatchingTools(t *testing.T) {
	f := newPeers(t, "")
	f.b.Config.PeerPostLimit = Limit{Count: 1, Window: time.Hour}
	ctx, cancel := context.WithCancel(t.Context())
	f.b.PeerAgent = fakePeerAgent{run: func(context.Context, string, string) (string, error) {
		cancel()
		return "", context.Canceled
	}}
	a, sent := scriptedOpenRouter(t, f.b, loads("peers"),
		callsTools("",
			[2]string{"peer_ask", toolArgs(placeGuildB, "question", "hi")},
			[2]string{"peer_post", toolArgs(placeGuildB, "message", "should not run")},
		),
		says("unreachable"))
	record := &turnRecord{}
	turnCtx := withTurnPlace(context.WithValue(ctx, turnRecordKey{}, record), openPlaceA())
	if _, err := a.Turn(turnCtx, "99", "hi"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(*sent) != 2 || len(f.posts.paths) != 0 {
		t.Fatalf("%d calls, %d posts", len(*sent), len(f.posts.paths))
	}
	// PeerPostLimit must remain untouched because the second tool was never dispatched.
	if _, err := f.b.PeerPost(t.Context(), placeGuildA, placeGuildB, "", "still allowed"); err != nil {
		t.Fatalf("PeerPost after canceled turn: %v", err)
	}
}

func TestPeerPostFailureDoesNotLogErrorBody(t *testing.T) {
	f := newPeers(t, "")
	f.b.Replies = errReplies{err: &HTTPError{Status: http.StatusBadRequest, Body: `{"content":"secret heron text"}`}}
	if _, err := f.b.PeerPost(t.Context(), placeGuildA, placeGuildB, "", "secret heron text"); err == nil {
		t.Fatal("expected error")
	}
	out := f.log.String()
	if !strings.Contains(out, "status=400") {
		t.Errorf("log missing status=400: %s", out)
	}
	if strings.Contains(out, "heron") {
		t.Errorf("log leaked response body: %s", out)
	}
}

type fakePeerAgent struct {
	run func(context.Context, string, string) (string, error)
}

func (a fakePeerAgent) Turn(ctx context.Context, id, prompt string) (string, error) {
	return a.run(ctx, id, prompt)
}

type errReplies struct{ err error }

func (r errReplies) Send(context.Context, string, Reply) error { return r.err }

func TestAnOpenRouterPromptHasPartsOnlyWithImages(t *testing.T) {
	png := TurnImage{MediaType: "image/png", Data: []byte{0xfb, 0xff}}
	webp := TurnImage{MediaType: "image/webp", Data: []byte("w")}
	bad := []TurnImage{{MediaType: "image/svg+xml", Data: []byte("<svg>")}, {MediaType: "image/png"}, {Data: []byte("x")}}
	const pngPart, webpPart = `{"type":"image_url","image_url":{"url":"data:image/png;base64,+/8="}}`, `{"type":"image_url","image_url":{"url":"data:image/webp;base64,dw=="}}`
	for name, c := range map[string]struct {
		images []TurnImage
		want   string
	}{
		"no image":       {nil, `"hello?"`},
		"no valid image": {bad, `"hello?"`},
		"one":            {[]TurnImage{png}, `[{"type":"text","text":"hello?"},` + pngPart + `]`},
		"in order":       {[]TurnImage{webp, bad[0], png}, `[{"type":"text","text":"hello?"},` + webpPart + `,` + pngPart + `]`},
	} {
		a, sent := scriptedOpenRouter(t, nil, says("done"))
		if _, err := a.Turn(withTurnImages(t.Context(), c.images), "99", "hello?"); err != nil {
			t.Fatal(err)
		}
		if got := string((*sent)[0].Messages[1].Content); got != c.want {
			t.Errorf("%s: content = %s\nwant %s", name, got, c.want)
		}
	}
}

func TestUnknownCostBoundsAttachedImages(t *testing.T) {
	big := TurnImage{MediaType: "image/png", Data: bytes.Repeat([]byte{0x42}, 1_000_000)}
	cfg := OpenRouterConfig{Model: "qwen/qwen4-35b-a3b", SystemPrompt: "You are Bosun.", MaxTokens: 8192}
	req := cfg.request("hello?", big, big)
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	tokens := req.unknownInputTokens(len(body))
	// Must count each image at unknownImageTokens, not its ~1.33M base64 bytes.
	if tokens < 2*unknownImageTokens || tokens > 2*unknownImageTokens+1000 {
		t.Fatalf("unknownInputTokens = %d (body %d bytes)", tokens, len(body))
	}
	var rec turnRecord
	rec.unknownCost(req, tokens)
	// 2 images (~32.8K input tokens at $0.03/M = ~$0.001) + 8192 output ($0.18/M = ~$0.0015) = ~$0.0025,
	// well under $0.01 (whereas raw base64 bytes would charge ~$0.08+).
	if rec.costMicros <= 0 || rec.costMicros > 5000 {
		t.Fatalf("costMicros = %d, want (0, 5000]", rec.costMicros)
	}
}
