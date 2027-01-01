package author

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	meshv1 "github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/pressure"
)

type ClusterPressure = pressure.Level

const (
	ClusterPressureNormal       = pressure.LevelNormal
	ClusterPressureShedElastic  = pressure.LevelShedElastic
	ClusterPressureShedDelivery = pressure.LevelShedDelivery
)

type ClusterPressureUpdate struct {
	ClusterPressure ClusterPressure `json:"cluster_pressure"`
}

type PacingMode string

const (
	PacingNormal     PacingMode = "normal"
	PacingReserve    PacingMode = "reserve"
	PacingExhausted  PacingMode = "exhausted"
	PacingAccelerate PacingMode = "accelerate"
)

type ToolPacing struct {
	Tool                   string     `json:"tool"`
	Mode                   PacingMode `json:"mode"`
	Observed               bool       `json:"observed"`
	Window                 string     `json:"window,omitempty"`
	ResetsAt               string     `json:"resets_at,omitempty"`
	Remaining              float64    `json:"remaining"`
	ReserveFloor           float64    `json:"reserve_floor"`
	BurnRatePerHour        float64    `json:"burn_rate_per_hour"`
	ProjectedLeftover      float64    `json:"projected_leftover"`
	Surplus                bool       `json:"surplus"`
	AllowDelivery          bool       `json:"allow_delivery"`
	AllowElastic           bool       `json:"allow_elastic"`
	AllowReviews           bool       `json:"allow_reviews"`
	RecommendedConcurrency int        `json:"recommended_concurrency"`
	ElasticConcurrency     int        `json:"elastic_concurrency"`
}

// EvaluatePacing uses the longest open window for burn-down. A burst window
// can stop elastic work independently of the cycle budget.
func EvaluatePacing(tool string, q QuotaPressure, pressure ClusterPressure, now time.Time) ToolPacing {
	if pressure == "" {
		pressure = ClusterPressureNormal
	}
	p := ToolPacing{Tool: tool, ReserveFloor: 25, ResetsAt: q.ResetsAt, Observed: q.Warning || q.Exhausted || q.MaxUsedPercent != nil}
	var cycle QuotaWindow
	var left float64
	exhausted, burst := q.Exhausted, false
	for _, w := range q.Windows {
		reset, err := time.Parse(time.RFC3339, w.ResetsAt)
		if w.Expired || err == nil && !reset.After(now) {
			continue
		}
		exhausted = exhausted || w.UsedPercent >= 100
		if err == nil && w.WindowMinutes > cycle.WindowMinutes {
			cycle, left = w, reset.Sub(now).Hours()
		}
	}
	if cycle.WindowMinutes > 0 {
		p.Observed, p.Window, p.ResetsAt = true, cycle.Name, cycle.ResetsAt
		duration := float64(cycle.WindowMinutes) / 60
		p.ReserveFloor = 5 + 20*min(1, max(0, left/duration))
		p.Remaining = min(100, max(0, 100-cycle.UsedPercent))
		if elapsed := duration - left; elapsed > 0 {
			p.BurnRatePerHour = cycle.UsedPercent / elapsed
		}
		if freshQuota(q.ReceivedAt, now) {
			p.ProjectedLeftover = min(p.Remaining, max(0, p.Remaining-p.BurnRatePerHour*left))
		}
		for _, w := range q.Windows {
			reset, err := time.Parse(time.RFC3339, w.ResetsAt)
			if !w.Expired && (err != nil || reset.After(now)) && w.WindowMinutes < cycle.WindowMinutes && w.UsedPercent >= 95 {
				burst = true
			}
		}
	} else if q.MaxUsedPercent != nil {
		p.Remaining = min(100, max(0, 100-float64(*q.MaxUsedPercent)))
		exhausted = exhausted || *q.MaxUsedPercent >= 100
	}
	switch {
	case exhausted:
		p.Mode, p.Observed = PacingExhausted, true
	case pressure == ClusterPressureShedDelivery || q.Warning || p.Observed && p.Remaining <= p.ReserveFloor:
		p.Mode, p.AllowReviews = PacingReserve, true
	default:
		p.Mode, p.AllowReviews, p.AllowDelivery, p.RecommendedConcurrency = PacingNormal, true, true, 6
		if pressure == ClusterPressureNormal && !burst {
			p.AllowElastic, p.ElasticConcurrency = true, 1
			if p.ProjectedLeftover > 10 {
				p.Mode, p.Surplus, p.RecommendedConcurrency, p.ElasticConcurrency = PacingAccelerate, true, 8, 2
			}
		}
	}
	return p
}

