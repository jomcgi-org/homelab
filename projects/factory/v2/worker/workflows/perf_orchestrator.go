// invariant: HOME-2822-1

package workflows

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
)

const (
	SignalPerfExperimentCompleted = "perf-orchestrator-experiment-completed"
	SignalPerfStop                = "perf-orchestrator-stop"
	UpdatePerfSteer               = "perf-orchestrator-human-steer"
	UpdatePerfConfig              = "perf-orchestrator-config"
	QueryPerfStatus               = "perf-orchestrator-status"

	// The outcomes of an experiment that are no reason of its loop: the run failed,
	// or the perf orchestrator did not get its end.
	ExperimentFailed  = "failed"
	ExperimentUnknown = "unknown"

	defaultPerfHeartbeat = 60 * time.Minute
	// Keep the fallback for histories from before InspectPerf returned the
	// deployed template. Future rollouts change author.defaultPerfEvaluator.
	legacyPerfEvaluator     = "evaluator-v2-r7"
	defaultPerfOrchestrator = "orchestrator-v2-r5"
	maxPerfTemplate         = 128 // bytes of the name of an actor template
	maxPerfDetail           = 200
	maxPerfTargets          = 24
	perfStateReserve        = 2200 // the most that one more target and one decision add to the state
	perfCooldown            = 24 * time.Hour
	maxPerfCooldown         = 7 * 24 * time.Hour
	perfAfterExperiment     = 2 * time.Minute // Temporal then shows the run as closed
	perfDecisionLasts       = 24 * time.Hour
)

// PerfExperimentCompletedSignal reports the end of an experiment. Outcome is the
// reason that ended its loop, ExperimentEvaluatorStale or ExperimentFailed. Detail
// says why the run failed.
type PerfExperimentCompletedSignal struct {
	IssueKey     string `json:"issue_key"`
	ContractPath string `json:"contract_path"`
	BaselineSHA  string `json:"baseline_sha,omitempty"`
	BestSHA      string `json:"best_sha,omitempty"`
	Outcome      string `json:"outcome"`
	Detail       string `json:"detail,omitempty"`
	Trials       int    `json:"trials,omitempty"`
	PRNumber     int    `json:"pr_number,omitempty"`
}

// PerfStopSignal ends the perf orchestrator. An open experiment goes on.
type PerfStopSignal struct {
	RequestedBy string `json:"requested_by"`
	Reason      string `json:"reason,omitempty"`
}

// PerfConfigUpdate changes the settings of the singleton that runs. An empty field
// changes nothing.
type PerfConfigUpdate struct {
	Operator             string        `json:"operator"`
	ExpectedRevision     *int          `json:"expected_revision,omitempty"` // no check when nil
	IdempotencyKey       string        `json:"idempotency_key"`
	EvaluatorTemplate    string        `json:"evaluator_template,omitempty"`
	OrchestratorTemplate string        `json:"orchestrator_template,omitempty"`
	Heartbeat            time.Duration `json:"heartbeat_interval,omitempty"`
	// ReplayEvaluatorTemplate evaluates the broker_replay contracts. Without one,
	// they wait.
	ReplayEvaluatorTemplate string `json:"replay_evaluator_template,omitempty"`
}

// ValidatePerfConfig checks the settings of a start or an update.
func ValidatePerfConfig(heartbeat time.Duration, templates ...string) error {
	for _, name := range templates {
		if len(name) > maxPerfTemplate || strings.ContainsFunc(name, unicode.IsSpace) {
			return fmt.Errorf("the template %q is not a name of at most %d bytes", author.CutText(name, 64), maxPerfTemplate)
		}
	}
	if heartbeat != 0 && heartbeat < time.Minute {
		return errors.New("the heartbeat must be one minute or more")
	}
	return nil
}

