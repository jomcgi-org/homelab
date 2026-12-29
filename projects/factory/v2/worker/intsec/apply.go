// invariant: HOME-392-1
// invariant: FACT-10
package intsec

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"go.temporal.io/sdk/temporal"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
)

// --- Compact Activity Payloads (<= 16 KiB, zero raw finding text!) ----------

// PrepareIntsecPassInput requests preparation of an INTSEC scheduled pass
// (intsec-triage or intsec-audit) without returning raw vulnerability payloads.
type PrepareIntsecPassInput struct {
	PassName     string `json:"pass_name"`
	Bucket       string `json:"bucket"`
	TurnID       string `json:"turn_id"`
	TurnSequence int    `json:"turn_sequence"`
	MaxIssues    int    `json:"max_issues,omitempty"`
}

// PrepareIntsecPassResult is the compact (< 16 KiB) preparation receipt.
// Finding bodies NEVER appear in Temporal history.
type PrepareIntsecPassResult struct {
	Action         string   `json:"action"` // "run" or "skip"
	SkipReason     string   `json:"skip_reason,omitempty"`
	Atespace       string   `json:"atespace"`
	ActorTemplate  string   `json:"actor_template"`
	Pool           string   `json:"pool"`
	MaxTurnSeconds int      `json:"max_turn_seconds"`
	MaxTurns       int      `json:"max_turns"`
	IssueIDs       []int64  `json:"issue_ids,omitempty"`
	FindingKeys    []string `json:"finding_keys,omitempty"`
	TargetFiles    []string `json:"target_files,omitempty"`
}

// StageIntsecInputsInput requests staging the private prompt and untrusted
// finding JSON directly into factory-artifacts-intsec (factory-intsec-bundles).
type StageIntsecInputsInput struct {
	PassName     string  `json:"pass_name"`
	Bucket       string  `json:"bucket"`
	TurnID       string  `json:"turn_id"`
	TurnSequence int     `json:"turn_sequence"`
	IssueIDs     []int64 `json:"issue_ids,omitempty"`
}

// StageIntsecInputsResult returns compact factory-intsec-bundles S3 refs.
type StageIntsecInputsResult struct {
	StagedInputs []activities.InputRef `json:"staged_inputs,omitempty"`
}

// VerifyAndApplyIntsecInput triggers fail-closed FACT-10 bundle/coverage
// verification and isolated INTSEC triage/audit application.
type VerifyAndApplyIntsecInput struct {
	PassName       string   `json:"pass_name"`
	Bucket         string   `json:"bucket"`
	TurnID         string   `json:"turn_id"`
	TurnSequence   int      `json:"turn_sequence"`
	ManifestKey    string   `json:"manifest_key"`
	ManifestSHA256 string   `json:"manifest_sha256"`
	IssueIDs       []int64  `json:"issue_ids,omitempty"`
	TargetFiles    []string `json:"target_files,omitempty"`
}

// VerifyAndApplyIntsecResult is the compact receipt returned to ScheduledPassWorkflow.
type VerifyAndApplyIntsecResult struct {
	Status           string `json:"status"`
	VerdictsApplied  int    `json:"verdicts_applied,omitempty"`
	VerdictsRejected int    `json:"verdicts_rejected,omitempty"`
	TicketsFiled     int    `json:"tickets_filed,omitempty"`
	FindingsIgnored  int    `json:"findings_ignored,omitempty"`
	AlertsDismissed  int    `json:"alerts_dismissed,omitempty"`
	NeedsDismissal   int    `json:"needs_dismissal,omitempty"`
	ContinueNextTurn bool   `json:"continue_next_turn,omitempty"`
}

// --- Collaborator Interfaces ------------------------------------------------

// PrivateIntsecIssue is an issue from the private INTSEC tracker project.
type PrivateIntsecIssue struct {
	ID          int64
	Identifier  string
	Description string
	Labels      []string
	Comments    []string
}

