package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"
)

// ReliabilityEvidence is a bounded, read-only snapshot of the week's
// reliability signals for the reliability-evidence planner input (HOME-1459).
// The agent reads it as quoted data. Every string in it is an issue key, a
// timestamp, a fixed class name or a name that matches a fixed pattern. No
// description, comment, alert label or stop reason reaches it. Two names
// come from outside: an alert name, and the spec and invariant name in the
// title of a model check issue (ModelCheckTitle).
type ReliabilityEvidence struct {
	CapturedAt  time.Time         `json:"captured_at"`
	Project     string            `json:"project"`
	WindowDays  int               `json:"window_days"`
	Definitions map[string]string `json:"definitions"`
	Unavailable map[string]string `json:"unavailable"`

	Alerts           AlertEvidence       `json:"alerts"`
	Failed           FailedDeliveries    `json:"failed_deliveries"`
	Stuck            StuckDeliveries     `json:"stuck_deliveries"`
	Stalled          StalledEvidence     `json:"stalled_deliveries"`
	ModelChecks      ModelCheckEvidence  `json:"model_check_failures"`
	Reports          []ReliabilityReport `json:"reports"`
	Conform          string              `json:"conform"`
	STPALogicHazards string              `json:"stpa_logic_hazards"`
}

// ReliabilityReport is a candidate for Fable to verify against the checkout.
// The board carries observations, never a verdict or a proof selection.
type ReliabilityReport struct {
	Kind        string `json:"kind"`
	Source      string `json:"source"`
	Scope       string `json:"scope"`
	Observation string `json:"observation"`
	Verdict     string `json:"candidate_verdict"`
	Reason      string `json:"reason"`
	Proof       string `json:"proof_kind,omitempty"`
}

