// invariant: HOME-2806-4
// invariant: HOME-2806-6

package workflows

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment"
)

const (
	// SignalExperimentStop ends the loop as an operator stop.
	SignalExperimentStop  = "experiment-stop"
	QueryExperimentStatus = "experiment-status"

	// The reasons that end the loop (RFC 4 section 6).
	ExperimentTargetMet = "target_met"
	ExperimentPlateau   = "plateau"
	ExperimentMaxTrials = "max_trials"
	ExperimentBudget    = "budget"
	ExperimentWallClock = "wall_clock"
	ExperimentStopped   = "operator_stop"
	// These two are faults, and not a stop condition of the contract.
	ExperimentEvaluatorFailed  = "evaluator_failed"
	ExperimentExplorersStopped = "explorers_stopped"
	// ExperimentEvaluatorStale is only an outcome for the perf orchestrator: the
	// evaluator template does not belong to the baseline, so the run failed.
	ExperimentEvaluatorStale = "evaluator_stale"

	initialPlanEvent = "The explorers have not started. Read the baseline profile and its Amdahl ceiling by origin when available. " +
		"Inspect the code in editable_paths. Rank candidate optimizations by expected speedup and explain the trade-offs and guard risks. " +
		"Use only assign_hypothesis intents. Give each explorer (e1 through eK) a distinct hypothesis with a disjoint target."

	explorerRunning = "running"
	explorerStopped = "stopped"

	defaultExplorerTemplate       = "coder-v2-systrap-r5"
	defaultExplorerClaudeTemplate = "coder-v2-systrap-claude-r5"
	defaultExplorerPool           = "coder-v2-systrap"
	defaultExperimentTurn         = 30 * 60
	defaultInitialPlanLimit       = 10 * time.Minute
	defaultMinTrialUnits          = 500_000 // $0.50
	experimentFailureLimit        = 3       // consecutive failures of one explorer, or of the evaluator
	maxExperimentEvents           = 10
	evaluationSlack               = 30 * time.Minute
	evaluationHeartbeatWindow     = 2 * time.Minute
)

// ExperimentInput is the compact state carried across ExperimentWorkflow runs.
type ExperimentInput struct {
	Binding      string `json:"binding"`
	Project      string `json:"project"`
	IssueKey     string `json:"issue_key"`
	IssueID      int64  `json:"issue_id"`
	Repository   string `json:"repository,omitempty"`
	BaseRef      string `json:"base_ref,omitempty"`
	ContractPath string `json:"contract_path"`
	// BaselineSHA pins the contract and the first best commit. Without it, the
	// head of BaseRef at the start is the baseline.
	BaselineSHA string `json:"baseline_sha,omitempty"`

	// BudgetPool pays for the experiment. It is author.PerfPool, or empty for the
	// factory pool.
	BudgetPool string `json:"budget_pool,omitempty"`
	// PerfWorkflowID gets the end of the experiment.
	PerfWorkflowID string `json:"perf_workflow_id,omitempty"`

	EvaluatorTemplate string `json:"evaluator_template"`
	// ReplayEvaluatorTemplate evaluates a contract with a broker_replay evaluator.
	ReplayEvaluatorTemplate string `json:"replay_evaluator_template,omitempty"`

	StepThresholdPct float64 `json:"step_threshold_pct,omitempty"` // twice min_delta_pct when zero
	MinTrialUnits    uint64  `json:"min_trial_units,omitempty"`    // the least budget of one more turn
	ExplorerUnits    uint64  `json:"explorer_units,omitempty"`     // the first envelope of each explorer
	MaxTurnSeconds   int     `json:"max_turn_seconds,omitempty"`

	ExplorerAtespace string `json:"explorer_atespace,omitempty"`
	ExplorerTemplate string `json:"explorer_template,omitempty"`
	ExplorerPool     string `json:"explorer_pool,omitempty"`
	ExplorerCLI      string `json:"explorer_cli,omitempty"`
	ExplorerModel    string `json:"explorer_model,omitempty"`

	OrchestratorAtespace string `json:"orchestrator_atespace,omitempty"`
	OrchestratorTemplate string `json:"orchestrator_template,omitempty"`
	OrchestratorPool     string `json:"orchestrator_pool,omitempty"`
	OrchestratorCLI      string `json:"orchestrator_cli,omitempty"`
	OrchestratorModel    string `json:"orchestrator_model,omitempty"`

	// The fields below are the state of the run. A caller leaves them empty.
	RunID           string             `json:"run_id,omitempty"` // the first run, which names the envelope and the log
	StartedAt       time.Time          `json:"started_at,omitzero"`
	Limits          *experiment.Limits `json:"limits,omitempty"`
	Funded          bool               `json:"funded,omitempty"`
	ReplayFunded    bool               `json:"replay_funded,omitempty"`
	Pareto          bool               `json:"pareto,omitempty"` // carried across ContinueAsNew
	Archive         experiment.Archive `json:"archive,omitempty"`
	Planned         bool               `json:"planned,omitempty"` // the initial diagnosis ran, even if it failed
	BaselineMetrics map[string]float64 `json:"baseline_metrics,omitempty"`
	BestSHA         string             `json:"best_sha,omitempty"`
	BestMetrics     map[string]float64 `json:"best_metrics,omitempty"`
	Trials          int                `json:"trials,omitempty"`
	Plateau         int                `json:"plateau,omitempty"` // trials since the last kept one
	EvaluationFails int                `json:"evaluation_fails,omitempty"`
	FailedCheck     string             `json:"failed_check,omitempty"` // the last check that failed, and whose change
	FailedBy        string             `json:"failed_by,omitempty"`
	TurnSequence    int                `json:"turn_sequence,omitempty"`
	RequestSeq      int                `json:"request_seq,omitempty"`
	Events          []string           `json:"events,omitempty"`   // each one wakes the orchestrator
	Feedback        []string           `json:"feedback,omitempty"` // for its next turn, without a wake
	Explorers       []ExplorerState    `json:"explorers,omitempty"`
	Resident        *ResidentActor     `json:"resident,omitempty"` // the orchestrator
}

// ExplorerConfig applies input overrides before contract settings and defaults.
// A known template selects its CLI. A change of CLI drops the contract model.
// A custom template leaves CLI selection to the input or contract.
func (in ExperimentInput) ExplorerConfig(contractCLI, contractModel string) (cli, model, template string, err error) {
	template = strings.TrimSpace(in.ExplorerTemplate)
	var templateCLI string
	switch template {
	case defaultExplorerTemplate, "coder-v2-systrap-r4":
		templateCLI = "codex"
	case defaultExplorerClaudeTemplate, "coder-v2-systrap-claude-r4":
		templateCLI = "claude"
	}
	contractCLI = cmp.Or(contractCLI, "codex")
	cli = cmp.Or(in.ExplorerCLI, templateCLI, contractCLI)
	if templateCLI != "" && templateCLI != cli {
		return "", "", "", fmt.Errorf("explorer_template %q requires explorer_cli %q", template, templateCLI)
	}
	model = in.ExplorerModel
	if cli == contractCLI {
		model = cmp.Or(model, contractModel)
	}
	if cli == "claude" {
		model = cmp.Or(model, "claude-opus-5-6")
		template = cmp.Or(template, defaultExplorerClaudeTemplate)
	} else {
		model = cmp.Or(model, "gpt-6.3-astra")
		template = cmp.Or(template, defaultExplorerTemplate)
	}
	return cli, model, template, experiment.ValidateExplorer(cli, model)
}

