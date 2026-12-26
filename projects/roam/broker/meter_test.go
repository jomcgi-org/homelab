package broker

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
)

const (
	meteredModel = "anthropic/claude-sonnet-5.6"
	meteredBody  = `{"model":"anthropic/claude-sonnet-5.6","max_tokens":1000,"messages":[]}`
)

// meshStub is the meter API of the session mesh.
type meshStub struct {
	*httptest.Server
	mu      sync.Mutex
	auth    []string
	admits  []map[string]any
	settles []map[string]any
	// admit and settle answer a request in place of the default.
	admit, settle func(w http.ResponseWriter, n int)
}

func newMeshStub(t *testing.T) *meshStub {
	t.Helper()
	m := &meshStub{}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		m.auth = append(m.auth, r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/.mesh/meter/admit":
			m.admits = append(m.admits, body)
			if m.admit != nil {
				m.admit(w, len(m.admits))
				return
			}
			_, _ = io.WriteString(w, `{"allowed":true,"handle":"reservation-1","granted_units":1}`)
		case "/.mesh/meter/settle":
			m.settles = append(m.settles, body)
			if m.settle != nil {
				m.settle(w, len(m.settles))
				return
			}
			_, _ = io.WriteString(w, `{"status":"settled"}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	t.Cleanup(m.Close)
	return m
}

func answer(status int, body string) func(http.ResponseWriter, int) {
	return func(w http.ResponseWriter, _ int) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

type upstreamStub struct {
	*httptest.Server
	mu    sync.Mutex
	calls int
}

func newUpstreamStub(t *testing.T, handler http.HandlerFunc) *upstreamStub {
	t.Helper()
	u := &upstreamStub{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.calls++
		u.mu.Unlock()
		_, _ = io.Copy(io.Discard, r.Body)
		handler(w, r)
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *upstreamStub) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls
}

func meteredConfig(t *testing.T, meshURL, upstreamURL string) Config {
	return Config{
		UpstreamBaseURL:     upstreamURL + "/api",
		KeyFile:             writeTempKey(t, "or-key"),
		AllowedModels:       []string{meteredModel},
		ActorVerifier:       fakeVerifier{id: actorjwt.Identity{Atespace: "live-apps", ActorName: "pulse", ActorUID: "uid-1"}},
		ActorAtespaces:      []string{"live-apps"},
		ActorMeterURL:       meshURL + "/.mesh/meter",
		ActorMeterTokenFile: writeTempKey(t, "mesh-token"),
		Logger:              slog.New(slog.DiscardHandler),
	}
}

func meteredBroker(t *testing.T, meshURL, upstreamURL string) *Broker {
	t.Helper()
	b, err := New(meteredConfig(t, meshURL, upstreamURL))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func actorRequest(body string, handles ...string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/messages", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer actor")
	for _, h := range handles {
		req.Header.Add("x-mesh-charge-handle", h)
	}
	return req
}

func call(b *Broker, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	b.ActorHandler().ServeHTTP(rec, req)
	return rec
}

func drained(t *testing.T, b *Broker) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := b.Drain(ctx); err != nil {
		t.Fatal(err)
	}
}

// settlement returns the only settlement after the broker has drained.
func settlement(t *testing.T, b *Broker, m *meshStub) map[string]any {
	t.Helper()
	drained(t, b)
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.settles) != 1 {
		t.Fatalf("settlements = %v, want one", m.settles)
	}
	return m.settles[0]
}

func jsonAnswer(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}
}

func TestActorMeterSettlesAJSONAnswerAtItsCost(t *testing.T) {
	const body = `{"id":"msg_1","usage":{"input_tokens":100,"output_tokens":50,"cache_read_input_tokens":1000,"cache_creation_input_tokens":200}}`
	mesh := newMeshStub(t)
	upstream := newUpstreamStub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(chargeHandleHeader) != "" {
			t.Error("the charge handle reached OpenRouter")
		}
		jsonAnswer(body)(w, r)
	})
	b := meteredBroker(t, mesh.URL, upstream.URL)
	req := actorRequest(meteredBody, "handle_1-a")
	req.Header.Set("Traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	if rec := call(b, req); rec.Code != http.StatusOK || rec.Body.String() != body {
		t.Fatalf("answer = %d %s", rec.Code, rec.Body)
	}

	settled := settlement(t, b, mesh)
	// 100*2 + 50*10 + 1000*0.1 + 200*2.5
	tokens, _ := settled["tokens"].(map[string]any)
	if settled["handle"] != "reservation-1" || settled["actual_units"] != 1300.0 || settled["uncertain"] != nil ||
		tokens["input_tokens"] != 1300.0 || tokens["cached_tokens"] != 1000.0 || tokens["output_tokens"] != 50.0 {
		t.Fatalf("settlement = %v", settled)
	}
	admitted := mesh.admits[0]
	id, _ := admitted["request_id"].(string)
	if len(id) < 20 {
		t.Fatalf("request_id = %q", id)
	}
	delete(admitted, "request_id")
	raw, _ := json.Marshal(admitted)
	// 256 input tokens at the 1h cache-write price (4) and 1000 output tokens (10).
	want := `{"activation_id":"uid-1","actor_uid":"uid-1","charge_handle":"handle_1-a",` +
		`"cost_basis":{"credential_source":"openrouter","model":"anthropic/claude-sonnet-5.6"},` +
		`"estimated_units":11024,"session_id":"pulse","trace_id":"0af7651916cd43dd8448eb211c80319c",` +
		`"ttl_seconds":3600,"unit_kind":"provider_cash_exposure"}`
	if string(raw) != want {
		t.Fatalf("admission = %s\nwant %s", raw, want)
	}
	for _, auth := range mesh.auth {
		if auth != "Bearer mesh-token" {
			t.Fatalf("mesh credential = %q", auth)
		}
	}
}

const (
	sseStart = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":100,\"output_tokens\":1,\"cache_read_input_tokens\":1000}}}\n\n"
	sseText  = "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"message_stop\"}}\n\n"
	sseDelta = "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":50}}\n\n"
	sseStop  = "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
)

func sseAnswer(events ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		for _, e := range events {
			_, _ = io.WriteString(w, e)
			w.(http.Flusher).Flush()
		}
	}
}

func TestActorMeterSettlesAStreamAtItsCost(t *testing.T) {
	mesh := newMeshStub(t)
	long := "data: \"" + strings.Repeat("message_", maxUsageLine/4) + "\"\n\n"
	multilineStart := "event: message_start\ndata: {\"type\":\"message_start\",\ndata: \"message\":{\"usage\":{\"input_tokens\":100,\"output_tokens\":1,\"cache_read_input_tokens\":1000}}}\n\n"
	upstream := newUpstreamStub(t, sseAnswer(multilineStart, sseText, long, sseDelta, sseStop))
	b := meteredBroker(t, mesh.URL, upstream.URL)
	if rec := call(b, actorRequest(meteredBody, "h")); rec.Body.String() != multilineStart+sseText+long+sseDelta+sseStop {
		t.Fatal("the stream changed")
	}
	// 100*2 + 1000*0.1 + 50*10
	if settled := settlement(t, b, mesh); settled["actual_units"] != 800.0 {
		t.Fatalf("settlement = %v", settled)
	}
}

func TestActorMeterKeepsTheEstimateOfAnUnknownCost(t *testing.T) {
	malformedStart := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":\n\n"
	startNoInput := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"output_tokens\":1}}}\n\n"
	for name, handler := range map[string]http.HandlerFunc{
		"stream without its end":       sseAnswer(sseStart, sseText),
		"stream without a usage":       sseAnswer(sseStart, sseText, sseStop),
		"stream without message_start": sseAnswer(sseText, sseDelta, sseStop),
		"stream with malformed start":  sseAnswer(malformedStart, sseDelta, sseStop),
		"stream start without input":   sseAnswer(startNoInput, sseDelta, sseStop),
		"aborted stream": func(w http.ResponseWriter, r *http.Request) {
			sseAnswer(sseStart, sseText)(w, r)
			panic(http.ErrAbortHandler)
		},
		"no answer":        func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
		"no usage":         jsonAnswer(`{"id":"msg_1"}`),
		"empty usage":      jsonAnswer(`{"usage":{}}`),
		"json input only":  jsonAnswer(`{"usage":{"input_tokens":100}}`),
		"json output only": jsonAnswer(`{"usage":{"output_tokens":50}}`),
		"negative usage":   jsonAnswer(`{"usage":{"input_tokens":-5,"output_tokens":9}}`),
		"cut JSON":         jsonAnswer(`{"usage":{"input_tokens":5`),
		"huge JSON":        jsonAnswer(`{"usage":{"input_tokens":5,"output_tokens":5},"x":"` + strings.Repeat("a", maxUsageJSON) + `"}`),
	} {
		t.Run(name, func(t *testing.T) {
			mesh := newMeshStub(t)
			b := meteredBroker(t, mesh.URL, newUpstreamStub(t, handler).URL)
			call(b, actorRequest(meteredBody, "h"))
			settled := settlement(t, b, mesh)
			if _, ok := settled["actual_units"]; ok || settled["uncertain"] != true {
				t.Fatalf("settlement = %v", settled)
			}
		})
	}
}

func TestActorMeterDoesNotChargeAFailedCall(t *testing.T) {
	gone := httptest.NewServer(nil)
	gone.Close()
	failing := func(status int) string {
		return newUpstreamStub(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"usage":{"input_tokens":5}}`)
		}).URL
	}
	for name, tc := range map[string]struct {
		upstream string
		want     int
	}{
		"server error": {failing(500), 500},
		"refused":      {failing(429), 429},
		"unreachable":  {gone.URL, 502},
	} {
		t.Run(name, func(t *testing.T) {
			mesh := newMeshStub(t)
			b := meteredBroker(t, mesh.URL, tc.upstream)
			if rec := call(b, actorRequest(meteredBody, "h")); rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
			if settled := settlement(t, b, mesh); settled["actual_units"] != 0.0 || settled["uncertain"] != nil {
				t.Fatalf("settlement = %v", settled)
			}
		})
	}
}

