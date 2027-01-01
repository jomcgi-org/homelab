// invariant: FACT-10

package review_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"go.temporal.io/sdk/testsuite"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

type fakeArtifactsStore struct {
	blobs        map[string][]byte
	candidates   map[string]*review.CandidateReview
	stagedInputs map[string][]byte
	shadowDiffs  []review.ShadowDiffRecord
	candidateCI  *review.CandidateCI
	ciKeys       []review.CandidateCIKey
	ciErr        error
}

func newFakeArtifactsStore() *fakeArtifactsStore {
	return &fakeArtifactsStore{
		blobs:        map[string][]byte{},
		candidates:   map[string]*review.CandidateReview{},
		stagedInputs: map[string][]byte{},
	}
}

func (f *fakeArtifactsStore) PutInput(_ context.Context, turnID, name string, data []byte, _ string) (activities.InputRef, error) {
	f.stagedInputs[turnID+"/"+name] = append([]byte(nil), data...)
	sum := sha256.Sum256(data)
	return activities.InputRef{
		Name:   name,
		S3Key:  "inputs/" + turnID + "/" + name,
		SHA256: hex.EncodeToString(sum[:]),
		Path:   "/v1/inputs/" + name,
	}, nil
}

func (f *fakeArtifactsStore) GetBlob(_ context.Context, turnID, name string) ([]byte, error) {
	data, ok := f.blobs[turnID+"/"+name]
	if !ok {
		return nil, http.ErrMissingFile
	}
	return data, nil
}

func (f *fakeArtifactsStore) PutBlob(_ context.Context, turnID, name string, data []byte, _ string) (string, error) {
	f.blobs[turnID+"/"+name] = append([]byte(nil), data...)
	return "", nil
}

func (f *fakeArtifactsStore) FetchCandidate(_ context.Context, basisHash string) (*review.CandidateReview, bool, error) {
	c, ok := f.candidates[basisHash]
	return c, ok, nil
}

func (f *fakeArtifactsStore) FetchCandidateCI(_ context.Context, key review.CandidateCIKey) (*review.CandidateCI, bool, error) {
	f.ciKeys = append(f.ciKeys, key)
	return f.candidateCI, f.candidateCI != nil, f.ciErr
}

func (f *fakeArtifactsStore) SaveCandidate(_ context.Context, cand review.CandidateReview) error {
	cp := cand
	f.candidates[cand.BasisHash] = &cp
	return nil
}

func (f *fakeArtifactsStore) RecordShadowDiff(_ context.Context, rec review.ShadowDiffRecord) (string, error) {
	f.shadowDiffs = append(f.shadowDiffs, rec)
	return "sdiff-1", nil
}