// ExplorerState is what the workflow keeps of one explorer.
type ExplorerState struct {
	ID         string         `json:"id"` // e1 to eN
	Status     string         `json:"status"`
	Reason     string         `json:"reason,omitempty"` // of the end
	Funded     bool           `json:"funded,omitempty"`
	PriorSet   bool           `json:"prior_set,omitempty"`
	PriorUsed  uint64         `json:"prior_used,omitempty"` // spent in earlier runs on the same envelope
	UsedUnits  uint64         `json:"used_units,omitempty"` // when its last trial started
	Trials     int            `json:"trials,omitempty"`
	Gate1Fails int            `json:"gate1_fails,omitempty"` // in sequence
	Idle       int            `json:"idle,omitempty"`        // turns in sequence without a candidate
	Note       string         `json:"note,omitempty"`        // last turn or trial result
	ParentSHA  string         `json:"parent_sha,omitempty"`
	Assignment string         `json:"assignment,omitempty"` // until a candidate or a new assignment
	Resident   *ResidentActor `json:"resident,omitempty"`

	inTurn  bool
	stop    bool   // the orchestrator stopped it
	aborted string // why the orchestrator aborted the turn that runs now
}

// ExperimentStopSignal is an operator stop. An experiment of another issue ignores
// it, because all experiments have one workflow ID.
type ExperimentStopSignal struct {
	IssueKey    string `json:"issue_key,omitempty"` // each issue when empty
	RequestedBy string `json:"requested_by"`
	Reason      string `json:"reason"`
}

// ExperimentStatus answers the experiment-status query.
type ExperimentStatus struct {
	Archive     experiment.Archive `json:"archive,omitempty"`
	IssueKey    string             `json:"issue_key"`
	ExpID       string             `json:"exp_id"`
	Reason      string             `json:"reason,omitempty"` // why the loop ended
	BestSHA     string             `json:"best_sha,omitempty"`
	BestMetrics map[string]float64 `json:"best_metrics,omitempty"`
	Trials      int                `json:"trials"`
	Plateau     int                `json:"plateau"`
	Evaluating  int                `json:"evaluating,omitempty"` // the trial in the evaluator
	Queued      int                `json:"queued,omitempty"`
	Explorers   []ExplorerState    `json:"explorers,omitempty"`
	// Ended is the end that the run reported. A perf orchestrator that did not get
	// the signal reads it here.
	Ended *PerfExperimentCompletedSignal `json:"ended,omitempty"`
}

// ExperimentResult is the compact terminal receipt of ExperimentWorkflow.
type ExperimentResult struct {
	IssueKey        string             `json:"issue_key"`
	ExpID           string             `json:"exp_id"`
	Reason          string             `json:"reason"`
	BaselineSHA     string             `json:"baseline_sha"`
	BestSHA         string             `json:"best_sha"`
	BaselineMetrics map[string]float64 `json:"baseline_metrics,omitempty"`
	BestMetrics     map[string]float64 `json:"best_metrics,omitempty"`
	Trials          int                `json:"trials"`
	PRNumber        int                `json:"pr_number,omitempty"` // 0 when no trial was kept
	PRURL           string             `json:"pr_url,omitempty"`
}

// ExperimentWorkflow runs the optimization loop of one contract (RFC 4):
//
//	open -> fund -> baseline -> plan -> explorers -> stop -> reclaim -> pull request
//	                                      |    ^
//	                           candidate  v    | decision
//	                         one evaluation at a time
//
// It owns the archive, best_sha and the log (OPT-4). Explorers work in parallel, and the
// evaluator pool has one worker, so their candidates wait in one queue. Each end
// except ContinueAsNew deletes the actors and returns the unspent units.
func ExperimentWorkflow(ctx workflow.Context, in ExperimentInput) (res ExperimentResult, retErr error) {
	// Existing histories and their continuations keep the original ratchet.
	if in.RunID == "" {
		in.Archive = nil
		in.Pareto = workflow.GetVersion(ctx, "experiment-pareto-archive", workflow.DefaultVersion, 1) >= 1
	}
	x := &experimentRun{ctx: ctx, state: in}
	x.defaults()
	if err := workflow.SetQueryHandler(ctx, QueryExperimentStatus, x.status); err != nil {
		return ExperimentResult{}, err
	}
	defer func() {
		if !workflow.IsContinueAsNewError(retErr) {
			x.cleanup()
			if workflow.GetVersion(ctx, "experiment-outcome-ledger", workflow.DefaultVersion, 1) >= 1 {
				if err := x.recordOutcome(res, retErr); err != nil {
					workflow.GetLogger(ctx).Error("experiment outcome write failed", "experiment", x.expID, "error", err)
					if retErr == nil {
						retErr = err
					}
				}
			}
			x.tellPerf(res, retErr)
		}
	}()
	return x.run()
}

type experimentRun struct {
	ctx        workflow.Context
	state      ExperimentInput
	workflowID string
	expID      string
	stopCh     workflow.ReceiveChannel
	runner     *activities.RunnerActivities
	apply      *author.AuthorApplyActivities
	acts       *experiment.Activities

	reason        string // why the loop ended
	draining      bool   // for ContinueAsNew: no new turn starts
	loops         int    // coroutines that run
	exploring     int    // of them, the explorers
	busy          int    // explorers whose turn or candidate can become a trial
	queue         []*submission
	evaluating    int
	evaluatorDone bool
	raised        int // events of this run, and how many of them the orchestrator saw
	handled       int
	cleaned       bool
	ended         *PerfExperimentCompletedSignal
}

// submission is the candidate of one turn. done reports its decision.
type submission struct {
	explorer     *ExplorerState
	turn         experiment.ExplorerTurn
	pinnedParent bool
	spent        uint64
	done         bool
}

func (x *experimentRun) defaults() {
	s := &x.state
	info := workflow.GetInfo(x.ctx)
	x.workflowID = info.WorkflowExecution.ID
	if s.RunID == "" {
		s.RunID, s.StartedAt = info.WorkflowExecution.RunID, workflow.Now(x.ctx)
	}
	x.expID = s.IssueKey + "-" + experimentRunToken(s.RunID)
	s.Repository = firstNonEmpty(s.Repository, "jomcgi-org/homelab")
	s.BaseRef = firstNonEmpty(s.BaseRef, "main")
	if s.MaxTurnSeconds <= 0 {
		s.MaxTurnSeconds = defaultExperimentTurn
	}
	if s.MinTrialUnits == 0 {
		s.MinTrialUnits = defaultMinTrialUnits
	}
	x.stopCh = workflow.GetSignalChannel(x.ctx, SignalExperimentStop)
}

