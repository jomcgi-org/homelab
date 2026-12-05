package store

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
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
	Name              string         `json:"name"`
	From              time.Time      `json:"from"`
	To                time.Time      `json:"to"`
	Merged            int            `json:"merged"`
	StartToMergeHours Quantiles      `json:"start_to_merge_hours"`
	ReviewsPerPR      map[string]int `json:"reviews_per_pr"`
	ReviewsPerPRMean  *float64       `json:"reviews_per_pr_mean"`
	FirstPassRate     *float64       `json:"first_pass_rate"`
	RebaseRoundsMean  *float64       `json:"rebase_rounds_mean"`
	CIFixRoundsMean   *float64       `json:"ci_fix_rounds_mean"`
	Recuts            int            `json:"recuts"`
	Stopped           int            `json:"stopped"`
	Reverted          int            `json:"reverted"`
	ChangeFailureRate *float64       `json:"change_failure_rate"`
	CoderTokens       TokenStats     `json:"coder_tokens"`
	ReviewerTokens    TokenStats     `json:"reviewer_tokens"`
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
type OpenWork struct {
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
	now := q.Now.UTC()
	split := now.Add(-metricsWindow)
	from := split.Add(-metricsWindow)
	m := &DeliveryMetrics{
		CapturedAt: now, Project: q.Project,
		Definitions: metricsDefinitions, Unavailable: metricsUnavailable,
	}
	items, err := s.mergedItems(ctx, q.Project, from, now)
	if err != nil {
		return nil, err
	}
	var stoppedNow, stoppedPrior int
	err = s.DB.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE w.updated_at >= $2 AND w.updated_at < $3),
 count(*) FILTER (WHERE w.updated_at >= $1 AND w.updated_at < $2)
 FROM work_item w JOIN repo_binding b ON b.name = w.binding_name
 WHERE b.itsaplan_project = $4 AND w.state = 'stopped'`, from, split, now, q.Project).Scan(&stoppedNow, &stoppedPrior)
	if err != nil {
		return nil, fmt.Errorf("delivery metrics: stopped: %w", err)
	}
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
	var current, prior []mergedItem
	for _, it := range items {
		if it.merged.Before(split) {
			prior = append(prior, it)
		} else {
			current = append(current, it)
		}
	}
	m.Windows = []MetricsWindow{
		window("last_7d", split, now, current, stoppedNow),
		window("prior_7d", from, split, prior, stoppedPrior),
	}
	m.Windows[0].RoundCauses, m.Windows[1].RoundCauses = causes[0], causes[1]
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
	return m, nil
}

func (s *Store) mergedItems(ctx context.Context, project string, from, to time.Time) ([]mergedItem, error) {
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
 ORDER BY p.merged_at DESC LIMIT $4`, project, from, to, metricsScan)
	if err != nil {
		return nil, fmt.Errorf("delivery metrics: merged: %w", err)
	}
	defer rows.Close()
	var items []mergedItem
	for rows.Next() {
		var it mergedItem
		if err := rows.Scan(&it.prID, &it.Issue, &it.PR, &it.start, &it.merged, &it.ReviewRounds, &it.RebaseRounds,
			&it.ciFix, &it.recuts, &it.Reverted,
			&it.coder.runs, &it.coder.unmeasured, &it.coder.in, &it.coder.cached, &it.coder.output,
			&it.reviewer.runs, &it.reviewer.unmeasured, &it.reviewer.in, &it.reviewer.cached, &it.reviewer.output); err != nil {
			return nil, err
		}
		it.Hours = round(it.merged.Sub(it.start).Hours(), 1)
		if it.coder.measured() {
			total := it.coder.in + it.coder.output
			it.CoderTokens = &total
		}
		items = append(items, it)
	}
	return items, rows.Err()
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
 w.state = 'review' AND (w.review_rounds + w.idle_unused_rounds >= $2 + w.granted_rounds OR w.rebase_rounds >= $3) AS capped,
 CASE
 WHEN w.state = 'stopped' THEN 'stopped'
 WHEN p.held_since IS NOT NULL OR p.review_wait='human_gate' OR (p.review_wait IS NULL AND v.conclusion='failure' AND strpos(v.summary,'<!-- factory-review:human-gate-only -->') > 0) THEN 'human_gate'
 WHEN w.state='review' AND w.review_rounds + w.idle_unused_rounds >= $2 + w.granted_rounds THEN 'at_review_cap'
 WHEN w.state='review' AND w.rebase_rounds >= $3 THEN 'at_rebase_bound'
 WHEN w.state <> 'active' AND p.mergeable='CONFLICTING' THEN 'conflict'
 WHEN w.state='review' AND p.polled_wait='idle_round' AND latest.state='closed' AND latest.round_head_sha=p.head_sha THEN 'idle_round'
 WHEN w.state IN ('review','blocked') AND p.state='open' AND p.ci_failing THEN 'ci_failing'
 WHEN w.state IN ('review','blocked') AND p.state='open' AND (p.review_wait='review_failing' OR (p.review_wait IS NULL AND v.conclusion='failure')) THEN 'review_failing'
 WHEN w.state IN ('review','blocked') AND p.state='open' AND coalesce(p.merge_queue_state,'') IN ('','dequeued','ejected') AND (p.review_wait='awaiting_review' OR (p.review_wait IS NULL AND v.conclusion IS NULL) OR p.polled_wait='awaiting_review') THEN 'awaiting_review'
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
