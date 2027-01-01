package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

// perfCommand is the operator command of PerfOrchestratorWorkflow. It has the
// connection flags of experimentCommand:
//
//	kubectl exec <author-runner pod> -- worker perf start --config=/etc/factory-v2-worker/config.yaml
const perfCommand = "perf"

const perfUsage = `usage: worker perf <start|status|update|steer|stop> [flags]

  start   start the PerfOrchestratorWorkflow, which picks the next experiment. It
          keeps the holds and the open experiment of the last run
  status  print the state of the perf orchestrator as JSON
  update  change its templates or its heartbeat while it runs
  steer   give it an instruction. One that names an issue lets its contract run again
  stop    end it. An open experiment goes on
`

func runPerfCommand(ctx context.Context, args []string) error { return liveCLI().runPerf(ctx, args) }

func (cli experimentCLI) runPerf(ctx context.Context, args []string) error {
	return cli.dispatch(ctx, args, perfCommand, perfUsage, map[string]actionFlags{
		"start": cli.perfStart, "status": cli.perfStatus, "update": cli.perfUpdate, "steer": cli.perfSteer, "stop": cli.perfStop,
	})
}

func perfWorkflowID() string {
	return workflows.PerfOrchestratorWorkflowID(experimentBinding, defaultHomeProject)
}

func (cli experimentCLI) perfStart(fs *flag.FlagSet) func() (experimentAction, error) {
	in := workflows.PerfOrchestratorInput{
		Binding: experimentBinding, Project: defaultHomeProject, Repository: defaultRepoFull, BaseRef: defaultBaseBranch, AllowedOperators: []string{"jomcgi"},
	}
	fs.StringVar(&in.EvaluatorTemplate, "evaluator-template", "", "Pin the evaluator template (default: follow worker rollouts)")
	fs.StringVar(&in.ReplayEvaluatorTemplate, "replay-evaluator-template", "", "Actor template of the evaluator of broker_replay contracts, which wait without one")
	fs.StringVar(&in.OrchestratorTemplate, "orchestrator-template", "", "Actor template of the perf orchestrator (default: the workflow picks it)")
	fs.StringVar(&in.FactoryWorkflowID, "factory-workflow-id", workflows.FactoryOrchestratorWorkflowID(experimentBinding), "Workflow that reports the busy areas of open delivery runs")
	fs.DurationVar(&in.Heartbeat, "heartbeat", 0, "Time between two wakes without an event (default: the workflow picks it)")
	fresh := fs.Bool("fresh", false, "Start without the plateaus, the stops and the open experiment of the last run")
	return func() (experimentAction, error) {
		if err := workflows.ValidatePerfConfig(in.Heartbeat, in.EvaluatorTemplate, in.ReplayEvaluatorTemplate, in.OrchestratorTemplate); err != nil {
			return nil, err
		}
		in.EvaluatorTemplatePinned = in.EvaluatorTemplate != ""
		return func(ctx context.Context, t experimentClient) error {
			id := perfWorkflowID()
			if !*fresh {
				last, err := lastPerf(ctx, t, id)
				if err != nil {
					return fmt.Errorf("%w. Nothing started. --fresh starts without the state of the last run", err)
				}
				in.Targets, in.Active = last.Targets, last.Active
			}
			run, err := t.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
				ID:                                       id,
				TaskQueue:                                string(roles.RoleAuthorRunner),
				WorkflowIDReusePolicy:                    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
				WorkflowExecutionErrorWhenAlreadyStarted: true,
			}, workflows.PerfOrchestratorWorkflow, in)
			if err != nil {
				return fmt.Errorf("start %s: %w", id, err)
			}
			return cli.print(map[string]string{"workflow_id": id, "run_id": run.GetRunID()})
		}, nil
	}
}

// lastPerf reads the state of the last closed run. It is empty when there is none,
// and also when a run is open, because Temporal then refuses the start. A run that
// ended before its first workflow task cannot answer, and it can have had holds of
// the run before it. So each query that fails is an error.
func lastPerf(ctx context.Context, t experimentClient, id string) (workflows.PerfOrchestratorStatus, error) {
	var none, last workflows.PerfOrchestratorStatus
	res, err := t.DescribeWorkflowExecution(ctx, id, "")
	var notFound *serviceerror.NotFound
	if errors.As(err, &notFound) {
		return none, nil
	}
	if err != nil {
		return none, fmt.Errorf("read %s: %w", id, err)
	}
	info := res.GetWorkflowExecutionInfo()
	if info.GetStatus() == enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING {
		return none, nil
	}
	value, err := t.QueryWorkflow(ctx, id, info.GetExecution().GetRunId(), workflows.QueryPerfStatus)
	if err != nil {
		return none, fmt.Errorf("query the last run of %s, which is %s: %w", id, info.GetStatus(), err)
	}
	if err := value.Get(&last); err != nil {
		return none, fmt.Errorf("decode the state of the last run of %s: %w", id, err)
	}
	return last, nil
}

