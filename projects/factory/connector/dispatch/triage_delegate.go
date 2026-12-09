package dispatch

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan/criteria"
)

// triageDelegateLimit bounds delegate actions in one run; free coding slots
// bound them again at apply time (triage.md "Allowlist").
const triageDelegateLimit = 16

type pendingDelegate struct {
	ID           int64
	IssueID      int64
	IssueIDKnown bool
	Target       string
	Before       json.RawMessage
}

// delegateTarget is the binding's view of one apply pass: the bound
// project, its column states, the coding agent and its free slots.
type delegateTarget struct {
	project    *itsaplan.Project
	states     map[int64]string
	names      map[int64]string
	agent      string
	delegateID string
	free       int
}

// applyTriageDelegate runs pending delegate actions, best first (Joe,
// 2026-12-06, HOME-1634). Each one reads the issue again and delegates it to
// the binding's coding agent only when every triage.md precondition holds
// now. itsaplan then queues a delegation run, which the claim path takes. The
// model chose only the issue key; every condition is the connector's own
// reading.
func (e *Engine) applyTriageDelegate(ctx context.Context) error {
	var pending []pendingDelegate
	err := e.w.Tx(ctx, func(tx *sql.Tx) error {
		pending = nil
		if _, err := tx.ExecContext(ctx, `UPDATE triage_action SET result='refused'
 WHERE result='pending' AND op='delegate' AND attempts>=$1`, triageApplyTries); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `WITH due AS (SELECT id FROM triage_action
 WHERE result='pending' AND op='delegate' ORDER BY id LIMIT $1)
 UPDATE triage_action a SET attempts=a.attempts+1 FROM due WHERE a.id=due.id
 RETURNING a.id,a.target,coalesce(a.state_before,'{}'),(SELECT issue_id FROM triage_index WHERE issue_key=a.target)`, triageDelegateLimit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p pendingDelegate
			var id sql.NullInt64
			var before []byte
			if err := rows.Scan(&p.ID, &p.Target, &before, &id); err != nil {
				return err
			}
			p.Before, p.IssueID, p.IssueIDKnown = before, id.Int64, id.Valid
			pending = append(pending, p)
		}
		return rows.Err()
	})
	if err != nil || len(pending) == 0 {
		return err
	}
	// RETURNING does not keep the CTE order; apply the model's order.
	slices.SortFunc(pending, func(a, b pendingDelegate) int { return cmp.Compare(a.ID, b.ID) })
	t, why, err := e.readDelegateTarget(ctx)
	if err != nil {
		e.countRefusal(roleCoordinator, "triage_project", err)
		return fmt.Errorf("triage delegate: %w", err)
	}
	var errs []error
	for _, p := range pending {
		result, reason := "refused", why
		if t != nil {
			result, reason, err = e.applyDelegate(ctx, p, t)
		}
		if err != nil {
			if fatal(err) {
				return err
			}
			e.countRefusal(roleCoordinator, "triage_apply", err)
			errs = append(errs, fmt.Errorf("triage action %d: %w", p.ID, err))
			if result == "" {
				continue // The action stays pending until its attempts run out.
			}
		}
		if result == "done" {
			t.free--
		}
		if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE triage_action SET result=$2,applied_at=CASE WHEN $2='done' THEN $3::timestamptz END
 WHERE id=$1 AND result='pending'`, p.ID, result, e.cfg.Now())
			return err
		}); err != nil {
			return err
		}
		// reason is one of the fixed precondition names below, never model text.
		e.log.InfoContext(ctx, "triage delegate action", "id", p.ID, "target", p.Target, "result", result, "why", reason)
	}
	return errors.Join(errs...)
}

// readDelegateTarget reads the bound project of the triage board once per pass.
// A nil target with a reason refuses every pending action.
func (e *Engine) readDelegateTarget(ctx context.Context) (*delegateTarget, string, error) {
	var b *Binding
	for i := range e.cfg.Bindings {
		if e.cfg.Bindings[i].ItsaplanProject == triageProject {
			b = &e.cfg.Bindings[i]
		}
	}
	if b == nil || len(b.Agents) == 0 {
		return nil, "no_binding", nil
	}
	// The first configured agent is the binding's coding agent; later
	// entries accept reassigned runs.
	t := &delegateTarget{agent: b.Agents[0], states: map[int64]string{}, names: map[int64]string{}}
	busy, err := e.st.CountBusyRuns(ctx, t.agent, 0)
	if err != nil {
		return nil, "", err
	}
	t.free = e.concurrency(t.agent) - busy
	if err := e.guard(ctx); err != nil {
		return nil, "", err
	}
	if t.project, err = e.its.GetProject(ctx, b.ItsaplanProject); err != nil {
		return nil, "", err
	}
	if t.project.Project.Key != b.ItsaplanProject {
		return nil, "no_binding", nil
	}
	for _, c := range t.project.Columns {
		t.states[c.ID], t.names[c.ID] = c.StateType, c.Name
	}
	for _, a := range t.project.Assignees {
		// Never resolve a human account with the agent's name.
		if a.Kind == "agent" && a.Username == t.agent {
			t.delegateID = a.UserID
		}
	}
	if t.delegateID == "" {
		return nil, "no_coding_agent", nil
	}
	return t, "", nil
}

// applyDelegate returns the action's result and a fixed precondition name.
func (e *Engine) applyDelegate(ctx context.Context, p pendingDelegate, t *delegateTarget) (string, string, error) {
	if !p.IssueIDKnown {
		return "refused", "not_indexed", nil
	}
	if t.free <= 0 {
		return "refused", "no_free_slot", nil
	}
	if stopped, err := e.st.DeferredStopped(ctx, p.IssueID); err != nil {
		return "", "", err
	} else if stopped {
		return "refused", "stopped", nil
	}
	if err := e.guard(ctx); err != nil {
		return "", "", err
	}
	is, err := e.its.GetIssue(ctx, p.IssueID)
	if errors.Is(err, itsaplan.ErrNotFound) {
		return "refused", "not_found", nil
	}
	if err != nil {
		return "", "", err
	}
	if is.Identifier != p.Target || is.ProjectID != t.project.Project.ID || is.ArchivedAt != nil {
		return "refused", "not_found", nil
	}
	if is.DelegateUserID != nil && *is.DelegateUserID == t.delegateID {
		// A lost response: the delegation already holds.
		return "done", "delegated", nil
	}
	// The model judged the issue in the column the snapshot showed. A board
	// issue records the column ID, an index row the column name.
	var before struct {
		Column *int64
		Status *string
	}
	_ = json.Unmarshal(p.Before, &before)
	if (before.Column != nil && *before.Column != is.ColumnID) || (before.Status != nil && *before.Status != t.names[is.ColumnID]) {
		return "stale", "column_changed", nil
	}
	human, agents := triageOwners(t.project)
	switch {
	case t.states[is.ColumnID] != "unstarted":
		return "refused", "not_todo", nil
	case is.DelegateUserID != nil && *is.DelegateUserID != "":
		return "refused", "has_delegate", nil
	case triageHumanOwned(*is, human, agents):
		return "refused", "human_owned", nil
	case hasLabel(t.project, is, "deferred"):
		return "refused", "deferred", nil
	case !blockersCompleted(is, t.states):
		return "refused", "blocked", nil
	case len(criteria.Parse(is.Description, false)) == 0:
		return "refused", "no_done_when", nil
	}
	// The coding prompt carries the title and the description, so both need
	// a trusted writer. split does not apply yet, so no child has recorded
	// hashes.
	authors, err := e.its.IssueTextAuthors(ctx, is, func(int) error { return e.guard(ctx) })
	if err != nil {
		return "", "", err
	}
	if len(authors) != 2 || !trustedWriter(t.project, authors[0]) || !trustedWriter(t.project, authors[1]) {
		return "refused", "untrusted_text", nil
	}
	// The newest run before the write, so the check after it finds a new one.
	if err := e.guard(ctx); err != nil {
		return "", "", err
	}
	runs, err := e.its.IssueRuns(ctx, is.ID, 0)
	if err != nil {
		return "", "", err
	}
	var newest int64
	for _, r := range runs.Items {
		newest = max(newest, r.ID)
	}
	// "Stops stand": the stop state is read under the issue's stop lock
	// and the writer epoch immediately before the write. A stop that
	// commits later waits for this transaction.
	delegate := t.delegateID
	admitted, err := e.st.WithDecisionFence(ctx, is.ID, func() error {
		if err := e.guard(ctx); err != nil {
			return err
		}
		return e.its.UpdateIssue(ctx, is.ID, itsaplan.IssueUpdate{DelegateUserID: &delegate})
	})
	if err != nil {
		return "", "", err
	}
	if !admitted {
		return "refused", "stopped", nil
	}
	if err := e.guard(ctx); err != nil {
		return "done", "delegated", err
	}
	runs, err = e.its.IssueRuns(ctx, is.ID, 0)
	if err != nil {
		return "done", "delegated", err
	}
	for _, r := range runs.Items {
		if r.ID > newest && r.Trigger == "delegation" && r.Username == t.agent {
			return "done", "delegated", nil
		}
	}
	// itsaplan can still be finishing its enqueue. The delegation holds; the
	// log line lets a person check the run.
	return "done", "run_not_seen", nil
}

func hasLabel(project *itsaplan.Project, is *itsaplan.Issue, name string) bool {
	for _, l := range project.Labels {
		if l.Name == name && slices.Contains(is.LabelIDs, l.ID) {
			return true
		}
	}
	return false
}

// blockersCompleted reports whether every blocked_by issue is in a completed
// column. itsaplan gives each direct blocker's column with the issue.
func blockersCompleted(is *itsaplan.Issue, states map[int64]string) bool {
	for _, l := range is.Links {
		if l.BlockedBy() && (l.Issue.ID <= 0 || states[l.Issue.ColumnID] != "completed") {
			return false
		}
	}
	return true
}
