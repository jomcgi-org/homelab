// invariant: FACT-12
package meshmeter

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/config"
	"github.com/jomcgi/homelab/projects/factory/broker/relay"
)

const (
	fuzzFunds = 3000
	// Each request of one call can fail this often before the mesh is healthy.
	fuzzFaults = 4
)

type fault int

const (
	healthy fault = iota
	twice         // the mesh gets the request two times
	unavailable
	broken
	cutBefore // the connection ends before the mesh has the request
	cutAfter  // the mesh applies the request, but the answer is lost
	brokenAfter
	emptyAfter
	garbageAfter
	cancelAfter // the caller goes away while the mesh works
	badRequest  // no retry can change this answer or the next one
	conflict
)

// chaosMesh is the session mesh behind a network that fails. The seed, the call
// and the number of the request select each fault, so the order of concurrent
// requests does not change it.
type chaosMesh struct {
	seed uint64

	mu       sync.Mutex
	funds    int64
	calls    map[string]*meshCall
	cancels  map[string]context.CancelFunc
	problems []string
}

type meshCall struct {
	estimate int64
	state    string // empty before the admission, and "open" until the settlement
	tries    map[string]int
	refused  map[string]bool // actions that got an answer that no retry can change
	kept     bool            // the mesh refused the settlement of an open call
}

func (m *chaosMesh) problem(format string, args ...any) {
	m.problems = append(m.problems, fmt.Sprintf(format, args...))
}

func (m *chaosMesh) fault(id, action string, try int) fault {
	h := fnv.New64a()
	fmt.Fprintf(h, "%s/%s/%d", id, action, try)
	r := rand.New(rand.NewPCG(m.seed, h.Sum64()))
	if try >= fuzzFaults || r.IntN(2) == 0 {
		return healthy
	}
	if r.IntN(12) == 0 {
		return badRequest + fault(r.IntN(2))
	}
	return twice + fault(r.IntN(int(badRequest-twice)))
}

func (m *chaosMesh) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	action := strings.TrimPrefix(r.URL.Path, "/.mesh/meter/")
	var admit admitRequest
	var settle settleRequest
	var err error
	id := ""
	if action == "admit" {
		err = json.NewDecoder(r.Body).Decode(&admit)
		id = admit.RequestID
	} else {
		err = json.NewDecoder(r.Body).Decode(&settle)
		id = settle.IdempotencyKey + strings.TrimPrefix(settle.Handle, "h-")
	}
	apply := func() (int, string) {
		if action == "admit" {
			return m.admit(id, admit)
		}
		return m.settle(id, settle)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil || id == "" || (settle.Handle != "" && settle.IdempotencyKey != "") {
		m.problem("%s names no call: %v", action, err)
	}
	call := m.calls[id]
	if call == nil {
		call = &meshCall{tries: map[string]int{}, refused: map[string]bool{}}
		m.calls[id] = call
	}
	try := call.tries[action]
	call.tries[action]++
	if call.refused[action] || (action == "admit" && try > 0) {
		m.problem("%s of %s came again after its last answer", action, id)
	}

	code, answer := http.StatusServiceUnavailable, `{"error":"ledger_unavailable"}`
	f := m.fault(id, action, try)
	switch f {
	case unavailable:
	case broken:
		code, answer = http.StatusInternalServerError, "oops"
	case badRequest, conflict:
		code, answer = http.StatusBadRequest, `{"error":"invalid_request"}`
		if f == conflict {
			code, answer = http.StatusConflict, `{"error":"conflict"}`
		}
		call.kept = action == "settle" && call.state == "open"
	case cutBefore:
		cutConnection(rw)
		return
	case cutAfter:
		apply()
		cutConnection(rw)
		return
	case brokenAfter:
		apply()
		code, answer = http.StatusInternalServerError, "oops"
	case emptyAfter, garbageAfter:
		if code, answer = apply(); code == http.StatusOK {
			answer = map[fault]string{emptyAfter: "{}", garbageAfter: "<html>"}[f]
		}
	case cancelAfter:
		apply()
		if cancel := m.cancels[id]; cancel != nil {
			cancel()
		}
		cutConnection(rw)
		return
	case twice:
		apply()
		code, answer = apply()
	default:
		code, answer = apply()
	}
	// An answer that no retry can change is the last one for this action.
	if code >= 400 && code < 500 {
		call.refused[action] = true
	}
	rw.WriteHeader(code)
	fmt.Fprint(rw, answer)
}

