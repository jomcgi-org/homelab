package experiment

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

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

// ArchiveEntry names immutable bundles in the experiment ledger. Scores are
// primary first, then guards in contract order, with larger always better.
// This keeps metric names out of each copy in Temporal history.
type ArchiveEntry struct {
	SHA    string    `json:"sha"`
	Scores []float64 `json:"scores"`
	Kept   bool      `json:"kept,omitempty"` // passed the paired ratchet and baseline guards
}

func (g BenchmarkGate) entry(sha string, metrics map[string]float64, kept bool) ArchiveEntry {
	e := ArchiveEntry{SHA: sha, Kept: kept, Scores: []float64{gain(g.Direction, metrics[g.Metric])}}
	for _, guard := range g.GuardMetrics {
		e.Scores = append(e.Scores, gain(guard.Direction, metrics[guard.Metric]))
	}
	return e
}

// metrics reverses the sign change for minimized objectives.
func (e ArchiveEntry) metrics(g BenchmarkGate) map[string]float64 {
	values := map[string]float64{g.Metric: gain(g.Direction, e.Scores[0])}
	for i, guard := range g.GuardMetrics {
		values[guard.Metric] = gain(guard.Direction, e.Scores[i+1])
	}
	return values
}

const ArchiveSize = 4

// Archive is the controller's bounded Pareto frontier, in primary score order.
type Archive []ArchiveEntry

func (a Archive) Find(sha string) *ArchiveEntry {
	for i := range a {
		if a[i].SHA == sha {
			return &a[i]
		}
	}
	return nil
}

func (a Archive) Winner() *ArchiveEntry {
	for i := range a {
		if a[i].Kept {
			return &a[i]
		}
	}
	return nil
}

// covers includes equal scores. The sort below breaks ties before pruning.
func (e ArchiveEntry) covers(other ArchiveEntry) bool {
	for i, v := range e.Scores {
		if v < other.Scores[i] {
			return false
		}
	}
	return true
}

// Add returns a new frontier. A single run or a failed confirmation cannot
// displace a confirmed winner, even when noise makes it look strictly better.
// Discard such conflicting samples before testing dominance. Keep the best
// primary scores on overflow and reserve a slot for the winner.
func (a Archive) Add(e ArchiveEntry) Archive {
	// Repeated measurements of a SHA cannot replace a confirmed result
	// with an unconfirmed sample of the same commit.
	all := slices.Clone(a)
	if old := all.Find(e.SHA); old != nil {
		if !e.Kept {
			return a
		}
		*old = e
	} else {
		all = append(all, e)
	}
	slices.SortFunc(all, func(x, y ArchiveEntry) int {
		if d := slices.Compare(y.Scores, x.Scores); d != 0 {
			return d
		}
		if x.Kept != y.Kept {
			if x.Kept {
				return -1
			}
			return 1
		}
		return strings.Compare(x.SHA, y.SHA)
	})
	winner := all.Winner()
	var next Archive
	for _, point := range all {
		if !point.Kept && winner != nil && point.covers(*winner) {
			continue
		}
		// Only earlier entries can dominate this point in lexicographic order.
		if slices.ContainsFunc(next, func(p ArchiveEntry) bool { return p.covers(point) }) {
			continue
		}
		next = append(next, point)
	}
	if len(next) > ArchiveSize {
		next = next[:ArchiveSize]
		if winner != nil && next.Winner() == nil {
			next[ArchiveSize-1] = *winner
		}
	}
	return next
}

// archiveCandidate predicts admission so RunTrial only packs useful trials.
// The workflow updates its own archive after the ledger writes succeed.
func (in RunTrialInput) archiveCandidate(g BenchmarkGate, res *Result) (*ArchiveEntry, error) {
	if in.BaselineMetrics == nil {
		return nil, nil
	}
	if res.Decision == DecisionKept {
		// A branch can beat the baseline yet trail the incumbent. Checking
		// both also prevents small guard losses from accumulating.
		for _, reference := range []map[string]float64{in.BaselineMetrics, in.BestMetrics} {
			change, err := compare(g, reference, res.measured)
			if err != nil {
				return nil, err
			}
			if guard := change.regressed(g); guard != "" {
				res.Decision, res.FailedGuard = DecisionGuardRegression, guard
			} else if !change.improves(g) {
				res.Decision = DecisionNoImprovement
			} else {
				continue
			}
			res.Log.Decision = res.Decision
			break
		}
	}
	if res.Decision != DecisionKept {
		res.BestSHA, res.BestMetrics = in.BestSHA, in.BestMetrics
	}
	if res.measured == nil || (res.Decision != DecisionKept && in.Archive.Find(res.Log.CandidateSHA) != nil) {
		return nil, nil
	}
	point := g.entry(res.Log.CandidateSHA, res.measured, res.Decision == DecisionKept)
	if g.entry(in.BaselineSHA, in.BaselineMetrics, false).covers(point) || in.Archive.Add(point).Find(point.SHA) == nil {
		return nil, nil
	}
	return &point, nil
}
