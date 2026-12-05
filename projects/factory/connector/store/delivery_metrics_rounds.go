package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/lib/pq"
)

// RoundCauses says why the PRs merged in one window needed extra rounds
// (HOME-1519). The reviewer records a class for each blocking finding on a
// later reviewed head; the connector records each head's CI result with its
// git tree. projects/factory/reviewer/specs/review_rounds.tla models the
// rules. An unknown class or an unrecorded head never enters a rate.
type RoundCauses struct {
	// LaterHeads are the reviewed heads after the first reviewed head.
	LaterHeads int `json:"later_heads"`
	// RecordedHeads are the later heads with a record and no unknown
	// class: the denominator of PerLaterHead.
	RecordedHeads int `json:"recorded_heads"`
	// UnrecordedHeads have no record, as for heads reviewed before HOME-1519.
	UnrecordedHeads int `json:"unrecorded_heads"`
	// Blockers counts the blocking findings on recorded heads by class.
	// unknown counts the unknown findings on every later head.
	Blockers map[string]int `json:"blockers"`
	// PerLaterHead is Blockers per recorded head, null with none.
	PerLaterHead map[string]*float64 `json:"per_later_head"`
	// Withdrawn, DecisionCleared and GoalFlips count each finding once per PR.
	Withdrawn       int `json:"withdrawn"`
	DecisionCleared int `json:"decision_cleared"`
	GoalFlips       int `json:"goal_flips"`
	// CI is null when no merged PR of the window has a recorded CI result.
	CI *CIRounds `json:"ci"`
}

// CIRounds sorts the heads on which the required checks failed.
type CIRounds struct {
	// RecordedPRs and UnrecordedPRs are the merged PRs with and without a
	// recorded CI result, as before HOME-1519.
	RecordedPRs   int `json:"recorded_prs"`
	UnrecordedPRs int `json:"unrecorded_prs"`
	// FailedHeads are the heads with a recorded failure.
	FailedHeads int `json:"failed_heads"`
	// Flakes passed later on the identical tree.
	Flakes int `json:"flakes"`
	// RealFixes did not pass on their tree, and a child head changed the
	// code without a rebase.
	RealFixes int `json:"real_fixes"`
	// Unknown are the rest: no tree, or no child head, as after a rebase.
	Unknown int `json:"unknown"`
	// MergeGroupFailures are the revision rounds a CI failure in the merge
	// queue started.
	MergeGroupFailures int           `json:"merge_group_failures"`
	FlakyTargets       []TargetCount `json:"flaky_targets"`
}

// TargetCount is a failing target and the flake heads that named it.
type TargetCount struct {
	Target string `json:"target"`
	Heads  int    `json:"heads"`
}

// roundClasses are the classes a rate is given for.
var roundClasses = []string{"persistent", "reopened", "new", "late", "missed", "rebase"}

const (
	classUnknown = "unknown"
	classLate    = "late"
	classMissed  = "missed"
	// maxFlakyTargets bounds the ranked targets in each window.
	maxFlakyTargets = 5
	maxTargetLen    = 120
)

func init() {
	metricsDefinitions["round_causes"] = "per later reviewed head of a merged PR: the reviewer's class of each blocking finding (persistent: blocked the previous head too; reopened: cleared earlier, blocks again; new: its code changed since the previous head; late: its code unchanged since the first reviewed head; missed: unchanged since the previous head only; rebase: the head is a rebase); unknown and unrecorded heads are outside every rate"
	metricsDefinitions["ci"] = "flakes: a pr-checks failure, then a pass on the identical git tree; real_fixes: no pass on that tree, and a child head (no rebase) changed the tree; unknown: the rest, as after a rebase; merge_group_failures: rounds a merge-queue CI failure started"
	metricsUnavailable["arbiter_overturned"] = "the arbiter (HOME-1445) records answers on weakened invariants, not on review findings"
}

// verdictRow is one reviewed head of a merged PR.
type verdictRow struct {
	pr     int64
	head   string
	at     time.Time
	rounds *roundRecord
}

// roundRecord is the part of the reviewer's RoundRecord that the snapshot
// reads (projects/factory/reviewer/review/rounds.go).
type roundRecord struct {
	Head     string `json:"head"`
	Later    bool   `json:"later"`
	Rebase   bool   `json:"rebase"`
	Blockers []struct {
		ID    string `json:"id"`
		Class string `json:"class"`
	} `json:"blockers"`
	Withdrawn []string `json:"withdrawn"`
	Decided   []string `json:"decided"`
	GoalFlips int      `json:"goal_flips"`
}

