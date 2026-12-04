// Package wrapper runs the free-form Mandoline CLI for factory agents. It
// passes output and exit codes through, applies checkout hygiene, blocks
// mutating commands in read-only mode, and logs one bounded telemetry line
// for each call. It is a guard rail, not a sandbox boundary: the sandbox and
// its credentials stay the boundary.
package wrapper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jomcgi/homelab/projects/factory/mandoline"
	"github.com/jomcgi/homelab/projects/factory/mandoline/telemetry"
)

const (
	// ExitBlocked is the exit code for a call the read-only mode refuses.
	ExitBlocked = 2
	// ExitTimeout matches timeout(1).
	ExitTimeout = 124
	probeLimit  = 64 << 10
)

// Wrapper holds the installed configuration. main fills it from link-time
// values and the environment; tests fill it directly.
type Wrapper struct {
	Binary        string // the real Mandoline binary
	Role          string // one of roles, or "unknown"
	ReadOnly      bool   // refuse mutating commands and untrusted configuration
	Workspace     string // the task workspace; caches stay outside it
	CacheDir      string // the parse cache directory
	TelemetryPath string // the JSONL log; "" turns logging off
	// TelemetryURL is the broker route; "" turns posting off. The wrapper
	// sends a placeholder in TelemetryHeader ("authorization" or
	// "x-api-key"), and the egress gateway swaps in the actor JWT.
	TelemetryURL    string
	TelemetryHeader string
	PostTimeout     time.Duration // 0 means 250 ms
	Timeout         time.Duration // 0 means no limit
	Version         string        // the pinned Mandoline version
	Now             func() time.Time
}

// ResolveRole returns the role and mode. The environment may narrow a
// read-write build to read-only, and never the reverse.
func ResolveRole(buildRole string, buildReadOnly bool, envRole string) (string, bool) {
	role := buildRole
	if envRole != "unknown" && slices.Contains(telemetry.Roles, envRole) {
		role = envRole
	}
	if !slices.Contains(telemetry.Roles, role) {
		role = "unknown"
	}
	return role, buildReadOnly || role != "coder"
}

// Run runs one call and returns the exit code. It never fails because of
// telemetry.
func (w Wrapper) Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	start := w.now()
	inv := parseArgs(args)
	rec := record{
		TS: start.UTC().Format(time.RFC3339), MandolineVersion: w.Version, ActorRole: w.Role,
		Mode: map[bool]string{true: "ro", false: "rw"}[w.ReadOnly], Subcommand: inv.subcommand,
		FlagNames: inv.flagNames, TargetExt: inv.targetExt, Scoped: inv.scoped,
	}
	defer func() {
		rec.DurationMS = w.now().Sub(start).Milliseconds()
		w.log(rec)
		w.post(rec)
	}()
	if reason := w.refuse(inv); reason != "" {
		fmt.Fprintf(stderr, "mandoline (factory wrapper): %s\n", reason)
		rec.ExitCode, rec.ErrorClass = ExitBlocked, "blocked"
		return ExitBlocked
	}

	if w.Timeout > 0 && !longRunning[inv.subcommand] {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, w.Timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, w.Binary, args...)
	mandoline.KillGroupOnCancel(cmd)
	cmd.Env = w.env(os.Environ())
	cmd.Stdin = stdin
	out := &probe{}
	errProbe := &probe{}
	cmd.Stdout = io.MultiWriter(stdout, out)
	cmd.Stderr = io.MultiWriter(stderr, errProbe)

	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	err := cmd.Start()
	if err == nil {
		done := make(chan struct{})
		go forward(cmd, signals, done)
		err = cmd.Wait()
		close(done)
	}
	rec.StdoutBytes, rec.StderrBytes = out.n, errProbe.n

	switch {
	case ctx.Err() != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
		fmt.Fprintf(stderr, "mandoline (factory wrapper): stopped after %s; set MANDOLINE_WRAPPER_TIMEOUT to change the limit\n", w.Timeout)
		rec.ExitCode, rec.ErrorClass = ExitTimeout, "timeout"
	case err != nil && cmd.ProcessState == nil:
		fmt.Fprintf(stderr, "mandoline (factory wrapper): cannot start Mandoline: %v\n", err)
		rec.ExitCode, rec.ErrorClass = 127, "error"
	default:
		rec.ExitCode = exitCode(cmd.ProcessState)
		rec.ErrorClass, rec.EmptyResult = classify(inv, rec.ExitCode, out, errProbe)
		rec.Warning = warned(errProbe)
		if rec.ErrorClass == "unknown_cmd" {
			rec.RawCmdToken = rawToken(inv.firstToken)
		}
	}
	if inv.subcommand == "unknown" && rec.ErrorClass != "unknown_cmd" {
		// A bare symbol runs the default slice: keep it out of telemetry.
		rec.Subcommand = "slice"
	}
	return rec.ExitCode
}

