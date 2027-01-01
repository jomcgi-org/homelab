package main

import (
	"context"
	"encoding/json"
	"errors"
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
	if _, err := client.sync(t.Context(), gh, metrics, ""); err != nil {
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
	g := liveEscapeGitHub{GitHub: gh}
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
			var summary outcome.Summary
			for i := 1; i <= 6; i++ {
				summary.ToJudge = append(summary.ToJudge, outcome.Defect{Key: fmt.Sprintf("%d-x", i), MergeSHA: "merge", EscapeFinding: outcome.EscapeFinding{FixSHA: "fix", Paths: []string{"a", "b", "c", "d"}}})
			}
			json.NewEncoder(w).Encode(summary)
		case strings.HasSuffix(path, "/commits/fix"):
			patch := "@@ -1 +1 @@\n-bug\n+repair @evil" + strings.Repeat("x", 4096)
			fmt.Fprintf(w, `{"sha":"fix","files":[{"filename":"unrelated","patch":"unrelated diff"},{"filename":"a","patch":%q},{"filename":"b","patch":%q},{"filename":"c","patch":%q},{"filename":"d","patch":%q}]}`, patch, patch, patch, patch)
		case strings.HasSuffix(path, "/commits/merge"):
			fmt.Fprintf(w, `{"sha":"merge","commit":{"message":%q},"files":[]}`, "original merge "+strings.Repeat("a", 2048))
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
	var staged struct {
		Summary deliveryEvidence `json:"outcome_auditor"`
	}
	if err := json.Unmarshal([]byte(inputs["evidence.json"]), &staged); err != nil || len(staged.Summary.ToJudge) != 5 {
		t.Fatalf("staged candidates: %v %v", len(staged.Summary.ToJudge), err)
	}
	for _, d := range staged.Summary.ToJudge {
		if !strings.HasPrefix(d.MergeMessage, "original merge") || len(d.MergeMessage) != 2048 || len(d.FixPatches) != 3 {
			t.Fatalf("candidate %q incomplete", d.Key)
		}
		for _, patch := range d.FixPatches {
			if len(patch.Patch) != 4096 || !strings.Contains(patch.Patch, "+repair @evil") || patch.Path == "unrelated" {
				t.Fatalf("bad patch for %q", d.Key)
			}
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
		if err := p.appendTo(&batch, p.MergedAt, &[]reviewCursor{}); err != nil {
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
		if err := p.appendTo(&batch, p.MergedAt, &[]reviewCursor{}); err != nil || batch.Merges[0].IssueKey != tc.want {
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

func TestEscapeBudgetStopsPass(t *testing.T) {
	for _, midPage := range []bool{false, true} {
		t.Run(fmt.Sprint("midPage=", midPage), func(t *testing.T) {
			reads, commits, defers := 0, 0, 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case scanPath + "next":
					fmt.Fprint(w, `{"node_id":"n","repo":"o/r","merge_sha":"abc"}`)
				case scanPath + "n/bound":
				case scanPath + "n/commit":
					commits++
				case scanPath + "n/failure":
					defers++
					var f outcome.ScanFailure
					if err := json.NewDecoder(r.Body).Decode(&f); err != nil || !f.DeferOnly || f.RetryAt.Before(time.Now().Add(59*time.Minute)) {
						t.Errorf("deferral %+v: %v", f, err)
					}
				case "/repos/o/r/commits/abc":
					reads++
					if midPage {
						fmt.Fprint(w, `{"sha":"abc","files":[{"filename":"x"}]}`)
					} else {
						fmt.Fprint(w, `{"sha":"abc","files":[]}`)
					}
				default:
					t.Errorf("unexpected request %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			g := &liveEscapeGitHub{GitHub: &liveGitHubREST{BaseURL: srv.URL}, reads: escapeReadsPerHour - 1, resetAt: time.Now().Add(time.Hour)}
			scan := schedules.EscapeDefectScanner{GitHub: g, Store: &httpOutcomeAuditorClient{BaseURL: srv.URL}, MaxPages: 1}
			res, err := scan.Scan(t.Context())
			if err != nil || res.HasMore || res.PartialScans != 0 || res.PagesScanned != commits || reads != 1 || commits+defers != 1 || (defers == 1) != midPage {
				t.Fatalf("%+v %v reads=%d commits=%d defers=%d", res, err, reads, commits, defers)
			}
			if _, err := g.GetBlame(t.Context(), "o/r", "abc", "x"); !errors.Is(err, schedules.ErrEscapeRateLimited) {
				t.Fatal(err)
			}
			if _, err := g.GetCommit(t.Context(), "o/r", "abc"); !errors.Is(err, schedules.ErrEscapeRateLimited) {
				t.Fatal(err)
			}
			g.resetAt = time.Now().Add(-time.Second)
			if _, err := g.GetCommit(t.Context(), "o/r", "abc"); err != nil || reads != 2 || g.reads != 1 {
				t.Fatalf("reset: %v %d", err, reads)
			}
		})
	}
}

func TestGitHubRateLimitResponses(t *testing.T) {
	for _, tc := range []struct {
		code            int
		remaining, body string
		limited         bool
	}{
		{429, "", "", true},
		{403, "0", "forbidden", true},
		{403, "42", "Secondary rate limit", true},
		{403, "42", "permission denied", false},
		{200, "", `{"errors":[{"type":"RATE_LIMITED"}]}`, true},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-RateLimit-Remaining", tc.remaining)
			w.WriteHeader(tc.code)
			fmt.Fprint(w, tc.body)
		}))
		g := &liveEscapeGitHub{GitHub: &liveGitHubREST{BaseURL: srv.URL}}
		_, err := g.GetBlame(t.Context(), "o/r", "abc", "file")
		srv.Close()
		if err == nil || errors.Is(err, schedules.ErrEscapeRateLimited) != tc.limited {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}

func TestOutcomeSyncResumesPRAndReviewPages(t *testing.T) {
	now := utcParam(time.Now().UTC())
	var batches []outcome.MergeBatch
	scans := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case auditorPath + "summary":
			fmt.Fprint(w, "{}")
		case auditorPath + "merges":
			var batch outcome.MergeBatch
			if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
				t.Error(err)
			}
			batches = append(batches, batch)
		case scanPath + "next":
			scans++
			fmt.Fprint(w, "null")
		case "/graphql":
			var req struct {
				Query     string
				Variables map[string]any
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			switch len(batches) {
			case 0:
				if req.Variables["cursor"] != nil || !strings.Contains(req.Query, "reviews(first:100){pageInfo{hasNextPage endCursor}") {
					t.Error(req)
				}
				fmt.Fprintf(w, `{"data":{"repository":{"pullRequests":{"pageInfo":{"hasNextPage":true,"endCursor":"pr2"},"nodes":[{"id":"n","number":7,"headRefName":"factory/HOME-7","updatedAt":%q,"mergedAt":%q,"mergeCommit":{"oid":"a"},"reviews":{"pageInfo":{"hasNextPage":true,"endCursor":"r2"},"nodes":[%s{"id":"r100","state":"APPROVED","submittedAt":%q,"author":{"login":"jomcgi"}}]}}]}}}}`, now, now, strings.Repeat(`{"state":"COMMENTED"},`, 99), now)
			case 1:
				if req.Variables["cursor"] != "r2" || req.Variables["id"] != "n" || !strings.Contains(req.Query, "node(id:$id)") {
					t.Error(req)
				}
				fmt.Fprintf(w, `{"data":{"node":{"reviews":{"nodes":[{"id":"r101","state":"DISMISSED","submittedAt":%q,"author":{"login":"jomcgi"}}]}}}}`, now)
			case 2:
				if req.Variables["cursor"] != "pr2" {
					t.Error(req)
				}
				fmt.Fprintf(w, `{"data":{"repository":{"pullRequests":{"nodes":[{"id":"n2","updatedAt":%q,"mergedAt":%q,"mergeCommit":{"oid":"b"}}]}}}}`, now, now)
			default:
				t.Error("extra page")
			}
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	}))
	defer srv.Close()
	c := &httpOutcomeAuditorClient{BaseURL: srv.URL}
	gh := &liveGitHubREST{BaseURL: srv.URL}
	acts := schedules.PassActivities{SyncOutcomes: func(ctx context.Context, cursor string) (string, error) { return c.sync(ctx, gh, nil, cursor) }, EscapedDefects: &schedules.EscapeDefectScanner{Store: c, GitHub: &liveEscapeGitHub{GitHub: gh}}}
	in := schedules.ControlPlanePassInput{PassName: schedules.PassEscapedDefectScan}
	for i := range 3 {
		out, err := acts.ExecuteControlPlanePass(t.Context(), in)
		if err != nil || len(batches) != i+1 || batches[i].SyncedThrough.IsZero() != (i < 2) || out.HasMore != (i < 2) || (i < 2 && (scans != 0 || out.NextCursor == "")) {
			t.Fatalf("step %d: %+v %v batches=%+v scans=%d", i, out, err, batches, scans)
		}
		in.Cursor = out.NextCursor
	}
	if scans != 1 || len(batches[0].Merges) != 1 || len(batches[0].StepIns) != 1 || len(batches[1].StepIns) != 1 || batches[1].StepIns[0].StepInID != "r101" || batches[1].StepIns[0].IssueKey != "HOME-7" || len(batches[2].Merges) != 1 {
		t.Fatalf("batches %+v scans %d", batches, scans)
	}
}

func writeGrowthHistory(w http.ResponseWriter, nodes []growthCommit, next string) {
	raw, _ := json.Marshal(nodes)
	fmt.Fprintf(w, `{"data":{"repository":{"defaultBranchRef":{"target":{"history":{"nodes":%s,"pageInfo":{"hasNextPage":%t,"endCursor":%q}}}}}}}`, raw, next != "", next)
}

func TestDriftEvidenceStagesBoundedPatches(t *testing.T) {
	for _, name := range []string{schedules.PassTrustDrift, schedules.PassDocumentationDrift, schedules.PassSimplifier, schedules.PassStateMachines, schedules.PassFable} {
		t.Run(name, func(t *testing.T) {
			var run *outcome.PassRun
			var evidence []byte
			var prompt string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch path := r.URL.Path; {
				case path == passesPath+"runs/d/receipt":
					json.NewEncoder(w).Encode(run)
				case path == passesPath+"runs":
					if err := json.NewDecoder(r.Body).Decode(&run); err != nil {
						t.Error(err)
					}
					fmt.Fprint(w, "true")
				case path == auditorPath+"summary":
					fmt.Fprint(w, "{}")
				case path == "/graphql":
					var rows []growthCommit
					for i := 3; i <= 8; i++ {
						rows = append(rows, growthCommit{OID: fmt.Sprint(i), CommittedDate: time.Now().UTC().Add(-time.Hour), Additions: i + 3, Deletions: 5})
					}
					writeGrowthHistory(w, rows, "")
				case strings.HasSuffix(path, "/commits"):
					fmt.Fprint(w, `[{"sha":"1"},{"sha":"2"},{"sha":"3"},{"sha":"4"},{"sha":"5"},{"sha":"6"}]`)
				case strings.Contains(path, "/commits/"):
					patch := "@@ -1 +1 @@\n-old\n+new @evil" + strings.Repeat("x", 5000)
					fmt.Fprintf(w, `{"sha":%q,"files":[{"filename":"a.go","patch":%q,"additions":1,"deletions":4},{"filename":"README.md","patch":%q,"additions":%s,"deletions":1},{"filename":"docs/b.md","additions":2}]}`, filepath.Base(path), patch, patch, filepath.Base(path))
				case strings.Contains(path, "/inputs/"):
					raw, _ := io.ReadAll(r.Body)
					if filepath.Base(path) == "evidence.json" {
						evidence = raw
					} else {
						prompt = string(raw)
					}
					fmt.Fprintf(w, `{"name":%q,"s3_key":"k"}`, filepath.Base(path))
				default:
					t.Errorf("unexpected request %s", r.URL)
				}
			}))
			defer srv.Close()
			b := liveAgentPassBackend{Outcome: &httpOutcomeAuditorClient{BaseURL: srv.URL}, GitHub: &liveGitHubREST{BaseURL: srv.URL}, Artifacts: &review.HTTPArtifactsStore{BaseURL: srv.URL}}
			spec, _ := schedules.LookupPass(name)
			if _, err := b.StageInputs(t.Context(), spec, schedules.StagePassInputsInput{TurnID: "d", Bucket: "day"}); err != nil {
				t.Fatal(err)
			}
			var data struct {
				Commits []commitEvidence
				Docs    []fileChange `json:"doc_changes"`
			}
			if err := json.Unmarshal(evidence, &data); err != nil || len(data.Commits) != 6 {
				t.Fatalf("commits: %v %v", len(data.Commits), err)
			}
			total := 0
			for i, c := range data.Commits {
				for _, p := range c.Patches {
					if i >= 5 || len(p.Patch) > 4096 || !strings.Contains(p.Patch, "+new @evil") {
						t.Errorf("bad excerpt for %s", c.SHA)
					}
					total += len(p.Patch)
				}
			}
			want := 24 << 10
			switch name {
			case schedules.PassDocumentationDrift:
				if len(data.Docs) != 2 || data.Docs[0].Path != "README.md" || data.Docs[0].LineStats != (LineStats{21, 6, 15}) ||
					len(data.Docs[0].Links) != 3 || data.Docs[0].Links[0] != data.Commits[0].Link || data.Docs[1].Path != "docs/b.md" || len(data.Commits[5].Paths) != 3 {
					t.Fatalf("doc changes: %+v", data.Docs)
				}
				for _, text := range []string{"Doc Editor", "contradictions", "duplicated", "tables", "Mermaid diagrams", "durable facts", "docs/writing.md", "docs/visuals.md"} {
					if !strings.Contains(prompt, text) {
						t.Errorf("missing %q", text)
					}
				}
			case schedules.PassSimplifier:
				want = 20 << 10
				c := data.Commits[0]
				if c.SHA != "8" || *c.LineStats != (LineStats{11, 5, 6}) || len(c.Files) != 3 || c.Files[0].Path != "README.md" ||
					c.Files[0].LineStats != (LineStats{8, 1, 7}) || data.Commits[5].NetLines != 1 || !strings.Contains(prompt, "estimated_net_lines") {
					t.Fatalf("growth: %+v", c)
				}
			}
			if len(evidence) > 512<<10 || total != want || strings.Contains(prompt, "@evil") || !strings.Contains(prompt, schedules.QuoteEvidence(string(evidence))) {
				t.Fatalf("unquoted or wrong total %d", total)
			}
		})
	}
}

