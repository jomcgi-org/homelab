package schedules

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
)

// --- Compact Temporal Activity Payloads (<= 16 KiB, payloadguard-safe) ------

// ControlPlanePassInput invokes one deterministic ScheduledPassWorkflow pass.
type ControlPlanePassInput struct {
	PassName  string   `json:"pass_name"`
	Bucket    string   `json:"bucket"`
	Cursor    string   `json:"cursor,omitempty"`
	Atespaces []string `json:"atespaces,omitempty"`
}

// ControlPlanePassResult is the compact receipt of one control-plane pass step.
type ControlPlanePassResult struct {
	PassName       string `json:"pass_name"`
	Bucket         string `json:"bucket"`
	Status         string `json:"status"`
	ItemsProcessed int    `json:"items_processed,omitempty"`
	ItemsCreated   int    `json:"items_created,omitempty"`
	ItemsSkipped   int    `json:"items_skipped,omitempty"`
	HasMore        bool   `json:"has_more,omitempty"`
	NextCursor     string `json:"next_cursor,omitempty"`
}

// PrepareAgentPassInput checks cooldown/minInterval/input readiness for a
// Systrap direct-ATE pass (8 planners, Fable, Arbiter, factory-memory-audit,
// storyboard-narrative) without placing raw prompts into Temporal history.
type PrepareAgentPassInput struct {
	PassName     string `json:"pass_name"`
	Bucket       string `json:"bucket"`
	TurnID       string `json:"turn_id"`
	TurnSequence int    `json:"turn_sequence"`
}

// PrepareAgentPassResult returns compact turn execution metadata (<= 16 KiB).
// Raw prompt text is staged out-of-band into factory-artifacts by StagePassInputs.
type PrepareAgentPassResult struct {
	Action          string   `json:"action"` // "run" or "skip"
	SkipReason      string   `json:"skip_reason,omitempty"`
	Atespace        string   `json:"atespace,omitempty"`
	ActorTemplate   string   `json:"actor_template,omitempty"`
	PoolNamespace   string   `json:"pool_namespace,omitempty"`
	Pool            string   `json:"pool,omitempty"`
	CLI             string   `json:"cli,omitempty"`
	Model           string   `json:"model,omitempty"`
	ReasoningEffort string   `json:"reasoning_effort,omitempty"`
	MaxTurnSeconds  int      `json:"max_turn_seconds,omitempty"`
	MaxTurns        int      `json:"max_turns,omitempty"`
	InputDigest     string   `json:"input_digest,omitempty"`
	TargetFiles     []string `json:"target_files,omitempty"`
	ModelAllowlist  []string `json:"model_allowlist,omitempty"`
}

// StagePassInputsInput requests staging the pass's static prompt (including
// folded tool-guidance text) and bounded input snapshot into factory-artifacts.
type StagePassInputsInput struct {
	PassName     string `json:"pass_name"`
	Bucket       string `json:"bucket"`
	TurnID       string `json:"turn_id"`
	TurnSequence int    `json:"turn_sequence"`
	InputDigest  string `json:"input_digest,omitempty"`
}

// StagePassInputsResult lists compact S3 input references staged on factory-artifacts.
type StagePassInputsResult struct {
	StagedInputs []activities.InputRef `json:"staged_inputs,omitempty"`
}

// ApplyAgentPassInput asks author-apply to verify and apply a committed agent
// pass bundle (proposals, triage actions, storyboard narrative, or audit notes).
type ApplyAgentPassInput struct {
	PassName       string `json:"pass_name"`
	Bucket         string `json:"bucket"`
	TurnID         string `json:"turn_id"`
	TurnSequence   int    `json:"turn_sequence"`
	ManifestKey    string `json:"manifest_key"`
	ManifestSHA256 string `json:"manifest_sha256"`
	Outcome        string `json:"outcome"`
}

