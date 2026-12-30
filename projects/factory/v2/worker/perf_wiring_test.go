package main

import (
	"strings"
	"testing"

	enumspb "go.temporal.io/api/enums/v1"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

func TestLiveExperimentRunner(t *testing.T) {
	temporal := &fakeExperimentClient{runs: 2}
	runner := &liveExperimentRunner{Temporal: temporal}
	in := author.ExperimentStart{
		Binding: "homelab", Project: "HOME", IssueKey: "HOME-7", IssueID: 7, Repository: "o/r", BaseRef: "main", ContractPath: "projects/a/experiment.yaml",
		BaselineSHA: strings.Repeat("a", 40), EvaluatorTemplate: "evaluator", BudgetPool: author.PerfPool, PerfWorkflowID: "perf-orchestrator/homelab/HOME", RunKey: "mine",
	}
	if ok, err := runner.StartExperiment(t.Context(), in); err != nil || !ok || temporal.started[0] != "exp/homelab/HOME/HOME-7" {
		t.Fatalf("started = %t, %v, %v", ok, err, temporal.started)
	}
	got := temporal.lastIn.(workflows.ExperimentInput)
	if got.BudgetPool != author.PerfPool || got.PerfWorkflowID != in.PerfWorkflowID || got.BaselineSHA != in.BaselineSHA || got.ContractPath != in.ContractPath ||
		got.IssueID != 7 || got.EvaluatorTemplate != "evaluator" || temporal.lastStartOpts.TaskQueue != string(roles.RoleAuthorRunner) {
		t.Fatalf("input = %+v", got)
	}

	temporal.info = run(t, enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, "mine")
	if ok, err := runner.StartExperiment(t.Context(), in); err != nil || !ok || len(temporal.started) != 1 {
		t.Fatalf("a retry of the same start = %t, %v, %v", ok, err, temporal.started)
	}
	if open, key, err := runner.ExperimentRun(t.Context(), "homelab", "HOME", "HOME-7"); err != nil || !open || key != "mine" {
		t.Fatalf("run = %t, %q, %v", open, key, err)
	}
	temporal.info = run(t, enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, "other")
	if ok, err := runner.StartExperiment(t.Context(), in); err != nil || ok || len(temporal.started) != 1 {
		t.Fatalf("a run of another = %t, %v", ok, err)
	}
	if err := runner.StopExperiment(t.Context(), "homelab", "HOME", "HOME-7", "perf orchestrator", "r"); err != nil || len(temporal.stops) != 2 || temporal.stops[0] != workflows.SignalExperimentStop {
		t.Fatalf("stops = %v, %v", temporal.stops, err)
	}
	if n, err := runner.RunningExperiments(t.Context()); err != nil || n != 2 || temporal.query != runningExperiments {
		t.Fatalf("running = %d, %v, query = %s", n, err, temporal.query)
	}

	temporal.info = nil
	if open, _, err := runner.ExperimentRun(t.Context(), "homelab", "HOME", "HOME-7"); err != nil || open {
		t.Fatalf("no run = %t, %v", open, err)
	}
	if err := runner.StopExperiment(t.Context(), "homelab", "HOME", "HOME-7", "perf orchestrator", "r"); err != nil {
		t.Fatal(err)
	}
}

func TestParsePerfContract(t *testing.T) {
	raw := pilotContract(t)
	c, err := parsePerfContract([]byte(raw))
	if err != nil || c.IssueKey != "HOME-2806" || c.TargetArea == "" || c.BudgetUnits != 15_000_000 || c.Metric == "" || c.Direction == "" || c.MinDeltaPct <= 0 {
		t.Fatalf("contract = %+v, %v", c, err)
	}
	if _, err := parsePerfContract([]byte(raw + "extra: 1\n")); err == nil {
		t.Fatal("accepted an unknown field")
	}
}
