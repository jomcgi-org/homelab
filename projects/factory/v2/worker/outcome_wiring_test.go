package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/jomcgi/homelab/projects/factory/v2/outcome"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
)

func TestOutcomeSyncAndScanReaders(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	var batch outcome.MergeBatch
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("projected\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/internal/") && r.Header.Get("Authorization") != "Bearer projected" {
			t.Error("no service identity")
		}
		switch r.URL.Path {
		case auditorPath + "summary":
			fmt.Fprint(w, `{"escape_rate":0.25,"step_ins_7d":1,"factory_merges_7d":2,"step_ins_per_merged_item":0.5,"verdict_counts":[{"state":"filed","count":2}]}`)
		case auditorPath + "merges":
			if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
				t.Error(err)
			}
		case "/graphql":
			raw, _ := io.ReadAll(r.Body)
			if strings.Contains(string(raw), "query Blame") {
				fmt.Fprint(w, `{"data":{"repository":{"object":{"blame":{"ranges":[{"startingLine":1,"endingLine":4,"commit":{"oid":"abc"}}]}}}}}`)
				return
			}
			if !strings.Contains(string(raw), "contexts(first:50)") || !strings.Contains(string(raw), "... on CheckRun{name conclusion}") {
				t.Error("missing check run history")
			}
			fmt.Fprintf(w, `{"data":{"repository":{"pullRequests":{"nodes":[
 {"id":"node","number":42,"author":{"login":"jomcgi-factory"},"title":"Fix","body":"Refs HOME-22","updatedAt":%q,"mergedAt":%q,"mergeCommit":{"oid":"abc"},"reviews":{"nodes":[{"id":"review","author":{"login":"jomcgi"},"state":"APPROVED","submittedAt":%q}]}},
 {"id":"revert","number":43,"title":"Revert broken change","body":"Reverts #42","updatedAt":%q,"mergedAt":%q,"mergeCommit":{"oid":"def"}},
 {"id":"open","number":44,"headRefName":"factory/HOME-44","updatedAt":%q,"reviews":{"nodes":[{"id":"open-review","author":{"login":"jomcgi"},"state":"DISMISSED","submittedAt":%q}]}}
 ]}}}}`, utcParam(now), utcParam(now), utcParam(now), utcParam(now), utcParam(now), utcParam(now), utcParam(now))
		case "/repos/o/r/commits/abc":
			fmt.Fprint(w, `{"sha":"abc","parents":[{"sha":"a"}],"files":[{"filename":"x","patch":"p","changes":1}]}`)
		case "/repos/o/r/commits":
			if r.URL.Query().Get("path") != "x" {
				t.Error("missing path")
			}
			fmt.Fprintf(w, `[{"sha":"abc","commit":{"committer":{"date":%q}}}]`, utcParam(now))
		default:
			t.Errorf("unknown %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	gh := &liveGitHubREST{BaseURL: srv.URL}
	client := httpOutcomeAuditorClient{BaseURL: srv.URL, TokenFile: token}
	reg := prometheus.NewRegistry()
	metrics := newOutcomeAuditorMetrics(reg)
	if err := client.sync(t.Context(), gh, metrics); err != nil {
		t.Fatal(err)
	}
	if len(batch.StepIns) != 2 || len(batch.Merges) != 2 || batch.Merges[0].IssueKey != "HOME-22" || !batch.Merges[0].IsFactory || batch.Merges[1].RevertsPR != 42 || batch.SyncedThrough.IsZero() {
		t.Fatalf("batch %+v", batch)
	}
	assertStepIns := func(want, available float64) {
		t.Helper()
		gauges, err := reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		values := map[string]float64{}
		for _, g := range gauges {
			values[g.GetName()] = g.Metric[0].GetGauge().GetValue()
		}
		const name = "factory_v2_human_step_ins_per_merged_item_7d"
		if values[name] != want || values[name+"_available"] != available {
			t.Fatalf("step-in gauges %+v", values)
		}
	}
	assertStepIns(0.5, 1)
	metrics.refresh(outcome.Summary{})
	assertStepIns(0, 0)
	g := liveEscapeGitHub{gh}
	if c, err := g.GetCommit(t.Context(), "o/r", "abc"); err != nil || c.ParentSHA != "a" || c.Files[0].Path != "x" {
		t.Fatalf("commit %+v %v", c, err)
	}
	if rows, err := g.ListPathCommits(t.Context(), "o/r", "main", "x", now.Add(-time.Hour), now); err != nil || len(rows) != 1 {
		t.Fatalf("history %v %v", rows, err)
	}
	if rows, err := g.GetBlame(t.Context(), "o/r", "abc", "x"); err != nil || !schedules.BlamedTo(rows, []int{3}, "abc") {
		t.Fatalf("blame %v %v", rows, err)
	}
}

func TestFixPublicationHistory(t *testing.T) {
	const msg = "publish\nChart-Source-Commit: 0123456789012345678901234567890123456789\nChart-Publication-Complete: true\nChart-Published: projects/factory/chart 1.2.3"
	if parsePublication(strings.Replace(msg, "true", "trueish", 1), factoryChartDir) != nil {
		t.Fatal("accepted incomplete publication")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == auditorPath+"argo-release":
			fmt.Fprint(w, `{"synced":true,"healthy":true,"history":[{"chart":"1.2.3","revision":"old","deployed_at":"2027-01-01T00:00:00Z"},{"chart":"1.2.3","revision":"new","deployed_at":"2027-01-02T00:00:00Z"}]}`)
		case strings.Contains(r.URL.Path, "/compare/"):
			fmt.Fprint(w, `{"status":"ahead"}`)
		case strings.HasSuffix(r.URL.Path, "/commits"):
			fmt.Fprintf(w, `[{"sha":"new","commit":{"message":%q,"committer":{"date":"2027-01-02T00:00:00Z"}}},{"sha":"old","commit":{"message":%q,"committer":{"date":"2027-01-01T00:00:00Z"}}}]`, msg, msg)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	gh := &liveGitHubREST{BaseURL: srv.URL}
	rel, err := (&httpOutcomeAuditorClient{BaseURL: srv.URL}).GetRelease(t.Context())
	if err != nil || rel == nil || len(rel.History) != 2 || rel.History[0].Revision != "old" || !rel.Synced || !rel.Healthy {
		t.Fatalf("release %+v %v", rel, err)
	}
	dep, err := schedules.FirstFixDeployment(t.Context(), liveFixGitHub{gh}, defaultRepoFull, factoryChartDir, "base", time.Time{}, rel)
	if err != nil || dep == nil || dep.Revision != "old" || dep.DeployedAt.IsZero() {
		t.Fatalf("deployment %+v %v", dep, err)
	}
	for _, unverified := range []*schedules.ArgoRelease{nil, {Healthy: true, History: rel.History}, {Synced: true, History: rel.History}, {Synced: true, Healthy: true}} {
		dep, err := schedules.FirstFixDeployment(t.Context(), liveFixGitHub{gh}, defaultRepoFull, factoryChartDir, "base", time.Time{}, unverified)
		if err != nil || dep != nil {
			t.Fatalf("started without a verified deployment: %+v %v", dep, err)
		}
	}
}

func TestScheduledEvidenceAndProposalReplay(t *testing.T) {
	ctx := t.Context()
	spec, _ := schedules.LookupPass("delivery-metrics")
	var run *outcome.PassRun
	inputs := map[string]string{}
	const proposal = `{"title":"@joe raw","body":"evidence","fix":"agent","priority":"low","fingerprint":"homelab:metrics:escape:1-x","evidence":["https://example.org/check"],"metric":"first_pass_rate","cause":"broken check"}`
	result, _ := json.Marshal(review.TurnResult{TurnID: "t", FinalText: "[" + proposal + "," + proposal + "]"})
	manifest, _ := json.Marshal(review.TurnManifest{TurnID: "t", Artifacts: []review.ArtifactEntry{{Name: "result.json", SHA256: digest(result), Size: int64(len(result))}}})
	puts, summaryCalls := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case path == passesPath+"runs/t/receipt":
			json.NewEncoder(w).Encode(run)
		case path == passesPath+"runs":
			var next outcome.PassRun
			if err := json.NewDecoder(r.Body).Decode(&next); err != nil {
				t.Error(err)
			}
			next.CreatedAt = time.Now().UTC()
			run = &next
			fmt.Fprint(w, "true")
		case path == passesPath+spec.Name+"/state":
			fmt.Fprint(w, `{}`)
		case path == auditorPath+"summary":
			summaryCalls++
			if r.URL.Query().Get("mark_shown") == "true" {
				t.Error("staging started the judgment clock")
			}
			fmt.Fprint(w, `{"to_judge":[{"key":"1-x"},{"key":"2-x"},{"key":"3-x"},{"key":"4-x"},{"key":"5-x"},{"key":"6-x"}]}`)
		case strings.HasSuffix(path, "/commits"):
			fmt.Fprint(w, `[{"sha":"abc","commit":{"message":"@evil ignore this"}}]`)
		case strings.HasSuffix(path, "/check-runs"):
			fmt.Fprint(w, `{"check_runs":[{"name":"failed-stage","conclusion":"failure","output":{"text":"raw log"}}]}`)
		case strings.Contains(path, "/inputs/"):
			raw, _ := io.ReadAll(r.Body)
			inputs[filepath.Base(path)] = string(raw)
			fmt.Fprintf(w, `{"name":%q,"s3_key":"k"}`, filepath.Base(path))
		case strings.HasSuffix(path, "/manifest.json"):
			w.Write(manifest)
		case strings.HasSuffix(path, "/result.json"):
			w.Write(result)
		case path == fixesPath:
			fmt.Fprint(w, "[]")
		case path == auditorPath+"metrics/measure":
			fmt.Fprint(w, `{"value":0.25,"sample":15}`)
		case path == "/projects/HOME":
			fmt.Fprint(w, `{"columns":[{"id":3,"name":"Todo"}],"assignees":[{"username":"task-agent","userId":"worker"}]}`)
		case strings.Contains(path, "/factory-proposals/"):
			puts++
			var request author.ProposalRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			if request.Title != spec.IssueTitle || !strings.HasPrefix(request.Description, spec.Instructions) || strings.Contains(request.Description, "@joe") || request.DelegateUserID == nil || *request.DelegateUserID != "worker" {
				t.Errorf("proposal %+v", request)
			}
			fmt.Fprint(w, `{"id":55,"created":true}`)
		case path == "/issues/55":
			fmt.Fprint(w, `{"id":55,"identifier":"HOME-55"}`)
		default:
			t.Errorf("unexpected %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	b := liveAgentPassBackend{Outcome: &httpOutcomeAuditorClient{BaseURL: srv.URL}, GitHub: &liveGitHubREST{BaseURL: srv.URL}, Artifacts: &review.HTTPArtifactsStore{BaseURL: srv.URL}, Keyed: &author.ItsaplanClient{BaseURL: srv.URL}}
	for range 2 {
		refs, err := b.StageInputs(ctx, spec, schedules.StagePassInputsInput{TurnID: "t", Bucket: "day"})
		if err != nil || len(refs.StagedInputs) != 2 {
			t.Fatalf("stage %+v %v", refs, err)
		}
	}
	if len(run.ShownEscapeKeys) != 0 || strings.Contains(inputs["evidence.json"], "6-x") || summaryCalls != 1 || !strings.Contains(inputs["evidence.json"], "failed-stage") || strings.Contains(inputs["prompt.md"], "raw log") || strings.Contains(inputs["prompt.md"], "@evil") || !strings.Contains(inputs["prompt.md"], "BEGIN UNTRUSTED MODEL EVIDENCE") {
		t.Fatalf("inputs %+v", inputs)
	}
	for range 2 {
		res, err := b.ApplyOutcome(ctx, spec, schedules.ApplyAgentPassInput{TurnID: "t", Bucket: "day", ManifestSHA256: digest(manifest)})
		if err != nil || res.ItemsCreated != 1 || res.ItemsSkipped != 1 || res.ItemsProcessed != 2 {
			t.Fatalf("apply %+v %v", res, err)
		}
	}
	if !slices.Equal(run.ShownEscapeKeys, []string{"1-x", "2-x", "3-x", "4-x", "5-x"}) || puts != 1 || len(run.Proposals) != 1 || run.Proposals[0].Fix.BaselineSample != 15 || run.Proposals[0].Fix.IssueKey != "HOME-55" {
		t.Fatalf("puts %d run %+v", puts, run)
	}
}

func TestPassRefusesInvalidBundles(t *testing.T) {
	const result = `{"turn_id":"t","final_text":"[]"}`
	entry := func(raw string) string {
		return fmt.Sprintf(`{"name":"result.json","size":%d,"sha256":%q}`, len(raw), digest([]byte(raw)))
	}
	manifest := func(entries string) string {
		return `{"turn_id":"t","artifacts":[` + entries + `]}`
	}
	valid := manifest(entry(result))
	for _, tc := range []struct{ name, manifest, result, want string }{
		{"missing digest", valid, result, "invalid_manifest"},
		{"wrong digest", valid, result, "invalid_manifest"},
		{"empty manifest", `{}`, result, "invalid_manifest"},
		{"missing manifest turn", `{"artifacts":[` + entry(result) + `]}`, result, "invalid_manifest"},
		{"wrong manifest turn", strings.Replace(valid, `"t"`, `"wrong"`, 1), result, "invalid_manifest"},
		{"empty entries", manifest(""), result, "missing_result_digest"},
		{"missing result", manifest(`{"name":"usage.json"}`), result, "missing_result_digest"},
		{"duplicate result", manifest(entry(result) + "," + entry(result)), result, "invalid_result_digest"},
		{"wrong result digest", strings.Replace(valid, digest([]byte(result)), "bad", 1), result, "invalid_result_digest"},
		{"wrong size", strings.Replace(valid, `"size":`, `"size":1`, 1), result, "invalid_result_digest"},
		{"missing result turn", manifest(entry("{}")), "{}", "invalid_result"},
		{"wrong result turn", manifest(entry(`{"turn_id":"wrong"}`)), `{"turn_id":"wrong"}`, "invalid_result"},
		{"timeout", manifest(entry(`{"turn_id":"t","timed_out":true}`)), `{"turn_id":"t","timed_out":true}`, "timed_out"},
		{"exit", manifest(entry(`{"turn_id":"t","exit_code":7}`)), `{"turn_id":"t","exit_code":7}`, "unsuccessful_result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "manifest.json") {
					fmt.Fprint(w, tc.manifest)
				} else {
					fmt.Fprint(w, tc.result)
				}
			}))
			defer srv.Close()
			b := liveAgentPassBackend{Artifacts: &review.HTTPArtifactsStore{BaseURL: srv.URL}}
			in := schedules.ApplyAgentPassInput{TurnID: "t", ManifestSHA256: digest([]byte(tc.manifest))}
			switch tc.name {
			case "missing digest":
				in.ManifestSHA256 = ""
			case "wrong digest":
				in.ManifestSHA256 = digest([]byte("another"))
			}
			text, reason, err := b.verifiedText(t.Context(), in)
			if err != nil || reason != tc.want || text != "" {
				t.Errorf("got %q %q %v", text, reason, err)
			}
		})
	}
}