// ApplyAgentPassResult is the compact post-apply receipt (<= 16 KiB).
type ApplyAgentPassResult struct {
	Status            string `json:"status"`
	ItemsProcessed    int    `json:"items_processed,omitempty"`
	ItemsCreated      int    `json:"items_created,omitempty"`
	ItemsSkipped      int    `json:"items_skipped,omitempty"`
	ContinueNextTurn  bool   `json:"continue_next_turn,omitempty"`
	NextSessionKey    string `json:"next_session_key,omitempty"`
	NextSessionSHA256 string `json:"next_session_sha256,omitempty"`
}

// --- Deterministic Control-Plane Collaborators ------------------------------

// GitHubReconciler performs the 10-minute GitHub reconciliation pass to recover
// missed webhook deliveries and wake drifted PRReviewWorkflows.
type GitHubReconciler interface {
	ReconcileGitHub(ctx context.Context, bucket, cursor string) (ControlPlanePassResult, error)
}

// ItsaplanReconciler performs the 10-minute itsaplan reconciliation pass
// (delegations, stops, decisions, and security-label withholding sync).
type ItsaplanReconciler interface {
	ReconcileItsaplan(ctx context.Context, bucket, cursor string) (ControlPlanePassResult, error)
}

// TLAChecker runs deterministic TLA+ model checks (hourly/daily) and files
// regression tickets on invariant violations.
type TLAChecker interface {
	RunTLAChecks(ctx context.Context, bucket string) (ControlPlanePassResult, error)
}

// SemgrepSyncer runs the periodic Semgrep + Dependabot finding sync strictly
// through the dedicated HOME-392-1 Semgrep finding route.
type SemgrepSyncer interface {
	SyncSemgrepFindings(ctx context.Context, bucket string) (ControlPlanePassResult, error)
}

// AgentPassBackend implements pass preparation, input staging into
// factory-artifacts, and post-commit application for non-INTSEC Systrap passes.
type AgentPassBackend interface {
	Prepare(ctx context.Context, spec PassSpec, in PrepareAgentPassInput) (PrepareAgentPassResult, error)
	StageInputs(ctx context.Context, spec PassSpec, in StagePassInputsInput) (StagePassInputsResult, error)
	ApplyOutcome(ctx context.Context, spec PassSpec, in ApplyAgentPassInput) (ApplyAgentPassResult, error)
}

// PassActivities bundles the Temporal Activity handlers for ScheduledPassWorkflow
// control-plane passes and non-INTSEC Systrap agent passes.
type PassActivities struct {
	GitHubReconciler   GitHubReconciler
	ItsaplanReconciler ItsaplanReconciler
	OrphanSweeper      *OrphanSweeper
	DefaultAtespaces   []string
	SessionMerges      *SessionMergeScanner
	EscapedDefects     *EscapeDefectScanner
	SyncOutcomes       func(context.Context, string) (string, error)
	FixVerdicts        *FixVerdictRunner
	TLAChecker         TLAChecker
	SemgrepSyncer      SemgrepSyncer
	ClusterIncidents   *ClusterIncidentResponder
	AgentBackend       AgentPassBackend
}

