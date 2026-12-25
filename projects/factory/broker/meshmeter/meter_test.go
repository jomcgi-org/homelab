// invariant: FACT-12
package meshmeter

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/broker/config"
	"github.com/jomcgi/homelab/projects/factory/broker/relay"
)

var (
	_ relay.V2GrantEnforcer = (*Meter)(nil)
	_ relay.V2UsageRecorder = (*Meter)(nil)

	worker = actorjwt.Identity{Subject: "actor/space/turn-1", Atespace: "space", ActorName: "turn-1", ActorUID: "uid-1"}
)

const estimate = 100

// prices is the grant store. It counts one microdollar per token.
type prices struct{}

func (prices) LookupGrant(context.Context, actorjwt.Identity) (relay.V2Grant, bool, error) {
	return relay.V2Grant{TurnID: "turn"}, true, nil
}
func (prices) EstimateMicros(string, string, int64) int64         { return estimate }
func (prices) ActualMicros(_, _ string, u relay.TokenUsage) int64 { return u.Input + u.Output }

// world has the session mesh. It holds the estimate of each admission until one
// settlement, and answers the same settlement again without a second charge.
type world struct {
	*Meter
	dir string

	mu       sync.Mutex
	funds    int64
	bearer   string
	order    []string          // request IDs, oldest first
	state    map[string]string // by request ID
	requests []string          // each accepted body, as "action body"
	// before can answer in place of the mesh. after can lose the answer of the mesh.
	before, after func(action string, rw http.ResponseWriter) bool
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{dir: t.TempDir(), funds: 1000, bearer: "Bearer mesh-1", state: map[string]string{}}
	mesh := httptest.NewServer(w)
	t.Cleanup(mesh.Close)
	w.write(t, "mesh-1\n")
	w.Meter = New(config.MeshMeter{URL: mesh.URL + "/.mesh/meter", TokenFile: w.token(), Tenant: "homelab"},
		prices{}, slog.New(slog.DiscardHandler))
	w.firstRetry = time.Millisecond
	t.Cleanup(w.Close)
	return w
}

func (w *world) token() string { return filepath.Join(w.dir, "mesh") }

func (w *world) write(t *testing.T, token string) {
	t.Helper()
	if err := os.WriteFile(w.token(), []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (w *world) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	action, ok := strings.CutPrefix(r.URL.Path, "/.mesh/meter/")
	if !ok || r.Method != http.MethodPost {
		http.NotFound(rw, r)
		return
	}
	if r.Header.Get("Authorization") != w.bearer {
		http.Error(rw, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	if w.before != nil && w.before(action, rw) {
		return
	}
	var raw json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
		http.Error(rw, `{"error":"invalid_request"}`, http.StatusBadRequest)
		return
	}
	w.requests = append(w.requests, action+" "+string(raw))
	code, answer := w.apply(action, raw)
	if w.after != nil && w.after(action, rw) {
		return
	}
	rw.WriteHeader(code)
	fmt.Fprint(rw, answer)
}

func (w *world) apply(action string, raw []byte) (int, string) {
	if action == "admit" {
		var in admitRequest
		_ = json.Unmarshal(raw, &in)
		if w.funds < in.EstimatedUnits {
			return http.StatusPaymentRequired, `{"allowed":false,"reason":"budget_exceeded"}`
		}
		w.funds -= in.EstimatedUnits
		w.order = append(w.order, in.RequestID)
		w.state[in.RequestID] = "open"
		return http.StatusOK, fmt.Sprintf(`{"allowed":true,"handle":"h-%s","attempt_id":"a","granted_units":%d}`, in.RequestID, in.EstimatedUnits)
	}
	var in settleRequest
	_ = json.Unmarshal(raw, &in)
	id := in.IdempotencyKey
	if in.Handle != "" {
		id = strings.TrimPrefix(in.Handle, "h-")
	}
	state, known := w.state[id]
	next := "released"
	switch {
	case in.Uncertain:
		next = "uncertain"
	case in.ActualUnits != nil:
		next = fmt.Sprintf("settled %d", *in.ActualUnits)
	}
	switch {
	case !known:
		return http.StatusNotFound, `{"error":"not_found"}`
	case state == next:
		return http.StatusOK, `{"status":"settled"}`
	case state != "open":
		return http.StatusConflict, `{"error":"conflict"}`
	}
	w.state[id] = next
	if !in.Uncertain {
		w.funds += estimate
	}
	if in.ActualUnits != nil {
		w.funds -= *in.ActualUnits
	}
	return http.StatusOK, `{"status":"settled"}`
}

// expect compares the calls at the mesh, oldest first, and the money that is left.
func (w *world) expect(t *testing.T, funds int64, want ...string) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	var got []string
	for _, id := range w.order {
		got = append(got, w.state[id])
	}
	if !slices.Equal(got, want) || w.funds != funds {
		t.Fatalf("calls %q with %d left, want %q with %d", got, w.funds, want, funds)
	}
}

func (w *world) locked(change func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	change()
}

// fail answers the first n requests of an action with a status.
func fail(action string, n, code int) func(string, http.ResponseWriter) bool {
	return func(got string, rw http.ResponseWriter) bool {
		if got != action || n == 0 {
			return false
		}
		n--
		rw.WriteHeader(code)
		fmt.Fprint(rw, `{"error":"test"}`)
		return true
	}
}

// cut closes the connection of the first n requests of an action.
func cut(action string, n int) func(string, http.ResponseWriter) bool {
	return func(got string, rw http.ResponseWriter) bool {
		if got != action || n == 0 {
			return false
		}
		n--
		if conn, _, err := http.NewResponseController(rw).Hijack(); err == nil {
			conn.Close()
		}
		return true
	}
}

func (w *world) reserve(t *testing.T, id string) (relay.V2Reservation, error) {
	t.Helper()
	return w.ReserveCall(t.Context(), id, worker, "codex", "model-1", estimate)
}

func (w *world) mustReserve(t *testing.T, id string) {
	t.Helper()
	if res, err := w.reserve(t, id); err != nil || !res.Allowed || res.ID != id {
		t.Fatalf("reserve %s: %+v, %v", id, res, err)
	}
}

func (w *world) mustDrain(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := w.Drain(ctx); err != nil {
		t.Fatal(err)
	}
}

func cost(micros int64) *int64 { return &micros }

func TestCallSettlesWithItsCost(t *testing.T) {
	for name, tc := range map[string]struct {
		actual    *int64
		uncertain bool
		funds     int64
		want      string
	}{
		"below the estimate": {cost(40), false, 960, "settled 40"},
		// The mesh charges the part above the estimate.
		"above the estimate": {cost(250), false, 750, "settled 250"},
		"free":               {cost(0), false, 1000, "settled 0"},
		"never dispatched":   {nil, false, 1000, "released"},
		"no usage was seen":  {nil, true, 900, "uncertain"},
		"a negative cost":    {cost(-5), false, 1000, "settled 0"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.mustReserve(t, "call")
			w.expect(t, 900, "open")
			if err := w.SettleCall(t.Context(), "call", tc.actual, tc.uncertain); err != nil {
				t.Fatal(err)
			}
			w.expect(t, tc.funds, tc.want)
			w.mustDrain(t)
		})
	}
}