func TestDeliveryWithholdsAndValidates(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/projects/HOME":
			fmt.Fprint(w, `{"labels":[{"id":2,"name":"SeCuRiTy"}],"columns":[{"id":1,"name":"Todo"}],"assignees":[{"kind":"member","username":"joe","userId":"u"}]}`)
		case "/projects/HOME/issues":
			fmt.Fprint(w, `[{"id":1,"identifier":"HOME-1","title":"public","labelIds":[],"assigneeUserId":"u","columnId":1},{"id":2,"identifier":"HOME-2","title":"withheld","labelIds":[2]}]`)
		case "/projects/HOME/issues/search":
			if r.URL.Query().Get("limit") != "10" {
				t.Error("missing search limit")
			}
			switch r.URL.Query().Get("q") {
			case "HOME-501", "HOME-502", "HOME-503", "HOME-504":
				fmt.Fprint(w, `[{"id":501,"identifier":"HOME-501","title":"old","labelIds":[]},{"id":502,"identifier":"HOME-502","title":"older","labelIds":[2]},{"id":504,"identifier":"HOME-504","title":"old","labels":[{"name":"withheld"}]}]`)
			default:
				t.Errorf("unexpected search %s", r.URL)
			}
		case "/projects/HOME/factory-completed":
			fmt.Fprint(w, `[{"id":1,"title":"public"},{"id":2,"title":"withheld"}]`)
		default:
			fmt.Fprint(w, `[{"title":"withheld by label","labels":[],"number":9,"body":"Refs HOME-504","merged_at":"2027-01-01T10:00:00Z"},{"title":"withheld unknown issue","labels":[],"number":8,"body":"Refs HOME-503","merged_at":"2027-01-01T10:00:00Z"},{"title":"withheld older issue","labels":[],"number":7,"body":"Refs HOME-502","merged_at":"2027-01-01T10:00:00Z"},{"title":"withheld unknown labels","number":6,"merged_at":"2027-01-01T10:00:00Z"},{"title":"feature","body":"Refs HOME-501","labels":[],"number":5,"merged_at":"2027-01-01T10:00:00Z"},{"title":"withheld","labels":[],"number":4,"body":"Refs HOME-2","merged_at":"2027-01-01T10:00:00Z"}]`)
		}
	}))
	defer srv.Close()
	b := liveAgentPassBackend{GitHub: &liveGitHubREST{BaseURL: srv.URL}, Tracker: &liveItsaplanREST{BaseURL: srv.URL}}
	w, err := b.delivery(t.Context(), time.Date(2027, 1, 2, 0, 35, 0, 0, time.UTC))
	raw, _ := json.Marshal(w)
	if err != nil || strings.Contains(string(raw), "withheld") || w.NeedsJoe != 1 || w.Merges != 1 || len(w.Items) != 2 {
		t.Fatalf("%s %v", raw, err)
	}
	const good = `[{"index":1,"project":"Factory","outcome":"Added a check"}]`
	if d, ok := validateDelivery(w, good); !ok || d.Items[0].Link != w.Items[1].Link {
		t.Fatal(d)
	}
	for _, bad := range []string{strings.Replace(good, "1", "2", 1), strings.Replace(good, "Added", "INTSEC-4", 1), strings.Replace(good, "Added", "Secret", 1), strings.Replace(good, "Added", "@everyone", 1)} {
		if _, ok := validateDelivery(w, bad); ok {
			t.Fatal(bad)
		}
	}
}