// Match the broker's 900-second window. Older payloads omit received_at.
// RFC3339Nano also accepts RFC3339 timestamps with no fractional seconds.
func freshQuota(receivedAt string, now time.Time) bool {
	if receivedAt == "" {
		return true
	}
	at, err := time.Parse(time.RFC3339Nano, receivedAt)
	return err == nil && now.Sub(at) <= 15*time.Minute
}

func EvaluateAllPacing(quota map[string]QuotaPressure, pressure ClusterPressure, now time.Time) map[string]ToolPacing {
	tools := make(map[string]ToolPacing, len(quota))
	for _, name := range slices.Sorted(maps.Keys(quota)) {
		tools[name] = EvaluatePacing(name, quota[name], pressure, now)
	}
	return tools
}

// EffectiveMaxActiveFromPacing reports normal delivery slots. The caller
// caps acceleration at a pinned limit and checks urgent starts separately.
func EffectiveMaxActiveFromPacing(configuredMax int, p ToolPacing) int {
	switch p.Mode {
	case PacingReserve, PacingExhausted:
		return 0
	case PacingAccelerate:
		return max(configuredMax, min(8, p.RecommendedConcurrency))
	default:
		return configuredMax
	}
}

type TreasurySnapshot struct {
	LivePressure      pressure.Snapshot        `json:"live_pressure,omitzero"`
	Quota             map[string]QuotaPressure `json:"quota"`
	FactoryPool       BudgetBalance            `json:"factory_pool"`
	PerfPoolAvailable uint64                   `json:"perf_pool_available"`
}

type TreasuryPacingRequest struct {
	Tool string `json:"tool"`
}

type TreasuryPacingResponse struct {
	TreasurySnapshot
	Pacing          ToolPacing            `json:"pacing"`
	Tools           map[string]ToolPacing `json:"tools"`
	ClusterPressure ClusterPressure       `json:"cluster_pressure"`
}

func (p ToolPacing) rank() int {
	switch p.Mode {
	case PacingExhausted:
		return 4
	case PacingReserve:
		return 3
	case PacingNormal:
		if p.Observed {
			return 2
		}
	case PacingAccelerate:
		return 1
	}
	return 0 // A healthy provider without a reading cannot veto a surplus.
}

// PacingFor selects the most restrictive provider for a mixed-tool consumer.
// Sort the keys so ties select the same provider on every replay.
func (s TreasurySnapshot) PacingFor(tool string, pressure ClusterPressure, now time.Time) (TreasuryPacingResponse, error) {
	// A manual setting is a floor. A new inspection can clear live pressure
	// without clearing the operator's setting.
	if s.LivePressure.Level.Severity() > pressure.Severity() {
		pressure = s.LivePressure.Level
	}
	tools := EvaluateAllPacing(s.Quota, pressure, now)
	p, ok := tools[tool]
	if tool == "" {
		for _, name := range slices.Sorted(maps.Keys(tools)) {
			candidate := tools[name]
			if !ok || candidate.rank() > p.rank() || candidate.rank() == p.rank() && !candidate.AllowElastic && p.AllowElastic {
				p, ok = candidate, true
			}
		}
	}
	if !ok {
		return TreasuryPacingResponse{}, fmt.Errorf("no quota reading for tool %q", tool)
	}
	return TreasuryPacingResponse{TreasurySnapshot: s, Pacing: p, Tools: tools, ClusterPressure: pressure}, nil
}

func (r TreasuryPacingResponse) DeliveryAllowed(priority string) bool {
	if r.Pacing.Mode == PacingExhausted {
		return false
	}
	if priority == "review" {
		return r.Pacing.AllowReviews
	}
	return r.ClusterPressure != ClusterPressureShedDelivery && (r.Pacing.AllowDelivery || r.Pacing.Mode == PacingReserve && priority == "urgent")
}

type TreasuryFundsRequest struct {
	Consumer       string `json:"consumer"`
	Tool           string `json:"tool"`
	Priority       string `json:"priority"`
	Units          uint64 `json:"units"`
	TargetPool     string `json:"target_pool"`
	IdempotencyKey string `json:"idempotency_key"`
}

type TreasuryFundsResponse struct {
	Approved bool   `json:"approved"`
	Reason   string `json:"reason,omitempty"`
}

