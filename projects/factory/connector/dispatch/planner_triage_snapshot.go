package dispatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"
	"unicode/utf8"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/planner"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
	"github.com/lib/pq"
)

type triagePR struct {
	Issue  string
	Number int
	Head   string
	Review string
	Checks string
}

const triageFormatVersion = 1

// triageSnapshot is one bounded batch of the open HOME board. Board holds
// at most the schedule's batch of open issues; State and PRs cover only them.
// OpenIssues counts the whole open board, and Index gives every open issue
// in short form, so the planner can weigh the whole board. JoeDecisions
// holds Joe's latest decision per open issue and field, with its rationale
// and age: the strongest evidence (joe_decisions.go).
type triageSnapshot struct {
	FormatVersion int
	Columns       map[int64]string
	Labels        map[int64]string
	Index         []indexRow
	JoeDecisions  []joeDecisionRow
	Board         map[string]json.RawMessage
	OpenIssues    int
	State         json.RawMessage
	PRs           []triagePR
	// Delivery lists the work items at the review-round or rebase bound
	// (HOME-566), then the work items stalled under it (HOME-386), each with
	// its reason; State and PRs cover them too.
	Delivery []triageDelivery
}

// Older stored snapshots identify a delivery item by its key alone.
func (item *triageDelivery) UnmarshalJSON(raw []byte) error {
	if len(raw) > 0 && raw[0] == '"' {
		return json.Unmarshal(raw, &item.Key)
	}
	type fields triageDelivery
	return json.Unmarshal(raw, (*fields)(item))
}

// triageDelivery is one Delivery row. Reason is round_cap or rebase_cap
// for a work item at its bound, or a store.Stalled* reason. Hours is how
// long a stalled work item has waited.
type triageDelivery struct {
	Ops    []string `json:"ops"`
	Key    string   `json:"key"`
	Reason string   `json:"reason"`
	Hours  float64  `json:"hours,omitempty"`
}

// triageDeliveryRows bounds the capped work items one snapshot adds, and
// triageStalledRows the stalled ones.
const (
	triageDeliveryRows = 20
	triageStalledRows  = 15
)

// triageDescriptionBytes bounds one issue description in a triage snapshot.
const triageDescriptionBytes = 2 << 10

