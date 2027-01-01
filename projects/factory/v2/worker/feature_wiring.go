package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

// memoBudgetRun names the request that started a run of a sub-issue or of a
// top-level issue.
const memoBudgetRun = "budget_run_id"

// homelabWorkItem is a work item with the actors and the operators of the
// homelab. The tracker reconciler and the features start their items from it.
func homelabWorkItem(project, issueKey string, issueID int64, title string) workflows.WorkItemInput {
	return workflows.WorkItemInput{
		Binding:          "homelab",
		Project:          project,
		IssueKey:         issueKey,
		IssueID:          issueID,
		Repository:       defaultRepoFull,
		BaseRef:          defaultBaseBranch,
		Branch:           "factory/" + strings.ToLower(issueKey),
		ExpectedTitle:    title,
		AuthorAtespace:   "factory-r-homelab",
		AuthorTemplate:   "coder-v2-r13",
		AuthorPool:       "coder-v2",
		AuthorCLI:        "codex",
		AuthorModel:      "gpt-6.3-astra",
		ReviewerAtespace: "factory-r-homelab-review",
		ReviewerTemplate: "reviewer-v2-systrap-claude-r4",
		ReviewerPool:     "reviewer-v2-systrap",
		ReviewerCLI:      "claude",
		ReviewerModel:    review.CodeReviewModel,
		AllowedOperators: []string{"jomcgi"},
	}
}

type workflowDescriber interface {
	DescribeWorkflowExecution(ctx context.Context, workflowID, runID string) (*workflowservice.DescribeWorkflowExecutionResponse, error)
	SignalWorkflow(ctx context.Context, workflowID, runID, signalName string, arg any) error
}

type refSHAReader interface {
	GetRefSHA(ctx context.Context, owner, repo, ref string) (string, error)
}

// liveWorkItemRunner gives author-apply the runs of the work items.
type liveWorkItemRunner struct {
	Temporal workflowStarter
	GitHub   refSHAReader
}

var _ author.WorkItemRunner = (*liveWorkItemRunner)(nil)

// latestRun reads the latest run of a workflow. ok is false when it has none.
func latestRun(ctx context.Context, temporal workflowStarter, id string) (open bool, budgetRunID string, ok bool, err error) {
	describer, can := temporal.(workflowDescriber)
	if !can {
		return false, "", false, errors.New("the Temporal client cannot read a workflow")
	}
	res, err := describer.DescribeWorkflowExecution(ctx, id, "")
	var notFound *serviceerror.NotFound
	if errors.As(err, &notFound) {
		return false, "", false, nil
	}
	if err != nil {
		return false, "", false, fmt.Errorf("read %s: %w", id, err)
	}
	info := res.GetWorkflowExecutionInfo()
	if field := info.GetMemo().GetFields()[memoBudgetRun]; field != nil {
		if err := memoText(field, &budgetRunID); err != nil {
			return false, "", false, fmt.Errorf("read the memo of %s: %w", id, err)
		}
	}
	return info.GetStatus() == enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, budgetRunID, true, nil
}

func memoText(p *commonpb.Payload, out *string) error {
	return converter.GetDefaultDataConverter().FromPayload(p, out)
}

func (r *liveWorkItemRunner) StartWorkItem(ctx context.Context, in author.WorkItemStart) (bool, error) {
	id := workflows.WorkItemWorkflowID(in.Binding, in.Project, in.IssueKey)
	item := homelabWorkItem(in.Project, in.IssueKey, in.IssueID, in.Title)
	item.Binding = cmp.Or(strings.TrimSpace(in.Binding), item.Binding)
	item.Repository = cmp.Or(strings.TrimSpace(in.Repository), item.Repository)
	item.BaseRef = cmp.Or(strings.TrimSpace(in.BaseRef), item.BaseRef)
	item.FeatureKey, item.FeatureWorkflowID, item.FactoryWorkflowID = in.FeatureKey, in.FeatureWorkflowID, in.FactoryWorkflowID
	item.BudgetEnabled, item.BudgetRunID = in.BudgetEnabled, in.BudgetRunID
	if len(in.AllowedOperators) > 0 {
		item.AllowedOperators = in.AllowedOperators
	}
	return startOnceWith(ctx, r.Temporal, id, in.BudgetRunID, workflows.WorkItemWorkflow, func() (any, error) {
		sha, err := r.resolveBaseSHA(ctx, item.Repository, item.BaseRef)
		if err != nil {
			return nil, err
		}
		item.BaseSHA = sha
		return item, nil
	})
}