func TestRequests(t *testing.T) {
	w := newWorld(t)
	w.mustReserve(t, "call")
	w.RecordUsage("call", relay.TokenUsage{Input: 30, CachedInput: 20, Output: 10})
	if err := w.SettleCall(t.Context(), "call", cost(40), false); err != nil {
		t.Fatal(err)
	}
	traced := trace.ContextWithSpanContext(t.Context(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: trace.TraceID{1}, SpanID: trace.SpanID{1},
	}))
	if _, err := w.ReserveCall(traced, "traced", worker, "codex", "model-1", 0); err != nil {
		t.Fatal(err)
	}
	if err := w.SettleCall(t.Context(), "traced", nil, true); err != nil {
		t.Fatal(err)
	}
	admit := `admit {"subjects":[{"kind":"tenant","id":"homelab"},{"kind":"atespace","id":"space"},` +
		`{"kind":"actor","id":"turn-1"},{"kind":"actor_uid","id":"uid-1"}],"unit_kind":"provider_cash_exposure",` +
		`"estimated_units":%d,"request_id":"%s","actor_uid":"uid-1","activation_id":"uid-1","session_id":"turn-1","trace_id":"%s",` +
		`"cost_basis":{"model":"model-1","credential_source":"codex"},"ttl_seconds":3600}`
	want := []string{
		fmt.Sprintf(admit, 100, "call", "call"),
		`settle {"handle":"h-call","actual_units":40,"uncertain":false,"tokens":{"input_tokens":30,"cached_tokens":20,"output_tokens":10}}`,
		fmt.Sprintf(admit, 1, "traced", "01"+strings.Repeat("0", 30)),
		`settle {"handle":"h-traced","actual_units":null,"uncertain":true}`,
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !slices.Equal(w.requests, want) {
		t.Errorf("requests\n%s, want\n%s", strings.Join(w.requests, "\n"), strings.Join(want, "\n"))
	}
}

func TestRefusedCall(t *testing.T) {
	w := newWorld(t)
	w.locked(func() { w.funds = estimate - 1 })
	if res, err := w.reserve(t, "call"); err != nil || res.Allowed || res.Reason != "budget_exceeded" {
		t.Fatalf("without funds: %+v, %v", res, err)
	}
	res, err := w.ReserveCall(t.Context(), "call", actorjwt.Identity{Atespace: "space", ActorName: "x"}, "claude", "model-1", estimate)
	if err != nil || res.Allowed || res.Reason != "missing_actor_uid" {
		t.Fatalf("without a UID: %+v, %v", res, err)
	}
	w.expect(t, estimate-1)
	w.mustDrain(t)
}