// PerfOrchestratorInput is the compact state carried across runs.
type PerfOrchestratorInput struct {
	Binding           string        `json:"binding"`
	Project           string        `json:"project"`
	Repository        string        `json:"repository,omitempty"`
	BaseRef           string        `json:"base_ref,omitempty"`
	AllowedOperators  []string      `json:"allowed_operators,omitempty"`
	FactoryWorkflowID string        `json:"factory_workflow_id,omitempty"` // lists the busy areas of open delivery runs
	EvaluatorTemplate string        `json:"evaluator_template,omitempty"`
	Heartbeat         time.Duration `json:"heartbeat_interval,omitempty"`
	MaxHistoryEvents  int           `json:"max_history_events,omitempty"` // MaxHistoryLength when zero

	ReplayEvaluatorTemplate string `json:"replay_evaluator_template,omitempty"`
	EvaluatorTemplatePinned bool   `json:"evaluator_template_pinned,omitempty"`

	OrchestratorAtespace string `json:"orchestrator_atespace,omitempty"`
	OrchestratorTemplate string `json:"orchestrator_template,omitempty"`
	OrchestratorPool     string `json:"orchestrator_pool,omitempty"`
	OrchestratorCLI      string `json:"orchestrator_cli,omitempty"`
	OrchestratorModel    string `json:"orchestrator_model,omitempty"`
	MaxTurnSeconds       int    `json:"max_turn_seconds,omitempty"`

	// The fields below are the state of the run. A caller leaves them empty, but a
	// start after a closed run gives its Targets and its Active.
	RunID         string              `json:"run_id,omitempty"` // the first run, which names the requests
	Wakes         int                 `json:"wakes,omitempty"`
	TurnSequence  int                 `json:"turn_sequence,omitempty"`
	RequestSeq    int                 `json:"request_seq,omitempty"`
	Revision      int                 `json:"revision,omitempty"`
	LastSteerKey  string              `json:"last_steer_key,omitempty"`
	Notes         string              `json:"notes,omitempty"`    // for the next turn
	Steered       bool                `json:"steered,omitempty"`  // an operator instruction waits for a turn
	Due           bool                `json:"due,omitempty"`      // an event waits for a wake
	NextWake      time.Time           `json:"next_wake,omitzero"` // the heartbeat, or the retry of a failed wake
	Failures      int                 `json:"failures,omitempty"` // failed wakes in a row
	Active        *author.PerfRun     `json:"active,omitempty"`   // the open experiment
	Targets       []author.PerfTarget `json:"targets,omitempty"`  // the last run of each contract, the oldest first
	DecidedDigest string              `json:"decided_digest,omitempty"`
	DecidedUntil  time.Time           `json:"decided_until,omitzero"` // no new turn for the same contracts
	LastDecision  string              `json:"last_decision,omitempty"`
	Metrics       author.PerfMetrics  `json:"metrics,omitzero"`
	Resident      *ResidentActor      `json:"resident,omitempty"` // the orchestrator, parked between turns
	Replace       bool                `json:"replace,omitempty"`  // Resident has an old template
}

// PerfOrchestratorStatus answers the perf-orchestrator-status query.
type PerfOrchestratorStatus struct {
	Wakes        int                 `json:"wakes"`
	TurnSequence int                 `json:"turn_sequence"`
	Revision     int                 `json:"revision"`
	NextWake     time.Time           `json:"next_wake"`
	Failures     int                 `json:"failures,omitempty"`
	Active       *author.PerfRun     `json:"active,omitempty"`
	Targets      []author.PerfTarget `json:"targets,omitempty"`
	LastDecision string              `json:"last_decision,omitempty"`
	Metrics      author.PerfMetrics  `json:"metrics"`

	EvaluatorTemplate    string        `json:"evaluator_template"`
	OrchestratorTemplate string        `json:"orchestrator_template"`
	Heartbeat            time.Duration `json:"heartbeat_interval"`

	ReplayEvaluatorTemplate string `json:"replay_evaluator_template,omitempty"`
	EvaluatorTemplatePinned bool   `json:"evaluator_template_pinned,omitempty"`
}

// PerfOrchestratorResult is the receipt of an operator stop.
type PerfOrchestratorResult struct {
	Wakes  int    `json:"wakes"`
	Reason string `json:"reason,omitempty"`
}

// PerfOrchestratorWorkflow is the singleton that picks the next experiment from
// the contracts on the base branch (RFC 4 section 9):
//
//	timer, signal or update -> snapshot -> bounded turn -> checked intents -> wait
//
// The actor only commits intents. author-apply checks each start against the
// gates, and the perf pool pays for it. A wake that fails is tried again later, so
// only a stop or a cancel ends the singleton.
func PerfOrchestratorWorkflow(ctx workflow.Context, in PerfOrchestratorInput) (_ PerfOrchestratorResult, retErr error) {
	p := &perfRun{ctx: ctx, state: in}
	p.defaults()
	if err := p.handlers(); err != nil {
		return PerfOrchestratorResult{}, err
	}
	defer func() {
		if !workflow.IsContinueAsNewError(retErr) {
			releaseResidentActor(ctx, p.runner, &p.state.Resident, "completed")
		}
	}()
	return p.run()
}

type perfRun struct {
	ctx        workflow.Context
	state      PerfOrchestratorInput
	workflowID string
	runner     *activities.RunnerActivities
	apply      *author.AuthorApplyActivities

	endCh, stopCh workflow.ReceiveChannel
	steerCh       workflow.Channel // an accepted update wakes the selector

	// Keep a pin from an update out of the serialized size checks until
	// ContinueAsNew. Old histories also replay those updates.
	evaluatorPinned bool
	activeUpdates   int
	stopped         bool
	stopReason      string
}

