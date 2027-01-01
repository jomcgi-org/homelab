package workflows

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/pressure"
)

const (
	SignalFactoryFeatureCompleted  = "factory-orchestrator-feature-completed"
	SignalFactoryWorkItemCompleted = "factory-orchestrator-work-item-completed"
	SignalFactoryFeatureWaiting    = "factory-orchestrator-feature-waiting"
	SignalFactoryBudgetEscalation  = "factory-orchestrator-budget-escalation"
	SignalFactoryStop              = "factory-orchestrator-stop"
	UpdateFactorySteer             = "factory-orchestrator-human-steer"
	UpdateFactoryConfig            = "factory-orchestrator-config"
	QueryFactoryStatus             = "factory-orchestrator-status"

	// DefaultFactoryMaxActive is the limit of open runs without a pin.
	// author-runner gives a new default to the singleton that already runs.
	DefaultFactoryMaxActive = 6
	// FactoryConfigReconciler is the name that author-runner uses in a
	// FactoryConfigUpdate. It cannot change a limit that an operator pinned.
	FactoryConfigReconciler = "author-runner"

	defaultFactoryHeartbeat = 60 * time.Minute
	limitFactoryMaxActive   = 8

	// maxFactoryTries is how many runs an issue gets before a person decides.
	maxFactoryTries = 3
	// maxEscalationWakes is how many wakes can leave an escalation open before a
	// person decides.
	maxEscalationWakes = 2

	// The limits of the state. ContinueAsNew carries it in one payload of at most
	// 16 KiB, and the input of a snapshot has most of it.
	maxFactoryState       = 12 << 10
	maxFactoryNotes       = 1500
	maxFactoryEscalations = 8
	maxFactoryAttempts    = 24
	maxFactoryGroups      = 32
)

// FeatureCompletedSignal reports the end of a FeatureWorkflow. ReviewRounds has
// the acceptance checks that found missing work.
type FeatureCompletedSignal struct {
	FeatureKey   string `json:"feature_key"`
	Outcome      string `json:"outcome"` // done, stopped or abandoned
	ReviewRounds int    `json:"review_rounds,omitempty"`
	SettledUnits uint64 `json:"settled_microdollars"`
}

// FeatureWaitingSignal reports that a feature asked a person, so that the factory
// can use its areas and its slot at once.
type FeatureWaitingSignal struct {
	FeatureKey string `json:"feature_key"`
}

// WorkItemCompletedSignal reports the end of a WorkItemWorkflow. FeatureKey is
// empty for an item that has no feature.
type WorkItemCompletedSignal struct {
	IssueKey     string `json:"issue_key"`
	FeatureKey   string `json:"feature_key,omitempty"`
	Outcome      string `json:"outcome"` // merged, stopped or abandoned
	ReviewRounds int    `json:"review_rounds,omitempty"`
	SettledUnits uint64 `json:"settled_microdollars"`
}

// BudgetEscalationSignal is the ask of a feature for more budget.
type BudgetEscalationSignal = FeatureEscalation

// FactoryStopSignal ends the factory orchestrator. The runs that it started go on.
type FactoryStopSignal struct {
	RequestedBy string `json:"requested_by"`
	Reason      string `json:"reason,omitempty"`
}

// HumanSteerUpdate carries an authenticated operator instruction. An instruction
// that names an issue also lets the factory start that issue again.
type HumanSteerUpdate struct {
	Operator         string `json:"operator"`
	ExpectedRevision *int   `json:"expected_revision,omitempty"` // no check when nil
	IdempotencyKey   string `json:"idempotency_key"`
	Action           string `json:"action,omitempty"` // "stop", "wake" or empty
	Instructions     string `json:"instructions,omitempty"`
}

// FactoryConfigUpdate changes the settings of the singleton that runs. An empty
// field changes nothing.
type FactoryConfigUpdate struct {
	Operator         string        `json:"operator"`                    // or FactoryConfigReconciler
	ExpectedRevision *int          `json:"expected_revision,omitempty"` // no check when nil
	IdempotencyKey   string        `json:"idempotency_key"`
	MaxActive        int           `json:"max_active,omitempty"` // from an operator, it is a pin
	Heartbeat        time.Duration `json:"heartbeat_interval,omitempty"`
	// UnpinMaxActive ends the pin of an operator, and the default applies again.
	UnpinMaxActive bool `json:"unpin_max_active,omitempty"`
}

// FactoryAttempts counts the runs of an issue that the factory started.
type FactoryAttempts struct {
	IssueKey string `json:"issue_key"`
	Count    int    `json:"count"`
	Stopped  bool   `json:"stopped,omitempty"` // an operator ended the last run
}

// FactoryEscalation is an open ask of a feature.
type FactoryEscalation struct {
	author.PortfolioEscalation
	RequestKey string `json:"request_key"`
	WorkflowID string `json:"workflow_id"`
	Kind       string `json:"kind"`
	Wakes      int    `json:"wakes,omitempty"`
}

// FactoryOrchestratorInput is the compact state carried across runs.
type FactoryOrchestratorInput struct {
	Binding          string        `json:"binding"`
	Project          string        `json:"project"`
	Repository       string        `json:"repository,omitempty"`
	BaseRef          string        `json:"base_ref,omitempty"`
	AllowedOperators []string      `json:"allowed_operators,omitempty"`
	BudgetEnabled    bool          `json:"budget_enabled,omitempty"`
	MaxActive        int           `json:"max_active,omitempty"`
	Heartbeat        time.Duration `json:"heartbeat_interval,omitempty"`
	MaxHistoryEvents int           `json:"max_history_events,omitempty"` // MaxHistoryLength when zero
	// MaxActivePinned keeps MaxActive when a rollout has another default.
	MaxActivePinned bool `json:"max_active_pinned,omitempty"`

	OrchestratorAtespace string `json:"orchestrator_atespace,omitempty"`
	OrchestratorTemplate string `json:"orchestrator_template,omitempty"`
	OrchestratorPool     string `json:"orchestrator_pool,omitempty"`
	OrchestratorCLI      string `json:"orchestrator_cli,omitempty"`
	OrchestratorModel    string `json:"orchestrator_model,omitempty"`
	MaxTurnSeconds       int    `json:"max_turn_seconds,omitempty"`

	// The fields below are the state of the run. A caller leaves them empty.
	RunID        string                  `json:"run_id,omitempty"` // the first run, which names the requests
	Wakes        int                     `json:"wakes,omitempty"`
	TurnSequence int                     `json:"turn_sequence,omitempty"`
	RequestSeq   int                     `json:"request_seq,omitempty"`
	Revision     int                     `json:"revision,omitempty"`
	LastSteerKey string                  `json:"last_steer_key,omitempty"`
	LastConfig   string                  `json:"last_config_key,omitempty"`
	Notes        string                  `json:"notes,omitempty"`    // for the next turn
	Steered      bool                    `json:"steered,omitempty"`  // an operator instruction waits for a turn
	Due          bool                    `json:"due,omitempty"`      // an event waits for a wake
	NextWake     time.Time               `json:"next_wake,omitzero"` // the heartbeat, or the retry of a failed wake
	Failures     int                     `json:"failures,omitempty"` // failed wakes in a row
	Active       []author.PortfolioRun   `json:"active,omitempty"`   // open runs
	Attempts     []FactoryAttempts       `json:"attempts,omitempty"` // of issues that are in Todo or run
	Escalations  []FactoryEscalation     `json:"escalations,omitempty"`
	Days         []author.OutcomeDay     `json:"days,omitempty"`
	LastDecision string                  `json:"last_decision,omitempty"`
	PerfAsk      *author.PerfBudgetAsk   `json:"perf_ask,omitempty"` // Deprecated: pre-Treasury replay only.
	Metrics      author.PortfolioMetrics `json:"metrics,omitzero"`
	Resident     *ResidentActor          `json:"resident,omitempty"` // the orchestrator, parked between turns
	Groups       []author.WorkGroup      `json:"groups,omitempty"`   // of issues that are open or watched, the oldest first
	Experiment   string                  `json:"experiment,omitempty"`

	// FRAdmittedCount is how many feature requests the factory admitted in the UTC
	// day FRAdmittedDay.
	FRAdmittedDay   string `json:"fr_admitted_day,omitempty"`
	FRAdmittedCount int    `json:"fr_admitted_count,omitempty"`

	// LastFingerprint is the portfolio that the last turn left as it was. It is
	// empty after each event and each turn that changed something.
	LastFingerprint string `json:"last_fingerprint,omitempty"`
}

