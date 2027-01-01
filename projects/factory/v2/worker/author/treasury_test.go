package author_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author/featuretest"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/pressure"
)

func TestTreasuryBurnDown(t *testing.T) {
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	window := func(minutes int, used float64, left time.Duration) author.QuotaWindow {
		return author.QuotaWindow{Name: fmt.Sprint(minutes), WindowMinutes: minutes, UsedPercent: used, ResetsAt: now.Add(left).Format(time.RFC3339)}
	}
	cycle := window(10080, 35, 84*time.Hour)
	burst := window(300, 95, time.Hour)
	expired := window(20160, 100, 0)
	evaluate := func(windows ...author.QuotaWindow) author.ToolPacing {
		return author.EvaluatePacing("codex", author.QuotaPressure{Windows: windows}, author.ClusterPressureNormal, now)
	}
	p := evaluate(expired, cycle)
	if p.Mode != author.PacingAccelerate || p.Window != "10080" || p.ReserveFloor != 15 || p.Remaining != 65 || math.Abs(p.BurnRatePerHour-35.0/84) > 1e-9 || p.ProjectedLeftover != 30 || !p.AllowElastic || !p.AllowDelivery || !p.AllowReviews || !p.Surplus || p.RecommendedConcurrency != 8 || p.ElasticConcurrency != 2 {
		t.Fatalf("cycle %+v", p)
	}
	if got := evaluate(burst, cycle); got.Mode != author.PacingNormal || got.AllowElastic || got.Surplus || got.RecommendedConcurrency != 6 {
		t.Fatalf("burst %+v", got)
	}
	burst.UsedPercent = 100
	if got := evaluate(cycle, burst); got.Mode != author.PacingExhausted || got.AllowReviews || got.AllowDelivery || got.AllowElastic || got.RecommendedConcurrency != 0 {
		t.Fatalf("exhaustion %+v", got)
	}
	burst.Expired = true
	if got := evaluate(burst, cycle); got != p {
		t.Fatalf("expired burst %+v", got)
	}
	if got := evaluate(window(10080, 45, 84*time.Hour)); got.ProjectedLeftover != 10 || got.Surplus || !got.AllowElastic {
		t.Fatalf("threshold %+v", got)
	}
	if got := evaluate(window(10080, 75, 200*time.Hour)); got.ReserveFloor != 25 || got.BurnRatePerHour != 0 || got.Mode != author.PacingReserve {
		t.Fatalf("early %+v", got)
	}
	if got := evaluate(window(10080, 94, time.Minute)); got.ReserveFloor < 5 || got.ReserveFloor > 5.01 || got.Mode != author.PacingNormal {
		t.Fatalf("late %+v", got)
	}
	for day := 1; day <= 3; day++ {
		for _, used := range []float64{40, 65} {
			got := evaluate(window(10080, used, time.Duration(7-day)*24*time.Hour))
			if got.Mode != author.PacingNormal || !got.AllowReviews || !got.AllowDelivery || author.EffectiveMaxActiveFromPacing(6, got) != 6 {
				t.Fatalf("day %d, %.0f%%: %+v", day, used, got)
			}
		}
	}
}