func (r *liveWorkItemRunner) resolveBaseSHA(ctx context.Context, repository, baseRef string) (string, error) {
	if r.GitHub == nil {
		return "", errors.New("resolve base SHA: GitHub client not configured")
	}
	owner, repo, ok := strings.Cut(strings.TrimSpace(repository), "/")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return "", fmt.Errorf("resolve base SHA: invalid repository %q", repository)
	}
	branch := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(baseRef), "refs/heads/"), "heads/")
	if branch == "" {
		return "", fmt.Errorf("resolve base SHA: empty base ref for %s", repository)
	}
	sha, err := r.GitHub.GetRefSHA(ctx, owner, repo, "refs/heads/"+branch)
	if err != nil {
		return "", fmt.Errorf("resolve base %s@%s: %w", repository, branch, err)
	}
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return "", fmt.Errorf("resolve base %s@%s: empty SHA", repository, branch)
	}
	return sha, nil
}

// startOnce starts a workflow for one request. It reports false when a run of
// another request is open. An empty request only starts a workflow that is not
// open.
func startOnce(ctx context.Context, temporal workflowStarter, id, request string, workflow, input any) (bool, error) {
	return startOnceWith(ctx, temporal, id, request, workflow, func() (any, error) { return input, nil })
}

func startOnceWith(ctx context.Context, temporal workflowStarter, id, request string, workflow any, buildInput func() (any, error)) (bool, error) {
	open, started, ok, err := latestRun(ctx, temporal, id)
	if err != nil {
		return false, err
	}
	if ok && request != "" && started == request {
		return true, nil // an earlier attempt of this request started it
	}
	if open {
		return false, nil
	}
	input, err := buildInput()
	if err != nil {
		return false, err
	}
	_, err = temporal.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                                       id,
		TaskQueue:                                string(roles.RoleAuthorRunner),
		WorkflowIDReusePolicy:                    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
		WorkflowExecutionErrorWhenAlreadyStarted: true,
		Memo:                                     map[string]any{memoBudgetRun: request},
	}, workflow, input)
	var already *serviceerror.WorkflowExecutionAlreadyStarted
	if errors.As(err, &already) {
		// The reconciler or an attempt with a lost reply was first.
		_, started, _, err := latestRun(ctx, temporal, id)
		return err == nil && started == request, err
	}
	if err != nil {
		return false, fmt.Errorf("start %s: %w", id, err)
	}
	return true, nil
}

func (r *liveWorkItemRunner) StopWorkItem(ctx context.Context, binding, project, issueKey, requestedBy, reason string) error {
	return signalOpen(ctx, r.Temporal, workflows.WorkItemWorkflowID(binding, project, issueKey),
		workflows.SignalWorkItemStop, workflows.WorkItemStopSignal{RequestedBy: requestedBy, Reason: reason})
}

// signalOpen signals the open run of a workflow. Without one it does nothing.
func signalOpen(ctx context.Context, temporal workflowStarter, id, signal string, arg any) error {
	describer, can := temporal.(workflowDescriber)
	if !can {
		return errors.New("the Temporal client cannot signal a workflow")
	}
	err := describer.SignalWorkflow(ctx, id, "", signal, arg)
	var notFound *serviceerror.NotFound
	if errors.As(err, &notFound) {
		return nil
	}
	return err
}

func (r *liveWorkItemRunner) WorkItemRunning(ctx context.Context, binding, project, issueKey string) (bool, error) {
	open, _, _, err := latestRun(ctx, r.Temporal, workflows.WorkItemWorkflowID(binding, project, issueKey))
	return open, err
}

// liveFeatureRunner gives author-apply the runs of the features.
type liveFeatureRunner struct {
	Temporal workflowStarter
}

var _ author.FeatureRunner = (*liveFeatureRunner)(nil)

func (r *liveFeatureRunner) StartFeature(ctx context.Context, in author.FeatureStart) (bool, error) {
	id := workflows.FeatureWorkflowID(in.Binding, in.Project, in.IssueKey)
	return startOnce(ctx, r.Temporal, id, in.RunKey, workflows.FeatureWorkflow, workflows.FeatureInput{
		Binding: in.Binding, Project: in.Project, IssueKey: in.IssueKey, IssueID: in.IssueID, Repository: in.Repository, BaseRef: in.BaseRef,
		FactoryWorkflowID: in.FactoryWorkflowID, AllowedOperators: in.AllowedOperators, BudgetEnabled: in.BudgetEnabled, BudgetUnits: in.BudgetUnits,
	})
}

