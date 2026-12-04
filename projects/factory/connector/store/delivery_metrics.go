package store

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DeliveryMetrics is a bounded, read-only snapshot of factory delivery for
// the delivery-metrics planner input. The planner reads it as quoted data.
// A value the store cannot measure is null or listed in Unavailable; it is
// never a zero.
type DeliveryMetrics struct {
	CapturedAt  time.Time         `json:"captured_at"`
	Project     string            `json:"project"`
	Definitions map[string]string `json:"definitions"`
	Unavailable map[string]string `json:"unavailable"`
	// Windows holds last_7d, then prior_7d.
	Windows  []MetricsWindow `json:"windows"`
	Open     OpenWork        `json:"open"`
	Outliers Outliers        `json:"outliers"`
	// FixVerdicts lists the filed fixes and their verdicts (HOME-1522).
	FixVerdicts []FixVerdictRow `json:"fix_verdicts"`
	// Escapes is the escaped-defect block (HOME-1520).
	Escapes *EscapeMetrics `json:"escapes"`
}

// MetricsWindow holds the PRs merged in [From, To).
type MetricsWindow struct {
	StepInsPerMergedItem *float64           `json:"step_ins_per_merged_item"`
	Sent                 *float64           `json:"sent_attempt_slot_hours"`
	OverCapacity         *float64           `json:"over_capacity_slot_hours"`
	Busy                 *float64           `json:"busy_slot_hours"`
	Held                 map[string]float64 `json:"held_slot_hours_by_reason"`
	Idle                 *float64           `json:"idle_slot_hours"`
	Name                 string             `json:"name"`
	From                 time.Time          `json:"from"`
	To                   time.Time          `json:"to"`
	Merged               int                `json:"merged"`
	StartToMergeHours    Quantiles          `json:"start_to_merge_hours"`
	ReviewsPerPR         map[string]int     `json:"reviews_per_pr"`
	ReviewsPerPRMean     *float64           `json:"reviews_per_pr_mean"`
	FirstPassRate        *float64           `json:"first_pass_rate"`
	RebaseRoundsMean     *float64           `json:"rebase_rounds_mean"`
	CIFixRoundsMean      *float64           `json:"ci_fix_rounds_mean"`
	Recuts               int                `json:"recuts"`
	Stopped              int                `json:"stopped"`
	Reverted             int                `json:"reverted"`
	ChangeFailureRate    *float64           `json:"change_failure_rate"`
	CoderTokens          TokenStats         `json:"coder_tokens"`
	ReviewerTokens       TokenStats         `json:"reviewer_tokens"`
	Truncated            bool               `json:"truncated"`
	// RoundCauses says why the window's PRs needed extra rounds (HOME-1519).
	RoundCauses *RoundCauses `json:"round_causes"`
}

// Quantiles are interpolated as PostgreSQL percentile_cont does.
type Quantiles struct {
	P50 *float64 `json:"p50"`
	P90 *float64 `json:"p90"`
}

// TokenStats are means per measured merged item. An item is measured when
// it has runs and every run has input, cached input and output totals.
type TokenStats struct {
	MeasuredItems   int      `json:"measured_items"`
	UnmeasuredItems int      `json:"unmeasured_items"`
	NoRunItems      int      `json:"no_run_items"`
	InputMean       *float64 `json:"input_mean"`
	CachedInputMean *float64 `json:"cached_input_mean"`
	OutputMean      *float64 `json:"output_mean"`
}

// OpenWork is the work in progress at capture time.
type CoderCounts struct {
	Running  int            `json:"running"`
	Runnable int            `json:"runnable"`
	Held     map[string]int `json:"held_by_reason"`
}

type OpenWork struct {
	*CoderCounts
	ByWait     map[string]int `json:"by_wait"`
	Count      int            `json:"count"`
	AtCapCount int            `json:"at_cap_count"`
	Oldest     []ItemRow      `json:"oldest"`
	AtCap      []ItemRow      `json:"at_cap"`
}

