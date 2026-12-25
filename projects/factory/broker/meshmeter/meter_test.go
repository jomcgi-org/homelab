// invariant: FACT-12
package meshmeter

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	meshv1 "github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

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

// lease is one reservation at the fake meter.
type lease struct {
	request  *meshv1.ReserveRequest
	response *meshv1.ReserveResponse
	last     *meshv1.SettleRequest
	attempt  string
	state    string // of the closed reservation
	spent    uint64
}

// world has the session mesh, which mints, and the meter. The meter applies the
// rules of broker-meter: the same request gets the same answer, one attempt per
// lease, and no cost above the grant.
type world struct {
	meshv1.UnimplementedMeterServiceServer
	*Meter
	dir string

	mu         sync.Mutex
	leases     []*lease
	events     []*meshv1.UsageEvent
	mints      []map[string]any
	funds      uint64
	slots      int
	bearer     string // that the meter accepts
	mintBearer string
	mintAnswer func(http.ResponseWriter) bool
	// fault runs around each meter call. It can refuse the call before the meter
	// sees it, or lose the answer.
	before, after func(rpc string) error
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{dir: t.TempDir(), funds: 1000, slots: 1, bearer: "Bearer meter-1", mintBearer: "Bearer mint-1"}
	mint := httptest.NewServer(http.HandlerFunc(w.serveMint))
	t.Cleanup(mint.Close)
	tls := httptest.NewTLSServer(nil)
	t.Cleanup(tls.Close)
	w.write(t, "ca.crt", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tls.Certificate().Raw})))
	w.write(t, "meter", "meter-1\n")
	w.write(t, "mint", "mint-1\n")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer(grpc.Creds(credentials.NewServerTLSFromCert(&tls.TLS.Certificates[0])))
	meshv1.RegisterMeterServiceServer(server, w)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	w.Meter, err = New(config.MeshMeter{
		Endpoint: listener.Addr().String(), ChargeTokenURL: mint.URL + "/.mesh/meter/charge-token",
		CAFile: w.path("ca.crt"), TokenFile: w.path("meter"), MintTokenFile: w.path("mint"),
		Tenant: "homelab", Holder: "broker-0",
	}, prices{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	w.firstRetry = time.Hour // the test does the retries
	return w
}

func (w *world) path(name string) string { return filepath.Join(w.dir, name) }

func (w *world) write(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(w.path(name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (w *world) serveMint(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.mintAnswer != nil && w.mintAnswer(rw) {
		return
	}
	var in map[string]any
	if r.Method != http.MethodPost || r.URL.Path != "/.mesh/meter/charge-token" || r.Header.Get("Authorization") != w.mintBearer ||
		json.NewDecoder(r.Body).Decode(&in) != nil {
		http.Error(rw, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	w.mints = append(w.mints, in)
	fmt.Fprintf(rw, `{"charge_token":"token-%s","jti":"j","expires_at":1}`, in["request_id"])
}

func (w *world) admit(ctx context.Context) error {
	if got := metadata.ValueFromIncomingContext(ctx, "authorization"); !slices.Equal(got, []string{w.bearer}) {
		return status.Error(codes.Unauthenticated, "meter service credential required")
	}
	return nil
}

// guarded applies the injected faults to one meter call.
func guarded[T any](ctx context.Context, w *world, rpc string, call func() (T, error)) (answer T, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.admit(ctx); err != nil {
		return answer, err
	}
	if w.before != nil {
		if err := w.before(rpc); err != nil {
			return answer, err
		}
	}
	got, err := call()
	if err == nil && w.after != nil {
		err = w.after(rpc)
	}
	if err != nil {
		return answer, err
	}
	return got, nil
}

func (w *world) Reserve(ctx context.Context, q *meshv1.ReserveRequest) (*meshv1.ReserveResponse, error) {
	return guarded(ctx, w, "reserve", func() (*meshv1.ReserveResponse, error) {
		if got := metadata.ValueFromIncomingContext(ctx, "x-mesh-charge-token"); !slices.Equal(got, []string{"token-" + q.RequestId}) {
			return nil, status.Error(codes.Unauthenticated, "invalid mesh charge token")
		}
		for _, l := range w.leases {
			if l.request.RequestId == q.RequestId {
				if !proto.Equal(l.request, q) {
					return nil, status.Error(codes.AlreadyExists, "conflicting request")
				}
				return l.response, nil
			}
		}
		if w.slots == 0 || w.funds < q.MinUnits {
			return nil, status.Error(codes.ResourceExhausted, "grant unavailable")
		}
		w.slots--
		w.funds -= q.MinUnits
		l := &lease{request: q, response: &meshv1.ReserveResponse{
			ReservationId: fmt.Sprintf("lease-%d", len(w.leases)), FencingEpoch: 1, GrantedUnits: q.MinUnits,
		}}
		w.leases = append(w.leases, l)
		return l.response, nil
	})
}

func (w *world) Settle(ctx context.Context, q *meshv1.SettleRequest) (*meshv1.SettleResponse, error) {
	return guarded(ctx, w, "settle", func() (*meshv1.SettleResponse, error) {
		i := slices.IndexFunc(w.leases, func(l *lease) bool { return l.response.ReservationId == q.ReservationId })
		if i < 0 {
			return nil, status.Error(codes.NotFound, "unknown reservation")
		}
		l, ack := w.leases[i], &meshv1.SettleResponse{SettleSeq: q.SettleSeq, Final: q.Final}
		if proto.Equal(l.last, q) {
			return ack, nil
		}
		bad := status.Error(codes.FailedPrecondition, "invalid settlement counters")
		granted := l.response.GrantedUnits
		if l.state != "" || q.FencingEpoch != 1 || q.SettleSeq <= l.last.GetSettleSeq() || q.SpentUnits > q.AuthorizedThroughUnits {
			return nil, bad
		}
		open := len(q.UnresolvedAttemptIds) == 1
		switch {
		case open:
			if q.AuthorizedThroughUnits != granted || q.SpentUnits != 0 || len(q.UsageEvents) != 0 ||
				l.attempt == "" && q.Final || l.attempt != "" && l.attempt != q.UnresolvedAttemptIds[0] {
				return nil, bad
			}
			l.attempt = q.UnresolvedAttemptIds[0]
		case l.attempt == "":
			if q.AuthorizedThroughUnits != 0 || len(q.UsageEvents) != 0 {
				return nil, bad
			}
		default:
			if q.AuthorizedThroughUnits != granted || len(q.UsageEvents) != 1 || q.UsageEvents[0].AttemptId != l.attempt ||
				q.UsageEvents[0].GetTokens().GetModel() != l.request.CostBasis.Model {
				return nil, bad
			}
		}
		l.last = q
		if q.Final {
			w.slots++
			l.state, l.spent = "settled", q.SpentUnits
			if open {
				l.state = "uncertain"
			} else {
				w.funds += granted - q.SpentUnits
			}
			w.events = append(w.events, q.UsageEvents...)
		}
		return ack, nil
	})
}

// expect compares the leases, oldest first, and the money that is left.
func (w *world) expect(t *testing.T, funds uint64, want ...string) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	var got []string
	for _, l := range w.leases {
		state := l.state
		if state == "" {
			state = "open"
			if l.attempt != "" {
				state = "registered"
			}
		}
		got = append(got, fmt.Sprintf("%s %d", state, l.spent))
	}
	if !slices.Equal(got, want) || w.funds != funds {
		t.Fatalf("leases %q with %d left, want %q with %d", got, w.funds, want, funds)
	}
}

func (w *world) locked(change func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	change()
}

func (w *world) fault(before, after func(string) error) {
	w.locked(func() { w.before, w.after = before, after })
}

// lose fails the nth call of rpc after the meter has applied it.
func lose(rpc string, nth int) func(string) error {
	return func(got string) error {
		if got == rpc {
			if nth--; nth == 0 {
				return status.Error(codes.Unavailable, "connection lost")
			}
		}
		return nil
	}
}

func (w *world) mustReserve(t *testing.T, id string) {
	t.Helper()
	if res, err := w.ReserveCall(t.Context(), id, worker, "codex", "model-1", estimate); err != nil || !res.Allowed || res.ID != id {
		t.Fatalf("reserve %s: %+v, %v", id, res, err)
	}
}

func (w *world) mustDrain(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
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
		funds     uint64
		want      []string
	}{
		"below the estimate": {cost(40), false, 960, []string{"settled 40"}},
		"at the estimate":    {cost(100), false, 900, []string{"settled 100"}},
		"above the estimate": {cost(250), false, 750, []string{"settled 100", "settled 150"}},
		"free":               {cost(0), false, 1000, []string{"settled 0"}},
		"never dispatched":   {nil, false, 1000, []string{"settled 0"}},
		"no usage was seen":  {nil, true, 900, []string{"uncertain 0"}},
		"a negative cost":    {cost(-5), false, 1000, []string{"settled 0"}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.mustReserve(t, "call")
			w.expect(t, 900, "registered 0") // before the provider sees the call
			w.RecordUsage("call", relay.TokenUsage{Input: 30, CachedInput: 20, Output: 10})
			if err := w.SettleCall(t.Context(), "call", tc.actual, tc.uncertain); err != nil {
				t.Fatal(err)
			}
			w.expect(t, tc.funds, tc.want...)
			w.mustDrain(t)
			if tc.uncertain {
				return
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			tokens := w.events[0].GetTokens()
			if tokens.InputTokens != 30 || tokens.CachedTokens != 20 || tokens.OutputTokens != 10 || w.events[0].ActorUid != "uid-1" {
				t.Fatalf("usage event %v", w.events[0])
			}
			// The rest of a cost must not count the tokens again.
			if len(w.events) == 2 && w.events[1].GetTokens().InputTokens != 0 {
				t.Fatalf("usage event of the rest %v", w.events[1])
			}
		})
	}
}

func TestRequestsNameTheActorAndTheBroker(t *testing.T) {
	w := newWorld(t)
	w.mustReserve(t, "call")
	w.mu.Lock()
	defer w.mu.Unlock()
	raw, _ := json.Marshal(w.mints[0])
	want := `{"activation_id":"uid-1","actor_uid":"uid-1","limits":[{"max_units":100,"unit_kind":"provider_cash_exposure"}],` +
		`"request_id":"call","session_id":"turn-1","subjects":[{"id":"homelab","kind":"tenant"},{"id":"space","kind":"atespace"},` +
		`{"id":"turn-1","kind":"actor"},{"id":"uid-1","kind":"actor_uid"}],"trace_id":"call","ttl_seconds":3600}`
	if string(raw) != want {
		t.Errorf("mint request\n%s, want\n%s", raw, want)
	}
	q := w.leases[0].request
	if q.HolderId != "broker-0" || q.UnitKind != unitKind || q.MinUnits != 100 || q.RequestedUnits != 100 || q.TtlSeconds != 3600 ||
		q.CostBasis.Model != "model-1" || q.CostBasis.CredentialSource != "codex" || len(q.Subjects) != 4 {
		t.Errorf("reserve request %v", q)
	}
}

func TestRefusedCall(t *testing.T) {
	w := newWorld(t)
	w.locked(func() { w.funds = estimate - 1 })
	res, err := w.ReserveCall(t.Context(), "call", worker, "claude", "model-1", estimate)
	if err != nil || res.Allowed || res.Reason != "budget_exceeded" {
		t.Fatalf("without funds: %+v, %v", res, err)
	}
	res, err = w.ReserveCall(t.Context(), "call", actorjwt.Identity{Atespace: "space", ActorName: "x"}, "claude", "model-1", estimate)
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
			w.mintAnswer = func(rw http.ResponseWriter) bool {
				rw.WriteHeader(code)
				_, _ = rw.Write([]byte(body))
				return true
			}
		}
	}
	for name, breakIt := range map[string]func(*world){
		"the zone may not mint":      answer(http.StatusForbidden, `{"error":"forbidden"}`),
		"the meter extension is off": answer(http.StatusNotFound, ""),
		"the keys are unavailable":   answer(http.StatusServiceUnavailable, `{"error":"keys_unavailable"}`),
		"the mint answers no token":  answer(http.StatusOK, `{}`),
		"the mint redirects":         answer(http.StatusTemporaryRedirect, ""),
		"the mint refuses the token": func(w *world) { w.mintBearer = "Bearer other" },
		"the meter refuses the pod":  func(w *world) { w.bearer = "Bearer other" },
		"no projected mint token":    func(w *world) { os.Remove(w.path("mint")) },
		"no projected meter token":   func(w *world) { os.Remove(w.path("meter")) },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.locked(func() { breakIt(w) })
			if res, err := w.ReserveCall(t.Context(), "call", worker, "codex", "model-1", estimate); err == nil || res.Allowed {
				t.Fatalf("reserved: %+v", res)
			} else if strings.Contains(err.Error(), "mint-1") || strings.Contains(err.Error(), "meter-1") {
				t.Fatalf("the error shows a credential: %v", err)
			}
			w.expect(t, 1000)
			w.mustDrain(t) // nothing is left to undo
		})
	}
}

