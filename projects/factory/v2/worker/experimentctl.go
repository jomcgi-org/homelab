package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"go.temporal.io/api/serviceerror"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

// experimentCommand is the operator command of ExperimentWorkflow. It is part of
// the worker binary, so a worker pod has it with its configuration and its
// Temporal certificate:
//
//	git show $SHA:$CONTRACT | kubectl exec -i <author-runner pod> -- worker experiment start \
//	  --config=/etc/factory-v2-worker/config.yaml --contract=- --contract-path=$CONTRACT \
//	  --baseline-sha=$SHA --issue-id=<n> --evaluator-template=<template>
const experimentCommand = "experiment"

const experimentUsage = `usage: worker experiment <start|status|stop|put-holdout> [flags]

  put-holdout  store a private replay package under a new name
  start        check a contract and start its ExperimentWorkflow
  status       print the state of an experiment as JSON
  stop         end the loop. The best kept commit still goes to a pull request
`

const (
	experimentBinding  = "homelab"
	runningExperiments = `WorkflowType = 'ExperimentWorkflow' AND ExecutionStatus = 'Running'`
	experimentCallTime = 30 * time.Second
)

// experimentClient is the part of the Temporal client that the command uses.
type experimentClient interface {
	workflowCounter
	ExecuteWorkflow(ctx context.Context, options client.StartWorkflowOptions, workflow any, args ...any) (client.WorkflowRun, error)
	DescribeWorkflowExecution(ctx context.Context, workflowID, runID string) (*workflowservice.DescribeWorkflowExecutionResponse, error)
	QueryWorkflow(ctx context.Context, workflowID, runID, queryType string, args ...any) (converter.EncodedValue, error)
	SignalWorkflow(ctx context.Context, workflowID, runID, signalName string, arg any) error
	UpdateWorkflow(ctx context.Context, options client.UpdateWorkflowOptions) (client.WorkflowUpdateHandle, error)
}

// experimentCLI holds what a test replaces.
type experimentCLI struct {
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
	dial   func(roles.Config) (experimentClient, func(), error)
}

func runExperimentCommand(ctx context.Context, args []string) error {
	return liveCLI().run(ctx, args)
}

func liveCLI() experimentCLI {
	return experimentCLI{stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr, dial: func(cfg roles.Config) (experimentClient, func(), error) {
		c, err := dialTemporal(cfg)
		if err != nil {
			return nil, nil, err
		}
		return c, c.Close, nil
	}}
}

func (cli experimentCLI) run(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "put-holdout" {
		return cli.putHoldout(ctx, args[1:])
	}
	return cli.dispatch(ctx, args, experimentCommand, experimentUsage, map[string]actionFlags{"start": cli.start, "status": cli.status, "stop": cli.stop})
}

// putHoldout talks directly to factory-artifacts. No private input goes to Temporal.
func (cli experimentCLI) putHoldout(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("worker experiment put-holdout", flag.ContinueOnError)
	fs.SetOutput(cli.stderr)
	config := fs.String("config", envOr("FACTORY_V2_CONFIG", "/etc/factory-v2-worker/config.yaml"), "Path to worker YAML config file")
	name := fs.String("name", "", "New package name without .tar")
	file := fs.String("file", "", "Tar package from make_holdout.py, or - for stdin")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *name == "" || *file == "" || fs.NArg() != 0 {
		return errors.New("expected --name NAME --file FILE")
	}
	cfg, err := roles.LoadConfig(*config)
	if err != nil {
		return err
	}
	if cfg.Role.IsIntsec() || cfg.ArtifactsURL == "" {
		return errors.New("put-holdout needs the standard factory-artifacts service")
	}
	src := cli.stdin
	if *file != "-" {
		f, err := os.Open(*file)
		if err != nil {
			return errors.New("cannot open holdout package")
		}
		defer f.Close()
		src = f
	}
	raw, err := io.ReadAll(io.LimitReader(src, evaluation.MaxHoldoutBytes+1))
	if err != nil || len(raw) > evaluation.MaxHoldoutBytes {
		return errors.New("cannot read holdout package within the size limit")
	}
	store := &review.HTTPArtifactsStore{BaseURL: cfg.ArtifactsURL, TokenFile: cfg.ArtifactsTokenFile}
	sum, err := experiment.PutHoldout(ctx, store, *name, raw)
	if err != nil {
		return err
	}
	return cli.print(map[string]any{"name": *name, "size": len(raw), "sha256": sum})
}

// actionFlags adds the flags of an action, and returns the function that checks
// them.
type actionFlags func(fs *flag.FlagSet) func() (experimentAction, error)

