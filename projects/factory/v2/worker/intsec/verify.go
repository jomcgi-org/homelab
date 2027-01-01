// invariant: FACT-10
package intsec

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.temporal.io/sdk/temporal"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
)

// ErrorTypeTurnRejected is the type of the error for a turn that gave no
// complete answer (FACT-10). The same bundle never passes.
const ErrorTypeTurnRejected = "TurnRejected"

// ErrorTypeVerdictRefused is the type of the error for a verdict that a tracker
// always refuses. The other verdicts of the turn have their effect.
const ErrorTypeVerdictRefused = "VerdictRefused"

// errOutage marks a read that failed, which says nothing about the turn.
var errOutage = errors.New("service outage")

// rejects makes err reject the turn, unless a read failed.
func rejects(err error) error {
	if errors.Is(err, errOutage) {
		return err
	}
	return temporal.NewNonRetryableApplicationError(err.Error(), ErrorTypeTurnRejected, err)
}

// BundleManifest mirrors turn-agent's committed manifest.json schema.
type BundleManifest struct {
	TurnID    string           `json:"turn_id"`
	ExitCode  int              `json:"exit_code"`
	TimedOut  bool             `json:"timed_out"`
	Artifacts []BundleArtifact `json:"artifacts"`
}

// BundleArtifact records one committed blob in factory-intsec-bundles.
type BundleArtifact struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// CoverageReport mirrors turn-agent's coverage.json schema.
// Child-reported ClosureEligible carries ZERO authority under FACT-10.
type CoverageReport struct {
	Status          string   `json:"status"`
	TargetFiles     []string `json:"target_files"`
	InspectedFiles  []string `json:"inspected_files"`
	SkippedFiles    []string `json:"skipped_files"`
	ToolsExecuted   []string `json:"tools_executed"`
	DegradedReasons []string `json:"degraded_reasons"`
	ClosureEligible bool     `json:"closure_eligible,omitempty"`
}

// TurnResult mirrors turn-agent's result.json schema.
type TurnResult struct {
	TurnID    string `json:"turn_id"`
	ExitCode  int    `json:"exit_code"`
	TimedOut  bool   `json:"timed_out"`
	FinalText string `json:"final_text"`
}

// IntsecArtifactsStore reads/writes blobs strictly on factory-artifacts-intsec.
type IntsecArtifactsStore interface {
	PutInput(ctx context.Context, turnID, name string, data []byte, contentType string) (string, string, error)
	GetBlob(ctx context.Context, turnID, name string) ([]byte, error)
}

// VerifiedIntsecBundle holds the cryptographically and coverage-verified
// outputs of an INTSEC turn (FACT-10).
type VerifiedIntsecBundle struct {
	Manifest BundleManifest
	Coverage CoverageReport
	Result   TurnResult
}

