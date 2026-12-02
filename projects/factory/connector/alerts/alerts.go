// Package alerts files a HOME issue for each alert that keeps firing
// (HOME-1171), so no long alert sits in Discord without an owner.
//
//	Prometheus /api/v1/alerts ──┐
//	ALERTS history (7 d)  ──────┼─> Syncer ──> alert_ticket (factory-db)
//	                            │      │
//	                            │      └─────> itsaplan: create, label, comment
//
// An alert's identity is all of its labels. Once it has fired for MinFiring
// in total within Window, the syncer files one issue in Todo with the
// Alerts label, no assignee and no delegate. It finds an earlier issue by a
// marker in the description first, so a lost create never files twice.
// When the alert has not fired for ResolveAfter it comments once; when it
// fires again it comments once more. A flapping alert gets at most one
// comment per NoticeGap, which reports its state at that time. It never
// closes an issue.
package alerts

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/tracing"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
)

// Tracker is the part of the itsaplan client the syncer uses.
type Tracker interface {
	GetProject(ctx context.Context, key string) (*itsaplan.Project, error)
	SearchIssues(ctx context.Context, project, marker string) ([]itsaplan.Issue, error)
	GetIssue(ctx context.Context, id int64) (*itsaplan.Issue, error)
	CreateIssue(ctx context.Context, project string, in itsaplan.NewIssue) (*itsaplan.Issue, error)
	AddIssueLabels(ctx context.Context, project string, issueID int64, labelIDs ...int64) error
	Comment(ctx context.Context, issueID int64, body string) error
	HasComment(ctx context.Context, issueID int64, body string, beforePage func(int) error) (bool, error)
}

// Source reads firing alerts and their history.
type Source interface {
	Firing(ctx context.Context) ([]Alert, error)
	FiringTime(ctx context.Context, window time.Duration) (map[string]time.Duration, error)
}

// Config sets what the syncer files and when.
type Config struct {
	Project      string        // itsaplan project key, HOME
	Label        string        // label added to each new issue, Alerts
	MinFiring    time.Duration // total firing time that files an issue
	Window       time.Duration // history the total covers, at most Prometheus retention
	ResolveAfter time.Duration // quiet time before the resolve comment
	MaxWrites    int           // tracker writes per pass
	NoticeGap    time.Duration // least time between two comments on one issue
	GrafanaURL   string        // base of the Explore links
}

// Syncer runs one pass per interval.
type Syncer struct {
	DB     *sql.DB
	Plan   Tracker
	Source Source
	Log    *slog.Logger
	Now    func() time.Time
	Config
}

// Fingerprint is a short, stable hash of an alert key.
func Fingerprint(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:8])
}

// Marker is the description line that finds an alert's issue.
func Marker(fingerprint string) string { return "factory-alert-" + fingerprint }

// Run passes until ctx ends. A failed pass is logged and retried next interval.
func (s *Syncer) Run(ctx context.Context, every time.Duration) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if err := s.Pass(ctx); err != nil && ctx.Err() == nil {
			s.Log.WarnContext(ctx, "alert tickets pass failed", "error", err)
		}
		timer.Reset(every)
	}
}

type row struct {
	fingerprint, alertname string
	labels                 map[string]string
	lastFiring             time.Time
	issueID                sql.NullInt64
	issueKey               sql.NullString
	labeled                bool
	state, noticed         string
	notice                 sql.NullString
	noticeAt, lastNotice   sql.NullTime
}

// current is a firing alert with its total firing time.
type current struct {
	alert  Alert
	firing time.Duration
}

