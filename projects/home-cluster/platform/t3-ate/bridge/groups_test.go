package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

func TestValidGroupKey(t *testing.T) {
	for key, want := range map[string]bool{
		"feature-HOME-2511": true, "fo-t3_view": true, strings.Repeat("a", 64): true,
		"": false, "a b": false, "a/b": false, "a\n": false, "é": false, strings.Repeat("a", 65): false,
	} {
		if got := protocol.ValidGroupKey(key); got != want {
			t.Errorf("ValidGroupKey(%q) = %v, want %v", key, got, want)
		}
	}
}

type jsonValue string

func (v jsonValue) HasValue() bool  { return true }
func (v jsonValue) Get(p any) error { return json.Unmarshal([]byte(v), p) }

type queryTemporal struct {
	client.Client
	answer string
	hang   bool
	asked  string
}

func (q *queryTemporal) QueryWorkflow(ctx context.Context, id, run, query string, _ ...any) (converter.EncodedValue, error) {
	q.asked = id + " " + run + " " + query
	if q.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return jsonValue(q.answer), nil
}

func TestFactoryGroupsQuery(t *testing.T) {
	q := &queryTemporal{answer: `{"revision":3,"groups":[
		{"issue_key":"HOME-1","group_key":"t3","group_title":" T3 \n view "},
		{"issue_key":"HOME-2","group_key":"t3","group_title":"Another title"},
		{"issue_key":"OTHER-3","group_key":"t3","group_title":"T3"},
		{"issue_key":"HOME-4","group_key":"a/b","group_title":"T3"},
		{"issue_key":"HOME-5","group_key":"t3","group_title":" "}]}`}
	c := &SDKTemporalClient{namespace: "factory", sdk: q}
	got, err := c.FactoryGroups(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if q.asked != "factory-orchestrator/homelab  factory-orchestrator-status" {
		t.Errorf("asked %q", q.asked)
	}
	if len(got) != 2 || got["HOME-1"].GroupTitle != "T3 view" || got["HOME-2"].GroupTitle != "T3 view" || got["HOME-2"].GroupKey != "t3" {
		t.Errorf("groups = %+v, want HOME-1 and HOME-2 with one title", got)
	}

	// An older orchestrator has no names, which is an answer.
	q.answer = `{"revision":3}`
	if got, err := c.FactoryGroups(t.Context()); err != nil || got == nil || len(got) != 0 {
		t.Errorf("answer of an older orchestrator = %v, %v", got, err)
	}
	q.answer = `[`
	if _, err := c.FactoryGroups(t.Context()); !errors.Is(err, ErrUnavailable) {
		t.Errorf("damaged answer: %v", err)
	}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		q.hang = true
		if _, err := c.FactoryGroups(t.Context()); err == nil || time.Since(start) != 750*time.Millisecond {
			t.Errorf("a query without an answer gave %v after %v", err, time.Since(start))
		}
	})
}

func TestFactoryGroupsAreCached(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ft := &fakeTemporal{groupsErr: errors.New("no worker")}
		s := &Service{temporal: ft}
		read := func(wantKnown bool, wantTitle string, wantReads int) {
			t.Helper()
			named, known := s.factoryGroups(t.Context())
			if known != wantKnown || named["HOME-1"].GroupTitle != wantTitle || ft.groupReads != wantReads {
				t.Errorf("known %v, title %q, %d reads; want %v, %q, %d", known, named["HOME-1"].GroupTitle, ft.groupReads, wantKnown, wantTitle, wantReads)
			}
		}
		read(false, "", 1)
		read(false, "", 1) // a failed query waits too
		ft.groups, ft.groupsErr = map[string]protocol.WorkGroup{"HOME-1": {GroupTitle: "One"}}, nil
		time.Sleep(factoryGroupsTTL)
		read(true, "One", 2)
		time.Sleep(factoryGroupsTTL - 1)
		read(true, "One", 2)
		ft.groups, ft.groupsErr = nil, errors.New("no worker")
		time.Sleep(1)
		read(true, "One", 3) // an outage keeps the last answer
		ft.groups, ft.groupsErr = map[string]protocol.WorkGroup{}, nil
		time.Sleep(factoryGroupsTTL)
		read(true, "", 4)
	})
	if _, known := (&Service{}).factoryGroups(t.Context()); known {
		t.Error("names are known without Temporal")
	}
}

