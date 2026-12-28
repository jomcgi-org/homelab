// invariant: HOME-1741-1

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/intsec"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

const (
	defaultRepoOwner   = "jomcgi-org"
	defaultRepoName    = "homelab"
	defaultRepoFull    = "jomcgi-org/homelab"
	defaultBaseBranch  = "main"
	defaultHomeProject = "HOME"
	maxLiveHTTPBytes   = 4 << 20
)

// authorRunnerEditorAtespaces lists the atespaces where author-runner holds
// Substrate editor permission (excluding Bosun atespaces where it holds
// read-only viewer permission for HPA actor census).
var authorRunnerEditorAtespaces = map[string]struct{}{
	"factory-r-homelab":         {},
	"factory-r-homelab-planner": {},
	"factory-fable":             {},
	"factory-arbiter":           {},
	"factory-memory-audit":      {},
	"storyboard-agent":          {},
	"pilot-systrap":             {},
	"t3-operator":               {},
}

func filterAuthorRunnerSweepAtespaces(atespaces []string) []string {
	out := make([]string, 0, len(atespaces))
	seen := make(map[string]struct{}, len(atespaces))
	for _, sp := range atespaces {
		sp = strings.TrimSpace(sp)
		if sp == "" {
			continue
		}
		if _, ok := authorRunnerEditorAtespaces[sp]; !ok {
			continue
		}
		if _, dup := seen[sp]; dup {
			continue
		}
		seen[sp] = struct{}{}
		out = append(out, sp)
	}
	return out
}

// --- ActiveGrantLister for SweepOrphanActors (author-runner & intsec-runner) -

type httpActiveGrantLister struct {
	BaseURL    string
	TokenFile  string
	HTTPClient *http.Client
}

var _ schedules.ActiveGrantLister = (*httpActiveGrantLister)(nil)

