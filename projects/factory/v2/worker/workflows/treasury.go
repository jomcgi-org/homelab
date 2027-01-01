package workflows

import (
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
)

const (
	UpdateTreasuryRequestFunds    = "treasury-request-funds"
	UpdateTreasuryQueryPacing     = "treasury-query-pacing"
	UpdateTreasuryClusterPressure = "treasury-cluster-pressure"
	SignalTreasuryClusterPressure = "treasury-cluster-pressure-signal"
	QueryTreasuryStatus           = "treasury-status"
	SignalTreasuryStop            = "treasury-stop"
)

// Only configuration and the last decisions cross ContinueAsNew. A new
// run reads the meter, broker and cluster pressure before it admits work.
type TreasuryInput struct {
	Binding                 string                 `json:"binding"`
	Project                 string                 `json:"project"`
	BudgetEnabled           bool                   `json:"budget_enabled"`
	Interval                time.Duration          `json:"interval,omitempty"`
	ElasticTool             string                 `json:"elastic_tool,omitempty"`
	PerfPoolTargetUnits     uint64                 `json:"perf_pool_target_units,omitempty"`
	FactoryPoolReserveUnits uint64                 `json:"factory_pool_reserve_units,omitempty"`
	ClusterPressure         author.ClusterPressure `json:"cluster_pressure,omitempty"`
	Decisions               []TreasuryDecision     `json:"decisions,omitempty"`
}

type TreasuryDecision struct {
	Key      string                       `json:"key"`
	Response author.TreasuryFundsResponse `json:"response"`
}

type treasuryRun struct {
	in                        TreasuryInput
	apply                     author.AuthorApplyActivities
	snapshot                  author.TreasurySnapshot
	pressure, stop            workflow.ReceiveChannel
	due, stopped, fundingBusy bool
	activeUpdates             int
	sequence                  int
	lastFactoryFree           uint64
	pendingDelivery           uint64
}

func TreasuryWorkflow(ctx workflow.Context, in TreasuryInput) error {
	in.ClusterPressure = cmp.Or(in.ClusterPressure, author.ClusterPressureNormal)
	in.ElasticTool = cmp.Or(in.ElasticTool, "codex")
	in.PerfPoolTargetUnits = cmp.Or(in.PerfPoolTargetUnits, 30_000_000)
	in.FactoryPoolReserveUnits = cmp.Or(in.FactoryPoolReserveUnits, author.FeatureBudgetMicros)
	in.Interval = cmp.Or(in.Interval, 5*time.Minute)
	if !in.ClusterPressure.Valid() || in.Interval < 0 || in.Binding == "" {
		return errors.New("invalid Treasury configuration")
	}
	t := &treasuryRun{in: in, pressure: workflow.GetSignalChannel(ctx, SignalTreasuryClusterPressure), stop: workflow.GetSignalChannel(ctx, SignalTreasuryStop)}
	if err := t.handlers(ctx); err != nil {
		return err
	}
	for {
		t.drain()
		if t.stopped || ShouldContinueAsNew(ctx) {
			if err := DrainHandlersAndSignals(ctx, &t.activeUpdates); err != nil {
				return err
			}
			t.drain()
			if t.stopped {
				return nil
			}
			return workflow.NewContinueAsNewError(ctx, TreasuryWorkflow, t.in)
		}
		t.due = false
		delay := in.Interval
		if err := t.reconcile(ctx); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			workflow.GetLogger(ctx).Warn("Treasury reconciliation failed", "error", err)
			delay = min(30*time.Second, in.Interval)
		}
		if _, err := workflow.AwaitWithTimeout(ctx, delay, func() bool {
			return t.due || t.stopped || t.pressure.Len() > 0 || t.stop.Len() > 0 || ShouldContinueAsNew(ctx)
		}); err != nil {
			return err
		}
	}
}

func (t *treasuryRun) drain() {
	if t.stop.ReceiveAsync(nil) {
		t.stopped = true
	}
	var req author.ClusterPressureUpdate
	for t.pressure.ReceiveAsync(&req) {
		if req.ClusterPressure.Valid() {
			t.in.ClusterPressure, t.due = req.ClusterPressure, true
		}
	}
}

func (t *treasuryRun) pacing(ctx workflow.Context, tool string) (author.TreasuryPacingResponse, error) {
	return t.snapshot.PacingFor(tool, t.in.ClusterPressure, workflow.Now(ctx))
}

