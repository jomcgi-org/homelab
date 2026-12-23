// invariant: FACT-12
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/broker/relay"
	meshv1 "github.com/jomcgi/homelab/projects/session-mesh/proto/mesh/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type debit struct {
	id        string
	actual    int64
	uncertain bool
}

type fakeGrants struct {
	mu                    sync.Mutex
	deny                  bool
	reserveErr, settleErr error
	reserves              int
	total                 int64
	actor                 actorjwt.Identity
	provider, model       string
	closed                []debit
}

func (*fakeGrants) LookupGrant(context.Context, actorjwt.Identity) (relay.V2Grant, bool, error) {
	panic("ReserveCall owns admission")
}

func (*fakeGrants) EstimateMicros(string, string, int64) int64          { panic("unexpected estimate") }
func (*fakeGrants) ActualMicros(string, string, relay.TokenUsage) int64 { panic("unexpected pricing") }

func (g *fakeGrants) ReserveCall(_ context.Context, id string, actor actorjwt.Identity, provider, model string, estimate int64) (relay.V2Reservation, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reserves++
	g.actor, g.provider, g.model = actor, provider, model
	if !g.deny && g.reserveErr == nil {
		g.total += estimate
	}
	return relay.V2Reservation{ID: id, Allowed: !g.deny}, g.reserveErr
}

func (g *fakeGrants) SettleCall(_ context.Context, id string, actual *int64, uncertain bool) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = append(g.closed, debit{id, *actual, uncertain})
	return g.settleErr
}

func keyPair(t *testing.T, kid string) (ed25519.PrivateKey, []byte) {
	t.Helper()
	pub, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return private, fmt.Appendf(nil, `{"keys":[{"kty":"OKP","crv":"Ed25519","use":"sig","alg":"EdDSA","kid":%q,"x":%q}]}`,
		kid, base64.RawURLEncoding.EncodeToString(pub))
}

func testClaims() chargeClaims {
	return chargeClaims{
		Audience: "llm-broker", Expires: time.Now().Unix() + 120, JTI: "j1", TenantID: "t1",
		SessionID: "s1", ActorUID: "uid1", ActivationID: "run1", RequestID: "sandbox", TraceID: "tr1",
		Subjects: []chargeSubject{{"tenant", "t1"}, {"zone", "coder"}, {"actor", "worker"}, {"actor_uid", "uid1"}},
		Limits:   []chargeLimit{{"execution_budget", 100}},
	}
}

func signed(t *testing.T, key ed25519.PrivateKey, kid, typ, alg string, c chargeClaims) string {
	t.Helper()
	header := fmt.Appendf(nil, `{"typ":%q,"alg":%q,"kid":%q}`, typ, alg, kid)
	body, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding.EncodeToString
	input := enc(header) + "." + enc(body)
	return input + "." + enc(ed25519.Sign(key, []byte(input)))
}