// ExecuteControlPlanePass dispatches one deterministic control-plane pass.
func (a *PassActivities) ExecuteControlPlanePass(ctx context.Context, in ControlPlanePassInput) (ControlPlanePassResult, error) {
	name := strings.TrimSpace(in.PassName)
	if name == "" {
		return ControlPlanePassResult{}, errors.New("control-plane pass: pass_name is required")
	}
	spec, ok := LookupPass(name)
	if !ok {
		return ControlPlanePassResult{}, fmt.Errorf("control-plane pass: unknown pass %q", name)
	}
	if spec.Mode != PassModeControlPlane {
		return ControlPlanePassResult{}, fmt.Errorf("control-plane pass: %q has mode %q, not %q", spec.Name, spec.Mode, PassModeControlPlane)
	}

	switch spec.Name {
	case PassGitHubReconcile:
		if a.GitHubReconciler == nil {
			return ControlPlanePassResult{}, errors.New("github-reconcile: reconciler not configured")
		}
		res, err := a.GitHubReconciler.ReconcileGitHub(ctx, in.Bucket, in.Cursor)
		if err != nil {
			return ControlPlanePassResult{}, err
		}
		res.PassName, res.Bucket = spec.Name, in.Bucket
		if res.Status == "" {
			res.Status = "completed"
		}
		return res, nil

	case PassItsaplanReconcile:
		if a.ItsaplanReconciler == nil {
			return ControlPlanePassResult{}, errors.New("itsaplan-reconcile: reconciler not configured")
		}
		res, err := a.ItsaplanReconciler.ReconcileItsaplan(ctx, in.Bucket, in.Cursor)
		if err != nil {
			return ControlPlanePassResult{}, err
		}
		res.PassName, res.Bucket = spec.Name, in.Bucket
		if res.Status == "" {
			res.Status = "completed"
		}
		return res, nil

	case PassOrphanSweep:
		if a.OrphanSweeper == nil {
			return ControlPlanePassResult{}, errors.New("orphan-sweep: sweeper not configured")
		}
		spaces := in.Atespaces
		if len(spaces) == 0 {
			spaces = a.DefaultAtespaces
		}
		sweepRes, err := a.OrphanSweeper.Sweep(ctx, OrphanSweepInput{Atespaces: spaces})
		if err != nil {
			return ControlPlanePassResult{}, err
		}
		return ControlPlanePassResult{
			PassName:       spec.Name,
			Bucket:         in.Bucket,
			Status:         "completed",
			ItemsProcessed: sweepRes.ActorsInspected,
			ItemsCreated:   sweepRes.OrphansDeleted,
			ItemsSkipped:   sweepRes.SeedsSkipped + sweepRes.ActiveKept + sweepRes.GraceSkipped,
		}, nil

	case PassSessionMergeCloses:
		if a.SessionMerges == nil {
			return ControlPlanePassResult{}, errors.New("session-merge-closes: scanner not configured")
		}
		scanRes, err := a.SessionMerges.Scan(ctx)
		if err != nil {
			return ControlPlanePassResult{}, err
		}
		return ControlPlanePassResult{
			PassName:       spec.Name,
			Bucket:         in.Bucket,
			Status:         "completed",
			ItemsProcessed: scanRes.PRsScanned,
			ItemsCreated:   scanRes.IssuesClosed + scanRes.FollowupsFiled,
			ItemsSkipped:   scanRes.FactorySkipped + scanRes.IssuesSkipped,
		}, nil

	case PassEscapedDefectScan:
		if a.EscapedDefects == nil {
			return ControlPlanePassResult{}, errors.New("escaped-defect-scan: scanner not configured")
		}
		if a.SyncOutcomes != nil && in.Cursor != "scanning" {
			next, err := a.SyncOutcomes(ctx, in.Cursor)
			if errors.Is(err, ErrEscapeRateLimited) {
				return ControlPlanePassResult{PassName: spec.Name, Bucket: in.Bucket, Status: "completed"}, nil
			}
			if err != nil {
				return ControlPlanePassResult{}, err
			}
			if next != "" {
				return ControlPlanePassResult{PassName: spec.Name, Bucket: in.Bucket, Status: "completed", NextCursor: next, HasMore: true}, nil
			}
		}
		escRes, err := a.EscapedDefects.Scan(ctx)
		if err != nil {
			return ControlPlanePassResult{}, err
		}
		return ControlPlanePassResult{
			PassName:       spec.Name,
			Bucket:         in.Bucket,
			Status:         "completed",
			ItemsProcessed: escRes.PagesScanned,
			ItemsCreated:   escRes.FindingsRecorded,
			ItemsSkipped:   escRes.PartialScans,
			HasMore:        escRes.HasMore,
			NextCursor:     "scanning",
		}, nil

	case PassFixVerdicts:
		if a.FixVerdicts == nil {
			return ControlPlanePassResult{}, errors.New("fix-verdicts: runner not configured")
		}
		fixRes, err := a.FixVerdicts.Step(ctx)
		if err != nil {
			return ControlPlanePassResult{}, err
		}
		return ControlPlanePassResult{
			PassName:       spec.Name,
			Bucket:         in.Bucket,
			Status:         "completed",
			ItemsProcessed: fixRes.Checked,
			ItemsCreated:   fixRes.Decided + fixRes.Commented + fixRes.Observing + fixRes.Extended,
			ItemsSkipped:   fixRes.Dropped,
		}, nil

	case PassTLAChecks:
		if a.TLAChecker == nil {
			return ControlPlanePassResult{}, errors.New("tla-checks: checker not configured")
		}
		res, err := a.TLAChecker.RunTLAChecks(ctx, in.Bucket)
		if err != nil {
			return ControlPlanePassResult{}, err
		}
		res.PassName, res.Bucket = spec.Name, in.Bucket
		if res.Status == "" {
			res.Status = "completed"
		}
		return res, nil

	case PassSemgrepSync:
		if a.SemgrepSyncer == nil {
			return ControlPlanePassResult{}, errors.New("semgrep-sync: syncer not configured")
		}
		res, err := a.SemgrepSyncer.SyncSemgrepFindings(ctx, in.Bucket)
		if err != nil {
			return ControlPlanePassResult{}, err
		}
		res.PassName, res.Bucket = spec.Name, in.Bucket
		if res.Status == "" {
			res.Status = "completed"
		}
		return res, nil

	case PassClusterOperatorIncident:
		if a.ClusterIncidents == nil {
			// A worker without Prometheus or a tracker sees no incident.
			return ControlPlanePassResult{PassName: spec.Name, Bucket: in.Bucket, Status: "skipped:not_configured"}, nil
		}
		res, err := a.ClusterIncidents.Respond(ctx, spec)
		if err != nil {
			return ControlPlanePassResult{}, err
		}
		res.PassName, res.Bucket = spec.Name, in.Bucket
		return res, nil

	default:
		return ControlPlanePassResult{}, fmt.Errorf("control-plane pass: unhandled pass %q", spec.Name)
	}
}

