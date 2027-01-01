package workflows

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
)

const (
	// The states of a feature (RFC 3 section 5).
	FeaturePlan        = "Plan"
	FeatureAwaitChoice = "AwaitChoice"
	FeatureExecute     = "Execute"
	FeatureVerify      = "Verify"
	FeatureDone        = "Done"
	FeatureStopped     = "Stopped"

	// SignalFeatureStop stops the feature and its open sub-issues.
	SignalFeatureStop = "feature-stop"
	// SignalFeatureChildEvent reports the end of a sub-issue's run, or its ask
	// for more budget.
	SignalFeatureChildEvent = "feature-child-event"
	// SignalFeatureBudgetGranted answers an escalation of the feature.
	SignalFeatureBudgetGranted = "feature-budget-granted"

	UpdateFeatureSteer  = "feature-steer"
	UpdateFeatureDecide = "feature-decide"
	QueryFeatureStatus  = "feature-status"

	// The kinds of a FeatureChildEvent.
	FeatureChildMerged = "merged"
	FeatureChildFailed = "failed"
	FeatureChildBudget = "budget"

	// The kinds of a FeatureEscalation.
	EscalatePerfPool      = "perf_pool"      // the perf orchestrator needs units, and no feature does
	EscalateChildCap      = "child_cap"      // more than twice a child's initial envelope
	EscalateFeatureBudget = "feature_budget" // the feature envelope is empty

	// The states of a sub-issue's run in FeatureChildState.
	childRunning = "running" // the feature started the run
	childOther   = "other"   // the run is not from this feature, and has no envelope in it
	childEnded   = "ended"   // the run ended and the sub-issue is not Done
	childRetry   = "retry"   // the orchestrator wants another run
	childDone    = "done"

	defaultFeatureAtespace      = "factory-r-homelab-orchestrator"
	defaultFeatureMaxParallel   = 3
	defaultFeatureChildAttempts = 3
	defaultFeatureTurnSeconds   = 20 * 60
	defaultFeaturePoll          = 5 * time.Minute
	featureChoicePoll           = time.Hour

	// Limits between two answers of a person. At a limit the feature asks one.
	maxFeatureTurns        = 12
	maxFeatureTurnFailures = 3
	maxFeatureVerifyRounds = 3

	// maxFeatureNote bounds the text of one child in the workflow state.
	maxFeatureNote  = 160
	maxFeatureNotes = 3000
)

// FeatureInput is the compact state carried across FeatureWorkflow runs.
type FeatureInput struct {
	Binding           string   `json:"binding"`
	Project           string   `json:"project"`
	IssueKey          string   `json:"issue_key"`
	IssueID           int64    `json:"issue_id"`
	Repository        string   `json:"repository,omitempty"`
	BaseRef           string   `json:"base_ref,omitempty"`
	FactoryWorkflowID string   `json:"factory_workflow_id,omitempty"` // gets the escalations and the outcomes
	AllowedOperators  []string `json:"allowed_operators,omitempty"`

	BudgetEnabled    bool   `json:"budget_enabled,omitempty"`
	BudgetUnits      uint64 `json:"budget_units,omitempty"`       // author.FeatureBudgetMicros when zero
	ChildBudgetUnits uint64 `json:"child_budget_units,omitempty"` // author.WorkItemBudgetMicros when zero
	MaxParallel      int    `json:"max_parallel,omitempty"`

	OrchestratorAtespace string `json:"orchestrator_atespace,omitempty"`
	OrchestratorTemplate string `json:"orchestrator_template,omitempty"`
	OrchestratorPool     string `json:"orchestrator_pool,omitempty"`
	OrchestratorCLI      string `json:"orchestrator_cli,omitempty"`
	OrchestratorModel    string `json:"orchestrator_model,omitempty"`
	MaxTurnSeconds       int    `json:"max_turn_seconds,omitempty"`
	PollSeconds          int    `json:"poll_seconds,omitempty"`

	// The fields below are the state of the run. A caller leaves them empty.
	RunID          string                    `json:"run_id,omitempty"` // the first run, which names the envelope
	State          string                    `json:"state,omitempty"`
	Funded         bool                      `json:"funded,omitempty"` // the envelope is open
	StopGeneration int                       `json:"stop_generation,omitempty"`
	Revision       int                       `json:"revision,omitempty"`
	TurnSequence   int                       `json:"turn_sequence,omitempty"`
	RequestSeq     int                       `json:"request_seq,omitempty"`
	LastSteerKey   string                    `json:"last_steer_key,omitempty"`
	LastDecideKey  string                    `json:"last_decide_key,omitempty"`
	LastGrantKey   string                    `json:"last_grant_key,omitempty"`
	Notes          string                    `json:"notes,omitempty"`      // for the next turn
	Coordinate     bool                      `json:"coordinate,omitempty"` // the next step of Execute is a turn
	Answered       bool                      `json:"answered,omitempty"`   // AwaitChoice has its answer
	WaitReason     string                    `json:"wait_reason,omitempty"`
	Escalation     *FeatureEscalation        `json:"escalation,omitempty"`
	AskedHuman     bool                      `json:"asked_human,omitempty"` // AwaitChoice question was handed to a person
	Marks          author.FeatureChoiceMarks `json:"marks,omitzero"`
	Turns          int                       `json:"turns,omitempty"`
	TurnFailures   int                       `json:"turn_failures,omitempty"`
	VerifyRounds   int                       `json:"verify_rounds,omitempty"`
	Reworks        int                       `json:"reworks,omitempty"`        // all acceptance checks that found missing work
	BaselineUnits  uint64                    `json:"baseline_units,omitempty"` // what older runs of the feature spent
	Children       []FeatureChildState       `json:"children,omitempty"`
	Resident       *ResidentActor            `json:"resident,omitempty"` // the orchestrator, parked between turns
}

// FeatureChildState is what the feature knows about the runs of a sub-issue.
type FeatureChildState struct {
	IssueKey    string `json:"issue_key"`
	IssueID     int64  `json:"issue_id"`
	Status      string `json:"status"`
	Attempts    int    `json:"attempts,omitempty"`
	BudgetRunID string `json:"budget_run_id,omitempty"`
	PRNumber    int    `json:"pr_number,omitempty"`
	Reason      string `json:"reason,omitempty"`
	Ended       bool   `json:"ended,omitempty"`     // the run reported its end
	Ask         bool   `json:"ask,omitempty"`       // the run asked for budget
	Attention   bool   `json:"attention,omitempty"` // the orchestrator did not see this yet
	Canceled    bool   `json:"canceled,omitempty"`  // the orchestrator stopped the run, and Reason says why
}

// FeatureStopSignal requests a monotonic operator stop of a feature.
type FeatureStopSignal struct {
	StopGeneration int    `json:"stop_generation"`
	RequestedBy    string `json:"requested_by"`
	Reason         string `json:"reason"`
}

