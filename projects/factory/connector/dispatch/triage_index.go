package dispatch

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/planner"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
	"github.com/lib/pq"
)

// The triage compact index (HOME-386, Joe's decision of 2026-11-30): one
// factory-db row per open HOME issue, so each triage run sees the whole board
// and reads full text only for its batch. itsaplan stays the record.
const (
	// triageProject is the target of a rank action: the whole index.
	triageProject = "HOME"
	// triageDigestIssue receives the daily digest of applied priority changes.
	triageDigestIssue = "HOME-386"
	// triagePriorityLimit bounds set_priority and move actions in one run.
	triagePriorityLimit = 10
	// triageApplyTries bounds the reads and writes of one pending action.
	triageApplyTries = 5
	// triageDigestLines bounds one digest comment.
	triageDigestLines = 100
	// triageDigestDiscordLines bounds one Discord digest message.
	triageDigestDiscordLines = 20
	// triageDigestRanked is how many ranked issues the daily Discord digest
	// lists (Joe, 2026-11-30).
	triageDigestRanked = 20
	// discordTextLimit keeps each Discord message under its 2000-character
	// limit.
	discordTextLimit = 1900
)

// indexRow is one index entry as the snapshot gives it: a JSON array of
// key, priority, status, size, blockedBy, rank, text and human ownership. Text is the summary,
// or the title until a triage run writes a summary.
type indexRow struct {
	Key, Priority, Status, Size, BlockedBy string
	Rank                                   int
	Text                                   string
	HumanOwned                             bool
}

func (r indexRow) MarshalJSON() ([]byte, error) {
	return json.Marshal([]any{r.Key, r.Priority, r.Status, r.Size, r.BlockedBy, r.Rank, r.Text, r.HumanOwned})
}

func (r *indexRow) UnmarshalJSON(b []byte) error {
	return json.Unmarshal(b, &[]any{&r.Key, &r.Priority, &r.Status, &r.Size, &r.BlockedBy, &r.Rank, &r.Text, &r.HumanOwned})
}

func descriptionHash(d string) string {
	sum := sha256.Sum256([]byte(d))
	return hex.EncodeToString(sum[:])
}

// refreshTriageIndex writes the itsaplan fields of every open issue and
// removes rows of issues that are no longer open. Summary, size and rank stay.
func (e *Engine) refreshTriageIndex(ctx context.Context, issues []itsaplan.Issue, closed map[int64]bool, columns map[int64]string) error {
	keys := map[int64]string{}
	for _, i := range issues {
		if !closed[i.ColumnID] && i.ArchivedAt == nil {
			keys[i.ID] = i.Identifier
		}
	}
	var key, title, priority, status, blocked, hash []string
	var ids []int64
	for _, i := range issues {
		if keys[i.ID] == "" {
			continue
		}
		var by []string
		for _, l := range i.Links {
			if l.Relation == "blocked_by" && keys[l.IssueID] != "" && !slices.Contains(by, keys[l.IssueID]) {
				by = append(by, keys[l.IssueID])
			}
		}
		slices.Sort(by)
		p := ""
		if i.Priority != nil {
			p = *i.Priority
		}
		key, ids, title, priority = append(key, i.Identifier), append(ids, i.ID), append(title, i.Title), append(priority, p)
		status, blocked, hash = append(status, columns[i.ColumnID]), append(blocked, strings.Join(by, " ")), append(hash, descriptionHash(i.Description))
	}
	return e.w.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM triage_index WHERE NOT issue_key = ANY($1::text[])`, pq.Array(key)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO triage_index(issue_key,issue_id,title,priority,status,blocked_by,description_sha256)
 SELECT k,i,t,nullif(p,''),s,b,h FROM unnest($1::text[],$2::bigint[],$3::text[],$4::text[],$5::text[],$6::text[],$7::text[]) AS u(k,i,t,p,s,b,h)
 ON CONFLICT (issue_key) DO UPDATE SET issue_id=excluded.issue_id,title=excluded.title,priority=excluded.priority,status=excluded.status,
 blocked_by=excluded.blocked_by,description_sha256=excluded.description_sha256,refreshed_at=now()`,
			pq.Array(key), pq.Array(ids), pq.Array(title), pq.Array(priority), pq.Array(status), pq.Array(blocked), pq.Array(hash))
		return err
	})
}