// IntsecTracker abstracts private INTSEC project reads and comments (homelab-intsec key).
type IntsecTracker interface {
	ListOpenSyncIssues(ctx context.Context, project, syncLabel string) ([]PrivateIntsecIssue, error)
	GetIssue(ctx context.Context, issueID int64) (*PrivateIntsecIssue, error)
	PostComment(ctx context.Context, issueID int64, idempotencyKey, body string) error
	AddLabel(ctx context.Context, issueID int64, label string) error
}

// HomeFixTracker abstracts neutral HOME ticket creation (homelab-intsec-fix key).
type HomeFixTracker interface {
	FindByRef(ctx context.Context, project, ref string) (string, error)
	CreateNeutralIssue(ctx context.Context, ticket NeutralHomeTicket) (string, error)
}

// SemgrepTriageClient marks verified false positives Ignored in Semgrep.
type SemgrepTriageClient interface {
	IgnoreFinding(ctx context.Context, product string, findingID int64, reason, note string) ([]int64, error)
}

// DependabotTriageClient dismisses verified false-positive Dependabot alerts on GitHub.
type DependabotTriageClient interface {
	DismissAlert(ctx context.Context, alertNumber int64, dismissedReason, comment string) error
}

// AuditFindingRecorder records private audit turn outputs inside INTSEC only.
type AuditFindingRecorder interface {
	RecordAuditTurn(ctx context.Context, turnID string, bundle *VerifiedIntsecBundle) (continueNext bool, recorded int, err error)
}

// ApplyActivities implements the isolated intsec-apply Temporal activities.
type ApplyActivities struct {
	Domain        DomainConfig
	Artifacts     IntsecArtifactsStore
	IntsecStore   IntsecTracker
	HomeFixes     HomeFixTracker
	Advisories    AreaAdvisoryMessenger
	Semgrep       SemgrepTriageClient
	Dependabot    DependabotTriageClient
	AuditStore    AuditFindingRecorder
	SyncLabel     string
	DismissLabel  string
	Assignee      string
	MaxIssues     int
	AllowLoopback bool
}

func (a *ApplyActivities) validateDomain() error {
	return ValidateApplyDomain(a.Domain, a.AllowLoopback)
}

// PrepareIntsecPass loads untriaged INTSEC findings (for intsec-triage) or
// prepares an intsec-audit turn without leaking raw finding payloads into Temporal.
func (a *ApplyActivities) PrepareIntsecPass(ctx context.Context, in PrepareIntsecPassInput) (PrepareIntsecPassResult, error) {
	if err := a.validateDomain(); err != nil {
		return PrepareIntsecPassResult{}, err
	}
	spec, ok := schedules.LookupPass(in.PassName)
	if !ok || spec.Mode != schedules.PassModeIntsec {
		return PrepareIntsecPassResult{}, fmt.Errorf("prepare intsec pass: %q is not an INTSEC pass", in.PassName)
	}
	if err := GuardAtespace(spec.Atespace); err != nil {
		return PrepareIntsecPassResult{}, err
	}

	res := PrepareIntsecPassResult{
		Action:         "run",
		Atespace:       Atespace,
		ActorTemplate:  spec.ActorTemplate,
		Pool:           spec.Pool,
		MaxTurnSeconds: spec.MaxTurnSeconds,
		MaxTurns:       spec.MaxTurns,
	}

	if spec.Name == schedules.PassIntsecAudit {
		return res, nil
	}

	if a.IntsecStore == nil {
		return PrepareIntsecPassResult{}, errors.New("prepare intsec pass: IntsecStore not configured")
	}
	syncLabel := a.SyncLabel
	if syncLabel == "" {
		syncLabel = "semgrep-sync"
	}
	maxIssues := in.MaxIssues
	if maxIssues <= 0 {
		maxIssues = a.MaxIssues
	}
	if maxIssues <= 0 {
		maxIssues = 10
	}

	issues, err := a.IntsecStore.ListOpenSyncIssues(ctx, a.Domain.IntsecProject, syncLabel)
	if err != nil {
		return PrepareIntsecPassResult{}, err
	}
	sort.Slice(issues, func(i, j int) bool { return issues[i].ID < issues[j].ID })

	for _, is := range issues {
		if len(res.IssueIDs) >= maxIssues {
			break
		}
		f, parsed := ParseFinding(is.ID, is.Identifier, is.Description)
		if !parsed {
			continue
		}
		if alreadyTriaged(is.Comments, f.Key) {
			continue
		}
		res.IssueIDs = append(res.IssueIDs, f.IssueID)
		res.FindingKeys = append(res.FindingKeys, f.Key)
		res.TargetFiles = append(res.TargetFiles, f.Key)
	}
	if len(res.IssueIDs) == 0 {
		res.Action = "skip"
		res.SkipReason = "no_pending_findings"
	}
	return res, nil
}

