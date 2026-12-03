package dispatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory-storyboard/publishrule"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

type deferredStart struct {
	Binding, ProjectKey, AgentKey                  string
	IssueID, ProjectID, BacklogID, TodoID, LabelID int64
	StartDate, DelegateID                          string
}

func due(issue itsaplan.Issue, label int64, today string) bool {
	_, err := time.Parse(time.DateOnly, issue.StartDate)
	return err == nil && issue.StartDate <= today && issue.DelegateUserID == nil &&
		issue.ArchivedAt == nil && slices.Contains(issue.LabelIDs, label)
}

// sweepDeferred admits once per issue and start date, recovering an unsupported
// kind after a chart rollback. No run slot is held by this poll.
func (e *Engine) sweepDeferred(ctx context.Context) error {
	var errs []error
	for _, b := range e.cfg.Bindings {
		if err := e.deferProject(ctx, b); err != nil {
			if fatal(err) {
				return err
			}
			e.countRefusal(roleCoordinator, "deferred_poll", err)
			errs = append(errs, fmt.Errorf("deferred %s: %w", b.Name, err))
		}
	}
	return errors.Join(errs...)
}

func (e *Engine) deferProject(ctx context.Context, b Binding) error {
	if err := e.BeginStatusRead(ctx, "deferred/project/"+b.Name); err != nil {
		return err
	}
	project, err := e.its.Project(ctx, b.ItsaplanProject)
	if err != nil {
		return err
	}
	if err := e.BeginStatusRead(ctx, "deferred/board/"+b.Name); err != nil {
		return err
	}
	issues, err := e.its.ProjectIssues(ctx, b.ItsaplanProject)
	if err != nil {
		return err
	}
	// A failed flag update is reported, and never stops deferred starts.
	withheldErr := e.recordWithheld(ctx, b, project, issues)
	if fatal(withheldErr) {
		return withheldErr
	}
	// After the flag writes commit, outside the writer's transaction.
	withheldErr = errors.Join(withheldErr, e.redactStalePlannerSnapshots(ctx))
	if fatal(withheldErr) {
		return withheldErr
	}
	if withheldErr != nil {
		withheldErr = fmt.Errorf("withheld flags: %w", withheldErr)
	}
	return errors.Join(withheldErr, e.enqueueDeferredStarts(ctx, b, project, issues))
}

// enqueueDeferredStarts admits each due deferred issue of the board read.
func (e *Engine) enqueueDeferredStarts(ctx context.Context, b Binding, project *itsaplan.Project, issues []itsaplan.Issue) error {
	p := deferredStart{Binding: b.Name, ProjectKey: b.ItsaplanProject, ProjectID: project.Project.ID}
	for _, label := range project.Labels {
		if label.Name == "deferred" {
			p.LabelID = label.ID
		}
	}
	if p.LabelID == 0 {
		return nil // Bootstrap has not installed the opt-in yet.
	}
	for _, col := range project.Columns {
		if col.Name == "Backlog" && col.StateType == "backlog" {
			p.BacklogID = col.ID
		}
		if col.Name == "Todo" && col.StateType == "unstarted" {
			p.TodoID = col.ID
		}
	}
	// The first configured agent is the binding's coding agent; later entries
	// accept reassigned runs. Never resolve a human account with the same name.
	if len(b.Agents) > 0 {
		p.AgentKey = b.Agents[0]
		for _, a := range project.Assignees {
			if a.Kind == "agent" && a.Username == b.Agents[0] {
				p.DelegateID = a.UserID
			}
		}
	}
	if p.BacklogID == 0 || p.TodoID == 0 || p.DelegateID == "" {
		return errors.New("deferred project lacks Backlog, Todo, coding agent")
	}
	today := e.cfg.Now().UTC().Format(time.DateOnly)
	return e.w.Tx(ctx, func(tx *sql.Tx) error {
		for _, issue := range issues {
			if issue.ProjectID != p.ProjectID || issue.ColumnID != p.BacklogID || !due(issue, p.LabelID, today) {
				continue
			}
			p.IssueID, p.StartDate = issue.ID, issue.StartDate
			key := fmt.Sprintf("deferred/%d/%s", issue.ID, issue.StartDate)
			if err := e.st.EnqueueDeferred(ctx, tx, key, issue.ID, p); err != nil {
				return err
			}
		}
		return nil
	})
}

