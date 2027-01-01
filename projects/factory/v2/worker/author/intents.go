package author

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"go.temporal.io/sdk/temporal"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

const (
	// OrchestratorIntentsSchema is the version of the intents that an
	// orchestrator commits (RFC 3 section 5).
	OrchestratorIntentsSchema = "orchestrator_intents_v1"

	// OrchestratorRole is the zone of a feature orchestrator, which is the role
	// of its turn grant.
	OrchestratorRole = "orchestrator"

	// The purposes of an orchestrator turn. Each allows its own intents.
	PurposePlan       = "plan"
	PurposeCoordinate = "coordinate"
	PurposeVerify     = "verify"

	IntentSyncSubtasks       = "sync_subtasks"
	IntentStartWorkItem      = "start_work_item"
	IntentTransferBudget     = "transfer_budget"
	IntentRequestHumanChoice = "request_human_choice"
	IntentCloseFeature       = "close_feature"
	IntentCancelWorkItem     = "cancel_work_item"

	// The modes of cancel_work_item (VAL-7). A hard stop ends the run of the
	// child and returns its budget. An abort ends only the turn that runs now, and
	// the resident actor of the child stays for its next one.
	CancelHardStop  = "hard_stop"
	CancelAbortTurn = "abort_turn"

	// The types of a refusal. The same request always gets the same answer, so
	// Temporal does not retry it.
	RefusedTurn        = "OrchestratorTurnRefused"       // the turn has no valid intents
	RefusedIntent      = "OrchestratorIntentRefused"     // an intent breaks a guardrail
	RefusedBudgetCap   = "ChildBudgetCapExceeded"        // more than twice the initial envelope
	RefusedBudgetEmpty = "ParentBudgetExhausted"         // the parent envelope has no free units
	RefusedAcceptance  = "FeatureAcceptanceNotSatisfied" // VAL-5
	RefusedForNow      = "PortfolioStartDeferred"        // VAL-4 or a busy area: a later wake can do it

	maxIntents = 10
	// maxFeatureChildren and the limits on areas keep the state of a feature
	// below the payload limit.
	maxFeatureChildren = 24
	maxChildAreas      = 4
	maxAreaBytes       = 80
	maxSubtaskBytes    = 8000
	maxRefusalBytes    = 1000
	maxCancelReason    = 500
)

// refuse is an error that the same request always gets.
func refuse(kind, format string, args ...any) error {
	return temporal.NewNonRetryableApplicationError(CutText(fmt.Sprintf(format, args...), maxRefusalBytes), kind, nil)
}

// Refusal returns the type and the text of a refusal, or "".
func Refusal(err error) (kind, text string) {
	var app *temporal.ApplicationError
	if !errors.As(err, &app) {
		return "", ""
	}
	switch app.Type() {
	case RefusedTurn, RefusedIntent, RefusedBudgetCap, RefusedBudgetEmpty, RefusedAcceptance, RefusedForNow:
		return app.Type(), app.Message()
	}
	return "", ""
}

// CutText cuts text to at most limit bytes of valid UTF-8.
func CutText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

// SubtaskIntent is one sub-issue of a sync_subtasks intent. BlockedBy names
// other subtasks by slug, or sub-issues of the feature by key.
type SubtaskIntent struct {
	Slug        string   `json:"slug"`
	IssueKey    string   `json:"issue_key,omitempty"` // an existing sub-issue to change
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Areas       []string `json:"areas"`
	BlockedBy   []string `json:"blocked_by,omitempty"`
}

type syncSubtasksIntent struct {
	Kind     string          `json:"kind"`
	Subtasks []SubtaskIntent `json:"subtasks"`
}

type startWorkItemIntent struct {
	Kind     string `json:"kind"`
	IssueKey string `json:"issue_key"`
	Reason   string `json:"reason,omitempty"`
}

type transferBudgetIntent struct {
	Kind        string `json:"kind"`
	IssueKey    string `json:"issue_key"`
	AmountUnits uint64 `json:"amount_units"`
	Reason      string `json:"reason"`
}