func (l *httpActiveGrantLister) ListActiveGrants(ctx context.Context, atespace string) ([]schedules.ActiveGrant, error) {
	base := strings.TrimRight(strings.TrimSpace(l.BaseURL), "/")
	if base == "" {
		return nil, errors.New("active grants lister: artifacts url not configured")
	}
	endpoint := base + "/internal/v1/grants?atespace=" + url.QueryEscape(strings.TrimSpace(atespace))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if l.TokenFile != "" {
		raw, err := os.ReadFile(l.TokenFile)
		if err != nil {
			return nil, fmt.Errorf("read artifacts token: %w", err)
		}
		if tok := strings.TrimSpace(string(raw)); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	hc := l.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxLiveHTTPBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("list active grants HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var payload struct {
		Grants []schedules.ActiveGrant `json:"grants"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decode active grants: %w", err)
	}
	return payload.Grants, nil
}

// --- Shared GitHub & Itsaplan REST Helpers for Author-Apply Passes ----------

type liveGitHubREST struct {
	BaseURL    string
	Tokens     author.TokenSource
	HTTPClient *http.Client
}

func (g *liveGitHubREST) doJSON(ctx context.Context, repo, method, relPath string, out any) error {
	base := strings.TrimRight(strings.TrimSpace(g.BaseURL), "/")
	if base == "" {
		base = "https://api.github.com"
	}
	req, err := http.NewRequestWithContext(ctx, method, base+relPath, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if g.Tokens != nil {
		tok, err := g.Tokens.Token(ctx, repo)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	hc := g.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxLiveHTTPBytes))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("github %s %s: HTTP %d: %s", method, relPath, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode github %s: %w", relPath, err)
		}
	}
	return nil
}

type liveItsaplanREST struct {
	BaseURL    string
	APIKeyFile string
	HTTPClient *http.Client
}

func (c *liveItsaplanREST) doJSON(ctx context.Context, method, relPath string, reqBody, respOut any) error {
	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if base == "" {
		return errors.New("itsaplan: base url not configured")
	}
	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+relPath, bodyReader)
	if err != nil {
		return err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if c.APIKeyFile != "" {
		raw, err := os.ReadFile(c.APIKeyFile)
		if err != nil {
			return fmt.Errorf("itsaplan read key %s: %w", c.APIKeyFile, err)
		}
		if key := strings.TrimSpace(string(raw)); key != "" {
			req.Header.Set("x-api-key", key)
		}
	}
	hc := c.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxLiveHTTPBytes))
	if err != nil {
		return err
	}
	if err := conflict.WrapHTTPStatus(resp.StatusCode, "itsaplan "+method+" "+relPath, strings.TrimSpace(string(raw))); err != nil {
		return err
	}
	if respOut != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, respOut); err != nil {
			return fmt.Errorf("itsaplan decode %s: %w", relPath, err)
		}
	}
	return nil
}

// --- 1. GitHubReconciler (10m missed-webhook recovery for PRReviewWorkflow) --

type workflowStarter interface {
	SignalWithStartWorkflow(ctx context.Context, workflowID, signalName string, signalArg any, options client.StartWorkflowOptions, workflow any, workflowArgs ...any) (client.WorkflowRun, error)
	ExecuteWorkflow(ctx context.Context, options client.StartWorkflowOptions, workflow any, args ...any) (client.WorkflowRun, error)
}

type workflowCounter interface {
	CountWorkflow(ctx context.Context, request *workflowservice.CountWorkflowExecutionsRequest) (*workflowservice.CountWorkflowExecutionsResponse, error)
}

type liveGitHubReconciler struct {
	GitHub   *liveGitHubREST
	Temporal workflowStarter
	Owner    string
	Repo     string
}

var _ schedules.GitHubReconciler = (*liveGitHubReconciler)(nil)

// groupRef is the branch of a merge group. It names the PR that the group adds.
var groupRef = regexp.MustCompile(`^refs/heads/gh-readonly-queue/[^ ]+/pr-([1-9][0-9]*)-[0-9a-f]{40}$`)

// groupsWithoutCheck maps the PR of each merge group that has no review check to
// the commit of the group. Such a group stops the merge queue, and GitHub sends
// its webhook only once.
func (r *liveGitHubReconciler) groupsWithoutCheck(ctx context.Context, owner, repo string) (map[int]string, error) {
	root := fmt.Sprintf("/repos/%s/%s", url.PathEscape(owner), url.PathEscape(repo))
	var refs []struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := r.GitHub.doJSON(ctx, owner+"/"+repo, http.MethodGet, root+"/git/matching-refs/heads/gh-readonly-queue/", &refs); err != nil {
		return nil, err
	}
	groups := map[int]string{}
	for _, ref := range refs {
		m := groupRef.FindStringSubmatch(ref.Ref)
		if m == nil {
			continue
		}
		var checks struct {
			TotalCount int `json:"total_count"`
		}
		p := fmt.Sprintf("%s/commits/%s/check-runs?check_name=%s", root, ref.Object.SHA, url.QueryEscape(review.DefaultCheckName))
		if err := r.GitHub.doJSON(ctx, owner+"/"+repo, http.MethodGet, p, &checks); err != nil {
			return nil, err
		}
		if checks.TotalCount == 0 {
			number, _ := strconv.Atoi(m[1])
			groups[number] = ref.Object.SHA
		}
	}
	return groups, nil
}

func (r *liveGitHubReconciler) ReconcileGitHub(ctx context.Context, bucket, _ string) (schedules.ControlPlanePassResult, error) {
	if r.GitHub == nil {
		return schedules.ControlPlanePassResult{}, errors.New("github-reconcile: github client not configured")
	}
	owner, repo := r.Owner, r.Repo
	if owner == "" {
		owner = defaultRepoOwner
	}
	if repo == "" {
		repo = defaultRepoName
	}
	var pulls []struct {
		Number int  `json:"number"`
		Draft  bool `json:"draft"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
		UpdatedAt time.Time `json:"updated_at"`
	}
	p := fmt.Sprintf("/repos/%s/%s/pulls?state=open&per_page=100", url.PathEscape(owner), url.PathEscape(repo))
	if err := r.GitHub.doJSON(ctx, owner+"/"+repo, http.MethodGet, p, &pulls); err != nil {
		return schedules.ControlPlanePassResult{}, err
	}
	res := schedules.ControlPlanePassResult{
		PassName:       schedules.PassGitHubReconcile,
		Bucket:         bucket,
		Status:         "completed",
		ItemsProcessed: len(pulls),
	}
	if r.Temporal == nil {
		return res, nil
	}
	// The PRs get their signals also when GitHub does not show the merge queue.
	groups, groupsErr := r.groupsWithoutCheck(ctx, owner, repo)
	for _, pr := range pulls {
		headSHA := strings.TrimSpace(pr.Head.SHA)
		if pr.Number <= 0 || headSHA == "" {
			res.ItemsSkipped++
			continue
		}
		wfID := workflows.PRReviewWorkflowID(owner, repo, pr.Number)
		sig := workflows.PRHeadSignal{
			HeadSHA:    headSHA,
			DeliveryID: fmt.Sprintf("reconcile-%s-%d-%s", bucket, pr.Number, headSHA[:min(12, len(headSHA))]),
			EventKind:  "pull_request",
			Action:     "reconcile",
			Draft:      pr.Draft,
			UpdatedAt:  pr.UpdatedAt,

			MergeGroupHead: groups[pr.Number],
		}
		initIn := workflows.PRReviewInput{
			Owner:    owner,
			Repo:     repo,
			PRNumber: pr.Number,
			HeadSHA:  headSHA,
		}
		_, err := r.Temporal.SignalWithStartWorkflow(ctx, wfID, workflows.SignalPRHeadUpdated, sig, client.StartWorkflowOptions{
			ID:        wfID,
			TaskQueue: string(roles.RoleReviewerRunner),
		}, workflows.PRReviewWorkflow, initIn)
		if err != nil {
			res.ItemsSkipped++
			continue
		}
		res.ItemsCreated++
	}
	if groupsErr != nil {
		return res, fmt.Errorf("github-reconcile: read the merge queue: %w", groupsErr)
	}
	return res, nil
}

// --- 2. ItsaplanReconciler (10m HOME issue reconciliation & WorkItem dispatch)

type itsaplanProjectWire struct {
	Columns []struct {
		ID        int64  `json:"id"`
		Name      string `json:"name"`
		StateType string `json:"stateType"`
	} `json:"columns"`
	Labels []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"labels"`
	Assignees []struct {
		UserID   string `json:"userId"`
		Username string `json:"username"`
		Kind     string `json:"kind"`
	} `json:"assignees"`
}

func (p itsaplanProjectWire) codingAgentIDs() map[string]bool {
	out := make(map[string]bool)
	for _, a := range p.Assignees {
		u := strings.ToLower(strings.TrimSpace(a.Username))
		if u == "task-agent" || u == "homelab-codex" {
			if id := strings.TrimSpace(a.UserID); id != "" {
				out[id] = true
			}
		}
	}
	return out
}

func (p itsaplanProjectWire) humanUserIDs() map[string]bool {
	out := make(map[string]bool)
	for _, a := range p.Assignees {
		if strings.EqualFold(strings.TrimSpace(a.Kind), "member") {
			if id := strings.TrimSpace(a.UserID); id != "" {
				out[id] = true
			}
		}
	}
	return out
}

func (p itsaplanProjectWire) labelMap() map[int64]string {
	out := make(map[int64]string, len(p.Labels))
	for _, l := range p.Labels {
		out[l.ID] = l.Name
	}
	return out
}

type itsaplanIssueWire struct {
	ID             int64   `json:"id"`
	Identifier     string  `json:"identifier"`
	Title          string  `json:"title"`
	Description    string  `json:"description"`
	ColumnID       int64   `json:"columnId"`
	Priority       *string `json:"priority"`
	AssigneeUserID *string `json:"assigneeUserId"`
	DelegateUserID *string `json:"delegateUserId"`
	Archived       bool    `json:"archived"`
	ArchivedAt     *string `json:"archivedAt"`
	LabelIDs       []int64 `json:"labelIds"`
	Labels         []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"labels"`
}

func (iss itsaplanIssueWire) priorityRank() int {
	if iss.Priority == nil {
		return 4
	}
	switch strings.ToLower(strings.TrimSpace(*iss.Priority)) {
	case "urgent":
		return 0
	case "high":
		return 1
	case "medium":
		return 2
	case "low":
		return 3
	default:
		return 4
	}
}

func (iss itsaplanIssueWire) isArchived() bool {
	return iss.Archived || iss.ArchivedAt != nil
}

func (iss itsaplanIssueWire) resolvedLabels(labelNames map[int64]string) []string {
	out := make([]string, 0, len(iss.Labels)+len(iss.LabelIDs))
	seen := make(map[string]struct{}, len(iss.Labels)+len(iss.LabelIDs))
	for _, l := range iss.Labels {
		name := strings.TrimSpace(l.Name)
		if name != "" {
			if _, ok := seen[name]; !ok {
				seen[name] = struct{}{}
				out = append(out, name)
			}
		}
	}
	for _, id := range iss.LabelIDs {
		name := strings.TrimSpace(labelNames[id])
		if name != "" {
			if _, ok := seen[name]; !ok {
				seen[name] = struct{}{}
				out = append(out, name)
			}
		}
	}
	return out
}

type brokerQuotaStatus struct {
	Exhausted      bool   `json:"exhausted"`
	Warning        bool   `json:"warning,omitempty"`
	MaxUsedPercent *int   `json:"max_used_percent,omitempty"`
	ResetsAt       string `json:"resets_at,omitempty"`
	ReceivedAt     string `json:"received_at,omitempty"`
	ShedUntil      string `json:"shed_until,omitempty"`
}

// liveBrokerQuotaClient reads the broker's stored provider observations before dispatch.
type liveBrokerQuotaClient struct {
	BaseURL    string
	TokenFile  string
	HTTPClient *http.Client
}

func (q *liveBrokerQuotaClient) read(ctx context.Context, relPath string, out any) bool {
	if q == nil {
		return false
	}
	base := strings.TrimRight(strings.TrimSpace(q.BaseURL), "/")
	if base == "" {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+relPath, nil)
	if err != nil {
		return false
	}
	req.Header.Set("Accept", "application/json")
	if strings.TrimSpace(q.TokenFile) != "" {
		raw, err := os.ReadFile(q.TokenFile)
		if err != nil {
			return false
		}
		if tok := strings.TrimSpace(string(raw)); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	hc := q.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(out) == nil
}

func (q *liveBrokerQuotaClient) fetch(ctx context.Context, path string) (brokerQuotaStatus, bool) {
	var st brokerQuotaStatus
	ok := q.read(ctx, path, &st)
	return st, ok
}

// Work items start with a Codex turn. Older brokers report that window separately.
func (q *liveBrokerQuotaClient) codexPressure(ctx context.Context) brokerQuotaStatus {
	var pressure struct {
		Codex *brokerQuotaStatus `json:"codex"`
	}
	if q.read(ctx, "/quota/pressure", &pressure) && pressure.Codex != nil {
		return *pressure.Codex
	}
	st, _ := q.fetch(ctx, "/codex/quota")
	return st
}

func (st brokerQuotaStatus) allowWorkItem(iss itsaplanIssueWire, ceiling int) (bool, string) {
	limit := 65
	switch iss.priorityRank() {
	case 0:
		limit = 90
	case 1:
		limit = 80
	default:
		if st.Warning {
			return false, "codex_quota_warning"
		}
	}
	if ceiling > 0 {
		limit = min(limit, ceiling)
	}
	return st.allowCodex(limit)
}

func (q *liveBrokerQuotaClient) AllowCodex(ctx context.Context, maxUsedPercent int) (bool, string) {
	return q.codexPressure(ctx).allowCodex(maxUsedPercent)
}

func (st brokerQuotaStatus) allowCodex(maxUsedPercent int) (bool, string) {
	if st.Exhausted {
		return false, "codex_quota_exhausted"
	}
	if maxUsedPercent > 0 && st.MaxUsedPercent != nil && *st.MaxUsedPercent >= maxUsedPercent {
		return false, fmt.Sprintf("codex_quota_cap_%d_pct", *st.MaxUsedPercent)
	}
	return true, ""
}

func (q *liveBrokerQuotaClient) AllowClaude(ctx context.Context, shedOnWarning bool) (bool, string) {
	st, ok := q.fetch(ctx, "/claude/quota")
	if !ok {
		return true, ""
	}
	if st.Exhausted {
		return false, "claude_quota_exhausted"
	}
	if shedOnWarning && st.Warning {
		return false, "claude_quota_warning"
	}
	return true, ""
}

var _ review.ClaudeQuota = (*liveBrokerQuotaClient)(nil)

// ClaudeShedUntil asks the broker when a Claude call from atespace is next worth
// a try. An answer that does not come stops no review.
func (q *liveBrokerQuotaClient) ClaudeShedUntil(ctx context.Context, atespace string) time.Time {
	st, ok := q.fetch(ctx, "/claude/quota?atespace="+url.QueryEscape(atespace))
	if !ok {
		slog.WarnContext(ctx, "factory-broker gave no Claude quota, so the review goes on", "atespace", atespace)
		return time.Time{}
	}
	if st.ShedUntil == "" {
		return time.Time{}
	}
	until, err := time.Parse(time.RFC3339, st.ShedUntil)
	if err != nil {
		slog.WarnContext(ctx, "factory-broker gave a shed_until that is no time", "error", err)
	}
	return until
}

const maxFailedWorkItemRuns = 3

type liveItsaplanReconciler struct {
	Meter               author.BudgetMeter
	Keyed               *author.ItsaplanClient
	Tracker             *liveItsaplanREST
	GitHub              *liveGitHubREST
	Temporal            workflowStarter
	Quota               *liveBrokerQuotaClient
	CodexMaxUsedPercent int
	Project             string
	Repo                string
	BaseBranch          string
	MaxPerTick          int
	MaxConcurrent       int
}

var _ schedules.ItsaplanReconciler = (*liveItsaplanReconciler)(nil)

func (r *liveItsaplanReconciler) ReconcileItsaplan(ctx context.Context, bucket, _ string) (schedules.ControlPlanePassResult, error) {
	if r.Tracker == nil {
		return schedules.ControlPlanePassResult{}, errors.New("itsaplan-reconcile: tracker client not configured")
	}
	project := r.Project
	if project == "" {
		project = defaultHomeProject
	}
	var proj itsaplanProjectWire
	if err := r.Tracker.doJSON(ctx, http.MethodGet, "/projects/"+url.PathEscape(project), nil, &proj); err != nil {
		return schedules.ControlPlanePassResult{}, err
	}
	readyColIDs := make(map[int64]bool)
	completedColIDs := make(map[int64]bool)
	var todoColIDs []int64
	for _, col := range proj.Columns {
		norm := strings.ToLower(strings.TrimSpace(col.Name))
		st := strings.ToLower(strings.TrimSpace(col.StateType))
		if st == "completed" || norm == "done" || norm == "completed" {
			completedColIDs[col.ID] = true
		}
		switch norm {
		case "ready", "to do", "todo":
			readyColIDs[col.ID] = true
			todoColIDs = append(todoColIDs, col.ID)
		}
	}
	orderedCols := todoColIDs

	// Fetch each ready column explicitly with limit=500 so itsaplan's default
	// 50-row global page (mostly Done issues) never hides delegated Todo work
	// items. In Progress issues are excluded so already-merged parents waiting
	// on Activate follow-ups or manually owned items do not re-dispatch. Sort
	// each column by priority (urgent, high, medium, low, then unset).
	var issues []itsaplanIssueWire
	seenIssue := make(map[int64]bool)
	if len(orderedCols) > 0 {
		for _, colID := range orderedCols {
			var page []itsaplanIssueWire
			path := fmt.Sprintf("/projects/%s/issues?columnId=%d&limit=500", url.PathEscape(project), colID)
			if err := r.Tracker.doJSON(ctx, http.MethodGet, path, nil, &page); err != nil {
				return schedules.ControlPlanePassResult{}, err
			}
			slices.SortStableFunc(page, func(a, b itsaplanIssueWire) int {
				return a.priorityRank() - b.priorityRank()
			})
			for _, iss := range page {
				if seenIssue[iss.ID] {
					continue
				}
				seenIssue[iss.ID] = true
				issues = append(issues, iss)
			}
		}
	} else {
		path := fmt.Sprintf("/projects/%s/issues?limit=500", url.PathEscape(project))
		if err := r.Tracker.doJSON(ctx, http.MethodGet, path, nil, &issues); err != nil {
			return schedules.ControlPlanePassResult{}, err
		}
		slices.SortStableFunc(issues, func(a, b itsaplanIssueWire) int {
			return a.priorityRank() - b.priorityRank()
		})
	}

	res := schedules.ControlPlanePassResult{
		PassName:       schedules.PassItsaplanReconcile,
		Bucket:         bucket,
		Status:         "completed",
		ItemsProcessed: len(issues),
	}
	if r.Temporal == nil {
		return res, nil
	}
	pressure := r.Quota.codexPressure(ctx)
	var quotaSkip string

	counter, ok := r.Temporal.(workflowCounter)
	if !ok {
		return res, errors.New("itsaplan-reconcile: cannot count workflow runs")
	}
	var runningCount int64
	if maxConc := r.MaxConcurrent; maxConc > 0 {
		cnt, err := counter.CountWorkflow(ctx, &workflowservice.CountWorkflowExecutionsRequest{
			Query: `WorkflowType = 'WorkItemWorkflow' AND ExecutionStatus = 'Running'`,
		})
		if err != nil {
			return res, fmt.Errorf("count running work items: %w", err)
		}
		if cnt == nil {
			return res, errors.New("missing running work item count")
		}
		runningCount = cnt.GetCount()
		if int(runningCount) >= maxConc {
			res.Status = fmt.Sprintf("skipped:max_concurrent_%d", maxConc)
			res.ItemsSkipped = len(issues)
			slog.Info("itsaplan reconcile skipped at max concurrency",
				"bucket", bucket,
				"status", res.Status,
				"running", runningCount,
				"max_concurrent", maxConc,
				"processed", res.ItemsProcessed,
			)
			return res, nil
		}
	}

	maxDispatch := r.MaxPerTick
	if maxDispatch <= 0 {
		maxDispatch = 1
	}

	if r.Meter != nil {
		available, err := author.FactoryPoolAvailable(ctx, r.Meter)
		if err != nil {
			return res, fmt.Errorf("read factory pool balance: %w", err)
		}
		slots := available / author.WorkItemBudgetMicros
		if slots == 0 {
			res.Status = "skipped:factory_pool_insufficient"
			res.ItemsSkipped = len(issues)
			return res, nil
		}
		maxDispatch = int(min(uint64(maxDispatch), slots))
	}

	labelNames := proj.labelMap()
	codingAgents := proj.codingAgentIDs()
	humanUsers := proj.humanUserIDs()
	baseSHA := ""
	dispatched := 0
	var dispatchedKeys []string
	var skippedHuman, skippedBlocked, skippedBlockedBy, skippedAlready int
	for _, iss := range issues {
		if iss.isArchived() || iss.DelegateUserID == nil || strings.TrimSpace(*iss.DelegateUserID) == "" {
			res.ItemsSkipped++
			continue
		}
		if len(codingAgents) > 0 && !codingAgents[strings.TrimSpace(*iss.DelegateUserID)] {
			res.ItemsSkipped++
			continue
		}
		if iss.AssigneeUserID != nil && humanUsers[strings.TrimSpace(*iss.AssigneeUserID)] {
			res.ItemsSkipped++
			skippedHuman++
			continue
		}
		if len(readyColIDs) > 0 && !readyColIDs[iss.ColumnID] {
			res.ItemsSkipped++
			continue
		}
		if hasBlockedLabel(iss.resolvedLabels(labelNames)) {
			res.ItemsSkipped++
			skippedBlocked++
			continue
		}
		if dispatched >= maxDispatch {
			res.ItemsSkipped++
			continue
		}
		if allowed, reason := pressure.allowWorkItem(iss, r.CodexMaxUsedPercent); !allowed {
			res.ItemsSkipped++
			quotaSkip = reason
			continue
		}
		if r.hasOpenBlocker(ctx, iss.ID, completedColIDs) {
			res.ItemsSkipped++
			skippedBlockedBy++
			continue
		}
		wfID := workflows.WorkItemWorkflowID("homelab", project, iss.Identifier)
		// Count only terminal states for which Temporal allows reuse. A
		// continue-as-new closes a run without consuming another attempt.
		failed, err := counter.CountWorkflow(ctx, &workflowservice.CountWorkflowExecutionsRequest{
			Query: fmt.Sprintf(`WorkflowId = %q AND ExecutionStatus IN ('Failed', 'TimedOut', 'Canceled', 'Terminated')`, wfID),
		})
		if err != nil {
			return res, fmt.Errorf("count failed runs of %s: %w", wfID, err)
		}
		if failed == nil {
			return res, fmt.Errorf("missing failed run count for %s", wfID)
		}
		if failed.GetCount() >= maxFailedWorkItemRuns {
			res.ItemsSkipped++
			if err := r.handOverFailedItem(ctx, proj, iss, wfID); err != nil {
				// Retry the handover next pass without blocking other issues.
				res.Status = "handover_failed"
				slog.ErrorContext(ctx, "work item handover failed", "workflow_id", wfID, "error", err)
			}
			continue
		}
		if baseSHA == "" && r.GitHub != nil {
			baseSHA, _ = r.fetchMainSHA(ctx)
		}
		in := workflows.WorkItemInput{
			BudgetEnabled:    r.Meter != nil,
			Binding:          "homelab",
			Project:          project,
			IssueKey:         iss.Identifier,
			IssueID:          iss.ID,
			Repository:       defaultRepoFull,
			BaseRef:          defaultBaseBranch,
			BaseSHA:          baseSHA,
			Branch:           "factory/" + strings.ToLower(iss.Identifier),
			ExpectedTitle:    iss.Title,
			AuthorAtespace:   "factory-r-homelab",
			AuthorTemplate:   "coder-v2-r12",
			AuthorPool:       "coder-v2",
			AuthorCLI:        "codex",
			AuthorModel:      "gpt-6.3-astra",
			ReviewerAtespace: "factory-r-homelab-review",
			ReviewerTemplate: "reviewer-v2-claude-r12",
			ReviewerPool:     "reviewer-v2",
			ReviewerCLI:      "claude",
			ReviewerModel:    "claude-sonnet-5-5",
			AllowedOperators: []string{"jomcgi"},
		}
		_, err = r.Temporal.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
			ID:                                       wfID,
			TaskQueue:                                string(roles.RoleAuthorRunner),
			WorkflowIDReusePolicy:                    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE_FAILED_ONLY,
			WorkflowExecutionErrorWhenAlreadyStarted: true,
		}, workflows.WorkItemWorkflow, in)
		if err != nil {
			var already *serviceerror.WorkflowExecutionAlreadyStarted
			if errors.As(err, &already) {
				res.ItemsSkipped++
				skippedAlready++
				continue
			}
			return res, fmt.Errorf("start WorkItemWorkflow %s: %w", wfID, err)
		}
		res.ItemsCreated++
		dispatched++
		dispatchedKeys = append(dispatchedKeys, iss.Identifier)
	}
	if dispatched == 0 && quotaSkip != "" && res.Status == "completed" {
		res.Status = "skipped:" + quotaSkip
	}
	slog.Info("itsaplan reconcile completed",
		"bucket", bucket,
		"status", res.Status,
		"running", runningCount,
		"processed", res.ItemsProcessed,
		"created", res.ItemsCreated,
		"skipped", res.ItemsSkipped,
		"skipped_human", skippedHuman,
		"skipped_blocked", skippedBlocked,
		"skipped_blocked_by", skippedBlockedBy,
		"skipped_already_started", skippedAlready,
		"dispatched", dispatchedKeys,
	)
	return res, nil
}

