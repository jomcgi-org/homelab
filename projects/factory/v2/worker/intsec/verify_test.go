package intsec_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/intsec"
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
		return nil, errors.New("blob not found: " + name)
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
