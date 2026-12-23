package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"nhooyr.io/websocket"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/syncer"
)

const argsVar = "T3_ATE_SYNC_TEST_ARGS"

// TestMain runs main in the child processes that world.run starts.
func TestMain(m *testing.M) {
	if args := os.Getenv(argsVar); args != "" {
		os.Args = append(os.Args[:1], strings.Fields(args)...)
		main()
		return
	}
	os.Exit(m.Run())
}

// world plays the bridge, with one running actor, and T3.
type world struct {
	t        *testing.T
	stateDir string
	args     []string

	mu         sync.Mutex
	bridgeDown bool
	threads    []syncer.ThreadShell
	onList     func() // runs before T3 lists its threads
}

func newWorld(t *testing.T) *world {
	w := &world{t: t, stateDir: t.TempDir()}
	bridge, t3 := httptest.NewServer(http.HandlerFunc(w.bridge)), httptest.NewServer(http.HandlerFunc(w.t3))
	t.Cleanup(bridge.Close)
	t.Cleanup(t3.Close)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("token"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.args = []string{"--once", "--bridge-url", bridge.URL, "--t3-origin", t3.URL, "--t3-token-file", token}
	return w
}

// run runs one pass in a new process, without the environment of this one, and
// returns its output.
func (w *world) run(wantExit int, args ...string) string {
	w.t.Helper()
	self, err := os.Executable()
	if err != nil {
		w.t.Fatal(err)
	}
	cmd := exec.Command(self)
	cmd.Env = []string{argsVar + "=" + strings.Join(slices.Concat(w.args, args), " "), "XDG_STATE_HOME=" + w.stateDir}
	out, err := cmd.CombinedOutput()
	if got := cmd.ProcessState.ExitCode(); got != wantExit {
		w.t.Fatalf("%v: exit %d, want %d: %v\n%s", args, got, wantExit, err, out)
	}
	return string(out)
}

func (w *world) statePath(projectID string) string {
	return filepath.Join(w.stateDir, "t3-ate-sync", "acpRegistry_ate", projectID+".json")
}

// change changes the world between two runs.
func (w *world) change(f func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	f()
}

func (w *world) wantProjects(want ...string) {
	w.t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	var got []string
	for _, th := range w.threads {
		got = append(got, th.ProjectID)
	}
	if !slices.Equal(got, want) {
		w.t.Fatalf("threads in the projects %v, want %v", got, want)
	}
}

func (w *world) bridge(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case w.bridgeDown:
		rw.WriteHeader(http.StatusServiceUnavailable)
	case r.URL.Path == "/v1/threads":
		_, _ = io.WriteString(rw, `{"threads":[]}`)
	case r.URL.Path == "/v1/actors":
		_, _ = io.WriteString(rw, `{"actors":[{"atespace":"space","name":"actor","state":"RUNNING"}]}`)
	default:
		w.t.Errorf("unexpected bridge request %s", r.URL)
	}
}

type t3Request struct {
	ID, Tag string
	Payload struct{ InstanceID, ProjectID, SessionID, Type string }
}

func (w *world) t3(rw http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/ws" {
		_, _ = io.WriteString(rw, `{"ticket":"ticket"}`)
		return
	}
	conn, err := websocket.Accept(rw, r, nil)
	if err != nil {
		w.t.Error(err)
		return
	}
	defer func() { _ = conn.CloseNow() }()
	var req t3Request
	_, data, err := conn.Read(r.Context())
	if err != nil || json.Unmarshal(data, &req) != nil {
		w.t.Errorf("read a T3 request: %v, %q", err, data)
		return
	}
	answer, err := json.Marshal(w.answer(req))
	if err != nil {
		w.t.Error(err)
	}
	_ = conn.Write(r.Context(), websocket.MessageText, answer)
	_, _, _ = conn.Read(r.Context()) // The client closes the connection.
}

func (w *world) answer(req t3Request) map[string]any {
	w.mu.Lock()
	defer w.mu.Unlock()
	var value any
	switch {
	case req.Tag == "orchestration.subscribeShell":
		if w.onList != nil {
			w.onList()
		}
		snapshot := map[string]any{"threads": append([]syncer.ThreadShell{}, w.threads...)}
		return map[string]any{
			"_tag": "Chunk", "requestId": req.ID,
			"values": []any{map[string]any{"kind": "snapshot", "snapshot": snapshot}},
		}
	case req.Tag == "server.importAcpRegistrySession":
		// One session has one thread, in whichever project it is.
		imported := len(w.threads) == 0
		if imported {
			provider := "provider-thread:provider:acpRegistry:provider-instance:" + req.Payload.InstanceID +
				":native-thread:" + url.PathEscape(req.Payload.SessionID)
			w.threads = []syncer.ThreadShell{{
				ID: "thread", ProjectID: req.Payload.ProjectID, ProviderInstanceID: req.Payload.InstanceID,
				ActiveProviderThreadID: &provider, HistoryOrigin: "v1_import",
			}}
		}
		value = map[string]any{"threadId": "thread", "imported": imported}
	case req.Payload.Type == "thread.delete":
		w.threads = nil
	default:
		w.t.Errorf("unexpected T3 request %+v", req)
	}
	return map[string]any{"_tag": "Exit", "requestId": req.ID, "exit": map[string]any{"_tag": "Success", "value": value}}
}

func TestMigrationKeepsEachConversation(t *testing.T) {
	w := newWorld(t)
	w.run(0, "--project-id", "OLD")
	w.run(0, "--project-id", "NEW")
	w.wantProjects("OLD")

	w.change(func() { w.bridgeDown = true })
	if out := w.run(1, "--project-id", "NEW", "--migrate-from", "OLD"); strings.Count(out, "list bridge threads: ") != 1 {
		t.Errorf("output %q, want the failed call once", out)
	}
	w.wantProjects()
	w.change(func() { w.bridgeDown = false })
	w.run(0, "--project-id", "NEW")
	w.wantProjects("NEW")

	w.change(func() { w.threads = nil }) // The user deletes the thread.
	w.run(0, "--project-id", "NEW")
	w.wantProjects()
}

// The thread would not come back if its record stayed in the file.
func TestMigrationKeepsAThreadThatItCannotForget(t *testing.T) {
	w := newWorld(t)
	w.run(0, "--project-id", "OLD")
	w.change(func() {
		w.onList = func() { _ = os.Mkdir(w.statePath("NEW"), 0o700) } // A file cannot replace it.
	})
	w.run(1, "--project-id", "NEW", "--migrate-from", "OLD")
	w.wantProjects("OLD")
}

func TestOneProcessUsesAStateFile(t *testing.T) {
	w := newWorld(t)
	path := w.statePath("A")
	lock, err := lockState(path)
	if err != nil {
		t.Fatal(err)
	}
	if out := w.run(1, "--project-id", "A"); !strings.Contains(out, "another t3-ate-sync uses "+path) {
		t.Errorf("output %q", out)
	}
	w.wantProjects()
	w.run(0, "--project-id", "B")
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	w.run(0, "--project-id", "A")
}

func TestStatePath(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	for xdg, want := range map[string]string{
		"":         "/home/user/.local/state/t3-ate-sync/ate/a%2Fb.json",
		"relative": "/home/user/.local/state/t3-ate-sync/ate/a%2Fb.json",
		"/state":   "/state/t3-ate-sync/ate/a%2Fb.json",
	} {
		t.Setenv("XDG_STATE_HOME", xdg)
		if got, err := statePath("ate", "a/b"); err != nil || got != want {
			t.Errorf("XDG_STATE_HOME=%q: %q, %v, want %q", xdg, got, err, want)
		}
	}
}