// FactoryOrchestratorStatus answers the factory-orchestrator-status query.
type FactoryOrchestratorStatus struct {
	ClusterPressure pressure.Snapshot `json:"cluster_pressure,omitzero"`

	Wakes        int                     `json:"wakes"`
	TurnSequence int                     `json:"turn_sequence"`
	Revision     int                     `json:"revision"`
	NextWake     time.Time               `json:"next_wake"`
	Failures     int                     `json:"failures,omitempty"`
	Active       []author.PortfolioRun   `json:"active,omitempty"`
	Attempts     []FactoryAttempts       `json:"attempts,omitempty"`
	Escalations  []FactoryEscalation     `json:"escalations,omitempty"`
	LastDecision string                  `json:"last_decision,omitempty"`
	Metrics      author.PortfolioMetrics `json:"metrics"`
	Outcomes     author.OutcomeSummary   `json:"outcomes"`
	Groups       []author.WorkGroup      `json:"groups,omitempty"` // t3-ate-bridge reads them

	// MaxActive is the configured limit. Metrics includes quota and cluster pressure.
	MaxActive       int           `json:"max_active"`
	MaxActivePinned bool          `json:"max_active_pinned,omitempty"`
	Heartbeat       time.Duration `json:"heartbeat_interval"`
}

// FactoryOrchestratorResult is the receipt of an operator stop.
type FactoryOrchestratorResult struct {
	Wakes  int    `json:"wakes"`
	Reason string `json:"reason,omitempty"`
}

// FactoryOrchestratorWorkflow is the singleton that decides what the factory
// starts next (RFC 3 section 4):
//
//	timer, signal or update -> snapshot -> bounded turn -> checked intents -> wait
//
// The actor only commits intents, and author-apply checks and applies them
// (VAL-2). A wake that fails is tried again later, so only a stop or a cancel
// ends the singleton. The actor stays parked between turns and through
// ContinueAsNew, and it ends with the singleton.
func FactoryOrchestratorWorkflow(ctx workflow.Context, in FactoryOrchestratorInput) (_ FactoryOrchestratorResult, retErr error) {
	f := &factoryRun{ctx: ctx, state: in}
	f.defaults()
	if err := f.handlers(); err != nil {
		return FactoryOrchestratorResult{}, err
	}
	defer func() {
		if !workflow.IsContinueAsNewError(retErr) {
			releaseResidentActor(ctx, f.runner, &f.state.Resident, "completed")
		}
	}()
	return f.run()
}

type factoryRun struct {
	ctx        workflow.Context
	state      FactoryOrchestratorInput
	maxActive  int // resolved for this run, so ContinueAsNew carries only an explicit value
	treasury   bool
	workflowID string
	runner     *activities.RunnerActivities
	apply      *author.AuthorApplyActivities

	featureCh, itemCh, waitingCh, askCh, stopCh workflow.ReceiveChannel
	steerCh                                     workflow.Channel // an accepted update wakes the selector

	activeUpdates int
	steers        int // in this run. A steer makes the result of an open turn old
	renew         bool
	stopped       bool
	stopReason    string
}

func (f *factoryRun) defaults() {
	s := &f.state
	info := workflow.GetInfo(f.ctx)
	f.workflowID = info.WorkflowExecution.ID
	// Keep the same command sequence for the entire run. A successor can
	// drop a pending perf ask because Treasury now owns both pools.
	f.treasury = workflow.GetVersion(f.ctx, "factory-orchestrator-treasury-v1", workflow.DefaultVersion, 1) >= 1
	if f.treasury {
		s.PerfAsk = nil
	}
	s.RunID = cmp.Or(s.RunID, info.WorkflowExecution.RunID)
	s.Repository = cmp.Or(s.Repository, "jomcgi-org/homelab")
	s.BaseRef = cmp.Or(s.BaseRef, "main")
	f.maxActive = min(s.MaxActive, limitFactoryMaxActive)
	if f.maxActive <= 0 {
		// An older history can refuse a fifth start without scheduling an activity.
		f.maxActive = 4
		if workflow.GetVersion(f.ctx, "factory-orchestrator-max-active", workflow.DefaultVersion, 1) >= 1 {
			f.maxActive = DefaultFactoryMaxActive
		}
	}
	s.Heartbeat = cmp.Or(max(s.Heartbeat, 0), defaultFactoryHeartbeat)
	s.MaxHistoryEvents = cmp.Or(max(s.MaxHistoryEvents, 0), MaxHistoryLength)
	s.MaxTurnSeconds = cmp.Or(max(s.MaxTurnSeconds, 0), defaultFeatureTurnSeconds)
	if s.NextWake.IsZero() {
		s.NextWake = workflow.Now(f.ctx)
	}
	f.featureCh = workflow.GetSignalChannel(f.ctx, SignalFactoryFeatureCompleted)
	f.itemCh = workflow.GetSignalChannel(f.ctx, SignalFactoryWorkItemCompleted)
	f.waitingCh = workflow.GetSignalChannel(f.ctx, SignalFactoryFeatureWaiting)
	f.askCh = workflow.GetSignalChannel(f.ctx, SignalFactoryBudgetEscalation)
	f.stopCh = workflow.GetSignalChannel(f.ctx, SignalFactoryStop)
	f.steerCh = workflow.NewBufferedChannel(f.ctx, 1)
}

// --- Signals, the update and the query. --------------------------------------