var reportAtom = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./-]{0,79}$`)

func reliabilityReport(key, title string) (ReliabilityReport, bool) {
	parts := strings.SplitN(title, ":", 6)
	if !evidenceIssueKey.MatchString(key) || len(parts) < 3 || len(parts) > 5 {
		return ReliabilityReport{}, false
	}
	for _, part := range parts[1:] {
		if !reportAtom.MatchString(part) {
			return ReliabilityReport{}, false
		}
	}
	r := ReliabilityReport{Kind: parts[0], Source: key, Scope: parts[1], Observation: parts[2]}
	switch parts[0] {
	case "incident":
		if len(parts) != 3 {
			return ReliabilityReport{}, false
		}
		r.Verdict = "MODEL_ONLY"
		r.Reason = "Check whether an operational proof covers the reported failure."
		r.Proof = "alert with a promtool test"
		if strings.HasSuffix(r.Scope, "/Chart.yaml") {
			r.Proof = "chart render test"
		}
	case "conform":
		if len(parts) != 5 || parts[2] == parts[3] {
			return ReliabilityReport{}, false
		}
		// Compare the observed and modeled outcomes to the recorded protocol outcome.
		r.Reason = fmt.Sprintf("Observed %s, model predicts %s, protocol requires %s.", parts[2], parts[3], parts[4])
		if parts[2] == parts[4] {
			r.Verdict = "FALSE_POSITIVE_OR_INTENT"
		} else {
			r.Verdict = "CONFIRMED_BUG"
		}
	default:
		return ReliabilityReport{}, false
	}
	return r, true
}

// AlertEvidence lists the alerts that fired long enough to get a ticket
// (alert_ticket, HOME-1171) and fired in the window, newest first.
type AlertEvidence struct {
	Count int        `json:"count"`
	Rows  []AlertRow `json:"rows"`
}

// AlertRow is one alert name. Series counts its label sets.
type AlertRow struct {
	Alert      string    `json:"alert"`
	Series     int       `json:"series"`
	Firing     int       `json:"firing"`
	Issues     []string  `json:"issues"`
	FirstSeen  time.Time `json:"first_seen"`
	LastFiring time.Time `json:"last_firing"`
}

// FailedDeliveries holds the work items stopped in the window and the
// failed delivery attempts by the connector's error class.
type FailedDeliveries struct {
	StoppedCount   int            `json:"stopped_count"`
	Stopped        []StoppedRow   `json:"stopped"`
	FailedAttempts map[string]int `json:"failed_attempts_by_class"`
}

// StoppedRow is one stopped work item. Reason and By are fixed classes.
type StoppedRow struct {
	Issue        string  `json:"issue"`
	PR           int     `json:"pr,omitempty"`
	Reason       string  `json:"reason_class"`
	By           string  `json:"stopped_by_class"`
	HoursAgo     float64 `json:"hours_ago"`
	ReviewRounds int     `json:"review_rounds"`
	RebaseRounds int     `json:"rebase_rounds"`
}

// StuckDeliveries holds open work older than StuckAfterHours, oldest first,
// and the count of open recovery holds.
type StuckDeliveries struct {
	StuckAfterHours int        `json:"stuck_after_hours"`
	Count           int        `json:"count"`
	Rows            []StuckRow `json:"rows"`
	RecoveryHolds   int        `json:"open_recovery_holds"`
}

// StuckRow is one open work item.
type StuckRow struct {
	Issue        string  `json:"issue"`
	PR           int     `json:"pr,omitempty"`
	State        string  `json:"state"`
	Hours        float64 `json:"hours"`
	ReviewRounds int     `json:"review_rounds"`
	RebaseRounds int     `json:"rebase_rounds"`
	AtCap        bool    `json:"at_cap,omitempty"`
}

// StalledEvidence holds the work items stalled now under their round caps
// (StalledDeliveries): an idle round or refused sends for more than
// StalledAfterHours.
type StalledEvidence struct {
	StalledAfterHours int               `json:"stalled_after_hours"`
	Count             int               `json:"count"`
	Rows              []StalledDelivery `json:"rows"`
}

// ModelCheckEvidence lists the open issues that the scheduled TLA+ check of
// main files (HOME-1382): the title is "invariant:<spec>:<name>" or
// "incomplete:<spec>". Status is "listed", "none" when the index has open
// issues and none of them is such a failure, or "unavailable" when the
// index is empty.
type ModelCheckEvidence struct {
	Status           string          `json:"status"`
	Count            int             `json:"count"`
	Rows             []ModelCheckRow `json:"rows"`
	IndexRefreshedAt *time.Time      `json:"index_refreshed_at"`
}

// ModelCheckRow is one open failure. Subject is the spec, and the invariant
// name after the last colon, or "unparseable". It is the one value an
// issue author sets: at most 120 characters of path and identifier
// characters, in the shape the scheduled check files.
type ModelCheckRow struct {
	Issue   string `json:"issue"`
	Kind    string `json:"kind"`
	Subject string `json:"subject"`
}

// ReliabilityEvidenceQuery selects the project and the binding's round caps.
type ReliabilityEvidenceQuery struct {
	Project         string
	Now             time.Time
	MaxReviewRounds int
	MaxRebaseRounds int
}

const (
	// MaxReliabilityEvidenceBytes bounds the encoded snapshot, as
	// MaxDeliveryMetricsBytes does.
	MaxReliabilityEvidenceBytes = 12 << 10
	evidenceWindow              = 7 * 24 * time.Hour
	// evidenceRows bounds each list, and evidenceIssues one alert's issues.
	evidenceRows   = 20
	evidenceIssues = 3
	stuckAfter     = 24 * time.Hour
	// ValueUnavailable marks an input with no source.
	ValueUnavailable = "unavailable"
	// maxModelSubject bounds a model check subject.
	maxModelSubject = 120
	// subjectUnparseable replaces a title, alert or key outside its pattern.
	subjectUnparseable = "unparseable"
)

var evidenceDefinitions = map[string]string{
	"alerts":                   "alert names with a ticket whose alert fired in the window; series is the count of label sets, firing the count still firing",
	"stopped":                  "work items now stopped whose last update is in the window; reason_class and stopped_by_class are fixed classes of the connector's stop reason",
	"failed_attempts_by_class": "delivery attempts that failed in the window, by the connector's error class",
	"stuck_deliveries":         "open work items older than stuck_after_hours, oldest first; at_cap is the review-round or rebase-round cap",
	"stalled_deliveries":       "work items stalled now under their round caps for more than stalled_after_hours, longest first; reason idle_round is a revision round that closed with no new commit on the PR, refused_sends a run whose kagent sends were all refused",
	"model_check_failures":     "open issues the scheduled TLA+ check of main filed; kind invariant has subject <spec>:<invariant>, kind incomplete has subject <spec>",
}

var evidenceUnavailable = map[string]string{
	"conform":            "no classified conform report in the sampled open issues",
	"stpa_logic_hazards": "logic fragments are read from the checkout by Fable",
}

var (
	alertNameShape   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,99}$`)
	evidenceIssueKey = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+$`)
	// The scheduled check files "invariant:<spec>:<Name>" and
	// "incomplete:<spec>". The spec is a runfiles path or a Bazel label,
	// and the name a TLA+ identifier.
	modelSpecShape = `(//)?[A-Za-z0-9_.-]{1,40}(/[A-Za-z0-9_.-]{1,40}){0,9}(:[A-Za-z0-9_.-]{1,40})?`
	modelSubject   = map[string]*regexp.Regexp{
		"invariant":  regexp.MustCompile(`^` + modelSpecShape + `:[A-Za-z][A-Za-z0-9_]{0,39}$`),
		"incomplete": regexp.MustCompile(`^` + modelSpecShape + `$`),
	}
)

