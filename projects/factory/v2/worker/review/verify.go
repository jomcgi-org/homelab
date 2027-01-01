// invariant: FACT-10
// invariant: HOME-278-1
// invariant: HOME-2813-1
package review

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"
)

const (
	maxModelVerifyResponseBytes = 64 * 1024
	defaultModelVerifyTimeout   = 2 * time.Minute

	// maxFindingIDBytes and maxRoundEntries let two lists of IDs fit into a
	// payload.
	maxFindingIDBytes = 100
)

// ErrorTypeTurnRejected is the type of the error that VerifyAndPublishReview
// gives for a turn without a complete report. The same turn never passes.
const ErrorTypeTurnRejected = "TurnRejected"

// ErrorTypeGoalRejected discards only the goal turn. A failed bundle can
// contain private text even in a file name or a coverage error.
const ErrorTypeGoalRejected = "GoalRejected"

func rejectGoal(err error) error {
	if IsOutage(err) {
		return fmt.Errorf("%w: cannot read the goal bundle", errOutage)
	}
	return temporal.NewNonRetryableApplicationError("the goal turn gave no valid answer", ErrorTypeGoalRejected, nil, errors.Is(err, errQuotaRefused))
}

// errOutage marks the failure of a service, which says nothing about the turn.
var errOutage = errors.New("service outage")

// errQuotaRefused marks a turn that ended because a call got no Claude quota.
var errQuotaRefused = errors.New("the provider or factory-broker refused a call for quota")

// refusedRE is the HTTP status in Claude Code's report of a refused request:
// `API Error: Request rejected (429) · {"factory_error":"claude_quota_warning"}`.
var refusedRE = regexp.MustCompile(`API Error: (?:Request rejected \()?429\b`)

// ReportsQuotaRefusal says if the last message of a failed turn is Claude Code's
// report of a request that got no quota.
func ReportsQuotaRefusal(finalText string) bool { return refusedRE.MatchString(finalText) }

// QuotaRefused says if err rejects a turn that ended for want of Claude quota.
func QuotaRefused(err error) bool {
	var appErr *temporal.ApplicationError
	var refused bool
	return errors.As(err, &appErr) && (appErr.Type() == ErrorTypeTurnRejected || appErr.Type() == ErrorTypeGoalRejected) && appErr.HasDetails() &&
		appErr.Details(&refused) == nil && refused
}

// IsOutage says if err is the failure of a service, and not of the turn.
func IsOutage(err error) bool { return errors.Is(err, errOutage) }

// rejects makes err reject the turn, unless a service failed.
func rejects(err error) error {
	if errors.Is(err, errOutage) {
		return err
	}
	return temporal.NewNonRetryableApplicationError(err.Error(), ErrorTypeTurnRejected, err, errors.Is(err, errQuotaRefused))
}

// VerifiedTurnBundle holds the cryptographically and scope-verified artifacts
// from a committed review turn (FACT-10).
type VerifiedTurnBundle struct {
	Manifest TurnManifest
	Result   TurnResult
	Coverage CoverageReport
	Report   ReviewReport
}

// CheckCommit rejects a turn that read another commit. A reviewer without a
// checkout names no commit in its manifest.
func (b *VerifiedTurnBundle) CheckCommit(headSHA, treeSHA string) error {
	if got := strings.TrimSpace(b.Manifest.HeadSHA); got != "" && !strings.EqualFold(got, strings.TrimSpace(headSHA)) {
		return fmt.Errorf("the turn read the commit %s, want %s", got, headSHA)
	}
	if got := strings.TrimSpace(b.Manifest.TreeSHA); got != "" && !strings.EqualFold(got, strings.TrimSpace(treeSHA)) {
		return fmt.Errorf("the turn read the tree %s, want %s", got, treeSHA)
	}
	return nil
}

