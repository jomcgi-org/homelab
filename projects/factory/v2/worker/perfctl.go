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

const perfUsage = `usage: worker perf <start|status|steer|stop> [flags]

  start   start the PerfOrchestratorWorkflow, which picks the next experiment
  status  print the state of the perf orchestrator as JSON
  steer   give it an instruction. One that names an issue lets its contract run again
  stop    end it. An open experiment goes on
`

func runPerfCommand(ctx context.Context, args []string) error { return liveCLI().runPerf(ctx, args) }

func (cli experimentCLI) runPerf(ctx context.Context, args []string) error {
	return cli.dispatch(ctx, args, perfCommand, perfUsage, map[string]actionFlags{
		"start": cli.perfStart, "status": cli.perfStatus, "steer": cli.perfSteer, "stop": cli.perfStop,
	})
}

func perfWorkflowID() string {
	return workflows.PerfOrchestratorWorkflowID(experimentBinding, defaultHomeProject)
}

func (cli experimentCLI) perfStart(fs *flag.FlagSet) func() (experimentAction, error) {
	in := workflows.PerfOrchestratorInput{
		Binding: experimentBinding, Project: defaultHomeProject, Repository: defaultRepoFull, BaseRef: defaultBaseBranch, AllowedOperators: []string{"jomcgi"},
	}
	fs.StringVar(&in.EvaluatorTemplate, "evaluator-template", "", "Actor template of the evaluator (default: the workflow picks it)")
	fs.StringVar(&in.OrchestratorTemplate, "orchestrator-template", "", "Actor template of the perf orchestrator (default: the workflow picks it)")
	fs.StringVar(&in.FactoryWorkflowID, "factory-workflow-id", workflows.FactoryOrchestratorWorkflowID(experimentBinding), "Workflow that gets the asks for budget, or empty for none")
	fs.DurationVar(&in.Heartbeat, "heartbeat", 0, "Time between two wakes without an event (default: the workflow picks it)")
	return func() (experimentAction, error) {
		if in.Heartbeat != 0 && in.Heartbeat < time.Minute {
			return nil, errors.New("--heartbeat must be one minute or more")
		}
		return func(ctx context.Context, t experimentClient) error {
			id := perfWorkflowID()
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
		req.IdempotencyKey = cmp.Or(req.IdempotencyKey, "cli-"+time.Now().UTC().Format(time.RFC3339Nano))
		return func(ctx context.Context, t experimentClient) error {
			id := perfWorkflowID()
			handle, err := t.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{
				WorkflowID: id, UpdateName: workflows.UpdatePerfSteer, Args: []any{req}, WaitForStage: client.WorkflowUpdateStageCompleted,
			})
			if err != nil {
				return fmt.Errorf("steer %s: %w", id, err)
			}
			var ack workflows.FeatureUpdateAck
			if err := handle.Get(ctx, &ack); err != nil {
				return fmt.Errorf("steer %s: %w", id, err)
			}
			return cli.print(ack)
		}, nil
	}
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
