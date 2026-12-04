package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/lib/pq"
)

// Escaped defects (HOME-1520, connector/escaped-defects.md): a later fix on
// main whose deleted or changed lines blame to a factory merge within
// EscapeWindow.

// EscapeWindow is the attribution window after a factory merge.
const EscapeWindow = 14 * 24 * time.Hour

// EscapeJudgeWindow is how long a candidate waits for the delivery-metrics
// planner before it counts as unconfirmed. The window starts when a planner
// snapshot first lists the candidate (MarkEscapesShown), so a candidate
// that waits behind the list's bound never lapses unseen.
const EscapeJudgeWindow = 24 * time.Hour

// EscapeFingerprint prefixes the delivery-metrics planner's proposal of a
// replay case. A filed proposal with this prefix and the escape key confirms
// the defect.
const EscapeFingerprint = "homelab:metrics:escape:"

// escapeWeeks is the number of merge weeks the snapshot reports, the
// current week included. The scan covers merges of the last 35 days.
const escapeWeeks = 5

// Escape rules. Only RuleCandidate can become a confirmed defect.
const (
	RuleCandidate       = "candidate"
	RuleRevert          = "revert"
	RuleSameIssue       = "same_issue"
	RulePlannedFollowUp = "planned_follow_up"
)

// Escape is one fixed behaviour of an original factory PR.
type Escape struct {
	Behaviour string
	FixSHA    string
	FixedAt   time.Time
	Subject   string
	Paths     []string
	Rule      string
}

// RecordEscapes stores the escapes of one merged delivery. A row is keyed
// by the delivery and the behaviour, so a scan that runs again after a
// restart changes nothing. When two fixes share a behaviour, the earliest
// fix wins, whatever order the scans find them in.
//
// invariant: HOME-1520-1
func RecordEscapes(ctx context.Context, q Querier, node string, found []Escape, at time.Time) error {
	for _, f := range found {
		_, err := q.ExecContext(ctx, `INSERT INTO escaped_defect(node_id, behaviour, fix_sha, fixed_at, subject, paths, rule, found_at)
 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
 ON CONFLICT (node_id, behaviour) DO UPDATE SET fix_sha = excluded.fix_sha, fixed_at = excluded.fixed_at,
   subject = excluded.subject, paths = excluded.paths, rule = excluded.rule
 WHERE (excluded.fixed_at, excluded.fix_sha) < (escaped_defect.fixed_at, escaped_defect.fix_sha)`,
			node, f.Behaviour, f.FixSHA, f.FixedAt, f.Subject, pq.Array(f.Paths), f.Rule, at)
		if err != nil {
			return fmt.Errorf("record escape %s/%s: %w", node, f.Behaviour, err)
		}
	}
	return nil
}

// EscapeMetrics is the escaped-defect block of the delivery-metrics
// snapshot.
type EscapeMetrics struct {
	Definitions map[string]string `json:"definitions"`
	Weeks       []EscapeWeek      `json:"by_merge_week"`
	// ToJudge lists candidates and unconfirmed defects that have no filed
	// replay-case proposal: candidates no snapshot has listed, then listed
	// candidates, then unconfirmed defects; each group oldest found first.
	ToJudge []EscapeRow `json:"to_judge"`
}

// EscapeWeek counts the escapes of the factory PRs merged in one week.
// Until the week is complete, the counts and the rate are null: an open
// window is never zero escapes.
type EscapeWeek struct {
	Week           string        `json:"week"`
	Merged         int           `json:"merged"`
	Scanned        int           `json:"scanned"`
	Partial        int           `json:"partial"`
	Pending        int           `json:"pending"`
	Complete       bool          `json:"complete"`
	FoundSoFar     int           `json:"found_so_far"`
	EscapedDefects *EscapeCounts `json:"escaped_defects"`
	EscapeRate     *float64      `json:"escape_rate"`
}

// EscapeCounts are the escaped defects of a complete week.
type EscapeCounts struct {
	Confirmed   int `json:"confirmed"`
	Unconfirmed int `json:"unconfirmed"`
	Rejected    int `json:"rejected"`
}

// EscapeRow names one defect for the planner. Key is the original PR
// number and the behaviour; the replay-case fingerprint ends with it.
type EscapeRow struct {
	Key     string   `json:"key"`
	PR      int      `json:"pr"`
	Issue   string   `json:"issue"`
	Fix     string   `json:"fix"`
	Subject string   `json:"subject"`
	Paths   []string `json:"paths"`
	State   string   `json:"state"`
}

// escapeJudge is a to_judge row and whether a snapshot listed it before.
type escapeJudge struct {
	EscapeRow
	shown bool
}