func TestChargeToken(t *testing.T) {
	key, set := keyPair(t, "k")
	other, _ := keyPair(t, "k")
	v, err := newChargeVerifier(set, "")
	if err != nil {
		t.Fatal(err)
	}
	c := testClaims()
	c.WorkloadAsserted = true
	raw := signed(t, key, "k", "mesh-charge+jwt", "EdDSA", c)
	got, err := v.Verify(t.Context(), raw)
	if err != nil || !got.WorkloadAsserted || got.ActorUID != c.ActorUID || got.Limits[0].Max != 100 {
		t.Fatalf("verify = %+v, %v", got, err)
	}
	for _, bad := range []string{
		"broken", signed(t, key, "k", "JWT", "EdDSA", c),
		signed(t, key, "k", "mesh-charge+jwt", "HS256", c),
		signed(t, key, "other", "mesh-charge+jwt", "EdDSA", c),
		signed(t, other, "k", "mesh-charge+jwt", "EdDSA", c),
	} {
		if _, err := v.Verify(t.Context(), bad); err == nil {
			t.Fatal("accepted invalid header or signature")
		}
	}
	for name, mutate := range map[string]func(*chargeClaims){
		"aud":       func(c *chargeClaims) { c.Audience = "mesh" },
		"expired":   func(c *chargeClaims) { c.Expires = time.Now().Unix() },
		"actor":     func(c *chargeClaims) { c.ActorUID = "" },
		"tenant":    func(c *chargeClaims) { c.TenantID = " " },
		"jti":       func(c *chargeClaims) { c.JTI = "" },
		"path":      func(c *chargeClaims) { c.Subjects = nil },
		"email":     func(c *chargeClaims) { c.Subjects[0].ID = "a@example.test" },
		"ip":        func(c *chargeClaims) { c.Subjects[0].ID = "127.0.0.1" },
		"space":     func(c *chargeClaims) { c.Subjects[0].ID = "two words" },
		"limits":    func(c *chargeClaims) { c.Limits = nil },
		"unit":      func(c *chargeClaims) { c.Limits[0].Kind = "rate" },
		"zero":      func(c *chargeClaims) { c.Limits[0].Max = 0 },
		"duplicate": func(c *chargeClaims) { c.Limits = append(c.Limits, c.Limits[0]) },
	} {
		bad := testClaims()
		mutate(&bad)
		if _, err := v.Verify(t.Context(), signed(t, key, "k", "mesh-charge+jwt", "EdDSA", bad)); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	v.Invalidate(c.JTI)
	if _, err := v.Verify(t.Context(), raw); err == nil {
		t.Fatal("accepted invalidated workload assertion")
	}
}

func TestUnknownKIDRefreshesJWKS(t *testing.T) {
	first, one := keyPair(t, "a")
	second, two := keyPair(t, "b")
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Write(one)
		} else {
			w.Write(two)
		}
	}))
	defer s.Close()
	v, err := newChargeVerifier(nil, s.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, kid := range []string{"a", "a", "b", "b"} {
		key := first
		if kid == "b" {
			key = second
		}
		if _, err := v.Verify(t.Context(), signed(t, key, kid, "mesh-charge+jwt", "EdDSA", testClaims())); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("key fetches = %d", calls.Load())
	}
}

type fixture struct {
	*bridge
	ctx   context.Context
	store *fakeGrants
	out   []UsageEnvelope
}

func setup(t *testing.T) *fixture {
	t.Helper()
	key, set := keyPair(t, "k")
	v, err := newChargeVerifier(set, "")
	if err != nil {
		t.Fatal(err)
	}
	raw := signed(t, key, "k", "mesh-charge+jwt", "EdDSA", testClaims())
	f := &fixture{
		ctx:   metadata.NewIncomingContext(t.Context(), metadata.Pairs("x-mesh-charge-token", raw)),
		store: &fakeGrants{},
	}
	f.bridge = newBridge(f.store, v, "", func(_ context.Context, e UsageEnvelope) { f.out = append(f.out, e) })
	return f
}

func request() *meshv1.ReserveRequest {
	q := &meshv1.ReserveRequest{
		RequestId: "bucket", HolderId: "pod", Jti: proto.String("j1"), JtiCap: proto.Uint64(100),
		UnitKind: "execution_budget", MinUnits: 10, RequestedUnits: 100, TtlSeconds: 30,
		CostBasis:   &meshv1.CostBasis{Model: "model-1", CredentialSource: "provider"},
		RequestHash: []byte("hash"),
	}
	for _, s := range testClaims().Subjects {
		q.Subjects = append(q.Subjects, &meshv1.Subject{Kind: s.Kind, Id: s.ID})
	}
	return q
}

func code(t *testing.T, err error, want codes.Code) {
	t.Helper()
	if status.Code(err) != want {
		t.Fatalf("want %v, got %v", want, err)
	}
}

