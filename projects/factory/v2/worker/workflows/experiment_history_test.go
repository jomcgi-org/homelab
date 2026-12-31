package workflows_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

// The history comes from a Temporal server. It has two explorers, a kept trial, a
// coordinate turn that aborts a turn, a plateau, the reclaim and the pull request.
// A change of the order of the commands needs workflow.GetVersion.
func TestExperimentGoldenHistoryReplay(t *testing.T) {
	path := filepath.Join("..", "testdata", "experiment_workflow.json")
	replayer := worker.NewWorkflowReplayer()
	replayer.RegisterWorkflow(workflows.ExperimentWorkflow)
	if err := replayer.ReplayWorkflowHistoryFromJSONFile(nil, path); err != nil {
		t.Fatal(err)
	}

	other := worker.NewWorkflowReplayer()
	other.RegisterWorkflowWithOptions(func(ctx workflow.Context, in workflows.ExperimentInput) (workflows.ExperimentResult, error) {
		if err := workflow.Sleep(ctx, time.Second); err != nil {
			return workflows.ExperimentResult{}, err
		}
		return workflows.ExperimentWorkflow(ctx, in)
	}, workflow.RegisterOptions{Name: "ExperimentWorkflow"})
	if err := other.ReplayWorkflowHistoryFromJSONFile(nil, path); err == nil {
		t.Fatal("the replay accepted another order of commands")
	}
}

// Replay the same schedule as a continuation with four previous trade-offs.
// Change only the in-memory activity replies. The recorded commands still
// require the abort, the plateau and one publication after eviction.
func TestExperimentArchiveHistoryReplay(t *testing.T) {
	f, err := os.Open(filepath.Join("..", "testdata", "experiment_workflow.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	history, err := client.HistoryFromJSON(f, client.HistoryJSONOptions{})
	if err != nil {
		t.Fatal(err)
	}
	archive := experiment.Archive{
		{SHA: strings.Repeat("c", 40), Scores: []float64{-30, 50}},
		{SHA: strings.Repeat("d", 40), Scores: []float64{-40, 60}},
		{SHA: strings.Repeat("e", 40), Scores: []float64{-50, 70}},
		{SHA: strings.Repeat("f", 40), Scores: []float64{-60, 80}},
	}
	dc := converter.GetDefaultDataConverter()
	for _, event := range history.Events {
		done := event.GetActivityTaskCompletedEventAttributes()
		if done == nil {
			continue
		}
		scheduled := history.Events[done.ScheduledEventId-1].GetActivityTaskScheduledEventAttributes()
		switch scheduled.ActivityType.Name {
		case "RunTrial":
			var trial experiment.TrialOutcome
			if err := dc.FromPayloads(done.Result, &trial); err != nil {
				t.Fatal(err)
			}
			if trial.Decision == experiment.DecisionKept {
				trial.Candidate = &experiment.ArchiveEntry{SHA: trial.BestSHA, Scores: []float64{-80, 100}, Kept: true}
				done.Result, err = dc.ToPayloads(trial)
			}
		case "ReadExperimentIntents":
			var read author.ReadExperimentIntentsResult
			if err := dc.FromPayloads(done.Result, &read); err != nil {
				t.Fatal(err)
			}
			// The fourth old parent lost its slot to the confirmed winner.
			read.Intents = append(read.Intents,
				author.ExperimentIntent{Kind: author.IntentAssignHypothesis, Explorer: "e1", ParentSHA: archive[3].SHA, Reason: "evicted"},
				author.ExperimentIntent{Kind: author.IntentAssignHypothesis, Explorer: "e2", ParentSHA: archive[0].SHA, Reason: "restore recall"})
			done.Result, err = dc.ToPayloads(read)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	replayer := worker.NewWorkflowReplayer()
	replayer.RegisterWorkflowWithOptions(func(ctx workflow.Context, in workflows.ExperimentInput) (workflows.ExperimentResult, error) {
		in.RunID, in.StartedAt = workflow.GetInfo(ctx).WorkflowExecution.RunID, workflow.Now(ctx)
		in.Pareto, in.Archive = true, archive
		return workflows.ExperimentWorkflow(ctx, in)
	}, workflow.RegisterOptions{Name: "ExperimentWorkflow"})
	if err := replayer.ReplayWorkflowHistory(nil, history); err != nil {
		t.Fatal(err)
	}
}