// Outliers rank the PRs merged in last_7d.
type Outliers struct {
	ByReviews []ItemRow `json:"by_reviews"`
	ByTokens  []ItemRow `json:"by_coder_tokens"`
	ByHours   []ItemRow `json:"by_hours"`
	// ByLate ranks by late, then missed, blockers (HOME-1519).
	ByLate []ItemRow `json:"by_late_blockers"`
}

// ItemRow names one work item by issue key and PR number, so the planner
// can read it on GitHub. Hours is start to merge, or the age of open work.
type ItemRow struct {
	Wait         string  `json:"wait,omitempty"`
	Issue        string  `json:"issue"`
	PR           int     `json:"pr,omitempty"`
	State        string  `json:"state,omitempty"`
	Hours        float64 `json:"hours"`
	ReviewRounds int     `json:"review_rounds"`
	RebaseRounds int     `json:"rebase_rounds"`
	CoderTokens  *int64  `json:"coder_tokens,omitempty"`
	Reverted     bool    `json:"reverted,omitempty"`
	// LateBlockers and MissedBlockers count the item's blocking findings an
	// earlier review of unchanged code missed (HOME-1519).
	LateBlockers   int `json:"late_blockers,omitempty"`
	MissedBlockers int `json:"missed_blockers,omitempty"`
}

// DeliveryMetricsQuery selects the project and the binding's round caps.
type DeliveryMetricsQuery struct {
	CoderPools      map[string]int
	Project         string
	Now             time.Time
	MaxReviewRounds int
	MaxRebaseRounds int
}

const (
	metricsWindow = 7 * 24 * time.Hour
	// metricsRows bounds each item list in the snapshot.
	metricsRows = 10
	// metricsScan bounds the rows one query reads.
	metricsScan = 2000
)

// MaxDeliveryMetricsBytes bounds the encoded snapshot.
const MaxDeliveryMetricsBytes = 12 << 10

var metricsDefinitions = map[string]string{
	"start_to_merge_hours": "connector work item creation (first coder claim) to PR merge",
	"reviews_per_pr":       "review_rounds + 1, keyed by that count, as the public storyboard charts it",
	"review_rounds":        "revision rounds the connector started after a blocking review or failed check; 0 is a first pass",
	"first_pass_rate":      "share of merged PRs with review_rounds 0",
	"change_failure_rate":  "share of merged PRs the connector found reverted on main within 168 h; the scan runs up to 168 h after merge",
	"stopped":              "work items now stopped whose last update is in the window",
	"coder_tokens":         "sum of non-reviewer run totals per merged item; cached input is part of input",
	"reviewer_tokens":      "sum of reviewer run totals per merged item",
	"coder_slots":          "Configured coder pools. Busy counts occupied slots up to configured capacity. Over-capacity hours count excess occupied slots. Both measure claim through release. Sent-attempt hours count occupied time covered by a sent attempt, including excess occupancy. Spare slots are attributed proportionally to waiting hold reasons, then idle. Null means unavailable, including windows before capacity and hold history.",
	"at_cap":               "open items in review at the review-round or rebase-round cap",
}

var metricsUnavailable = map[string]string{
	"issue_to_merge_hours": "the issue creation time is in itsaplan, not the connector store; start_to_merge_hours starts at the first coder claim",
}

type mergedItem struct {
	ItemRow
	prID            int64
	start, merged   time.Time
	ciFix, recuts   int
	coder, reviewer runUsage
}

type runUsage struct {
	runs, unmeasured   int
	in, cached, output int64
}

func (u runUsage) measured() bool { return u.runs > 0 && u.unmeasured == 0 }