func TestActorMeterRefusesBeforeTheProvider(t *testing.T) {
	for name, tc := range map[string]struct {
		admit func(http.ResponseWriter, int)
		want  int
		code  string
		lost  bool // the mesh can hold a reservation
	}{
		"budget":        {answer(402, `{"allowed":false}`), 402, "user_budget_exceeded", false},
		"handle":        {answer(403, `{"error":"invalid_charge_handle"}`), 403, "invalid_charge_handle", false},
		"credential":    {answer(401, ""), 503, "meter_unavailable", false},
		"outage":        {answer(503, ""), 503, "meter_unavailable", true},
		"not JSON":      {answer(200, "ok"), 503, "meter_unavailable", true},
		"not allowed":   {answer(200, "{}"), 503, "meter_unavailable", true},
		"redirect":      {answer(307, ""), 503, "meter_unavailable", true},
		"no answer":     {func(http.ResponseWriter, int) { panic(http.ErrAbortHandler) }, 503, "meter_unavailable", true},
		"partial reply": {func(w http.ResponseWriter, _ int) { w.Header().Set("Content-Length", "9"); w.WriteHeader(200) }, 503, "meter_unavailable", true},
	} {
		t.Run(name, func(t *testing.T) {
			mesh := newMeshStub(t)
			mesh.admit = tc.admit
			upstream := newUpstreamStub(t, jsonAnswer(`{}`))
			b := meteredBroker(t, mesh.URL, upstream.URL)
			rec := call(b, actorRequest(meteredBody, "h"))
			if rec.Code != tc.want || !strings.Contains(rec.Body.String(), `"`+tc.code+`"`) {
				t.Fatalf("answer = %d %s", rec.Code, rec.Body)
			}
			if upstream.count() != 0 {
				t.Fatal("a refused call reached OpenRouter")
			}
			if tc.lost {
				settled := settlement(t, b, mesh)
				if len(settled) != 1 || settled["idempotency_key"] != mesh.admits[0]["request_id"] {
					t.Fatalf("settlement = %v", settled)
				}
				return
			}
			drained(t, b)
			if len(mesh.settles) != 0 {
				t.Fatalf("settlements = %v", mesh.settles)
			}
		})
	}
}