// experimentRunToken is the end of a run ID, which is random. The start is a time,
// so two runs in one minute can share it, and each run needs its own log.
func experimentRunToken(runID string) string {
	id := strings.ReplaceAll(runID, "-", "")
	return id[max(0, len(id)-12):]
}

func (x *experimentRun) status() (ExperimentStatus, error) {
	s := x.state
	return ExperimentStatus{
		IssueKey: s.IssueKey, ExpID: x.expID, Reason: x.reason, BestSHA: s.BestSHA, BestMetrics: s.BestMetrics, Trials: s.Trials,
		Archive: s.Archive, Plateau: s.Plateau, Evaluating: x.evaluating, Queued: len(x.queue), Explorers: s.Explorers, Ended: x.ended,
	}, nil
}

func (x *experimentRun) ref() experiment.Ref {
	return experiment.Ref{ExpID: x.expID, IssueKey: x.state.IssueKey, ContractPath: x.state.ContractPath, BaselineSHA: x.state.BaselineSHA}
}

// halt ends the loop. The first reason stays.
func (x *experimentRun) halt(reason string) {
	if x.reason == "" {
		x.reason = reason
	}
}

func (x *experimentRun) halted() bool { return x.reason != "" || x.ctx.Err() != nil }

func (x *experimentRun) drain() {
	for {
		var sig ExperimentStopSignal
		if !x.stopCh.ReceiveAsync(&sig) {
			return
		}
		if sig.IssueKey != "" && sig.IssueKey != x.state.IssueKey {
			workflow.GetLogger(x.ctx).Warn("ignored the stop of another experiment", "issue", sig.IssueKey)
			continue
		}
		x.halt(ExperimentStopped)
	}
}

// --- Activities. -------------------------------------------------------------

var errExperimentHalted = errors.New("the experiment loop ended")

// do runs a short author-apply activity through an outage, until the loop ends.
func (x *experimentRun) do(ctx workflow.Context, act, in, out any) error {
	err := applyThroughOutage(ctx, act, in, out, func(d time.Duration) error {
		_, err := workflow.AwaitWithTimeout(ctx, d, x.haltsNow)
		return err
	}, x.halted)
	if errors.Is(err, errFeatureStopped) {
		return errExperimentHalted
	}
	return err
}

// haltsNow also sees a stop signal that no coroutine read yet.
func (x *experimentRun) haltsNow() bool {
	x.drain()
	return x.halted()
}

// evaluate runs a long activity of the evaluator zone. When the loop ends, it
// cancels the activity and waits for its answer, so a decision is never lost.
func (x *experimentRun) evaluate(parent workflow.Context, act, in, out any) error {
	ctx, cancel := workflow.WithCancel(parent)
	defer cancel()
	limit := time.Duration(x.state.Limits.EvaluationS)*time.Second + evaluationSlack
	future := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		TaskQueue:              AuthorApplyTaskQueue,
		StartToCloseTimeout:    limit,
		ScheduleToCloseTimeout: 2 * limit,
		HeartbeatTimeout:       evaluationHeartbeatWindow,
		WaitForCancellation:    true,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval: 10 * time.Second, BackoffCoefficient: 2, MaximumInterval: 2 * time.Minute, MaximumAttempts: 5,
		},
	}), act, in)
	if err := workflow.Await(parent, func() bool { return future.IsReady() || x.haltsNow() }); err == nil && !future.IsReady() {
		cancel()
	}
	clean, stop := workflow.NewDisconnectedContext(parent)
	defer stop()
	return future.Get(clean, out)
}

func (x *experimentRun) budget(explorer string, units uint64) author.ExperimentBudget {
	return author.ExperimentBudget{Pool: x.state.BudgetPool, IssueKey: x.state.IssueKey, RunID: x.state.RunID, Explorer: explorer, AmountUnits: units}
}

// replayBudget is the account of the live model calls of the evaluator.
func (x *experimentRun) replayBudget(units uint64) author.ExperimentBudget {
	b := x.budget("", units)
	b.Replay = true
	return b
}

func (x *experimentRun) balance(ctx workflow.Context, explorer string) (author.BudgetBalance, error) {
	var out author.BudgetBalance
	err := x.do(ctx, x.apply.GetExperimentBudgetBalance, x.budget(explorer, 0), &out)
	return out, err
}

// --- The run. ----------------------------------------------------------------

func (x *experimentRun) run() (ExperimentResult, error) {
	if err := x.open(); err != nil && !x.halted() {
		return x.result(), err
	}
	s := &x.state
	if !x.halted() && !s.Planned && s.TurnSequence == 0 && s.Limits.Explorers >= 2 &&
		workflow.GetVersion(x.ctx, "experiment-initial-plan", workflow.DefaultVersion, 1) >= 1 {
		x.initialPlan()
	}
	if !x.halted() {
		x.explore()
	}
	if err := x.ctx.Err(); err != nil {
		return x.result(), err
	}
	if x.draining && x.reason == "" {
		return ExperimentResult{}, workflow.NewContinueAsNewError(x.ctx, ExperimentWorkflow, x.state)
	}
	// The explorers stop and their units go back before the pull request opens.
	x.cleanup()
	return x.publish()
}

// initialPlan bounds the whole diagnosis, including retries of the budget and
// intent reads. Join the turn after cancellation before reusing its actor.
func (x *experimentRun) initialPlan() {
	s := &x.state
	deadline := s.StartedAt.Add(time.Duration(s.Limits.MaxSeconds) * time.Second)
	remaining := deadline.Sub(workflow.Now(x.ctx))
	if remaining <= 0 {
		x.halt(ExperimentWallClock)
		return
	}
	s.Planned = true
	limit := min(remaining, defaultInitialPlanLimit)
	ctx, cancel := workflow.WithCancel(x.ctx)
	var planErr error
	done := false
	workflow.Go(ctx, func(ctx workflow.Context) {
		planErr = x.coordinate(ctx, []string{initialPlanEvent})
		done = true
	})
	ended, err := workflow.AwaitWithTimeout(ctx, limit, func() bool { return x.haltsNow() || done })
	cancel() // also cancel the timer after an early result
	if !done {
		clean, stop := workflow.NewDisconnectedContext(x.ctx)
		defer stop()
		_ = workflow.Await(clean, func() bool { return done })
	}
	if x.haltsNow() {
		return
	}
	if err == nil && !ended {
		workflow.GetLogger(x.ctx).Warn("the initial experiment diagnosis timed out", "limit", limit)
	} else if planErr != nil {
		workflow.GetLogger(x.ctx).Warn("the initial experiment diagnosis failed", "error", planErr)
	}
	if !workflow.Now(x.ctx).Before(deadline) {
		x.halt(ExperimentWallClock)
	}
}