// VerifyTurnBundle implements FACT-10 fail-closed verification of a committed
// review turn bundle:
//  1. Fetches manifest.json and verifies its SHA-256 matches expectedManifestSHA256.
//  2. Confirms turn_id matches, exit_code == 0, and !timed_out.
//  3. Fetches and verifies SHA-256 + exact byte size of every artifact listed in manifest.json,
//     requiring both result.json and coverage.json.
//  4. Verifies coverage.json has status == "complete", zero skipped_files, zero degraded_reasons,
//     and covers every expected target file (ignoring any child-reported closure_eligible: true).
//  5. Parses the structured ReviewReport JSON from result.json, stripping any agent-supplied
//     service-only Kind overrides.
//
// For a Codex turn, step 4 also counts the files that the commands in the verified
// transcript opened (codexCoverage).
//
// A failed read that is not a missing blob is an outage.
func VerifyTurnBundle(
	ctx context.Context,
	store BlobReader,
	turnID string,
	expectedManifestSHA256 string,
	expectedTargetFiles []string,
) (*VerifiedTurnBundle, error) {
	return verifyTurnBundle(ctx, store, turnID, "", expectedManifestSHA256, func(TurnManifest) []string { return expectedTargetFiles })
}

// verifyTurnBundle is VerifyTurnBundle for the blobs under dir, which is the wake of
// a resident turn or empty. targets gives the files that the turn had to read.
func verifyTurnBundle(ctx context.Context, store BlobReader, turnID, dir, expectedManifestSHA256 string, targets func(TurnManifest) []string) (*VerifiedTurnBundle, error) {
	bundle, err := verifyTurnArtifacts(ctx, store, turnID, dir, expectedManifestSHA256, targets)
	if err != nil {
		return nil, err
	}
	bundle.Report, err = ParseReviewReport(bundle.Result.FinalText)
	if err != nil {
		return nil, fmt.Errorf("parse review report from result.json: %w", err)
	}
	return bundle, nil
}

// VerifyGoalTurnBundle checks the same artifacts and checkout as a code
// review before reading the private answer. The caller supplies the PR scope.
func VerifyGoalTurnBundle(ctx context.Context, store BlobReader, turnID, manifestSHA256, treeSHA string, goal Goal, in PromptInput) (*GoalAnswer, error) {
	bundle, err := verifyTurnArtifacts(ctx, store, turnID, "", manifestSHA256, func(TurnManifest) []string { return compactTargetFiles(in.ChangedFiles) })
	if err != nil {
		return nil, err
	}
	if err := bundle.CheckCommit(in.HeadSHA, treeSHA); err != nil {
		return nil, err
	}
	return ParseGoal(bundle.Result.FinalText, len(goal.Lines))
}