func (f *factoryRun) handlers() error {
	if err := workflow.SetQueryHandler(f.ctx, QueryFactoryStatus, func() (FactoryOrchestratorStatus, error) {
		s := f.state
		return FactoryOrchestratorStatus{
			Wakes: s.Wakes, TurnSequence: s.TurnSequence, Revision: s.Revision, NextWake: s.NextWake, Failures: s.Failures,
			Active: s.Active, Attempts: s.Attempts, Escalations: s.Escalations, LastDecision: s.LastDecision, Metrics: s.Metrics, ClusterPressure: s.Metrics.ClusterPressure,
			Outcomes: author.SummarizeOutcomes(s.Days, workflow.Now(f.ctx)), Groups: s.Groups,
			MaxActive: f.maxActive, MaxActivePinned: s.MaxActivePinned, Heartbeat: s.Heartbeat,
		}, nil
	}); err != nil {
		return err
	}
	if err := workflow.SetUpdateHandlerWithOptions(f.ctx, UpdateFactoryConfig, f.configure,
		workflow.UpdateHandlerOptions{Validator: func(_ workflow.Context, req FactoryConfigUpdate) error {
			return req.validate(f.state)
		}},
	); err != nil {
		return err
	}
	return workflow.SetUpdateHandlerWithOptions(f.ctx, UpdateFactorySteer, f.steer,
		workflow.UpdateHandlerOptions{Validator: func(_ workflow.Context, req HumanSteerUpdate) error {
			return req.validate(f.state.AllowedOperators, f.state.LastSteerKey, f.state.Revision)
		}},
	)
}

// validate checks an update of a singleton against its state.
func (req HumanSteerUpdate) validate(operators []string, lastKey string, revision int) error {
	switch action := strings.ToLower(strings.TrimSpace(req.Action)); {
	case action != "" && action != "stop" && action != "wake":
		return fmt.Errorf("unknown action %q", author.CutText(req.Action, 64))
	case action == "" && strings.TrimSpace(req.Instructions) == "":
		return errors.New("instructions are required")
	}
	expected := revision
	if req.ExpectedRevision != nil && req.IdempotencyKey != lastKey {
		expected = *req.ExpectedRevision
	}
	return author.ValidateOperatorUpdate(author.OperatorUpdateValidationInput{
		Operator: req.Operator, AllowedOperators: operators, IdempotencyKey: req.IdempotencyKey,
		ExpectedRevision: expected, CurrentRevision: revision,
	})
}

var issueKeys = regexp.MustCompile(`\bHOME-[1-9][0-9]*\b`)

// steer takes a valid operator update. It does not block.
func (f *factoryRun) steer(_ workflow.Context, req HumanSteerUpdate) (FeatureUpdateAck, error) {
	f.activeUpdates++
	defer func() { f.activeUpdates-- }()
	s := &f.state
	if req.IdempotencyKey == s.LastSteerKey {
		return FeatureUpdateAck{Accepted: true, IdempotencyKey: req.IdempotencyKey, Revision: s.Revision, Replayed: true}, nil
	}
	s.Revision++
	f.steers++
	s.LastSteerKey = req.IdempotencyKey
	if strings.EqualFold(strings.TrimSpace(req.Action), "stop") {
		f.stopped, f.stopReason = true, author.CutText(cmp.Or(strings.TrimSpace(req.Instructions), "operator stop"), 500)
	} else {
		f.due()
		if text := strings.TrimSpace(req.Instructions); text != "" {
			f.note("The operator says:\n" + text)
			s.Steered = true
			for _, key := range issueKeys.FindAllString(text, -1) {
				f.forget(key)
			}
		}
	}
	f.steerCh.SendAsync(true)
	return FeatureUpdateAck{Accepted: true, IdempotencyKey: req.IdempotencyKey, Revision: s.Revision}, nil
}

func (req FactoryConfigUpdate) reconciles() bool {
	return strings.EqualFold(strings.TrimSpace(req.Operator), FactoryConfigReconciler)
}

func (req FactoryConfigUpdate) validate(s FactoryOrchestratorInput) error {
	switch {
	case req.MaxActive == 0 && req.Heartbeat == 0 && !req.UnpinMaxActive:
		return errors.New("a limit of open runs, an unpin or a heartbeat is required")
	case req.MaxActive < 0 || req.MaxActive > limitFactoryMaxActive:
		return fmt.Errorf("the limit of open runs must be 1 to %d", limitFactoryMaxActive)
	case req.UnpinMaxActive && (req.MaxActive != 0 || req.reconciles()):
		return errors.New("an unpin comes from an operator and has no limit of open runs")
	case req.Heartbeat != 0 && req.Heartbeat < time.Minute:
		return errors.New("the heartbeat must be one minute or more")
	}
	operators := s.AllowedOperators
	if req.reconciles() {
		operators = []string{FactoryConfigReconciler}
	}
	expected := s.Revision
	if req.ExpectedRevision != nil && req.IdempotencyKey != s.LastConfig {
		expected = *req.ExpectedRevision
	}
	return author.ValidateOperatorUpdate(author.OperatorUpdateValidationInput{
		Operator: req.Operator, AllowedOperators: operators, IdempotencyKey: req.IdempotencyKey,
		ExpectedRevision: expected, CurrentRevision: s.Revision,
	})
}

// configure takes valid settings. Open runs go on when the limit is lower, and an
// open turn keeps its result, because each start checks the limit. It does not block.
// An older worker cannot replay a history with this update. So the run continues as
// new after the open wake, and a rollback of the worker stays possible.
func (f *factoryRun) configure(_ workflow.Context, req FactoryConfigUpdate) (FeatureUpdateAck, error) {
	f.activeUpdates++
	defer func() { f.activeUpdates-- }()
	f.renew = true
	f.steerCh.SendAsync(true)
	s := &f.state
	if req.IdempotencyKey == s.LastConfig {
		return FeatureUpdateAck{Accepted: true, IdempotencyKey: req.IdempotencyKey, Revision: s.Revision, Replayed: true}, nil
	}
	s.Revision++
	s.LastConfig = req.IdempotencyKey
	old := f.maxActive
	switch {
	case req.UnpinMaxActive:
		s.MaxActive, s.MaxActivePinned = DefaultFactoryMaxActive, false
		f.maxActive = s.MaxActive
	case req.MaxActive != 0 && (!req.reconciles() || !s.MaxActivePinned):
		s.MaxActive, s.MaxActivePinned = req.MaxActive, !req.reconciles()
		f.maxActive = s.MaxActive
	}
	if f.maxActive > old {
		s.Due = true // a candidate can have a slot now
	}
	if req.Heartbeat != 0 {
		s.Heartbeat = req.Heartbeat
		if at := workflow.Now(f.ctx).Add(s.Heartbeat); at.Before(s.NextWake) {
			s.NextWake = at
		}
	}
	return FeatureUpdateAck{Accepted: true, IdempotencyKey: req.IdempotencyKey, Revision: s.Revision}, nil
}

// due asks for a wake that decides again, because an event came.
func (f *factoryRun) due() { f.state.Due, f.state.LastFingerprint = true, "" }

func (f *factoryRun) note(text string) { f.state.Notes = addNote(f.state.Notes, text) }

// addNote adds text for the next turn, and keeps the newest text.
func addNote(notes, text string) string {
	notes = strings.TrimSpace(notes + "\n\n" + strings.TrimSpace(text))
	if over := len(notes) - maxFactoryNotes; over > 0 {
		notes = strings.ToValidUTF8(notes[over:], "")
	}
	return notes
}

func (f *factoryRun) attempts(key string) *FactoryAttempts {
	for i := range f.state.Attempts {
		if f.state.Attempts[i].IssueKey == key {
			return &f.state.Attempts[i]
		}
	}
	return nil
}

func (f *factoryRun) forget(key string) {
	f.state.Attempts = slices.DeleteFunc(f.state.Attempts, func(a FactoryAttempts) bool { return a.IssueKey == key })
}