// A keyed comment survives a failed PATCH. Clearing the delegate keeps the
// issue out of dispatch after Temporal deletes the failed runs.
func (r *liveItsaplanReconciler) handOverFailedItem(ctx context.Context, proj itsaplanProjectWire, iss itsaplanIssueWire, wfID string) error {
	if r.Keyed == nil {
		return errors.New("itsaplan: no keyed tracker for handover")
	}
	body := fmt.Sprintf("Joe, automatic dispatch stopped after %d unsuccessful runs of `%s`.\n\n## Choices\n\n"+
		"1. Check the failed runs in Temporal. Delegate a new issue after the fix. (Recommended)\n"+
		"2. Close this issue if the work is no longer needed.", maxFailedWorkItemRuns, wfID)
	if _, err := r.Keyed.PutComment(ctx, iss.ID, "work-item-retry-limit", author.CommentRequest{Body: body}); err != nil {
		return err
	}

	// Do not replace a new owner or a delegate that changed since the scan.
	path := fmt.Sprintf("/issues/%d", iss.ID)
	var current itsaplanIssueWire
	if err := r.Tracker.doJSON(ctx, http.MethodGet, path, nil, &current); err != nil {
		return err
	}
	if current.ID != iss.ID || current.ColumnID != iss.ColumnID || current.isArchived() ||
		current.DelegateUserID == nil || *current.DelegateUserID != *iss.DelegateUserID ||
		(current.AssigneeUserID != nil && (iss.AssigneeUserID == nil || *current.AssigneeUserID != *iss.AssigneeUserID)) ||
		hasBlockedLabel(current.resolvedLabels(proj.labelMap())) {
		return nil
	}
	for _, a := range proj.Assignees {
		if a.Kind == "member" && a.Username == "joe" && a.UserID != "" {
			return r.Tracker.doJSON(ctx, http.MethodPatch, path, map[string]any{
				"assigneeUserId": a.UserID, "delegateUserId": nil,
			}, nil)
		}
	}
	return errors.New("itsaplan: project has no member joe")
}