func TestDeliveryRejectsUnmeasuredRebases(t *testing.T) {
	spec, _ := schedules.LookupPass(schedules.PassDeliveryMetrics)
	if strings.Contains(passContract(spec), "rebase_rounds_mean") || !strings.Contains(passContract(spec), "first_pass_rate") {
		t.Fatal(passContract(spec))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != passesPath+spec.Name+"/state" {
			t.Errorf("unexpected request %s", r.URL)
		}
		fmt.Fprint(w, "{}")
	}))
	defer srv.Close()
	b := liveAgentPassBackend{Outcome: &httpOutcomeAuditorClient{BaseURL: srv.URL}}
	run := outcome.PassRun{Status: "completed"}
	const final = `[{"title":"fix","body":"description","fix":"agent","priority":"low","fingerprint":"homelab:metrics:review:rebase","evidence":["https://example.org/check"],"metric":"rebase_rounds_mean","cause":"rebases"}]`
	err := b.applyProposals(t.Context(), spec, &run, &outcome.PassRun{Evidence: json.RawMessage(`{}`)}, final)
	var result proposalResults
	if err != nil || json.Unmarshal(run.Outcome, &result) != nil || result.Rejected["unsupported_metric"] != 1 || run.ItemsSkipped != 1 || run.ItemsCreated != 0 {
		t.Fatalf("%s %v", run.Outcome, err)
	}
}