// ciRow is one head's required CI result.
type ciRow struct {
	pr                 int64
	head, tree, parent string
	failed, passed     time.Time
	targets            []string
	flake, real, known bool
}

// prRounds is one merged PR's round history.
type prRounds struct {
	item          *mergedItem
	verdicts      []verdictRow
	ci            []ciRow
	mergeGroupCIs int
}

// roundHistory reads the round history of the merged items, keyed by PR
// row ID. It reads and writes nothing else.
func (s *Store) roundHistory(ctx context.Context, project string, from, to time.Time, items []mergedItem) (map[int64]*prRounds, error) {
	out := map[int64]*prRounds{}
	for i := range items {
		out[items[i].prID] = &prRounds{item: &items[i]}
	}
	filter := ` JOIN pull_request p ON p.id = x.pull_request_id
 JOIN work_item w ON w.id = p.work_item_id
 JOIN repo_binding b ON b.name = w.binding_name
 WHERE b.itsaplan_project = $1 AND p.merged_at >= $2 AND p.merged_at < $3`
	rows, err := s.DB.QueryContext(ctx, `SELECT x.pull_request_id, x.head_sha, x.completed_at, x.rounds
 FROM review_verdict x`+filter+` ORDER BY x.pull_request_id, x.completed_at, x.head_sha LIMIT $4`, project, from, to, metricsScan*4)
	if err != nil {
		return nil, fmt.Errorf("delivery metrics: verdicts: %w", err)
	}
	for rows.Next() {
		var v verdictRow
		var raw []byte
		if err := rows.Scan(&v.pr, &v.head, &v.at, &raw); err != nil {
			rows.Close()
			return nil, err
		}
		if len(raw) > 0 {
			var r roundRecord
			if json.Unmarshal(raw, &r) == nil && r.Head == v.head {
				v.rounds = &r
			}
		}
		if h := out[v.pr]; h != nil {
			h.verdicts = append(h.verdicts, v)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = s.DB.QueryContext(ctx, `SELECT x.pull_request_id, x.head_sha, coalesce(x.tree_sha, ''), coalesce(x.parent_sha, ''),
 coalesce(x.failed_at, 'epoch'), coalesce(x.passed_at, 'epoch'), x.targets
 FROM ci_head x`+filter+` ORDER BY x.pull_request_id, x.head_sha LIMIT $4`, project, from, to, metricsScan*4)
	if err != nil {
		return nil, fmt.Errorf("delivery metrics: ci: %w", err)
	}
	for rows.Next() {
		var c ciRow
		var targets []string
		if err := rows.Scan(&c.pr, &c.head, &c.tree, &c.parent, &c.failed, &c.passed, pq.Array(&targets)); err != nil {
			rows.Close()
			return nil, err
		}
		c.targets = targets
		if h := out[c.pr]; h != nil {
			h.ci = append(h.ci, c)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = s.DB.QueryContext(ctx, `SELECT p.id, count(r.id) FROM pull_request p
 JOIN work_item w ON w.id = p.work_item_id
 JOIN repo_binding b ON b.name = w.binding_name
 JOIN run r ON r.work_item_id = w.id AND r.queue_ci_fix
 WHERE b.itsaplan_project = $1 AND p.merged_at >= $2 AND p.merged_at < $3 GROUP BY p.id`, project, from, to)
	if err != nil {
		return nil, fmt.Errorf("delivery metrics: merge group: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		if h := out[id]; h != nil {
			h.mergeGroupCIs = n
		}
	}
	return out, rows.Err()
}

// roundCauses aggregates the PRs of one window. It also sets each item's
// late and missed counts for the outliers.
//
// invariant: HOME-1519-4
func roundCauses(prs []*prRounds) *RoundCauses {
	c := &RoundCauses{Blockers: map[string]int{}, PerLaterHead: map[string]*float64{}, CI: &CIRounds{}}
	targets := map[string]int{}
	for _, p := range prs {
		withdrawn, decided := map[string]bool{}, map[string]bool{}
		for i, v := range p.verdicts {
			r := v.rounds
			if r != nil && !r.Later {
				continue // the first reviewed head
			}
			if r == nil {
				if i > 0 {
					c.LaterHeads++
					c.UnrecordedHeads++
				}
				continue
			}
			c.LaterHeads++
			unknown := 0
			for _, b := range r.Blockers {
				if b.Class == classUnknown {
					unknown++
				}
			}
			c.Blockers[classUnknown] += unknown
			if unknown == 0 {
				c.RecordedHeads++
				for _, b := range r.Blockers {
					c.Blockers[b.Class]++
					switch b.Class {
					case classLate:
						p.item.LateBlockers++
					case classMissed:
						p.item.MissedBlockers++
					}
				}
			}
			for _, id := range r.Withdrawn {
				withdrawn[id] = true
			}
			for _, id := range r.Decided {
				decided[id] = true
			}
			c.GoalFlips += r.GoalFlips
		}
		c.Withdrawn += len(withdrawn)
		c.DecisionCleared += len(decided)
		classifyCI(p)
		if !slices.ContainsFunc(p.ci, func(h ciRow) bool { return h.failed.Unix() > 0 || h.passed.Unix() > 0 }) {
			c.CI.UnrecordedPRs++
		} else {
			c.CI.RecordedPRs++
		}
		for _, h := range p.ci {
			if h.failed.Unix() <= 0 {
				continue
			}
			c.CI.FailedHeads++
			switch {
			case h.flake:
				c.CI.Flakes++
				for _, t := range h.targets {
					targets[clipTarget(t)]++
				}
			case h.real:
				c.CI.RealFixes++
			default:
				c.CI.Unknown++
			}
		}
		c.CI.MergeGroupFailures += p.mergeGroupCIs
	}
	for _, class := range roundClasses {
		if c.RecordedHeads > 0 {
			c.PerLaterHead[class] = ptr(round(float64(c.Blockers[class])/float64(c.RecordedHeads), 3))
		} else {
			c.PerLaterHead[class] = nil
		}
	}
	for t, n := range targets {
		c.CI.FlakyTargets = append(c.CI.FlakyTargets, TargetCount{Target: t, Heads: n})
	}
	sort.Slice(c.CI.FlakyTargets, func(i, j int) bool {
		a, b := c.CI.FlakyTargets[i], c.CI.FlakyTargets[j]
		if a.Heads != b.Heads {
			return a.Heads > b.Heads
		}
		return a.Target < b.Target
	})
	if len(c.CI.FlakyTargets) > maxFlakyTargets {
		c.CI.FlakyTargets = c.CI.FlakyTargets[:maxFlakyTargets]
	}
	if c.CI.RecordedPRs == 0 {
		c.CI = nil // No data, never a zero.
	}
	return c
}

// classifyCI marks each failed head of one PR as a flake or a real failure,
// the Flake and Real operators of review_rounds.tla. A flake needs a pass
// after the failure on the identical tree. A real failure needs a child
// head, which did not rebase, with another tree. Every other failed head
// stays unknown.
//
// invariant: HOME-1519-5
func classifyCI(p *prRounds) {
	for i := range p.ci {
		h := &p.ci[i]
		if h.failed.Unix() <= 0 || h.tree == "" {
			continue
		}
		h.known = true
		for _, o := range p.ci {
			if o.tree == h.tree && o.passed.After(h.failed) {
				h.flake = true
			}
		}
		if h.flake {
			continue
		}
		for _, o := range p.ci {
			h.real = h.real || (o.parent == h.head && o.tree != "" && o.tree != h.tree)
		}
	}
}

func clipTarget(t string) string {
	if len(t) > maxTargetLen {
		return t[:maxTargetLen]
	}
	return t
}

// lateOutliers ranks the items by late, then missed, blockers.
func lateOutliers(items []mergedItem) []ItemRow {
	var sorted []mergedItem
	for _, it := range items {
		if it.LateBlockers+it.MissedBlockers > 0 {
			sorted = append(sorted, it)
		}
	}
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if a.LateBlockers != b.LateBlockers {
			return a.LateBlockers > b.LateBlockers
		}
		if a.MissedBlockers != b.MissedBlockers {
			return a.MissedBlockers > b.MissedBlockers
		}
		return a.Issue < b.Issue
	})
	var rows []ItemRow
	for _, it := range sorted {
		if len(rows) == metricsRows {
			break
		}
		rows = append(rows, it.ItemRow)
	}
	return rows
}