// StageIntsecInputs writes the private prompt and untrusted finding JSON
// directly into factory-artifacts-intsec (never Temporal history).
func (a *ApplyActivities) StageIntsecInputs(ctx context.Context, in StageIntsecInputsInput) (StageIntsecInputsResult, error) {
	if err := a.validateDomain(); err != nil {
		return StageIntsecInputsResult{}, err
	}
	if a.Artifacts == nil {
		return StageIntsecInputsResult{}, errors.New("stage intsec inputs: Artifacts store not configured")
	}
	spec, ok := schedules.LookupPass(in.PassName)
	if !ok || spec.Mode != schedules.PassModeIntsec {
		return StageIntsecInputsResult{}, fmt.Errorf("stage intsec inputs: %q is not an INTSEC pass", in.PassName)
	}

	var staged []activities.InputRef

	promptKey, promptSHA, err := a.Artifacts.PutInput(ctx, in.TurnID, "prompt.md", []byte(spec.StaticPrompt), "text/markdown")
	if err != nil {
		return StageIntsecInputsResult{}, err // a conflict ends the turn, so it stays as it is
	}
	staged = append(staged, activities.InputRef{Name: "prompt.md", S3Key: promptKey, SHA256: promptSHA})

	if spec.Name == schedules.PassIntsecTriage && len(in.IssueIDs) > 0 {
		if a.IntsecStore == nil {
			return StageIntsecInputsResult{}, errors.New("stage intsec inputs: IntsecStore not configured")
		}
		type wireFinding struct {
			Issue   int64           `json:"issue"`
			Key     string          `json:"key"`
			Product string          `json:"product"`
			Data    json.RawMessage `json:"data"`
		}
		batch := make([]wireFinding, 0, len(in.IssueIDs))
		for _, id := range in.IssueIDs {
			is, err := a.IntsecStore.GetIssue(ctx, id)
			if err != nil {
				return StageIntsecInputsResult{}, fmt.Errorf("load INTSEC issue %d: %w", id, err)
			}
			if is == nil {
				continue
			}
			if f, ok := ParseFinding(is.ID, is.Identifier, is.Description); ok {
				batch = append(batch, wireFinding{
					Issue:   f.IssueID,
					Key:     f.Key,
					Product: f.Product,
					Data:    f.Data,
				})
			}
		}
		encoded, err := json.Marshal(batch)
		if err != nil {
			return StageIntsecInputsResult{}, err
		}
		fKey, fSHA, err := a.Artifacts.PutInput(ctx, in.TurnID, "findings.json", encoded, "application/json")
		if err != nil {
			return StageIntsecInputsResult{}, err
		}
		staged = append(staged, activities.InputRef{Name: "findings.json", S3Key: fKey, SHA256: fSHA})
	}

	return StageIntsecInputsResult{StagedInputs: staged}, nil
}