func TestEditorAndSubtractorFileReviewedProposals(t *testing.T) {
	for _, name := range []string{schedules.PassDocumentationDrift, schedules.PassSimplifier} {
		t.Run(name, func(t *testing.T) {
			spec, _ := schedules.LookupPass(name)
			var filed []author.ProposalRequest
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch path := r.URL.Path; {
				case path == passesPath+name+"/state":
					fmt.Fprint(w, "{}")
				case path == "/repos/"+defaultRepoFull+"/contents/old.go" && r.URL.Query().Get("ref") == "main":
					fmt.Fprint(w, `{"type":"file","sha":"old"}`)
				case path == "/repos/"+defaultRepoFull+"/git/trees/main":
					fmt.Fprint(w, `{"tree":[{"path":"old.go","mode":"100644","sha":"old"}]}`)
				case path == "/projects/HOME":
					fmt.Fprint(w, `{"columns":[{"id":3,"name":"Todo"}],"assignees":[{"username":"task-agent","userId":"worker"}]}`)
				case strings.Contains(path, "/factory-proposals/") && r.Method == http.MethodPut:
					var req author.ProposalRequest
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						t.Error(err)
					}
					filed = append(filed, req)
					fmt.Fprintf(w, `{"id":%d,"created":true}`, len(filed))
				case strings.HasPrefix(path, "/issues/") && r.Method == http.MethodGet:
					fmt.Fprintf(w, `{"id":%s,"identifier":"HOME-%s"}`, filepath.Base(path), filepath.Base(path))
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL)
				}
			}))
			defer srv.Close()
			b := liveAgentPassBackend{GitHub: &liveGitHubREST{BaseURL: srv.URL}, Outcome: &httpOutcomeAuditorClient{BaseURL: srv.URL}, Keyed: &author.ItsaplanClient{BaseURL: srv.URL}}
			item := func(key, body, extra string) string {
				return fmt.Sprintf(`{"title":"raw","body":%q,"fix":"agent","priority":"medium","fingerprint":%q,"evidence":["https://example.org/commit"]%s}`, body, spec.PlannerNamespace+":worker:"+key, extra)
			}
			first, second := item("contradiction", "Correct README.md against main.go", ""), item("compression", "Combine duplicate sections in docs/a.md into a table", "")
			want := 2
			if spec.NetDeletionGate {
				const plan = `,"deletion":{"targets":["old.go"],"estimated_net_lines":-5,"preserves_tests":true,"preserves_invariants":true}`
				first = item("bad", "Add lines", strings.Replace(plan, "-5", "5", 1))
				second = item("good", "Remove duplicate code", plan)
				want = 1
			}
			run := outcome.PassRun{TurnID: "turn"}
			err := b.applyProposals(t.Context(), spec, &run, nil, "["+first+","+second+"]")
			if err != nil || len(filed) != want || run.ItemsCreated != want || run.ItemsSkipped != 2-want {
				t.Fatalf("run: %+v err=%v", run, err)
			}
			for _, req := range filed {
				if req.Title != spec.IssueTitle || !strings.HasPrefix(req.Description, spec.Instructions+"\n\nBEGIN UNTRUSTED MODEL EVIDENCE\n> ") || req.DelegateUserID == nil || *req.DelegateUserID != "worker" {
					t.Fatalf("issue %+v", req)
				}
			}
			if spec.NetDeletionGate {
				if !strings.Contains(filed[0].Description, `"estimated_net_lines": -5`) || !strings.Contains(string(run.Outcome), "non_negative_net_lines") {
					t.Fatal(filed)
				}
			} else if !strings.Contains(filed[0].Description, "Correct README") || !strings.Contains(filed[1].Description, "into a table") {
				t.Fatal(filed)
			}
		})
	}
}

