package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	meshv1 "github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"
	"google.golang.org/grpc"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/intsec"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

type fakeWorkflowStarter struct {
	signaled      []string
	signals       []any
	started       []string
	already       map[string]bool
	lastIn        any
	lastStartOpts client.StartWorkflowOptions
	runningCount  int64
	failedCounts  map[string]int64
	countErr      error
}

func (f *fakeWorkflowStarter) CountWorkflow(_ context.Context, req *workflowservice.CountWorkflowExecutionsRequest) (*workflowservice.CountWorkflowExecutionsResponse, error) {
	if f.countErr != nil {
		return nil, f.countErr
	}
	if req.Query == `WorkflowType = 'WorkItemWorkflow' AND ExecutionStatus = 'Running'` {
		return &workflowservice.CountWorkflowExecutionsResponse{Count: f.runningCount}, nil
	}
	return &workflowservice.CountWorkflowExecutionsResponse{Count: f.failedCounts[req.Query]}, nil
}

func (f *fakeWorkflowStarter) SignalWithStartWorkflow(_ context.Context, workflowID, _ string, signal any, _ client.StartWorkflowOptions, _ any, _ ...any) (client.WorkflowRun, error) {
	f.signaled = append(f.signaled, workflowID)
	f.signals = append(f.signals, signal)
	return nil, nil
}

func (f *fakeWorkflowStarter) ExecuteWorkflow(_ context.Context, opts client.StartWorkflowOptions, _ any, args ...any) (client.WorkflowRun, error) {
	f.lastStartOpts = opts
	if f.already[opts.ID] {
		return nil, serviceerror.NewWorkflowExecutionAlreadyStarted("already started", "", "")
	}
	f.started = append(f.started, opts.ID)
	if len(args) > 0 {
		f.lastIn = args[0]
	}
	return nil, nil
}