func (f *factoryRun) markStopped(key string) {
	if a := f.attempts(key); a != nil {
		a.Stopped = true
		return
	}
	s := &f.state
	if len(s.Attempts) >= maxFactoryAttempts {
		s.Attempts = slices.Delete(s.Attempts, 0, 1)
	}
	s.Attempts = append(s.Attempts, FactoryAttempts{IssueKey: key, Stopped: true})
}

func (f *factoryRun) active(key string) bool {
	return slices.ContainsFunc(f.state.Active, func(r author.PortfolioRun) bool { return r.IssueKey == key })
}

func (f *factoryRun) escalation(key string) *FactoryEscalation {
	for i := range f.state.Escalations {
		if f.state.Escalations[i].FeatureKey == key {
			return &f.state.Escalations[i]
		}
	}
	return nil
}

// ended records the end of a run in the rolling summary.
func (f *factoryRun) ended(key string, in author.OutcomeInput, settled uint64) {
	s := &f.state
	s.Days = author.AddOutcome(s.Days, workflow.Now(f.ctx), in, settled)
	s.Active = slices.DeleteFunc(s.Active, func(r author.PortfolioRun) bool { return r.IssueKey == key })
	if a := f.attempts(key); a != nil {
		a.Stopped = in.Outcome == author.OutcomeStopped
	}
	f.due()
}

// The receive functions take one signal each, and report whether there was one.

func (f *factoryRun) receiveFeature() bool {
	var sig FeatureCompletedSignal
	if !f.featureCh.ReceiveAsync(&sig) {
		return false
	}
	f.ended(sig.FeatureKey, author.OutcomeInput{Kind: author.OutcomeFeature, Outcome: sig.Outcome, ReviewRounds: sig.ReviewRounds}, sig.SettledUnits)
	f.dropEscalation(sig.FeatureKey)
	return true
}

func (f *factoryRun) receiveItem() bool {
	var sig WorkItemCompletedSignal
	if !f.itemCh.ReceiveAsync(&sig) {
		return false
	}
	key := sig.IssueKey
	if sig.FeatureKey != "" {
		key = "" // the feature owns the sub-issue
	}
	f.ended(key, author.OutcomeInput{Kind: author.OutcomePR, Outcome: sig.Outcome, ReviewRounds: sig.ReviewRounds}, sig.SettledUnits)
	return true
}

func (f *factoryRun) receiveAsk() bool {
	var sig BudgetEscalationSignal
	if !f.askCh.ReceiveAsync(&sig) {
		return false
	}
	s := &f.state
	if sig.Kind == EscalatePerfPool {
		if !f.treasury && sig.WorkflowID == PerfOrchestratorWorkflowID(s.Binding, s.Project) && sig.AmountUnits > 0 {
			s.PerfAsk = &author.PerfBudgetAsk{AmountUnits: sig.AmountUnits, Reason: author.CutText(sig.Reason, 200)}
			f.due()
		}
		return true
	}
	if !issueKeys.MatchString(sig.FeatureKey) || sig.RequestKey == "" || sig.WorkflowID != FeatureWorkflowID(s.Binding, s.Project, sig.FeatureKey) {
		workflow.GetLogger(f.ctx).Warn("ignored a budget escalation that is not from a feature", "feature", sig.FeatureKey)
		return true
	}
	f.dropEscalation(sig.FeatureKey) // a feature has one open ask
	if len(s.Escalations) >= maxFactoryEscalations {
		// Drop one that a person has already, else the oldest.
		at := max(slices.IndexFunc(s.Escalations, func(e FactoryEscalation) bool { return e.Asked }), 0)
		s.Escalations = slices.Delete(s.Escalations, at, at+1)
	}
	ask := FactoryEscalation{RequestKey: sig.RequestKey, WorkflowID: sig.WorkflowID, Kind: sig.Kind}
	ask.FeatureKey, ask.AmountUnits, ask.Reason = sig.FeatureKey, sig.AmountUnits, author.CutText(sig.Reason, 200)
	if sig.Kind == EscalateChildCap {
		ask.ChildKey = sig.IssueKey
	}
	s.Escalations = append(s.Escalations, ask)
	if !f.active(sig.FeatureKey) {
		s.Active = append(s.Active, author.PortfolioRun{IssueKey: sig.FeatureKey, Kind: author.OutcomeFeature})
	}
	f.due()
	return true
}

// receiveWaiting takes a FeatureWaitingSignal. An older worker left the signal in
// its channel, so in its history the signal has no effect, and wakes reports that.
func (f *factoryRun) receiveWaiting() (received, wakes bool) {
	var sig FeatureWaitingSignal
	if !f.waitingCh.ReceiveAsync(&sig) {
		return false, false
	}
	if workflow.GetVersion(f.ctx, "factory-orchestrator-feature-waiting", workflow.DefaultVersion, 1) < 1 {
		return true, false
	}
	f.due()
	return true, true
}

func (f *factoryRun) dropEscalation(key string) {
	f.state.Escalations = slices.DeleteFunc(f.state.Escalations, func(e FactoryEscalation) bool { return e.FeatureKey == key })
}

func (f *factoryRun) receiveStop() bool {
	var sig FactoryStopSignal
	if !f.stopCh.ReceiveAsync(&sig) {
		return false
	}
	f.stopped, f.stopReason = true, author.CutText(cmp.Or(sig.Reason, "stop signal"), 500)
	return true
}

func (f *factoryRun) drain() {
	waiting := func() bool { received, _ := f.receiveWaiting(); return received }
	for f.receiveStop() || f.receiveFeature() || f.receiveItem() || waiting() || f.receiveAsk() || f.steerCh.ReceiveAsync(nil) {
	}
}

// wait returns after d, or when a signal or an update arrives.
func (f *factoryRun) wait(d time.Duration) error {
	ctx, cancel := workflow.WithCancel(f.ctx)
	defer cancel()
	sel := workflow.NewSelector(ctx)
	sel.AddFuture(workflow.NewTimer(ctx, d), func(workflow.Future) {})
	sel.AddReceive(f.stopCh, func(workflow.ReceiveChannel, bool) { f.receiveStop() })
	sel.AddReceive(f.featureCh, func(workflow.ReceiveChannel, bool) { f.receiveFeature() })
	sel.AddReceive(f.itemCh, func(workflow.ReceiveChannel, bool) { f.receiveItem() })
	ignored := false
	sel.AddReceive(f.waitingCh, func(workflow.ReceiveChannel, bool) {
		received, wakes := f.receiveWaiting()
		ignored = received && !wakes
	})
	sel.AddReceive(f.askCh, func(workflow.ReceiveChannel, bool) { f.receiveAsk() })
	sel.AddReceive(f.steerCh, func(c workflow.ReceiveChannel, _ bool) { c.ReceiveAsync(nil) })
	sel.AddReceive(f.ctx.Done(), func(workflow.ReceiveChannel, bool) {})
	sel.Select(ctx)
	for ignored { // the timer of an older history goes on
		ignored = false
		sel.Select(ctx)
	}
	f.drain()
	return f.ctx.Err()
}

func (f *factoryRun) do(act, in, out any) error {
	return applyThroughOutage(f.ctx, act, in, out, f.wait, func() bool { return f.stopped })
}

// --- The loop. ---------------------------------------------------------------