// ModelCheckTitle splits the title of a scheduled TLA+ check issue. ok is
// false for any other title. A subject outside the spec and invariant
// pattern becomes "unparseable", so no free title text is returned.
func ModelCheckTitle(title string) (kind, subject string, ok bool) {
	for _, k := range []string{"invariant", "incomplete"} {
		if rest, found := strings.CutPrefix(title, k+":"); found {
			if len(rest) > maxModelSubject || !modelSubject[k].MatchString(rest) {
				rest = subjectUnparseable
			}
			return k, rest, true
		}
	}
	return "", "", false
}

// stopClass reduces the connector's stop reason, which can quote a PR or an
// error, to a fixed class.
func stopClass(reason string) string {
	for _, c := range []struct{ needle, class string }{
		{"without a pull request", "no_pull_request"},
		{"review-round cap", "review_cap"},
		{"human-owned", "human_owned"},
		{"human owns", "human_owned"},
		{"was closed", "pr_closed"},
		{"operator", "operator"},
	} {
		if strings.Contains(reason, c.needle) {
			return c.class
		}
	}
	return "other"
}

func stoppedByClass(by string) string {
	switch {
	case by == "connector":
		return "connector"
	case strings.HasPrefix(by, "operator"):
		return "operator"
	}
	return "other"
}