// The meter applies a step, but its answer does not arrive.
func TestLostAnswerHoldsNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		rpc  string
		nth  int
		want string
	}{
		"reserve":  {"reserve", 1, "open 0"},
		"register": {"settle", 1, "registered 0"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.fault(nil, lose(tc.rpc, tc.nth))
			if _, err := w.ReserveCall(t.Context(), "call", worker, "codex", "model-1", estimate); err == nil {
				t.Fatal("reserved without an answer")
			}
			w.expect(t, 900, tc.want)
			if w.closeEnded() {
				t.Fatal("the reservation is still in the queue after its release")
			}
			w.expect(t, 1000, "settled 0")
			w.mustDrain(t)
			w.mustReserve(t, "next")
		})
	}
}

func TestReserveThatNeverArrivedIsForgotten(t *testing.T) {
	w := newWorld(t)
	down := func(string) error { return status.Error(codes.Unavailable, "down") }
	w.fault(down, nil)
	if _, err := w.ReserveCall(t.Context(), "call", worker, "codex", "model-1", estimate); err == nil {
		t.Fatal("reserved while the meter is down")
	}
	if !w.closeEnded() {
		t.Fatal("the broker forgot a reserve while the meter is down")
	}
	w.fault(nil, nil)
	w.locked(func() { w.funds = 0 })
	if w.closeEnded() {
		t.Fatal("the broker still asks for a reserve that holds nothing")
	}
	w.expect(t, 0)
}