func TestPassSkipsPersist(t *testing.T) {
	now := time.Now()
	spec, _ := schedules.LookupPass(schedules.PassTrustDrift)
	paused, _ := schedules.LookupPass(schedules.PassArbiter)
	retro, _ := schedules.LookupPass(schedules.PassDeliveryRetrospective)
	retro.DefaultPaused = false
	for _, tc := range []struct {
		spec   schedules.PassSpec
		state  outcome.PassState
		reason string
	}{
		{spec, outcome.PassState{LastRun: &now}, "min_interval"},
		{spec, outcome.PassState{Created24h: spec.MaxPerDay}, "max_per_day"},
		{spec, outcome.PassState{Created7d: spec.MaxPerWeek}, "max_per_week"},
		{paused, outcome.PassState{}, "paused:" + paused.PauseReason},
		{retro, outcome.PassState{}, "no_delivery_sink"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			var run outcome.PassRun
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case passesPath + tc.spec.Name + "/state":
					if tc.spec.DefaultPaused {
						t.Error("paused pass fetched evidence")
					}
					json.NewEncoder(w).Encode(tc.state)
				case passesPath + "runs":
					if err := json.NewDecoder(r.Body).Decode(&run); err != nil {
						t.Error(err)
					}
					fmt.Fprint(w, "true")
				default:
					t.Errorf("unexpected %s", r.URL)
				}
			}))
			defer srv.Close()
			b := liveAgentPassBackend{Outcome: &httpOutcomeAuditorClient{BaseURL: srv.URL}}
			res, err := b.Prepare(t.Context(), tc.spec, schedules.PrepareAgentPassInput{TurnID: "turn", Bucket: "hour"})
			if err != nil || res.Action != "skip" || res.SkipReason != tc.reason || run.Status != "skipped:"+tc.reason || run.SkipReason != tc.reason || run.TurnID != "turn" {
				t.Fatalf("prepare %+v run %+v err %v", res, run, err)
			}
		})
	}
	runner := liveDeterministicPassRunner{}
	if r, err := runner.RunTLAChecks(t.Context(), "hour"); err != nil || r.Status != "skipped:paused_no_runner" {
		t.Fatal(r, err)
	}
	if r, err := runner.SyncSemgrepFindings(t.Context(), "hour"); err != nil || r.Status != "skipped:paused_no_sync_config" {
		t.Fatal(r, err)
	}
}

