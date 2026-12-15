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
	// Joe is Joe's latest decision on the issue, when he made one.
	Joe *JoeDecision `json:"joe,omitempty"`
}

// JoeDecision is one of Joe's triage decisions (HOME-386). Rationale is
// Joe's words from the Discord message the connector checked.
type JoeDecision struct {
	ID        int64  `json:"decision_id"`
	Field     string `json:"field"`
	Value     string `json:"value"`
	Rationale string `json:"rationale"`
	AgeHours  int    `json:"age_hours"`
}

// TriageOverride is one applied triage action against Joe's decision, and
// what Joe did next: reverted, confirmed or standing. Answer is model text.
type TriageOverride struct {
	ID        int64     `json:"id"`
	Issue     string    `json:"issue"`
	Field     string    `json:"field"`
	Decision  int64     `json:"decision_id"`
	Joe       string    `json:"joe_value"`
	Triage    string    `json:"triage_value,omitempty"`
	Answer    string    `json:"answer"`
	Outcome   string    `json:"outcome"`
	AppliedAt time.Time `json:"applied_at"`
}

// TriageAgreement scores the Joe decisions triage overrode in the last 7
// days, each once: kept is confirmed plus standing.
type TriageAgreement struct {
	Overrides   int `json:"overrides_7d"`
	Kept        int `json:"kept"`
	Reverted    int `json:"reverted"`
	Confirmed   int `json:"confirmed"`
	KeptPct     int `json:"kept_pct"`
	RevertedPct int `json:"reverted_pct"`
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
	Index     []TriageIndexRow `json:"index"`
	Open      int              `json:"open_issues"`
	Runs      []TriageRun      `json:"runs"`
	Actions   []TriageAction   `json:"actions"`
	Agreement TriageAgreement  `json:"agreement"`
	Overrides []TriageOverride `json:"overrides"`
}