// VerifyAndApplyIntsecPass enforces fail-closed FACT-10 bundle & coverage
// verification BEFORE applying any INTSEC triage verdicts (including Semgrep
// ignores and Dependabot dismissals) or filing strictly neutral HOME tickets.
func (a *ApplyActivities) VerifyAndApplyIntsecPass(ctx context.Context, in VerifyAndApplyIntsecInput) (VerifyAndApplyIntsecResult, error) {
	if err := a.validateDomain(); err != nil {
		return VerifyAndApplyIntsecResult{}, err
	}
	spec, ok := schedules.LookupPass(in.PassName)
	if !ok || spec.Mode != schedules.PassModeIntsec {
		return VerifyAndApplyIntsecResult{}, fmt.Errorf("apply intsec pass: %q is not an INTSEC pass", in.PassName)
	}

	// FACT-10 fail-closed gate: verify manifest, artifact digests, and complete
	// coverage BEFORE any verdict parsing or Semgrep/Dependabot mutation.
	bundle, err := VerifyIntsecBundle(ctx, a.Artifacts, in.TurnID, in.ManifestSHA256, in.TargetFiles)
	if err != nil {
		return VerifyAndApplyIntsecResult{}, rejects(err)
	}

	if spec.Name == schedules.PassIntsecAudit {
		if a.AuditStore == nil {
			return VerifyAndApplyIntsecResult{Status: "completed"}, nil
		}
		cont, recorded, err := a.AuditStore.RecordAuditTurn(ctx, in.TurnID, bundle)
		if err != nil {
			return VerifyAndApplyIntsecResult{}, err
		}
		return VerifyAndApplyIntsecResult{
			Status:           "completed",
			VerdictsApplied:  recorded,
			ContinueNextTurn: cont,
		}, nil
	}

	if a.IntsecStore == nil {
		return VerifyAndApplyIntsecResult{}, errors.New("apply intsec pass: IntsecStore not configured")
	}

	// Rebuild authoritative findings directly from INTSEC tracker (never trust model text for finding IDs).
	batch := make(map[int64]Finding, len(in.IssueIDs))
	for _, id := range in.IssueIDs {
		is, err := a.IntsecStore.GetIssue(ctx, id)
		if err != nil {
			return VerifyAndApplyIntsecResult{}, fmt.Errorf("reload INTSEC issue %d: %w", id, err)
		}
		if is == nil {
			continue
		}
		if f, ok := ParseFinding(is.ID, is.Identifier, is.Description); ok {
			batch[f.IssueID] = f
		}
	}

	verdicts, rejected, err := ParseTriageVerdicts(bundle.Result.FinalText, batch)
	if err != nil {
		return VerifyAndApplyIntsecResult{}, rejects(err)
	}

	res := VerifyAndApplyIntsecResult{
		Status:           "completed",
		VerdictsRejected: len(rejected),
	}

	// One finding does not stop the others. Only an outage needs another attempt.
	var errs []error
	outage := false
	for _, v := range verdicts {
		var err error
		switch v.Verdict {
		case VerdictReal, VerdictSecret:
			err = a.applyTicket(ctx, batch[v.Issue], v, &res)
		case VerdictFalsePositive:
			if err = a.applyFalsePositive(ctx, batch[v.Issue], v, &res); err == nil {
				res.VerdictsApplied++
			}
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("INTSEC issue %d: %w", v.Issue, err))
			outage = outage || !errors.Is(err, conflict.ErrRefused) && !conflict.IsConflict(err)
		}
	}
	err = errors.Join(errs...)
	if err != nil && !outage {
		err = temporal.NewNonRetryableApplicationError(err.Error(), ErrorTypeVerdictRefused, err)
	}
	return res, err
}

// applyTicket files the ticket of a finding, and then writes its record.
func (a *ApplyActivities) applyTicket(ctx context.Context, f Finding, v TriageVerdict, res *VerifyAndApplyIntsecResult) error {
	if a.HomeFixes == nil {
		return errors.New("apply intsec pass: HomeFixes tracker not configured")
	}
	ref := deterministicTicketRef(f.Key, v.Verdict)
	ticket, err := BuildNeutralHomeTicket(a.Domain.HomeFixProject, f, v, ref, a.Assignee)
	if err != nil {
		res.VerdictsRejected++
		return nil
	}

	// Record intent on private INTSEC issue before creating HOME ticket for crash idempotency.
	intentBody := fmt.Sprintf("%sfinding=%s verdict=%s ref=%s\n", IntentMarkerPrefix, f.Key, v.Verdict, ref)
	if err := a.IntsecStore.PostComment(ctx, f.IssueID, "intent/"+f.Key+"/"+ref, intentBody); err != nil {
		return err
	}

	// An earlier turn can have filed the ticket with the other verdict, and ended
	// before the record.
	var ticketKey string
	for _, verdict := range []string{VerdictReal, VerdictSecret} {
		ticketKey, err = a.HomeFixes.FindByRef(ctx, a.Domain.HomeFixProject, deterministicTicketRef(f.Key, verdict))
		if err != nil {
			return err
		}
		if ticketKey != "" {
			break
		}
	}
	created := ticketKey == ""
	if created {
		ticketKey, err = a.HomeFixes.CreateNeutralIssue(ctx, ticket)
		if err != nil {
			return err
		}
		res.TicketsFiled++
	}

	outcome := OutcomeFiled
	if v.Verdict == VerdictSecret {
		outcome = OutcomeRotate
	}
	recBody := fmt.Sprintf("%sfinding=%s verdict=%s outcome=%s ticket=%s\n\nPrivate triage recorded.",
		RecordMarkerPrefix, f.Key, v.Verdict, outcome, ticketKey)
	if err := a.IntsecStore.PostComment(ctx, f.IssueID, "record/"+f.Key, recBody); err != nil {
		return err
	}
	res.VerdictsApplied++
	// Delivery is best effort. A replay that found the ticket skips the wake.
	if created && v.Verdict == VerdictReal && a.Advisories != nil {
		a.sendAdvisory(ctx, f, ticketKey)
	}
	return nil
}

