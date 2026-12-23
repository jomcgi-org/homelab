package wrapper

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/mandoline/telemetry"
)

// fake stands in for the real binary. FAKE_MODE selects its behaviour; it
// records its arguments and environment in FAKE_DIR.
const fake = `#!/bin/sh
printf '%s\n' "$@" > "$FAKE_DIR/args"
env > "$FAKE_DIR/env"
case "$FAKE_MODE" in
passthrough) printf 'line one\nline two'; printf 'diag\n' >&2; exit 3 ;;
empty) printf '{"schemaVersion":1,"command":"find","results":[]}\n'; printf 'No results found\n' >&2 ;;
found) printf '{"schemaVersion":1,"command":"find","results":[{"name":"x"}]}\n' ;;
warn) printf '{"schemaVersion":1,"command":"find","results":[{"name":"x"}]}\n'; printf '2026-12-04T00:00:00Z  WARN skipping binary file\n' >&2 ;;
leaf) printf '{"schemaVersion":1,"command":"slice","results":[{"name":"x"}]}\n'; printf '2026-12-04T00:00:00Z  WARN Slice produced 0 callees beyond entry point(s)\n' >&2 ;;
unknown) printf "error: unrecognized subcommand 'expolre'\n" >&2; exit 2 ;;
badflag) printf "error: unexpected argument '--depht' found\n" >&2; exit 2 ;;
stdin) cat ;;
sleep) sleep 30 & echo $! > "$FAKE_DIR/child"; wait ;;
*) printf 'ok\n' ;;
esac
`

type env struct {
	t   *testing.T
	dir string
	w   Wrapper
}

