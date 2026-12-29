package experiment

import (
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

// deltaPct is the signed change from base to candidate in percent of base.
func deltaPct(base, candidate float64) (float64, error) {
	if base == 0 {
		if candidate == 0 {
			return 0, nil
		}
		return math.Copysign(math.Inf(1), candidate), nil
	}
	d := (candidate - base) / math.Abs(base) * 100
	if math.IsNaN(d) {
		return 0, fmt.Errorf("the change from %v to %v is not a number", base, candidate)
	}
	return d, nil
}

// gain turns a change into an improvement: positive is better.
func gain(direction string, delta float64) float64 {
	if direction == DirectionMax {
		return delta
	}
	return -delta
}

// comparison is a candidate against a baseline, or the medians of some pairs.
type comparison struct {
	delta  float64            // change of the primary metric in percent
	guards map[string]float64 // improvement of each guard in percent
}

func compare(g BenchmarkGate, base, candidate map[string]float64) (comparison, error) {
	out := comparison{guards: map[string]float64{}}
	if base[g.Metric] == 0 {
		return out, fmt.Errorf("the baseline of %s is zero, so it has no relative change", g.Metric)
	}
	var err error
	if out.delta, err = deltaPct(base[g.Metric], candidate[g.Metric]); err != nil {
		return out, err
	}
	if !finite(out.delta) {
		return out, fmt.Errorf("the change of %s is too large to measure", g.Metric)
	}
	for _, guard := range g.GuardMetrics {
		d, err := deltaPct(base[guard.Metric], candidate[guard.Metric])
		if err != nil {
			return out, err
		}
		out.guards[guard.Metric] = gain(guard.Direction, d)
	}
	return out, nil
}

// improves reports whether the primary metric is better by min_delta_pct. No
// change is never an improvement, even when min_delta_pct is zero.
func (c comparison) improves(g BenchmarkGate) bool {
	better := gain(g.Direction, c.delta)
	return better > 0 && better >= g.MinDeltaPct
}

// regressed names the first guard that is worse than its bound.
func (c comparison) regressed(g BenchmarkGate) string {
	for _, guard := range g.GuardMetrics {
		if -c.guards[guard.Metric] > guard.MaxRegressionPct {
			return guard.Metric
		}
	}
	return ""
}

// comparePairs takes the median of the change in each pair, so one noisy run
// cannot decide.
func comparePairs(g BenchmarkGate, base, candidate []map[string]float64) (comparison, error) {
	if len(base) == 0 || len(base) != len(candidate) {
		return comparison{}, errors.New("the paired runs are not complete")
	}
	var deltas []float64
	guards := map[string][]float64{}
	for i := range base {
		pair, err := compare(g, base[i], candidate[i])
		if err != nil {
			return comparison{}, fmt.Errorf("pair %d: %w", i+1, err)
		}
		deltas = append(deltas, pair.delta)
		for name, v := range pair.guards {
			guards[name] = append(guards[name], v)
		}
	}
	out := comparison{delta: median(deltas), guards: map[string]float64{}}
	for name, values := range guards {
		out.guards[name] = median(values)
		if math.IsNaN(out.guards[name]) {
			return comparison{}, fmt.Errorf("guard %s has no median", name)
		}
	}
	return out, nil
}

func median(values []float64) float64 {
	sorted := slices.Sorted(slices.Values(values))
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	return sorted[mid-1] + (sorted[mid]-sorted[mid-1])/2
}

func medians(names []string, runs []map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(names))
	for _, name := range names {
		var values []float64
		for _, run := range runs {
			values = append(values, run[name])
		}
		out[name] = median(values)
	}
	return out
}

// pairedOrder gives AB, BA, AB and so on, so that a drift of the node does not
// favour one side.
func pairedOrder(pairs int) []evaluation.Arm {
	var order []evaluation.Arm
	for i := range pairs {
		if i%2 == 0 {
			order = append(order, evaluation.ArmBaseline, evaluation.ArmCandidate)
		} else {
			order = append(order, evaluation.ArmCandidate, evaluation.ArmBaseline)
		}
	}
	return order
}