func (p *perfRun) defaults() {
	s := &p.state
	info := workflow.GetInfo(p.ctx)
	p.workflowID = info.WorkflowExecution.ID
	s.RunID = cmp.Or(s.RunID, info.WorkflowExecution.RunID)
	s.Repository = cmp.Or(s.Repository, "jomcgi-org/homelab")
	s.BaseRef = cmp.Or(s.BaseRef, "main")
	s.EvaluatorTemplate = cmp.Or(s.EvaluatorTemplate, legacyPerfEvaluator)
	p.evaluatorPinned = s.EvaluatorTemplatePinned
	s.Heartbeat = cmp.Or(max(s.Heartbeat, 0), defaultPerfHeartbeat)
	s.MaxHistoryEvents = cmp.Or(max(s.MaxHistoryEvents, 0), MaxHistoryLength)
	s.MaxTurnSeconds = cmp.Or(max(s.MaxTurnSeconds, 0), defaultFeatureTurnSeconds)
	if s.NextWake.IsZero() {
		s.NextWake = workflow.Now(p.ctx)
	}
	p.endCh = workflow.GetSignalChannel(p.ctx, SignalPerfExperimentCompleted)
	p.stopCh = workflow.GetSignalChannel(p.ctx, SignalPerfStop)
	p.steerCh = workflow.NewBufferedChannel(p.ctx, 1)
}

// --- Signals, the update and the query. --------------------------------------

func (p *perfRun) handlers() error {
	if err := workflow.SetQueryHandler(p.ctx, QueryPerfStatus, func() (PerfOrchestratorStatus, error) {
		s := p.state
		return PerfOrchestratorStatus{
			Wakes: s.Wakes, TurnSequence: s.TurnSequence, Revision: s.Revision, NextWake: s.NextWake, Failures: s.Failures,
			Active: s.Active, Targets: s.Targets, LastDecision: s.LastDecision, Metrics: s.Metrics,
			EvaluatorTemplate: s.EvaluatorTemplate, OrchestratorTemplate: p.orchestratorTemplate(), Heartbeat: s.Heartbeat,
			ReplayEvaluatorTemplate: s.ReplayEvaluatorTemplate, EvaluatorTemplatePinned: p.evaluatorPinned,
		}, nil
	}); err != nil {
		return err
	}
	if err := workflow.SetUpdateHandlerWithOptions(p.ctx, UpdatePerfConfig, p.configure,
		workflow.UpdateHandlerOptions{Validator: func(_ workflow.Context, req PerfConfigUpdate) error {
			return req.validate(p.state)
		}},
	); err != nil {
		return err
	}
	return workflow.SetUpdateHandlerWithOptions(p.ctx, UpdatePerfSteer, p.steer,
		workflow.UpdateHandlerOptions{Validator: func(_ workflow.Context, req HumanSteerUpdate) error {
			return req.validate(p.state.AllowedOperators, p.state.LastSteerKey, p.state.Revision)
		}},
	)
}

// steer takes a valid operator update. An instruction that names the issue of a
// contract also lets that contract run again. It does not block.
func (p *perfRun) steer(_ workflow.Context, req HumanSteerUpdate) (FeatureUpdateAck, error) {
	p.activeUpdates++
	defer func() { p.activeUpdates-- }()
	s := &p.state
	if req.IdempotencyKey == s.LastSteerKey {
		return FeatureUpdateAck{Accepted: true, IdempotencyKey: req.IdempotencyKey, Revision: s.Revision, Replayed: true}, nil
	}
	s.Revision++
	s.LastSteerKey = req.IdempotencyKey
	if strings.EqualFold(strings.TrimSpace(req.Action), "stop") {
		p.stopped, p.stopReason = true, author.CutText(cmp.Or(strings.TrimSpace(req.Instructions), "operator stop"), 500)
	} else {
		s.Due, s.DecidedDigest = true, ""
		if text := strings.TrimSpace(req.Instructions); text != "" {
			s.Notes = addNote(s.Notes, "The operator says:\n"+text)
			s.Steered = true
			named := issueKeys.FindAllString(text, -1)
			for i := range s.Targets {
				s.Targets[i].Rerun = s.Targets[i].Rerun || slices.Contains(named, s.Targets[i].IssueKey)
			}
		}
	}
	p.steerCh.SendAsync(true)
	return FeatureUpdateAck{Accepted: true, IdempotencyKey: req.IdempotencyKey, Revision: s.Revision}, nil
}

