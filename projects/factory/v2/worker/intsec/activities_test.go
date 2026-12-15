package intsec_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/intsec"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/payloadguard"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
)

type fakeIntsecTracker struct {
	issues   map[int64]*intsec.PrivateIntsecIssue
	comments map[int64][]string
	labels   map[int64][]string
}

func (f *fakeIntsecTracker) ListOpenSyncIssues(_ context.Context, _, _ string) ([]intsec.PrivateIntsecIssue, error) {
	var out []intsec.PrivateIntsecIssue
	for _, is := range f.issues {
		out = append(out, *is)
	}
	return out, nil
}

func (f *fakeIntsecTracker) GetIssue(_ context.Context, id int64) (*intsec.PrivateIntsecIssue, error) {
	return f.issues[id], nil
}

func (f *fakeIntsecTracker) PostComment(_ context.Context, id int64, _, body string) error {
	f.comments[id] = append(f.comments[id], body)
	return nil
}

func (f *fakeIntsecTracker) AddLabel(_ context.Context, id int64, label string) error {
	f.labels[id] = append(f.labels[id], label)
	return nil
}

type fakeHomeFixTracker struct {
	created []intsec.NeutralHomeTicket
	byRef   map[string]string
}

func (f *fakeHomeFixTracker) FindByRef(_ context.Context, _, ref string) (string, error) {
	return f.byRef[ref], nil
}

func (f *fakeHomeFixTracker) CreateNeutralIssue(_ context.Context, ticket intsec.NeutralHomeTicket) (string, error) {
	f.created = append(f.created, ticket)
	key := "HOME-300"
	f.byRef[ticket.Ref] = key
	return key, nil
}

type fakeSemgrepClient struct {
	ignored []int64
}

func (f *fakeSemgrepClient) IgnoreFinding(_ context.Context, _ string, id int64, _, _ string) ([]int64, error) {
	f.ignored = append(f.ignored, id)
	return []int64{id}, nil
}

type fakeDependabotClient struct {
	dismissed []int64
}

func (f *fakeDependabotClient) DismissAlert(_ context.Context, alert int64, _, _ string) error {
	f.dismissed = append(f.dismissed, alert)
	return nil
}

func TestIntsecRunnerActivitiesRejectCrossAtespaceAndNonIntsecArtifacts(t *testing.T) {
	runner := &intsec.RunnerActivities{
		Domain: validDomain(),
		Runner: &activities.RunnerActivities{
			ArtifactsURL:       "http://factory-artifacts-intsec.factory-intsec.svc:8080",
			ArtifactsActorHost: "factory-artifacts-intsec.factory-intsec.svc",
			ArtifactsAudience:  intsec.ArtifactsAudience,
		},
	}

	// Cross-atespace actor creation MUST be rejected with non-retryable domain violation.
	_, err := runner.CreateIntsecActor(context.Background(), activities.CreateActorInput{
		Atespace:      "factory-r-homelab",
		ActorTemplate: "coder-v2",
		ActorName:     "turn-1",
	})
	assertDomainViolation(t, err)

	// Non-intsec artifacts endpoint on underlying runner MUST be rejected.
	badRunner := &intsec.RunnerActivities{
		Domain: validDomain(),
		Runner: &activities.RunnerActivities{
			ArtifactsURL: "http://factory-artifacts.factory.svc:8080",
		},
	}
	_, err = badRunner.ReserveIntsecGrant(context.Background(), activities.ReserveGrantInput{
		TurnID:   "t-1",
		Atespace: intsec.Atespace,
	})
	assertDomainViolation(t, err)

	// Cross-atespace orphan sweep MUST be rejected.
	_, err = runner.SweepIntsecOrphans(context.Background(), schedules.OrphanSweepInput{
		Atespaces: []string{"factory-intsec", "factory-r-homelab"},
	})
	assertDomainViolation(t, err)
}