// FeatureChildEvent reports on the run of a sub-issue. BudgetRunID names the
// run, so that a late event of an older run has no effect.
type FeatureChildEvent struct {
	IssueKey    string `json:"issue_key"`
	BudgetRunID string `json:"budget_run_id,omitempty"`
	Kind        string `json:"kind"`
	Status      string `json:"status,omitempty"`
	PRNumber    int    `json:"pr_number,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// FeatureBudgetGrant reports that the factory orchestrator added units to the
// envelope of the feature, or to the child that it asked for. With Marks it is
// no answer: a person has the question now, and the feature waits for them.
type FeatureBudgetGrant struct {
	RequestKey  string                     `json:"request_key"`
	AmountUnits uint64                     `json:"amount_units"`
	Reason      string                     `json:"reason,omitempty"`
	Marks       *author.FeatureChoiceMarks `json:"marks,omitempty"`
}

// FeatureEscalation asks the factory orchestrator for budget. IssueKey is the
// sub-issue that needs it.
type FeatureEscalation struct {
	RequestKey  string `json:"request_key"`
	WorkflowID  string `json:"workflow_id"`
	FeatureKey  string `json:"feature_key"`
	Kind        string `json:"kind"`
	IssueKey    string `json:"issue_key,omitempty"`
	AmountUnits uint64 `json:"amount_units,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// FeatureSteerUpdate carries an authenticated operator instruction (/steer).
type FeatureSteerUpdate struct {
	Operator         string `json:"operator"`
	ExpectedRevision int    `json:"expected_revision"`
	IdempotencyKey   string `json:"idempotency_key"`
	Action           string `json:"action,omitempty"` // "stop", or empty
	Instructions     string `json:"instructions,omitempty"`
}

// FeatureDecideUpdate carries an authenticated operator decision (/decide).
type FeatureDecideUpdate struct {
	Operator         string `json:"operator"`
	ExpectedRevision int    `json:"expected_revision"`
	IdempotencyKey   string `json:"idempotency_key"`
	Decision         string `json:"decision"` // "stop" and "cancel" stop the feature
	Choice           string `json:"choice,omitempty"`
	Comment          string `json:"comment,omitempty"`
}

// FeatureUpdateAck acknowledges an accepted operator update.
type FeatureUpdateAck struct {
	Accepted       bool   `json:"accepted"`
	IdempotencyKey string `json:"idempotency_key"`
	Revision       int    `json:"revision"`
	Replayed       bool   `json:"replayed,omitempty"`
}

// FeatureStatus answers the feature-status query.
type FeatureStatus struct {
	IssueKey       string             `json:"issue_key"`
	State          string             `json:"state"`
	StopGeneration int                `json:"stop_generation"`
	Revision       int                `json:"revision"`
	TurnSequence   int                `json:"turn_sequence"`
	Answered       bool               `json:"answered,omitempty"`
	WaitReason     string             `json:"wait_reason,omitempty"`
	Escalation     *FeatureEscalation `json:"escalation,omitempty"`
	// AskedHuman reports that a person has the current AwaitChoice question
	// (including a budget escalation handed to a person with Marks set).
	AskedHuman bool                `json:"asked_human,omitempty"`
	Children   []FeatureChildState `json:"children,omitempty"`
	// TurnSince is the start of the orchestrator turn that runs now.
	TurnSince time.Time `json:"turn_since,omitzero"`
}

// WaitingForHuman reports a feature that only a person can answer and that has
// no accepted answer yet. Budget escalations (including ones handed to a person)
// keep Escalation set and stay active here.
func (s FeatureStatus) WaitingForHuman() bool {
	return s.State == FeatureAwaitChoice && !s.Answered && s.Escalation == nil
}

// WaitingForHumanAnswer reports any AwaitChoice wait that only a person can
// resolve, including budget escalations already handed to a person.
func (s FeatureStatus) WaitingForHumanAnswer() bool {
	return s.WaitingForHuman() || (s.State == FeatureAwaitChoice && !s.Answered && s.AskedHuman)
}

// ActiveChildren counts the sub-issues that have an open run.
func (s FeatureStatus) ActiveChildren() int {
	n := 0
	for _, c := range s.Children {
		if (c.Status == childRunning || c.Status == childOther) && !c.Ended {
			n++
		}
	}
	return n
}

// FeatureResult is the compact terminal receipt of FeatureWorkflow.
type FeatureResult struct {
	IssueKey       string `json:"issue_key"`
	State          string `json:"state"`
	StopGeneration int    `json:"stop_generation"`
	Revision       int    `json:"revision"`
	TurnSequence   int    `json:"turn_sequence"`
	ChildrenDone   int    `json:"children_done"`
	Reason         string `json:"reason,omitempty"`
}

// FeatureWorkflow delivers one feature through its sub-issues (RFC 3 section 5):
//
//	Plan -> AwaitChoice <-> Plan -> Execute -> Verify -> Done or Stopped
//
// The orchestrator actor only commits intents, and author-apply checks and
// applies them (VAL-2). This workflow keeps the order of the steps, the limits
// and the envelope: each end except ContinueAsNew deletes the orchestrator actor,
// stops the open sub-issues and returns the unspent units to the factory pool.
// Between two turns the actor stays parked.
func FeatureWorkflow(ctx workflow.Context, in FeatureInput) (res FeatureResult, retErr error) {
	f := &featureRun{ctx: ctx, state: in, workflowID: FeatureWorkflowID(in.Binding, in.Project, in.IssueKey)}
	f.defaults()
	if err := f.handlers(); err != nil {
		return FeatureResult{}, err
	}
	defer func() {
		if !workflow.IsContinueAsNewError(retErr) {
			releaseResidentActor(ctx, f.runner, &f.state.Resident, "completed")
			f.cleanup()
			f.settle(res, retErr)
		}
	}()
	f.outcome = startOutcome(ctx, author.OutcomeInput{
		Kind: author.OutcomeFeature, IssueKey: in.IssueKey, BudgetEnabled: in.BudgetEnabled, BaselineUnits: in.BaselineUnits,
	}, in.FactoryWorkflowID)
	if f.outcome != nil {
		f.state.BaselineUnits = f.outcome.BaselineUnits
	}
	return f.run()
}

type featureRun struct {
	ctx        workflow.Context
	state      FeatureInput
	workflowID string
	runner     *activities.RunnerActivities
	apply      *author.AuthorApplyActivities

	stopCh, childCh, grantCh workflow.ReceiveChannel

	activeUpdates int
	wake          bool // a handler changed the state
	stopped       bool
	stopBy        string
	stopReason    string
	turnSince     time.Time            // zero without an orchestrator turn
	outcome       *author.OutcomeInput // nil when nobody reads the outcome
}

func (f *featureRun) defaults() {
	s := &f.state
	info := workflow.GetInfo(f.ctx)
	f.workflowID = info.WorkflowExecution.ID
	if s.RunID == "" {
		s.RunID = info.WorkflowExecution.RunID
	}
	s.State = firstNonEmpty(s.State, FeaturePlan)
	s.Repository = firstNonEmpty(s.Repository, "jomcgi-org/homelab")
	s.BaseRef = firstNonEmpty(s.BaseRef, "main")
	if s.BudgetUnits == 0 {
		s.BudgetUnits = author.FeatureBudgetMicros
	}
	if s.ChildBudgetUnits == 0 {
		s.ChildBudgetUnits = author.WorkItemBudgetMicros
	}
	if s.MaxParallel <= 0 {
		// A third start changes the order of activities in an older history.
		s.MaxParallel = 2
		if workflow.GetVersion(f.ctx, "feature-parallelism", workflow.DefaultVersion, 1) >= 1 {
			s.MaxParallel = defaultFeatureMaxParallel
		}
	}
	if s.MaxTurnSeconds <= 0 {
		s.MaxTurnSeconds = defaultFeatureTurnSeconds
	}
	f.stopCh = workflow.GetSignalChannel(f.ctx, SignalFeatureStop)
	f.childCh = workflow.GetSignalChannel(f.ctx, SignalFeatureChildEvent)
	f.grantCh = workflow.GetSignalChannel(f.ctx, SignalFeatureBudgetGranted)
}

// --- Signals, updates and the query. ----------------------------------------

func (f *featureRun) handlers() error {
	if err := workflow.SetQueryHandler(f.ctx, QueryFeatureStatus, func() (FeatureStatus, error) {
		s := f.state
		return FeatureStatus{
			IssueKey: s.IssueKey, State: s.State, StopGeneration: s.StopGeneration, Revision: s.Revision, TurnSequence: s.TurnSequence,
			Answered: s.Answered, WaitReason: s.WaitReason, Escalation: s.Escalation, AskedHuman: s.AskedHuman || s.Marks != (author.FeatureChoiceMarks{}), Children: s.Children,
			TurnSince: f.turnSince,
		}, nil
	}); err != nil {
		return err
	}
	validate := func(operator, key, lastKey string, expected int, needsDecision bool, decision string) error {
		if key != "" && key == lastKey {
			expected = f.state.Revision
		}
		return author.ValidateOperatorUpdate(author.OperatorUpdateValidationInput{
			Operator: operator, AllowedOperators: f.state.AllowedOperators, IdempotencyKey: key,
			ExpectedRevision: expected, CurrentRevision: f.state.Revision,
			RequireDecision: needsDecision, Decision: decision,
		})
	}
	if err := workflow.SetUpdateHandlerWithOptions(f.ctx, UpdateFeatureSteer,
		func(_ workflow.Context, req FeatureSteerUpdate) (FeatureUpdateAck, error) {
			stop := strings.EqualFold(strings.TrimSpace(req.Action), "stop")
			return f.accept(req.Operator, req.IdempotencyKey, &f.state.LastSteerKey, stop, req.Instructions), nil
		},
		workflow.UpdateHandlerOptions{Validator: func(_ workflow.Context, req FeatureSteerUpdate) error {
			if !strings.EqualFold(strings.TrimSpace(req.Action), "stop") && strings.TrimSpace(req.Instructions) == "" {
				return errors.New("instructions are required")
			}
			return validate(req.Operator, req.IdempotencyKey, f.state.LastSteerKey, req.ExpectedRevision, false, "")
		}},
	); err != nil {
		return err
	}
	return workflow.SetUpdateHandlerWithOptions(f.ctx, UpdateFeatureDecide,
		func(_ workflow.Context, req FeatureDecideUpdate) (FeatureUpdateAck, error) {
			decision := strings.TrimSpace(req.Decision)
			stop := strings.EqualFold(decision, "stop") || strings.EqualFold(decision, "cancel")
			text := "Decision: " + decision
			if req.Choice != "" {
				text += "\nChoice: " + req.Choice
			}
			if req.Comment != "" {
				text += "\nComment: " + req.Comment
			}
			return f.accept(req.Operator, req.IdempotencyKey, &f.state.LastDecideKey, stop, text), nil
		},
		workflow.UpdateHandlerOptions{Validator: func(_ workflow.Context, req FeatureDecideUpdate) error {
			return validate(req.Operator, req.IdempotencyKey, f.state.LastDecideKey, req.ExpectedRevision, true, req.Decision)
		}},
	)
}

// accept takes a valid operator update. It does not block, so ContinueAsNew
// needs no other care for it.
func (f *featureRun) accept(operator, key string, lastKey *string, stop bool, text string) FeatureUpdateAck {
	f.activeUpdates++
	defer func() { f.activeUpdates-- }()
	if key == *lastKey {
		return FeatureUpdateAck{Accepted: true, IdempotencyKey: key, Revision: f.state.Revision, Replayed: true}
	}
	f.state.Revision++
	*lastKey = key
	if stop {
		f.stop(operator, firstNonEmpty(text, "operator stop"))
	} else {
		f.note("The operator says:\n" + text)
		f.state.Coordinate = true
		f.answer()
	}
	f.wake = true
	return FeatureUpdateAck{Accepted: true, IdempotencyKey: key, Revision: f.state.Revision}
}

func (f *featureRun) stop(by, reason string) {
	if !f.stopped {
		f.state.StopGeneration++
	}
	f.stopped, f.stopBy, f.stopReason = true, by, author.CutText(reason, 500)
}

func (f *featureRun) answer() {
	if f.state.State == FeatureAwaitChoice {
		f.state.Answered = true
	}
}

// note adds text for the next turn, and keeps the newest text.
func (f *featureRun) note(text string) {
	notes := strings.TrimSpace(f.state.Notes + "\n\n" + strings.TrimSpace(text))
	if over := len(notes) - maxFeatureNotes; over > 0 {
		notes = strings.ToValidUTF8(notes[over:], "")
	}
	f.state.Notes = notes
}

func (f *featureRun) child(key string) *FeatureChildState {
	for i := range f.state.Children {
		if f.state.Children[i].IssueKey == key {
			return &f.state.Children[i]
		}
	}
	return nil
}

// drain applies each signal that arrived.
func (f *featureRun) drain() {
	for {
		var sig FeatureStopSignal
		if !f.stopCh.ReceiveAsync(&sig) {
			break
		}
		f.stop(sig.RequestedBy, firstNonEmpty(sig.Reason, "stop signal"))
		f.state.StopGeneration = max(f.state.StopGeneration, sig.StopGeneration)
	}
	for {
		var ev FeatureChildEvent
		if !f.childCh.ReceiveAsync(&ev) {
			break
		}
		c := f.child(ev.IssueKey)
		if c == nil || c.Status != childRunning || ev.BudgetRunID != c.BudgetRunID {
			continue
		}
		if ev.PRNumber > 0 {
			c.PRNumber = ev.PRNumber
		}
		if !c.Canceled {
			c.Reason = author.CutText(strings.TrimSpace(ev.Status+" "+ev.Reason), maxFeatureNote)
		}
		if ev.Kind == FeatureChildBudget {
			c.Ask, c.Attention = true, true
		} else {
			c.Ended = true
		}
		f.wake = true
	}
	for {
		var grant FeatureBudgetGrant
		if !f.grantCh.ReceiveAsync(&grant) {
			break
		}
		if grant.RequestKey == "" || grant.RequestKey == f.state.LastGrantKey {
			continue
		}
		if grant.Marks != nil {
			if f.state.Escalation != nil && f.state.Escalation.RequestKey == grant.RequestKey {
				f.state.Marks, f.state.AskedHuman, f.state.WaitReason = *grant.Marks, true, "a person decides on more budget: "+author.CutText(grant.Reason, 300)
			}
			continue
		}
		f.state.LastGrantKey = grant.RequestKey
		f.note(fmt.Sprintf("The factory orchestrator granted %d units. %s", grant.AmountUnits, author.CutText(grant.Reason, 300)))
		if f.state.Escalation != nil {
			f.state.Coordinate = f.state.Coordinate || f.state.Escalation.Kind == EscalateChildCap
			// The grant opened the envelope if the pool could not do it before.
			f.state.Funded = f.state.Funded || grant.AmountUnits > 0
			f.answer()
		}
		f.wake = true
	}
}

func (f *featureRun) signalled() bool {
	return f.wake || f.stopped || f.stopCh.Len() > 0 || f.childCh.Len() > 0 || f.grantCh.Len() > 0
}

// wait returns after d, or when a signal or an update arrives.
func (f *featureRun) wait(d time.Duration) error {
	ctx, cancel := workflow.WithCancel(f.ctx)
	_, err := workflow.AwaitWithTimeout(ctx, d, f.signalled)
	cancel() // the SDK leaves the timer open after an early wake
	f.wake = false
	f.drain()
	return err
}

// --- Activities. -------------------------------------------------------------

var featureApplyOptions = workflow.ActivityOptions{
	TaskQueue:           AuthorApplyTaskQueue,
	StartToCloseTimeout: 3 * time.Minute,
	RetryPolicy: &temporal.RetryPolicy{
		InitialInterval:    2 * time.Second,
		BackoffCoefficient: 2.0,
		MaximumInterval:    30 * time.Second,
		MaximumAttempts:    3,
	},
}

var errFeatureStopped = errors.New("an operator stopped the run")

func (f *featureRun) do(act, in, out any) error {
	return applyThroughOutage(f.ctx, act, in, out, f.wait, func() bool { return f.stopped })
}

// applyThroughOutage runs an author-apply activity until it succeeds, for as
// long as an outage can last. A refusal returns at once, and a stop ends the
// wait. wait returns early when a signal or an update arrives.
func applyThroughOutage(ctx workflow.Context, act, in, out any, wait func(time.Duration) error, stopped func() bool) error {
	options := workflow.WithActivityOptions(ctx, featureApplyOptions)
	start := workflow.Now(ctx)
	for pause := 30 * time.Second; ; pause = min(2*pause, 5*time.Minute) {
		err := workflow.ExecuteActivity(options, act, in).Get(ctx, out)
		var app *temporal.ApplicationError
		if err == nil || ctx.Err() != nil || (errors.As(err, &app) && app.NonRetryable()) ||
			workflow.Now(ctx).Sub(start) > workItemOutageWindow {
			return err
		}
		for until := workflow.Now(ctx).Add(pause); workflow.Now(ctx).Before(until); {
			if err := wait(until.Sub(workflow.Now(ctx))); err != nil {
				return err
			}
			if stopped() {
				return errFeatureStopped
			}
		}
	}
}

func (f *featureRun) budget() author.FeatureBudgetInput {
	return author.FeatureBudgetInput{FeatureKey: f.state.IssueKey, RunID: f.state.RunID, AmountUnits: f.state.BudgetUnits}
}

func (f *featureRun) childBudget(c *FeatureChildState) author.WorkItemBudget {
	return author.WorkItemBudget{IssueKey: c.IssueKey, RunID: c.BudgetRunID, FeatureKey: f.state.IssueKey}
}

// --- The state machine. ------------------------------------------------------

func (f *featureRun) run() (FeatureResult, error) {
	s := &f.state
	f.drain()
	for {
		f.drain()
		if f.stopped {
			return f.end(errFeatureStopped)
		}
		if ShouldContinueAsNew(f.ctx) {
			if err := DrainHandlersAndSignals(f.ctx, &f.activeUpdates); err != nil {
				return f.end(err)
			}
			f.drain()
			if f.stopped {
				return f.end(errFeatureStopped)
			}
			return FeatureResult{}, workflow.NewContinueAsNewError(f.ctx, FeatureWorkflow, f.state)
		}
		var err error
		switch s.State {
		case FeatureAwaitChoice:
			err = f.awaitChoice()
		case FeatureDone:
			return f.end(nil)
		default:
			err = f.step()
		}
		if err != nil {
			return f.end(err)
		}
	}
}

func (f *featureRun) end(err error) (FeatureResult, error) {
	s := &f.state
	res := FeatureResult{IssueKey: s.IssueKey, Reason: f.stopReason}
	if f.stopped {
		s.State, err = FeatureStopped, nil
	}
	for _, c := range s.Children {
		if c.Status == childDone {
			res.ChildrenDone++
		}
	}
	res.State, res.StopGeneration, res.Revision, res.TurnSequence = s.State, s.StopGeneration, s.Revision, s.TurnSequence
	return res, err
}

// awaitChoice waits for an operator or for a grant. Open sub-issues go on, and
// no new one starts.
func (f *featureRun) awaitChoice() error {
	s := &f.state
	if !s.Answered {
		if err := f.wait(featureChoicePoll); err != nil || f.stopped || s.Answered {
			return err
		}
		_, _, err := f.inspect()
		return err
	}
	if s.Marks != (author.FeatureChoiceMarks{}) {
		if err := f.do(f.apply.ResolveFeatureChoice, author.ResolveFeatureChoiceInput{
			Project: s.Project, FeatureKey: s.IssueKey, FeatureIssueID: s.IssueID, Marks: s.Marks,
		}, nil); err != nil {
			return err
		}
	}
	s.Marks, s.AskedHuman, s.Answered, s.WaitReason, s.Escalation = author.FeatureChoiceMarks{}, false, false, "", nil
	s.Turns, s.TurnFailures, s.VerifyRounds = 0, 0, 0
	s.State = FeaturePlan
	for i := range s.Children {
		if c := &s.Children[i]; c.Status == childEnded || c.Ask {
			c.Attention = true
			c.Attempts = min(c.Attempts, defaultFeatureChildAttempts-1)
		}
	}
	return nil
}

// step is one step of Plan, Execute or Verify. The tracker decides between Plan
// and Execute: a feature that has sub-issues adopts them.
func (f *featureRun) step() error {
	s := &f.state
	if s.BudgetEnabled && !s.Funded {
		if err := f.do(f.apply.AllocateFeatureBudget, f.budget(), nil); err != nil {
			if kind, text := author.Refusal(err); kind == author.RefusedBudgetEmpty {
				return f.escalate(EscalateFeatureBudget, "", s.BudgetUnits, "The factory pool cannot fund the feature: "+text)
			}
			return err
		}
		s.Funded = true
	}
	children, ok, err := f.inspect()
	if err != nil || !ok || f.stopped {
		return err
	}
	required, done, active, attention := 0, 0, 0, false
	for _, c := range children {
		if c.Required() {
			required++
			if c.Done() {
				done++
			}
		}
	}
	for _, c := range s.Children {
		if c.Status == childRunning || c.Status == childOther {
			active++
		}
		attention = attention || c.Attention
	}
	switch {
	case required == 0 && active == 0:
		s.State = FeaturePlan
		return f.turn(author.PurposePlan, children)
	case required == done && active == 0:
		s.State = FeatureVerify
		return f.turn(author.PurposeVerify, children)
	}
	s.State = FeatureExecute
	if attention || s.Coordinate {
		return f.turn(author.PurposeCoordinate, children)
	}
	started, waits, err := f.dispatch(children, active)
	if err != nil || s.State != FeatureExecute || f.stopped {
		return err
	}
	if active+started == 0 && !waits {
		return f.ask(nil, "No sub-issue of the feature can go on. "+f.stuck(children))
	}
	poll := defaultFeaturePoll
	if s.PollSeconds > 0 {
		poll = time.Duration(s.PollSeconds) * time.Second
	}
	return f.wait(poll)
}

// stuck names the open sub-issues for the question to a person.
func (f *featureRun) stuck(children []author.FeatureChild) string {
	var out []string
	for _, c := range children {
		if !c.Required() || c.Done() {
			continue
		}
		why := "not started"
		if st := f.child(c.IssueKey); st != nil && st.Status == childEnded {
			why = "its run ended: " + firstNonEmpty(st.Reason, "no reason")
		} else if len(c.BlockedBy) > 0 {
			why = "waits for " + strings.Join(c.BlockedBy, ", ")
		}
		out = append(out, c.IssueKey+" ("+why+")")
	}
	return author.CutText(strings.Join(out, "; "), 1000)
}

// inspect reads the sub-issues and settles the runs that ended. It reports
// false when the feature now waits for a person.
func (f *featureRun) inspect() ([]author.FeatureChild, bool, error) {
	s := &f.state
	in := author.InspectFeatureInput{Binding: s.Binding, Project: s.Project, FeatureKey: s.IssueKey, FeatureIssueID: s.IssueID}
	for _, c := range s.Children {
		if c.Status == childOther || (c.Status == childRunning && !c.Ended) {
			in.Watch = append(in.Watch, c.IssueKey)
		}
	}
	var snap author.FeatureSnapshot
	if err := f.do(f.apply.InspectFeature, in, &snap); err != nil {
		if kind, text := author.Refusal(err); kind != "" {
			if s.State == FeatureAwaitChoice {
				return nil, false, nil
			}
			return nil, false, f.ask(nil, "The factory cannot read the sub-issues: "+text)
		}
		return nil, false, err
	}
	if snap.Closed {
		f.stop("tracker", "a person closed the feature issue")
		return nil, false, nil
	}
	for i := range s.Children {
		c := &s.Children[i]
		if c.Status == childDone {
			continue
		}
		at := slices.IndexFunc(snap.Children, func(x author.FeatureChild) bool { return x.IssueKey == c.IssueKey })
		dropped := at < 0 || !snap.Children[at].Required()
		open := at >= 0 && snap.Children[at].Running && !c.Ended
		if c.Status == childRunning && dropped && !c.Ended {
			// A person took the sub-issue out of the feature.
			if err := f.do(f.apply.StopFeatureWorkItem, f.stopInput(c, "a person took the sub-issue out of the feature"), &open); err != nil {
				return nil, false, err
			}
		}
		if open {
			continue
		}
		if c.Status == childRunning && s.BudgetEnabled {
			// The run returns its units itself. This also covers a run that
			// Temporal ended, and the request ID makes the second one a replay.
			if err := f.do(f.apply.ReclaimWorkItemBudget, f.childBudget(c), nil); err != nil {
				return nil, false, err
			}
		}
		switch {
		case dropped:
			c.Status, c.Attention, c.Ask = childDone, false, false
		case snap.Children[at].Done():
			c.Status, c.Attention, c.Ask = childDone, false, false
		case c.Status == childRunning || c.Status == childOther:
			c.Status, c.Attention, c.Ask = childEnded, true, false
			c.Reason = firstNonEmpty(c.Reason, "the run ended and the sub-issue is not Done")
		}
	}
	// A sub-issue that a person opened again starts from new.
	s.Children = slices.DeleteFunc(s.Children, func(c FeatureChildState) bool {
		at := slices.IndexFunc(snap.Children, func(x author.FeatureChild) bool { return x.IssueKey == c.IssueKey })
		return c.Status == childDone && (at < 0 || !snap.Children[at].Done())
	})
	for _, x := range snap.Children {
		if x.Done() && f.child(x.IssueKey) == nil {
			s.Children = append(s.Children, FeatureChildState{IssueKey: x.IssueKey, IssueID: x.IssueID, Status: childDone})
		}
	}
	return snap.Children, true, nil
}

func (f *featureRun) stopInput(c *FeatureChildState, reason string) author.StopFeatureWorkItemInput {
	return author.StopFeatureWorkItemInput{
		Binding: f.state.Binding, Project: f.state.Project, IssueKey: c.IssueKey, RequestedBy: firstNonEmpty(f.stopBy, "feature"), Reason: reason,
	}
}

// dispatch starts the sub-issues that can run now. waits reports that a person
// or an issue outside the feature must act first.
func (f *featureRun) dispatch(children []author.FeatureChild, active int) (started int, waits bool, err error) {
	s := &f.state
	var busy []string
	for _, c := range children {
		if st := f.child(c.IssueKey); st != nil && (st.Status == childRunning || st.Status == childOther) {
			busy = append(busy, c.Areas...)
		}
	}
	for _, c := range children {
		st := f.child(c.IssueKey)
		if !c.Required() || c.Done() || (st != nil && st.Status != childRetry) {
			continue
		}
		if c.Hold != "" {
			waits = true
			continue
		}
		if len(c.BlockedBy) > 0 {
			waits = waits || slices.ContainsFunc(c.BlockedBy, func(key string) bool {
				return !slices.ContainsFunc(children, func(x author.FeatureChild) bool { return x.IssueKey == key })
			})
			continue
		}
		if active+started >= s.MaxParallel || author.AreasOverlap(c.Areas, busy) {
			continue
		}
		ok, err := f.start(c, active+started)
		if err != nil || s.State != FeatureExecute || f.stopped {
			return started, waits, err
		}
		if !ok {
			waits = true // the issue changed after the read, so read it again
			continue
		}
		busy = append(busy, c.Areas...)
		started++
	}
	return started, waits, nil
}

// start funds and starts one sub-issue. It records the run first, so that a
// lost reply does not lose the run.
func (f *featureRun) start(c author.FeatureChild, active int) (bool, error) {
	s := &f.state
	st := f.child(c.IssueKey)
	if st == nil {
		s.Children = append(s.Children, FeatureChildState{IssueKey: c.IssueKey, IssueID: c.IssueID})
		st = f.child(c.IssueKey)
	}
	before := *st
	s.RequestSeq++
	*st = FeatureChildState{
		IssueKey: c.IssueKey, IssueID: c.IssueID, Status: childRunning, Attempts: before.Attempts + 1,
		BudgetRunID: fmt.Sprintf("%s-%s-%d", s.RunID, c.IssueKey, s.RequestSeq),
	}
	undo := func() {
		if *st = before; before.Status == "" {
			s.Children = slices.DeleteFunc(s.Children, func(x FeatureChildState) bool { return x.IssueKey == c.IssueKey })
		}
	}
	in := author.StartFeatureWorkItemInput{
		Binding: s.Binding, Project: s.Project, FeatureKey: s.IssueKey, FeatureIssueID: s.IssueID, FeatureWorkflowID: f.workflowID,
		FactoryWorkflowID: s.FactoryWorkflowID, IssueKey: c.IssueKey, IssueID: c.IssueID, Repository: s.Repository, BaseRef: s.BaseRef, AllowedOperators: s.AllowedOperators,
		BudgetEnabled: s.BudgetEnabled, BudgetRunID: st.BudgetRunID, InitialUnits: s.ChildBudgetUnits,
	}
	if s.BudgetEnabled {
		var balance author.BudgetBalance
		if err := f.do(f.apply.GetWorkItemBudgetBalance, f.childBudget(st), &balance); err != nil {
			undo()
			return false, err
		}
		// An older run spent a part of the most that the sub-issue can get.
		limit := 2 * s.ChildBudgetUnits
		if balance.FundedUnits >= limit && balance.AvailableUnits == 0 {
			undo()
			return false, f.escalate(EscalateChildCap, c.IssueKey, s.ChildBudgetUnits, c.IssueKey+" spent twice its initial budget")
		}
		// Above the limit, a grant of the factory orchestrator pays for the run.
		in.FundedUnits = balance.FundedUnits
		if balance.FundedUnits < limit {
			in.AmountUnits = min(s.ChildBudgetUnits, limit-balance.FundedUnits)
		}
	}
	var res author.StartFeatureWorkItemResult
	err := f.do(f.apply.StartFeatureWorkItem, in, &res)
	switch kind, text := author.Refusal(err); {
	case kind == author.RefusedBudgetEmpty:
		undo()
		if active > 0 {
			return false, nil // an open sub-issue returns its unspent units
		}
		return false, f.escalate(EscalateFeatureBudget, c.IssueKey, in.AmountUnits, text)
	case kind == author.RefusedBudgetCap:
		undo()
		return false, f.escalate(EscalateChildCap, c.IssueKey, in.AmountUnits, text)
	case kind != "":
		// The issue changed after the read. An attempt with a lost reply can have
		// started the run, so the next inspect settles it.
		st.Reason = author.CutText(text, maxFeatureNote)
		return true, nil
	case err != nil:
		return false, err // cleanup stops the run if it started
	}
	if !res.Started {
		st.Status, st.BudgetRunID = childOther, ""
	}
	return true, nil
}

// --- Orchestrator turns. -----------------------------------------------------

// turn runs one bounded turn and applies its intents. A turn that fails gives
// its reason to the next one, and at the limit a person decides.
func (f *featureRun) turn(purpose string, children []author.FeatureChild) error {
	s := &f.state
	if s.Turns >= maxFeatureTurns {
		return f.ask(nil, fmt.Sprintf("The orchestrator used %d turns and the feature is still open. %s", s.Turns, f.stuck(children)))
	}
	revision, notes := s.Revision, s.Notes
	coordinate := s.Coordinate
	s.Coordinate = false
	s.Turns++
	s.TurnSequence++
	ref := author.OrchestratorTurnRef{
		TurnID: FeatureTurnID(s.Project, s.IssueKey, s.RunID, s.TurnSequence), FeatureKey: s.IssueKey, Purpose: purpose,
	}
	if s.BudgetEnabled {
		// broker-meter reads the envelope from the turn ID of the grant.
		ref.TurnID += ".feature." + s.IssueKey
	}
	var intents author.ReadOrchestratorIntentsResult
	if s.TurnFailures > 1 {
		// The session of the actor can be the cause, so the last try gets a new one.
		releaseResidentActor(f.ctx, f.runner, &s.Resident, "failed")
	}
	commit, err := f.runTurn(ref)
	if err == nil {
		ref.TurnID, ref.Request, ref.ManifestSHA256 = commit.TurnID, commit.Request, commit.ManifestSHA256
		err = f.do(f.apply.ReadOrchestratorIntents, ref, &intents)
	}
	if f.stopped || f.ctx.Err() != nil {
		return f.ctx.Err()
	}
	if err == nil && s.Revision != revision {
		// The operator steered the turn after its start. Run it again with that.
		s.Coordinate = s.Coordinate || coordinate
		return nil
	}
	if err == nil {
		s.Notes = strings.TrimSpace(strings.TrimPrefix(s.Notes, notes))
		err = f.applyIntents(ref, intents.Intents)
	}
	if err == nil {
		s.TurnFailures = 0
		return nil
	}
	if f.stopped || f.ctx.Err() != nil {
		return err
	}
	kind, text := author.Refusal(err)
	s.TurnFailures++
	s.Coordinate = s.Coordinate || purpose == author.PurposeCoordinate
	if s.TurnFailures >= maxFeatureTurnFailures {
		return f.ask(nil, fmt.Sprintf("%d turns of the orchestrator failed. The last reason: %s", s.TurnFailures, firstNonEmpty(text, author.CutText(err.Error(), 500))))
	}
	if kind != "" {
		f.note("The factory did not take your last result: " + text)
		return nil
	}
	workflow.GetLogger(f.ctx).Warn("orchestrator turn failed", "turn", ref.TurnID, "error", err)
	return f.wait(workItemRoundBackoff)
}

// FeatureTurnID derives the turn ID of an orchestrator turn. A metered turn also
// has the envelope of the feature behind it.
func FeatureTurnID(project, issueKey, runID string, turnSeq int) string {
	return fmt.Sprintf("feature-%s-%s-%s-t%d", project, issueKey, shortRunToken(runID), turnSeq)
}

// orchestratorCLI selects the model for the turn and its broker grant.
func orchestratorCLI(cli, model string) (string, string) {
	cli = firstNonEmpty(cli, "claude")
	switch cli {
	case "claude":
		model = firstNonEmpty(model, "claude-opus-5-6")
	case "codex":
		model = firstNonEmpty(model, "gpt-6.3-astra")
	}
	return cli, model
}

// runTurn runs the actor of one turn against a stop.
func (f *featureRun) runTurn(ref author.OrchestratorTurnRef) (residentTurn, error) {
	s := &f.state
	f.turnSince = workflow.Now(f.ctx)
	defer func() { f.turnSince = time.Time{} }()
	in := author.StageOrchestratorInputsInput{
		Purpose: ref.Purpose, Project: s.Project, FeatureKey: s.IssueKey, FeatureIssueID: s.IssueID,
		Repository: s.Repository, BaseRef: s.BaseRef, Notes: s.Notes, ChildInitialUnits: s.ChildBudgetUnits,
	}
	for _, c := range s.Children {
		status := c.Status
		if c.Ask {
			status += ", asks for more budget"
		}
		in.Children = append(in.Children, author.FeatureChildNote{IssueKey: c.IssueKey, Status: status, PRNumber: c.PRNumber, Reason: c.Reason})
	}
	if s.BudgetEnabled {
		var balance author.BudgetBalance
		if err := f.do(f.apply.GetFeatureBudgetBalance, s.IssueKey, &balance); err != nil {
			return residentTurn{}, err
		}
		in.Balance = &balance
	}

	cli, model := orchestratorCLI(s.OrchestratorCLI, s.OrchestratorModel)
	pool := firstNonEmpty(s.OrchestratorPool, "orchestrator-v2")
	return orchestratorTurn(f.ctx, f.runner, &s.Resident, activities.ReserveGrantInput{
		TurnID:         ref.TurnID,
		WorkflowID:     f.workflowID,
		TurnSeq:        s.TurnSequence,
		Generation:     s.TurnSequence,
		Atespace:       firstNonEmpty(s.OrchestratorAtespace, defaultFeatureAtespace),
		ActorTemplate:  firstNonEmpty(s.OrchestratorTemplate, "orchestrator-v2-r5"),
		Pool:           pool,
		PoolName:       pool,
		Role:           author.OrchestratorRole,
		ModelAllowlist: modelAllowlist(model),
		Assignment: &activities.TurnAssignment{
			CLI:                cli,
			Model:              model,
			MaxLifetimeSeconds: s.MaxTurnSeconds,
			Interactive:        true,
		},
	}, func(ctx workflow.Context, turnID string, request int) error {
		in.TurnID, in.Request = turnID, request
		return workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, featureApplyOptions), f.apply.StageOrchestratorInputs, in).Get(ctx, nil)
	}, stopWatch{
		stopped: func() bool { return f.stopped },
		pending: func() bool { return f.stopCh.Len() > 0 },
		drain:   f.drain,
	})
}