func (p *perfRun) orchestratorTemplate() string {
	return cmp.Or(p.state.OrchestratorTemplate, defaultPerfOrchestrator)
}

// Empty reports an update that changes nothing.
func (req PerfConfigUpdate) Empty() bool {
	return req.EvaluatorTemplate == "" && req.ReplayEvaluatorTemplate == "" && req.OrchestratorTemplate == "" && req.Heartbeat == 0
}

func (req PerfConfigUpdate) validate(s PerfOrchestratorInput) error {
	if req.Empty() {
		return errors.New("an evaluator template, an orchestrator template or a heartbeat is required")
	}
	if err := ValidatePerfConfig(req.Heartbeat, req.EvaluatorTemplate, req.ReplayEvaluatorTemplate, req.OrchestratorTemplate); err != nil {
		return err
	}
	expected := s.Revision
	if req.ExpectedRevision != nil && req.IdempotencyKey != s.LastSteerKey {
		expected = *req.ExpectedRevision
	}
	return author.ValidateOperatorUpdate(author.OperatorUpdateValidationInput{
		Operator: req.Operator, AllowedOperators: s.AllowedOperators, IdempotencyKey: req.IdempotencyKey,
		ExpectedRevision: expected, CurrentRevision: s.Revision,
	})
}

// configure takes valid settings. An experiment that runs keeps the evaluator of
// its start. It does not block.
func (p *perfRun) configure(_ workflow.Context, req PerfConfigUpdate) (FeatureUpdateAck, error) {
	p.activeUpdates++
	defer func() { p.activeUpdates-- }()
	s := &p.state
	if req.IdempotencyKey == s.LastSteerKey {
		return FeatureUpdateAck{Accepted: true, IdempotencyKey: req.IdempotencyKey, Revision: s.Revision, Replayed: true}, nil
	}
	s.Revision++
	s.LastSteerKey = req.IdempotencyKey
	if req.EvaluatorTemplate != "" {
		p.evaluatorPinned = true
		s.setEvaluator(req.EvaluatorTemplate)
	}
	if req.ReplayEvaluatorTemplate != "" && req.ReplayEvaluatorTemplate != s.ReplayEvaluatorTemplate {
		s.ReplayEvaluatorTemplate, s.DecidedDigest, s.Due = req.ReplayEvaluatorTemplate, "", true
	}
	if req.OrchestratorTemplate != "" && req.OrchestratorTemplate != p.orchestratorTemplate() {
		s.OrchestratorTemplate, s.Replace = req.OrchestratorTemplate, true
	}
	if req.Heartbeat != 0 {
		s.Heartbeat = req.Heartbeat
		if at := workflow.Now(p.ctx).Add(s.Heartbeat); at.Before(s.NextWake) {
			s.NextWake = at
		}
	}
	p.steerCh.SendAsync(true)
	return FeatureUpdateAck{Accepted: true, IdempotencyKey: req.IdempotencyKey, Revision: s.Revision}, nil
}

// ended records the end of the open experiment.
func (p *perfRun) ended(outcome, detail, baselineSHA string) {
	s := &p.state
	now := workflow.Now(p.ctx)
	run := *s.Active
	s.Active = nil
	t := author.PerfTarget{
		IssueKey: run.IssueKey, ContractPath: run.ContractPath, TargetArea: run.TargetArea, BaselineSHA: run.BaselineSHA, Tree: run.Tree,
		Outcome: outcome, CooldownUntil: now.Add(perfCooldown), Detail: detail,
		EvaluatorTemplate: cmp.Or(run.EvaluatorTemplate, s.EvaluatorTemplate),
	}
	if outcome == ExperimentEvaluatorStale {
		t.CooldownUntil = time.Time{} // it waits for another template, and not for a time
	}
	if baselineSHA != "" && baselineSHA != run.BaselineSHA {
		t.BaselineSHA, t.Tree = baselineSHA, "" // the tree is of another commit
	}
	if at := slices.IndexFunc(s.Targets, func(o author.PerfTarget) bool { return o.ContractPath == run.ContractPath }); at >= 0 {
		t.Plateaus = s.Targets[at].Plateaus
		s.Targets = slices.Delete(s.Targets, at, at+1)
	}
	if outcome == ExperimentPlateau {
		t.Plateaus++
		t.CooldownUntil = now.Add(min(perfCooldown<<min(t.Plateaus-1, 3), maxPerfCooldown))
	} else {
		t.Plateaus = 0
	}
	if len(s.Targets) >= maxPerfTargets {
		// A target with a contract stays: it can have a stop or a plateau.
		if at := slices.IndexFunc(s.Targets, func(o author.PerfTarget) bool { return o.Gone }); at >= 0 {
			s.Targets = slices.Delete(s.Targets, at, at+1)
		}
	}
	s.Targets = append(s.Targets, t)
}

