package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/outcome"
)

func TestAuditorInternalOnly(t *testing.T) {
	for _, mode := range []string{ModeStandard, ModeIntsec} {
		h := newHarness(t, mode, "", nil)
		if mode == ModeStandard {
			if got := h.do(t, "GET", "/internal/v1/outcome/argo-release", "runner-tok", nil, nil); got.Code != 503 {
				t.Fatalf("missing reader: %d", got.Code)
			}
			h.srv.argoReleases = func(context.Context) (*outcome.ArgoRelease, error) {
				return &outcome.ArgoRelease{Synced: true, Healthy: true}, nil
			}
		}
		for _, path := range []string{"/internal/v1/outcome/argo-release", "/internal/v1/outcome/summary", "/internal/v1/passes/fable/state", "/internal/v1/outcome/escape-scans/next"} {
			for _, tok := range []string{"", h.actorToken(t, "factory-r-homelab", "coder-1", "uid-1"), "runner-tok"} {
				rec := h.do(t, http.MethodGet, path, tok, nil, nil)
				if rec.Code == 200 && strings.HasSuffix(path, "argo-release") {
					var rel outcome.ArgoRelease
					if err := json.Unmarshal(rec.Body.Bytes(), &rel); err != nil || !rel.Synced || !rel.Healthy {
						t.Fatalf("release: %+v %v", rel, err)
					}
				}
				if mode == ModeIntsec && rec.Code != 404 || mode == ModeStandard && tok == "runner-tok" && rec.Code != 200 || mode == ModeStandard && tok != "runner-tok" && rec.Code != 401 && rec.Code != 403 {
					t.Fatalf("%s %s %s %d %s", mode, path, tok, rec.Code, rec.Body.String())
				}
			}
		}
		if mode == ModeIntsec {
			continue
		}
		rec := h.do(t, "POST", "/internal/v1/passes/runs", "runner-tok", []byte(`{"turn_id":"t","pass_name":"fable","status":"skipped:quota","skip_reason":"quota"}`), nil)
		if rec.Code != 200 {
			t.Fatal(rec.Body.String())
		}
		rec = h.do(t, "GET", "/internal/v1/passes/runs/t/receipt", "runner-tok", nil, nil)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "skipped:quota") {
			t.Fatal(rec.Body.String())
		}
		for _, path := range []string{"fix-verdicts?due_before=bad", "metrics/measure?metric=bad", "escape-scans/next?now=bad"} {
			if rec := h.do(t, "GET", "/internal/v1/outcome/"+path, "runner-tok", nil, nil); rec.Code != 400 {
				t.Fatalf("%s %d", path, rec.Code)
			}
		}
	}
}

func TestParseArgoRelease(t *testing.T) {
	const app = `{"spec":{"sources":[{"chart":"factory"},{"ref":"values"}]},
	"status":{"sync":{"status":"Synced"},"health":{"status":"Healthy"},"history":[
	{"revisions":["1.2.4","new"],"deployedAt":"2027-01-02T00:00:00Z"},
	{"sources":[{"ref":"values"},{"chart":"factory"}],"revisions":["old","1.2.3"],"deployedAt":"2027-01-01T00:00:00Z"},
	{"revisions":["wrong"],"deployedAt":"2027-01-03T00:00:00Z"},
	{"revisions":["1.2.5","future"]}]}}`
	rel, err := ParseArgoRelease([]byte(app))
	if err != nil || !rel.Synced || !rel.Healthy || len(rel.History) != 2 || rel.History[0].Revision != "old" || rel.History[0].Chart != "1.2.3" || rel.History[1].Revision != "new" {
		t.Fatalf("release %+v %v", rel, err)
	}
	for _, field := range []string{"Synced", "Healthy"} {
		r, err := ParseArgoRelease([]byte(strings.Replace(app, field, "Unknown", 1)))
		if err != nil || r.Synced && r.Healthy {
			t.Fatalf("unverified release %+v %v", r, err)
		}
	}
	if _, err := ParseArgoRelease([]byte("{")); err == nil {
		t.Fatal("accepted malformed Argo CD response")
	}
	if _, err := New(Config{Mode: ModeIntsec, ArgoReleases: func(context.Context) (*outcome.ArgoRelease, error) { return rel, nil }}); err == nil || !strings.Contains(err.Error(), "Argo CD") {
		t.Fatalf("intsec accepted reader: %v", err)
	}
}

func TestAppliedPassMarksOnlyFrozenEscapes(t *testing.T) {
	h := newHarness(t, ModeStandard, "", nil)
	if _, err := h.roleDB.Exec(`
 INSERT INTO factory_v2.outcome_merge(node_id,repo,branch,pr_number,merge_sha,author_login,is_factory,merged_at)
 VALUES('node','o/r','main',1,'sha','factory',true,now());
 INSERT INTO factory_v2.escaped_defect(node_id,behaviour,fix_sha,fixed_at,subject,paths,rule)
 SELECT 'node',behaviour,'fix',now(),'summary','{}','candidate' FROM unnest(ARRAY['one','two']) AS behaviour`); err != nil {
		t.Fatal(err)
	}
	post := func(run outcome.PassRun) {
		t.Helper()
		raw, err := json.Marshal(run)
		if err != nil {
			t.Fatal(err)
		}
		got := h.do(t, "POST", "/internal/v1/passes/runs", "runner-tok", raw, nil)
		if got.Code != 200 {
			t.Fatalf("receipt %d %s", got.Code, got.Body.String())
		}
	}
	run := outcome.PassRun{TurnID: "t", PassName: "delivery-metrics", Bucket: "day", Status: "staged", Evidence: json.RawMessage(`{"outcome_auditor":{"to_judge":[{"key":"1-one","node_id":"node","behaviour":"one"}]}}`)}
	post(run)
	if rec := h.do(t, "GET", "/internal/v1/outcome/summary?mark_shown=true", "runner-tok", nil, nil); rec.Code != 200 {
		t.Fatal(rec.Body.String())
	}
	var count int
	if err := h.roleDB.QueryRow("SELECT count(shown_at) FROM factory_v2.escaped_defect").Scan(&count); err != nil || count != 0 {
		t.Fatalf("shown while staging: %d %v", count, err)
	}
	run.Status = "completed"
	run.Evidence = nil
	run.ShownEscapeKeys = []string{"1-one", "1-two"}
	post(run)
	var shown string
	if err := h.roleDB.QueryRow("SELECT string_agg(behaviour, ',') FROM factory_v2.escaped_defect WHERE shown_at IS NOT NULL").Scan(&shown); err != nil || shown != "one" {
		t.Fatalf("shown after apply: %q %v", shown, err)
	}
}