func TestActorMeterNeedsItsCredential(t *testing.T) {
	mesh := newMeshStub(t)
	upstream := newUpstreamStub(t, jsonAnswer(`{}`))
	cfg := meteredConfig(t, mesh.URL, upstream.URL)
	cfg.ActorMeterTokenFile = "/does/not/exist"
	b, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rec := call(b, actorRequest(meteredBody, "h")); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", rec.Code)
	}
	drained(t, b)
	if upstream.count() != 0 || len(mesh.auth) != 0 {
		t.Fatal("a call without a credential left the broker")
	}
}

func TestActorMeterRefusesWhatItCannotCharge(t *testing.T) {
	mesh := newMeshStub(t)
	upstream := newUpstreamStub(t, jsonAnswer(`{}`))
	b := meteredBroker(t, mesh.URL, upstream.URL)
	field := func(f string) string { return `{"model":"` + meteredModel + `",` + f + `}` }
	for name, tc := range map[string]struct {
		body    string
		handles []string
		want    int
		code    string
	}{
		"no handle":           {meteredBody, nil, 401, "missing_charge_handle"},
		"empty handle":        {meteredBody, []string{""}, 401, "missing_charge_handle"},
		"two handles":         {meteredBody, []string{"a", "a"}, 401, "missing_charge_handle"},
		"handle with a space": {meteredBody, []string{"a b"}, 401, "missing_charge_handle"},
		"handle list":         {meteredBody, []string{"a,b"}, 401, "missing_charge_handle"},
		"long handle":         {meteredBody, []string{strings.Repeat("a", 129)}, 401, "missing_charge_handle"},
		"fallback models":     {field(`"max_tokens":100,"models":["openai/gpt-6.3-astra"]`), []string{"h"}, 400, "field_not_allowed"},
		"preset":              {field(`"max_tokens":100,"preset":"x"`), []string{"h"}, 400, "field_not_allowed"},
		"plugins":             {field(`"max_tokens":100,"plugins":[{"id":"web"}]`), []string{"h"}, 400, "field_not_allowed"},
		"service_tier":        {field(`"max_tokens":100,"service_tier":"priority"`), []string{"h"}, 400, "field_not_allowed"},
		"tools":               {field(`"max_tokens":100,"tools":[{"type":"web_search_20250305"}]`), []string{"h"}, 400, "field_not_allowed"},
		"tool_choice":         {field(`"max_tokens":100,"tool_choice":{"type":"auto"}`), []string{"h"}, 400, "field_not_allowed"},
		"mcp_servers":         {field(`"max_tokens":100,"mcp_servers":[]`), []string{"h"}, 400, "field_not_allowed"},
		"missing max_tokens":  {`{"model":"` + meteredModel + `","messages":[]}`, []string{"h"}, 400, "invalid_max_tokens"},
		"text max_tokens":     {field(`"max_tokens":"9"`), []string{"h"}, 400, "invalid_max_tokens"},
		"zero max_tokens":     {field(`"max_tokens":0`), []string{"h"}, 400, "invalid_max_tokens"},
		"float max_tokens":    {field(`"max_tokens":10.5`), []string{"h"}, 400, "invalid_max_tokens"},
		"huge max_tokens":     {field(`"max_tokens":32769`), []string{"h"}, 400, "invalid_max_tokens"},
	} {
		rec := call(b, actorRequest(tc.body, tc.handles...))
		if rec.Code != tc.want || !strings.Contains(rec.Body.String(), `"`+tc.code+`"`) {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if upstream.count() != 0 || len(mesh.auth) != 0 {
		t.Fatal("a refused call left the broker")
	}
}

func TestActorMeterRepeatsASettlement(t *testing.T) {
	mesh := newMeshStub(t)
	mesh.settle = func(w http.ResponseWriter, n int) {
		if n < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}
	upstream := newUpstreamStub(t, jsonAnswer(`{"usage":{"input_tokens":10,"output_tokens":10}}`))
	b := meteredBroker(t, mesh.URL, upstream.URL)
	if rec := call(b, actorRequest(meteredBody, "h")); rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	drained(t, b)
	if len(mesh.settles) != 3 {
		t.Fatalf("settlements = %v", mesh.settles)
	}
	for _, s := range mesh.settles {
		if s["actual_units"] != 120.0 {
			t.Fatalf("settlement = %v", s)
		}
	}
}

func TestActorMeterBoundsOpenCallsAndDrain(t *testing.T) {
	mesh := newMeshStub(t)
	upstream := newUpstreamStub(t, jsonAnswer(`{}`))
	b := meteredBroker(t, mesh.URL, upstream.URL)
	b.actorMeter.open = maxOpenCalls
	if rec := call(b, actorRequest(meteredBody, "h")); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", rec.Code)
	}
	if len(mesh.admits) != 0 || b.actorMeter.open != maxOpenCalls {
		t.Fatal("the meter admitted a call over its bound")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := b.Drain(ctx); err == nil {
		t.Fatal("Drain did not report the open calls")
	}
}

func TestDataHandlerHasNoMeter(t *testing.T) {
	mesh := newMeshStub(t)
	upstream := newUpstreamStub(t, jsonAnswer(`{"usage":{"input_tokens":10,"output_tokens":10}}`))
	b := meteredBroker(t, mesh.URL, upstream.URL)
	for _, path := range []string{"/api/v1/messages", "/api/v1/chat/completions"} {
		body := `{"model":"` + meteredModel + `","models":["x/y"]}`
		rec := httptest.NewRecorder()
		b.DataHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", path, rec.Code)
		}
	}
	drained(t, b)
	if len(mesh.auth) != 0 {
		t.Fatal("a Roam call reached the meter")
	}
}

func TestActorMeterConfigurationIsComplete(t *testing.T) {
	for name, change := range map[string]func(*Config){
		"no token file": func(c *Config) { c.ActorMeterTokenFile = "" },
		"no URL":        func(c *Config) { c.ActorMeterURL = "" },
		"no scheme":     func(c *Config) { c.ActorMeterURL = "mesh:4000/.mesh/meter" },
		"no verifier":   func(c *Config) { c.ActorVerifier, c.ActorAtespaces = nil, nil },
	} {
		cfg := meteredConfig(t, "http://mesh.example", "http://upstream.example")
		change(&cfg)
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestEachAllowedModelHasAPrice(t *testing.T) {
	raw, err := os.ReadFile("chart/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_, list, _ := strings.Cut(string(raw), "  allowedModels:\n")
	allowed := 0
	for line := range strings.Lines(list) {
		model, ok := strings.CutPrefix(strings.TrimSpace(line), "- ")
		if !ok {
			break
		}
		allowed++
		if _, ok := prices[model]; !ok {
			t.Errorf("%s has no price", model)
		}
	}
	if allowed == 0 {
		t.Fatal("no allowed models in values.yaml")
	}
}

func TestPrices(t *testing.T) {
	fallback := priceOf("vendor/new-model", 0)
	for model := range prices {
		for _, prompt := range []int64{1, 1 << 20} {
			p := priceOf(model, prompt)
			if p.input <= 0 || p.output <= 0 || p.input > fallback.input || p.output > fallback.output ||
				p.cacheRead > fallback.cacheRead || p.cacheWrite > fallback.cacheWrite || p.cacheWrite1h > fallback.cacheWrite1h {
				t.Errorf("%s: %+v is not below the fallback %+v", model, p, fallback)
			}
		}
	}
	for name, tc := range map[string]struct {
		got, want int64
	}{
		"rounds up":          {costMicros("openai/gpt-5.4-mini", tokenUsage{input: 1}), 1},
		"exact fraction":     {costMicros("anthropic/claude-sonnet-5.6", tokenUsage{cacheRead: 30}), 3},
		"cache write 1h":     {costMicros("anthropic/claude-sonnet-5.6", tokenUsage{cacheWrite: 10, cacheWrite1h: 4}), 31},
		"below long prompt":  {costMicros("openai/gpt-5.4", tokenUsage{input: 271_999}), 679_998},
		"long prompt":        {costMicros("openai/gpt-5.4", tokenUsage{input: 72_000, cacheRead: 200_000, output: 2}), 460_045},
		"no write price":     {costMicros("openai/gpt-5.4", tokenUsage{cacheWrite: 2}), 5},
		"estimate default":   {estimateMicros("anthropic/claude-sonnet-5.6", 0, 0), 41_984},
		"estimate from size": {estimateMicros("anthropic/claude-sonnet-5.6", 30_000, 1), 120_010},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: %d, want %d", name, tc.got, tc.want)
		}
	}
	if huge := estimateMicros("vendor/new-model", DefaultMaxRequestBytes, 1<<62); huge <= 0 {
		t.Fatalf("the estimate overflowed: %d", huge)
	}
}

func TestActorMeterRetriesLostAdmission404AcrossWindow(t *testing.T) {
	mesh := newMeshStub(t)
	mesh.admit = answer(http.StatusServiceUnavailable, "")
	mesh.settle = func(w http.ResponseWriter, n int) {
		if n < 3 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"status":"settled"}`)
	}
	upstream := newUpstreamStub(t, jsonAnswer(`{}`))
	b := meteredBroker(t, mesh.URL, upstream.URL)
	b.actorMeter.lostAdmitWindow = 5 * time.Second
	if rec := call(b, actorRequest(meteredBody, "h")); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", rec.Code)
	}
	drained(t, b)
	mesh.mu.Lock()
	defer mesh.mu.Unlock()
	if len(mesh.settles) != 3 {
		t.Fatalf("lost-admission settle attempts = %d, want 3", len(mesh.settles))
	}
}

func TestActorHandlerBoundsBodySmallerThanDataHandler(t *testing.T) {
	mesh := newMeshStub(t)
	upstream := newUpstreamStub(t, jsonAnswer(`{"usage":{"input_tokens":1,"output_tokens":1}}`))
	b := meteredBroker(t, mesh.URL, upstream.URL)
	big := `{"model":"` + meteredModel + `","max_tokens":10,"pad":"` + strings.Repeat("a", DefaultActorMaxRequestBytes) + `"}`
	if rec := call(b, actorRequest(big, "h")); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("actor handler big body = %d, want 413", rec.Code)
	}
	rec := httptest.NewRecorder()
	b.DataHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions", strings.NewReader(big)))
	if rec.Code != http.StatusOK {
		t.Fatalf("data handler big body = %d, want 200", rec.Code)
	}
}