// archiveReadEvery bounds how long a label change on an archived issue
// goes unseen.
const archiveReadEvery = time.Hour

// Redaction of stale planner snapshots runs in batches of redactBatch
// runs, for at most redactBudget per sweep. A run with 600 open issues takes
// 30 to 100 ms; the rest waits for the next sweep, and those runs fail
// closed meanwhile (HOME-1169_withheld_issues.sql).
const (
	redactBatch  = 10
	redactBudget = 3 * time.Second
)

// redactStalePlannerSnapshots redacts again the planner snapshots that name
// an issue whose withheld flag changed (HOME-1169).
// A run that fails is deferred (HOME-1408) and reported; the sweep goes on
// with the others.
func (e *Engine) redactStalePlannerSnapshots(ctx context.Context) error {
	start := time.Now()
	var errs []error
	for time.Since(start) < redactBudget {
		n, err := e.st.RedactStalePlannerSnapshots(ctx, redactBatch)
		if err != nil {
			errs = append(errs, fmt.Errorf("redact planner snapshots: %w", err))
			if ctx.Err() != nil {
				break
			}
		}
		if n < redactBatch {
			break
		}
	}
	return errors.Join(errs...)
}

// recordWithheld keeps each issue's storyboard withheld flag current for
// factory-db row security (HOME-1169) from the board read. The board's flags
// are written first, in their own transaction, so a new label is recorded
// even when the archive read fails. The project's archived issues are then
// read when the board no longer holds a published key, and at least hourly:
// an archived issue keeps its flag under the reason "archived", and a key
// in neither list, such as an issue moved to another project, is withheld
// as "absent". An empty board read changes nothing.
func (e *Engine) recordWithheld(ctx context.Context, b Binding, project *itsaplan.Project, board []itsaplan.Issue) error {
	rows := withheldIssues(b.ItsaplanProject, project, board)
	if len(rows) == 0 {
		return nil
	}
	if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
		return e.st.RecordIssueWithheld(ctx, tx, rows)
	}); err != nil {
		return err
	}
	keys := make([]string, len(rows))
	for i, r := range rows {
		keys[i] = r.Key
	}
	missing, err := e.st.UnseenIssueKeys(ctx, b.ItsaplanProject, keys)
	if err != nil {
		return err
	}
	now := e.cfg.Now()
	if len(missing) == 0 && now.Sub(e.archiveReadAt[b.Name]) < archiveReadEvery {
		return nil
	}
	if err := e.BeginStatusRead(ctx, "deferred/archived/"+b.Name); err != nil {
		return err
	}
	archived, err := e.its.ArchivedIssues(ctx, b.ItsaplanProject)
	if err != nil {
		return err
	}
	var archivedRows []store.IssueWithheld
	found := map[string]bool{}
	for _, r := range withheldIssues(b.ItsaplanProject, project, archived) {
		if !r.Withheld {
			r.Reason = "archived"
		}
		found[r.Key] = true
		archivedRows = append(archivedRows, r)
	}
	var absent []string
	for _, key := range missing {
		if !found[key] {
			absent = append(absent, key)
		}
	}
	if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
		if err := e.st.RecordIssueWithheld(ctx, tx, archivedRows); err != nil {
			return err
		}
		return e.st.WithholdAbsentIssues(ctx, tx, absent)
	}); err != nil {
		return err
	}
	if e.archiveReadAt == nil {
		e.archiveReadAt = map[string]time.Time{}
	}
	e.archiveReadAt[b.Name] = now
	return nil
}