var escapeDefinitions = map[string]string{
	"escaped_defect": "a later fix or revert on main whose deleted or changed lines blame to a factory PR's merge commit within 14 days of the merge",
	"confirmed":      "a candidate with a delivery-metrics proposal filed or matched to a seeded replay case, with fingerprint " + EscapeFingerprint + "<key>",
	"unconfirmed":    "a candidate with no filed proposal 24 h after a planner snapshot first listed it in to_judge; out of the rate",
	"rejected":       "a revert (change_failure counts it), a fix with the original's issue key, or a fix the original's commit message names as a follow-up; out of the rate",
	"escape_rate":    "confirmed defects per merged factory PR, by the UTC Monday week of the original merge; null until every merge of the week has a complete 14-day scan and no candidate waits for judgment",
	"found_so_far":   "rows found for the week in any state; a lower bound while the week is not complete",
	"partial":        "merges whose scan skipped files over 60, a fix over 300 files, a diff GitHub omits, or a read that failed 6 times; the week stays incomplete",
}

// EscapeState derives a defect's state. A candidate's judgment comes only
// from a filed proposal; a pending one is not yet a result. A candidate
// lapses to unconfirmed only EscapeJudgeWindow after a snapshot first listed
// it to the planner; shown is zero while no snapshot has listed it.
//
// invariant: HOME-1520-2
func EscapeState(rule string, proposed bool, shown, now time.Time) string {
	switch {
	case rule != RuleCandidate:
		return "rejected"
	case proposed:
		return "confirmed"
	case shown.IsZero() || now.Sub(shown) < EscapeJudgeWindow:
		return "candidate"
	}
	return "unconfirmed"
}

// MarkEscapesShown starts the judgment window of each defect that a planner
// snapshot lists in to_judge. A key is EscapeKey's form. A defect keeps the
// time of its first listing.
func MarkEscapesShown(ctx context.Context, q Querier, keys []string, at time.Time) error {
	if len(keys) == 0 {
		return nil
	}
	_, err := q.ExecContext(ctx, `UPDATE escaped_defect d SET shown_at = $2
 FROM delivery_outcome o WHERE o.node_id = d.node_id AND d.shown_at IS NULL
   AND coalesce(o.number, 0) || '-' || d.behaviour = ANY($1)`, pq.Array(keys), at)
	if err != nil {
		return fmt.Errorf("mark escapes shown: %w", err)
	}
	return nil
}

// EscapeKeysToJudge returns the to_judge keys of an encoded delivery-metrics
// snapshot: the defects the planner was shown.
func EscapeKeysToJudge(snapshot []byte) ([]string, error) {
	var m struct {
		Escapes *struct {
			ToJudge []struct {
				Key string `json:"key"`
			} `json:"to_judge"`
		} `json:"escapes"`
	}
	if err := json.Unmarshal(snapshot, &m); err != nil {
		return nil, fmt.Errorf("escape keys: %w", err)
	}
	if m.Escapes == nil {
		return nil, nil
	}
	keys := make([]string, 0, len(m.Escapes.ToJudge))
	for _, r := range m.Escapes.ToJudge {
		keys = append(keys, r.Key)
	}
	return keys, nil
}

// EscapeKey is a defect's key: the original PR number and the behaviour.
func EscapeKey(pr int, behaviour string) string { return fmt.Sprintf("%d-%s", pr, behaviour) }

