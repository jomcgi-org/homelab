package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/acp"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

func exchange(t *testing.T, cfg acp.ClientConfig, input string) []object {
	t.Helper()
	client, err := acp.NewHTTPClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Serve(context.Background(), client, strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	var replies []object
	for _, line := range strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n") {
		if line == "" {
			continue
		}
		var reply object
		if err := json.Unmarshal([]byte(line), &reply); err != nil || reply["jsonrpc"] != "2.0" {
			t.Fatalf("invalid reply %q: %v", line, err)
		}
		replies = append(replies, reply)
	}
	return replies
}

func TestLifecycle(t *testing.T) {
	cfg := acp.ClientConfig{SocketPath: "unused"}
	if len(exchange(t, cfg, "")) != 0 {
		t.Fatal("reply on EOF")
	}
	for _, version := range []string{"2024-11-05", "2025-03-26"} {
		replies := exchange(t, cfg, fmt.Sprintf(`{"jsonrpc":"2.0","id":"a","method":"initialize","params":{"protocolVersion":%q}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":0,"method":"ping"}
{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, version))
		if len(replies) != 3 || replies[0]["id"] != "a" || replies[1]["id"] != float64(0) || len(replies[1]["result"].(object)) != 0 {
			t.Fatal(replies)
		}
		init := replies[0]["result"].(object)
		info := init["serverInfo"].(object)
		if init["protocolVersion"] != version || info["name"] != "t3-ate-mcp" || info["version"] != "0.1.0" || init["capabilities"].(object)["tools"] == nil {
			t.Fatal(init)
		}
		seen := map[string]bool{}
		for _, entry := range replies[2]["result"].(object)["tools"].([]any) {
			tool := entry.(object)
			name := tool["name"].(string)
			schema := tool["inputSchema"].(object)
			if seen[name] || tool["description"] == "" || schema["type"] != "object" || schema["properties"] == nil || schema["additionalProperties"] != false {
				t.Fatal(tool)
			}
			seen[name] = true
		}
		if len(seen) != 8 {
			t.Fatal(seen)
		}
	}
}

func requestLine(name, args string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`+"\n", name, args)
}

func content(t *testing.T, reply object, wantError bool) string {
	t.Helper()
	result, ok := reply["result"].(object)
	if !ok || result["isError"] != wantError {
		t.Fatal(reply)
	}
	items := result["content"].([]any)
	if len(items) != 1 || items[0].(object)["type"] != "text" {
		t.Fatal(items)
	}
	text := items[0].(object)["text"].(string)
	if !json.Valid([]byte(text)) {
		t.Fatal(text)
	}
	return text
}

func TestTools(t *testing.T) {
	const actor = `"atespace":"a","name":"worker"`
	const actors = `{"actors":[{"atespace":"a","name":"worker","featureKey":"f","role":"coder","parked":true},{"atespace":"a","name":"seed-1","featureKey":"f"},{"atespace":"b","name":"remote","featureKey":"f"},{"atespace":"a","name":"other","featureKey":"g"}]}`
	const done = "data: {\"type\":\"done\",\"stopReason\":\"end_turn\"}\n\n"
	const stream = ": ping\n\ndata: {\"type\":\"text\",\"text\":\"hi \"}\n\ndata: {\"type\":\"text\",\"text\":\"Joe\"}\n\n" + done
	for _, tc := range []struct{ name, args, route, body, response, want, exclude string }{
		{"ate_list_agents", "{}", "GET /v1/agents", "", `{"defaultAgentId":"agent"}`, "agent", ""},
		{"ate_list_actors", "{}", "GET /v1/actors", "", actors, "remote", "seed-"},
		{"ate_list_actors", `{"atespace":"a","feature_key":"f"}`, "GET /v1/actors", "", actors, `"parked": true`, "seed-|other|remote"},
		{"ate_list_actors", `{"include_seeds":true}`, "GET /v1/actors", "", actors, "seed-1", ""},
		{"ate_inspect_actor", "{" + actor + "}", "GET /v1/actors/a/worker", "", `{"name":"worker","role":"coder"}`, "coder", ""},
		{"ate_actor_history", "{" + actor + `,"limit":1}`, "GET /v1/actors/a/worker/history", "", `{"messages":[{"text":"old"},{"text":"latest"}]}`, "latest", "old"},
		{"ate_message_actor", "{" + actor + `,"message":"hello"}`, "POST /v1/actors/a/worker/message", `{"message":"hello","mode":"ask","timeout_ms":60000}`, stream, "hi Joe", ""},
		{"ate_message_actor", "{" + actor + `,"message":"hello"}`, "POST /v1/actors/a/worker/message", `{"message":"hello","mode":"ask","timeout_ms":60000}`, "data: {\"type\":\"started\",\"phase\":\"watching\"}\n\n" + stream, "Joe", "hi "},
		{"ate_message_actor", "{" + actor + `,"message":"go","mode":"notify","timeout_ms":5000}`, "POST /v1/actors/a/worker/message", `{"message":"go","mode":"notify","timeout_ms":5000}`, done, "notify", ""},
		{"ate_control_actor", "{" + actor + `,"action":"suspend","sync":true}`, "POST /v1/actors/a/worker/suspend", `{"mode":"sync"}`, `{"message":"parked"}`, "parked", ""},
		{"ate_control_actor", "{" + actor + `,"action":"suspend"}`, "POST /v1/actors/a/worker/suspend", `{"mode":"async"}`, `{"message":"pending"}`, "pending", ""},
		{"ate_control_actor", "{" + actor + `,"action":"revert"}`, "POST /v1/actors/a/worker/revert", "", `{"message":"reverted"}`, "reverted", ""},
		{"ate_workflow_status", `{"workflow_id":"wi/x","run_id":"r"}`, "GET /v1/workflows/status?id=wi%2Fx&runId=r", "", `{"runId":"r","status":"RUNNING"}`, "RUNNING", ""},
		{"ate_workflow_steer", `{"workflow_id":"wi/x","instructions":"go","expected_head_sha":"abc","expected_revision":2}`, "POST /v1/workflows/steer", "steer", `{"accepted":true}`, `"accepted": true`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Method + " " + r.RequestURI; got != tc.route {
					t.Errorf("route %q, want %q", got, tc.route)
				}
				body, _ := io.ReadAll(r.Body)
				if tc.body == "steer" {
					var req protocol.WorkflowSteerRequest
					if json.Unmarshal(body, &req) != nil || req.Operator != protocol.DefaultOperator || req.Action != "steer" || req.WorkflowID != "wi/x" || req.Instructions != "go" || req.ExpectedHeadSHA != "abc" || req.ExpectedRevision != 2 || req.IdempotencyKey == "" {
						t.Errorf("steer: %s", body)
					}
				} else if string(body) != tc.body {
					t.Errorf("body %s, want %s", body, tc.body)
				}
				if tc.name == "ate_message_actor" {
					if r.Header.Get("Accept") != "text/event-stream" {
						t.Error("missing SSE accept")
					}
					w.Header().Set("Content-Type", "text/event-stream")
				}
				fmt.Fprint(w, tc.response)
			}))
			defer s.Close()
			replies := exchange(t, acp.ClientConfig{BridgeURL: s.URL}, requestLine(tc.name, tc.args))
			if len(replies) != 1 {
				t.Fatal(replies)
			}
			got := content(t, replies[0], false)
			if !strings.Contains(got, tc.want) {
				t.Fatal(got)
			}
			for _, skip := range strings.Split(tc.exclude, "|") {
				if skip != "" && strings.Contains(got, skip) {
					t.Fatal(got)
				}
			}
		})
	}
}