// stopWatch tells a turn about a stop of its workflow.
type stopWatch struct {
	stopped func() bool
	pending func() bool // a stop signal waits for drain
	drain   func()
}

// stoppable runs an actor turn, and cancels it when its workflow stops. It
// returns after the turn, with its own cleanup, ended.
func stoppable(
	parent workflow.Context,
	watch stopWatch,
	turn func(workflow.Context) (activities.AwaitTurnCommitResult, error),
) (res activities.AwaitTurnCommitResult, err error) {
	ctx, cancel := workflow.WithCancel(parent)
	defer cancel()
	done := false
	workflow.Go(ctx, func(ctx workflow.Context) {
		defer func() { done = true }()
		res, err = turn(ctx)
	})
	for !done && !watch.stopped() {
		if err := workflow.Await(parent, func() bool { return done || watch.stopped() || watch.pending() }); err != nil {
			break // a cancel of the workflow also cancels the turn
		}
		watch.drain()
	}
	if !done {
		// The turn must end its actor before the workflow ends.
		cancel()
		clean, stopClean := workflow.NewDisconnectedContext(parent)
		defer stopClean()
		if err := workflow.Await(clean, func() bool { return done }); err != nil {
			return res, err
		}
	}
	return res, err
}

// applyIntents applies the intents of a turn in order. The first refusal ends
// the list, and the next turn gets it.
func (f *featureRun) applyIntents(ref author.OrchestratorTurnRef, intents []author.OrchestratorIntentSummary) error {
	s := &f.state
	// The orchestrator saw each sub-issue that needs attention.
	for i := range s.Children {
		s.Children[i].Attention = false
	}
	for _, in := range intents {
		c := f.child(in.IssueKey)
		switch in.Kind {
		case author.IntentSyncSubtasks:
			if ref.Purpose == author.PurposeVerify {
				s.VerifyRounds++
				s.Reworks++
				if s.VerifyRounds >= maxFeatureVerifyRounds {
					return f.ask(nil, fmt.Sprintf("The acceptance check found missing work %d times.", s.VerifyRounds))
				}
			}
			if err := f.do(f.apply.SyncFeatureSubtasks, author.SyncFeatureSubtasksInput{Turn: ref, Project: s.Project, FeatureIssueID: s.IssueID}, nil); err != nil {
				return err
			}
			s.State = FeatureExecute

		case author.IntentStartWorkItem:
			// dispatch starts the sub-issue when its blockers, its areas and the
			// limit on parallel runs allow it.
			if c == nil || c.Status != childEnded {
				continue
			}
			if c.Attempts >= defaultFeatureChildAttempts {
				return f.ask(nil, fmt.Sprintf("%s had %d runs without a merge. The last reason: %s", c.IssueKey, c.Attempts, c.Reason))
			}
			c.Status = childRetry

		case author.IntentTransferBudget:
			if err := f.topUp(c, in); err != nil || s.State == FeatureAwaitChoice {
				return err
			}

		case author.IntentCancelWorkItem:
			if err := f.cancelChild(c, in); err != nil {
				return err
			}

		case author.IntentRequestHumanChoice:
			return f.ask(&ref, in.Reason)

		case author.IntentCloseFeature:
			budgetRun := ""
			if s.BudgetEnabled {
				budgetRun = s.RunID
			}
			if err := f.do(f.apply.CloseFeature, author.CloseFeatureInput{
				Turn: ref, Project: s.Project, FeatureIssueID: s.IssueID, BudgetRunID: budgetRun,
			}, nil); err != nil {
				return err
			}
			s.State = FeatureDone
		}
	}
	return nil
}