// report records the end of the open experiment for the next turn and the status.
func (p *perfRun) report(end author.ExperimentEnd, baselineSHA string) {
	s := &p.state
	issue, outcome, detail := s.Active.IssueKey, author.CutText(end.Outcome, 64), author.CutText(author.OneLine(end.Detail), maxPerfDetail)
	p.ended(outcome, detail, baselineSHA)
	note := fmt.Sprintf("The experiment of %s ended: %s after %d trials, pull request %d (0 is none).", issue, outcome, end.Trials, end.PRNumber)
	if detail != "" {
		note += " " + detail
		s.LastDecision = author.CutText(fmt.Sprintf("The experiment of %s ended: %s. %s", issue, outcome, detail), 500)
	}
	s.Notes = addNote(s.Notes, note)
}

// The receive functions take one signal each, and report whether there was one.

func (p *perfRun) receiveEnd() bool {
	var sig PerfExperimentCompletedSignal
	if !p.endCh.ReceiveAsync(&sig) {
		return false
	}
	s := &p.state
	if s.Active == nil || s.Active.IssueKey != sig.IssueKey || s.Active.ContractPath != sig.ContractPath {
		workflow.GetLogger(p.ctx).Warn("ignored the end of an experiment that is not the open one", "issue", sig.IssueKey)
		return true
	}
	p.report(author.ExperimentEnd{Outcome: cmp.Or(sig.Outcome, ExperimentFailed), Detail: sig.Detail, Trials: sig.Trials, PRNumber: sig.PRNumber}, sig.BaselineSHA)
	if at := workflow.Now(p.ctx).Add(perfAfterExperiment); at.Before(s.NextWake) {
		s.NextWake = at
	}
	return true
}

func (p *perfRun) receiveStop() bool {
	var sig PerfStopSignal
	if !p.stopCh.ReceiveAsync(&sig) {
		return false
	}
	p.stopped, p.stopReason = true, author.CutText(cmp.Or(sig.Reason, "stop signal"), 500)
	return true
}

func (p *perfRun) drain() {
	for p.receiveStop() || p.receiveEnd() || p.steerCh.ReceiveAsync(nil) {
	}
}

// wait returns after d, or when a signal or an update arrives.
func (p *perfRun) wait(d time.Duration) error {
	ctx, cancel := workflow.WithCancel(p.ctx)
	defer cancel()
	sel := workflow.NewSelector(ctx)
	sel.AddFuture(workflow.NewTimer(ctx, d), func(workflow.Future) {})
	sel.AddReceive(p.stopCh, func(workflow.ReceiveChannel, bool) { p.receiveStop() })
	sel.AddReceive(p.endCh, func(workflow.ReceiveChannel, bool) { p.receiveEnd() })
	sel.AddReceive(p.steerCh, func(c workflow.ReceiveChannel, _ bool) { c.ReceiveAsync(nil) })
	sel.AddReceive(p.ctx.Done(), func(workflow.ReceiveChannel, bool) {})
	sel.Select(ctx)
	p.drain()
	return p.ctx.Err()
}

func (p *perfRun) do(act, in, out any) error {
	return applyThroughOutage(p.ctx, act, in, out, p.wait, func() bool { return p.stopped })
}

// A stale target names its template. Inspect again with the new one before
// applying a decision. An open experiment keeps the template of its start.
func (s *PerfOrchestratorInput) setEvaluator(name string) {
	if name != s.EvaluatorTemplate {
		s.EvaluatorTemplate, s.DecidedDigest, s.Due = name, "", true
	}
}

// Only advance numbered defaults. A custom template from an old run has no
// pin bit, and an older worker can still answer during a rolling deployment.
func newerPerfEvaluator(current, next string) bool {
	revision := func(name string) (uint64, bool) {
		suffix, ok := strings.CutPrefix(name, "evaluator-v2-r")
		n, err := strconv.ParseUint(suffix, 10, 64)
		return n, ok && err == nil
	}
	from, currentOK := revision(current)
	to, nextOK := revision(next)
	return currentOK && nextOK && from < to
}

// --- The loop. ---------------------------------------------------------------

