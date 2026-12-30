package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	meshv1 "github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/pgtest"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
)

func scrape(t *testing.T, h http.Handler) string {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("scrape = %d: %s", w.Code, w.Body)
	}
	return w.Body.String()
}

func wantLines(t *testing.T, body string, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if !strings.Contains("\n"+body, "\n"+line+"\n") {
			t.Errorf("missing %q in:\n%s", line, body)
		}
	}
}

func TestSweepThrottlesRefill(t *testing.T) {
	f := setup(t)
	now := time.Date(2026, 12, 25, 23, 58, 30, 0, time.UTC)
	f.now = func() time.Time { return now }
	f.store.refilled = 3
	for _, step := range []struct {
		after time.Duration
		calls int
	}{
		{0, 1},
		{time.Second, 1},
		{58 * time.Second, 1},
		{time.Second, 2},
		// A new UTC day does not wait for the minute.
		{31 * time.Second, 3},
		{time.Second, 3},
	} {
		now = now.Add(step.after)
		code(t, f.sweep(f.ctx), codes.OK)
		if n := len(f.store.refills); n != step.calls {
			t.Fatalf("refill calls at %s = %d, want %d", now, n, step.calls)
		}
	}
	if n := testutil.ToFloat64(f.metrics.refills); n != 9 {
		t.Fatalf("refilled rows = %v", n)
	}
}

// The refill migration can land after the binary. Expired leases must still
// return their hold.
func TestRefillFailureKeepsSweeping(t *testing.T) {
	f := setup(t)
	_, err := f.Reserve(f.ctx, request())
	code(t, err, codes.OK)
	f.store.refillErr = errors.New("function does not exist")
	f.now = func() time.Time { return time.Now().Add(time.Minute) }
	code(t, f.sweep(f.ctx), codes.OK)
	if f.store.active != 0 {
		t.Fatal("the failed refill blocked the lease refund")
	}
	if n := testutil.ToFloat64(f.metrics.refills); n != 0 {
		t.Fatalf("refilled rows = %v", n)
	}
}