// truncateDescription cuts a description to max bytes on a rune boundary.
func truncateDescription(d string, max int) string {
	if len(d) <= max {
		return d
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(d[cut]) {
		cut--
	}
	return d[:cut] + "\n[truncated]"
}

func (e *Engine) scheduleBatch(name string) int {
	for _, s := range e.cfg.PlannerSchedules {
		if s.Name == name {
			return s.Batch()
		}
	}
	return planner.DefaultBatchSize
}

// triageBatch picks at most batch open issues, least recently triaged first.
// An issue's last triage is the newest planner run in 30 days whose stored
// snapshot holds it; an issue not triaged in that time comes first. Ties go to the lower issue
// ID, so successive runs rotate through the whole open board.
func (e *Engine) triageBatch(ctx context.Context, issues []itsaplan.Issue, closed map[int64]bool, batch int) ([]itsaplan.Issue, int, error) {
	rows, err := e.st.DB.QueryContext(ctx, `SELECT k, max(r.started_at) FROM planner_run r,
 jsonb_object_keys(CASE WHEN jsonb_typeof(r.triage_snapshot->'Board')='object' THEN r.triage_snapshot->'Board' ELSE '{}'::jsonb END) k
 WHERE r.triage_snapshot IS NOT NULL AND r.started_at > now() - interval '30 days' GROUP BY k`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	last := map[string]time.Time{}
	for rows.Next() {
		var key string
		var at time.Time
		if err := rows.Scan(&key, &at); err != nil {
			return nil, 0, err
		}
		last[key] = at
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	var open []itsaplan.Issue
	for _, i := range issues {
		if !closed[i.ColumnID] && i.ArchivedAt == nil {
			open = append(open, i)
		}
	}
	sort.SliceStable(open, func(a, b int) bool {
		ta, oka := last[open[a].Identifier]
		tb, okb := last[open[b].Identifier]
		if oka != okb {
			return !oka
		}
		if !ta.Equal(tb) {
			return ta.Before(tb)
		}
		return open[a].ID < open[b].ID
	})
	total := len(open)
	if len(open) > batch {
		open = open[:batch]
	}
	return open, total, nil
}

func (e *Engine) scheduleActions(name string) []string {
	for _, s := range e.cfg.PlannerSchedules {
		if s.Name == name {
			return s.Actions
		}
	}
	return nil
}

func (e *Engine) scheduleInputs(name string) []string {
	for _, s := range e.cfg.PlannerSchedules {
		if s.Name == name {
			return s.Inputs
		}
	}
	return nil
}

// plannerInputs builds the schedule's inputs once per run, stores them on
// the run and returns them as one quoted evidence block. A retried send
// reuses the stored inputs. The inputs come from the connector's own store
// and each is bounded (MaxDeliveryMetricsBytes, MaxReliabilityEvidenceBytes);
// the block is still data.
func (e *Engine) plannerInputs(ctx context.Context, r *plannerRun, inputs []string) (string, error) {
	var raw []byte
	if err := e.st.DB.QueryRowContext(ctx, "SELECT input_snapshot FROM planner_run WHERE run_id=$1", r.ID).Scan(&raw); err != nil {
		return "", err
	}
	if raw == nil {
		data := map[string]json.RawMessage{}
		for _, in := range inputs {
			switch in {
			case planner.InputDeliveryMetrics:
				b := e.binding("homelab")
				if b == nil || b.ItsaplanProject != "HOME" {
					return "", errors.New("missing HOME binding for delivery metrics")
				}
				m, err := e.st.DeliveryMetrics(ctx, store.DeliveryMetricsQuery{
					Project: b.ItsaplanProject, Now: e.cfg.Now(),
					MaxReviewRounds: b.Review.MaxReviewRounds, MaxRebaseRounds: b.Review.MaxRebaseRounds,
				})
				if err != nil {
					return "", err
				}
				enc, err := m.Encode(store.MaxDeliveryMetricsBytes)
				if err != nil {
					return "", err
				}
				data[in] = enc
			case planner.InputReliabilityEvidence:
				b := e.binding("homelab")
				if b == nil || b.ItsaplanProject != "HOME" {
					return "", errors.New("missing HOME binding for reliability evidence")
				}
				ev, err := e.st.ReliabilityEvidence(ctx, store.ReliabilityEvidenceQuery{
					Project: b.ItsaplanProject, Now: e.cfg.Now(),
					MaxReviewRounds: b.Review.MaxReviewRounds, MaxRebaseRounds: b.Review.MaxRebaseRounds,
				})
				if err != nil {
					return "", err
				}
				enc, err := ev.Encode(store.MaxReliabilityEvidenceBytes)
				if err != nil {
					return "", err
				}
				data[in] = enc
			default:
				return "", fmt.Errorf("unknown planner input %q", in)
			}
		}
		var err error
		if raw, err = json.Marshal(data); err != nil {
			return "", err
		}
		// The snapshot's to_judge rows start their judgment window in the
		// same transaction (HOME-1520), so a candidate lapses only after the
		// planner was shown it.
		var shown []string
		if enc, ok := data[planner.InputDeliveryMetrics]; ok {
			if shown, err = store.EscapeKeysToJudge(enc); err != nil {
				return "", err
			}
		}
		if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, "UPDATE planner_run SET input_snapshot=$2 WHERE run_id=$1 AND input_snapshot IS NULL", r.ID, string(raw))
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n == 0 {
				return err
			}
			return store.MarkEscapesShown(ctx, tx, shown, e.cfg.Now())
		}); err != nil {
			return "", err
		}
	}
	// Re-encode JSONB, as for triage, so database normalization cannot unescape a delimiter.
	quoted, err := json.Marshal(json.RawMessage(raw))
	if err != nil {
		return "", err
	}
	return "\n\n" + planner.InputPreamble + "\n" + planner.EvidenceOpen + "\n> " + string(quoted) + "\n" + planner.EvidenceClose, nil
}