func setup(t *testing.T, readOnly bool) *env {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "mandoline-bin")
	if err := os.WriteFile(bin, []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(dir, "workspace")
	if err := os.Mkdir(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_DIR", dir)
	t.Setenv("FAKE_MODE", "")
	return &env{t: t, dir: dir, w: Wrapper{
		Binary: bin, Role: "reviewer", ReadOnly: readOnly, Workspace: workspace,
		CacheDir: filepath.Join(dir, "cache"), TelemetryPath: filepath.Join(dir, "telemetry.jsonl"),
		Timeout: 10 * time.Second, Version: "0.27.1",
	}}
}

func (e *env) run(stdin string, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := e.w.Run(context.Background(), args, strings.NewReader(stdin), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func (e *env) records() []record {
	e.t.Helper()
	data, err := os.ReadFile(e.w.TelemetryPath)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []record
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var r record
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			e.t.Fatalf("bad telemetry line %q: %v", line, err)
		}
		out = append(out, r)
	}
	return out
}

func (e *env) last() record {
	r := e.records()
	return r[len(r)-1]
}

func (e *env) ran() bool {
	_, err := os.Stat(filepath.Join(e.dir, "args"))
	return err == nil
}

func TestPassesOutputAndExitCodeThrough(t *testing.T) {
	e := setup(t, true)
	t.Setenv("FAKE_MODE", "passthrough")
	code, stdout, stderr := e.run("", "find", "--json", "Foo")
	if code != 3 || stdout != "line one\nline two" || stderr != "diag\n" {
		t.Fatalf("got %d %q %q", code, stdout, stderr)
	}
	args, _ := os.ReadFile(filepath.Join(e.dir, "args"))
	if string(args) != "find\n--json\nFoo\n" {
		t.Fatalf("arguments changed: %q", args)
	}
	r := e.last()
	if r.ExitCode != 3 || r.ErrorClass != "error" || r.StdoutBytes != 17 || r.StderrBytes != 5 ||
		r.Subcommand != "find" || r.ActorRole != "reviewer" || r.Mode != "ro" || r.MandolineVersion != "0.27.1" {
		t.Fatalf("record %+v", r)
	}
}

func TestPassesStdinThrough(t *testing.T) {
	e := setup(t, false)
	t.Setenv("FAKE_MODE", "stdin")
	if code, stdout, _ := e.run("patch body", "query"); code != 0 || stdout != "patch body" {
		t.Fatalf("got %d %q", code, stdout)
	}
}

func TestReadOnlyBlocksMutatingCommands(t *testing.T) {
	for _, args := range [][]string{
		{"edit-file", "a.go"},
		{"edit_file", "a.go"},
		{"--json", "edit-file"},
		{"note", "add", "x"},
		{"config", "set", "k=v"},
		{"pack", "install", "p"},
		{"install-skill"},
		{"login"},
	} {
		e := setup(t, true)
		code, stdout, stderr := e.run("", args...)
		if code != ExitBlocked || stdout != "" || !strings.Contains(stderr, "read-only mode") || e.ran() {
			t.Fatalf("%v: got %d %q %q ran=%v", args, code, stdout, stderr, e.ran())
		}
		if r := e.last(); r.ErrorClass != "blocked" || r.ExitCode != ExitBlocked {
			t.Fatalf("%v: record %+v", args, r)
		}
	}
}

func TestReadOnlyAllowsReadingSubcommands(t *testing.T) {
	for _, args := range [][]string{{"note", "list"}, {"config", "get", "k"}, {"pack", "list", "--json"}, {"--help"}, {"--version"}} {
		e := setup(t, true)
		if code, _, _ := e.run("", args...); code != 0 || !e.ran() {
			t.Fatalf("%v: got %d", args, code)
		}
	}
}

func TestReadWriteAllowsEdits(t *testing.T) {
	e := setup(t, false)
	if code, _, _ := e.run("", "edit-file", "a.go"); code != 0 || !e.ran() {
		t.Fatalf("got %d", code)
	}
}

func TestReadOnlyRejectsUntrustedConfiguration(t *testing.T) {
	for _, args := range [][]string{
		{"pack", "run", "--registry", "https://example.test"},
		{"--config-file", "x.toml", "find", "Foo"},
		{"--config-file=x.toml", "find"},
		{"-c", "pass_plugins.paths=[\"x.so\"]", "find"},
		{"--remote", "127.0.0.1:9100", "find"},
		{"--allow-build-tools", "reach"},
	} {
		e := setup(t, true)
		if code, _, stderr := e.run("", args...); code != ExitBlocked || e.ran() || !strings.Contains(stderr, "untrusted") {
			t.Fatalf("%v: got %d %q", args, code, stderr)
		}
	}
	e := setup(t, true)
	if code, _, _ := e.run("", "-c", "max_depth=20", "find", "Foo"); code != 0 {
		t.Fatalf("a plain -c key was blocked: %d", code)
	}
}

func TestReadOnlyRejectsCheckoutMandolineDirectory(t *testing.T) {
	e := setup(t, true)
	repo := filepath.Join(e.w.Workspace, "pr")
	for _, dir := range []string{filepath.Join(repo, ".git"), filepath.Join(repo, ".mandoline"), filepath.Join(repo, "sub")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"audit", "-C", repo}, {"surface", "--project-root=" + filepath.Join(repo, "sub")}, {"pack", "run", "x", "-C", repo}} {
		if code, _, stderr := e.run("", args...); code != ExitBlocked || !strings.Contains(stderr, ".mandoline") {
			t.Fatalf("%v: got %d %q", args, code, stderr)
		}
	}
	if e.ran() {
		t.Fatal("Mandoline ran on a checkout with .mandoline")
	}
	if code, _, _ := e.run("", "agent-context", "-C", repo); code != 0 {
		t.Fatalf("a command that does not read the project was blocked: %d", code)
	}
	rw := setup(t, false)
	if code, _, _ := rw.run("", "audit", "-C", repo); code != 0 {
		t.Fatalf("read-write mode blocked: %d", code)
	}
}