// Each of these must end as an error, which the relay answers with a 503.
func TestCallFailsClosed(t *testing.T) {
	answer := func(code int, body string) func(*world) {
		return func(w *world) {
			w.before = func(action string, rw http.ResponseWriter) bool {
				if action != "admit" {
					return false
				}
				rw.WriteHeader(code)
				fmt.Fprint(rw, body)
				return true
			}
		}
	}
	for name, breakIt := range map[string]func(*world){
		"the zone may not mint":     answer(http.StatusForbidden, `{"error":"forbidden"}`),
		"the mesh is older":         answer(http.StatusNotFound, ""),
		"the ledger is unavailable": answer(http.StatusServiceUnavailable, `{"error":"ledger_unavailable"}`),
		"the answer is empty":       answer(http.StatusOK, `{}`),
		"the answer is not JSON":    answer(http.StatusOK, `<html>`),
		"the grant is too small":    answer(http.StatusOK, `{"allowed":true,"handle":"h-call","granted_units":99}`),
		"the mesh redirects":        answer(http.StatusTemporaryRedirect, ""),
		"the mesh refuses the pod":  func(w *world) { w.bearer = "Bearer other" },
		"no projected token":        func(w *world) { os.Remove(w.token()) },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.locked(func() { breakIt(w) })
			if res, err := w.reserve(t, "call"); err == nil || res.Allowed {
				t.Fatalf("reserved: %+v", res)
			} else if strings.Contains(err.Error(), "mesh-1") {
				t.Fatalf("the error shows the credential: %v", err)
			}
			w.mustDrain(t) // the background release ends too
			w.expect(t, 1000)
		})
	}
}

// The mesh admits the call, but the answer does not arrive.
func TestLostAdmissionIsReleased(t *testing.T) {
	w := newWorld(t)
	w.locked(func() { w.before, w.after = fail("settle", 2, http.StatusServiceUnavailable), cut("admit", 1) })
	if _, err := w.reserve(t, "call"); err == nil {
		t.Fatal("reserved without an answer")
	}
	w.mustDrain(t)
	w.expect(t, 1000, "released")
	w.mustReserve(t, "next")
}

func TestSettleIsRepeatedAndCountsOnce(t *testing.T) {
	for name, fault := range map[string]func(*world){
		"the owner is away":  func(w *world) { w.before = fail("settle", 3, http.StatusServiceUnavailable) },
		"the mesh is down":   func(w *world) { w.before = cut("settle", 3) },
		"the answer is lost": func(w *world) { w.after = cut("settle", 2) },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.mustReserve(t, "call")
			w.locked(func() { fault(w) })
			if err := w.SettleCall(t.Context(), "call", cost(250), false); err == nil {
				t.Fatal("the settle did not report the fault")
			}
			w.mustDrain(t)
			w.expect(t, 750, "settled 250")
		})
	}
}

// No retry can change the answer to a bad request.
func TestFinalAnswerIsNotRepeated(t *testing.T) {
	w := newWorld(t)
	w.mustReserve(t, "call")
	sent := 0
	w.locked(func() {
		refuse := fail("settle", 100, http.StatusConflict)
		w.before = func(action string, rw http.ResponseWriter) bool { sent++; return refuse(action, rw) }
	})
	if err := w.SettleCall(t.Context(), "call", cost(10), false); err == nil {
		t.Fatal("the settle did not report the conflict")
	}
	w.mustDrain(t)
	if err := w.SettleCall(t.Context(), "call", nil, true); err == nil {
		t.Fatal("settled an unknown call")
	}
	w.locked(func() {
		if sent != 1 {
			t.Errorf("%d settlements sent", sent)
		}
	})
}

func TestDrainWaitsForOpenCalls(t *testing.T) {
	w := newWorld(t)
	drain := func() error {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		return w.Drain(ctx)
	}
	w.mustReserve(t, "call")
	if err := drain(); err == nil || !strings.Contains(err.Error(), "1 mesh meter reservations") {
		t.Fatalf("drained with an open call: %v", err)
	}
	w.locked(func() { w.before = fail("settle", -1, http.StatusServiceUnavailable) })
	if err := w.SettleCall(t.Context(), "call", nil, true); err == nil {
		t.Fatal("the settle did not report the outage")
	}
	if err := drain(); err == nil || !strings.Contains(err.Error(), "1 mesh meter reservations") {
		t.Fatalf("drained before the mesh confirmed the call: %v", err)
	}
	w.locked(func() { w.before = nil })
	w.mustDrain(t)
	w.expect(t, 900, "uncertain")
}

func TestProjectedTokenRotates(t *testing.T) {
	w := newWorld(t)
	w.mustReserve(t, "call")
	w.write(t, "mesh-2")
	w.locked(func() { w.bearer = "Bearer mesh-2" })
	if err := w.SettleCall(t.Context(), "call", cost(1), false); err != nil {
		t.Fatal(err)
	}
	w.mustReserve(t, "next")
}
