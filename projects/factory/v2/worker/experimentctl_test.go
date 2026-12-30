package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

type fakeRun struct{ client.WorkflowRun }

func (fakeRun) GetRunID() string { return "run-1" }

type fakeExperimentClient struct {
	fakeRunReader
	dialed roles.Config
	runs   int64
	query  string
	status workflows.ExperimentStatus
	perf   workflows.PerfOrchestratorStatus
	update client.UpdateWorkflowOptions
}

type fakeUpdate struct {
	client.WorkflowUpdateHandle
	ack workflows.FeatureUpdateAck
}

func (u fakeUpdate) Get(_ context.Context, out any) error {
	*out.(*workflows.FeatureUpdateAck) = u.ack
	return nil
}

func (f *fakeExperimentClient) UpdateWorkflow(_ context.Context, opts client.UpdateWorkflowOptions) (client.WorkflowUpdateHandle, error) {
	if f.info == nil {
		return nil, serviceerror.NewNotFound("no run")
	}
	f.update = opts
	return fakeUpdate{ack: workflows.FeatureUpdateAck{Accepted: true, Revision: 1}}, nil
}

func (f *fakeExperimentClient) CountWorkflow(_ context.Context, req *workflowservice.CountWorkflowExecutionsRequest) (*workflowservice.CountWorkflowExecutionsResponse, error) {
	f.query = req.Query
	return &workflowservice.CountWorkflowExecutionsResponse{Count: f.runs}, nil
}

func (f *fakeExperimentClient) ExecuteWorkflow(ctx context.Context, opts client.StartWorkflowOptions, workflow any, args ...any) (client.WorkflowRun, error) {
	_, err := f.fakeRunReader.ExecuteWorkflow(ctx, opts, workflow, args...)
	return fakeRun{}, err
}

func (f *fakeExperimentClient) QueryWorkflow(_ context.Context, _, runID, queryType string, _ ...any) (converter.EncodedValue, error) {
	var status any = f.status
	if queryType == workflows.QueryPerfStatus {
		status = f.perf
	} else if queryType != workflows.QueryExperimentStatus {
		return nil, serviceerror.NewInvalidArgument(queryType)
	}
	if runID != "run-1" {
		return nil, serviceerror.NewInvalidArgument("the run " + runID)
	}
	payloads, err := converter.GetDefaultDataConverter().ToPayloads(status)
	return client.NewValue(payloads), err
}

func (f *fakeExperimentClient) command(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	return f.call(t, stdin, experimentCLI.run, args...)
}

func (f *fakeExperimentClient) call(t *testing.T, stdin string, command func(experimentCLI, context.Context, []string) error, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cli := experimentCLI{stdin: strings.NewReader(stdin), stdout: &out, stderr: t.Output(), dial: func(cfg roles.Config) (experimentClient, func(), error) {
		f.dialed = cfg
		return f, func() {}, nil
	}}
	err := command(cli, t.Context(), args)
	return out.String(), err
}