// DeliveryMetrics reads the snapshot. It writes nothing.
func (s *Store) DeliveryMetrics(ctx context.Context, q DeliveryMetricsQuery) (*DeliveryMetrics, error) {
	now := q.Now.UTC().Truncate(time.Microsecond)
	split := now.Add(-metricsWindow)
	from := split.Add(-metricsWindow)
	m := &DeliveryMetrics{
		CapturedAt: now, Project: q.Project,
		Definitions: metricsDefinitions, Unavailable: metricsUnavailable,
	}
	var stoppedNow, stoppedPrior int
	err := s.DB.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE w.updated_at >= $2 AND w.updated_at < $3),
 count(*) FILTER (WHERE w.updated_at >= $1 AND w.updated_at < $2)
 FROM work_item w JOIN repo_binding b ON b.name = w.binding_name
 WHERE b.itsaplan_project = $4 AND w.state = 'stopped'`, from, split, now, q.Project).Scan(&stoppedNow, &stoppedPrior)
	if err != nil {
		return nil, fmt.Errorf("delivery metrics: stopped: %w", err)
	}
	current, currentTruncated, err := s.mergedItems(ctx, q.Project, split, now, metricsScan)
	if err != nil {
		return nil, err
	}
	prior, priorTruncated, err := s.mergedItems(ctx, q.Project, from, split, metricsScan-len(current))
	if err != nil {
		return nil, err
	}
	items := append(current, prior...)
	history, err := s.roundHistory(ctx, q.Project, from, now, items)
	if err != nil {
		return nil, err
	}
	var currentRounds, priorRounds []*prRounds
	for i := range items {
		if items[i].merged.Before(split) {
			priorRounds = append(priorRounds, history[items[i].prID])
		} else {
			currentRounds = append(currentRounds, history[items[i].prID])
		}
	}
	causes := []*RoundCauses{roundCauses(currentRounds), roundCauses(priorRounds)}
	current = items[:len(current)]
	prior = items[len(current):]
	m.Windows = []MetricsWindow{
		window("last_7d", split, now, current, stoppedNow),
		window("prior_7d", from, split, prior, stoppedPrior),
	}
	m.Windows[0].RoundCauses, m.Windows[1].RoundCauses = causes[0], causes[1]
	for i := range m.Windows {
		w := &m.Windows[i]
		err := s.DB.QueryRowContext(ctx, `SELECT
 (SELECT count(*)::float8 FROM factory_private.step_in
  WHERE project = $1 AND occurred_at >= $2 AND occurred_at < $3)
 / nullif(count(DISTINCT p.work_item_id), 0)
 FROM pull_request p JOIN work_item wi ON wi.id = p.work_item_id
 JOIN repo_binding b ON b.name = wi.binding_name
 WHERE b.itsaplan_project = $1 AND p.merged_at >= $2 AND p.merged_at < $3`,
			q.Project, w.From, w.To).Scan(&w.StepInsPerMergedItem)
		if err != nil {
			return nil, fmt.Errorf("delivery metrics: step-ins: %w", err)
		}
	}
	m.Windows[0].Truncated = currentTruncated
	m.Windows[1].Truncated = priorTruncated
	m.Outliers = outliers(current)
	m.Outliers.ByLate = lateOutliers(current)
	if m.Open, err = s.openWork(ctx, q, now); err != nil {
		return nil, err
	}
	if m.FixVerdicts, err = s.FixVerdicts(ctx, q.Project); err != nil {
		return nil, err
	}
	if m.Escapes, err = s.escapeMetrics(ctx, q.Project, now); err != nil {
		return nil, err
	}
	if err := s.coderSlots(ctx, q, m); err != nil {
		return nil, err
	}
	return m, nil
}

func (s *Store) mergedItems(ctx context.Context, project string, from, to time.Time, limit int) ([]mergedItem, bool, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT p.id, w.issue_key, p.number, w.created_at, p.merged_at,
 w.review_rounds, w.rebase_rounds, w.ci_fix_rounds, w.recuts, coalesce(o.reverted_at IS NOT NULL, false),
 c.runs, c.unmeasured, c.i, c.ci, c.o, r.runs, r.unmeasured, r.i, r.ci, r.o
 FROM work_item w
 JOIN repo_binding b ON b.name = w.binding_name
 JOIN pull_request p ON p.work_item_id = w.id
 LEFT JOIN delivery_outcome o ON o.node_id = p.node_id
 CROSS JOIN LATERAL (SELECT count(*) AS runs,
   count(*) FILTER (WHERE input_tokens IS NULL OR cached_input_tokens IS NULL OR output_tokens IS NULL) AS unmeasured,
   coalesce(sum(input_tokens), 0) AS i, coalesce(sum(cached_input_tokens), 0) AS ci, coalesce(sum(output_tokens), 0) AS o
   FROM run WHERE work_item_id = w.id AND origin <> 'reviewer') c
 CROSS JOIN LATERAL (SELECT count(*) AS runs,
   count(*) FILTER (WHERE input_tokens IS NULL OR cached_input_tokens IS NULL OR output_tokens IS NULL) AS unmeasured,
   coalesce(sum(input_tokens), 0) AS i, coalesce(sum(cached_input_tokens), 0) AS ci, coalesce(sum(output_tokens), 0) AS o
   FROM run WHERE work_item_id = w.id AND origin = 'reviewer') r
 WHERE b.itsaplan_project = $1 AND p.merged_at >= $2 AND p.merged_at < $3
 ORDER BY p.merged_at DESC, p.id DESC LIMIT $4`, project, from, to, limit+1)
	if err != nil {
		return nil, false, fmt.Errorf("delivery metrics: merged: %w", err)
	}
	defer rows.Close()
	var items []mergedItem
	for rows.Next() {
		if len(items) == limit {
			return items, true, nil
		}
		var it mergedItem
		if err := rows.Scan(&it.prID, &it.Issue, &it.PR, &it.start, &it.merged, &it.ReviewRounds, &it.RebaseRounds,
			&it.ciFix, &it.recuts, &it.Reverted,
			&it.coder.runs, &it.coder.unmeasured, &it.coder.in, &it.coder.cached, &it.coder.output,
			&it.reviewer.runs, &it.reviewer.unmeasured, &it.reviewer.in, &it.reviewer.cached, &it.reviewer.output); err != nil {
			return nil, false, err
		}
		it.Hours = round(it.merged.Sub(it.start).Hours(), 1)
		if it.coder.measured() {
			total := it.coder.in + it.coder.output
			it.CoderTokens = &total
		}
		items = append(items, it)
	}
	return items, false, rows.Err()
}