var ErrTreasuryNotRunning = errors.New("treasury workflow is not running")

type TreasuryClient interface {
	RequestFunds(context.Context, string, TreasuryFundsRequest) (TreasuryFundsResponse, error)
	QueryPacing(context.Context, string, TreasuryPacingRequest) (TreasuryPacingResponse, error)
}

type TreasuryInspectInput struct {
	// Old runners send {} and ignore live pressure. Omit the reading from
	// their recorded results so replay reproduces their funding decisions.
	IncludePressure bool `json:"include_pressure,omitempty"`
}

type TreasuryTransferInput struct {
	Binding     string `json:"binding"`
	Project     string `json:"project"`
	FromKey     string `json:"from_key"`
	ToKey       string `json:"to_key"`
	AmountUnits uint64 `json:"amount_units"`
	RequestKey  string `json:"request_key"`
	WakePerf    bool   `json:"wake_perf,omitempty"`
}

type TreasuryConsumerFundsInput struct {
	Binding string               `json:"binding"`
	Request TreasuryFundsRequest `json:"request"`
}

type TreasuryConsumerPacingInput struct {
	Binding string                `json:"binding"`
	Request TreasuryPacingRequest `json:"request"`
}

// Only activities read Prometheus. Keep the last known manual restriction
// even when a live reading fails.
func (a *AuthorApplyActivities) clusterPressure(ctx context.Context) pressure.Snapshot {
	if a.Pressure != nil {
		snap, err := a.Pressure.Read(ctx)
		if err == nil {
			return snap
		}
		slog.WarnContext(ctx, "cluster pressure unavailable", "error", err)
	}
	return pressure.Snapshot{Level: pressure.LevelNormal, Degraded: true}
}

func (a *AuthorApplyActivities) InspectTreasury(ctx context.Context, in TreasuryInspectInput) (TreasurySnapshot, error) {
	var s TreasurySnapshot
	var err error
	if s.Quota, err = a.quota(ctx); err != nil {
		return s, err
	}
	if s.FactoryPool, err = a.poolBalance(ctx); err != nil {
		return s, err
	}
	if in.IncludePressure {
		s.LivePressure = a.clusterPressure(ctx)
	}
	s.PerfPoolAvailable, err = PerfPoolAvailable(ctx, a.Meter)
	return s, err
}

func (a *AuthorApplyActivities) TransferTreasuryPool(ctx context.Context, in TreasuryTransferInput) error {
	if a.Meter == nil {
		return errors.New("treasury requires a meter")
	}
	if in.RequestKey == "" || in.AmountUnits == 0 {
		return refuse(RefusedIntent, "a transfer needs a key and units")
	}
	id := "treasury-" + in.RequestKey
	var err error
	switch {
	case in.FromKey == PoolKey && in.ToKey == PerfPoolKey:
		_, err = a.Meter.Allocate(ctx, &meshv1.AllocateRequest{RequestId: id, ParentPath: factoryPool, ChildPath: PerfPool, AmountUnits: in.AmountUnits, Reason: "Treasury funds experiments"})
	case in.FromKey == PerfPoolKey && in.ToKey == PoolKey:
		_, err = a.Meter.Transfer(ctx, &meshv1.TransferRequest{RequestId: id, FromPath: PerfPool, ToPath: factoryPool, AmountUnits: in.AmountUnits, Reason: "Treasury reclaims idle units"})
	default:
		return refuse(RefusedIntent, "Treasury moves units only between the factory and perf pools")
	}
	if grpcstatus.Code(err) == codes.NotFound {
		return refuse(RefusedIntent, "the perf pool has no envelope")
	}
	if err == nil && in.ToKey == PerfPoolKey && in.WakePerf {
		a.wakePerf(ctx, in)
	}
	return budgetError(err)
}

func (a *AuthorApplyActivities) RequestTreasuryFunds(ctx context.Context, in TreasuryConsumerFundsInput) (TreasuryFundsResponse, error) {
	if a.Treasury == nil {
		return TreasuryFundsResponse{}, ErrTreasuryNotRunning
	}
	return a.Treasury.RequestFunds(ctx, in.Binding, in.Request)
}

func (a *AuthorApplyActivities) QueryTreasuryPacing(ctx context.Context, in TreasuryConsumerPacingInput) (TreasuryPacingResponse, error) {
	if a.Treasury == nil {
		return TreasuryPacingResponse{}, ErrTreasuryNotRunning
	}
	return a.Treasury.QueryPacing(ctx, in.Binding, in.Request)
}

