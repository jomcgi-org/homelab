package main

import (
	"context"
	"testing"

	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/converter"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

type fakeRunReader struct {
	fakeWorkflowStarter
	info  *workflowpb.WorkflowExecutionInfo // the latest run, or nil
	stops []any
}

func (f *fakeRunReader) DescribeWorkflowExecution(context.Context, string, string) (*workflowservice.DescribeWorkflowExecutionResponse, error) {
	if f.info == nil {
		return nil, serviceerror.NewNotFound("no run")
	}
	return &workflowservice.DescribeWorkflowExecutionResponse{WorkflowExecutionInfo: f.info}, nil
}

func (f *fakeRunReader) SignalWorkflow(_ context.Context, _, _, name string, arg any) error {
	if f.info == nil {
		return serviceerror.NewNotFound("no run")
	}
	f.stops = append(f.stops, name, arg)
	return nil
}

func run(t *testing.T, status enumspb.WorkflowExecutionStatus, budgetRunID string) *workflowpb.WorkflowExecutionInfo {
	t.Helper()
	payload, err := converter.GetDefaultDataConverter().ToPayload(budgetRunID)
	if err != nil {
		t.Fatal(err)
	}
	return &workflowpb.WorkflowExecutionInfo{Status: status, Memo: &commonpb.Memo{Fields: map[string]*commonpb.Payload{memoBudgetRun: payload}}}
}

func TestLiveWorkItemRunnerStartsOneRunForEachRequest(t *testing.T) {
	const (
		open   = enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING
		closed = enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED
	)
	in := author.WorkItemStart{
		Binding: "homelab", Project: "HOME", IssueKey: "HOME-7", IssueID: 7, Title: "T", Repository: "o/r", BaseRef: "main",
		FeatureKey: "HOME-1", FeatureWorkflowID: "feature/homelab/HOME/HOME-1", BudgetEnabled: true, BudgetRunID: "mine",
	}
	for name, tc := range map[string]struct {
		latest           *workflowpb.WorkflowExecutionInfo
		started, execute bool
	}{
		"no run":                {nil, true, true},
		"an ended run":          {run(t, closed, "older"), true, true},
		"an open run of others": {run(t, open, "other"), false, false},
		"a lost reply":          {run(t, open, "mine"), true, false},
		"a run that ended fast": {run(t, closed, "mine"), true, false},
	} {
		t.Run(name, func(t *testing.T) {
			temporal := &fakeRunReader{info: tc.latest}
			got, err := (&liveWorkItemRunner{Temporal: temporal}).StartWorkItem(t.Context(), in)
			if err != nil || got != tc.started || (len(temporal.started) == 1) != tc.execute {
				t.Fatalf("started = %t, %v, runs = %v", got, err, temporal.started)
			}
			if !tc.execute {
				return
			}
			item := temporal.lastIn.(workflows.WorkItemInput)
			if item.FeatureKey != "HOME-1" || item.BudgetRunID != "mine" || !item.BudgetEnabled || item.Branch != "factory/home-7" || item.AuthorTemplate == "" {
				t.Fatalf("input = %+v", item)
			}
			if temporal.started[0] != workflows.WorkItemWorkflowID("homelab", "HOME", "HOME-7") || temporal.lastStartOpts.Memo[memoBudgetRun] != "mine" {
				t.Fatalf("options = %+v", temporal.lastStartOpts)
			}
		})
	}

	temporal := &fakeRunReader{}
	runner := &liveWorkItemRunner{Temporal: temporal}
	if err := runner.StopWorkItem(t.Context(), "homelab", "HOME", "HOME-7", "jomcgi", "stop"); err != nil {
		t.Fatal(err)
	}
	if running, err := runner.WorkItemRunning(t.Context(), "homelab", "HOME", "HOME-7"); err != nil || running {
		t.Fatalf("running = %t, %v", running, err)
	}
	temporal.info = run(t, open, "mine")
	if err := runner.StopWorkItem(t.Context(), "homelab", "HOME", "HOME-7", "jomcgi", "stop"); err != nil || len(temporal.stops) != 2 {
		t.Fatalf("stops = %v, %v", temporal.stops, err)
	}
	if running, err := runner.WorkItemRunning(t.Context(), "homelab", "HOME", "HOME-7"); err != nil || !running {
		t.Fatalf("running = %t, %v", running, err)
	}
	if _, err := (&liveWorkItemRunner{}).StartWorkItem(t.Context(), in); err == nil {
		t.Fatal("started without a Temporal client")
	}
}