func TestActorGroups(t *testing.T) {
	const coders, reviewers = "factory-r-homelab", "factory-r-homelab-review"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"result":{"structuredContent":{"peers":[
			{"actor_id":"feature","zone":"orchestrator","topics":[{"kind":"feature","key":"HOME-7","title":"Seven"}]},
			{"actor_id":"pr","zone":"reviewer","topics":[{"kind":"pr","key":"11294"},{"kind":"task","key":"HOME-12"}]},
			{"actor_id":"exp-topic","zone":"coder","topics":[{"kind":"exp","key":"HOME-2828"}]},
			{"actor_id":"perf","zone":"orchestrator","topics":[{"kind":"exp","key":"HOME-2828"}]},
			{"actor_id":"root","zone":"factory_orchestrator","topics":[{"kind":"task","key":"HOME-12"}]}]}}}`))
	}))
	defer server.Close()
	token := t.TempDir() + "/token"
	if err := os.WriteFile(token, []byte("operator"), 0o600); err != nil {
		t.Fatal(err)
	}
	mesh, err := NewMeshClient(server.URL, token, "")
	if err != nil {
		t.Fatal(err)
	}
	const (
		seven    = "feature-HOME-7 | Seven"
		perf2828 = "exp-HOME-2828 | Perf · HOME-2828"
		t3       = "fo-t3 | T3 view"
	)
	name := func(issues ...string) map[string]protocol.WorkGroup {
		out := map[string]protocol.WorkGroup{}
		for _, issue := range issues {
			out[issue] = protocol.WorkGroup{IssueKey: issue, GroupKey: "t3", GroupTitle: "T3 view"}
		}
		return out
	}
	named := name("HOME-12", "HOME-7", "HOME-2828")
	rows := []struct {
		space, uid, workflow, turn string
		plain, item, all           string // without a name, with a name for HOME-12, with a name for each issue
	}{
		{protocol.OrchestratorSpace, "feature", "feature/homelab/HOME/HOME-7", "feature-HOME-HOME-7-01a2c28b-t5", seven, seven, t3},
		{coders, "coder", "wi/homelab/HOME/HOME-12", "wi-HOME-HOME-12-01a2c28b-t1.feature.HOME-7.wi.HOME-12", seven, t3, t3},
		{reviewers, "prepush", "", "prepush-HOME-HOME-12-01a2c28b-t1-r1.feature.HOME-7.wi.HOME-12", seven, t3, t3},
		{coders, "alone", "wi/homelab/HOME/HOME-12", "wi-HOME-HOME-12-01a2c28b-t1.wi.HOME-12", " | ", t3, t3},
		{reviewers, "pr", "", "pr-review-jomcgi-org-homelab-11294-1a8e7b2e-r5", " | ", t3, t3},
		{protocol.OrchestratorSpace, "exp", "exp/homelab/orchestrator", "exp-HOME-2828-381f48be24b2-orchestrator-t3.perf.exp.HOME-2828", perf2828, perf2828, t3},
		{coders, "explorer", "exp/homelab/explorer/e1", "exp-HOME-2828-381f48be24b2-e1-t2.perf.exp.HOME-2828.explorer.e1", perf2828, perf2828, t3},
		{coders, "exp-topic", "", "", perf2828, perf2828, t3},
		{protocol.OrchestratorSpace, "perf", "perf-orchestrator/homelab/HOME", "perf-HOME-01a2c6d4-t1", " | ", " | ", " | "},
		{protocol.FactoryOrchestratorSpace, "root", "factory-orchestrator/homelab", "factory-HOME-01a2c0c5-t33", " | ", " | ", " | "},
	}
	for _, tc := range []struct {
		name string
		ft   *fakeTemporal
		want func(i int) string
	}{
		{"no names", &fakeTemporal{groupsErr: errors.New("no worker")}, func(i int) string { return rows[i].plain }},
		{"one name", &fakeTemporal{groups: name("HOME-12")}, func(i int) string { return rows[i].item }},
		{"one name for three issues", &fakeTemporal{groups: named}, func(i int) string { return rows[i].all }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var actors []protocol.ActorSummary
			for _, r := range rows {
				actors = append(actors, protocol.ActorSummary{
					ActorInfo:  protocol.ActorInfo{Atespace: r.space, Name: "turn-" + r.uid, UID: r.uid},
					WorkflowID: r.workflow, TurnID: r.turn,
				})
			}
			(&Service{Mesh: mesh, temporal: tc.ft}).enrichActors(t.Context(), actors)
			for i, a := range actors {
				if got := a.GroupKey + " | " + a.GroupTitle; got != tc.want(i) {
					t.Errorf("%s: group %q, want %q", a.UID, got, tc.want(i))
				}
				peer := a.UID != "coder" && a.UID != "prepush" && a.UID != "alone" && a.UID != "exp" && a.UID != "explorer"
				if want := peer && tc.ft.groupsErr == nil; a.GroupKnown != want {
					t.Errorf("%s: GroupKnown = %v, want %v", a.UID, a.GroupKnown, want)
				}
			}
			if tc.ft.groupReads != 1 {
				t.Errorf("%d queries, want one for the list", tc.ft.groupReads)
			}
		})
	}
	ft := &fakeTemporal{}
	(&Service{temporal: ft}).enrichActors(t.Context(), []protocol.ActorSummary{{ActorInfo: protocol.ActorInfo{Atespace: "discord-1", Name: "session-1"}}})
	if ft.groupReads != 0 {
		t.Error("a list without factory actors asked the factory orchestrator")
	}
}

func TestGetActorDetailEnrichesGroupFields(t *testing.T) {
	const space = protocol.OrchestratorSpace
	turn := &TurnStatus{}
	turn.Grant.TurnID, turn.Grant.WorkflowID, turn.Grant.State = "feature-HOME-HOME-7-01a2c28b-t5", "feature/homelab/HOME/HOME-7", "active"
	svc := turnService(t, &fakeArtifacts{turns: map[string]*TurnStatus{space + "/turn-1-g1": turn}}, &fakeAte{
		actors: map[string][]protocol.ActorInfo{space: {{Atespace: space, Name: "turn-1-g1", UID: "u1", State: "SUSPENDED"}}},
	})
	svc.cfg.MonitorAtespaces = append(svc.cfg.MonitorAtespaces, space)
	if err := svc.cfg.Normalize(); err != nil {
		t.Fatal(err)
	}
	svc.temporal = &fakeTemporal{groups: map[string]protocol.WorkGroup{
		"HOME-7": {IssueKey: "HOME-7", GroupKey: "t3", GroupTitle: "T3 view"},
	}}
	detail, err := svc.GetActorDetail(t.Context(), space, "turn-1-g1")
	if err != nil {
		t.Fatal(err)
	}
	if detail.GroupKey != "fo-t3" || detail.GroupTitle != "T3 view" || detail.FeatureKey != "HOME-7" {
		t.Fatalf("detail = %+v, want fo-t3 / T3 view / HOME-7", detail.ActorSummary)
	}
}
