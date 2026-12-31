package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/wake"
	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

// TestMain stops the background maintenance of Git. It still writes packs when a
// test ends, and then the removal of the temporary directory fails.
func TestMain(m *testing.M) {
	if len(os.Args) >= 5 && os.Args[1] == historySubcommand {
		main()
	}
	// A test of the resident mode installs this binary as the inbox hook.
	if len(os.Args) == 3 && os.Args[1] == inboxHookCommand {
		if err := runInboxHook(os.Args[2], os.Stdout); err != nil {
			panic(err)
		}
		os.Exit(0)
	}
	// The fake claude of TestRunTurnServesT3MCP runs this binary as its MCP client.
	if len(os.Args) == 3 && os.Args[1] == t3MCPClientCommand {
		if err := runT3MCPClient(os.Args[2], os.Stdout); err != nil {
			panic(err)
		}
		os.Exit(0)
	}
	// The evaluator turn of TestEvaluatorTurn runs this binary as its command.
	if len(os.Args) == 3 && os.Args[1] == evaluation.Subcommand {
		evaluateMain(os.Args[2])
		os.Exit(0)
	}
	if len(os.Args) == 5 && os.Args[1] == replayCaseSubcommand {
		os.Exit(replayCaseMain(os.Args[2], os.Args[3], os.Args[4]))
	}
	if len(os.Args) == 5 && os.Args[1] == replaySandboxSubcommand {
		procOptional = true
		os.Exit(replaySandboxMain(os.Args[2], os.Args[3], os.Args[4]))
	}
	if len(os.Args) == 2 && os.Args[1] == namespaceProbe {
		if err := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
			panic(err)
		}
		os.Exit(0)
	}
	if len(os.Args) == 5 && os.Args[1] == isolatedSubcommand {
		procOptional = true
		os.Exit(isolatedMain(os.Args[2], os.Args[3], os.Args[4]))
	}
	for name, value := range map[string]string{
		"GIT_CONFIG_COUNT": "2",
		"GIT_CONFIG_KEY_0": "gc.auto", "GIT_CONFIG_VALUE_0": "0",
		"GIT_CONFIG_KEY_1": "maintenance.auto", "GIT_CONFIG_VALUE_1": "false",
	} {
		if err := os.Setenv(name, value); err != nil {
			panic(err)
		}
	}
	os.Exit(m.Run())
}