// escapeMetrics reads the escape block. It writes nothing.
func (s *Store) escapeMetrics(ctx context.Context, project string, now time.Time) (*EscapeMetrics, error) {
	now = now.UTC()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	monday := day.AddDate(0, 0, -((int(day.Weekday()) + 6) % 7))
	from := monday.AddDate(0, 0, -7*(escapeWeeks-1))
	em := &EscapeMetrics{Definitions: escapeDefinitions}
	weeks := map[string]*EscapeWeek{}
	for i := escapeWeeks - 1; i >= 0; i-- {
		w := &EscapeWeek{Week: monday.AddDate(0, 0, -7*i).Format(time.DateOnly), EscapedDefects: &EscapeCounts{}}
		weeks[w.Week] = w
		em.Weeks = append(em.Weeks, *w)
	}
	weekOf := func(t time.Time) string {
		t = t.UTC()
		d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
		return d.AddDate(0, 0, -((int(d.Weekday()) + 6) % 7)).Format(time.DateOnly)
	}
	// Merged deliveries and their scan coverage.
	rows, err := s.DB.QueryContext(ctx, `SELECT o.merged_at,
 coalesce(sc.checked_until >= o.merged_at + $3::interval AND sc.scan_until IS NULL, false), coalesce(sc.partial, false)
 FROM delivery_outcome o JOIN work_item w ON w.id = o.work_item_id
 JOIN repo_binding b ON b.name = w.binding_name
 LEFT JOIN escape_scan sc ON sc.node_id = o.node_id
 WHERE b.itsaplan_project = $1 AND o.merged_at >= $2 AND o.merged_at < $4 AND o.merge_sha IS NOT NULL
 LIMIT $5`, project, from, pgInterval(EscapeWindow), now, metricsScan)
	if err != nil {
		return nil, fmt.Errorf("escape metrics: merged: %w", err)
	}
	for rows.Next() {
		var merged time.Time
		var scanned, partial bool
		if err := rows.Scan(&merged, &scanned, &partial); err != nil {
			rows.Close()
			return nil, err
		}
		w := weeks[weekOf(merged)]
		if w == nil {
			continue
		}
		w.Merged++
		if scanned {
			w.Scanned++
		}
		if partial {
			w.Partial++
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// The defects and their judgments.
	rows, err = s.DB.QueryContext(ctx, `SELECT o.merged_at, coalesce(o.number, 0), w.issue_key, d.behaviour, d.fix_sha,
 d.subject, d.paths, d.rule, d.shown_at,
 EXISTS (SELECT 1 FROM planner_proposal pp WHERE (pp.issue_key IS NOT NULL OR pp.replay_present)
   AND pp.fingerprint = $3 || coalesce(o.number, 0) || '-' || d.behaviour)
 FROM escaped_defect d JOIN delivery_outcome o ON o.node_id = d.node_id
 JOIN work_item w ON w.id = o.work_item_id
 JOIN repo_binding b ON b.name = w.binding_name
 WHERE b.itsaplan_project = $1 AND o.merged_at >= $2
 ORDER BY d.found_at, d.fixed_at, d.fix_sha LIMIT $4`, project, from, EscapeFingerprint, metricsScan)
	if err != nil {
		return nil, fmt.Errorf("escape metrics: defects: %w", err)
	}
	defer rows.Close()
	var judge []escapeJudge
	for rows.Next() {
		var merged time.Time
		var shown sql.NullTime
		var r escapeJudge
		var behaviour, rule string
		var proposed bool
		if err := rows.Scan(&merged, &r.PR, &r.Issue, &behaviour, &r.Fix, &r.Subject, pq.Array(&r.Paths), &rule, &shown, &proposed); err != nil {
			return nil, err
		}
		r.Key = EscapeKey(r.PR, behaviour)
		r.shown = shown.Valid
		r.State = EscapeState(rule, proposed, shown.Time, now)
		if w := weeks[weekOf(merged)]; w != nil {
			w.FoundSoFar++
			switch r.State {
			case "confirmed":
				w.EscapedDefects.Confirmed++
			case "unconfirmed":
				w.EscapedDefects.Unconfirmed++
			case "rejected":
				w.EscapedDefects.Rejected++
			default:
				w.Pending++
			}
		}
		if r.State == "candidate" || r.State == "unconfirmed" {
			if len(r.Fix) > 12 {
				r.Fix = r.Fix[:12]
			}
			if len(r.Subject) > 100 {
				r.Subject = r.Subject[:100]
			}
			if len(r.Paths) > 3 {
				r.Paths = r.Paths[:3]
			}
			judge = append(judge, r)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Unlisted candidates first, then listed candidates, then unconfirmed
	// defects; the query keeps the oldest found first in each group. An
	// unlisted candidate keeps its week open, so it goes first.
	group := func(r escapeJudge) int {
		switch {
		case r.State == "candidate" && !r.shown:
			return 0
		case r.State == "candidate":
			return 1
		}
		return 2
	}
	sort.SliceStable(judge, func(i, j int) bool { return group(judge[i]) < group(judge[j]) })
	if len(judge) > metricsRows {
		judge = judge[:metricsRows]
	}
	for _, r := range judge {
		em.ToJudge = append(em.ToJudge, r.EscapeRow)
	}
	for i := range em.Weeks {
		w := weeks[em.Weeks[i].Week]
		w.Complete = escapeWeekComplete(w, now)
		if !w.Complete {
			w.EscapedDefects = nil
		} else if w.Merged > 0 {
			w.EscapeRate = ptr(round(float64(w.EscapedDefects.Confirmed)/float64(w.Merged), 3))
		}
		em.Weeks[i] = *w
	}
	return em, nil
}

// escapeWeekComplete reports a week whose attribution is final: the week
// and the 14-day window of its last possible merge are over, every merge
// has a complete and full scan, and no candidate waits for judgment.
//
// invariant: HOME-1520-3
func escapeWeekComplete(w *EscapeWeek, now time.Time) bool {
	start, err := time.Parse(time.DateOnly, w.Week)
	if err != nil {
		return false
	}
	end := start.AddDate(0, 0, 7)
	return !now.Before(end.Add(EscapeWindow)) && w.Scanned == w.Merged && w.Partial == 0 && w.Pending == 0
}

func pgInterval(d time.Duration) string { return fmt.Sprintf("%d seconds", int64(d.Seconds())) }