func TestRPCAndTokenCounters(t *testing.T) {
	f := setup(t)
	call := func(method string, next grpc.UnaryHandler) {
		_, _ = f.metrics.countRPC(f.ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/mesh.v1.MeterService/" + method}, next)
	}
	q := f.begin(t)
	settle := func(ctx context.Context, _ any) (any, error) { return f.Settle(ctx, q) }
	call("Settle", settle)
	complete(q, 6)
	q.UsageEvents[0].GetTokens().CachedTokens = 20
	call("Settle", settle)
	// A replay is acknowledged and must not count its tokens again.
	call("Settle", settle)
	call("Reserve", func(context.Context, any) (any, error) { return nil, refusedBudget })

	body := scrape(t, f.metrics.handler(f.store))
	wantLines(t, body,
		`broker_meter_rpc_requests_total{code="OK",method="Settle"} 3`,
		`broker_meter_rpc_requests_total{code="ResourceExhausted",method="Reserve"} 1`,
		// The first refusal of any kind must be an increase from zero.
		`broker_meter_rpc_requests_total{code="Unavailable",method="Reserve"} 0`,
		`broker_meter_rpc_requests_total{code="OK",method="EmitUsage"} 0`,
		`broker_meter_refusals_total{reason="budget_account"} 1`,
		`broker_meter_refusals_total{reason="concurrency_exceeded"} 0`,
		`broker_meter_usage_tokens_total{kind="input",model="model-1"} 32`,
		`broker_meter_usage_tokens_total{kind="cached",model="model-1"} 20`,
		`broker_meter_usage_tokens_total{kind="output",model="model-1"} 12`,
	)
}

func TestInfraCounters(t *testing.T) {
	f := setup(t)
	f.metrics = newMeterMetrics("small", "large")
	wantLines(t, scrape(t, f.metrics.handler(f.store)),
		`broker_meter_infra_cpu_ms_total{pool_class="small"} 0`,
		`broker_meter_infra_memory_mib_seconds_total{pool_class="large"} 0`,
		`broker_meter_infra_wall_seconds_total{pool_class="unknown"} 0`,
		`broker_meter_infra_egress_bytes_total{pool_class="unspecified"} 0`,
	)
	q := &meshv1.EmitUsageRequest{}
	for i, s := range []struct {
		activation, pool string
		n                uint64
	}{
		{"run1", "small", 10},
		{"run1", "small", 4}, // late
		{"run1", "small", 15},
		{"run2", "", 20},
		{"run3", "uid1", 30},
		{"run4", "gpu", 5},
		// Only the empty class is unspecified.
		{"run5", "unspecified", 1},
	} {
		e := infraEvent(string(rune('a'+i)), &meshv1.InfraUsage{
			CpuMs: s.n, MemoryMibSec: 2 * s.n, WallSec: 3 * s.n, EgressBytes: 4 * s.n, PoolClass: s.pool,
		})
		e.ActivationId = s.activation
		q.UsageEvents = append(q.UsageEvents, e)
	}
	// A replay must not count again.
	for range 2 {
		_, err := f.EmitUsage(f.ctx, q)
		code(t, err, codes.OK)
	}
	// Neither must a batch that the ledger rolls back.
	_, err := f.EmitUsage(f.ctx, &meshv1.EmitUsageRequest{UsageEvents: []*meshv1.UsageEvent{
		infraEvent("new", &meshv1.InfraUsage{CpuMs: 100, PoolClass: "small"}), infraEvent("a", &meshv1.InfraUsage{CpuMs: 100}),
	}})
	code(t, err, codes.AlreadyExists)

	var want []string
	for i, name := range []string{"cpu_ms", "memory_mib_seconds", "wall_seconds", "egress_bytes"} {
		for class, n := range map[string]int{"small": 15, "large": 0, "unspecified": 20, "unknown": 36} {
			want = append(want, fmt.Sprintf("broker_meter_infra_%s_total{pool_class=%q} %d", name, class, n*(i+1)))
		}
	}
	body := scrape(t, f.metrics.handler(f.store))
	wantLines(t, body, want...)
	if n := strings.Count(body, "\nbroker_meter_infra_"); n != len(want) {
		t.Errorf("%d infra series, want %d", n, len(want))
	}
}

func TestPostgresLedgerMetrics(t *testing.T) {
	f, db, replica := postgresFixture(t)
	b := replica()
	if _, err := db.Exec(`UPDATE factory_v2.mesh_meter_accounts
 SET daily_budget=400, refilled_at=to_timestamp(1766620800) WHERE path='tenant=t1/zone=coder'`); err != nil {
		t.Fatal(err)
	}
	// An account outside a zone names its actor.
	if _, err := db.Exec(`INSERT INTO factory_v2.mesh_meter_accounts(path,funded)
 VALUES ('tenant=t1/actor=worker',5),('tenant=t1/actor=worker/actor_uid=uid1',5)`); err != nil {
		t.Fatal(err)
	}
	q := request()
	q.MinUnits = 40
	_, err := b.Reserve(f.ctx, q)
	code(t, err, codes.OK)
	e := tokens("infra")
	e.Kind = &meshv1.UsageEvent_Infra{Infra: &meshv1.InfraUsage{CpuMs: 1}}
	code(t, b.store.update(f.ctx, func(tx ledgerTx) error {
		_, err := b.record(tx, principal{role: "infra"}, []*meshv1.UsageEvent{e}, nil)
		return err
	}), codes.OK)

	conn := pgtest.OpenAsRole(t, db, "factory_broker_accounting")
	h := b.metrics.handler(postgresLedger{conn})
	body := scrape(t, h)
	wantLines(t, body,
		`broker_meter_account_funded_microdollars{path="tenant=t1/zone=coder"} 500`,
		`broker_meter_account_used_microdollars{path="tenant=t1/zone=coder"} 40`,
		`broker_meter_account_remaining_microdollars{path="tenant=t1/zone=coder"} 460`,
		`broker_meter_account_daily_budget_microdollars{path="tenant=t1/zone=coder"} 400`,
		`broker_meter_account_last_refill_timestamp_seconds{path="tenant=t1/zone=coder"} 1.7666208e+09`,
		`broker_meter_account_remaining_microdollars{path="tenant=homelab/atespace=factory-fable"} 1e+08`,
		`broker_meter_active_reservations 1`,
		`broker_meter_pending_usage_events 1`,
		`broker_meter_scrape_errors_total 0`,
	)
	for _, secret := range []string{"uid1", "worker", "j1"} {
		if strings.Contains(body, secret) {
			t.Errorf("a label names %q", secret)
		}
	}

	conn.Close()
	scrape(t, h)
	// The registry reads its collectors in parallel, so the count of a failed
	// scrape can appear one scrape later.
	body = scrape(t, h)
	if strings.Contains(body, "broker_meter_account_") || strings.Contains(body, "broker_meter_active_reservations") {
		t.Error("a failed scrape exported a balance")
	}
	if n := testutil.ToFloat64(b.metrics.scrapeErrors); n != 2 {
		t.Errorf("scrape errors = %v", n)
	}
}

func TestServeMetricsListener(t *testing.T) {
	_, db, _ := postgresFixture(t)
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	free.Close()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, options{
			local: true, keys: "http://127.0.0.1/keys", listen: "127.0.0.1:0", metricsListen: addr,
			dsn: pgtest.DSNAsRole(t, db, "factory_broker_accounting"), token: strings.Repeat("t", 32), holder: "pod",
		})
	}()
	get := func(path string) (string, error) {
		resp, err := http.Get("http://" + addr + path)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err == nil && resp.StatusCode != http.StatusOK {
			err = errors.New(resp.Status)
		}
		return string(body), err
	}
	var body string
	for range 100 {
		if body, err = get("/healthz"); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("serve stopped: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err != nil || strings.TrimSpace(body) != "ok" {
		t.Fatalf("healthz = %q, %v", body, err)
	}
	if body, err = get("/metrics"); err != nil {
		t.Fatal(err)
	}
	wantLines(t, body, `broker_meter_account_remaining_microdollars{path="tenant=t1"} 500`)
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := get("/healthz"); err == nil {
		t.Fatal("the metrics listener outlived serve")
	}
}