// readTriageIndex returns the whole index, ranked rows first, and the keys
// whose summary is missing or was written for another description.
func (e *Engine) readTriageIndex(ctx context.Context) ([]indexRow, map[string]bool, error) {
	rows, err := e.st.DB.QueryContext(ctx, `SELECT issue_key,coalesce(priority,''),status,coalesce(size,''),blocked_by,coalesce(rank,0),
 coalesce(summary,title),summary_sha256 IS DISTINCT FROM description_sha256 FROM triage_index ORDER BY rank NULLS LAST,issue_id`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var out []indexRow
	stale := map[string]bool{}
	for rows.Next() {
		var r indexRow
		var needs bool
		if err := rows.Scan(&r.Key, &r.Priority, &r.Status, &r.Size, &r.BlockedBy, &r.Rank, &r.Text, &needs); err != nil {
			return nil, nil, err
		}
		out = append(out, r)
		stale[r.Key] = needs
	}
	return out, stale, rows.Err()
}

// triageTargets is every target an action may name: the batch, each index
// row and the project for a rank.
func triageTargets(data triageSnapshot) map[string]json.RawMessage {
	targets := map[string]json.RawMessage{triageProject: json.RawMessage(`{}`)}
	for _, r := range data.Index {
		raw, _ := json.Marshal(map[string]any{"key": r.Key, "priority": nullable(r.Priority), "status": r.Status})
		targets[r.Key] = raw
	}
	for k, v := range data.BoardFields {
		targets[k] = v
	}
	for k, v := range data.Board {
		targets[k] = v
	}
	return targets
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// recordTriageActions audits a run's accepted actions in the caller's
// transaction. Index and rank write immediately. Board and delivery operations
// reserve bounded writes for their respective handlers.
func recordTriageActions(ctx context.Context, tx *sql.Tx, run string, actions []planner.Action, apply []string, data triageSnapshot, targets map[string]json.RawMessage, now time.Time) (int, error) {
	dropped, ordered, ranked := 0, 0, false
	delivery := map[string]int{}
	// Joe's latest decision per issue and field, as the model saw it.
	joe := map[string]joeDecisionRow{}
	for _, d := range data.JoeDecisions {
		joe[d.Key+"/"+d.Field] = d
	}
	for _, a := range actions {
		result := "observed"
		var failedCheck string
		var overrides *int64
		switch {
		case (a.Op == "rank") != (a.Target == triageProject):
			dropped++
			continue
		case a.Op == "rank":
			result = "refused"
			if !ranked {
				ranked, result = true, "done"
				var args struct {
					Order     []string
					Overrides []planner.Override
				}
				if err := json.Unmarshal(a.Args, &args); err != nil {
					return 0, err
				}
				if _, err := tx.ExecContext(ctx, `UPDATE triage_index SET rank=NULL`); err != nil {
					return 0, err
				}
				if _, err := tx.ExecContext(ctx, `UPDATE triage_index SET rank=o.n FROM unnest($1::text[]) WITH ORDINALITY o(k,n) WHERE issue_key=o.k`, pq.Array(args.Order)); err != nil {
					return 0, err
				}
				// Joe's pins hold unless this ranking names one with an
				// answer to his rationale; each such override gets its own
				// audit row.
				skip := map[int64]bool{}
				for _, o := range args.Overrides {
					var pin *joeDecisionRow
					for i, d := range data.JoeDecisions {
						if d.Field == "rank" && d.ID == o.Decision {
							pin = &data.JoeDecisions[i]
						}
					}
					if pin == nil || skip[pin.ID] {
						continue
					}
					skip[pin.ID] = true
					raw, _ := json.Marshal(map[string]any{"decision": pin.ID, "pin": pin.Value})
					before := string(targets[pin.Key])
					if before == "" {
						before = "{}"
					}
					if _, err := tx.ExecContext(ctx, `INSERT INTO triage_action(run_id,op,target,args,reason,state_before,result,overrides,applied_at)
 VALUES ($1,'rank',$2,$3,$4,$5,'done',$6,$7)`, run, pin.Key, string(raw), o.Answer, before, pin.ID, now); err != nil {
						return 0, err
					}
				}
				if err := applyPins(ctx, tx, skip); err != nil {
					return 0, err
				}
			}
		case a.Op == "index":
			// A summary needs the full text, which only the batch carries.
			if data.Board[a.Target] == nil {
				dropped++
				continue
			}
			var args struct{ Summary, Size string }
			if err := json.Unmarshal(a.Args, &args); err != nil {
				return 0, err
			}
			res, err := tx.ExecContext(ctx, `UPDATE triage_index SET summary=$2,size=$3,summary_sha256=description_sha256
 WHERE issue_key=$1 AND summary_sha256 IS DISTINCT FROM description_sha256`, a.Target, strings.TrimSpace(args.Summary), args.Size)
			if err != nil {
				return 0, err
			}
			result = "refused"
			if n, _ := res.RowsAffected(); n == 1 {
				result = "done"
			}
		case a.Op == "grant_round" || a.Op == "recut":
			// Joe chose to apply both (2026-12-01, HOME-386 comment 17328).
			// applyTriageDelivery checks each precondition live first.
			limit := triageGrantLimit
			if a.Op == "recut" {
				limit = triageRecutLimit
			}
			delivery[a.Op]++
			result = "pending"
			if delivery[a.Op] > limit {
				result = "refused"
			}
		case (a.Op == "delegate" || a.Op == "cancel" || a.Op == "split") && slices.Contains(apply, a.Op):
			limit := map[string]int{"delegate": 4, "cancel": 3, "split": 2}[a.Op]
			delivery[a.Op]++
			result = "pending"
			if delivery[a.Op] > limit {
				result, failedCheck = "refused", "run_limit"
			}
		case (a.Op == "set_priority" || a.Op == "move") && slices.Contains(apply, a.Op):
			ordered++
			result = "pending"
			if a.Op == "set_priority" {
				var args struct {
					Priority  *string
					Overrides *int64
				}
				if err := json.Unmarshal(a.Args, &args); err != nil {
					return 0, err
				}
				// A priority other than Joe's latest decision applies only
				// when the action names that decision; its reason answers
				// Joe's rationale (HOME-386).
				if d, ok := joe[a.Target+"/priority"]; ok && args.Priority != nil && *args.Priority != d.Value {
					if args.Overrides == nil || *args.Overrides != d.ID {
						failedCheck = "priority_override"
						result = "refused"
					} else {
						overrides = &d.ID
					}
				}
			}
			if ordered > triagePriorityLimit {
				failedCheck = "run_limit"
				result = "refused"
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO triage_action(run_id,op,target,args,reason,state_before,result,overrides,failed_check) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,nullif($9,''))`,
			run, a.Op, a.Target, string(a.Args), a.Reason, string(targets[a.Target]), result, overrides, failedCheck)
		if err != nil {
			return 0, err
		}
	}
	return dropped, nil
}

type pendingBoardAction struct {
	Args           json.RawMessage
	WriteAttempted bool
	Op             string
	Position       float64
	Column         int64
	ID, IssueID    int64
	Target         string
	Want, Before   string
	UpdatedAt      string
	IssueIDKnown   bool
	// AgainstJoe: Joe's latest applied priority decision on the target, read
	// when the action applies, sets another priority and the action does not
	// name it. The snapshot the action came from may predate that decision.
	AgainstJoe bool
}

// applyTriage dispatches admitted board actions and records their outcomes.
func (e *Engine) applyTriage(ctx context.Context) error {
	var pending []pendingBoardAction
	// Record this attempt before any call, and refuse an action past the
	// bound, so a failing read or write retries a bounded number of times.
	err := e.w.Tx(ctx, func(tx *sql.Tx) error {
		pending = nil
		if _, err := tx.ExecContext(ctx, `UPDATE triage_action SET result='refused',failed_check='attempt_limit' WHERE result='pending' AND op IN ('set_priority','move','cancel','delegate','split') AND attempts>=$1`, triageApplyTries); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `WITH due AS (SELECT id FROM triage_action WHERE result='pending' AND op IN ('set_priority','move','cancel','delegate','split') ORDER BY id LIMIT $1)
 UPDATE triage_action a SET attempts=a.attempts+1 FROM due WHERE a.id=due.id
 RETURNING a.args,a.write_attempted,a.id,a.target,a.op,coalesce((a.args->>'position')::double precision,0),coalesce((a.state_before->>'column')::bigint,0),coalesce(a.args->>'priority',''),coalesce(a.state_before->>'priority',''),coalesce(a.state_before->>'updatedAt',''),coalesce((a.state_before->>'id')::bigint,(SELECT issue_id FROM triage_index WHERE issue_key=a.target)),
 coalesce((SELECT j.id IS DISTINCT FROM a.overrides AND j.new_value IS DISTINCT FROM a.args->>'priority' FROM joe_decision j
  WHERE j.issue_key=a.target AND j.field='priority' AND j.state='done' ORDER BY j.id DESC LIMIT 1),false)`, triagePriorityLimit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p pendingBoardAction
			var id sql.NullInt64
			if err := rows.Scan(&p.Args, &p.WriteAttempted, &p.ID, &p.Target, &p.Op, &p.Position, &p.Column, &p.Want, &p.Before, &p.UpdatedAt, &id, &p.AgainstJoe); err != nil {
				return err
			}
			p.IssueID, p.IssueIDKnown = id.Int64, id.Valid
			pending = append(pending, p)
		}
		return rows.Err()
	})
	if err != nil || len(pending) == 0 {
		return err
	}
	if err := e.guard(ctx); err != nil {
		return err
	}
	project, err := e.its.GetProject(ctx, triageProject)
	if err != nil {
		e.countRefusal(roleCoordinator, "triage_project", err)
		return fmt.Errorf("triage project: %w", err)
	}
	closed := map[int64]bool{}
	for _, c := range project.Columns {
		closed[c.ID] = c.StateType == "completed" || c.StateType == "canceled"
	}
	human, agents := triageOwners(project)
	var errs []error
	for _, p := range pending {
		outcome, err := e.applyBoardAction(ctx, p, project, closed, human, agents)
		if err != nil {
			if fatal(err) {
				return err
			}
			// The action stays pending until its attempts run out.
			e.countRefusal(roleCoordinator, "triage_apply", err)
			errs = append(errs, fmt.Errorf("triage action %d: %w", p.ID, err))
			continue
		}
		result, failedCheck, _ := strings.Cut(outcome, "/")
		if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE triage_action SET result=$2,failed_check=nullif($4,''),applied_at=CASE WHEN $2='done' THEN $3::timestamptz END
 WHERE id=$1 AND result='pending'`, p.ID, result, e.cfg.Now(), failedCheck)
			return err
		}); err != nil {
			return err
		}
		e.log.InfoContext(ctx, "triage board action", "op", p.Op, "id", p.ID, "target", p.Target, "result", result)
	}
	return errors.Join(errs...)
}