func (e *Engine) triageSnapshot(ctx context.Context, message string, batch int) (triageSnapshot, error) {
	s := triageSnapshot{FormatVersion: triageFormatVersion, Board: map[string]json.RawMessage{}}
	b := e.binding("homelab")
	if b == nil || b.ItsaplanProject != "HOME" {
		return s, errors.New("missing HOME triage binding")
	}
	journal := triageRead{engine: e, message: message}
	project, err := readTriage(ctx, &journal, "project", "HOME", func() (*itsaplan.Project, error) { return e.its.GetProject(ctx, "HOME") })
	if err != nil {
		return s, err
	}
	s.Columns = map[int64]string{}
	closed := map[int64]bool{}
	for _, c := range project.Columns {
		s.Columns[c.ID] = c.Name
		closed[c.ID] = c.StateType == "completed" || c.StateType == "canceled"
	}
	s.Labels = map[int64]string{}
	for _, l := range project.Labels {
		s.Labels[l.ID] = l.Name
	}
	issues, err := readTriage(ctx, &journal, "board", "HOME", func() ([]itsaplan.Issue, error) { return e.its.ProjectIssues(ctx, "HOME") })
	if err != nil {
		return s, err
	}
	if err := e.refreshTriageIndex(ctx, issues, closed, s.Columns); err != nil {
		return s, err
	}
	index, needsSummary, err := e.readTriageIndex(ctx)
	if err != nil {
		return s, err
	}
	human, agents := triageOwners(project)
	owned := map[string]bool{}
	for _, issue := range issues {
		owned[issue.Identifier] = triageHumanOwned(issue, human, agents)
	}
	for i := range index {
		index[i].HumanOwned = owned[index[i].Key]
	}
	s.Index = index
	if s.JoeDecisions, err = e.latestJoeDecisions(ctx); err != nil {
		return s, err
	}
	issues, s.OpenIssues, err = e.triageBatch(ctx, issues, closed, batch)
	if err != nil {
		return s, err
	}
	keys := make([]string, 0, len(issues))
	for _, i := range issues {
		keys = append(keys, i.Identifier)
		detail, err := readTriage(ctx, &journal, "issue", fmt.Sprint(i.ID), func() (*itsaplan.Issue, error) { return e.its.GetIssue(ctx, i.ID) })
		if err != nil {
			return s, err
		}
		raw, err := json.Marshal(map[string]any{"key": i.Identifier, "column": i.ColumnID, "priority": i.Priority, "position": i.Position, "assignee": i.AssigneeUserID, "delegate": i.DelegateUserID, "labels": i.LabelIDs, "links": detail.Links, "title": detail.Title, "description": truncateDescription(detail.Description, triageDescriptionBytes), "needsSummary": needsSummary[i.Identifier]})
		if err != nil {
			return s, err
		}
		s.Board[i.Identifier] = raw
	}
	// Work items at the review-round or rebase bound, whatever the batch, so
	// the model can choose grant_round or recut for them (HOME-566).
	drows, err := e.st.DB.QueryContext(ctx, `SELECT w.issue_key,
 CASE WHEN review_rounds >= $1 + granted_rounds THEN 'round_cap' ELSE 'rebase_cap' END
 FROM work_item w WHERE binding_name='homelab' AND state='review'
 AND (review_rounds >= $1 + granted_rounds OR rebase_rounds >= $2) ORDER BY updated_at, w.id LIMIT $3`,
		b.Review.MaxReviewRounds, b.Review.MaxRebaseRounds, triageDeliveryRows)
	if err != nil {
		return s, err
	}
	listed := map[string]bool{}
	for drows.Next() {
		var item triageDelivery
		if err := drows.Scan(&item.Key, &item.Reason); err != nil {
			drows.Close()
			return s, err
		}
		item.Ops = []string{}
		s.Delivery = append(s.Delivery, item)
		listed[item.Key] = true
	}
	drows.Close()
	if err := drows.Err(); err != nil {
		return s, err
	}
	// Work items stalled under the bound: an idle round or refused sends
	// for over an hour. No connector path moves them on (HOME-386).
	stalled, _, err := e.st.StalledDeliveries(ctx, store.StalledDeliveryQuery{
		Project: b.ItsaplanProject, Now: e.cfg.Now(),
		MaxReviewRounds: b.Review.MaxReviewRounds, MaxRebaseRounds: b.Review.MaxRebaseRounds, Limit: triageStalledRows,
	})
	if err != nil {
		return s, err
	}
	for _, r := range stalled {
		if listed[r.Issue] {
			continue
		}
		s.Delivery = append(s.Delivery, triageDelivery{Key: r.Issue, Reason: r.Reason, Hours: r.Hours, Ops: []string{}})
		listed[r.Issue] = true
	}
	// Evaluate the same stored checks for capped and stalled rows. A
	// below-cap recut still requires live evidence of lost review history.
	deliveryIndex := make(map[string]int, len(s.Delivery))
	var deliveryKeys []string
	for i, d := range s.Delivery {
		deliveryIndex[d.Key] = i
		deliveryKeys = append(deliveryKeys, d.Key)
	}
	opsRows, err := e.st.DB.QueryContext(ctx, `SELECT w.issue_key,
 EXISTS (SELECT FROM pull_request p WHERE p.work_item_id=w.id AND p.state='open' AND p.held_since IS NULL AND p.merge_queue_state IS NULL)
 AND NOT EXISTS (SELECT FROM recovery_hold h WHERE h.work_item_id=w.id AND h.state IN ('pending','attested')),
 review_rounds >= $1 AND granted_rounds=0,
 recuts < $2 AND NOT EXISTS (SELECT FROM run r WHERE r.issue_key=w.issue_key AND r.trigger='recut' AND r.created_at > $3)
 FROM work_item w WHERE binding_name='homelab' AND state='review' AND issue_key = ANY($4::text[])`,
		b.Review.MaxReviewRounds, b.Review.MaxRecuts, e.cfg.Now().Add(-triageRecutWindow), pq.Array(deliveryKeys))
	if err != nil {
		return s, err
	}
	for opsRows.Next() {
		var key string
		var available, grant, recut bool
		if err := opsRows.Scan(&key, &available, &grant, &recut); err != nil {
			opsRows.Close()
			return s, err
		}
		item := &s.Delivery[deliveryIndex[key]]
		if available && grant {
			item.Ops = append(item.Ops, "grant_round")
		}
		if available && recut {
			item.Ops = append(item.Ops, "recut")
		}
	}
	opsRows.Close()
	if err := opsRows.Err(); err != nil {
		return s, err
	}
	for _, d := range s.Delivery {
		if s.Board[d.Key] == nil {
			keys = append(keys, d.Key)
		}
	}
	err = e.st.DB.QueryRowContext(ctx, `WITH work AS (SELECT id,issue_key,state,review_rounds,rebase_rounds,ci_fix_rounds,recuts,granted_rounds,stops,stopped_reason,stopped_by FROM work_item WHERE binding_name='homelab' AND issue_key = ANY($1::text[])),
 runs AS (SELECT r.id,r.work_item_id,r.state,r.origin,r.attempt,r.stopped_reason FROM run r JOIN work w ON w.id=r.work_item_id),
 attempts AS (SELECT a.id,a.run_id,a.seq,a.state FROM delivery_attempt a JOIN runs r ON r.id=a.run_id),
 holds AS (SELECT h.id,h.work_item_id,h.state,h.reason FROM recovery_hold h JOIN work w ON w.id=h.work_item_id)
 SELECT json_build_object('work_items',(SELECT json_agg(work) FROM work),'runs',(SELECT json_agg(runs) FROM runs),'attempts',(SELECT json_agg(attempts) FROM attempts),'holds',(SELECT json_agg(holds) FROM holds))`, pq.Array(keys)).Scan(&s.State)
	if err != nil {
		return s, err
	}
	rows, err := e.st.DB.QueryContext(ctx, `SELECT issue_key,number,head_sha FROM pull_request JOIN work_item ON work_item.id=work_item_id
 WHERE binding_name='homelab' AND issue_key = ANY($1::text[]) ORDER BY number`, pq.Array(keys))
	if err != nil {
		return s, err
	}
	defer rows.Close()
	for rows.Next() {
		var pr triagePR
		if err := rows.Scan(&pr.Issue, &pr.Number, &pr.Head); err != nil {
			return s, err
		}
		s.PRs = append(s.PRs, pr)
	}
	if err := rows.Err(); err != nil {
		return s, err
	}
	if len(s.PRs) > 0 && e.gh == nil {
		return s, errors.New("missing GitHub client for triage checks")
	}
	for i := range s.PRs {
		p := &s.PRs[i]
		target := fmt.Sprintf("%s#%d@%s", b.repo(), p.Number, p.Head)
		if check := b.Review.ReviewerCheck; check != nil {
			checks, err := e.gh.ListCheckRunsWithJournal(ctx, b.repo(), p.Head, github.CheckRunFilter{Name: check.Name, AppID: check.AppID}, journal.pages(ctx, "check", target))
			if err := journal.finish(ctx, err); err != nil {
				return s, err
			}
			var newest int64
			for _, c := range checks {
				if c.Name == check.Name && c.AppID == check.AppID && c.ID > newest {
					newest = c.ID
					p.Review = c.Conclusion
				}
			}
		}
		for _, want := range b.Review.RequiredChecks {
			if want.Name == "pr-checks" && want.StatusCreator != "" {
				state, err := e.gh.StatusFrom(ctx, b.repo(), p.Head, want.Name, want.StatusCreator, journal.pages(ctx, "status", target))
				if err := journal.finish(ctx, err); err != nil {
					return s, err
				}
				p.Checks = state
				break
			}
		}
	}
	return s, nil
}