func TestBridgeErrors(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/agents":
			w.WriteHeader(403)
			fmt.Fprint(w, `{"error":"denied"}`)
		case "/v1/workflows/status":
			fmt.Fprint(w, `{"runId":"wrong"}`)
		case "/v1/actors/a/x/message":
			fmt.Fprint(w, "data: {\"type\":\"done\",\"error\":\"failed\"}\n\n")
		}
	}))
	defer s.Close()
	input := requestLine("ate_list_agents", "{}") + requestLine("ate_workflow_status", `{"workflow_id":"wi/x","run_id":"r"}`) + requestLine("ate_message_actor", `{"atespace":"a","name":"x","message":"go"}`) + requestLine("ate_message_actor", `{"atespace":"a","name":"y","message":"go"}`) + `{"jsonrpc":"2.0","id":2,"method":"ping"}`
	replies := exchange(t, acp.ClientConfig{BridgeURL: s.URL}, input)
	if len(replies) != 5 || replies[4]["result"] == nil {
		t.Fatal(replies)
	}
	for i, want := range []string{"denied", "wrong", "failed", "before done"} {
		if got := content(t, replies[i], true); !strings.Contains(got, want) {
			t.Fatal(got)
		}
	}
}

func TestInvalidRequests(t *testing.T) {
	input := "{\n" + `{"jsonrpc":"2.0","id":2,"method":"unknown"}` + "\n" +
		requestLine("unknown", "{}") + requestLine("ate_control_actor", `{"atespace":"a","name":"x","action":"delete"}`) + requestLine("ate_message_actor", `{"atespace":"a","name":"x","message":"go","timeout_ms":-1}`) + requestLine("ate_inspect_actor", "{}") + requestLine("ate_list_agents", `{"extra":true}`)
	replies := exchange(t, acp.ClientConfig{SocketPath: "unused"}, input)
	codes := []int{-32700, -32601, -32602, -32602, -32602, -32602, -32602}
	if len(replies) != len(codes) {
		t.Fatal(replies)
	}
	for i, code := range codes {
		if replies[i]["error"].(object)["code"] != float64(code) {
			t.Fatal(replies[i])
		}
	}
}

func TestUnixSocket(t *testing.T) {
	// Keep the socket path short even under Bazel's nested test directory.
	t.Chdir(t.TempDir())
	path := "bridge.sock"
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test" {
			t.Error("missing token")
		}
		fmt.Fprint(w, `{"defaultAgentId":"unix"}`)
	}))
	s.Listener.Close()
	s.Listener = listener
	s.Start()
	defer s.Close()
	token := t.TempDir() + "/token"
	if err := os.WriteFile(token, []byte("test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	replies := exchange(t, acp.ClientConfig{SocketPath: path, TokenFile: token}, requestLine("ate_list_agents", "{}"))
	if got := content(t, replies[0], false); !strings.Contains(got, "unix") {
		t.Fatal(got)
	}
}