// verifyTurnArtifacts checks FACT-10 before either parser sees the final text.
func verifyTurnArtifacts(ctx context.Context, store BlobReader, turnID, dir, expectedManifestSHA256 string, targets func(TurnManifest) []string) (*VerifiedTurnBundle, error) {
	if store == nil {
		return nil, errors.New("verify turn bundle: artifacts store not configured")
	}
	if strings.TrimSpace(turnID) == "" {
		return nil, errors.New("verify turn bundle: turn_id is required")
	}
	want := strings.TrimSpace(expectedManifestSHA256)
	if want == "" {
		return nil, errors.New("verify turn bundle: a committed manifest digest is required")
	}

	getBlob := func(name string) ([]byte, error) {
		data, err := store.GetBlob(ctx, turnID, name)
		if err != nil && !isNotFoundErr(err) {
			err = fmt.Errorf("%w: %w", errOutage, err)
		}
		return data, err
	}
	manifestRaw, err := getBlob(dir + "manifest.json")
	if err != nil {
		return nil, fmt.Errorf("fetch manifest.json: %w", err)
	}
	actualManifestSHA := sha256Hex(manifestRaw)
	if !strings.EqualFold(actualManifestSHA, want) {
		return nil, fmt.Errorf("manifest.json sha256 mismatch: got %s, want %s", actualManifestSHA, want)
	}

	var manifest TurnManifest
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		return nil, fmt.Errorf("parse manifest.json: %w", err)
	}
	if manifest.TurnID != turnID {
		return nil, fmt.Errorf("manifest turn_id %q does not match expected %q", manifest.TurnID, turnID)
	}
	if manifest.TimedOut {
		return nil, errors.New("review turn timed out before clean completion")
	}
	if manifest.Aborted {
		return nil, errors.New("review turn was aborted")
	}
	if manifest.ExitCode != 0 {
		// The result only says why the turn failed, so a missing one is no error.
		var res TurnResult
		raw, err := getBlob(dir + "result.json")
		if errors.Is(err, errOutage) {
			return nil, fmt.Errorf("fetch result.json: %w", err)
		}
		if err == nil && json.Unmarshal(raw, &res) == nil && ReportsQuotaRefusal(res.FinalText) {
			return nil, fmt.Errorf("review turn exited with non-zero code %d: %w", manifest.ExitCode, errQuotaRefused)
		}
		return nil, fmt.Errorf("review turn exited with non-zero code %d", manifest.ExitCode)
	}
	if len(manifest.Artifacts) == 0 {
		return nil, errors.New("manifest lists no artifacts")
	}

	blobs := make(map[string][]byte, len(manifest.Artifacts))
	seen := make(map[string]bool, len(manifest.Artifacts))
	for _, entry := range manifest.Artifacts {
		name := strings.TrimSpace(entry.Name)
		plain, inDir := strings.CutPrefix(name, dir)
		if plain == "" {
			return nil, errors.New("manifest contains artifact with empty name")
		}
		if !inDir {
			return nil, fmt.Errorf("manifest artifact %q is of another turn", name)
		}
		if seen[name] {
			return nil, fmt.Errorf("manifest lists duplicate artifact %q", name)
		}
		seen[name] = true
		if strings.TrimSpace(entry.SHA256) == "" {
			return nil, fmt.Errorf("manifest artifact %q is missing sha256", name)
		}
		data, err := getBlob(name)
		if err != nil {
			return nil, fmt.Errorf("fetch artifact %q: %w", name, err)
		}
		if int64(len(data)) != entry.Size {
			return nil, fmt.Errorf("artifact %q size mismatch: got %d, want %d", name, len(data), entry.Size)
		}
		gotSHA := sha256Hex(data)
		if !strings.EqualFold(gotSHA, strings.TrimSpace(entry.SHA256)) {
			return nil, fmt.Errorf("artifact %q sha256 mismatch: got %s, want %s", name, gotSHA, entry.SHA256)
		}
		blobs[plain] = data
	}

	covRaw, ok := blobs["coverage.json"]
	if !ok {
		return nil, errors.New("manifest is missing required coverage.json")
	}
	resRaw, ok := blobs["result.json"]
	if !ok {
		return nil, errors.New("manifest is missing required result.json")
	}

	var coverage CoverageReport
	if err := json.Unmarshal(covRaw, &coverage); err != nil {
		return nil, fmt.Errorf("parse coverage.json: %w", err)
	}
	if isCodex(manifest.CLI) {
		coverage = codexCoverage(coverage, blobs[transcriptBlob])
	}
	if err := ValidateCoverage(coverage, targets(manifest)); err != nil {
		return nil, err
	}

	var turnRes TurnResult
	if err := json.Unmarshal(resRaw, &turnRes); err != nil {
		return nil, fmt.Errorf("parse result.json: %w", err)
	}
	if turnRes.TurnID != "" && turnRes.TurnID != turnID {
		return nil, fmt.Errorf("result.json turn_id %q does not match expected %q", turnRes.TurnID, turnID)
	}
	if turnRes.ExitCode != 0 || turnRes.TimedOut {
		return nil, fmt.Errorf("result.json indicates failed turn (exit=%d timed_out=%v)", turnRes.ExitCode, turnRes.TimedOut)
	}

	return &VerifiedTurnBundle{
		Manifest: manifest,
		Result:   turnRes,
		Coverage: coverage,
	}, nil
}