// PrepareAgentPass resolves pass defaults and checks cooldown/minInterval before
// launching a non-INTSEC Systrap direct-ATE actor.
func (a *PassActivities) PrepareAgentPass(ctx context.Context, in PrepareAgentPassInput) (PrepareAgentPassResult, error) {
	spec, ok := LookupPass(in.PassName)
	if !ok {
		return PrepareAgentPassResult{}, fmt.Errorf("prepare agent pass: unknown pass %q", in.PassName)
	}
	if spec.Mode != PassModeAgent || spec.Namespace != roles.NamespaceFactory || spec.Atespace == AtespaceIntsec {
		return PrepareAgentPassResult{}, fmt.Errorf("prepare agent pass: pass %q is not a factory agent pass", spec.Name)
	}
	if a.AgentBackend != nil {
		return a.AgentBackend.Prepare(ctx, spec, in)
	}
	var modelAllow []string
	if spec.Model != "" {
		modelAllow = []string{spec.Model}
	}
	return PrepareAgentPassResult{
		Action:          "run",
		Atespace:        spec.Atespace,
		ActorTemplate:   spec.ActorTemplate,
		PoolNamespace:   spec.PoolNamespace,
		Pool:            spec.Pool,
		CLI:             spec.CLI,
		Model:           spec.Model,
		ReasoningEffort: spec.ReasoningEffort,
		MaxTurnSeconds:  spec.MaxTurnSeconds,
		MaxTurns:        spec.MaxTurns,
		ModelAllowlist:  modelAllow,
	}, nil
}

// StagePassInputs stages the pass prompt and input snapshot into factory-artifacts.
func (a *PassActivities) StagePassInputs(ctx context.Context, in StagePassInputsInput) (StagePassInputsResult, error) {
	spec, ok := LookupPass(in.PassName)
	if !ok {
		return StagePassInputsResult{}, fmt.Errorf("stage pass inputs: unknown pass %q", in.PassName)
	}
	if spec.Mode != PassModeAgent || spec.Namespace != roles.NamespaceFactory || spec.Atespace == AtespaceIntsec {
		return StagePassInputsResult{}, fmt.Errorf("stage pass inputs: pass %q is not a factory agent pass", spec.Name)
	}
	if a.AgentBackend == nil {
		return StagePassInputsResult{}, errors.New("stage pass inputs: agent backend not configured")
	}
	return a.AgentBackend.StageInputs(ctx, spec, in)
}