func (f *factoryRun) run() (FactoryOrchestratorResult, error) {
	s := &f.state
	for {
		f.drain()
		if f.stopped {
			f.handOver()
			return FactoryOrchestratorResult{Wakes: s.Wakes, Reason: f.stopReason}, nil
		}
		if f.renew || ShouldContinueAsNew(f.ctx) || workflow.GetInfo(f.ctx).GetCurrentHistoryLength() >= s.MaxHistoryEvents {
			if err := DrainHandlersAndSignals(f.ctx, &f.activeUpdates); err != nil {
				return FactoryOrchestratorResult{}, err
			}
			f.drain()
			if f.stopped {
				continue
			}
			f.trim()
			return FactoryOrchestratorResult{}, workflow.NewContinueAsNewError(f.ctx, FactoryOrchestratorWorkflow, *s)
		}
		now := workflow.Now(f.ctx)
		if !s.Due && now.Before(s.NextWake) {
			if err := f.wait(s.NextWake.Sub(now)); err != nil {
				return FactoryOrchestratorResult{}, err
			}
			continue
		}
		s.Due = false
		s.Wakes++
		s.NextWake = now.Add(s.Heartbeat)
		err := f.wake()
		if f.ctx.Err() != nil {
			return FactoryOrchestratorResult{}, f.ctx.Err()
		}
		if err == nil || f.stopped {
			s.Failures = 0
			continue
		}
		s.Failures++
		_, text := author.Refusal(err)
		s.LastDecision = author.CutText("The wake failed: "+cmp.Or(text, err.Error()), 500)
		s.NextWake = workflow.Now(f.ctx).Add(min(5*time.Minute<<min(s.Failures-1, 6), s.Heartbeat))
		workflow.GetLogger(f.ctx).Warn("factory orchestrator wake failed", "wake", s.Wakes, "error", err)
	}
}

// trim keeps the state inside one payload. The next snapshot reads the areas
// again from the tracker.
func (f *factoryRun) trim() {
	s := &f.state
	for i := 0; i < len(s.Active) && f.size() > maxFactoryState; i++ {
		s.Active[i].WaitReason = ""
	}
	f.trimGroups()
	for i := 0; i < len(s.Active) && f.size() > maxFactoryState; i++ {
		s.Active[i].Areas = nil
	}
	if f.size() > maxFactoryState {
		s.Notes = strings.ToValidUTF8(s.Notes[len(s.Notes)/2:], "")
	}
}

func (f *factoryRun) size() int {
	raw, _ := json.Marshal(f.state)
	return len(raw)
}

// trimGroups drops names first, because no decision needs them.
func (f *factoryRun) trimGroups() {
	for len(f.state.Groups) > 0 && f.size() > maxFactoryState {
		f.dropGroup()
	}
}

func (f *factoryRun) portfolioInput(turnID string) author.PortfolioInput {
	f.trim()
	s := &f.state
	in := author.PortfolioInput{
		TurnID: turnID, Binding: s.Binding, Project: s.Project, Repository: s.Repository, BaseRef: s.BaseRef, MaxActive: f.maxActive, MaxActivePinned: s.MaxActivePinned,
		Active: s.Active, Outcomes: author.SummarizeOutcomes(s.Days, workflow.Now(f.ctx)), Notes: s.Notes,
		AdmittedToday: f.admittedToday(), Groups: s.Groups, Experiment: s.Experiment,
	}
	for _, a := range s.Attempts {
		in.Watch = append(in.Watch, a.IssueKey)
		if a.Stopped || a.Count >= maxFactoryTries {
			in.Spent = append(in.Spent, a.IssueKey)
		}
	}
	for _, e := range s.Escalations {
		in.Escalations = append(in.Escalations, e.PortfolioEscalation)
	}
	return in
}

// observe takes over what a snapshot found.
func (f *factoryRun) observe(st author.PortfolioState) {
	s := &f.state
	s.Active, s.Metrics, s.Experiment = st.Active, st.Metrics, st.Experiment
	for _, key := range st.Gone {
		f.forget(key)
	}
	s.Escalations = slices.DeleteFunc(s.Escalations, func(e FactoryEscalation) bool { return !f.active(e.FeatureKey) })
	s.Groups = slices.DeleteFunc(s.Groups, func(g author.WorkGroup) bool { return !f.open(g.IssueKey) && f.attempts(g.IssueKey) == nil })
}

// open reports an open run or the open experiment.
func (f *factoryRun) open(key string) bool {
	return f.active(key) || key != "" && key == f.state.Experiment
}

// setGroup names the folder of an issue, and reports false when it has that name.
// The newest title is the title of each issue in the group.
func (f *factoryRun) setGroup(in author.FactoryIntentSummary) (changed bool) {
	s := &f.state
	found := false
	for i := range s.Groups {
		g := &s.Groups[i]
		old := *g
		if g.IssueKey == in.IssueKey {
			found, g.GroupKey = true, in.GroupKey
		}
		if g.GroupKey == in.GroupKey {
			g.GroupTitle = in.GroupTitle
		}
		changed = changed || *g != old
	}
	if !found {
		if len(s.Groups) >= maxFactoryGroups {
			f.dropGroup()
		}
		s.Groups = append(s.Groups, author.WorkGroup{IssueKey: in.IssueKey, GroupKey: in.GroupKey, GroupTitle: in.GroupTitle})
		changed = true
	}
	f.trimGroups() // the answer to the status query has the same limit
	return changed
}

// dropGroup drops the oldest group of an issue without an open run, else the oldest.
func (f *factoryRun) dropGroup() {
	at := max(slices.IndexFunc(f.state.Groups, func(g author.WorkGroup) bool { return !f.open(g.IssueKey) }), 0)
	f.state.Groups = slices.Delete(f.state.Groups, at, at+1)
}

// A runner from before the rollout can record a new apply worker's snapshot.
// Keep that runner's commands on replay. No workflow reads Prometheus directly.
func admissionPressure(ctx workflow.Context, snap pressure.Snapshot) pressure.Level {
	if snap.Level.ShedsElastic() && workflow.GetVersion(ctx, "cluster-pressure-v1", workflow.DefaultVersion, 1) >= 1 {
		return snap.Level
	}
	return pressure.LevelNormal
}

// wake is one pass of the pipeline.
func (f *factoryRun) wake() error {
	s := &f.state
	var st author.PortfolioState
	if err := f.do(f.apply.InspectPortfolio, f.portfolioInput(""), &st); err != nil {
		return err
	}
	f.observe(st)
	f.askAboutFailures()
	// Each escalation that is still open after this wake gets nearer to a person.
	defer f.askAboutOldEscalations()

	open := slices.ContainsFunc(s.Escalations, func(e FactoryEscalation) bool { return !e.Asked })
	requests := s.Metrics.PendingRequests > 0 && f.triagesRequests()
	if s.Metrics.Ready == 0 && !open && !s.Steered && s.PerfAsk == nil && !requests {
		s.LastDecision = "Nothing to decide."
		if s.Metrics.ClusterPressure.Level.ShedsDelivery() {
			s.LastDecision = "Cluster pressure defers new delivery and experiments."
		}
		return nil
	}
	if !open && !s.Steered && s.Notes == "" && s.PerfAsk == nil && !requests && f.unchanged(st.Fingerprint) {
		s.LastDecision = "Nothing changed since last decision."
		return nil
	}
	return f.turn(st.Fingerprint)
}

