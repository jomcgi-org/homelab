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
		if r.Header.Get("X-Mesh-Authorization") != "Bearer operator" || json.NewDecoder(r.Body).Decode(&call) != nil || call.Method != "tools/call" {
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
		"http://session-mesh-session-mesh.session-mesh.svc:4000/mcp",
		"http://mesh.ns.svc.cluster.local:4000/mcp",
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