func seedValidBundle(t *testing.T, store *fakeArtifactsStore, turnID string, cov review.CoverageReport, finalText string) string {
	t.Helper()
	covBytes, err := json.Marshal(cov)
	if err != nil {
		t.Fatal(err)
	}
	resBytes, err := json.Marshal(review.TurnResult{
		TurnID:    turnID,
		Role:      "reviewer",
		CLI:       "codex",
		Status:    "succeeded",
		ExitCode:  0,
		FinalText: finalText,
	})
	if err != nil {
		t.Fatal(err)
	}
	covSum := sha256.Sum256(covBytes)
	resSum := sha256.Sum256(resBytes)
	manifestBytes, err := json.Marshal(review.TurnManifest{
		TurnID:   turnID,
		Role:     "reviewer",
		CLI:      "codex",
		ExitCode: 0,
		Artifacts: []review.ArtifactEntry{
			{Name: "coverage.json", SHA256: hex.EncodeToString(covSum[:]), Size: int64(len(covBytes))},
			{Name: "result.json", SHA256: hex.EncodeToString(resSum[:]), Size: int64(len(resBytes))},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	store.blobs[turnID+"/coverage.json"] = covBytes
	store.blobs[turnID+"/result.json"] = resBytes
	store.blobs[turnID+"/manifest.json"] = manifestBytes
	manSum := sha256.Sum256(manifestBytes)
	return hex.EncodeToString(manSum[:])
}

// withCommit puts the commit of a checkout into the manifest of a turn, and gives
// the new digest.
func withCommit(t *testing.T, store *fakeArtifactsStore, turnID, head, tree string) string {
	t.Helper()
	return changeManifest(t, store, turnID, func(m *review.TurnManifest) {
		m.HeadSHA, m.TreeSHA = head, tree
	})
}

func changeManifest(t *testing.T, store *fakeArtifactsStore, turnID string, change func(*review.TurnManifest)) string {
	t.Helper()
	var m review.TurnManifest
	if err := json.Unmarshal(store.blobs[turnID+"/manifest.json"], &m); err != nil {
		t.Fatal(err)
	}
	change(&m)
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	store.blobs[turnID+"/manifest.json"] = data
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Each bad turn has a clean report unless the report itself is under test.
// A rejected turn must leave neither a passing check nor findings for reuse.
func TestReviewPublishesOnlyVerifiedTurns(t *testing.T) {
	for _, name := range []string{
		"valid", "no digest", "digest mismatch", "timeout", "aborted", "failed exit",
		"negative size", "bad artifact", "partial coverage", "bad report",
	} {
		t.Run(name, func(t *testing.T) {
			store := newFakeArtifactsStore()
			acts, writer := reviewerOf(onePR(), store)
			prep, err := acts.PrepareReview(t.Context(), prepareOf(""))
			if err != nil || prep.BasisHash == "" {
				t.Fatalf("prepare review: %+v, %v", prep, err)
			}
			cov, report := readAll("a.go"), `{"summary":"ok","findings":[]}`
			switch name {
			case "partial coverage":
				cov.Status, cov.ClosureEligible = "partial", true
			case "bad report":
				report = `{"summary":"ok"}`
			}
			digest := seedValidBundle(t, store, "t", cov, report)
			switch name {
			case "no digest":
				digest = ""
			case "digest mismatch":
				digest = strings.Repeat("0", 64)
			case "timeout":
				digest = changeManifest(t, store, "t", func(m *review.TurnManifest) { m.TimedOut = true })
			case "aborted":
				digest = changeManifest(t, store, "t", func(m *review.TurnManifest) { m.Aborted = true })
			case "failed exit":
				digest = changeManifest(t, store, "t", func(m *review.TurnManifest) { m.ExitCode = 1 })
			case "negative size":
				digest = changeManifest(t, store, "t", func(m *review.TurnManifest) { m.Artifacts[0].Size = -1 })
			case "bad artifact":
				raw := store.blobs["t/result.json"]
				store.blobs["t/result.json"] = []byte(strings.Replace(string(raw), "ok", "OK", 1))
			}
			in := publishOf("t", digest)
			in.BasisHash = prep.BasisHash
			pub, err := acts.VerifyAndPublishReview(t.Context(), in)
			if name == "valid" {
				if err != nil || pub.Verdict != review.VerdictApproved || len(writer.checkRuns) != 1 || len(store.candidates) != 1 {
					t.Fatalf("valid review: %+v, %v", pub, err)
				}
			} else if err == nil || len(writer.checkRuns) != 0 || len(writer.comments) != 0 || len(store.candidates) != 0 {
				t.Fatalf("got %+v, %v with %d checks, %d comments and %d saved reviews", pub, err, len(writer.checkRuns), len(writer.comments), len(store.candidates))
			}
		})
	}
}

func TestFACT10VerifyTurnBundleFailClosed(t *testing.T) {
	ctx := context.Background()

	// Happy path with fenced JSON and complete coverage.
	store := newFakeArtifactsStore()
	manSHA := seedValidBundle(t, store, "turn-1", review.CoverageReport{
		Status:         "complete",
		TargetFiles:    []string{"a.go", "b.go"},
		InspectedFiles: []string{"a.go", "b.go"},
		ToolsExecuted:  []string{"read_file"},
	}, "Here is my report:\n```json\n{\"summary\":\"looks good\",\"findings\":[{\"id\":\"a.go:nit\",\"severity\":\"low\",\"kind\":\"hold\",\"path\":\"a.go\",\"line\":4,\"title\":\"nit\"}]}\n```")

	bundle, err := review.VerifyTurnBundle(ctx, store, "turn-1", manSHA, []string{"a.go", "b.go"})
	if err != nil {
		t.Fatalf("VerifyTurnBundle valid: %v", err)
	}
	if len(bundle.Report.Findings) != 1 || bundle.Report.Findings[0].Kind != review.KindDefect {
		t.Fatalf("expected agent-forged kind=hold to be stripped to defect: %+v", bundle.Report.Findings)
	}

	// Corrupted manifest SHA fails closed.
	if _, err := review.VerifyTurnBundle(ctx, store, "turn-1", "0000badsha", []string{"a.go", "b.go"}); err == nil {
		t.Fatal("expected manifest sha256 mismatch to fail closed")
	}

	// Corrupted blob bytes fail closed.
	corruptStore := newFakeArtifactsStore()
	corruptSHA := seedValidBundle(t, corruptStore, "turn-2", review.CoverageReport{
		Status:         "complete",
		TargetFiles:    []string{"a.go"},
		InspectedFiles: []string{"a.go"},
	}, `{"summary":"ok","findings":[]}`)
	corruptStore.blobs["turn-2/result.json"] = append(corruptStore.blobs["turn-2/result.json"], ' ')
	if _, err := review.VerifyTurnBundle(ctx, corruptStore, "turn-2", corruptSHA, []string{"a.go"}); err == nil {
		t.Fatal("expected corrupted result.json blob to fail closed")
	}

	// Partial coverage with child closure_eligible=true MUST still fail closed (FACT-10)!
	partialStore := newFakeArtifactsStore()
	partialSHA := seedValidBundle(t, partialStore, "turn-3", review.CoverageReport{
		Status:          "partial",
		TargetFiles:     []string{"a.go"},
		InspectedFiles:  []string{"a.go"},
		ClosureEligible: true,
	}, `{"summary":"ok","findings":[]}`)
	if _, err := review.VerifyTurnBundle(ctx, partialStore, "turn-3", partialSHA, []string{"a.go"}); err == nil {
		t.Fatal("expected partial coverage with closure_eligible=true to fail closed")
	}

	// Missing expected target file in inspected_files fails closed even with status=complete.
	missingTargetStore := newFakeArtifactsStore()
	missingTargetSHA := seedValidBundle(t, missingTargetStore, "turn-4", review.CoverageReport{
		Status:          "complete",
		TargetFiles:     []string{"a.go"},
		InspectedFiles:  []string{"a.go"},
		ClosureEligible: true,
	}, `{"summary":"ok","findings":[]}`)
	if _, err := review.VerifyTurnBundle(ctx, missingTargetStore, "turn-4", missingTargetSHA, []string{"a.go", "secret.go"}); err == nil {
		t.Fatal("expected uninspected expected target file to fail closed")
	}
}

func TestModelVerifierSidecarIntegration(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req review.ModelVerifyRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		n := calls.Add(1)
		if req.Config == "busy.cfg" && n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		switch req.Config {
		case "busy.cfg", "ok.cfg":
			_ = json.NewEncoder(w).Encode(review.ModelVerifyReceipt{
				Head:   req.Head,
				Mode:   req.Mode,
				Config: req.Config,
				Status: "complete",
			})
		case "viol.cfg":
			_ = json.NewEncoder(w).Encode(review.ModelVerifyReceipt{
				Head:      req.Head,
				Mode:      req.Mode,
				Config:    req.Config,
				Status:    "violation",
				Invariant: "InvSafe",
				Trace:     "state 1 -> state 2",
			})
		case "forged.cfg":
			_ = json.NewEncoder(w).Encode(review.ModelVerifyReceipt{
				Head:   "different-head",
				Mode:   req.Mode,
				Config: req.Config,
				Status: "complete",
			})
		case "bad_viol.cfg":
			_ = json.NewEncoder(w).Encode(review.ModelVerifyReceipt{
				Head:      req.Head,
				Mode:      req.Mode,
				Config:    req.Config,
				Status:    "violation",
				Invariant: "InvSafe",
				Trace:     "", // missing trace must fail closed!
			})
		}
	}))
	defer srv.Close()

	verifier := &review.HTTPModelVerifier{Endpoint: srv.URL, HTTPClient: srv.Client()}
	ctx := context.Background()

	// Busy 503 retries and succeeds.
	rec, err := verifier.Verify(ctx, review.ModelVerifyRequest{Head: "h1", Mode: "check", Config: "busy.cfg"})
	if err != nil || rec.Status != "complete" {
		t.Fatalf("busy retry Verify = (%+v, %v)", rec, err)
	}

	// Violation with trace succeeds and returns counterexample.
	rec, err = verifier.Verify(ctx, review.ModelVerifyRequest{Head: "h1", Mode: "check", Config: "viol.cfg"})
	if err != nil || rec.Status != "violation" || rec.Invariant != "InvSafe" {
		t.Fatalf("violation Verify = (%+v, %v)", rec, err)
	}

	// Mismatched head receipt fails closed.
	if _, err := verifier.Verify(ctx, review.ModelVerifyRequest{Head: "h1", Mode: "check", Config: "forged.cfg"}); err == nil {
		t.Fatal("expected mismatched head receipt to fail closed")
	}

	// Violation without trace fails closed.
	if _, err := verifier.Verify(ctx, review.ModelVerifyRequest{Head: "h1", Mode: "check", Config: "bad_viol.cfg"}); err == nil {
		t.Fatal("expected violation without trace to fail closed")
	}
}

func TestComputeVerdictAndShadowDiff(t *testing.T) {
	// Waiting CI when review + gates clean but required CI still pending.
	vWaitCI := review.ComputeVerdict(review.VerdictInput{
		Gate:                  review.GateEvalResult{Cleared: true},
		Semgrep:               review.SemgrepStatus{Verified: true},
		RequiredChecksGreen:   false,
		PendingRequiredChecks: []string{"pr-checks"},
	})
	if vWaitCI.Verdict != review.VerdictWaitingCI || vWaitCI.Conclusion != review.ConclusionFailure {
		t.Fatalf("expected waiting_ci, got %+v", vWaitCI)
	}

	// Waiting human gate when no code defects but human gate uncleared.
	vGate := review.ComputeVerdict(review.VerdictInput{
		Gate:                review.GateEvalResult{Needed: true, Cleared: false, HoldReasons: []string{"touches AGENTS.md"}},
		Semgrep:             review.SemgrepStatus{Verified: true},
		RequiredChecksGreen: true,
	})
	if vGate.Verdict != review.VerdictWaitingHumanGate || !vGate.HumanGatePending {
		t.Fatalf("expected waiting_human_gate, got %+v", vGate)
	}

	// Approved when clean and all gates/CI pass.
	vOK := review.ComputeVerdict(review.VerdictInput{
		Gate:                review.GateEvalResult{Cleared: true},
		Semgrep:             review.SemgrepStatus{Verified: true},
		RequiredChecksGreen: true,
	})
	if vOK.Verdict != review.VerdictApproved || vOK.Conclusion != review.ConclusionSuccess {
		t.Fatalf("expected approved, got %+v", vOK)
	}

	// Shadow diff parity match against v1 success check run.
	diffMatch := review.ComputeShadowDiff(review.ShadowComparisonInput{
		Repository: "jomcgi-org/homelab",
		PRNumber:   42,
		HeadSHA:    "sha-1",
		V2Verdict:  vOK,
		V1CheckRuns: []review.CheckRun{
			{ID: 10, Name: review.DefaultCheckName, HeadSHA: "sha-1", Status: "completed", Conclusion: review.ConclusionSuccess, Title: "No blocking findings"},
		},
	})
	if !diffMatch.ParityMatch || len(diffMatch.Differences) != 0 {
		t.Fatalf("expected parity match, got %+v", diffMatch)
	}

	// Shadow diff detects verdict mismatch.
	diffMismatch := review.ComputeShadowDiff(review.ShadowComparisonInput{
		Repository: "jomcgi-org/homelab",
		PRNumber:   42,
		HeadSHA:    "sha-1",
		V2Verdict:  vGate,
		V1CheckRuns: []review.CheckRun{
			{ID: 10, Name: review.DefaultCheckName, HeadSHA: "sha-1", Status: "completed", Conclusion: review.ConclusionSuccess, Title: "No blocking findings"},
		},
	})
	if diffMismatch.ParityMatch || len(diffMismatch.Differences) == 0 {
		t.Fatalf("expected parity mismatch, got %+v", diffMismatch)
	}
}

// A delivery reads the verdict back from the published check run
// (CheckVerdict in shadow.go).
func TestCheckVerdictReadsThePublishedCheck(t *testing.T) {
	defect := []review.Finding{{ID: "a", Severity: review.SeverityHigh, Kind: review.KindDefect, Title: "b"}}
	gate := review.GateEvalResult{Needed: true, HoldReasons: []string{"touches AGENTS.md"}}
	for want, in := range map[string]review.VerdictInput{
		review.VerdictApproved:         {RequiredChecksGreen: true},
		review.VerdictAuthorApproved:   {AuthorApproved: true},
		review.VerdictWaitingCI:        {PendingRequiredChecks: []string{"pr-checks"}},
		review.VerdictWaitingHumanGate: {Gate: gate, RequiredChecksGreen: true},
		review.VerdictChangesRequested: {Gate: gate, Findings: defect, RequiredChecksGreen: true},
		review.VerdictNoReport:         {NoReport: "coverage status is \"partial\"", Findings: defect, Gate: gate},
	} {
		v := review.ComputeVerdict(in)
		if got := review.CheckVerdict(&review.CheckRun{Conclusion: v.Conclusion, Title: v.Title, Summary: v.Summary}); v.Verdict != want || got != want {
			t.Errorf("computed %s and read %s, want %s", v.Verdict, got, want)
		}
	}
	// The markers of the v1 reviewer (projects/factory/reviewer/review/report.go).
	for marker, want := range map[string]string{
		"<!-- factory-review:human-gate-only -->": review.VerdictWaitingHumanGate,
		"<!-- factory-review:review-retry -->":    review.VerdictWaitingCI,
		"":                                        review.VerdictChangesRequested,
	} {
		run := review.CheckRun{Conclusion: review.ConclusionFailure, Title: "1 blocking finding", Summary: "text\n" + marker}
		if got := review.CheckVerdict(&run); got != want {
			t.Errorf("read %s from %q, want %s", got, marker, want)
		}
	}
}

// Joe's authorship clears only the human gate. The findings, the models, Semgrep
// and CI still decide about a PR that the model reviewed (HOME-3476).
func TestAuthorshipClearsOnlyTheHumanGate(t *testing.T) {
	const reason = "Joe's approval by authorship: author jomcgi, 1 push, all by jomcgi."
	verified := review.SemgrepStatus{Configured: true, Verified: true}
	for name, tc := range map[string]struct {
		in   review.VerdictInput
		want string
	}{
		"a clean review and green CI": {review.VerdictInput{Semgrep: verified, RequiredChecksGreen: true}, review.VerdictApproved},
		"a finding": {review.VerdictInput{
			Semgrep: verified, RequiredChecksGreen: true,
			Findings: []review.Finding{{ID: "a", Severity: review.SeverityHigh, Kind: review.KindDefect, Title: "b"}},
		}, review.VerdictChangesRequested},
		"a model violation": {review.VerdictInput{
			Semgrep: verified, RequiredChecksGreen: true, ModelViolations: []review.ModelVerifyReceipt{{Config: "a.cfg", Invariant: "I", Trace: "t"}},
		}, review.VerdictChangesRequested},
		"no Semgrep evidence": {review.VerdictInput{
			Semgrep: review.SemgrepStatus{Configured: true}, RequiredChecksGreen: true,
		}, review.VerdictChangesRequested},
		"CI is pending": {review.VerdictInput{Semgrep: verified, PendingRequiredChecks: []string{"pr-checks"}}, review.VerdictWaitingCI},
	} {
		t.Run(name, func(t *testing.T) {
			tc.in.Gate = review.GateEvalResult{Needed: true, Cleared: true, ClearedByAuthorship: true, AuthorshipReason: reason}
			v := review.ComputeVerdict(tc.in)
			if v.Verdict != tc.want || v.HumanGatePending || (v.Conclusion == review.ConclusionSuccess) != (tc.want == review.VerdictApproved) {
				t.Errorf("got %+v, want %s", v, tc.want)
			}
			if tc.want == review.VerdictApproved && (v.Title != "Human gate cleared by authorship" || v.Summary != reason) {
				t.Errorf("the check says %q: %q", v.Title, v.Summary)
			}
			if got := review.CheckVerdict(&review.CheckRun{Conclusion: v.Conclusion, Title: v.Title, Summary: v.Summary}); got != tc.want {
				t.Errorf("read %s from the check, want %s", got, tc.want)
			}
		})
	}
}

// A model-reported human-gate finding routes through the human gate rather than
// acting as an un-clearable code defect (HOME-3476).
func TestHumanGateFindingsRouteThroughTheGate(t *testing.T) {
	const reason = "Joe's approval by authorship: author jomcgi, 1 push, all by jomcgi."
	gateFinding := review.Finding{ID: "AGENTS.md:human-gate:merge-authority", Severity: review.SeverityHigh, Kind: review.KindDefect, Title: "Edits AGENTS.md"}
	codeDefect := review.Finding{ID: "app.go:correctness", Severity: review.SeverityHigh, Kind: review.KindDefect, Title: "nil deref"}

	cases := map[string]struct {
		in   review.VerdictInput
		want string
	}{
		"cleared by authorship": {
			in: review.VerdictInput{
				Findings:            []review.Finding{gateFinding},
				Gate:                review.GateEvalResult{Needed: true, Cleared: true, ClearedByAuthorship: true, AuthorshipReason: reason},
				RequiredChecksGreen: true,
			},
			want: review.VerdictApproved,
		},
		"cleared by exact-head approval": {
			in: review.VerdictInput{
				Findings:            []review.Finding{gateFinding},
				Gate:                review.GateEvalResult{Needed: true, Cleared: true, JoeExactHeadApproved: true, Approver: "jomcgi"},
				RequiredChecksGreen: true,
			},
			want: review.VerdictApproved,
		},
		"unapproved waits for human gate": {
			in: review.VerdictInput{
				Findings:            []review.Finding{gateFinding},
				Gate:                review.GateEvalResult{Needed: true, Cleared: false, HoldReasons: []string{"has unresolved human-gate findings"}},
				RequiredChecksGreen: true,
			},
			want: review.VerdictWaitingHumanGate,
		},
		"unfed gate fails closed": {
			in: review.VerdictInput{
				Findings:            []review.Finding{gateFinding},
				Gate:                review.GateEvalResult{Needed: false, Cleared: true},
				RequiredChecksGreen: true,
			},
			want: review.VerdictWaitingHumanGate,
		},
		"paired code defect still blocks": {
			in: review.VerdictInput{
				Findings:            []review.Finding{gateFinding, codeDefect},
				Gate:                review.GateEvalResult{Needed: true, Cleared: true, ClearedByAuthorship: true, AuthorshipReason: reason},
				RequiredChecksGreen: true,
			},
			want: review.VerdictChangesRequested,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			v := review.ComputeVerdict(tc.in)
			if v.Verdict != tc.want {
				t.Fatalf("got %+v, want %s", v, tc.want)
			}
			if tc.want == review.VerdictWaitingHumanGate && (!v.HumanGatePending || v.Summary == "") {
				t.Fatalf("expected non-empty pending human gate summary, got %+v", v)
			}
		})
	}
}