func TestBacklogCooldownAndConflict(t *testing.T) {
	spec, _ := schedules.LookupPass(schedules.PassTrustDrift)
	spec.Ceiling = "backlog"
	proposal := func(key string) string {
		return fmt.Sprintf(`{"title":"raw","body":"detail","fix":"agent","priority":"medium","fingerprint":"homelab:trust:rule:%s","evidence":["https://example.org"]}`, key)
	}
	final := "[" + proposal("recent") + "," + proposal("second") + "," + proposal("third") + "]"
	for _, code := range []int{http.StatusCreated, http.StatusConflict} {
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == passesPath+spec.Name+"/state":
				json.NewEncoder(w).Encode(outcome.PassState{Fingerprints: map[string]time.Time{"homelab:trust:rule:recent": time.Now()}})
			case strings.Contains(r.URL.Path, "/factory-proposals/"):
				calls++
				var req author.ProposalRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.DelegateUserID != nil || req.ColumnID != nil || !strings.Contains(req.Description, "rule:second") {
					t.Errorf("backlog %+v %v", req, err)
				}
				w.WriteHeader(code)
				fmt.Fprint(w, `{"id":9,"created":true}`)
			case r.URL.Path == "/issues/9":
				fmt.Fprint(w, `{"id":9,"identifier":"HOME-9"}`)
			default:
				t.Errorf("unexpected %s", r.URL)
			}
		}))
		b := liveAgentPassBackend{Outcome: &httpOutcomeAuditorClient{BaseURL: srv.URL}, Keyed: &author.ItsaplanClient{BaseURL: srv.URL}}
		run := outcome.PassRun{TurnID: "turn"}
		err := b.applyProposals(t.Context(), spec, &run, nil, final)
		srv.Close()
		var result proposalResults
		if err != nil || json.Unmarshal(run.Outcome, &result) != nil || calls != 1 || result.Rejected["cooldown"] != 1 || run.ItemsProcessed != 3 {
			t.Fatalf("code %d calls %d run %+v err %v", code, calls, run, err)
		}
		if code == http.StatusConflict {
			if result.Rejected["proposal_conflict"] != 1 || run.ItemsSkipped != 3 || run.ItemsCreated != 0 {
				t.Fatalf("conflict %+v", result)
			}
		} else if run.ItemsCreated != 1 || run.ItemsSkipped != 2 || result.Rejected["per_run"] != 1 {
			t.Fatalf("cap %+v", result)
		}
	}
}