// ValidateCoverage enforces FACT-10 scope completeness. Child-reported
// closure_eligible: true carries zero authority and is ignored.
func ValidateCoverage(cov CoverageReport, expectedTargetFiles []string) error {
	if len(cov.SkippedFiles) > 0 {
		return fmt.Errorf("coverage skipped %d file(s): %s", len(cov.SkippedFiles), strings.Join(cov.SkippedFiles, ", "))
	}
	if len(cov.DegradedReasons) > 0 {
		return fmt.Errorf("coverage degraded: %s", strings.Join(cov.DegradedReasons, "; "))
	}
	if strings.ToLower(strings.TrimSpace(cov.Status)) != "complete" {
		return fmt.Errorf("coverage status is %q, require complete", cov.Status)
	}
	inspected := make(map[string]bool, len(cov.InspectedFiles))
	for _, f := range cov.InspectedFiles {
		if c := cleanRepoPath(f); c != "" {
			inspected[c] = true
		}
	}
	for _, target := range expectedTargetFiles {
		c := cleanRepoPath(target)
		if c == "" {
			continue
		}
		if !inspected[c] {
			return fmt.Errorf("coverage missing expected target file %q", c)
		}
	}
	for _, target := range cov.TargetFiles {
		c := cleanRepoPath(target)
		if c == "" {
			continue
		}
		if !inspected[c] {
			return fmt.Errorf("coverage target file %q was not inspected", c)
		}
	}
	return nil
}

var fencedObjectRe = regexp.MustCompile("(?i)```(?:json\\w*)?\\s*\\{")

// ParseReviewReport extracts and validates the reviewer agent's JSON findings
// report from raw final text (either raw JSON or fenced markdown blocks). The
// text must have one report, with a summary and a findings list, and a block must
// end after its object: any other text is an error, and no review without findings.
// Agent-supplied service-only fields (Kind) are cleared so an agent cannot forge
// service holds or bypass findings policy.
func ParseReviewReport(text string) (ReviewReport, error) {
	var objects []json.RawMessage
	if rest := strings.TrimSpace(text); strings.HasPrefix(rest, "{") {
		objects = append(objects, json.RawMessage(rest))
	} else {
		for start := fencedObjectRe.FindStringIndex(rest); start != nil; start = fencedObjectRe.FindStringIndex(rest) {
			rest = rest[start[1]-1:]
			var object json.RawMessage
			dec := json.NewDecoder(strings.NewReader(rest))
			if err := dec.Decode(&object); err != nil {
				return ReviewReport{}, fmt.Errorf("decode review JSON: %w", err)
			}
			objects = append(objects, object)
			rest = strings.TrimSpace(rest[dec.InputOffset():])
			if !strings.HasPrefix(rest, "```") {
				return ReviewReport{}, errors.New("a JSON block of the review output does not end after its object")
			}
		}
	}
	var reports []ReviewReport
	for _, object := range objects {
		var r ReviewReport
		if err := json.Unmarshal(object, &r); err != nil {
			return ReviewReport{}, fmt.Errorf("decode review JSON: %w", err)
		}
		if r.Findings != nil {
			reports = append(reports, r)
		}
	}
	if len(reports) != 1 {
		return ReviewReport{}, fmt.Errorf("the review output has %d reports with a findings list, want one", len(reports))
	}
	report := reports[0]
	if strings.TrimSpace(report.Summary) == "" {
		return ReviewReport{}, errors.New("the report has no summary")
	}
	report.Findings = slices.DeleteFunc(report.Findings, goalFinding)
	for i := range report.Findings {
		f := &report.Findings[i]
		f.ID = strings.TrimSpace(f.ID)
		f.ID = strings.ToValidUTF8(f.ID[:min(len(f.ID), maxFindingIDBytes)], "")
		f.Severity = strings.ToLower(strings.TrimSpace(f.Severity))
		if f.ID == "" {
			return ReviewReport{}, fmt.Errorf("finding[%d] missing id", i)
		}
		switch f.Severity {
		case SeverityCritical, SeverityHigh, SeverityMedium, SeverityLow:
		default:
			return ReviewReport{}, fmt.Errorf("finding %q has invalid severity %q", f.ID, f.Severity)
		}
		// Agents cannot declare service-owned Kind values.
		f.Kind = KindDefect
		f.Verdict = ""
		f.Advisory = false
	}
	return report, nil
}