// The ID forms and the negative cases follow isGate of the v1 reviewer
// (projects/factory/reviewer/review/report.go).
func TestIsHumanGateFinding(t *testing.T) {
	for id, want := range map[string]bool{
		"human-gate":     true,
		"Human-Gate":     true,
		"human-gate#sym": true,
		".github/workflows/pr-checks.yml:human-gate":     true,
		".github/workflows/pr-checks.yml:human-gate:sym": true,
		".github/workflows/pr-checks.yml:human-gate#sym": true,
		"REVIEW.md:gate:human-gate-paths":                true,
		"REVIEW.md: HUMAN-GATE ":                         true,
		"":                                               false,
		"a.go:gate":                                      false,
		"a.go:correctness":                               false,
		"a.go:not-human-gate":                            false,
		"a.go:human":                                     false,
		"human-gate.go:correctness":                      false,
		"docs/human-gate.md:goal":                        false,
	} {
		for _, severity := range []string{review.SeverityHigh, review.SeverityLow} {
			if got := review.IsHumanGateFinding(review.Finding{ID: id, Severity: severity}); got != want {
				t.Errorf("IsHumanGateFinding(%q at %s) = %t, want %t", id, severity, got, want)
			}
		}
	}
}

// A gate that waits shows the findings of the model beside the finding of the
// service. A cleared gate shows neither.
func TestWaitingGateShowsTheModelFindings(t *testing.T) {
	const id = ".github/workflows/pr-checks.yml:human-gate"
	defect := review.Finding{ID: "a.go:correctness", Severity: review.SeverityHigh, Kind: review.KindDefect, Title: "nil deref"}
	waiting := review.GateEvalResult{Needed: true, HoldReasons: []string{"has unresolved human-gate findings"}}
	approved := review.GateEvalResult{Needed: true, Cleared: true, JoeExactHeadApproved: true, Approver: "jomcgi"}
	for name, tc := range map[string]struct {
		gate     review.GateEvalResult
		severity string
		deferred bool
		more     []review.Finding
		want     string
		ids      []string
	}{
		"before the approval":          {gate: waiting, severity: review.SeverityHigh, want: review.VerdictWaitingHumanGate, ids: []string{"human-gate", id}},
		"a low severity":               {gate: waiting, severity: review.SeverityLow, want: review.VerdictWaitingHumanGate, ids: []string{"human-gate", id}},
		"a deferred finding":           {gate: waiting, severity: review.SeverityMedium, deferred: true, want: review.VerdictWaitingHumanGate, ids: []string{"human-gate", id}},
		"no gate evaluation":           {severity: review.SeverityHigh, want: review.VerdictWaitingHumanGate, ids: []string{"human-gate", id}},
		"no gate evaluation, low":      {severity: review.SeverityLow, want: review.VerdictWaitingHumanGate, ids: []string{"human-gate", id}},
		"cleared for no reason":        {gate: review.GateEvalResult{Needed: true, Cleared: true}, severity: review.SeverityHigh, want: review.VerdictWaitingHumanGate, ids: []string{"human-gate", id}},
		"a defect before the approval": {gate: waiting, severity: review.SeverityHigh, more: []review.Finding{defect}, want: review.VerdictChangesRequested, ids: []string{"human-gate", id, defect.ID}},
		"after the approval":           {gate: approved, severity: review.SeverityHigh, want: review.VerdictApproved},
		"a defect after the approval":  {gate: approved, severity: review.SeverityHigh, more: []review.Finding{defect}, want: review.VerdictChangesRequested, ids: []string{defect.ID}},
	} {
		t.Run(name, func(t *testing.T) {
			f := review.Finding{ID: id, Severity: tc.severity, Kind: review.KindDefect, Defer: tc.deferred, Title: "Changes a gated path"}
			v := review.ComputeVerdict(review.VerdictInput{Findings: append([]review.Finding{f}, tc.more...), Gate: tc.gate, RequiredChecksGreen: true})
			if v.Verdict != tc.want || len(v.BlockingFindings) != len(tc.ids) {
				t.Fatalf("got %+v, want %s with %v", v, tc.want, tc.ids)
			}
			for _, want := range tc.ids {
				if !slices.ContainsFunc(v.BlockingFindings, func(b review.Finding) bool {
					return b.ID == want && (b.Kind == review.KindHold) == (want != defect.ID)
				}) {
					t.Errorf("no finding %q of the right kind in %+v", want, v.BlockingFindings)
				}
			}
			if shows := strings.Contains(v.Summary, id); shows != v.HumanGatePending {
				t.Errorf("the summary says %q", v.Summary)
			}
			if tc.want == review.VerdictApproved && v.Title != "Human gate cleared by jomcgi" {
				t.Errorf("the title says %q", v.Title)
			}
			if got := review.CheckVerdict(&review.CheckRun{Conclusion: v.Conclusion, Title: v.Title, Summary: v.Summary}); got != tc.want {
				t.Errorf("read %s from the check, want %s", got, tc.want)
			}
		})
	}
}