// open pins the contract, funds the experiment and measures the baseline. No
// explorer starts before the controller has its own first value (OPT-4).
func (x *experimentRun) open() error {
	s := &x.state
	if s.Limits == nil {
		var opened experiment.OpenedExperiment
		if err := x.do(x.ctx, x.acts.OpenExperiment, experiment.OpenExperimentInput{Ref: x.ref(), Repository: s.Repository, BaseRef: s.BaseRef}, &opened); err != nil {
			return err
		}
		if opened.Limits.BrokerReplay && s.ReplayEvaluatorTemplate == "" {
			return temporal.NewNonRetryableApplicationError("the contract needs a replay evaluator, and no replay_evaluator_template is set", experiment.InvalidContract, nil)
		}
		s.BaselineSHA, s.Limits = opened.BaselineSHA, &opened.Limits
		if s.StepThresholdPct <= 0 {
			s.StepThresholdPct = 2 * opened.Limits.MinDeltaPct
		}
		if s.ExplorerUnits == 0 {
			// The rest pays for the orchestrator and for the top-ups.
			s.ExplorerUnits = max(1, (opened.Limits.BudgetUnits-opened.Limits.ReplayBudgetUnits)/uint64(opened.Limits.Explorers+1))
		}
	}
	cli, model, template, err := s.ExplorerConfig(s.Limits.ExplorerCLI, s.Limits.ExplorerModel)
	if err != nil {
		return temporal.NewNonRetryableApplicationError(err.Error(), experiment.InvalidContract, nil)
	}
	s.ExplorerCLI, s.ExplorerModel, s.ExplorerTemplate = cli, model, template
	if !s.Funded {
		s.Funded = true // cleanup also returns the units after a lost reply
		if err := x.do(x.ctx, x.apply.AllocateExperimentBudget, x.budget("", s.Limits.BudgetUnits), nil); err != nil {
			return err
		}
	}
	if s.Limits.ReplayBudgetUnits > 0 && !s.ReplayFunded {
		s.ReplayFunded = true
		if err := x.do(x.ctx, x.apply.AllocateExperimentBudget, x.replayBudget(s.Limits.ReplayBudgetUnits), nil); err != nil {
			return err
		}
	}
	if s.BaselineMetrics == nil {
		var baseline experiment.MeasureBaselineResult
		in := experiment.MeasureBaselineInput{Ref: x.ref(), EvaluatorTemplate: s.EvaluatorTemplate}
		if s.Limits.BrokerReplay {
			in.ReplayEvaluatorTemplate, in.BudgetPool = s.ReplayEvaluatorTemplate, s.BudgetPool
		}
		if err := x.evaluate(x.ctx, x.acts.MeasureBaseline, in, &baseline); err != nil {
			return err
		}
		s.BaselineMetrics, s.BestSHA, s.BestMetrics = baseline.Metrics, s.BaselineSHA, baseline.Metrics
	}
	if s.Limits.TargetMet(s.BestMetrics[s.Limits.Metric]) {
		x.halt(ExperimentTargetMet)
	}
	if s.Explorers == nil {
		for i := range s.Limits.Explorers {
			s.Explorers = append(s.Explorers, ExplorerState{ID: "e" + strconv.Itoa(i+1), Status: explorerRunning})
		}
	}
	return nil
}

// explore runs the explorers, the evaluator queue and the orchestrator until the
// loop ends or the history is full.
func (x *experimentRun) explore() {
	s := &x.state
	start := func(name string, f func(workflow.Context)) {
		x.loops++
		workflow.GoNamed(x.ctx, name, func(ctx workflow.Context) {
			defer func() { x.loops-- }()
			f(ctx)
		})
	}
	for i := range s.Explorers {
		if e := &s.Explorers[i]; e.Status == explorerRunning {
			x.exploring++
			start(e.ID, func(ctx workflow.Context) {
				defer func() { x.exploring-- }()
				x.explorer(ctx, e)
			})
		}
	}
	start("evaluator", x.evaluator)
	start("orchestrator", x.orchestrator)
	start("clock", func(ctx workflow.Context) {
		left := s.StartedAt.Add(time.Duration(s.Limits.MaxSeconds) * time.Second).Sub(workflow.Now(ctx))
		timer, cancel := workflow.WithCancel(ctx)
		defer cancel() // the SDK leaves the timer open after an early end
		if ended, err := workflow.AwaitWithTimeout(timer, max(left, 0), func() bool { return x.exploring == 0 || x.halted() }); err == nil && !ended {
			x.halt(ExperimentWallClock)
		}
	})

	for x.loops > 0 {
		// A cancel of the workflow ends each loop, and this wait must see that.
		wait, stop := workflow.NewDisconnectedContext(x.ctx)
		_ = workflow.Await(wait, func() bool {
			return x.loops == 0 || x.stopCh.Len() > 0 || (!x.draining && ShouldContinueAsNew(x.ctx))
		})
		stop()
		x.drain()
		x.draining = x.draining || ShouldContinueAsNew(x.ctx)
	}
	if !x.draining {
		reason := ExperimentExplorersStopped
		if slices.ContainsFunc(s.Explorers, func(e ExplorerState) bool { return e.Reason == ExperimentBudget }) {
			reason = ExperimentBudget
		}
		x.halt(reason)
	}
}

// --- Explorers. --------------------------------------------------------------

func (x *experimentRun) explorer(ctx workflow.Context, e *ExplorerState) {
	s := &x.state
	ended := func() bool { return x.halted() || x.draining || e.stop }
	for !ended() {
		if s.Trials+x.busy >= s.Limits.MaxTrials {
			// The candidates of the peers can use up the last trials.
			if workflow.Await(ctx, func() bool { return ended() || s.Trials+x.busy < s.Limits.MaxTrials }) != nil {
				break
			}
			continue
		}
		x.busy++
		err := x.turn(ctx, e)
		x.busy--
		if err != nil && !ended() {
			e.stop, e.Reason = true, firstNonEmpty(e.Reason, author.CutText(err.Error(), maxFeatureNote))
			workflow.GetLogger(ctx).Error("the explorer stopped", "explorer", e.ID, "error", err)
		}
	}
	if x.draining && !x.halted() && !e.stop {
		return // the next run has the actor
	}
	x.endExplorer(ctx, e)
}

// endExplorer revokes the grant, deletes the actor and returns the units.
func (x *experimentRun) endExplorer(ctx workflow.Context, e *ExplorerState) {
	releaseResidentActor(ctx, x.runner, &e.Resident, "stopped")
	e.Status = explorerStopped
	if e.Funded {
		clean, cancel := x.cleanContext(ctx)
		defer cancel()
		if err := workflow.ExecuteActivity(clean, x.apply.ReclaimExperimentBudget, x.budget(e.ID, 0)).Get(clean, nil); err != nil {
			workflow.GetLogger(ctx).Error("explorer budget reclaim failed", "explorer", e.ID, "error", err)
			return
		}
		e.Funded = false
	}
}

