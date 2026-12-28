package discord

import (
	"context"
	"encoding/json"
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
		"no content":           {200, choice(`{"finish_reason":"stop","message":{"content":" "}}`), FailUnknown},
		"reasoning used it up": {200, choice(`{"finish_reason":"length","message":{"content":null}}`), FailUnknown},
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