func (p *perfRun) run() (PerfOrchestratorResult, error) {
	s := &p.state
	for {
		p.drain()
		if p.stopped {
			return PerfOrchestratorResult{Wakes: s.Wakes, Reason: p.stopReason}, nil
		}
		if ShouldContinueAsNew(p.ctx) || workflow.GetInfo(p.ctx).GetCurrentHistoryLength() >= s.MaxHistoryEvents {
			if err := DrainHandlersAndSignals(p.ctx, &p.activeUpdates); err != nil {
				return PerfOrchestratorResult{}, err
			}
			p.drain()
			if p.stopped {
				continue
			}
			s.EvaluatorTemplatePinned = p.evaluatorPinned
			p.trim()
			return PerfOrchestratorResult{}, workflow.NewContinueAsNewError(p.ctx, PerfOrchestratorWorkflow, *s)
		}
		now := workflow.Now(p.ctx)
		if !s.Due && now.Before(s.NextWake) {
			if err := p.wait(s.NextWake.Sub(now)); err != nil {
				return PerfOrchestratorResult{}, err
			}
			continue
		}
		s.Due = false
		s.Wakes++
		s.NextWake = now.Add(s.Heartbeat)
		err := p.wake()
		if p.ctx.Err() != nil {
			return PerfOrchestratorResult{}, p.ctx.Err()
		}
		if err == nil || p.stopped {
			s.Failures = 0
			continue
		}
		s.Failures++
		_, text := author.Refusal(err)
		s.LastDecision = author.CutText("The wake failed: "+cmp.Or(text, err.Error()), 500)
		s.NextWake = workflow.Now(p.ctx).Add(min(5*time.Minute<<min(s.Failures-1, 6), s.Heartbeat))
		workflow.GetLogger(p.ctx).Warn("perf orchestrator wake failed", "wake", s.Wakes, "error", err)
	}
}

func perfStateSize(s PerfOrchestratorInput) int {
	raw, _ := json.Marshal(s)
	return len(raw)
}

// trim keeps the state inside one payload. Targets without a contract go first,
// and then the older half of the notes. A target with a contract always stays,
// because it can have a stop, a plateau or a cooldown: see room.
func (p *perfRun) trim() {
	s := &p.state
	for perfStateSize(*s) > maxFactoryState {
		if at := slices.IndexFunc(s.Targets, func(t author.PerfTarget) bool { return t.Gone }); at >= 0 {
			s.Targets = slices.Delete(s.Targets, at, at+1)
			continue
		}
		if s.Notes == "" {
			return
		}
		s.Notes = strings.ToValidUTF8(s.Notes[(len(s.Notes)+1)/2:], "")
	}
}

// room reports whether the state can take one more target after a trim. Without
// room nothing starts, so the state never grows over the limit.
func (p *perfRun) room() error {
	s := p.state
	s.Notes, s.LastDecision = "", ""
	s.Targets = slices.DeleteFunc(slices.Clone(s.Targets), func(t author.PerfTarget) bool { return t.Gone })
	if size := perfStateSize(s); size+perfStateReserve > maxFactoryState {
		return fmt.Errorf("the state of %d contracts has %d bytes, and it has no room for one more run", len(s.Targets), size)
	}
	return nil
}

func (p *perfRun) input() author.PerfInput {
	p.trim()
	s := &p.state
	return author.PerfInput{
		OrchestratorCLI:   s.OrchestratorCLI,
		FactoryWorkflowID: s.FactoryWorkflowID, EvaluatorTemplate: s.EvaluatorTemplate,
		ReplayEvaluatorTemplate: s.ReplayEvaluatorTemplate,
		Binding:                 s.Binding, Project: s.Project, Repository: s.Repository, BaseRef: s.BaseRef, Active: s.Active, Targets: s.Targets, Notes: s.Notes,
	}
}

// wake is one pass of the pipeline.
func (p *perfRun) wake() error {
	s := &p.state
	var st author.PerfState
	if err := p.do(p.apply.InspectPerf, p.input(), &st); err != nil {
		return err
	}
	s.Metrics = st.Metrics
	for i := range s.Targets {
		s.Targets[i].Gone = slices.Contains(st.Gone, s.Targets[i].ContractPath)
	}
	p.drain() // the end of the experiment can be here already
	if p.stopped {
		return nil
	}
	if s.Active != nil && !st.Open {
		// The snapshot does not have this end, so take another one.
		if end := st.Ended; end != nil {
			end.Outcome = cmp.Or(end.Outcome, ExperimentUnknown)
			p.report(*end, "")
		} else {
			p.ended(ExperimentUnknown, "", "")
		}
		s.Due = true
		return nil
	}
	// The default comes from this wake's recorded result. Old histories have
	// no value. An operator can pin a template while the inspection runs.
	if !p.evaluatorPinned && newerPerfEvaluator(s.EvaluatorTemplate, st.DefaultEvaluatorTemplate) {
		s.setEvaluator(st.DefaultEvaluatorTemplate)
		return nil
	}
	// Keep reconciling an open experiment. A steer can still stop it.
	if admissionPressure(p.ctx, s.Metrics.ClusterPressure).ShedsElastic() && (!s.Steered || s.Active == nil) {
		s.LastDecision = "Cluster pressure defers experiments and budget requests."
		return nil
	}
	now, room := workflow.Now(p.ctx), p.room()
	switch {
	case s.Steered:
	case s.Active != nil:
		s.LastDecision = s.Active.IssueKey + " runs."
		return nil
	case room != nil:
		s.LastDecision = "No contract can start: " + room.Error() + "."
		return nil
	case st.Blind != "":
		s.LastDecision = author.CutText("No contract can start, because the busy areas are not known: "+st.Blind+".", 500)
		return nil
	case st.Metrics.Ready+st.Metrics.Short == 0:
		s.LastDecision = "No contract can start."
		return nil
	case st.Digest == s.DecidedDigest && now.Before(s.DecidedUntil):
		return nil // the last decision stays
	}
	return p.turn()
}