type cancelWorkItemIntent struct {
	Kind     string `json:"kind"`
	IssueKey string `json:"issue_key"`
	Mode     string `json:"mode"`
	Reason   string `json:"reason"`
}

// ChoiceOption is one answer that a person can pick.
type ChoiceOption struct {
	Label       string `json:"label"`
	Detail      string `json:"detail"`
	Recommended bool   `json:"recommended,omitempty"`
}

type humanChoiceIntent struct {
	Kind        string         `json:"kind"`
	Question    string         `json:"question"`
	Unconfirmed string         `json:"unconfirmed,omitempty"`
	Options     []ChoiceOption `json:"options"`
}

// AcceptanceItem is the verdict on one item of the Done-when list.
type AcceptanceItem struct {
	Item     int    `json:"item"`
	Verdict  string `json:"verdict"`
	Evidence string `json:"evidence"`
}

type closeFeatureIntent struct {
	Kind             string           `json:"kind"`
	Summary          string           `json:"summary"`
	DoneWhenDigest   string           `json:"done_when_digest"`
	Report           []AcceptanceItem `json:"report"`
	Incomplete       bool             `json:"incomplete,omitempty"`
	IncompleteReason string           `json:"incomplete_reason,omitempty"`
}

// orchestratorIntents are the intents of one turn, each decoded into its own
// type: *syncSubtasksIntent, *startWorkItemIntent, *transferBudgetIntent,
// *cancelWorkItemIntent, *humanChoiceIntent or *closeFeatureIntent.
type orchestratorIntents struct {
	Summary string
	Intents []any
}

var (
	slugPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	areaPattern   = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
	jsonFenceOpen = regexp.MustCompile("(?m)^```(?:json)?[ \t]*\r?\n[ \t\r\n]*\\{")

	purposeIntents = map[string][]string{
		PurposePlan:       {IntentSyncSubtasks, IntentRequestHumanChoice},
		PurposeCoordinate: {IntentSyncSubtasks, IntentStartWorkItem, IntentTransferBudget, IntentCancelWorkItem, IntentRequestHumanChoice},
		PurposeVerify:     {IntentSyncSubtasks, IntentCloseFeature, IntentRequestHumanChoice},
	}
)

// strictJSON decodes one JSON value and refuses unknown fields and other data.
func strictJSON(raw []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("more than one JSON value")
	}
	return nil
}

// intentObject returns the only JSON object of the model's last message: the
// message itself, or its one fenced block.
func intentObject(text string) (json.RawMessage, error) {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "{") {
		return json.RawMessage(text), nil
	}
	loc := jsonFenceOpen.FindStringIndex(text)
	if loc == nil {
		return nil, errors.New("the last message has no JSON object")
	}
	rest := text[loc[1]-1:]
	var object json.RawMessage
	dec := json.NewDecoder(strings.NewReader(rest))
	if err := dec.Decode(&object); err != nil {
		return nil, err
	}
	if jsonFenceOpen.MatchString(rest[dec.InputOffset():]) {
		return nil, errors.New("the last message has more than one JSON object")
	}
	return object, nil
}