// unchanged reports that the last turn saw this portfolio and changed nothing. The
// apply worker can roll out first, so a history of the old code can have a turn
// after two equal fingerprints.
func (f *factoryRun) unchanged(fingerprint string) bool {
	return fingerprint != "" && fingerprint == f.state.LastFingerprint &&
		workflow.GetVersion(f.ctx, "factory-orchestrator-skip-unchanged", workflow.DefaultVersion, 1) >= 1
}

// askAboutFailures gives an issue to a person when its runs deliver nothing.
// needs-human then holds the issue, and the count starts again after it.
func (f *factoryRun) askAboutFailures() {
	for _, a := range slices.Clone(f.state.Attempts) {
		if a.Stopped || a.Count < maxFactoryTries || f.active(a.IssueKey) || f.stopped {
			continue
		}
		err := f.do(f.apply.RequestPortfolioChoice, author.RequestPortfolioChoiceInput{
			Project: f.state.Project, IssueKey: a.IssueKey, RequestKey: f.request(a.IssueKey),
			Reason: fmt.Sprintf("The factory ran %s %d times and it is still in Todo. What should happen with it?", a.IssueKey, a.Count),
		}, nil)
		if err != nil {
			workflow.GetLogger(f.ctx).Warn("the question about an issue failed", "issue", a.IssueKey, "error", err)
			continue
		}
		f.forget(a.IssueKey)
	}
}

func (f *factoryRun) askAboutOldEscalations() {
	for _, e := range slices.Clone(f.state.Escalations) {
		open := f.escalation(e.FeatureKey)
		if open == nil || open.Asked || f.stopped || f.ctx.Err() != nil {
			continue
		}
		if open.Wakes++; open.Wakes >= maxEscalationWakes {
			f.askBudget(open, "The factory orchestrator found no budget for it.", nil, 0)
		}
	}
}

// handOver gives the open escalations to a person before the singleton ends,
// because their features wait for an answer.
func (f *factoryRun) handOver() {
	for i := range f.state.Escalations {
		if e := &f.state.Escalations[i]; !e.Asked {
			f.askBudget(e, "The factory orchestrator stopped.", nil, 0)
		}
	}
}

// askBudget asks a person about an escalation. The feature gets the marks of the
// question, and it waits for the answer.
func (f *factoryRun) askBudget(e *FactoryEscalation, why string, turn *author.FactoryTurnRef, index int) {
	target := e.FeatureKey
	if e.ChildKey != "" {
		target = e.ChildKey + " in " + target
	}
	ask := *e
	var marks author.FeatureChoiceMarks
	err := f.do(f.apply.RequestPortfolioChoice, author.RequestPortfolioChoiceInput{
		Turn: turn, Index: index, Project: f.state.Project, IssueKey: ask.FeatureKey, RequestKey: ask.RequestKey, Escalation: true,
		Reason: author.CutText(fmt.Sprintf("%s needs $%.2f more. %s Its reason: %s", target, float64(ask.AmountUnits)/1e6, why, ask.Reason), 1000),
	}, &marks)
	if err != nil {
		// The next wake asks again.
		workflow.GetLogger(f.ctx).Warn("the question about a budget failed", "feature", ask.FeatureKey, "error", err)
		return
	}
	f.grant(ask, FeatureBudgetGrant{RequestKey: ask.RequestKey, Reason: why, Marks: &marks})
	// The signals that came in the meantime can move the entry.
	if open := f.escalation(ask.FeatureKey); open != nil && open.RequestKey == ask.RequestKey {
		open.Asked = true
	}
}

func (f *factoryRun) grant(e FactoryEscalation, grant FeatureBudgetGrant) {
	if err := workflow.SignalExternalWorkflow(f.ctx, e.WorkflowID, "", SignalFeatureBudgetGranted, grant).Get(f.ctx, nil); err != nil {
		workflow.GetLogger(f.ctx).Warn("the feature did not get its answer", "feature", e.FeatureKey, "error", err)
	}
}

func (f *factoryRun) request(key string) string {
	f.state.RequestSeq++
	return fmt.Sprintf("%s-%s-%d", f.state.RunID, key, f.state.RequestSeq)
}

// --- The turn. ---------------------------------------------------------------

// FactoryTurnID derives the turn ID of a factory orchestrator turn. It names no
// envelope, so the turn charges the factory pool.
func FactoryTurnID(project, runID string, turnSeq int) string {
	return fmt.Sprintf("factory-%s-%s-t%d", project, shortRunToken(runID), turnSeq)
}

// turn runs one turn on the portfolio with this fingerprint.
func (f *factoryRun) turn(fingerprint string) error {
	s := &f.state
	s.LastFingerprint = ""
	s.TurnSequence++
	ref := author.FactoryTurnRef{TurnID: FactoryTurnID(s.Project, s.RunID, s.TurnSequence)}
	steers, notes, perfAsk := f.steers, s.Notes, s.PerfAsk
	cli, model := orchestratorCLI(s.OrchestratorCLI, s.OrchestratorModel)
	pool := cmp.Or(s.OrchestratorPool, "orchestrator-v2")
	in := f.portfolioInput(ref.TurnID)
	if s.Failures > 1 {
		// The session of the actor can be the cause of the failures.
		releaseResidentActor(f.ctx, f.runner, &s.Resident, "failed")
	}
	var staged author.StagePortfolioResult
	commit, err := orchestratorTurn(f.ctx, f.runner, &s.Resident, activities.ReserveGrantInput{
		TurnID:         ref.TurnID,
		WorkflowID:     f.workflowID,
		TurnSeq:        s.TurnSequence,
		Generation:     s.TurnSequence,
		Atespace:       cmp.Or(s.OrchestratorAtespace, "factory-r-homelab-factory-orchestrator"),
		ActorTemplate:  cmp.Or(s.OrchestratorTemplate, "factory-orchestrator-v2-r5"),
		Pool:           pool,
		PoolName:       pool,
		Role:           author.FactoryOrchestratorRole,
		ModelAllowlist: modelAllowlist(model),
		Assignment: &activities.TurnAssignment{
			CLI:                cli,
			Model:              model,
			MaxLifetimeSeconds: s.MaxTurnSeconds,
			Interactive:        true,
		},
	}, func(ctx workflow.Context, turnID string, request int) error {
		in.TurnID, in.Request = turnID, request
		return workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, featureApplyOptions), f.apply.StagePortfolio, in).Get(ctx, &staged)
	}, stopWatch{
		stopped: func() bool { return f.stopped },
		pending: func() bool { return f.stopCh.Len() > 0 },
		drain:   f.drain,
	})
	if f.stopped || f.ctx.Err() != nil {
		return f.ctx.Err()
	}
	if err != nil {
		return err
	}
	ref.TurnID, ref.ManifestSHA256 = commit.TurnID, commit.ManifestSHA256
	var intents author.ReadFactoryIntentsResult
	if err := f.do(f.apply.ReadFactoryIntents, ref, &intents); err != nil {
		if kind, text := author.Refusal(err); kind != "" {
			f.note("The factory did not take your last result: " + text)
		}
		return err
	}
	if f.steers != steers {
		// The operator steered the turn after its start. Run it again with that.
		s.Due = true
		return nil
	}
	s.Notes, s.Steered = strings.TrimSpace(strings.TrimPrefix(s.Notes, notes)), false
	s.Metrics.ClusterPressure = staged.State.Metrics.ClusterPressure
	if s.PerfAsk == perfAsk {
		s.PerfAsk = nil
	}
	applied := f.applyIntents(ref, intents)
	// The turn read its own snapshot, a little later than the wake. An event during
	// the turn, or a refused intent in the notes, needs another turn.
	if applied == 0 && !s.Due && s.Notes == "" && staged.State.Fingerprint == fingerprint {
		s.LastFingerprint = fingerprint
	}
	return f.ctx.Err()
}