func (r *liveFeatureRunner) StopFeature(ctx context.Context, binding, project, issueKey, requestedBy, reason string) error {
	return signalOpen(ctx, r.Temporal, workflows.FeatureWorkflowID(binding, project, issueKey),
		workflows.SignalFeatureStop, workflows.FeatureStopSignal{RequestedBy: requestedBy, Reason: reason})
}

func (r *liveFeatureRunner) FeatureRunning(ctx context.Context, binding, project, issueKey string) (bool, error) {
	open, _, _, err := latestRun(ctx, r.Temporal, workflows.FeatureWorkflowID(binding, project, issueKey))
	return open, err
}

// featureQueryTimeout is short, because a snapshot reads up to 16 open features in
// one activity.
const featureQueryTimeout = 5 * time.Second

type workflowQuerier interface {
	QueryWorkflow(ctx context.Context, workflowID, runID, queryType string, args ...any) (converter.EncodedValue, error)
}

func (r *liveFeatureRunner) FeatureStatus(ctx context.Context, binding, project, issueKey string) (author.FeatureRunStatus, error) {
	id := workflows.FeatureWorkflowID(binding, project, issueKey)
	open, _, _, err := latestRun(ctx, r.Temporal, id)
	if err != nil || !open {
		return author.FeatureRunStatus{}, err
	}
	out := author.FeatureRunStatus{Open: true}
	status, err := queryFeature(ctx, r.Temporal, id)
	if err != nil {
		// The run is open, so the factory must not lose it.
		slog.WarnContext(ctx, "an open feature did not give its status", "workflow", id, "error", err)
		return out, ctx.Err()
	}
	out.WaitingForHuman, out.WaitReason, out.ActiveChildren = status.WaitingForHuman(), status.WaitReason, status.ActiveChildren()
	return out, nil
}

func queryFeature(ctx context.Context, temporal workflowStarter, id string) (workflows.FeatureStatus, error) {
	return queryStatus[workflows.FeatureStatus](ctx, temporal, id, workflows.QueryFeatureStatus)
}

func queryStatus[T any](ctx context.Context, temporal workflowStarter, id, queryType string) (status T, err error) {
	querier, can := temporal.(workflowQuerier)
	if !can {
		return status, errors.New("the Temporal client cannot query a workflow")
	}
	ctx, cancel := context.WithTimeout(ctx, featureQueryTimeout)
	defer cancel()
	value, err := querier.QueryWorkflow(ctx, id, "", queryType)
	if err != nil {
		return status, err
	}
	return status, value.Get(&status)
}

type workflowUpdater interface {
	UpdateWorkflow(ctx context.Context, options client.UpdateWorkflowOptions) (client.WorkflowUpdateHandle, error)
}

// updateOpen sends an update to the open run of a workflow and waits for its
// answer. Temporal gives the first answer again for a key that the run accepted.
func updateOpen(ctx context.Context, temporal workflowStarter, id, name, key string, req any) error {
	updater, can := temporal.(workflowUpdater)
	if !can {
		return errors.New("the Temporal client cannot update a workflow")
	}
	handle, err := updater.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{
		WorkflowID: id, UpdateID: key, UpdateName: name, Args: []any{req}, WaitForStage: client.WorkflowUpdateStageCompleted,
	})
	if err == nil {
		var ack workflows.FeatureUpdateAck
		err = handle.Get(ctx, &ack)
	}
	if err != nil {
		return fmt.Errorf("update %s: %w", id, err)
	}
	return nil
}

// livePerfWaker wakes the perf orchestrator for author-apply.
type livePerfWaker struct {
	Temporal workflowStarter
}

var _ author.PerfWaker = (*livePerfWaker)(nil)

// WakePerf sends the wake that `worker perf steer --wake` sends. No signal of the
// perf orchestrator takes a snapshot, and its open run accepts an update only from
// its AllowedOperators. So the wake has the login that perfStart gives them. It has
// no instructions, and its key names the sender.
func (w *livePerfWaker) WakePerf(ctx context.Context, binding, project, request string) error {
	key := "author-apply-perf-pool-" + request
	return updateOpen(ctx, w.Temporal, workflows.PerfOrchestratorWorkflowID(binding, project), workflows.UpdatePerfSteer, key,
		workflows.HumanSteerUpdate{Operator: "jomcgi", IdempotencyKey: key, Action: "wake"})
}