// --- Loopback model-verifier Sidecar Client ---------------------------------

// HTTPModelVerifier calls the loopback model-verifier sidecar endpoint.
type HTTPModelVerifier struct {
	Endpoint   string
	HTTPClient *http.Client
}

// Verify posts req to the model-verifier sidecar, retrying HTTP 503 busy replies
// briefly until ctx expires, and enforces strict receipt matching (head, mode,
// config, input, violation-trace consistency). A run that takes too long is no
// outage: the next try takes as long.
func (v *HTTPModelVerifier) Verify(ctx context.Context, req ModelVerifyRequest) (*ModelVerifyReceipt, error) {
	endpoint := strings.TrimSpace(v.Endpoint)
	if endpoint == "" {
		return nil, errors.New("model-verifier endpoint not configured")
	}
	if strings.TrimSpace(req.Head) == "" || strings.TrimSpace(req.Mode) == "" || strings.TrimSpace(req.Config) == "" {
		return nil, errors.New("model-verifier request requires head, mode, and config")
	}
	encoded, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	hc := v.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: defaultModelVerifyTimeout}
	}

	for attempt := 0; attempt < 5; attempt++ {
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(encoded))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		resp, err := hc.Do(httpReq)
		var timeout interface{ Timeout() bool }
		switch {
		case errors.As(err, &timeout) && timeout.Timeout():
			return nil, fmt.Errorf("model-verifier gave no receipt in time: %w", err)
		case err != nil:
			return nil, fmt.Errorf("model-verifier unavailable: %w: %w", errOutage, err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxModelVerifyResponseBytes+1))
		resp.Body.Close()

		if resp.StatusCode == http.StatusServiceUnavailable {
			select {
			case <-ctx.Done():
				return nil, fmt.Errorf("model-verifier busy: %w: %w", errOutage, ctx.Err())
			case <-time.After(200 * time.Millisecond):
				continue
			}
		}
		if readErr != nil {
			return nil, fmt.Errorf("read model-verifier response: %w: %w", errOutage, readErr)
		}
		if len(raw) > maxModelVerifyResponseBytes {
			return nil, errors.New("model-verifier receipt exceeds 64 KiB limit")
		}
		switch {
		case resp.StatusCode >= http.StatusInternalServerError:
			return nil, fmt.Errorf("model-verifier: %w: HTTP %d", errOutage, resp.StatusCode)
		case resp.StatusCode != http.StatusOK:
			return nil, fmt.Errorf("model-verifier HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		var receipt ModelVerifyReceipt
		if err := json.Unmarshal(raw, &receipt); err != nil {
			return nil, fmt.Errorf("decode model-verifier receipt: %w", err)
		}
		if err := ValidateModelReceipt(req, receipt); err != nil {
			return nil, err
		}
		return &receipt, nil
	}
	return nil, fmt.Errorf("model-verifier remained busy after retries: %w", errOutage)
}

// ValidateModelReceipt checks that a sidecar receipt matches the requested run
// and satisfies violation/trace consistency.
func ValidateModelReceipt(req ModelVerifyRequest, receipt ModelVerifyReceipt) error {
	if receipt.Head != req.Head || receipt.Mode != req.Mode || receipt.Config != req.Config || receipt.Input != req.Input {
		return errors.New("model-verifier receipt does not match requested run")
	}
	if (receipt.Status == "violation") != (strings.TrimSpace(receipt.Trace) != "") {
		return errors.New("model-verifier receipt violation/trace mismatch")
	}
	switch receipt.Status {
	case "complete", "violation": // ../../../harness/codex/factory-model
		return nil
	default:
		return fmt.Errorf("model-verifier receipt has non-passing status %q", receipt.Status)
	}
}

