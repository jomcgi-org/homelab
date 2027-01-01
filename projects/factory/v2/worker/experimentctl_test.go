package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment/experimenttest"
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

	factory  workflows.FactoryOrchestratorStatus
	queryErr error
	pages    [][]string // the workflow IDs of ListWorkflow
	lists    []string   // its queries
	endless  bool       // ListWorkflow always has one more page
	update   client.UpdateWorkflowOptions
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

func (f *fakeExperimentClient) ListWorkflow(_ context.Context, req *workflowservice.ListWorkflowExecutionsRequest) (*workflowservice.ListWorkflowExecutionsResponse, error) {
	if f.countErr != nil {
		return nil, f.countErr
	}
	f.lists = append(f.lists, req.Query)
	res := &workflowservice.ListWorkflowExecutionsResponse{}
	page := len(req.NextPageToken) // the token of page n has n bytes
	if page < len(f.pages) {
		for _, id := range f.pages[page] {
			res.Executions = append(res.Executions, &workflowpb.WorkflowExecutionInfo{Execution: &commonpb.WorkflowExecution{WorkflowId: id}})
		}
	}
	if f.endless || page+1 < len(f.pages) {
		res.NextPageToken = make([]byte, page+1)
	}
	return res, nil
}

// experimentInfo is what Temporal keeps of the start of an experiment.
func experimentInfo(t *testing.T, status enumspb.WorkflowExecutionStatus, runKey string, run author.ExperimentRun) *workflowpb.WorkflowExecutionInfo {
	t.Helper()
	info := &workflowpb.WorkflowExecutionInfo{
		Execution: &commonpb.WorkflowExecution{RunId: "run-1"}, Status: status, Memo: &commonpb.Memo{Fields: map[string]*commonpb.Payload{}},
	}
	for name, value := range map[string]any{memoBudgetRun: runKey, memoExperiment: run} {
		payload, err := converter.GetDefaultDataConverter().ToPayload(value)
		if err != nil {
			t.Fatal(err)
		}
		info.Memo.Fields[name] = payload
	}
	return info
}

func (f *fakeExperimentClient) ExecuteWorkflow(ctx context.Context, opts client.StartWorkflowOptions, workflow any, args ...any) (client.WorkflowRun, error) {
	_, err := f.fakeRunReader.ExecuteWorkflow(ctx, opts, workflow, args...)
	return fakeRun{}, err
}

