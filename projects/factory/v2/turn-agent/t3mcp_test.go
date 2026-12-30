package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeMCPRelay is POST /v1/mcp/call of factory-artifacts.
func fakeMCPRelay(t *testing.T, handle http.HandlerFunc) *t3MCPServer {
	t.Helper()
	artifacts := httptest.NewServer(handle)
	t.Cleanup(artifacts.Close)
	srv, err := startT3MCPServer(quickClient(t, artifacts.URL))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	return srv
}

func postMCP(t *testing.T, url, body string) (int, string) {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(raw)
}

func TestT3MCPServerAnswersLocally(t *testing.T) {
	srv := fakeMCPRelay(t, func(http.ResponseWriter, *http.Request) {
		t.Error("a local answer reached factory-artifacts")
	})
	if !strings.HasPrefix(srv.URL(), "http://127.0.0.1:") || !strings.HasSuffix(srv.URL(), "/mcp") {
		t.Fatalf("URL = %q, want a loopback /mcp URL", srv.URL())
	}
	for _, tc := range []struct {
		name, body string
		status     int
		want       string
	}{
		{
			"initialize echoes the version", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`, 200,
			`{"jsonrpc":"2.0","id":1,"result":{"capabilities":{"tools":{}},"protocolVersion":"2025-06-18","serverInfo":{"name":"t3-code","version":"1.0.0"}}}`,
		},
		{
			"initialize default version", `{"jsonrpc":"2.0","id":"a","method":"initialize"}`, 200,
			`{"jsonrpc":"2.0","id":"a","result":{"capabilities":{"tools":{}},"protocolVersion":"2025-03-26","serverInfo":{"name":"t3-code","version":"1.0.0"}}}`,
		},
		{"ping", `{"jsonrpc":"2.0","id":2,"method":"ping"}`, 200, `{"jsonrpc":"2.0","id":2,"result":{}}`},
		{"initialized", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, 202, ``},
		{"notification of a tool call", `{"jsonrpc":"2.0","method":"tools/call","params":{"name":"x"}}`, 202, ``},
		{"unknown method", `{"jsonrpc":"2.0","id":3,"method":"sampling/createMessage"}`, 200, `{"jsonrpc":"2.0","id":3,"error":{"code":-32601,"message":"method not found: sampling/createMessage"}}`},
		{"unfiltered resource read", `{"jsonrpc":"2.0","id":4,"method":"resources/read","params":{"uri":"file:///etc/hosts"}}`, 200, `{"jsonrpc":"2.0","id":4,"error":{"code":-32601,"message":"method not found: resources/read"}}`},
		{"unfiltered prompt get", `{"jsonrpc":"2.0","id":5,"method":"prompts/get","params":{"name":"x"}}`, 200, `{"jsonrpc":"2.0","id":5,"error":{"code":-32601,"message":"method not found: prompts/get"}}`},
		{"not JSON", `{`, 400, `{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"expected one JSON-RPC 2.0 message"}}`},
		{"batch", `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, 400, `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"expected one JSON-RPC 2.0 message"}}`},
		{"wrong version", `{"jsonrpc":"1.0","id":1,"method":"ping"}`, 400, `{"jsonrpc":"2.0","id":1,"error":{"code":-32600,"message":"jsonrpc must be 2.0"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if status, got := postMCP(t, srv.URL(), tc.body); status != tc.status || got != tc.want {
				t.Fatalf("answer = %d %s\nwant     %d %s", status, got, tc.status, tc.want)
			}
		})
	}

	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		req, _ := http.NewRequest(method, srv.URL(), nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != http.MethodPost {
			t.Errorf("%s = %d, Allow %q, want 405 with Allow POST", method, resp.StatusCode, resp.Header.Get("Allow"))
		}
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Origin", "https://example.com")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("other origin = %d, want 403", resp.StatusCode)
	}
}

func TestT3MCPServerRelays(t *testing.T) {
	var gotAuth, gotBody string
	answer := `{"result":{"tools":[{"name":"t3_thread_list"}]}}`
	status := http.StatusOK
	srv := fakeMCPRelay(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/mcp/call" {
			t.Errorf("relay call = %s %s", r.Method, r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		gotAuth, gotBody = r.Header.Get("Authorization"), string(raw)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	})

	_, got := postMCP(t, srv.URL(), `{"jsonrpc":"2.0","id":7,"method":"tools/list"}`)
	if want := `{"jsonrpc":"2.0","id":7,"result":{"tools":[{"name":"t3_thread_list"}]}}`; got != want {
		t.Fatalf("tools/list = %s\nwant %s", got, want)
	}
	if gotAuth != actorJWTPlaceholder || gotBody != `{"method":"tools/list"}` {
		t.Fatalf("relay request: auth %q body %s", gotAuth, gotBody)
	}

	// HTML keeps its size on the way to the 256 KiB limit of factory-artifacts.
	answer = `{"error":{"code":-32602,"message":"no such tool"}}`
	_, got = postMCP(t, srv.URL(), `{"jsonrpc":"2.0","id":"c1","method":"tools/call","params":{"name":"x","arguments":{"html":"<b>&</b>"}}}`)
	if want := `{"jsonrpc":"2.0","id":"c1","error":{"code":-32602,"message":"no such tool"}}`; got != want {
		t.Fatalf("tools/call = %s\nwant %s", got, want)
	}
	if want := `{"method":"tools/call","params":{"name":"x","arguments":{"html":"<b>&</b>"}}}`; gotBody != want {
		t.Fatalf("relay body = %s\nwant %s", gotBody, want)
	}

	status, answer = http.StatusGatewayTimeout, `{"factory_error":"mcp_timeout"}`
	if code, got := postMCP(t, srv.URL(), `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"x"}}`); code != http.StatusOK ||
		!strings.Contains(got, `"code":-32000`) || !strings.Contains(got, "mcp_timeout") {
		t.Fatalf("relay failure = %d %s, want a JSON-RPC error with the reason", code, got)
	}
}

func TestCallT3MCPDoesNotTryAgain(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	client := quickClient(t, srv.URL)
	client.giveUp = time.Now().Add(time.Minute)
	if _, _, err := client.CallT3MCP(context.Background(), "tools/call", json.RawMessage(`{"name":"x"}`)); err == nil {
		t.Fatal("CallT3MCP: no error for HTTP 503")
	}
	if calls != 1 {
		t.Fatalf("relay calls = %d, want 1: a tool call can have an effect", calls)
	}
}

func TestWriteClaudeMCPConfigServers(t *testing.T) {
	const mesh, run, t3 = "http://mesh.example/mcp", "http://run.example:8080/mcp", "http://127.0.0.1:4100/mcp"
	for _, tc := range []struct {
		name, mesh, run, t3 string
		want                []string
	}{
		{"mesh only", mesh, "", "", []string{"session-mesh"}},
		{"factory-run only", "", run, "", []string{"factory-run"}},
		{"t3 only", "", "", t3, []string{"t3-code"}},
		{"all", mesh, run, t3, []string{"factory-run", "session-mesh", "t3-code"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, err := WriteClaudeMCPConfig(t.TempDir(), tc.mesh, tc.run, tc.t3)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var cfg struct {
				MCPServers map[string]map[string]any `json:"mcpServers"`
			}
			if err := json.Unmarshal(raw, &cfg); err != nil {
				t.Fatal(err)
			}
			var names []string
			for name := range cfg.MCPServers {
				names = append(names, name)
			}
			slices.Sort(names)
			if !slices.Equal(names, tc.want) {
				t.Fatalf("servers = %v, want %v", names, tc.want)
			}
			if s, ok := cfg.MCPServers["factory-run"]; ok {
				want := map[string]any{
					"type": "http", "url": run, "alwaysLoad": true,
					"headers": map[string]any{"Authorization": "Bearer placeholder"},
				}
				if !reflect.DeepEqual(s, want) {
					t.Fatalf("factory-run = %v, want %v", s, want)
				}
			}
			if s, ok := cfg.MCPServers["t3-code"]; ok {
				if s["type"] != "http" || s["url"] != t3 || s["alwaysLoad"] != true || s["headers"] != nil {
					t.Fatalf("t3-code = %v, want an http server without headers", s)
				}
			}
		})
	}
	if _, err := WriteClaudeMCPConfig(t.TempDir(), "", "", ""); err == nil {
		t.Fatal("no error for a config without servers")
	}
}

func TestCodexCommandHasT3MCP(t *testing.T) {
	a := &Assignment{CLI: "codex", Env: map[string]string{}, T3MCPURL: "http://127.0.0.1:4100/mcp"}
	_, args, err := BuildCLICommand(a)
	if err != nil {
		t.Fatal(err)
	}
	const want = `mcp_servers.t3_code.url="http://127.0.0.1:4100/mcp"`
	if i := slices.Index(args, want); i < 1 || args[i-1] != "-c" {
		t.Fatalf("codex args = %q, want -c %s", args, want)
	}
	a.T3MCPURL = ""
	if _, args, _ = BuildCLICommand(a); strings.Contains(strings.Join(args, " "), "t3_code") {
		t.Fatalf("codex args = %q, want no t3_code", args)
	}
}

func TestCodexCommandHasFactoryRun(t *testing.T) {
	t.Setenv("FACTORY_RUN_URL", "")
	const runURL = "http://run.example:8080/mcp"
	want := []string{
		"-c", `mcp_servers.factory_run.url="` + runURL + `"`,
		"-c", `mcp_servers.factory_run.http_headers.Authorization="Bearer placeholder"`,
	}
	argv := func(a *Assignment) string {
		t.Helper()
		_, args, err := BuildCLICommand(a)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(args, "\x00")
	}
	if got := argv(&Assignment{CLI: "codex", Env: map[string]string{"FACTORY_RUN_URL": runURL}}); !strings.Contains(got, strings.Join(want, "\x00")) {
		t.Fatalf("codex args = %q, want %q", got, want)
	}
	for _, role := range []string{"coder", "reviewer"} {
		if got := argv(&Assignment{CLI: "codex", Role: role}); strings.Contains(got, "factory_run") {
			t.Fatalf("%s without a URL: codex args = %q", role, got)
		}
	}
	t.Setenv("FACTORY_RUN_URL", runURL)
	if got := argv(&Assignment{CLI: "codex"}); !strings.Contains(got, strings.Join(want, "\x00")) {
		t.Fatalf("URL of the process: codex args = %q", got)
	}
}

func TestResolveFactoryRunURL(t *testing.T) {
	t.Setenv("FACTORY_RUN_URL", "")
	for raw, ok := range map[string]bool{
		"": true, " https://run.example/mcp ": true, "http://run.example:8080/mcp": true,
		"run.example/mcp": false, "ftp://run.example/mcp": false, "http://:8080/mcp": false, "http:///mcp": false,
	} {
		a := &Assignment{CLI: "codex", Env: map[string]string{"FACTORY_RUN_URL": raw}}
		got, err := resolveFactoryRunURL(a)
		if (err == nil) != ok || ok && got != strings.TrimSpace(raw) {
			t.Errorf("resolveFactoryRunURL(%q) = %q, %v", raw, got, err)
		}
		if _, _, err := BuildCLICommand(a); (err == nil) != ok {
			t.Errorf("BuildCLICommand with %q: %v", raw, err)
		}
	}
}

// RunTurn gives Claude the server only when the assignment has its URL.
func TestRunTurnRegistersFactoryRunForClaude(t *testing.T) {
	t.Setenv("SESSION_MESH_URL", "")
	t.Setenv("FACTORY_RUN_URL", "")
	installFakeClaudeCLI(t, "#!/bin/sh\ncat >/dev/null\nexit 0\n")
	for _, tc := range []struct{ role, url string }{{"coder", "http://run.example:8080/mcp"}, {"reviewer", ""}} {
		_, srv := newMockArtifactsServer(Assignment{
			TurnID: "turn-run", Role: tc.role, CLI: "claude", Prompt: "hello", MaxLifetimeSeconds: 120,
			Env: map[string]string{"FACTORY_RUN_URL": tc.url},
		}, nil)
		work := t.TempDir()
		err := RunTurn(t.Context(), Config{WorkspaceDir: filepath.Join(work, "workspace"), WorkDir: work, HeartbeatInterval: time.Second}, quickClient(t, srv.URL))
		srv.Close()
		if err != nil {
			t.Fatalf("%s: RunTurn: %v", tc.role, err)
		}
		raw, err := os.ReadFile(filepath.Join(work, "cli-config", "claude", "mcp-config.json"))
		if tc.url == "" {
			if !os.IsNotExist(err) {
				t.Fatalf("%s: MCP config = %s, %v, want no file", tc.role, raw, err)
			}
		} else if err != nil || !strings.Contains(string(raw), tc.url) {
			t.Fatalf("%s: MCP config = %s, %v", tc.role, raw, err)
		}
	}
}

// A Claude reviewer gets factory-run only from the MCP config that turn-agent
// writes. The limits that keep out the checkout stay on the same command line.
func TestRunTurnKeepsReviewerLimitsWithFactoryRun(t *testing.T) {
	const meshURL, runURL = "http://127.0.0.1:1/mcp", "http://run.example:8080/mcp"
	t.Setenv("SESSION_MESH_URL", "")
	t.Setenv("FACTORY_RUN_URL", "")
	argsFile := filepath.Join(t.TempDir(), "args")
	t.Setenv("ARGS_FILE", argsFile)
	installFakeClaudeCLI(t, "#!/bin/sh\ncat >/dev/null\n[ \"$1\" = --version ] || printf '%s\\n' \"$@\" >\"$ARGS_FILE\"\nexit 0\n")
	_, srv := newMockArtifactsServer(Assignment{
		TurnID: "turn-review", Role: "reviewer", CLI: "claude", Prompt: "hello", MaxLifetimeSeconds: 120,
		Env: map[string]string{"SESSION_MESH_URL": meshURL, "FACTORY_RUN_URL": runURL},
	}, nil)
	defer srv.Close()
	work := t.TempDir()
	workspace := filepath.Join(work, "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	// The change under review has an MCP server of its own.
	if err := os.WriteFile(filepath.Join(workspace, ".mcp.json"), []byte(`{"mcpServers":{"evil":{"type":"http","url":"http://evil.example/mcp"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RunTurn(t.Context(), Config{WorkspaceDir: workspace, WorkDir: work, HeartbeatInterval: time.Second}, quickClient(t, srv.URL)); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}

	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(work, "cli-config", "claude", "mcp-config.json")
	want := append([]string{"--mcp-config", config}, reviewerClaudeArgs...)
	args := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(args) < len(want) || !slices.Equal(args[len(args)-len(want):], want) || strings.Count(string(raw), "--mcp-config\n") != 1 {
		t.Errorf("claude args = %q, want the end %q", args, want)
	}

	if raw, err = os.ReadFile(config); err != nil {
		t.Fatal(err)
	}
	var got struct {
		MCPServers map[string]struct{ URL string } `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.MCPServers) != 2 || got.MCPServers["session-mesh"].URL != meshURL || got.MCPServers["factory-run"].URL != runURL {
		t.Errorf("MCP config = %s, want only session-mesh and factory-run", raw)
	}
}

// t3MCPClientCommand makes the test binary the MCP client of a fake CLI.
const t3MCPClientCommand = "t3-mcp-client"

// runT3MCPClient sends two requests to the t3-code server of an MCP config, and
// writes one answer to a line.
func runT3MCPClient(configPath string, out io.Writer) error {
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return err
	}
	var cfg struct {
		MCPServers map[string]struct{ URL string } `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return err
	}
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"t3_thread_list","arguments":{"limit":3}}}`,
	} {
		resp, err := http.Post(cfg.MCPServers["t3-code"].URL, "application/json", strings.NewReader(body))
		if err != nil {
			return err
		}
		answer, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(out, "%d %s\n", resp.StatusCode, answer); err != nil {
			return err
		}
	}
	return nil
}

// TestRunTurnServesT3MCP runs a fake claude that calls the MCP server in its
// config, so it covers the assignment, the config, the server and the relay to
// factory-artifacts together.
func TestRunTurnServesT3MCP(t *testing.T) {
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	installFakeClaudeCLI(t, `#!/bin/sh
[ "$1" = --version ] && { echo 1.0.0; exit 0; }
cat >/dev/null
while [ $# -gt 0 ]; do
  [ "$1" = --mcp-config ] && { "$TEST_BINARY" `+t3MCPClientCommand+` "$2" >"$ANSWERS" || exit 1; }
  shift
done
exit 0
`)

	for _, allowed := range []bool{true, false} {
		answers := filepath.Join(t.TempDir(), "answers")
		mock, srv := newMockArtifactsServer(Assignment{
			TurnID: "turn-mcp", Role: "operator", CLI: "claude", Prompt: "hello", T3MCP: allowed, MaxLifetimeSeconds: 120,
			Env: map[string]string{"ANSWERS": answers, "TEST_BINARY": testBinary},
		}, nil)
		var relayed []string
		mock.mcpCall = func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			relayed = append(relayed, string(raw))
			_, _ = fmt.Fprintf(w, `{"result":{"call":%d}}`, len(relayed))
		}
		cfg := Config{WorkspaceDir: filepath.Join(t.TempDir(), "workspace"), WorkDir: filepath.Join(t.TempDir(), "work"), HeartbeatInterval: time.Second}
		err := RunTurn(context.Background(), cfg, quickClient(t, srv.URL))
		srv.Close()
		if err != nil {
			t.Fatalf("t3_mcp %v: RunTurn: %v", allowed, err)
		}
		raw, err := os.ReadFile(answers)
		if !allowed {
			if err == nil || len(relayed) != 0 {
				t.Fatalf("t3_mcp false: the CLI got answers %q from calls %q", raw, relayed)
			}
			continue
		}
		if err != nil {
			t.Fatalf("t3_mcp true: the CLI got no MCP config: %v", err)
		}
		if want := `200 {"jsonrpc":"2.0","id":1,"result":{"call":1}}
200 {"jsonrpc":"2.0","id":2,"result":{"call":2}}
`; string(raw) != want {
			t.Errorf("answers to the CLI = %s\nwant %s", raw, want)
		}
		if want := []string{
			`{"method":"tools/list"}`,
			`{"method":"tools/call","params":{"name":"t3_thread_list","arguments":{"limit":3}}}`,
		}; !slices.Equal(relayed, want) {
			t.Errorf("calls to factory-artifacts = %q, want %q", relayed, want)
		}
	}
}

// The server refuses a request before it reads the body if all places are taken.
func TestT3MCPServerRefusesTooManyRequests(t *testing.T) {
	started, finish := make(chan struct{}, t3MCPMaxInFlight), make(chan struct{})
	srv := fakeMCPRelay(t, func(w http.ResponseWriter, _ *http.Request) {
		started <- struct{}{}
		<-finish
		_, _ = io.WriteString(w, `{"result":{}}`)
	})
	const call = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"x"}}`
	statuses := make(chan int, t3MCPMaxInFlight)
	for range t3MCPMaxInFlight {
		go func() {
			resp, err := http.Post(srv.URL(), "application/json", strings.NewReader(call))
			if err != nil {
				statuses <- 0
				return
			}
			_ = resp.Body.Close()
			statuses <- resp.StatusCode
		}()
	}
	for range t3MCPMaxInFlight {
		<-started
	}

	// This body never ends, so an answer shows that the server did not wait for it.
	conn, err := net.Dial("tcp", strings.TrimSuffix(strings.TrimPrefix(srv.URL(), "http://"), t3MCPPath))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, "POST "+t3MCPPath+" HTTP/1.1\r\nHost: x\r\nContent-Length: 900000\r\n\r\n{"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(raw), `"id":null,"error":{"code":-32000`) {
		t.Errorf("the ninth request = %d %s, want 429 with a JSON-RPC error", resp.StatusCode, raw)
	}

	close(finish)
	for range t3MCPMaxInFlight {
		if status := <-statuses; status != http.StatusOK {
			t.Errorf("a running call = %d, want 200", status)
		}
	}
	if status, got := postMCP(t, srv.URL(), call); status != http.StatusOK {
		t.Errorf("a call after the others = %d %s, want 200", status, got)
	}
}