// turn runs one turn of an explorer and waits for the decision about its commit.
// An error ends the explorer.
func (x *experimentRun) turn(ctx workflow.Context, e *ExplorerState) error {
	s := &x.state
	if !e.Funded {
		e.Funded = true
		if err := x.do(ctx, x.apply.AllocateExperimentBudget, x.budget(e.ID, s.ExplorerUnits), nil); err != nil {
			if kind, _ := author.Refusal(err); kind == author.RefusedBudgetEmpty {
				e.Reason = ExperimentBudget
			}
			return err
		}
	}
	if ok, err := x.affordable(ctx, e); err != nil || !ok {
		return err
	}

	// A peer can evict an assigned parent before this explorer is ready.
	// Pin a snapshot for the entire turn, including the evaluator queue.
	parent := s.Archive.Find(e.ParentSHA)
	best, metrics := s.BestSHA, s.BestMetrics
	var scores []float64
	if parent != nil {
		best, metrics, scores = parent.SHA, nil, parent.Scores
	} else if e.ParentSHA != "" {
		x.feedback(e.ID + " lost its assigned parent before the turn started.")
		e.Assignment, e.ParentSHA = "", ""
	}
	assignment, parentSHA := e.Assignment, e.ParentSHA
	e.inTurn, e.aborted = true, ""
	committed, err := x.explorerTurn(ctx, e, best, metrics, assignment, scores)
	e.inTurn = false
	if x.halted() || e.stop {
		return nil
	}
	var seen experiment.InspectExplorerTurnResult
	turn := experiment.ExplorerTurn{TurnID: committed.TurnID, ManifestSHA256: committed.ManifestSHA256, BaseSHA: best}
	if err == nil {
		err = x.do(ctx, x.acts.InspectExplorerTurn, turn, &seen)
	}
	if x.halted() {
		return nil
	}
	if err != nil {
		seen.Failed = author.CutText(err.Error(), maxFeatureNote)
	}
	if seen.Escalation != "" {
		x.wake(e.ID + " reports that a shared assumption is wrong: " + seen.Escalation)
	}
	switch {
	case e.aborted != "" && !seen.Candidate:
		e.Idle = 0
		if e.Assignment == assignment && e.ParentSHA == parentSHA {
			e.Assignment, e.ParentSHA = "", ""
		}
		e.Note = "The orchestrator ended your last turn: " + author.OneLine(e.aborted)
		return nil
	case !seen.Candidate:
		e.Idle++
		e.Note = "Your last turn gave no commit. " + seen.Failed
		if e.Idle < experimentFailureLimit {
			if seen.Failed != "" {
				_, err := workflow.AwaitWithTimeout(ctx, workItemRoundBackoff, func() bool { return x.halted() || x.draining || e.stop })
				return err
			}
			return nil
		}
		x.wake(fmt.Sprintf("%s stopped after %d turns without a commit.", e.ID, e.Idle))
		return fmt.Errorf("%d turns without a commit: %s", e.Idle, seen.Failed)
	}
	e.Idle = 0

	used, err := x.balance(ctx, e.ID)
	if err != nil {
		return err
	}
	if x.halted() || x.evaluatorDone {
		return nil
	}
	c := &submission{explorer: e, turn: turn, pinnedParent: parent != nil}
	if used.UsedUnits > e.UsedUnits {
		c.spent = used.UsedUnits - e.UsedUnits
	}
	e.UsedUnits = used.UsedUnits
	// A new direction that arrived during this turn belongs to the next one.
	if e.Assignment == assignment && e.ParentSHA == parentSHA {
		e.Assignment, e.ParentSHA = "", ""
	}
	x.queue = append(x.queue, c)
	return workflow.Await(ctx, func() bool { return c.done || x.evaluatorDone })
}

func (e *ExplorerState) recordPrior(used uint64) {
	if !e.PriorSet {
		e.PriorSet, e.PriorUsed, e.UsedUnits = true, used, used
	}
}

// affordable reports whether the explorer can pay for one more turn. When it
// cannot, the orchestrator decides about a top-up, and without one the explorer
// ends.
func (x *experimentRun) affordable(ctx workflow.Context, e *ExplorerState) (bool, error) {
	for asked := false; ; asked = true {
		balance, err := x.balance(ctx, e.ID)
		if err != nil {
			return false, err
		}
		e.recordPrior(balance.UsedUnits)
		if balance.AvailableUnits >= x.state.MinTrialUnits {
			return true, nil
		}
		pool, err := x.balance(ctx, "")
		if err != nil {
			return false, err
		}
		if asked || pool.AvailableUnits < x.state.MinTrialUnits {
			e.Reason = ExperimentBudget
			return false, errors.New("its budget is below the cost of one trial")
		}
		at := x.wake(fmt.Sprintf("%s used its trial budget. It has %d free units, and it stops without a top-up.", e.ID, balance.AvailableUnits))
		if err := workflow.Await(ctx, func() bool { return x.handled >= at || x.halted() || x.draining || e.stop }); err != nil {
			return false, err
		}
		if x.halted() || x.draining || e.stop {
			return false, nil
		}
	}
}

func (x *experimentRun) explorerTurn(ctx workflow.Context, e *ExplorerState, best string, metrics map[string]float64, assignment string, scores []float64) (residentTurn, error) {
	s := &x.state
	topics, err := experiment.ExplorerTopics(s.IssueKey, s.Limits.TargetArea)
	if err != nil {
		return residentTurn{}, err
	}
	pool := firstNonEmpty(s.ExplorerPool, defaultExplorerPool)
	s.TurnSequence++
	return orchestratorTurn(ctx, x.runner, &e.Resident, activities.ReserveGrantInput{
		TurnID:         x.turnID(e.ID),
		WorkflowID:     author.ExplorerID(x.workflowID, e.ID),
		TurnSeq:        s.TurnSequence,
		Generation:     s.TurnSequence,
		Atespace:       x.explorerAtespace(),
		ActorTemplate:  s.ExplorerTemplate,
		Pool:           pool,
		PoolName:       pool,
		Role:           author.ExplorerRole,
		ModelAllowlist: modelAllowlist(s.ExplorerModel),
		Assignment: &activities.TurnAssignment{
			CLI: s.ExplorerCLI, Model: s.ExplorerModel, MaxLifetimeSeconds: s.MaxTurnSeconds, Interactive: true, BaseSHA: best,
			Env: map[string]string{
				"TURN_AGENT_RESIDENT":       "true",
				"TURN_AGENT_INBOX_POLL_SEC": strconv.Itoa(s.Limits.InboxPollS),
				"SESSION_MESH_TOPICS":       topics,
			},
		},
	}, func(ctx workflow.Context, turnID string, request int) error {
		return workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, featureApplyOptions), x.acts.StageExplorerInputs, experiment.StageExplorerInputsInput{
			Ref: x.ref(), TurnID: turnID, Request: request, Explorer: e.ID, BestSHA: best, BestMetrics: metrics,
			Notes: e.Note, Assignment: assignment, ParentScores: scores,
		}).Get(ctx, nil)
	}, x.watch(func() bool { return e.stop }))
}

func (x *experimentRun) explorerAtespace() string {
	return firstNonEmpty(x.state.ExplorerAtespace, defaultAuthorAtespace)
}

// turnID names a turn. broker-meter reads the envelope from its end.
func (x *experimentRun) turnID(explorer string) string {
	return fmt.Sprintf("exp-%s-%s-t%d%s", x.expID, firstNonEmpty(explorer, "orchestrator"), x.state.TurnSequence,
		x.budget(explorer, 0).TurnSuffix())
}