func (cli experimentCLI) perfStatus(*flag.FlagSet) func() (experimentAction, error) {
	return func() (experimentAction, error) {
		return func(ctx context.Context, t experimentClient) error {
			id := perfWorkflowID()
			res, err := t.DescribeWorkflowExecution(ctx, id, "")
			if err != nil {
				return fmt.Errorf("read %s: %w", id, err)
			}
			info := res.GetWorkflowExecutionInfo()
			value, err := t.QueryWorkflow(ctx, id, info.GetExecution().GetRunId(), workflows.QueryPerfStatus)
			if err != nil {
				return fmt.Errorf("query %s, which is %s: %w", id, info.GetStatus(), err)
			}
			out := struct {
				WorkflowID string                           `json:"workflow_id"`
				Status     string                           `json:"status"`
				Perf       workflows.PerfOrchestratorStatus `json:"perf"`
			}{WorkflowID: id, Status: info.GetStatus().String()}
			if err := value.Get(&out.Perf); err != nil {
				return fmt.Errorf("decode the state of %s: %w", id, err)
			}
			return cli.print(out)
		}, nil
	}
}

func (cli experimentCLI) perfSteer(fs *flag.FlagSet) func() (experimentAction, error) {
	var req workflows.HumanSteerUpdate
	fs.StringVar(&req.Operator, "by", "", "GitHub login of the operator")
	fs.StringVar(&req.Instructions, "instructions", "", "What the perf orchestrator must do or know")
	fs.StringVar(&req.IdempotencyKey, "key", "", "Name of this update, so that a second call changes nothing (default: the time)")
	wake := fs.Bool("wake", false, "Take a snapshot now")
	return func() (experimentAction, error) {
		if req.Operator == "" || (req.Instructions == "" && !*wake) {
			return nil, errors.New("--by and --instructions or --wake are required")
		}
		if *wake {
			req.Action = "wake"
		}
		req.IdempotencyKey = perfUpdateKey(req.IdempotencyKey)
		return func(ctx context.Context, t experimentClient) error {
			return cli.sendPerfUpdate(ctx, t, "steer", workflows.UpdatePerfSteer, req)
		}, nil
	}
}

func (cli experimentCLI) perfUpdate(fs *flag.FlagSet) func() (experimentAction, error) {
	var req workflows.PerfConfigUpdate
	fs.StringVar(&req.Operator, "by", "", "GitHub login of the operator")
	fs.StringVar(&req.EvaluatorTemplate, "evaluator-template", "", "Pin the evaluator template for future experiments")
	fs.StringVar(&req.ReplayEvaluatorTemplate, "replay-evaluator-template", "", "Actor template of the evaluator of the next broker_replay experiment")
	fs.StringVar(&req.OrchestratorTemplate, "orchestrator-template", "", "Actor template of the perf orchestrator, from its next turn")
	fs.DurationVar(&req.Heartbeat, "heartbeat", 0, "Time between two wakes without an event")
	fs.StringVar(&req.IdempotencyKey, "key", "", "Name of this update, so that a second call changes nothing (default: the time)")
	return func() (experimentAction, error) {
		if req.Operator == "" || req.Empty() {
			return nil, errors.New("--by and --evaluator-template, --replay-evaluator-template, --orchestrator-template or --heartbeat are required")
		}
		if err := workflows.ValidatePerfConfig(req.Heartbeat, req.EvaluatorTemplate, req.ReplayEvaluatorTemplate, req.OrchestratorTemplate); err != nil {
			return nil, err
		}
		req.IdempotencyKey = perfUpdateKey(req.IdempotencyKey)
		return func(ctx context.Context, t experimentClient) error {
			return cli.sendPerfUpdate(ctx, t, "update", workflows.UpdatePerfConfig, req)
		}, nil
	}
}

func perfUpdateKey(key string) string {
	return cmp.Or(key, "cli-"+time.Now().UTC().Format(time.RFC3339Nano))
}

func (cli experimentCLI) sendPerfUpdate(ctx context.Context, t experimentClient, verb, name string, req any) error {
	id := perfWorkflowID()
	handle, err := t.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{
		WorkflowID: id, UpdateName: name, Args: []any{req}, WaitForStage: client.WorkflowUpdateStageCompleted,
	})
	if err != nil {
		return fmt.Errorf("%s %s: %w", verb, id, err)
	}
	var ack workflows.FeatureUpdateAck
	if err := handle.Get(ctx, &ack); err != nil {
		return fmt.Errorf("%s %s: %w", verb, id, err)
	}
	return cli.print(ack)
}

func (cli experimentCLI) perfStop(fs *flag.FlagSet) func() (experimentAction, error) {
	by := fs.String("by", "", "Who stops it")
	reason := fs.String("reason", "", "Why")
	return func() (experimentAction, error) {
		if *by == "" || *reason == "" {
			return nil, errors.New("--by and --reason are required")
		}
		return func(ctx context.Context, t experimentClient) error {
			id := perfWorkflowID()
			err := t.SignalWorkflow(ctx, id, "", workflows.SignalPerfStop, workflows.PerfStopSignal{RequestedBy: *by, Reason: *reason})
			var notFound *serviceerror.NotFound
			if errors.As(err, &notFound) {
				return fmt.Errorf("%s does not run", id)
			}
			if err != nil {
				return fmt.Errorf("stop %s: %w", id, err)
			}
			return cli.print(map[string]string{"workflow_id": id, "signal": workflows.SignalPerfStop})
		}, nil
	}
}