// Commands that serve until stopped; the wall-clock limit skips them.
var longRunning = map[string]bool{"mcp": true, "lsp": true, "server": true}

// Read-only mode refuses these commands and actions: they write project
// files, credentials or installed packs.
var mutating = map[string][]string{
	"edit-file": nil, "install-skill": nil, "login": nil, "logout": nil,
	"note":   {"add", "remove"},
	"config": {"set", "unset"},
	"pack":   {"add", "create", "install", "remove", "update", "taint"},
}

// Read-only mode refuses options that load code, packs or configuration
// from outside the pinned binary, or that run project build tools.
var untrustedFlags = map[string]bool{
	"--config-file": true, "--registry": true, "--summary-registry": true,
	"--remote": true, "--allow-build-tools": true, "--packs-dir": true,
}

// Inline -c keys refused in read-only mode, by prefix.
var untrustedKeys = []string{"pass_plugins", "parser_linking", "summary_registry", "attest", "tls", "pack", "registry"}

// Commands that never read the project, so a checkout's .mandoline does
// not apply to them.
var projectFree = map[string]bool{
	"help": true, "version": true, "agent-context": true, "output-schema": true,
	"profile": true, "completions": true, "feedback": true, "whoami": true,
}

func (w Wrapper) refuse(inv invocation) string {
	if !w.ReadOnly {
		return ""
	}
	if actions, ok := mutating[inv.subcommand]; ok && (actions == nil || slices.Contains(actions, inv.action)) {
		return "read-only mode: `" + strings.TrimSpace(inv.subcommand+" "+inv.action) + "` changes files; use your own editing tools"
	}
	if inv.subcommand == "unknown" && inv.firstToken == "edit_file" {
		return "read-only mode: `edit_file` changes files"
	}
	for _, name := range inv.flagNames {
		if untrustedFlags[name] {
			return "read-only mode: " + name + " loads untrusted configuration, packs or code"
		}
	}
	for _, key := range inv.configKeys {
		for _, prefix := range untrustedKeys {
			if strings.HasPrefix(key, prefix) {
				return "read-only mode: -c " + prefix + "... loads untrusted configuration, packs or code"
			}
		}
	}
	if !projectFree[inv.subcommand] {
		if dir := checkoutConfig(inv.projectRoot); dir != "" {
			return "read-only mode: the checkout has a .mandoline directory, which can load packs and plugins; use factory-mandoline for attested evidence"
		}
	}
	return ""
}

