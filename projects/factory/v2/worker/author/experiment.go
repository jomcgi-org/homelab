// invariant: HOME-2806-5

package author

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

const (
	// ExperimentIntentsSchema is the version of the intents that the orchestrator
	// of an experiment commits (RFC 4 section 5). An explorer is no issue, so these
	// intents name it as e1 to eN.
	ExperimentIntentsSchema = "experiment_intents_v1"

	// IntentAssignHypothesis sets the direction of one explorer's next turn.
	IntentAssignHypothesis = "assign_hypothesis"

	// ExplorerRole is the zone of an explorer.
	ExplorerRole = "coder"
)

// ExperimentOrchestratorID and ExplorerID are the workflow IDs in the grants of
// the actors of an experiment. Only ExperimentWorkflow reserves such a grant, so
// the ID proves which experiment owns the actor (VAL-7).
func ExperimentOrchestratorID(workflowID string) string { return workflowID + "/orchestrator" }

// ExplorerID is the workflow ID in the grants of one explorer.
func ExplorerID(workflowID, explorer string) string { return workflowID + "/explorer/" + explorer }

// ExperimentTurnSuffix ends the turn ID of an actor of an experiment. broker-meter
// reads the envelope of the turn from it. explorer is empty for the orchestrator.
// An experiment of the perf pool has more before it: see ExperimentBudget.TurnSuffix.
func ExperimentTurnSuffix(issueKey, explorer string) string {
	if explorer == "" {
		return ".exp." + issueKey
	}
	return ".exp." + issueKey + ".explorer." + explorer
}

// ExperimentTurnRef names a committed turn of the orchestrator of an experiment.
type ExperimentTurnRef struct {
	TurnID         string `json:"turn_id"`
	ManifestSHA256 string `json:"manifest_sha256"`
	WorkflowID     string `json:"workflow_id"` // of the ExperimentWorkflow
	IssueKey       string `json:"issue_key"`
}

// ExperimentIntent is one intent of the orchestrator of an experiment.
type ExperimentIntent struct {
	Kind        string `json:"kind"`
	Explorer    string `json:"explorer"`
	Mode        string `json:"mode,omitempty"`
	AmountUnits uint64 `json:"amount_units,omitempty"`
	ParentSHA   string `json:"parent_sha,omitempty"`
	Reason      string `json:"reason"`
}

// ReadExperimentIntentsResult lists the valid intents of a turn in order. A turn
// that only sends session-mesh messages has none.
type ReadExperimentIntentsResult struct {
	Intents []ExperimentIntent `json:"intents,omitempty"`
}

func (in ExperimentIntent) validate() error {
	reason := strings.TrimSpace(in.Reason)
	switch {
	case in.ParentSHA != "" && (in.Kind != IntentAssignHypothesis || !isFullGitSHA(in.ParentSHA)):
		return errors.New("only a hypothesis can name a full parent SHA")
	case !explorerID.MatchString(in.Explorer):
		return errors.New("needs an explorer such as e1")
	case reason == "" || len(reason) > maxCancelReason:
		return fmt.Errorf("needs a reason of at most %d bytes", maxCancelReason)
	}
	switch in.Kind {
	case IntentAssignHypothesis:
		if oneLine(reason) == "" {
			return errors.New("a hypothesis needs visible text")
		}
		if in.Mode != "" || in.AmountUnits != 0 {
			return errors.New("a hypothesis has no mode or amount")
		}
	case IntentCancelWorkItem:
		if in.Mode != CancelHardStop && in.Mode != CancelAbortTurn {
			return fmt.Errorf("the mode is %q, want %q or %q", CutText(in.Mode, 64), CancelHardStop, CancelAbortTurn)
		}
		if in.AmountUnits != 0 {
			return errors.New("a cancel has no amount")
		}
	case IntentTransferBudget:
		if in.AmountUnits == 0 || in.Mode != "" {
			return errors.New("needs an amount and no mode")
		}
	default:
		return fmt.Errorf("an experiment cannot use %q", CutText(in.Kind, 64))
	}
	return nil
}

func parseExperimentIntents(text, issueKey string) ([]ExperimentIntent, error) {
	object, err := intentObject(text)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Schema        string             `json:"schema"`
		ExperimentKey string             `json:"experiment_key"`
		Summary       string             `json:"summary"`
		Intents       []ExperimentIntent `json:"intents"`
	}
	if err := strictJSON(object, &doc); err != nil {
		return nil, err
	}
	switch {
	case doc.Schema != ExperimentIntentsSchema:
		return nil, fmt.Errorf("the schema is %q, want %q", CutText(doc.Schema, 64), ExperimentIntentsSchema)
	case doc.ExperimentKey != issueKey:
		return nil, fmt.Errorf("the intents are for %q, want %q", CutText(doc.ExperimentKey, 64), issueKey)
	case len(doc.Intents) > maxIntents:
		return nil, fmt.Errorf("the turn has %d intents, want at most %d", len(doc.Intents), maxIntents)
	}
	cancelled := map[string]bool{}
	assigned := map[string]bool{}
	for i, in := range doc.Intents {
		if err := in.validate(); err != nil {
			return nil, fmt.Errorf("intent %d: %w", i, err)
		}
		switch in.Kind {
		case IntentAssignHypothesis:
			if assigned[in.Explorer] {
				return nil, fmt.Errorf("two hypotheses for %s", in.Explorer)
			}
			assigned[in.Explorer] = true
		case IntentCancelWorkItem:
			if cancelled[in.Explorer] {
				return nil, fmt.Errorf("two intents cancel %s", in.Explorer)
			}
			cancelled[in.Explorer] = true
		}
	}
	return doc.Intents, nil
}