var errTriageRefusal = errors.New("triage read credential refusal limit")

type triageRead struct {
	engine                     *Engine
	message, operation, target string
	started                    bool
}

func (j *triageRead) begin(ctx context.Context, op, target string) error {
	j.operation, j.target, j.started = op, target, false
	err := j.engine.w.Tx(ctx, func(tx *sql.Tx) error {
		var refusals int
		err := tx.QueryRowContext(ctx, `INSERT INTO triage_read(message_id,operation,target,writer_epoch) VALUES ($1,$2,$3,$4)
 ON CONFLICT(message_id,operation,target) DO UPDATE SET attempts=triage_read.attempts+1,writer_epoch=excluded.writer_epoch RETURNING refusals`, j.message, op, target, j.engine.w.Epoch).Scan(&refusals)
		if err == nil && refusals >= outboxAuthMaxTries {
			return errTriageRefusal
		}
		return err
	})
	if err != nil {
		return err
	}
	if err := j.engine.guard(ctx); err != nil {
		return err
	}
	j.started = true
	return nil
}

func (j *triageRead) pages(ctx context.Context, op, target string) func(int) error {
	j.started = false
	return func(page int) error { return j.begin(ctx, op, fmt.Sprintf("%s/page/%d", target, page)) }
}

func (j *triageRead) finish(ctx context.Context, result error) error {
	if !j.started {
		return result
	}
	var gh *github.HTTPError
	refused := j.engine.countRefusal(roleCoordinator, "triage_"+j.operation, result) || (errors.As(result, &gh) && (gh.Status == 401 || gh.Status == 403))
	var streak int
	err := j.engine.w.Tx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `UPDATE triage_read SET refusals=CASE WHEN $4 THEN refusals+1 ELSE 0 END WHERE message_id=$1 AND operation=$2 AND target=$3 RETURNING refusals`, j.message, j.operation, j.target, refused).Scan(&streak)
	})
	if err != nil {
		return err
	}
	if streak >= outboxAuthMaxTries {
		return errTriageRefusal
	}
	return result
}

func readTriage[T any](ctx context.Context, j *triageRead, op, target string, read func() (T, error)) (T, error) {
	if err := j.begin(ctx, op, target); err != nil {
		var zero T
		return zero, err
	}
	value, err := read()
	return value, j.finish(ctx, err)
}