func TestTreasuryFallbackAndAggregate(t *testing.T) {
	now := time.Unix(1, 0)
	used := 75
	for _, tc := range []struct {
		name     string
		q        author.QuotaPressure
		mode     author.PacingMode
		observed bool
	}{
		{"unknown", author.QuotaPressure{}, author.PacingNormal, false},
		{"legacy", author.QuotaPressure{MaxUsedPercent: &used}, author.PacingReserve, true},
		{"bad reset", author.QuotaPressure{MaxUsedPercent: &used, Windows: []author.QuotaWindow{{WindowMinutes: 10080, ResetsAt: "bad"}}}, author.PacingReserve, true},
		{"warning", author.QuotaPressure{Warning: true}, author.PacingReserve, true},
		{"exhausted", author.QuotaPressure{Exhausted: true, Warning: true}, author.PacingExhausted, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := author.EvaluatePacing("claude", tc.q, author.ClusterPressureNormal, now)
			if p.Mode != tc.mode || p.Observed != tc.observed || p.Surplus || p.ReserveFloor != 25 || p.AllowDelivery != (tc.mode == author.PacingNormal) || p.AllowElastic != p.AllowDelivery || p.AllowReviews != (tc.mode != author.PacingExhausted) {
				t.Fatalf("%+v", p)
			}
		})
	}
	s := author.TreasurySnapshot{Quota: map[string]author.QuotaPressure{"claude": {Warning: true}, "codex": {}}}
	r, err := s.PacingFor("", author.ClusterPressureNormal, now)
	if err != nil || len(r.Tools) != 2 || r.Pacing.Mode != author.PacingReserve || r.DeliveryAllowed("high") || !r.DeliveryAllowed("urgent") || !r.DeliveryAllowed("review") {
		t.Fatalf("aggregate %+v, %v", r, err)
	}
	r, err = s.PacingFor("codex", author.ClusterPressureShedDelivery, now)
	if err != nil || r.DeliveryAllowed("urgent") || !r.DeliveryAllowed("review") || r.Pacing.AllowElastic {
		t.Fatalf("shed %+v, %v", r, err)
	}
	if _, err = s.PacingFor("absent", author.ClusterPressureNormal, now); err == nil {
		t.Fatal("unknown tool admitted")
	}
}

type testTreasury struct {
	pressure          author.ClusterPressure
	queryErr, fundErr error
	approved          bool
	queries           []string
	requests          []author.TreasuryFundsRequest
}

func (c *testTreasury) QueryPacing(_ context.Context, _ string, in author.TreasuryPacingRequest) (author.TreasuryPacingResponse, error) {
	c.queries = append(c.queries, in.Tool)
	if c.queryErr != nil {
		return author.TreasuryPacingResponse{}, c.queryErr
	}
	s := author.TreasurySnapshot{Quota: map[string]author.QuotaPressure{"codex": {}}, FactoryPool: author.BudgetBalance{AvailableUnits: 50 * usd}}
	return s.PacingFor(in.Tool, c.pressure, time.Unix(1, 0))
}

func (c *testTreasury) RequestFunds(_ context.Context, _ string, in author.TreasuryFundsRequest) (author.TreasuryFundsResponse, error) {
	c.requests = append(c.requests, in)
	return author.TreasuryFundsResponse{Approved: c.approved}, c.fundErr
}

func TestTreasuryDeliveryAdmission(t *testing.T) {
	down := errors.New("outage")
	missing := fmt.Errorf("singleton: %w", author.ErrTreasuryNotRunning)
	for _, tc := range []struct {
		name              string
		queryErr, fundErr error
		approve, start    bool
	}{
		{"approved", nil, nil, true, true}, {"declined", nil, nil, false, false}, {"missing", missing, missing, false, true}, {"query failed", down, nil, true, false}, {"funding failed", nil, down, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPortfolio(t)
			c := &testTreasury{pressure: author.ClusterPressureNormal, queryErr: tc.queryErr, fundErr: tc.fundErr, approved: tc.approve}
			p.Treasury = c
			if tc.queryErr == nil && tc.fundErr == nil {
				p.quota.err = down
			}
			got, err := p.begin(author.IntentStartFeature, featureKey, nil)
			if got.Started != tc.start || (err == nil) != tc.start || len(c.queries) != 1 || c.queries[0] != "" {
				t.Fatalf("start %+v, %v, calls %+v", got, err, c)
			}
			if tc.queryErr != down && (len(c.requests) != 1 || c.requests[0].TargetPool != author.PoolKey || c.requests[0].Units != author.FeatureBudgetMicros || c.requests[0].IdempotencyKey == "") {
				t.Fatalf("requests %+v", c.requests)
			}
		})
	}
}