// Only a turn that ended because its call got no quota says so (HOME-2778).
func TestQuotaRefused(t *testing.T) {
	const shed = `API Error: Request rejected (429) · {"factory_error":"claude_quota_warning"}`
	for name, tc := range map[string]struct {
		exit   int
		text   string
		noFile bool
		want   bool
	}{
		"the broker sheds the call":   {exit: 1, text: shed, want: true},
		"the provider refuses it":     {exit: 1, text: "API Error: 429 quota", want: true},
		"the provider is down":        {exit: 1, text: "API Error: 529 overloaded"},
		"the model has no permission": {exit: 1, text: `API Error: 403 {"factory_error":"claude_model_denied"}`},
		"the turn has no result":      {exit: 1, text: shed, noFile: true},
		"the turn names a 429":        {exit: 0, text: shed},
	} {
		t.Run(name, func(t *testing.T) {
			store := newFakeArtifactsStore()
			seedValidBundle(t, store, "t", readAll("a.go"), tc.text)
			var manifest review.TurnManifest
			if err := json.Unmarshal(store.blobs["t/manifest.json"], &manifest); err != nil {
				t.Fatal(err)
			}
			manifest.ExitCode = tc.exit
			raw, err := json.Marshal(manifest)
			if err != nil {
				t.Fatal(err)
			}
			store.blobs["t/manifest.json"] = raw
			if tc.noFile {
				delete(store.blobs, "t/result.json")
			}
			sum := sha256.Sum256(raw)
			acts, _ := reviewerOf(onePR(), store)
			env := (&testsuite.WorkflowTestSuite{}).NewTestActivityEnvironment()
			env.RegisterActivity(acts)
			_, err = env.ExecuteActivity(acts.VerifyAndPublishReview, publishOf("t", hex.EncodeToString(sum[:])))
			if err == nil || review.QuotaRefused(err) != tc.want {
				t.Errorf("QuotaRefused(%v) = %t, want %t", err, !tc.want, tc.want)
			}
		})
	}
}