type itsaplanIssueLinkWire struct {
	Kind      string `json:"kind"`
	Direction string `json:"direction"`
	Issue     *struct {
		ID       int64 `json:"id"`
		ColumnID int64 `json:"columnId"`
		Archived bool  `json:"archived"`
	} `json:"issue"`
}

func (r *liveItsaplanReconciler) hasOpenBlocker(ctx context.Context, issueID int64, completedColIDs map[int64]bool) bool {
	if r.Tracker == nil || issueID <= 0 {
		return false
	}
	var detail struct {
		Links []itsaplanIssueLinkWire `json:"links"`
	}
	path := fmt.Sprintf("/issues/%d", issueID)
	if err := r.Tracker.doJSON(ctx, http.MethodGet, path, nil, &detail); err != nil {
		return false
	}
	for _, lk := range detail.Links {
		kind := strings.ToLower(strings.TrimSpace(lk.Kind))
		dir := strings.ToLower(strings.TrimSpace(lk.Direction))
		isBlocker := (kind == "blocks" && dir == "inward") || (kind == "blocked_by" && dir != "inward")
		if !isBlocker || lk.Issue == nil {
			continue
		}
		if lk.Issue.Archived {
			continue
		}
		if !completedColIDs[lk.Issue.ColumnID] {
			return true
		}
	}
	return false
}