var waitClasses = []string{"stopped", "human_gate", "at_review_cap", "at_rebase_bound", "conflict", "idle_round", "ci_failing", "review_failing", "awaiting_review", "awaiting_ci", "in_queue", "running", "no_pr"}

func waitCounts() map[string]int {
	counts := make(map[string]int, len(waitClasses))
	for _, wait := range waitClasses {
		counts[wait] = 0
	}
	return counts
}

const classifiedWork = `SELECT w.id, w.issue_key, coalesce(p.number,0) AS pr, w.state, w.created_at, w.review_rounds, w.rebase_rounds,
 w.state = 'review' AND (w.review_rounds + w.idle_unused_rounds >= $2 + w.granted_rounds OR (coalesce(p.mergeable,'')='CONFLICTING' AND w.rebase_rounds >= $3)) AS capped,
 CASE
 WHEN w.state = 'stopped' THEN 'stopped'
 WHEN p.held_since IS NOT NULL OR p.review_wait='human_gate' OR (p.review_wait IS NULL AND v.conclusion='failure' AND strpos(v.summary,'<!-- factory-review:human-gate-only -->') > 0) THEN 'human_gate'
 WHEN w.state='review' AND w.review_rounds + w.idle_unused_rounds >= $2 + w.granted_rounds THEN 'at_review_cap'
 WHEN w.state='review' AND p.mergeable='CONFLICTING' AND w.rebase_rounds >= $3 THEN 'at_rebase_bound'
 WHEN w.state <> 'active' AND p.mergeable='CONFLICTING' THEN 'conflict'
 WHEN w.state='review' AND p.polled_wait='idle_round' AND latest.state='closed' AND latest.round_head_sha=p.head_sha THEN 'idle_round'
 WHEN w.state IN ('review','blocked','merging') AND p.state='open' AND p.ci_failing THEN 'ci_failing'
 WHEN w.state IN ('review','blocked','merging') AND p.state='open' AND (p.review_wait='review_failing' OR (p.review_wait IS NULL AND v.conclusion='failure')) THEN 'review_failing'
 WHEN w.state IN ('review','blocked','merging') AND p.state='open' AND p.review_wait='awaiting_review' THEN 'awaiting_review'
 WHEN w.state IN ('review','blocked') AND p.state='open' AND coalesce(p.merge_queue_state,'') IN ('','dequeued','ejected') AND ((p.review_wait IS NULL AND v.conclusion IS NULL) OR p.polled_wait='awaiting_review') THEN 'awaiting_review'
 WHEN w.state IN ('review','blocked') AND p.state='open' AND coalesce(p.merge_queue_state,'') IN ('','dequeued','ejected') THEN 'awaiting_ci'
 WHEN w.state='merging' OR coalesce(p.merge_queue_state,'') NOT IN ('','dequeued','ejected','merged') THEN 'in_queue'
 WHEN (w.state='active' AND p.id IS NOT NULL) OR EXISTS (SELECT 1 FROM run r WHERE r.work_item_id=w.id AND r.state='dispatched') THEN 'running'
 ELSE 'no_pr' END AS wait
 FROM work_item w JOIN repo_binding b ON b.name=w.binding_name
 LEFT JOIN pull_request p ON p.work_item_id=w.id
 LEFT JOIN review_verdict v ON v.pull_request_id=p.id AND v.number=p.number AND v.head_sha=p.head_sha
 LEFT JOIN LATERAL (SELECT state,round_head_sha FROM run WHERE work_item_id=w.id AND origin='connector'
 AND trigger IN ('review','rebase','split') ORDER BY created_at DESC,id ASC LIMIT 1) latest ON true
 WHERE w.state IN ('active','review','merging','blocked','stopped') AND `

