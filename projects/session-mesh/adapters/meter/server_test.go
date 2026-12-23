package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/session-mesh/proto/mesh/v1"
	"google.golang.org/grpc/codes"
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
	mustReserve(t, s, q, 90)
	q.RequestId = "third"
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
		checkCode(t, err, codes.FailedPrecondition)
	}
	if stale := mustSettle(t, s, settle(r, 1, 0, 0)); !proto.Equal(stale, ack) {
		t.Fatalf("stale sequence changed state: %v", stale)
	}
	end := settle(r, 3, 20, 60)
	end.Final, end.UnresolvedAttemptIds = true, []string{"pending"}
	final := mustSettle(t, s, end)
	if !final.Final || final.SettleSeq != 3 || !slices.Equal(s.reservations[r.ReservationId].unresolved, []string{"pending"}) {
		t.Fatalf("bad final acknowledgement: %v", final)
	}
	for _, retry := range []*meshv1.SettleRequest{end, settle(r, 4, 50, 100)} {
		if got := mustSettle(t, s, retry); !proto.Equal(got, final) {
			t.Fatalf("final state changed: %v", got)
		}
	}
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
	checkCode(t, err, codes.FailedPrecondition)
	if got := s.reconcile(); got.TotalDebited[rootKey] != 5 || got.UsageEventCount != 0 {
		t.Fatalf("accepted unbacked usage: %+v", got)
	}
	late.UsageEvents = append(late.UsageEvents, &meshv1.UsageEvent{UsageEventId: "late", AttemptId: "attempt"})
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
	late.SpentUnits, late.AuthorizedThroughUnits = 55, 55
	late.UsageEvents = []*meshv1.UsageEvent{{UsageEventId: "after-expiry", AttemptId: "attempt2"}}
	for range 2 {
		_, err := s.Settle(t.Context(), late)
		checkCode(t, err, codes.FailedPrecondition)
	}
	got := s.reconcile()
	if got.Balances[rootKey] != "945" || got.Balances[childKey] != "945" || got.TotalDebited[rootKey] != 55 ||
		got.TotalDebited[childKey] != 55 || got.JTISpent["token"] != 55 || got.UsageEventCount != 2 {
		t.Fatalf("incorrect recovery: %+v", got)
	}
}

func TestFencedUsageAlreadyEmitted(t *testing.T) {
	s := testServer(t, funded(1, 1000))
	r := mustReserve(t, s, request("first"), 100)
	admin(t, s, "expire", `{"all":true}`)
	late := settle(r, 1, 7, 7)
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
			UsageEventId: id, Subjects: q.Subjects,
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
