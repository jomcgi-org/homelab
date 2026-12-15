package schedules_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
)

func TestClosingKeysAndSessionActivation(t *testing.T) {
	body := "Summary\n\n```md\nCloses HOME-999\nActivation: deploy manually\n```\n\nCloses HOME-10, HOME-11. Refs HOME-12.\nRefs: HOME-13\nActivation: none.\n"
	closes, related := schedules.ClosingKeys(body)
	if !slices.Equal(closes, []string{"HOME-10", "HOME-11"}) {
		t.Fatalf("closes = %v, want [HOME-10 HOME-11]", closes)
	}
	if !slices.Equal(related, []string{"HOME-12", "HOME-13"}) {
		t.Fatalf("related = %v, want [HOME-12 HOME-13]", related)
	}
	if schedules.SessionActivation(body) {
		t.Fatal("expected SessionActivation false for fenced line + Activation: none.")
	}
	if !schedules.SessionActivation("Activation: run migration after merge") {
		t.Fatal("expected SessionActivation true for non-none activation line")
	}
}

func TestIsHumanOwnedForSessionMerge(t *testing.T) {
	cfg := schedules.SessionMergeOwnershipConfig{
		Project:     "HOME",
		SessionUser: "joesessions",
		OwnerUser:   "joe",
		OwnerLogin:  "jomcgi",
	}

	// human / needs-human labels ALWAYS protect, even on Joe's own PR.
	if !schedules.IsHumanOwnedForSessionMerge(schedules.SessionMergeIssue{Labels: []string{"human"}, AssigneeUsername: "joe"}, cfg, "jomcgi") {
		t.Fatal("human label must always protect issue")
	}
	if !schedules.IsHumanOwnedForSessionMerge(schedules.SessionMergeIssue{Labels: []string{"needs-human"}}, cfg, "jomcgi") {
		t.Fatal("needs-human label must always protect issue")
	}
	// Assigned to Joe + PR authored by Joe => Joe's own instruction, NOT protected (HOME-1572-1).
	if schedules.IsHumanOwnedForSessionMerge(schedules.SessionMergeIssue{AssigneeUsername: "joe"}, cfg, "jomcgi") {
		t.Fatal("Joe's issue on Joe's PR must NOT be treated as human-owned")
	}
	// Assigned to Joe + PR authored by someone else => protected!
	if !schedules.IsHumanOwnedForSessionMerge(schedules.SessionMergeIssue{AssigneeUsername: "joe"}, cfg, "other-dev") {
		t.Fatal("Joe's issue on another author's PR must be protected")
	}
	// Assigned to joesessions => session work, NOT protected.
	if schedules.IsHumanOwnedForSessionMerge(schedules.SessionMergeIssue{AssigneeUsername: "joesessions"}, cfg, "other-dev") {
		t.Fatal("joesessions issue must not be treated as human-owned")
	}
	// Unassigned => NOT protected.
	if schedules.IsHumanOwnedForSessionMerge(schedules.SessionMergeIssue{}, cfg, "other-dev") {
		t.Fatal("unassigned issue must not be treated as human-owned")
	}
	// Assigned to another human => protected.
	if !schedules.IsHumanOwnedForSessionMerge(schedules.SessionMergeIssue{AssigneeUsername: "alice"}, cfg, "jomcgi") {
		t.Fatal("another person's issue must be protected")
	}
}

type fakeSessionStore struct {
	checkpoint time.Time
	scanned    map[int]bool
	factoryPRs map[int]bool
	records    map[string]*schedules.SessionMergeRecord
}

func (f *fakeSessionStore) GetCheckpoint(_ context.Context, _ string) (time.Time, error) {
	return f.checkpoint, nil
}

func (f *fakeSessionStore) AdvanceCheckpoint(_ context.Context, _ string, until time.Time) error {
	if until.After(f.checkpoint) {
		f.checkpoint = until
	}
	return nil
}

func (f *fakeSessionStore) IsPRScanned(_ context.Context, _ string, pr int) (bool, error) {
	return f.scanned[pr], nil
}

func (f *fakeSessionStore) IsFactoryOwnedPR(_ context.Context, _ string, pr int) (bool, error) {
	return f.factoryPRs[pr], nil
}

func (f *fakeSessionStore) GetRecord(_ context.Context, _ string, pr int, key string) (*schedules.SessionMergeRecord, error) {
	return f.records[key], nil
}

func (f *fakeSessionStore) MarkPRScanned(_ context.Context, _ string, pr int, _ string, _ time.Time) error {
	f.scanned[pr] = true
	return nil
}

func (f *fakeSessionStore) MarkMoveStarted(_ context.Context, _ string, pr int, key string, _ time.Time) error {
	rec := f.records[key]
	if rec == nil {
		rec = &schedules.SessionMergeRecord{PRNumber: pr, IssueKey: key}
		f.records[key] = rec
	}
	rec.MoveStarted = true
	return nil
}

func (f *fakeSessionStore) RecordFollowup(_ context.Context, _ string, pr int, key string, fid int64) error {
	rec := f.records[key]
	if rec == nil {
		rec = &schedules.SessionMergeRecord{PRNumber: pr, IssueKey: key}
		f.records[key] = rec
	}
	rec.FollowupID = fid
	return nil
}