// --- Authoritative Verdict Computation --------------------------------------

// DefaultObserveModeLenses is empty so all lenses enforce by default.
var DefaultObserveModeLenses []string

func observeLenses(lenses []string) []string {
	if lenses == nil {
		return DefaultObserveModeLenses
	}
	return lenses
}

const evaluationLens = "evaluation-integrity"

// IsObserveOnlyFinding accepts only a rule on a changed file selected by
// the embedded skill. A Git path can itself contain colons.
func IsObserveOnlyFinding(f Finding, lenses, changedPaths []string) bool {
	if f.Kind == KindHold || f.Kind == KindEvidence || IsHumanGateFinding(f) ||
		strings.HasPrefix(f.ID, "semgrep:") || strings.HasPrefix(f.ID, ModelFindingPrefix) ||
		!slices.Contains(observeLenses(lenses), evaluationLens) {
		return false
	}
	p := cleanRepoPath(f.Path)
	if p == "" || !evaluationPath(p) || !slices.ContainsFunc(changedPaths, func(name string) bool { return cleanRepoPath(name) == p }) {
		return false
	}
	if rest, ok := strings.CutPrefix(f.ID, p+":"); ok {
		rule, _, _ := strings.Cut(rest, ":")
		return rule == evaluationLens
	}
	// A truncated path-first ID can end inside a filename that starts
	// with the lens name. It gives no proof of a rule.
	if strings.HasPrefix(p+":", f.ID) {
		return false
	}
	rest, ok := strings.CutPrefix(f.ID, evaluationLens+":")
	return ok && strings.TrimSpace(rest) != ""
}

// VerdictInput collects all independently verified inputs for ComputeVerdict.
type VerdictInput struct {
	ChangedPaths          []string
	ObserveModeLenses     []string
	NoReport              string // why no turn gave a report
	Findings              []Finding
	Gate                  GateEvalResult
	Semgrep               SemgrepStatus
	ModelViolations       []ModelVerifyReceipt
	RequiredChecksGreen   bool
	PendingRequiredChecks []string
	MergeGroupActive      bool
	MergeGroupHeadMatch   bool
	AuthorApproved        bool
	AuthorApprovedReason  string
	// VerifiedMaintainer says that the service verified the authorship of this
	// exact head, and no hold applies. Medium findings then advise only.
	VerifiedMaintainer bool
}

// VerdictResult is the authoritative review verdict computed by review-apply.
type VerdictResult struct {
	Verdict          string
	Conclusion       string
	BlockingFindings []Finding
	ObservedFindings []Finding
	HumanGatePending bool
	Summary          string
	// Lead is the part of Summary without the findings, for a complete review.
	Lead  string
	Title string
}

// approvalNeededTitle is the finding that the service adds for a human gate.
const approvalNeededTitle = "Needs an approving review on this exact head"

