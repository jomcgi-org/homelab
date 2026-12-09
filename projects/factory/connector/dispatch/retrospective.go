package dispatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/notify"
)

const deliverySchedule = "delivery-retrospective"

func (e *Engine) HasDeliveryRetrospective() bool {
	schedule := e.plannerSchedule(deliverySchedule)
	return schedule.Cron != "" && schedule.Prompt != ""
}

type (
	deliveryRecord struct{ Title, Link string }
	deliveryWindow struct {
		Day              string
		Merges, NeedsJoe int
		JoeLink          string
		Overrides        []string
		Items            []deliveryRecord
	}
)

// deliveryCutoff is the most recent scheduled 00:35 UTC boundary at claim time.
func deliveryCutoff(started time.Time) time.Time {
	const offset = 35 * time.Minute
	return started.UTC().Add(-offset).Truncate(24 * time.Hour).Add(offset)
}

func (e *Engine) deliverySnapshot(ctx context.Context, r *plannerRun) ([]byte, error) {
	var raw []byte
	if err := e.st.DB.QueryRowContext(ctx, "SELECT triage_snapshot FROM planner_run WHERE run_id=$1", r.ID).Scan(&raw); err != nil || raw != nil {
		return raw, err
	}
	end := deliveryCutoff(r.Started)
	start := end.Add(-24 * time.Hour)
	w := deliveryWindow{Day: end.Format(time.DateOnly), JoeLink: "https://factory-plan.jomcgi.dev/factory/HOME"}
	b := e.binding("homelab")
	if e.gh == nil || b == nil || b.repo() != "jomcgi-org/homelab" || b.ItsaplanProject != "HOME" {
		return nil, errors.New("missing HOME delivery binding")
	}
	journal := triageRead{engine: e, message: r.MessageID}
	prs, result := e.gh.MergedSince(ctx, b.repo(), b.BaseBranch, start, journal.pages(ctx, "merged-prs", b.repo()))
	if err := journal.finish(ctx, result); err != nil {
		return nil, err
	}
	seen := map[int]bool{}
	for _, pr := range prs {
		if pr.MergedAt.Before(start) || !pr.MergedAt.Before(end) || seen[pr.Number] {
			continue
		}
		seen[pr.Number] = true
		w.Merges++
		w.Items = append(w.Items, deliveryRecord{pr.Title, fmt.Sprintf("https://github.com/jomcgi-org/homelab/pull/%d", pr.Number)})
	}
	project, err := readTriage(ctx, &journal, "project", "HOME", func() (*itsaplan.Project, error) { return e.its.GetProject(ctx, "HOME") })
	if err != nil {
		return nil, err
	}
	issues, err := readTriage(ctx, &journal, "board", "HOME", func() ([]itsaplan.Issue, error) { return e.its.ProjectIssues(ctx, "HOME") })
	if err != nil {
		return nil, err
	}
	columns := map[int64]string{}
	for _, col := range project.Columns {
		columns[col.ID] = col.Name
	}
	joe := map[string]bool{}
	for _, a := range project.Assignees {
		if a.Kind == "member" && a.UserID != "" && (a.Username == "joe" || a.Username == "joesessions") {
			joe[a.UserID] = true
		}
	}
	done, err := readTriage(ctx, &journal, "done-transitions", w.Day, func() ([]itsaplan.Issue, error) { return e.its.CompletedBefore(ctx, end) })
	if err != nil {
		return nil, err
	}
	for _, i := range done {
		w.Items = append(w.Items, deliveryRecord{i.Title, fmt.Sprintf("https://factory-plan.jomcgi.dev/issue/%d", i.ID)})
	}
	for _, i := range issues {
		link := fmt.Sprintf("https://factory-plan.jomcgi.dev/issue/%d", i.ID)
		if i.ArchivedAt == nil && columns[i.ColumnID] == "Todo" && joe[i.AssigneeUserID] && i.DelegateUserID == nil {
			if w.NeedsJoe == 0 {
				w.JoeLink = link
			}
			w.NeedsJoe++
		}
	}
	overrides, err := triageOverrides(ctx, e.st.DB, start, end, 10)
	if err != nil {
		return nil, err
	}
	for _, o := range overrides {
		w.Overrides = append(w.Overrides, fmt.Sprintf("%s %s (%s)", o.Issue, o.Field, o.Outcome))
	}
	raw, err = json.Marshal(w)
	if err != nil {
		return nil, err
	}
	err = e.w.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE planner_run SET triage_snapshot=$2 WHERE run_id=$1", r.ID, string(raw))
		return err
	})
	return raw, err
}

func (e *Engine) queueDelivery(ctx context.Context, run string, snapshot []byte, message string) error {
	var w deliveryWindow
	if err := json.Unmarshal(snapshot, &w); err != nil {
		return err
	}
	report := notify.Delivery{Day: w.Day, Merges: w.Merges, NeedsJoe: w.NeedsJoe, JoeLink: w.JoeLink, Overrides: w.Overrides}
	var selected []struct {
		Index            *int
		Project, Outcome string
	}
	err := json.Unmarshal([]byte(message), &selected)
	if w.Merges == 0 {
		err = nil // The one-line quiet day has no model-authored fields.
	} else if err == nil {
		seen := map[int]bool{}
		for _, s := range selected {
			if s.Index == nil || *s.Index < 0 || *s.Index >= len(w.Items) {
				err = errors.New("invalid delivery reference")
				break
			}
			if seen[*s.Index] {
				continue
			}
			seen[*s.Index] = true
			report.Items = append(report.Items, notify.DeliveryItem{Project: s.Project, Outcome: s.Outcome, Link: w.Items[*s.Index].Link})
		}
	}
	if err == nil {
		_, err = report.Render()
	}
	var payload *string
	dropped := 0
	if err != nil {
		dropped = 1
	} else {
		raw, err := json.Marshal(report)
		if err != nil {
			return err
		}
		body := string(raw)
		payload = &body
	}
	return e.w.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE planner_run SET processed=true,final_message=NULL,dropped=dropped+$2,
 pending_delivery=$3::jsonb,delivery_retry_at=CASE WHEN $3::jsonb IS NOT NULL THEN now() END
 WHERE run_id=$1 AND NOT processed`, run, dropped, payload)
		return err
	})
}

// Reserve one due report before transport. A lost response or writer restart
// retries the stored payload and its original day key after the reservation.
func (e *Engine) sendPendingDelivery(ctx context.Context) error {
	if e.NotifyDelivery == nil {
		return nil
	}
	var run string
	var raw []byte
	err := e.w.Tx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `UPDATE planner_run SET delivery_retry_at=now()+interval '1 minute'
 WHERE run_id=(SELECT run_id FROM planner_run WHERE delivery_retry_at<=now()
 ORDER BY delivery_retry_at,run_id LIMIT 1)
 RETURNING run_id,pending_delivery`).Scan(&run, &raw)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var report notify.Delivery
	if err := json.Unmarshal(raw, &report); err != nil {
		return err
	}
	if err := e.guard(ctx); err != nil {
		return err
	}
	if err := e.NotifyDelivery(ctx, report.Day, report); err != nil {
		return err
	}
	return e.w.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE planner_run SET pending_delivery=NULL,delivery_retry_at=NULL WHERE run_id=$1", run)
		return err
	})
}