func (f *fakeSessionStore) Settle(_ context.Context, _ string, pr int, key, outcome, reason string, _ time.Time) error {
	rec := f.records[key]
	if rec == nil {
		rec = &schedules.SessionMergeRecord{PRNumber: pr, IssueKey: key}
		f.records[key] = rec
	}
	rec.Outcome, rec.Reason = outcome, reason
	return nil
}

type fakeSessionGitHub struct {
	prs       []schedules.SessionMergePR
	lastSince time.Time
}

func (f *fakeSessionGitHub) ListMergedPRs(_ context.Context, _, _ string, since time.Time) ([]schedules.SessionMergePR, error) {
	f.lastSince = since
	return f.prs, nil
}

type fakeSessionTracker struct {
	issues    map[string]*schedules.SessionMergeIssue
	closedIDs []int64
	followups []int64
}

func (f *fakeSessionTracker) GetIssueByKey(_ context.Context, _, key string) (*schedules.SessionMergeIssue, error) {
	return f.issues[key], nil
}

func (f *fakeSessionTracker) CreateActivateFollowup(_ context.Context, _ string, parentID int64, _, _, _ string) (int64, error) {
	f.followups = append(f.followups, parentID)
	return parentID * 100, nil
}

func (f *fakeSessionTracker) CloseIssueDone(_ context.Context, issueID int64, _, _ string) error {
	f.closedIDs = append(f.closedIDs, issueID)
	return nil
}

func TestSessionMergeScannerEndToEnd(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	prevCheckpoint := now.Add(-1 * time.Hour)

	st := &fakeSessionStore{
		checkpoint: prevCheckpoint,
		scanned:    map[int]bool{},
		factoryPRs: map[int]bool{100: true},
		records: map[string]*schedules.SessionMergeRecord{
			// Already started Done move previously, now reopened -> must NOT close again!
			"HOME-5": {PRNumber: 103, IssueKey: "HOME-5", Outcome: schedules.SessionOutcomePending, MoveStarted: true},
		},
	}
	gh := &fakeSessionGitHub{
		prs: []schedules.SessionMergePR{
			// Factory-owned PR: skipped.
			{Number: 100, Title: "feat: factory", Body: "Closes HOME-1", MergeSHA: "sha100"},
			// Joe's PR closing his own issue + Refs-only issue + human-labeled issue.
			{Number: 101, AuthorLogin: "jomcgi", Title: "fix: session", Body: "Closes HOME-2, HOME-3.\nRefs HOME-4.", MergeSHA: "sha101"},
			// PR with pending activation step -> files Activate follow-up instead of Done.
			{Number: 102, AuthorLogin: "jomcgi", Title: "feat: rollout", Body: "Closes HOME-6\nActivation: enable feature flag", MergeSHA: "sha102"},
			// PR naming reopened HOME-5 (MoveStarted=true).
			{Number: 103, AuthorLogin: "jomcgi", Title: "fix: retry", Body: "Closes HOME-5", MergeSHA: "sha103"},
		},
	}
	tr := &fakeSessionTracker{
		issues: map[string]*schedules.SessionMergeIssue{
			"HOME-2": {ID: 2, Key: "HOME-2", Project: "HOME", State: "open", AssigneeUsername: "joe"},
			"HOME-3": {ID: 3, Key: "HOME-3", Project: "HOME", State: "open", Labels: []string{"human"}},
			"HOME-4": {ID: 4, Key: "HOME-4", Project: "HOME", State: "open"},
			"HOME-5": {ID: 5, Key: "HOME-5", Project: "HOME", State: "open"},
			"HOME-6": {ID: 6, Key: "HOME-6", Project: "HOME", State: "open"},
		},
	}

	scanner := &schedules.SessionMergeScanner{
		Store:   st,
		GitHub:  gh,
		Tracker: tr,
		Binding: "homelab",
		Repo:    "jomcgi-org/homelab",
		Ownership: schedules.SessionMergeOwnershipConfig{
			Project:     "HOME",
			SessionUser: "joesessions",
			OwnerUser:   "joe",
			OwnerLogin:  "jomcgi",
		},
		Now: func() time.Time { return now },
	}

	res, err := scanner.Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	// Verify 24h overlap window used to recover lost webhooks.
	if !gh.lastSince.Equal(prevCheckpoint.Add(-schedules.SessionMergeOverlapWindow)) {
		t.Fatalf("lastSince = %v, want %v", gh.lastSince, prevCheckpoint.Add(-schedules.SessionMergeOverlapWindow))
	}
	if !slices.Equal(tr.closedIDs, []int64{2}) {
		t.Fatalf("closedIDs = %v, want [2] (HOME-2 only)", tr.closedIDs)
	}
	if !slices.Equal(tr.followups, []int64{6}) {
		t.Fatalf("followups = %v, want [6] (HOME-6 only)", tr.followups)
	}
	if st.records["HOME-3"].Outcome != schedules.SessionOutcomeSkipped || st.records["HOME-3"].Reason != schedules.SkipHumanOwned {
		t.Fatalf("HOME-3 record = %+v, want skipped/human_owned", st.records["HOME-3"])
	}
	if st.records["HOME-5"].Outcome != schedules.SessionOutcomeError {
		t.Fatalf("HOME-5 record = %+v, want error (MoveStarted fence)", st.records["HOME-5"])
	}
	if res.FactorySkipped != 1 || res.IssuesClosed != 1 || res.FollowupsFiled != 1 || res.IssuesErrored != 1 {
		t.Fatalf("unexpected scan summary: %+v", res)
	}
}