// ApplyAgentPassOutcome verifies and applies a committed non-INTSEC agent bundle.
func (a *PassActivities) ApplyAgentPassOutcome(ctx context.Context, in ApplyAgentPassInput) (ApplyAgentPassResult, error) {
	spec, ok := LookupPass(in.PassName)
	if !ok {
		return ApplyAgentPassResult{}, fmt.Errorf("apply agent pass: unknown pass %q", in.PassName)
	}
	if spec.Mode != PassModeAgent || spec.Namespace != roles.NamespaceFactory || spec.Atespace == AtespaceIntsec {
		return ApplyAgentPassResult{}, fmt.Errorf("apply agent pass: pass %q is not a factory agent pass", spec.Name)
	}
	if a.AgentBackend == nil {
		return ApplyAgentPassResult{}, errors.New("apply agent pass: agent backend not configured")
	}
	return a.AgentBackend.ApplyOutcome(ctx, spec, in)
}

// --- Temporal Schedule Reconciliation (ReconcileSchedules) ------------------

// ScheduleHandle is the minimal subset of Temporal's client.ScheduleHandle used
// by ReconcileSchedules so callers can pass a real SDK client or a unit fake.
type ScheduleHandle interface {
	Describe(ctx context.Context) (*client.ScheduleDescription, error)
	Update(ctx context.Context, options client.ScheduleUpdateOptions) error
	Delete(ctx context.Context) error
}

// ScheduleClient is the minimal subset of Temporal's client.ScheduleClient used
// by ReconcileSchedules.
type ScheduleClient interface {
	Create(ctx context.Context, options client.ScheduleOptions) (ScheduleHandle, error)
	GetHandle(ctx context.Context, scheduleID string) ScheduleHandle
}

// temporalScheduleClientAdapter adapts the real Temporal SDK client.ScheduleClient
// to ScheduleClient.
type temporalScheduleClientAdapter struct {
	inner client.ScheduleClient
}

// WrapTemporalScheduleClient wraps a real Temporal SDK client.ScheduleClient for
// use with ReconcileSchedules.
func WrapTemporalScheduleClient(sc client.ScheduleClient) ScheduleClient {
	if sc == nil {
		return nil
	}
	return temporalScheduleClientAdapter{inner: sc}
}

func (a temporalScheduleClientAdapter) Create(ctx context.Context, options client.ScheduleOptions) (ScheduleHandle, error) {
	return a.inner.Create(ctx, options)
}

func (a temporalScheduleClientAdapter) GetHandle(ctx context.Context, scheduleID string) ScheduleHandle {
	return a.inner.GetHandle(ctx, scheduleID)
}

// ScheduleWorkflowArg is the compact workflow argument embedded in each
// Temporal Schedule action (strictly <= 16 KiB, zero raw prompts).
type ScheduleWorkflowArg struct {
	PassName        string   `json:"pass_name"`
	Bucket          string   `json:"bucket"`
	Mode            string   `json:"mode"`
	Namespace       string   `json:"namespace"`
	ApplyTaskQueue  string   `json:"apply_task_queue,omitempty"`
	Atespace        string   `json:"atespace,omitempty"`
	ActorTemplate   string   `json:"actor_template,omitempty"`
	PoolNamespace   string   `json:"pool_namespace,omitempty"`
	Pool            string   `json:"pool,omitempty"`
	CLI             string   `json:"cli,omitempty"`
	Model           string   `json:"model,omitempty"`
	ReasoningEffort string   `json:"reasoning_effort,omitempty"`
	ModelAllowlist  []string `json:"model_allowlist,omitempty"`
	MaxTurnSeconds  int      `json:"max_turn_seconds,omitempty"`
	MaxTurns        int      `json:"max_turns,omitempty"`
}

