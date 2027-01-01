package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"go.temporal.io/api/workflowservice/v1"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/clusterop"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

func prometheusURL() string {
	return strings.TrimRight(strings.TrimSpace(os.Getenv("PROMETHEUS_URL")), "/")
}

// clusterOperatorEnforce lets the capacity review block a pull request
// (v2.review.clusterOperatorEnforce in the chart). A value that is not a boolean
// is an error, because a typing error must not turn the gate off.
func clusterOperatorEnforce() (bool, error) {
	value := strings.TrimSpace(os.Getenv("CLUSTER_OPERATOR_ENFORCE"))
	if value == "" {
		return false, nil
	}
	on, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("CLUSTER_OPERATOR_ENFORCE: %w", err)
	}
	return on, nil
}

// buildPRReviewer adds the capacity review to the review activities. Without
// Prometheus it only publishes the code review. The enforce mode then stops the
// worker, because a gate that cannot look must not pass.
func buildPRReviewer(cfg roles.Config, metrics *clusterop.ReviewMetrics) (*clusterop.PRReviewer, error) {
	enforce, err := clusterOperatorEnforce()
	if err != nil {
		return nil, err
	}
	out := &clusterop.PRReviewer{ReviewApplyActivities: buildReviewApplyActivities(cfg), Enforce: enforce, Metrics: metrics}
	base := prometheusURL()
	if base != "" {
		out.Querier = clusterop.Prometheus{URL: base}
	}
	artifacts := strings.TrimSpace(cfg.ArtifactsURL)
	if artifacts != "" {
		out.Intents = &author.HTTPWorkItemFencingClient{BaseURL: artifacts, TokenFile: cfg.ArtifactsTokenFile}
	}
	if enforce && (base == "" || artifacts == "") {
		return nil, errors.New("the enforce mode of the ClusterOperator needs PROMETHEUS_URL and the URL of factory-artifacts")
	}
	return out, nil
}

// buildClusterIncidents gives nil without Prometheus, a tracker or
// factory-artifacts.
func buildClusterIncidents(cfg roles.Config, temporalClient workflowStarter, metrics func() *clusterop.IncidentMetrics) *schedules.ClusterIncidentResponder {
	base := prometheusURL()
	if base == "" || strings.TrimSpace(cfg.ItsaplanURL) == "" || strings.TrimSpace(cfg.ArtifactsURL) == "" {
		return nil
	}
	return &schedules.ClusterIncidentResponder{
		Detector: clusterop.Detector{
			Querier:    clusterop.Prometheus{URL: base},
			ActiveWork: liveOpenWork{Temporal: temporalClient}.activeSince,
		},
		Tracker: &liveIncidentTracker{
			Tracker: &author.ItsaplanClient{BaseURL: cfg.ItsaplanURL, APIKeyFile: cfg.ItsaplanKeyFile},
			Project: defaultHomeProject,
		},
		Intents: &author.HTTPWorkItemFencingClient{BaseURL: cfg.ArtifactsURL, TokenFile: cfg.ArtifactsTokenFile},
		Metrics: metrics(),
	}
}

const (
	openFactoryRuns = `(WorkflowType = 'FeatureWorkflow' OR WorkflowType = 'WorkItemWorkflow' OR WorkflowType = 'PRReviewWorkflow') AND ExecutionStatus = 'Running'`
	// outsideWait is longer than one run of pr-checks with its wait for an
	// executor, and than one turn of an orchestrator.
	outsideWait = 75 * time.Minute
)

// liveOpenWork finds the open work that the factory must move now.
type liveOpenWork struct {
	Temporal workflowStarter
	Now      func() time.Time
}

// activeSince names one run that was open and active for that time. It is empty
// when there is none.
func (c liveOpenWork) activeSince(ctx context.Context, age time.Duration) (string, error) {
	lister, can := c.Temporal.(workflowReader)
	if !can {
		return "", errors.New("the Temporal client cannot list workflows")
	}
	now := time.Now()
	if c.Now != nil {
		now = c.Now()
	}
	request := &workflowservice.ListWorkflowExecutionsRequest{
		Query:    fmt.Sprintf("%s AND StartTime < '%s'", openFactoryRuns, now.UTC().Add(-age).Format(time.RFC3339)),
		PageSize: deliveryRunPage,
	}
	for page := 0; page < deliveryRunPages; page++ {
		res, err := lister.ListWorkflow(ctx, request)
		if err != nil {
			return "", fmt.Errorf("list the open runs: %w", err)
		}
		for _, info := range res.GetExecutions() {
			id := info.GetExecution().GetWorkflowId()
			active, err := c.active(ctx, id, now, age)
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			if err != nil {
				// A run that gives no answer is not one that waits on purpose.
				slog.WarnContext(ctx, "an open run did not give its status", "workflow", id, "error", err)
				active = true
			}
			if active {
				return id, nil
			}
		}
		if request.NextPageToken = res.GetNextPageToken(); len(request.NextPageToken) == 0 {
			return "", nil
		}
	}
	return "", fmt.Errorf("more than %d runs are open", deliveryRunPages*deliveryRunPage)
}