// Medium findings advise on a verified maintainer PR and block on each other PR
// (HOME-3488).
func TestVerifiedMaintainerVerdict(t *testing.T) {
	finding := func(severity string) review.Finding {
		return review.Finding{ID: "a.go:" + severity, Severity: severity, Path: "a.go", Line: 4, Title: severity + " title", Detail: severity + " detail"}
	}
	low, medium, high, critical := finding(review.SeverityLow), finding(review.SeverityMedium), finding(review.SeverityHigh), finding(review.SeverityCritical)
	for name, tc := range map[string]struct {
		in       review.VerdictInput
		want     string
		blocking int
		advises  []string // in this order
	}{
		"medium and low advise":        {review.VerdictInput{VerifiedMaintainer: true, Findings: []review.Finding{low, medium}, RequiredChecksGreen: true}, review.VerdictApproved, 0, []string{"[medium]", "[low]"}},
		"high blocks":                  {review.VerdictInput{VerifiedMaintainer: true, Findings: []review.Finding{medium, high}, RequiredChecksGreen: true}, review.VerdictChangesRequested, 1, nil},
		"critical blocks":              {review.VerdictInput{VerifiedMaintainer: true, Findings: []review.Finding{critical}, RequiredChecksGreen: true}, review.VerdictChangesRequested, 1, nil},
		"medium blocks other PRs":      {review.VerdictInput{Findings: []review.Finding{low, medium}, RequiredChecksGreen: true}, review.VerdictChangesRequested, 1, nil},
		"low advises other PRs":        {review.VerdictInput{Findings: []review.Finding{low}, RequiredChecksGreen: true}, review.VerdictApproved, 0, []string{"[low]"}},
		"CI is pending":                {review.VerdictInput{VerifiedMaintainer: true, Findings: []review.Finding{medium}, PendingRequiredChecks: []string{"pr-checks"}}, review.VerdictWaitingCI, 0, nil},
		"no Semgrep evidence":          {review.VerdictInput{VerifiedMaintainer: true, Semgrep: review.SemgrepStatus{Configured: true}, RequiredChecksGreen: true}, review.VerdictChangesRequested, 1, nil},
		"a model violation":            {review.VerdictInput{VerifiedMaintainer: true, ModelViolations: []review.ModelVerifyReceipt{{Config: "a.cfg", Invariant: "I"}}, RequiredChecksGreen: true}, review.VerdictChangesRequested, 1, nil},
		"another head in the group":    {review.VerdictInput{VerifiedMaintainer: true, MergeGroupActive: true, RequiredChecksGreen: true}, review.VerdictChangesRequested, 1, nil},
		"a gate that nothing clears":   {review.VerdictInput{VerifiedMaintainer: true, Gate: review.GateEvalResult{Needed: true}, Findings: []review.Finding{medium}, RequiredChecksGreen: true}, review.VerdictWaitingHumanGate, 1, nil},
		"a gate cleared by authorship": {review.VerdictInput{VerifiedMaintainer: true, Gate: review.GateEvalResult{Needed: true, Cleared: true, ClearedByAuthorship: true, AuthorshipReason: "why"}, Findings: []review.Finding{medium}, RequiredChecksGreen: true}, review.VerdictApproved, 0, []string{"why", "[medium]"}},
	} {
		t.Run(name, func(t *testing.T) {
			v := review.ComputeVerdict(tc.in)
			if v.Verdict != tc.want || (v.Conclusion == review.ConclusionSuccess) != (tc.want == review.VerdictApproved) || len(v.BlockingFindings) != tc.blocking {
				t.Fatalf("got %+v, want %s with %d blocking", v, tc.want, tc.blocking)
			}
			if got := review.CheckVerdict(&review.CheckRun{Conclusion: v.Conclusion, Title: v.Title, Summary: v.Summary}); got != tc.want {
				t.Errorf("read %s from the check, want %s", got, tc.want)
			}
			if strings.Contains(v.Summary, "### Advisory findings (non-blocking)") != (tc.advises != nil) {
				t.Errorf("the summary is %q", v.Summary)
			}
			rest := v.Summary
			for _, want := range tc.advises {
				_, after, ok := strings.Cut(rest, want)
				if !ok {
					t.Fatalf("%q is missing or out of order in %q", want, v.Summary)
				}
				rest = after
			}
			if slices.Contains(tc.advises, "[medium]") && !strings.Contains(v.Summary, "- [medium] `a.go:medium` (`a.go:4`): medium title\n  medium detail") {
				t.Errorf("the summary is %q", v.Summary)
			}
		})
	}
}