func (t *treasuryRun) handlers(ctx workflow.Context) error {
	if err := workflow.SetQueryHandler(ctx, QueryTreasuryStatus, func() (author.TreasuryPacingResponse, error) {
		return t.pacing(ctx, "")
	}); err != nil {
		return err
	}
	if err := workflow.SetUpdateHandlerWithOptions(ctx, UpdateTreasuryRequestFunds, t.request, workflow.UpdateHandlerOptions{
		Validator: func(req author.TreasuryFundsRequest) error {
			if req.Consumer == "" || req.IdempotencyKey == "" || req.Units == 0 || (req.TargetPool != author.PoolKey && req.TargetPool != author.PerfPoolKey) {
				return errors.New("invalid Treasury funds request")
			}
			if req.TargetPool == author.PerfPoolKey && req.Tool != t.in.ElasticTool {
				return errors.New("wrong elastic tool")
			}
			return nil
		},
	}); err != nil {
		return err
	}
	if err := workflow.SetUpdateHandlerWithOptions(ctx, UpdateTreasuryQueryPacing, func(ctx workflow.Context, req author.TreasuryPacingRequest) (author.TreasuryPacingResponse, error) {
		t.activeUpdates++
		defer func() { t.activeUpdates-- }()
		t.drain()
		// A new run has no snapshot until the first inspection completes.
		if t.snapshot.Quota == nil && !t.stopped && t.fundingBusy {
			if err := workflow.Await(ctx, func() bool {
				return t.snapshot.Quota != nil || t.stopped || !t.fundingBusy
			}); err != nil {
				return author.TreasuryPacingResponse{}, err
			}
			t.drain()
		}
		return t.pacing(ctx, req.Tool)
	}, workflow.UpdateHandlerOptions{Validator: func(req author.TreasuryPacingRequest) error {
		if req.Tool != "" && t.snapshot.Quota != nil {
			if _, ok := t.snapshot.Quota[req.Tool]; !ok {
				return errors.New("unknown Treasury tool")
			}
		}
		return nil
	}}); err != nil {
		return err
	}
	return workflow.SetUpdateHandlerWithOptions(ctx, UpdateTreasuryClusterPressure, func(_ workflow.Context, req author.ClusterPressureUpdate) error {
		t.activeUpdates++
		defer func() { t.activeUpdates-- }()
		t.drain()
		t.in.ClusterPressure, t.due = req.ClusterPressure, true
		return nil
	}, workflow.UpdateHandlerOptions{Validator: func(req author.ClusterPressureUpdate) error {
		if !req.ClusterPressure.Valid() {
			return errors.New("unknown cluster pressure")
		}
		return nil
	}})
}

// The periodic pass and funding updates share one lock, including the
// activity waits. No second decision can spend a transfer in flight.
func (t *treasuryRun) lock(ctx workflow.Context) error {
	if err := workflow.Await(ctx, func() bool { return !t.fundingBusy }); err != nil {
		return err
	}
	t.fundingBusy = true
	return nil
}

// Refresh before each grant. Other activities can charge or return units to the
// meter between passes. Track un-opened delivery approvals separately so fresh
// returns are visible immediately without double-spending pending starts.
func (t *treasuryRun) inspect(ctx workflow.Context, keepApprovals bool) error {
	var s author.TreasurySnapshot
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, featureApplyOptions), t.apply.InspectTreasury, author.TreasuryInspectInput{IncludePressure: true}).Get(ctx, &s); err != nil {
		t.snapshot = author.TreasurySnapshot{} // an outage must close admission
		t.lastFactoryFree, t.pendingDelivery = 0, 0
		if keepApprovals {
			t.due = true // wake the main loop so a failed RequestFunds inspection recovers soon
		}
		return err
	}
	fresh := s.FactoryPool.AvailableUnits
	if keepApprovals && t.snapshot.Quota != nil {
		if fresh < t.lastFactoryFree {
			drop := t.lastFactoryFree - fresh
			t.pendingDelivery -= min(t.pendingDelivery, drop)
		}
		s.FactoryPool.AvailableUnits = fresh - min(fresh, t.pendingDelivery)
	} else {
		t.pendingDelivery = 0
	}
	t.lastFactoryFree = fresh
	t.snapshot = s
	t.drain()
	return nil
}

