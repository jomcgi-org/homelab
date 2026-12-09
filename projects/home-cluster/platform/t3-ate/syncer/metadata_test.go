package syncer

import (
	"context"
	"testing"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

func TestExtractSessionMetadata(t *testing.T) {
	tests := []struct {
		name      string
		actor     protocol.ActorSummary
		msgs      []protocol.HistoryMessage
		wantLabel string
		wantIssue string
		wantPR    int
		wantRepo  string
	}{
		{
			name: "fresh coder issue",
			actor: protocol.ActorSummary{
				ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab", Name: "session-01a25ad0-dc39"},
				AgentID:   "factory-r-homelab/homelab-codex",
			},
			msgs: []protocol.HistoryMessage{
				{Role: "user", Text: "## Run mode\n\nIssue HOME-1963 \"Investigate a factory delivery failure\"\nBody..."},
			},
			wantLabel: "HOME-1963 - Investigate a factory delivery failure",
			wantIssue: "HOME-1963",
		},
		{
			name: "recut coder with PR",
			actor: protocol.ActorSummary{
				ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab", Name: "session-01a25a68-5506"},
				AgentID:   "factory-r-homelab/homelab-codex",
			},
			msgs: []protocol.HistoryMessage{
				{Role: "user", Text: "Re-cut 1 for HOME-1954. Pull request #9785 (https://github.com/jomcgi-org/homelab/pull/9785) used all 6 review rounds."},
			},
			wantLabel: "HOME-1954 - PR #9785 (Re-cut 1)",
			wantIssue: "HOME-1954",
			wantPR:    9785,
			wantRepo:  "jomcgi-org/homelab",
		},
		{
			name: "rebase coder with PR",
			actor: protocol.ActorSummary{
				ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab", Name: "session-01a25ac4-a867"},
				AgentID:   "factory-r-homelab/homelab-codex",
			},
			msgs: []protocol.HistoryMessage{
				{Role: "user", Text: "Rebase round 2 for HOME-1782. Pull request #9683 (https://github.com/jomcgi-org/homelab/pull/9683) at f669761."},
			},
			wantLabel: "HOME-1782 - PR #9683 (Rebase 2)",
			wantIssue: "HOME-1782",
			wantPR:    9683,
			wantRepo:  "jomcgi-org/homelab",
		},
		{
			name: "goal check reviewer",
			actor: protocol.ActorSummary{
				ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab-review", Name: "session-01a25a48-5c1"},
				AgentID:   "factory-r-homelab-review/homelab-reviewer",
			},
			msgs: []protocol.HistoryMessage{
				{Role: "user", Text: "You check whether pull request #9789 in jomcgi-org/homelab, at head commit b2a0715, meets the goal of its issue HOME-1955."},
			},
			wantLabel: "HOME-1955 - PR #9789 (Goal check)",
			wantIssue: "HOME-1955",
			wantPR:    9789,
			wantRepo:  "jomcgi-org/homelab",
		},
		{
			name: "interdiff PR review",
			actor: protocol.ActorSummary{
				ActorInfo:   protocol.ActorInfo{Atespace: "factory-r-homelab-review", Name: "session-01a25af5-9d1"},
				AgentID:     "factory-r-homelab-review/homelab-reviewer-interdiff",
				SessionName: "factory-review/jomcgi-org/homelab/9798",
			},
			msgs: []protocol.HistoryMessage{
				{Role: "user", Text: "You are the factory's independent code reviewer. Review pull request #9798 in jomcgi-org/homelab at head commit c8429b0."},
			},
			wantLabel: "PR #9798 - Interdiff",
			wantPR:    9798,
			wantRepo:  "jomcgi-org/homelab",
		},
		{
			name: "planner triage",
			actor: protocol.ActorSummary{
				ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab-planner", Name: "session-01a24314-f7e6"},
				AgentID:   "factory-r-homelab-planner/homelab-planner",
			},
			msgs: []protocol.HistoryMessage{
				{Role: "user", Text: "Triage the HOME board. The connector appends the exact output format."},
			},
			wantLabel: "HOME board triage",
		},
		{
			name: "discord channel json",
			actor: protocol.ActorSummary{
				ActorInfo: protocol.ActorInfo{Atespace: "discord-1501965852042330302", Name: "session-01a25224-fa43"},
				AgentID:   "discord-1501965852042330302/homelab",
			},
			msgs: []protocol.HistoryMessage{
				{Role: "user", Text: `A Discord user tagged you. {"channel":"homelab","message":"what do you think of the spark?"}`},
			},
			wantLabel: "#homelab - what do you think of the spark?",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ExtractSessionMetadata(tc.actor, tc.msgs)
			if got.Label != tc.wantLabel {
				t.Errorf("Label = %q, want %q", got.Label, tc.wantLabel)
			}
			if got.IssueKey != tc.wantIssue {
				t.Errorf("IssueKey = %q, want %q", got.IssueKey, tc.wantIssue)
			}
			if got.PRNumber != tc.wantPR {
				t.Errorf("PRNumber = %d, want %d", got.PRNumber, tc.wantPR)
			}
			if got.PRRepo != tc.wantRepo {
				t.Errorf("PRRepo = %q, want %q", got.PRRepo, tc.wantRepo)
			}
		})
	}
}

