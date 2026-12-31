// invariant: HOME-2829-3

package experiment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
)

// maxMeterReads bounds the wait for the settlement of a replay.
const maxMeterReads = 6

// replayBudget names the account that pays for each replay of the experiment.
func (e *actorEvaluator) replayBudget() author.ExperimentBudget {
	return author.ExperimentBudget{Pool: e.in.BudgetPool, IssueKey: e.contract.IssueKey, RunID: e.in.ExpID, Replay: true}
}

// replayTemplate gives the actor template of the contract's evaluator.
func (c Contract) replayTemplate(offline, replay string) (string, error) {
	if !c.Evaluator.IsBrokerReplay() {
		return offline, nil
	}
	if replay == "" {
		return "", fault(InvalidEvaluation, errors.New("a broker_replay contract needs a replay evaluator template"))
	}
	return replay, nil
}

// replay runs each arm in a turn of its own, because one turn has one cost.
// The controller reads the cost of the arm from the grant of that turn, which
// broker-meter settles, and the actor has no part in it (OPT-4).
func (e *actorEvaluator) replay(ctx context.Context, stage string, plan evaluation.Plan) (MetricReport, error) {
	grants, ok := e.acts.Artifacts.(author.GrantReader)
	switch {
	case !ok:
		return MetricReport{}, fault(InvalidEvaluation, errors.New("a replay needs a reader of its grant"))
	case e.acts.Budget == nil:
		return MetricReport{}, fault(InvalidEvaluation, errors.New("a replay needs a reader of broker-meter"))
	case e.acts.Ledger == nil || e.in.ExpID == "":
		return MetricReport{}, fault(InvalidEvaluation, errors.New("a replay needs the ledger of its experiment"))
	}
	replay := e.contract.Evaluator
	out := MetricReport{Schema: evaluation.MetricSchema}
	for i, arm := range plan.Order {
		name := fmt.Sprintf("%s-%d", stage, i+1)
		turnID := e.turnID(name)
		one := plan
		one.Order = []evaluation.Arm{arm}
		var report MetricReport
		if err := e.run(ctx, name, one, plan.TimeoutS, evaluation.MetricBlob, &report); err != nil {
			return MetricReport{}, err
		}
		if report.Schema != evaluation.MetricSchema || len(report.Runs) != 1 || report.Runs[0].Metrics == nil {
			return MetricReport{}, fault(EvaluatorTurnFailed, fmt.Errorf("turn %s: the report has no single run", turnID))
		}
		cost, err := e.cost(ctx, grants, turnID)
		if err != nil {
			return MetricReport{}, err
		}
		run := report.Runs[0]
		run.Profile = nil // Replay profiles can contain arbitrary oracle text.
		run.Metrics[replay.MeterMetric] = float64(cost) / float64(replay.UniquePRs)
		out.Runs = append(out.Runs, run)
	}
	return out, nil
}

// cost gives the confirmed microdollars of a replay turn. The ledger keeps the
// first value, so that each attempt of the activity gets the same one.
func (e *actorEvaluator) cost(ctx context.Context, grants author.GrantReader, turnID string) (int64, error) {
	name := "meter-" + turnID + ".json"
	type reading struct {
		SettledSpendMicros int64 `json:"settled_spend_micros"`
	}
	stored := func() (int64, bool, error) {
		raw, err := e.acts.object(ctx, e.in.ExpID, name)
		if err != nil || len(raw) == 0 {
			return 0, false, err
		}
		var r reading
		if err := json.Unmarshal(raw, &r); err != nil {
			return 0, false, fault(InvalidEvaluation, fmt.Errorf("%s of experiment %s: %w", name, e.in.ExpID, err))
		}
		if r.SettledSpendMicros <= 0 {
			return 0, false, fault(InvalidEvaluation, fmt.Errorf("%s of experiment %s has no cost", name, e.in.ExpID))
		}
		return r.SettledSpendMicros, true, nil
	}
	if cost, ok, err := stored(); ok || err != nil {
		return cost, err
	}
	cost, err := e.settled(ctx, grants, turnID)
	if err != nil {
		return 0, err
	}
	if cost <= 0 {
		return 0, fault(EvaluatorTurnFailed, fmt.Errorf("turn %s: broker-meter has no charge for the replay", turnID))
	}
	// The replay account must have paid. Its used units also contain other turns
	// and holds, so they are a lower limit and no measurement.
	balance, err := e.acts.Budget.GetExperimentBudgetBalance(ctx, e.replayBudget())
	if err != nil {
		return 0, fmt.Errorf("read the replay account of %s: %w", e.contract.IssueKey, err)
	}
	if balance.UsedUnits < uint64(cost) {
		return 0, fault(EvaluatorTurnFailed, fmt.Errorf("turn %s: the replay account used %d units, and the replay cost %d", turnID, balance.UsedUnits, cost))
	}
	raw, err := json.Marshal(reading{cost})
	if err != nil {
		return 0, err
	}
	if err := e.acts.putOnce(ctx, e.in.ExpID, name, raw); err != nil {
		return 0, err
	}
	cost, ok, err := stored() // another attempt can be first
	if err == nil && !ok {
		err = fmt.Errorf("experiment %s did not keep %s", e.in.ExpID, name)
	}
	return cost, err
}

// settled waits until the grant of a turn has no open call and no uncertain one,
// because a hold is no cost. It then reads the grant again: the broker reserves the
// part of a cost above its estimate only after it settled the estimate.
func (e *actorEvaluator) settled(ctx context.Context, grants author.GrantReader, turnID string) (int64, error) {
	last := int64(-1)
	for reads := 1; ; reads++ {
		grant, err := grants.TurnGrant(ctx, turnID)
		if err != nil {
			return 0, fmt.Errorf("read the grant of turn %s: %w", turnID, err)
		}
		confirmed := grant.ActiveCalls == 0 && grant.ReservedSpendMicros == 0
		if confirmed && (e.acts.MeterSettle <= 0 || grant.SettledSpendMicros == last) {
			return grant.SettledSpendMicros, nil
		}
		if reads == maxMeterReads {
			return 0, fault(EvaluatorTurnFailed, fmt.Errorf("turn %s: the cost of the replay is not settled: %d open calls and %d held microdollars",
				turnID, grant.ActiveCalls, grant.ReservedSpendMicros))
		}
		if last = -1; confirmed {
			last = grant.SettledSpendMicros
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(e.acts.MeterSettle):
		}
	}
}
