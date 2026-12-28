package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const meshAttached = `{"jsonrpc":"2.0","id":1,"result":{"content":[],"structuredContent":{"state":"attached"},"isError":false}}`

// fakeMesh records the requests of session-mesh's POST /mcp.
type fakeMesh struct {
	url string

	mu      sync.Mutex
	headers []http.Header
	calls   []string // "<method> <tool> <arguments>"
}

// newFakeMesh answers each tool call with success, or with answer.
func newFakeMesh(t *testing.T, answer http.HandlerFunc) *fakeMesh {
	t.Helper()
	m := &fakeMesh{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Version string `json:"jsonrpc"`
			ID      any    `json:"id"`
			Method  string `json:"method"`
			Params  struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || r.Method != http.MethodPost ||
			r.URL.Path != "/mcp" || req.Version != "2.0" || req.ID == nil {
			t.Errorf("bad request: %s %s %+v, %v", r.Method, r.URL.Path, req, err)
		}
		m.mu.Lock()
		m.headers = append(m.headers, r.Header.Clone())
		m.calls = append(m.calls, fmt.Sprintf("%s %s %s", req.Method, req.Params.Name, req.Params.Arguments))
		m.mu.Unlock()
		if answer != nil {
			answer(w, r)
			return
		}
		_, _ = w.Write([]byte(meshAttached))
	}))
	t.Cleanup(srv.Close)
	m.url = srv.URL + "/mcp"
	return m
}

func (m *fakeMesh) seen() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.calls)
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	old := log.Writer()
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(old) })
	return &out
}

func TestMeshSessionStartsWithItsTopics(t *testing.T) {
	const topics = `[{"kind":"task","key":"HOME-1"},{"kind":"area","key":"projects/x"}]`
	const attach, setTopics = "tools/call attach {}", `tools/call set_topics {"topics":` + topics + `}`
	many := "[" + strings.TrimSuffix(strings.Repeat(`{"kind":"task","key":"x"},`, maxMeshTopics+1), ",") + "]"
	for _, tc := range []struct {
		name, assignment, process string
		want                      []string
		log                       string
	}{
		{"no topics", "", "", []string{attach}, "attached to session-mesh"},
		{"an empty list", "[]", "", []string{attach}, "attached to session-mesh"},
		{"topics of the assignment", topics, "", []string{attach, setTopics}, "attached to session-mesh"},
		{"topics of the process", "", topics, []string{attach, setTopics}, "attached to session-mesh"},
		{"the assignment wins", topics, `[{"kind":"task","key":"other"}]`, []string{attach, setTopics}, "attached to session-mesh"},
		{"not JSON", "task", "", []string{attach}, "SESSION_MESH_TOPICS ignored"},
		{"no key", `[{"kind":"task","key":" "}]`, "", []string{attach}, "topic 0 has no kind or no key"},
		{"too many", many, "", []string{attach}, "17 topics is over 16"},
		{"too long", `[{"kind":"task","key":"` + strings.Repeat("x", maxMeshTopicsBytes) + `"}]`, "", []string{attach}, "is over 4096"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SESSION_MESH_TOPICS", tc.process)
			out := captureLog(t)
			mesh := newFakeMesh(t, nil)
			a := &Assignment{Env: map[string]string{"SESSION_MESH_TOPICS": tc.assignment}}
			startMeshSession(t.Context(), mesh.url, a, meshStartTimeout)
			if got := mesh.seen(); !slices.Equal(got, tc.want) {
				t.Errorf("calls %q, want %q", got, tc.want)
			}
			for _, h := range mesh.headers {
				if h.Get("x-mesh-authorization") != actorJWTPlaceholder || h.Values("Authorization") != nil {
					t.Errorf("headers %v", h)
				}
			}
			if !strings.Contains(out.String(), tc.log) {
				t.Errorf("log %q, want %q", out.String(), tc.log)
			}
		})
	}
}