// QuotaPressure reads the windows of all providers. No answer is an error, so
// that nothing starts without the quota gate (VAL-4).
func (q *liveBrokerQuotaClient) QuotaPressure(ctx context.Context) (map[string]author.QuotaPressure, error) {
	var out map[string]author.QuotaPressure
	if !q.read(ctx, "/quota/pressure", &out) || len(out) == 0 {
		return nil, errors.New("factory-broker gave no quota pressure")
	}
	return out, nil
}

// pausedItsaplanReconciler takes the place of itsaplan-reconcile when the
// factory orchestrator picks the work, so that only one of them starts it.
type pausedItsaplanReconciler struct{}

func (pausedItsaplanReconciler) ReconcileItsaplan(context.Context, string, string) (schedules.ControlPlanePassResult, error) {
	return schedules.ControlPlanePassResult{Status: "skipped:factory_orchestrator"}, nil
}

// reconcileFactoryOrchestrator starts the singleton when it is enabled, and
// stops it when it is not. A second call changes nothing.
func reconcileFactoryOrchestrator(ctx context.Context, temporal workflowStarter, cfg roles.Config) error {
	if cfg.Role != roles.RoleAuthorRunner {
		return nil
	}
	id := workflows.FactoryOrchestratorWorkflowID("homelab")
	if cfg.FactoryOrchestratorEnabled {
		_, err := startOnce(ctx, temporal, id, "", workflows.FactoryOrchestratorWorkflow, workflows.FactoryOrchestratorInput{
			Binding: "homelab", Project: defaultHomeProject, Repository: defaultRepoFull, BaseRef: defaultBaseBranch,
			AllowedOperators: []string{"jomcgi"}, BudgetEnabled: true,
		})
		return err
	}
	return signalOpen(ctx, temporal, id, workflows.SignalFactoryStop, workflows.FactoryStopSignal{
		RequestedBy: "author-runner", Reason: "factoryOrchestratorEnabled is off",
	})
}

// syncFactoryConfig gives the default limit of open runs to the singleton that
// already runs, because its state keeps the limit of its start through each
// ContinueAsNew. The pin of an operator stays.
func syncFactoryConfig(ctx context.Context, temporal workflowStarter, cfg roles.Config) error {
	if cfg.Role != roles.RoleAuthorRunner || !cfg.FactoryOrchestratorEnabled {
		return nil
	}
	id := workflows.FactoryOrchestratorWorkflowID("homelab")
	status, err := queryStatus[workflows.FactoryOrchestratorStatus](ctx, temporal, id, workflows.QueryFactoryStatus)
	var notFound *serviceerror.NotFound
	if errors.As(err, &notFound) {
		return nil // reconcileFactoryOrchestrator starts it with the default
	}
	if err != nil {
		return fmt.Errorf("query %s: %w", id, err)
	}
	const want = workflows.DefaultFactoryMaxActive
	if status.MaxActivePinned || status.MaxActive == want {
		return nil
	}
	// The revision refuses this update when an operator was first.
	key := fmt.Sprintf("%s-max-active-%d-r%d", workflows.FactoryConfigReconciler, want, status.Revision)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err = updateOpen(ctx, temporal, id, workflows.UpdateFactoryConfig, key, workflows.FactoryConfigUpdate{
		Operator: workflows.FactoryConfigReconciler, ExpectedRevision: &status.Revision, IdempotencyKey: key, MaxActive: want,
	})
	if errors.As(err, &notFound) {
		return nil // an operator stopped it
	}
	return err
}

// factoryConfigTries is enough for the time in which the worker of the last
// version still answers during a rollout. That worker refuses the update.
const factoryConfigTries = 20

// keepFactoryConfig tries syncFactoryConfig until it works.
func keepFactoryConfig(ctx context.Context, temporal workflowStarter, cfg roles.Config, pause time.Duration) {
	for try := 1; ; try++ {
		err := syncFactoryConfig(ctx, temporal, cfg)
		if err == nil || ctx.Err() != nil {
			return
		}
		if try == factoryConfigTries {
			slog.ErrorContext(ctx, "the factory orchestrator keeps its old limit of open runs until the next start of a worker", "error", err)
			return
		}
		slog.WarnContext(ctx, "the factory orchestrator did not take its settings yet", "try", try, "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
	}
}