func TestSettleIsRepeatedAndCountsOnce(t *testing.T) {
	down := func(string) error { return status.Error(codes.Unavailable, "down") }
	for name, tc := range map[string]struct {
		before, after func(string) error
		held          []string
	}{
		"the meter is down":  {down, nil, []string{"registered 0"}},
		"the answer is lost": {nil, lose("settle", 1), []string{"settled 100", "settled 150"}},
		// reserve, register and settle of the rest follow the first settle.
		"the rest is lost": {nil, lose("reserve", 1), []string{"settled 100", "open 0"}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.mustReserve(t, "call")
			w.fault(tc.before, tc.after)
			if err := w.SettleCall(t.Context(), "call", cost(250), false); err == nil {
				t.Fatal("the settle did not report the fault")
			}
			var funds uint64
			w.locked(func() { funds = w.funds })
			w.expect(t, funds, tc.held...)
			w.fault(nil, nil)
			if w.closeEnded() {
				t.Fatal("the reservation is still in the queue")
			}
			w.expect(t, 750, "settled 100", "settled 150")
			w.mustDrain(t)
			w.locked(func() {
				if len(w.events) != 2 {
					t.Errorf("%d usage events", len(w.events))
				}
			})
		})
	}
}

// The turn starts its next call before the broker can charge the rest.
func TestRestWaitsForACallSlot(t *testing.T) {
	w := newWorld(t)
	w.mustReserve(t, "call")
	w.fault(func(rpc string) error {
		if rpc == "reserve" {
			return status.Error(codes.ResourceExhausted, "grant unavailable")
		}
		return nil
	}, nil)
	if err := w.SettleCall(t.Context(), "call", cost(130), false); err == nil {
		t.Fatal("the settle did not report the refusal")
	}
	if !w.closeEnded() {
		t.Fatal("the broker forgot the rest of the cost")
	}
	w.expect(t, 900, "settled 100")
	w.fault(nil, nil)
	if w.closeEnded() {
		t.Fatal("the rest is still in the queue")
	}
	w.expect(t, 870, "settled 100", "settled 30")

	// A turn without any budget left ends the attempts.
	w.mustReserve(t, "last")
	w.locked(func() { w.funds = 0 })
	if err := w.SettleCall(t.Context(), "last", cost(130), false); err == nil {
		t.Fatal("charged above the budget")
	}
	w.ended[0].since = time.Now().Add(-refusedFor)
	if w.closeEnded() {
		t.Fatal("the broker still charges a rest that the budget refuses")
	}
}