// parseIntents validates the shape of the intents. The apply activities check
// them against the tracker and the meter.
func parseIntents(text, featureKey, purpose string) (orchestratorIntents, error) {
	var out orchestratorIntents
	object, err := intentObject(text)
	if err != nil {
		return out, err
	}
	var doc struct {
		Schema     string            `json:"schema"`
		FeatureKey string            `json:"feature_key"`
		Summary    string            `json:"summary"`
		Intents    []json.RawMessage `json:"intents"`
	}
	if err := strictJSON(object, &doc); err != nil {
		return out, err
	}
	switch {
	case doc.Schema != OrchestratorIntentsSchema:
		return out, fmt.Errorf("the schema is %q, want %q", CutText(doc.Schema, 64), OrchestratorIntentsSchema)
	case doc.FeatureKey != featureKey:
		return out, fmt.Errorf("the intents are for %q, want %q", CutText(doc.FeatureKey, 64), featureKey)
	case len(doc.Intents) == 0 || len(doc.Intents) > maxIntents:
		return out, fmt.Errorf("the turn has %d intents, want 1 to %d", len(doc.Intents), maxIntents)
	}
	out.Summary = doc.Summary
	syncs, cancels := 0, map[string]bool{}
	for i, raw := range doc.Intents {
		var head struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			return out, fmt.Errorf("intent %d: %w", i, err)
		}
		if !slices.Contains(purposeIntents[purpose], head.Kind) {
			return out, fmt.Errorf("intent %d: a %s turn cannot use %q", i, purpose, CutText(head.Kind, 64))
		}
		var intent interface{ validate() error }
		switch head.Kind {
		case IntentSyncSubtasks:
			syncs++
			intent = &syncSubtasksIntent{}
		case IntentStartWorkItem:
			intent = &startWorkItemIntent{}
		case IntentTransferBudget:
			intent = &transferBudgetIntent{}
		case IntentCancelWorkItem:
			intent = &cancelWorkItemIntent{}
		case IntentRequestHumanChoice:
			intent = &humanChoiceIntent{}
		case IntentCloseFeature:
			intent = &closeFeatureIntent{}
		}
		if err := strictJSON(raw, intent); err != nil {
			return out, fmt.Errorf("intent %d (%s): %w", i, head.Kind, err)
		}
		if err := intent.validate(); err != nil {
			return out, fmt.Errorf("intent %d (%s): %w", i, head.Kind, err)
		}
		if in, ok := intent.(*cancelWorkItemIntent); ok {
			if cancels[in.IssueKey] {
				return out, fmt.Errorf("two intents cancel %s", in.IssueKey)
			}
			cancels[in.IssueKey] = true
		}
		if (head.Kind == IntentRequestHumanChoice || head.Kind == IntentCloseFeature) && len(doc.Intents) > 1 {
			return out, fmt.Errorf("%s must be the only intent of a turn", head.Kind)
		}
		out.Intents = append(out.Intents, intent)
	}
	if syncs > 1 {
		return out, errors.New("a turn can have one sync_subtasks")
	}
	return out, nil
}

func (in *syncSubtasksIntent) validate() error {
	if len(in.Subtasks) == 0 || len(in.Subtasks) > maxFeatureChildren {
		return fmt.Errorf("%d subtasks, want 1 to %d", len(in.Subtasks), maxFeatureChildren)
	}
	seen := map[string]bool{}
	for i := range in.Subtasks {
		s := &in.Subtasks[i]
		s.Title = strings.TrimSpace(s.Title)
		s.Description = strings.TrimSpace(s.Description)
		switch {
		case !slugPattern.MatchString(s.Slug):
			return fmt.Errorf("subtask %d has no valid slug", i)
		case seen[s.Slug] || (s.IssueKey != "" && seen[s.IssueKey]):
			return fmt.Errorf("two subtasks are the same as %q", s.Slug)
		case s.IssueKey != "" && !homeIssue.MatchString(s.IssueKey):
			return fmt.Errorf("subtask %q has no valid issue key", s.Slug)
		case s.Title == "" || len(s.Title) > 200 || strings.ContainsAny(s.Title, "\r\n"):
			return fmt.Errorf("subtask %q needs a title of one line and at most 200 bytes", s.Slug)
		case s.Description == "" || len(s.Description) > maxSubtaskBytes:
			return fmt.Errorf("subtask %q needs a description of at most %d bytes", s.Slug, maxSubtaskBytes)
		case strings.Contains(s.Description, subtaskMarkerPrefix):
			return fmt.Errorf("subtask %q has a reserved marker", s.Slug)
		case len(s.Areas) == 0 || len(s.Areas) > maxChildAreas:
			return fmt.Errorf("subtask %q needs 1 to %d areas", s.Slug, maxChildAreas)
		}
		for _, area := range s.Areas {
			if len(area) > maxAreaBytes || !areaPattern.MatchString(area) {
				return fmt.Errorf("subtask %q has an invalid area", s.Slug)
			}
		}
		seen[s.Slug] = true
		if s.IssueKey != "" {
			seen[s.IssueKey] = true
		}
	}
	return nil
}

