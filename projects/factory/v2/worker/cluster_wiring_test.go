package main

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/clusterop"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

func TestBuildPRReviewer(t *testing.T) {
	cfg := roles.Config{RequiredChecks: []string{"pr-checks"}, ArtifactsURL: "http://artifacts"}
	for name, tc := range map[string]struct {
		enforce, prometheus string
		cfg                 roles.Config
		want, fails         bool
	}{
		"the default":                   {prometheus: "http://prometheus/", cfg: cfg},
		"observe":                       {enforce: "false", prometheus: "http://prometheus/", cfg: cfg},
		"observe without Prometheus":    {enforce: "false", cfg: cfg},
		"observe without the artifacts": {prometheus: "http://prometheus/"},
		"enforce":                       {enforce: "true", prometheus: "http://prometheus/", cfg: cfg, want: true},
		"enforce without Prometheus":    {enforce: "true", cfg: cfg, fails: true},
		"enforce without the artifacts": {enforce: "true", prometheus: "http://prometheus/", fails: true},
		"no boolean":                    {enforce: "yes", prometheus: "http://prometheus/", cfg: cfg, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CLUSTER_OPERATOR_ENFORCE", tc.enforce)
			t.Setenv("PROMETHEUS_URL", tc.prometheus)
			got, err := buildPRReviewer(tc.cfg, nil)
			if (err != nil) != tc.fails {
				t.Fatalf("got %+v, %v", got, err)
			}
			if err != nil {
				return
			}
			if got.Enforce != tc.want || (got.Querier != nil) != (tc.prometheus != "") || (got.Intents != nil) != (tc.cfg.ArtifactsURL != "") ||
				!slices.Equal(got.Policy.RequiredChecks, tc.cfg.RequiredChecks) {
				t.Errorf("got %+v", got)
			}
		})
	}
}

// A worker with an enforce mode that cannot look must not start.
func TestEnforceWithoutPrometheusStopsTheWorker(t *testing.T) {
	t.Setenv("CLUSTER_OPERATOR_ENFORCE", "true")
	t.Setenv("PROMETHEUS_URL", "")
	cfg := roles.Config{Role: roles.RoleReviewApply, ArtifactsURL: "http://artifacts"}
	if err := registerRoleHandlers(&recordingWorker{}, cfg, nil); err == nil || !strings.Contains(err.Error(), "PROMETHEUS_URL") {
		t.Errorf("got %v", err)
	}
}

func TestBuildClusterIncidents(t *testing.T) {
	cfg := roles.Config{ItsaplanURL: "http://itsaplan", ArtifactsURL: "http://artifacts"}
	metrics := 0
	build := func(cfg roles.Config) *schedules.ClusterIncidentResponder {
		return buildClusterIncidents(cfg, &fakeWorkflowStarter{}, func() *clusterop.IncidentMetrics { metrics++; return nil })
	}
	t.Setenv("PROMETHEUS_URL", "")
	if build(cfg) != nil {
		t.Error("without Prometheus the responder must be off")
	}
	t.Setenv("PROMETHEUS_URL", "http://prometheus")
	if build(roles.Config{ArtifactsURL: "http://artifacts"}) != nil || build(roles.Config{ItsaplanURL: "http://itsaplan"}) != nil {
		t.Error("without a tracker or the artifacts the responder must be off")
	}
	// A heartbeat without a responder would only get old.
	if metrics != 0 {
		t.Error("a responder that is off has metrics")
	}
	if got := build(cfg); got == nil || got.Detector == nil || got.Tracker == nil || got.Intents == nil || metrics != 1 {
		t.Errorf("got %+v", got)
	}
}

// openRuns is a Temporal with open runs and their statuses. An error is the
// answer of a run without a worker.
type openRuns struct {
	fakeExperimentClient
	status map[string]any
}

func (o *openRuns) QueryWorkflow(_ context.Context, id, _, _ string, _ ...any) (converter.EncodedValue, error) {
	status, ok := o.status[id]
	if err, failed := status.(error); failed || !ok {
		return nil, cmp.Or(err, error(serviceerror.NewNotFound("no run")))
	}
	payloads, err := converter.GetDefaultDataConverter().ToPayloads(status)
	return client.NewValue(payloads), err
}