// ExperimentIntentHelp is the output section of the orchestrator's prompt.
func ExperimentIntentHelp(issueKey string) string {
	return "Your last message must be one JSON object and nothing else. The factory applies it after your turn. " +
		"You have no credentials for GitHub, the tracker or the budget.\n\n```json\n" +
		fmt.Sprintf(`{"schema": %q, "experiment_key": %q, "summary": "<one sentence>", "intents": [ ... ]}`, ExperimentIntentsSchema, issueKey) +
		"\n```\n\nThe list can be empty. The intents:\n\n" +
		`- {"kind": "assign_hypothesis", "explorer": "e1", "reason": "<file, function, expected gain and guard risk>"}` +
		"\n  Assign at most one hypothesis per explorer for its next turn. Keep the reason within 500 bytes.\n" +
		`- {"kind": "cancel_work_item", "explorer": "e1", "mode": "abort_turn", "reason": "..."}` +
		"\n  `abort_turn` ends only the turn that runs now. The explorer then starts again from the best commit. " +
		"`hard_stop` ends the explorer and returns its unspent budget to the experiment.\n" +
		`- {"kind": "transfer_budget", "explorer": "e1", "amount_units": 1000000, "reason": "..."}` +
		"\n  One million units are $1. An explorer can get at most twice its initial budget in total.\n"
}

// experimentIntents reads the intents of a turn again from factory-artifacts. The
// grant must have the orchestrator zone and the ID of this experiment, so a peer
// explorer and the orchestrator of another experiment cannot use them (VAL-7).
func (a *AuthorApplyActivities) experimentIntents(ctx context.Context, ref ExperimentTurnRef) ([]ExperimentIntent, error) {
	if !homeIssue.MatchString(ref.IssueKey) || ref.WorkflowID == "" {
		return nil, refuse(RefusedTurn, "the turn has no experiment")
	}
	reader, ok := a.Artifacts.(GrantReader)
	if !ok {
		return nil, errors.New("author-apply: the artifacts store cannot read a grant")
	}
	text, err := a.committedText(ctx, ref.TurnID, ref.ManifestSHA256, OrchestratorRole)
	if err != nil {
		return nil, err
	}
	grant, err := reader.TurnGrant(ctx, ref.TurnID)
	if err != nil {
		return nil, fmt.Errorf("read the grant of turn %s: %w", ref.TurnID, err)
	}
	if grant.WorkflowID != ExperimentOrchestratorID(ref.WorkflowID) {
		return nil, refuse(RefusedTurn, "the turn is not of the orchestrator of %s", ref.IssueKey)
	}
	intents, err := parseExperimentIntents(text, ref.IssueKey)
	if err != nil {
		return nil, refuse(RefusedTurn, "%v", err)
	}
	return intents, nil
}

// ReadExperimentIntents verifies the committed result of a turn and returns its
// intents. It applies nothing.
func (a *AuthorApplyActivities) ReadExperimentIntents(ctx context.Context, ref ExperimentTurnRef) (ReadExperimentIntentsResult, error) {
	intents, err := a.experimentIntents(ctx, ref)
	for i := range intents {
		limit := 300
		if intents[i].Kind == IntentAssignHypothesis {
			limit = maxCancelReason
		}
		intents[i].Reason = CutText(plainText(intents[i].Reason), limit)
	}
	return ReadExperimentIntentsResult{Intents: intents}, err
}

// CancelExplorerInput cancels an explorer for the orchestrator of its experiment.
type CancelExplorerInput struct {
	Turn     ExperimentTurnRef `json:"turn"` // the turn that has the intent
	Project  string            `json:"project"`
	IssueID  int64             `json:"issue_id"`
	Explorer string            `json:"explorer"`
	Mode     string            `json:"mode"`
	Atespace string            `json:"atespace,omitempty"`
	Target   *ChildTurn        `json:"target,omitempty"` // only for AbortExplorerTurn
}