func pilotContract(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../../../../projects/session-mesh/envoy-module/experiment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func startArgs(more ...string) []string {
	return append([]string{
		"start", "--contract=-", "--contract-path=projects/session-mesh/envoy-module/experiment.yaml",
		"--baseline-sha=" + strings.Repeat("a", 40), "--issue-id=7", "--evaluator-template=evaluator-v2",
	}, more...)
}

func TestExperimentStart(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(config, []byte("role: author-runner\ntemporalAddress: temporal:7233\ntemporalServerName: from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FACTORY_V2_TEMPORAL_SERVER_NAME", "from-env")
	f := &fakeExperimentClient{}
	out, err := f.command(t, pilotContract(t), startArgs("--config="+config, "--temporal-tls-cert=/tls/cert")...)
	if err != nil {
		t.Fatal(err)
	}
	const id = "exp/homelab/HOME/HOME-2806"
	in, ok := f.lastIn.(workflows.ExperimentInput)
	if !ok || len(f.started) != 1 || f.started[0] != id || f.lastStartOpts.TaskQueue != "author-runner" || !f.lastStartOpts.WorkflowExecutionErrorWhenAlreadyStarted {
		t.Fatalf("started %v with %+v", f.started, f.lastStartOpts)
	}
	if in.IssueKey != "HOME-2806" || in.Project != "HOME" || in.IssueID != 7 || in.EvaluatorTemplate != "evaluator-v2" || in.BaselineSHA != strings.Repeat("a", 40) {
		t.Fatalf("input = %+v", in)
	}
	if f.query != runningExperiments {
		t.Fatalf("query = %s", f.query)
	}
	if d := f.dialed; d.TemporalAddress != "temporal:7233" || d.TemporalServerName != "from-env" || d.TemporalTLSCert != "/tls/cert" || d.Namespace != roles.RoleAuthorRunner.DefaultNamespace() {
		t.Fatalf("connection = %+v", d)
	}
	var got map[string]string
	if err := json.Unmarshal([]byte(out), &got); err != nil || got["workflow_id"] != id || got["run_id"] != "run-1" {
		t.Fatalf("out = %s, err = %v", out, err)
	}
}

func TestExperimentStartRefuses(t *testing.T) {
	t.Setenv("FACTORY_V2_TEMPORAL_ADDRESS", "temporal:7233")
	good := pilotContract(t)
	for name, tc := range map[string]struct {
		client   fakeExperimentClient
		contract string
		args     []string
		want     string
		dials    bool
	}{
		"a running experiment": {client: fakeExperimentClient{runs: 1}, contract: good, args: startArgs(), want: "run already", dials: true},
		"the same issue": {
			client:   fakeExperimentClient{fakeRunReader: fakeRunReader{fakeWorkflowStarter: fakeWorkflowStarter{already: map[string]bool{"exp/homelab/HOME/HOME-2806": true}}}},
			contract: good, args: startArgs(), want: "already started", dials: true,
		},
		"a bad contract":    {contract: strings.Replace(good, "confirm_runs: 3", "confirm_runs: 30", 1), args: startArgs(), want: "do not fit in one turn"},
		"an unknown field":  {contract: good + "extra: 1\n", args: startArgs(), want: "extra"},
		"a short commit":    {contract: good, args: startArgs("--baseline-sha=abc"), want: "full commit ID"},
		"no issue ID":       {contract: good, args: startArgs("--issue-id=0"), want: "--issue-id"},
		"no template":       {contract: good, args: startArgs("--evaluator-template="), want: "are required"},
		"a stray argument":  {contract: good, args: startArgs("now"), want: "unexpected argument"},
		"an unknown action": {args: []string{"pause"}, want: "unknown command"},
		"no action":         {want: "no command"},
	} {
		t.Run(name, func(t *testing.T) {
			f := tc.client
			_, err := f.command(t, tc.contract, tc.args...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if len(f.started) != 0 || (f.dialed.Role != "") != tc.dials {
				t.Fatalf("started = %v, connection = %+v", f.started, f.dialed)
			}
		})
	}
}

func TestExperimentStatus(t *testing.T) {
	t.Setenv("FACTORY_V2_TEMPORAL_ADDRESS", "temporal:7233")
	f := &fakeExperimentClient{status: workflows.ExperimentStatus{IssueKey: "HOME-2806", Trials: 4}}
	if _, err := f.command(t, "", "status", "--issue=HOME-2806"); err == nil {
		t.Fatal("an unknown experiment has a status")
	}
	f.info = &workflowpb.WorkflowExecutionInfo{
		Execution: &commonpb.WorkflowExecution{RunId: "run-1"}, Status: enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING,
	}
	out, err := f.command(t, "", "status", "--issue=HOME-2806")
	if err != nil || !strings.Contains(out, `"status": "Running"`) || !strings.Contains(out, `"trials": 4`) {
		t.Fatalf("out = %s, err = %v", out, err)
	}
	if _, err := f.command(t, "", "status", "--issue=2806"); err == nil {
		t.Fatal("2806 is not an issue key")
	}
}

func TestExperimentStop(t *testing.T) {
	t.Setenv("FACTORY_V2_TEMPORAL_ADDRESS", "temporal:7233")
	f := &fakeExperimentClient{}
	args := []string{"stop", "--issue=HOME-2806", "--by=operator", "--reason=enough"}
	if _, err := f.command(t, "", args...); err == nil || !strings.Contains(err.Error(), "does not run") {
		t.Fatalf("err = %v", err)
	}
	f.info = &workflowpb.WorkflowExecutionInfo{}
	if _, err := f.command(t, "", args...); err != nil {
		t.Fatal(err)
	}
	want := workflows.ExperimentStopSignal{RequestedBy: "operator", Reason: "enough"}
	if len(f.stops) != 2 || f.stops[0] != workflows.SignalExperimentStop || f.stops[1] != want {
		t.Fatalf("signals = %v", f.stops)
	}
	if _, err := f.command(t, "", "stop", "--issue=HOME-2806"); err == nil {
		t.Fatal("a stop needs a name and a reason")
	}
}
