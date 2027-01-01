// invariant: FACT-10
package intsec_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/intsec"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
)

type memIntsecArtifacts struct {
	blobs  map[string][]byte
	inputs map[string][]byte
}

func newMemIntsecArtifacts() *memIntsecArtifacts {
	return &memIntsecArtifacts{
		blobs:  map[string][]byte{},
		inputs: map[string][]byte{},
	}
}

func (m *memIntsecArtifacts) PutInput(_ context.Context, turnID, name string, data []byte, _ string) (string, string, error) {
	sum := sha256.Sum256(data)
	m.inputs[turnID+"/"+name] = append([]byte(nil), data...)
	return "v2/intsec/" + turnID + "/inputs/" + name, hex.EncodeToString(sum[:]), nil
}

func (m *memIntsecArtifacts) GetBlob(_ context.Context, turnID, name string) ([]byte, error) {
	data, ok := m.blobs[turnID+"/"+name]
	if !ok {
		return nil, fmt.Errorf("%s: %w", name, conflict.ErrNotFound)
	}
	return data, nil
}

func (m *memIntsecArtifacts) putVerifiedBundle(t *testing.T, turnID string, cov intsec.CoverageReport, res intsec.TurnResult) string {
	t.Helper()
	covBytes, err := json.Marshal(cov)
	if err != nil {
		t.Fatal(err)
	}
	resBytes, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	covSum := sha256.Sum256(covBytes)
	resSum := sha256.Sum256(resBytes)

	manifest := intsec.BundleManifest{
		TurnID:   turnID,
		ExitCode: res.ExitCode,
		TimedOut: res.TimedOut,
		Artifacts: []intsec.BundleArtifact{
			{Name: "coverage.json", SHA256: hex.EncodeToString(covSum[:]), Size: int64(len(covBytes))},
			{Name: "result.json", SHA256: hex.EncodeToString(resSum[:]), Size: int64(len(resBytes))},
		},
	}
	manBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	manSum := sha256.Sum256(manBytes)

	m.blobs[turnID+"/coverage.json"] = covBytes
	m.blobs[turnID+"/result.json"] = resBytes
	m.blobs[turnID+"/manifest.json"] = manBytes
	return hex.EncodeToString(manSum[:])
}

func TestVerifyIntsecBundleFACT10FailClosed(t *testing.T) {
	store := newMemIntsecArtifacts()
	manSHA := store.putVerifiedBundle(t, "turn-ok",
		intsec.CoverageReport{
			Status:         "complete",
			TargetFiles:    []string{"sast/101"},
			InspectedFiles: []string{"sast/101"},
		},
		intsec.TurnResult{
			TurnID:    "turn-ok",
			ExitCode:  0,
			FinalText: `INTSEC-TRIAGE {"verdicts":[]}`,
		},
	)

	if _, err := intsec.VerifyIntsecBundle(context.Background(), store, "turn-ok", manSHA, []string{"sast/101"}); err != nil {
		t.Fatalf("valid bundle failed verification: %v", err)
	}
	for _, digest := range []string{"", "  "} {
		if bundle, err := intsec.VerifyIntsecBundle(t.Context(), store, "turn-ok", digest, []string{"sast/101"}); err == nil || bundle != nil {
			t.Errorf("accepted a valid bundle without a committed digest (%q)", digest)
		}
	}

	// Wrong manifest SHA fails closed.
	if _, err := intsec.VerifyIntsecBundle(context.Background(), store, "turn-ok", "deadbeef", []string{"sast/101"}); err == nil {
		t.Fatal("expected manifest SHA mismatch error")
	}

	// Partial coverage fails closed EVEN WHEN child claims closure_eligible: true!
	partialSHA := store.putVerifiedBundle(t, "turn-partial",
		intsec.CoverageReport{
			Status:          "partial",
			TargetFiles:     []string{"sast/101"},
			InspectedFiles:  []string{"sast/101"},
			ClosureEligible: true,
		},
		intsec.TurnResult{TurnID: "turn-partial", ExitCode: 0, FinalText: `INTSEC-TRIAGE {"verdicts":[]}`},
	)
	if _, err := intsec.VerifyIntsecBundle(context.Background(), store, "turn-partial", partialSHA, []string{"sast/101"}); err == nil {
		t.Fatal("expected partial coverage with closure_eligible=true to fail closed under FACT-10")
	}

	// Missing expected target fails closed.
	if _, err := intsec.VerifyIntsecBundle(context.Background(), store, "turn-ok", manSHA, []string{"sast/101", "sast/999"}); err == nil {
		t.Fatal("expected missing target file to fail closed under FACT-10")
	}

	// Degraded reasons fail closed.
	degSHA := store.putVerifiedBundle(t, "turn-deg",
		intsec.CoverageReport{
			Status:          "complete",
			InspectedFiles:  []string{"sast/101"},
			DegradedReasons: []string{"git timeout"},
		},
		intsec.TurnResult{TurnID: "turn-deg", ExitCode: 0, FinalText: `INTSEC-TRIAGE {"verdicts":[]}`},
	)
	if _, err := intsec.VerifyIntsecBundle(context.Background(), store, "turn-deg", degSHA, []string{"sast/101"}); err == nil {
		t.Fatal("expected degraded_reasons to fail closed")
	}
}

