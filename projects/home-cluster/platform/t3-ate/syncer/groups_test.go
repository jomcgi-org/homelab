package syncer

import (
	"context"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/acp"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

func TestActorLabel(t *testing.T) {
	const coders, reviewers = "factory-r-homelab", "factory-r-homelab-review"
	const title = "\n\nTitle: Fix  the view\nRepository: r\n\nSee HOME-99."
	folder := func(id string) *ThreadGroup { return &ThreadGroup{ID: id, Name: "n"} }
	fo, ops := folder("fo-t3"), folder("factory-ops")
	for name, tc := range map[string]struct {
		space, turn, prompt string
		folder              *ThreadGroup
		want                string
	}{
		"factory": {protocol.FactoryOrchestratorSpace, "factory-HOME-01a2c0c5-t33", "# Factory Orchestrator", nil, "Factory Orchestrator"},
		"perf":    {protocol.OrchestratorSpace, "perf-HOME-01a2c6d4-t1", "# Perf Orchestrator", ops, "Perf Orchestrator"},

		"feature in its folder":     {protocol.OrchestratorSpace, "feature-HOME-HOME-7-01a2c28b-t5", "# Feature Orchestrator: HOME-7" + title, folder("feature-HOME-7"), "Orchestrator"},
		"feature in a named folder": {protocol.OrchestratorSpace, "feature-HOME-HOME-7-01a2c28b-t5", "# Feature Orchestrator: HOME-7" + title, fo, "Orchestrator · HOME-7"},
		"feature without a folder":  {protocol.OrchestratorSpace, "feature-HOME-HOME-7-01a2c28b-t5", "# Feature Orchestrator: HOME-7" + title, nil, "Orchestrator · HOME-7 - Fix the view"},

		"experiment in its folder":     {protocol.OrchestratorSpace, "exp-HOME-2828-381f48be24b2-orchestrator-t3.perf.exp.HOME-2828", "", folder("exp-HOME-2828"), "Experiment Orchestrator"},
		"experiment in a named folder": {protocol.OrchestratorSpace, "exp-HOME-2828-381f48be24b2-orchestrator-t3.perf.exp.HOME-2828", "", fo, "Experiment · HOME-2828"},
		"experiment, static folder":    {protocol.OrchestratorSpace, "exp-HOME-2828-381f48be24b2-orchestrator-t3.perf.exp.HOME-2828", "", ops, "Experiment Orchestrator · HOME-2828"},
		"explorer":                     {coders, "exp-HOME-2828-381f48be24b2-e1-t2.perf.exp.HOME-2828.explorer.e1", "# Experiment HOME-2828, explorer e1", folder("exp-HOME-2828"), "Explorer e1"},
		"explorer without an envelope": {coders, "exp-HOME-2828-381f48be24b2-e12-t2", "", fo, "Explorer e12"},
		"explorer by its envelope":     {coders, "t.perf.exp.HOME-2828.explorer.e2", "", fo, "Explorer e2"},
		"explorer without a folder":    {coders, "exp-HOME-2828-381f48be24b2-e1-t2", "", nil, "Explorer e1 · HOME-2828"},

		"coder":                {coders, "wi-HOME-HOME-12-01a2c28b-t1.feature.HOME-7.wi.HOME-12", "# Work Item Assignment: HOME-12" + title, folder("feature-HOME-7"), "Coder · HOME-12 - Fix the view"},
		"coder without title":  {coders, "wi-HOME-HOME-12-01a2c28b-t1", "# Work Item Assignment: HOME-12\n\nRepository: r\n\nSee HOME-99", nil, "Coder · HOME-12"},
		"coder without prompt": {coders, "wi-HOME-HOME-12-01a2c28b-t1", "", fo, "Coder · HOME-12"},
		"coder, other prompt":  {coders, "wi-HOME-HOME-12-01a2c28b-t2", "Finding in HOME-99", fo, "Coder · HOME-12"},
		"coder without a turn": {coders, "", "# Work Item Assignment: HOME-12" + title, nil, "Coder · HOME-12 - Fix the view"},
		"coder of version 1":   {coders, "", `Issue HOME-12 "Add a rule"`, nil, "HOME-12 - Add a rule"},

		"pre-push review":                 {reviewers, "prepush-HOME-HOME-12-01a2c28b-t1-r1.feature.HOME-7.wi.HOME-12", "# Code Review Assignment\n\nHOME-99", fo, "Reviewer · HOME-12"},
		"pull request review":             {reviewers, "pr-review-jomcgi-org-homelab-11258-1a8e7b2e-r5", "# Code Review Assignment\n\nhttps://github.com/jomcgi-org/homelab/pull/1", nil, "Reviewer · PR #11258"},
		"pull request review, old turn":   {reviewers, "pr-review-jomcgi-org-homelab-11258-r5", "", fo, "Reviewer · PR #11258"},
		"pull request review, digit run":  {reviewers, "pr-review-jomcgi-org-homelab-11258-12345678-r5.wi.HOME-1", "", fo, "Reviewer · PR #11258"},
		"pull request review, digit repo": {reviewers, "pr-review-o-repo-12-11258-r5", "", fo, "Reviewer · PR #11258"},
		"another actor of a named folder": {"factory-ops", "x", "Triage the HOME board", fo, "HOME board triage"},
	} {
		t.Run(name, func(t *testing.T) {
			a := protocol.ActorSummary{ActorInfo: protocol.ActorInfo{Atespace: tc.space, Name: "turn-1-g1"}, TurnID: tc.turn}
			meta := ExtractSessionMetadata(a, []protocol.HistoryMessage{{Role: "user", Text: tc.prompt}})
			if got := actorLabel(a, tc.folder, meta); got != tc.want {
				t.Errorf("label = %q, want %q", got, tc.want)
			}
		})
	}
	long := SessionMetadata{role: roleCoder, IssueKey: "HOME-1", Label: "HOME-1 - " + strings.Repeat("界", 60)}
	if r := []rune(actorLabel(protocol.ActorSummary{}, nil, long)); len(r) != 72 || r[71] != '…' {
		t.Errorf("long label = %q", string(r))
	}
}

func TestParkedIcon(t *testing.T) {
	for _, tc := range []struct{ space, state, icon, parsed string }{
		{protocol.FactoryOrchestratorSpace, "SUSPENDED", "💤", stateOrchestratorParked},
		{protocol.OrchestratorSpace, "SUSPENDED", "💤", stateOrchestratorParked},
		{protocol.OrchestratorSpace, "RUNNING", "🟢", "RUNNING"},
		{protocol.OrchestratorSpace, "CRASHED", "🔴", "CRASHED"},
		{protocol.OrchestratorSpace, acp.ActorStateDeleted, "⚫", acp.ActorStateDeleted},
		{"factory-r-homelab", "SUSPENDED", "⏸", "SUSPENDED"},
	} {
		a := actorRow(tc.space, "turn-1-g1", tc.state)
		title := FormatCompactActorTitle(threadState(a, tc.state), "Orchestrator · HOME-7")
		if title != tc.icon+" Orchestrator · HOME-7" {
			t.Errorf("%s %s: title %q, want the icon %s", tc.space, tc.state, title, tc.icon)
		}
		if label, state, legacy, ok := ParseManagedCompactTitle(title, tc.space); label != "Orchestrator · HOME-7" || state != tc.parsed || legacy || !ok {
			t.Errorf("ParseManagedCompactTitle(%q) = %q, %q, %v, %v", title, label, state, legacy, ok)
		}
	}
}

func TestActorGroup(t *testing.T) {
	ops := &ThreadGroup{ID: "ops", Name: "Ops"}
	info := func(feature, title, key, group string) protocol.ActorSummary {
		return protocol.ActorSummary{ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab", FeatureKey: feature, FeatureTitle: title, GroupKey: key, GroupTitle: group}}
	}
	root := info("HOME-7", "Seven", "fo-t3", "T3 view")
	root.Atespace = protocol.FactoryOrchestratorSpace
	for name, tc := range map[string]struct {
		actor protocol.ActorSummary
		want  ThreadGroup
	}{
		"named":                    {info("HOME-7", "Seven", "fo-t3", "T3 view"), ThreadGroup{ID: "fo-t3", Name: "T3 view"}},
		"named, long title":        {info("", "", "fo-t3", strings.Repeat("界", 100)), ThreadGroup{ID: "fo-t3", Name: strings.Repeat("界", 80)}},
		"feature":                  {info("HOME-7", "Seven", "feature-HOME-7", "Seven"), ThreadGroup{ID: "feature-HOME-7", Name: "HOME-7 · Seven"}},
		"feature of an old bridge": {info("HOME-7", "Seven", "", ""), ThreadGroup{ID: "feature-HOME-7", Name: "HOME-7 · Seven"}},
		"feature, title of prompt": {info("HOME-8", "", "feature-HOME-8", ""), ThreadGroup{ID: "feature-HOME-8", Name: "HOME-8 · Eight"}},
		"feature without a title":  {info("HOME-9", "", "feature-HOME-9", ""), ThreadGroup{ID: "feature-HOME-9", Name: "HOME-9"}},
		"named beats the prompt":   {info("HOME-8", "", "fo-t3", "T3 view"), ThreadGroup{ID: "fo-t3", Name: "T3 view"}},
		"experiment":               {info("", "", "exp-HOME-1", "Perf · HOME-1"), ThreadGroup{ID: "exp-HOME-1", Name: "Perf · HOME-1"}},
		"invalid key":              {info("", "", "a/b", "T"), *ops},
		"invalid key of a feature": {info("HOME-7", "Seven", "a/b", "T"), ThreadGroup{ID: "feature-HOME-7", Name: "HOME-7 · Seven"}},
		"none":                     {info("", "", "", ""), *ops},
		"factory orchestrator":     {root, ThreadGroup{}},
	} {
		s := &Syncer{cfg: Config{DefaultGroup: ops}, featureTitles: map[string]string{"HOME-8": "Eight"}}
		got := s.actorGroup(tc.actor)
		if got == nil {
			got = &ThreadGroup{}
		}
		if *got != tc.want {
			t.Errorf("%s: group %+v, want %+v", name, *got, tc.want)
		}
	}
	s := &Syncer{cfg: Config{DefaultGroup: ops, DisableFeatureGrouping: true}}
	if got := s.actorGroup(info("HOME-7", "Seven", "fo-t3", "T3 view")); *got != *ops {
		t.Errorf("without feature grouping: %+v", got)
	}
}

func TestOutageKeepsTheFolder(t *testing.T) {
	named, feature, exp, ops := &ThreadGroup{ID: "fo-t3", Name: "T3"}, &ThreadGroup{ID: "feature-HOME-7", Name: "HOME-7 · Seven"},
		&ThreadGroup{ID: "exp-HOME-1", Name: "Perf · HOME-1"}, &ThreadGroup{ID: "ops", Name: "Ops"}
	for _, tc := range []struct {
		name                    string
		current, desired        *ThreadGroup
		featureKnown, groupKnow bool
		want                    bool
	}{
		{"named to feature, no names", named, feature, true, false, false},
		{"named to feature", named, feature, true, true, true},
		{"named to static, no mesh", named, ops, false, false, false},
		{"named to nothing", named, nil, true, true, true},
		{"feature to static, no mesh", feature, ops, false, false, false},
		{"feature to static", feature, ops, true, false, true},
		{"experiment to static, no mesh", exp, ops, false, false, false},
		{"feature to named", feature, named, false, false, true},
		{"static to experiment", ops, exp, false, false, true},
		{"no folder to static", nil, ops, false, false, true},
		{"folder of the user, no route", &ThreadGroup{ID: "mine", Name: "Mine"}, nil, true, true, false},
		{"same", named, &ThreadGroup{ID: "fo-t3", Name: "T3"}, true, true, false},
		{"named to other named during mesh outage", named, &ThreadGroup{ID: "fo-other", Name: "Other"}, false, true, false},
		{"named to other named during group outage", named, &ThreadGroup{ID: "fo-other", Name: "Other"}, true, false, false},
		{"named to other named when healthy", named, &ThreadGroup{ID: "fo-other", Name: "Other"}, true, true, true},
	} {
		a := protocol.ActorSummary{ActorInfo: protocol.ActorInfo{
			Atespace: "factory-r-homelab", FeatureKnown: tc.featureKnown, GroupKnown: tc.groupKnow, GroupTitle: "T",
		}}
		if got := (&Syncer{}).changeGroup(a, tc.current, tc.desired); got != tc.want {
			t.Errorf("%s: change = %v, want %v", tc.name, got, tc.want)
		}
	}
	// A bare key gets the title that the prompt gives. No other title changes.
	s := &Syncer{featureTitles: map[string]string{"HOME-7": "Seven"}}
	a := protocol.ActorSummary{ActorInfo: protocol.ActorInfo{FeatureKey: "HOME-7", GroupKey: "feature-HOME-7"}}
	for current, want := range map[string]bool{"HOME-7": true, "HOME-7 · Old": false, "HOME-7 · Seven": false} {
		if got := s.changeGroup(a, &ThreadGroup{ID: "feature-HOME-7", Name: current}, s.actorGroup(a)); got != want {
			t.Errorf("change of the title %q = %v, want %v", current, got, want)
		}
	}
}

type promptBridge struct {
	stubBridge
	prompts map[string]string // by actor
}

func (b *promptBridge) GetActorHistory(_ context.Context, _, name string) (*protocol.HistoryResponse, error) {
	return &protocol.HistoryResponse{Messages: []protocol.HistoryMessage{{Role: "user", Text: b.prompts[name]}}}, nil
}

// One feature moves from its own folder to the folder that the factory
// orchestrator names, and stays there after its turns and during an outage.
func TestNamedFolderOfAFeature(t *testing.T) {
	const coders = "factory-r-homelab"
	mgr := &groupingManager{fakeThreadManager: newFakeThreadManager("project", "ate")}
	orchestrator := actorRow(protocol.OrchestratorSpace, "turn-o", "RUNNING")
	orchestrator.TurnID = "feature-HOME-HOME-7-01a2c28b-t5"
	coder := actorRow(coders, "turn-c", "RUNNING")
	coder.TurnID = "wi-HOME-HOME-12-01a2c28b-t1.feature.HOME-7.wi.HOME-12"
	bridge := &promptBridge{prompts: map[string]string{
		"turn-o": "# Feature Orchestrator: HOME-7\n\nTitle: Seven\n",
		"turn-c": "# Work Item Assignment: HOME-12\n\nTitle: Add a rule\n",
	}}
	s := newTestSyncer(t, bridge, mgr, func(c *Config) {
		c.SmartTitles, c.DefaultGroup = true, &ThreadGroup{ID: "ops", Name: "Ops"}
	})
	pass := func(step string, group ThreadGroup, orchestratorTitle, coderTitle string) {
		t.Helper()
		bridge.actors = []protocol.ActorSummary{coder, orchestrator}
		for range 2 { // the title of the folder can come from the prompt of the other actor
			if stats := syncOnce(t, s); stats.Errors != 0 {
				t.Fatalf("%s: stats %+v", step, stats)
			}
		}
		for ref, want := range map[string]string{protocol.OrchestratorSpace + "/turn-o": orchestratorTitle, coders + "/turn-c": coderTitle} {
			space, name, _ := strings.Cut(ref, "/")
			th := mgr.threads[fakeImportedThreadID("ate", acp.FormatActorSessionID(space, name))]
			if th == nil || th.Group == nil || *th.Group != group || th.Title != want {
				t.Fatalf("%s: %s = %+v (folder %+v), want %q in %+v", step, ref, th, th.Group, want, group)
			}
		}
	}
	set := func(change func(*protocol.ActorSummary)) { change(&orchestrator); change(&coder) }

	set(func(a *protocol.ActorSummary) {
		a.FeatureKey, a.GroupKey, a.FeatureKnown, a.GroupKnown = "HOME-7", "feature-HOME-7", true, true
	})
	pass("feature", ThreadGroup{ID: "feature-HOME-7", Name: "HOME-7 · Seven"}, "🟢 Orchestrator", "🟢 Coder · HOME-12 - Add a rule")

	named := ThreadGroup{ID: "fo-t3", Name: "T3 view"}
	set(func(a *protocol.ActorSummary) { a.GroupKey, a.GroupTitle = named.ID, named.Name })
	pass("named", named, "🟢 Orchestrator · HOME-7", "🟢 Coder · HOME-12 - Add a rule")

	// The list of the bridge names active turns only.
	set(func(a *protocol.ActorSummary) {
		a.State, a.TurnID, a.FeatureKey, a.GroupKey, a.GroupTitle = "SUSPENDED", "", "", "", ""
	})
	pass("ended turn", named, "💤 Orchestrator · HOME-7", "⏸ Coder · HOME-12 - Add a rule")
	// Outage of factory groups keeps the thread in its named folder.
	set(func(a *protocol.ActorSummary) { a.FeatureKey, a.GroupKey, a.GroupKnown = "HOME-7", "feature-HOME-7", false })
	pass("ended turn during group outage", named, "💤 Orchestrator · HOME-7", "⏸ Coder · HOME-12 - Add a rule")

	// Authoritative removal of the named group moves the thread back to its feature folder.
	set(func(a *protocol.ActorSummary) { a.FeatureKey, a.GroupKey, a.GroupKnown = "HOME-7", "feature-HOME-7", true })
	pass("removed named group", ThreadGroup{ID: "feature-HOME-7", Name: "HOME-7 · Seven"}, "💤 Orchestrator", "⏸ Coder · HOME-12 - Add a rule")

	// Re-apply named group, then verify a new daemon survives an outage.
	set(func(a *protocol.ActorSummary) { a.GroupKey, a.GroupTitle = named.ID, named.Name })
	pass("re-named", named, "💤 Orchestrator · HOME-7", "⏸ Coder · HOME-12 - Add a rule")
	s = newTestSyncer(t, bridge, mgr, func(c *Config) { c.SmartTitles = true })
	orchestrator.TurnID, coder.TurnID = "feature-HOME-HOME-7-01a2c28b-t6", "wi-HOME-HOME-12-01a2c28b-t2.feature.HOME-7.wi.HOME-12"
	set(func(a *protocol.ActorSummary) { a.State, a.GroupKnown = "RUNNING", false })
	pass("outage", named, "🟢 Orchestrator · HOME-7", "🟢 Coder · HOME-12 - Add a rule")
}

func TestStandbyIconOnlyManagedForOrchestrators(t *testing.T) {
	if _, _, _, ok := ParseManagedCompactTitle("💤 my manual coder title", "factory-r-homelab"); ok {
		t.Fatal("ordinary coder title starting with 💤 must be preserved as manual rename")
	}
	if label, state, _, ok := ParseManagedCompactTitle("💤 Factory Orchestrator", protocol.FactoryOrchestratorSpace); !ok || state != stateOrchestratorParked || label != "Factory Orchestrator" {
		t.Fatalf("orchestrator standby title = %q, %q, ok=%v", label, state, ok)
	}
}

func TestExperimentFolder(t *testing.T) {
	mgr := &groupingManager{fakeThreadManager: newFakeThreadManager("project", "ate")}
	orchestrator := actorRow(protocol.OrchestratorSpace, "turn-o", "RUNNING")
	orchestrator.TurnID = "exp-HOME-2828-381f48be24b2-orchestrator-t3.perf.exp.HOME-2828"
	explorer := actorRow("factory-r-homelab", "turn-e", "RUNNING")
	explorer.TurnID = "exp-HOME-2828-381f48be24b2-e1-t2.perf.exp.HOME-2828.explorer.e1"
	bridge := &promptBridge{prompts: map[string]string{"turn-o": "# Experiment orchestrator: HOME-2828", "turn-e": "# Experiment HOME-2828, explorer e1"}}
	bridge.actors = []protocol.ActorSummary{orchestrator, explorer}
	for i := range bridge.actors {
		bridge.actors[i].GroupKey, bridge.actors[i].GroupTitle = "exp-HOME-2828", "Perf · HOME-2828"
	}
	syncOnce(t, newTestSyncer(t, bridge, mgr, func(c *Config) { c.SmartTitles = true }))
	got := map[string]ThreadGroup{}
	for _, th := range mgr.threads {
		if th.Group != nil {
			got[th.Title] = *th.Group
		}
	}
	want := ThreadGroup{ID: "exp-HOME-2828", Name: "Perf · HOME-2828"}
	if len(got) != 2 || got["🟢 Experiment Orchestrator"] != want || got["🟢 Explorer e1"] != want {
		t.Errorf("threads %+v, want both in %+v", got, want)
	}
}