// cancelChild stops the run of a sub-issue, or only its current turn (VAL-7).
// inspect settles a run that stopped, and returns its units to the feature.
func (f *featureRun) cancelChild(c *FeatureChildState, in author.OrchestratorIntentSummary) error {
	s := &f.state
	cancel := author.CancelChildInput{
		Binding: s.Binding, Project: s.Project, FeatureKey: s.IssueKey, FeatureIssueID: s.IssueID, IssueKey: in.IssueKey, Mode: in.Mode, Reason: in.Reason,
	}
	if c != nil {
		cancel.ChildIssueID = c.IssueID
	}
	if in.Mode == author.CancelAbortTurn {
		cancel.WorkflowID, cancel.Atespace = WorkItemWorkflowID(s.Binding, s.Project, in.IssueKey), defaultAuthorAtespace
		done, err := abortChildTurn(f.apply, f.do, cancel)
		if err == nil && !done {
			f.note(in.IssueKey + " had no turn to abort.")
		}
		return err
	}
	running := false
	if err := f.do(f.apply.StopChild, cancel, &running); err != nil {
		return err
	}
	if !running {
		f.note(in.IssueKey + " had no open run to stop.")
		return nil
	}
	if c != nil && !c.Ended {
		c.Canceled, c.Ask, c.Reason = true, false, author.CutText("you cancelled the run: "+in.Reason, maxFeatureNote)
	}
	return nil
}