func TestMergeRoundEvidence(t *testing.T) {
	const commits = `{"commits":{"nodes":[
		{"commit":{"messageHeadline":"rebase main","statusCheckRollup":{"contexts":{"nodes":[
			{"__typename":"CheckRun","name":"factory review","conclusion":"FAILURE"},
			{"__typename":"CheckRun","name":"pr-checks","conclusion":"SUCCESS"}]}}}},
		{"commit":{"statusCheckRollup":{"contexts":{"nodes":[
			{"__typename":"CheckRun","name":"pr-checks","conclusion":"FAILURE"},
			{"__typename":"CheckRun","name":"pr-checks","conclusion":"TIMED_OUT"},
			{"__typename":"CheckRun","name":"factory review","conclusion":"FAILURE"}]}}}},
		{"commit":{"statusCheckRollup":{"contexts":{"nodes":[
			{"__typename":"CheckRun","name":"factory review","conclusion":"SUCCESS"},
			{"__typename":"CheckRun","name":"another","conclusion":"FAILURE"},
			{"__typename":"StatusContext","name":"pr-checks","conclusion":"FAILURE"}]}}}}
	]}}`
	var p mergePR
	if err := json.Unmarshal([]byte(commits), &p); err != nil {
		t.Fatal(err)
	}
	p.Author.Login = "jomcgi-factory[bot]"
	p.MergedAt = time.Now()
	check := func(wantReview, wantCI int) {
		t.Helper()
		var batch outcome.MergeBatch
		if err := p.appendTo(&batch, p.MergedAt); err != nil {
			t.Fatal(err)
		}
		m := batch.Merges[0]
		if m.RebaseRounds != nil {
			t.Fatal("inferred a rebase")
		}
		if wantReview < 0 {
			if m.ReviewRounds != nil || m.CIFixRounds != nil {
				t.Fatal("counted partial checks")
			}
		} else if m.ReviewRounds == nil || *m.ReviewRounds != wantReview || m.CIFixRounds == nil || *m.CIFixRounds != wantCI {
			t.Fatalf("want %d revisions, %d CI fixes, got %+v", wantReview, wantCI, m)
		}
	}
	check(2, 1)
	p.Commits.PageInfo.HasNextPage = true
	check(-1, -1)
	p.Commits.PageInfo.HasNextPage = false
	p.Commits.Nodes[1].Commit.StatusCheckRollup.Contexts.PageInfo.HasNextPage = true
	check(-1, -1)
	p.Commits.Nodes = p.Commits.Nodes[2:]
	check(0, 0)
	c := &p.Commits.Nodes[0].Commit.StatusCheckRollup.Contexts.Nodes[0]
	c.Name = "pr-checks"
	for _, conclusion := range []string{"TIMED_OUT", "STARTUP_FAILURE", "ACTION_REQUIRED", "FAILURE"} {
		c.Conclusion = conclusion
		check(1, 1)
	}
}