func TestTreasuryConsumerGates(t *testing.T) {
	p := newPerf(t)
	c := &testTreasury{pressure: author.ClusterPressureShedElastic}
	p.Treasury = c
	if st := p.inspect(p.input()); st.Metrics.Waiting != 1 {
		t.Fatalf("perf %+v", st)
	}
	if _, err := p.begin(nil); err == nil || len(p.exps.started) != 0 || len(c.queries) != 2 || c.queries[1] != "codex" {
		t.Fatalf("start %v, queries %v", err, c.queries)
	}
	c.queryErr = author.ErrTreasuryNotRunning
	if st := p.inspect(p.input()); st.Metrics.Ready != 1 {
		t.Fatalf("fallback %+v", st)
	}
	c.queryErr = errors.New("unavailable")
	if _, err := p.InspectPerf(t.Context(), p.input()); !errors.Is(err, c.queryErr) {
		t.Fatal(err)
	}
	if _, err := p.InspectPortfolio(t.Context(), author.PortfolioInput{Binding: "homelab", Project: "HOME"}); !errors.Is(err, c.queryErr) {
		t.Fatal(err)
	}
}

func TestTreasuryMixedProviderPacing(t *testing.T) {
	now := time.Unix(1, 0)
	received := now.Format(time.RFC3339Nano)
	used := 70
	s := author.TreasurySnapshot{Quota: map[string]author.QuotaPressure{
		"codex": {ReceivedAt: received, MaxUsedPercent: &used, Windows: []author.QuotaWindow{
			{Name: "week", WindowMinutes: 10080, UsedPercent: 70, ResetsAt: now.Add(24 * time.Hour).Format(time.RFC3339)},
		}},
	}}
	for _, tc := range []struct {
		claude author.QuotaPressure
		mode   author.PacingMode
		limit  int
	}{
		{author.QuotaPressure{ReceivedAt: received}, author.PacingAccelerate, 8},
		{author.QuotaPressure{MaxUsedPercent: &used}, author.PacingNormal, 6},
		{author.QuotaPressure{Warning: true}, author.PacingReserve, 0},
		{author.QuotaPressure{Exhausted: true}, author.PacingExhausted, 0},
	} {
		s.Quota["claude"] = tc.claude
		got, err := s.PacingFor("", author.ClusterPressureNormal, now)
		if err != nil || got.Pacing.Mode != tc.mode || author.EffectiveMaxActiveFromPacing(6, got.Pacing) != tc.limit {
			t.Fatalf("Claude %+v: %+v, %v", tc.claude, got, err)
		}
	}
}

func TestTreasuryStaleReading(t *testing.T) {
	now := time.Unix(2000, 0)
	q := author.QuotaPressure{Windows: []author.QuotaWindow{
		{Name: "week", WindowMinutes: 10080, UsedPercent: 20, ResetsAt: now.Add(24 * time.Hour).Format(time.RFC3339)},
	}}
	q.ReceivedAt = now.Add(-15 * time.Minute).Format(time.RFC3339)
	if p := author.EvaluatePacing("codex", q, author.ClusterPressureNormal, now); !p.Surplus {
		t.Fatalf("fresh reading %+v", p)
	}
	q.ReceivedAt = now.Add(-20*time.Minute + time.Nanosecond).Format(time.RFC3339Nano)
	if p := author.EvaluatePacing("codex", q, author.ClusterPressureNormal, now); p.Surplus || p.ProjectedLeftover != 0 || p.Mode != author.PacingNormal {
		t.Fatalf("stale reading %+v", p)
	}
}

// The workflow test checks how Treasury computes this shortfall. Here a
// successful request must move the units before Allocate can open the feature.
type reclaimTreasury struct {
	testTreasury
	apply *author.AuthorApplyActivities
}

func (c *reclaimTreasury) RequestFunds(ctx context.Context, binding string, req author.TreasuryFundsRequest) (author.TreasuryFundsResponse, error) {
	c.requests = append(c.requests, req)
	err := c.apply.TransferTreasuryPool(ctx, author.TreasuryTransferInput{
		Binding: binding, FromKey: author.PerfPoolKey, ToKey: req.TargetPool, AmountUnits: 15 * usd, RequestKey: req.IdempotencyKey,
	})
	return author.TreasuryFundsResponse{Approved: err == nil}, err
}