func (p *perfRun) request(key string) string {
	p.state.RequestSeq++
	return fmt.Sprintf("%s-%s-%d", p.state.RunID, key, p.state.RequestSeq)
}

// --- The turn. ---------------------------------------------------------------

// PerfTurnID derives the turn ID of a perf orchestrator turn. As with
// FactoryTurnID, it names no envelope, so only the zone pays for the turn.
func PerfTurnID(project, runID string, turnSeq int) string {
	return fmt.Sprintf("perf-%s-%s-t%d", project, shortRunToken(runID), turnSeq)
}

func (p *perfRun) turn() error {
	s := &p.state
	s.TurnSequence++
	ref := author.PerfTurnRef{TurnID: PerfTurnID(s.Project, s.RunID, s.TurnSequence), WorkflowID: p.workflowID}
	in := p.input() // it can cut the notes
	revision, notes := s.Revision, s.Notes
	cli, model := orchestratorCLI(s.OrchestratorCLI, s.OrchestratorModel)
	pool := cmp.Or(s.OrchestratorPool, "orchestrator-v2")
	if s.Failures > 1 {
		// The session of the actor can be the cause of the failures.
		releaseResidentActor(p.ctx, p.runner, &s.Resident, "failed")
	} else if s.Replace {
		releaseResidentActor(p.ctx, p.runner, &s.Resident, "replaced")
	}
	s.Replace = false
	var staged author.StagePerfResult
	commit, err := orchestratorTurn(p.ctx, p.runner, &s.Resident, activities.ReserveGrantInput{
		TurnID:         ref.TurnID,
		WorkflowID:     p.workflowID,
		TurnSeq:        s.TurnSequence,
		Generation:     s.TurnSequence,
		Atespace:       cmp.Or(s.OrchestratorAtespace, defaultFeatureAtespace),
		ActorTemplate:  p.orchestratorTemplate(),
		Pool:           pool,
		PoolName:       pool,
		Role:           author.PerfOrchestratorRole,
		ModelAllowlist: modelAllowlist(model),
		Assignment: &activities.TurnAssignment{
			CLI:                cli,
			Model:              model,
			MaxLifetimeSeconds: s.MaxTurnSeconds,
			Interactive:        true,
		},
	}, func(ctx workflow.Context, turnID string, request int) error {
		in.TurnID, in.Request = turnID, request
		return workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, featureApplyOptions), p.apply.StagePerf, in).Get(ctx, &staged)
	}, stopWatch{
		stopped: func() bool { return p.stopped },
		pending: func() bool { return p.stopCh.Len() > 0 },
		drain:   p.drain,
	})
	if p.stopped || p.ctx.Err() != nil {
		return p.ctx.Err()
	}
	if err != nil {
		return err
	}
	ref.TurnID, ref.ManifestSHA256 = commit.TurnID, commit.ManifestSHA256
	var intents author.ReadPerfIntentsResult
	if err := p.do(p.apply.ReadPerfIntents, ref, &intents); err != nil {
		if kind, text := author.Refusal(err); kind != "" {
			s.Notes = addNote(s.Notes, "The factory did not take your last result: "+text)
		}
		return err
	}
	p.drain() // a stop can arrive during the read
	if p.stopped {
		return nil
	}
	if s.Revision != revision {
		// The operator steered the turn after its start. Run it again with that.
		s.Due = true
		return nil
	}
	s.Notes, s.Steered = strings.TrimSpace(strings.TrimPrefix(s.Notes, notes)), false
	s.Metrics = staged.State.Metrics
	if p.applyIntents(intents) {
		// The same contracts give the same decision, so they need no turn each hour.
		s.DecidedDigest, s.DecidedUntil = staged.State.Digest, workflow.Now(p.ctx).Add(perfDecisionLasts)
	}
	return p.ctx.Err()
}

