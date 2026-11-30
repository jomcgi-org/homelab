package observe

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// Bounds of the triage tool.
const (
	DefaultTriageLimit   = 30
	MaxTriageLimit       = 200
	DefaultTriageActions = 50
	MaxTriageActions     = 200
	DefaultTriageSince   = 24 * time.Hour
	MaxTriageSince       = 7 * 24 * time.Hour
)

// TriageArgs selects the ranked rows and the recent runs and actions.
type TriageArgs struct {
	Limit   int    `json:"limit,omitempty"`
	Actions *int   `json:"actions,omitempty"`
	Since   string `json:"since,omitempty"`
	Result  string `json:"result,omitempty"`
	Op      string `json:"op,omitempty"`
}

// TriageResults are the action results the audit records.
var TriageResults = []string{"observed", "pending", "done", "refused", "stale"}

// TriageIndexRow is one open HOME issue in rank order. Summary is model
// text, or the title until a triage run writes one.
type TriageIndexRow struct {
	Rank      *int   `json:"rank"`
	Key       string `json:"key"`
	Title     string `json:"title"`
	Priority  string `json:"priority,omitempty"`
	Status    string `json:"status"`
	Size      string `json:"size,omitempty"`
	BlockedBy string `json:"blocked_by,omitempty"`
	Summary   string `json:"summary,omitempty"`
}

// TriageRun is one triage planner run in the window. Dropped counts the
// model's actions the connector rejected before the audit (op not allowed,
// unknown target, bad arguments); Actions counts the audited ones by
// "op:result".
type TriageRun struct {
	RunID        string         `json:"run_id"`
	Schedule     string         `json:"schedule"`
	StartedAt    time.Time      `json:"started_at"`
	FinishedAt   *time.Time     `json:"finished_at,omitempty"`
	ReportStatus string         `json:"report_status,omitempty"`
	Failure      string         `json:"failure,omitempty"`
	Dropped      int            `json:"dropped"`
	Actions      map[string]int `json:"actions"`
}

// TriageAction is one audited action. Reason is model text.
type TriageAction struct {
	ID          int64           `json:"id"`
	RunID       string          `json:"run_id"`
	Op          string          `json:"op"`
	Target      string          `json:"target"`
	Args        json.RawMessage `json:"args"`
	Reason      string          `json:"reason"`
	StateBefore json.RawMessage `json:"state_before"`
	Result      string          `json:"result"`
	Attempts    int             `json:"attempts"`
	AppliedAt   *time.Time      `json:"applied_at,omitempty"`
}

// TriageResult is the triage tool's answer.
type TriageResult struct {
	Index   []TriageIndexRow `json:"index"`
	Open    int              `json:"open_issues"`
	Runs    []TriageRun      `json:"runs"`
	Actions []TriageAction   `json:"actions"`
}

