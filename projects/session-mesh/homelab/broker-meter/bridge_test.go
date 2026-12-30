// invariant: FACT-12
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	meshv1 "github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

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
		Limits:   []chargeLimit{{cash, 100}},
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

	raw := signed(t, key, "k", "mesh-charge+jwt", "EdDSA", c)
	got, err := v.Verify(t.Context(), raw)
	if err != nil || got.WorkloadAsserted || got.ActorUID != c.ActorUID || got.Limits[0].Max != 100 {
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
		"asserted":      func(c *chargeClaims) { c.WorkloadAsserted = true },
		"aud":           func(c *chargeClaims) { c.Audience = "mesh" },
		"expired":       func(c *chargeClaims) { c.Expires = time.Now().Unix() },
		"actor":         func(c *chargeClaims) { c.ActorUID = "" },
		"tenant":        func(c *chargeClaims) { c.TenantID = " " },
		"jti":           func(c *chargeClaims) { c.JTI = "" },
		"path":          func(c *chargeClaims) { c.Subjects = nil },
		"email":         func(c *chargeClaims) { c.Subjects[0].ID = "a@example.test" },
		"ip":            func(c *chargeClaims) { c.Subjects[0].ID = "127.0.0.1" },
		"ip-jti":        func(c *chargeClaims) { c.JTI = "192.0.2.1" },
		"ip-tenant":     func(c *chargeClaims) { c.TenantID = "192.0.2.1" },
		"ip-actor":      func(c *chargeClaims) { c.ActorUID = "192.0.2.1" },
		"ip-session":    func(c *chargeClaims) { c.SessionID = "192.0.2.1" },
		"ip-activation": func(c *chargeClaims) { c.ActivationID = "192.0.2.1" },
		"ip-request":    func(c *chargeClaims) { c.RequestID = "192.0.2.1" },
		"ip-trace":      func(c *chargeClaims) { c.TraceID = "192.0.2.1" },
		"ip-attempt":    func(c *chargeClaims) { c.AttemptID = proto.String("192.0.2.1") },
		"ip-event":      func(c *chargeClaims) { c.UsageEventID = proto.String("192.0.2.1") },
		"ip-holder":     func(c *chargeClaims) { c.HolderID = proto.String("192.0.2.1") },
		"space":         func(c *chargeClaims) { c.Subjects[0].ID = "two words" },
		"limits":        func(c *chargeClaims) { c.Limits = nil },
		"unit":          func(c *chargeClaims) { c.Limits[0].Kind = "rate" },
		"zero":          func(c *chargeClaims) { c.Limits[0].Max = 0 },
		"duplicate":     func(c *chargeClaims) { c.Limits = append(c.Limits, c.Limits[0]) },
	} {
		bad := testClaims()
		mutate(&bad)
		if _, err := v.Verify(t.Context(), signed(t, key, "k", "mesh-charge+jwt", "EdDSA", bad)); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	v.Invalidate(c.JTI, c.Expires)
	if _, err := v.Verify(t.Context(), raw); err == nil {
		t.Fatal("accepted invalidated charge token")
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
	store *memoryLedger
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
		store: newMemoryLedger(testClaims()),
	}
	f.bridge = newBridge(f.store, v, "", func(_ context.Context, e UsageEnvelope) error { f.out = append(f.out, e); return nil })
	f.auth.local = true
	return f
}