func TestProjectRoutingAndResolveActorRef(t *testing.T) {
	routes := []ProjectRoute{
		{Pattern: "factory-r-homelab", ProjectID: "proj-coder"},
		{Pattern: "factory-r-homelab-review", ProjectID: "proj-reviewer"},
		{Pattern: "discord-*", ProjectID: "proj-discord"},
	}

	if got := ResolveProjectID(routes, "proj-ops", "factory-r-homelab", "factory-r-homelab/homelab-codex"); got != "proj-coder" {
		t.Fatalf("coder route = %q, want proj-coder", got)
	}
	if got := ResolveProjectID(routes, "proj-ops", "discord-1501965852042330302", "discord-1501965852042330302/homelab"); got != "proj-discord" {
		t.Fatalf("discord wildcard route = %q, want proj-discord", got)
	}
	if got := ResolveProjectID(routes, "proj-ops", "factory-fable", "factory-fable/fable"); got != "proj-ops" {
		t.Fatalf("fallback route = %q, want proj-ops", got)
	}

	providerThreadID := "provider-thread:provider:acpRegistry:provider-instance:acpRegistry_ate:native-thread:actor%3Afactory-r-homelab%2Fsession-01a25864-ca55"
	a, n, ok := ResolveImportedActorRef(ThreadShell{
		ID:                     "thread:project:proj-coder:17704f8d-3e74-4636-976a-5a83f5bb655e",
		ActiveProviderThreadID: &providerThreadID,
	}, "acpRegistry_ate")
	if !ok || a != "factory-r-homelab" || n != "session-01a25864-ca55" {
		t.Fatalf("ResolveImportedActorRef v0.1.15 UUID = (%q, %q, %v), want (factory-r-homelab, session-01a25864-ca55, true)", a, n, ok)
	}
}

type historyStubBridge struct {
	stubBridge
	history map[string][]protocol.HistoryMessage
}

func (b *historyStubBridge) GetHistory(_ context.Context, sessionID string) (*protocol.HistoryResponse, error) {
	return &protocol.HistoryResponse{
		SessionID: sessionID,
		Messages:  b.history[sessionID],
	}, nil
}

type fullStubManager struct {
	imports     []ImportSessionInput
	threads     []ThreadShell
	renames     map[string]string
	settled     map[string]bool
	models      map[string]string
	tags        map[string]string
	linkedPRs   map[string]int
	linkedIssue map[string]string
}

func (m *fullStubManager) ImportSession(_ context.Context, input ImportSessionInput) (*ImportSessionResult, error) {
	m.imports = append(m.imports, input)
	return &ImportSessionResult{ThreadID: "thread:project:" + input.ProjectID + ":uuid-" + input.SessionID, Imported: true}, nil
}

func (m *fullStubManager) ListProjectThreads(_ context.Context, projectID string) ([]ThreadShell, error) {
	return m.ListProjectsThreads(context.Background(), []string{projectID})
}

func (m *fullStubManager) ListProjectsThreads(_ context.Context, projectIDs []string) ([]ThreadShell, error) {
	want := make(map[string]struct{}, len(projectIDs))
	for _, p := range projectIDs {
		want[p] = struct{}{}
	}
	var out []ThreadShell
	for _, th := range m.threads {
		if _, ok := want[th.ProjectID]; ok {
			out = append(out, th)
		}
	}
	return out, nil
}

func (m *fullStubManager) RenameThread(_ context.Context, threadID, title string) error {
	if m.renames == nil {
		m.renames = map[string]string{}
	}
	m.renames[threadID] = title
	return nil
}

func (m *fullStubManager) SetThreadSettled(_ context.Context, threadID string, settled bool) error {
	if m.settled == nil {
		m.settled = map[string]bool{}
	}
	m.settled[threadID] = settled
	return nil
}

func (m *fullStubManager) SetThreadModel(_ context.Context, threadID, _, model string) error {
	if m.models == nil {
		m.models = map[string]string{}
	}
	m.models[threadID] = model
	return nil
}

func (m *fullStubManager) SetThreadTag(_ context.Context, threadID, tag string, _ bool) error {
	if m.tags == nil {
		m.tags = map[string]string{}
	}
	m.tags[threadID] = tag
	return nil
}

