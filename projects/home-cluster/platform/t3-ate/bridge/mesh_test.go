package bridge

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

func TestOperatorMesh(t *testing.T) {
	var ack atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var call struct {
			Method string
			Params struct {
				Name      string
				Arguments map[string]any
			}
		}
		if r.Header.Get("X-Mesh-Authorization") != "Bearer operator" || r.Header.Get("Accept") != "application/json, text/event-stream" || json.NewDecoder(r.Body).Decode(&call) != nil || call.Method != "tools/call" {
			t.Error("bad mesh request")
			w.WriteHeader(400)
			return
		}
		args := call.Params.Arguments
		result := `{}`
		switch call.Params.Name {
		case "attach":
			result = `{"state":"attached"}`
		case "peers":
			result = `{"peers":[{"actor_id":"uid-1","zone":"coder","topics":[{"kind":"issue","key":"HOME-2"},{"kind":"feature","key":"HOME-7"}]}]}`
		case "ask", "notify":
			if args["target"] != "uid-1" || args["payload"] != "hello" {
				t.Errorf("args = %v", args)
			}
			result = `{"msg_id":"sent"}`
			if call.Params.Name == "ask" {
				if args["timeout_s"] != float64(3) {
					t.Errorf("timeout = %v", args)
				}
				result = `{"ask_id":"a"}`
			}
		case "mesh_inbox":
			result = `{"messages":[{"msg_id":"b","payload":"unrelated"},{"msg_id":"a","payload":"answer"}]}`
		case "ack":
			ids := args["msg_ids"].([]any)
			ack.Store(len(ids) == 1 && ids[0] == "a")
		default:
			t.Errorf("unexpected tool %s", call.Params.Name)
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"structuredContent":` + result + `}}`))
	}))
	defer server.Close()
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/token", []byte("operator\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/ca", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	client, err := NewMeshClient(server.URL, dir+"/token", dir+"/ca")
	if err != nil {
		t.Fatal(err)
	}
	space, name, _ := strings.Cut(coderActor, "/")
	art := coderTurn(true)
	art.events = []protocol.TurnEvent{{Type: protocol.EventText, Text: "live"}, {Type: protocol.EventDone, StopReason: protocol.StopEndTurn}}
	svc := turnService(t, art, &fakeAte{actors: map[string][]protocol.ActorInfo{space: {{Atespace: space, Name: name, UID: "uid-1", State: "SUSPENDED"}}}})
	svc.Mesh = client
	listed, err := svc.ListActors(t.Context(), space)
	if err != nil || len(listed.Actors) != 1 {
		t.Fatalf("list = %+v, %v", listed, err)
	}
	if a := listed.Actors[0]; a.FeatureKey != "HOME-7" || !a.Parked || a.Zone != "coder" {
		t.Errorf("actor = %+v", a)
	}
	for _, mode := range []string{"ask", "notify"} {
		r := httptest.NewRequest("POST", "/v1/actors/"+coderActor+"/message", strings.NewReader(`{"message":"hello","mode":"`+mode+`","timeout_ms":2500}`))
		w := httptest.NewRecorder()
		Handler(svc).ServeHTTP(w, r)
		body := w.Body.String()
		if w.Code != 200 || !strings.Contains(body, "live") || strings.Contains(body, "unrelated") || strings.Count(body, `"type":"done"`) != 1 || strings.Contains(body, "answer") != (mode == "ask") {
			t.Errorf("%s: %d %s", mode, w.Code, body)
		}
	}
	if !ack.Load() {
		t.Error("did not acknowledge only the matching reply")
	}
	server.Close()
	if list, err := svc.ListActors(t.Context(), space); err != nil || len(list.Actors) != 1 {
		t.Errorf("mesh outage: %+v, %v", list, err)
	}
}

func TestMeshBoundaries(t *testing.T) {
	svc := turnService(t, coderTurn(true), &fakeAte{})
	for target, status := range map[string]int{coderActor: 503, "t3-operator/test": 403, "factory-r-homelab/seed-0": 403, "factory-intsec/test": 403} {
		w := httptest.NewRecorder()
		Handler(svc).ServeHTTP(w, httptest.NewRequest("POST", "/v1/actors/"+target+"/message", strings.NewReader(`{"mode":"ask","message":"hello"}`)))
		if w.Code != status {
			t.Errorf("%s: got %d, want %d", target, w.Code, status)
		}
	}
	if _, err := NewMeshClient("http://mesh/mcp", "token", ""); err == nil {
		t.Error("accepted plaintext operator endpoint")
	}
}

func TestMeshEndpoints(t *testing.T) {
	for _, endpoint := range []string{
		"https://mesh.example/mcp", "http://localhost/mcp",
		"http://127.0.0.1:4000/mcp",
		"http://session-mesh-session-mesh.session-mesh.svc:4000/mcp",
	} {
		if _, err := NewMeshClient(endpoint, "token", ""); err != nil {
			t.Errorf("%s: %v", endpoint, err)
		}
	}
	for _, tc := range []struct{ endpoint, token, ca string }{
		{"http://mesh.example/mcp", "token", ""},
		{"http://mesh.ns.svc.example/mcp", "token", ""},
		{"http://localhost.example/mcp", "token", ""},
		{"http://user@mesh.ns.svc/mcp", "token", ""},
		{"http://mesh.ns.svc/mcp", "", ""},
		{"http://mesh.ns.svc/mcp", "token", "ca"},
		{"ftp://mesh.ns.svc/mcp", "token", ""},
	} {
		if _, err := NewMeshClient(tc.endpoint, tc.token, tc.ca); err == nil {
			t.Errorf("accepted %+v", tc)
		}
	}
}

func TestMeshHTTPRotatesTokenAndRefusesRedirects(t *testing.T) {
	tokenFile := t.TempDir() + "/token"
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n > 2 || r.URL.Path != "/mcp" {
			t.Error("followed redirect")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		want := []string{"Bearer first", "Bearer second"}[n-1]
		if r.Header.Get("X-Mesh-Authorization") != want || r.Header.Get("Authorization") != "" {
			t.Error("wrong mesh credential")
		}
		if n == 2 {
			http.Redirect(w, r, "/redirect", http.StatusTemporaryRedirect)
			return
		}
		_, _ = w.Write([]byte(`{"result":{"structuredContent":{}}}`))
	}))
	defer server.Close()
	client, err := NewMeshClient(server.URL+"/mcp", tokenFile, "")
	if err != nil {
		t.Fatal(err)
	}
	for i, token := range []string{"first", "second"} {
		if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := client.call(t.Context(), "attach", map[string]any{})
		if (i == 0 && err != nil) || (i == 1 && err != ErrUnavailable) {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if calls.Load() != 2 {
		t.Errorf("got %d calls", calls.Load())
	}
}

func TestMeshDecodesJSONAndEventStreams(t *testing.T) {
	const (
		answer = `{"jsonrpc":"2.0","id":1,"result":{"structuredContent":{"ask_id":"a"}}}`
		notice = "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n"
		events = "text/event-stream; charset=utf-8"
	)
	for name, tc := range map[string]struct {
		kind, body string
		ok         bool
	}{
		"json":              {"application/json; charset=utf-8", answer, true},
		"no content type":   {"", answer, true},
		"event":             {events, "event: message\ndata: " + answer + "\n\n", true},
		"after a notice":    {events, ": ping\n\n" + notice + "id: 2\ndata:" + answer + "\n\n", true},
		"split over lines":      {events, "data: {\"id\":1,\"result\":\r\ndata: {\"structuredContent\":{\"ask_id\":\"a\"}}}\r\n\r\n", true},
		"wrong id skipped":      {events, "data: {\"id\":2,\"result\":{\"structuredContent\":{\"ask_id\":\"wrong\"}}}\n\ndata: " + answer + "\n\n", true},
		"only wrong id":         {events, "data: {\"id\":2,\"result\":{\"structuredContent\":{\"ask_id\":\"wrong\"}}}\n\n", false},
		"unterminated event":    {events, "data: " + answer, false},
		"event with error":      {events, "data: {\"id\":1,\"error\":{\"code\":-32600}}\n\n", false},
		"tool error":            {events, "data: {\"id\":1,\"result\":{\"isError\":true,\"structuredContent\":{}}}\n\n", false},
		"no answer":         {events, notice, false},
		"not a JSON answer": {"text/html", "<html>", false},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("Accept"); got != "application/json, text/event-stream" {
					t.Errorf("Accept = %q", got)
				}
				if tc.kind != "" {
					w.Header().Set("Content-Type", tc.kind)
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			token := t.TempDir() + "/token"
			if err := os.WriteFile(token, []byte("operator"), 0o600); err != nil {
				t.Fatal(err)
			}
			client, err := NewMeshClient(server.URL, token, "")
			if err != nil {
				t.Fatal(err)
			}
			got, err := client.call(t.Context(), "ask", nil)
			if tc.ok && (err != nil || got.AskID != "a") || !tc.ok && err != ErrUnavailable {
				t.Errorf("got %+v, %v", got, err)
			}
		})
	}
	t.Run("streaming sse returns before eof", func(t *testing.T) {
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", events)
			_, _ = w.Write([]byte("event: message\ndata: " + answer + "\n\n"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		defer func() {
			close(release)
			server.Close()
		}()
		token := t.TempDir() + "/token"
		if err := os.WriteFile(token, []byte("operator"), 0o600); err != nil {
			t.Fatal(err)
		}
		client, err := NewMeshClient(server.URL, token, "")
		if err != nil {
			t.Fatal(err)
		}
		got, err := client.call(t.Context(), "ask", nil)
		if err != nil || got.AskID != "a" {
			t.Errorf("got %+v, %v", got, err)
		}
	})
}

// The list and the detail of an actor name its feature also without the mesh.
func TestFeatureOfAnActorWithoutATopic(t *testing.T) {
	const coders, reviewers = "factory-r-homelab", "factory-r-homelab-review"
	for _, tc := range []struct{ space, workflow, turn, want string }{
		{protocol.OrchestratorSpace, "feature/homelab/HOME/HOME-2511", "t", "HOME-2511"},
		{protocol.OrchestratorSpace, "", "feature-HOME-HOME-2511-01a2c28b-t5.feature.HOME-2511", "HOME-2511"},
		{protocol.OrchestratorSpace, "", "feature-HOME-HOME-2511-01a2c28b-t5", "HOME-2511"},
		{coders, "wi/homelab/HOME/HOME-12", "wi-HOME-HOME-12-01a2c28b-t1.feature.HOME-2511.wi.HOME-12", "HOME-2511"},
		{reviewers, "", "prepush-HOME-HOME-12-01a2c28b-t1-r1.feature.HOME-2511.wi.HOME-12", "HOME-2511"},
		{coders, "wi/homelab/HOME/HOME-12", "wi-HOME-HOME-12-01a2c28b-t1.wi.HOME-12", ""},
		{coders, "", "exp-HOME-2828-381f48be24b2-e1-t2.perf.exp.HOME-2828.explorer.e1", ""},
		{reviewers, "", "pr-review-jomcgi-org-homelab-11294-1a8e7b2e-r5", ""},
		{protocol.OrchestratorSpace, "perf-orchestrator/homelab/HOME", "perf-HOME-01a2c6d4-t1", ""},
		{protocol.FactoryOrchestratorSpace, "factory-orchestrator/homelab", "factory-HOME-01a2c0c5-t33", ""},
		{protocol.FactoryOrchestratorSpace, "feature/homelab/HOME/HOME-2511", "t.feature.HOME-2511", ""},
		{protocol.OrchestratorSpace, "feature/homelab/HOME/HOME-" + strings.Repeat("1", 52), "t", ""},
		{coders, "", "wi-HOME-HOME-12-t1.feature.OTHER-1", ""},
	} {
		t.Run(tc.space+" "+tc.workflow+" "+tc.turn, func(t *testing.T) {
			ref := tc.space + "/turn-1-g1"
			turn := &TurnStatus{}
			turn.Grant.TurnID, turn.Grant.WorkflowID, turn.Grant.State = tc.turn, tc.workflow, "active"
			svc := turnService(t, &fakeArtifacts{turns: map[string]*TurnStatus{ref: turn}}, &fakeAte{actors: map[string][]protocol.ActorInfo{
				tc.space: {{Atespace: tc.space, Name: "turn-1-g1", State: "SUSPENDED"}},
			}})
			actors := []protocol.ActorSummary{{ActorInfo: protocol.ActorInfo{Atespace: tc.space, Name: "turn-1-g1", State: "SUSPENDED"}}}
			svc.addTurns(t.Context(), tc.space, actors)
			svc.enrichActors(t.Context(), actors)
			if a := actors[0]; a.FeatureKey != tc.want || a.TurnID != tc.turn || a.WorkflowID != tc.workflow {
				t.Errorf("listed actor = %+v, want the feature %q", a, tc.want)
			}
			detail := protocol.ActorSummary{ActorInfo: protocol.ActorInfo{Atespace: tc.space, Name: "turn-1-g1"}}
			if addTurn(&detail, turn); detail.FeatureKey != tc.want {
				t.Errorf("feature of the detail = %q, want %q", detail.FeatureKey, tc.want)
			}
		})
	}
}

func TestMeshTopicBeatsTheTurn(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"result":{"structuredContent":{"peers":[
			{"actor_id":"topic","zone":"coder","topics":[{"kind":"feature","key":"HOME-7","title":"Zebra"}]},
			{"actor_id":"other","zone":"orchestrator","topics":[{"kind":"feature","key":"HOME-7","title":"Alpha"}]},
			{"actor_id":"none","zone":"coder","topics":[]},
			{"actor_id":"root","zone":"factory_orchestrator","topics":[{"kind":"feature","key":"HOME-7"}]}]}}}`))
	}))
	defer server.Close()
	token := t.TempDir() + "/token"
	if err := os.WriteFile(token, []byte("operator"), 0o600); err != nil {
		t.Fatal(err)
	}
	client, err := NewMeshClient(server.URL, token, "")
	if err != nil {
		t.Fatal(err)
	}
	row := func(space, uid, turn string) protocol.ActorSummary {
		return protocol.ActorSummary{ActorInfo: protocol.ActorInfo{Atespace: space, Name: "turn-" + uid, UID: uid}, TurnID: turn}
	}
	actors := []protocol.ActorSummary{
		row("factory-r-homelab", "topic", "t.feature.HOME-8.wi.HOME-9"),
		row(protocol.OrchestratorSpace, "other", "t.feature.HOME-7"),
		row("factory-r-homelab", "none", "t.feature.HOME-7.wi.HOME-9"),
		row(protocol.FactoryOrchestratorSpace, "root", "factory-HOME-1-t1"),
	}
	(&Service{Mesh: client}).enrichActors(t.Context(), actors)
	for i, want := range []string{"HOME-7 Alpha", "HOME-7 Alpha", "HOME-7 Alpha", " "} {
		if got := actors[i].FeatureKey + " " + actors[i].FeatureTitle; got != want {
			t.Errorf("%s: feature %q, want %q", actors[i].UID, got, want)
		}
	}
}