// ReconcileSchedulesOptions configures ReconcileSchedules.
type ReconcileSchedulesOptions struct {
	// Namespace enforces trust-domain isolation ("factory" or "factory-intsec"):
	// ReconcileSchedules refuses any pass belonging to a different namespace.
	Namespace    string
	WorkflowName string
	Paused       bool
	PausedPasses []string
	Passes       []PassSpec
}

// ReconcileSchedulesResult reports how many Temporal Schedules were created or
// updated, and which passes stay paused because a person paused them.
type ReconcileSchedulesResult struct {
	Created        int
	Updated        int
	Retired        []string // the passes whose schedules it deleted
	PausedByPerson []string
}

// managedNote starts the note of each schedule that ReconcileSchedules wrote. A
// person who pauses a schedule in Temporal replaces it with a reason.
const managedNote = "Managed by Factory v2 ReconcileSchedules"

// The time after which Temporal ends a run that no worker can go on with. A
// schedule starts no run during another one, so a stuck run stops its pass. A
// turn waits up to 24 hours for its preparation and again for its apply.
const (
	turnRunTimeout         = 72 * time.Hour
	controlPlaneRunTimeout = time.Hour
)

// pausedByPerson reports a pause that is not of ReconcileSchedules.
func pausedByPerson(state *client.ScheduleState) bool {
	return state != nil && state.Paused && !strings.HasPrefix(state.Note, managedNote)
}

// ReconcileSchedules idempotently upserts a Temporal Schedule for every pass in
// opts.Passes (defaulting to PassesForNamespace(opts.Namespace)). It strictly
// refuses cross-namespace schedules so factory and factory-intsec stay isolated.
// A schedule that a person paused stays paused.
func ReconcileSchedules(ctx context.Context, sc ScheduleClient, opts ReconcileSchedulesOptions) (ReconcileSchedulesResult, error) {
	if sc == nil {
		return ReconcileSchedulesResult{}, errors.New("reconcile schedules: schedule client is required")
	}
	ns := strings.TrimSpace(opts.Namespace)
	if ns != roles.NamespaceFactory && ns != roles.NamespaceFactoryIntsec {
		return ReconcileSchedulesResult{}, fmt.Errorf("reconcile schedules: unsupported namespace %q", ns)
	}
	wfName := strings.TrimSpace(opts.WorkflowName)
	if wfName == "" {
		wfName = "ScheduledPassWorkflow"
	}

	passes := opts.Passes
	if len(passes) == 0 {
		passes = PassesForNamespace(ns)
	}

	var res ReconcileSchedulesResult
	for _, spec := range passes {
		if spec.Namespace != ns {
			return res, fmt.Errorf("reconcile schedules: pass %q belongs to namespace %q, refusing cross-namespace upsert in %q", spec.Name, spec.Namespace, ns)
		}
		if ns == roles.NamespaceFactoryIntsec && spec.Atespace != AtespaceIntsec {
			return res, fmt.Errorf("reconcile schedules: intsec pass %q has non-intsec atespace %q", spec.Name, spec.Atespace)
		}
		if ns == roles.NamespaceFactory && spec.Atespace == AtespaceIntsec {
			return res, fmt.Errorf("reconcile schedules: factory pass %q cannot target atespace %q", spec.Name, AtespaceIntsec)
		}

		paused := opts.Paused || spec.DefaultPaused || slices.Contains(opts.PausedPasses, spec.Name)
		schedOpts := buildScheduleOptions(spec, wfName, paused)
		if paused {
			reason := spec.PauseReason
			if reason == "" {
				reason = "worker_config"
			}
			if slices.Contains(opts.PausedPasses, spec.Name) && spec.Name == PassItsaplanReconcile {
				reason = "factory_orchestrator_enabled"
			}
			schedOpts.Note += " paused=" + reason
		}
		handle := sc.GetHandle(ctx, schedOpts.ID)
		_, descErr := handle.Describe(ctx)
		switch {
		case descErr == nil:
			keepsPause := false
			if err := handle.Update(ctx, client.ScheduleUpdateOptions{
				DoUpdate: func(input client.ScheduleUpdateInput) (*client.ScheduleUpdate, error) {
					sched := input.Description.Schedule
					sched.Spec = &schedOpts.Spec
					sched.Action = schedOpts.Action
					sched.Policy = &client.SchedulePolicies{
						Overlap: schedOpts.Overlap,
					}
					if keepsPause = pausedByPerson(sched.State); !keepsPause {
						if sched.State == nil {
							sched.State = &client.ScheduleState{}
						}
						sched.State.Paused = paused
						sched.State.Note = schedOpts.Note
					}
					return &client.ScheduleUpdate{Schedule: &sched}, nil
				},
			}); err != nil {
				return res, fmt.Errorf("update schedule %q: %w", schedOpts.ID, err)
			}
			res.Updated++
			if keepsPause {
				res.PausedByPerson = append(res.PausedByPerson, spec.Name)
			}

		case isNotFoundErr(descErr):
			if _, err := sc.Create(ctx, schedOpts); err != nil {
				return res, fmt.Errorf("create schedule %q: %w", schedOpts.ID, err)
			}
			res.Created++

		default:
			return res, fmt.Errorf("describe schedule %q: %w", schedOpts.ID, descErr)
		}
	}
	if len(opts.Passes) > 0 {
		return res, nil
	}
	for _, name := range retiredPasses[ns] {
		id := PassSpec{Name: name}.ScheduleID()
		err := sc.GetHandle(ctx, id).Delete(ctx)
		if isNotFoundErr(err) {
			continue
		}
		if err != nil {
			return res, fmt.Errorf("delete retired schedule %q: %w", id, err)
		}
		res.Retired = append(res.Retired, name)
	}
	return res, nil
}