func (r *liveItsaplanReconciler) fetchMainSHA(ctx context.Context) (string, error) {
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	p := fmt.Sprintf("/repos/%s/%s/git/ref/heads/%s", defaultRepoOwner, defaultRepoName, defaultBaseBranch)
	if err := r.GitHub.doJSON(ctx, defaultRepoFull, http.MethodGet, p, &ref); err != nil {
		return "", err
	}
	return strings.TrimSpace(ref.Object.SHA), nil
}

func hasBlockedLabel(labels []string) bool {
	for _, l := range labels {
		switch strings.ToLower(strings.TrimSpace(l)) {
		case "human", "needs-human", "hold", "security", "deferred":
			return true
		}
	}
	return false
}

// --- 3. SessionMergeScanner Live Adapters (HOME-1572-1) ---------------------

type memSessionMergeStore struct {
	mu           sync.Mutex
	github       *liveGitHubREST
	repo         string
	checkpoints  map[string]time.Time
	scanned      map[string]bool
	factoryOwned map[string]bool
	records      map[string]*schedules.SessionMergeRecord
}

func newMemSessionMergeStore(gh *liveGitHubREST, repo string) *memSessionMergeStore {
	return &memSessionMergeStore{
		github:       gh,
		repo:         repo,
		checkpoints:  make(map[string]time.Time),
		scanned:      make(map[string]bool),
		factoryOwned: make(map[string]bool),
		records:      make(map[string]*schedules.SessionMergeRecord),
	}
}

func (s *memSessionMergeStore) GetCheckpoint(_ context.Context, binding string) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checkpoints[binding], nil
}

func (s *memSessionMergeStore) AdvanceCheckpoint(_ context.Context, binding string, until time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checkpoints[binding] = until
	return nil
}

func (s *memSessionMergeStore) IsPRScanned(_ context.Context, binding string, prNumber int) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.scanned[fmt.Sprintf("%s#%d", binding, prNumber)], nil
}

func (s *memSessionMergeStore) IsFactoryOwnedPR(ctx context.Context, binding string, prNumber int) (bool, error) {
	key := fmt.Sprintf("%s#%d", binding, prNumber)
	s.mu.Lock()
	if owned, ok := s.factoryOwned[key]; ok {
		s.mu.Unlock()
		return owned, nil
	}
	s.mu.Unlock()
	if s.github == nil || strings.TrimSpace(s.repo) == "" || prNumber <= 0 {
		return false, nil
	}
	parts := strings.SplitN(s.repo, "/", 2)
	if len(parts) != 2 {
		return false, nil
	}
	var pr struct {
		User struct {
			Login string `json:"login"`
		} `json:"user"`
		Head struct {
			Ref string `json:"ref"`
		} `json:"head"`
	}
	p := fmt.Sprintf("/repos/%s/%s/pulls/%d", url.PathEscape(parts[0]), url.PathEscape(parts[1]), prNumber)
	if err := s.github.doJSON(ctx, s.repo, http.MethodGet, p, &pr); err != nil {
		return false, nil
	}
	login := strings.ToLower(strings.TrimSpace(pr.User.Login))
	headRef := strings.ToLower(strings.TrimSpace(pr.Head.Ref))
	owned := login == "jomcgi-factory[bot]" || login == "jomcgi-factory" || strings.HasPrefix(headRef, "factory/")
	s.mu.Lock()
	s.factoryOwned[key] = owned
	s.mu.Unlock()
	return owned, nil
}

func (s *memSessionMergeStore) GetRecord(_ context.Context, binding string, prNumber int, issueKey string) (*schedules.SessionMergeRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.records[fmt.Sprintf("%s#%d/%s", binding, prNumber, issueKey)]
	if rec == nil {
		return nil, nil
	}
	cp := *rec
	return &cp, nil
}

func (s *memSessionMergeStore) MarkPRScanned(_ context.Context, binding string, prNumber int, _ string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scanned[fmt.Sprintf("%s#%d", binding, prNumber)] = true
	return nil
}

func (s *memSessionMergeStore) MarkMoveStarted(_ context.Context, binding string, prNumber int, issueKey string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := fmt.Sprintf("%s#%d/%s", binding, prNumber, issueKey)
	rec := s.records[k]
	if rec == nil {
		rec = &schedules.SessionMergeRecord{PRNumber: prNumber, IssueKey: issueKey}
		s.records[k] = rec
	}
	rec.MoveStarted = true
	return nil
}

func (s *memSessionMergeStore) RecordFollowup(_ context.Context, binding string, prNumber int, issueKey string, followupID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := fmt.Sprintf("%s#%d/%s", binding, prNumber, issueKey)
	rec := s.records[k]
	if rec == nil {
		rec = &schedules.SessionMergeRecord{PRNumber: prNumber, IssueKey: issueKey}
		s.records[k] = rec
	}
	rec.FollowupID = followupID
	return nil
}

func (s *memSessionMergeStore) Settle(_ context.Context, binding string, prNumber int, issueKey, outcome, reason string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := fmt.Sprintf("%s#%d/%s", binding, prNumber, issueKey)
	rec := s.records[k]
	if rec == nil {
		rec = &schedules.SessionMergeRecord{PRNumber: prNumber, IssueKey: issueKey}
		s.records[k] = rec
	}
	rec.Outcome, rec.Reason = outcome, reason
	return nil
}

type liveSessionMergeGitHub struct {
	GitHub *liveGitHubREST
}