// GitHub refuses a summary above 65,535 characters. The text of a finding cannot
// hide the findings after it.
func TestAdvisorySummaryIsBounded(t *testing.T) {
	var findings []review.Finding
	for i := range 100 {
		findings = append(findings, review.Finding{
			ID: fmt.Sprintf("a.go:%03d", i), Severity: review.SeverityMedium, Path: "a.go", Title: "title\n# b", Detail: "<!-- c\n" + strings.Repeat("é", 5000),
		})
	}
	v := review.ComputeVerdict(review.VerdictInput{VerifiedMaintainer: true, Findings: findings, RequiredChecksGreen: true})
	if len(v.Summary) > 50_000 || !utf8.ValidString(v.Summary) || !strings.Contains(v.Summary, "more advisory finding(s) not shown.") {
		t.Errorf("the summary has %d bytes: %q", len(v.Summary), v.Summary[len(v.Summary)-200:])
	}
	if strings.Contains(v.Summary, "<!--") || strings.Contains(v.Summary, "\n# b") || !strings.Contains(v.Summary, "(`a.go`): title # b") {
		t.Errorf("the summary is %q", v.Summary[:500])
	}
}

func TestPatchArchiveSkipsOwnedReviewDir(t *testing.T) {
	for _, path := range []string{".factory-review", ".factory-review/pr.patch"} {
		archive, err := review.PatchArchive([]review.PullRequestFile{
			{Path: path, Status: "added", Patch: "@@ -0,0 +1 @@\n+x"},
			{Path: "a.go", Status: "modified", Patch: "@@ -1 +1 @@\n-a\n+b"},
		})
		if err != nil || len(archive) != 0 {
			t.Errorf("PatchArchive(%s) = %d bytes, err=%v; want empty archive", path, len(archive), err)
		}
	}
	normal, err := review.PatchArchive([]review.PullRequestFile{
		{Path: "a.go", Status: "modified", Patch: "@@ -1 +1 @@\n-a\n+b"},
	})
	if err != nil || len(normal) == 0 {
		t.Fatalf("PatchArchive(normal) = %d bytes, err=%v; want non-empty archive", len(normal), err)
	}
}
