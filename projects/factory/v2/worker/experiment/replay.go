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

// maxMeterReads bounds the wait for a stable balance after a replay.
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

// replay runs each arm in a turn of its own, because one turn has one balance.
// The controller reads the cost of the arm from broker-meter, and the actor has
// no part in it (OPT-4).
func (e *actorEvaluator) replay(ctx context.Context, stage string, plan evaluation.Plan) (MetricReport, error) {
	switch {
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
		before, err := e.meter(ctx, turnID, "before")
		if err != nil {
			return MetricReport{}, err
		}
		one := plan
		one.Order = []evaluation.Arm{arm}
		var report MetricReport
		if err := e.run(ctx, name, one, plan.TimeoutS, evaluation.MetricBlob, &report); err != nil {
			return MetricReport{}, err
		}
		if report.Schema != evaluation.MetricSchema || len(report.Runs) != 1 || report.Runs[0].Metrics == nil {
			return MetricReport{}, fault(EvaluatorTurnFailed, fmt.Errorf("turn %s: the report has no single run", turnID))
		}
		after, err := e.meter(ctx, turnID, "after")
		if err != nil {
			return MetricReport{}, err
		}
		if after <= before {
			return MetricReport{}, fault(EvaluatorTurnFailed, fmt.Errorf("turn %s: broker-meter has no charge for the replay", turnID))
		}
		run := report.Runs[0]
		run.Metrics[replay.MeterMetric] = float64(after-before) / float64(replay.UniquePRs)
		out.Runs = append(out.Runs, run)
	}
	return out, nil
}

// meter gives the used units of the replay account at one side of a turn. The
// ledger keeps the first value: a second attempt of the activity gets the result
// of the turn that ran, and a new read before it would hide the cost. The used
// units include the holds of open calls, so it waits for a balance that is stable.
func (e *actorEvaluator) meter(ctx context.Context, turnID, side string) (uint64, error) {
	name := "meter-" + turnID + "-" + side + ".json"
	type reading struct {
		UsedUnits uint64 `json:"used_units"`
	}
	stored := func() (uint64, bool, error) {
		raw, err := e.acts.object(ctx, e.in.ExpID, name)
		if err != nil || len(raw) == 0 {
			return 0, false, err
		}
		var r reading
		if err := json.Unmarshal(raw, &r); err != nil {
			return 0, false, fault(InvalidEvaluation, fmt.Errorf("%s of experiment %s: %w", name, e.in.ExpID, err))
		}
		return r.UsedUnits, true, nil
	}
	if used, ok, err := stored(); ok || err != nil {
		return used, err
	}
	used, err := e.used(ctx)
	if err != nil {
		return 0, err
	}
	for reads := 1; e.acts.MeterSettle > 0; reads++ {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(e.acts.MeterSettle):
		}
		next, err := e.used(ctx)
		if err != nil {
			return 0, err
		}
		if next == used {
			break
		}
		if used = next; reads == maxMeterReads {
			return 0, fmt.Errorf("turn %s: broker-meter still changes the cost of the replay", turnID)
		}
	}
	raw, err := json.Marshal(reading{used})
	if err != nil {
		return 0, err
	}
	if err := e.acts.putOnce(ctx, e.in.ExpID, name, raw); err != nil {
		return 0, err
	}
	used, _, err = stored() // another attempt can be first
	return used, err
}

func (e *actorEvaluator) used(ctx context.Context) (uint64, error) {
	balance, err := e.acts.Budget.GetExperimentBudgetBalance(ctx, e.replayBudget())
	if err != nil {
		return 0, fmt.Errorf("read the replay account of %s: %w", e.contract.IssueKey, err)
	}
	return balance.UsedUnits, nil
}
