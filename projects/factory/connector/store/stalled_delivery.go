package store

import (
	"context"
	"sort"
	"time"
)

// Stalled delivery reasons (HOME-386). Each is a work item under its round
// caps that no connector path moves on, so it waits for a person.
const (
	// StalledIdleRound: the latest review, rebase or split round closed
	// and the PR is still at that round's head (idleRound, delivery.go).
	StalledIdleRound = "idle_round"
	// StalledRefusedSends: kagent definitively refused every send of the
	// open run since its last send that could have run.
	StalledRefusedSends = "refused_sends"
	// StalledAfter is how long a work item stays in one of these states
	// before it is listed.
	StalledAfter = time.Hour
)

// StalledDelivery is one stalled work item. Since is when the state began:
// the close of the idle round, or the first refused send.
type StalledDelivery struct {
	Issue  string    `json:"issue"`
	PR     int       `json:"pr,omitempty"`
	Reason string    `json:"reason"`
	Since  time.Time `json:"since"`
	Hours  float64   `json:"hours"`
	// RefusedSends counts the refused sends, placement waits excluded.
	RefusedSends int `json:"refused_sends,omitempty"`
}

// StalledDeliveryQuery selects the project, the binding's round caps and
// the row bound. After 0 means StalledAfter.
type StalledDeliveryQuery struct {
	Project         string
	Now             time.Time
	After           time.Duration
	MaxReviewRounds int
	MaxRebaseRounds int
	Limit           int
}

// StalledDeliveries lists stalled work items, longest stalled first, at
// most q.Limit, and the count of all matches. A work item at the round or
// rebase cap is not an idle-round row: the cap rows list it. It writes
// nothing.
func (s *Store) StalledDeliveries(ctx context.Context, q StalledDeliveryQuery) ([]StalledDelivery, int, error) {
	now := q.Now.UTC()
	after := q.After
	if after <= 0 {
		after = StalledAfter
	}
	before := now.Add(-after)
	var out []StalledDelivery
	total := 0
	idle, err := s.DB.QueryContext(ctx, `SELECT w.issue_key, p.number, r.updated_at, count(*) OVER ()
 FROM work_item w
 JOIN repo_binding b ON b.name = w.binding_name
 JOIN pull_request p ON p.work_item_id = w.id
 JOIN LATERAL (SELECT state, round_head_sha, updated_at FROM run
   WHERE work_item_id = w.id AND origin = 'connector' AND trigger IN ('review', 'rebase', 'split')
   ORDER BY created_at DESC, id ASC LIMIT 1) r ON true
 WHERE b.itsaplan_project = $1 AND w.state = 'review' AND p.state = 'open'
 AND r.state = 'closed' AND r.round_head_sha = p.head_sha AND r.updated_at < $2
 AND w.review_rounds + w.idle_unused_rounds < $3 + w.granted_rounds AND w.rebase_rounds < $4
 AND NOT EXISTS (SELECT FROM run o WHERE o.work_item_id = w.id AND o.state <> 'closed')
 ORDER BY r.updated_at, w.id LIMIT $5`, q.Project, before, q.MaxReviewRounds, q.MaxRebaseRounds, q.Limit)
	if err != nil {
		return nil, 0, err
	}
	n := 0
	for idle.Next() {
		r := StalledDelivery{Reason: StalledIdleRound}
		if err := idle.Scan(&r.Issue, &r.PR, &r.Since, &n); err != nil {
			idle.Close()
			return nil, 0, err
		}
		out = append(out, r)
	}
	idle.Close()
	if err := idle.Err(); err != nil {
		return nil, 0, err
	}
	total += n
	// The streak is the run's sent attempts after its newest sent attempt
	// that could have run: only a definitive refusal or a placement wait
	// clears execution_possible (MarkNotAccepted, MarkPlacementWait).
	refused, err := s.DB.QueryContext(ctx, `SELECT w.issue_key, coalesce(p.number, 0), min(a.first_sent_at),
 sum(a.issues - a.placement_waits), count(*) OVER ()
 FROM run r
 JOIN work_item w ON w.id = r.work_item_id
 JOIN repo_binding b ON b.name = w.binding_name
 LEFT JOIN pull_request p ON p.work_item_id = w.id
 JOIN delivery_attempt a ON a.run_id = r.id
 WHERE b.itsaplan_project = $1 AND r.state <> 'closed' AND a.issues > 0 AND NOT a.execution_possible
 AND a.seq > coalesce((SELECT max(x.seq) FROM delivery_attempt x
   WHERE x.run_id = r.id AND x.issues > 0 AND x.execution_possible), 0)
 GROUP BY w.id, w.issue_key, p.number, r.id
 HAVING sum(a.issues - a.placement_waits) > 0 AND min(a.first_sent_at) < $2
 ORDER BY min(a.first_sent_at), w.id LIMIT $3`, q.Project, before, q.Limit)
	if err != nil {
		return nil, 0, err
	}
	n = 0
	for refused.Next() {
		r := StalledDelivery{Reason: StalledRefusedSends}
		if err := refused.Scan(&r.Issue, &r.PR, &r.Since, &r.RefusedSends, &n); err != nil {
			refused.Close()
			return nil, 0, err
		}
		out = append(out, r)
	}
	refused.Close()
	if err := refused.Err(); err != nil {
		return nil, 0, err
	}
	total += n
	sort.SliceStable(out, func(i, j int) bool { return out[i].Since.Before(out[j].Since) })
	seen := map[string]bool{}
	rows := make([]StalledDelivery, 0, len(out))
	for _, r := range out {
		if seen[r.Issue] || len(rows) >= q.Limit {
			continue
		}
		seen[r.Issue] = true
		r.Since = r.Since.UTC()
		r.Hours = round(now.Sub(r.Since).Hours(), 1)
		rows = append(rows, r)
	}
	return rows, total, nil
}