// The meter has closed the lease itself. Another settle cannot change that.
func TestExpiredLeaseIsNotRepeated(t *testing.T) {
	w := newWorld(t)
	w.mustReserve(t, "call")
	w.fault(func(string) error { return status.Error(codes.FailedPrecondition, "fenced: reservation expired") }, nil)
	if err := w.SettleCall(t.Context(), "call", cost(10), false); err == nil {
		t.Fatal("the settle did not report the expired lease")
	}
	w.mustDrain(t)
	if err := w.SettleCall(t.Context(), "call", nil, true); err == nil {
		t.Fatal("settled an unknown call")
	}
}

func TestDrainWaitsForOpenCalls(t *testing.T) {
	w := newWorld(t)
	w.mustReserve(t, "call")
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := w.Drain(ctx); err == nil || !strings.Contains(err.Error(), "1 mesh meter reservations") {
		t.Fatalf("drained with an open call: %v", err)
	}
	if err := w.SettleCall(t.Context(), "call", nil, true); err != nil {
		t.Fatal(err)
	}
	w.mustDrain(t)
}

func TestProjectedTokensRotate(t *testing.T) {
	w := newWorld(t)
	w.mustReserve(t, "call")
	w.write(t, "meter", "meter-2")
	w.write(t, "mint", "mint-2")
	w.locked(func() { w.bearer, w.mintBearer = "Bearer meter-2", "Bearer mint-2" })
	if err := w.SettleCall(t.Context(), "call", cost(1), false); err != nil {
		t.Fatal(err)
	}
	w.mustReserve(t, "next")
}

func TestMeterCertificateIsVerified(t *testing.T) {
	w := newWorld(t)
	if err := os.Remove(w.path("ca.crt")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.ReserveCall(t.Context(), "call", worker, "codex", "model-1", estimate); err == nil {
		t.Fatal("reserved at a meter without a trusted certificate")
	}
	w.expect(t, 1000)
	for name, ca := range map[string]string{"missing": w.path("ca.crt"), "empty": w.path("empty")} {
		w.write(t, "empty", "")
		if _, err := New(config.MeshMeter{Endpoint: "meter:1", CAFile: ca}, prices{}, slog.Default()); err == nil {
			t.Errorf("started with a CA file that is %s", name)
		}
	}
}