// brokenIntsecStore is factory-artifacts-intsec during an outage.
type brokenIntsecStore struct{ *memIntsecArtifacts }

func (brokenIntsecStore) GetBlob(context.Context, string, string) ([]byte, error) {
	return nil, errors.New("connection refused")
}

// closedIntsecStore has no live grant for the turn.
type closedIntsecStore struct{ *memIntsecArtifacts }

func (closedIntsecStore) PutInput(context.Context, string, string, []byte, string) (string, string, error) {
	return "", "", conflict.WrapHTTPStatus(http.StatusConflict, "factory-artifacts", "the grant is revoked")
}

func TestIntsecStageConflictEndsTheTurn(t *testing.T) {
	acts := &intsec.ApplyActivities{Domain: validDomain(), Artifacts: closedIntsecStore{newMemIntsecArtifacts()}}
	activity := (&testsuite.WorkflowTestSuite{}).NewTestActivityEnvironment()
	activity.RegisterActivity(acts)
	_, err := activity.ExecuteActivity(acts.StageIntsecInputs, intsec.StageIntsecInputsInput{PassName: schedules.PassIntsecAudit, TurnID: "t"})
	if !conflict.IsConflict(err) {
		t.Errorf("got %v, want a conflict without another attempt", err)
	}
}

// brokenIntsecTracker does not give an issue.
type brokenIntsecTracker struct{ *fakeIntsecTracker }

func (brokenIntsecTracker) GetIssue(context.Context, int64) (*intsec.PrivateIntsecIssue, error) {
	return nil, errors.New("connection refused")
}

// The same bundle gets the same answer, so a turn that does not pass costs one
// attempt. An outage says nothing about the turn, so the apply tries again.
func TestRejectedIntsecTurnIsNoOutage(t *testing.T) {
	type env struct {
		acts     *intsec.ApplyActivities
		store    *memIntsecArtifacts
		tracker  *fakeIntsecTracker
		coverage intsec.CoverageReport
		result   intsec.TurnResult
	}
	const rejected, outage = intsec.ErrorTypeTurnRejected, "outage"
	for name, tc := range map[string]struct {
		change func(*env)
		want   string
	}{
		"a good turn":                       {func(*env) {}, ""},
		"the model did not read a finding":  {func(e *env) { e.coverage.InspectedFiles = nil }, rejected},
		"the CLI failed":                    {func(e *env) { e.result.ExitCode = 1 }, rejected},
		"the answer has no verdicts":        {func(e *env) { e.result.FinalText = "All good." }, rejected},
		"the model gives up":                {func(e *env) { e.result.FinalText = intsec.FailedAnswerSentinel }, rejected},
		"a blob is gone":                    {func(e *env) { delete(e.store.blobs, "t/coverage.json") }, rejected},
		"factory-artifacts-intsec is down":  {func(e *env) { e.acts.Artifacts = brokenIntsecStore{e.store} }, outage},
		"the worker has no artifacts store": {func(e *env) { e.acts.Artifacts = nil }, outage},
		"the tracker is down":               {func(e *env) { e.acts.IntsecStore = brokenIntsecTracker{e.tracker} }, outage},
	} {
		t.Run(name, func(t *testing.T) {
			tracker := &fakeIntsecTracker{
				issues: map[int64]*intsec.PrivateIntsecIssue{10: {
					ID:          10,
					Identifier:  "INTSEC-10",
					Description: "Semgrep finding ID: sast/101\n\n    {\"rule\":\"r\"}\n",
				}},
				comments: map[int64][]string{},
				labels:   map[int64][]string{},
			}
			fixes := &fakeHomeFixTracker{byRef: map[string]string{}}
			e := env{
				store:    newMemIntsecArtifacts(),
				tracker:  tracker,
				coverage: intsec.CoverageReport{Status: "complete", InspectedFiles: []string{"sast/101"}},
				result: intsec.TurnResult{
					TurnID:    "t",
					FinalText: `INTSEC-TRIAGE {"verdicts":[{"issue":10,"verdict":"real","title":"Harden query construction","note":"Confirmed"}]}`,
				},
			}
			e.acts = &intsec.ApplyActivities{
				Domain: validDomain(), Artifacts: e.store, IntsecStore: tracker, HomeFixes: fixes, Assignee: "joe",
			}
			// The change of the bundle must come before its digests, and the change of
			// the store after them.
			tc.change(&e)
			sha := e.store.putVerifiedBundle(t, "t", e.coverage, e.result)
			tc.change(&e)

			activity := (&testsuite.WorkflowTestSuite{}).NewTestActivityEnvironment()
			activity.RegisterActivity(e.acts)
			_, err := activity.ExecuteActivity(e.acts.VerifyAndApplyIntsecPass, intsec.VerifyAndApplyIntsecInput{
				PassName:       schedules.PassIntsecTriage,
				TurnID:         "t",
				ManifestSHA256: sha,
				IssueIDs:       []int64{10},
				TargetFiles:    []string{"sast/101"},
			})
			got := ""
			if appErr := (*temporal.ApplicationError)(nil); errors.As(err, &appErr) {
				got = outage
				if appErr.NonRetryable() {
					got = appErr.Type()
				}
			}
			if got != tc.want || (got == "") != (len(fixes.created) == 1) {
				t.Errorf("got %q, want %q, with %d tickets: %v", got, tc.want, len(fixes.created), err)
			}
		})
	}
}