func TestReserve(t *testing.T) {
	f := setup(t)
	q := request()
	_, err := f.Reserve(t.Context(), q)
	code(t, err, codes.Unauthenticated)
	f.store.reserveErr = errors.New("DB down")
	_, err = f.Reserve(f.ctx, q)
	code(t, err, codes.Unavailable)
	f.store.reserveErr, f.store.deny = nil, true
	_, err = f.Reserve(f.ctx, q)
	code(t, err, codes.ResourceExhausted)
	f.store.deny = false
	q.HolderId = "other"
	r, err := f.Reserve(f.ctx, q)
	code(t, err, codes.OK)
	if r.GrantedUnits != 100 || r.ReservationId == "" || f.store.total != 100 ||
		f.store.actor != (actorjwt.Identity{Subject: "actor/coder/worker", ActorUID: "uid1", Atespace: "coder", ActorName: "worker"}) ||
		f.store.provider != "provider" || f.store.model != "model-1" {
		t.Fatalf("unexpected grant %v, actor %+v", r, f.store.actor)
	}
	q.TtlSeconds++
	again, err := f.Reserve(f.ctx, q)
	code(t, err, codes.OK)
	if !proto.Equal(r, again) || f.store.reserves != 3 {
		t.Fatalf("replay = %v, DB calls = %d", again, f.store.reserves)
	}
	q.CostBasis.MaxOutputTokens++
	_, err = f.Reserve(f.ctx, q)
	code(t, err, codes.AlreadyExists)
	q.RequestId = "new"
	q.RequestHash[0]++
	_, err = f.Reserve(f.ctx, q)
	code(t, err, codes.AlreadyExists)
}

func TestReserveValidation(t *testing.T) {
	f := setup(t)
	for _, change := range []func(*meshv1.ReserveRequest){
		func(q *meshv1.ReserveRequest) { q.RequestId = "" },
		func(q *meshv1.ReserveRequest) { q.HolderId = "" },
		func(q *meshv1.ReserveRequest) { q.Subjects[0].Id = "a@example.test" },
		func(q *meshv1.ReserveRequest) { q.Subjects = nil },
		func(q *meshv1.ReserveRequest) { q.CostBasis = nil },
		func(q *meshv1.ReserveRequest) { q.UnitKind = "rate" },
		func(q *meshv1.ReserveRequest) { q.MinUnits = 0 },
		func(q *meshv1.ReserveRequest) { q.MinUnits = 101 },
		func(q *meshv1.ReserveRequest) { q.RequestedUnits = math.MaxUint64 },
		func(q *meshv1.ReserveRequest) { q.TtlSeconds = 0 },
	} {
		q := request()
		change(q)
		_, err := f.Reserve(f.ctx, q)
		code(t, err, codes.InvalidArgument)
	}
	for _, change := range []func(*meshv1.ReserveRequest){
		func(q *meshv1.ReserveRequest) { q.Subjects[1].Id = "reviewer" },
		func(q *meshv1.ReserveRequest) { q.Jti = proto.String("other") },
		func(q *meshv1.ReserveRequest) { q.JtiCap = proto.Uint64(101) },
		func(q *meshv1.ReserveRequest) { q.UnitKind = "customer_credits" },
	} {
		q := request()
		change(q)
		_, err := f.Reserve(f.ctx, q)
		code(t, err, codes.PermissionDenied)
	}
	if f.store.reserves != 0 {
		t.Fatal("invalid request reached FACT-12")
	}
}

func TestSingleOwner(t *testing.T) {
	f := setup(t)
	start := make(chan struct{})
	results := make(chan codes.Code, 50)
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() {
			q := request()
			q.RequestId, q.HolderId = fmt.Sprint(i), fmt.Sprint(i%2)
			q.RequestedUnits = 17
			<-start
			_, err := f.Reserve(f.ctx, q)
			results <- status.Code(err)
		})
	}
	close(start)
	wg.Wait()
	close(results)
	counts := map[codes.Code]int{}
	for result := range results {
		counts[result]++
	}
	if counts[codes.OK] != 6 || counts[codes.AlreadyExists] != 25 || counts[codes.ResourceExhausted] != 19 ||
		f.store.total != 100 || f.store.reserves != 6 {
		t.Fatalf("results %v, reserved %d in %d calls", counts, f.store.total, f.store.reserves)
	}
}

func (f *fixture) begin(t *testing.T) *meshv1.SettleRequest {
	t.Helper()
	r, err := f.Reserve(f.ctx, request())
	code(t, err, codes.OK)
	return &meshv1.SettleRequest{
		ReservationId: r.ReservationId, FencingEpoch: r.FencingEpoch, SettleSeq: 1,
		SpentUnits: 10, AuthorizedThroughUnits: 40,
	}
}