func (s *Store) BindingWaitCounts(ctx context.Context, binding string, q DeliveryMetricsQuery) (map[string]int, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT wait,count(*) FROM (`+classifiedWork+`b.name=$1) items GROUP BY wait`, binding, q.MaxReviewRounds, q.MaxRebaseRounds)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := waitCounts()
	for rows.Next() {
		var wait string
		var n int
		if err := rows.Scan(&wait, &n); err != nil {
			return nil, err
		}
		counts[wait] = n
	}
	return counts, rows.Err()
}

func (s *Store) openWork(ctx context.Context, q DeliveryMetricsQuery, now time.Time) (OpenWork, error) {
	o := OpenWork{ByWait: waitCounts()}
	rows, err := s.DB.QueryContext(ctx, `WITH items AS (`+classifiedWork+`b.itsaplan_project=$1),
 ranked AS (SELECT *, count(*) OVER (PARTITION BY wait) AS n,
 row_number() OVER (PARTITION BY wait ORDER BY created_at,id) AS class_rank,
 row_number() OVER (PARTITION BY capped ORDER BY created_at,id) AS cap_rank,
 count(*) OVER (PARTITION BY capped) AS cap_total,
 row_number() OVER (ORDER BY created_at,id) AS age_rank FROM items)
 SELECT issue_key,pr,state,created_at,review_rounds,rebase_rounds,capped,wait,n,cap_total,age_rank
 FROM ranked WHERE age_rank <= $4 OR (capped AND cap_rank <= $4) OR class_rank=1 ORDER BY age_rank`,
		q.Project, q.MaxReviewRounds, q.MaxRebaseRounds, metricsRows)
	if err != nil {
		return o, fmt.Errorf("delivery metrics: open: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r ItemRow
		var created time.Time
		var capped bool
		var n, capTotal, ageRank int
		if err := rows.Scan(&r.Issue, &r.PR, &r.State, &created, &r.ReviewRounds, &r.RebaseRounds, &capped, &r.Wait, &n, &capTotal, &ageRank); err != nil {
			return o, err
		}
		r.Hours = round(now.Sub(created).Hours(), 1)
		o.ByWait[r.Wait] = n
		if ageRank <= metricsRows {
			o.Oldest = append(o.Oldest, r)
		}
		if capped {
			o.AtCapCount = capTotal
			if len(o.AtCap) < metricsRows {
				o.AtCap = append(o.AtCap, r)
			}
		}
	}
	for _, n := range o.ByWait {
		o.Count += n
	}
	return o, rows.Err()
}

func window(name string, from, to time.Time, items []mergedItem, stopped int) MetricsWindow {
	w := MetricsWindow{Name: name, From: from, To: to, Merged: len(items), Stopped: stopped, ReviewsPerPR: map[string]int{}}
	if len(items) == 0 {
		return w
	}
	hours := make([]float64, 0, len(items))
	var reviews, rebase, ciFix, first int
	for _, it := range items {
		hours = append(hours, it.merged.Sub(it.start).Hours())
		w.ReviewsPerPR[strconv.Itoa(it.ReviewRounds+1)]++
		reviews += it.ReviewRounds + 1
		rebase += it.RebaseRounds
		ciFix += it.ciFix
		w.Recuts += it.recuts
		if it.ReviewRounds == 0 {
			first++
		}
		if it.Reverted {
			w.Reverted++
		}
	}
	n := float64(len(items))
	w.StartToMergeHours = Quantiles{P50: ptr(round(percentile(hours, 0.5), 1)), P90: ptr(round(percentile(hours, 0.9), 1))}
	w.ReviewsPerPRMean = ptr(round(float64(reviews)/n, 2))
	w.FirstPassRate = ptr(round(float64(first)/n, 3))
	w.RebaseRoundsMean = ptr(round(float64(rebase)/n, 2))
	w.CIFixRoundsMean = ptr(round(float64(ciFix)/n, 2))
	w.ChangeFailureRate = ptr(round(float64(w.Reverted)/n, 3))
	w.CoderTokens = tokenStats(items, func(it mergedItem) runUsage { return it.coder })
	w.ReviewerTokens = tokenStats(items, func(it mergedItem) runUsage { return it.reviewer })
	return w
}

func tokenStats(items []mergedItem, pick func(mergedItem) runUsage) TokenStats {
	var t TokenStats
	var in, cached, out int64
	for _, it := range items {
		u := pick(it)
		switch {
		case u.runs == 0:
			t.NoRunItems++
		case u.unmeasured > 0:
			t.UnmeasuredItems++
		default:
			t.MeasuredItems++
			in += u.in
			cached += u.cached
			out += u.output
		}
	}
	if t.MeasuredItems > 0 {
		n := float64(t.MeasuredItems)
		t.InputMean = ptr(math.Round(float64(in) / n))
		t.CachedInputMean = ptr(math.Round(float64(cached) / n))
		t.OutputMean = ptr(math.Round(float64(out) / n))
	}
	return t
}

func outliers(items []mergedItem) Outliers {
	top := func(less func(a, b mergedItem) bool, keep func(mergedItem) bool) []ItemRow {
		sorted := make([]mergedItem, 0, len(items))
		for _, it := range items {
			if keep(it) {
				sorted = append(sorted, it)
			}
		}
		sort.SliceStable(sorted, func(i, j int) bool {
			if less(sorted[i], sorted[j]) != less(sorted[j], sorted[i]) {
				return less(sorted[i], sorted[j])
			}
			return sorted[i].Issue < sorted[j].Issue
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
	all := func(mergedItem) bool { return true }
	return Outliers{
		ByReviews: top(func(a, b mergedItem) bool {
			if a.ReviewRounds != b.ReviewRounds {
				return a.ReviewRounds > b.ReviewRounds
			}
			return a.RebaseRounds > b.RebaseRounds
		}, func(it mergedItem) bool { return it.ReviewRounds+it.RebaseRounds > 0 }),
		ByTokens: top(func(a, b mergedItem) bool { return *a.CoderTokens > *b.CoderTokens },
			func(it mergedItem) bool { return it.CoderTokens != nil }),
		ByHours: top(func(a, b mergedItem) bool { return a.Hours > b.Hours }, all),
	}
}

// Encode returns the snapshot as JSON of at most max bytes. It drops the
// last row of every item list until the snapshot fits, and fails if the
// aggregates alone do not fit.
func (m *DeliveryMetrics) Encode(max int) ([]byte, error) {
	c := *m
	o := c.Outliers
	open := c.Open
	lists := []*[]ItemRow{&o.ByReviews, &o.ByTokens, &o.ByHours, &o.ByLate, &open.Oldest, &open.AtCap}
	fixes := c.FixVerdicts
	var esc EscapeMetrics
	if c.Escapes != nil {
		esc = *c.Escapes
		c.Escapes = &esc
	}
	for {
		c.Outliers, c.Open, c.FixVerdicts = o, open, fixes
		raw, err := json.Marshal(c)
		if err != nil {
			return nil, err
		}
		if len(raw) <= max {
			return raw, nil
		}
		shrunk := false
		for _, l := range lists {
			if len(*l) > 0 {
				*l = (*l)[:len(*l)-1]
				shrunk = true
			}
		}
		// Open fixes sort first, so the oldest decided verdict goes first.
		if len(fixes) > 0 {
			fixes = fixes[:len(fixes)-1]
			shrunk = true
		}
		if len(esc.ToJudge) > 0 {
			esc.ToJudge = esc.ToJudge[:len(esc.ToJudge)-1]
			shrunk = true
		}
		if !shrunk {
			return nil, fmt.Errorf("delivery metrics: %d bytes without item rows, limit %d", len(raw), max)
		}
	}
}

// percentile interpolates linearly between the closest ranks.
func percentile(values []float64, p float64) float64 {
	v := append([]float64(nil), values...)
	sort.Float64s(v)
	pos := p * float64(len(v)-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	return v[lo] + (v[hi]-v[lo])*(pos-float64(lo))
}

func round(v float64, places int) float64 {
	scale := math.Pow(10, float64(places))
	return math.Round(v*scale) / scale
}

func ptr(v float64) *float64 { return &v }

func holdCategory(reason string) string {
	for _, term := range []string{"countable Done when list", "completed blockers", "triage rank", "start date", "issue brief", "workflow state", "repository binding", "dependency evidence", "changed issue dependencies", "API failure", "admission"} {
		if strings.Contains(reason, term) {
			return term
		}
	}
	return "other"
}

func (s *Store) coderSlots(ctx context.Context, q DeliveryMetricsQuery, m *DeliveryMetrics) error {
	if q.CoderPools == nil {
		return nil
	}
	m.Open.CoderCounts = &CoderCounts{Held: map[string]int{}}
	for agent := range q.CoderPools {
		running, runnable, _, err := s.DispatchCounts(ctx, agent)
		if err != nil {
			return err
		}
		m.Open.Running += running
		m.Open.Runnable += runnable
		rows, err := s.DB.QueryContext(ctx, `SELECT hold_reason,count(*) FROM run WHERE agent_key=$1 AND state IN ('claimed','waiting') AND hold_reason<>'' GROUP BY hold_reason`, agent)
		if err != nil {
			return err
		}
		for rows.Next() {
			var reason string
			var n int
			if err := rows.Scan(&reason, &n); err != nil {
				rows.Close()
				return err
			}
			m.Open.Held[holdCategory(reason)] += n
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	for i := range m.Windows {
		w := &m.Windows[i]
		rows, err := s.DB.QueryContext(ctx, `WITH periods AS (
 SELECT pools,effective_at,lead(effective_at,1,$2) OVER (ORDER BY effective_at) AS until
 FROM factory_private.coder_pool_history WHERE effective_at < $2
 ) SELECT greatest(effective_at,$1),until,pools FROM periods
 WHERE until > $1 AND $1 >= (SELECT applied_at FROM schema_migrations WHERE version='HOME-1230_admission_history')
 ORDER BY effective_at`, w.From, w.To)
		if err != nil {
			return err
		}
		type period struct {
			from, to time.Time
			pools    map[string]int
		}
		covered := true
		var periods []period
		for rows.Next() {
			var p period
			var raw []byte
			if err := rows.Scan(&p.from, &p.to, &raw); err != nil {
				rows.Close()
				return err
			}
			if raw == nil {
				covered = false
				continue
			}
			if err := json.Unmarshal(raw, &p.pools); err != nil {
				rows.Close()
				return err
			}
			periods = append(periods, p)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if !covered || len(periods) == 0 || !periods[0].from.Equal(w.From) {
			continue
		}
		w.Sent, w.Busy, w.OverCapacity, w.Idle, w.Held = ptr(0), ptr(0), ptr(0), ptr(0), map[string]float64{}
		for _, p := range periods {
			for agent, capacity := range p.pools {
				if err := s.slotWindow(ctx, agent, capacity, w, p.from, p.to); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// Sweep half-open occupancy and hold intervals per pool.
func (s *Store) slotWindow(ctx context.Context, agent string, capacity int, w *MetricsWindow, from, to time.Time) error {
	rows, err := s.DB.QueryContext(ctx, `WITH intervals AS (
 SELECT 'occupied' AS kind, '' AS reason,tstzrange(greatest(started_at,$2),least(coalesce(ended_at,$3),$3),'[)') AS span
 FROM factory_private.coder_slot_interval WHERE agent_key=$1 AND started_at<$3 AND coalesce(ended_at,$3)>$2
 UNION ALL
 SELECT 'sent','', unnest(range_agg(tstzrange(
   greatest(slot.started_at,a.first_sent_at,$2),
   least(slot.ended_at,a.finished_at,$3),'[)'))) AS span
 FROM factory_private.coder_slot_interval slot
 JOIN delivery_attempt a ON a.run_id=slot.run_id
 WHERE slot.agent_key=$1 AND a.first_sent_at IS NOT NULL
 AND greatest(slot.started_at,a.first_sent_at,$2) < least(slot.ended_at,a.finished_at,$3)
 GROUP BY slot.run_id
 UNION ALL
 SELECT 'held',reason,tstzrange(greatest(started_at,$2),least(coalesce(ended_at,$3),$3),'[)')
 FROM factory_private.admission_hold_interval WHERE agent_key=$1 AND started_at<$3 AND coalesce(ended_at,$3)>$2
 ), events AS (SELECT lower(span) AS at,kind,reason,1 AS delta FROM intervals WHERE NOT isempty(span)
 UNION ALL SELECT upper(span),kind,reason,-1 FROM intervals WHERE NOT isempty(span)
 UNION ALL SELECT $3,'occupied','',0)
 SELECT at,kind,reason,sum(delta) FROM events GROUP BY at,kind,reason ORDER BY at`, agent, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	prev := from
	busy, sent, held := 0, 0, 0
	reasons := map[string]int{}
	for rows.Next() {
		var at time.Time
		var kind, reason string
		var delta int
		if err := rows.Scan(&at, &kind, &reason, &delta); err != nil {
			return err
		}
		hours := at.Sub(prev).Hours()
		*w.Sent += hours * float64(sent)
		*w.Busy += hours * float64(min(capacity, busy))
		*w.OverCapacity += hours * float64(max(0, busy-capacity))
		if w.Idle != nil && hours > 0 {
			spare := max(0, capacity-busy)
			*w.Idle += hours * float64(max(0, spare-held))
			for key, n := range reasons {
				if n > 0 {
					w.Held[key] += hours * float64(min(spare, held)) * float64(n) / float64(held)
				}
			}
		}
		switch kind {
		case "occupied":
			busy += delta
		case "sent":
			sent += delta
		case "held":
			held += delta
			reasons[holdCategory(reason)] += delta
		}
		prev = at
	}
	return rows.Err()
}