func (g *liveSessionMergeGitHub) ListMergedPRs(ctx context.Context, repo, baseBranch string, since time.Time) ([]schedules.SessionMergePR, error) {
	if g.GitHub == nil {
		return nil, nil
	}
	parts := strings.SplitN(repo, "/", 2)
	if len(parts) != 2 {
		return nil, fmt.Errorf("invalid repo %q", repo)
	}
	var pulls []struct {
		Number         int        `json:"number"`
		HTMLURL        string     `json:"html_url"`
		Title          string     `json:"title"`
		Body           string     `json:"body"`
		MergeCommitSHA string     `json:"merge_commit_sha"`
		MergedAt       *time.Time `json:"merged_at"`
		Head           struct {
			SHA string `json:"sha"`
		} `json:"head"`
		User struct {
			Login string `json:"login"`
		} `json:"user"`
	}
	p := fmt.Sprintf("/repos/%s/%s/pulls?state=closed&base=%s&sort=updated&direction=desc&per_page=30",
		url.PathEscape(parts[0]), url.PathEscape(parts[1]), url.QueryEscape(baseBranch))
	if err := g.GitHub.doJSON(ctx, repo, http.MethodGet, p, &pulls); err != nil {
		return nil, err
	}
	var out []schedules.SessionMergePR
	for _, pr := range pulls {
		if pr.MergedAt == nil || pr.MergedAt.Before(since) {
			continue
		}
		out = append(out, schedules.SessionMergePR{
			Number:      pr.Number,
			URL:         pr.HTMLURL,
			Title:       pr.Title,
			Body:        pr.Body,
			AuthorLogin: pr.User.Login,
			MergeSHA:    pr.MergeCommitSHA,
			HeadSHA:     pr.Head.SHA,
			MergedAt:    *pr.MergedAt,
		})
	}
	return out, nil
}

type liveSessionMergeTracker struct {
	Tracker *liveItsaplanREST
	Keyed   *author.ItsaplanClient
}

func (t *liveSessionMergeTracker) GetIssueByKey(ctx context.Context, project, key string) (*schedules.SessionMergeIssue, error) {
	if t.Tracker == nil {
		return nil, nil
	}
	var proj itsaplanProjectWire
	if err := t.Tracker.doJSON(ctx, http.MethodGet, "/projects/"+url.PathEscape(project), nil, &proj); err != nil {
		return nil, err
	}
	colNames := make(map[int64]string, len(proj.Columns))
	for _, c := range proj.Columns {
		colNames[c.ID] = c.Name
	}
	var hits []itsaplanIssueWire
	p := fmt.Sprintf("/projects/%s/issues/search?q=%s&limit=20", url.PathEscape(project), url.QueryEscape(key))
	if err := t.Tracker.doJSON(ctx, http.MethodGet, p, nil, &hits); err != nil {
		return nil, err
	}
	labelNames := proj.labelMap()
	for _, h := range hits {
		if !strings.EqualFold(strings.TrimSpace(h.Identifier), strings.TrimSpace(key)) {
			continue
		}
		labels := h.resolvedLabels(labelNames)
		state := "open"
		switch strings.ToLower(strings.TrimSpace(colNames[h.ColumnID])) {
		case "done", "completed":
			state = "completed"
		case "canceled", "cancelled":
			state = "canceled"
		}
		return &schedules.SessionMergeIssue{
			ID:          h.ID,
			Key:         h.Identifier,
			Project:     project,
			State:       state,
			Labels:      labels,
			Archived:    h.isArchived(),
			HasDelegate: h.DelegateUserID != nil && strings.TrimSpace(*h.DelegateUserID) != "",
		}, nil
	}
	return nil, nil
}

func (t *liveSessionMergeTracker) CreateActivateFollowup(ctx context.Context, project string, parentIssueID int64, idempotencyKey, title, body string) (int64, error) {
	if t.Keyed == nil {
		return 0, errors.New("itsaplan keyed client not configured")
	}
	resp, err := t.Keyed.PutProposal(ctx, project, idempotencyKey, author.ProposalRequest{
		Title:       title,
		Description: body,
		ParentID:    &parentIssueID,
	})
	if err != nil {
		return 0, err
	}
	return resp.ID, nil
}

func (t *liveSessionMergeTracker) CloseIssueDone(ctx context.Context, issueID int64, commentKey, commentBody string) error {
	if t.Keyed != nil && commentKey != "" && commentBody != "" {
		if _, err := t.Keyed.PutComment(ctx, issueID, commentKey, author.CommentRequest{Body: commentBody}); err != nil {
			return err
		}
	}
	if t.Tracker == nil {
		return nil
	}
	var proj itsaplanProjectWire
	if err := t.Tracker.doJSON(ctx, http.MethodGet, "/projects/"+defaultHomeProject, nil, &proj); err != nil {
		return err
	}
	for _, c := range proj.Columns {
		if strings.EqualFold(strings.TrimSpace(c.Name), "done") {
			return t.Tracker.doJSON(ctx, http.MethodPatch, "/issues/"+strconv.FormatInt(issueID, 10), map[string]any{"columnId": c.ID}, nil)
		}
	}
	return nil
}

// --- 4. EscapeDefectScanner, FixVerdictRunner, TLAChecker, SemgrepSyncer ----

type noopEscapeStore struct{}

func (noopEscapeStore) NextDueScan(context.Context, time.Time) (*schedules.DueEscapeScan, error) {
	return nil, nil
}

func (noopEscapeStore) PersistScanBound(context.Context, string, time.Time, time.Time) error {
	return nil
}

func (noopEscapeStore) CommitEscapePage(context.Context, string, []schedules.EscapeFinding, time.Time, string, bool, bool, time.Time) error {
	return nil
}
func (noopEscapeStore) RecordScanFailure(context.Context, string, time.Time) error { return nil }

type noopEscapeGitHub struct{}

func (noopEscapeGitHub) GetCommit(context.Context, string, string) (*schedules.EscapeCommitDetail, error) {
	return nil, nil
}

func (noopEscapeGitHub) ListPathCommits(context.Context, string, string, string, time.Time, time.Time) ([]schedules.EscapeCommitSummary, error) {
	return nil, nil
}

func (noopEscapeGitHub) GetBlame(context.Context, string, string, string) ([]schedules.BlameRange, error) {
	return nil, nil
}

type noopFixVerdictStore struct{}

func (noopFixVerdictStore) ListDueFixes(context.Context, string, time.Time, int) ([]schedules.FixRecord, error) {
	return nil, nil
}

func (noopFixVerdictStore) FindMergedPR(context.Context, string) (*schedules.MergedFixPR, error) {
	return nil, nil
}

func (noopFixVerdictStore) IsPRReverted(context.Context, string, int) (bool, error) {
	return false, nil
}

func (noopFixVerdictStore) ReadSettlement(context.Context, schedules.FixRecord) (schedules.FixSettlementStatus, error) {
	return schedules.FixSettlementStatus{}, nil
}

func (noopFixVerdictStore) MeasureMetric(context.Context, string, string, time.Time, time.Time) (schedules.MetricMeasurement, error) {
	return schedules.MetricMeasurement{}, nil
}

func (noopFixVerdictStore) MarkMerged(context.Context, string, schedules.MergedFixPR) error {
	return nil
}
func (noopFixVerdictStore) MarkDropped(context.Context, string, string, string) error { return nil }
func (noopFixVerdictStore) MarkObserving(context.Context, string, time.Time, string, time.Time) error {
	return nil
}

func (noopFixVerdictStore) ExtendWindow(context.Context, string, time.Time, time.Time) error {
	return nil
}