// abortChildTurn ends the current turn of a child whose actor stays. The history
// has the turn before the abort, so a retry cannot abort the turn after it.
func abortChildTurn(apply *author.AuthorApplyActivities, do func(act, in, out any) error, in author.CancelChildInput) (bool, error) {
	if err := do(apply.FindChildTurn, in, &in.Turn); err != nil || in.Turn == nil {
		return false, err
	}
	done := false
	err := do(apply.AbortChildTurn, in, &done)
	return done, err
}

// topUp moves units from the feature to a sub-issue that runs. author-apply
// refuses more than twice the initial envelope, and then the factory
// orchestrator decides.
func (f *featureRun) topUp(c *FeatureChildState, in author.OrchestratorIntentSummary) error {
	s := &f.state
	if !s.BudgetEnabled || c == nil || c.Status != childRunning || c.Ended {
		f.note(fmt.Sprintf("%s has no open run with a budget, so it got no top-up.", in.IssueKey))
		return nil
	}
	var balance author.BudgetBalance
	if err := f.do(f.apply.GetWorkItemBudgetBalance, f.childBudget(c), &balance); err != nil {
		return err
	}
	s.RequestSeq++
	err := f.do(f.apply.TransferChildBudget, author.ChildBudgetTransferInput{
		FeatureKey: s.IssueKey, IssueKey: c.IssueKey, RequestKey: fmt.Sprintf("%s-%d", s.RunID, s.RequestSeq),
		InitialAmountUnits: s.ChildBudgetUnits, FundedUnits: balance.FundedUnits, AmountUnits: in.AmountUnits, Reason: in.Reason,
	}, nil)
	switch kind, text := author.Refusal(err); kind {
	case author.RefusedBudgetCap:
		return f.escalate(EscalateChildCap, c.IssueKey, in.AmountUnits, text)
	case author.RefusedBudgetEmpty:
		return f.escalate(EscalateFeatureBudget, c.IssueKey, in.AmountUnits, text)
	}
	if err == nil {
		c.Ask = false
	}
	return err
}