func TestSanitizesEnvironmentAndKeepsCacheOutsideWorkspace(t *testing.T) {
	e := setup(t, true)
	t.Setenv("GIT_DIR", "/evil")
	t.Setenv("GIT_CONFIG_PARAMETERS", "'core.hooksPath'='/evil'")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://collector.test:4317")
	t.Setenv("MANDOLINE_PASS_PLUGINS__PATHS", "/evil.so")
	t.Setenv("MANDOLINE_CACHE_DIR", filepath.Join(e.w.Workspace, ".mandoline", "cache"))
	e.w.CacheDir = filepath.Join(e.w.Workspace, "cache") // Unsafe: inside the workspace.
	if code, _, _ := e.run("", "find", "Foo"); code != 0 {
		t.Fatalf("got %d", code)
	}
	data, _ := os.ReadFile(filepath.Join(e.dir, "env"))
	got := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		k, v, _ := strings.Cut(line, "=")
		got[k] = v
	}
	for _, k := range []string{"GIT_DIR", "GIT_CONFIG_PARAMETERS", "OTEL_EXPORTER_OTLP_ENDPOINT", "MANDOLINE_PASS_PLUGINS__PATHS"} {
		if _, ok := got[k]; ok {
			t.Errorf("%s reached Mandoline", k)
		}
	}
	for k, v := range map[string]string{
		"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_KEY_0": "core.hooksPath", "GIT_CONFIG_VALUE_0": "/dev/null",
		"GIT_CONFIG_KEY_1": "core.fsmonitor", "GIT_CONFIG_VALUE_1": "false", "GIT_OPTIONAL_LOCKS": "0",
		"GIT_NO_REPLACE_OBJECTS": "1", "GIT_NO_LAZY_FETCH": "1", "GIT_GRAFT_FILE": "/dev/null",
		"OTEL_SDK_DISABLED": "true",
	} {
		if got[k] != v {
			t.Errorf("%s=%q, want %q", k, got[k], v)
		}
	}
	cache := got["MANDOLINE_CACHE_DIR"]
	if cache == "" || beneath(e.w.Workspace, cache) {
		t.Fatalf("cache %q is inside the workspace", cache)
	}
	os.RemoveAll(cache)
	if _, err := os.Stat(filepath.Join(e.w.Workspace, "cache")); err == nil {
		t.Fatal("the wrapper created a cache inside the workspace")
	}
}

func TestPrivateCacheDirectory(t *testing.T) {
	e := setup(t, false)
	if code, _, _ := e.run("", "find"); code != 0 {
		t.Fatal(code)
	}
	info, err := os.Stat(e.w.CacheDir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("cache %v %v", info, err)
	}
}

func TestTelemetryFailureNeverChangesTheCall(t *testing.T) {
	sinks := map[string]func(dir string) string{
		"missing directory": func(dir string) string { return filepath.Join(dir, "no", "such", "t.jsonl") },
		"directory":         func(dir string) string { return dir },
		"symlink": func(dir string) string {
			p := filepath.Join(dir, "link.jsonl")
			_ = os.Symlink(filepath.Join(dir, "target"), p)
			return p
		},
		"fifo without reader": func(dir string) string {
			p := filepath.Join(dir, "fifo")
			if err := syscall.Mkfifo(p, 0o600); err != nil {
				t.Fatal(err)
			}
			return p
		},
		"unwritable": func(dir string) string {
			p := filepath.Join(dir, "ro.jsonl")
			_ = os.WriteFile(p, nil, 0o400)
			return p
		},
	}
	for name, sink := range sinks {
		e := setup(t, true)
		e.w.TelemetryPath = sink(e.dir)
		t.Setenv("FAKE_MODE", "passthrough")
		start := time.Now()
		code, stdout, stderr := e.run("", "find", "Foo")
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("%s: call took %s", name, elapsed)
		}
		if code != 3 || stdout != "line one\nline two" || stderr != "diag\n" {
			t.Errorf("%s: got %d %q %q", name, code, stdout, stderr)
		}
		if _, err := os.Stat(filepath.Join(e.dir, "target")); err == nil {
			t.Errorf("%s: the log followed a symlink", name)
		}
	}
}