// ComputeVerdict combines code-review findings, Semgrep evidence (HOME-121-1),
// model-verifier receipts, FACT-11 human gates & Joe exact-head approval,
// required CI checks, and merge-group state into the final authoritative verdict.
func ComputeVerdict(in VerdictInput) VerdictResult {
	if in.NoReport != "" {
		return VerdictResult{
			Verdict:    VerdictNoReport,
			Conclusion: ConclusionFailure,
			Title:      noReportTitle,
			Summary:    in.NoReport,
		}
	}
	if in.AuthorApproved && !in.Gate.ReviewRequired && (!in.Semgrep.Configured || in.Semgrep.Verified) {
		return VerdictResult{
			Verdict:    VerdictAuthorApproved,
			Conclusion: ConclusionSuccess,
			Title:      AuthorApprovedNote,
			Summary:    in.AuthorApprovedReason,
		}
	}

	var blocking []Finding
	var codeBlocking int
	var gateFindings, advisory, observed []Finding
	for _, f := range in.Findings {
		if IsHumanGateFinding(f) {
			f.Kind = KindHold
			gateFindings = append(gateFindings, f)
			continue
		}
		if f.IsBlocking() && (!in.VerifiedMaintainer || f.Severity != SeverityMedium) {
			if IsObserveOnlyFinding(f, in.ObserveModeLenses, in.ChangedPaths) {
				observed = append(observed, f)
				continue
			}
			blocking = append(blocking, f)
			codeBlocking++
		} else {
			advisory = append(advisory, f)
		}
	}

	if in.Semgrep.Configured && !in.Semgrep.Verified {
		blocking = append(blocking, Finding{
			ID:       SemgrepFindingID,
			Severity: SeverityMedium,
			Kind:     KindHold,
			Title:    "Semgrep evidence unverified",
			Detail:   in.Semgrep.UnavailableReason,
		})
	}

	for _, mv := range in.ModelViolations {
		blocking = append(blocking, Finding{
			ID:       ModelFindingPrefix + mv.Config + ":" + mv.Invariant,
			Severity: SeverityHigh,
			Kind:     KindDefect,
			Title:    fmt.Sprintf("Model invariant %s violated (%s)", mv.Invariant, mv.Config),
			Detail:   mv.Trace,
		})
		codeBlocking++
	}

	if in.MergeGroupActive && !in.MergeGroupHeadMatch {
		blocking = append(blocking, Finding{
			ID:       "merge-group:head-mismatch",
			Severity: SeverityHigh,
			Kind:     KindHold,
			Title:    "Merge-group head does not match reviewed commit",
			Detail:   "The merge group is validating a different head commit.",
		})
	}

	gateFindingsInReport := len(gateFindings) > 0
	gateNeeded := in.Gate.Needed || gateFindingsInReport
	// Fail closed: a human-gate finding in the report clears only when the gate
	// was actually cleared by an exact-head approval or verified authorship.
	gateCleared := in.Gate.Cleared && (!gateFindingsInReport || in.Gate.JoeExactHeadApproved || in.Gate.ClearedByAuthorship)
	humanGatePending := gateNeeded && !gateCleared
	holdReasons := in.Gate.HoldReasons
	if humanGatePending && len(holdReasons) == 0 && gateFindingsInReport {
		holdReasons = []string{"has unresolved human-gate findings"}
	}
	if humanGatePending {
		blocking = append(blocking, Finding{
			ID:       HumanGateFindingID,
			Severity: SeverityHigh,
			Kind:     KindHold,
			Title:    approvalNeededTitle,
			Detail:   strings.Join(holdReasons, "; "),
		})
		blocking = append(blocking, gateFindings...)
	}

	slices.SortFunc(blocking, compareFindings)
	var result VerdictResult
	switch {
	case codeBlocking > 0 || (len(blocking) > 0 && !humanGatePending):
		result = VerdictResult{
			Verdict:          VerdictChangesRequested,
			Conclusion:       ConclusionFailure,
			BlockingFindings: blocking,
			HumanGatePending: humanGatePending,
			Title:            fmt.Sprintf("%d blocking finding(s)", len(blocking)),
			Summary:          formatBlockingSummary(blocking),
		}
	case humanGatePending:
		lead := strings.Join(holdReasons, "; ")
		summary := lead
		if gateFindingsInReport {
			summary += "\n\n" + formatBlockingSummary(gateFindings)
		}
		result = VerdictResult{
			Verdict:          VerdictWaitingHumanGate,
			Conclusion:       ConclusionFailure,
			BlockingFindings: blocking,
			HumanGatePending: true,
			Title:            "Waiting for human approval on this exact head",
			Summary:          summary,
			Lead:             lead,
		}
	case !in.RequiredChecksGreen:
		pending := "Pending required checks: " + strings.Join(in.PendingRequiredChecks, ", ")
		result = VerdictResult{
			Verdict:          VerdictWaitingCI,
			Conclusion:       ConclusionFailure,
			BlockingFindings: blocking,
			HumanGatePending: false,
			Title:            "Waiting for required checks",
			Summary:          pending,
			Lead:             pending,
		}
	default:
		title := "No blocking findings"
		summary := "All review checks, gates, and required CI checks passed on this exact head."
		if gateNeeded && in.Gate.JoeExactHeadApproved {
			title = "Human gate cleared by " + in.Gate.Approver
			summary = fmt.Sprintf("%s approved this exact head, clearing the human gate.", in.Gate.Approver)
		} else if gateNeeded && in.Gate.ClearedByAuthorship {
			title = "Human gate cleared by authorship"
			summary = firstNonEmpty(in.Gate.AuthorshipReason, in.AuthorApprovedReason)
		}
		lead := summary
		if len(advisory) > 0 {
			slices.SortStableFunc(advisory, compareFindings)
			summary += "\n\n" + formatAdvisorySummary(advisory)
		}
		result = VerdictResult{
			Verdict:    VerdictApproved,
			Conclusion: ConclusionSuccess,
			Title:      title,
			Summary:    summary,
			Lead:       lead,
		}
	}
	if len(observed) > 0 {
		slices.SortStableFunc(observed, compareFindings)
		result.ObservedFindings = observed
		// Leave room for this section even on a full blocking summary.
		limit := min(maxAdvisoryBytes, 65_000-len(result.Summary))
		result.Summary += "\n\n" + formatLensSummary(observedHeading, "observed", observed, limit)
	}
	return result
}