func (noopFixVerdictStore) WriteVerdictOnce(context.Context, string, time.Time, schedules.FixOutcome, schedules.MetricMeasurement, schedules.MetricMeasurement, time.Time) (bool, error) {
	return false, nil
}
func (noopFixVerdictStore) MarkCommented(context.Context, string, time.Time) error { return nil }
func (noopFixVerdictStore) TouchChecked(context.Context, string, time.Time) error  { return nil }

type noopFixReleases struct{}

func (noopFixReleases) GetRelease(context.Context) (*schedules.ArgoRelease, error) { return nil, nil }

type noopFixGitHub struct{}

func (noopFixGitHub) ChartPublication(context.Context, string, string, string) (*schedules.ChartPublicationReceipt, error) {
	return nil, nil
}

func (noopFixGitHub) IsAncestor(context.Context, string, string, string) (bool, error) {
	return false, nil
}

type noopFixTracker struct{}

func (noopFixTracker) GetIssueStatus(context.Context, int64) (schedules.FixIssueStatus, error) {
	return schedules.FixIssueStatus{}, nil
}

func (noopFixTracker) PostVerdictComment(context.Context, int64, string, string, string) error {
	return nil
}

type liveDeterministicPassRunner struct{}

func (liveDeterministicPassRunner) RunTLAChecks(_ context.Context, bucket string) (schedules.ControlPlanePassResult, error) {
	return schedules.ControlPlanePassResult{
		PassName: schedules.PassTLAChecks,
		Bucket:   bucket,
		Status:   "completed",
	}, nil
}

func (liveDeterministicPassRunner) SyncSemgrepFindings(_ context.Context, bucket string) (schedules.ControlPlanePassResult, error) {
	return schedules.ControlPlanePassResult{
		PassName: schedules.PassSemgrepSync,
		Bucket:   bucket,
		Status:   "completed",
	}, nil
}

// --- 5. LiveAgentPassBackend (9 planners + Fable + Arbiter + Memory Audit) --

type liveAgentPassBackend struct {
	Artifacts           *review.HTTPArtifactsStore
	Quota               *liveBrokerQuotaClient
	CodexMaxUsedPercent int
	ClaudeShedOnWarning bool
}

var _ schedules.AgentPassBackend = (*liveAgentPassBackend)(nil)

func (b *liveAgentPassBackend) Prepare(ctx context.Context, spec schedules.PassSpec, _ schedules.PrepareAgentPassInput) (schedules.PrepareAgentPassResult, error) {
	if b.Quota != nil {
		switch strings.ToLower(strings.TrimSpace(spec.CLI)) {
		case "codex":
			if allowed, reason := b.Quota.AllowCodex(ctx, b.CodexMaxUsedPercent); !allowed {
				return schedules.PrepareAgentPassResult{
					Action:     "skip",
					SkipReason: reason,
				}, nil
			}
		case "claude":
			if allowed, reason := b.Quota.AllowClaude(ctx, b.ClaudeShedOnWarning); !allowed {
				return schedules.PrepareAgentPassResult{
					Action:     "skip",
					SkipReason: reason,
				}, nil
			}
		}
	}
	var modelAllow []string
	if spec.Model != "" {
		modelAllow = []string{spec.Model}
	}
	return schedules.PrepareAgentPassResult{
		Action:          "run",
		Atespace:        spec.Atespace,
		ActorTemplate:   spec.ActorTemplate,
		PoolNamespace:   spec.PoolNamespace,
		Pool:            spec.Pool,
		CLI:             spec.CLI,
		Model:           spec.Model,
		ReasoningEffort: spec.ReasoningEffort,
		MaxTurnSeconds:  spec.MaxTurnSeconds,
		MaxTurns:        spec.MaxTurns,
		ModelAllowlist:  modelAllow,
	}, nil
}

func (b *liveAgentPassBackend) StageInputs(ctx context.Context, spec schedules.PassSpec, in schedules.StagePassInputsInput) (schedules.StagePassInputsResult, error) {
	if b.Artifacts == nil {
		return schedules.StagePassInputsResult{}, errors.New("stage pass inputs: artifacts store not configured")
	}
	var sb strings.Builder
	sb.WriteString("# Scheduled Pass: ")
	sb.WriteString(spec.Name)
	sb.WriteString("\nBucket: ")
	sb.WriteString(in.Bucket)
	sb.WriteString("\n\n")
	if strings.TrimSpace(spec.Instructions) != "" {
		sb.WriteString(strings.TrimSpace(spec.Instructions))
		sb.WriteString("\n\n")
	}
	if strings.TrimSpace(spec.StaticPrompt) != "" {
		sb.WriteString(strings.TrimSpace(spec.StaticPrompt))
		sb.WriteString("\n")
	}
	promptBytes := []byte(sb.String())
	ref, err := b.Artifacts.PutInput(ctx, in.TurnID, "prompt.md", promptBytes, "text/markdown; charset=utf-8")
	if err != nil {
		return schedules.StagePassInputsResult{}, err
	}
	sum := sha256.Sum256(promptBytes)
	if ref.SHA256 == "" {
		ref.SHA256 = hex.EncodeToString(sum[:])
	}
	return schedules.StagePassInputsResult{
		StagedInputs: []activities.InputRef{ref},
	}, nil
}

func (b *liveAgentPassBackend) ApplyOutcome(ctx context.Context, _ schedules.PassSpec, in schedules.ApplyAgentPassInput) (schedules.ApplyAgentPassResult, error) {
	status := "completed"
	if in.Outcome != "" && in.Outcome != "succeeded" {
		status = in.Outcome
	}
	if b.Artifacts != nil && strings.TrimSpace(in.TurnID) != "" {
		raw, err := b.Artifacts.GetBlob(ctx, in.TurnID, "manifest.json")
		if err != nil && !errors.Is(err, conflict.ErrRefused) {
			return schedules.ApplyAgentPassResult{}, fmt.Errorf("read the manifest of %s: %w", in.TurnID, err)
		}
		if len(raw) > 0 {
			var manifest review.TurnManifest
			if json.Unmarshal(raw, &manifest) == nil {
				switch {
				case manifest.TimedOut:
					status = "timed_out"
				case manifest.ExitCode != 0:
					status = "failed"
				}
			}
		}
	}
	return schedules.ApplyAgentPassResult{
		Status:         status,
		ItemsProcessed: 1,
	}, nil
}

// --- 6. Live INTSEC Trackers (HOME-392-1 isolated intsec-apply) -------------

type liveIntsecTracker struct {
	REST  *liveItsaplanREST
	Keyed *author.ItsaplanClient
}

var _ intsec.IntsecTracker = (*liveIntsecTracker)(nil)

func (t *liveIntsecTracker) ListOpenSyncIssues(ctx context.Context, project, syncLabel string) ([]intsec.PrivateIntsecIssue, error) {
	if t.REST == nil {
		return nil, nil
	}
	var proj itsaplanProjectWire
	if err := t.REST.doJSON(ctx, http.MethodGet, "/projects/"+url.PathEscape(project), nil, &proj); err != nil {
		return nil, err
	}
	labelNames := proj.labelMap()
	var issues []itsaplanIssueWire
	if err := t.REST.doJSON(ctx, http.MethodGet, "/projects/"+url.PathEscape(project)+"/issues?limit=500", nil, &issues); err != nil {
		return nil, err
	}
	var out []intsec.PrivateIntsecIssue
	for _, iss := range issues {
		if iss.isArchived() {
			continue
		}
		labels := iss.resolvedLabels(labelNames)
		matched := syncLabel == ""
		for _, l := range labels {
			if strings.EqualFold(strings.TrimSpace(l), strings.TrimSpace(syncLabel)) {
				matched = true
			}
		}
		if !matched {
			continue
		}
		comments, err := t.comments(ctx, iss.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, intsec.PrivateIntsecIssue{
			ID:          iss.ID,
			Identifier:  iss.Identifier,
			Description: iss.Description,
			Labels:      labels,
			Comments:    comments,
		})
	}
	return out, nil
}