func TestIntsecApplyFACT10BlocksDismissalOnPartialCoverageAndAppliesOnComplete(t *testing.T) {
	artifacts := newMemIntsecArtifacts()
	tracker := &fakeIntsecTracker{
		issues: map[int64]*intsec.PrivateIntsecIssue{
			10: {
				ID:          10,
				Identifier:  "INTSEC-10",
				Description: "Semgrep finding ID: sast/101\n\n    {\"rule\":\"go.sql.sqli\",\"location\":\"projects/trips/db.go:42\"}\n",
			},
			11: {
				ID:          11,
				Identifier:  "INTSEC-11",
				Description: "Semgrep finding ID: sast/202\n\n    {\"rule\":\"go.net.ssrf\",\"location\":\"projects/trips/http.go:12\"}\n",
			},
			12: {
				ID:          12,
				Identifier:  "INTSEC-12",
				Description: "Semgrep finding ID: dependabot/GHSA-2345-6789-cfgh\n\n    [{\"alert\":55,\"package\":\"minimist\"}]\n",
			},
		},
		comments: map[int64][]string{},
		labels:   map[int64][]string{},
	}
	homeFixes := &fakeHomeFixTracker{byRef: map[string]string{}}
	semgrep := &fakeSemgrepClient{}
	dependabot := &fakeDependabotClient{}

	applyActs := &intsec.ApplyActivities{
		Domain:      validDomain(),
		Artifacts:   artifacts,
		IntsecStore: tracker,
		HomeFixes:   homeFixes,
		Semgrep:     semgrep,
		Dependabot:  dependabot,
		Assignee:    "joe",
	}

	// 1. Prepare returns compact metadata with NO raw finding payloads (payloadguard clean).
	prep, err := applyActs.PrepareIntsecPass(context.Background(), intsec.PrepareIntsecPassInput{
		PassName: schedules.PassIntsecTriage,
		Bucket:   "2026-12-15T12:00Z",
		TurnID:   "intsec-t1",
	})
	if err != nil {
		t.Fatalf("PrepareIntsecPass: %v", err)
	}
	if err := payloadguard.ValidateValues(nil, prep); err != nil {
		t.Fatalf("PrepareIntsecPassResult failed payloadguard: %v", err)
	}
	if prep.Action != "run" || !slices.Equal(prep.IssueIDs, []int64{10, 11, 12}) {
		t.Fatalf("unexpected PrepareIntsecPassResult: %+v", prep)
	}

	// 2. Stage writes prompt + findings directly into factory-artifacts-intsec.
	staged, err := applyActs.StageIntsecInputs(context.Background(), intsec.StageIntsecInputsInput{
		PassName: schedules.PassIntsecTriage,
		Bucket:   "2026-12-15T12:00Z",
		TurnID:   "intsec-t1",
		IssueIDs: prep.IssueIDs,
	})
	if err != nil || len(staged.StagedInputs) != 2 {
		t.Fatalf("StageIntsecInputs = (%+v, %v)", staged, err)
	}

	verdictLine := `INTSEC-TRIAGE {"verdicts":[` +
		`{"issue":10,"verdict":"real","title":"Harden query construction in projects/trips","note":"Confirmed dynamic query"},` +
		`{"issue":11,"verdict":"false_positive","reason":"false_positive","note":"Static allowlisted host"},` +
		`{"issue":12,"verdict":"false_positive","reason":"not_used","note":"Dev-only unused package"}` +
		`]}`

	// 3. Partial coverage MUST fail closed: ZERO Semgrep ignores, ZERO Dependabot dismissals, ZERO HOME tickets!
	partialSHA := artifacts.putVerifiedBundle(t, "intsec-t1-partial",
		intsec.CoverageReport{
			Status:          "partial",
			TargetFiles:     prep.TargetFiles,
			InspectedFiles:  []string{"sast/101"},
			SkippedFiles:    []string{"sast/202", "dependabot/GHSA-2345-6789-cfgh"},
			ClosureEligible: true,
		},
		intsec.TurnResult{TurnID: "intsec-t1-partial", ExitCode: 0, FinalText: verdictLine},
	)
	if _, err := applyActs.VerifyAndApplyIntsecPass(context.Background(), intsec.VerifyAndApplyIntsecInput{
		PassName:       schedules.PassIntsecTriage,
		Bucket:         "2026-12-15T12:00Z",
		TurnID:         "intsec-t1-partial",
		ManifestSHA256: partialSHA,
		IssueIDs:       prep.IssueIDs,
		TargetFiles:    prep.TargetFiles,
	}); err == nil {
		t.Fatal("expected partial coverage bundle to fail closed under FACT-10")
	}
	if len(semgrep.ignored) != 0 || len(dependabot.dismissed) != 0 || len(homeFixes.created) != 0 {
		t.Fatalf("FACT-10 violation: mutations executed despite partial coverage: semgrep=%v dep=%v home=%v",
			semgrep.ignored, dependabot.dismissed, homeFixes.created)
	}

	// 4. Complete coverage applies cleanly: neutral security-labeled HOME ticket + Semgrep ignore + Dependabot dismiss!
	completeSHA := artifacts.putVerifiedBundle(t, "intsec-t1",
		intsec.CoverageReport{
			Status:         "complete",
			TargetFiles:    prep.TargetFiles,
			InspectedFiles: prep.TargetFiles,
		},
		intsec.TurnResult{TurnID: "intsec-t1", ExitCode: 0, FinalText: verdictLine},
	)
	out, err := applyActs.VerifyAndApplyIntsecPass(context.Background(), intsec.VerifyAndApplyIntsecInput{
		PassName:       schedules.PassIntsecTriage,
		Bucket:         "2026-12-15T12:00Z",
		TurnID:         "intsec-t1",
		ManifestSHA256: completeSHA,
		IssueIDs:       prep.IssueIDs,
		TargetFiles:    prep.TargetFiles,
	})
	if err != nil {
		t.Fatalf("VerifyAndApplyIntsecPass(complete): %v", err)
	}
	if err := payloadguard.ValidateValues(nil, out); err != nil {
		t.Fatalf("VerifyAndApplyIntsecResult failed payloadguard: %v", err)
	}
	if out.VerdictsApplied != 3 || out.TicketsFiled != 1 || out.FindingsIgnored != 1 || out.AlertsDismissed != 1 {
		t.Fatalf("unexpected apply result: %+v", out)
	}
	if !slices.Equal(semgrep.ignored, []int64{202}) || !slices.Equal(dependabot.dismissed, []int64{55}) {
		t.Fatalf("unexpected dismissals: semgrep=%v dependabot=%v", semgrep.ignored, dependabot.dismissed)
	}
	if len(homeFixes.created) != 1 || !slices.Contains(homeFixes.created[0].Labels, intsec.SecurityLabel) || strings.Contains(homeFixes.created[0].Body, "INTSEC-10") {
		t.Fatalf("unexpected HOME ticket: %+v", homeFixes.created)
	}
}