func (x *experimentRun) watch(stopped func() bool) stopWatch {
	return stopWatch{
		stopped: func() bool { return x.halted() || stopped() },
		pending: func() bool { return x.stopCh.Len() > 0 },
		drain:   x.drain,
	}
}

// --- The evaluator queue. ----------------------------------------------------

// evaluator decides about one candidate at a time, in the order of their turns.
func (x *experimentRun) evaluator(ctx workflow.Context) {
	defer func() { x.evaluatorDone = true }()
	for {
		if err := workflow.Await(ctx, func() bool { return len(x.queue) > 0 || x.exploring == 0 || x.halted() }); err != nil || x.halted() || len(x.queue) == 0 {
			for _, c := range x.queue {
				c.done = true
			}
			x.queue = nil
			return
		}
		c := x.queue[0]
		x.queue = x.queue[1:]
		x.trial(ctx, c)
		c.done = true
	}
}

// replayable reports whether the replay account can pay for one more decision:
// both visible replays and up to HoldoutMaxPRs extra reviews in Gate 1.
func (x *experimentRun) replayable(ctx workflow.Context) (bool, error) {
	limits := x.state.Limits
	if !limits.BrokerReplay {
		return true, nil
	}
	var account author.BudgetBalance
	if err := x.do(ctx, x.apply.GetExperimentBudgetBalance, x.replayBudget(0), &account); err != nil {
		return false, err
	}
	perPR := x.state.BestMetrics[limits.MeterMetric]
	cost := 2 * perPR * float64(limits.UniquePRs)
	if limits.HoldoutMaxPRs > 0 {
		cost += perPR * float64(limits.HoldoutMaxPRs)
	}
	return float64(account.AvailableUnits) >= cost, nil
}

func (x *experimentRun) trial(ctx workflow.Context, c *submission) {
	s, e := &x.state, c.explorer
	ok, err := x.replayable(ctx)
	switch {
	case x.halted():
		return
	case err != nil:
		// Without the balance, a replay could start that its account cannot pay for.
		workflow.GetLogger(ctx).Error("the replay account has no answer", "error", err)
		x.evaluationFailed(e, "The factory did not evaluate your last change, because it cannot read the replay account", err)
		return
	case !ok:
		x.halt(ExperimentBudget)
		return
	}
	s.Trials++
	e.Trials++
	x.evaluating = s.Trials
	var out experiment.TrialOutcome
	in := experiment.RunTrialInput{
		Ref: x.ref(), ExplorerTurn: c.turn, EvaluatorTemplate: s.EvaluatorTemplate, Trial: s.Trials, Explorer: e.ID,
		Microdollars: int64(c.spent), BestSHA: s.BestSHA, BestMetrics: s.BestMetrics,
	}
	if s.Pareto {
		in.Archive, in.BaselineMetrics, in.PinnedParent = s.Archive, s.BaselineMetrics, c.pinnedParent
	}
	if s.Limits.BrokerReplay {
		in.ReplayEvaluatorTemplate, in.BudgetPool = s.ReplayEvaluatorTemplate, s.BudgetPool
	}
	err = x.evaluate(ctx, x.acts.RunTrial, in, &out)
	x.evaluating = 0
	if err != nil {
		if x.halted() {
			return
		}
		// A fault of the evaluator is no decision (FACT-10).
		workflow.GetLogger(ctx).Error("the evaluation failed", "trial", s.Trials, "error", err)
		x.evaluationFailed(e, "The evaluation of your last change failed, and the factory has no result for it", err)
		x.checkTrials()
		return
	}
	if s.Pareto {
		if out.Candidate != nil {
			s.Archive = s.Archive.Add(*out.Candidate)
			if !out.Candidate.Kept {
				x.wake(fmt.Sprintf("Trial %d of %s added a parent to the Pareto archive.", s.Trials, e.ID))
			}
		}
		if out.Decision == experiment.DecisionKept {
			winner := s.Archive.Winner()
			if winner == nil || winner.SHA != out.BestSHA {
				x.halt(ExperimentEvaluatorFailed)
				return
			}
			s.BestSHA, s.BestMetrics = winner.SHA, out.BestMetrics
		}
	} else {
		s.BestSHA, s.BestMetrics = out.BestSHA, out.BestMetrics
	}
	s.EvaluationFails = 0
	e.Note = fmt.Sprintf("Trial %d, your last change: %s. %s", s.Trials, out.Decision, out.Reason)

	if out.Decision == experiment.DecisionKept {
		s.Plateau, s.FailedCheck, s.FailedBy, e.Gate1Fails = 0, "", "", 0
		if s.Limits.TargetMet(s.BestMetrics[s.Limits.Metric]) {
			x.halt(ExperimentTargetMet)
		} else if out.GainPct >= s.StepThresholdPct {
			x.wake(fmt.Sprintf("Trial %d of %s improved %s by %.1f%%. The best commit is now %s, and the other explorers still work on the old one.",
				s.Trials, e.ID, s.Limits.Metric, out.GainPct, s.BestSHA))
		}
		x.checkTrials()
		return
	}
	s.Plateau++
	if out.Decision == experiment.DecisionGate1 {
		if s.FailedCheck == out.Reason && s.FailedBy != e.ID {
			x.wake(fmt.Sprintf("Changes of %s and %s both fail the check %q.", s.FailedBy, e.ID, out.Reason))
		}
		s.FailedCheck, s.FailedBy = out.Reason, e.ID
		if e.Gate1Fails++; e.Gate1Fails >= max(1, s.Limits.PlateauLimit/2) {
			x.wake(fmt.Sprintf("%s failed Gate 1 %d times in sequence, the last time at %q.", e.ID, e.Gate1Fails, out.Reason))
			e.Gate1Fails = 0
		}
	} else {
		e.Gate1Fails = 0
	}
	if s.Plateau >= s.Limits.PlateauLimit {
		x.halt(ExperimentPlateau)
	}
	x.checkTrials()
}

// evaluationFailed tells the explorer that its change has no decision, and ends the
// loop after consecutive failures.
func (x *experimentRun) evaluationFailed(e *ExplorerState, note string, err error) {
	// Replay errors can quote a malformed report or a private oracle label.
	// Keep the error in the worker log and send only the controller's note.
	if x.state.Limits.BrokerReplay {
		e.Note = note + "."
	} else {
		e.Note = note + ": " + author.CutText(author.OneLine(err.Error()), maxFeatureNote)
	}
	if x.state.EvaluationFails++; x.state.EvaluationFails >= experimentFailureLimit {
		x.halt(ExperimentEvaluatorFailed)
	}
}

func (x *experimentRun) checkTrials() {
	if x.state.Trials >= x.state.Limits.MaxTrials {
		x.halt(ExperimentMaxTrials)
	}
}

// --- The orchestrator. -------------------------------------------------------

// wake records an event for the orchestrator, and returns its number.
func (x *experimentRun) wake(event string) int {
	s := &x.state
	x.raised++
	if event = author.CutText(event, 2*maxFeatureNote); !slices.Contains(s.Events, event) {
		s.Events = append(s.Events, event)
		s.Events = s.Events[max(0, len(s.Events)-maxExperimentEvents):]
	}
	return x.raised
}