func TestOpenWork(t *testing.T) {
	const feature, item, pr = "feature/homelab/HOME/HOME-1", "wi/homelab/HOME/HOME-2", "pr-review/o/r/7"
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	ago := func(minutes int) time.Time { return now.Add(-time.Duration(minutes) * time.Minute) }
	delivery := workflows.WorkItemStatus{Repository: "o/r", PRNumber: 7, AwaitingDelivery: true, OutsideSince: ago(80)}
	waiting := workflows.FeatureStatus{State: workflows.FeatureAwaitChoice}
	for name, tc := range map[string]struct {
		id     string
		status any
		review any // of the PR of the item
		active bool
	}{
		"a feature":                                       {id: feature, status: workflows.FeatureStatus{State: workflows.FeatureExecute}, active: true},
		"a feature that waits for a person":               {id: feature, status: waiting},
		"a feature with a budget escalation for a person": {id: feature, status: workflows.FeatureStatus{State: workflows.FeatureAwaitChoice, Escalation: &workflows.FeatureEscalation{RequestKey: "r-1"}, AskedHuman: true}},
		"a feature with a budget escalation for factory":  {id: feature, status: workflows.FeatureStatus{State: workflows.FeatureAwaitChoice, Escalation: &workflows.FeatureEscalation{RequestKey: "r-1"}}, active: true},
		"a feature that waits for its children":           {id: feature, status: workflows.FeatureStatus{State: workflows.FeatureExecute, Children: []workflows.FeatureChildState{{Status: "running"}}}},
		"a turn of a feature":                             {id: feature, status: workflows.FeatureStatus{State: workflows.FeaturePlan, TurnSince: ago(20)}},
		"a turn that hangs":                               {id: feature, status: workflows.FeatureStatus{State: workflows.FeaturePlan, TurnSince: ago(80)}, active: true},
		"a review":                                        {id: pr, status: workflows.PRReviewStatus{WorkingSince: ago(20)}, active: true},
		"an idle review":                                  {id: pr, status: workflows.PRReviewStatus{LastVerdict: review.VerdictApproved}},
		"a short round of an idle review":                 {id: pr, status: workflows.PRReviewStatus{WorkingSince: ago(1)}},
		"an item, also before its admission":              {id: item, status: workflows.WorkItemStatus{Repository: "o/r"}, active: true},
		"an item in CI":                                   {id: item, status: workflows.WorkItemStatus{Repository: "o/r", OutsideSince: ago(40)}},
		"CI that hangs":                                   {id: item, status: workflows.WorkItemStatus{Repository: "o/r", OutsideSince: ago(80)}, active: true},
		"a PR that does not move":                         {id: item, status: delivery, review: workflows.PRReviewStatus{LastVerdict: review.VerdictWaitingCI}, active: true},
		"a PR that waits for a person":                    {id: item, status: delivery, review: workflows.PRReviewStatus{LastVerdict: review.VerdictWaitingHumanGate}},
		"a PR without a review":                           {id: item, status: delivery, active: true},
		"no worker answers":                               {id: item, status: errors.New("deadline exceeded"), active: true},
	} {
		t.Run(name, func(t *testing.T) {
			temporal := &openRuns{status: map[string]any{"feature/idle": waiting, tc.id: tc.status}}
			temporal.pages = [][]string{{"feature/idle"}, {tc.id}}
			if tc.review != nil {
				temporal.status[pr] = tc.review
			}
			got, err := liveOpenWork{Temporal: temporal, Now: func() time.Time { return now }}.activeSince(t.Context(), 15*time.Minute)
			if err != nil || (got == tc.id) != tc.active || got != "" && !tc.active {
				t.Errorf("got %q, %v", got, err)
			}
			if want := openFactoryRuns + " AND StartTime < '2027-01-01T11:45:00Z'"; temporal.lists[0] != want || !strings.Contains(want, "PRReviewWorkflow") {
				t.Errorf("got the query %s", temporal.lists[0])
			}
		})
	}
	for name, temporal := range map[string]workflowStarter{
		"no list":               &openRuns{fakeExperimentClient: fakeExperimentClient{fakeRunReader: fakeRunReader{fakeWorkflowStarter: fakeWorkflowStarter{countErr: errors.New("down")}}}},
		"a list without end":    &openRuns{fakeExperimentClient: fakeExperimentClient{endless: true}},
		"a client that can not": &fakeWorkflowStarter{},
	} {
		if got, err := (liveOpenWork{Temporal: temporal}).activeSince(t.Context(), time.Hour); err == nil {
			t.Errorf("%s: got %q", name, got)
		}
	}
}

type fakeIncidentProject struct {
	project author.TrackerProject
	issues  map[int64][]author.TrackerIssue
	labels  int
	key     string
	// labelErr is the answer to a new label. Then later reads have the label.
	labelErr error
	late     bool
	reads    int
	req      author.ProposalRequest
}