// active says that the factory itself must move the run. A wait for a person, for
// CI or for another run is not active, and that other run has its own row.
func (c liveOpenWork) active(ctx context.Context, id string, now time.Time, age time.Duration) (bool, error) {
	waits := func(since time.Time) bool { return !since.IsZero() && now.Sub(since) < outsideWait }
	switch {
	case strings.HasPrefix(id, "feature/"):
		s, err := queryFeature(ctx, c.Temporal, id)
		return !s.WaitingForHumanAnswer() && s.ActiveChildren() == 0 && !waits(s.TurnSince), err
	case strings.HasPrefix(id, "pr-review/"):
		// An idle review stays open for a day, and a round can be one short poll.
		s, err := queryStatus[workflows.PRReviewStatus](ctx, c.Temporal, id, workflows.QueryReviewStatus)
		return !s.WorkingSince.IsZero() && now.Sub(s.WorkingSince) >= age, err
	}
	item, err := queryStatus[workflows.WorkItemStatus](ctx, c.Temporal, id, workflows.QueryWorkItemStatus)
	if err != nil || waits(item.OutsideSince) {
		return false, err
	}
	owner, repo, ok := strings.Cut(item.Repository, "/")
	if !ok || !item.AwaitingDelivery || item.PRNumber == 0 {
		return true, nil
	}
	pr, err := queryStatus[workflows.PRReviewStatus](ctx, c.Temporal, workflows.PRReviewWorkflowID(owner, repo, item.PRNumber), workflows.QueryReviewStatus)
	return pr.LastVerdict != review.VerdictWaitingHumanGate, err
}

// incidentTrackerClient is the part of the tracker that the responder uses.
type incidentTrackerClient interface {
	GetProject(ctx context.Context, projectKey string) (*author.TrackerProject, error)
	ListTrackerIssues(ctx context.Context, projectKey string, columnID int64) ([]author.TrackerIssue, error)
	CreateLabel(ctx context.Context, projectKey, name string) (int64, error)
	PutProposal(ctx context.Context, projectKey, proposalKey string, req author.ProposalRequest) (author.ProposalResponse, error)
}

// liveIncidentTracker files the issues of the incident responder in itsaplan.
type liveIncidentTracker struct {
	Tracker incidentTrackerClient
	Project string
}

func (t *liveIncidentTracker) OpenIncidents(ctx context.Context) ([]string, error) {
	project, err := t.Tracker.GetProject(ctx, t.Project)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, col := range project.Columns {
		switch strings.ToLower(strings.TrimSpace(col.StateType)) {
		case "completed", "canceled", "cancelled":
			continue
		}
		issues, err := t.Tracker.ListTrackerIssues(ctx, t.Project, col.ID)
		if err != nil {
			return nil, err
		}
		for _, issue := range issues {
			if !issue.Archived && issue.ArchivedAt == nil {
				out = append(out, issue.Description)
			}
		}
	}
	return out, nil
}

const (
	needsHumanLabel  = "needs-human"
	maxTrackerChoice = 480 // itsaplan takes 500 characters
)

func (t *liveIncidentTracker) FileIncident(ctx context.Context, issue schedules.IncidentIssue) (bool, error) {
	project, err := t.Tracker.GetProject(ctx, t.Project)
	if err != nil {
		return false, err
	}
	priority := "high"
	req := author.ProposalRequest{Title: issue.Title, Description: issue.Description, Priority: &priority}
	for _, col := range project.Columns {
		switch strings.ToLower(strings.TrimSpace(col.Name)) {
		case "todo", "to do", "ready":
			if req.ColumnID == nil {
				req.ColumnID = &col.ID
			}
		}
	}
	if req.ColumnID == nil {
		return false, fmt.Errorf("itsaplan: project %s has no Todo column", t.Project)
	}
	assignee := func(kind, name string) (*string, error) {
		for _, a := range project.Assignees {
			if a.UserID != "" && strings.EqualFold(a.Kind, kind) && strings.EqualFold(a.Username, name) {
				return &a.UserID, nil
			}
		}
		return nil, fmt.Errorf("itsaplan: project %s has no %s %s", t.Project, kind, name)
	}
	if len(issue.Choices) == 0 {
		if req.DelegateUserID, err = assignee("agent", "task-agent"); err != nil {
			return false, err
		}
	} else {
		if req.AssigneeUserID, err = assignee("member", "joe"); err != nil {
			return false, err
		}
		label, err := t.needsHuman(ctx, project)
		if err != nil {
			return false, err
		}
		req.LabelIDs = []int64{label}
		for _, choice := range issue.Choices {
			if r := []rune(choice); len(r) > maxTrackerChoice {
				choice = string(r[:maxTrackerChoice]) + "…"
			}
			req.Choices = append(req.Choices, choice)
		}
	}
	res, err := t.Tracker.PutProposal(ctx, t.Project, issue.Key, req)
	return res.Created, err
}

func needsHumanID(project *author.TrackerProject) int64 {
	for _, l := range project.Labels {
		if strings.EqualFold(strings.TrimSpace(l.Name), needsHumanLabel) {
			return l.ID
		}
	}
	return 0
}

// needsHuman gives the ID of the label, and makes the label when it is missing.
func (t *liveIncidentTracker) needsHuman(ctx context.Context, project *author.TrackerProject) (int64, error) {
	if id := needsHumanID(project); id != 0 {
		return id, nil
	}
	id, err := t.Tracker.CreateLabel(ctx, t.Project, needsHumanLabel)
	if !conflict.IsConflict(err) {
		return id, err
	}
	// Something else made the label after the read of the project.
	again, readErr := t.Tracker.GetProject(ctx, t.Project)
	if readErr != nil {
		return 0, readErr
	}
	if id := needsHumanID(again); id != 0 {
		return id, nil
	}
	// Not a wrapped conflict: that means an issue that exists.
	return 0, fmt.Errorf("itsaplan: project %s has no label %s: %v", t.Project, needsHumanLabel, err)
}

var _ schedules.IncidentTracker = (*liveIncidentTracker)(nil)