// VerifyIntsecBundle performs fail-closed FACT-10 verification of a committed
// INTSEC turn bundle in factory-intsec-bundles BEFORE intsec-apply may publish
// findings or dismiss any Semgrep/Dependabot false positive:
//  1. Fetches manifest.json and verifies SHA-256 matches expectedManifestSHA256.
//  2. Verifies turn_id matches, exit_code == 0, and !timed_out.
//  3. Fetches and verifies exact size + SHA-256 of every manifest artifact,
//     requiring both coverage.json and result.json.
//  4. Verifies coverage.json has status == "complete", zero skipped_files,
//     zero degraded_reasons, and covers every expected target (completely
//     ignoring child-reported closure_eligible: true).
//
// A failed read that is not a missing blob is an outage.
func VerifyIntsecBundle(
	ctx context.Context,
	store IntsecArtifactsStore,
	turnID string,
	expectedManifestSHA256 string,
	expectedTargets []string,
) (*VerifiedIntsecBundle, error) {
	if store == nil {
		return nil, fmt.Errorf("FACT-10 verify intsec bundle: %w: artifacts store not configured", errOutage)
	}
	if strings.TrimSpace(turnID) == "" {
		return nil, errors.New("FACT-10 verify intsec bundle: turn_id is required")
	}

	want := strings.TrimSpace(expectedManifestSHA256)
	if want == "" {
		return nil, errors.New("FACT-10 verify intsec bundle: a committed manifest digest is required")
	}

	getBlob := func(name string) ([]byte, error) {
		data, err := store.GetBlob(ctx, turnID, name)
		if err != nil && !errors.Is(err, conflict.ErrRefused) {
			err = fmt.Errorf("%w: %w", errOutage, err)
		}
		return data, err
	}
	manifestRaw, err := getBlob("manifest.json")
	if err != nil {
		return nil, fmt.Errorf("FACT-10 fetch manifest.json: %w", err)
	}
	actualSHA := sha256Hex(manifestRaw)
	if !strings.EqualFold(actualSHA, want) {
		return nil, fmt.Errorf("FACT-10 manifest.json sha256 mismatch: got %s, want %s", actualSHA, want)
	}

	var manifest BundleManifest
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		return nil, fmt.Errorf("FACT-10 parse manifest.json: %w", err)
	}
	if manifest.TurnID != turnID {
		return nil, fmt.Errorf("FACT-10 manifest turn_id %q != expected %q", manifest.TurnID, turnID)
	}
	if manifest.TimedOut {
		return nil, errors.New("FACT-10 intsec turn timed out")
	}
	if manifest.ExitCode != 0 {
		return nil, fmt.Errorf("FACT-10 intsec turn exited with non-zero code %d", manifest.ExitCode)
	}
	if len(manifest.Artifacts) == 0 {
		return nil, errors.New("FACT-10 manifest lists zero artifacts")
	}

	blobs := make(map[string][]byte, len(manifest.Artifacts))
	seen := make(map[string]bool, len(manifest.Artifacts))
	for _, entry := range manifest.Artifacts {
		name := strings.TrimSpace(entry.Name)
		if name == "" {
			return nil, errors.New("FACT-10 manifest artifact has empty name")
		}
		if seen[name] {
			return nil, fmt.Errorf("FACT-10 duplicate manifest artifact %q", name)
		}
		seen[name] = true
		if strings.TrimSpace(entry.SHA256) == "" {
			return nil, fmt.Errorf("FACT-10 manifest artifact %q missing sha256", name)
		}
		data, err := getBlob(name)
		if err != nil {
			return nil, fmt.Errorf("FACT-10 fetch artifact %q: %w", name, err)
		}
		if entry.Size >= 0 && int64(len(data)) != entry.Size {
			return nil, fmt.Errorf("FACT-10 artifact %q size mismatch: got %d, want %d", name, len(data), entry.Size)
		}
		if got := sha256Hex(data); !strings.EqualFold(got, strings.TrimSpace(entry.SHA256)) {
			return nil, fmt.Errorf("FACT-10 artifact %q sha256 mismatch: got %s, want %s", name, got, entry.SHA256)
		}
		blobs[name] = data
	}

	covRaw, ok := blobs["coverage.json"]
	if !ok {
		return nil, errors.New("FACT-10 manifest missing required coverage.json")
	}
	resRaw, ok := blobs["result.json"]
	if !ok {
		return nil, errors.New("FACT-10 manifest missing required result.json")
	}

	var cov CoverageReport
	if err := json.Unmarshal(covRaw, &cov); err != nil {
		return nil, fmt.Errorf("FACT-10 parse coverage.json: %w", err)
	}
	if err := ValidateIntsecCoverage(cov, expectedTargets); err != nil {
		return nil, err
	}

	var res TurnResult
	if err := json.Unmarshal(resRaw, &res); err != nil {
		return nil, fmt.Errorf("FACT-10 parse result.json: %w", err)
	}
	if res.TurnID != "" && res.TurnID != turnID {
		return nil, fmt.Errorf("FACT-10 result.json turn_id %q != expected %q", res.TurnID, turnID)
	}
	if res.ExitCode != 0 || res.TimedOut {
		return nil, fmt.Errorf("FACT-10 result.json reports failed turn (exit=%d timed_out=%v)", res.ExitCode, res.TimedOut)
	}

	return &VerifiedIntsecBundle{
		Manifest: manifest,
		Coverage: cov,
		Result:   res,
	}, nil
}