// wakePerf tells the perf orchestrator about its new units, because its next
// heartbeat can be an hour away. The units moved already, so a failure is only a
// warning, and the heartbeat finds them.
func (a *AuthorApplyActivities) wakePerf(ctx context.Context, in TreasuryTransferInput) {
	if a.Perf == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, perfWakeTimeout)
	defer cancel()
	if err := a.Perf.WakePerf(ctx, in.Binding, in.Project, in.RequestKey); err != nil {
		slog.WarnContext(ctx, "the perf orchestrator did not wake for its new units", "request", in.RequestKey, "error", err)
	}
}

// During a rolling deploy the apply worker can precede the singleton.
// Only a missing workflow permits a local decision.
func (a *AuthorApplyActivities) consumerPacing(ctx context.Context, binding, tool string) (TreasuryPacingResponse, error) {
	r, err := a.QueryTreasuryPacing(ctx, TreasuryConsumerPacingInput{Binding: binding, Request: TreasuryPacingRequest{Tool: tool}})
	if err == nil {
		// Pressure can rise between Treasury cycles. Recheck at inspection,
		// staging and dispatch without relaxing Treasury's decision.
		r.LivePressure = a.clusterPressure(ctx)
		if r.LivePressure.Level.Severity() > r.ClusterPressure.Severity() {
			return r.TreasurySnapshot.PacingFor(tool, r.ClusterPressure, a.now())
		}
		return r, nil
	}
	if !errors.Is(err, ErrTreasuryNotRunning) {
		return r, err
	}
	slog.WarnContext(ctx, "Treasury is not running, using local pacing", "binding", binding, "tool", tool)
	return a.localPacing(ctx, tool)
}

func (a *AuthorApplyActivities) localPacing(ctx context.Context, tool string) (TreasuryPacingResponse, error) {
	var s TreasurySnapshot
	var err error
	if s.Quota, err = a.quota(ctx); err != nil {
		return TreasuryPacingResponse{}, err
	}
	if s.FactoryPool, err = a.poolBalance(ctx); err != nil {
		return TreasuryPacingResponse{}, err
	}
	s.LivePressure = a.clusterPressure(ctx)
	return s.PacingFor(tool, ClusterPressureNormal, a.now())
}

func (r TreasuryPacingResponse) admissionPressure() pressure.Snapshot {
	return pressure.Snapshot{Level: r.ClusterPressure, Degraded: r.LivePressure.Degraded}
}

func (r TreasuryPacingResponse) deliveryBlock(priority *string) string {
	if r.ClusterPressure.ShedsDelivery() {
		return "cluster pressure defers new delivery"
	}
	if !r.DeliveryAllowed(deliveryPriority(priority)) {
		return fmt.Sprintf("%s quota is in %s mode", r.Pacing.Tool, r.Pacing.Mode)
	}
	return ""
}

func deliveryPriority(priority *string) string {
	return []string{"urgent", "high", "medium", "low"}[priorityRank(priority)]
}

func (a *AuthorApplyActivities) fundDelivery(ctx context.Context, in StartPortfolioIssueInput, priority *string, amount uint64) error {
	res, err := a.RequestTreasuryFunds(ctx, TreasuryConsumerFundsInput{Binding: in.Binding, Request: TreasuryFundsRequest{
		Consumer: "factory-orchestrator", TargetPool: PoolKey, Priority: deliveryPriority(priority), Units: amount, IdempotencyKey: in.RunKey,
	}})
	if errors.Is(err, ErrTreasuryNotRunning) {
		slog.WarnContext(ctx, "Treasury is not running, checking delivery funds locally", "binding", in.Binding, "issue", in.IssueKey)
		local, err := a.localPacing(ctx, "")
		if err != nil {
			return err
		}
		if why := local.deliveryBlock(priority); why != "" {
			return refuse(RefusedForNow, "%s waits: %s", in.IssueKey, why)
		}
		free := local.FactoryPool.AvailableUnits
		free -= min(free, in.ReservedUnits)
		if free < amount {
			return refuse(RefusedForNow, "%s waits: the factory pool has %d free units, and it needs %d", in.IssueKey, free, amount)
		}
		return nil
	}
	if err != nil {
		return err
	}
	if !res.Approved {
		return refuse(RefusedForNow, "%s waits: Treasury declined funding: %s", in.IssueKey, res.Reason)
	}
	return nil
}
