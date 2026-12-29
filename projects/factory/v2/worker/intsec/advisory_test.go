package intsec_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/intsec"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
)

func applyFinding(t *testing.T, mesh intsec.AreaAdvisoryMessenger, data string) {
	t.Helper()
	store := newMemIntsecArtifacts()
	tracker := &fakeIntsecTracker{issues: map[int64]*intsec.PrivateIntsecIssue{1: {ID: 1, Identifier: "INTSEC-1", Description: "Semgrep finding ID: sast/100\n\n    " + data + "\n"}}, comments: map[int64][]string{}}
	fixes := &fakeHomeFixTracker{byRef: map[string]string{}}
	a := intsec.ApplyActivities{Domain: validDomain(), Artifacts: store, IntsecStore: tracker, HomeFixes: fixes, Advisories: mesh}
	files := []string{"sast/100"}
	sha := store.putVerifiedBundle(t, "turn", intsec.CoverageReport{Status: "complete", TargetFiles: files, InspectedFiles: files}, intsec.TurnResult{TurnID: "turn", FinalText: `INTSEC-TRIAGE {"verdicts":[{"issue":1,"verdict":"real","title":"Harden component checks","note":"INTSEC-1 private exploit https://private.invalid"}]}`})
	for i := 0; i < 2; i++ {
		out, err := a.VerifyAndApplyIntsecPass(context.Background(), intsec.VerifyAndApplyIntsecInput{PassName: schedules.PassIntsecTriage, TurnID: "turn", ManifestSHA256: sha, IssueIDs: []int64{1}, TargetFiles: files})
		if err != nil || out.VerdictsApplied != 1 || len(fixes.created) != 1 {
			t.Fatalf("apply %d: %+v, %v, tickets %d", i, out, err, len(fixes.created))
		}
	}
}

func TestAreaAdvisory(t *testing.T) {
	var mu sync.Mutex
	var areas, targets []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var req struct {
			Method string
			Params struct {
				Name      string
				Arguments struct {
					Topic           struct{ Kind, Key string }
					Target, Payload string
				}
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Method != "tools/call" || r.URL.Path != "/mcp" || r.Header.Get("X-Mesh-Authorization") != "Bearer actor-jwt" {
			t.Errorf("invalid request: %v", err)
		}
		args := req.Params.Arguments
		result := "{}"
		switch req.Params.Name {
		case "attach":
		case "peers":
			if args.Topic.Kind != "area" {
				t.Errorf("topic: %+v", args.Topic)
			}
			areas = append(areas, args.Topic.Key)
			result = `{"peers":[{"zone":"coder","actor_id":"a","state":"parked"},{"zone":"orchestrator","actor_id":"b","state":"attached"},{"zone":"factory_orchestrator","actor_id":"c"},{"zone":"reviewer","actor_id":"d"},{"zone":"coder","actor_id":"e","state":"detached"}]}`
		case "notify":
			if args.Payload != "Review the hardening work in HOME-300 before changing this area. Keep this notice private." {
				t.Errorf("payload: %q", args.Payload)
			}
			targets = append(targets, args.Target)
			if args.Target == "a" {
				w.WriteHeader(503)
				return
			}
		default:
			t.Errorf("unexpected tool %s", req.Params.Name)
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"result":{"structuredContent":%s}}`, result)
	}))
	defer server.Close()
	applyFinding(t, &intsec.MCPAdvisoryMessenger{URL: server.URL + "/mcp"}, `[{"location":"projects/session-mesh/lib/a.go:10"},{"file":"projects/session-mesh/b.go"},{"manifest":"docs/a.md"},{"prefix":"projects/factory"},{"file":"../private/a.go"},{"path":"projects/INTSEC-123/a.go"},{"file":"projects/exploit/a.go"}]`)
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(areas, []string{"projects/session-mesh", "docs", "projects/factory"}) || !slices.Equal(targets, []string{"a", "b", "c"}) {
		t.Fatalf("areas %v, targets %v", areas, targets)
	}
}

func TestAdvisoryEmbargoBeforeTransport(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("unexpected mesh call") }))
	defer server.Close()
	m := &intsec.MCPAdvisoryMessenger{URL: server.URL}
	for _, key := range []string{"INTSEC-52", "HOME-1 exploit", "https://private.invalid", "HOME-1\nPoC: details"} {
		if m.NotifyAreas(context.Background(), []string{"projects/factory"}, key) == nil {
			t.Errorf("accepted %q", key)
		}
	}
	applyFinding(t, m, `{"location":"projects/INTSEC-52/main.go:2","file":"projects/secret/main.go","manifest":"https://private.invalid"}`)
}

func TestAdvisoryFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"structuredContent":{"peers":[]}}}`)
	}))
	defer server.Close()
	const finding = `{"location":"projects/trips/main.go:42"}`
	applyFinding(t, nil, finding)
	mesh := &intsec.MCPAdvisoryMessenger{URL: server.URL}
	applyFinding(t, mesh, finding)
	server.Close()
	applyFinding(t, mesh, finding)
}

func TestAdvisoryAreaLimit(t *testing.T) {
	var rows []string
	for i := 0; i < 12; i++ {
		rows = append(rows, fmt.Sprintf(`{"file":"projects/area%d/main.go"}`, i))
	}
	var got []string
	applyFinding(t, areaRecorder{&got}, "["+strings.Join(rows, ",")+"]")
	if len(got) != 8 {
		t.Fatalf("got areas %v", got)
	}
}

type areaRecorder struct{ areas *[]string }

func (r areaRecorder) NotifyAreas(_ context.Context, areas []string, _ string) error {
	*r.areas = areas
	return nil
}
