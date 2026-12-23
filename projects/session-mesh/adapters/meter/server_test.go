package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math"
	"math/big"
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

	"github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const (
	credits  = "customer_credits"
	rootKey  = "tenant:t_01|" + credits
	childKey = "tenant:t_01/user:u_01|" + credits
)

func path(depth int) []*meshv1.Subject {
	return []*meshv1.Subject{{Kind: "tenant", Id: "t_01"}, {Kind: "user", Id: "u_01"}, {Kind: "session", Id: "s_01"}}[:depth]
}

func funded(depth int, balance uint64) accountSpec {
	return accountSpec{Subjects: path(depth), UnitKind: credits, Balance: balance}
}

func testServer(t *testing.T, accounts ...accountSpec) *server {
	t.Helper()
	s, err := newServer(fixture{Accounts: accounts})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func request(id string) *meshv1.ReserveRequest {
	return &meshv1.ReserveRequest{
		RequestId: id, Subjects: path(1), HolderId: "holder", UnitKind: credits,
		MinUnits: 1, RequestedUnits: 100, TtlSeconds: 30, CostBasis: &meshv1.CostBasis{Model: "model-1"},
	}
}

func mustReserve(t *testing.T, s *server, req *meshv1.ReserveRequest, want uint64) *meshv1.ReserveResponse {
	t.Helper()
	got, err := s.Reserve(t.Context(), req)
	if err != nil || got.GrantedUnits != want || got.FencingEpoch != 1 || got.ReservationId == "" {
		t.Fatalf("reserve %s: got %v, %v, want %d units", req.RequestId, got, err, want)
	}
	return got
}

func settle(r *meshv1.ReserveResponse, seq, spent, authorized uint64) *meshv1.SettleRequest {
	return &meshv1.SettleRequest{ReservationId: r.ReservationId, FencingEpoch: r.FencingEpoch, SettleSeq: seq, SpentUnits: spent, AuthorizedThroughUnits: authorized}
}

func mustSettle(t *testing.T, s *server, req *meshv1.SettleRequest) *meshv1.SettleResponse {
	t.Helper()
	got, err := s.Settle(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func checkCode(t *testing.T, err error, code codes.Code) {
	t.Helper()
	if status.Code(err) != code {
		t.Fatalf("got %v, want %v", err, code)
	}
}

func admin(t *testing.T, s *server, action, body string) string {
	t.Helper()
	method := http.MethodPost
	if action == "reconcile" {
		method = http.MethodGet
	}
	w := httptest.NewRecorder()
	s.adminHandler().ServeHTTP(w, httptest.NewRequest(method, "/admin/"+action, strings.NewReader(body)))
	if w.Code != http.StatusOK || !json.Valid(w.Body.Bytes()) {
		t.Fatalf("%s returned %d %s", action, w.Code, w.Body.String())
	}
	return w.Body.String()
}

func TestConcurrentClaim(t *testing.T) {
	s := testServer(t, funded(1, 10000))
	start := make(chan struct{})
	results := make(chan codes.Code, 100)
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Go(func() {
			q := request(fmt.Sprint(i))
			q.HolderId = fmt.Sprintf("broker-%d", i%3)
			q.Jti, q.JtiCap = proto.String("token"), proto.Uint64(50)
			<-start
			_, err := s.Reserve(t.Context(), q)
			results <- status.Code(err)
		})
	}
	close(start)
	wg.Wait()
	close(results)
	counts := map[codes.Code]int{}
	for code := range results {
		counts[code]++
	}
	if counts[codes.OK] != 1 || counts[codes.AlreadyExists] < 66 || counts[codes.ResourceExhausted] < 32 {
		t.Fatalf("claim outcomes: %v", counts)
	}
	got := s.reconcile()
	if got.ActiveReservations != 1 || got.Balances[rootKey] != "9950" {
		t.Fatalf("claim charged more than once: %+v", got)
	}
}

func TestReplayAndTokenLimit(t *testing.T) {
	s := testServer(t, funded(1, 10000))
	q := request("first")
	q.Jti, q.JtiCap, q.RequestHash = proto.String("token"), proto.Uint64(120), []byte("hash")
	r := mustReserve(t, s, q, 100)
	end := settle(r, 1, 10, 30)
	end.Final = true
	mustSettle(t, s, end)
	q.TtlSeconds++
	if got := mustReserve(t, s, q, 100); !proto.Equal(got, r) {
		t.Fatalf("replay changed response: %v", got)
	}
	for _, mutate := range []func(*meshv1.ReserveRequest){
		func(x *meshv1.ReserveRequest) { x.CostBasis.PriceVersion = "new" },
		func(x *meshv1.ReserveRequest) { x.RequestedUnits++ },
		func(x *meshv1.ReserveRequest) { x.Subjects[0].Id = "other" },
		func(x *meshv1.ReserveRequest) { x.RequestId = "new"; x.HolderId = "other" },
		func(x *meshv1.ReserveRequest) { x.RequestId = "new"; x.RequestHash[0]++ },
		func(x *meshv1.ReserveRequest) { x.RequestId = "new"; x.JtiCap = nil },
	} {
		bad := proto.CloneOf(q)
		mutate(bad)
		_, err := s.Reserve(t.Context(), bad)
		checkCode(t, err, codes.AlreadyExists)
	}
	q.RequestId = "second"
	mustReserve(t, s, q, 100)
	q.RequestId = "third"
	mustReserve(t, s, q, 10)
	q.RequestId = "fourth"
	_, err := s.Reserve(t.Context(), q)
	checkCode(t, err, codes.ResourceExhausted)
	got := s.reconcile()
	if got.JTISpent["token"] != 10 || got.Balances[rootKey] != "9880" {
		t.Fatalf("bad token accounting: %+v", got)
	}
}

func TestAtomicPrefixesAndFallback(t *testing.T) {
	root := funded(1, 1000)
	root.OutstandingCap = 12
	s := testServer(t, root, funded(2, 15), funded(3, 1000))
	q := request("nested")
	q.Subjects, q.MinUnits, q.Jti = path(3), 16, proto.String("token")
	_, err := s.Reserve(t.Context(), q)
	checkCode(t, err, codes.ResourceExhausted)
	got := s.reconcile()
	if got.Balances[rootKey] != "1000" || got.Balances[childKey] != "15" || len(got.JTISpent) != 0 {
		t.Fatalf("partial debit or claim: %+v", got)
	}
	q.MinUnits, q.HolderId = 10, "different"
	mustReserve(t, s, q, 10)
	// Two units of the root cap remain, regardless of the child's budget.
	mustReserve(t, s, request("root"), 2)
	_, err = s.Reserve(t.Context(), request("blocked"))
	checkCode(t, err, codes.ResourceExhausted)
	got = s.reconcile()
	if got.Balances[rootKey] != "988" || got.Balances[childKey] != "5" ||
		got.Balances["tenant:t_01/user:u_01/session:s_01|"+credits] != "990" {
		t.Fatalf("prefix accounting: %+v", got)
	}
	s = testServer(t, funded(1, 1000), funded(3, 1000))
	_, err = s.Reserve(t.Context(), q)
	checkCode(t, err, codes.ResourceExhausted)
}

func TestDimensionsAndStrategies(t *testing.T) {
	exact, soft := funded(1, 7), funded(1, 0)
	exact.UnitKind, exact.Strategy = "execution_budget", "exact"
	soft.UnitKind, soft.Strategy = "provider_cash_exposure", "postpaid"
	s := testServer(t, funded(1, 250), exact, soft)
	mustReserve(t, s, request("bucket"), 25)
	q := request("exact")
	q.UnitKind, q.MinUnits = exact.UnitKind, 7
	mustReserve(t, s, q, 7)
	q.RequestId = "over"
	_, err := s.Reserve(t.Context(), q)
	checkCode(t, err, codes.ResourceExhausted)
	q.UnitKind, q.RequestId = soft.UnitKind, "soft"
	mustReserve(t, s, q, 100)
	got := s.reconcile()
	if got.Balances[rootKey] != "225" || got.Balances["tenant:t_01|execution_budget"] != "0" ||
		got.Balances["tenant:t_01|provider_cash_exposure"] != "-100" {
		t.Fatalf("cross-dimension debit: %+v", got)
	}
	q = request("large")
	q.RequestedUnits = math.MaxUint64
	mustReserve(t, testServer(t, funded(1, math.MaxUint64)), q, math.MaxUint64/10)
}

func TestPostpaidScope(t *testing.T) {
	child := funded(2, 0)
	child.Strategy = "postpaid"
	s := testServer(t, child)
	q := request("soft")
	q.Subjects = path(2)
	mustReserve(t, s, q, 100)
	if got := s.reconcile(); got.Balances[rootKey] != "-100" || got.Balances[childKey] != "-100" {
		t.Fatalf("missing postpaid debit: %+v", got)
	}
	_, err := s.Reserve(t.Context(), request("unconfigured"))
	checkCode(t, err, codes.ResourceExhausted)

	s = testServer(t, funded(1, 50), child)
	_, err = s.Reserve(t.Context(), q)
	checkCode(t, err, codes.ResourceExhausted)
}

func TestWatermarksAndTerminalHold(t *testing.T) {
	s := testServer(t, funded(1, 1000), funded(2, 1000))
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	q := request("nested")
	q.Subjects = path(2)
	r := mustReserve(t, s, q, 100)
	now = now.Add(15 * time.Second)
	ack := mustSettle(t, s, settle(r, 2, 10, 50))
	if !ack.ExpiresAt.AsTime().Equal(now.Add(30*time.Second)) || ack.Final || ack.AuthorizedThroughUnits != 50 {
		t.Fatalf("bad renewal: %v", ack)
	}
	for _, bad := range []*meshv1.SettleRequest{settle(r, 3, 9, 50), settle(r, 3, 11, 49), settle(r, 3, 51, 50), settle(r, 3, 10, 101)} {
		bad.UsageEvents = []*meshv1.UsageEvent{{UsageEventId: "rejected"}}
		_, err := s.Settle(t.Context(), bad)
		checkCode(t, err, codes.InvalidArgument)
	}
	for _, bad := range []*meshv1.SettleRequest{settle(r, 1, 0, 0), settle(r, 2, 11, 50)} {
		_, err := s.Settle(t.Context(), bad)
		checkCode(t, err, codes.InvalidArgument)
	}
	if got := mustSettle(t, s, settle(r, 2, 10, 50)); !proto.Equal(got, ack) {
		t.Fatal("replay changed acknowledgement")
	}
	end := settle(r, 3, 20, 60)
	end.Final, end.UnresolvedAttemptIds = true, []string{"pending"}
	final := mustSettle(t, s, end)
	if !final.Final || final.SettleSeq != 3 || !slices.Equal(s.reservations[r.ReservationId].unresolved, []string{"pending"}) {
		t.Fatalf("bad final acknowledgement: %v", final)
	}
	if got := mustSettle(t, s, end); !proto.Equal(got, final) {
		t.Fatal("replay changed final acknowledgement")
	}
	_, err := s.Settle(t.Context(), settle(r, 4, 50, 100))
	checkCode(t, err, codes.InvalidArgument)
	got := s.reconcile()
	if got.Balances[rootKey] != "940" || got.Balances[childKey] != "940" || got.TotalDebited[rootKey] != 20 ||
		got.ActiveReservations != 0 || got.UsageEventCount != 0 {
		t.Fatalf("incorrect final hold: %+v", got)
	}
}

func TestExpiryAndFencedDebit(t *testing.T) {
	s := testServer(t, funded(1, 1000), funded(2, 1000))
	q := request("nested")
	q.Subjects, q.Jti = path(2), proto.String("token")
	r := mustReserve(t, s, q, 100)
	watermark := settle(r, 1, 5, 40)
	watermark.UnresolvedAttemptIds = []string{"attempt"}
	mustSettle(t, s, watermark)
	id := fmt.Sprintf(`{"reservation_id":%q}`, r.ReservationId)
	admin(t, s, "fence", id)
	late := settle(r, 2, 30, 40)
	late.UsageEvents = []*meshv1.UsageEvent{{UsageEventId: "unbacked"}}
	_, err := s.Settle(t.Context(), late)
	checkCode(t, err, codes.InvalidArgument)
	if got := s.reconcile(); got.TotalDebited[rootKey] != 5 || got.UsageEventCount != 0 {
		t.Fatalf("accepted unbacked usage: %+v", got)
	}
	late.UsageEvents = []*meshv1.UsageEvent{{UsageEventId: "late", AttemptId: "attempt"}}
	for range 2 {
		_, err := s.Settle(t.Context(), late)
		checkCode(t, err, codes.FailedPrecondition)
	}
	if got := s.reconcile(); got.Balances[rootKey] != "900" || got.TotalDebited[rootKey] != 30 || got.UsageEventCount != 1 {
		t.Fatalf("incorrect late charge: %+v", got)
	}
	admin(t, s, "expire", id)
	admin(t, s, "expire", `{"all":true}`)
	if got := s.reconcile(); got.Balances[rootKey] != "960" || got.Balances[childKey] != "960" || got.ActiveReservations != 0 {
		t.Fatalf("incorrect expiry hold: %+v", got)
	}
	late.SettleSeq, late.SpentUnits, late.AuthorizedThroughUnits = 3, 55, 55
	late.UsageEvents = []*meshv1.UsageEvent{{UsageEventId: "after-expiry", AttemptId: "attempt2"}}
	for range 2 {
		_, err := s.Settle(t.Context(), late)
		checkCode(t, err, codes.InvalidArgument)
	}
	got := s.reconcile()
	if got.Balances[rootKey] != "960" || got.Balances[childKey] != "960" || got.TotalDebited[rootKey] != 30 ||
		got.TotalDebited[childKey] != 30 || got.JTISpent["token"] != 30 || got.UsageEventCount != 1 {
		t.Fatalf("incorrect recovery: %+v", got)
	}
}

func TestFencedUsageAlreadyEmitted(t *testing.T) {
	s := testServer(t, funded(1, 1000))
	r := mustReserve(t, s, request("first"), 100)
	auth := settle(r, 1, 0, 7)
	auth.UnresolvedAttemptIds = []string{"attempt"}
	mustSettle(t, s, auth)
	admin(t, s, "expire", `{"all":true}`)
	late := settle(r, 2, 7, 7)
	late.UsageEvents = []*meshv1.UsageEvent{{UsageEventId: "raw", AttemptId: "attempt"}}
	if _, err := s.EmitUsage(t.Context(), &meshv1.EmitUsageRequest{UsageEvents: late.UsageEvents}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		_, err := s.Settle(t.Context(), late)
		checkCode(t, err, codes.FailedPrecondition)
	}
	if got := s.reconcile(); got.Balances[rootKey] != "993" || got.TotalDebited[rootKey] != 7 || got.UsageEventCount != 1 {
		t.Fatalf("duplicate or lost usage: %+v", got)
	}
}

func TestAutomaticExpiry(t *testing.T) {
	s := testServer(t, funded(1, 1000))
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	r := mustReserve(t, s, request("first"), 100)
	now = now.Add(20 * time.Second)
	mustSettle(t, s, settle(r, 1, 0, 10))
	now = now.Add(29 * time.Second)
	if s.reconcile().ActiveReservations != 1 {
		t.Fatal("renewed reservation expired early")
	}
	now = now.Add(time.Second)
	mustReserve(t, s, request("second"), 99)
	_, err := s.Settle(t.Context(), settle(r, 2, 0, 10))
	checkCode(t, err, codes.FailedPrecondition)
	admin(t, s, "expire", `{"all":true}`)
	if got := s.reconcile(); got.ActiveReservations != 0 || got.Balances[rootKey] != "990" {
		t.Fatalf("expiry sweep: %+v", got)
	}
}

func TestInvalidRequestsAndSubjects(t *testing.T) {
	s := testServer(t, funded(1, 1000))
	for _, mutate := range []func(*meshv1.ReserveRequest){
		func(q *meshv1.ReserveRequest) { q.RequestId = "" },
		func(q *meshv1.ReserveRequest) { q.RequestId = "person@example.org" },
		func(q *meshv1.ReserveRequest) { q.HolderId = "first last" },
		func(q *meshv1.ReserveRequest) { q.Jti = proto.String("a@b") },
		func(q *meshv1.ReserveRequest) { q.Jti = proto.String(strings.Repeat("x", 129)) },
		func(q *meshv1.ReserveRequest) { q.BucketPct = proto.Uint32(0) },
		func(q *meshv1.ReserveRequest) { q.BucketPct = proto.Uint32(26) },
		func(q *meshv1.ReserveRequest) { q.HolderId = "" },
		func(q *meshv1.ReserveRequest) { q.Subjects = nil },
		func(q *meshv1.ReserveRequest) { q.Subjects[0].Id = "person@example.org" },
		func(q *meshv1.ReserveRequest) { q.Subjects[0].Kind = "first last" },
		func(q *meshv1.ReserveRequest) { q.Subjects[0].Id = "192.0.2.1" },
		func(q *meshv1.ReserveRequest) { q.UnitKind = "other" },
		func(q *meshv1.ReserveRequest) { q.CostBasis = nil },
		func(q *meshv1.ReserveRequest) { q.CostBasis.Model = "" },
		func(q *meshv1.ReserveRequest) { q.TtlSeconds = 0 },
		func(q *meshv1.ReserveRequest) { q.MinUnits = 0 },
		func(q *meshv1.ReserveRequest) { q.RequestedUnits = 0 },
	} {
		q := request("invalid")
		mutate(q)
		_, err := s.Reserve(t.Context(), q)
		checkCode(t, err, codes.InvalidArgument)
	}
	_, err := s.Settle(t.Context(), &meshv1.SettleRequest{ReservationId: "unknown"})
	checkCode(t, err, codes.NotFound)
	r := mustReserve(t, s, request("valid"), 100)
	bad := settle(r, 1, 20, 30)
	bad.UsageEvents = []*meshv1.UsageEvent{{UsageEventId: "ok"}, {UsageEventId: "bad", Subjects: []*meshv1.Subject{{Kind: "user", Id: "a b"}}}}
	_, err = s.Settle(t.Context(), bad)
	checkCode(t, err, codes.InvalidArgument)
	_, err = s.EmitUsage(t.Context(), &meshv1.EmitUsageRequest{UsageEvents: bad.UsageEvents})
	checkCode(t, err, codes.InvalidArgument)
	if got := s.reconcile(); got.UsageEventCount != 0 || got.TotalDebited[rootKey] != 0 {
		t.Fatalf("partial batch: %+v", got)
	}
}

func TestInfraRollupAndDedup(t *testing.T) {
	s := testServer(t)
	infra := func(id, actor, activation string, cpu uint64) *meshv1.UsageEvent {
		return &meshv1.UsageEvent{
			UsageEventId: id, ActorUid: actor, ActivationId: activation,
			Kind: &meshv1.UsageEvent_Infra{Infra: &meshv1.InfraUsage{CpuMs: cpu}},
		}
	}
	batch := &meshv1.EmitUsageRequest{UsageEvents: []*meshv1.UsageEvent{
		infra("1", "a", "x", 30), infra("2", "a", "x", 20), infra("3", "a", "x", 40),
		infra("1", "a", "x", 999), infra("4", "b", "x", 50), infra("5", "a", "y", 60),
		{UsageEventId: "6", Kind: &meshv1.UsageEvent_Turn{Turn: &meshv1.TurnUsage{Turns: 1}}},
	}}
	for range 2 {
		if _, err := s.EmitUsage(t.Context(), batch); err != nil {
			t.Fatal(err)
		}
	}
	got := s.reconcile()
	if got.UsageEventCount != 6 || got.InfraCPU["a:x"] != 40 || got.InfraCPU["b:x"] != 50 || got.InfraCPU["a:y"] != 60 ||
		s.events["6"].GetTurn().Turns != 1 {
		t.Fatalf("bad usage rollup: %+v", got)
	}
}

func TestAdminFixtureAndOutage(t *testing.T) {
	file := filepath.Join(t.TempDir(), "fixture.json")
	spec := `{"subjects":[{"kind":"tenant","id":"t_01"}],"unit_kind":"customer_credits","balance":100}`
	if err := os.WriteFile(file, []byte(`{"bucket_pct":25,"accounts":[`+spec+`]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := loadServer(file)
	if err != nil {
		t.Fatal(err)
	}
	admin(t, s, "account", spec)
	r := mustReserve(t, s, request("first"), 50)
	admin(t, s, "outage", `{"down":true}`)
	_, err = s.Reserve(t.Context(), request("second"))
	checkCode(t, err, codes.Unavailable)
	_, err = s.Settle(t.Context(), settle(r, 1, 25, 50))
	checkCode(t, err, codes.Unavailable)
	_, err = s.EmitUsage(t.Context(), &meshv1.EmitUsageRequest{UsageEvents: []*meshv1.UsageEvent{{UsageEventId: "lost"}}})
	checkCode(t, err, codes.Unavailable)
	var state snapshot
	if err := json.Unmarshal([]byte(admin(t, s, "reconcile", "")), &state); err != nil {
		t.Fatal(err)
	}
	if state.Balances[rootKey] != "150" || state.TotalDebited[rootKey] != 0 || state.ActiveReservations != 1 || state.UsageEventCount != 0 {
		t.Fatalf("outage mutated ledger: %+v", state)
	}
	admin(t, s, "outage", `{"down":false}`)
	mustSettle(t, s, settle(r, 1, 25, 50))
}

func TestReconcileTenThousandCalls(t *testing.T) {
	const calls = 10000
	a := funded(1, calls)
	a.Strategy = "exact"
	s := testServer(t, a)
	for i := range calls {
		id := fmt.Sprintf("event-%05d", i)
		q := request(id)
		q.Jti, q.JtiCap = proto.String("token"), proto.Uint64(calls)
		r := mustReserve(t, s, q, 1)
		end := settle(r, 1, 1, 1)
		end.Final = true
		end.UsageEvents = []*meshv1.UsageEvent{{
			UsageEventId: id, AttemptId: id, ActorUid: "actor", ActivationId: "activation", SessionId: "session", TraceId: "trace", Subjects: q.Subjects,
			Kind: &meshv1.UsageEvent_Tokens{Tokens: &meshv1.TokenUsage{Model: "model-1", OutputTokens: 1}},
		}}
		mustSettle(t, s, end)
		// The raw emitter and the settlement outbox can deliver the same ID.
		if _, err := s.EmitUsage(t.Context(), &meshv1.EmitUsageRequest{UsageEvents: end.UsageEvents}); err != nil {
			t.Fatal(err)
		}
	}
	got := s.reconcile()
	if got.Balances[rootKey] != "0" || got.TotalDebited[rootKey] != calls || got.JTISpent["token"] != calls ||
		got.UsageEventCount != calls || len(got.UsageEventIDs) != calls || got.ActiveReservations != 0 {
		t.Fatalf("balance=%v debited=%v token=%v events=%d active=%d", got.Balances, got.TotalDebited, got.JTISpent, got.UsageEventCount, got.ActiveReservations)
	}
	for i, id := range got.UsageEventIDs {
		if id != fmt.Sprintf("event-%05d", i) || s.events[id].GetTokens().OutputTokens != 1 {
			t.Fatalf("mismatched usage at %d: %q", i, id)
		}
	}
}

func TestAuthenticatedTLSReserve(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "test meter"},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, files := range [][3]string{{certFile, "", ""}, {"", keyFile, ""}, {"", "", certFile}, {certFile, keyFile, keyFile}} {
		if _, err := newRPCServer(nil, files[0], files[1], files[2]); err == nil {
			t.Fatalf("accepted invalid TLS configuration: %v", files)
		}
	}

	for _, mutual := range []bool{false, true} {
		t.Run(fmt.Sprintf("mutual=%t", mutual), func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			auth, err := callerAuth(listener.Addr(), "test-meter", true, false)
			if err != nil {
				t.Fatal(err)
			}
			config := &tls.Config{RootCAs: x509.NewCertPool(), MinVersion: tls.VersionTLS12}
			config.RootCAs.AppendCertsFromPEM(certPEM)
			var caFile string
			if mutual {
				caFile = certFile
				config.Certificates = []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}
			}
			rpc, err := newRPCServer(auth, certFile, keyFile, caFile)
			if err != nil {
				t.Fatal(err)
			}
			meshv1.RegisterMeterServiceServer(rpc, testServer(t, funded(1, 1000)))
			go rpc.Serve(listener)
			defer rpc.Stop()
			conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(config)))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			client := meshv1.NewMeterServiceClient(conn)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, err = client.Reserve(ctx, request("denied"))
			checkCode(t, err, codes.Unauthenticated)
			ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer test-meter")
			grant, err := client.Reserve(ctx, request("accepted"))
			if err != nil || grant.GetGrantedUnits() != 100 {
				t.Fatalf("authenticated Reserve: %v, %v", grant, err)
			}
			if mutual {
				withoutCert := config.Clone()
				withoutCert.Certificates = nil
				unauthorized, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(withoutCert)))
				if err != nil {
					t.Fatal(err)
				}
				defer unauthorized.Close()
				_, err = meshv1.NewMeterServiceClient(unauthorized).Reserve(ctx, request("no-cert"))
				checkCode(t, err, codes.Unavailable)
			}
		})
	}
}

func TestCallerAuth(t *testing.T) {
	public := &net.TCPAddr{IP: net.IPv6unspecified}
	if _, err := callerAuth(public, "", false, false); err == nil {
		t.Fatal("accepted unauthenticated wildcard listener")
	}
	for _, addr := range []*net.TCPAddr{{IP: net.IPv6loopback}, {IP: net.IPv4(127, 0, 0, 1)}, public} {
		for _, dev := range []bool{false, true} {
			if _, err := callerAuth(addr, "", true, dev); err == nil {
				t.Fatalf("unauthenticated live backend on %v (dev=%v)", addr, dev)
			}
		}
		if auth, err := callerAuth(addr, "", false, addr == public); err != nil || auth != nil {
			t.Fatalf("local fixture: %v", err)
		}
	}
	auth, err := callerAuth(public, "secret", true, false)
	if err != nil {
		t.Fatal(err)
	}
	next := func(context.Context, any) (any, error) { return "ok", nil }
	for _, values := range [][]string{nil, {"secret"}, {"Bearer wrong"}, {"Bearer secret", "Bearer secret"}} {
		ctx := metadata.NewIncomingContext(t.Context(), metadata.MD{"authorization": values})
		if _, err := auth(ctx, nil, nil, next); status.Code(err) != codes.Unauthenticated {
			t.Errorf("accepted invalid metadata: %v", err)
		}
	}
	ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", "Bearer secret"))
	if got, err := auth(ctx, nil, nil, next); err != nil || got != "ok" {
		t.Fatal(got, err)
	}
}

func TestOpaqueEventIdentifiers(t *testing.T) {
	s := testServer(t, funded(1, 100))
	r := mustReserve(t, s, request("reserve"), 10)
	const email = "user@example.org"
	for _, e := range []*meshv1.UsageEvent{
		{UsageEventId: "incomplete", Kind: &meshv1.UsageEvent_Tokens{Tokens: &meshv1.TokenUsage{}}},
		{UsageEventId: email},
		{UsageEventId: "id", ActorUid: email},
		{UsageEventId: "id", SessionId: email},
		{UsageEventId: "id", TraceId: email},
		{UsageEventId: "id", ActivationId: email},
		{UsageEventId: "id", AttemptId: email},
		{UsageEventId: "id", AttemptId: strings.Repeat("x", 129)},
	} {
		bad := settle(r, 1, 1, 1)
		bad.UsageEvents = []*meshv1.UsageEvent{e}
		_, err := s.Settle(t.Context(), bad)
		checkCode(t, err, codes.InvalidArgument)
		_, err = s.EmitUsage(t.Context(), &meshv1.EmitUsageRequest{UsageEvents: bad.UsageEvents})
		checkCode(t, err, codes.InvalidArgument)
	}
	bad := settle(r, 1, 0, 2)
	bad.UnresolvedAttemptIds = []string{email}
	_, err := s.Settle(t.Context(), bad)
	checkCode(t, err, codes.InvalidArgument)
	if got := s.reconcile(); got.UsageEventCount != 0 || got.TotalDebited[rootKey] != 0 {
		t.Fatal(got)
	}
}

func TestConfiguredBucket(t *testing.T) {
	s := testServer(t, funded(1, 400))
	req := request("pct")
	req.BucketPct = proto.Uint32(25)
	mustReserve(t, s, req, 100)
	req.RequestId = "small"
	req.BucketPct = proto.Uint32(1)
	mustReserve(t, s, req, 3)
}

// Run the same conservation scenarios against both persistence backends.
func TestClaimConservation(t *testing.T) {
	for _, backend := range []string{"memory", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			execution := funded(1, 1000)
			execution.UnitKind = "execution_budget"
			accounts := []accountSpec{funded(1, 1000), funded(2, 1000), execution}
			s := testServer(t, accounts...)
			if backend == "postgres" {
				s = postgresServer(t, postgresDSN(t), accounts...)
			}
			q := request("first")
			q.Jti, q.JtiCap = proto.String("token"), proto.Uint64(10)
			r := mustReserve(t, s, q, 10)
			for _, mutate := range []func(*meshv1.ReserveRequest){
				func(b *meshv1.ReserveRequest) { b.Subjects = path(2) },
				func(b *meshv1.ReserveRequest) { b.CostBasis.InputTokensEst++ },
				func(b *meshv1.ReserveRequest) { b.CostBasis.Model = "other"; b.UnitKind = execution.UnitKind },
			} {
				b := proto.CloneOf(q)
				b.RequestId = "mismatch"
				mutate(b)
				_, err := s.Reserve(t.Context(), b)
				checkCode(t, err, codes.AlreadyExists)
			}
			end := settle(r, 1, 1, 10)
			end.Final = true
			mustSettle(t, s, end)
			if got := s.reconcile(); got.Balances[rootKey] != "999" || got.JTISpent["token"] != 1 || got.Balances[childKey] != "1000" {
				t.Fatal(got)
			}
			q.RequestId = "released"
			mustReserve(t, s, q, 9)
			q.RequestId, q.UnitKind, q.JtiCap = "budget", execution.UnitKind, proto.Uint64(4)
			r = mustReserve(t, s, q, 4)
			end = settle(r, 1, 4, 4)
			end.Final = true
			mustSettle(t, s, end)
			for _, unit := range []string{credits, execution.UnitKind} {
				q.RequestId, q.UnitKind = "blocked-"+unit, unit
				if unit == credits {
					q.JtiCap = proto.Uint64(10)
				} else {
					q.JtiCap = proto.Uint64(4)
				}
				_, err := s.Reserve(t.Context(), q)
				checkCode(t, err, codes.ResourceExhausted)
			}
			if got := s.reconcile(); got.JTISpent["token|"+credits] != 1 || got.JTISpent["token|"+execution.UnitKind] != 4 {
				t.Fatal(got)
			}
			admin(t, s, "expire", `{"all":true}`)

			q = request("expiring")
			q.Jti, q.JtiCap = proto.String("late"), proto.Uint64(100)
			q.BucketPct = proto.Uint32(25)
			r = mustReserve(t, s, q, 100)
			auth := settle(r, 1, 0, 10)
			auth.UnresolvedAttemptIds = []string{"real"}
			auth.UnresolvedWorstCaseUnits = map[string]uint64{"real": 7}
			mustSettle(t, s, auth)
			admin(t, s, "expire", `{"all":true}`)
			q.RequestId = "reused"
			mustReserve(t, s, q, 90)
			for _, bad := range []struct {
				id    string
				units uint64
			}{{"fake", 1}, {"real", 100}, {"real", 8}} {
				late := settle(r, 2, bad.units, max(10, bad.units))
				late.UsageEvents = []*meshv1.UsageEvent{{UsageEventId: "invalid", AttemptId: bad.id}}
				_, err := s.Settle(t.Context(), late)
				checkCode(t, err, codes.InvalidArgument)
			}
			late := settle(r, 2, 5, 10)
			late.UsageEvents = []*meshv1.UsageEvent{{UsageEventId: "event", AttemptId: "real"}}
			wrong := proto.CloneOf(late)
			wrong.UsageEvents[0].Subjects = path(2)
			_, err := s.Settle(t.Context(), wrong)
			checkCode(t, err, codes.InvalidArgument)
			for range 2 {
				_, err := s.Settle(t.Context(), late)
				checkCode(t, err, codes.FailedPrecondition)
				if !strings.HasPrefix(status.Convert(err).Message(), "fenced: ") {
					t.Fatal(err)
				}
			}
			late.SettleSeq, late.SpentUnits, late.UsageEvents[0].UsageEventId = 3, 6, "replay"
			_, err = s.Settle(t.Context(), late)
			checkCode(t, err, codes.InvalidArgument)
			if got := s.reconcile(); got.JTISpent["late"] != 5 || got.UsageEventCount != 1 || got.Balances[rootKey] != "899" {
				t.Fatal(got)
			}
			q.RequestId = "overflow"
			_, err = s.Reserve(t.Context(), q)
			checkCode(t, err, codes.ResourceExhausted)
		})
	}
}

func TestCleanFinalHoldsOnlyOpenAttempts(t *testing.T) {
	s := testServer(t, funded(1, 100))
	r := mustReserve(t, s, request("open"), 10)
	end := settle(r, 1, 1, 10)
	end.Final = true
	end.UnresolvedAttemptIds = []string{"a", "b"}
	end.UnresolvedWorstCaseUnits = map[string]uint64{"a": 3, "b": 2}
	mustSettle(t, s, end)
	if got := s.reconcile(); got.Balances[rootKey] != "94" {
		t.Fatal(got)
	}
	late := settle(r, 2, 2, 10)
	late.UsageEvents = []*meshv1.UsageEvent{{UsageEventId: "event", AttemptId: "a"}}
	mustSettle(t, s, late)
	if got := s.reconcile(); got.Balances[rootKey] != "96" {
		t.Fatal(got)
	}
}

func TestAdminRequiresExplicitTestMode(t *testing.T) {
	if l, err := listenAdmin("bad-address", "", false, false); err != nil || l != nil {
		t.Fatalf("admin active without test mode: %v %v", l, err)
	}
	for _, path := range []string{"fixture.json", ""} {
		if l, err := listenAdmin("bad-address", path, true, true); err != nil || l != nil {
			t.Fatalf("admin active with PostgreSQL: %v %v", l, err)
		}
		l, err := listenAdmin("127.0.0.1:0", path, path == "", false)
		if err != nil || l == nil {
			t.Fatal(l, err)
		}
		l.Close()
	}
}

func TestIPv4Identifiers(t *testing.T) {
	s := testServer(t, funded(1, 100))
	const ip = "192.0.2.1"
	for _, change := range []func(*meshv1.ReserveRequest){
		func(q *meshv1.ReserveRequest) { q.RequestId = ip },
		func(q *meshv1.ReserveRequest) { q.HolderId = ip },
		func(q *meshv1.ReserveRequest) { q.Jti = proto.String(ip) },
		func(q *meshv1.ReserveRequest) { q.Subjects[0].Id = ip },
	} {
		q := request("reserve")
		change(q)
		_, err := s.Reserve(t.Context(), q)
		checkCode(t, err, codes.InvalidArgument)
	}
	r := mustReserve(t, s, request("reserve"), 10)
	bad := settle(r, 1, 0, 1)
	bad.UnresolvedAttemptIds = []string{ip}
	_, err := s.Settle(t.Context(), bad)
	checkCode(t, err, codes.InvalidArgument)
	for _, e := range []*meshv1.UsageEvent{
		{UsageEventId: ip},
		{UsageEventId: "e", AttemptId: ip},
		{UsageEventId: "e", ActorUid: ip},
		{UsageEventId: "e", SessionId: ip},
		{UsageEventId: "e", TraceId: ip},
		{UsageEventId: "e", ActivationId: ip},
		{UsageEventId: "e", Subjects: []*meshv1.Subject{{Kind: "tenant", Id: ip}}},
	} {
		e.Kind = &meshv1.UsageEvent_Turn{Turn: &meshv1.TurnUsage{Turns: 1}}
		bad := settle(r, 1, 1, 1)
		bad.UsageEvents = []*meshv1.UsageEvent{e}
		_, err := s.Settle(t.Context(), bad)
		checkCode(t, err, codes.InvalidArgument)
		_, err = s.EmitUsage(t.Context(), &meshv1.EmitUsageRequest{UsageEvents: bad.UsageEvents})
		checkCode(t, err, codes.InvalidArgument)
	}
	if got := s.reconcile(); got.UsageEventCount != 0 || got.TotalDebited[rootKey] != 0 {
		t.Fatal(got)
	}
}

func TestCommittedFinalReplay(t *testing.T) {
	s := testServer(t, funded(1, 100))
	checkFinalReplay(t, s, func() *server { return s })
}

func checkFinalReplay(t *testing.T, s *server, restart func() *server) {
	t.Helper()
	r := mustReserve(t, s, request("lost-ack"), 10)
	q := settle(r, 2, 4, 8)
	q.Final = true
	q.UsageEvents = []*meshv1.UsageEvent{{UsageEventId: "b", AttemptId: "second"}, {UsageEventId: "a", AttemptId: "first"}}
	committed := mustSettle(t, s, q)
	s = restart()
	q.SettleSeq += 3
	slices.Reverse(q.UsageEvents)
	if got := mustSettle(t, s, q); !proto.Equal(got, committed) {
		t.Fatalf("replay changed committed ack: %v", got)
	}
	for _, change := range []func(*meshv1.SettleRequest){
		func(q *meshv1.SettleRequest) { q.SpentUnits++ },
		func(q *meshv1.SettleRequest) { q.AuthorizedThroughUnits++ },
		func(q *meshv1.SettleRequest) { q.UnresolvedAttemptIds = []string{"unknown"} },
		func(q *meshv1.SettleRequest) { q.UsageEvents[0].UsageEventId = "different" },
		func(q *meshv1.SettleRequest) { q.UsageEvents[0].AttemptId = "different" },
		func(q *meshv1.SettleRequest) { q.UsageEvents = nil },
	} {
		conflict := proto.CloneOf(q)
		change(conflict)
		_, err := s.Settle(t.Context(), conflict)
		checkCode(t, err, codes.InvalidArgument)
	}
	if got := s.reconcile(); got.UsageEventCount != 2 || got.TotalDebited[rootKey] != 4 || got.Balances[rootKey] != "96" {
		t.Fatal(got)
	}
}