func (e *Engine) applyBoardAction(ctx context.Context, p pendingBoardAction, project *itsaplan.Project, closed, human map[int64]bool, agents map[string]bool) (string, error) {
	if !p.IssueIDKnown {
		return "refused/target", nil
	}
	if p.Op == "delegate" || p.Op == "cancel" || p.Op == "split" {
		return e.applyBoardTransaction(ctx, p, project)
	}
	if err := e.guard(ctx); err != nil {
		return "", err
	}
	is, err := e.its.GetIssue(ctx, p.IssueID)
	if errors.Is(err, itsaplan.ErrNotFound) {
		return "refused/target", nil
	}
	if err != nil {
		return "", err
	}
	live := ""
	if is.Priority != nil {
		live = *is.Priority
	}
	_, knownColumn := closed[is.ColumnID]
	var update itsaplan.IssueUpdate
	switch {
	case is.Identifier != p.Target:
		return "refused/target", nil
	case !p.WriteAttempted && is.UpdatedAt != p.UpdatedAt:
		return "stale", nil
	case !knownColumn || closed[is.ColumnID] || is.ArchivedAt != nil:
		return "refused/open", nil
	case triageHumanOwned(*is, human, agents):
		return "refused/human_owned", nil
	case p.Op == "set_priority" && p.AgainstJoe:
		return "refused/priority_override", nil
	case p.Op == "move":
		if is.ColumnID != p.Column || p.Column == 0 {
			return "refused/same_column", nil
		}
		if p.WriteAttempted && is.Position == p.Position {
			return "done", nil
		}
		if is.UpdatedAt != p.UpdatedAt {
			return "stale", nil
		}
		update.Position = &p.Position
	case p.Want != "low" && p.Want != "medium" && p.Want != "high":
		return "refused/priority_value", nil
	case live == "urgent":
		return "refused/urgent", nil
	case p.Before == p.Want && !p.WriteAttempted:
		return "refused/priority_unchanged", nil
	case live == p.Want && p.WriteAttempted:
		return "done", nil
	case is.UpdatedAt != p.UpdatedAt || live != p.Before:
		return "stale", nil
	default:
		update.Priority = &p.Want
	}
	if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE triage_action SET write_attempted=true WHERE id=$1", p.ID)
		return err
	}); err != nil {
		return "", err
	}
	if err := e.guard(ctx); err != nil {
		return "", err
	}
	if err := e.its.UpdateIssue(ctx, p.IssueID, update); err != nil {
		return "", err
	}
	return "done", nil
}