func tokens(id string) *meshv1.UsageEvent {
	return &meshv1.UsageEvent{
		UsageEventId: id, AttemptId: "attempt", Subjects: request().Subjects,
		SessionId: "s1", TraceId: "tr1", ActorUid: "uid1", ActivationId: "run1",
		Kind: &meshv1.UsageEvent_Tokens{Tokens: &meshv1.TokenUsage{Model: "model-1", InputTokens: 32, OutputTokens: 12}},
	}
}

func TestWatermarksAndDrain(t *testing.T) {
	f := setup(t)
	q := f.begin(t)
	ack, err := f.Settle(f.ctx, q)
	code(t, err, codes.OK)
	q.SettleSeq = 2
	for _, pair := range [][2]uint64{{9, 40}, {10, 39}, {42, 41}, {10, 101}} {
		q.SpentUnits, q.AuthorizedThroughUnits = pair[0], pair[1]
		_, err = f.Settle(f.ctx, q)
		code(t, err, codes.FailedPrecondition)
	}
	q.SettleSeq = 0
	q.Final = true
	stale, err := f.Settle(f.ctx, q)
	code(t, err, codes.OK)
	if !proto.Equal(ack, stale) || len(f.store.closed) != 0 {
		t.Fatal("stale settlement changed the reservation")
	}
	q.SettleSeq, q.SpentUnits, q.AuthorizedThroughUnits = 2, 15, 50
	q.UnresolvedAttemptIds = []string{"attempt"}
	for range 2 {
		ack, err = f.Settle(f.ctx, q)
		code(t, err, codes.OK)
		if !ack.Final || ack.SettleSeq != 2 {
			t.Fatalf("ack = %v", ack)
		}
	}
	if len(f.store.closed) != 1 || f.store.closed[0] != (debit{q.ReservationId, 15, true}) {
		t.Fatalf("drain closed %+v", f.store.closed)
	}
	q.SettleSeq, q.SpentUnits, q.UnresolvedAttemptIds = 3, 34, nil
	q.UsageEvents = []*meshv1.UsageEvent{tokens("late")}
	for range 2 {
		ack, err = f.Settle(f.ctx, q)
		code(t, err, codes.OK)
		if !ack.Final || ack.SettleSeq != 3 {
			t.Fatalf("late ack = %v", ack)
		}
	}
	account := f.reservations[q.ReservationId].budget
	if account.spent != 34 || account.used != 100 || len(f.out) != 1 || len(f.store.closed) != 1 {
		t.Fatalf("post-drain charge = %+v, events %d, closes %v", account, len(f.out), f.store.closed)
	}
}

func TestFencedLateUsage(t *testing.T) {
	f := setup(t)
	q := f.begin(t)
	_, err := f.Settle(f.ctx, q)
	code(t, err, codes.OK)
	r := f.reservations[q.ReservationId]
	f.now = func() time.Time { return r.expires }
	q.SettleSeq, q.SpentUnits = 2, 28
	unbacked := tokens("unbacked")
	unbacked.AttemptId = ""
	q.UsageEvents = []*meshv1.UsageEvent{unbacked}
	_, err = f.Settle(f.ctx, q)
	code(t, err, codes.FailedPrecondition)
	if r.spent != 10 || len(f.out) != 0 || len(f.store.closed) != 1 || !f.store.closed[0].uncertain {
		t.Fatal("expiry released spend or recorded unbacked usage")
	}
	event := tokens("late")
	_, err = f.EmitUsage(f.ctx, &meshv1.EmitUsageRequest{UsageEvents: []*meshv1.UsageEvent{event}})
	code(t, err, codes.OK)
	q.UsageEvents = append(q.UsageEvents, event)
	for range 2 {
		_, err = f.Settle(f.ctx, q)
		code(t, err, codes.FailedPrecondition)
	}
	if r.spent != 28 || r.budget.spent != 28 || len(f.out) != 1 || f.out[0].UsageEventID != "late" {
		t.Fatalf("fenced spend %d, events %+v", r.spent, f.out)
	}
}