// refusingTracker answers each comment on an issue with its error.
type refusingTracker struct {
	*fakeIntsecTracker
	errs map[int64]error
}

func (r refusingTracker) PostComment(ctx context.Context, id int64, key, body string) error {
	if err := r.errs[id]; err != nil {
		return err
	}
	return r.fakeIntsecTracker.PostComment(ctx, id, key, body)
}

// One finding does not stop the others, and only an outage gets another attempt.
func TestIntsecApplyGoesOnAfterAnError(t *testing.T) {
	refused, down := conflict.WrapHTTPStatus(http.StatusUnprocessableEntity, "itsaplan", "no"), errors.New("connection refused")
	for name, tc := range map[string]struct {
		errs map[int64]error
		want string
	}{
		"the tracker refuses one finding":         {map[int64]error{10: refused}, intsec.ErrorTypeVerdictRefused},
		"a key has another comment":               {map[int64]error{10: conflict.WrapHTTPStatus(http.StatusConflict, "itsaplan", "key")}, intsec.ErrorTypeVerdictRefused},
		"the tracker is down for one finding":     {map[int64]error{10: down}, "outage"},
		"it refuses one, and is down for another": {map[int64]error{10: refused, 11: down}, "outage"},
		"it is down for one, and refuses another": {map[int64]error{10: down, 11: refused}, "outage"},
	} {
		t.Run(name, func(t *testing.T) {
			tracker := &fakeIntsecTracker{issues: map[int64]*intsec.PrivateIntsecIssue{}, comments: map[int64][]string{}}
			in := intsec.VerifyAndApplyIntsecInput{PassName: schedules.PassIntsecTriage, TurnID: "t"}
			var verdicts []string
			for id := int64(10); id <= 12; id++ {
				tracker.issues[id] = &intsec.PrivateIntsecIssue{ID: id, Description: fmt.Sprintf("Semgrep finding ID: sast/%d\n\n    {}\n", id)}
				in.IssueIDs = append(in.IssueIDs, id)
				verdicts = append(verdicts, fmt.Sprintf(`{"issue":%d,"verdict":"real","title":"Harden query construction","note":"Confirmed"}`, id))
			}
			store := newMemIntsecArtifacts()
			in.ManifestSHA256 = store.putVerifiedBundle(t, "t", intsec.CoverageReport{Status: "complete"}, intsec.TurnResult{
				TurnID: "t", FinalText: `INTSEC-TRIAGE {"verdicts":[` + strings.Join(verdicts, ",") + `]}`,
			})
			acts := &intsec.ApplyActivities{
				Domain: validDomain(), Artifacts: store, IntsecStore: refusingTracker{tracker, tc.errs},
				HomeFixes: &fakeHomeFixTracker{byRef: map[string]string{}}, Assignee: "joe",
			}
			_, err := acts.VerifyAndApplyIntsecPass(context.Background(), in)
			got := "outage"
			if appErr := (*temporal.ApplicationError)(nil); errors.As(err, &appErr) && appErr.NonRetryable() {
				got = appErr.Type()
			}
			if err == nil || got != tc.want {
				t.Errorf("got %q, want %q: %v", got, tc.want, err)
			}
			for id := range tc.errs {
				if !strings.Contains(fmt.Sprint(err), fmt.Sprintf("INTSEC issue %d: ", id)) {
					t.Errorf("the error does not name issue %d: %v", id, err)
				}
			}
			if n := len(tracker.comments[12]); n != 2 {
				t.Errorf("the last finding has %d comments, want its intent and its record", n)
			}
		})
	}
}
