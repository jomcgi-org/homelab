package dispatch

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/store"
	"github.com/lib/pq"
)

// The triage queue (HOME-386, Joe's decision of 2026-11-30): in one
// admission pass, at most TriageQueue indexed runs pass admission, taken in
// triage rank order, Joe's pins included. A run counts only once it has
// passed every other admission check, read live from itsaplan (blockers,
// start date, brief, workflow state), because admit checks the queue last.
// The pass orders indexed runs by rank (admission_order.go), so the best
// ready runs take the places. A run whose issue is not in the index (new
// since the last snapshot) and a run with a due date inside the due window
// are never held by the queue. An index that is empty, has no ranking or was
// refreshed more than triageQueueStale ago turns the queue off: admission
// then works as before.
const (
	defaultTriageQueue = 15
	triageQueueStale   = 24 * time.Hour
)

type triageQueueKey struct{}

// triageQueueHold is the one hold reason of the queue. It names no place,
// so a run's admission journal gets one entry, not one per rank change.
func triageQueueHold(n int) string {
	return fmt.Sprintf("Waiting for a place in the top %d ready issues of the triage rank.", n)
}

// triageWindow is one pass's queue: member runs count against n as they
// pass admission.
type triageWindow struct {
	n      int
	member map[int64]bool
	taken  int
}

// take reports whether a member run that passed every other check may pass
// admission, and counts it.
func (w *triageWindow) take(id int64) bool {
	if w == nil || !w.member[id] {
		return true
	}
	if w.taken >= w.n {
		return false
	}
	w.taken++
	return true
}

// triageQueue returns this pass's window and each indexed run's place in
// triage rank order. Both are nil when the queue is off.
func (e *Engine) triageQueue(ctx context.Context, runs []*store.Run) (*triageWindow, map[int64]int, error) {
	n := e.cfg.TriageQueue
	if n <= 0 || len(runs) == 0 {
		return nil, nil, nil
	}
	now := e.cfg.Now()
	var refreshed sql.NullTime
	var ranked int
	if err := e.st.DB.QueryRowContext(ctx, `SELECT max(refreshed_at),count(rank) FROM triage_index`).Scan(&refreshed, &ranked); err != nil {
		return nil, nil, err
	}
	if !refreshed.Valid || ranked == 0 || now.Sub(refreshed.Time) > triageQueueStale {
		return nil, nil, nil
	}
	keys := make([]string, 0, len(runs))
	for _, r := range runs {
		keys = append(keys, r.IssueKey)
	}
	rows, err := e.st.DB.QueryContext(ctx, `SELECT issue_key,rank,coalesce(priority,'') FROM triage_index WHERE issue_key=ANY($1::text[])`, pq.Array(keys))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	type entry struct {
		rank     sql.NullInt64
		priority int
	}
	indexed := map[string]entry{}
	for rows.Next() {
		var key, p string
		var x entry
		if err := rows.Scan(&key, &x.rank, &p); err != nil {
			return nil, nil, err
		}
		x.priority = map[string]int{"urgent": 4, "high": 3, "medium": 2, "low": 1}[p]
		indexed[key] = x
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	var listed []*store.Run
	for _, r := range runs {
		if _, ok := indexed[r.IssueKey]; ok {
			listed = append(listed, r)
		}
	}
	// Ranked first, best first; then unranked by priority, then oldest.
	sort.SliceStable(listed, func(i, j int) bool {
		a, b := indexed[listed[i].IssueKey], indexed[listed[j].IssueKey]
		if a.rank.Valid != b.rank.Valid {
			return a.rank.Valid
		}
		if a.rank.Valid && a.rank.Int64 != b.rank.Int64 {
			return a.rank.Int64 < b.rank.Int64
		}
		if a.priority != b.priority {
			return a.priority > b.priority
		}
		if !listed[i].CreatedAt.Equal(listed[j].CreatedAt) {
			return listed[i].CreatedAt.Before(listed[j].CreatedAt)
		}
		return listed[i].ID < listed[j].ID
	})
	w := &triageWindow{n: n, member: map[int64]bool{}}
	places := map[int64]int{}
	for i, r := range listed {
		places[r.ID] = i + 1
		c := admissionCandidate{id: r.ID, created: r.CreatedAt}
		if rk, ok := e.admissionRanks.Load(r.ID); ok {
			c.rank = rk.(admissionRank)
		}
		w.member[r.ID] = admissionTier(c, now, e.cfg.DueWindow, e.cfg.StarveAfter) != 0
	}
	return w, places, nil
}