// Triage returns the triage planner's compact index in rank order (unranked
// rows last) and the window's triage runs and actions, newest first
// (HOME-386). It reads factory_connector with a login that may only SELECT
// triage_index, triage_action and the triage_run view.
func (r *Reader) Triage(ctx context.Context, a TriageArgs, now time.Time) (TriageResult, error) {
	if r.TriageDB == nil {
		return TriageResult{}, &ParamError{"tool", "triage is not configured on this server"}
	}
	limit := a.Limit
	if limit == 0 {
		limit = DefaultTriageLimit
	}
	if limit < 1 || limit > MaxTriageLimit {
		return TriageResult{}, &ParamError{"limit", "must be 1 to 200"}
	}
	actions := DefaultTriageActions
	if a.Actions != nil {
		actions = *a.Actions
	}
	if actions < 0 || actions > MaxTriageActions {
		return TriageResult{}, &ParamError{"actions", "must be 0 to 200"}
	}
	since := DefaultTriageSince
	if a.Since != "" {
		var err error
		if since, err = time.ParseDuration(a.Since); err != nil || since <= 0 || since > MaxTriageSince {
			return TriageResult{}, &ParamError{"since", "must be a Go duration up to 168h"}
		}
	}
	if a.Result != "" && !contains(TriageResults, a.Result) {
		return TriageResult{}, &ParamError{"result", "must be one of observed, pending, done, refused, stale"}
	}
	if len(a.Op) > 64 {
		return TriageResult{}, &ParamError{"op", "too long"}
	}
	db := r.TriageDB
	out := TriageResult{Index: []TriageIndexRow{}, Runs: []TriageRun{}, Actions: []TriageAction{}}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM triage_index`).Scan(&out.Open); err != nil {
		return TriageResult{}, err
	}
	rows, err := db.QueryContext(ctx, `SELECT rank,issue_key,title,coalesce(priority,''),status,coalesce(size,''),blocked_by,coalesce(summary,'')
 FROM triage_index ORDER BY rank NULLS LAST,issue_id LIMIT $1`, limit)
	if err != nil {
		return TriageResult{}, err
	}
	for rows.Next() {
		var x TriageIndexRow
		var rank sql.NullInt64
		if err := rows.Scan(&rank, &x.Key, &x.Title, &x.Priority, &x.Status, &x.Size, &x.BlockedBy, &x.Summary); err != nil {
			rows.Close()
			return TriageResult{}, err
		}
		if rank.Valid {
			n := int(rank.Int64)
			x.Rank = &n
		}
		out.Index = append(out.Index, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return TriageResult{}, err
	}

	from := now.Add(-since)
	// Runs that took a triage snapshot, with their audited actions counted.
	rows, err = db.QueryContext(ctx, `SELECT r.run_id,r.schedule,r.started_at,r.finished_at,coalesce(r.report_status,''),coalesce(r.failure,''),r.dropped,
 coalesce((SELECT json_object_agg(k,n) FROM (SELECT a.op||':'||a.result AS k,count(*) AS n FROM triage_action a WHERE a.run_id=r.run_id GROUP BY 1) c),'{}')
 FROM triage_run r WHERE r.started_at >= $1 ORDER BY r.started_at DESC LIMIT 100`, from)
	if err != nil {
		return TriageResult{}, err
	}
	for rows.Next() {
		var x TriageRun
		var finished sql.NullTime
		var counts []byte
		if err := rows.Scan(&x.RunID, &x.Schedule, &x.StartedAt, &finished, &x.ReportStatus, &x.Failure, &x.Dropped, &counts); err != nil {
			rows.Close()
			return TriageResult{}, err
		}
		if finished.Valid {
			x.FinishedAt = &finished.Time
		}
		if err := json.Unmarshal(counts, &x.Actions); err != nil {
			rows.Close()
			return TriageResult{}, err
		}
		out.Runs = append(out.Runs, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return TriageResult{}, err
	}
	if actions == 0 {
		return out, nil
	}

	rows, err = db.QueryContext(ctx, `SELECT a.id,a.run_id,a.op,a.target,a.args,a.reason,a.state_before,a.result,a.attempts,a.applied_at
 FROM triage_action a JOIN triage_run r ON r.run_id=a.run_id
 WHERE r.started_at >= $1 AND ($2='' OR a.result=$2) AND ($3='' OR a.op=$3)
 ORDER BY a.id DESC LIMIT $4`, from, a.Result, a.Op, actions)
	if err != nil {
		return TriageResult{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var x TriageAction
		var args, before []byte
		var applied sql.NullTime
		if err := rows.Scan(&x.ID, &x.RunID, &x.Op, &x.Target, &args, &x.Reason, &before, &x.Result, &x.Attempts, &applied); err != nil {
			return TriageResult{}, err
		}
		x.Args, x.StateBefore = json.RawMessage(args), json.RawMessage(before)
		if applied.Valid {
			x.AppliedAt = &applied.Time
		}
		out.Actions = append(out.Actions, x)
	}
	return out, rows.Err()
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