func TestTelemetryHoldsNoValuesOrPositionalArguments(t *testing.T) {
	e := setup(t, true)
	t.Setenv("FAKE_MODE", "found")
	secrets := []string{"SecretSymbol", "internal/payments/charge.go:42", "hunter2", "TopSecretPattern", "424242"}
	code, _, _ := e.run("", "slice", "--loc", secrets[1], "--max-depth", secrets[4],
		"--http-client="+secrets[2], "-c", "max_depth="+secrets[4], secrets[0], "--", "--"+secrets[3])
	if code != 0 {
		t.Fatal(code)
	}
	data, _ := os.ReadFile(e.w.TelemetryPath)
	for _, s := range append(secrets, "payments", "max_depth") {
		if bytes.Contains(data, []byte(s)) {
			t.Errorf("telemetry holds %q: %s", s, data)
		}
	}
	r := e.last()
	want := []string{"--http-client", "--loc", "--max-depth", "-c"}
	if !slices.Equal(r.FlagNames, want) || r.TargetExt != ".go" || r.Subcommand != "slice" || r.RawCmdToken != "" {
		t.Fatalf("record %+v", r)
	}
}

func TestBareSymbolIsRecordedAsSlice(t *testing.T) {
	e := setup(t, false)
	if code, _, _ := e.run("", "MySecretFunction", "--json"); code != 0 {
		t.Fatal(code)
	}
	data, _ := os.ReadFile(e.w.TelemetryPath)
	if r := e.last(); r.Subcommand != "slice" || bytes.Contains(bytes.ToLower(data), []byte("mysecretfunction")) {
		t.Fatalf("record %s", data)
	}
}

func TestClassifiesResults(t *testing.T) {
	cases := []struct {
		mode, class    string
		empty, warning bool
		args           []string
	}{
		{"empty", "empty_result", true, false, []string{"find", "Nope", "--json"}},
		{"found", "ok", false, false, []string{"find", "x", "--json"}},
		{"warn", "ok", false, true, []string{"find", "x", "--json"}},
		{"leaf", "ok", false, false, []string{"slice", "--loc", "a.go:1"}},
		{"badflag", "unknown_flag", false, false, []string{"find", "--depht", "3"}},
	}
	for _, c := range cases {
		e := setup(t, true)
		t.Setenv("FAKE_MODE", c.mode)
		e.run("", c.args...)
		if r := e.last(); r.ErrorClass != c.class || r.EmptyResult != c.empty || r.Warning != c.warning {
			t.Errorf("%s: record %+v", c.mode, r)
		}
	}
}

func TestRecordsHallucinatedSubcommand(t *testing.T) {
	e := setup(t, true)
	t.Setenv("FAKE_MODE", "unknown")
	if code, _, _ := e.run("", "Expolre", "--json"); code != 2 {
		t.Fatal(code)
	}
	if r := e.last(); r.ErrorClass != "unknown_cmd" || r.Subcommand != "unknown" || r.RawCmdToken != "expolre" {
		t.Fatalf("record %+v", r)
	}
}