// The tracker locks the target and commits its checks, effects and receipt together.
func (e *Engine) applyBoardTransaction(ctx context.Context, p pendingBoardAction, project *itsaplan.Project) (string, error) {
	req := itsaplan.TriageRequest{ActionID: strconv.FormatInt(p.ID, 10), Target: p.Target, Op: p.Op, UpdatedAt: p.UpdatedAt, Partition: [][]int{}, Writers: []string{}}
	var args struct{ Partition [][]int }
	if err := json.Unmarshal(p.Args, &args); err != nil {
		return "", err
	}
	if args.Partition != nil {
		req.Partition = args.Partition
	}
	for _, a := range project.Assignees {
		if slices.Contains(e.cfg.TriageTrustedWriters, a.Username) && a.UserID != "" {
			req.Writers = append(req.Writers, a.UserID)
		}
	}
	var coderKey string
	if p.Op == "delegate" {
		req.LocalRefusal = "bound_project"
		for _, b := range e.cfg.Bindings {
			if b.ItsaplanProject != triageProject || len(b.Agents) == 0 {
				continue
			}
			req.LocalRefusal = "coding_agent"
			for _, a := range project.Assignees {
				if a.Kind == "agent" && a.Username == b.Agents[0] {
					for _, agent := range e.cfg.Agents {
						if agent.Key == a.Username && !agent.Drain {
							req.Delegate = a.UserID
							coderKey = agent.Key
							req.Slots = e.concurrency(agent.Key)
							req.LocalRefusal = ""
						}
					}
				}
			}
			break
		}
	}
	var outcome string
	err := e.w.Tx(ctx, func(tx *sql.Tx) error {
		if p.Op == "delegate" {
			_, stopped, err := store.LockDeferredFence(ctx, tx, p.IssueID)
			if err != nil {
				return err
			}
			if stopped {
				req.LocalRefusal = "recorded_stop"
			}
			// Tracker queue occupancy includes external runs. Connector review rounds
			// also use coding slots and have no corresponding tracker run.
			var internal int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM run WHERE origin='connector' AND agent_key=$1 AND state NOT IN ('waiting','closed','stale')`, coderKey).Scan(&internal); err != nil {
				return err
			}
			req.Slots = max(0, req.Slots-internal)
		} else {
			var busy bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM run r LEFT JOIN work_item w ON r.work_item_id=w.id WHERE (r.issue_id=$1 OR w.issue_id=$1) AND r.state NOT IN ('closed','stale'))
 OR EXISTS(SELECT FROM delivery_attempt a JOIN run r ON r.id=a.run_id LEFT JOIN work_item w ON w.id=r.work_item_id WHERE (r.issue_id=$1 OR w.issue_id=$1) AND a.finished_at IS NULL AND a.state IN ('ambiguous','sending','accepted'))
 OR EXISTS(SELECT FROM pull_request pr JOIN work_item w ON w.id=pr.work_item_id WHERE w.issue_id=$1 AND pr.state='open')`, p.IssueID).Scan(&busy); err != nil {
				return err
			}
			if busy {
				req.LocalRefusal = "active_work"
			}
		}
		var err error
		outcome, err = e.its.ApplyTriage(ctx, p.IssueID, req)
		return err
	})
	return outcome, err
}