// dispatch parses one operator command and runs its action on Temporal.
func (cli experimentCLI) dispatch(ctx context.Context, args []string, command, usage string, actions map[string]actionFlags) error {
	if len(args) == 0 {
		fmt.Fprint(cli.stderr, usage)
		return errors.New("no command")
	}
	fs := flag.NewFlagSet("worker "+command+" "+args[0], flag.ContinueOnError)
	fs.SetOutput(cli.stderr)
	// The connection flags have the names and the variables of the worker.
	configPath := fs.String("config", envOr("FACTORY_V2_CONFIG", ""), "Path to worker YAML config file")
	var o overrideValues
	fs.StringVar(&o.namespace, "namespace", envOr("FACTORY_V2_TEMPORAL_NAMESPACE", ""), "Temporal namespace override")
	fs.StringVar(&o.temporalAddr, "temporal-address", envOr("FACTORY_V2_TEMPORAL_ADDRESS", ""), "Temporal frontend host:port")
	fs.StringVar(&o.temporalServerName, "temporal-server-name", envOr("FACTORY_V2_TEMPORAL_SERVER_NAME", ""), "Temporal TLS server name")
	fs.StringVar(&o.temporalCert, "temporal-tls-cert", envOr("FACTORY_V2_TEMPORAL_TLS_CERT", ""), "Temporal mTLS client certificate PEM")
	fs.StringVar(&o.temporalKey, "temporal-tls-key", envOr("FACTORY_V2_TEMPORAL_TLS_KEY", ""), "Temporal mTLS client key PEM")
	fs.StringVar(&o.temporalCA, "temporal-tls-ca", envOr("FACTORY_V2_TEMPORAL_TLS_CA", ""), "Temporal TLS CA bundle PEM")

	flags, ok := actions[args[0]]
	if !ok {
		fmt.Fprint(cli.stderr, usage)
		return fmt.Errorf("unknown command %q", args[0])
	}
	// prepare checks the arguments before the command connects to Temporal.
	prepare := flags(fs)
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}

	action, err := prepare()
	if err != nil {
		return err
	}
	cfg, err := roles.LoadConfig(*configPath)
	if err != nil {
		return err
	}
	if cfg.Role == "" {
		cfg.Role = roles.RoleAuthorRunner
	}
	applyOverrides(&cfg, o)
	if err := cfg.NormalizeAndValidate(); err != nil {
		return err
	}
	if cfg.Role.IsIntsec() {
		return fmt.Errorf("the config is for %s, and the command needs the namespace of %s", cfg.Role, roles.RoleAuthorRunner)
	}
	c, closeClient, err := cli.dial(cfg)
	if err != nil {
		return err
	}
	defer closeClient()
	ctx, cancel := context.WithTimeout(ctx, experimentCallTime)
	defer cancel()
	return action(ctx, c)
}

type experimentAction func(ctx context.Context, c experimentClient) error

func (cli experimentCLI) start(fs *flag.FlagSet) func() (experimentAction, error) {
	contract := fs.String("contract", "", "File with the contract at the baseline commit, or - for stdin")
	in := workflows.ExperimentInput{Binding: experimentBinding, Repository: defaultRepoFull, BaseRef: defaultBaseBranch}
	fs.StringVar(&in.ContractPath, "contract-path", "", "Path of the contract in the repository")
	fs.StringVar(&in.BaselineSHA, "baseline-sha", "", "Full commit ID of the baseline, which holds the contract")
	fs.Int64Var(&in.IssueID, "issue-id", 0, "Numeric tracker ID of the issue in the contract")
	fs.StringVar(&in.EvaluatorTemplate, "evaluator-template", "", "Actor template of the evaluator")
	fs.StringVar(&in.ReplayEvaluatorTemplate, "replay-evaluator-template", "", "Actor template of the evaluator of a broker_replay contract")
	fs.StringVar(&in.ExplorerCLI, "explorer-cli", "", "Override the contract explorer CLI (codex or claude)")
	fs.StringVar(&in.ExplorerModel, "explorer-model", "", "Override the explorer model for the selected CLI")
	fs.StringVar(&in.ExplorerTemplate, "explorer-template", "", "Actor template of the explorers (default: the workflow picks it)")
	fs.StringVar(&in.OrchestratorTemplate, "orchestrator-template", "", "Actor template of the orchestrator (default: the workflow picks it)")
	return func() (experimentAction, error) {
		switch {
		case *contract == "" || in.ContractPath == "" || in.EvaluatorTemplate == "":
			return nil, errors.New("--contract, --contract-path and --evaluator-template are required")
		case !evaluation.ValidSHA(in.BaselineSHA):
			return nil, errors.New("--baseline-sha must be a full commit ID")
		case in.IssueID <= 0:
			return nil, errors.New("--issue-id must be a positive number")
		}
		raw, err := cli.read(*contract)
		if err != nil {
			return nil, err
		}
		c, err := experiment.ParseContract(raw)
		if err != nil {
			return nil, err
		}
		if c.Evaluator.IsBrokerReplay() && in.ReplayEvaluatorTemplate == "" {
			return nil, errors.New("a broker_replay contract needs --replay-evaluator-template")
		}
		if _, _, _, err := in.ExplorerConfig(c.Execution.ExplorerCLI, c.Execution.ExplorerModel); err != nil {
			return nil, err
		}
		in.IssueKey = c.IssueKey
		in.Project, _, _ = strings.Cut(c.IssueKey, "-")
		return func(ctx context.Context, t experimentClient) error { return cli.startWorkflow(ctx, t, in) }, nil
	}
}