func TestTimeoutKillsTheProcessGroup(t *testing.T) {
	e := setup(t, true)
	e.w.Timeout = 300 * time.Millisecond
	t.Setenv("FAKE_MODE", "sleep")
	start := time.Now()
	code, _, stderr := e.run("", "audit")
	if code != ExitTimeout || !strings.Contains(stderr, "MANDOLINE_WRAPPER_TIMEOUT") || time.Since(start) > 5*time.Second {
		t.Fatalf("got %d %q after %s", code, stderr, time.Since(start))
	}
	if r := e.last(); r.ErrorClass != "timeout" || r.ExitCode != ExitTimeout {
		t.Fatalf("record %+v", r)
	}
	data, err := os.ReadFile(filepath.Join(e.dir, "child"))
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	deadline := time.Now().Add(2 * time.Second)
	for running(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("child %d survived the timeout", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// running reports whether the process still runs. Kill with signal 0 also
// succeeds for a zombie, and a killed orphan stays one in a container whose
// PID 1 does not reap it.
func running(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	// The state follows the command name, which is in parentheses.
	return !bytes.HasPrefix(stat[bytes.LastIndexByte(stat, ')')+1:], []byte(" Z"))
}

func TestTelemetryRotatesAtTheCap(t *testing.T) {
	e := setup(t, false)
	if err := os.WriteFile(e.w.TelemetryPath, bytes.Repeat([]byte("x"), MaxTelemetryBytes-10), 0o600); err != nil {
		t.Fatal(err)
	}
	e.run("", "find")
	if info, err := os.Stat(e.w.TelemetryPath + ".1"); err != nil || info.Size() != MaxTelemetryBytes-10 {
		t.Fatalf("no rotation: %v", err)
	}
	if len(e.records()) != 1 {
		t.Fatal("expected one fresh line")
	}
}

func TestRoleCanNarrowButNeverWiden(t *testing.T) {
	cases := []struct {
		build    string
		ro       bool
		env      string
		wantRole string
		wantRO   bool
	}{
		{"coder", false, "", "coder", false},
		{"coder", false, "reviewer", "reviewer", true},
		{"intsec", true, "coder", "coder", true},
		{"coder", false, "root", "coder", false},
		{"bogus", false, "", "unknown", true},
	}
	for _, c := range cases {
		role, ro := ResolveRole(c.build, c.ro, c.env)
		if role != c.wantRole || ro != c.wantRO {
			t.Errorf("%+v: got %s %v", c, role, ro)
		}
	}
}

func TestTimeoutFromEnv(t *testing.T) {
	if TimeoutFromEnv("", time.Minute) != time.Minute || TimeoutFromEnv("0", time.Minute) != 0 ||
		TimeoutFromEnv("30", time.Minute) != 30*time.Second || TimeoutFromEnv("-1", time.Minute) != time.Minute {
		t.Fatal("timeout parsing")
	}
}

func TestPostsEnumEventToTheBroker(t *testing.T) {
	type got struct {
		body                []byte
		authorization, xkey string
	}
	received := make(chan got, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		received <- got{body, r.Header.Get("Authorization"), r.Header.Get("X-Api-Key")}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	for _, header := range []string{"authorization", "x-api-key"} {
		e := setup(t, true)
		e.w.TelemetryURL, e.w.TelemetryHeader = srv.URL+telemetry.Path, header
		t.Setenv("FAKE_MODE", "empty")
		if code, _, _ := e.run("", "find", "SecretSymbol", "--loc", "internal/payments/charge.go:42", "--json"); code != 0 {
			t.Fatal(code)
		}
		g := <-received
		var event telemetry.Event
		dec := json.NewDecoder(bytes.NewReader(g.body))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&event); err != nil || event.Validate() != nil {
			t.Fatalf("%s: bad event %s: %v", header, g.body, err)
		}
		want := telemetry.Event{Role: "reviewer", Subcommand: "find", Outcome: "empty_result", Lang: "go", DurationMS: event.DurationMS, StdoutBytes: event.StdoutBytes, EmptyResult: true, Scoped: true}
		if event != want {
			t.Fatalf("%s: event %+v", header, event)
		}
		for _, s := range []string{"SecretSymbol", "payments", "charge", "--loc"} {
			if bytes.Contains(g.body, []byte(s)) {
				t.Fatalf("%s: event holds %q: %s", header, s, g.body)
			}
		}
		switch header {
		case "authorization":
			if g.authorization != "Bearer factory-mandoline-telemetry" || g.xkey != "" {
				t.Fatalf("headers %+v", g)
			}
		case "x-api-key":
			if g.xkey != "factory-mandoline-telemetry" || g.authorization != "" {
				t.Fatalf("headers %+v", g)
			}
		}
	}
}

func TestBrokerFailureNeverChangesTheCall(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer slow.Close()
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	}))
	defer failing.Close()
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()
	for name, url := range map[string]string{"slow": slow.URL, "500": failing.URL, "refused": closedURL, "bad url": "http://[::1"} {
		e := setup(t, true)
		e.w.TelemetryURL = url
		t.Setenv("FAKE_MODE", "passthrough")
		start := time.Now()
		code, stdout, stderr := e.run("", "find", "Foo")
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("%s: call took %s", name, elapsed)
		}
		if code != 3 || stdout != "line one\nline two" || stderr != "diag\n" {
			t.Errorf("%s: got %d %q %q", name, code, stdout, stderr)
		}
		if len(e.records()) != 1 {
			t.Errorf("%s: the local log missed the call", name)
		}
	}
}

