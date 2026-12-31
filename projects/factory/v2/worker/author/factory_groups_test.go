package author_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author/featuretest"
)

func groupIntent(key, group, title string) string {
	return `{"kind": "set_group", "issue_key": "` + key + `", "group_key": "` + group + `", "group_title": "` + title + `"}`
}

func startWithGroup(kind, group string) string {
	return `{"kind": "` + kind + `", "issue_key": "HOME-7", "areas": ["projects/x"], "reason": "r"` + group + `}`
}

func TestReadGroupIntents(t *testing.T) {
	p := newPortfolio(t)
	const fields = `, "group_key": "review-gate", "group_title": " Done-when review gate "`
	res, err := p.ReadFactoryIntents(t.Context(), p.commitFactory(
		startWithGroup("start_feature", fields)+","+
			strings.Replace(startWithGroup("start_work_item", fields), "HOME-7", "HOME-8", 1)+","+
			// A name goes with another intent for the same issue.
			groupIntent("HOME-9", "x", strings.Repeat("é", 60))+","+cancelIntent("HOME-9", "abort_turn", "r")+","+
			strings.Replace(groupIntent("HOME-10", strings.Repeat("a", 48), "A"), `"kind"`, `"reason": "clearer", "kind"`, 1)))
	if err != nil || len(res.Intents) != 5 {
		t.Fatalf("intents = %+v, %v", res, err)
	}
	for i := range 2 {
		if got := res.Intents[i]; got.GroupKey != "review-gate" || got.GroupTitle != "Done-when review gate" {
			t.Errorf("start %d = %+v", i, got)
		}
	}
	if got := res.Intents[2]; got.Kind != author.IntentSetGroup || got.IssueKey != "HOME-9" || got.GroupKey != "x" || got.GroupTitle != strings.Repeat("é", 60) {
		t.Errorf("set_group = %+v", got)
	}

	for name, intents := range map[string]string{
		"no title":            startWithGroup("start_feature", `, "group_key": "x"`),
		"no key":              startWithGroup("start_work_item", `, "group_title": "X"`),
		"start, bad key":      startWithGroup("start_feature", `, "group_key": "a b", "group_title": "X"`),
		"empty group":         groupIntent("HOME-7", "", ""),
		"issue":               groupIntent("INTSEC-7", "x", "X"),
		"key starts with -":   groupIntent("HOME-7", "-x", "X"),
		"key with a path":     groupIntent("HOME-7", "a/b", "X"),
		"key of 49":           groupIntent("HOME-7", strings.Repeat("a", 49), "X"),
		"title of 61":         groupIntent("HOME-7", "x", strings.Repeat("a", 61)),
		"blank title":         groupIntent("HOME-7", "x", "  "),
		"two lines":           groupIntent("HOME-7", "x", `a\nb`),
		"a control character": groupIntent("HOME-7", "x", `a\u0007b`),
		"a line separator":    groupIntent("HOME-7", "x", `a b`),
		"a direction mark":    groupIntent("HOME-7", "x", `a‮b`),
		"two names":           groupIntent("HOME-7", "x", "X") + "," + groupIntent("HOME-7", "y", "Y"),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := p.ReadFactoryIntents(t.Context(), p.commitFactory(intents))
			refused(t, err, author.RefusedTurn)
		})
	}
}

type readExperiments struct {
	*fakeExperiments
	err error
}

func (r *readExperiments) LatestExperiment(context.Context, string) (*author.ExperimentRun, error) {
	return r.latest, r.err
}

func TestPortfolioShowsTheGroups(t *testing.T) {
	p := newPortfolio(t)
	p.waitingFeature(0)
	experiments := &readExperiments{fakeExperiments: &fakeExperiments{}}
	p.Experiments = experiments
	experiments.latest = &author.ExperimentRun{Open: true, IssueKey: "HOME-300"}
	in := author.PortfolioInput{TurnID: "turn", Binding: "homelab", Project: "HOME", Repository: "o/r", BaseRef: "main", Groups: []author.WorkGroup{
		{IssueKey: "HOME-200", GroupKey: "gate", GroupTitle: "The @gate"},
		{IssueKey: "HOME-999", GroupKey: "old", GroupTitle: "Closed work"},
	}}
	res, err := p.StagePortfolio(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if res.State.Experiment != "HOME-300" {
		t.Fatalf("state = %+v", res.State)
	}
	prompt := string(p.artifacts.Inputs["turn/prompt.md"])
	for _, want := range []string{
		"  - group: gate\n> The ＠gate\n", "## Open Experiment\n\n- HOME-300\n  - group: none\n", `"kind": "set_group"`, "group_title",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the instructions do not have %q", want)
		}
	}
	if strings.Contains(prompt, "Closed work") {
		t.Error("the instructions have the group of a closed run")
	}

	// A failed read keeps the last answer, and a closed run is no open experiment.
	in.Experiment = "HOME-300"
	experiments.err = errors.New("down")
	if got := p.inspect(in).Experiment; got != "HOME-300" {
		t.Errorf("experiment after a failed read = %q", got)
	}
	experiments.err, experiments.latest = nil, &author.ExperimentRun{IssueKey: "HOME-300"}
	if got := p.inspect(in).Experiment; got != "" {
		t.Errorf("closed experiment = %q", got)
	}
}

func TestGroupsInTheFingerprint(t *testing.T) {
	p := newPortfolio(t)
	run := p.waitingFeature(0)
	other := p.tracker.Add(featuretest.Issue{Title: "Other", Column: featuretest.Doing})
	p.features.running[other.Key()] = true
	digest := func(groups ...author.WorkGroup) string {
		return p.inspect(author.PortfolioInput{Groups: groups}).Fingerprint
	}
	a := author.WorkGroup{IssueKey: run.IssueKey, GroupKey: "a", GroupTitle: "A"}
	b := author.WorkGroup{IssueKey: other.Key(), GroupKey: "a", GroupTitle: "A"}
	none := digest()
	if none == digest(a) || digest(a, b) != digest(b, a) {
		t.Error("the digest must follow the names, and not their order")
	}
	if none != digest(author.WorkGroup{IssueKey: "HOME-999", GroupKey: "a", GroupTitle: "A"}) {
		t.Error("the name of a closed run changed the digest")
	}
}

func TestReadFactoryIntentsPayloadStaysUnderLimit(t *testing.T) {
	p := newPortfolio(t)
	var parts []string
	for i := range 10 {
		parts = append(parts, fmt.Sprintf(
			`{"kind":"set_group","issue_key":"HOME-%d","group_key":%q,"group_title":%q,"reason":%q}`,
			200+i, strings.Repeat("g", 48), strings.Repeat("<", 60), strings.Repeat("<", 200),
		))
	}
	got, err := p.ReadFactoryIntents(t.Context(), p.commitFactory(strings.Join(parts, ",")))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > 12<<10 {
		t.Fatalf("serialized ReadFactoryIntentsResult = %d bytes, want <= 12288", len(raw))
	}
}