// Each failure of the mesh is one log line. It never stops the turn, and no
// second call follows a failed attach.
func TestAFailedMeshIsOnlyALogLine(t *testing.T) {
	answer := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	for _, tc := range []struct {
		name    string
		answer  http.HandlerFunc
		timeout time.Duration
		log     string
	}{
		{"refused by the policy", answer(403, "forbidden"), meshStartTimeout, "HTTP 403"},
		{"refused by the mesh", answer(401, `{"jsonrpc":"2.0","id":1,"error":{"code":-32001,"message":"unauthorized"}}`), meshStartTimeout, `HTTP 401: JSON-RPC error -32001 "unauthorized"`},
		{"an error with status 200", answer(200, `{"error":{"code":-32603,"message":"x"}}`), meshStartTimeout, "JSON-RPC error -32603"},
		{"a tool error", answer(200, `{"result":{"isError":true}}`), meshStartTimeout, "the tool reported an error"},
		{"no result", answer(200, `{}`), meshStartTimeout, "no result"},
		{"not JSON", answer(200, "<html>"), meshStartTimeout, "decode the answer"},
		{"no answer in time", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, 50 * time.Millisecond, "deadline exceeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := captureLog(t)
			mesh := newFakeMesh(t, tc.answer)
			a := &Assignment{Env: map[string]string{"SESSION_MESH_TOPICS": `[{"kind":"task","key":"HOME-1"}]`}}
			start := time.Now()
			startMeshSession(t.Context(), mesh.url, a, tc.timeout)
			if took := time.Since(start); took > 4*time.Second {
				t.Errorf("took %s", took)
			}
			if got := mesh.seen(); len(got) != 1 {
				t.Errorf("calls %q, want attach alone", got)
			}
			if s := out.String(); !strings.Contains(s, "session-mesh attach failed") || !strings.Contains(s, tc.log) || strings.Count(s, "\n") != 1 {
				t.Errorf("log %q, want %q", s, tc.log)
			}
		})
	}
}

// runMeshTurn runs one turn with an explicit command, as Bosun's turns have, and
// returns its manifest. The command records that it ran in ranFile.
func runMeshTurn(t *testing.T, env map[string]string, ranFile string) *Manifest {
	t.Helper()
	var committed *Manifest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/assignment":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"turn_id": "t-mesh", "cli": "command", "env": env,
				"command": []string{"/bin/sh", "-c", "echo ran >> " + ranFile},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/commit":
			committed = &Manifest{}
			_ = json.NewDecoder(r.Body).Decode(committed)
		}
	}))
	defer srv.Close()
	client, err := NewArtifactsClient(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		WorkspaceDir: filepath.Join(t.TempDir(), "workspace"), WorkDir: filepath.Join(t.TempDir(), "work"),
		ArtifactsURL: srv.URL, MaxLifetimeSec: 30, HeartbeatInterval: time.Second,
	}
	if err := RunTurn(context.Background(), cfg, client); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	return committed
}

func TestATurnAttachesBeforeItsCommand(t *testing.T) {
	t.Setenv("SESSION_MESH_URL", "")
	ran := filepath.Join(t.TempDir(), "ran")
	early := false
	mesh := newFakeMesh(t, func(w http.ResponseWriter, _ *http.Request) {
		_, err := os.Stat(ran)
		early = os.IsNotExist(err)
		_, _ = w.Write([]byte(meshAttached))
	})
	m := runMeshTurn(t, map[string]string{"SESSION_MESH_URL": mesh.url}, ran)
	if got := mesh.seen(); !slices.Equal(got, []string{"tools/call attach {}"}) || !early {
		t.Errorf("calls %q, before the command: %t", got, early)
	}
	if m == nil || m.ExitCode != 0 {
		t.Errorf("manifest %+v", m)
	}
}

func TestATurnGoesOnWithoutTheMesh(t *testing.T) {
	t.Setenv("SESSION_MESH_URL", "")
	out := captureLog(t)
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close() // Connection refused.
	for _, env := range []map[string]string{nil, {"SESSION_MESH_URL": down.URL + "/mcp"}} {
		out.Reset()
		ran := filepath.Join(t.TempDir(), "ran")
		if m := runMeshTurn(t, env, ran); m == nil || m.ExitCode != 0 {
			t.Errorf("%v: manifest %+v", env, m)
		}
		if _, err := os.Stat(ran); err != nil {
			t.Errorf("%v: the command did not run: %v", env, err)
		}
		if got := strings.Contains(out.String(), "session-mesh"); got != (env != nil) {
			t.Errorf("%v: log %q", env, out.String())
		}
	}
}