func (f *fakeExperimentClient) QueryWorkflow(_ context.Context, _, runID, queryType string, _ ...any) (converter.EncodedValue, error) {
	if f.queryErr != nil {
		return nil, f.queryErr
	}
	var status any = f.status
	if queryType == workflows.QueryPerfStatus {
		status = f.perf
	} else if queryType == workflows.QueryFactoryStatus {
		status = f.factory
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
	raw, err := os.ReadFile("../../../../projects/factory/discord/render/experiment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func startArgs(more ...string) []string {
	return append([]string{
		"start", "--contract=-", "--contract-path=projects/factory/discord/render/experiment.yaml",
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
	const id = "exp/homelab"
	in, ok := f.lastIn.(workflows.ExperimentInput)
	if !ok || len(f.started) != 1 || f.started[0] != id || f.lastStartOpts.TaskQueue != "author-runner" || !f.lastStartOpts.WorkflowExecutionErrorWhenAlreadyStarted {
		t.Fatalf("started %v with %+v", f.started, f.lastStartOpts)
	}
	if in.IssueKey != "HOME-2827" || in.Project != "HOME" || in.IssueID != 7 || in.EvaluatorTemplate != "evaluator-v2" || in.BaselineSHA != strings.Repeat("a", 40) {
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

func TestExperimentStartExplorerOverrides(t *testing.T) {
	t.Setenv("FACTORY_V2_TEMPORAL_ADDRESS", "temporal:7233")
	contract := pilotContract(t) + "  explorer_cli: claude\n  explorer_model: claude-opus-5-6\n"
	for _, tc := range []struct {
		args       []string
		cli, model string
	}{
		{nil, "", ""},
		{[]string{"--explorer-cli=codex"}, "codex", ""},
		{[]string{"--explorer-model=claude-sonnet-5-6"}, "", "claude-sonnet-5-6"},
		{[]string{"--explorer-cli=codex", "--explorer-model=gpt-6.2-astra"}, "codex", "gpt-6.2-astra"},
	} {
		f := &fakeExperimentClient{}
		if _, err := f.command(t, contract, startArgs(tc.args...)...); err != nil {
			t.Fatal(err)
		}
		in := f.lastIn.(workflows.ExperimentInput)
		if in.ExplorerCLI != tc.cli || in.ExplorerModel != tc.model {
			t.Errorf("args %v: input = %+v", tc.args, in)
		}
	}
}

func TestExperimentStartRefuses(t *testing.T) {
	t.Setenv("FACTORY_V2_TEMPORAL_ADDRESS", "temporal:7233")
	good := pilotContract(t)
	replay, err := os.ReadFile("../../../../projects/factory/reviewer/eval/experiment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		client   fakeExperimentClient
		contract string
		args     []string
		want     string
		dials    bool
	}{
		"a running experiment": {client: fakeExperimentClient{runs: 1}, contract: good, args: startArgs(), want: "run already", dials: true},
		"an experiment that Temporal does not list yet": {
			client:   fakeExperimentClient{fakeRunReader: fakeRunReader{fakeWorkflowStarter: fakeWorkflowStarter{already: map[string]bool{"exp/homelab": true}}}},
			contract: good, args: startArgs(), want: "another experiment runs already", dials: true,
		},
		"a bad contract":        {contract: strings.Replace(good, "confirm_runs: 3", "confirm_runs: 30", 1), args: startArgs(), want: "do not fit in one turn"},
		"unknown explorer CLI":  {contract: good, args: startArgs("--explorer-cli=other"), want: "explorer_cli"},
		"wrong default model":   {contract: good, args: startArgs("--explorer-model=claude-opus-5-6"), want: "explorer_model"},
		"wrong Claude model":    {contract: good, args: startArgs("--explorer-cli=claude", "--explorer-model=gpt-6.3-astra"), want: "explorer_model"},
		"model with whitespace": {contract: good, args: startArgs("--explorer-model=gpt-6.3-astra "), want: "explorer_model"},
		"wrong template":        {contract: good, args: startArgs("--explorer-cli=claude", "--explorer-template=coder-v2-systrap-r5"), want: "explorer_template"},
		"an unknown field":      {contract: good + "extra: 1\n", args: startArgs(), want: "extra"},
		"a short commit":        {contract: good, args: startArgs("--baseline-sha=abc"), want: "full commit ID"},
		"no issue ID":           {contract: good, args: startArgs("--issue-id=0"), want: "--issue-id"},
		"no template":           {contract: good, args: startArgs("--evaluator-template="), want: "are required"},
		"a stray argument":      {contract: good, args: startArgs("now"), want: "unexpected argument"},
		"an unknown action":     {args: []string{"pause"}, want: "unknown command"},
		"no action":             {want: "no command"},
		"no template for a live replay": {
			contract: string(replay), args: startArgs("--contract-path=projects/factory/reviewer/eval/experiment.yaml"),
			want: "a broker_replay contract needs --replay-evaluator-template",
		},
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
	f.info = experimentInfo(t, enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, "", author.ExperimentRun{IssueKey: "HOME-2806"})
	out, err := f.command(t, "", "status", "--issue=HOME-2806")
	if err != nil || !strings.Contains(out, `"status": "Running"`) || !strings.Contains(out, `"trials": 4`) {
		t.Fatalf("out = %s, err = %v", out, err)
	}
	if _, err := f.command(t, "", "status", "--issue=HOME-7"); err == nil || !strings.Contains(err.Error(), "the latest one is of HOME-2806") {
		t.Fatalf("the status of another issue: %v", err)
	}
	if _, err := f.command(t, "", "status", "--issue=2806"); err == nil {
		t.Fatal("2806 is not an issue key")
	}
}

func TestExperimentStop(t *testing.T) {
	t.Setenv("FACTORY_V2_TEMPORAL_ADDRESS", "temporal:7233")
	f := &fakeExperimentClient{}
	args := []string{"stop", "--issue=HOME-2806", "--by=operator", "--reason=enough"}
	if _, err := f.command(t, "", args...); err == nil || !strings.Contains(err.Error(), "has no experiment") {
		t.Fatalf("err = %v", err)
	}
	f.info = experimentInfo(t, enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED, "", author.ExperimentRun{IssueKey: "HOME-2806"})
	if _, err := f.command(t, "", args...); err == nil || !strings.Contains(err.Error(), "does not run") {
		t.Fatalf("err = %v", err)
	}
	f.info = experimentInfo(t, enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, "", author.ExperimentRun{IssueKey: "HOME-7"})
	if _, err := f.command(t, "", args...); err == nil || len(f.stops) != 0 {
		t.Fatalf("stopped the experiment of another issue: %v", err)
	}
	f.info = experimentInfo(t, enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, "", author.ExperimentRun{IssueKey: "HOME-2806"})
	if _, err := f.command(t, "", args...); err != nil {
		t.Fatal(err)
	}
	want := workflows.ExperimentStopSignal{IssueKey: "HOME-2806", RequestedBy: "operator", Reason: "enough"}
	if len(f.stops) != 2 || f.stops[0] != workflows.SignalExperimentStop || f.stops[1] != want {
		t.Fatalf("signals = %v", f.stops)
	}
	if _, err := f.command(t, "", "stop", "--issue=HOME-2806"); err == nil {
		t.Fatal("a stop needs a name and a reason")
	}
}

func TestExperimentPutHoldout(t *testing.T) {
	const marker = "private-marker"
	raw := experimenttest.HoldoutPackage(t, marker)
	for _, source := range []string{"stdin", "file"} {
		t.Run(source, func(t *testing.T) {
			var stored []byte
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.URL.Path != "/internal/v1/experiments/replay-holdout/sample-v1.tar" || r.Header.Get("Authorization") != "Bearer test" {
					t.Error("unexpected artifact request")
					w.WriteHeader(http.StatusForbidden)
					return
				}
				switch r.Method {
				case http.MethodGet:
					if stored == nil {
						http.Error(w, marker, http.StatusNotFound)
					} else {
						_, _ = w.Write(stored)
					}
				case http.MethodPut:
					if stored != nil {
						t.Error("attempt to overwrite an existing package")
					}
					stored, _ = io.ReadAll(r.Body)
					w.WriteHeader(http.StatusCreated)
				default:
					t.Errorf("unexpected %s", r.Method)
				}
			}))
			defer server.Close()
			dir := t.TempDir()
			file := func(name string, data []byte) string {
				t.Helper()
				path := filepath.Join(dir, name)
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
				return path
			}
			cfg := file("worker.yaml", []byte(fmt.Sprintf("role: author-apply\nartifactsUrl: %s\nartifactsTokenFile: %s\n", server.URL, file("token", []byte("test")))))
			f := new(fakeExperimentClient)
			run := func(name string, data []byte) (string, error) {
				t.Helper()
				path, input := "-", string(data)
				if source == "file" {
					path, input = file("package.tar", data), ""
				}
				return f.command(t, input, "put-holdout", "--config", cfg, "--name", name, "--file", path)
			}
			for _, bad := range [][]byte{
				[]byte(marker), raw[:len(raw)/2], bytes.Replace(raw, []byte("fixture_v1"), []byte("fixture_xx"), 1),
				bytes.Replace(raw, []byte(`{"pr":1}`), []byte(`{"pr":2}`), 1), append(bytes.Clone(raw), marker...),
			} {
				if out, err := run("sample-v1", bad); err == nil || out != "" || strings.Contains(err.Error(), marker) {
					t.Fatal("invalid package accepted or disclosed")
				}
			}
			if _, err := run("../other", raw); err == nil || requests != 0 {
				t.Fatal("invalid input reached the artifact service")
			}
			out, err := run("sample-v1", raw)
			var report map[string]any
			if err != nil || json.Unmarshal([]byte(out), &report) != nil || len(report) != 3 || report["name"] != "sample-v1" ||
				report["size"] != float64(len(raw)) || report["sha256"] != fmt.Sprintf("%x", sha256.Sum256(raw)) || !bytes.Equal(stored, raw) {
				t.Fatalf("upload or receipt failed: %v", err)
			}
			out, err = run("sample-v1", experimenttest.HoldoutPackage(t, marker+"-changed"))
			if err == nil || out != "" || strings.Contains(err.Error(), marker) || !bytes.Equal(stored, raw) || f.dialed.Role != "" {
				t.Fatal("duplicate upload replaced a package, disclosed content or dialed Temporal")
			}
		})
	}
}