func cutConnection(rw http.ResponseWriter) {
	if conn, _, err := http.NewResponseController(rw).Hijack(); err == nil {
		conn.Close()
	}
}

func (m *chaosMesh) admit(id string, in admitRequest) (int, string) {
	call := m.calls[id]
	if call.state == "" {
		if in.EstimatedUnits > m.funds {
			return http.StatusPaymentRequired, `{"allowed":false,"reason":"budget_exceeded"}`
		}
		m.funds -= in.EstimatedUnits
		call.state, call.estimate = "open", in.EstimatedUnits
	}
	return http.StatusOK, fmt.Sprintf(`{"allowed":true,"handle":"h-%s","granted_units":%d}`, id, call.estimate)
}

func (m *chaosMesh) settle(id string, in settleRequest) (int, string) {
	call, next := m.calls[id], outcomeOf(in.ActualUnits, in.Uncertain, in.Tokens)
	switch call.state {
	case "":
		return http.StatusNotFound, `{"error":"not_found"}`
	case "open":
		call.state = next
		if !in.Uncertain {
			m.funds += call.estimate
		}
		if in.ActualUnits != nil {
			m.funds -= *in.ActualUnits
		}
	case next:
	default:
		m.problem("%s settled as %q and then as %q", id, call.state, next)
		return http.StatusConflict, `{"error":"conflict"}`
	}
	return http.StatusOK, `{"status":"settled"}`
}

func outcomeOf(actual *int64, uncertain bool, u *tokens) string {
	switch {
	case uncertain:
		return "uncertain"
	case actual == nil:
		return "released"
	case u == nil:
		return fmt.Sprintf("settled %d without tokens", *actual)
	}
	return fmt.Sprintf("settled %d with %v", *actual, *u)
}

// clientCall is what one caller knows about its call.
type clientCall struct {
	id       string
	estimate int64
	usage    relay.TokenUsage
	err      error
	want     string // the outcome that the caller gave, or empty while it is open
}

// actor is one goroutine of the broker. It owns its calls.
type actor struct {
	meter *Meter
	mesh  *chaosMesh
	name  string
	rand  *rand.Rand
	calls []*clientCall
	open  []*clientCall
	fail  func(format string, args ...any)
}

func (a *actor) context(id string) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	a.mesh.mu.Lock()
	defer a.mesh.mu.Unlock()
	a.mesh.cancels[id] = cancel
	if a.rand.IntN(16) == 0 {
		cancel() // the caller left before the request
	}
	return ctx, cancel
}

func (a *actor) step(op byte) {
	switch {
	case op%8 <= 2:
		a.reserve()
	case op%8 == 3 && len(a.open) > 0:
		call := a.open[a.rand.IntN(len(a.open))]
		call.usage = relay.TokenUsage{
			Input: a.rand.Int64N(500) - 20, CachedInput: a.rand.Int64N(100) - 20, Output: a.rand.Int64N(500) - 20,
		}
		a.meter.RecordUsage(call.id, call.usage)
	case op%8 == 4:
		ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
		defer cancel()
		if err := a.meter.Drain(ctx); err == nil && len(a.open) > 0 {
			a.fail("%s drained with %d open calls", a.name, len(a.open))
		}
	case op%8 == 5:
		a.meter.RecordUsage("unknown", relay.TokenUsage{Input: 1})
		if err := a.meter.SettleCall(context.Background(), "unknown", nil, true); err == nil {
			a.fail("settled an unknown call")
		}
	case len(a.open) > 0:
		a.settle(a.rand.IntN(len(a.open)), op%8 == 7)
	}
}