func (f *fakeIncidentProject) GetProject(context.Context, string) (*author.TrackerProject, error) {
	f.reads++
	project := f.project
	if f.late && f.reads > 1 {
		project.Labels = append(project.Labels, struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		}{7, "needs-human"})
	}
	return &project, nil
}

func (f *fakeIncidentProject) ListTrackerIssues(_ context.Context, _ string, column int64) ([]author.TrackerIssue, error) {
	return f.issues[column], nil
}

func (f *fakeIncidentProject) CreateLabel(context.Context, string, string) (int64, error) {
	f.labels++
	return 9, f.labelErr
}

func (f *fakeIncidentProject) PutProposal(_ context.Context, _, key string, req author.ProposalRequest) (author.ProposalResponse, error) {
	f.key, f.req = key, req
	return author.ProposalResponse{Created: true}, nil
}

func incidentProject() *fakeIncidentProject {
	f := &fakeIncidentProject{issues: map[int64][]author.TrackerIssue{
		1: {{Description: "open"}, {Description: "archived", TrackerIssueRef: author.TrackerIssueRef{Archived: true}}},
		4: {{Description: "done"}},
	}}
	f.project.Columns = append(f.project.Columns, []struct {
		ID        int64  `json:"id"`
		Name      string `json:"name"`
		StateType string `json:"stateType"`
	}{{1, "Backlog", "backlog"}, {2, "Todo", "unstarted"}, {4, "Done", "completed"}, {5, "Canceled", "canceled"}}...)
	f.project.Assignees = append(f.project.Assignees, []struct {
		UserID   string `json:"userId"`
		Username string `json:"username"`
		Kind     string `json:"kind"`
	}{{"bot", "joe", "agent"}, {"joe-id", "joe", "member"}, {"agent-id", "task-agent", "agent"}}...)
	return f
}

func TestLiveIncidentTracker(t *testing.T) {
	f := incidentProject()
	tracker := &liveIncidentTracker{Tracker: f, Project: "HOME"}
	if open, err := tracker.OpenIncidents(t.Context()); err != nil || !slices.Equal(open, []string{"open"}) {
		t.Errorf("got %v, %v", open, err)
	}

	created, err := tracker.FileIncident(t.Context(), schedules.IncidentIssue{Key: "k", Title: "T", Description: "D"})
	if err != nil || !created || f.key != "k" || *f.req.ColumnID != 2 || *f.req.DelegateUserID != "agent-id" || f.req.AssigneeUserID != nil || f.labels != 0 {
		t.Errorf("a remediation: got %+v, %v", f.req, err)
	}

	_, err = tracker.FileIncident(t.Context(), schedules.IncidentIssue{Key: "k", Title: "T", Choices: []string{strings.Repeat("é", 600), "b"}})
	if err != nil || *f.req.AssigneeUserID != "joe-id" || f.req.DelegateUserID != nil || !slices.Equal(f.req.LabelIDs, []int64{9}) ||
		len(f.req.Choices) != 2 || len([]rune(f.req.Choices[0])) > 500 {
		t.Errorf("an escalation: got %+v, %v", f.req, err)
	}

	f.project.Assignees = nil
	if _, err := tracker.FileIncident(t.Context(), schedules.IncidentIssue{Key: "k", Title: "T"}); err == nil {
		t.Error("an issue without an agent must be an error")
	}
}

// A conflict of the label is no conflict of the issue.
func TestIncidentLabelConflict(t *testing.T) {
	issue := schedules.IncidentIssue{Key: "k", Title: "T", Choices: []string{"a", "b"}}
	f := incidentProject()
	f.labelErr, f.late = conflict.NewConflictError(errors.New("the label exists")), true
	tracker := &liveIncidentTracker{Tracker: f, Project: "HOME"}
	if created, err := tracker.FileIncident(t.Context(), issue); err != nil || !created || !slices.Equal(f.req.LabelIDs, []int64{7}) {
		t.Errorf("a label that came meanwhile: got %v, %v with %+v", created, err, f.req)
	}
	f = incidentProject()
	f.labelErr = conflict.NewConflictError(errors.New("the label exists"))
	tracker.Tracker = f
	if _, err := tracker.FileIncident(t.Context(), issue); err == nil || conflict.IsConflict(err) || f.key != "" {
		t.Errorf("no label: got %v, and wrote %q", err, f.key)
	}
}
