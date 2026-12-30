package syncer

import (
	"context"
	"net/url"
	"strings"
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
	for id, want := range map[string]string{
		providerThreadID: "actor:factory-r-homelab/session-01a25864-ca55",
		// T3 0.1.15 imports the session of a deleted thread again.
		"provider-thread:reimport:thread%3Aproject%3A1:" + url.QueryEscape(providerThreadID): "actor:factory-r-homelab/session-01a25864-ca55",
		"provider-thread:reimport:thread%3Aproject%3A1":                                      "",
		"provider-thread:reimport:thread%3Aproject%3A1:%zz":                                  "",
	} {
		session, ok := importedSessionID(ThreadShell{
			ID:                     "thread:project:proj-coder:17704f8d-3e74-4636-976a-5a83f5bb655e",
			ActiveProviderThreadID: &id,
		}, "acpRegistry_ate")
		if session != want || ok != (want != "") {
			t.Errorf("importedSessionID of %s = (%q, %v), want %q", id, session, ok, want)
		}
	}
	for _, id := range []string{"thread:project:proj-coder:17704f8d", fakeImportedThreadID("other", "actor:a/b"), fakeImportedThreadID("acpRegistry_ate", "")} {
		if session, ok := importedSessionID(ThreadShell{ID: id}, "acpRegistry_ate"); ok {
			t.Errorf("%s: got the session %q of a thread that is not ours", id, session)
		}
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
	groups      map[string]ThreadGroup
	linkedPRs   map[string]int
	linkedIssue map[string]string
	refreshAdds int
}

func (m *fullStubManager) ImportSession(_ context.Context, input ImportSessionInput) (*ImportSessionResult, error) {
	m.imports = append(m.imports, input)
	if input.Refresh {
		return &ImportSessionResult{
			ThreadID:      "thread:project:" + input.ProjectID + ":uuid-" + input.SessionID,
			Imported:      false,
			AppendedCount: m.refreshAdds,
		}, nil
	}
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

func (m *fullStubManager) SetThreadGroup(_ context.Context, threadID string, group *ThreadGroup) error {
	if m.groups == nil {
		m.groups = map[string]ThreadGroup{}
	}
	if group != nil {
		m.groups[threadID] = *group
	} else {
		delete(m.groups, threadID)
	}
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
				HistoryOrigin:          "v1_import",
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

func TestGroupRoutingAndLiveHistorySync(t *testing.T) {
	coderRoute, err := ParseGroupRoute("factory-r-homelab=factory-coder:🤖 Coder")
	if err != nil {
		t.Fatalf("ParseGroupRoute coder: %v", err)
	}
	reviewRoute, err := ParseGroupRoute("factory-r-homelab-review=factory-reviewer:🔍 Reviewer")
	if err != nil {
		t.Fatalf("ParseGroupRoute reviewer: %v", err)
	}
	defaultGrp, err := ParseThreadGroup("factory-ops:🛡️ Ops")
	if err != nil {
		t.Fatalf("ParseThreadGroup default: %v", err)
	}

	if got := ResolveGroup([]GroupRoute{coderRoute, reviewRoute}, &defaultGrp, "factory-fable", "factory-fable/fable"); got == nil || got.ID != "factory-ops" {
		t.Fatalf("default group = %+v, want factory-ops", got)
	}

	liveProviderID := "provider-thread:provider:acpRegistry:provider-instance:acpRegistry_ate:native-thread:actor%3Afactory-r-homelab%2Fsession-live"
	runProviderID := "provider-thread:provider:acpRegistry:provider-instance:acpRegistry_ate:native-thread:actor%3Afactory-r-homelab%2Fsession-with-run"
	runID := "run:1"
	bridge := &historyStubBridge{
		stubBridge: stubBridge{
			actors: []protocol.ActorSummary{
				{
					ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab", Name: "session-live", State: "RUNNING"},
					AgentID:   "factory-r-homelab/homelab-codex",
					SessionID: "live",
				},
				{
					ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab", Name: "session-with-run", State: "RUNNING"},
					AgentID:   "factory-r-homelab/homelab-codex",
					SessionID: "with-run",
				},
				{
					ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab-review", Name: "session-rev1", State: "SUSPENDED"},
					AgentID:   "factory-r-homelab-review/homelab-reviewer",
					SessionID: "rev1",
				},
			},
		},
		history: map[string][]protocol.HistoryMessage{
			"live":     {{Role: "user", Text: `Issue HOME-2001 "Stream messages"`}},
			"with-run": {{Role: "user", Text: `Issue HOME-2002 "Local run"`}},
			"rev1":     {{Role: "user", Text: `Review pull request #9801 in jomcgi-org/homelab`}},
		},
	}

	mgr := &fullStubManager{
		refreshAdds: 2,
		threads: []ThreadShell{
			{
				ID:                     "thread:project:proj-factory:uuid-live",
				ProjectID:              "proj-factory",
				Title:                  "🟢 HOME-2001 - Stream messages",
				ActiveProviderThreadID: &liveProviderID,
				HistoryOrigin:          "v1_import",
			},
			{
				ID:                     "thread:project:proj-factory:uuid-with-run",
				ProjectID:              "proj-factory",
				Title:                  "🟢 HOME-2002 - Local run",
				ActiveProviderThreadID: &runProviderID,
				LatestRunID:            &runID,
			},
		},
	}

	s, err := New(Config{
		Bridge:           bridge,
		Importer:         mgr,
		ProjectID:        "proj-factory",
		GroupRoutes:      []GroupRoute{coderRoute, reviewRoute},
		DefaultGroup:     &defaultGrp,
		InstanceID:       "acpRegistry_ate",
		IncludeSuspended: 1,
		SyncTitles:       true,
		SyncSettled:      true,
		SmartTitles:      true,
		LiveHistorySync:  true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Pass 1: rev1 imported into factory-reviewer group, live gets group + initial refresh, with-run never refreshed.
	stats1, err := s.SyncOnce(context.Background())
	if err != nil {
		t.Fatalf("SyncOnce 1: %v", err)
	}
	if stats1.Imported != 1 || stats1.Refreshed != 1 || stats1.MessagesAppended != 2 || stats1.Errors != 0 {
		t.Fatalf("stats1 = %+v", stats1)
	}
	if got := mgr.groups["thread:project:proj-factory:uuid-live"]; got.ID != "factory-coder" {
		t.Errorf("live group = %+v, want factory-coder", got)
	}
	if got := mgr.groups["thread:project:proj-factory:uuid-actor:factory-r-homelab-review/session-rev1"]; got.ID != "factory-reviewer" {
		t.Errorf("rev1 group = %+v, want factory-reviewer", got)
	}

	// Pass 2: no new messages -> zero refresh calls!
	stats2, err := s.SyncOnce(context.Background())
	if err != nil {
		t.Fatalf("SyncOnce 2: %v", err)
	}
	if stats2.Refreshed != 0 || stats2.MessagesAppended != 0 {
		t.Fatalf("expected 0 refreshes when message count unchanged, got %+v", stats2)
	}

	// Pass 3: new message arrives -> refreshes live thread once.
	bridge.history["live"] = append(bridge.history["live"], protocol.HistoryMessage{Role: "assistant", Text: "Done!"})
	stats3, err := s.SyncOnce(context.Background())
	if err != nil {
		t.Fatalf("SyncOnce 3: %v", err)
	}
	if stats3.Refreshed != 1 || stats3.MessagesAppended != 2 {
		t.Fatalf("expected 1 refresh after message growth, got %+v", stats3)
	}

	// Ensure with-run thread was never sent a refresh call.
	for _, imp := range mgr.imports {
		if imp.Refresh && imp.SessionID == "actor:factory-r-homelab/session-with-run" {
			t.Fatalf("run-bearing thread must never be refreshed")
		}
	}
}

func TestFeatureGroupReconciliation(t *testing.T) {
	provider := "provider-thread:provider:acpRegistry:provider-instance:acpRegistry_ate:native-thread:actor%3Afactory-r-homelab%2Fturn-1"
	bridge := &stubBridge{actors: []protocol.ActorSummary{{ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab", Name: "turn-1", State: "RUNNING"}}}}
	mgr := &fullStubManager{threads: []ThreadShell{{ID: "thread", ProjectID: "factory", ActiveProviderThreadID: &provider}}}
	s, err := New(Config{Bridge: bridge, Importer: mgr, ProjectID: "factory", InstanceID: "acpRegistry_ate", DefaultGroup: &ThreadGroup{ID: "ops", Name: "Ops"}})
	if err != nil {
		t.Fatal(err)
	}
	actor := &bridge.actors[0]
	for _, key := range []string{"bad/key", "HOME-1", "HOME-2", "HOME-1", ""} {
		actor.FeatureKey = key
		actor.FeatureTitle = strings.Repeat("界", 100)
		if _, err := s.SyncOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		got := mgr.groups["thread"]
		switch key {
		case "bad/key":
			if got.ID != "ops" {
				t.Fatalf("fallback = %+v", got)
			}
		case "":
			if got.ID != "feature-HOME-1" {
				t.Fatalf("lost group on outage: %+v", got)
			}
		default:
			if got.ID != "feature-"+key || len([]rune(got.Name)) != 80 {
				t.Fatalf("group = %+v", got)
			}
		}
		mgr.threads[0].Group = &got
	}
	actor.FeatureKnown = true
	if _, err := s.SyncOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if mgr.groups["thread"].ID != "ops" {
		t.Error("confirmed topic removal did not restore static route")
	}
	actor.Role = "factory_orchestrator"
	actor.FeatureKey = "HOME-1"
	if _, err := s.SyncOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, ok := mgr.groups["thread"]; ok {
		t.Error("factory orchestrator still grouped")
	}
}

func TestOrchestratorMetadata(t *testing.T) {
	const links = "\n\n- HOME-129 (High): a task\n- https://github.com/jomcgi-org/homelab/pull/9798\n"
	actor := func(space, turn, feature string) protocol.ActorSummary {
		return protocol.ActorSummary{ActorInfo: protocol.ActorInfo{Atespace: space, Name: "turn-0123456789abcdef-g1", FeatureKey: feature}, TurnID: turn}
	}
	feature := actor(protocol.OrchestratorSpace, "feature-HOME-HOME-2511-01a2c28b-t5", "HOME-2511")
	titled := feature
	titled.FeatureTitle = "Fix the T3 view"
	byRole := actor("elsewhere", "", "")
	byRole.Role = "factory_orchestrator"
	for name, tc := range map[string]struct {
		actor               protocol.ActorSummary
		prompt              string
		label, issue, title string
	}{
		"factory":                {actor(protocol.FactoryOrchestratorSpace, "", ""), "# Factory Orchestrator" + links, "Factory Orchestrator", "", ""},
		"factory by prompt":      {actor("space", "", ""), "\n# Factory Orchestrator" + links, "Factory Orchestrator", "", ""},
		"factory without prompt": {actor(protocol.FactoryOrchestratorSpace, "", ""), "", "Factory Orchestrator", "", ""},
		"factory, other prompt":  {actor(protocol.FactoryOrchestratorSpace, "", ""), "Look at HOME-129", "Factory Orchestrator", "", ""},
		"factory by role":        {byRole, "", "Factory Orchestrator", "", ""},
		"perf":                   {actor(protocol.OrchestratorSpace, "", ""), "# Perf Orchestrator" + links, "Perf Orchestrator", "", ""},
		"perf without prompt":    {actor(protocol.OrchestratorSpace, "perf-HOME-01a2c6d4-t1", ""), "", "Perf Orchestrator", "", ""},
		"feature": {
			feature, "# Feature Orchestrator: HOME-2511\n\nTitle: Fix  the T3 view\nRepository: r" + links,
			"Orchestrator · HOME-2511 - Fix the T3 view", "HOME-2511", "Fix the T3 view",
		},
		"feature without title": {
			actor("space", "", ""), "# Feature Orchestrator: HOME-2511\n\nRepository: r" + links,
			"Feature Orchestrator · HOME-2511", "HOME-2511", "",
		},
		"feature with an empty title": {
			feature, "# Feature Orchestrator: HOME-2511\n\nTitle: \nRepository: r" + links,
			"Feature Orchestrator · HOME-2511", "HOME-2511", "",
		},
		"feature without prompt":    {feature, "", "Feature Orchestrator · HOME-2511", "HOME-2511", ""},
		"feature title of the mesh": {titled, "", "Orchestrator · HOME-2511 - Fix the T3 view", "HOME-2511", "Fix the T3 view"},
		"experiment prompt": {
			actor(protocol.OrchestratorSpace, "", ""), "# Experiment orchestrator: HOME-2828\n\n## Task (coordinate)" + links,
			"Experiment Orchestrator · HOME-2828", "HOME-2828", "",
		},
		"experiment without prompt": {
			protocol.ActorSummary{
				ActorInfo: protocol.ActorInfo{Atespace: protocol.OrchestratorSpace, Name: "turn-1"},
				TurnID:    "exp-HOME-2828-381f48be24b2-t1",
			},
			"", "Experiment Orchestrator · HOME-2828", "HOME-2828", "",
		},
		"a coder of the feature": {
			actor("factory-r-homelab", "", "HOME-2511"), `Issue HOME-12 "Add a rule"`, "HOME-12 - Add a rule", "HOME-12", "Add a rule",
		},
	} {
		t.Run(name, func(t *testing.T) {
			msgs := []protocol.HistoryMessage{{Role: "user", Text: tc.prompt}, {Role: "agent", Text: "See HOME-1."}}
			got := ExtractSessionMetadata(tc.actor, msgs)
			if got.Label != tc.label || got.IssueKey != tc.issue || got.IssueTitle != tc.title || got.PRNumber != 0 {
				t.Errorf("got %+v, want label %q, issue %q, title %q and no PR", got, tc.label, tc.issue, tc.title)
			}
		})
	}
	long := ExtractSessionMetadata(feature, []protocol.HistoryMessage{{Role: "user", Text: "# Feature Orchestrator: HOME-2511\n\nTitle: " + strings.Repeat("界", 200)}})
	if r := []rune(long.Label); len(r) != 72 || r[71] != '…' {
		t.Errorf("long label = %q", long.Label)
	}
	paren := FormatCompactActorTitle("RUNNING", "Orchestrator · HOME-2511 - Fix the view (phase 2)")
	if label, state, legacy, ok := ParseManagedCompactTitle(paren, protocol.OrchestratorSpace); !ok || legacy || state != "RUNNING" || label != "Orchestrator · HOME-2511 - Fix the view (phase 2)" {
		t.Errorf("ParseManagedCompactTitle(%q) = %q, %q, legacy=%v, ok=%v", paren, label, state, legacy, ok)
	}
}

// During a mesh outage the turn names the feature, but not its title.
func TestFeatureFolderKeepsItsTitle(t *testing.T) {
	s := &Syncer{}
	actor := protocol.ActorSummary{ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab", FeatureKey: "HOME-7"}}
	for current, want := range map[ThreadGroup]bool{
		{ID: "feature-HOME-7", Name: "HOME-7 · Seven"}: false,
		{ID: "feature-HOME-8", Name: "HOME-8 · Eight"}: true,
		{ID: "ops", Name: "Ops"}:                       true,
	} {
		if got := s.changeGroup(actor, &current, s.actorGroup(actor)); got != want {
			t.Errorf("change of %+v = %v, want %v", current, got, want)
		}
	}
}