func TestCleanCloseAndLateDelta(t *testing.T) {
	f := setup(t)
	q := f.begin(t)
	q.Final = true
	_, err := f.Settle(f.ctx, q)
	code(t, err, codes.OK)
	q.SettleSeq, q.SpentUnits, q.AuthorizedThroughUnits = 2, 45, 45
	q.UsageEvents = []*meshv1.UsageEvent{tokens("late")}
	for range 2 {
		_, err = f.Settle(f.ctx, q)
		code(t, err, codes.OK)
	}
	if len(f.store.closed) != 2 || f.store.closed[0] != (debit{q.ReservationId, 10, false}) ||
		f.store.closed[1].actual != 35 || f.store.closed[1].id == q.ReservationId || f.store.total != 135 {
		t.Fatalf("bad supplemental debit %+v", f.store.closed)
	}
	next := request()
	next.RequestId = "next"
	r, err := f.Reserve(f.ctx, next)
	code(t, err, codes.OK)
	if r.GrantedUnits != 55 {
		t.Fatalf("remaining grant = %d", r.GrantedUnits)
	}
}

func TestFailedCloseBelongsToStore(t *testing.T) {
	f := setup(t)
	q := f.begin(t)
	f.store.settleErr = errors.New("DB unavailable")
	q.Final = true
	for range 2 {
		_, err := f.Settle(f.ctx, q)
		code(t, err, codes.Unavailable)
	}
	if len(f.store.closed) != 1 {
		t.Fatal("bridge duplicated the store's background retry")
	}
}

func TestRevocationFencesOutstandingGrant(t *testing.T) {
	f := setup(t)
	q := f.begin(t)
	f.verifier.Invalidate("j1")
	_, err := f.Reserve(f.ctx, request())
	code(t, err, codes.Unauthenticated)
	_, err = f.Settle(f.ctx, q)
	code(t, err, codes.FailedPrecondition)
	if len(f.store.closed) != 1 || !f.store.closed[0].uncertain {
		t.Fatal("revocation failed to hold outstanding grant")
	}
}

func TestUsage(t *testing.T) {
	f := setup(t)
	turn := tokens("turn")
	turn.Kind = &meshv1.UsageEvent_Turn{Turn: &meshv1.TurnUsage{Turns: 1, Actions: 3}}
	q := &meshv1.EmitUsageRequest{UsageEvents: []*meshv1.UsageEvent{turn, tokens("tokens")}}
	for i, cpu := range []uint64{50, 20, 70, 15, 12} {
		e := tokens(fmt.Sprintf("infra-%d", i))
		e.Kind = &meshv1.UsageEvent_Infra{Infra: &meshv1.InfraUsage{CpuMs: cpu, PoolClass: "small"}}
		if i == 3 {
			e.ActivationId = "run2"
		}
		if i == 4 {
			e.ActorUid = "uid2"
		}
		q.UsageEvents = append(q.UsageEvents, e)
	}
	for range 2 {
		_, err := f.EmitUsage(f.ctx, q)
		code(t, err, codes.OK)
	}
	if len(f.out) != 7 || f.out[0].Kind != "turn" || f.out[1].Kind != "tokens" || f.out[2].Kind != "infra" {
		t.Fatalf("usage = %+v", f.out)
	}
	var total uint64
	for _, out := range f.out {
		total += out.CPUDeltaMS
		body, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{`"usage_event_id":`, `"session_id":"s1"`, `"trace_id":"tr1"`, `"subjects":[`, `"kind":`} {
			if !strings.Contains(string(body), field) {
				t.Fatalf("missing %s in %s", field, body)
			}
		}
	}
	if total != 97 || f.cpu[activation{"uid1", "run1"}] != 70 {
		t.Fatalf("CPU = %d, maxima = %v", total, f.cpu)
	}
	for _, pii := range []string{"email@example.test", "two words", "192.0.2.1"} {
		e := tokens("bad")
		e.Subjects[0].Id = pii
		_, err := f.EmitUsage(f.ctx, &meshv1.EmitUsageRequest{UsageEvents: []*meshv1.UsageEvent{tokens("ok"), e}})
		code(t, err, codes.InvalidArgument)
		if strings.Contains(err.Error(), pii) || len(f.out) != 7 {
			t.Fatal("invalid batch reached the sink or disclosed PII")
		}
	}
}