func (cli experimentCLI) read(name string) ([]byte, error) {
	if name == "-" {
		return io.ReadAll(cli.stdin)
	}
	return os.ReadFile(name)
}

func (cli experimentCLI) startWorkflow(ctx context.Context, t experimentClient, in workflows.ExperimentInput) error {
	// The evaluator pool has one worker, and a second experiment would share its
	// node with the benchmark of the first. This check gives a clear message, and
	// the workflow ID that all experiments share is the lock.
	res, err := t.CountWorkflow(ctx, &workflowservice.CountWorkflowExecutionsRequest{Query: runningExperiments})
	if err != nil {
		return fmt.Errorf("count the running experiments: %w", err)
	}
	if n := res.GetCount(); n > 0 {
		return fmt.Errorf("%d experiments run already: stop them or wait", n)
	}
	options := experimentStart(in, "")
	run, err := t.ExecuteWorkflow(ctx, options, workflows.ExperimentWorkflow, in)
	var already *serviceerror.WorkflowExecutionAlreadyStarted
	if errors.As(err, &already) {
		return fmt.Errorf("another experiment runs already as %s: stop it or wait", options.ID)
	}
	if err != nil {
		return fmt.Errorf("start %s: %w", options.ID, err)
	}
	return cli.print(map[string]string{"workflow_id": options.ID, "run_id": run.GetRunID(), "issue_key": in.IssueKey, "baseline_sha": in.BaselineSHA})
}

// issueFlag names the experiment of status and stop.
func issueFlag(fs *flag.FlagSet) func() (string, error) {
	issue := fs.String("issue", "", "Issue key of the experiment, such as HOME-1")
	return func() (string, error) {
		project, number, ok := strings.Cut(*issue, "-")
		if !ok || project == "" || number == "" {
			return "", errors.New("--issue must be an issue key")
		}
		return *issue, nil
	}
}

// experimentOf checks that the latest experiment is of the issue.
func experimentOf(ctx context.Context, t experimentClient, issue string) (*author.ExperimentRun, error) {
	run, err := latestExperiment(ctx, t, experimentBinding)
	if err != nil {
		return nil, err
	}
	if run == nil {
		return nil, fmt.Errorf("%s has no experiment", issue)
	}
	if run.IssueKey != issue {
		return nil, fmt.Errorf("%s has no experiment, and the latest one is of %s", issue, run.IssueKey)
	}
	return run, nil
}

func (cli experimentCLI) status(fs *flag.FlagSet) func() (experimentAction, error) {
	issue := issueFlag(fs)
	return func() (experimentAction, error) {
		key, err := issue()
		return func(ctx context.Context, t experimentClient) error {
			if _, err := experimentOf(ctx, t, key); err != nil {
				return err
			}
			id := workflows.ExperimentWorkflowID(experimentBinding)
			res, err := t.DescribeWorkflowExecution(ctx, id, "")
			if err != nil {
				return fmt.Errorf("read %s: %w", id, err)
			}
			info := res.GetWorkflowExecutionInfo()
			value, err := t.QueryWorkflow(ctx, id, info.GetExecution().GetRunId(), workflows.QueryExperimentStatus)
			if err != nil {
				return fmt.Errorf("query %s, which is %s: %w", id, info.GetStatus(), err)
			}
			out := struct {
				WorkflowID string                     `json:"workflow_id"`
				Status     string                     `json:"status"`
				Experiment workflows.ExperimentStatus `json:"experiment"`
			}{WorkflowID: id, Status: info.GetStatus().String()}
			if err := value.Get(&out.Experiment); err != nil {
				return fmt.Errorf("decode the state of %s: %w", id, err)
			}
			return cli.print(out)
		}, err
	}
}

func (cli experimentCLI) stop(fs *flag.FlagSet) func() (experimentAction, error) {
	issue := issueFlag(fs)
	by := fs.String("by", "", "Who stops it")
	reason := fs.String("reason", "", "Why")
	return func() (experimentAction, error) {
		key, err := issue()
		if err == nil && (*by == "" || *reason == "") {
			err = errors.New("--by and --reason are required")
		}
		return func(ctx context.Context, t experimentClient) error {
			run, err := experimentOf(ctx, t, key)
			if err != nil {
				return err
			}
			if !run.Open {
				return fmt.Errorf("the experiment of %s does not run", key)
			}
			id := workflows.ExperimentWorkflowID(experimentBinding)
			err = t.SignalWorkflow(ctx, id, "", workflows.SignalExperimentStop, workflows.ExperimentStopSignal{IssueKey: key, RequestedBy: *by, Reason: *reason})
			var notFound *serviceerror.NotFound
			if errors.As(err, &notFound) {
				return fmt.Errorf("%s does not run", id)
			}
			if err != nil {
				return fmt.Errorf("stop %s: %w", id, err)
			}
			return cli.print(map[string]string{"workflow_id": id, "signal": workflows.SignalExperimentStop})
		}, err
	}
}

func (cli experimentCLI) print(v any) error {
	enc := json.NewEncoder(cli.stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