// comments reads the comments of an issue, newest first. The issue itself does
// not hold them. A feed without an end is an error, so a hidden triage record
// never looks like none.
func (t *liveIntsecTracker) comments(ctx context.Context, issueID int64) ([]string, error) {
	var out []string
	q := url.Values{"filter": {"comments"}, "limit": {"100"}}
	for range 100 {
		var page struct {
			Items []struct {
				Body string `json:"body"`
			} `json:"items"`
			NextCursor json.RawMessage `json:"nextCursor"`
		}
		p := "/issues/" + strconv.FormatInt(issueID, 10) + "/feed?" + q.Encode()
		if err := t.REST.doJSON(ctx, http.MethodGet, p, nil, &page); err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			if body := strings.TrimSpace(item.Body); body != "" {
				out = append(out, body)
			}
		}
		cursor := string(page.NextCursor)
		if cursor == "" || cursor == "null" {
			return out, nil
		}
		q.Set("cursor", cursor)
	}
	return nil, fmt.Errorf("itsaplan: issue %d has more than 10000 comments", issueID)
}

// GetIssue reads an issue without its comments. It gives nil for an issue that
// a person deleted.
func (t *liveIntsecTracker) GetIssue(ctx context.Context, issueID int64) (*intsec.PrivateIntsecIssue, error) {
	if t.REST == nil {
		return nil, nil
	}
	var raw struct {
		ID          int64  `json:"id"`
		Identifier  string `json:"identifier"`
		Description string `json:"description"`
		Labels      []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"labels"`
	}
	err := t.REST.doJSON(ctx, http.MethodGet, "/issues/"+strconv.FormatInt(issueID, 10), nil, &raw)
	if errors.Is(err, conflict.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	labels := make([]string, 0, len(raw.Labels))
	for _, l := range raw.Labels {
		labels = append(labels, l.Name)
	}
	return &intsec.PrivateIntsecIssue{
		ID:          raw.ID,
		Identifier:  raw.Identifier,
		Description: raw.Description,
		Labels:      labels,
	}, nil
}

func (t *liveIntsecTracker) PostComment(ctx context.Context, issueID int64, idempotencyKey, body string) error {
	if t.Keyed == nil {
		return nil
	}
	_, err := t.Keyed.PutComment(ctx, issueID, idempotencyKey, author.CommentRequest{Body: body})
	return err
}

func (t *liveIntsecTracker) AddLabel(ctx context.Context, issueID int64, label string) error {
	label = strings.TrimSpace(label)
	if t.REST == nil || issueID <= 0 || label == "" {
		return nil
	}
	var iss struct {
		ID         int64   `json:"id"`
		Identifier string  `json:"identifier"`
		LabelIDs   []int64 `json:"labelIds"`
		Labels     []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"labels"`
	}
	if err := t.REST.doJSON(ctx, http.MethodGet, "/issues/"+strconv.FormatInt(issueID, 10), nil, &iss); err != nil {
		return err
	}
	projectKey := "INTSEC"
	if prefix, _, ok := strings.Cut(strings.TrimSpace(iss.Identifier), "-"); ok && prefix != "" {
		projectKey = prefix
	}
	var proj itsaplanProjectWire
	if err := t.REST.doJSON(ctx, http.MethodGet, "/projects/"+url.PathEscape(projectKey), nil, &proj); err != nil {
		return err
	}
	var targetID int64
	for _, l := range proj.Labels {
		if strings.EqualFold(strings.TrimSpace(l.Name), label) {
			targetID = l.ID
			break
		}
	}
	if targetID == 0 {
		var created struct {
			ID int64 `json:"id"`
		}
		if err := t.REST.doJSON(ctx, http.MethodPost, "/projects/"+url.PathEscape(projectKey)+"/labels", map[string]string{"name": label}, &created); err != nil {
			return fmt.Errorf("create label %q in %s: %w", label, projectKey, err)
		}
		targetID = created.ID
	}
	if targetID == 0 {
		return fmt.Errorf("resolve label %q in %s: empty label id", label, projectKey)
	}
	seen := map[int64]bool{}
	merged := make([]int64, 0, len(iss.LabelIDs)+len(iss.Labels)+1)
	for _, id := range iss.LabelIDs {
		if id > 0 && !seen[id] {
			seen[id] = true
			merged = append(merged, id)
		}
	}
	for _, l := range iss.Labels {
		if l.ID > 0 && !seen[l.ID] {
			seen[l.ID] = true
			merged = append(merged, l.ID)
		}
	}
	if seen[targetID] {
		return nil
	}
	merged = append(merged, targetID)
	return t.REST.doJSON(ctx, http.MethodPatch, "/issues/"+strconv.FormatInt(issueID, 10), map[string]any{"labelIds": merged}, nil)
}

type liveHomeFixTracker struct {
	REST  *liveItsaplanREST
	Keyed *author.ItsaplanClient
}

var _ intsec.HomeFixTracker = (*liveHomeFixTracker)(nil)

func (t *liveHomeFixTracker) FindByRef(ctx context.Context, project, ref string) (string, error) {
	if t.REST == nil || strings.TrimSpace(ref) == "" {
		return "", nil
	}
	var hits []itsaplanIssueWire
	p := fmt.Sprintf("/projects/%s/issues/search?q=%s&limit=20", url.PathEscape(project), url.QueryEscape(ref))
	if err := t.REST.doJSON(ctx, http.MethodGet, p, nil, &hits); err != nil {
		return "", err
	}
	if len(hits) > 0 {
		return hits[0].Identifier, nil
	}
	return "", nil
}

func (t *liveHomeFixTracker) CreateNeutralIssue(ctx context.Context, ticket intsec.NeutralHomeTicket) (string, error) {
	if t.REST == nil || t.Keyed == nil {
		return "", errors.New("home-fix tracker not configured")
	}
	resp, err := t.Keyed.PutProposal(ctx, defaultHomeProject, "intsec-fix-"+ticket.Ref, author.ProposalRequest{
		Title:       ticket.Title,
		Description: ticket.Body,
	})
	if err != nil {
		return "", err
	}
	// The answer has the row of the issue, and its key has another number. The
	// next attempt of the apply finds the key, and must write the same record.
	var issue itsaplanIssueWire
	if err := t.REST.doJSON(ctx, http.MethodGet, "/issues/"+strconv.FormatInt(resp.ID, 10), nil, &issue); err != nil {
		return "", err
	}
	return issue.Identifier, nil
}

type liveAuditFindingRecorder struct{}

var _ intsec.AuditFindingRecorder = (*liveAuditFindingRecorder)(nil)

func (liveAuditFindingRecorder) RecordAuditTurn(_ context.Context, _ string, bundle *intsec.VerifiedIntsecBundle) (bool, int, error) {
	if bundle == nil || strings.TrimSpace(bundle.Result.FinalText) == "" {
		return false, 0, nil
	}
	return false, 1, nil
}