func buildScheduleOptions(spec PassSpec, wfName string, paused bool) client.ScheduleOptions {
	var specCfg client.ScheduleSpec
	if spec.Cron != "" {
		specCfg.CronExpressions = []string{spec.Cron}
	} else if spec.Interval > 0 {
		specCfg.Intervals = []client.ScheduleIntervalSpec{{Every: spec.Interval}}
	}
	var modelAllow []string
	if spec.Model != "" {
		modelAllow = []string{spec.Model}
	}
	arg := ScheduleWorkflowArg{
		PassName:        spec.Name,
		Bucket:          "scheduled",
		Mode:            string(spec.Mode),
		Namespace:       spec.Namespace,
		ApplyTaskQueue:  spec.ApplyTaskQueue,
		Atespace:        spec.Atespace,
		ActorTemplate:   spec.ActorTemplate,
		PoolNamespace:   spec.PoolNamespace,
		Pool:            spec.Pool,
		CLI:             spec.CLI,
		Model:           spec.Model,
		ReasoningEffort: spec.ReasoningEffort,
		ModelAllowlist:  modelAllow,
		MaxTurnSeconds:  spec.MaxTurnSeconds,
		MaxTurns:        spec.MaxTurns,
	}
	runTimeout := turnRunTimeout
	if spec.Mode == PassModeControlPlane {
		runTimeout = controlPlaneRunTimeout
	}
	return client.ScheduleOptions{
		ID:      spec.ScheduleID(),
		Spec:    specCfg,
		Overlap: enumspb.SCHEDULE_OVERLAP_POLICY_SKIP,
		Paused:  paused,
		Note:    fmt.Sprintf(managedNote+" (pass=%s namespace=%s)", spec.Name, spec.Namespace),
		Action: &client.ScheduleWorkflowAction{
			ID:                 spec.WorkflowIDPrefix(),
			Workflow:           wfName,
			Args:               []any{arg},
			TaskQueue:          spec.RunnerTaskQueue,
			WorkflowRunTimeout: runTimeout,
		},
	}
}

func isNotFoundErr(err error) bool {
	var nf *serviceerror.NotFound
	return errors.As(err, &nf)
}