func (x *experimentRun) feedback(text string) {
	s := &x.state
	s.Feedback = append(s.Feedback, author.CutText(text, 2*maxFeatureNote))
	s.Feedback = s.Feedback[max(0, len(s.Feedback)-maxExperimentEvents):]
}

// orchestrator runs one coordinate turn for the events that wait. The explorers
// and the evaluator go on in that time. A turn that fails changes nothing.
func (x *experimentRun) orchestrator(ctx workflow.Context) {
	s := &x.state
	ended := func() bool { return x.halted() || x.draining || x.exploring == 0 }
	for {
		if err := workflow.Await(ctx, func() bool { return ended() || len(s.Events) > 0 }); err != nil || ended() {
			return
		}
		at, events := x.raised, append(s.Events, s.Feedback...)
		s.Events, s.Feedback = nil, nil
		if err := x.coordinate(ctx, events); err != nil && !x.halted() {
			workflow.GetLogger(ctx).Warn("the coordinate turn failed", "error", err)
			_, text := author.Refusal(err)
			x.feedback("The factory did not take your last result: " + firstNonEmpty(text, "the turn failed"))
		}
		x.handled = at
	}
}

func (x *experimentRun) coordinate(ctx workflow.Context, events []string) error {
	s := &x.state
	initial := x.exploring == 0
	pool, err := x.balance(ctx, "")
	if err != nil {
		return err
	}
	if pool.AvailableUnits == 0 {
		return errors.New("the experiment has no free units for its orchestrator")
	}
	in := experiment.StageCoordinatorInputsInput{
		Ref: x.ref(), Archive: s.Archive, BestSHA: s.BestSHA, BestMetrics: s.BestMetrics, Events: events, Units: pool.AvailableUnits,
		InitialUnits: s.ExplorerUnits, TrialsLeft: s.Limits.MaxTrials - s.Trials,
	}
	for i := range s.Explorers {
		e := &s.Explorers[i]
		if initial {
			in.Explorers = append(in.Explorers, experiment.ExplorerNote{Explorer: e.ID, Status: "not started"})
			continue
		}
		balance, err := x.balance(ctx, e.ID)
		if err != nil {
			return err
		}
		status := e.Status
		if e.inTurn {
			status = "in a turn"
		}
		in.Explorers = append(in.Explorers, experiment.ExplorerNote{
			Explorer: e.ID, Status: status, Trials: e.Trials, Units: balance.AvailableUnits,
			Reason: firstNonEmpty(e.Reason, e.Note), Assignment: e.Assignment,
		})
	}
	cli, model := orchestratorCLI(s.OrchestratorCLI, s.OrchestratorModel)
	poolName := firstNonEmpty(s.OrchestratorPool, "orchestrator-v2")
	s.TurnSequence++
	committed, err := orchestratorTurn(ctx, x.runner, &s.Resident, activities.ReserveGrantInput{
		TurnID:         x.turnID(""),
		WorkflowID:     author.ExperimentOrchestratorID(x.workflowID),
		TurnSeq:        s.TurnSequence,
		Generation:     s.TurnSequence,
		Atespace:       firstNonEmpty(s.OrchestratorAtespace, defaultFeatureAtespace),
		ActorTemplate:  firstNonEmpty(s.OrchestratorTemplate, "orchestrator-v2-r5"),
		Pool:           poolName,
		PoolName:       poolName,
		Role:           author.OrchestratorRole,
		ModelAllowlist: modelAllowlist(model),
		Assignment:     &activities.TurnAssignment{CLI: cli, Model: model, MaxLifetimeSeconds: s.MaxTurnSeconds, Interactive: true},
	}, func(ctx workflow.Context, turnID string, request int) error {
		in.TurnID, in.Request = turnID, request
		return workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, featureApplyOptions), x.acts.StageCoordinatorInputs, in).Get(ctx, nil)
	}, x.watch(func() bool { return false }))
	if err != nil || x.halted() {
		return err
	}
	turn := author.ExperimentTurnRef{TurnID: committed.TurnID, ManifestSHA256: committed.ManifestSHA256, WorkflowID: x.workflowID, IssueKey: s.IssueKey}
	var read author.ReadExperimentIntentsResult
	if err := x.do(ctx, x.apply.ReadExperimentIntents, turn, &read); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Stage directions before any activity can yield. An aborted explorer can
	// start its next turn before AbortExplorerTurn returns.
	var controls []author.ExperimentIntent
	for _, intent := range read.Intents {
		if intent.Kind == author.IntentAssignHypothesis {
			if err := x.applyIntent(ctx, turn, intent); err != nil {
				return err
			}
		} else if !initial {
			controls = append(controls, intent)
		}
	}
	for _, intent := range controls {
		if err := x.applyIntent(ctx, turn, intent); err != nil {
			return err // the first refusal ends the list of controls
		}
	}
	return nil
}

func (x *experimentRun) applyIntent(ctx workflow.Context, turn author.ExperimentTurnRef, in author.ExperimentIntent) error {
	s := &x.state
	at := slices.IndexFunc(s.Explorers, func(e ExplorerState) bool { return e.ID == in.Explorer && e.Status == explorerRunning && !e.stop })
	if at < 0 {
		x.feedback(in.Explorer + " is not a running explorer of this experiment.")
		return nil
	}
	e := &s.Explorers[at]
	if in.Kind == author.IntentAssignHypothesis {
		if in.ParentSHA != "" && (!s.Pareto || s.Archive.Find(in.ParentSHA) == nil) {
			x.feedback(e.ID + " needs a parent SHA from the current Pareto archive.")
			return nil
		}
		e.Assignment, e.ParentSHA = author.OneLine(in.Reason), in.ParentSHA
		return nil
	}
	if in.Kind == author.IntentTransferBudget {
		balance, err := x.balance(ctx, e.ID)
		if err != nil {
			return err
		}
		e.recordPrior(balance.UsedUnits)
		s.RequestSeq++
		return x.do(ctx, x.apply.TransferExplorerBudget, author.ExplorerBudgetTransferInput{
			Pool: s.BudgetPool, IssueKey: s.IssueKey, Explorer: e.ID, RequestKey: fmt.Sprintf("%s-%d", s.RunID, s.RequestSeq),
			InitialAmountUnits: s.ExplorerUnits, FundedUnits: balance.FundedUnits, PriorUsedUnits: e.PriorUsed, AmountUnits: in.AmountUnits, Reason: in.Reason,
		}, nil)
	}
	cancel := author.CancelExplorerInput{
		Turn: turn, Project: s.Project, IssueID: s.IssueID, Explorer: e.ID, Mode: in.Mode, Atespace: x.explorerAtespace(),
	}
	if in.Mode == author.CancelHardStop {
		if err := x.do(ctx, x.apply.AuthorizeExplorerStop, cancel, nil); err != nil {
			return err
		}
		// The coroutine of the explorer ends its turn, its actor and its envelope.
		e.stop, e.Reason = true, author.CutText("the orchestrator stopped it: "+author.OneLine(in.Reason), maxFeatureNote)
		return nil
	}
	if !e.inTurn {
		x.feedback(e.ID + " had no turn to abort.")
		return nil
	}
	if err := x.do(ctx, x.apply.FindExplorerTurn, cancel, &cancel.Target); err != nil {
		return err
	}
	if cancel.Target == nil || !e.inTurn {
		x.feedback(e.ID + " had no turn to abort.")
		return nil
	}
	// The commit of the aborted turn can arrive before the answer of the abort.
	e.aborted = author.OneLine(in.Reason)
	done := false
	err := x.do(ctx, x.apply.AbortExplorerTurn, cancel, &done)
	if err != nil || !done {
		e.aborted = ""
	}
	return err
}