func (a *ApplyActivities) applyFalsePositive(ctx context.Context, f Finding, v TriageVerdict, res *VerifyAndApplyIntsecResult) error {
	dismissLabel := a.DismissLabel
	if dismissLabel == "" {
		dismissLabel = "needs-dismissal"
	}

	var outcome string
	switch f.Product {
	case "dependabot":
		mapped, ok := DependabotDismissReason(v.Reason)
		if !ok || a.Dependabot == nil || len(f.Alerts) == 0 {
			outcome = OutcomeNeedsDismissal
			if err := a.IntsecStore.AddLabel(ctx, f.IssueID, dismissLabel); err != nil {
				return err
			}
			res.NeedsDismissal++
		} else {
			comment := clipRunes(v.Note, MaxDependabotNoteRunes)
			for _, alertNum := range f.Alerts {
				if err := a.Dependabot.DismissAlert(ctx, alertNum, mapped, comment); err != nil {
					return fmt.Errorf("dismiss dependabot alert %d: %w", alertNum, err)
				}
				res.AlertsDismissed++
			}
			outcome = OutcomeDismissed
		}

	default: // sast, sca, secrets
		if a.Semgrep == nil || f.SemgrepID <= 0 {
			outcome = OutcomeNeedsDismissal
			if err := a.IntsecStore.AddLabel(ctx, f.IssueID, dismissLabel); err != nil {
				return err
			}
			res.NeedsDismissal++
		} else {
			if _, err := a.Semgrep.IgnoreFinding(ctx, f.Product, f.SemgrepID, v.Reason, v.Note); err != nil {
				return fmt.Errorf("ignore semgrep %s/%d: %w", f.Product, f.SemgrepID, err)
			}
			outcome = OutcomeIgnored
			res.FindingsIgnored++
		}
	}

	recBody := fmt.Sprintf("%sfinding=%s verdict=%s outcome=%s\n\nVerified FACT-10 complete coverage before applying %s.",
		RecordMarkerPrefix, f.Key, v.Verdict, outcome, outcome)
	return a.IntsecStore.PostComment(ctx, f.IssueID, "record/"+f.Key, recBody)
}

func alreadyTriaged(comments []string, findingKey string) bool {
	want := "finding=" + findingKey
	for _, c := range comments {
		firstLine, _, _ := strings.Cut(c, "\n")
		if strings.HasPrefix(firstLine, RecordMarkerPrefix) && strings.Contains(firstLine, want) {
			return true
		}
	}
	return false
}

func deterministicTicketRef(findingKey, verdict string) string {
	sum := sha256.Sum256([]byte(findingKey + ":" + verdict))
	return "t-" + hex.EncodeToString(sum[:8])
}

func clipRunes(s string, maxRunes int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= maxRunes {
		return string(r)
	}
	return string(r[:maxRunes]) + "..."
}

// FormatIssueIDs returns a comma-separated list of issue IDs for audit logging.
func FormatIssueIDs(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(parts, ",")
}