// applyIntents applies the intents in order. They are independent, so a refusal
// stops only its own intent, and the next turn gets the reason. It returns how many
// intents it applied.
func (f *factoryRun) applyIntents(ref author.FactoryTurnRef, turn author.ReadFactoryIntentsResult) (applied int) {
	s := &f.state
	var reserved uint64 // features that start take their envelope a little later
	for _, in := range turn.Intents {
		if f.stopped || f.ctx.Err() != nil {
			return applied
		}
		var err error
		switch in.Kind {
		case author.IntentStartFeature, author.IntentStartWorkItem:
			var started bool
			if started, err = f.start(in, reserved); started && in.Kind == author.IntentStartFeature {
				reserved += cmp.Or(in.AmountUnits, author.FeatureBudgetMicros)
			}
			if started && in.GroupKey != "" {
				f.setGroup(in)
			}
		case author.IntentTransferBudget:
			err = f.transfer(in, reserved)
		case author.IntentCancelWorkItem:
			err = f.cancelRun(in)
		case author.IntentRequestHumanChoice:
			err = f.ask(ref, in)
		case author.IntentTriageFeatureRequest:
			err = f.triage(ref, in)
		case author.IntentSetGroup:
			if !f.open(in.IssueKey) {
				err = errors.New("it has no open run and no open experiment")
			} else if !f.setGroup(in) && f.skipsSameGroup() {
				continue
			}
		}
		if err == nil {
			applied++
			continue
		}
		kind, text := author.Refusal(err)
		if kind == "" {
			workflow.GetLogger(f.ctx).Warn("an intent failed", "kind", in.Kind, "issue", in.IssueKey, "error", err)
			text = err.Error()
		}
		f.note(fmt.Sprintf("Not done, %s %s: %s", in.Kind, in.IssueKey, author.CutText(text, 300)))
	}
	s.LastDecision = author.CutText(fmt.Sprintf("%d of %d intents applied. %s", applied, len(turn.Intents), turn.Summary), 500)
	return applied
}

// skipsSameGroup reports that a set_group without a change does not count, so it
// does not ask for one more turn. Older code counts it, because the apply worker can
// roll out first, and a history of that code keeps its commands.
func (f *factoryRun) skipsSameGroup() bool {
	return workflow.GetVersion(f.ctx, "factory-orchestrator-same-group", workflow.DefaultVersion, 1) >= 1
}

func (f *factoryRun) start(in author.FactoryIntentSummary, reserved uint64) (bool, error) {
	s := &f.state
	if admissionPressure(f.ctx, s.Metrics.ClusterPressure).ShedsDelivery() {
		return false, errors.New("cluster pressure defers new delivery")
	}
	if a := f.attempts(in.IssueKey); a != nil && (a.Stopped || a.Count >= maxFactoryTries) {
		return false, errors.New("its runs ended without a delivery, so an operator must name it in a steer")
	}
	if f.active(in.IssueKey) {
		return false, errors.New("it has an open run")
	}
	limit := f.maxActive
	if f.treasury && !s.MaxActivePinned && s.Metrics.EffectiveMaxActive > limit {
		limit = min(s.Metrics.EffectiveMaxActive, limitFactoryMaxActive)
	}
	if len(s.Active) >= limit && !f.hasSlot(limit) {
		return false, fmt.Errorf("%d runs are open, and that is the limit", len(s.Active))
	}
	var res author.StartPortfolioIssueResult
	if err := f.do(f.apply.StartPortfolioIssue, author.StartPortfolioIssueInput{
		Kind: in.Kind, Binding: s.Binding, Project: s.Project, IssueKey: in.IssueKey, Areas: in.Areas, Repository: s.Repository, BaseRef: s.BaseRef,
		FactoryWorkflowID: f.workflowID, RunKey: f.request(in.IssueKey), BudgetEnabled: s.BudgetEnabled, AmountUnits: in.AmountUnits, ReservedUnits: reserved,
		AllowedOperators: s.AllowedOperators, Active: s.Active, MaxActive: f.maxActive, MaxActivePinned: s.MaxActivePinned,
	}, &res); err != nil {
		return false, err
	}
	s.Active = append(s.Active, res.Run)
	if !res.Started {
		return false, errors.New("another run has it")
	}
	if a := f.attempts(in.IssueKey); a != nil {
		a.Count++
		return true, nil
	}
	if len(s.Attempts) >= maxFactoryAttempts {
		s.Attempts = slices.Delete(s.Attempts, 0, 1)
	}
	s.Attempts = append(s.Attempts, FactoryAttempts{IssueKey: in.IssueKey, Count: 1})
	return true, nil
}

// hasSlot leaves the stalled features out of the limit. The apply worker can roll
// out first, so an older history can refuse a start after a stalled feature.
func (f *factoryRun) hasSlot(limit int) bool {
	return !author.PortfolioFull(f.state.Active, limit) &&
		workflow.GetVersion(f.ctx, "factory-orchestrator-stalled-slots", workflow.DefaultVersion, 1) >= 1
}

// transfer moves units and answers the escalation of the feature. When the pool
// cannot pay, a person decides (VAL-3).
func (f *factoryRun) transfer(in author.FactoryIntentSummary, reserved uint64) error {
	s := &f.state
	if !s.BudgetEnabled {
		return errors.New("the factory runs without a budget")
	}
	if in.IssueKey == author.PerfPoolKey || in.IssueKey == author.PoolKey {
		if f.treasury {
			return errors.New("only Treasury can transfer between pools")
		}
		if in.IssueKey == author.PerfPoolKey && reserved > 0 {
			if err := f.do(f.apply.CheckPoolReserve, author.PoolReserveInput{AmountUnits: in.AmountUnits, ReservedUnits: reserved}, nil); err != nil {
				return err
			}
		}
		return f.do(f.apply.TransferPortfolioBudget, author.TransferPortfolioBudgetInput{
			Binding: s.Binding, Project: s.Project, FromKey: in.FromKey, ToKey: in.IssueKey,
			RequestKey: f.request(in.IssueKey), AmountUnits: in.AmountUnits, Reason: in.Reason,
		}, nil)
	}
	child := in.ChildKey
	ask := FactoryEscalation{WorkflowID: FeatureWorkflowID(s.Binding, s.Project, in.IssueKey)}
	ask.FeatureKey = in.IssueKey
	if open := f.escalation(in.IssueKey); open != nil {
		ask, child = *open, open.ChildKey
	}
	key := f.request(in.IssueKey)
	err := f.do(f.apply.TransferPortfolioBudget, author.TransferPortfolioBudgetInput{
		Binding: s.Binding, Project: s.Project, FromKey: in.FromKey, ToKey: in.IssueKey, ChildKey: child,
		RequestKey: key, AmountUnits: in.AmountUnits, Reason: in.Reason,
	}, nil)
	if kind, _ := author.Refusal(err); kind == author.RefusedBudgetEmpty && in.FromKey == author.PoolKey {
		if open := f.escalation(in.IssueKey); open != nil && !open.Asked {
			f.askBudget(open, "The factory pool cannot pay for it inside the daily limit.", nil, 0)
		}
	}
	if err != nil {
		return err
	}
	f.grant(ask, FeatureBudgetGrant{RequestKey: cmp.Or(ask.RequestKey, key), AmountUnits: in.AmountUnits, Reason: in.Reason})
	if open := f.escalation(in.IssueKey); open != nil && open.RequestKey == ask.RequestKey {
		f.dropEscalation(in.IssueKey)
	}
	return nil
}