// applyIntents applies the intents in order, and reports whether all of them
// passed. A refusal stops only its own intent, and the next turn gets the reason.
// A stop that arrived before an intent also stops that intent.
func (p *perfRun) applyIntents(turn author.ReadPerfIntentsResult) bool {
	s := &p.state
	applied := 0
	for _, in := range turn.Intents {
		p.drain()
		if p.stopped || p.ctx.Err() != nil {
			return false
		}
		var err error
		switch in.Kind {
		case author.IntentStartExperiment, author.IntentRequestBudget:
			if admissionPressure(p.ctx, s.Metrics.ClusterPressure).ShedsElastic() {
				err = errors.New("cluster pressure defers experiments and budget requests")
			} else if in.Kind == author.IntentStartExperiment {
				err = p.start(in)
			} else {
				err = p.requestBudget(in)
			}
		case author.IntentStopExperiment:
			err = p.stopExperiment(in)
		case author.IntentIdle:
		}
		if err == nil {
			applied++
			continue
		}
		kind, text := author.Refusal(err)
		if kind == "" {
			workflow.GetLogger(p.ctx).Warn("an intent failed", "kind", in.Kind, "error", err)
			text = err.Error()
		}
		s.Notes = addNote(s.Notes, fmt.Sprintf("Not done, %s: %s", in.Kind, author.CutText(text, 300)))
	}
	s.LastDecision = author.CutText(fmt.Sprintf("%d of %d intents applied. %s", applied, len(turn.Intents), turn.Summary), 500)
	return applied == len(turn.Intents)
}

func (p *perfRun) start(in author.PerfIntent) error {
	s := &p.state
	if s.Active != nil {
		return fmt.Errorf("%s runs, and only one experiment runs at a time", s.Active.IssueKey)
	}
	if err := p.room(); err != nil {
		return err
	}
	var res author.StartPerfExperimentResult
	if err := p.do(p.apply.StartPerfExperiment, author.StartPerfExperimentInput{
		PerfInput: p.input(), ContractPath: in.ContractPath, PerfWorkflowID: p.workflowID, RunKey: p.request("exp"),
	}, &res); err != nil {
		return err
	}
	if !res.Started {
		return errors.New("another experiment was first")
	}
	s.Active = &res.Run
	return nil
}

// stopExperiment ends only the experiment that this workflow started. It stays
// active until its end arrives.
func (p *perfRun) stopExperiment(in author.PerfIntent) error {
	s := &p.state
	if s.Active == nil || s.Active.IssueKey != in.IssueKey {
		return fmt.Errorf("%s is not the open experiment of the perf orchestrator", in.IssueKey)
	}
	done := false
	if err := p.do(p.apply.StopPerfExperiment, author.StopPerfExperimentInput{
		Binding: s.Binding, Project: s.Project, IssueKey: in.IssueKey, IssueID: s.Active.IssueID, Reason: in.Reason,
	}, &done); err != nil {
		return err
	}
	if !done {
		return errors.New("it had nothing to stop")
	}
	return nil
}

// The old signal stays in the command sequence of open histories.
func (p *perfRun) requestBudget(in author.PerfIntent) error {
	if workflow.GetVersion(p.ctx, "perf-orchestrator-treasury-v1", workflow.DefaultVersion, 1) >= 1 {
		var res author.TreasuryFundsResponse
		if err := p.do(p.apply.RequestTreasuryFunds, author.TreasuryConsumerFundsInput{Binding: p.state.Binding, Request: author.TreasuryFundsRequest{
			Consumer: "perf-orchestrator", Tool: "codex", Priority: "elastic", Units: in.AmountUnits, TargetPool: author.PerfPoolKey, IdempotencyKey: p.request("budget"),
		}}, &res); err != nil {
			return err
		}
		if !res.Approved {
			return fmt.Errorf("Treasury declined funding: %s", res.Reason)
		}
		p.state.Due = true
		return nil
	}
	if p.state.FactoryWorkflowID == "" {
		return errors.New("there is no factory orchestrator to ask")
	}
	return workflow.SignalExternalWorkflow(p.ctx, p.state.FactoryWorkflowID, "", SignalFactoryBudgetEscalation, BudgetEscalationSignal{
		RequestKey: p.request("budget"), WorkflowID: p.workflowID, FeatureKey: author.PerfPoolKey, Kind: EscalatePerfPool,
		AmountUnits: in.AmountUnits, Reason: in.Reason,
	}).Get(p.ctx, nil)
}
