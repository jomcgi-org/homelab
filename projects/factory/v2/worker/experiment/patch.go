// invariant: FACT-10
// invariant: HOME-2806-1
// invariant: HOME-2849-1

package experiment

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

// The dedicated evaluator zone. Its actors hold no credential (OPT-1).
const (
	EvaluatorAtespace      = activities.EvaluatorAtespace
	EvaluatorPool          = "evaluator-v2"
	EvaluatorPoolNamespace = "substrate-evaluator-v2"
)

// The zone of the evaluator that replays reviews with a live model. Its actors
// have a route to factory-broker, so no offline contract runs there.
const (
	ReplayEvaluatorAtespace      = activities.ReplayEvaluatorAtespace
	ReplayEvaluatorPool          = "replay-evaluator-v2"
	ReplayEvaluatorPoolNamespace = "substrate-replay-evaluator-v2"
)

// ReplayConcurrency is the number of pull requests that one replay turn reviews
// at the same time. replay_runner.py has the same default.
const ReplayConcurrency = 4

// Types of the non-retryable errors of EvaluateCandidatePatch, besides
// RejectedImmutableEdit. None of them is a decision about the candidate.
const (
	InvalidEvaluation   = "InvalidEvaluation"
	InvalidPatchBundle  = "InvalidPatchBundle"
	EvaluatorTurnFailed = "EvaluatorTurnFailed"
)

// explorerRef satisfies VerifyBundle. An explorer bundle advertises HEAD.
const explorerRef = "refs/heads/factory/experiment-candidate"

// EvaluatorTurn is one evaluator actor to run.
type EvaluatorTurn struct {
	TurnID         string
	ActorTemplate  string
	BaseSHA        string
	Command        []string
	MaxTurnSeconds int
	// BrokerReplay runs the turn in the replay zone. Its grant lets it call only
	// Model, and spend at most MaxSpendMicros.
	BrokerReplay   bool
	Model          string
	MaxSpendMicros int64
	// Stage uploads the inputs. A turn that has started takes no more inputs, so
	// the runner calls Stage only before it starts the turn.
	Stage func(ctx context.Context) ([]activities.InputRef, error)
}

// EvaluatorRunner runs one turn in the evaluator zone and returns the SHA-256 of
// its committed manifest. A second call with the same turn ID returns the result
// of the first turn, so a retry of the activity does not run the turn again. A
// turn that failed stays failed: a workflow must use a new evaluation ID.
type EvaluatorRunner interface {
	RunEvaluatorTurn(ctx context.Context, turn EvaluatorTurn) (manifestSHA256 string, err error)
}

// Activities are the experiment activities of author-apply.
type Activities struct {
	Artifacts author.AuthorArtifactsStore
	Runner    EvaluatorRunner
	Ledger    Ledger                        // the contract, the log and the best commits
	Author    *author.AuthorApplyActivities // builds the baseline bundle and publishes
	Budget    BudgetReader                  // broker-meter, which measures a replay
	// MeterSettle is the wait between two reads of the grant after a replay. The
	// broker can settle the last call after the turn ends. Zero accepts the first
	// grant without an open call.
	MeterSettle time.Duration
}

// BudgetReader reads the replay account of an experiment.
type BudgetReader interface {
	GetExperimentBudgetBalance(ctx context.Context, in author.ExperimentBudget) (author.BudgetBalance, error)
}

// EvaluateCandidatePatchInput names a committed explorer turn and the contract
// that judges it.
type EvaluateCandidatePatchInput struct {
	// EvaluationID is unique for each trial, and it prefixes the evaluator turns.
	EvaluationID string `json:"evaluation_id"`
	// ContractPath and ContractYAML are the contract as it is on main.
	ContractPath  string `json:"contract_path"`
	ContractYAML  string `json:"contract_yaml"`
	ActorTemplate string `json:"actor_template"`
	// ExpID names the ledger, and BudgetPool the parent account. Only a replay
	// needs them.
	ExpID      string `json:"exp_id,omitempty"`
	BudgetPool string `json:"budget_pool,omitempty"`

	ExplorerTurnID         string `json:"explorer_turn_id"`
	ExplorerManifestSHA256 string `json:"explorer_manifest_sha256"`

	Trial        int                `json:"trial"`
	Explorer     string             `json:"explorer"`
	Hypothesis   string             `json:"hypothesis"`
	Microdollars int64              `json:"microdollars"`
	BestSHA      string             `json:"best_sha"`
	BestMetrics  map[string]float64 `json:"best_metrics"`
}

var evaluationIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,79}$`)

// EvaluateCandidatePatch checks a candidate in a bare repository without hooks,
// and only then starts an evaluator actor for each stage (OPT-2, OPT-3).
func (a *Activities) EvaluateCandidatePatch(ctx context.Context, in EvaluateCandidatePatchInput) (Result, error) {
	if a.Artifacts == nil || a.Runner == nil {
		return Result{}, errors.New("evaluate candidate patch: artifacts store or evaluator runner is not configured")
	}
	contract, err := in.contract()
	if err != nil {
		return Result{}, fault(InvalidEvaluation, err)
	}
	manifest, blobs, err := verifyTurn(ctx, a.Artifacts, in.ExplorerTurnID, in.ExplorerManifestSHA256, InvalidPatchBundle)
	if err != nil {
		return Result{}, err
	}
	base, _, err := a.Artifacts.GetBlob(ctx, in.ExplorerTurnID, "base.bundle")
	if errors.Is(err, conflict.ErrNotFound) {
		return Result{}, fault(InvalidPatchBundle, errors.New("the explorer turn has no base.bundle"))
	}
	if err != nil {
		return Result{}, fmt.Errorf("fetch base.bundle of turn %s: %w", in.ExplorerTurnID, err)
	}
	return a.evaluatePatch(ctx, contract, in, manifest, base, blobs["patch.bundle"], nil)
}

// evaluatePatch checks the patch on in.BestSHA, which is the commit of base, and
// evaluates it.
func (a *Activities) evaluatePatch(ctx context.Context, contract Contract, in EvaluateCandidatePatchInput, manifest review.TurnManifest, base, patch []byte, history *trialHistory) (Result, error) {
	trial := Trial{
		Number: in.Trial, Explorer: in.Explorer, BaseSHA: in.BestSHA, Hypothesis: in.Hypothesis,
		Microdollars: in.Microdollars, BestMetrics: in.BestMetrics,
	}
	verified, err := checkPatch(ctx, contract, manifest, base, patch, in.BestSHA, history)
	if err != nil {
		return Result{}, err
	}
	trial.CandidateSHA = verified.HeadSHA
	if err := trial.validate(contract.BenchmarkGate); err != nil {
		return Result{}, fault(InvalidEvaluation, err)
	}
	return EvaluateCandidate(ctx, contract, trial, &actorEvaluator{
		acts: a, contract: contract, trial: trial, in: in, base: base, patch: patch, history: history,
	})
}

// checkPatch verifies the bundle and its paths before any evaluator actor (OPT-2).
func checkPatch(ctx context.Context, contract Contract, manifest review.TurnManifest, base, patch []byte, baseSHA string, history *trialHistory) (*author.VerifiedBundle, error) {
	req := author.BundleVerifyRequest{
		BaseBundle: base, PatchBundle: patch, Manifest: manifest, ExpectedBaseSHA: baseSHA, ExpectedRef: explorerRef,
	}
	if history != nil {
		history.diff = nil // on a rebase, keep the change against the new best
		req.Diff = history
	}
	verified, err := author.VerifyBundle(ctx, req)
	if err != nil {
		if history != nil {
			history.diff = nil // discard partial output from a failed git command
		}
		if ctx.Err() != nil {
			return nil, err
		}
		return nil, fault(InvalidPatchBundle, err)
	}
	return verified, ValidatePatchPaths(contract, touchedPaths(verified))
}

func (in EvaluateCandidatePatchInput) contract() (Contract, error) {
	switch {
	case !evaluationIDRE.MatchString(in.EvaluationID):
		return Contract{}, fmt.Errorf("evaluation_id %q is not valid", in.EvaluationID)
	case strings.TrimSpace(in.ActorTemplate) == "":
		return Contract{}, errors.New("actor_template is required")
	case strings.TrimSpace(in.ExplorerTurnID) == "" || in.ExplorerManifestSHA256 == "":
		return Contract{}, errors.New("explorer_turn_id and explorer_manifest_sha256 are required")
	case in.Trial < 1 || in.Microdollars < 0:
		return Contract{}, errors.New("trial must be positive and microdollars must not be negative")
	}
	if err := checkRelativePath(in.ContractPath); err != nil {
		return Contract{}, fmt.Errorf("contract_path: %w", err)
	}
	c, err := ParseContract([]byte(in.ContractYAML))
	if err != nil {
		return Contract{}, err
	}
	// A candidate cannot change the contract that judges it.
	c.ImmutablePaths = append(c.ImmutablePaths, in.ContractPath)
	return c, nil
}

// touchedPaths lists each path that the patch adds, changes, deletes or renames.
// VerifiedBundle.ChangedFilePaths omits deleted files and old names.
func touchedPaths(v *author.VerifiedBundle) []string {
	var paths []string
	for _, f := range v.ChangedFiles {
		paths = append(paths, f.Path)
		if f.PreviousPath != "" {
			paths = append(paths, f.PreviousPath)
		}
	}
	return paths
}

func fault(kind string, err error) error {
	return temporal.NewNonRetryableApplicationError(author.CutText(err.Error(), 1000), kind, nil)
}

// verifyTurn reads the committed manifest of a turn and each artifact in it. It
// accepts only a turn that ended cleanly and whose digests all match (FACT-10).
// A read that fails can be tried again; other faults have the type kind. The
// names of the returned artifacts have no wake directory.
func verifyTurn(ctx context.Context, store author.AuthorArtifactsStore, turnID, manifestSHA256, kind string) (review.TurnManifest, map[string][]byte, error) {
	var m review.TurnManifest
	refuse := func(format string, args ...any) (review.TurnManifest, map[string][]byte, error) {
		return review.TurnManifest{}, nil, fault(kind, fmt.Errorf("turn %s: "+format, append([]any{turnID}, args...)...))
	}
	get := func(name string) ([]byte, error) {
		data, _, err := store.GetBlob(ctx, turnID, name)
		if errors.Is(err, conflict.ErrNotFound) {
			return nil, fault(kind, fmt.Errorf("turn %s: %s is missing", turnID, name))
		}
		if err != nil {
			return nil, fmt.Errorf("fetch %s of turn %s: %w", name, turnID, err)
		}
		return data, nil
	}

	dir, err := wakeDir(ctx, store, turnID, manifestSHA256)
	if err != nil {
		return m, nil, err
	}
	raw, err := get(dir + "manifest.json")
	if err != nil {
		return m, nil, err
	}
	if !strings.EqualFold(digest(raw), manifestSHA256) {
		return refuse("the manifest does not match its committed digest")
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return refuse("parse the manifest: %w", err)
	}
	switch {
	case m.TurnID != turnID:
		return refuse("the manifest is of turn %q", m.TurnID)
	case m.TimedOut:
		return refuse("the turn timed out")
	case m.ExitCode != 0:
		return refuse("the turn ended with code %d", m.ExitCode)
	}
	blobs := make(map[string][]byte, len(m.Artifacts))
	for _, entry := range m.Artifacts {
		name, ok := strings.CutPrefix(entry.Name, dir)
		if _, twice := blobs[name]; twice || !ok || name == "" {
			return refuse("the manifest has a bad artifact name %q", entry.Name)
		}
		data, err := get(entry.Name)
		if err != nil {
			return review.TurnManifest{}, nil, err
		}
		if !strings.EqualFold(digest(data), entry.SHA256) || int64(len(data)) != entry.Size {
			return refuse("%s does not match its digest", entry.Name)
		}
		blobs[name] = data
	}
	return m, blobs, nil
}

// wakeDir is the directory of a commit in the blobs of a resident turn, such as
// wakes/0002/. It is empty for a turn with one commit.
func wakeDir(ctx context.Context, store author.AuthorArtifactsStore, turnID, manifestSHA256 string) (string, error) {
	reader, ok := store.(author.GrantReader)
	if !ok {
		return "", nil
	}
	grant, err := reader.TurnGrant(ctx, turnID)
	if err != nil {
		return "", fmt.Errorf("read the grant of turn %s: %w", turnID, err)
	}
	for _, b := range grant.Blobs {
		if wake, ok := activities.WakePrefix(b.Name); ok && strings.EqualFold(b.SHA256, manifestSHA256) {
			return wake, nil
		}
	}
	return "", nil
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// actorEvaluator runs each stage in its own actor of the evaluator zone.
type actorEvaluator struct {
	acts     *Activities
	contract Contract
	trial    Trial
	in       EvaluateCandidatePatchInput
	base     []byte
	patch    []byte
	history  *trialHistory
}

func (e *actorEvaluator) Gate1(ctx context.Context) (Gate1Report, error) {
	gate := e.contract.CorrectnessGate
	var report Gate1Report
	err := e.run(ctx, "gate1", evaluation.Plan{
		Stage: evaluation.StageGate1, TimeoutS: gate.TimeoutS, Checks: gate.Checks,
	}, gate.TimeoutS, evaluation.Gate1Blob, &report)
	return report, err
}

func (e *actorEvaluator) Measure(ctx context.Context, order []evaluation.Arm) (MetricReport, error) {
	gate := e.contract.BenchmarkGate
	stage := "gate2"
	if len(order) > 1 {
		stage = "confirm"
	}
	plan := evaluation.Plan{
		Stage: evaluation.StageGate2, TimeoutS: gate.TimeoutS, Order: order, Cmd: gate.Cmd, Metrics: e.contract.printedMetrics(),
	}
	var report MetricReport
	var err error
	if e.contract.Evaluator.IsBrokerReplay() {
		report, err = e.replay(ctx, stage, plan)
	} else {
		err = e.run(ctx, stage, plan, gate.TimeoutS*len(order), evaluation.MetricBlob, &report)
	}
	if err == nil && e.history != nil {
		e.history.metrics(gate, stage, report)
	}
	return report, err
}

// turnID names the turn of a stage. broker-meter reads the account of a replay
// turn from its end.
func (e *actorEvaluator) turnID(stage string) string {
	id := e.in.EvaluationID + "-" + stage
	if e.contract.Evaluator.IsBrokerReplay() {
		id += e.replayBudget().TurnSuffix()
	}
	return id
}

func (e *actorEvaluator) run(ctx context.Context, stage string, plan evaluation.Plan, workSeconds int, blob string, out any) error {
	replay := e.contract.Evaluator
	plan.Schema, plan.BaseSHA, plan.CandidateSHA = evaluation.PlanSchema, e.trial.BaseSHA, e.trial.CandidateSHA
	if replay.IsBrokerReplay() {
		plan.BrokerReplay, plan.ReplayModel = true, replay.Model
	}
	var holdout []byte
	if h := replay.Holdout; h != nil && plan.Stage == evaluation.StageGate1 {
		pin, err := e.acts.need(ctx, e.in.ExpID, holdoutPin)
		if err != nil {
			return err
		}
		holdout, err = e.acts.readHoldout(ctx, h)
		if err != nil {
			return err
		}
		if digest(holdout) != string(pin) {
			return fault(InvalidContract, fmt.Errorf("changed package %s/%s.tar", holdoutID, h.Name))
		}
		plan.HoldoutSHA256, plan.HoldoutMaxPRs = string(pin), h.MaxPRs
	}
	if err := plan.Validate(); err != nil {
		return fault(InvalidEvaluation, err)
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	turn := EvaluatorTurn{
		TurnID: e.turnID(stage), ActorTemplate: e.in.ActorTemplate, BaseSHA: e.trial.BaseSHA,
		Command:        []string{"turn-agent", evaluation.Subcommand, string(raw)},
		MaxTurnSeconds: workSeconds + turnOverheadSeconds,
		BrokerReplay:   plan.BrokerReplay, Model: plan.ReplayModel, MaxSpendMicros: replay.ReplayBudgetMicrodollars,
	}
	turn.Stage = func(ctx context.Context) ([]activities.InputRef, error) {
		var refs []activities.InputRef
		for _, input := range []struct {
			name string
			data []byte
		}{{"base.bundle", e.base}, {"patch.bundle", e.patch}, {evaluation.HoldoutInput, holdout}} {
			if len(input.data) == 0 {
				continue // optional input
			}
			ref, err := e.acts.Artifacts.PutInput(ctx, turn.TurnID, input.name, input.data, "application/octet-stream")
			if err != nil {
				return nil, fmt.Errorf("stage %s: %w", input.name, err)
			}
			refs = append(refs, ref)
		}
		return refs, nil
	}
	err = e.runTurn(ctx, turn, blob, out)
	if err == nil || holdout == nil {
		return err
	}
	// A runner or decoder error may quote a private input. Preserve the
	// retry decision without copying diagnostics into activity logs.
	if ctx.Err() != nil {
		return ctx.Err()
	}
	safe := fmt.Errorf("turn %s: private replay incomplete", turn.TurnID)
	var app *temporal.ApplicationError
	if errors.As(err, &app) && app.NonRetryable() {
		return fault(EvaluatorTurnFailed, safe)
	}
	return safe
}

func (e *actorEvaluator) runTurn(ctx context.Context, turn EvaluatorTurn, blob string, out any) error {
	manifestSHA, err := e.acts.Runner.RunEvaluatorTurn(ctx, turn)
	if err != nil {
		return err
	}
	manifest, blobs, err := verifyTurn(ctx, e.acts.Artifacts, turn.TurnID, manifestSHA, EvaluatorTurnFailed)
	if err != nil {
		return err
	}
	if manifest.Role != evaluation.Role || manifest.BaseSHA != e.trial.BaseSHA || manifest.HeadSHA != e.trial.CandidateSHA {
		return fault(EvaluatorTurnFailed, fmt.Errorf("turn %s: the manifest is about another candidate", turn.TurnID))
	}
	data, ok := blobs[blob]
	if !ok || len(bytes.TrimSpace(data)) == 0 {
		return fault(EvaluatorTurnFailed, fmt.Errorf("turn %s: no %s", turn.TurnID, blob))
	}
	if err := evaluation.DecodeStrict(data, out); err != nil {
		return fault(EvaluatorTurnFailed, fmt.Errorf("turn %s: parse %s: %w", turn.TurnID, blob, err))
	}
	if gate, ok := out.(*Gate1Report); ok && e.history != nil {
		e.history.checks(e.contract, *gate, blobs["transcript.jsonl.gz"])
	}
	return nil
}

// MaxEvaluationTime bounds the evaluator turns of one candidate, and of the
// baseline. ExperimentWorkflow uses it for the timeout of these activities.
func (c Contract) MaxEvaluationTime() time.Duration {
	gate := c.BenchmarkGate
	turns := 3 // Gate 1, one run and all pairs
	if c.Evaluator.IsBrokerReplay() {
		turns = 2 + 2*gate.ConfirmRuns // each arm has a turn
	}
	seconds := c.CorrectnessGate.TimeoutS + gate.TimeoutS*(1+2*gate.ConfirmRuns) + turns*turnOverheadSeconds
	return time.Duration(seconds) * time.Second
}