func (a *actor) reserve() {
	call := &clientCall{id: fmt.Sprintf("%s-%d", a.name, len(a.calls)), estimate: a.rand.Int64N(400)}
	a.calls = append(a.calls, call)
	ctx, cancel := a.context(call.id)
	defer cancel()
	res, err := a.meter.ReserveCall(ctx, call.id, worker, "codex", "model-1", call.estimate)
	call.err = err
	switch {
	case err != nil && res.Allowed:
		a.fail("%s is allowed with the error %v", call.id, err)
	case err == nil && !res.Allowed && res.Reason != "budget_exceeded":
		a.fail("%s is refused for %q", call.id, res.Reason)
	case res.Allowed:
		a.open = append(a.open, call)
	}
}

// settle ends one open call. Two rivals settle it at the same time with another
// cost each, and only one of them may own the call.
func (a *actor) settle(i int, rivals bool) {
	call := a.open[i]
	a.open = append(a.open[:i:i], a.open[i+1:]...)
	n := 1
	if rivals {
		n = 3
	}
	wants := make([]string, n)
	var wg sync.WaitGroup
	for i := range n {
		var actual *int64
		uncertain := false
		switch a.rand.IntN(6) {
		case 0:
		case 1:
			uncertain = true
		case 2:
			actual, uncertain = cost(5), true
		case 3:
			actual = cost(call.estimate + a.rand.Int64N(300)) // above the estimate
		default:
			actual = cost(a.rand.Int64N(call.estimate+1) - 1)
		}
		ctx, cancel := a.context(call.id)
		wg.Go(func() {
			defer cancel()
			err := a.meter.SettleCall(ctx, call.id, actual, uncertain)
			if err != nil && strings.Contains(err.Error(), "unknown mesh meter reservation") {
				return
			}
			if actual != nil {
				actual = cost(max(*actual, 0))
			}
			u := tokens{max(call.usage.Input, 0), max(call.usage.CachedInput, 0), max(call.usage.Output, 0)}
			wants[i] = outcomeOf(actual, uncertain, &u)
		})
	}
	wg.Wait()
	for _, want := range wants {
		if want != "" && call.want != "" {
			a.fail("%s has two settlements: %q and %q", call.id, call.want, want)
		}
		call.want += want
	}
	if call.want == "" {
		a.fail("%s has no settlement", call.id)
	}
	if err := a.meter.SettleCall(context.Background(), call.id, cost(1), false); err == nil {
		a.fail("%s settled again", call.id)
	}
}

// runMeterHistory gives the commands to concurrent actors, ends all calls and
// compares the mesh with what each caller knows.
func runMeterHistory(t *testing.T, seed uint64, ops []byte) {
	t.Helper()
	var mu sync.Mutex
	failed := false
	fail := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		failed = true
		t.Errorf(format, args...)
	}
	mesh := &chaosMesh{
		seed: seed, funds: fuzzFunds, calls: map[string]*meshCall{}, cancels: map[string]context.CancelFunc{},
	}
	server := httptest.NewServer(mesh)
	defer server.Close()
	token := filepath.Join(t.TempDir(), "mesh")
	if err := os.WriteFile(token, []byte("mesh-1"), 0o600); err != nil {
		t.Fatal(err)
	}
	meter := New(config.MeshMeter{URL: server.URL + "/.mesh/meter", TokenFile: token, Tenant: "homelab"},
		prices{}, slog.New(slog.DiscardHandler))
	defer meter.Close()
	meter.firstRetry = 100 * time.Microsecond
	// Only the mesh ends a request early, or the history depends on the clock.
	meter.limit = time.Minute

	actors := make([]*actor, 1+seed%4)
	var wg sync.WaitGroup
	for i := range actors {
		a := &actor{
			meter: meter, mesh: mesh, name: fmt.Sprintf("actor%d", i), rand: rand.New(rand.NewPCG(seed, uint64(i))), fail: fail,
		}
		actors[i] = a
		wg.Go(func() {
			for n := i; n < len(ops); n += len(actors) {
				a.step(ops[n])
			}
			for len(a.open) > 0 {
				a.settle(0, false)
			}
		})
	}
	wg.Wait()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := meter.Drain(ctx); err != nil {
		fail("drain: %v", err)
	}
	meter.mu.Lock()
	if len(meter.calls) != 0 || meter.pending != 0 {
		fail("%d calls and %d settlements are left", len(meter.calls), meter.pending)
	}
	meter.mu.Unlock()

	mesh.mu.Lock()
	defer mesh.mu.Unlock()
	for _, problem := range mesh.problems {
		fail("%s", problem)
	}
	funds := int64(fuzzFunds)
	for _, a := range actors {
		for _, call := range a.calls {
			at := mesh.calls[call.id]
			if at == nil {
				at = &meshCall{} // no request arrived
			}
			want := call.want
			switch {
			case at.kept:
				want = "open" // the client may not repeat a refused settlement
			case call.err != nil && at.state != "":
				want = "released" // by its request ID, without a handle
			}
			if at.state != want {
				fail("%s is %q at the mesh, want %q (reserve error: %v)", call.id, at.state, want, call.err)
			}
			var units int64
			switch {
			case at.state == "open" || at.state == "uncertain":
				units = at.estimate
			case strings.HasPrefix(at.state, "settled"):
				fmt.Sscanf(at.state, "settled %d", &units)
			}
			funds -= units
		}
	}
	if funds != mesh.funds {
		fail("the mesh has %d left, want %d", mesh.funds, funds)
	}
	if failed {
		t.Logf("replay with f.Add(uint64(%d), []byte(%q))", seed, ops)
	}
}