func TestFilterAuthorRunnerSweepAtespacesExcludesBosunViewerSpaces(t *testing.T) {
	got := filterAuthorRunnerSweepAtespaces([]string{
		"pilot-systrap",
		"factory-r-homelab-planner",
		"factory-r-homelab-orchestrator",
		"factory-r-homelab-factory-orchestrator",
		"factory-r-homelab-evaluator",
		"factory-r-homelab-replay-evaluator",
		"factory-discord-agent",
		"factory-discord-operator",
		"discord-1501965852042330302",
		"discord-explorer",
		"discord-unsafe",
		"t3-operator",
		"factory-intsec",
	})
	want := []string{"pilot-systrap", "factory-r-homelab-planner", "factory-r-homelab-orchestrator", "factory-r-homelab-factory-orchestrator", "factory-r-homelab-evaluator", "factory-r-homelab-replay-evaluator", "t3-operator"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestHTTPActiveGrantLister(t *testing.T) {
	tokFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokFile, []byte("test-bearer-tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/v1/grants" || r.URL.Query().Get("atespace") != "factory-r-homelab" {
			t.Errorf("unexpected path/query: %s", r.URL.String())
		}
		if r.Header.Get("Authorization") != "Bearer test-bearer-tok" {
			t.Errorf("unexpected auth header: %q", r.Header.Get("Authorization"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"grants": []schedules.ActiveGrant{{
				TurnID:    "t-1",
				Atespace:  "factory-r-homelab",
				ActorName: "a-1",
				ActorUID:  "uid-1",
				State:     "active",
			}},
		})
	}))
	defer srv.Close()

	lister := &httpActiveGrantLister{BaseURL: srv.URL, TokenFile: tokFile}
	grants, err := lister.ListActiveGrants(context.Background(), "factory-r-homelab")
	if err != nil {
		t.Fatalf("ListActiveGrants: %v", err)
	}
	if len(grants) != 1 || grants[0].TurnID != "t-1" || grants[0].ActorUID != "uid-1" {
		t.Fatalf("unexpected grants: %+v", grants)
	}
}

func TestLiveGitHubReconcilerSignalsOpenPRs(t *testing.T) {
	const (
		repo      = "/repos/jomcgi-org/homelab"
		queue     = repo + "/git/matching-refs/heads/gh-readonly-queue/"
		base      = "1111111111111111111111111111111111111111"
		unchecked = "2222222222222222222222222222222222222222"
		checked   = "3333333333333333333333333333333333333333"
		changed   = `"updated_at":"2026-12-15T22:31:05Z"`
	)
	answers := map[string]string{
		repo + "/pulls?state=open&per_page=100": `[{"number":10301,` + changed + `,"head":{"sha":"abcdef1234567890"}},
			{"number":10302,` + changed + `,"head":{"sha":"b"}},{"number":10303,` + changed + `,"head":{"sha":"c"}}]`,
		queue: `[{"ref":"refs/heads/gh-readonly-queue/main/pr-10302-` + base + `","object":{"sha":"` + unchecked + `"}},
			{"ref":"refs/heads/gh-readonly-queue/main/pr-10303-` + unchecked + `","object":{"sha":"` + checked + `"}}]`,
		repo + "/commits/" + unchecked + "/check-runs?check_name=factory+review": `{"total_count":0,"check_runs":[]}`,
		repo + "/commits/" + checked + "/check-runs?check_name=factory+review":   `{"total_count":1,"check_runs":[{"id":1}]}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer, ok := answers[r.URL.RequestURI()]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()

	// The pass sends the time of the last change of each PR, and names the commit
	// of a merge group that has no review check.
	reconcile := func(group string) error {
		t.Helper()
		wf := &fakeWorkflowStarter{}
		rec := &liveGitHubReconciler{GitHub: &liveGitHubREST{BaseURL: srv.URL}, Temporal: wf}
		res, err := rec.ReconcileGitHub(context.Background(), "2026-12-15T22:40Z", "")
		if res.ItemsProcessed != 3 || res.ItemsCreated != 3 {
			t.Errorf("unexpected result: %+v", res)
		}
		got := map[string]workflows.PRHeadSignal{}
		for i, id := range wf.signaled {
			got[id] = wf.signals[i].(workflows.PRHeadSignal)
		}
		for id, want := range map[string]string{
			"pr-review/jomcgi-org/homelab/10301": "",
			"pr-review/jomcgi-org/homelab/10302": group,
			"pr-review/jomcgi-org/homelab/10303": "",
		} {
			sig := got[id]
			if sig.Action != "reconcile" || sig.MergeGroupHead != want || !sig.UpdatedAt.Equal(time.Date(2026, 12, 15, 22, 31, 5, 0, time.UTC)) {
				t.Errorf("%s got %+v, want the merge group %q and the time of the last change", id, sig, want)
			}
		}
		return err
	}
	if err := reconcile(unchecked); err != nil {
		t.Errorf("ReconcileGitHub: %v", err)
	}

	delete(answers, queue)
	if reconcile("") == nil {
		t.Error("the pass hides that it cannot read the merge queue")
	}
}

func TestLiveItsaplanReconcilerDispatchesEligibleIssueWithR6Templates(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "apiKey")
	if err := os.WriteFile(keyFile, []byte("k-coord\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	trackerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "k-coord" {
			http.Error(w, `{"error":"Authentication required"}`, http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected Authorization header on itsaplan request: %q", r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/projects/HOME":
			_, _ = w.Write([]byte(`{"columns":[{"id":1,"name":"Backlog"},{"id":2,"name":"Ready"},{"id":3,"name":"Done"}],"labels":[{"id":101,"name":"human"},{"id":102,"name":"security"}]}`))
		case "/projects/HOME/issues":
			_, _ = w.Write([]byte(`[
				{"id":10,"identifier":"HOME-10","title":"Human owned","columnId":2,"delegateUserId":"coder","labelIds":[101]},
				{"id":11,"identifier":"HOME-11","title":"Security embargo","columnId":2,"delegateUserId":"coder","labelIds":[102]},
				{"id":12,"identifier":"HOME-12","title":"Backlog only","columnId":1,"delegateUserId":"coder","labelIds":[]},
				{"id":13,"identifier":"HOME-13","title":"Already running","columnId":2,"delegateUserId":"coder","labelIds":[]},
				{"id":16,"identifier":"HOME-16","title":"Archived task","columnId":2,"delegateUserId":"coder","archived":true,"labelIds":[]},
				{"id":14,"identifier":"HOME-14","title":"Ready task","columnId":2,"delegateUserId":"coder","labelIds":[]},
				{"id":15,"identifier":"HOME-15","title":"Second ready task","columnId":2,"delegateUserId":"coder","labelIds":[]}
			]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer trackerSrv.Close()

	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/jomcgi-org/homelab/git/ref/heads/main" {
			_, _ = w.Write([]byte(`{"object":{"sha":"deadbeef1234"}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer ghSrv.Close()

	wf := &fakeWorkflowStarter{already: map[string]bool{"wi/homelab/HOME/HOME-13": true}}
	rec := &liveItsaplanReconciler{
		Tracker:    &liveItsaplanREST{BaseURL: trackerSrv.URL, APIKeyFile: keyFile},
		GitHub:     &liveGitHubREST{BaseURL: ghSrv.URL},
		Temporal:   wf,
		MaxPerTick: 1,
	}
	res, err := rec.ReconcileItsaplan(context.Background(), "2026-12-15T22:40Z", "")
	if err != nil {
		t.Fatalf("ReconcileItsaplan: %v", err)
	}
	if res.ItemsProcessed != 7 || res.ItemsCreated != 1 {
		t.Fatalf("unexpected reconcile result: %+v", res)
	}
	if len(wf.started) != 1 || wf.started[0] != "wi/homelab/HOME/HOME-14" {
		t.Fatalf("started = %v, want [wi/homelab/HOME/HOME-14]", wf.started)
	}
	wi, ok := wf.lastIn.(workflows.WorkItemInput)
	if !ok {
		t.Fatalf("lastIn = %T, want WorkItemInput", wf.lastIn)
	}
	if wi.AuthorTemplate != "coder-v2-r13" || wi.AuthorModel != "gpt-6.3-astra" || wi.ReviewerTemplate != "reviewer-v2-systrap-claude-r4" || wi.BaseSHA != "deadbeef1234" {
		t.Fatalf("unexpected WorkItemInput templates/base: %+v", wi)
	}
	if !wf.lastStartOpts.WorkflowExecutionErrorWhenAlreadyStarted {
		t.Fatal("expected WorkflowExecutionErrorWhenAlreadyStarted=true so already-completed workflows do not starve dispatch")
	}
}

func TestLiveItsaplanReconcilerPaginatesByReadyColumnFiltersCodingAgentAndCapsConcurrency(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "apiKey")
	if err := os.WriteFile(keyFile, []byte("k-coord\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var seenQueries []string
	trackerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/projects/HOME":
			_, _ = w.Write([]byte(`{
				"columns":[{"id":1,"name":"Backlog"},{"id":2,"name":"Todo"},{"id":3,"name":"In Progress"},{"id":4,"name":"Done"}],
				"labels":[{"id":101,"name":"human"}],
				"assignees":[
					{"userId":"agent-task","username":"task-agent","kind":"agent"},
					{"userId":"agent-intsec","username":"homelab-intsec-fix","kind":"agent"}
				]
			}`))
		case "/projects/HOME/issues":
			seenQueries = append(seenQueries, r.URL.RawQuery)
			switch r.URL.Query().Get("columnId") {
			case "2":
				_, _ = w.Write([]byte(`[
					{"id":20,"identifier":"HOME-20","title":"Intsec delegated","columnId":2,"delegateUserId":"agent-intsec","labelIds":[]},
					{"id":21,"identifier":"HOME-21","title":"Todo task","columnId":2,"delegateUserId":"agent-task","labelIds":[]}
				]`))
			case "3":
				_, _ = w.Write([]byte(`[
					{"id":22,"identifier":"HOME-22","title":"In progress task","columnId":3,"delegateUserId":"agent-task","labelIds":[]}
				]`))
			default:
				t.Errorf("unexpected unfiltered /issues query: %q", r.URL.RawQuery)
				_, _ = w.Write([]byte(`[]`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer trackerSrv.Close()

	wf := &fakeWorkflowStarter{}
	rec := &liveItsaplanReconciler{
		Tracker:       &liveItsaplanREST{BaseURL: trackerSrv.URL, APIKeyFile: keyFile},
		Temporal:      wf,
		MaxPerTick:    1,
		MaxConcurrent: 2,
	}
	res, err := rec.ReconcileItsaplan(context.Background(), "2026-12-18T21:30Z", "")
	if err != nil {
		t.Fatalf("ReconcileItsaplan: %v", err)
	}
	if len(seenQueries) != 1 || seenQueries[0] != "columnId=2&limit=500" {
		t.Fatalf("queries = %v, want [columnId=2&limit=500] (In Progress excluded from auto-dispatch)", seenQueries)
	}
	if len(wf.started) != 1 || wf.started[0] != "wi/homelab/HOME/HOME-21" {
		t.Fatalf("started = %v, want [wi/homelab/HOME/HOME-21] (Todo prioritized & non-coding agent skipped)", wf.started)
	}
	if res.ItemsCreated != 1 || res.ItemsProcessed != 2 {
		t.Fatalf("unexpected result: %+v", res)
	}

	// When MaxConcurrent running WorkItemWorkflows are already active, dispatch pauses cleanly.
	wf2 := &fakeWorkflowStarter{runningCount: 2}
	rec.Temporal = wf2
	res2, err := rec.ReconcileItsaplan(context.Background(), "2026-12-18T21:40Z", "")
	if err != nil {
		t.Fatalf("ReconcileItsaplan at max concurrency: %v", err)
	}
	if len(wf2.started) != 0 || res2.Status != "skipped:max_concurrent_2" {
		t.Fatalf("at max concurrency = (%+v, started=%v), want skipped:max_concurrent_2", res2, wf2.started)
	}
}

func TestLiveItsaplanReconcilerSkipsHumanAssignedDeferredAndPrioritizesHigh(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "apiKey")
	if err := os.WriteFile(keyFile, []byte("k-coord\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	trackerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/projects/HOME":
			_, _ = w.Write([]byte(`{
				"columns":[{"id":2,"name":"Todo"}],
				"labels":[{"id":101,"name":"deferred"}],
				"assignees":[
					{"userId":"joe-id","username":"joe","kind":"member"},
					{"userId":"agent-task","username":"task-agent","kind":"agent"}
				]
			}`))
		case "/projects/HOME/issues":
			_, _ = w.Write([]byte(`[
				{"id":30,"identifier":"HOME-30","title":"Human assigned urgent","columnId":2,"priority":"urgent","assigneeUserId":"joe-id","delegateUserId":"agent-task","labelIds":[]},
				{"id":31,"identifier":"HOME-31","title":"Deferred urgent","columnId":2,"priority":"urgent","delegateUserId":"agent-task","labelIds":[101]},
				{"id":32,"identifier":"HOME-32","title":"Unset priority bulk task","columnId":2,"priority":null,"delegateUserId":"agent-task","labelIds":[]},
				{"id":33,"identifier":"HOME-33","title":"Low priority task","columnId":2,"priority":"low","delegateUserId":"agent-task","labelIds":[]},
				{"id":34,"identifier":"HOME-34","title":"High priority task","columnId":2,"priority":"high","delegateUserId":"agent-task","labelIds":[]},
				{"id":35,"identifier":"HOME-35","title":"Urgent priority task","columnId":2,"priority":"urgent","delegateUserId":"agent-task","labelIds":[]}
			]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer trackerSrv.Close()

	wf := &fakeWorkflowStarter{}
	rec := &liveItsaplanReconciler{
		Tracker:    &liveItsaplanREST{BaseURL: trackerSrv.URL, APIKeyFile: keyFile},
		Temporal:   wf,
		MaxPerTick: 2,
	}
	res, err := rec.ReconcileItsaplan(context.Background(), "2026-12-22T23:50Z", "")
	if err != nil {
		t.Fatalf("ReconcileItsaplan: %v", err)
	}
	if len(wf.started) != 2 || wf.started[0] != "wi/homelab/HOME/HOME-35" || wf.started[1] != "wi/homelab/HOME/HOME-34" {
		t.Fatalf("started = %v, want [wi/homelab/HOME/HOME-35 wi/homelab/HOME/HOME-34]", wf.started)
	}
	if res.ItemsCreated != 2 || res.ItemsSkipped != 4 {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestLiveItsaplanReconcilerSkipsOpenBlockersAndDispatchesCompletedBlocker(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "apiKey")
	if err := os.WriteFile(keyFile, []byte("k-coord\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	trackerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/projects/HOME":
			_, _ = w.Write([]byte(`{
				"columns":[
					{"id":1,"name":"Backlog","stateType":"backlog"},
					{"id":2,"name":"Todo","stateType":"unstarted"},
					{"id":4,"name":"Done","stateType":"completed"},
					{"id":5,"name":"Canceled","stateType":"canceled"}
				],
				"assignees":[{"userId":"agent-task","username":"task-agent","kind":"agent"}]
			}`))
		case "/projects/HOME/issues":
			_, _ = w.Write([]byte(`[
				{"id":40,"identifier":"HOME-40","title":"Blocked by open issue","columnId":2,"priority":"urgent","delegateUserId":"agent-task","labelIds":[]},
				{"id":41,"identifier":"HOME-41","title":"Blocked by canceled issue","columnId":2,"priority":"high","delegateUserId":"agent-task","labelIds":[]},
				{"id":42,"identifier":"HOME-42","title":"Blocked by completed issue","columnId":2,"priority":"medium","delegateUserId":"agent-task","labelIds":[]}
			]`))
		case "/issues/40":
			_, _ = w.Write([]byte(`{"id":40,"links":[{"kind":"blocks","direction":"inward","issue":{"id":99,"columnId":2,"archived":false}}]}`))
		case "/issues/41":
			_, _ = w.Write([]byte(`{"id":41,"links":[{"kind":"blocks","direction":"inward","issue":{"id":98,"columnId":5,"archived":false}}]}`))
		case "/issues/42":
			_, _ = w.Write([]byte(`{"id":42,"links":[{"kind":"blocks","direction":"inward","issue":{"id":97,"columnId":4,"archived":false}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer trackerSrv.Close()

	wf := &fakeWorkflowStarter{}
	rec := &liveItsaplanReconciler{
		Tracker:    &liveItsaplanREST{BaseURL: trackerSrv.URL, APIKeyFile: keyFile},
		Temporal:   wf,
		MaxPerTick: 1,
	}
	res, err := rec.ReconcileItsaplan(context.Background(), "2026-12-23T00:30Z", "")
	if err != nil {
		t.Fatalf("ReconcileItsaplan: %v", err)
	}
	if len(wf.started) != 1 || wf.started[0] != "wi/homelab/HOME/HOME-42" {
		t.Fatalf("started = %v, want [wi/homelab/HOME/HOME-42]", wf.started)
	}
	if res.ItemsCreated != 1 || res.ItemsSkipped != 2 {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestBuildPassAndIntsecActivitiesWireAllLiveCollaborators(t *testing.T) {
	cfg := roles.Config{
		ArtifactsURL:           "http://factory-artifacts.factory.svc:8080",
		ArtifactsTokenFile:     "/var/run/artifacts/token",
		BrokerURL:              "http://factory-broker.factory.svc:8081",
		BrokerTokenFile:        "/var/run/broker/token",
		GitHubAPIBaseURL:       "https://api.github.com",
		ItsaplanURL:            "http://factory-itsaplan-api.factory.svc:3000",
		ItsaplanKeyFile:        "/var/run/secrets/itsaplan/apiKey",
		IntsecItsaplanKeyFile:  "/var/run/secrets/itsaplan/apiKey",
		HomeFixItsaplanKeyFile: "/var/run/secrets/itsaplan-fix/apiKey",
	}
	passActs := buildAuthorApplyPassActivities(cfg, &fakeWorkflowStarter{}, nil, nil)
	if passActs.GitHubReconciler == nil ||
		passActs.ItsaplanReconciler == nil ||
		passActs.SessionMerges == nil ||
		passActs.EscapedDefects == nil ||
		passActs.FixVerdicts == nil ||
		passActs.TLAChecker == nil ||
		passActs.SemgrepSyncer == nil ||
		passActs.AgentBackend == nil {
		t.Fatalf("author-apply PassActivities has nil collaborator: %+v", passActs)
	}

	intsecCfg := cfg
	intsecCfg.Namespace = "factory-intsec"
	intsecCfg.ArtifactsURL = "http://factory-artifacts-intsec.factory.svc:8080"
	intsecCfg.IntsecProject = "INTSEC"
	intsecCfg.HomeFixProject = "HOME"
	intsecCfg.IntsecAgentKey = "homelab-intsec"
	intsecCfg.HomeFixAgentKey = "homelab-intsec-fix"
	intsecActs, err := buildIntsecApplyActivities(intsecCfg)
	if err != nil {
		t.Fatalf("buildIntsecApplyActivities: %v", err)
	}
	if intsecActs.IntsecStore == nil || intsecActs.HomeFixes == nil || intsecActs.AuditStore == nil {
		t.Fatalf("intsec-apply activities missing live trackers: %+v", intsecActs)
	}
}

func TestLiveBrokerQuotaGuardrailsSkipBeforeDispatch(t *testing.T) {
	tokFile := filepath.Join(t.TempDir(), "broker-token")
	if err := os.WriteFile(tokFile, []byte("broker-tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	codexPct := 65
	claudeWarn := true
	brokerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer broker-tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/codex/quota":
			_ = json.NewEncoder(w).Encode(brokerQuotaStatus{MaxUsedPercent: &codexPct})
		case "/claude/quota":
			_ = json.NewEncoder(w).Encode(brokerQuotaStatus{Warning: claudeWarn})
		default:
			http.NotFound(w, r)
		}
	}))
	defer brokerSrv.Close()

	qc := &liveBrokerQuotaClient{BaseURL: brokerSrv.URL, TokenFile: tokFile}
	backend := &liveAgentPassBackend{
		Quota:               qc,
		CodexMaxUsedPercent: 60,
		ClaudeShedOnWarning: true,
	}

	// Scheduled Codex pass skips at 65% >= 60% cap (no HPA wake).
	healthSpec, ok := schedules.LookupPass(schedules.PassDeliveryHealth)
	if !ok {
		t.Fatal("missing delivery-health spec")
	}
	prep, err := backend.Prepare(context.Background(), healthSpec, schedules.PrepareAgentPassInput{PassName: schedules.PassDeliveryHealth})
	if err != nil {
		t.Fatalf("Prepare(delivery-health): %v", err)
	}
	if prep.Action != "skip" || prep.SkipReason != "codex_quota_cap_65_pct" {
		t.Fatalf("Prepare(delivery-health at 65%%) = %+v, want skip codex_quota_cap_65_pct", prep)
	}

	// Below cap (55% < 60%): runs with tuned ReasoningEffort ("high").
	codexPct = 55
	prep, err = backend.Prepare(context.Background(), healthSpec, schedules.PrepareAgentPassInput{PassName: schedules.PassDeliveryHealth})
	if err != nil {
		t.Fatalf("Prepare(delivery-health below cap): %v", err)
	}
	if prep.Action != "run" || prep.ReasoningEffort != "high" {
		t.Fatalf("Prepare(delivery-health at 55%%) = %+v, want run with ReasoningEffort=high", prep)
	}

	// Claude pass skips on warning when ClaudeShedOnWarning is enabled.
	claudeSpec := schedules.PassSpec{Name: "claude-test", CLI: "claude", Model: "claude-sonnet-5-6"}
	prep, err = backend.Prepare(context.Background(), claudeSpec, schedules.PrepareAgentPassInput{})
	if err != nil {
		t.Fatalf("Prepare(claude): %v", err)
	}
	if prep.Action != "skip" || prep.SkipReason != "claude_quota_warning" {
		t.Fatalf("Prepare(claude on warning) = %+v, want skip claude_quota_warning", prep)
	}

	// itsaplan-reconcile skips coder dispatch when Codex >= 80%.
	codexPct = 82
	keyFile := filepath.Join(t.TempDir(), "apiKey")
	if err := os.WriteFile(keyFile, []byte("k-coord\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	trackerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/projects/HOME":
			_, _ = w.Write([]byte(`{"columns":[{"id":2,"name":"Ready"}]}`))
		case "/projects/HOME/issues":
			_, _ = w.Write([]byte(`[{"id":14,"identifier":"HOME-14","title":"Ready task","columnId":2,"delegateUserId":"coder","labelIds":[]}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer trackerSrv.Close()

	wf := &fakeWorkflowStarter{}
	rec := &liveItsaplanReconciler{
		Tracker:             &liveItsaplanREST{BaseURL: trackerSrv.URL, APIKeyFile: keyFile},
		Temporal:            wf,
		Quota:               qc,
		CodexMaxUsedPercent: 80,
	}
	res, err := rec.ReconcileItsaplan(context.Background(), "2026-12-16T23:55Z", "")
	if err != nil {
		t.Fatalf("ReconcileItsaplan: %v", err)
	}
	if len(wf.started) != 0 || res.Status != "skipped:codex_quota_cap_82_pct" {
		t.Fatalf("ReconcileItsaplan at 82%% = (%+v, started=%v), want skipped with 0 started", res, wf.started)
	}
}

func TestLiveAgentPassStatusNeedsManifest(t *testing.T) {
	code := http.StatusOK
	result := []byte(`{"turn_id":"t1","exit_code":1}`)
	manifest, err := json.Marshal(review.TurnManifest{TurnID: "t1", ExitCode: 1, Artifacts: []review.ArtifactEntry{{Name: "result.json", SHA256: digest(result), Size: int64(len(result))}}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		_, _ = w.Write(manifest)
	}))
	defer srv.Close()
	backend := &liveAgentPassBackend{Artifacts: &review.HTTPArtifactsStore{BaseURL: srv.URL}}
	in := schedules.ApplyAgentPassInput{TurnID: "t1", Outcome: "succeeded", ManifestSHA256: digest(manifest)}

	if got, err := backend.ApplyOutcome(context.Background(), schedules.PassSpec{}, in); err != nil || got.Status != "failed" {
		t.Errorf("a turn with exit code 1: %+v, %v, want failed", got, err)
	}
	code = http.StatusServiceUnavailable
	if got, err := backend.ApplyOutcome(context.Background(), schedules.PassSpec{}, in); err == nil {
		t.Errorf("an outage gave %+v, want an error and another attempt", got)
	}
	code = http.StatusNotFound
	if got, err := backend.ApplyOutcome(context.Background(), schedules.PassSpec{}, in); err != nil || got.Status != "failed" || got.ItemsProcessed != 0 {
		t.Errorf("a turn without a manifest: %+v, %v, want failure", got, err)
	}
}

// The first attempt of an apply files the ticket, and the next one finds it. Both
// write the key of the ticket into the same record.
func TestLiveHomeFixTrackerGivesTheKeyOfTheIssue(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const issue = `{"id":9001,"identifier":"HOME-2501"}`
		switch r.Method + " " + r.URL.Path {
		case "PUT /projects/HOME/factory-proposals/intsec-fix-t-1":
			_, _ = w.Write([]byte(`{"id":9001,"created":true}`))
		case "GET /issues/9001":
			_, _ = w.Write([]byte(issue))
		case "GET /projects/HOME/issues/search":
			_, _ = w.Write([]byte("[" + issue + "]"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	fixes := &liveHomeFixTracker{REST: &liveItsaplanREST{BaseURL: srv.URL}, Keyed: &author.ItsaplanClient{BaseURL: srv.URL}}

	filed, err := fixes.CreateNeutralIssue(context.Background(), intsec.NeutralHomeTicket{Ref: "t-1", Title: "Harden the parser"})
	if err != nil {
		t.Fatal(err)
	}
	found, err := fixes.FindByRef(context.Background(), "HOME", "t-1")
	if err != nil || filed != "HOME-2501" || found != filed {
		t.Errorf("filed %q, then found %q (%v), want HOME-2501 for both", filed, found, err)
	}
}

// A comment that the list does not show can be the triage record of a finding, and
// then the finding costs another turn.
func TestLiveIntsecTrackerReadsTheWholeFeed(t *testing.T) {
	const more = `{"items":[{"body":"a note"}],"nextCursor":{"id":5}}`
	for name, tc := range map[string]struct {
		feed func(page int) string // "" is an outage
		want int                   // the comments, or -1 for an error
	}{
		"the last page has no cursor":  {func(int) string { return `{"items":[{"body":"a note"},{"body":" "}]}` }, 1},
		"an outage at the second page": {func(page int) string { return map[int]string{1: more}[page] }, -1},
		"a feed without an end":        {func(int) string { return more }, -1},
	} {
		t.Run(name, func(t *testing.T) {
			pages := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/projects/INTSEC":
					_, _ = w.Write([]byte(`{"labels":[{"id":1,"name":"semgrep-sync"}]}`))
				case "/projects/INTSEC/issues":
					_, _ = w.Write([]byte(`[{"id":77,"identifier":"INTSEC-77","labelIds":[1]}]`))
				case "/issues/77/feed":
					pages++
					if page := tc.feed(pages); page != "" {
						_, _ = w.Write([]byte(page))
						return
					}
					http.Error(w, "down", http.StatusServiceUnavailable)
				}
			}))
			defer srv.Close()
			tr := &liveIntsecTracker{REST: &liveItsaplanREST{BaseURL: srv.URL}}
			got := -1
			issues, err := tr.ListOpenSyncIssues(context.Background(), "INTSEC", "semgrep-sync")
			if err == nil && len(issues) == 1 {
				got = len(issues[0].Comments)
			}
			if got != tc.want || (err != nil) != (tc.want < 0) {
				t.Errorf("got %d comments after %d pages (%v), want %d", got, pages, err, tc.want)
			}
		})
	}
}

func TestLiveIntsecTrackerAndSessionMergeFactoryOwnership(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "apiKey")
	if err := os.WriteFile(keyFile, []byte("k-intsec\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var patchedLabelIDs []int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/projects/INTSEC":
			_, _ = w.Write([]byte(`{"labels":[{"id":1,"name":"semgrep-sync"},{"id":2,"name":"intsec-dismissed"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/projects/INTSEC/issues":
			_, _ = w.Write([]byte(`[{"id":77,"identifier":"INTSEC-77","description":"Semgrep finding ID: sast/101\n","labelIds":[1]}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/issues/77/feed" && r.URL.Query().Get("filter") == "comments":
			if r.URL.Query().Get("cursor") == "" {
				_, _ = w.Write([]byte(`{"items":[{"kind":"comment","body":"a note"}],"nextCursor":{"ts":"2026-12-16T00:00:00Z","id":5}}`))
				return
			}
			_, _ = w.Write([]byte(`{"items":[{"kind":"comment","body":"INTSEC triage v1 finding=sast/101 verdict=real outcome=filed"}],"nextCursor":null}`))
		case r.Method == http.MethodGet && r.URL.Path == "/issues/77":
			_, _ = w.Write([]byte(`{"id":77,"identifier":"INTSEC-77","description":"Semgrep finding ID: sast/101\n","labelIds":[1],"labels":[{"id":1,"name":"semgrep-sync"}]}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/issues/77":
			var body struct {
				LabelIDs []int64 `json:"labelIds"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			patchedLabelIDs = body.LabelIDs
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/jomcgi-org/homelab/pulls/501":
			_, _ = w.Write([]byte(`{"user":{"login":"jomcgi-factory[bot]"},"head":{"ref":"factory/home-1"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/jomcgi-org/homelab/pulls/502":
			_, _ = w.Write([]byte(`{"user":{"login":"jomcgi"},"head":{"ref":"fix/manual"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tr := &liveIntsecTracker{REST: &liveItsaplanREST{BaseURL: srv.URL, APIKeyFile: keyFile}}
	issues, err := tr.ListOpenSyncIssues(context.Background(), "INTSEC", "semgrep-sync")
	if err != nil || len(issues) != 1 {
		t.Fatalf("ListOpenSyncIssues = (%+v, %v)", issues, err)
	}
	if issues[0].Description == "" || len(issues[0].Comments) != 2 {
		t.Fatalf("got %+v, want the description and the comments of both pages", issues[0])
	}
	got, err := tr.GetIssue(context.Background(), 77)
	if err != nil || got.Description == "" {
		t.Fatalf("GetIssue = (%+v, %v)", got, err)
	}
	if gone, err := tr.GetIssue(context.Background(), 78); err != nil || gone != nil {
		t.Fatalf("GetIssue of a deleted issue = (%+v, %v), want none", gone, err)
	}
	if err := tr.AddLabel(context.Background(), 77, "intsec-dismissed"); err != nil {
		t.Fatalf("AddLabel: %v", err)
	}
	if len(patchedLabelIDs) != 2 || patchedLabelIDs[0] != 1 || patchedLabelIDs[1] != 2 {
		t.Fatalf("patchedLabelIDs = %v, want [1 2]", patchedLabelIDs)
	}

	ms := newMemSessionMergeStore(&liveGitHubREST{BaseURL: srv.URL}, "jomcgi-org/homelab")
	if owned, err := ms.IsFactoryOwnedPR(context.Background(), "homelab", 501); err != nil || !owned {
		t.Fatalf("PR #501 IsFactoryOwnedPR = (%v, %v), want true", owned, err)
	}
	if owned, err := ms.IsFactoryOwnedPR(context.Background(), "homelab", 502); err != nil || owned {
		t.Fatalf("PR #502 IsFactoryOwnedPR = (%v, %v), want false", owned, err)
	}
}

func TestClaudeShedUntil(t *testing.T) {
	tokFile := filepath.Join(t.TempDir(), "broker-token")
	if err := os.WriteFile(tokFile, []byte("broker-tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	until := time.Date(2026, 12, 27, 10, 30, 0, 5, time.UTC)
	for _, tc := range []struct {
		name, body string
		status     int
		want       time.Time
	}{
		{"the broker sheds the atespace", `{"warning":true,"shed_until":"2026-12-27T10:30:00.000000005Z"}`, 200, until},
		{"a probe is due", `{"warning":true}`, 200, time.Time{}},
		{"the broker is down", ``, 503, time.Time{}},
		{"the time is bad", `{"shed_until":"soon"}`, 200, time.Time{}},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer broker-tok" || r.URL.Path != "/claude/quota" || r.URL.Query().Get("atespace") != "factory-r-homelab-review" {
				t.Errorf("%s: unexpected request %s", tc.name, r.URL)
			}
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		quota := &liveBrokerQuotaClient{BaseURL: srv.URL, TokenFile: tokFile}
		if got := quota.ClaudeShedUntil(context.Background(), "factory-r-homelab-review"); !got.Equal(tc.want) {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
		srv.Close()
	}
}

func TestLiveItsaplanReconcilerCapsFailedRuns(t *testing.T) {
	const query = `WorkflowId = "wi/homelab/HOME/HOME-42" AND ExecutionStatus IN ('Failed', 'TimedOut', 'Canceled', 'Terminated')`
	const issue = `{"id":42,"identifier":"HOME-42","columnId":2,"delegateUserId":"coder"}`
	const next = `{"id":43,"identifier":"HOME-43","columnId":2,"delegateUserId":"coder"}`
	const assigned = `{"id":42,"identifier":"HOME-42","columnId":2,"delegateUserId":null,"assigneeUserId":"joe-id"}`
	current := issue
	var comments []string
	var patches int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /projects/HOME":
			_, _ = w.Write([]byte(`{"columns":[{"id":2,"name":"Todo"}],"assignees":[
				{"userId":"bot-id","kind":"agent","username":"joe"},
				{"userId":"joe-id","kind":"member","username":"joe"}]}`))
		case "GET /projects/HOME/issues":
			_, _ = w.Write([]byte("[" + current + "," + next + "]"))
		case "GET /issues/42":
			_, _ = w.Write([]byte(current))
		case "GET /issues/43":
			_, _ = w.Write([]byte(next))
		case "PUT /issues/42/factory-comments/work-item-retry-limit":
			var req author.CommentRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			comments = append(comments, req.Body)
			_, _ = w.Write([]byte(`{"id":55,"issueId":42}`))
		case "PATCH /issues/42":
			var patch map[string]any
			if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
				t.Error(err)
			}
			if val, ok := patch["delegateUserId"]; !ok || val != nil || patch["assigneeUserId"] != "joe-id" || len(patch) != 2 {
				t.Errorf("handover = %v", patch)
			}
			patches++
			if patches == 1 {
				http.Error(w, "try again", http.StatusServiceUnavailable)
				return
			}
			current = assigned
			_, _ = w.Write([]byte(current))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	wf := &fakeWorkflowStarter{failedCounts: map[string]int64{query: 2}}
	rec := &liveItsaplanReconciler{
		Tracker:  &liveItsaplanREST{BaseURL: srv.URL},
		Keyed:    &author.ItsaplanClient{BaseURL: srv.URL},
		Temporal: wf,
	}
	var status string
	run := func() error {
		t.Helper()
		wf.started = nil
		res, err := rec.ReconcileItsaplan(context.Background(), "bucket", "")
		status = res.Status
		return err
	}
	if err := run(); err != nil || len(wf.started) != 1 || wf.started[0] != "wi/homelab/HOME/HOME-42" || len(comments) != 0 {
		t.Fatalf("third attempt: started %v, comments %v, error %v", wf.started, comments, err)
	}
	wf.countErr = errors.New("visibility unavailable")
	if err := run(); !errors.Is(err, wf.countErr) || len(wf.started) != 0 {
		t.Fatalf("unknown count: started %v, error %v", wf.started, err)
	}
	wf.countErr = nil
	wf.failedCounts[query] = 3
	if err := run(); err != nil || status != "handover_failed" || len(wf.started) != 1 || wf.started[0] != "wi/homelab/HOME/HOME-43" || patches != 1 {
		t.Fatalf("failed handover: started %v, patches %d, error %v", wf.started, patches, err)
	}
	if err := run(); err != nil || len(wf.started) != 1 || wf.started[0] != "wi/homelab/HOME/HOME-43" || current != assigned {
		t.Fatalf("at cap: started %v, issue %s, error %v", wf.started, current, err)
	}
	if len(comments) != 2 || comments[0] != comments[1] || !strings.Contains(comments[0], "3 unsuccessful runs") || !strings.Contains(comments[0], "wi/homelab/HOME/HOME-42") {
		t.Fatalf("handover must repeat the same keyed comment, got %v", comments)
	}
	// Temporal drops old history, but the issue stays with Joe.
	wf.failedCounts = nil
	if err := run(); err != nil || len(wf.started) != 1 || wf.started[0] != "wi/homelab/HOME/HOME-43" || len(comments) != 2 {
		t.Fatalf("after retention: started %v, comments %v, error %v", wf.started, comments, err)
	}
}

type poolMeter struct {
	author.BudgetMeter
	available uint64
	err       error
}

func (m poolMeter) GetBalance(_ context.Context, q *meshv1.GetBalanceRequest, _ ...grpc.CallOption) (*meshv1.GetBalanceResponse, error) {
	if q.Path != "tenant=homelab/factory-pool" {
		return nil, errors.New("unexpected pool")
	}
	return &meshv1.GetBalanceResponse{Balance: &meshv1.AccountBalance{Path: q.Path, Available: m.available}}, m.err
}

func TestWorkItemPriorityPressure(t *testing.T) {
	for _, tc := range []struct {
		priority                  string
		pct                       int
		warning, exhausted, allow bool
	}{
		{"urgent", 89, true, false, true},
		{"urgent", 90, false, false, false},
		{"urgent", 1, false, true, false},
		{"high", 79, true, false, true},
		{"high", 80, false, false, false},
		{"high", 0, false, true, false},
		{"medium", 64, false, false, true},
		{"low", 65, false, false, false},
		{"medium", 10, true, false, false},
		{"low", 0, true, false, false},
		{"", 65, false, false, false},
	} {
		st := brokerQuotaStatus{MaxUsedPercent: &tc.pct, Warning: tc.warning, Exhausted: tc.exhausted}
		if allow, _ := st.allowWorkItem(itsaplanIssueWire{Priority: &tc.priority}, 90); allow != tc.allow {
			t.Errorf("%+v: allowed = %t", tc, allow)
		}
	}
}

func TestReconcilePressureAndPool(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/projects/HOME":
			_, _ = w.Write([]byte(`{"columns":[{"id":2,"name":"Todo"}]}`))
		case "/projects/HOME/issues":
			_, _ = w.Write([]byte(`[
				{"id":1,"identifier":"HOME-1","priority":"low","columnId":2,"delegateUserId":"coder"},
				{"id":2,"identifier":"HOME-2","priority":"urgent","columnId":2,"delegateUserId":"coder"},
				{"id":3,"identifier":"HOME-3","priority":"urgent","columnId":2,"delegateUserId":"coder"}
			]`))
		case "/quota/pressure":
			_, _ = w.Write([]byte(`{"codex":{"max_used_percent":85,"warning":true,"windows":[{"name":"primary","used_percent":85,"window_minutes":300}]},"claude":{"max_used_percent":null}}`))
		case "/codex/quota":
			t.Error("read legacy quota despite pressure response")
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	for _, tc := range []struct {
		meter poolMeter
		want  int
	}{
		{poolMeter{available: 9_999_999}, 0},
		{poolMeter{available: 10_000_000}, 1},
		{poolMeter{available: 30_000_000}, 2},
		{poolMeter{err: errors.New("unavailable")}, 0},
	} {
		wf := &fakeWorkflowStarter{}
		rec := liveItsaplanReconciler{
			Tracker: &liveItsaplanREST{BaseURL: srv.URL}, Temporal: wf, Quota: &liveBrokerQuotaClient{BaseURL: srv.URL},
			Meter: tc.meter, MaxPerTick: 3, CodexMaxUsedPercent: 90,
		}
		res, err := rec.ReconcileItsaplan(t.Context(), "tick", "")
		if !errors.Is(err, tc.meter.err) || len(wf.started) != tc.want || res.ItemsCreated != tc.want {
			t.Fatalf("available %d: %+v, starts %v, err %v", tc.meter.available, res, wf.started, err)
		}
		if tc.want > 0 {
			in := wf.lastIn.(workflows.WorkItemInput)
			if !in.BudgetEnabled || in.IssueKey == "HOME-1" {
				t.Fatalf("unexpected dispatch %+v", in)
			}
		}
	}
}