// --- The end. ----------------------------------------------------------------

func (x *experimentRun) cleanContext(parent workflow.Context) (workflow.Context, workflow.CancelFunc) {
	ctx, cancel := workflow.NewDisconnectedContext(parent)
	options := featureApplyOptions
	options.ScheduleToCloseTimeout = workItemOutageWindow
	options.RetryPolicy = &temporal.RetryPolicy{InitialInterval: 2 * time.Second, BackoffCoefficient: 2, MaximumInterval: 5 * time.Minute}
	return workflow.WithActivityOptions(ctx, options), cancel
}

// cleanup deletes each actor that is left and returns the units: first from the
// explorers to the experiment, and then to its pool.
func (x *experimentRun) cleanup() {
	if x.cleaned {
		return
	}
	x.cleaned = true
	s := &x.state
	releaseResidentActor(x.ctx, x.runner, &s.Resident, "completed")
	for i := range s.Explorers {
		x.endExplorer(x.ctx, &s.Explorers[i])
	}
	if !s.Funded {
		return
	}
	ctx, cancel := x.cleanContext(x.ctx)
	defer cancel()
	if s.ReplayFunded {
		if err := workflow.ExecuteActivity(ctx, x.apply.ReclaimExperimentBudget, x.replayBudget(0)).Get(ctx, nil); err != nil {
			workflow.GetLogger(ctx).Error("replay budget reclaim failed", "experiment", s.IssueKey, "error", err)
		}
	}
	if err := workflow.ExecuteActivity(ctx, x.apply.ReclaimExperimentBudget, x.budget("", 0)).Get(ctx, nil); err != nil {
		workflow.GetLogger(ctx).Error("experiment budget reclaim failed", "experiment", s.IssueKey, "error", err)
	}
}

func (x *experimentRun) recordOutcome(res ExperimentResult, runErr error) error {
	ctx, cancel := x.cleanContext(x.ctx)
	defer cancel()
	s := &x.state
	out := experiment.Outcome{
		Ref: x.ref(), BestSHA: s.BestSHA, BaselineMetrics: s.BaselineMetrics, BestMetrics: s.BestMetrics,
		Outcome: "no_pr", StopReason: x.reason, PRNumber: res.PRNumber, PRURL: res.PRURL,
		TrialsSubmitted: s.Trials, StartedAt: s.StartedAt.UTC(), FinishedAt: workflow.Now(ctx).UTC(),
	}
	if l := s.Limits; l != nil {
		out.TargetArea, out.Metric, out.Direction = l.TargetArea, l.Metric, l.Direction
	}
	var app *temporal.ApplicationError
	switch {
	case res.PRNumber > 0:
		out.Outcome = "pr_open"
	case x.ctx.Err() != nil:
		out.Outcome, out.StopReason = "stopped", "cancelled"
	case x.reason == ExperimentStopped:
		out.Outcome = "stopped"
	case errors.As(runErr, &app) && app.Type() == experiment.BaselineFailed:
		out.Outcome, out.StopReason = "baseline_failed", "baseline_failed"
	case runErr != nil:
		out.Outcome, out.StopReason = "stopped", "failed"
		if app != nil && app.Type() == experiment.EvaluatorStale {
			out.StopReason = ExperimentEvaluatorStale
		}
	}
	return workflow.ExecuteActivity(ctx, x.acts.RecordExperimentOutcome, out).Get(ctx, nil)
}

// tellPerf sends the end of the experiment to the perf orchestrator that started
// it. An operator start has none.
func (x *experimentRun) tellPerf(res ExperimentResult, err error) {
	outcome, detail := x.reason, ""
	if err != nil {
		var app *temporal.ApplicationError
		detail = err.Error()
		if errors.As(err, &app) {
			detail = app.Message() // without the names of the activity and the worker
		}
		switch {
		case outcome == ExperimentStopped:
		case app != nil && app.Type() == experiment.EvaluatorStale:
			outcome = ExperimentEvaluatorStale
		default:
			outcome = ExperimentFailed
		}
	}
	x.ended = &PerfExperimentCompletedSignal{
		IssueKey: x.state.IssueKey, ContractPath: x.state.ContractPath, BaselineSHA: x.state.BaselineSHA, BestSHA: x.state.BestSHA,
		Outcome: outcome, Detail: author.CutText(author.OneLine(detail), maxPerfDetail), Trials: x.state.Trials, PRNumber: res.PRNumber,
	}
	tellOrchestrator(x.ctx, x.state.PerfWorkflowID, SignalPerfExperimentCompleted, *x.ended)
}

func (x *experimentRun) result() ExperimentResult {
	s := x.state
	return ExperimentResult{
		IssueKey: s.IssueKey, ExpID: x.expID, Reason: x.reason, BaselineSHA: s.BaselineSHA, BestSHA: s.BestSHA,
		BaselineMetrics: s.BaselineMetrics, BestMetrics: s.BestMetrics, Trials: s.Trials,
	}
}

// publish opens the one pull request of the experiment (OPT-6). PRReviewWorkflow
// and the merge queue take it from there.
func (x *experimentRun) publish() (ExperimentResult, error) {
	s, res := &x.state, x.result()
	if s.BestSHA == "" || s.BestSHA == s.BaselineSHA {
		return res, nil
	}
	if s.Pareto {
		if winner := s.Archive.Winner(); winner == nil || winner.SHA != s.BestSHA {
			return res, temporal.NewNonRetryableApplicationError("the best commit is not the confirmed archive winner", experiment.InvalidEvaluation, nil)
		}
	}
	var pr author.PublishVerifiedBundleResult
	err := applyThroughOutage(x.ctx, x.acts.PublishExperiment, experiment.PublishExperimentInput{
		Ref: x.ref(), Repository: s.Repository, BaseRef: s.BaseRef, BestSHA: s.BestSHA, BestMetrics: s.BestMetrics,
		BaselineMetrics: s.BaselineMetrics, StopReason: x.reason,
	}, &pr, func(d time.Duration) error { return workflow.Sleep(x.ctx, d) }, func() bool { return false })
	if err != nil {
		return res, err
	}
	res.PRNumber, res.PRURL = pr.PRNumber, pr.PRURL
	if !pr.Pushed {
		return res, temporal.NewNonRetryableApplicationError(strings.TrimSpace(fmt.Sprintf(
			"the best commit %s has no pull request (held: %t, refused: %t, recheck: %t)", s.BestSHA, pr.Held, pr.Refused, pr.Recheck)), "ExperimentNotPublished", nil)
	}
	return res, nil
}