func TestParseSpecEnviron(t *testing.T) {
	raw := []byte("FACTORY_ARTIFACTS_URL=http://artifacts.local:8080\x00ATE_ACTOR_UID=uid-123\x00COMPLEX=a=b=c\x00\x00INVALID_NO_EQ\x00=emptykey\x00")
	got := ParseSpecEnviron(raw)
	if got["FACTORY_ARTIFACTS_URL"] != "http://artifacts.local:8080" {
		t.Fatalf("unexpected url: %q", got["FACTORY_ARTIFACTS_URL"])
	}
	if got["ATE_ACTOR_UID"] != "uid-123" {
		t.Fatalf("unexpected uid: %q", got["ATE_ACTOR_UID"])
	}
	if got["COMPLEX"] != "a=b=c" {
		t.Fatalf("expected value containing '=' preserved, got %q", got["COMPLEX"])
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 parsed entries, got %v", got)
	}

	tmp := filepath.Join(t.TempDir(), "spec_environ")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadSpecEnviron(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if loaded["ATE_ACTOR_UID"] != "uid-123" {
		t.Fatalf("LoadSpecEnviron mismatch: %v", loaded)
	}
}

func TestVerifyPreCheckpointIsolation(t *testing.T) {
	makeProc := func(fds []string, tcpContent string) string {
		root := t.TempDir()
		fdDir := filepath.Join(root, "self", "fd")
		netDir := filepath.Join(root, "net")
		if err := os.MkdirAll(fdDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(netDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, fd := range fds {
			if err := os.WriteFile(filepath.Join(fdDir, fd), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		header := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
		for _, tbl := range []string{"tcp", "tcp6", "udp", "udp6"} {
			content := header
			if tbl == "tcp" && tcpContent != "" {
				content += tcpContent
			}
			if err := os.WriteFile(filepath.Join(netDir, tbl), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return root
	}

	cleanProc := makeProc([]string{"0", "1", "2", "3"}, "")
	if err := VerifyPreCheckpointIsolation(cleanProc); err != nil {
		t.Fatalf("expected clean procfs to pass, got: %v", err)
	}

	// The check allows the FD with which it reads the directory. That is a low
	// number, which depends on the tests before this one.
	extraFDProc := makeProc([]string{"0", "1", "2", "3", "907"}, "")
	if err := VerifyPreCheckpointIsolation(extraFDProc); err == nil {
		t.Fatalf("expected extra FD 907 to fail pre-checkpoint isolation")
	}

	openTCPProc := makeProc([]string{"0", "1", "2"}, "   0: 0100007F:0050 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 12345\n")
	if err := VerifyPreCheckpointIsolation(openTCPProc); err == nil {
		t.Fatalf("expected active TCP socket to fail pre-checkpoint isolation")
	}

	// Go runtime internal FDs (eventpoll, eventfd, cgroup cpu.max) must be allowed,
	// while any socket or arbitrary open file FD > 3 must still fail.
	runtimeFDProc := makeProc([]string{"0", "1", "2"}, "")
	for fd, target := range map[string]string{
		"5": "anon_inode:[eventpoll]",
		"6": "anon_inode:[eventfd]",
		"7": "/sys/fs/cgroup/kubepods/cpu.max",
		"8": "/dev/null",
	} {
		if err := os.Symlink(target, filepath.Join(runtimeFDProc, "self", "fd", fd)); err != nil {
			t.Fatal(err)
		}
	}
	if err := VerifyPreCheckpointIsolation(runtimeFDProc); err != nil {
		t.Fatalf("expected Go runtime internal FDs to pass, got: %v", err)
	}

	socketFDProc := makeProc([]string{"0", "1", "2"}, "")
	if err := os.Symlink("socket:[99999]", filepath.Join(socketFDProc, "self", "fd", "3")); err != nil {
		t.Fatal(err)
	}
	if err := VerifyPreCheckpointIsolation(socketFDProc); err == nil {
		t.Fatalf("expected socket FD 3 to fail pre-checkpoint isolation")
	}

	strayFileProc := makeProc([]string{"0", "1", "2"}, "")
	if err := os.Symlink("/etc/factory-v2/secret", filepath.Join(strayFileProc, "self", "fd", "909")); err != nil {
		t.Fatal(err)
	}
	if err := VerifyPreCheckpointIsolation(strayFileProc); err == nil {
		t.Fatalf("expected stray regular file FD 909 to fail pre-checkpoint isolation")
	}
}

func TestCheckpointRWProtocol(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()

	errCh := make(chan error, 1)
	go func() {
		buf := make([]byte, 8)
		n, err := server.Read(buf)
		if err != nil {
			errCh <- err
			return
		}
		if string(buf[:n]) != "1" {
			errCh <- errors.New("expected trigger '1'")
			return
		}
		_, err = server.Write([]byte("restore\n"))
		errCh <- err
	}()

	if err := checkpointRW(client, "test-checkpoint"); err != nil {
		t.Fatalf("checkpointRW failed: %v", err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("mock gvisor side failed: %v", err)
	}
}

func TestHealthzServer(t *testing.T) {
	srv, ln, err := StartHealthzServer("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ShutdownHealthz(srv)

	resp, err := http.Get("http://" + ln.Addr().String() + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", resp.StatusCode)
	}
}

func TestGracefulDeadline(t *testing.T) {
	cases := []struct {
		maxLife int
		want    time.Duration
	}{
		{0, 210 * time.Second},
		{3600, 3510 * time.Second},
		{300, 210 * time.Second},
		{120, 90 * time.Second},
		{60, 45 * time.Second},
		{30, 15 * time.Second},
		{15, 10 * time.Second},
		{5, 3 * time.Second},
	}
	for _, tc := range cases {
		if got := GracefulDeadline(tc.maxLife); got != tc.want {
			t.Errorf("GracefulDeadline(%d) = %v, want %v", tc.maxLife, got, tc.want)
		}
	}
}

func TestUntrackedTarGz_PathTraversalAndSizeCap(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "ok.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Symlink escaping workspace.
	if err := os.Symlink(outsideFile, filepath.Join(ws, "escape-abs")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../etc/passwd", filepath.Join(ws, "escape-rel")); err != nil {
		t.Fatal(err)
	}

	// Reject traversal & absolute paths.
	for _, bad := range []string{"../outside.txt", "/etc/passwd", "a/../../b", "escape-abs", "escape-rel"} {
		if _, err := CreateValidatedUntrackedTarGz(ws, []string{bad}, MaxUntrackedTarGzBytes); err == nil {
			t.Fatalf("expected error for bad path %q", bad)
		}
	}

	// Reject archive exceeding size cap.
	if err := os.WriteFile(filepath.Join(ws, "big.bin"), bytes.Repeat([]byte("0123456789abcdef"), 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateValidatedUntrackedTarGz(ws, []string{"big.bin"}, 128); err == nil {
		t.Fatalf("expected size cap error")
	}

	// Reject path traversal on extraction of an untrusted tar.gz.
	var malicious bytes.Buffer
	gw := gzip.NewWriter(&malicious)
	tw := tar.NewWriter(gw)
	_ = tw.WriteHeader(&tar.Header{Name: "../pwn.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 3})
	_, _ = tw.Write([]byte("bad"))
	_ = tw.Close()
	_ = gw.Close()
	if err := ExtractValidatedTarGz(t.TempDir(), malicious.Bytes(), MaxUntrackedTarGzBytes); err == nil {
		t.Fatalf("expected ExtractValidatedTarGz to reject ../pwn.txt")
	}
}

func createBaseGitBundle(t *testing.T) (bundleBytes []byte, baseSHA string) {
	t.Helper()
	return createGitBundle(t, "hello v2\n")
}

func createGitBundle(t *testing.T, readme string) (bundleBytes []byte, baseSHA string) {
	t.Helper()
	ctx := context.Background()
	repo := t.TempDir()
	if _, err := runGit(ctx, repo, "init", "--quiet"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, repo, "config", "user.name", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, repo, "config", "user.email", "test@local"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte(readme), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, repo, "add", "README.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, repo, "commit", "--quiet", "-m", "initial commit"); err != nil {
		t.Fatal(err)
	}
	shaOut, err := runGit(ctx, repo, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	baseSHA = strings.TrimSpace(shaOut)
	bundlePath := filepath.Join(t.TempDir(), "base.bundle")
	if _, err := runGit(ctx, repo, "bundle", "create", bundlePath, "HEAD"); err != nil {
		t.Fatal(err)
	}
	bundleBytes, err = os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	return bundleBytes, baseSHA
}

type mockArtifactsServer struct {
	mu           sync.Mutex
	assignment   Assignment
	inputs       map[string][]byte
	blobs        map[string][]byte
	blobSHA256   map[string]string
	events       []StreamEvent
	progress     []ProgressReport
	committed    *Manifest
	commitOrder  []string
	failBlobOnce atomic.Bool
	conflictBlob string
	revoked      atomic.Bool // The workflow revoked the grant.
	noBlobReads  bool        // The server has no route to read a blob back.
	requestWaits bool        // The server has the route that waits for a request.
	mcpCall      http.HandlerFunc
}

func newMockArtifactsServer(a Assignment, inputs map[string][]byte) (*mockArtifactsServer, *httptest.Server) {
	m := &mockArtifactsServer{
		assignment: a,
		inputs:     inputs,
		blobs:      make(map[string][]byte),
		blobSHA256: make(map[string]string),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case m.revoked.Load():
			http.Error(w, `{"error":"grant_inactive"}`, http.StatusForbidden)

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/blobs/") && !m.noBlobReads:
			m.mu.Lock()
			data, ok := m.blobs[strings.TrimPrefix(r.URL.Path, "/v1/blobs/")]
			m.mu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(data)

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/blobs/"):
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)

		case r.Method == http.MethodPost && r.URL.Path == "/v1/mcp/call" && m.mcpCall != nil:
			m.mcpCall(w, r)

		case r.Method == http.MethodGet && r.URL.Path == "/v1/assignment":
			w.Header().Set("Content-Type", "application/json")
			m.mu.Lock()
			defer m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(m.assignment)

		case r.Method == http.MethodGet && r.URL.Path == "/v1/requests/wait" && m.requestWaits:
			after, _ := strconv.Atoi(r.URL.Query().Get("after"))
			newest := 0
			for r.Context().Err() == nil && newest <= after {
				time.Sleep(5 * time.Millisecond)
				m.mu.Lock()
				newest = wake.NewestRequest(m.assignment.Inputs)
				m.mu.Unlock()
			}
			_ = json.NewEncoder(w).Encode(map[string]int{"request": newest})

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/inputs/"):
			name := strings.TrimPrefix(r.URL.Path, "/v1/inputs/")
			m.mu.Lock()
			data, ok := m.inputs[name]
			m.mu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(data)

		case r.Method == http.MethodPost && r.URL.Path == "/v1/events":
			var evt StreamEvent
			if err := json.NewDecoder(r.Body).Decode(&evt); err == nil {
				m.mu.Lock()
				m.events = append(m.events, evt)
				m.mu.Unlock()
			}
			w.WriteHeader(http.StatusAccepted)

		case r.Method == http.MethodPost && r.URL.Path == "/v1/progress":
			var rep ProgressReport
			if err := json.NewDecoder(r.Body).Decode(&rep); err == nil {
				m.mu.Lock()
				m.progress = append(m.progress, rep)
				m.mu.Unlock()
			}
			m.mu.Lock()
			generation := m.assignment.AbortGeneration
			m.mu.Unlock()
			if generation == 0 { // As a server from before the abort.
				w.WriteHeader(http.StatusAccepted)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "abort_generation": generation})

		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v1/blobs/"):
			name := strings.TrimPrefix(r.URL.Path, "/v1/blobs/")
			if m.conflictBlob == name {
				http.Error(w, "already exists with different digest", http.StatusConflict)
				return
			}
			if m.failBlobOnce.CompareAndSwap(true, false) {
				http.Error(w, "transient error", http.StatusServiceUnavailable)
				return
			}
			data, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			gotHeader := r.Header.Get("X-Content-SHA256")
			sum := sha256.Sum256(data)
			wantHex := hex.EncodeToString(sum[:])
			if gotHeader != wantHex {
				http.Error(w, "sha256 mismatch", http.StatusBadRequest)
				return
			}
			m.mu.Lock()
			if old, ok := m.blobSHA256[name]; ok && old != gotHeader {
				m.mu.Unlock()
				http.Error(w, "write-once blob", http.StatusConflict)
				return
			}
			m.blobs[name] = data
			m.blobSHA256[name] = gotHeader
			m.commitOrder = append(m.commitOrder, "blob:"+name)
			m.mu.Unlock()
			w.WriteHeader(http.StatusCreated)

		case r.Method == http.MethodPost && r.URL.Path == "/v1/commit":
			var manifest Manifest
			if err := json.NewDecoder(r.Body).Decode(&manifest); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			m.mu.Lock()
			m.committed = &manifest
			m.commitOrder = append(m.commitOrder, "commit")
			m.mu.Unlock()
			w.WriteHeader(http.StatusOK)

		default:
			http.NotFound(w, r)
		}
	}))
	return m, srv
}

func installFakeClaudeCLI(t *testing.T, script string) string {
	t.Helper()
	binDir := t.TempDir()
	claudePath := filepath.Join(binDir, "claude")
	if err := os.WriteFile(claudePath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return claudePath
}

func TestEndToEndTurn_CleanSessionAndArtifacts(t *testing.T) {
	baseBundle, baseSHA := createBaseGitBundle(t)

	// Fake Claude CLI that makes a commit, edits a tracked file (WIP), adds an
	// untracked file, writes a valid native .jsonl session AND forbidden decoy
	// SQLite/credential files, and streams Claude stream-json events to stdout.
	installFakeClaudeCLI(t, `#!/bin/sh
set -eu
if [ "${1:-}" = "--version" ]; then
  echo "2.1.329 (Claude Code)"
  exit 0
fi
# 1. Create a committed change.
printf 'committed line\n' >> README.md
git add README.md
git commit --quiet -m "feat: add line"
# 2. Leave an uncommitted tracked change (wip.patch).
printf 'wip line\n' >> README.md
# 3. Leave an untracked file (untracked.tar.gz).
printf 'new untracked file\n' > notes.txt
# 4. Write native Claude session JSONL plus forbidden SQLite/credential decoys.
slug=$(pwd | tr '/' '-')
proj="$CLAUDE_CONFIG_DIR/projects/$slug"
mkdir -p "$proj"
cat > "$proj/sess-e2e.jsonl" <<'EOF'
{"type":"user","version":"2.1.329","message":{"role":"user","content":"update README"}}
{"type":"assistant","version":"2.1.329","message":{"role":"assistant","usage":{"input_tokens":1000,"cache_read_input_tokens":2000,"context_window":200000},"content":[{"type":"tool_use","id":"toolu_1","name":"Edit","input":{"file_path":"README.md"}}]}}
{"type":"user","version":"2.1.329","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"updated README.md"}]}}
{"type":"assistant","version":"2.1.329","message":{"role":"assistant","usage":{"input_tokens":1100,"cache_read_input_tokens":2200,"context_window":200000},"content":[{"type":"text","text":"Updated README."}]}}
EOF
printf 'sqlite-bytes' > "$CLAUDE_CONFIG_DIR/state_5.sqlite"
printf '{"token":"never-archive"}' > "$CLAUDE_CONFIG_DIR/.credentials.json"
# 5. Emit stream-json events to stdout.
echo '{"type":"assistant","session_id":"sess-e2e","message":{"role":"assistant","usage":{"input_tokens":1000,"output_tokens":50,"cache_read_input_tokens":2000},"content":[{"type":"tool_use","id":"toolu_1","name":"Edit","input":{"file_path":"README.md"}}]}}'
echo '{"type":"user","session_id":"sess-e2e","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"updated README.md"}]}}'
echo '{"type":"result","session_id":"sess-e2e","result":"Updated README.","total_cost_usd":0.02}'
`)

	staticSettings := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(staticSettings, []byte(`{"autoUpdates":false}`), 0o444); err != nil {
		t.Fatal(err)
	}

	mock, srv := newMockArtifactsServer(Assignment{
		TurnID:             "turn-e2e-1",
		Role:               "reviewer",
		CLI:                "claude",
		CLIVersion:         "2.1.329",
		Model:              "claude-sonnet-4-6",
		Prompt:             "review README.md",
		BaseSHA:            baseSHA,
		SessionID:          "sess-e2e",
		Interactive:        true,
		MaxLifetimeSeconds: 180,
		Inputs:             []string{"base.bundle"},
		StaticConfigPath:   staticSettings,
		TargetFiles:        []string{"README.md"},
	}, map[string][]byte{
		"base.bundle": baseBundle,
	})
	defer srv.Close()
	// Exercise transient 503 retry on first blob upload.
	mock.failBlobOnce.Store(true)

	client, err := NewArtifactsClient(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.retryBase = 10 * time.Millisecond

	cfg := Config{
		Mode:              "direct",
		ArtifactsURL:      srv.URL,
		WorkspaceDir:      filepath.Join(t.TempDir(), "workspace"),
		WorkDir:           filepath.Join(t.TempDir(), "work"),
		MaxLifetimeSec:    180,
		HeartbeatInterval: 50 * time.Millisecond,
	}
	if err := RunTurn(context.Background(), cfg, client); err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}

	mock.mu.Lock()
	defer mock.mu.Unlock()

	if mock.committed == nil {
		t.Fatalf("expected manifest.json commit")
	}
	if mock.commitOrder[len(mock.commitOrder)-1] != "commit" {
		t.Fatalf("expected commit to be last call, got order %v", mock.commitOrder)
	}
	if !mock.committed.SessionArchived || mock.committed.HandoffBriefUsed {
		t.Fatalf("expected session_archived=true and handoff_brief_used=false, got %+v", mock.committed)
	}
	for _, wantBlob := range []string{
		"patch.bundle",
		"wip.patch",
		"untracked.tar.gz",
		"usage.json",
		"coverage.json",
		"result.json",
		"transcript.jsonl.gz",
		"session/cli_state.jsonl.gz",
	} {
		if _, ok := mock.blobs[wantBlob]; !ok {
			t.Fatalf("missing uploaded blob %q (uploaded: %v)", wantBlob, mock.commitOrder)
		}
	}
	// Verify zero SQLite or credential blobs were uploaded.
	for name := range mock.blobs {
		if IsForbiddenSessionFile(name) {
			t.Fatalf("forbidden blob %q was uploaded", name)
		}
	}
	// Verify patch.bundle is a valid git bundle that applies cleanly over base.bundle.
	verifyDir := t.TempDir()
	basePath := filepath.Join(verifyDir, "base.bundle")
	patchPath := filepath.Join(verifyDir, "patch.bundle")
	_ = os.WriteFile(basePath, baseBundle, 0o600)
	_ = os.WriteFile(patchPath, mock.blobs["patch.bundle"], 0o600)
	verifyRepo := filepath.Join(verifyDir, "repo")
	_ = os.MkdirAll(verifyRepo, 0o755)
	if err := initWorkspaceFromBundle(context.Background(), verifyRepo, basePath, baseSHA); err != nil {
		t.Fatalf("init verify repo: %v", err)
	}
	if err := applyPatchBundle(context.Background(), verifyRepo, patchPath); err != nil {
		t.Fatalf("apply uploaded patch.bundle: %v", err)
	}
	if !strings.Contains(string(mock.blobs["wip.patch"]), "wip line") {
		t.Fatalf("expected wip.patch to contain 'wip line', got %q", string(mock.blobs["wip.patch"]))
	}

	// Verify coverage.json marks README.md inspected (status complete).
	var cov CoverageReport
	if err := json.Unmarshal(mock.blobs["coverage.json"], &cov); err != nil {
		t.Fatal(err)
	}
	if cov.Status != "complete" || len(cov.InspectedFiles) != 1 || cov.InspectedFiles[0] != "README.md" {
		t.Fatalf("unexpected coverage report: %+v", cov)
	}

	// Verify stream events included tool_call, tool_result, text, usage, and done.
	seenTypes := make(map[string]bool)
	for _, ev := range mock.events {
		seenTypes[ev.Type] = true
	}
	for _, wantType := range []string{"tool_call", "tool_result", "text", "usage", "done"} {
		if !seenTypes[wantType] {
			t.Fatalf("missing stream event type %q (seen: %v)", wantType, seenTypes)
		}
	}
	if len(mock.progress) == 0 {
		t.Fatalf("expected progress reports")
	}
}

func TestEndToEndTurn_MidToolCallFallsBackToHandoffBrief(t *testing.T) {
	baseBundle, baseSHA := createBaseGitBundle(t)

	// Fake Claude CLI interrupted mid-tool-call (open tool_use without tool_result)
	// while still having a commit and WIP diff to preserve.
	installFakeClaudeCLI(t, `#!/bin/sh
set -eu
if [ "${1:-}" = "--version" ]; then
  echo "2.1.329"
  exit 0
fi
printf 'partial commit\n' >> README.md
git add README.md
git commit --quiet -m "wip: partial progress"
printf 'uncommitted change\n' >> README.md
slug=$(pwd | tr '/' '-')
proj="$CLAUDE_CONFIG_DIR/projects/$slug"
mkdir -p "$proj"
cat > "$proj/sess-open.jsonl" <<'EOF'
{"type":"assistant","version":"2.1.329","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_done","name":"Read","input":{"file_path":"README.md"}}]}}
{"type":"user","version":"2.1.329","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_done","content":"read ok"}]}}
{"type":"assistant","version":"2.1.329","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_interrupted","name":"Bash","input":{"command":"long-cmd"}}]}}
EOF
echo '{"type":"assistant","session_id":"sess-open","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_interrupted","name":"Bash"}]}}'
`)

	mock, srv := newMockArtifactsServer(Assignment{
		TurnID:             "turn-fallback-1",
		Role:               "coder",
		CLI:                "claude",
		CLIVersion:         "2.1.329",
		Prompt:             "implement change",
		BaseSHA:            baseSHA,
		SessionID:          "sess-open",
		MaxLifetimeSeconds: 180,
		Inputs:             []string{"base.bundle"},
	}, map[string][]byte{
		"base.bundle": baseBundle,
	})
	defer srv.Close()

	client, err := NewArtifactsClient(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Mode:           "direct",
		ArtifactsURL:   srv.URL,
		WorkspaceDir:   filepath.Join(t.TempDir(), "workspace"),
		WorkDir:        filepath.Join(t.TempDir(), "work"),
		MaxLifetimeSec: 180,
	}
	if err := RunTurn(context.Background(), cfg, client); err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}

	mock.mu.Lock()
	defer mock.mu.Unlock()

	if mock.committed == nil {
		t.Fatalf("expected commit")
	}
	if mock.committed.SessionArchived {
		t.Fatalf("expected session_archived=false when tail has open tool_use")
	}
	if !mock.committed.HandoffBriefUsed {
		t.Fatalf("expected handoff_brief_used=true")
	}
	if _, exists := mock.blobs["session/cli_state.jsonl.gz"]; exists {
		t.Fatalf("corrupt/open session/cli_state.jsonl.gz must not be uploaded")
	}
	brief, ok := mock.blobs["handoff_brief.md"]
	if !ok || len(brief) == 0 || len(brief) > MaxHandoffBriefBytes {
		t.Fatalf("expected valid handoff_brief.md <= 32 KiB, got ok=%v len=%d", ok, len(brief))
	}
	if !strings.Contains(string(brief), "toolu_interrupted") {
		t.Fatalf("expected handoff_brief.md to explain unmatched tool call, got:\n%s", string(brief))
	}
	// patch.bundle and wip.patch MUST still be preserved!
	if _, ok := mock.blobs["patch.bundle"]; !ok {
		t.Fatalf("expected patch.bundle to be preserved on fallback")
	}
	if _, ok := mock.blobs["wip.patch"]; !ok {
		t.Fatalf("expected wip.patch to be preserved on fallback")
	}
}

func TestPutBlob_ConflictIsFatal(t *testing.T) {
	mock, srv := newMockArtifactsServer(Assignment{TurnID: "turn-conflict"}, nil)
	defer srv.Close()
	mock.conflictBlob = "result.json"

	client, err := NewArtifactsClient(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.retryBase = 1 * time.Millisecond

	_, err = client.PutBlob(context.Background(), "result.json", []byte(`{"ok":true}`))
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on HTTP 409, got: %v", err)
	}
}

func TestPrepareEphemeralConfigDir_ClaudeAndCodex(t *testing.T) {
	now := time.Date(2026, 12, 13, 18, 30, 0, 0, time.UTC)
	sampleLine := []byte(`{"type":"user","text":"hello"}` + "\n")
	gz, err := gzipBytesDeterministic(sampleLine)
	if err != nil {
		t.Fatal(err)
	}

	// Claude restore.
	claudeStatic := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(claudeStatic, []byte(`{"autoUpdates":false}`), 0o444); err != nil {
		t.Fatal(err)
	}
	cCfg, err := PrepareEphemeralConfigDir(t.TempDir(), "/workspace", "claude", claudeStatic, "sess-123", gz, now)
	if err != nil {
		t.Fatalf("PrepareEphemeralConfigDir(claude): %v", err)
	}
	wantClaudePath := filepath.Join(cCfg.ConfigDir, "projects", "-workspace", "sess-123.jsonl")
	if cCfg.RestoredSessionPath != wantClaudePath {
		t.Fatalf("claude session path = %q, want %q", cCfg.RestoredSessionPath, wantClaudePath)
	}
	if _, err := os.Stat(filepath.Join(cCfg.ConfigDir, "settings.json")); err != nil {
		t.Fatalf("expected static settings.json copied: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cCfg.ConfigDir, ".credentials.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected zero credentials in ephemeral claude dir")
	}

	// Codex restore.
	codexStatic := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(codexStatic, []byte("disable_response_storage = true\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	xCfg, err := PrepareEphemeralConfigDir(t.TempDir(), "/workspace", "codex", codexStatic, "thread-456", gz, now)
	if err != nil {
		t.Fatalf("PrepareEphemeralConfigDir(codex): %v", err)
	}
	wantCodexPath := filepath.Join(xCfg.ConfigDir, "sessions", "2026", "12", "13", "rollout-2026-12-13T18-30-00-thread-456.jsonl")
	if xCfg.RestoredSessionPath != wantCodexPath {
		t.Fatalf("codex session path = %q, want %q", xCfg.RestoredSessionPath, wantCodexPath)
	}
	if _, err := os.Stat(filepath.Join(xCfg.ConfigDir, "config.toml")); err != nil {
		t.Fatalf("expected static config.toml copied: %v", err)
	}
	for _, forbidden := range []string{"state_5.sqlite", "auth.json"} {
		if _, err := os.Stat(filepath.Join(xCfg.ConfigDir, forbidden)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected %q absent from ephemeral codex dir", forbidden)
		}
	}
}

func TestEndToEndTurn_CommandModeProbe(t *testing.T) {
	mock, srv := newMockArtifactsServer(Assignment{
		TurnID:             "turn-probe-1",
		Role:               "spike",
		CLI:                "command",
		Command:            []string{"/bin/sh", "-c", "echo probe-ok"},
		MaxLifetimeSeconds: 60,
	}, nil)
	defer srv.Close()

	client, err := NewArtifactsClient(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Mode:           "direct",
		ArtifactsURL:   srv.URL,
		WorkspaceDir:   filepath.Join(t.TempDir(), "workspace"),
		WorkDir:        filepath.Join(t.TempDir(), "work"),
		MaxLifetimeSec: 60,
	}
	if err := RunTurn(context.Background(), cfg, client); err != nil {
		t.Fatalf("RunTurn(command) failed: %v", err)
	}

	mock.mu.Lock()
	defer mock.mu.Unlock()
	if mock.committed == nil || mock.committed.ExitCode != 0 {
		t.Fatalf("expected exit_code=0 commit, got %+v", mock.committed)
	}
	var res TurnResult
	if err := json.Unmarshal(mock.blobs["result.json"], &res); err != nil {
		t.Fatal(err)
	}
	if res.FinalText != "probe-ok" || res.Status != "completed" {
		t.Fatalf("unexpected command result: %+v", res)
	}
}

func TestAssignmentInputsUnmarshalBothShapes(t *testing.T) {
	var a1 Assignment
	if err := json.Unmarshal([]byte(`{"turn_id":"t1","inputs":["repo.bundle","cli_state.jsonl.gz"]}`), &a1); err != nil {
		t.Fatalf("unmarshal string list: %v", err)
	}
	if len(a1.Inputs) != 2 || a1.Inputs[0] != "repo.bundle" || a1.Inputs[1] != "cli_state.jsonl.gz" {
		t.Fatalf("got string inputs = %v", a1.Inputs)
	}

	var a2 Assignment
	if err := json.Unmarshal([]byte(`{
		"turn_id":"t2",
		"inputs":[
			{"name":"repo.bundle","sha256":"abc123","path":"/v1/inputs/repo.bundle"},
			{"name":"cli_state.jsonl.gz","sha256":"def456","path":"/v1/inputs/cli_state.jsonl.gz"}
		]
	}`), &a2); err != nil {
		t.Fatalf("unmarshal object list: %v", err)
	}
	if len(a2.Inputs) != 2 || a2.Inputs[0] != "repo.bundle" || a2.Inputs[1] != "cli_state.jsonl.gz" {
		t.Fatalf("got object inputs = %v", a2.Inputs)
	}
}

func TestArtifactsClientSendsPlaceholderActorJWT(t *testing.T) {
	var mu sync.Mutex
	seenPaths := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenPaths[r.Method+" "+r.URL.Path] = r.Header.Get("Authorization")
		mu.Unlock()
		switch r.URL.Path {
		case "/v1/assignment":
			_, _ = w.Write([]byte(`{"turn_id":"t-auth","role":"coder","cli":"command","command":["echo","ok"]}`))
		case "/v1/inputs/base.bundle":
			_, _ = w.Write([]byte("bundle"))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	c, err := NewArtifactsClient(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := c.GetAssignment(ctx); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := c.GetInput(ctx, "base.bundle", &buf); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PostProgress(ctx, ProgressReport{TurnID: "t-auth", Phase: "running"}); err != nil {
		t.Fatal(err)
	}
	if err := c.PostEvent(ctx, StreamEvent{TurnID: "t-auth", Type: "text", Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PutBlob(ctx, "result.json", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := c.Commit(ctx, Manifest{TurnID: "t-auth"}); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, key := range []string{
		"GET /v1/assignment",
		"GET /v1/inputs/base.bundle",
		"POST /v1/progress",
		"POST /v1/events",
		"PUT /v1/blobs/result.json",
		"POST /v1/commit",
	} {
		if got := seenPaths[key]; got != "Bearer actor-jwt" {
			t.Errorf("%s Authorization = %q, want %q", key, got, "Bearer actor-jwt")
		}
	}
}

func TestBuildCLICommandExplicitCommandOverrideAndBrokerEnvInjection(t *testing.T) {
	bin, args, err := BuildCLICommand(&Assignment{
		CLI:     "codex",
		Command: []string{"/bin/sh", "-c", "echo custom"},
	})
	if err != nil || bin != "/bin/sh" || len(args) != 2 || args[1] != "echo custom" {
		t.Fatalf("BuildCLICommand override = (%q, %v, %v)", bin, args, err)
	}

	env := mergeEnv(
		[]string{"OPENAI_BASE_URL=http://broker/v1", "ANTHROPIC_BASE_URL=http://broker/anthropic"},
		nil,
		nil,
	)
	kv := make(map[string]string, len(env))
	for _, e := range env {
		if k, v, ok := strings.Cut(e, "="); ok {
			kv[k] = v
		}
	}
	if kv["OPENAI_API_KEY"] != "broker-injected" {
		t.Errorf("unexpected openai key value %q, want broker-injected", kv["OPENAI_API_KEY"])
	}
	if kv["ANTHROPIC_API_KEY"] != "broker-injected" {
		t.Errorf("unexpected anthropic key value %q, want broker-injected", kv["ANTHROPIC_API_KEY"])
	}

	// Existing explicit keys must not be overwritten; unset base URLs must not inject keys.
	env2 := mergeEnv([]string{"OPENAI_BASE_URL=http://broker/v1"}, nil, map[string]string{
		"OPENAI_API_KEY": "explicit-placeholder",
	})
	kv2 := make(map[string]string, len(env2))
	for _, e := range env2 {
		if k, v, ok := strings.Cut(e, "="); ok {
			kv2[k] = v
		}
	}
	if kv2["OPENAI_API_KEY"] != "explicit-placeholder" {
		t.Errorf("unexpected openai key value %q, want explicit-placeholder", kv2["OPENAI_API_KEY"])
	}
	if _, ok := kv2["ANTHROPIC_API_KEY"]; ok {
		t.Errorf("anthropic key should not be injected when ANTHROPIC_BASE_URL is unset")
	}
}

func TestBuildCLICommandCodexFlagsAndBrokerBaseURL(t *testing.T) {
	t.Setenv("OPENAI_BASE_URL", "http://broker.example.test/v1")

	bin, args, err := BuildCLICommand(&Assignment{
		CLI:             "codex",
		Model:           "gpt-6.3-astra",
		ReasoningEffort: "high",
		Prompt:          "say hi",
	})
	if err != nil || bin != "codex" {
		t.Fatalf("BuildCLICommand codex = (%q, %v, %v)", bin, args, err)
	}
	want := []string{
		"exec", "--dangerously-bypass-approvals-and-sandbox", "--json", "--skip-git-repo-check",
		"-c", `model_providers.broker.base_url="http://broker.example.test/v1"`,
		"-c", `model_reasoning_effort="high"`,
		"--model", "gpt-6.3-astra",
		"-",
	}
	if strings.Join(args, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("codex args = %q, want %q", args, want)
	}

	bin, args, err = BuildCLICommand(&Assignment{
		CLI:       "codex",
		Resume:    true,
		SessionID: "sess-42",
		Prompt:    "continue",
		Env:       map[string]string{"OPENAI_BASE_URL": "http://override.example.test/v1"},
	})
	if err != nil || bin != "codex" {
		t.Fatalf("BuildCLICommand codex resume = (%q, %v, %v)", bin, args, err)
	}
	wantResume := []string{
		"exec", "resume", "--dangerously-bypass-approvals-and-sandbox", "--json", "--skip-git-repo-check",
		"-c", `model_providers.broker.base_url="http://override.example.test/v1"`,
		"sess-42", "-",
	}
	if strings.Join(args, "\x00") != strings.Join(wantResume, "\x00") {
		t.Fatalf("codex resume args = %q, want %q", args, wantResume)
	}
}

// The change under review can have hooks, MCP servers and skills in /workspace.
func TestBuildCLICommandReviewer(t *testing.T) {
	limits := []string{"--setting-sources", "user", "--strict-mcp-config", "--disallowedTools", "Bash,Edit,Write,NotebookEdit"}
	argv := func(a Assignment) []string {
		t.Helper()
		_, args, err := BuildCLICommand(&a)
		if err != nil {
			t.Fatal(err)
		}
		return args
	}
	for _, a := range []Assignment{
		{CLI: "claude", Model: "claude-sonnet-5-5"},
		{CLI: "claude", MCPConfigPath: "/work/mcp-config.json"},
		{CLI: "claude", Resume: true, SessionID: "sess-42", MCPConfigPath: "/work/mcp-config.json"},
		{CLI: "claude", TrustHooks: true, MCPConfigPath: "/work/mcp-config.json"},
	} {
		plain := argv(a)
		for role, limited := range map[string]bool{"reviewer": true, " Reviewer\n": true, "": false, "coder": false, "reviewer-helper": false} {
			a.Role = role
			want := slices.Clone(plain)
			if limited {
				want = append(want, limits...)
			}
			if got := argv(a); !slices.Equal(got, want) {
				t.Errorf("claude as %q: %q, want %q", role, got, want)
			}
		}
	}
	codex := Assignment{CLI: "codex", Model: "gpt-6.3-astra"}
	plain := argv(codex)
	codex.Role = "reviewer"
	if got := argv(codex); !slices.Equal(got, plain) {
		t.Errorf("codex as reviewer: %q, want %q", got, plain)
	}
}

// The seed settings disable all hooks, and a resident turn needs its inbox hook.
func TestBuildCLICommandClaudeTrustHooks(t *testing.T) {
	for _, trust := range []bool{true, false} {
		_, args, err := BuildCLICommand(&Assignment{CLI: "claude", TrustHooks: trust})
		if err != nil {
			t.Fatal(err)
		}
		i := slices.Index(args, "--settings")
		if (i >= 0) != trust || (trust && args[i+1] != `{"disableAllHooks":false}`) {
			t.Errorf("trust %t: %q", trust, args)
		}
	}
}

func TestBuildCLICommandClaudeAndLargePromptViaStdin(t *testing.T) {
	largePrompt := strings.Repeat("x", 200*1024) // > Linux 128 KiB MAX_ARG_STRLEN
	bin, args, err := BuildCLICommand(&Assignment{
		CLI:    "claude",
		Model:  "claude-sonnet-5-5",
		Prompt: largePrompt,
	})
	if err != nil || bin != "claude" {
		t.Fatalf("BuildCLICommand claude = (%q, %v, %v)", bin, args, err)
	}
	want := []string{"-p", "--dangerously-skip-permissions", "--output-format", "stream-json", "--verbose", "--model", "claude-sonnet-5-5"}
	if strings.Join(args, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("claude args = %q, want %q", args, want)
	}

	// Stub claude binary in PATH verifying the 200 KiB prompt arrives intact via stdin (zero E2BIG).
	binDir := t.TempDir()
	capturedPath := filepath.Join(binDir, "stdin.txt")
	stubPath := filepath.Join(binDir, "claude")
	script := "#!/bin/sh\ncat > " + capturedPath + "\nprintf '{\"type\":\"result\",\"result\":\"ok\"}\\n'\n"
	if err := os.WriteFile(stubPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	res, err := ExecuteTurnCommand(
		context.Background(),
		&Assignment{
			TurnID: "t-large-prompt",
			CLI:    "claude",
			Model:  "claude-sonnet-5-5",
			Prompt: largePrompt,
		},
		t.TempDir(),
		nil,
		10*time.Second,
		time.Second,
		nil,
	)
	if err != nil {
		t.Fatalf("ExecuteTurnCommand large claude prompt: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("exit_code = %d, want 0 (stderr=%q)", res.ExitCode, res.StderrExcerpt)
	}
	gotStdin, err := os.ReadFile(capturedPath)
	if err != nil {
		t.Fatalf("read captured stdin: %v", err)
	}
	if string(gotStdin) != largePrompt {
		t.Fatalf("stdin len = %d, want %d", len(gotStdin), len(largePrompt))
	}
}

func TestStreamAccumulatorDoesNotDoubleCountClaudeResultUsage(t *testing.T) {
	acc := newStreamAccumulator(&Assignment{CLI: "claude", Model: "claude-sonnet-5-5", ContextWindow: 200000})
	acc.ConsumeLine([]byte(`{"type":"assistant","message":{"usage":{"input_tokens":4,"output_tokens":12,"cache_read_input_tokens":27194,"cache_creation_input_tokens":3321},"content":[{"type":"text","text":"hello"}]}}`))
	acc.ConsumeLine([]byte(`{"type":"result","result":"hello","total_cost_usd":0.018,"usage":{"input_tokens":4,"output_tokens":12,"cache_read_input_tokens":27194,"cache_creation_input_tokens":3321}}`))

	if acc.usage.InputTokens != 4 || acc.usage.OutputTokens != 12 ||
		acc.usage.CacheReadInputTokens != 27194 || acc.usage.CacheCreationInputTokens != 3321 {
		t.Fatalf("claude usage double-counted or wrong: %+v", acc.usage)
	}
}

func consumeLines(cli string, lines ...string) []StreamEvent {
	acc := newStreamAccumulator(&Assignment{CLI: cli})
	var events []StreamEvent
	for _, line := range lines {
		events = append(events, acc.ConsumeLine([]byte(line))...)
	}
	return events
}

func TestStreamAccumulatorEmitsTheFinalTextOnce(t *testing.T) {
	const assistant = `{"type":"assistant","message":{"content":[{"type":"text","text":"hello"}]}}`
	for name, tc := range map[string]struct {
		lines []string
		want  []string
	}{
		"repeated result":  {[]string{assistant, `{"type":"result","result":"hello"}`}, []string{"hello"}},
		"different result": {[]string{assistant, `{"type":"result","result":"stopped"}`}, []string{"hello", "stopped"}},
		"result only":      {[]string{`{"type":"result","result":"hello"}`}, []string{"hello"}},
	} {
		acc := newStreamAccumulator(&Assignment{CLI: "claude"})
		var got []string
		for _, line := range tc.lines {
			for _, evt := range acc.ConsumeLine([]byte(line)) {
				if evt.Type == "text" {
					got = append(got, evt.Text)
				}
			}
		}
		if !slices.Equal(got, tc.want) || acc.finalText != tc.want[len(tc.want)-1] {
			t.Errorf("%s: text events = %q and final text = %q, want %q", name, got, acc.finalText, tc.want)
		}
	}
}

func TestStreamAccumulatorForwardsToolInputAndStatus(t *testing.T) {
	for name, tc := range map[string]struct {
		cli, line string
		want      StreamEvent
	}{
		"claude call": {
			"claude", `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"a","name":"Bash","input":{"command":"ls","timeout":5}}]}}`,
			StreamEvent{Type: "tool_call", ToolID: "a", ToolName: "Bash", Payload: map[string]any{"command": "ls", "timeout": 5.0}},
		},
		"call without input": {
			"claude", `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"a","name":"Bash","input":{}}]}}`,
			StreamEvent{Type: "tool_call", ToolID: "a", ToolName: "Bash"},
		},
		"claude result": {
			"claude", `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"a","content":"x.go"}]}}`,
			StreamEvent{Type: "tool_result", ToolID: "a", Text: "[a] x.go", Payload: map[string]any{"status": "completed", "output": "[a] x.go"}},
		},
		"claude error": {
			"claude", `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"a","is_error":true,"content":"denied"}]}}`,
			StreamEvent{Type: "tool_result", ToolID: "a", Text: "[a] denied", Payload: map[string]any{"status": "failed", "output": "[a] denied"}},
		},
		"function call": {
			"codex", `{"type":"function_call","call_id":"c","name":"read_file","arguments":"{\"path\":\"a.go\"}"}`,
			StreamEvent{Type: "tool_call", ToolID: "c", ToolName: "read_file", Payload: map[string]any{"path": "a.go"}},
		},
		"function call with other arguments": {
			"codex", `{"type":"function_call","call_id":"c","name":"apply","arguments":"*** Begin"}`,
			StreamEvent{Type: "tool_call", ToolID: "c", ToolName: "apply", Payload: map[string]any{"arguments": "*** Begin"}},
		},
		"codex command": {
			"codex", `{"type":"item.started","item":{"id":"i","type":"command_execution","command":"ls","aggregated_output":"","status":"in_progress"}}`,
			StreamEvent{Type: "tool_call", ToolID: "i", ToolName: "command_execution", Payload: map[string]any{"command": "ls"}},
		},
		"codex mcp call": {
			"codex", `{"type":"item.started","item":{"id":"i","type":"mcp_tool_call","server":"mesh","tool":"ask","arguments":{"to":"x"}}}`,
			StreamEvent{Type: "tool_call", ToolID: "i", ToolName: "mcp_tool_call", Payload: map[string]any{"server": "mesh", "tool": "ask", "arguments": map[string]any{"to": "x"}}},
		},
		"codex failure": {
			"codex", `{"type":"item.completed","item":{"id":"i","type":"command_execution","command":"ls","aggregated_output":"no such file","exit_code":2,"status":"failed"}}`,
			StreamEvent{Type: "tool_result", ToolID: "i", ToolName: "command_execution", Text: "no such file", Payload: map[string]any{"status": "failed", "output": "no such file"}},
		},
		"codex result without output": {
			"codex", `{"type":"item.completed","item":{"id":"i","type":"command_execution","command":"true","aggregated_output":"","exit_code":0,"status":"completed"}}`,
			StreamEvent{Type: "tool_result", ToolID: "i", ToolName: "command_execution", Payload: map[string]any{"status": "completed"}},
		},
	} {
		if got := consumeLines(tc.cli, tc.line); !reflect.DeepEqual(got, []StreamEvent{tc.want}) {
			t.Errorf("%s: events = %+v, want %+v", name, got, tc.want)
		}
	}
}

func TestToolInputInLiveEventIsBounded(t *testing.T) {
	long := strings.Repeat("é", 10_000)
	edits := make([]any, 2_000)
	for i := range edits {
		edits[i] = map[string]any{"old": "a", "new": "\x01"}
	}
	for name, input := range map[string]map[string]any{
		"one long string": {"file_path": "/workspace/a.go", "content": long},
		"nested strings":  {"file_path": "/workspace/a.go", "edits": []any{map[string]any{"old": long, "new": long}, map[string]any{"old": long, "new": long}}},
		"many values":     {"edits": edits},
	} {
		got := boundedToolInput(input)
		raw, err := json.Marshal(got)
		if err != nil || len(raw) > maxToolInputBytes || !utf8.Valid(raw) || strings.Contains(string(raw), `\ufffd`) {
			t.Errorf("%s: %d bytes, error %v", name, len(raw), err)
		}
		if path, ok := input["file_path"]; ok && got["file_path"] != path {
			t.Errorf("%s: file_path = %v, want %v", name, got["file_path"], path)
		}
		if _, ok := input["file_path"]; !ok && got["truncated"] != true {
			t.Errorf("%s: got %v, want an excerpt", name, got)
		}
	}
	if input := (map[string]any{"content": long}); len(boundedToolInput(input)) == 0 || input["content"] != long {
		t.Error("the input of the caller changed")
	}
}

func TestRunTurnLoadsStagedPromptInputWhenInlinePromptEmpty(t *testing.T) {
	var committedManifest Manifest
	var sawPromptFetch bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/assignment":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"turn_id": "t-prompt-input",
				"cli":     "command",
				"command": []string{"/bin/sh", "-c", "printf 'ok'"},
				"inputs":  []map[string]string{{"name": "prompt.md", "path": "/v1/inputs/prompt.md"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/inputs/prompt.md":
			sawPromptFetch = true
			_, _ = w.Write([]byte("reply with exact checksum ALPHA-99"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/commit":
			_ = json.NewDecoder(r.Body).Decode(&committedManifest)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	client, err := NewArtifactsClient(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		WorkspaceDir:      filepath.Join(t.TempDir(), "workspace"),
		WorkDir:           filepath.Join(t.TempDir(), "work"),
		ArtifactsURL:      srv.URL,
		MaxLifetimeSec:    30,
		HeartbeatInterval: time.Second,
	}
	if err := RunTurn(context.Background(), cfg, client); err != nil {
		t.Fatalf("RunTurn with staged prompt.md: %v", err)
	}
	if !sawPromptFetch {
		t.Fatal("expected RunTurn to fetch staged prompt.md when assignment.Prompt is empty")
	}
	if committedManifest.TurnID != "t-prompt-input" || committedManifest.ExitCode != 0 {
		t.Fatalf("unexpected committed manifest: %+v", committedManifest)
	}
}

func TestBuildCoverageReportNormalizesWorkspacePaths(t *testing.T) {
	assignment := &Assignment{
		Role:        "reviewer",
		TargetFiles: []string{"projects/factory/a.go", "./projects/factory/b.go"},
	}
	execRes := &ExecResult{
		ExitCode: 0,
		InspectedFiles: []string{
			"/workspace/projects/factory/a.go",
			"/workspace/projects/factory/b.go",
			"/workspace/.factory-review/pr.patch",
		},
		ToolsExecuted: []string{"Read"},
	}
	cov := buildCoverageReport(assignment, execRes, "/workspace")
	if cov.Status != "complete" {
		t.Fatalf("coverage status = %q, want complete (skipped=%v inspected=%v)", cov.Status, cov.SkippedFiles, cov.InspectedFiles)
	}
	if len(cov.SkippedFiles) != 0 {
		t.Fatalf("skipped_files = %v, want empty", cov.SkippedFiles)
	}
	if len(cov.InspectedFiles) != 3 || cov.InspectedFiles[1] != "projects/factory/a.go" || cov.InspectedFiles[2] != "projects/factory/b.go" {
		t.Fatalf("unexpected normalized inspected_files: %v", cov.InspectedFiles)
	}
}

func TestStreamAccumulatorParsesCodexArgumentsPaths(t *testing.T) {
	acc := newStreamAccumulator(&Assignment{CLI: "codex"})
	acc.ConsumeLine([]byte(`{"type":"function_call","call_id":"c1","name":"read_file","arguments":"{\"file_path\":\"/workspace/pkg/x.go\"}"}`))
	if _, ok := acc.inspectedFiles["/workspace/pkg/x.go"]; !ok {
		t.Fatalf("expected /workspace/pkg/x.go in inspectedFiles, got %+v", acc.inspectedFiles)
	}
}

// Only a tool that opens a file of the workspace counts for the coverage. An MCP
// call can name a changed file in its arguments (FACT-10).
func TestMCPCallsDoNotCountForCoverage(t *testing.T) {
	a := &Assignment{Role: "reviewer", CLI: "claude", TargetFiles: []string{"a.go"}}
	const (
		call = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"c1","name":"mcp__factory-run__call","input":{"tool":"metrics","path":"/workspace/a.go","file_path":"/workspace/a.go","paths":["/workspace/a.go"]}}]}}`
		read = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"r1","name":"Read","input":{"file_path":"/workspace/a.go"}}]}}`
	)
	for _, tc := range []struct {
		name, status string
		lines        []string
	}{
		{"only an MCP call", "blind", []string{call}},
		{"an MCP call and a Read", "complete", []string{call, read}},
	} {
		acc := newStreamAccumulator(a)
		for _, line := range tc.lines {
			acc.ConsumeLine([]byte(line))
		}
		cov := buildCoverageReport(a, &ExecResult{InspectedFiles: acc.SortedInspectedFiles(), ToolsExecuted: acc.SortedToolsExecuted()}, "/workspace")
		if cov.Status != tc.status || !slices.Contains(cov.ToolsExecuted, "mcp__factory-run__call") {
			t.Errorf("%s: coverage = %+v, want status %s", tc.name, cov, tc.status)
		}
	}
}

func TestInitWorkspaceFromShallowBaseBundle(t *testing.T) {
	ctx := context.Background()
	originDir := t.TempDir()
	if _, err := runGit(ctx, originDir, "init", "--quiet", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	_, _ = runGit(ctx, originDir, "config", "user.name", "tester")
	_, _ = runGit(ctx, originDir, "config", "user.email", "tester@example.com")
	if err := os.WriteFile(filepath.Join(originDir, "a.txt"), []byte("v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, originDir, "add", "a.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, originDir, "commit", "-qm", "root commit"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(originDir, "a.txt"), []byte("v2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, originDir, "add", "a.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, originDir, "commit", "-qm", "second commit"); err != nil {
		t.Fatal(err)
	}
	baseSHAOut, err := runGit(ctx, originDir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	baseSHA := strings.TrimSpace(baseSHAOut)

	// Build a --depth=1 shallow bare repo and bundle from originDir so parent commit is absent.
	shallowBare := filepath.Join(t.TempDir(), "shallow.git")
	if _, err := runGit(ctx, originDir, "init", "--bare", "--quiet", shallowBare); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, shallowBare, "fetch", "--no-tags", "--depth=1", "file://"+originDir, "refs/heads/main:refs/heads/main"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, shallowBare, "symbolic-ref", "HEAD", "refs/heads/main"); err != nil {
		t.Fatal(err)
	}
	bundlePath := filepath.Join(t.TempDir(), "base.bundle")
	if _, err := runGit(ctx, shallowBare, "bundle", "create", bundlePath, "HEAD", "refs/heads/main"); err != nil {
		t.Fatal(err)
	}

	wsDir := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := initWorkspaceFromBundle(ctx, wsDir, bundlePath, baseSHA); err != nil {
		t.Fatalf("initWorkspaceFromBundle(shallow): %v", err)
	}
	gotHead, err := runGit(ctx, wsDir, "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(gotHead) != baseSHA {
		t.Fatalf("workspace HEAD = %q (err=%v), want %q", strings.TrimSpace(gotHead), err, baseSHA)
	}
	if _, err := os.Stat(filepath.Join(wsDir, ".git", "shallow")); err != nil {
		t.Fatalf("expected .git/shallow to be recorded for shallow base.bundle: %v", err)
	}

	// Verify CaptureWorkspace builds a valid patch.bundle on top of the shallow base.
	if err := os.WriteFile(filepath.Join(wsDir, "a.txt"), []byte("v3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, wsDir, "add", "a.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, wsDir, "commit", "-qm", "agent change"); err != nil {
		t.Fatal(err)
	}
	arts, err := CaptureWorkspace(ctx, wsDir, t.TempDir(), baseSHA)
	if err != nil {
		t.Fatalf("CaptureWorkspace after shallow base: %v", err)
	}
	if len(arts.PatchBundle) == 0 || arts.HeadSHA == baseSHA {
		t.Fatalf("expected non-empty patch.bundle beyond baseSHA, got head=%q len=%d", arts.HeadSHA, len(arts.PatchBundle))
	}
}

func TestSessionMeshMCPConfigForClaudeAndCodex(t *testing.T) {
	mesh := newFakeMesh(t, nil)
	meshURL := mesh.url

	// Codex receives -c mcp_servers.session_mesh.url="..." from assignment env.
	bin, args, err := BuildCLICommand(&Assignment{
		CLI:    "codex",
		Model:  "gpt-6.3-astra",
		Prompt: "check peers",
		Env:    map[string]string{"SESSION_MESH_URL": meshURL},
	})
	if err != nil || bin != "codex" {
		t.Fatalf("BuildCLICommand codex with session-mesh = (%q, %v, %v)", bin, args, err)
	}
	wantCfg := `mcp_servers.session_mesh.url="` + meshURL + `"`
	wantHdr := `mcp_servers.session_mesh.http_headers.x-mesh-authorization="` + actorJWTPlaceholder + `"`
	var sawCodexMCP, sawCodexHdr bool
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-c" && args[i+1] == wantCfg {
			sawCodexMCP = true
		}
		if args[i] == "-c" && args[i+1] == wantHdr {
			sawCodexHdr = true
		}
	}
	if !sawCodexMCP {
		t.Fatalf("codex args missing -c %s: %q", wantCfg, args)
	}
	if !sawCodexHdr {
		t.Fatalf("codex args missing -c %s: %q", wantHdr, args)
	}

	// Malformed SESSION_MESH_URL fails closed.
	if _, _, err := BuildCLICommand(&Assignment{
		CLI: "codex",
		Env: map[string]string{"SESSION_MESH_URL": "not-a-url"},
	}); err == nil {
		t.Fatal("expected invalid SESSION_MESH_URL to fail")
	}

	// Claude receives --mcp-config <ephemeral>/mcp-config.json written by RunTurn.
	argsPath := filepath.Join(t.TempDir(), "claude-args.txt")
	installFakeClaudeCLI(t, "#!/bin/sh\nset -eu\nprintf '%s\\n' \"$@\" > "+argsPath+"\nprintf '{\"type\":\"result\",\"result\":\"ok\"}\\n'\n")

	var committed *Manifest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/assignment":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"turn_id": "t-claude-mesh",
				"cli":     "claude",
				"prompt":  "hello mesh",
				"env":     map[string]string{"SESSION_MESH_URL": meshURL},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/commit":
			var m Manifest
			_ = json.NewDecoder(r.Body).Decode(&m)
			committed = &m
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	client, err := NewArtifactsClient(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	workDir := filepath.Join(t.TempDir(), "work")
	cfg := Config{
		WorkspaceDir:      filepath.Join(t.TempDir(), "workspace"),
		WorkDir:           workDir,
		ArtifactsURL:      srv.URL,
		MaxLifetimeSec:    30,
		HeartbeatInterval: time.Second,
	}
	if err := RunTurn(context.Background(), cfg, client); err != nil {
		t.Fatalf("RunTurn claude with session-mesh: %v", err)
	}
	if committed == nil || committed.ExitCode != 0 {
		t.Fatalf("unexpected commit: %+v", committed)
	}
	rawArgs, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatalf("read captured claude args: %v", err)
	}
	wantMCPPath := filepath.Join(workDir, "cli-config", "claude", "mcp-config.json")
	if !strings.Contains(string(rawArgs), "--mcp-config\n"+wantMCPPath) {
		t.Fatalf("claude argv missing --mcp-config %s:\n%s", wantMCPPath, string(rawArgs))
	}
	rawCfg, err := os.ReadFile(wantMCPPath)
	if err != nil {
		t.Fatalf("read claude mcp-config.json: %v", err)
	}
	var parsed struct {
		MCPServers map[string]struct {
			Type       string            `json:"type"`
			URL        string            `json:"url"`
			Headers    map[string]string `json:"headers"`
			AlwaysLoad bool              `json:"alwaysLoad"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(rawCfg, &parsed); err != nil {
		t.Fatalf("parse claude mcp-config.json: %v", err)
	}
	sm := parsed.MCPServers["session-mesh"]
	if sm.Type != "http" || sm.URL != meshURL || !sm.AlwaysLoad {
		t.Fatalf("unexpected mcp-config.json session-mesh entry: %+v", sm)
	}
	if got := sm.Headers["x-mesh-authorization"]; got != actorJWTPlaceholder {
		t.Fatalf("mcp-config.json x-mesh-authorization = %q, want %q", got, actorJWTPlaceholder)
	}
	if _, hasAuth := sm.Headers["Authorization"]; hasAuth {
		t.Fatalf("mcp-config.json must not set Authorization header: %+v", sm.Headers)
	}
	if _, hasAuthLower := sm.Headers["authorization"]; hasAuthLower {
		t.Fatalf("mcp-config.json must not set authorization header: %+v", sm.Headers)
	}
}
