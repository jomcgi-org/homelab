package schedules_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
)

func ptrF(v float64) *float64 { return &v }

func TestClassifyFixOrderAndDirections(t *testing.T) {
	p := schedules.DefaultFixPolicy

	cases := []struct {
		name  string
		facts schedules.FixFacts
		want  schedules.FixOutcome
	}{
		{
			name: "revert beats superseded and low sample",
			facts: schedules.FixFacts{
				Metric: "reviews_per_pr_mean", Reverted: true, Superseded: true, AfterSample: 2, Window: 72 * time.Hour,
			},
			want: schedules.FixOutcome{Verdict: schedules.FixVerdictRejected, Reason: schedules.FixReasonReverted},
		},
		{
			name: "superseded beats extend",
			facts: schedules.FixFacts{
				Metric: "reviews_per_pr_mean", Superseded: true, AfterSample: 2, Window: 72 * time.Hour,
			},
			want: schedules.FixOutcome{Verdict: schedules.FixVerdictInconclusive, Reason: schedules.FixReasonSuperseded},
		},
		{
			name: "low sample under 168h extends by 24h",
			facts: schedules.FixFacts{
				Metric: "reviews_per_pr_mean", AfterSample: 9, Window: 144 * time.Hour,
			},
			want: schedules.FixOutcome{Extend: true},
		},
		{
			name: "low sample at 168h is inconclusive low_sample",
			facts: schedules.FixFacts{
				Metric: "reviews_per_pr_mean", AfterSample: 9, Window: 168 * time.Hour,
			},
			want: schedules.FixOutcome{Verdict: schedules.FixVerdictInconclusive, Reason: schedules.FixReasonLowSample},
		},
		{
			name: "missing baseline or low baseline sample is no_data",
			facts: schedules.FixFacts{
				Metric: "reviews_per_pr_mean", Before: ptrF(2.0), After: ptrF(1.0), BeforeSample: 9, AfterSample: 12, Window: 72 * time.Hour,
			},
			want: schedules.FixOutcome{Verdict: schedules.FixVerdictInconclusive, Reason: schedules.FixReasonNoData},
		},
		{
			name: "lowerBetter metric improves by 10 percent",
			facts: schedules.FixFacts{
				Metric: "start_to_merge_hours_p50", Before: ptrF(10.0), After: ptrF(8.9), BeforeSample: 15, AfterSample: 12, Window: 72 * time.Hour,
			},
			want: schedules.FixOutcome{Verdict: schedules.FixVerdictAccepted, Reason: schedules.FixReasonMoved},
		},
		{
			name: "higherBetter first_pass_rate improves by 10 percent",
			facts: schedules.FixFacts{
				Metric: "first_pass_rate", Before: ptrF(0.50), After: ptrF(0.56), BeforeSample: 15, AfterSample: 12, Window: 72 * time.Hour,
			},
			want: schedules.FixOutcome{Verdict: schedules.FixVerdictAccepted, Reason: schedules.FixReasonMoved},
		},
		{
			name: "higherBetter first_pass_rate regresses",
			facts: schedules.FixFacts{
				Metric: "first_pass_rate", Before: ptrF(0.50), After: ptrF(0.44), BeforeSample: 15, AfterSample: 12, Window: 72 * time.Hour,
			},
			want: schedules.FixOutcome{Verdict: schedules.FixVerdictRejected, Reason: schedules.FixReasonRegressed},
		},
		{
			name: "small movement is rejected no_effect",
			facts: schedules.FixFacts{
				Metric: "coder_tokens_mean", Before: ptrF(1000), After: ptrF(950), BeforeSample: 15, AfterSample: 12, Window: 72 * time.Hour,
			},
			want: schedules.FixOutcome{Verdict: schedules.FixVerdictRejected, Reason: schedules.FixReasonNoEffect},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := schedules.ClassifyFix(p, tc.facts)
			if got != tc.want {
				t.Fatalf("ClassifyFix = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestValidateFixProposalRefilingGuard(t *testing.T) {
	if err := schedules.ValidateFixProposal("unknown_metric", "valid cause", nil); err == nil {
		t.Fatal("expected unknown metric error")
	}
	if err := schedules.ValidateFixProposal("first_pass_rate", "bad\ncause", nil); err == nil {
		t.Fatal("expected control character cause error")
	}
	if err := schedules.ValidateFixProposal("first_pass_rate", "new cause", []schedules.FixRecord{
		{IssueKey: "HOME-1", State: schedules.FixStateObserving},
	}); err == nil {
		t.Fatal("expected active observing fix to block refiling")
	}
	if err := schedules.ValidateFixProposal("first_pass_rate", "new cause", []schedules.FixRecord{
		{IssueKey: "HOME-2", State: schedules.FixStateDecided, Verdict: schedules.FixVerdictAccepted},
	}); err == nil {
		t.Fatal("expected accepted fingerprint to block refiling")
	}
	if err := schedules.ValidateFixProposal("first_pass_rate", "  Stale   Prompt  ", []schedules.FixRecord{
		{IssueKey: "HOME-3", State: schedules.FixStateDecided, Verdict: schedules.FixVerdictRejected, Cause: "stale prompt"},
	}); err == nil {
		t.Fatal("expected rejected fingerprint with normalized identical cause to be blocked")
	}
	if err := schedules.ValidateFixProposal("first_pass_rate", "distinct root cause", []schedules.FixRecord{
		{IssueKey: "HOME-3", State: schedules.FixStateDecided, Verdict: schedules.FixVerdictRejected, Cause: "stale prompt"},
	}); err != nil {
		t.Fatalf("expected rejected fingerprint with new cause to be allowed, got: %v", err)
	}
}

type fakeFixGitHub struct {
	pubs      map[string]*schedules.ChartPublicationReceipt
	ancestors map[string]bool
}

func (f *fakeFixGitHub) ChartPublication(_ context.Context, _, ref, _ string) (*schedules.ChartPublicationReceipt, error) {
	return f.pubs[ref], nil
}

func (f *fakeFixGitHub) IsAncestor(_ context.Context, _, ancestorSHA, headSHA string) (bool, error) {
	return f.ancestors[ancestorSHA+"->"+headSHA], nil
}

func TestFirstFixDeploymentNewestContiguousRun(t *testing.T) {
	mergedAt := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	gh := &fakeFixGitHub{
		pubs: map[string]*schedules.ChartPublicationReceipt{
			"rev-1": {Version: "0.1.0", Source: "src-1"},
			"rev-2": {Version: "0.2.0", Source: "src-2"},
			"rev-3": {Version: "0.3.0", Source: "src-3"},
			"rev-4": {Version: "0.4.0", Source: "src-4"},
		},
		ancestors: map[string]bool{
			"merge-sha->src-1": false,
			"merge-sha->src-2": false, // rollback broke earlier run
			"merge-sha->src-3": true,  // oldest of newest contiguous holding run
			"merge-sha->src-4": true,
		},
	}
	rel := &schedules.ArgoRelease{
		Synced:  true,
		Healthy: true,
		History: []schedules.ArgoDeployment{
			{Chart: "0.1.0", Revision: "rev-1", DeployedAt: mergedAt.Add(10 * time.Minute)},
			{Chart: "0.2.0", Revision: "rev-2", DeployedAt: mergedAt.Add(20 * time.Minute)},
			{Chart: "0.3.0", Revision: "rev-3", DeployedAt: mergedAt.Add(30 * time.Minute)},
			{Chart: "0.4.0", Revision: "rev-4", DeployedAt: mergedAt.Add(40 * time.Minute)},
		},
	}

	dep, err := schedules.FirstFixDeployment(context.Background(), gh, "jomcgi-org/homelab", "projects/factory/chart", "merge-sha", mergedAt, rel)
	if err != nil {
		t.Fatalf("FirstFixDeployment: %v", err)
	}
	if dep == nil || dep.Revision != "rev-3" {
		t.Fatalf("dep = %+v, want rev-3", dep)
	}

	// Unhealthy Argo CD app must return nil (never start window).
	rel.Healthy = false
	dep, err = schedules.FirstFixDeployment(context.Background(), gh, "jomcgi-org/homelab", "projects/factory/chart", "merge-sha", mergedAt, rel)
	if err != nil || dep != nil {
		t.Fatalf("unhealthy release: dep=%+v err=%v, want nil", dep, err)
	}
}

type memoryFixStore struct {
	records     map[string]*schedules.FixRecord
	mergedPRs   map[string]*schedules.MergedFixPR
	revertedPRs map[string]bool
	settlements map[string]schedules.FixSettlementStatus
	measures    map[string]schedules.MetricMeasurement
}

func (m *memoryFixStore) ListDueFixes(_ context.Context, _ string, _ time.Time, _ int) ([]schedules.FixRecord, error) {
	var out []schedules.FixRecord
	for _, r := range m.records {
		if r.State != schedules.FixStateDropped && (r.State != schedules.FixStateDecided || r.CommentedAt == nil) {
			out = append(out, *r)
		}
	}
	return out, nil
}

func (m *memoryFixStore) FindMergedPR(_ context.Context, key string) (*schedules.MergedFixPR, error) {
	return m.mergedPRs[key], nil
}

func (m *memoryFixStore) IsPRReverted(_ context.Context, key string, _ int) (bool, error) {
	return m.revertedPRs[key], nil
}

func (m *memoryFixStore) ReadSettlement(_ context.Context, r schedules.FixRecord) (schedules.FixSettlementStatus, error) {
	return m.settlements[r.IssueKey], nil
}

func (m *memoryFixStore) MeasureMetric(_ context.Context, _, metric string, from, _ time.Time) (schedules.MetricMeasurement, error) {
	return m.measures[metric+"@"+from.UTC().Format(time.RFC3339)], nil
}

func (m *memoryFixStore) MarkMerged(_ context.Context, key string, pr schedules.MergedFixPR) error {
	r := m.records[key]
	r.State, r.PRNumber, r.MergeSHA, r.MergedAt = schedules.FixStateMerged, pr.Number, pr.MergeSHA, pr.MergedAt
	return nil
}

func (m *memoryFixStore) MarkDropped(_ context.Context, key, _, reason string) error {
	r := m.records[key]
	r.State, r.DroppedReason = schedules.FixStateDropped, reason
	return nil
}

func (m *memoryFixStore) MarkObserving(_ context.Context, key string, rolledOutAt time.Time, liveRev string, windowEnd time.Time) error {
	r := m.records[key]
	r.State, r.RolledOutAt, r.LiveRevision, r.WindowEnd = schedules.FixStateObserving, rolledOutAt, liveRev, windowEnd
	return nil
}

func (m *memoryFixStore) ExtendWindow(_ context.Context, key string, expected, next time.Time) error {
	r := m.records[key]
	if r.WindowEnd.Equal(expected) {
		r.WindowEnd = next
	}
	return nil
}

func (m *memoryFixStore) WriteVerdictOnce(_ context.Context, key string, expected time.Time, out schedules.FixOutcome, before, after schedules.MetricMeasurement, _ time.Time) (bool, error) {
	r := m.records[key]
	if r.State != schedules.FixStateObserving || r.Verdict != "" || !r.WindowEnd.Equal(expected) {
		return false, nil
	}
	r.State, r.Verdict, r.Reason = schedules.FixStateDecided, out.Verdict, out.Reason
	r.Baseline, r.BaselineSample = before.Value, before.Sample
	r.AfterValue, r.AfterSample = after.Value, after.Sample
	return true, nil
}

func (m *memoryFixStore) MarkCommented(_ context.Context, key string, at time.Time) error {
	t := at
	m.records[key].CommentedAt = &t
	return nil
}
func (m *memoryFixStore) TouchChecked(_ context.Context, _ string, _ time.Time) error { return nil }

type fakeFixTracker struct {
	comments []string
}

func (f *fakeFixTracker) GetIssueStatus(_ context.Context, _ int64) (schedules.FixIssueStatus, error) {
	return schedules.FixIssueStatus{Found: true}, nil
}

func (f *fakeFixTracker) PostVerdictComment(_ context.Context, _ int64, _, _, body string) error {
	f.comments = append(f.comments, body)
	return nil
}

type staticReleaseReader struct{ rel *schedules.ArgoRelease }

func (s staticReleaseReader) GetRelease(_ context.Context) (*schedules.ArgoRelease, error) {
	return s.rel, nil
}

func TestFixVerdictRunnerFullLifecycleAndSettlement(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	now := t0.Add(time.Hour)
	rolloutAt := t0.Add(2 * time.Hour)

	st := &memoryFixStore{
		records: map[string]*schedules.FixRecord{
			"HOME-1522": {
				IssueKey:     "HOME-1522",
				Project:      "HOME",
				IssueID:      1522,
				Metric:       "reviews_per_pr_mean",
				Cause:        "tighter review prompt",
				State:        schedules.FixStateFiled,
				BaselineFrom: t0.Add(-72 * time.Hour),
				BaselineTo:   t0,
				FiledAt:      t0,
			},
		},
		mergedPRs: map[string]*schedules.MergedFixPR{
			"HOME-1522": {Number: 9100, MergeSHA: "merge-9100", MergedAt: t0.Add(30 * time.Minute)},
		},
		revertedPRs: map[string]bool{},
		settlements: map[string]schedules.FixSettlementStatus{},
		measures: map[string]schedules.MetricMeasurement{
			"reviews_per_pr_mean@" + t0.Add(-72*time.Hour).Format(time.RFC3339): {Value: ptrF(2.5), Sample: 20},
			"reviews_per_pr_mean@" + rolloutAt.Format(time.RFC3339):             {Value: ptrF(1.8), Sample: 6}, // low sample first -> extend
		},
	}
	gh := &fakeFixGitHub{
		pubs:      map[string]*schedules.ChartPublicationReceipt{"rev-live": {Version: "1.2.3", Source: "src-live"}},
		ancestors: map[string]bool{"merge-9100->src-live": true},
	}
	tracker := &fakeFixTracker{}
	runner := &schedules.FixVerdictRunner{
		Store: st,
		Releases: staticReleaseReader{rel: &schedules.ArgoRelease{
			Synced:  true,
			Healthy: true,
			History: []schedules.ArgoDeployment{{Chart: "1.2.3", Revision: "rev-live", DeployedAt: rolloutAt}},
		}},
		GitHub:  gh,
		Tracker: tracker,
		Repo:    "jomcgi-org/homelab",
		Now:     func() time.Time { return now },
	}

	// Step 1: filed -> merged.
	res, err := runner.Step(context.Background())
	if err != nil || res.Merged != 1 || st.records["HOME-1522"].State != schedules.FixStateMerged {
		t.Fatalf("step 1 (merged): res=%+v err=%v state=%s", res, err, st.records["HOME-1522"].State)
	}

	// Step 2: merged -> observing (72h from rolloutAt, NOT mergedAt).
	res, err = runner.Step(context.Background())
	if err != nil || res.Observing != 1 || !st.records["HOME-1522"].WindowEnd.Equal(rolloutAt.Add(72*time.Hour)) {
		t.Fatalf("step 2 (observing): res=%+v err=%v rec=%+v", res, err, st.records["HOME-1522"])
	}

	// Step 3: before 1h settlement -> no decision.
	now = rolloutAt.Add(72*time.Hour + 30*time.Minute)
	st.settlements["HOME-1522"] = schedules.FixSettlementStatus{RevertScanDone: true}
	res, err = runner.Step(context.Background())
	if err != nil || res.Decided != 0 || res.Extended != 0 {
		t.Fatalf("step 3 (pre-settle): res=%+v err=%v", res, err)
	}

	// Step 4: after 1h settlement with unverified peer -> waits.
	now = rolloutAt.Add(73 * time.Hour)
	st.settlements["HOME-1522"] = schedules.FixSettlementStatus{RevertScanDone: true, UnverifiedPeers: 1}
	res, err = runner.Step(context.Background())
	if err != nil || res.Decided != 0 || res.Extended != 0 {
		t.Fatalf("step 4 (unverified peer): res=%+v err=%v", res, err)
	}

	// Step 5: settled with sample=6 -> extends window +24h to 96h!
	st.settlements["HOME-1522"] = schedules.FixSettlementStatus{RevertScanDone: true, UnverifiedPeers: 0}
	res, err = runner.Step(context.Background())
	if err != nil || res.Extended != 1 || !st.records["HOME-1522"].WindowEnd.Equal(rolloutAt.Add(96*time.Hour)) {
		t.Fatalf("step 5 (extend): res=%+v err=%v windowEnd=%v", res, err, st.records["HOME-1522"].WindowEnd)
	}

	// Step 6: 96h + 1h settlement with sample=14 and improved metric -> accepted (moved)!
	now = rolloutAt.Add(97 * time.Hour)
	st.measures["reviews_per_pr_mean@"+rolloutAt.Format(time.RFC3339)] = schedules.MetricMeasurement{Value: ptrF(1.8), Sample: 14}
	res, err = runner.Step(context.Background())
	if err != nil || res.Decided != 1 || st.records["HOME-1522"].Verdict != schedules.FixVerdictAccepted || st.records["HOME-1522"].Reason != schedules.FixReasonMoved {
		t.Fatalf("step 6 (decided): res=%+v err=%v rec=%+v", res, err, st.records["HOME-1522"])
	}

	// Step 7: decided -> posts deterministic comment once.
	res, err = runner.Step(context.Background())
	if err != nil || res.Commented != 1 || len(tracker.comments) != 1 ||
		!strings.Contains(tracker.comments[0], schedules.FixCommentMarker("HOME-1522")) ||
		!strings.Contains(tracker.comments[0], "Rollout: Argo CD deployment `1.2.3@rev-live` of PR #9100, not the merge.") {
		t.Fatalf("step 7 (comment): res=%+v err=%v comments=%v", res, err, tracker.comments)
	}
}