func TestMeterStatefulFuzz(t *testing.T) {
	const shards, histories = 8, 60
	for shard := range uint64(shards) {
		t.Run(fmt.Sprint(shard), func(t *testing.T) {
			t.Parallel()
			for i := range uint64(histories) {
				seed := shard*histories + i
				r := rand.New(rand.NewPCG(seed, 0x5eed))
				ops := make([]byte, 20+r.IntN(40))
				for i := range ops {
					ops[i] = byte(r.Uint32())
				}
				runMeterHistory(t, seed, ops)
				if t.Failed() {
					return
				}
			}
		})
	}
}

func FuzzMeterStateMachine(f *testing.F) {
	f.Add(uint64(0), []byte{})
	f.Add(uint64(0), []byte{0, 6})                                  // one call
	f.Add(uint64(4), []byte{0, 3, 3, 6, 5, 4})                      // usage, an unknown call and a drain
	f.Add(uint64(8), []byte{0, 0, 0, 0, 0, 0, 0, 0, 4})             // calls that stay open until the end
	f.Add(uint64(12), []byte{0, 7, 0, 7, 0, 7, 0, 7})               // rivals for each call
	f.Add(uint64(3), []byte("many callers reserve and settle now")) // four actors
	f.Add(uint64(1<<63+2), []byte{0, 1, 2, 3, 4, 5, 6, 7, 0, 1, 2, 3, 4, 5, 6, 7})
	f.Fuzz(func(t *testing.T, seed uint64, ops []byte) {
		runMeterHistory(t, seed, ops[:min(len(ops), 200)])
	})
}

// A long outage leaves a bounded number of settlements to do.
func TestRetriesAreBounded(t *testing.T) {
	w := newWorld(t)
	w.mustReserve(t, "last")
	w.mustReserve(t, "refused")
	w.locked(func() { w.before = fail("settle", -1, http.StatusServiceUnavailable) })
	left := func() int {
		w.Meter.mu.Lock()
		defer w.Meter.mu.Unlock()
		return w.pending
	}
	// SettleCall counts too while it runs, so this leaves space for one retry.
	const others = maxPending - 2
	w.Meter.mu.Lock()
	w.pending = others
	w.Meter.mu.Unlock()
	for i, id := range []string{"last", "refused"} {
		if err := w.SettleCall(t.Context(), id, cost(10), false); err == nil {
			t.Fatal("the settle did not report the outage")
		}
		if got := left(); got != others+1 {
			t.Fatalf("%d settlements are open after call %d, want %d", got, i, others+1)
		}
	}
	w.Meter.mu.Lock()
	w.pending -= others
	w.Meter.mu.Unlock()
	w.locked(func() { w.before = nil })
	w.mustDrain(t)
	w.expect(t, 1000-10-estimate, "settled 10", "open")
}