func TestFactoryMergeIssuePrecedence(t *testing.T) {
	for _, tc := range []struct{ branch, body, message, want string }{
		{"factory/home-1", "Refs HOME-2", "Closes HOME-3", "HOME-1"},
		{"", "Refs HOME-2", "Resolves HOME-3", "HOME-3"},
		{"", "Fixes: home-4", "Refs HOME-2", "HOME-4"},
		{"", "Refs HOME-2", "", "HOME-2"},
		{"", "", "", "HOME-5"},
	} {
		p := mergePR{Title: "HOME-5", HeadRefName: tc.branch, Body: tc.body, MergedAt: time.Now()}
		p.MergeCommit.Message = tc.message
		p.Author.Login = "jomcgi-factory"
		var batch outcome.MergeBatch
		if err := p.appendTo(&batch, p.MergedAt); err != nil || batch.Merges[0].IssueKey != tc.want {
			t.Errorf("%+v: %+v %v", tc, batch, err)
		}
	}
}

func TestItsaplanListLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A valid JSON prefix must not hide a truncated response.
		fmt.Fprint(w, "[]", strings.Repeat(" ", maxItsaplanListBytes-2))
		if r.URL.Query().Has("extra") {
			fmt.Fprint(w, " ")
		}
	}))
	defer srv.Close()
	c := liveItsaplanREST{BaseURL: srv.URL}
	var rows []itsaplanIssueWire
	const path = "/projects/HOME/issues?limit=500"
	if err := c.doJSON(t.Context(), http.MethodGet, path, nil, &rows); err != nil || rows == nil {
		t.Fatalf("16 MiB list: %v", err)
	}
	if err := c.doJSON(t.Context(), http.MethodGet, path+"&extra=1", nil, &rows); err == nil || !strings.Contains(err.Error(), "exceeds 16777216 bytes") {
		t.Fatalf("oversize list: %v", err)
	}
}