func (t *treasuryRun) reconcile(ctx workflow.Context) error {
	if err := t.lock(ctx); err != nil {
		return err
	}
	defer func() { t.fundingBusy = false }()
	if err := t.inspect(ctx, false); err != nil {
		return err
	}
	if t.stopped || !t.in.BudgetEnabled {
		return nil
	}
	r, err := t.pacing(ctx, t.in.ElasticTool)
	if err != nil {
		return err
	}
	free, perf, reserve := r.FactoryPool.AvailableUnits, r.PerfPoolAvailable, t.in.FactoryPoolReserveUnits
	t.sequence++
	key := fmt.Sprintf("cycle-%s-%d", workflow.GetInfo(ctx).WorkflowExecution.RunID, t.sequence)
	switch {
	case r.ClusterPressure == author.ClusterPressureNormal && r.Pacing.Surplus && r.Pacing.AllowElastic && free > reserve && perf < t.in.PerfPoolTargetUnits:
		return t.move(ctx, key, author.PerfPoolKey, min(free-reserve, t.in.PerfPoolTargetUnits-perf))
	case !r.Pacing.AllowElastic && free < reserve && perf > 0:
		return t.move(ctx, key, author.PoolKey, min(reserve-free, perf))
	}
	return nil
}

func (t *treasuryRun) move(ctx workflow.Context, key, to string, units uint64) error {
	in := author.TreasuryTransferInput{Binding: t.in.Binding, Project: t.in.Project, FromKey: author.PerfPoolKey, ToKey: to, AmountUnits: units, RequestKey: key}
	fromBalance, toBalance := &t.snapshot.PerfPoolAvailable, &t.snapshot.FactoryPool.AvailableUnits
	if to == author.PerfPoolKey {
		in.FromKey, in.WakePerf = author.PoolKey, true
		fromBalance, toBalance = toBalance, fromBalance
	}
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, featureApplyOptions), t.apply.TransferTreasuryPool, in).Get(ctx, nil); err != nil {
		return err
	}
	*fromBalance -= units
	*toBalance += units
	if to == author.PerfPoolKey {
		t.lastFactoryFree -= min(t.lastFactoryFree, units)
	} else {
		t.lastFactoryFree += units
	}
	return nil
}

func (t *treasuryRun) request(ctx workflow.Context, req author.TreasuryFundsRequest) (author.TreasuryFundsResponse, error) {
	t.activeUpdates++
	defer func() { t.activeUpdates-- }()
	if err := t.lock(ctx); err != nil {
		return author.TreasuryFundsResponse{}, err
	}
	defer func() { t.fundingBusy = false }()
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(req.IdempotencyKey)))
	for _, d := range t.in.Decisions {
		if d.Key == key {
			return d.Response, nil
		}
	}
	if err := t.inspect(ctx, true); err != nil {
		return author.TreasuryFundsResponse{}, err
	}
	result, err := t.decide(ctx, req, "request-"+key)
	if err != nil {
		return result, err
	}
	t.in.Decisions = append(t.in.Decisions, TreasuryDecision{Key: key, Response: result})
	if len(t.in.Decisions) > 64 {
		t.in.Decisions = t.in.Decisions[1:]
	}
	return result, nil
}

func (t *treasuryRun) decide(ctx workflow.Context, req author.TreasuryFundsRequest, key string) (author.TreasuryFundsResponse, error) {
	var out author.TreasuryFundsResponse
	r, err := t.pacing(ctx, req.Tool)
	if err != nil {
		return out, err
	}
	free := r.FactoryPool.AvailableUnits
	switch {
	case t.stopped || !t.in.BudgetEnabled:
		out.Reason = "Treasury funding is off"
	case req.TargetPool == author.PerfPoolKey:
		if r.ClusterPressure != author.ClusterPressureNormal || !r.Pacing.AllowElastic || !(r.Pacing.Surplus || req.Priority == "high" || req.Priority == "urgent") {
			out.Reason = "elastic funding is paused"
		} else if free <= t.in.FactoryPoolReserveUnits || free-t.in.FactoryPoolReserveUnits < req.Units {
			out.Reason = "factory reserve protected"
		} else {
			err = t.move(ctx, key, author.PerfPoolKey, req.Units)
			out.Approved = err == nil
		}
	case req.Priority != "escalation" && !r.DeliveryAllowed(req.Priority):
		out.Reason = "delivery is paused"
	default:
		// A feature opens its own envelope after its start. Debit this
		// snapshot now so concurrent requests cannot reuse those units.
		if free < req.Units {
			short := req.Units - free
			if short > r.PerfPoolAvailable {
				out.Reason = "insufficient free units"
				break
			}
			if err = t.move(ctx, key, author.PoolKey, short); err != nil {
				return out, err
			}
		}
		t.snapshot.FactoryPool.AvailableUnits -= req.Units
		t.pendingDelivery += req.Units
		out.Approved = true
	}
	return out, err
}