func TestTreasuryFeatureEscalation(t *testing.T) {
	in := author.TransferPortfolioBudgetInput{
		Binding: "homelab", Project: "HOME", FromKey: author.PoolKey, ToKey: featureKey, AmountUnits: 20 * usd, RequestKey: "key",
	}
	p := newPortfolio(t)
	p.features.running[featureKey] = true
	if err := p.TransferTreasuryPool(t.Context(), author.TreasuryTransferInput{
		FromKey: author.PoolKey, ToKey: author.PerfPoolKey, AmountUnits: 30 * usd, RequestKey: "seed",
	}); err != nil {
		t.Fatal(err)
	}
	p.meter.Spend(featuretest.Pool, 65*usd)
	c := &reclaimTreasury{apply: p.AuthorApplyActivities}
	p.Treasury = c
	if err := p.TransferPortfolioBudget(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	want := author.TreasuryFundsRequest{
		Consumer: "factory-orchestrator", TargetPool: author.PoolKey, Priority: "escalation", Units: 20 * usd, IdempotencyKey: "escalation-key",
	}
	if len(c.requests) != 1 || c.requests[0] != want {
		t.Fatalf("requests %+v", c.requests)
	}
	for path, want := range map[string]uint64{featuretest.Pool: 0, perfPath: 15 * usd, featurePath: 20 * usd} {
		if _, _, _, free := p.meter.Balance(path); free != want {
			t.Fatalf("%s has %d free, want %d", path, free, want)
		}
	}
}

func TestTreasuryFeatureEscalationFailures(t *testing.T) {
	p := newPortfolio(t)
	p.features.running[featureKey] = true
	c := &testTreasury{}
	p.Treasury = c
	in := author.TransferPortfolioBudgetInput{
		Binding: "homelab", Project: "HOME", FromKey: author.PoolKey, ToKey: featureKey, AmountUnits: 20 * usd, RequestKey: "key",
	}
	refused(t, p.TransferPortfolioBudget(t.Context(), in), author.RefusedBudgetEmpty)
	c.fundErr = errors.New("meter unavailable")
	if err := p.TransferPortfolioBudget(t.Context(), in); !errors.Is(err, c.fundErr) {
		t.Fatal(err)
	}
	if _, _, _, free := p.meter.Balance(featuretest.Pool); free != 100*usd {
		t.Fatalf("moved units after refusal or outage: %d left", free)
	}
	c.fundErr = author.ErrTreasuryNotRunning
	if err := p.TransferPortfolioBudget(t.Context(), in); err != nil {
		t.Fatal(err)
	}
}

type fixedPressure pressure.Snapshot

func (p fixedPressure) Read(context.Context) (pressure.Snapshot, error) {
	return pressure.Snapshot(p), nil
}

func TestTreasuryPressureDuringRollout(t *testing.T) {
	p := newPortfolio(t)
	live := pressure.Snapshot{Level: pressure.LevelShedDelivery, Degraded: true}
	p.Pressure = fixedPressure(live)
	legacy, err := p.InspectTreasury(t.Context(), author.TreasuryInspectInput{})
	if err != nil || legacy.LivePressure != (pressure.Snapshot{}) {
		t.Fatalf("legacy inspection: %+v, %v", legacy, err)
	}
	current, err := p.InspectTreasury(t.Context(), author.TreasuryInspectInput{IncludePressure: true})
	if err != nil || current.LivePressure != live {
		t.Fatalf("live inspection: %+v, %v", current, err)
	}

	// A live reading can tighten a running Treasury's last decision between
	// inspections. No funding request or dispatch should reach the next gate.
	c := &testTreasury{pressure: author.ClusterPressureNormal, approved: true}
	p.Treasury = c
	p.priority("urgent")
	if got, err := p.begin(author.IntentStartFeature, featureKey, nil); err == nil || got.Started || len(c.requests) != 0 {
		t.Fatalf("delivery under pressure: %+v, %v, requests %v", got, err, c.requests)
	}
	perf := newPerf(t)
	perf.Treasury, perf.Pressure = c, fixedPressure{Level: pressure.LevelShedElastic}
	if st := perf.inspect(perf.input()); st.Metrics.Waiting != 1 || st.Metrics.ClusterPressure.Level != pressure.LevelShedElastic {
		t.Fatalf("experiment under pressure: %+v", st)
	}
}