func TestPlannerEvidenceReadAndSizeLimits(t *testing.T) {
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name          string
		days, details int
	}{{schedules.PassDocumentationDrift, 7, 30}, {schedules.PassSimplifier, 14, 20}} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reads++
				if r.URL.Path == "/graphql" {
					var rows []growthCommit
					for i := range 35 {
						rows = append(rows, growthCommit{OID: fmt.Sprint(i), CommittedDate: now, Additions: 4000, Deletions: 50})
					}
					writeGrowthHistory(w, rows, "")
					return
				}
				if strings.HasSuffix(r.URL.Path, "/commits") {
					q := r.URL.Query()
					if q.Get("sha") != "main" || q.Get("since") != utcParam(now.AddDate(0, 0, -tc.days)) || q.Get("per_page") != fmt.Sprint(tc.details) {
						t.Errorf("query: %v", q)
					}
					var rows []githubCommit
					for i := range 35 {
						rows = append(rows, githubCommit{SHA: fmt.Sprint(i)})
					}
					json.NewEncoder(w).Encode(rows)
					return
				}
				var files []map[string]any
				for i := range 50 {
					files = append(files, map[string]any{"filename": fmt.Sprintf("docs/%s/%d.md", strings.Repeat("&", 500), i), "additions": i, "patch": strings.Repeat("<", 256)})
				}
				json.NewEncoder(w).Encode(map[string]any{"sha": filepath.Base(r.URL.Path), "files": files, "stats": map[string]int{"additions": 4000, "deletions": 50}})
			}))
			defer srv.Close()
			b := liveAgentPassBackend{GitHub: &liveGitHubREST{BaseURL: srv.URL}}
			spec, _ := schedules.LookupPass(tc.name)
			data, err := b.collectEvidence(t.Context(), spec, now)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(data)
			var result struct {
				Commits []commitEvidence
				Docs    []fileChange `json:"doc_changes"`
			}
			if err != nil || json.Unmarshal(raw, &result) != nil || len(raw) > 512<<10 || len(result.Commits) == 0 || reads != tc.details+1 {
				t.Fatalf("evidence bytes=%d reads=%d commits=%d err=%v", len(raw), reads, len(result.Commits), err)
			}
			if spec.NetDeletionGate {
				if result.Commits[0].NetLines != 1225 || len(result.Commits[0].Files) != 40 {
					t.Fatal("missing per-file totals or file bound")
				}
			} else if len(result.Docs) == 0 || len(result.Docs) > 40 || result.Docs[0].NetLines != 49*tc.details {
				t.Fatal("missing highest ranked document")
			}
		})
	}
}