var issueKey = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+$`)

// withheldIssues applies the storyboard's publish rule to each issue of the
// project on its board. An unknown label ID withholds the issue, as it stops
// the publisher's cycle.
func withheldIssues(projectKey string, project *itsaplan.Project, issues []itsaplan.Issue) []store.IssueWithheld {
	names := make(map[int64]string, len(project.Labels))
	for _, label := range project.Labels {
		names[label.ID] = label.Name
	}
	var rows []store.IssueWithheld
	for _, issue := range issues {
		key := strings.ToUpper(issue.Identifier)
		// The store keeps only key-shaped identifiers; a row security
		// lookup matches them as text.
		if issue.ProjectID != project.Project.ID || !issueKey.MatchString(key) {
			continue
		}
		labels := make([]string, 0, len(issue.LabelIDs))
		unknown := false
		for _, id := range issue.LabelIDs {
			name, ok := names[id]
			unknown = unknown || !ok
			labels = append(labels, name)
		}
		withheld, reason := publishrule.Withheld(projectKey, labels)
		if !withheld && unknown {
			withheld, reason = true, "label:unknown"
		}
		rows = append(rows, store.IssueWithheld{
			Key: key, ID: issue.ID, Withheld: withheld, Reason: reason,
		})
	}
	return rows
}

// deliverDeferred always resends the same server-side receipt key. The API
// transaction commits the comment, move, delegate and run together, so a crash
// either leaves no effects or a receipt that the next delivery can read back.
func (e *Engine) deliverDeferred(ctx context.Context, it *store.OutboxItem) error {
	var p deferredStart
	if err := json.Unmarshal(it.Payload, &p); err != nil {
		return e.st.OutboxAbandon(ctx, e.st.DB, it.ID, err.Error())
	}
	b := e.binding(p.Binding)
	if b == nil || b.ItsaplanProject != p.ProjectKey || len(b.Agents) == 0 || b.Agents[0] != p.AgentKey {
		return e.st.OutboxAbandon(ctx, e.st.DB, it.ID, "deferred binding changed")
	}
	// Journal every attempt and check its stop generation in one transaction,
	// including a retry after a crash before the send.
	var admitted bool
	if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		admitted, err = e.st.AdmitDeferred(ctx, tx, it.ID, p.IssueID)
		return err
	}); err != nil {
		return err
	}
	if !admitted {
		return nil
	}
	if err := e.guard(ctx); err != nil {
		return err
	}
	receipt, err := e.its.StartDeferred(ctx, p.IssueID, itsaplan.DeferredRequest{
		ProjectID: p.ProjectID, StartDate: p.StartDate, DelegateUserID: p.DelegateID,
	})
	if err != nil {
		if errors.Is(err, itsaplan.ErrWIPLimit) {
			// The API rolled back every effect. Capacity is not a delivery
			// failure: wait without consuming the bounded error retry budget.
			// This holds no run slot and survives an arbitrarily long wait.
			return e.w.Tx(ctx, func(tx *sql.Tx) error {
				return e.st.DeferredWait(ctx, tx, it.ID, e.cfg.Now().Add(time.Minute))
			})
		}
		if !fatal(err) && e.refused(ctx, it, err) {
			return e.st.OutboxAbandon(ctx, e.st.DB, it.ID, clip(err.Error(), maxErrorText))
		}
		return err
	}
	// An issue with a delegate is not evidence of a queued run. Only the
	// transaction receipt, with a verified run, can complete this outbox item.
	if receipt == nil || receipt.Key != it.DedupeKey || receipt.RunID <= 0 {
		return errors.New("invalid deferred start receipt")
	}
	err = e.w.Tx(ctx, func(tx *sql.Tx) error { return e.st.OutboxDelivered(ctx, tx, it.ID) })
	if err == nil {
		e.m.DeferredStarted.Inc()
	}
	return err
}