// ReliabilityEvidence reads the snapshot. It writes nothing.
func (s *Store) ReliabilityEvidence(ctx context.Context, q ReliabilityEvidenceQuery) (*ReliabilityEvidence, error) {
	now := q.Now.UTC()
	from := now.Add(-evidenceWindow)
	e := &ReliabilityEvidence{
		CapturedAt: now, Project: q.Project, WindowDays: int(evidenceWindow / (24 * time.Hour)),
		Definitions: evidenceDefinitions,
		Conform:     ValueUnavailable, STPALogicHazards: ValueUnavailable,
	}
	var err error
	if e.Alerts, err = s.alertEvidence(ctx, from); err != nil {
		return nil, fmt.Errorf("reliability evidence: alerts: %w", err)
	}
	if e.Failed, err = s.failedDeliveries(ctx, q.Project, from, now); err != nil {
		return nil, fmt.Errorf("reliability evidence: failed: %w", err)
	}
	if e.Stuck, err = s.stuckDeliveries(ctx, q, now); err != nil {
		return nil, fmt.Errorf("reliability evidence: stuck: %w", err)
	}
	e.Stalled = StalledEvidence{StalledAfterHours: int(StalledAfter / time.Hour)}
	if e.Stalled.Rows, e.Stalled.Count, err = s.StalledDeliveries(ctx, StalledDeliveryQuery{
		Project: q.Project, Now: now, MaxReviewRounds: q.MaxReviewRounds, MaxRebaseRounds: q.MaxRebaseRounds, Limit: evidenceRows,
	}); err != nil {
		return nil, fmt.Errorf("reliability evidence: stalled: %w", err)
	}
	for i := range e.Stalled.Rows {
		if !evidenceIssueKey.MatchString(e.Stalled.Rows[i].Issue) {
			e.Stalled.Rows[i].Issue = subjectUnparseable
		}
	}
	if e.ModelChecks, err = s.modelCheckEvidence(ctx); err != nil {
		return nil, fmt.Errorf("reliability evidence: model checks: %w", err)
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT issue_key, title FROM triage_index
 WHERE status NOT IN ('Canceled','Archived Backlog') AND starts_with(issue_key, $1) AND (starts_with(title, 'incident:') OR starts_with(title, 'conform:'))
 ORDER BY issue_id DESC LIMIT $2`, q.Project+"-", evidenceRows)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	e.Reports = []ReliabilityReport{}
	e.Unavailable = map[string]string{}
	for k, v := range evidenceUnavailable {
		e.Unavailable[k] = v
	}
	for rows.Next() {
		var key, title string
		if err := rows.Scan(&key, &title); err != nil {
			return nil, err
		}
		if report, ok := reliabilityReport(key, title); ok {
			e.Reports = append(e.Reports, report)
			if report.Kind == "conform" {
				e.Conform = "reported"
				delete(e.Unavailable, "conform")
			}
		}
	}
	return e, rows.Err()
}

func (s *Store) alertEvidence(ctx context.Context, from time.Time) (AlertEvidence, error) {
	a := AlertEvidence{Rows: []AlertRow{}}
	rows, err := s.DB.QueryContext(ctx, `SELECT alertname, count(*), count(*) FILTER (WHERE state = 'firing'),
 min(created_at), max(last_firing_at),
 coalesce(array_agg(DISTINCT issue_key) FILTER (WHERE issue_key IS NOT NULL), '{}'), count(*) OVER ()
 FROM alert_ticket WHERE last_firing_at >= $1
 GROUP BY alertname ORDER BY max(last_firing_at) DESC, alertname LIMIT $2`, from, evidenceRows)
	if err != nil {
		return a, err
	}
	defer rows.Close()
	for rows.Next() {
		var r AlertRow
		var issues []string
		if err := rows.Scan(&r.Alert, &r.Series, &r.Firing, &r.FirstSeen, &r.LastFiring, pq.Array(&issues), &a.Count); err != nil {
			return a, err
		}
		// Prometheus sets the name; keep only a metric-style name.
		if !alertNameShape.MatchString(r.Alert) {
			r.Alert = subjectUnparseable
		}
		r.Issues = []string{}
		for _, key := range issues {
			if evidenceIssueKey.MatchString(key) && len(r.Issues) < evidenceIssues {
				r.Issues = append(r.Issues, key)
			}
		}
		r.FirstSeen, r.LastFiring = r.FirstSeen.UTC(), r.LastFiring.UTC()
		a.Rows = append(a.Rows, r)
	}
	return a, rows.Err()
}

func (s *Store) failedDeliveries(ctx context.Context, project string, from, now time.Time) (FailedDeliveries, error) {
	f := FailedDeliveries{Stopped: []StoppedRow{}, FailedAttempts: map[string]int{}}
	rows, err := s.DB.QueryContext(ctx, `SELECT w.issue_key, coalesce(p.number, 0), coalesce(w.stopped_reason, ''),
 coalesce(w.stopped_by, ''), w.updated_at, w.review_rounds, w.rebase_rounds, count(*) OVER ()
 FROM work_item w
 JOIN repo_binding b ON b.name = w.binding_name
 LEFT JOIN pull_request p ON p.work_item_id = w.id
 WHERE b.itsaplan_project = $1 AND w.state = 'stopped' AND w.updated_at >= $2 AND w.updated_at < $3
 ORDER BY w.updated_at DESC, w.id LIMIT $4`, project, from, now, evidenceRows)
	if err != nil {
		return f, err
	}
	defer rows.Close()
	for rows.Next() {
		var r StoppedRow
		var reason, by string
		var updated time.Time
		if err := rows.Scan(&r.Issue, &r.PR, &reason, &by, &updated, &r.ReviewRounds, &r.RebaseRounds, &f.StoppedCount); err != nil {
			return f, err
		}
		if !evidenceIssueKey.MatchString(r.Issue) {
			r.Issue = subjectUnparseable
		}
		r.Reason, r.By = stopClass(reason), stoppedByClass(by)
		r.HoursAgo = round(now.Sub(updated).Hours(), 1)
		f.Stopped = append(f.Stopped, r)
	}
	if err := rows.Err(); err != nil {
		return f, err
	}
	// error_class is one of the schema's four classes, or NULL.
	classes, err := s.DB.QueryContext(ctx, `SELECT coalesce(a.error_class, 'unclassified'), count(*)
 FROM delivery_attempt a
 JOIN run r ON r.id = a.run_id
 JOIN work_item w ON w.id = r.work_item_id
 JOIN repo_binding b ON b.name = w.binding_name
 WHERE b.itsaplan_project = $1 AND a.state = 'failed' AND a.finished_at >= $2 AND a.finished_at < $3
 GROUP BY 1`, project, from, now)
	if err != nil {
		return f, err
	}
	defer classes.Close()
	for classes.Next() {
		var class string
		var n int
		if err := classes.Scan(&class, &n); err != nil {
			return f, err
		}
		f.FailedAttempts[class] = n
	}
	return f, classes.Err()
}

func (s *Store) stuckDeliveries(ctx context.Context, q ReliabilityEvidenceQuery, now time.Time) (StuckDeliveries, error) {
	d := StuckDeliveries{StuckAfterHours: int(stuckAfter / time.Hour), Rows: []StuckRow{}}
	rows, err := s.DB.QueryContext(ctx, `SELECT w.issue_key, coalesce(p.number, 0), w.state, w.created_at,
 w.review_rounds, w.rebase_rounds,
 w.state = 'review' AND (w.review_rounds + w.idle_unused_rounds >= $2 + w.granted_rounds OR w.rebase_rounds >= $3),
 count(*) OVER ()
 FROM work_item w
 JOIN repo_binding b ON b.name = w.binding_name
 LEFT JOIN pull_request p ON p.work_item_id = w.id
 WHERE b.itsaplan_project = $1 AND w.state IN ('active', 'blocked', 'review', 'merging') AND w.created_at < $4
 ORDER BY w.created_at, w.id LIMIT $5`, q.Project, q.MaxReviewRounds, q.MaxRebaseRounds, now.Add(-stuckAfter), evidenceRows)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	for rows.Next() {
		var r StuckRow
		var created time.Time
		if err := rows.Scan(&r.Issue, &r.PR, &r.State, &created, &r.ReviewRounds, &r.RebaseRounds, &r.AtCap, &d.Count); err != nil {
			return d, err
		}
		if !evidenceIssueKey.MatchString(r.Issue) {
			r.Issue = subjectUnparseable
		}
		r.Hours = round(now.Sub(created).Hours(), 1)
		d.Rows = append(d.Rows, r)
	}
	if err := rows.Err(); err != nil {
		return d, err
	}
	err = s.DB.QueryRowContext(ctx, `SELECT count(*) FROM recovery_hold h
 JOIN work_item w ON w.id = h.work_item_id
 JOIN repo_binding b ON b.name = w.binding_name
 WHERE b.itsaplan_project = $1 AND h.state IN ('pending', 'attested')`, q.Project).Scan(&d.RecoveryHolds)
	return d, err
}

// modelCheckEvidence reads the triage index: the connector's copy of the
// open HOME board, which each triage snapshot refreshes.
func (s *Store) modelCheckEvidence(ctx context.Context) (ModelCheckEvidence, error) {
	m := ModelCheckEvidence{Status: ValueUnavailable, Rows: []ModelCheckRow{}}
	var refreshed sql.NullTime
	if err := s.DB.QueryRowContext(ctx, `SELECT max(refreshed_at) FROM triage_index`).Scan(&refreshed); err != nil {
		return m, err
	}
	if !refreshed.Valid {
		return m, nil
	}
	at := refreshed.Time.UTC()
	m.IndexRefreshedAt, m.Status = &at, "none"
	rows, err := s.DB.QueryContext(ctx, `SELECT issue_key, title, count(*) OVER () FROM triage_index
 WHERE status NOT IN ('Canceled','Archived Backlog') AND (left(title, 10) = 'invariant:' OR left(title, 11) = 'incomplete:')
 ORDER BY issue_id LIMIT $1`, evidenceRows)
	if err != nil {
		return m, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, title string
		if err := rows.Scan(&key, &title, &m.Count); err != nil {
			return m, err
		}
		kind, subject, ok := ModelCheckTitle(title)
		if !ok {
			continue
		}
		if !evidenceIssueKey.MatchString(key) {
			key = subjectUnparseable
		}
		m.Rows = append(m.Rows, ModelCheckRow{Issue: key, Kind: kind, Subject: subject})
		m.Status = "listed"
	}
	return m, rows.Err()
}

// Encode returns the snapshot as JSON of at most max bytes. It drops the
// last row of every list until the snapshot fits; the counts stay. It fails
// if the snapshot without rows does not fit.
func (e *ReliabilityEvidence) Encode(max int) ([]byte, error) {
	c := *e
	lists := []func() bool{
		func() bool { return dropLast(&c.Reports) },
		func() bool { return dropLast(&c.Alerts.Rows) },
		func() bool { return dropLast(&c.Failed.Stopped) },
		func() bool { return dropLast(&c.Stuck.Rows) },
		func() bool { return dropLast(&c.Stalled.Rows) },
		func() bool { return dropLast(&c.ModelChecks.Rows) },
	}
	for {
		raw, err := json.Marshal(c)
		if err != nil {
			return nil, err
		}
		if len(raw) <= max {
			return raw, nil
		}
		shrunk := false
		for _, drop := range lists {
			shrunk = drop() || shrunk
		}
		if c.Conform == "reported" && len(c.Reports) < len(e.Reports) && !slices.ContainsFunc(c.Reports, func(r ReliabilityReport) bool { return r.Kind == "conform" }) {
			c.Conform = ValueUnavailable
			c.Unavailable = make(map[string]string, len(e.Unavailable)+1)
			maps.Copy(c.Unavailable, e.Unavailable)
			c.Unavailable["conform"] = "conform evidence removed to fit snapshot size limit"
		}
		if !shrunk {
			return nil, fmt.Errorf("reliability evidence: %d bytes without rows, limit %d", len(raw), max)
		}
	}
}

// dropLast shortens a list by one row. It reslices, so the caller's list
// keeps its rows.
func dropLast[T any](l *[]T) bool {
	if len(*l) == 0 {
		return false
	}
	*l = (*l)[:len(*l)-1]
	return true
}