// Triage returns the triage planner's compact index in rank order (unranked
// rows last) and the window's triage runs and actions, newest first
// (HOME-386), with Joe's latest decision per issue, the overrides of his
// decisions and their 7-day agreement score. It reads factory_v2 triage views
// (or factory_v2.turn_grant / turn_commit when only core v2 tables are
// present), falling back to legacy public triage relations during migration.
func (r *Reader) Triage(ctx context.Context, a TriageArgs, now time.Time) (TriageResult, error) {
	if r.DB == nil {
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
	db := r.DB
	out := TriageResult{Index: []TriageIndexRow{}, Runs: []TriageRun{}, Actions: []TriageAction{}, Overrides: []TriageOverride{}}
	from := now.Add(-since)

	schema, err := triageSchema(ctx, db)
	if err != nil {
		return TriageResult{}, err
	}
	if schema == "factory_v2_turns" {
		return triageFromV2Turns(ctx, db, from, out)
	}
	tbl := func(name string) string { return schema + "." + name }

	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM `+tbl("triage_index")).Scan(&out.Open); err != nil {
		return TriageResult{}, err
	}
	rows, err := db.QueryContext(ctx, `SELECT i.rank,i.issue_key,i.title,coalesce(i.priority,''),i.status,coalesce(i.size,''),i.blocked_by,coalesce(i.summary,''),
 j.id,coalesce(j.field,''),coalesce(CASE j.field WHEN 'note' THEN j.joe_words ELSE j.new_value END,''),coalesce(j.joe_words,''),j.applied_at
 FROM `+tbl("triage_index")+` i LEFT JOIN LATERAL (SELECT d.id,d.field,d.new_value,d.joe_words,d.applied_at FROM `+tbl("joe_decision")+` d
 WHERE d.issue_key=i.issue_key AND d.state='done' ORDER BY d.id DESC LIMIT 1) j ON true
 ORDER BY i.rank NULLS LAST,i.issue_id LIMIT $1`, limit)
	if err != nil {
		return TriageResult{}, err
	}
	for rows.Next() {
		var x TriageIndexRow
		var rank, joeID sql.NullInt64
		var joe JoeDecision
		var joeAt sql.NullTime
		if err := rows.Scan(&rank, &x.Key, &x.Title, &x.Priority, &x.Status, &x.Size, &x.BlockedBy, &x.Summary,
			&joeID, &joe.Field, &joe.Value, &joe.Rationale, &joeAt); err != nil {
			rows.Close()
			return TriageResult{}, err
		}
		if rank.Valid {
			n := int(rank.Int64)
			x.Rank = &n
		}
		if joeID.Valid {
			joe.ID = joeID.Int64
			if joeAt.Valid {
				joe.AgeHours = max(int(now.Sub(joeAt.Time)/time.Hour), 0)
			}
			x.Joe = &joe
		}
		out.Index = append(out.Index, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return TriageResult{}, err
	}

	// Each overridden Joe decision counts once, with its latest outcome.
	if err := db.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE outcome='reverted'),count(*) FILTER (WHERE outcome='confirmed')
 FROM (SELECT DISTINCT ON (decision_id) outcome FROM `+tbl("triage_override")+` WHERE applied_at >= $1 ORDER BY decision_id,id DESC) o`,
		now.Add(-7*24*time.Hour)).Scan(&out.Agreement.Overrides, &out.Agreement.Reverted, &out.Agreement.Confirmed); err != nil {
		return TriageResult{}, err
	}
	if a := &out.Agreement; a.Overrides > 0 {
		a.Kept = a.Overrides - a.Reverted
		a.KeptPct, a.RevertedPct = a.Kept*100/a.Overrides, a.Reverted*100/a.Overrides
	}
	rows, err = db.QueryContext(ctx, `SELECT id,issue_key,field,decision_id,joe_value,coalesce(triage_value,''),reason,outcome,applied_at
 FROM `+tbl("triage_override")+` WHERE applied_at >= $1 ORDER BY id DESC LIMIT 20`, from)
	if err != nil {
		return TriageResult{}, err
	}
	for rows.Next() {
		var x TriageOverride
		if err := rows.Scan(&x.ID, &x.Issue, &x.Field, &x.Decision, &x.Joe, &x.Triage, &x.Answer, &x.Outcome, &x.AppliedAt); err != nil {
			rows.Close()
			return TriageResult{}, err
		}
		out.Overrides = append(out.Overrides, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return TriageResult{}, err
	}
	// Runs that took a triage snapshot, with their audited actions counted.
	rows, err = db.QueryContext(ctx, `SELECT r.run_id,r.schedule,r.started_at,r.finished_at,coalesce(r.report_status,''),coalesce(r.failure,''),r.dropped,
 coalesce((SELECT json_object_agg(k,n) FROM (SELECT a.op||':'||a.result AS k,count(*) AS n FROM `+tbl("triage_action")+` a WHERE a.run_id=r.run_id GROUP BY 1) c),'{}')
 FROM `+tbl("triage_run")+` r WHERE r.started_at >= $1 ORDER BY r.started_at DESC LIMIT 100`, from)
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
 FROM `+tbl("triage_action")+` a JOIN `+tbl("triage_run")+` r ON r.run_id=a.run_id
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

func triageSchema(ctx context.Context, db *sql.DB) (string, error) {
	var schema string
	err := db.QueryRowContext(ctx, `SELECT CASE
		WHEN to_regclass('factory_v2.triage_index') IS NOT NULL THEN 'factory_v2'
		WHEN to_regclass('public.triage_index') IS NOT NULL THEN 'public'
		WHEN to_regclass('factory_v2.turn_grant') IS NOT NULL THEN 'factory_v2_turns'
		ELSE 'public'
	END`).Scan(&schema)
	return schema, err
}

// triageFromV2Turns projects recent Temporal ScheduledPassWorkflow triage runs
// from factory_v2.turn_grant and factory_v2.turn_commit, excluding factory-intsec
// turns (HOME-392-1).
func triageFromV2Turns(ctx context.Context, db *sql.DB, from time.Time, out TriageResult) (TriageResult, error) {
	rows, err := db.QueryContext(ctx, `SELECT g.turn_id, g.role, g.created_at,
		coalesce(c.committed_at, g.revoked_at),
		CASE WHEN c.turn_id IS NOT NULL THEN 'committed' ELSE g.state END,
		CASE WHEN g.state IN ('revoked', 'expired') AND c.turn_id IS NULL THEN g.state ELSE '' END
	FROM factory_v2.turn_grant g
	LEFT JOIN factory_v2.turn_commit c ON c.turn_id = g.turn_id
	WHERE g.atespace <> 'factory-intsec'
	  AND (g.role = 'triage' OR g.workflow_id LIKE 'pass/triage/%')
	  AND g.created_at >= $1
	ORDER BY g.created_at DESC
	LIMIT 100`, from)
	if err != nil {
		return TriageResult{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var x TriageRun
		var finished sql.NullTime
		if err := rows.Scan(&x.RunID, &x.Schedule, &x.StartedAt, &finished, &x.ReportStatus, &x.Failure); err != nil {
			return TriageResult{}, err
		}
		if finished.Valid {
			x.FinishedAt = &finished.Time
		}
		x.Actions = map[string]int{}
		out.Runs = append(out.Runs, x)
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