// cancelRun stops an open run of the portfolio, or the current turn of the
// orchestrator of a feature (VAL-7). The run reports its end, which takes it out
// of the portfolio. An operator must then name the issue before it starts again.
func (f *factoryRun) cancelRun(in author.FactoryIntentSummary) error {
	s := &f.state
	cancel := author.CancelChildInput{Binding: s.Binding, Project: s.Project, IssueKey: in.IssueKey, Mode: in.Mode, Reason: in.Reason}
	if at := slices.IndexFunc(s.Active, func(r author.PortfolioRun) bool { return r.IssueKey == in.IssueKey }); at >= 0 {
		cancel.ChildIssueID, cancel.Feature = s.Active[at].IssueID, s.Active[at].Kind == author.OutcomeFeature
	}
	done := false
	var err error
	if in.Mode == author.CancelAbortTurn {
		cancel.WorkflowID, cancel.Atespace = WorkItemWorkflowID(s.Binding, s.Project, in.IssueKey), defaultAuthorAtespace
		if cancel.Feature {
			cancel.WorkflowID, cancel.Atespace = FeatureWorkflowID(s.Binding, s.Project, in.IssueKey), defaultFeatureAtespace
		}
		done, err = abortChildTurn(f.apply, f.do, cancel)
	} else {
		err = f.do(f.apply.StopChild, cancel, &done)
		if err == nil && done {
			f.markStopped(in.IssueKey)
			if cancel.Feature && workflow.GetVersion(f.ctx, "drop-escalation-on-hard-stop", workflow.DefaultVersion, 1) >= 1 {
				// A stopped feature needs no budget, so no turn or person answers its ask.
				f.dropEscalation(in.IssueKey)
			}
		}
	}
	if err == nil && !done {
		return errors.New("it had nothing to stop")
	}
	return err
}

func (f *factoryRun) ask(ref author.FactoryTurnRef, in author.FactoryIntentSummary) error {
	if open := f.escalation(in.IssueKey); open != nil {
		if !open.Asked {
			f.askBudget(open, "", &ref, in.Index)
		}
		return nil
	}
	if f.active(in.IssueKey) {
		return errors.New("its own run asks for it")
	}
	return f.do(f.apply.RequestPortfolioChoice, author.RequestPortfolioChoiceInput{
		Turn: &ref, Index: in.Index, Project: f.state.Project, IssueKey: in.IssueKey, RequestKey: f.request(in.IssueKey),
	}, nil)
}

// triagesRequests keeps the commands of a history from before HOME-2825. The apply
// worker can roll out first, so a history of the old code can have a snapshot with
// requests.
func (f *factoryRun) triagesRequests() bool {
	return workflow.GetVersion(f.ctx, "factory-orchestrator-bosun-fr-v1", workflow.DefaultVersion, 1) >= 1
}

func (f *factoryRun) today() string { return workflow.Now(f.ctx).UTC().Format(time.DateOnly) }

func (f *factoryRun) admittedToday() int {
	if f.state.FRAdmittedDay != f.today() {
		return 0
	}
	return f.state.FRAdmittedCount
}

// triage applies the decision on a feature request. An admitted request is normal
// work in Todo, so the next wake checks it against the gates of a start.
func (f *factoryRun) triage(ref author.FactoryTurnRef, in author.FactoryIntentSummary) error {
	if !f.triagesRequests() {
		return errors.New("this run cannot triage feature requests yet")
	}
	s := &f.state
	var res author.TriageFeatureRequestResult
	if err := f.do(f.apply.TriageFeatureRequest, author.TriageFeatureRequestInput{
		Turn: ref, Index: in.Index, Project: s.Project, IssueKey: in.IssueKey, RequestKey: f.request(in.IssueKey), AdmittedToday: f.admittedToday(),
	}, &res); err != nil {
		return err
	}
	if res.Admitted {
		s.FRAdmittedDay, s.FRAdmittedCount = f.today(), f.admittedToday()+1
		s.Due = true
	}
	return nil
}

// --- The outcome of a delivery run. ------------------------------------------

var outcomeOptions = workflow.ActivityOptions{
	TaskQueue:              AuthorApplyTaskQueue,
	StartToCloseTimeout:    30 * time.Second,
	ScheduleToCloseTimeout: 3 * time.Minute,
	RetryPolicy:            &temporal.RetryPolicy{InitialInterval: 2 * time.Second, BackoffCoefficient: 2, MaximumInterval: time.Minute},
}

// startOutcome opens the outcome of a run that has a budget or a factory
// orchestrator. It returns nil for each other run. The meter is not a gate here:
// without an answer, the outcome also has the spend of older runs.
func startOutcome(ctx workflow.Context, in author.OutcomeInput, factoryWorkflowID string) *author.OutcomeInput {
	if (!in.BudgetEnabled && factoryWorkflowID == "") || workflow.GetVersion(ctx, "delivery-outcome", workflow.DefaultVersion, 1) < 1 {
		return nil
	}
	info := workflow.GetInfo(ctx)
	in.RunID = cmp.Or(info.FirstRunID, info.WorkflowExecution.RunID)
	if in.BudgetEnabled && info.ContinuedExecutionRunID == "" {
		var apply *author.AuthorApplyActivities
		var spend author.OutcomeSpend
		if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, outcomeOptions), apply.OutcomeBaseline, in).Get(ctx, &spend); err != nil {
			workflow.GetLogger(ctx).Warn("the spend of older runs is unknown", "issue", in.IssueKey, "error", err)
		}
		in.BaselineUnits = spend.SettledUnits
	}
	return &in
}

// recordOutcome exports the outcome and returns the settled spend. A failure
// does not change the result of the run.
func recordOutcome(ctx workflow.Context, in author.OutcomeInput) uint64 {
	ctx, cancel := workflow.NewDisconnectedContext(ctx)
	defer cancel()
	var apply *author.AuthorApplyActivities
	var spend author.OutcomeSpend
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, outcomeOptions), apply.RecordOutcome, in).Get(ctx, &spend); err != nil {
		workflow.GetLogger(ctx).Warn("the outcome was not recorded", "issue", in.IssueKey, "error", err)
	}
	return spend.SettledUnits
}

// tellOrchestrator sends an event of a run to the factory orchestrator or the perf
// orchestrator, which also reads the open runs at each wake.
func tellOrchestrator(ctx workflow.Context, workflowID, signal string, event any) {
	if workflowID == "" {
		return
	}
	ctx, cancel := workflow.NewDisconnectedContext(ctx)
	defer cancel()
	if err := workflow.SignalExternalWorkflow(ctx, workflowID, "", signal, event).Get(ctx, nil); err != nil {
		workflow.GetLogger(ctx).Warn("the orchestrator did not get the event of the run", "signal", signal, "error", err)
	}
}