// Pass reads the firing alerts once and makes at most MaxWrites tracker writes.
func (s *Syncer) Pass(ctx context.Context) (err error) {
	ctx, span := tracing.StartAlertTickets(ctx)
	defer func() { tracing.FinishPoll(ctx, span, err) }()

	firing, err := s.Source.Firing(ctx)
	if err != nil {
		return err
	}
	history, err := s.Source.FiringTime(ctx, s.Window)
	if err != nil {
		return err
	}
	now := s.Now()
	live := make(map[string]current, len(firing))
	for _, a := range firing {
		key := Key(a.Labels)
		total := history[key]
		if !a.ActiveAt.IsZero() {
			total = max(total, now.Sub(a.ActiveAt))
		}
		fp := Fingerprint(key)
		live[fp] = current{alert: a, firing: total}
		labels, err := json.Marshal(a.Labels)
		if err != nil {
			return err
		}
		if _, err := s.DB.ExecContext(ctx, `INSERT INTO alert_ticket(fingerprint,alertname,labels,last_firing_at) VALUES($1,$2,$3,$4)
 ON CONFLICT(fingerprint) DO UPDATE SET last_firing_at=excluded.last_firing_at,labels=excluded.labels,updated_at=now()`,
			fp, a.Name(), labels, now); err != nil {
			return err
		}
	}
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM alert_ticket WHERE issue_id IS NULL AND last_firing_at<$1`, now.Add(-s.Window)); err != nil {
		return err
	}
	rows, err := s.load(ctx)
	if err != nil {
		return err
	}
	p := &pass{Syncer: s, now: now}
	var errs []error
	for _, r := range rows {
		if p.writes >= s.MaxWrites {
			tracing.Observe(ctx, "alert_tickets.write_cap")
			break
		}
		if ctx.Err() != nil {
			break
		}
		c, isFiring := live[r.fingerprint]
		// One failing alert must not hold back the others.
		if err := p.step(ctx, r, c, isFiring); err != nil {
			errs = append(errs, fmt.Errorf("alert %s: %w", r.fingerprint, err))
		}
	}
	// One line per pass shows the syncer runs and what it saw; traces of
	// quiet passes are sampled away.
	qualifying, longest, longestName := 0, time.Duration(0), ""
	for _, c := range live {
		if c.firing >= s.MinFiring {
			qualifying++
		}
		if c.firing > longest {
			longest, longestName = c.firing, c.alert.Name()
		}
	}
	s.Log.InfoContext(ctx, "alert tickets pass", "firing", len(live), "qualifying", qualifying,
		"writes", p.writes, "errors", len(errs), "longest", longestName, "longest_hours", int(longest.Hours()))
	return errors.Join(append(errs, ctx.Err())...)
}

func (s *Syncer) load(ctx context.Context) ([]row, error) {
	rs, err := s.DB.QueryContext(ctx, `SELECT fingerprint,alertname,labels,last_firing_at,issue_id,issue_key,labeled,state,noticed,notice,notice_at,last_notice_at
 FROM alert_ticket ORDER BY last_firing_at DESC, fingerprint`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []row
	for rs.Next() {
		var r row
		var labels []byte
		if err := rs.Scan(&r.fingerprint, &r.alertname, &labels, &r.lastFiring, &r.issueID, &r.issueKey, &r.labeled, &r.state, &r.noticed, &r.notice, &r.noticeAt, &r.lastNotice); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(labels, &r.labels); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rs.Err()
}

type pass struct {
	*Syncer
	now     time.Time
	writes  int
	project *itsaplan.Project
}

func (p *pass) step(ctx context.Context, r row, c current, isFiring bool) error {
	if !r.issueID.Valid {
		if isFiring && c.firing >= p.MinFiring {
			return p.file(ctx, r, c)
		}
		return nil
	}
	if !r.labeled {
		if err := p.label(ctx, r); err != nil {
			return err
		}
	}
	if r.notice.Valid {
		return p.notify(ctx, r)
	}
	state := r.state
	switch {
	case isFiring:
		state = "firing"
	case p.now.Sub(r.lastFiring) >= p.ResolveAfter:
		state = "resolved"
	}
	if state != r.state {
		if _, err := p.DB.ExecContext(ctx, `UPDATE alert_ticket SET state=$2,updated_at=now() WHERE fingerprint=$1`, r.fingerprint, state); err != nil {
			return err
		}
		r.state = state
	}
	if r.state == r.noticed {
		return nil
	}
	if r.lastNotice.Valid && p.now.Sub(r.lastNotice.Time) < p.NoticeGap {
		tracing.Observe(ctx, "alert_tickets.notice_held", attribute.String("alert.fingerprint", r.fingerprint))
		return nil
	}
	return p.begin(ctx, r, r.state)
}

func (p *pass) getProject(ctx context.Context) (*itsaplan.Project, error) {
	if p.project == nil {
		project, err := p.Plan.GetProject(ctx, p.Project)
		if err != nil {
			return nil, err
		}
		p.project = project
	}
	return p.project, nil
}

// file adopts the issue that carries the marker, or creates one.
func (p *pass) file(ctx context.Context, r row, c current) error {
	project, err := p.getProject(ctx)
	if err != nil {
		return err
	}
	marker := Marker(r.fingerprint)
	hits, err := p.Plan.SearchIssues(ctx, p.Project, marker)
	if err != nil {
		return err
	}
	var filed *itsaplan.Issue
	for _, hit := range hits {
		is, err := p.Plan.GetIssue(ctx, hit.ID)
		if err != nil {
			return err
		}
		if is.ProjectID == project.Project.ID && strings.Contains(is.Description, "<!-- "+marker+" -->") {
			filed = is
			break
		}
	}
	outcome := "adopted"
	if filed == nil {
		todo := int64(0)
		for _, col := range project.Columns {
			if strings.EqualFold(col.Name, "Todo") {
				todo = col.ID
			}
		}
		if todo == 0 {
			return errors.New("project has no Todo column")
		}
		p.writes++
		filed, err = p.Plan.CreateIssue(ctx, p.Project, itsaplan.NewIssue{
			Title:       Title(c.alert),
			Description: p.Description(c.alert, r.fingerprint, c.firing),
			Priority:    priority(c.alert),
			ColumnID:    todo,
		})
		if err != nil {
			return err
		}
		outcome = "created"
	}
	if _, err := p.DB.ExecContext(ctx, `UPDATE alert_ticket SET issue_id=$2,issue_key=$3,state='firing',noticed='firing',updated_at=now() WHERE fingerprint=$1`,
		r.fingerprint, filed.ID, filed.Identifier); err != nil {
		return err
	}
	tracing.Observe(ctx, "alert_tickets."+outcome,
		attribute.String("alert.fingerprint", r.fingerprint),
		attribute.String("alert.name", r.alertname),
		attribute.String("issue.key", filed.Identifier))
	p.Log.InfoContext(ctx, "alert issue "+outcome, "alert", r.alertname, "fingerprint", r.fingerprint, "issue", filed.Identifier)
	r.issueID = sql.NullInt64{Int64: filed.ID, Valid: true}
	r.issueKey = sql.NullString{String: filed.Identifier, Valid: true}
	return p.label(ctx, r)
}

// label adds the configured label to the issue, keeping its other labels.
func (p *pass) label(ctx context.Context, r row) error {
	project, err := p.getProject(ctx)
	if err != nil {
		return err
	}
	id := int64(0)
	for _, l := range project.Labels {
		if l.Name == p.Label {
			id = l.ID
		}
	}
	if id == 0 {
		// The itsaplan bootstrap creates the label. Retry on a later pass.
		p.Log.WarnContext(ctx, "alert issue label missing", "label", p.Label, "issue", r.issueKey.String)
		return nil
	}
	is, err := p.Plan.GetIssue(ctx, r.issueID.Int64)
	if err != nil {
		return err
	}
	if !slices.Contains(is.LabelIDs, id) {
		// Adds the label and keeps any other, even one added meanwhile.
		p.writes++
		if err := p.Plan.AddIssueLabels(ctx, p.Project, is.ID, id); err != nil {
			return err
		}
	}
	_, err = p.DB.ExecContext(ctx, `UPDATE alert_ticket SET labeled=true,updated_at=now() WHERE fingerprint=$1`, r.fingerprint)
	return err
}

// begin records the notice before its comment is sent.
func (p *pass) begin(ctx context.Context, r row, notice string) error {
	if _, err := p.DB.ExecContext(ctx, `UPDATE alert_ticket SET notice=$2,notice_at=$3,updated_at=now() WHERE fingerprint=$1 AND notice IS NULL`,
		r.fingerprint, notice, p.now); err != nil {
		return err
	}
	r.notice = sql.NullString{String: notice, Valid: true}
	r.noticeAt = sql.NullTime{Time: p.now, Valid: true}
	return p.notify(ctx, r)
}

// notify sends the pending notice once. The body depends only on stored
// fields, so a retry after a lost send finds the first comment.
func (p *pass) notify(ctx context.Context, r row) error {
	body := Notice(r.notice.String, r.fingerprint, r.noticeAt.Time, p.ResolveAfter)
	sent, err := p.Plan.HasComment(ctx, r.issueID.Int64, body, nil)
	if err != nil {
		return err
	}
	if !sent {
		p.writes++
		if err := p.Plan.Comment(ctx, r.issueID.Int64, body); err != nil {
			return err
		}
	}
	if _, err := p.DB.ExecContext(ctx, `UPDATE alert_ticket SET noticed=notice,last_notice_at=$3,notice=NULL,notice_at=NULL,updated_at=now() WHERE fingerprint=$1 AND notice=$2`,
		r.fingerprint, r.notice.String, p.now); err != nil {
		return err
	}
	tracing.Observe(ctx, "alert_tickets."+r.notice.String,
		attribute.String("alert.fingerprint", r.fingerprint),
		attribute.String("issue.key", r.issueKey.String))
	return nil
}

// Notice is the comment for a resolve or a new firing.
func Notice(kind, fingerprint string, at time.Time, quiet time.Duration) string {
	stamp := at.UTC().Format(time.RFC3339)
	var text string
	if kind == "resolved" {
		text = fmt.Sprintf("The alert resolved: it did not fire for %s before %s. The connector does not close this issue. Close it when the cause is fixed.", minutes(quiet), stamp)
	} else {
		text = fmt.Sprintf("The alert is firing again as of %s.", stamp)
	}
	return fmt.Sprintf("%s\n\n<!-- %s %s %d -->", text, Marker(fingerprint), kind, at.Unix())
}

func hours(d time.Duration) string { return fmt.Sprintf("%.0f hours", d.Hours()) }

func minutes(d time.Duration) string { return fmt.Sprintf("%.0f minutes", d.Minutes()) }

func priority(a Alert) string {
	if a.Labels["severity"] == "critical" {
		return "high"
	}
	return "medium"
}

func summary(a Alert) string {
	if s := strings.TrimSpace(a.Annotations["summary"]); s != "" {
		return s
	}
	return a.Name()
}

// Title states the outcome in 70 characters or fewer.
func Title(a Alert) string {
	title := "Fix the alert: " + strings.Join(strings.Fields(summary(a)), " ")
	if utf8.RuneCountInString(title) <= 70 {
		return title
	}
	return string([]rune(title)[:69]) + "…"
}

// Description holds the alert's summary, query, runbook and links. It has
// no fenced block, so the goal check reads it as plain text.
func (s *Syncer) Description(a Alert, fingerprint string, firing time.Duration) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Problem:** %s. The alert fired for about %s in total in the last %s.", strings.TrimSuffix(summary(a), "."), hours(firing), hours(s.Window))
	if !a.ActiveAt.IsZero() {
		fmt.Fprintf(&b, " Its current firing started at %s.", a.ActiveAt.UTC().Format(time.RFC3339))
	}
	b.WriteString("\n\n")
	if d := strings.TrimSpace(a.Annotations["description"]); d != "" {
		b.WriteString(d + "\n\n")
	}
	if v := strings.TrimSpace(a.Annotations["action"]); v != "" {
		fmt.Fprintf(&b, "**Action:** %s\n\n", v)
	}
	keys := make([]string, 0, len(a.Labels))
	for k := range a.Labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	labels := make([]string, 0, len(keys))
	for _, k := range keys {
		labels = append(labels, fmt.Sprintf("`%s=%s`", k, strings.ReplaceAll(a.Labels[k], "`", "'")))
	}
	fmt.Fprintf(&b, "**Labels:** %s\n\n", strings.Join(labels, ", "))
	if g := strings.TrimSpace(a.Annotations["graph"]); g != "" {
		fmt.Fprintf(&b, "**Graph:** `%s`", strings.ReplaceAll(g, "`", "'"))
		if t := a.Annotations["threshold"]; t != "" {
			fmt.Fprintf(&b, " (threshold %s)", t)
		}
		if link := s.explore(g); link != "" {
			fmt.Fprintf(&b, ", [open in Grafana](%s)", link)
		}
		b.WriteString("\n\n")
	}
	if rb := strings.TrimSpace(a.Annotations["runbook"]); rb != "" {
		fmt.Fprintf(&b, "**Runbook:** %s\n\n", rb)
	}
	if link := s.explore(alertsQuery(a.Labels)); link != "" {
		fmt.Fprintf(&b, "**Alert history:** [ALERTS series in Grafana](%s)\n\n", link)
	}
	b.WriteString("The connector filed this issue because the alert fired for more than " + hours(s.MinFiring) +
		" (HOME-1171). It comments when the alert resolves or fires again, and never closes the issue.\n\n")
	fmt.Fprintf(&b, "<!-- %s -->", Marker(fingerprint))
	return b.String()
}

func alertsQuery(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		v, _ := json.Marshal(labels[k])
		parts = append(parts, k+"="+string(v))
	}
	return "ALERTS{" + strings.Join(parts, ",") + "}"
}

// explore links Grafana Explore to the query over the last 7 days. The
// datasource UID is the one provisioned in platform-factory/grafana.
func (s *Syncer) explore(expr string) string {
	if s.GrafanaURL == "" || expr == "" {
		return ""
	}
	pane := map[string]any{
		"datasource": "prometheus",
		"queries": []map[string]any{{
			"refId":      "A",
			"datasource": map[string]string{"type": "prometheus", "uid": "prometheus"},
			"expr":       expr,
			"range":      true,
		}},
		"range": map[string]string{"from": "now-7d", "to": "now"},
	}
	panes, err := json.Marshal(map[string]any{"a": pane})
	if err != nil {
		return ""
	}
	link := strings.TrimRight(s.GrafanaURL, "/") + "/explore?" + url.Values{
		"orgId": {"1"}, "schemaVersion": {"1"}, "panes": {string(panes)},
	}.Encode()
	if len(link) > 2048 {
		return ""
	}
	return link
}