func (in *startWorkItemIntent) validate() error {
	if !homeIssue.MatchString(in.IssueKey) {
		return errors.New("needs a HOME key")
	}
	return nil
}

func (in *transferBudgetIntent) validate() error {
	if !homeIssue.MatchString(in.IssueKey) || in.AmountUnits == 0 || strings.TrimSpace(in.Reason) == "" {
		return errors.New("needs a HOME key, an amount and a reason")
	}
	return nil
}

func (in *cancelWorkItemIntent) validate() error {
	reason := strings.TrimSpace(in.Reason)
	switch {
	case !homeIssue.MatchString(in.IssueKey):
		return errors.New("needs a HOME key")
	case in.Mode != CancelHardStop && in.Mode != CancelAbortTurn:
		return fmt.Errorf("the mode is %q, want %q or %q", CutText(in.Mode, 64), CancelHardStop, CancelAbortTurn)
	case reason == "" || len(reason) > maxCancelReason:
		return fmt.Errorf("needs a reason of at most %d bytes", maxCancelReason)
	}
	return nil
}

func (in *humanChoiceIntent) validate() error {
	if q := strings.TrimSpace(in.Question); q == "" || len(q) > 2000 {
		return errors.New("needs a question of at most 2000 bytes")
	}
	if len(in.Options) < 2 || len(in.Options) > 4 {
		return fmt.Errorf("%d options, want 2 to 4", len(in.Options))
	}
	recommended := 0
	for _, o := range in.Options {
		if strings.TrimSpace(o.Label) == "" || len(o.Label) > 200 || len(o.Detail) > 1000 {
			return errors.New("each option needs a label of at most 200 bytes and a detail of at most 1000 bytes")
		}
		if o.Recommended {
			recommended++
		}
	}
	if recommended != 1 {
		return errors.New("one option must be the recommended one")
	}
	return nil
}

var errIncompleteReport = errors.New("the acceptance report is incomplete")

func (in *closeFeatureIntent) validate() error {
	if in.Incomplete || in.IncompleteReason != "" {
		if reason := CutText(oneLine(in.IncompleteReason), 300); reason != "" {
			return fmt.Errorf("%w: %s", errIncompleteReport, reason)
		}
		return errIncompleteReport
	}
	if s := strings.TrimSpace(in.Summary); s == "" || len(s) > 2000 {
		return errors.New("needs a summary of at most 2000 bytes")
	}
	if len(in.Report) == 0 {
		return errors.New("needs an acceptance report")
	}
	for _, r := range in.Report {
		if len(r.Evidence) > 1000 {
			return errors.New("the evidence of an item is at most 1000 bytes")
		}
	}
	return nil
}

// OrchestratorTurnRef names a committed turn. Each activity that applies an
// intent reads and verifies the committed bytes again.
type OrchestratorTurnRef struct {
	TurnID         string `json:"turn_id"`
	ManifestSHA256 string `json:"manifest_sha256"`
	FeatureKey     string `json:"feature_key"`
	Purpose        string `json:"purpose"`
	Request        int    `json:"request,omitempty"` // of a resident actor, from 1
}