func request() *meshv1.ReserveRequest {
	q := &meshv1.ReserveRequest{
		RequestId: "bucket", HolderId: "pod", Jti: proto.String("j1"), JtiCap: proto.Uint64(100),
		UnitKind: cash, MinUnits: 10, RequestedUnits: 100, TtlSeconds: 30,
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
	if r.GrantedUnits != 10 || r.ReservationId == "" || f.store.total != 10 ||
		f.store.actor != (actorjwt.Identity{Subject: "actor/coder/worker", ActorUID: "uid1", Atespace: "coder", ActorName: "worker"}) ||
		f.store.provider != "provider" || f.store.model != "model-1" {
		t.Fatalf("unexpected grant %v, actor %+v", r, f.store.actor)
	}
	q.TtlSeconds++
	again, err := f.Reserve(f.ctx, q)
	code(t, err, codes.OK)
	if !proto.Equal(r, again) || f.store.reserves != 1 {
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
		func(q *meshv1.ReserveRequest) { q.HolderId = "192.0.2.1" },
		func(q *meshv1.ReserveRequest) { q.Jti = proto.String("192.0.2.1") },
		func(q *meshv1.ReserveRequest) { q.RequestId = "192.0.2.1" },
		func(q *meshv1.ReserveRequest) { q.Subjects[0].Id = "a@example.test" },
		func(q *meshv1.ReserveRequest) { q.Subjects = nil },
		func(q *meshv1.ReserveRequest) { q.CostBasis = nil },
		func(q *meshv1.ReserveRequest) { q.UnitKind = "rate" },
		func(q *meshv1.ReserveRequest) { q.UnitKind = "customer_credits" },
		func(q *meshv1.ReserveRequest) { q.UnitKind = "execution_budget" },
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
	if counts[codes.OK] != 10 || counts[codes.AlreadyExists] != 25 || counts[codes.ResourceExhausted] != 15 ||
		f.store.total != 100 || f.store.reserves != 10 {
		t.Fatalf("results %v, reserved %d in %d calls", counts, f.store.total, f.store.reserves)
	}
}

func (f *fixture) begin(t *testing.T) *meshv1.SettleRequest {
	t.Helper()
	q := request()
	q.MinUnits = 40
	r, err := f.Reserve(f.ctx, q)
	code(t, err, codes.OK)
	return &meshv1.SettleRequest{
		ReservationId: r.ReservationId, FencingEpoch: r.FencingEpoch, SettleSeq: 1,
		AuthorizedThroughUnits: 40, UnresolvedAttemptIds: []string{"attempt"}, UnresolvedWorstCaseUnits: map[string]uint64{"attempt": 40},
	}
}

func tokens(id string) *meshv1.UsageEvent {
	return &meshv1.UsageEvent{
		UsageEventId: id, AttemptId: "attempt", Subjects: request().Subjects,
		SessionId: "s1", TraceId: "tr1", ActorUid: "uid1", ActivationId: "run1",
		Kind: &meshv1.UsageEvent_Tokens{Tokens: &meshv1.TokenUsage{Model: "model-1", InputTokens: 32, OutputTokens: 12}},
	}
}

func TestUsage(t *testing.T) {
	f := setup(t)
	turn := tokens("turn")
	turn.Kind = &meshv1.UsageEvent_Turn{Turn: &meshv1.TurnUsage{Turns: 1, Actions: 3}}
	q := &meshv1.EmitUsageRequest{UsageEvents: []*meshv1.UsageEvent{turn}}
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
	if len(f.out) != 6 || f.out[0].Kind != "turn" || f.out[1].Kind != "infra" {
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
	if got := f.rollup(t, "t1/uid1/run1"); total != 97 || got.CPUMs != 70 {
		t.Fatalf("CPU = %d, rollup = %+v", total, got)
	}
	for _, pii := range []string{"email@example.test", "two words", "192.0.2.1"} {
		e := proto.CloneOf(turn)
		e.UsageEventId = "bad"
		e.Subjects[0].Id = pii
		_, err := f.EmitUsage(f.ctx, &meshv1.EmitUsageRequest{UsageEvents: []*meshv1.UsageEvent{turn, e}})
		code(t, err, codes.InvalidArgument)
		if strings.Contains(err.Error(), pii) || len(f.out) != 6 {
			t.Fatal("invalid batch reached the sink or disclosed PII")
		}
	}
}

func (f *fixture) rollup(t *testing.T, key string) infraRollup {
	t.Helper()
	var got infraRollup
	if ok, err := f.store.read("infra", key, &got); err != nil || !ok {
		t.Fatalf("infra record %s: %v, %v", key, ok, err)
	}
	return got
}

func infraEvent(id string, u *meshv1.InfraUsage) *meshv1.UsageEvent {
	e := tokens(id)
	e.Kind = &meshv1.UsageEvent_Infra{Infra: u}
	return e
}

func (f *fixture) emit(t *testing.T, events ...*meshv1.UsageEvent) {
	t.Helper()
	_, err := f.EmitUsage(f.ctx, &meshv1.EmitUsageRequest{UsageEvents: events})
	code(t, err, codes.OK)
}

func TestInfraRollup(t *testing.T) {
	f := setup(t)
	type deltas struct{ cpu, memory, wall, egress uint64 }
	for i, step := range []struct {
		usage *meshv1.InfraUsage
		want  deltas
		// The snapshot size follows the wall clock of the samples.
		snapshot uint64
	}{
		{&meshv1.InfraUsage{CpuMs: 50, MemoryMibSec: 100, WallSec: 10, EgressBytes: 1000, SnapshotMib: 7}, deltas{50, 100, 10, 1000}, 7},
		// A late sample adds nothing, and its snapshot size is old.
		{&meshv1.InfraUsage{CpuMs: 20, MemoryMibSec: 40, WallSec: 4, EgressBytes: 300, SnapshotMib: 9}, deltas{}, 7},
		// Each counter has its own maximum.
		{&meshv1.InfraUsage{CpuMs: 70, MemoryMibSec: 90, WallSec: 12, EgressBytes: 1001, SnapshotMib: 3}, deltas{20, 0, 2, 1}, 3},
		{&meshv1.InfraUsage{CpuMs: 71, MemoryMibSec: 130, WallSec: 12, EgressBytes: 1001, SnapshotMib: 4}, deltas{1, 30, 0, 0}, 4},
		// Equal wall time takes the max snapshot so late replays cannot revert it.
		{&meshv1.InfraUsage{CpuMs: 71, MemoryMibSec: 130, WallSec: 12, EgressBytes: 1001, SnapshotMib: 2}, deltas{}, 4},
	} {
		e := infraEvent(fmt.Sprintf("s%d", i), step.usage)
		f.emit(t, e)
		// An identical replay is acknowledged and reaches no sink.
		f.emit(t, e)
		if len(f.out) != i+1 {
			t.Fatalf("step %d: %d events", i, len(f.out))
		}
		o := f.out[i]
		if got := (deltas{o.CPUDeltaMS, o.MemoryMiBSecDelta, o.WallSecDelta, o.EgressBytesDelta}); got != step.want {
			t.Errorf("step %d: deltas %+v, want %+v", i, got, step.want)
		}
		if got := f.rollup(t, "t1/uid1/run1").SnapshotMiB; got != step.snapshot {
			t.Errorf("step %d: snapshot %d, want %d", i, got, step.snapshot)
		}
	}
	want := infraRollup{CPUMs: 71, MemoryMiBSec: 130, WallSec: 12, EgressBytes: 1001, SnapshotMiB: 4}
	if got := f.rollup(t, "t1/uid1/run1"); got != want {
		t.Fatalf("rollup = %+v, want %+v", got, want)
	}
	// The same event ID with other usage rolls back the whole batch.
	_, err := f.EmitUsage(f.ctx, &meshv1.EmitUsageRequest{UsageEvents: []*meshv1.UsageEvent{
		infraEvent("new", &meshv1.InfraUsage{CpuMs: 500}), infraEvent("s0", &meshv1.InfraUsage{CpuMs: 51}),
	}})
	code(t, err, codes.AlreadyExists)
	if got := f.rollup(t, "t1/uid1/run1"); got != want || len(f.out) != 5 {
		t.Fatalf("a conflict changed the rollup to %+v", got)
	}
}

func TestInfraRollupTenants(t *testing.T) {
	f := setup(t)
	for i, tenant := range []string{"t1", "t2", ""} {
		e := infraEvent(fmt.Sprintf("e%d", i), &meshv1.InfraUsage{CpuMs: 50 - uint64(i)})
		e.Subjects = []*meshv1.Subject{{Kind: "zone", Id: "coder"}}
		if tenant != "" {
			e.Subjects = append(e.Subjects, &meshv1.Subject{Kind: "tenant", Id: tenant})
		}
		f.emit(t, e)
		if got := f.out[i].CPUDeltaMS; got != e.GetInfra().CpuMs {
			t.Errorf("tenant %q: delta %d, want %d", tenant, got, e.GetInfra().CpuMs)
		}
	}
	for key, cpu := range map[string]uint64{"t1/uid1/run1": 50, "t2/uid1/run1": 49, "uid1/run1": 48} {
		if got := f.rollup(t, key).CPUMs; got != cpu {
			t.Errorf("%s = %d, want %d", key, got, cpu)
		}
	}
	// Two tenants name no single owner.
	e := infraEvent("two", &meshv1.InfraUsage{CpuMs: 1})
	e.Subjects = append(e.Subjects, &meshv1.Subject{Kind: "tenant", Id: "t2"})
	_, err := f.EmitUsage(f.ctx, &meshv1.EmitUsageRequest{UsageEvents: []*meshv1.UsageEvent{e}})
	code(t, err, codes.InvalidArgument)
}

// Older replicas left unqualified CPU maxima only. Reconcile against them only
// for unqualified events (never crossing tenant boundaries), and keep checking
// on every write in case a mixed-version replica advances the legacy key.
func TestInfraRollupSeedsLegacyCPU(t *testing.T) {
	f := setup(t)
	legacy := func(cpu uint64) {
		code(t, f.store.update(f.ctx, func(tx ledgerTx) error {
			return tx.write("cpu", "uid1/run1", cpu, time.Now().Add(retention), nil)
		}), codes.OK)
	}
	legacy(40)
	// Tenant-qualified events must never be suppressed by an unqualified legacy record.
	for i, tenant := range []string{"t1", "t2"} {
		e := infraEvent(fmt.Sprintf("tenant-%d", i), &meshv1.InfraUsage{CpuMs: 30, WallSec: 5})
		e.Subjects = []*meshv1.Subject{{Kind: "tenant", Id: tenant}, {Kind: "zone", Id: "coder"}}
		f.emit(t, e)
		if got := f.out[len(f.out)-1].CPUDeltaMS; got != 30 {
			t.Errorf("tenant %s: sample 30 has delta %d, want 30", tenant, got)
		}
	}
	// Unqualified events reconcile against the legacy CPU record, including if
	// an older replica later raises it from 55 to 70.
	unqualified := []*meshv1.Subject{{Kind: "zone", Id: "coder"}}
	for i, step := range []struct{ legacyAfter, cpu, delta uint64 }{
		{0, 30, 0},
		{70, 55, 15},
		{0, 80, 10},
	} {
		e := infraEvent(fmt.Sprintf("unqual-%d", i), &meshv1.InfraUsage{CpuMs: step.cpu, WallSec: 5})
		e.Subjects = unqualified
		f.emit(t, e)
		if got := f.out[len(f.out)-1].CPUDeltaMS; got != step.delta {
			t.Errorf("unqualified: sample %d has delta %d, want %d", step.cpu, got, step.delta)
		}
		var dual uint64
		if ok, err := f.store.read("cpu", "uid1/run1", &dual); err != nil || !ok || dual < step.cpu {
			t.Errorf("unqualified: dual-written legacy cpu = %d (ok=%v, err=%v), want >= %d", dual, ok, err, step.cpu)
		}
		if step.legacyAfter > 0 {
			legacy(step.legacyAfter)
		}
	}
	if got := f.rollup(t, "uid1/run1"); got.CPUMs != 80 || got.WallSec != 5 {
		t.Errorf("uid1/run1 = %+v", got)
	}
}

// The event record goes away after one day. A replay after that must not count
// the usage again, and each sample extends the life of the rollup.
func TestInfraRollupRetention(t *testing.T) {
	f := setup(t)
	start := time.Now()
	at := func(age time.Duration) {
		t.Helper()
		f.now = func() time.Time { return start.Add(age) }
		code(t, f.sweep(f.ctx), codes.OK)
	}
	f.emit(t, infraEvent("e", &meshv1.InfraUsage{CpuMs: 50}))
	for i, step := range []struct {
		age   time.Duration
		delta uint64
	}{
		{retention + time.Hour, 0},
		{infraRetention, 0},
		{2*infraRetention - time.Hour, 0},
		// The activation had no sample for the whole retention.
		{3 * infraRetention, 50},
	} {
		at(step.age)
		f.emit(t, infraEvent("e", &meshv1.InfraUsage{CpuMs: 50}))
		if len(f.out) != i+2 || f.out[i+1].CPUDeltaMS != step.delta {
			t.Fatalf("replay after %s = %+v", step.age, f.out)
		}
	}
}

func TestInfraCallers(t *testing.T) {
	config := func(infra string) tokenReviewConfig {
		return tokenReviewConfig{
			url: "https://kube.example", audience: "meter", namespace: "mesh", serviceAccount: "mesh",
			brokerCallers: "b/two", budgetCallers: "c/apply", infraCallers: infra, client: http.DefaultClient,
		}
	}
	v, err := newKubeTokenReviewVerifier(config("d/one,d/two"))
	if err != nil || !slices.Equal(v.infra, []string{"system:serviceaccount:d:one", "system:serviceaccount:d:two"}) {
		t.Fatalf("infra callers: %+v, %v", v, err)
	}
	if v, err := newKubeTokenReviewVerifier(config("")); err != nil || v.infra != nil {
		t.Fatalf("no infra callers: %+v, %v", v, err)
	}
	for _, bad := range []string{"d/one,", "d", "d/*", "d/one, d/two"} {
		if v, err := newKubeTokenReviewVerifier(config(bad)); err == nil {
			t.Errorf("accepted infra callers %q as %+v", bad, v.infra)
		}
	}
	for infra, other := range map[string]string{"mesh/mesh": "broker", "d/one,b/two": "broker", "c/apply": "budget"} {
		if _, err := newKubeTokenReviewVerifier(config(infra)); err == nil || !strings.Contains(err.Error(), "both the "+other+" and the infra role") {
			t.Errorf("infra callers %q: %v", infra, err)
		}
	}
	// serve must refuse the overlap before it opens a listener or a database.
	var o options
	fs := flag.NewFlagSet("meter", flag.ContinueOnError)
	o.flags(fs)
	if err := fs.Parse([]string{
		"--allow-insecure-local", "--dsn=invalid", "--jwks-url=http://127.0.0.1/keys", "--kube-tokenreview-url=https://kube.example",
		"--token-audience=meter", "--broker-callers=a/one", "--infra-callers=a/one",
	}); err != nil {
		t.Fatal(err)
	}
	if err := serve(t.Context(), o); err == nil || !strings.Contains(err.Error(), "infra role") {
		t.Errorf("serve = %v", err)
	}
	for _, bad := range []string{"small,b ad", "unknown", "small,unspecified"} {
		o.infraCallers, o.infraPoolClasses = "", bad
		if err := serve(t.Context(), o); err == nil || !strings.Contains(err.Error(), "--infra-pool-classes") {
			t.Errorf("serve(%q) = %v", bad, err)
		}
	}
}

func TestInfraCallerIsolation(t *testing.T) {
	const audience = "session-mesh-meter"
	review := func(change func(status, user map[string]any)) map[string]any {
		user := map[string]any{
			"username": "system:serviceaccount:metering:collector",
			"extra":    map[string][]string{"authentication.kubernetes.io/pod-name": {"collector-0"}},
		}
		status := map[string]any{"authenticated": true, "audiences": []string{audience}, "user": user}
		change(status, user)
		return map[string]any{"status": status}
	}
	reviews := map[string]map[string]any{
		"infra":           review(func(_, _ map[string]any) {}),
		"unauthenticated": review(func(s, _ map[string]any) { s["authenticated"] = false }),
		"no-audience":     review(func(s, _ map[string]any) { delete(s, "audiences") }),
		"other-audience":  review(func(s, _ map[string]any) { s["audiences"] = []string{"other"} }),
		"status-error":    review(func(s, _ map[string]any) { s["error"] = "token expired" }),
		"unbound":         review(func(_, u map[string]any) { delete(u, "extra") }),
		"other-account":   review(func(_, u map[string]any) { u["username"] = "system:serviceaccount:metering:default" }),
	}
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Spec struct{ Token string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(reviews[req.Spec.Token])
	}))
	defer ts.Close()
	verifier, err := newKubeTokenReviewVerifier(tokenReviewConfig{
		url: ts.URL, audience: audience, namespace: "session-mesh", serviceAccount: "session-mesh",
		budgetCallers: "factory/apply", infraCallers: "metering/collector", client: ts.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	f := setup(t)
	open := f.begin(t)
	f.auth = callers{pod: verifier}
	as := func(token string) context.Context {
		md, _ := metadata.FromIncomingContext(f.ctx)
		md.Set("authorization", "Bearer "+token)
		return metadata.NewIncomingContext(t.Context(), md)
	}
	emit := func(token string, events ...*meshv1.UsageEvent) error {
		_, err := f.EmitUsage(as(token), &meshv1.EmitUsageRequest{UsageEvents: events})
		return err
	}
	sample := infraEvent("sample", &meshv1.InfraUsage{CpuMs: 5})
	for token := range reviews {
		if token != "infra" {
			code(t, emit(token, sample), codes.Unauthenticated)
		}
	}
	if p, err := verifier.verifyPodToken(t.Context(), "infra"); err != nil || p != (principal{role: "infra", holder: "collector-0"}) {
		t.Fatalf("infra caller = %+v, %v", p, err)
	}

	turn := tokens("turn")
	turn.Kind = &meshv1.UsageEvent_Turn{Turn: &meshv1.TurnUsage{Turns: 1}}
	own := request()
	own.RequestId, own.HolderId = "own", "collector-0"
	unknown := proto.CloneOf(open)
	unknown.ReservationId = "unknown"
	records := maps.Clone(f.store.records)
	for name, call := range map[string]func(context.Context) error{
		"Reserve":         func(ctx context.Context) error { _, err := f.Reserve(ctx, own); return err },
		"Reserve invalid": func(ctx context.Context) error { _, err := f.Reserve(ctx, &meshv1.ReserveRequest{}); return err },
		"Settle":          func(ctx context.Context) error { _, err := f.Settle(ctx, open); return err },
		// The answer must not tell which reservations exist.
		"Settle unknown": func(ctx context.Context) error { _, err := f.Settle(ctx, unknown); return err },
		"Settle invalid": func(ctx context.Context) error { _, err := f.Settle(ctx, &meshv1.SettleRequest{}); return err },
		"Allocate": func(ctx context.Context) error {
			_, err := f.Allocate(ctx, allocate("r", testPool, featureA, 1))
			return err
		},
		"Transfer": func(ctx context.Context) error {
			_, err := f.Transfer(ctx, transfer("r", testPool, featureA, 1))
			return err
		},
		"Reclaim": func(ctx context.Context) error { _, err := f.Reclaim(ctx, reclaim("r", featureA)); return err },
		"GetBalance": func(ctx context.Context) error {
			_, err := f.GetBalance(ctx, &meshv1.GetBalanceRequest{Path: testPool})
			return err
		},
		"Tokens": func(context.Context) error { return emit("infra", tokens("t")) },
		"Turn":   func(context.Context) error { return emit("infra", turn) },
		// One other event refuses the whole batch.
		"mixed": func(context.Context) error { return emit("infra", sample, turn) },
	} {
		if err := call(as("infra")); status.Code(err) != codes.PermissionDenied {
			t.Errorf("%s = %v", name, err)
		}
	}
	if len(f.out) != 0 || !maps.EqualFunc(records, f.store.records, func(a, b memoryRecord) bool { return bytes.Equal(a.body, b.body) }) {
		t.Fatal("a refused call changed the ledger")
	}
	code(t, emit("infra", sample), codes.OK)
	if len(f.out) != 1 || f.out[0].CPUDeltaMS != 5 {
		t.Fatalf("usage = %+v", f.out)
	}
}

func TestUsageDoesNotPrintCredentials(t *testing.T) {
	t.Setenv("FACTORY_V2_DSN", "postgres://sensitive.example/db")
	t.Setenv("MESH_ADAPTER_AUTH_TOKEN", "credential-marker")
	var o options
	fs := flag.NewFlagSet("meter", flag.ContinueOnError)
	var buf bytes.Buffer
	fs.SetOutput(&buf)
	o.flags(fs)
	if err := fs.Parse([]string{"--help"}); !errors.Is(err, flag.ErrHelp) {
		t.Fatal(err)
	}
	if o.dsn != "" || o.token != "" || strings.Contains(buf.String(), "sensitive.example") || strings.Contains(buf.String(), "credential-marker") {
		t.Fatal("usage disclosed credentials")
	}
}

func TestRPCIdentities(t *testing.T) {
	f := setup(t)
	f.auth = callers{}
	if err := f.auth.configure([]credential{
		{Role: "broker", Holder: "pod", Token: "owner"},
		{Role: "broker", Holder: "other", Token: "other"},
		{Role: "infra", Token: "infra"},
		{Role: "recovery", Token: "recover"},
		{Role: "turn", Token: "turn"},
	}); err != nil {
		t.Fatal(err)
	}
	as := func(token string) context.Context {
		md, _ := metadata.FromIncomingContext(f.ctx)
		md.Set("authorization", "Bearer "+token)
		return metadata.NewIncomingContext(t.Context(), md)
	}
	_, err := f.Reserve(as("other"), request())
	code(t, err, codes.PermissionDenied)
	f.ctx = as("owner")
	q := f.begin(t)
	_, err = f.Settle(t.Context(), q)
	code(t, err, codes.Unauthenticated)
	for _, who := range []string{"other", "infra", "turn", "recover"} {
		_, err = f.Settle(as(who), q)
		code(t, err, codes.PermissionDenied)
	}
	_, err = f.Settle(f.ctx, q)
	code(t, err, codes.OK)
	q.Final = true
	q.SettleSeq++
	_, err = f.Settle(as("recover"), q)
	code(t, err, codes.OK)
	u := &meshv1.EmitUsageRequest{UsageEvents: []*meshv1.UsageEvent{tokens("t")}}
	_, err = f.EmitUsage(t.Context(), u)
	code(t, err, codes.Unauthenticated)
	_, err = f.EmitUsage(as("infra"), u)
	code(t, err, codes.PermissionDenied)
	for _, who := range []string{"owner", "other", "recover"} {
		_, err = f.EmitUsage(as(who), u)
		code(t, err, codes.PermissionDenied)
	}
	if len(f.out) != 0 {
		t.Fatal("standalone token event reached sink")
	}
	u.UsageEvents[0].Kind = &meshv1.UsageEvent_Turn{Turn: &meshv1.TurnUsage{Turns: 1}}
	u.UsageEvents[0].UsageEventId = "turn"
	_, err = f.EmitUsage(as("owner"), u)
	code(t, err, codes.PermissionDenied)
	_, err = f.EmitUsage(as("turn"), u)
	code(t, err, codes.OK)
}

func TestPrefixBudgetAndMissingAncestor(t *testing.T) {
	f := setup(t)
	for _, budget := range []int64{-1, 9} {
		path := "tenant=t1/zone=coder"
		if budget < 0 {
			delete(f.store.available, path)
		} else {
			f.store.available[path] = budget
		}
		_, err := f.Reserve(f.ctx, request())
		code(t, err, codes.ResourceExhausted)
		if f.store.available["tenant=t1"] != 1000 || f.store.reserves != 0 || len(f.store.records) != 0 {
			t.Fatal("partial prefix debit")
		}
	}
}

func TestBrokerCallers(t *testing.T) {
	config := func(ns, sa, callers string) tokenReviewConfig {
		return tokenReviewConfig{url: "https://kube.example", audience: "meter", namespace: ns, serviceAccount: sa, brokerCallers: callers, client: http.DefaultClient}
	}
	for name, tc := range map[string]struct {
		cfg  tokenReviewConfig
		want []string
	}{
		"single pair": {config("mesh", "mesh", ""), []string{"system:serviceaccount:mesh:mesh"}},
		"list only":   {config("", "", "a/one,b/two"), []string{"system:serviceaccount:a:one", "system:serviceaccount:b:two"}},
		"both":        {config("mesh", "mesh", "b/two"), []string{"system:serviceaccount:mesh:mesh", "system:serviceaccount:b:two"}},
	} {
		v, err := newKubeTokenReviewVerifier(tc.cfg)
		if err != nil || !slices.Equal(v.users, tc.want) {
			t.Errorf("%s: %+v, %v", name, v, err)
		}
	}
	budget := config("mesh", "mesh", "b/two")
	budget.budgetCallers = "c/apply"
	if v, err := newKubeTokenReviewVerifier(budget); err != nil || !slices.Equal(v.budget, []string{"system:serviceaccount:c:apply"}) || len(v.users) != 2 {
		t.Errorf("budget caller: %+v, %v", v, err)
	}
	for _, callers := range []string{"mesh/mesh", "c/apply,b/two", "c/apply,", "c", "c/*"} {
		budget.budgetCallers = callers
		if v, err := newKubeTokenReviewVerifier(budget); err == nil {
			t.Errorf("accepted budget callers %q as %+v", callers, v.budget)
		}
	}
	for _, bad := range []tokenReviewConfig{
		config("", "", ""), config("mesh", "", "a/one"), config("", "mesh", "a/one"),
		config("", "", "a"), config("", "", "a/"), config("", "", "a/one,"), config("", "", "a/one, b/two"),
		config("", "", "a/one:two"), config("", "", "a/*"),
	} {
		if v, err := newKubeTokenReviewVerifier(bad); err == nil {
			t.Errorf("accepted %+v", v.users)
		}
	}
}

func TestPrefixesSkipOnlyScopedActors(t *testing.T) {
	for name, tc := range map[string]struct {
		subjects []chargeSubject
		want     []string
	}{
		"atespace": {
			[]chargeSubject{{"tenant", "t1"}, {"atespace", "a"}, {"actor", "x"}, {"actor_uid", "u"}},
			[]string{"tenant=t1", "tenant=t1/atespace=a"},
		},
		"zone after actor": {[]chargeSubject{{"actor_name", "x"}, {"zone", "z"}}, []string{"tenant=t1", "tenant=t1/zone=z"}},
		"zone and atespace": {
			[]chargeSubject{{"zone", "z"}, {"atespace", "z"}},
			[]string{"tenant=t1", "tenant=t1/zone=z", "tenant=t1/zone=z/atespace=z"},
		},
		"no scope": {[]chargeSubject{{"tenant", "t1"}, {"actor", "x"}}, []string{"tenant=t1", "tenant=t1/actor=x"}},
		"other kind": {
			[]chargeSubject{{"zone", "z"}, {"team", "y"}, {"actor", "x"}},
			[]string{"tenant=t1", "tenant=t1/zone=z", "tenant=t1/zone=z/team=y"},
		},
		"envelope": {
			[]chargeSubject{{"tenant", "t1"}, {"zone", "z"}, {"feature", "f"}, {"wi", "w"}, {"actor", "x"}},
			[]string{"tenant=t1", "tenant=t1/zone=z", "tenant=t1/factory-pool/feature=f/wi=w"},
		},
		"envelope before the scope": {
			[]chargeSubject{{"wi", "w"}, {"atespace", "a"}},
			[]string{"tenant=t1", "tenant=t1/atespace=a", "tenant=t1/factory-pool/wi=w"},
		},
	} {
		if got := prefixes(&chargeClaims{TenantID: "t1", Subjects: tc.subjects}); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestOneCallPerSlot(t *testing.T) {
	f := setup(t)
	f.store.limit = 1
	second := newBridge(f.store, f.verifier, "", nil)
	second.auth.local = true
	results := make(chan codes.Code, 2)
	start := make(chan struct{})
	for i, b := range []*bridge{f.bridge, second} {
		go func() {
			q := request()
			q.RequestId = fmt.Sprint(i)
			<-start
			r, err := b.Reserve(f.ctx, q)
			if err == nil && r.GrantedUnits != q.MinUnits {
				t.Errorf("multi-call bucket: %v", r)
			}
			results <- status.Code(err)
		}()
	}
	close(start)
	a, b := <-results, <-results
	if !(a == codes.OK && b == codes.ResourceExhausted || b == codes.OK && a == codes.ResourceExhausted) {
		t.Fatalf("concurrent calls: %v, %v", a, b)
	}
}

func complete(q *meshv1.SettleRequest, spent uint64) {
	q.Final = true
	q.SettleSeq++
	q.SpentUnits = spent
	q.UnresolvedAttemptIds = nil
	q.UnresolvedWorstCaseUnits = nil
	q.UsageEvents = []*meshv1.UsageEvent{tokens("usage")}
}

func TestWatermarkAndLateRecovery(t *testing.T) {
	for _, expired := range []bool{false, true} {
		f := setup(t)
		q := f.begin(t)
		forged := proto.CloneOf(q)
		complete(forged, 10)
		_, err := f.Settle(f.ctx, forged)
		code(t, err, codes.FailedPrecondition)
		_, err = f.Settle(f.ctx, q)
		code(t, err, codes.OK)
		for _, change := range []func(*meshv1.SettleRequest){
			func(q *meshv1.SettleRequest) { q.AuthorizedThroughUnits-- },
			func(q *meshv1.SettleRequest) { q.AuthorizedThroughUnits++ },
			func(q *meshv1.SettleRequest) { q.UnresolvedWorstCaseUnits["attempt"]-- },
			func(q *meshv1.SettleRequest) {
				q.UnresolvedAttemptIds = []string{"another"}
				q.UnresolvedWorstCaseUnits = nil
			},
		} {
			bad := proto.CloneOf(q)
			bad.SettleSeq++
			change(bad)
			_, err = f.Settle(f.ctx, bad)
			code(t, err, codes.FailedPrecondition)
		}
		q.SettleSeq++
		q.Final = true
		want := codes.OK
		if expired {
			now := time.Now().Add(time.Minute)
			f.now = func() time.Time { return now }
			code(t, f.sweep(f.ctx), codes.OK)
			want = codes.FailedPrecondition
		} else {
			_, err = f.Settle(f.ctx, q)
			code(t, err, codes.OK)
		}
		if len(f.store.closed) != 1 || !f.store.closed[0].uncertain {
			t.Fatal("unresolved call released")
		}
		complete(q, 28)
		bad := proto.CloneOf(q)
		bad.UsageEvents[0].AttemptId = "forged"
		_, err = f.Settle(f.ctx, bad)
		code(t, err, codes.FailedPrecondition)
		if strings.HasPrefix(status.Convert(err).Message(), "fenced:") || len(f.out) != 0 {
			t.Fatal("unverified late event acknowledged")
		}
		other := newBridge(f.store, f.verifier, "", f.sink)
		other.auth.local = true
		other.now = f.now
		for range 2 {
			_, err = other.Settle(f.ctx, q)
			code(t, err, want)
			if expired && !strings.HasPrefix(status.Convert(err).Message(), "fenced:") {
				t.Fatal("late event missing durable fence acknowledgement")
			}
		}
		var account claim
		ok, err := f.store.read("claim", "j1", &account)
		if err != nil || !ok || account.Used != 28 || account.Spent != 28 || len(f.out) != 1 || len(f.store.closed) != 1 {
			t.Fatalf("late accounting: %+v events %d closes %v", account, len(f.out), f.store.closed)
		}
	}
}

func TestCleanCloseCannotIncreaseWatermark(t *testing.T) {
	f := setup(t)
	q := f.begin(t)
	_, err := f.Settle(f.ctx, q)
	code(t, err, codes.OK)
	complete(q, 10)
	_, err = f.Settle(f.ctx, q)
	code(t, err, codes.OK)
	next := request()
	next.RequestId = "next"
	next.MinUnits = 90
	_, err = f.Reserve(f.ctx, next)
	code(t, err, codes.OK)
	q.SettleSeq++
	q.UsageEvents = []*meshv1.UsageEvent{tokens("late")}
	for _, amount := range []uint64{45, 35} {
		q.SpentUnits, q.AuthorizedThroughUnits = amount, max(amount, 40)
		_, err = f.Settle(f.ctx, q)
		code(t, err, codes.FailedPrecondition)
	}
	if len(f.store.closed) != 1 || f.store.available["tenant=t1"] != 900 || len(f.out) != 1 {
		t.Fatal("supplemental debit exceeded claim")
	}
}

func TestFailedCloseRecovers(t *testing.T) {
	f := setup(t)
	q := f.begin(t)
	_, err := f.Settle(f.ctx, q)
	code(t, err, codes.OK)
	complete(q, 22)
	f.store.settleErr = errors.New("DB unavailable")
	_, err = f.Settle(f.ctx, q)
	code(t, err, codes.Unavailable)
	if len(f.out) != 0 || len(f.store.closed) != 0 {
		t.Fatal("published failed transaction")
	}
	f.store.settleErr = nil
	for range 2 {
		ack, err := f.Settle(f.ctx, q)
		code(t, err, codes.OK)
		if !ack.Final || ack.SettleSeq != q.SettleSeq {
			t.Fatal("missing final ack")
		}
		q.SettleSeq++
	}
	if len(f.store.closed) != 1 || len(f.out) != 1 {
		t.Fatal("duplicate settlement")
	}
}

func TestRevocationAndRetention(t *testing.T) {
	f := setup(t)
	q := f.begin(t)
	_, err := f.Settle(f.ctx, q)
	code(t, err, codes.OK)
	f.verifier.Invalidate("j1", testClaims().Expires)
	_, err = f.Reserve(f.ctx, request())
	code(t, err, codes.Unauthenticated)
	_, err = f.Settle(f.ctx, q)
	code(t, err, codes.FailedPrecondition)
	if len(f.store.closed) != 1 || !f.store.closed[0].uncertain {
		t.Fatal("revocation released grant")
	}
	e := tokens("sample")
	e.Kind = &meshv1.UsageEvent_Infra{Infra: &meshv1.InfraUsage{CpuMs: 20}}
	_, err = f.EmitUsage(f.ctx, &meshv1.EmitUsageRequest{UsageEvents: []*meshv1.UsageEvent{e}})
	code(t, err, codes.OK)
	f.now = func() time.Time { return time.Now().Add(retention + time.Hour) }
	code(t, f.sweep(f.ctx), codes.OK)
	// Only the rollup outlives the event, so that a late sample counts once.
	if _, ok := f.store.records["infra/t1/uid1/run1"]; f.verifier.invalidated("j1") || !ok || len(f.store.records) != 1 {
		t.Fatalf("retained records %v", slices.Collect(maps.Keys(f.store.records)))
	}
	f.now = func() time.Time { return time.Now().Add(infraRetention + time.Hour) }
	code(t, f.sweep(f.ctx), codes.OK)
	if len(f.store.records) != 0 {
		t.Fatalf("retained %d expired records", len(f.store.records))
	}
}

func TestUnbackedTokenDimension(t *testing.T) {
	key, set := keyPair(t, "k")
	v, err := newChargeVerifier(set, "")
	if err != nil {
		t.Fatal(err)
	}
	c := testClaims()
	c.Limits = append(c.Limits, chargeLimit{"customer_credits", 100})
	raw := signed(t, key, "k", "mesh-charge+jwt", "EdDSA", c)
	f := setup(t)
	f.verifier = v
	ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("x-mesh-charge-token", raw))
	_, err = f.Reserve(ctx, request())
	code(t, err, codes.Unimplemented)
	if len(f.store.records) != 0 {
		t.Fatal("unsupported dimension mutated ledger")
	}
}

func TestConflictingAttemptCannotReplayDispatch(t *testing.T) {
	f := setup(t)
	q := f.begin(t)
	_, err := f.Settle(f.ctx, q)
	code(t, err, codes.OK)
	q.UnresolvedAttemptIds = []string{"another"}
	q.UnresolvedWorstCaseUnits = nil
	_, err = f.Settle(f.ctx, q)
	code(t, err, codes.AlreadyExists)
}

func TestRejectIPv4RawUsage(t *testing.T) {
	const ip = "192.0.2.1"
	f := setup(t)
	for _, change := range []func(*meshv1.UsageEvent){
		func(e *meshv1.UsageEvent) { e.SessionId = ip },
		func(e *meshv1.UsageEvent) { e.TraceId = ip },
		func(e *meshv1.UsageEvent) { e.ActorUid = ip },
		func(e *meshv1.UsageEvent) { e.ActivationId = ip },
		func(e *meshv1.UsageEvent) { e.AttemptId = ip },
		func(e *meshv1.UsageEvent) { e.UsageEventId = ip },
	} {
		e := tokens("raw")
		e.Kind = &meshv1.UsageEvent_Turn{Turn: &meshv1.TurnUsage{Turns: 1}}
		change(e)
		_, err := f.EmitUsage(f.ctx, &meshv1.EmitUsageRequest{UsageEvents: []*meshv1.UsageEvent{e}})
		code(t, err, codes.InvalidArgument)
	}
	if len(f.out) != 0 || len(f.store.records) != 0 {
		t.Fatal("persisted raw IPv4 identifier")
	}
}

func TestExpiryReconcilesOnlyResolvedGrants(t *testing.T) {
	for _, state := range []string{"unused", "resolved", "open"} {
		t.Run(state, func(t *testing.T) {
			f := setup(t)
			q := f.begin(t)
			var spent, held uint64
			if state != "unused" {
				_, err := f.Settle(f.ctx, q)
				code(t, err, codes.OK)
				held = 40
			}
			if state == "resolved" {
				spent, held = 13, 0
				complete(q, spent)
				q.Final = false
				_, err := f.Settle(f.ctx, q)
				code(t, err, codes.OK)
			}
			f.now = func() time.Time { return time.Now().Add(time.Minute) }
			for range 2 {
				code(t, f.sweep(f.ctx), codes.OK)
			}
			if len(f.store.closed) != 1 || f.store.closed[0].actual != int64(spent) || f.store.closed[0].uncertain != (held != 0) {
				t.Fatal(f.store.closed)
			}
			var c claim
			if ok, err := f.store.read("claim", "j1", &c); err != nil || !ok || c.Used != spent+held || c.Spent != spent {
				t.Fatalf("claim %+v %v", c, err)
			}
			for path, available := range f.store.available {
				if available != 1000-int64(spent+held) {
					t.Fatalf("prefix %s has %d", path, available)
				}
			}
		})
	}
}

func TestLoopbackPostgresRequiresCredentials(t *testing.T) {
	err := serve(t.Context(), options{local: true, keys: "http://127.0.0.1/keys", listen: "127.0.0.1:0", dsn: "invalid"})
	if err == nil || !strings.Contains(err.Error(), "meter service credentials required") {
		t.Fatalf("expected rejection before opening a database connection, got %v", err)
	}
}

func TestProjectedPodTokenIsolation(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Spec struct {
				Token     string   `json:"token"`
				Audiences []string `json:"audiences"`
			} `json:"spec"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		if len(req.Spec.Audiences) != 1 || req.Spec.Audiences[0] != "session-mesh-meter" {
			_ = json.NewEncoder(w).Encode(map[string]any{"status": map[string]any{"authenticated": false}})
			return
		}
		switch req.Spec.Token {
		case "pod-0-jwt":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": map[string]any{
					"authenticated": true,
					"audiences":     []string{"session-mesh-meter"},
					"user": map[string]any{
						"username": "system:serviceaccount:session-mesh:session-mesh",
						"extra":    map[string][]string{"authentication.kubernetes.io/pod-name": {"session-mesh-0"}},
					},
				},
			})
		case "factory-pod-jwt":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": map[string]any{
					"authenticated": true,
					"audiences":     []string{"session-mesh-meter"},
					"user": map[string]any{
						"username": "system:serviceaccount:factory:factory-broker",
						"extra":    map[string][]string{"authentication.kubernetes.io/pod-name": {"factory-broker-0"}},
					},
				},
			})
		case "budget-pod-jwt":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": map[string]any{
					"authenticated": true,
					"audiences":     []string{"session-mesh-meter"},
					"user": map[string]any{
						"username": "system:serviceaccount:factory:apply",
						"extra":    map[string][]string{"authentication.kubernetes.io/pod-name": {"apply-0"}},
					},
				},
			})
		case "unbound-factory-jwt":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": map[string]any{
					"authenticated": true,
					"audiences":     []string{"session-mesh-meter"},
					"user":          map[string]any{"username": "system:serviceaccount:factory:factory-broker"},
				},
			})
		case "missing-aud-jwt":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": map[string]any{
					"authenticated": true,
					"user": map[string]any{
						"username": "system:serviceaccount:session-mesh:session-mesh",
						"extra":    map[string][]string{"authentication.kubernetes.io/pod-name": {"session-mesh-0"}},
					},
				},
			})
		case "wrong-aud-jwt":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": map[string]any{
					"authenticated": true,
					"audiences":     []string{"other-audience"},
					"user": map[string]any{
						"username": "system:serviceaccount:session-mesh:session-mesh",
						"extra":    map[string][]string{"authentication.kubernetes.io/pod-name": {"session-mesh-0"}},
					},
				},
			})
		case "status-error-jwt":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": map[string]any{
					"authenticated": true,
					"error":         "token expired",
					"audiences":     []string{"session-mesh-meter"},
					"user": map[string]any{
						"username": "system:serviceaccount:session-mesh:session-mesh",
						"extra":    map[string][]string{"authentication.kubernetes.io/pod-name": {"session-mesh-0"}},
					},
				},
			})
		case "wrong-sa-jwt":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": map[string]any{
					"authenticated": true,
					"audiences":     []string{"session-mesh-meter"},
					"user": map[string]any{
						"username": "system:serviceaccount:other:attacker",
						"extra":    map[string][]string{"authentication.kubernetes.io/pod-name": {"session-mesh-0"}},
					},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"status": map[string]any{"authenticated": false}})
		}
	}))
	defer ts.Close()

	verifier, err := newKubeTokenReviewVerifier(tokenReviewConfig{
		url:            ts.URL,
		audience:       "session-mesh-meter",
		namespace:      "session-mesh",
		serviceAccount: "session-mesh",
		brokerCallers:  "factory/factory-broker",
		budgetCallers:  "factory/apply",
		client:         ts.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}

	f := setup(t)
	f.auth = callers{pod: verifier}
	if err := f.auth.configure(nil); err != nil {
		t.Fatal(err)
	}
	as := func(token string) context.Context {
		md, _ := metadata.FromIncomingContext(f.ctx)
		md.Set("authorization", "Bearer "+token)
		return metadata.NewIncomingContext(t.Context(), md)
	}

	// Pod 0's projected token can reserve for session-mesh-0 only.
	own := request()
	own.HolderId = "session-mesh-0"
	if _, err := f.Reserve(as("pod-0-jwt"), own); err != nil {
		t.Fatalf("expected own holder reserve to succeed: %v", err)
	}
	// Pod 0 cannot impersonate session-mesh-1.
	other := request()
	other.RequestId = "r-other"
	other.HolderId = "session-mesh-1"
	_, err = f.Reserve(as("pod-0-jwt"), other)
	code(t, err, codes.PermissionDenied)
	// An additional caller holds leases under its own pod name only.
	added := request()
	added.RequestId = "r-factory"
	added.HolderId = "session-mesh-0"
	_, err = f.Reserve(as("factory-pod-jwt"), added)
	code(t, err, codes.PermissionDenied)
	first, err := f.Reserve(as("pod-0-jwt"), own)
	code(t, err, codes.OK)
	_, err = f.Settle(as("factory-pod-jwt"), &meshv1.SettleRequest{
		ReservationId: first.ReservationId, FencingEpoch: first.FencingEpoch, SettleSeq: 1, Final: true,
	})
	code(t, err, codes.PermissionDenied)
	// The charge token names one holder, so a second holder needs its own.
	if p, err := verifier.verifyPodToken(t.Context(), "factory-pod-jwt"); err != nil || !p.owns("factory-broker-0") || p.owns("session-mesh-0") {
		t.Fatalf("additional caller = %+v, %v", p, err)
	}
	// A budget caller holds no lease, and a broker moves no budget.
	applied := request()
	applied.RequestId, applied.HolderId = "r-apply", "apply-0"
	_, err = f.Reserve(as("budget-pod-jwt"), applied)
	code(t, err, codes.PermissionDenied)
	if who, err := f.budgetCaller(as("budget-pod-jwt")); err != nil || who != "budget/apply-0" {
		t.Fatalf("budget caller = %q, %v", who, err)
	}
	for _, tok := range []string{"pod-0-jwt", "factory-pod-jwt"} {
		_, err = f.budgetCaller(as(tok))
		code(t, err, codes.PermissionDenied)
	}
	// Missing/mismatched audience, status error, wrong SA, or invalid token fails Unauthenticated.
	for _, tok := range []string{"missing-aud-jwt", "wrong-aud-jwt", "status-error-jwt", "wrong-sa-jwt", "unbound-factory-jwt", "unknown-jwt"} {
		_, err = f.Reserve(as(tok), own)
		code(t, err, codes.Unauthenticated)
	}
}

func TestChargeVerifierFileReload(t *testing.T) {
	pub1, priv1, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub2, priv2, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := dir + "/jwks.json"
	write := func(kid string, pub ed25519.PublicKey) {
		body, err := json.Marshal(map[string]any{
			"keys": []map[string]string{{
				"kty": "OKP", "crv": "Ed25519", "kid": kid, "use": "sig", "alg": "EdDSA",
				"x": base64.RawURLEncoding.EncodeToString(pub),
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("c1", pub1)
	v, err := newChargeVerifierFile(path)
	if err != nil {
		t.Fatal(err)
	}
	c := testClaims()
	tok1 := signed(t, priv1, "c1", "mesh-charge+jwt", "EdDSA", c)
	tok2 := signed(t, priv2, "c2", "mesh-charge+jwt", "EdDSA", c)
	if _, err := v.Verify(t.Context(), tok1); err != nil {
		t.Fatalf("expected c1 token to verify: %v", err)
	}
	if _, err := v.Verify(t.Context(), tok2); !errors.Is(err, errToken) {
		t.Fatalf("expected unknown c2 token to fail with errToken, got %v", err)
	}
	// Rotate mounted JWKS file to c2 and clear throttle for immediate reload.
	write("c2", pub2)
	v.mu.Lock()
	v.retryAfter = time.Time{}
	v.mu.Unlock()
	if _, err := v.Verify(t.Context(), tok2); err != nil {
		t.Fatalf("expected rotated c2 token to verify: %v", err)
	}
	if _, err := v.Verify(t.Context(), tok1); !errors.Is(err, errToken) {
		t.Fatalf("expected retired c1 token to be rejected, got %v", err)
	}
}
