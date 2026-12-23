package personalmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
)

const homeStateCall = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"home_state"}}`

const noAnswer = "No answer in time; try again later."

func toolsAt(url string) *Handler {
	return &Handler{Reader: &Reader{BaseURL: url, Token: "ha-test-token"}, Verifier: stubVerifier{}, Log: testLogger()}
}

// slowHome sends the start of its body, then waits for release and sends the end.
func slowHome(t *testing.T, start, end string) (url string, started chan struct{}, release func()) {
	t.Helper()
	started, open := make(chan struct{}, 8), make(chan struct{})
	ha := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if start != "" {
			_, _ = io.WriteString(w, start)
			w.(http.Flusher).Flush()
		}
		started <- struct{}{}
		<-open
		_, _ = io.WriteString(w, end)
	}))
	release = sync.OnceFunc(func() { close(open) })
	t.Cleanup(func() {
		release()
		ha.Close()
	})
	return ha.URL, started, release
}

// callBriefly calls tool with a deadline of 50 ms.
func callBriefly(t *testing.T, h *Handler, tool string) (string, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	body := strings.Replace(homeStateCall, "home_state", tool, 1)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer valid-actor-jwt")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return decodeToolCall(t, rec)
}

// pausedLog stops the call that writes to it until open closes.
type pausedLog struct{ reached, open chan struct{} }

func (p pausedLog) Write(line []byte) (int, error) {
	p.reached <- struct{}{}
	<-p.open
	return len(line), nil
}

func TestCallsTakeTurns(t *testing.T) {
	url, started, release := slowHome(t, "", "[]")
	release()
	// The first call stops at its log line. Its answer is ready then.
	first, log := toolsAt(url), pausedLog{make(chan struct{}, 1), make(chan struct{})}
	first.Log = slog.New(slog.NewTextHandler(log, nil))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- callMCP(t, first, homeStateCall, nil) }()
	<-log.reached

	h := toolsAt(url)
	for _, tool := range Tools {
		if text, isErr := callBriefly(t, h, tool.Name); !isErr || text != noAnswer {
			t.Errorf("%s during the first call = %q (isError %v)", tool.Name, text, isErr)
		}
	}
	if reads := len(started); reads != 1 {
		t.Errorf("%d reads of Home Assistant, want only that of the first call", reads)
	}
	// This tool does not read Home Assistant, so it needs no turn.
	if text, isErr, _ := callCampaignSessions(t, campaignHandler(t, &viewDB{}), `{}`); isErr {
		t.Errorf("campaign_sessions = %q", text)
	}

	close(log.open)
	if text, isErr := decodeToolCall(t, <-answered); isErr {
		t.Errorf("first call = %q", text)
	}
	if text, isErr := decodeToolCall(t, callMCP(t, h, homeStateCall, nil)); isErr {
		t.Errorf("call after the first = %q", text)
	}
}

func TestSlowHomeAssistant(t *testing.T) {
	for name, start := range map[string]string{"no header": "", "no list": " ", "half a list": "["} {
		t.Run(name, func(t *testing.T) {
			url, _, _ := slowHome(t, start, "]")
			var log bytes.Buffer
			h := toolsAt(url)
			h.Log = slog.New(slog.NewTextHandler(&log, nil))
			if text, isErr := callBriefly(t, h, "home_state"); !isErr || text != noAnswer {
				t.Errorf("answer = %q (isError %v)", text, isErr)
			}
			if !strings.Contains(log.String(), "tool timed out") {
				t.Errorf("log = %q", log.String())
			}
		})
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPanicFreesTheTurn(t *testing.T) {
	h := toolsAt("http://home.invalid")
	h.Reader.Client = &http.Client{Transport: roundTripper(func(*http.Request) (*http.Response, error) { panic("sample") })}
	func() {
		defer func() { _ = recover() }()
		callMCP(t, h, homeStateCall, nil)
	}()
	if len(haTurn) != 0 {
		<-haTurn
		t.Error("the turn is still taken")
	}
}

// A call that waits for its turn has no other end than its deadline.
func TestTimeOfACall(t *testing.T) {
	h := toolsAt("http://home.invalid")
	var left time.Duration
	h.Reader.Client = &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		deadline, _ := r.Context().Deadline()
		left = time.Until(deadline)
		return nil, io.ErrUnexpectedEOF
	})}
	callMCP(t, h, homeStateCall, nil)
	if left <= ReadTimeout || left > 30*time.Second {
		t.Errorf("a call has %s left at its read, want at most 30 s and more than one read", left)
	}
	if got := (&Reader{}).httpClient().Timeout; got != 15*time.Second {
		t.Errorf("timeout of a read = %s, want 15 s", got)
	}
}

func TestHomeAssistantBody(t *testing.T) {
	list := func(size int) string { return "[" + strings.Repeat(" ", size-2) + "]" }
	const valve = `{"entity_id":"climate.0xa4c13805e32c55b5","state":"heat"}`
	for _, tc := range []struct {
		name, body string
		logged     string // Empty for a body that the reader accepts.
	}{
		{"4 MiB", list(4 << 20), ""},
		{"one byte over", list(4<<20 + 1), "Home Assistant response exceeded 4 MiB limit"},
		{"no list", "{}", "decode Home Assistant states"},
		{"cut after an entity", "[" + valve, "decode Home Assistant states"},
		{"cut in an entity", "[" + valve[:20], "decode Home Assistant states"},
		{"wrong end", "[" + valve + "}", "decode Home Assistant states"},
		{"an entity of a wrong type", "[1]", "decode Home Assistant states"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ha := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			}))
			defer ha.Close()
			var log bytes.Buffer
			h := toolsAt(ha.URL)
			h.Log = slog.New(slog.NewTextHandler(&log, nil))
			text, isErr := decodeToolCall(t, callMCP(t, h, homeStateCall, nil))
			if isErr != (tc.logged != "") || !strings.Contains(log.String(), tc.logged) {
				t.Errorf("answer = %q (isError %v), log = %q", text, isErr, log.String())
			}
		})
	}
}

// A read must not hold what the policy keeps private.
func TestReadHoldsNoPrivateEntity(t *testing.T) {
	home := `[{}` + strings.Repeat(`,{"entity_id":"light.lamp","state":"on","attributes":{"friendly_name":"Lamp"}}`, 4000)
	heap := func() int64 {
		var m runtime.MemStats
		// The second collection frees the buffers that a pool kept in the first.
		runtime.GC()
		runtime.GC()
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	before := heap()
	var held int64
	// The decoder asks for this part after the last entity.
	atEnd := readerFunc(func([]byte) (int, error) {
		held = heap() - before
		return 0, io.EOF
	})
	if _, err := decodeStates(io.MultiReader(strings.NewReader(home), atEnd, strings.NewReader("]"))); err != nil {
		t.Fatal(err)
	}
	runtime.KeepAlive(home) // Both readings of the heap count the home itself.
	if held > int64(len(home))/2 {
		t.Errorf("a home of %d bytes holds %d bytes of heap", len(home), held)
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(b []byte) (int, error) { return f(b) }

func TestLargeEntityStaysPrivate(t *testing.T) {
	const start, end = `[{"entity_id":"climate.0xa4c13805e32c55b5","attributes":{"note":"`, `"}}]`
	for size, want := range map[int]int{16 << 10: 1, 16<<10 + 1: 0} {
		home := start + strings.Repeat("n", size+len("[]")-len(start+end)) + end
		states, err := decodeStates(strings.NewReader(home))
		if err != nil || len(states) != want {
			t.Errorf("an entity of %d bytes gives %d states (error %v), want %d", size, len(states), err, want)
		}
	}
	const numbers = 10_000
	prices := `[{"entity_id":"sensor.prices","attributes":{"prices":[1.5` + strings.Repeat(",1.5", numbers) + `]}}]`
	allocs := testing.AllocsPerRun(1, func() {
		if _, err := decodeStates(strings.NewReader(prices)); err != nil {
			t.Error(err)
		}
	})
	if allocs > numbers/10 {
		t.Errorf("%.0f allocations for %d private numbers", allocs, numbers)
	}
}

// triedRows records the most rows that render encodes.
type triedRows struct {
	answer
	most *int
}

func (r triedRows) keep(n int) any {
	*r.most = max(*r.most, n)
	return r.answer.keep(n)
}

func TestWholeHomeIsNotEncoded(t *testing.T) {
	const rows = 10_000
	most := 0
	text, _, err := toolsAt("").render(triedRows{HeatingStatusResult{Climate: make([]ClimateSummary, rows)}, &most})
	if err != nil || most >= rows || len(text) > DefaultMaxResponse {
		t.Errorf("render tried %d of %d rows for %d bytes (error %v)", most, rows, len(text), err)
	}
}

func TestRedirectKeepsTheToken(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the reader followed a redirect")
	}))
	defer target.Close()
	ha := httptest.NewServer(http.RedirectHandler(target.URL, http.StatusFound))
	defer ha.Close()
	if text, isErr := decodeToolCall(t, callMCP(t, toolsAt(ha.URL), homeStateCall, nil)); !isErr || text != "Home Assistant HTTP 302" {
		t.Errorf("answer = %q (isError %v)", text, isErr)
	}
}

func TestNotificationRunsNoTool(t *testing.T) {
	ha := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("a notification reached Home Assistant")
	}))
	defer ha.Close()
	rec := callMCP(t, toolsAt(ha.URL), strings.Replace(homeStateCall, `"id":1,`, "", 1), nil)
	if rec.Code != http.StatusAccepted || rec.Body.Len() != 0 {
		t.Errorf("status = %d, body = %q, want 202 without a body", rec.Code, rec.Body)
	}
}

func TestMissingKeysAreNotABadCredential(t *testing.T) {
	var log bytes.Buffer
	h := &Handler{
		Verifier: stubVerifier{err: &actorjwt.Error{Reason: actorjwt.ReasonKeysUnavailable}},
		Log:      slog.New(slog.NewTextHandler(&log, nil)),
	}
	rec := callMCP(t, h, homeStateCall, nil)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("WWW-Authenticate") != "" || rec.Body.Len() != 0 {
		t.Errorf("status = %d, challenge %q, body %q, want 503", rec.Code, rec.Header().Get("WWW-Authenticate"), rec.Body)
	}
	if !strings.Contains(log.String(), "reason=keys_unavailable") {
		t.Errorf("log = %q", log.String())
	}
}

func TestArgumentsNarrowTheAnswer(t *testing.T) {
	battery := map[string]any{"device_class": "battery", "friendly_name": "Radiator battery"}
	h := toolsAt(mockHomeAssistant(t, "ha-test-token", []HAState{
		{EntityID: "climate.0xa4c13805e32c55b5", State: "unavailable"},
		{EntityID: "climate.0xa4c13816a86fa6ae_2", State: "heat"},
		{EntityID: "sensor.0xa4c13805e32c55b5_battery", State: "unavailable", Attributes: battery},
		{EntityID: "sensor.0xa4c13816a86fa6ae_2_battery", State: "80", Attributes: battery},
		{EntityID: "sensor.0xa4c13816a86fa6ae_20_battery", State: "80", Attributes: battery},
	}).URL)
	call := func(params string, out any) {
		t.Helper()
		text, isErr := decodeToolCall(t, callMCP(t, h, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":`+params+`}`, nil))
		if err := json.Unmarshal([]byte(text), out); err != nil || isErr {
			t.Fatalf("answer = %q, error = %v", text, err)
		}
	}

	var heating HeatingStatusResult
	call(`{"name":"heating_status","arguments":{"entity_id":"climate.0xa4c13816a86fa6ae_2"}}`, &heating)
	if len(heating.Climate) != 1 || heating.Climate[0].EntityID != "climate.0xa4c13816a86fa6ae_2" {
		t.Errorf("climate = %+v, want the one valve", heating.Climate)
	}
	if len(heating.Helpers) != 1 || heating.Helpers[0].EntityID != "sensor.0xa4c13816a86fa6ae_2_battery" {
		t.Errorf("helpers = %+v, want the sensor of the one valve", heating.Helpers)
	}

	var faults HomeFaultsResult
	call(`{"name":"home_faults","arguments":{"domain":"sensor"}}`, &faults)
	if faults.Summary.UnavailableCount != 1 || !slices.ContainsFunc(faults.Unavailable, func(f FaultEntity) bool {
		return f.EntityID == "sensor.0xa4c13805e32c55b5_battery"
	}) {
		t.Errorf("faults = %+v, want the one sensor", faults)
	}
}