// OrchestratorIntentSummary is the part of an intent that the workflow uses.
// Text of the tracker stays in the committed blob.
type OrchestratorIntentSummary struct {
	Kind        string `json:"kind"`
	IssueKey    string `json:"issue_key,omitempty"`
	AmountUnits uint64 `json:"amount_units,omitempty"`
	Mode        string `json:"mode,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// ReadOrchestratorIntentsResult lists the valid intents of a turn in order.
type ReadOrchestratorIntentsResult struct {
	Intents []OrchestratorIntentSummary `json:"intents"`
}

// ReadOrchestratorIntents verifies the committed result of an orchestrator turn
// and returns its intents. It applies nothing.
func (a *AuthorApplyActivities) ReadOrchestratorIntents(ctx context.Context, ref OrchestratorTurnRef) (ReadOrchestratorIntentsResult, error) {
	intents, err := a.committedIntents(ctx, ref)
	if err != nil {
		return ReadOrchestratorIntentsResult{}, err
	}
	var out ReadOrchestratorIntentsResult
	for _, intent := range intents.Intents {
		var s OrchestratorIntentSummary
		switch in := intent.(type) {
		case *syncSubtasksIntent:
			s = OrchestratorIntentSummary{Kind: in.Kind}
		case *startWorkItemIntent:
			s = OrchestratorIntentSummary{Kind: in.Kind, IssueKey: in.IssueKey, Reason: in.Reason}
		case *transferBudgetIntent:
			s = OrchestratorIntentSummary{Kind: in.Kind, IssueKey: in.IssueKey, AmountUnits: in.AmountUnits, Reason: in.Reason}
		case *cancelWorkItemIntent:
			s = OrchestratorIntentSummary{Kind: in.Kind, IssueKey: in.IssueKey, Mode: in.Mode, Reason: in.Reason}
		case *humanChoiceIntent:
			s = OrchestratorIntentSummary{Kind: in.Kind, Reason: in.Question}
		case *closeFeatureIntent:
			s = OrchestratorIntentSummary{Kind: in.Kind}
		}
		s.Reason = CutText(plainText(s.Reason), 300)
		out.Intents = append(out.Intents, s)
	}
	return out, nil
}

// TurnGrant is what factory-artifacts recorded when author-runner reserved the
// grant of a turn. The actor cannot change it.
type TurnGrant struct {
	Role       string `json:"role"`
	Atespace   string `json:"atespace"`
	WorkflowID string `json:"workflow_id"`
	// broker-meter writes these counters in the transaction that debits its
	// accounts. An uncertain call has no slot, and keeps its estimate in
	// ReservedSpendMicros until its real cost is known.
	ActiveCalls         int   `json:"active_calls"`
	ReservedSpendMicros int64 `json:"reserved_spend_micros"`
	SettledSpendMicros  int64 `json:"settled_spend_micros"`
	// Blobs are the blobs of the turn, which the actor uploads.
	Blobs []activities.TurnBlob `json:"-"`
}

// GrantReader is an artifacts store that can read the grant of a turn.
type GrantReader interface {
	TurnGrant(ctx context.Context, turnID string) (TurnGrant, error)
}

// committedIntents reads the intents of a turn of a feature orchestrator.
func (a *AuthorApplyActivities) committedIntents(ctx context.Context, ref OrchestratorTurnRef) (orchestratorIntents, error) {
	if !homeIssue.MatchString(ref.FeatureKey) {
		return orchestratorIntents{}, refuse(RefusedTurn, "the turn has no feature")
	}
	text, err := a.committedText(ctx, ref.TurnID, ref.ManifestSHA256, OrchestratorRole)
	if err != nil {
		return orchestratorIntents{}, err
	}
	intents, err := parseIntents(text, ref.FeatureKey, ref.Purpose)
	if errors.Is(err, errIncompleteReport) {
		return orchestratorIntents{}, refuse(RefusedAcceptance, "%v", err)
	}
	if err != nil {
		return orchestratorIntents{}, refuse(RefusedTurn, "%v", err)
	}
	return intents, nil
}

// committedText reads the last message of a turn from factory-artifacts. The
// manifest must have the digest of the commit, and must name the digest of
// result.json. The grant and the manifest must both have the role. The actor
// writes the manifest, so the grant is the proof.
func (a *AuthorApplyActivities) committedText(ctx context.Context, turnID, manifestSHA256, role string) (string, error) {
	if a.Artifacts == nil {
		return "", errors.New("author-apply: artifacts store not configured")
	}
	if turnID == "" || manifestSHA256 == "" {
		return "", refuse(RefusedTurn, "the turn and its manifest digest are required")
	}
	dir := "" // of the commit: a resident turn has one directory for each wake
	if reader, ok := a.Artifacts.(GrantReader); ok {
		grant, err := reader.TurnGrant(ctx, turnID)
		switch {
		case errors.Is(err, conflict.ErrNotFound):
			return "", refuse(RefusedTurn, "the turn has no grant")
		case err != nil:
			return "", fmt.Errorf("read the grant of turn %s: %w", turnID, err)
		case grant.Role != role:
			return "", refuse(RefusedTurn, "the grant has the zone %q, and these intents need %q", CutText(grant.Role, 64), role)
		}
		for _, b := range grant.Blobs {
			if wake, ok := activities.WakePrefix(b.Name); ok && strings.EqualFold(b.SHA256, manifestSHA256) {
				dir = wake
			}
		}
	}
	raw, sum, err := a.blob(ctx, turnID, dir+"manifest.json")
	if err != nil {
		return "", err
	}
	if len(raw) == 0 || !strings.EqualFold(sum, manifestSHA256) {
		return "", refuse(RefusedTurn, "manifest.json does not have the committed digest")
	}
	var manifest review.TurnManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return "", refuse(RefusedTurn, "manifest.json: %v", err)
	}
	switch {
	case manifest.TurnID != turnID:
		return "", refuse(RefusedTurn, "manifest.json is of another turn")
	case manifest.Role != role:
		return "", refuse(RefusedTurn, "the zone %q cannot use these intents", CutText(manifest.Role, 64))
	case manifest.TimedOut || manifest.ExitCode != 0:
		return "", a.failedTurn(ctx, dir, manifest)
	}
	i := slices.IndexFunc(manifest.Artifacts, func(e review.ArtifactEntry) bool { return e.Name == dir+"result.json" })
	if i < 0 {
		return "", refuse(RefusedTurn, "manifest.json has no result.json")
	}
	raw, sum, err = a.blob(ctx, turnID, dir+"result.json")
	if err != nil {
		return "", err
	}
	if len(raw) == 0 || !strings.EqualFold(sum, manifest.Artifacts[i].SHA256) {
		return "", refuse(RefusedTurn, "result.json does not have the digest of the manifest")
	}
	var result review.TurnResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", refuse(RefusedTurn, "result.json: %v", err)
	}
	return result.FinalText, nil
}

// failedTurn refuses a turn whose CLI failed. The CLI reports a refused model call
// in its last message, so result.json has the cause. The log gets that text, cut and
// on one line. The refusal goes into the next prompt, so it has only fixed text.
func (a *AuthorApplyActivities) failedTurn(ctx context.Context, dir string, manifest review.TurnManifest) error {
	var result review.TurnResult
	raw, _, err := a.blob(ctx, manifest.TurnID, dir+"result.json")
	if err == nil && len(raw) > 0 {
		err = json.Unmarshal(raw, &result)
	}
	slog.WarnContext(ctx, "an orchestrator turn failed", "turn", manifest.TurnID, "role", manifest.Role, "exit_code", manifest.ExitCode,
		"timed_out", manifest.TimedOut, "aborted", manifest.Aborted, "fallback_reason", CutText(oneLine(manifest.FallbackReason), 300),
		"stderr", CutText(oneLine(result.Error), 300), "final_text", CutText(oneLine(result.FinalText), 300), "read_error", err)
	why := ""
	switch {
	case manifest.Aborted:
		why = ": the control plane aborted it"
	case review.ReportsQuotaRefusal(result.FinalText):
		why = ": the provider or factory-broker refused a call for quota"
	}
	return refuse(RefusedTurn, "the turn ended with exit code %d (timed out: %t)%s", manifest.ExitCode, manifest.TimedOut, why)
}

// theIntent returns the only intent of type T in a turn.
func theIntent[T any](ctx context.Context, a *AuthorApplyActivities, ref OrchestratorTurnRef) (*T, error) {
	intents, err := a.committedIntents(ctx, ref)
	if err != nil {
		return nil, err
	}
	for _, intent := range intents.Intents {
		if in, ok := intent.(*T); ok {
			return in, nil
		}
	}
	return nil, refuse(RefusedTurn, "the turn has no such intent")
}