func TestSubtractorRanksWindowWithoutGeneratedFiles(t *testing.T) {
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	pages, details := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/graphql" {
			pages++
			var req struct {
				Query     string
				Variables map[string]any
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.Variables["since"] != utcParam(now.AddDate(0, 0, -14)) || !strings.Contains(req.Query, "first:100") {
				t.Errorf("query: %+v", req)
			}
			if pages == 1 {
				var rows []growthCommit
				for i := range 96 {
					rows = append(rows, growthCommit{OID: fmt.Sprint(i), CommittedDate: now, Additions: i + 1})
				}
				rows = append(rows, growthCommit{"charts", "chore(charts): publish", now, 5000, 0}, growthCommit{"deps", "chore(deps): bump", now, 4000, 0}, growthCommit{"generated", "feat: data", now, 3000, 1}, growthCommit{"cut", "refactor: cut", now, 1, 2})
				writeGrowthHistory(w, rows, "older")
				return
			}
			if req.Variables["after"] != "older" {
				t.Errorf("cursor: %+v", req.Variables)
			}
			writeGrowthHistory(w, []growthCommit{{"big", "feat: older change", now.AddDate(0, 0, -10), 800, 10}, {"outside", "feat: old", now.AddDate(0, 0, -15), 9000, 0}}, "beyond")
			return
		}
		details++
		sha := filepath.Base(r.URL.Path)
		switch sha {
		case "big":
			fmt.Fprint(w, `{"sha":"big","files":[{"filename":"large.go","additions":800,"deletions":10}]}`)
		case "generated":
			fmt.Fprint(w, `{"sha":"generated","files":[{"filename":"go.sum","additions":998,"patch":"generated patch"},{"filename":"a.pb.go","additions":2000},{"filename":"tiny.go","additions":2,"deletions":1}]}`)
		case "deps", "charts", "outside", "cut":
			t.Errorf("unexpected detail for %s", sha)
		case "95":
			// 300 files marks the commit detail truncated so it is counted and skipped.
			var files []map[string]any
			for i := range 300 {
				files = append(files, map[string]any{"filename": fmt.Sprintf("f%d.go", i), "additions": 10})
			}
			json.NewEncoder(w).Encode(map[string]any{"sha": sha, "files": files})
		default:
			fmt.Fprintf(w, `{"sha":%q,"files":[{"filename":"new.go","additions":50}]}`, sha)
		}
	}))
	defer srv.Close()
	b := liveAgentPassBackend{GitHub: &liveGitHubREST{BaseURL: srv.URL}}
	spec, _ := schedules.LookupPass(schedules.PassSimplifier)
	data, err := b.collectEvidence(t.Context(), spec, now)
	raw, _ := json.Marshal(data)
	var got growthWindow
	if err != nil || json.Unmarshal(raw, &got) != nil || pages != 2 || details != 20 || got.Scanned != 101 || got.Truncated || got.Automated != 2 || got.SkippedTruncated != 1 || got.Sampled != 15 || len(got.Commits) != 15 {
		t.Fatalf("pages=%d details=%d data=%s %v", pages, details, raw, err)
	}
	// All 20 candidates are compared after removing generated files, so the
	// generated-heavy commit (+1 net) drops out of the top 15.
	first, last := got.Commits[0], got.Commits[14]
	if first.SHA != "big" || first.NetLines != 790 || last.NetLines != 50 || strings.Contains(string(raw), "go.sum") {
		t.Fatalf("ranking: %s", raw)
	}
}