func TestLangFlagSetsTheTargetLanguage(t *testing.T) {
	cases := map[string][]string{
		".go":   {"find", "Foo", "--lang", "go"},
		".py":   {"find", "Foo", "--lang=python"},
		".bzl":  {"find", "Foo", "--lang", "starlark,go"},
		".ts":   {"outline", "a.go", "--lang", "typescript"}, // --lang wins
		"other": {"find", "Foo", "--lang", "cobol"},
		"none":  {"find", "Foo"},
	}
	for want, args := range cases {
		if got := parseArgs(args).targetExt; got != want {
			t.Errorf("%v: got %q, want %q", args, got, want)
		}
	}
}

func TestScopedDetection(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want bool
	}{
		{"bare find", []string{"find", "Foo"}, false},
		{"workspace root", []string{"find", "Foo", "-C", "/data/workspace"}, false},
		{"dot root", []string{"find", "Foo", "-C", "."}, false},
		{"lang flag", []string{"find", "Foo", "--lang", "go"}, true},
		{"include flag", []string{"find", "Foo", "--include", "projects/factory/**"}, true},
		{"subdir root", []string{"find", "Foo", "-C", "projects/factory"}, true},
		{"file target", []string{"outline", "a.go"}, true},
	}
	for _, c := range cases {
		if got := parseArgs(c.args).scoped; got != c.want {
			t.Errorf("%s (%v): got %v, want %v", c.name, c.args, got, c.want)
		}
	}
}

func TestFlagNameBoundaries(t *testing.T) {
	long := "--" + strings.Repeat("a", 40)
	for _, tc := range []struct {
		name       string
		args, want []string
	}{
		{"length limits", []string{long + "x", "-abcd", "-aBc", long}, []string{long, "-aBc"}},
		{"malformed names", []string{"--Mixed", "--bad_name", "-7", "---"}, nil},
		{"consumed and positional values", []string{"--output", "--quiet", "--json=yes", "--json", "--", "-q"}, []string{"--json", "--output"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseArgs(tc.args).flagNames; !slices.Equal(got, tc.want) {
				t.Fatalf("flag names = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestProcessFailures(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		code         int
	}{
		{"missing executable", "", 127},
		{"child exits 127", "exit 127", 127},
		{"maximum exit status", "exit 255", 255},
		{"terminated by signal", "kill -TERM $$", 128 + int(syscall.SIGTERM)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t, false)
			e.w.Binary = filepath.Join(e.dir, "child")
			if tc.script != "" {
				if err := os.WriteFile(e.w.Binary, []byte("#!/bin/sh\n"+tc.script+"\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			code, _, stderr := e.run("", "find")
			if code != tc.code {
				t.Errorf("exit code = %d, want %d", code, tc.code)
			}
			if tc.script == "" {
				if !strings.Contains(stderr, "cannot start Mandoline") || !strings.Contains(stderr, e.w.Binary) {
					t.Errorf("missing start error in stderr %q", stderr)
				}
			} else if stderr != "" {
				t.Errorf("unexpected stderr %q", stderr)
			}
			if r := e.last(); r.ExitCode != tc.code || r.ErrorClass != "error" {
				t.Errorf("recorded exit %d, class %q", r.ExitCode, r.ErrorClass)
			}
		})
	}
}