// checkExplorerCancel refuses a cancel that is not an intent of the orchestrator
// of this experiment, or an experiment that a person holds (VAL-7).
func (a *AuthorApplyActivities) checkExplorerCancel(ctx context.Context, in CancelExplorerInput, mode string) error {
	intents, err := a.experimentIntents(ctx, in.Turn)
	if err != nil {
		return err
	}
	found := false
	for _, intent := range intents {
		found = found || (intent.Kind == IntentCancelWorkItem && intent.Explorer == in.Explorer && intent.Mode == in.Mode)
	}
	if !found || in.Mode != mode {
		return refuse(RefusedIntent, "the turn has no %s of %q", mode, CutText(in.Explorer, 64))
	}
	_, project, issue, err := a.featureIssue(ctx, in.Project, in.Turn.IssueKey, in.IssueID)
	if err != nil {
		return err
	}
	if hold := project.closeHold(issue); hold != "" {
		return refuse(RefusedIntent, "%s belongs to a person: %s", in.Turn.IssueKey, hold)
	}
	return nil
}

// AuthorizeExplorerStop checks a hard stop. ExperimentWorkflow then revokes the
// grant, deletes the actor and returns the budget.
func (a *AuthorApplyActivities) AuthorizeExplorerStop(ctx context.Context, in CancelExplorerInput) error {
	return a.checkExplorerCancel(ctx, in, CancelHardStop)
}

func (a *AuthorApplyActivities) explorerAborter(ctx context.Context, in CancelExplorerInput) (TurnAborter, error) {
	aborter, ok := a.Artifacts.(TurnAborter)
	if !ok {
		return nil, errors.New("author-apply: the artifacts store cannot abort a turn")
	}
	return aborter, a.checkExplorerCancel(ctx, in, CancelAbortTurn)
}

// FindExplorerTurn reads the turn that an abort ends, or nil without one. The
// workflow records it before AbortExplorerTurn, as with FindChildTurn.
func (a *AuthorApplyActivities) FindExplorerTurn(ctx context.Context, in CancelExplorerInput) (*ChildTurn, error) {
	aborter, err := a.explorerAborter(ctx, in)
	if err != nil {
		return nil, err
	}
	turn, resident, err := aborter.ActiveTurn(ctx, in.Atespace, ExplorerID(in.Turn.WorkflowID, in.Explorer))
	if err != nil || turn == nil {
		return nil, err
	}
	if !resident {
		return nil, refuse(RefusedIntent, "the actor of %s does not stay between turns: use %s", in.Explorer, CancelHardStop)
	}
	return turn, nil
}

// AbortExplorerTurn ends the turn that FindExplorerTurn read. It reports false
// when that turn ended before.
func (a *AuthorApplyActivities) AbortExplorerTurn(ctx context.Context, in CancelExplorerInput) (bool, error) {
	aborter, err := a.explorerAborter(ctx, in)
	if err != nil {
		return false, err
	}
	if in.Target == nil || !strings.HasSuffix(in.Target.TurnID, ExperimentTurnSuffix(in.Turn.IssueKey, in.Explorer)) {
		return false, refuse(RefusedIntent, "the turn is not of %s in %s", in.Explorer, in.Turn.IssueKey)
	}
	err = aborter.AbortTurn(ctx, in.Target.TurnID, in.Target.AbortGeneration+1)
	if conflict.IsConflict(err) {
		return false, nil
	}
	return err == nil, err
}

// --- Helpers for the experiment package. --------------------------------------

// JSONObject returns the only JSON object of a model's last message.
func JSONObject(text string) (json.RawMessage, error) { return intentObject(text) }

// OneLine makes untrusted text safe for one line of Markdown, without mentions.
func OneLine(text string) string { return oneLine(text) }

// Quoted makes untrusted text a Markdown quote, without mentions.
func Quoted(text string) string { return quoted(text) }

// PublishBundles is PublishVerifiedBundle for a commit that no author turn has.
// in.AuthorTurnID only names the write intents.
func PublishBundles(ctx context.Context, a *AuthorApplyActivities, in PublishVerifiedBundleInput, base, patch []byte, manifest review.TurnManifest, body string) (PublishVerifiedBundleResult, error) {
	raw, err := json.Marshal(manifest)
	if err != nil {
		return PublishVerifiedBundleResult{}, err
	}
	in.FrozenBodyKey = "body.md"
	with := *a
	with.Artifacts = bundleBlobs{"manifest.json": raw, "patch.bundle": patch, "base.bundle": base, in.FrozenBodyKey: []byte(body)}
	return with.PublishVerifiedBundle(ctx, in)
}

// bundleBlobs is a read-only artifacts store of one turn.
type bundleBlobs map[string][]byte

var errReadOnly = errors.New("author-apply: the bundles of an experiment are read-only")

func (b bundleBlobs) GetBlob(_ context.Context, _, name string) ([]byte, string, error) {
	data, ok := b[name]
	if !ok {
		return nil, "", conflict.ErrNotFound
	}
	return data, "", nil
}

func (bundleBlobs) PutInput(context.Context, string, string, []byte, string) (activities.InputRef, error) {
	return activities.InputRef{}, errReadOnly
}

func (bundleBlobs) PutBlob(context.Context, string, string, []byte, string) (string, error) {
	return "", errReadOnly
}

func (bundleBlobs) SaveReviewCandidate(context.Context, review.CandidateReview) error {
	return errReadOnly
}