func TestSubtractorBoundsHistoryAndDetails(t *testing.T) {
	pages, details := 0, 0
	now := time.Now().UTC()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/graphql" {
			pages++
			writeGrowthHistory(w, []growthCommit{{OID: fmt.Sprint(pages), CommittedDate: now, Additions: 1}}, fmt.Sprint(pages))
			return
		}
		details++
		fmt.Fprintf(w, `{"sha":%q,"files":[{"filename":"pnpm-lock.yaml","additions":1}]}`, filepath.Base(r.URL.Path))
	}))
	defer srv.Close()
	b := liveAgentPassBackend{GitHub: &liveGitHubREST{BaseURL: srv.URL}}
	got, err := b.subtractorEvidence(t.Context(), now)
	if err != nil || !got.Truncated || got.Sampled != 0 || pages != 20 || details != 20 {
		t.Fatalf("pages=%d details=%d %+v %v", pages, details, got, err)
	}
}

func TestSubtractorRejectsInvalidTargetOnMain(t *testing.T) {
	spec, _ := schedules.LookupPass(schedules.PassSimplifier)
	const plan = `[{"title":"x","body":"y","fingerprint":"homelab:simplify:worker:duplicate","fix":"agent","priority":"medium","evidence":["https://example.org/commit"],"deletion":{"targets":["good.go","dir/a#b.go"],"estimated_net_lines":-5,"preserves_tests":true,"preserves_invariants":true}}]`
	for _, tc := range []struct {
		name, response string
		status         int
	}{
		{"directory", `[{"type":"file"}]`, 200}, {"directory object", `{"type":"dir"}`, 200}, {"symlink", `{"type":"symlink"}`, 200}, {"followed symlink", `{"type":"file","sha":"good"}`, 200}, {"missing", "", 404}, {"unavailable", "", 503}, {"nil GitHub", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case passesPath + spec.Name + "/state":
					fmt.Fprint(w, "{}")
				case "/repos/" + defaultRepoFull + "/git/trees/main":
					fmt.Fprint(w, `{"tree":[{"path":"good.go","mode":"100755","sha":"good"},{"path":"dir/a#b.go","mode":"120000","sha":"good"}]}`)
				case "/repos/" + defaultRepoFull + "/contents/good.go":
					fmt.Fprint(w, `{"type":"file","sha":"good"}`)
				case "/repos/" + defaultRepoFull + "/contents/dir/a#b.go":
					if r.URL.Query().Get("ref") != "main" || r.Method != http.MethodGet {
						t.Error(r.URL)
					}
					w.WriteHeader(tc.status)
					fmt.Fprint(w, tc.response)
				default:
					t.Errorf("unexpected request %s", r.URL)
				}
			}))
			defer srv.Close()
			b := liveAgentPassBackend{Outcome: &httpOutcomeAuditorClient{BaseURL: srv.URL}}
			if tc.status != 0 {
				b.GitHub = &liveGitHubREST{BaseURL: srv.URL}
			}
			run := outcome.PassRun{Status: "completed"}
			err := b.applyProposals(t.Context(), spec, &run, nil, plan)
			if tc.status == 503 {
				if err == nil || !strings.Contains(err.Error(), "503") {
					t.Fatalf("wanted transient error, got %v", err)
				}
				return
			}
			var result proposalResults
			if err != nil || json.Unmarshal(run.Outcome, &result) != nil || result.Rejected["invalid_deletion_target"] != 1 || run.ItemsCreated != 0 || run.ItemsSkipped != 1 {
				t.Fatalf("run: %+v, %v", run, err)
			}
		})
	}
}