// ValidateIntsecCoverage enforces fail-closed FACT-10 coverage completeness.
// Child-reported closure_eligible: true has zero authority and is ignored.
func ValidateIntsecCoverage(cov CoverageReport, expectedTargets []string) error {
	if strings.ToLower(strings.TrimSpace(cov.Status)) != "complete" {
		return fmt.Errorf("FACT-10 coverage status is %q; require complete (child closure_eligible=%v ignored)", cov.Status, cov.ClosureEligible)
	}
	if len(cov.SkippedFiles) > 0 {
		return fmt.Errorf("FACT-10 coverage skipped %d target(s): %s", len(cov.SkippedFiles), strings.Join(cov.SkippedFiles, ", "))
	}
	if len(cov.DegradedReasons) > 0 {
		return fmt.Errorf("FACT-10 coverage degraded: %s", strings.Join(cov.DegradedReasons, "; "))
	}
	for _, target := range expectedTargets {
		t := strings.TrimSpace(target)
		if t == "" {
			continue
		}
		if !slices.Contains(cov.InspectedFiles, t) {
			return fmt.Errorf("FACT-10 coverage missing expected target %q", t)
		}
	}
	return nil
}

// ParseTriageVerdicts parses the single INTSEC-TRIAGE JSON line from verified
// result.json final text and validates every verdict against its finding.
func ParseTriageVerdicts(finalText string, batch map[int64]Finding) (valid []TriageVerdict, rejected map[int64]string, err error) {
	trimmed := strings.TrimSpace(finalText)
	if trimmed == FailedAnswerSentinel {
		return nil, nil, errors.New("FACT-10 intsec session reported INTSEC-TRIAGE-FAILED")
	}
	var lines []string
	for _, line := range strings.Split(trimmed, "\n") {
		l := strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(l, ResultLinePrefix); ok {
			lines = append(lines, rest)
		}
	}
	if len(lines) != 1 {
		return nil, nil, fmt.Errorf("FACT-10 expected exactly 1 %s result line, got %d", strings.TrimSpace(ResultLinePrefix), len(lines))
	}

	var wire struct {
		Verdicts []json.RawMessage `json:"verdicts"`
	}
	dec := json.NewDecoder(strings.NewReader(lines[0]))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&wire); err != nil {
		return nil, nil, fmt.Errorf("FACT-10 decode verdict JSON: %w", err)
	}
	if dec.More() {
		return nil, nil, errors.New("FACT-10 trailing data after verdict JSON")
	}

	rejected = make(map[int64]string)
	counts := make(map[int64]int)
	parsed := make([]TriageVerdict, 0, len(wire.Verdicts))
	for i, raw := range wire.Verdicts {
		var v TriageVerdict
		d := json.NewDecoder(strings.NewReader(string(raw)))
		d.DisallowUnknownFields()
		if err := d.Decode(&v); err != nil {
			return nil, nil, fmt.Errorf("FACT-10 decode verdict[%d]: %w", i, err)
		}
		if _, inBatch := batch[v.Issue]; !inBatch {
			continue
		}
		counts[v.Issue]++
		parsed = append(parsed, v)
	}

	for _, v := range parsed {
		if counts[v.Issue] > 1 {
			rejected[v.Issue] = "duplicate verdict for issue"
			continue
		}
		if err := v.Validate(batch[v.Issue]); err != nil {
			rejected[v.Issue] = err.Error()
			continue
		}
		v.Note = strings.TrimSpace(v.Note)
		valid = append(valid, v)
	}
	return valid, rejected, nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