// escalate asks the factory orchestrator for budget, and a person when there is
// no factory orchestrator.
func (f *featureRun) escalate(kind, issueKey string, units uint64, reason string) error {
	s := &f.state
	s.RequestSeq++
	s.Escalation = &FeatureEscalation{
		RequestKey: fmt.Sprintf("%s-%d", s.RunID, s.RequestSeq), WorkflowID: f.workflowID, FeatureKey: s.IssueKey,
		Kind: kind, IssueKey: issueKey, AmountUnits: units, Reason: author.CutText(reason, 500),
	}
	if s.FactoryWorkflowID != "" {
		err := workflow.SignalExternalWorkflow(f.ctx, s.FactoryWorkflowID, "", SignalFactoryBudgetEscalation, *s.Escalation).Get(f.ctx, nil)
		if err == nil {
			s.State, s.WaitReason = FeatureAwaitChoice, "the factory orchestrator decides on more budget: "+s.Escalation.Reason
			return nil
		}
		if f.ctx.Err() != nil {
			return err
		}
		workflow.GetLogger(f.ctx).Warn("the factory orchestrator did not get the escalation", "error", err)
	}
	return f.ask(nil, "The feature needs more budget than it can give. "+reason)
}

// ask posts a question to a person and waits in AwaitChoice. With a turn, the
// question comes from its request_human_choice.
func (f *featureRun) ask(turn *author.OrchestratorTurnRef, reason string) error {
	s := &f.state
	s.RequestSeq++
	in := author.RequestFeatureChoiceInput{
		Turn: turn, Project: s.Project, FeatureKey: s.IssueKey, FeatureIssueID: s.IssueID,
		RequestKey: fmt.Sprintf("%s-%d", s.RunID, s.RequestSeq), Reason: author.CutText(reason, 1500),
	}
	var marks author.FeatureChoiceMarks
	if err := f.do(f.apply.RequestFeatureChoice, in, &marks); err != nil {
		return err
	}
	s.State, s.WaitReason, s.Marks, s.AskedHuman = FeatureAwaitChoice, author.CutText(reason, 500), marks, true
	// The factory orchestrator then reads feature-status, so the state comes first.
	if s.FactoryWorkflowID != "" && workflow.GetVersion(f.ctx, "feature-waiting-signal", workflow.DefaultVersion, 1) >= 1 {
		tellOrchestrator(f.ctx, s.FactoryWorkflowID, SignalFactoryFeatureWaiting, FeatureWaitingSignal{FeatureKey: s.IssueKey})
	}
	return nil
}