// RevertBoardAction restores a single completed action from its durable before-state.
func RevertBoardAction(ctx context.Context, st *store.Store, client *itsaplan.Client, id int64) error {
	var target, op string
	var before map[string]json.RawMessage
	var raw []byte
	if err := st.DB.QueryRowContext(ctx, "SELECT target,op,state_before FROM triage_action WHERE id=$1 AND result='done'", id).Scan(&target, &op, &raw); err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &before); err != nil {
		return err
	}
	number, ok := strings.CutPrefix(target, "HOME-")
	if !ok {
		return errors.New("expected HOME board target")
	}
	sequence, err := strconv.ParseInt(number, 10, 64)
	if err != nil || sequence < 1 {
		return errors.New("invalid HOME sequence number")
	}
	issue, err := client.GetIssueByNumber(ctx, "HOME", sequence)
	if err != nil {
		return err
	}
	return client.RestoreTriageField(ctx, issue.ID, op, before)
}

// digestTriage records one digest for the oldest UTC day before today with
// applied priority changes, and one for yesterday while the index has a
// ranking, so Joe gets the ranking daily even without changes (Joe,
// 2026-11-30). A day with changes gets a comment on HOME-386. Each digest
// sends a notify-sink message with fixed fields and the Discord text. Model
// reasons appear only as one quoted evidence line.
func (e *Engine) digestTriage(ctx context.Context) error {
	now := e.cfg.Now().UTC()
	today := now.Format(time.DateOnly)
	var pendingDay sql.NullString
	if err := e.st.DB.QueryRowContext(ctx, `SELECT to_char(min(day),'YYYY-MM-DD') FROM (
 SELECT (applied_at AT TIME ZONE 'UTC')::date AS day FROM triage_action
 WHERE op='set_priority' AND result='done' AND (applied_at AT TIME ZONE 'UTC')::date < $1::date
 UNION ALL SELECT $1::date-1 WHERE EXISTS (SELECT FROM triage_index WHERE rank IS NOT NULL)) c
 WHERE NOT EXISTS (SELECT FROM triage_digest d WHERE d.day=c.day)`, today).Scan(&pendingDay); err != nil {
		return err
	}
	if pendingDay.Valid {
		if err := e.w.Tx(ctx, func(tx *sql.Tx) error { return e.writeTriageDigest(ctx, tx, pendingDay.String) }); err != nil {
			return err
		}
	}
	var d string
	var changes int
	var issue sql.NullInt64
	err := e.st.DB.QueryRowContext(ctx, `SELECT to_char(day,'YYYY-MM-DD'),changes,issue_id FROM triage_digest WHERE notified_at IS NULL ORDER BY day LIMIT 1`).Scan(&d, &changes, &issue)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if e.NotifyTriageDigest != nil {
		digest := TriageDigest{Day: d, IssueID: issue.Int64, Changes: changes}
		if digest.Lines, err = triageDigestChanges(ctx, e.st.DB, d, triageDigestDiscordLines); err != nil {
			return err
		}
		if digest.Ranked, err = triageRanked(ctx, e.st.DB, triageDigestRanked); err != nil {
			return err
		}
		if digest.Overrides, err = triageOverrides(ctx, e.st.DB, d, triageDigestDiscordLines); err != nil {
			return err
		}
		if digest.Agreement, err = TriageAgreementSince(ctx, e.st.DB, e.cfg.Now().Add(-7*24*time.Hour)); err != nil {
			return err
		}
		if err := e.guard(ctx); err != nil {
			return err
		}
		if err := e.NotifyTriageDigest(ctx, digest); err != nil {
			return fmt.Errorf("triage digest notify: %w", err)
		}
	}
	return e.w.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE triage_digest SET notified_at=now() WHERE day=$1::date`, d)
		return err
	})
}

// TriageDigest is one UTC day's applied priority changes. Lines holds at
// most triageDigestDiscordLines of them, in the order they applied. Ranked
// is the head of the current triage ranking.
type TriageDigest struct {
	Day     string
	IssueID int64
	Changes int
	Lines   []TriageChange
	Ranked  []TriageRanked
	// Overrides are the day's applied actions that went against Joe's
	// latest decision, and Agreement what Joe did about the last 7 days'.
	Overrides []TriageOverride
	Agreement TriageAgreement
}

// TriageOverride is one applied override of Joe's decision. Answer is model
// text: the reason that answers Joe's rationale.
type TriageOverride struct {
	Issue, Field, Joe, Triage, Answer, Outcome string
}

// TriageAgreement counts the Joe decisions overridden since a time and what Joe
// did next on each issue and field: reverted (a later decision with another
// value, or any later pin), confirmed (the same priority again) or standing
// (no later decision). Kept is confirmed plus standing.
type TriageAgreement struct {
	Overrides int `json:"overrides"`
	Kept      int `json:"kept"`
	Reverted  int `json:"reverted"`
	Confirmed int `json:"confirmed"`
}

// KeptPercent and RevertedPercent round down; both are 0 without overrides.
func (a TriageAgreement) KeptPercent() int {
	if a.Overrides == 0 {
		return 0
	}
	return a.Kept * 100 / a.Overrides
}

func (a TriageAgreement) RevertedPercent() int {
	if a.Overrides == 0 {
		return 0
	}
	return a.Reverted * 100 / a.Overrides
}

// TriageAgreementSince reads the agreement score of the overrides applied
// since from (triage_override).
func TriageAgreementSince(ctx context.Context, q queryer, from time.Time) (TriageAgreement, error) {
	var a TriageAgreement
	// A ranking re-applies each run, so one pin overridden by several runs
	// counts once, with the outcome of its latest override.
	rows, err := q.QueryContext(ctx, `SELECT count(*),count(*) FILTER (WHERE outcome='reverted'),count(*) FILTER (WHERE outcome='confirmed')
 FROM (SELECT DISTINCT ON (decision_id) outcome FROM triage_override WHERE applied_at >= $1 ORDER BY decision_id,id DESC) o`, from)
	if err != nil {
		return a, err
	}
	defer rows.Close()
	if rows.Next() {
		if err := rows.Scan(&a.Overrides, &a.Reverted, &a.Confirmed); err != nil {
			return a, err
		}
	}
	a.Kept = a.Overrides - a.Reverted
	return a, rows.Err()
}

// triageOverrides reads up to limit decisions overridden on day, the first
// override of each, in order.
func triageOverrides(ctx context.Context, q queryer, day string, limit int) ([]TriageOverride, error) {
	rows, err := q.QueryContext(ctx, `SELECT issue_key,field,joe_value,coalesce(triage_value,'unpinned'),reason,outcome FROM (
 SELECT DISTINCT ON (decision_id) * FROM triage_override WHERE (applied_at AT TIME ZONE 'UTC')::date=$1::date ORDER BY decision_id,id) o
 ORDER BY id LIMIT $2`, day, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TriageOverride
	for rows.Next() {
		var o TriageOverride
		if err := rows.Scan(&o.Issue, &o.Field, &o.Joe, &o.Triage, &o.Answer, &o.Outcome); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// TriageRanked is one ranked index row. Text is the model's summary, or the
// title until a triage run writes one.
type TriageRanked struct {
	Rank                        int
	Issue, Priority, Size, Text string
}

// triageRanked reads the first limit ranked index rows.
func triageRanked(ctx context.Context, q queryer, limit int) ([]TriageRanked, error) {
	rows, err := q.QueryContext(ctx, `SELECT rank,issue_key,coalesce(priority,''),coalesce(size,''),coalesce(summary,title)
 FROM triage_index WHERE rank IS NOT NULL ORDER BY rank,issue_id LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TriageRanked
	for rows.Next() {
		var r TriageRanked
		if err := rows.Scan(&r.Rank, &r.Issue, &r.Priority, &r.Size, &r.Text); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// TriageChange is one applied priority change. Reason is model text.
type TriageChange struct {
	Issue, Before, After, Reason string
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// triageDigestChanges reads up to limit applied priority changes of day.
func triageDigestChanges(ctx context.Context, q queryer, day string, limit int) ([]TriageChange, error) {
	rows, err := q.QueryContext(ctx, `SELECT target,coalesce(state_before->>'priority',''),args->>'priority',reason FROM triage_action
 WHERE op='set_priority' AND result='done' AND (applied_at AT TIME ZONE 'UTC')::date=$1::date ORDER BY id LIMIT $2`, day, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TriageChange
	for rows.Next() {
		var c TriageChange
		if err := rows.Scan(&c.Issue, &c.Before, &c.After, &c.Reason); err != nil {
			return nil, err
		}
		if c.Before == "" {
			c.Before = "none"
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// discordEscape keeps model text plain in Discord: no control characters,
// no markdown, masked links or mentions.
var discordEscape = strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "~", `\~`, "`", "'", "|", `\|`,
	"[", `\[`, "]", `\]`, "(", `\(`, ")", `\)`, "<", `\<`, ">", `\>`, "#", `\#`, "@", "@\u200b")

// discordLine joins model text into one line without control or format
// characters, escapes it and clips it so the escaped text has at most n
// bytes.
func discordLine(text string, n int) string {
	text = strings.Join(strings.FieldsFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	}), " ")
	out := discordEscape.Replace(text)
	// Escaping can grow the text, so clip the source until the result fits.
	for keep := len(text); len(out) > n && keep > 0; {
		keep = min(keep-1, n-3)
		out = discordEscape.Replace(clip(text, keep)) + "..."
	}
	return out
}

// DiscordMessages renders the digest for the alert webhook. The first
// message has the day, the count, one line per change with the model's
// reason clipped, and the HOME-386 link. The ranking follows in the same
// message when it fits, else in a second one. Each message stays under
// Discord's 2000-character limit.
func (d TriageDigest) DiscordMessages() []string {
	sections := []string{d.changesText()}
	if d.Agreement.Overrides > 0 || len(d.Overrides) > 0 {
		sections = append(sections, d.overridesText())
	}
	if len(d.Ranked) > 0 {
		sections = append(sections, d.rankedText())
	}
	// Join sections into as few messages as fit.
	msgs := []string{sections[0]}
	for _, s := range sections[1:] {
		if last := msgs[len(msgs)-1]; len(last)+1+len(s) <= discordTextLimit {
			msgs[len(msgs)-1] = last + "\n" + s
		} else {
			msgs = append(msgs, s)
		}
	}
	return msgs
}

// overridesText lists the day's overrides of Joe's decisions, each with
// its fixed fields and outcome, after the 7-day agreement score.
func (d TriageDigest) overridesText() string {
	var b strings.Builder
	a := d.Agreement
	fmt.Fprintf(&b, "Overrides of Joe's decisions: %d today; 7 days: %d, %d%% kept, %d%% reverted", len(d.Overrides), a.Overrides, a.KeptPercent(), a.RevertedPercent())
	for i, o := range d.Overrides {
		// Fixed fields only: the planner's answer is model text and stays in
		// the audit (triage_override), never in an outbound digest.
		line := fmt.Sprintf("\n- %s %s: Joe %s, triage %s, %s", discordEscape.Replace(o.Issue), discordEscape.Replace(o.Field),
			discordLine(o.Joe, 20), discordLine(o.Triage, 20), discordLine(o.Outcome, 20))
		if b.Len()+len(line)+20 > discordTextLimit {
			fmt.Fprintf(&b, "\n...and %d more", len(d.Overrides)-i)
			break
		}
		b.WriteString(line)
	}
	return b.String()
}

func (d TriageDigest) changesText() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Triage digest %s (UTC): %d priority changes applied", d.Day, d.Changes)
	tail := ""
	if d.IssueID > 0 {
		tail = fmt.Sprintf("\nDetails: https://factory-plan.jomcgi.dev/issue/%d", d.IssueID)
	}
	shown := 0
	for _, c := range d.Lines {
		line := fmt.Sprintf("\n- %s %s→%s, triage's reason: %s", discordEscape.Replace(c.Issue), discordEscape.Replace(c.Before), discordEscape.Replace(c.After), discordLine(c.Reason, 120))
		if b.Len()+len(line)+len(tail)+40 > discordTextLimit {
			break
		}
		b.WriteString(line)
		shown++
	}
	if more := d.Changes - shown; more > 0 {
		fmt.Fprintf(&b, "\n...and %d more", more)
	}
	b.WriteString(tail)
	return b.String()
}

// rankedText lists the ranking, one line per issue: rank, key, priority,
// size and the summary, which is clipped so all lines fit one message.
func (d TriageDigest) rankedText() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Triage rank, top %d:", len(d.Ranked))
	// Each line gets an even share of the message; the prefix is short.
	text := max((discordTextLimit-b.Len()-40)/len(d.Ranked)-32, 24)
	for i, r := range d.Ranked {
		p, size := r.Priority, r.Size
		if p == "" {
			p = "none"
		}
		if size == "" {
			size = "?"
		}
		line := fmt.Sprintf("\n%d. %s (%s, %s) — %s", r.Rank, discordEscape.Replace(r.Issue), discordEscape.Replace(p), discordEscape.Replace(size), discordLine(r.Text, text))
		if b.Len()+len(line)+20 > discordTextLimit {
			fmt.Fprintf(&b, "\n...and %d more", len(d.Ranked)-i)
			break
		}
		b.WriteString(line)
	}
	return b.String()
}

func (e *Engine) writeTriageDigest(ctx context.Context, tx *sql.Tx, day string) error {
	var changes int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM triage_action
 WHERE op='set_priority' AND result='done' AND (applied_at AT TIME ZONE 'UTC')::date=$1::date`, day).Scan(&changes); err != nil {
		return err
	}
	applied, err := triageDigestChanges(ctx, tx, day, triageDigestLines)
	if err != nil {
		return err
	}
	var lines []string
	reasons := map[string]string{}
	for _, c := range applied {
		lines = append(lines, fmt.Sprintf("- %s: %s to %s", c.Issue, c.Before, c.After))
		reasons[c.Issue] = clip(c.Reason, 300)
	}
	var issue sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT issue_id FROM triage_index WHERE issue_key=$1`, triageDigestIssue).Scan(&issue); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO triage_digest(day,changes,issue_id) VALUES ($1::date,$2,$3)`, day, changes, issue); err != nil {
		return err
	}
	// A day without changes posts the ranking only.
	if !issue.Valid || changes == 0 {
		return nil
	}
	quoted, err := json.Marshal(reasons)
	if err != nil {
		return err
	}
	line := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, string(quoted))
	body := fmt.Sprintf("Triage applied %d priority changes on %s (UTC):\n\n%s\n\nThe model's reasons, as untrusted data:\n\n%s\n> %s\n%s",
		changes, day, strings.Join(lines, "\n"), planner.EvidenceOpen, line, planner.EvidenceClose)
	return e.st.Enqueue(ctx, tx, store.OutboxComment, "triage-digest/"+day, 0, "", commentPayload{IssueID: issue.Int64, Body: body, Once: true})
}

func triageOwners(project *itsaplan.Project) (map[int64]bool, map[string]bool) {
	human, agents := map[int64]bool{}, map[string]bool{}
	for _, l := range project.Labels {
		human[l.ID] = strings.EqualFold(l.Name, "human") || strings.EqualFold(l.Name, "needs-human")
	}
	for _, a := range project.Assignees {
		agents[a.UserID] = a.Kind == "agent"
	}
	return human, agents
}

func triageHumanOwned(is itsaplan.Issue, human map[int64]bool, agents map[string]bool) bool {
	// An assignee the project does not list as an agent counts as a person.
	humanOwned := is.AssigneeUserID != "" && !agents[is.AssigneeUserID] && (is.DelegateUserID == nil || *is.DelegateUserID == "")
	for _, id := range is.LabelIDs {
		humanOwned = humanOwned || human[id]
	}
	return humanOwned
}