// checkoutConfig returns a .mandoline directory in the project root or in
// a parent up to the Git top level, or "".
func checkoutConfig(root string) string {
	dir, err := filepath.Abs(cmp(root, "."))
	if err != nil {
		return ""
	}
	for {
		candidate := filepath.Join(dir, ".mandoline")
		if _, err := os.Lstat(candidate); err == nil {
			return candidate
		}
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return ""
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// env removes inherited Git and OTLP settings, turns off Git hooks and
// filters for an untrusted checkout, and keeps the parse cache outside the
// workspace. Read-only mode also drops inherited Mandoline settings.
func (w Wrapper) env(inherited []string) []string {
	out := make([]string, 0, len(inherited)+16)
	for _, kv := range inherited {
		key, _, _ := strings.Cut(kv, "=")
		switch {
		case strings.HasPrefix(key, "GIT_"), strings.HasPrefix(key, "OTEL_"):
			continue
		case strings.HasPrefix(key, "MANDOLINE_") && key != "MANDOLINE_NO_BANNER" &&
			(w.ReadOnly || key == "MANDOLINE_CACHE_DIR"):
			continue
		}
		out = append(out, kv)
	}
	out = append(out,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=core.hooksPath", "GIT_CONFIG_VALUE_0=/dev/null",
		"GIT_CONFIG_KEY_1=core.fsmonitor", "GIT_CONFIG_VALUE_1=false",
		"GIT_OPTIONAL_LOCKS=0", "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1",
		"GIT_GRAFT_FILE=/dev/null", "GIT_TERMINAL_PROMPT=0",
		// HOME-544-1: actor pods send no OTLP. Mandoline exports traces
		// when an OTLP endpoint variable is set.
		"OTEL_SDK_DISABLED=true", "OTEL_TRACES_EXPORTER=none",
	)
	if dir := w.cacheDir(); dir != "" {
		out = append(out, "MANDOLINE_CACHE_DIR="+dir)
	}
	return out
}

// cacheDir returns a private cache directory outside the workspace, or a
// new temporary one when the configured directory is unsafe.
func (w Wrapper) cacheDir() string {
	dir := w.CacheDir
	if dir != "" && w.Workspace != "" && beneath(w.Workspace, dir) {
		dir = ""
	}
	if dir != "" && privateDir(dir) {
		return dir
	}
	fallback, err := os.MkdirTemp("/tmp", "mandoline-cache-")
	if err != nil {
		return "/dev/null/mandoline-cache" // Fails to write; never inside the checkout.
	}
	return fallback
}

func privateDir(dir string) bool {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return false
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Getuid()
}

func beneath(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

func forward(cmd *exec.Cmd, signals <-chan os.Signal, done <-chan struct{}) {
	for {
		select {
		case sig := <-signals:
			_ = syscall.Kill(-cmd.Process.Pid, sig.(syscall.Signal))
		case <-done:
			return
		}
	}
}

func exitCode(state *os.ProcessState) int {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return state.ExitCode()
}

// classify returns the error class and whether a successful call found
// nothing. It reads only the bounded output prefix.
func classify(inv invocation, code int, stdout, stderr *probe) (string, bool) {
	text := stderr.buf.String()
	switch {
	case strings.Contains(text, "unrecognized subcommand"):
		return "unknown_cmd", false
	case strings.Contains(text, "unexpected argument"):
		return "unknown_flag", false
	case code == 1 && inv.quiet:
		return "empty_result", true // Under --quiet, 1 means no results.
	case code != 0:
		return "error", false
	case empty(stdout):
		return "empty_result", true
	}
	return "ok", false
}

// warned reports a WARN line on stderr. Mandoline logs one for any file in
// the indexed checkout that it cannot parse, so a warning does not make a
// call fail. The slice notice for leaf functions is not a warning (the same
// filter as the attested runner).
func warned(stderr *probe) bool {
	for _, line := range strings.Split(stderr.buf.String(), "\n") {
		if strings.Contains(line, " WARN ") &&
			!strings.Contains(line, "Slice produced 0 callees beyond entry point(s)") {
			return true
		}
	}
	return false
}

// probe counts bytes and keeps the first probeLimit of them.
type probe struct {
	buf bytes.Buffer
	n   int64
}

func (p *probe) Write(b []byte) (int, error) {
	p.n += int64(len(b))
	if room := probeLimit - p.buf.Len(); room > 0 {
		p.buf.Write(b[:min(room, len(b))])
	}
	return len(b), nil
}

func (w Wrapper) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

func cmp(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// TimeoutFromEnv reads MANDOLINE_WRAPPER_TIMEOUT in seconds; 0 turns the
// limit off.
func TimeoutFromEnv(value string, fallback time.Duration) time.Duration {
	seconds, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || seconds < 0 {
		return fallback
	}
	return time.Duration(seconds) * time.Second
}