// --- The end of the feature. -------------------------------------------------

// settle records the outcome after the cleanup returned the unspent units.
func (f *featureRun) settle(res FeatureResult, err error) {
	if f.outcome == nil {
		return
	}
	f.outcome.Outcome = author.OutcomeAbandoned
	switch {
	case err != nil:
	case res.State == FeatureDone:
		f.outcome.Outcome = author.OutcomeDone
	case res.State == FeatureStopped:
		f.outcome.Outcome = author.OutcomeStopped
	}
	f.outcome.ReviewRounds = f.state.Reworks
	settled := recordOutcome(f.ctx, *f.outcome)
	tellOrchestrator(f.ctx, f.state.FactoryWorkflowID, SignalFactoryFeatureCompleted, FeatureCompletedSignal{
		FeatureKey: f.state.IssueKey, Outcome: f.outcome.Outcome, ReviewRounds: f.state.Reworks, SettledUnits: settled,
	})
}

// cleanup stops the open sub-issues, waits for them, and returns the unspent
// units. The order matters: a child returns its units to the feature, and only
// then can the feature return them to the factory pool. An outage here must not
// change the result of a feature that ended.
func (f *featureRun) cleanup() {
	ctx, cancel := workflow.NewDisconnectedContext(f.ctx)
	defer cancel()
	log := workflow.GetLogger(ctx)
	options := featureApplyOptions
	options.ScheduleToCloseTimeout = workItemOutageWindow
	options.RetryPolicy = &temporal.RetryPolicy{InitialInterval: 2 * time.Second, BackoffCoefficient: 2, MaximumInterval: 5 * time.Minute}
	ctx = workflow.WithActivityOptions(ctx, options)

	reason := firstNonEmpty(f.stopReason, "the feature ended")
	start := workflow.Now(ctx)
	for pause := 5 * time.Second; ; pause = min(2*pause, 10*time.Minute) {
		open := 0
		for i := range f.state.Children {
			c := &f.state.Children[i]
			if c.Status != childRunning {
				continue
			}
			running := false
			if err := workflow.ExecuteActivity(ctx, f.apply.StopFeatureWorkItem, f.stopInput(c, reason)).Get(ctx, &running); err != nil {
				log.Error("the sub-issue did not stop", "issue", c.IssueKey, "error", err)
				open++
				continue
			}
			if running {
				open++
				continue
			}
			c.Status = childEnded
			if f.state.BudgetEnabled {
				if err := workflow.ExecuteActivity(ctx, f.apply.ReclaimWorkItemBudget, f.childBudget(c)).Get(ctx, nil); err != nil {
					log.Error("work item budget reclaim failed", "issue", c.IssueKey, "error", err)
				}
			}
		}
		if open == 0 {
			break
		}
		if workflow.Now(ctx).Sub(start) > workItemOutageWindow {
			log.Error("sub-issues are still open, and their units stay in the feature", "open", open)
			break
		}
		if err := workflow.Sleep(ctx, pause); err != nil {
			break
		}
	}
	if f.state.BudgetEnabled { // also after a lost reply to Allocate
		if err := workflow.ExecuteActivity(ctx, f.apply.ReclaimFeatureBudget, f.budget()).Get(ctx, nil); err != nil {
			log.Error("feature budget reclaim failed", "feature", f.state.IssueKey, "error", err)
		}
	}
}