func (m *fullStubManager) LinkPullRequest(_ context.Context, threadID, _, _ string, number int, _ string) error {
	if m.linkedPRs == nil {
		m.linkedPRs = map[string]int{}
	}
	m.linkedPRs[threadID] = number
	return nil
}

func (m *fullStubManager) LinkIssue(_ context.Context, threadID, _, _, _, _, key, _, _, _ string) error {
	if m.linkedIssue == nil {
		m.linkedIssue = map[string]string{}
	}
	m.linkedIssue[threadID] = key
	return nil
}

func TestSyncOnceSmartTitlesRoutingAndEnrichment(t *testing.T) {
	existingProviderID := "provider-thread:provider:acpRegistry:provider-instance:acpRegistry_ate:native-thread:actor%3Afactory-r-homelab-review%2Fsession-old"
	bridge := &historyStubBridge{
		stubBridge: stubBridge{
			actors: []protocol.ActorSummary{
				{
					ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab", Name: "session-01a25ad0", State: "RUNNING"},
					AgentID:   "factory-r-homelab/homelab-codex",
					SessionID: "01a25ad0",
				},
				{
					ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab-review", Name: "session-old", State: "SUSPENDED"},
					AgentID:   "factory-r-homelab-review/homelab-reviewer",
					SessionID: "old",
				},
			},
		},
		history: map[string][]protocol.HistoryMessage{
			"01a25ad0": {{Role: "user", Text: `Issue HOME-1963 "Fix delivery probe" https://github.com/jomcgi-org/homelab/pull/9798`}},
			"old":      {{Role: "user", Text: `Review pull request #9798 in jomcgi-org/homelab at head abc123`}},
		},
	}

	mgr := &fullStubManager{
		threads: []ThreadShell{
			{
				ID:                     "thread:project:proj-review:uuid-old",
				ProjectID:              "proj-review",
				Title:                  "🟢 factory-r-homelab-review · session-old (RUNNING)",
				ActiveProviderThreadID: &existingProviderID,
			},
		},
	}

	s, err := New(Config{
		Bridge:    bridge,
		Importer:  mgr,
		ProjectID: "proj-ops",
		ProjectRoutes: []ProjectRoute{
			{Pattern: "factory-r-homelab", ProjectID: "proj-coder"},
			{Pattern: "factory-r-homelab-review", ProjectID: "proj-review"},
		},
		InstanceID:       "acpRegistry_ate",
		IncludeSuspended: 1,
		SyncTitles:       true,
		SyncSettled:      true,
		SmartTitles:      true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// Mark "old" as already imported so it goes through reconciliation.
	s.imported["actor:factory-r-homelab-review/session-old"] = struct{}{}

	stats, err := s.SyncOnce(context.Background())
	if err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}
	if stats.Imported != 1 || stats.Renamed != 1 || stats.Errors != 0 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if len(mgr.imports) != 1 {
		t.Fatalf("expected 1 import, got %d", len(mgr.imports))
	}
	imp := mgr.imports[0]
	if imp.ProjectID != "proj-coder" {
		t.Errorf("routed ProjectID = %q, want proj-coder", imp.ProjectID)
	}
	if imp.Title != "🟢 HOME-1963 - Fix delivery probe" {
		t.Errorf("smart Title = %q, want %q", imp.Title, "🟢 HOME-1963 - Fix delivery probe")
	}

	coderTID := "thread:project:proj-coder:uuid-actor:factory-r-homelab/session-01a25ad0"
	if mgr.models[coderTID] != "factory-r-homelab/homelab-codex" {
		t.Errorf("coder model = %q", mgr.models[coderTID])
	}
	if mgr.tags[coderTID] != "factory-r-homelab/homelab-codex" {
		t.Errorf("coder tag = %q", mgr.tags[coderTID])
	}
	if mgr.linkedPRs[coderTID] != 9798 {
		t.Errorf("coder PR = %d, want 9798", mgr.linkedPRs[coderTID])
	}
	if mgr.linkedIssue[coderTID] != "HOME-1963" {
		t.Errorf("coder issue = %q, want HOME-1963", mgr.linkedIssue[coderTID])
	}

	// Verify v0.1.15 UUID thread was renamed from legacy title to compact PR title and settled.
	if got := mgr.renames["thread:project:proj-review:uuid-old"]; got != "⏸ PR #9798 - Review" {
		t.Errorf("reconciled UUID thread title = %q, want %q", got, "⏸ PR #9798 - Review")
	}
	if !mgr.settled["thread:project:proj-review:uuid-old"] {
		t.Errorf("expected reconciled UUID thread to be settled")
	}
}