// compareFindings orders findings by severity, then by ID.
func compareFindings(a, b Finding) int {
	if sa, sb := severityRank(a.Severity), severityRank(b.Severity); sa != sb {
		return sa - sb
	}
	return strings.Compare(a.ID, b.ID)
}

func severityRank(s string) int {
	switch s {
	case SeverityCritical:
		return 0
	case SeverityHigh:
		return 1
	case SeverityMedium:
		return 2
	case SeverityLow:
		return 3
	default:
		return 4
	}
}

// Bounds of the advisory section. GitHub refuses the summary of a check above
// 65,535 characters and a comment above 65,536.
const (
	maxAdvisoryBytes       = 40_000
	maxAdvisoryLabelBytes  = 300
	maxAdvisoryDetailBytes = 1500
)

const observedHeading = "### Observed lens findings (observe mode, non-blocking)"

// formatAdvisorySummary shows the findings that do not block a passing check.
func formatAdvisorySummary(advisory []Finding) string {
	return formatLensSummary("### Advisory findings (non-blocking)", "advisory", advisory, maxAdvisoryBytes)
}

func formatLensSummary(heading, label string, advisory []Finding, limit int) string {
	var b strings.Builder
	b.WriteString(heading + "\n")
	for i, f := range advisory {
		line := fmt.Sprintf("\n- [%s] `%s`", f.Severity, inlineText(f.ID, maxAdvisoryLabelBytes))
		if f.Path != "" {
			location := inlineText(f.Path, maxAdvisoryLabelBytes)
			if f.Line > 0 {
				location = fmt.Sprintf("%s:%d", location, f.Line)
			}
			line += fmt.Sprintf(" (`%s`)", location)
		}
		line += ": " + inlineText(f.Title, maxAdvisoryLabelBytes)
		if note := oneLine(f.Unconfirmed, maxTitleBytes); note != "" {
			line += "\n  Unconfirmed: " + note
		}
		if detail := inlineText(f.Detail, maxAdvisoryDetailBytes); detail != "" {
			line += "\n  " + detail
		}
		if b.Len()+len(line) > limit {
			fmt.Fprintf(&b, "\n- %d more %s finding(s) not shown.", len(advisory)-i, label)
			break
		}
		b.WriteString(line)
	}
	return b.String()
}

// inlineText puts the text of a model on one line of at most limit bytes and an
// ellipsis. It opens no HTML comment, which would hide the text after it or look
// like a marker of the service.
func inlineText(s string, limit int) string {
	s = strings.Join(strings.Fields(clean(s)), " ")
	if len(s) <= limit {
		return s
	}
	return strings.ToValidUTF8(s[:limit], "") + "..."
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
