package mandoline

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRunPinsAndCachesTheDiff(t *testing.T) {
	workspace, root, commit := checkout(t)
	program := filepath.Join(t.TempDir(), "mandoline")
	if err := os.WriteFile(program, []byte(`#!/bin/sh
if [ "$1" = --version ]; then
    echo 'mandoline 0.27.1 fixture'
    exit 0
fi
if [ "$1 $2" = 'pack list' ]; then
    echo '{"command":"pack list","schema_version":1,"registries":[],"bundled":[{"name":"fixture","disabled":false}]}'
    exit 0
fi
if [ "$1 $2 $3" = 'pack taint list' ]; then
    echo '{"libraries":[{"name":"fixture","ecosystem":"go","bundled":true}]}'
    exit 0
fi
test "$#" = 5 && test "$1 $2 $3 $4" = 'diff --json --no-cache --base' || exit 2
printf '{"schemaVersion":1,"command":"slice","base":"%s"}\n' "$5"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	req := Request{Command: "diff", Commit: commit, Base: commit}
	got := run(context.Background(), workspace, program, false, req, fixtureMain(commit))
	if got.Status != "complete" || got.ToolVersion != toolVersion || got.Commit != commit {
		t.Fatalf("analysis: %+v", got)
	}
	for _, catalog := range []string{"bundled_pack_catalog", "bundled_taint_catalog"} {
		if digest := got.PackDigests[catalog]; digest == "" || digest == got.ToolDigest {
			t.Fatalf("%s was not independently identified", catalog)
		}
	}
	cache, err := openCache(workspace)
	if err != nil {
		t.Fatal(err)
	}
	tree := git(t, root, "rev-parse", "HEAD^{tree}")
	key := cacheKey(tree, got.ToolDigest, got.PackDigests, req)
	cached, ok := cache.read(key, got)
	if !ok || !json.Valid(cached.Result) {
		t.Fatalf("complete analysis was not cached: %+v", cached)
	}
	req.Command = "edit-file"
	if got := run(context.Background(), workspace, program, false, req, fixtureMain(commit)); got.Status != "unsupported" {
		t.Fatalf("edit-file escaped allowlist: %+v", got)
	}
	req.Command = "audit"
	if got := run(context.Background(), workspace, program, false, req, fixtureMain(commit)); got.Status != "unsupported" {
		t.Fatalf("diff harness accepted a full audit: %+v", got)
	}
}

func TestCheckoutRejectsDirtyTreeAndHiddenChanges(t *testing.T) {
	for _, flag := range []string{"", "--assume-unchanged", "--skip-worktree"} {
		t.Run(flag, func(t *testing.T) {
			_, root, commit := checkout(t)
			req := Request{Commit: commit, Base: commit}
			if flag != "" {
				git(t, root, "update-index", flag, "tracked.py")
			}
			if err := os.WriteFile(filepath.Join(root, "tracked.py"), []byte("changed\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := verifyCheckout(context.Background(), root, commit, false, req, nil); err == nil {
				t.Fatal("dirty checkout accepted")
			}
		})
	}
}

func TestTaskCheckoutAndBaseCannotBeSubstituted(t *testing.T) {
	workspace, root, base := checkout(t)
	git(t, root, "commit", "--allow-empty", "-qm", "head")
	head := git(t, root, "rev-parse", "HEAD")
	git(t, root, "update-ref", "refs/remotes/origin/main", head)
	if _, err := verifyCheckout(context.Background(), root, base, false, Request{Commit: head, Base: head}, nil); err == nil {
		t.Fatal("accepted a substitute diff base")
	}
	if _, err := verifyCheckout(context.Background(), root, base, true, Request{Commit: head}, nil); err == nil {
		t.Fatal("accepted an audit of a non-main commit")
	}
	if _, err := verifyCheckout(context.Background(), root, base, false, Request{Commit: head, Base: base}, nil); err != nil {
		t.Fatal(err)
	}
	decoy := filepath.Join(workspace, "other")
	if err := os.Rename(root, decoy); err != nil {
		t.Fatal(err)
	}
	if _, err := selectCheckout(workspace, false); err == nil {
		t.Fatal("accepted an arbitrary checkout")
	}
}

func TestCaptureLimitsAndSeparatesOutput(t *testing.T) {
	out := capture(context.Background(), "/bin/sh", t.TempDir(), nil, []string{"-c", "echo result; echo diagnostic >&2"})
	if out.err != nil || string(out.stdout) != "result\n" || string(out.stderr) != "diagnostic\n" {
		t.Fatalf("capture: %+v", out)
	}
	out = capture(context.Background(), "/bin/sh", t.TempDir(), nil, []string{"-c", "yes output"})
	if !out.truncated || len(out.stdout)+len(out.stderr) != outputLimit {
		t.Fatalf("size limit was not enforced")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	out = capture(ctx, "/bin/sh", t.TempDir(), nil, []string{"-c", "sleep 5"})
	if got := classify(Envelope{}, "audit", out); got.Status != "timeout" {
		t.Fatalf("timeout: %+v", got)
	}
}

func TestCacheRejectsRelativeTempInsideWorkspace(t *testing.T) {
	workspace := t.TempDir()
	t.Chdir(workspace)
	if err := os.Mkdir("relative-temp", 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", "relative-temp")
	if _, err := openCache(workspace); err == nil {
		t.Fatal("a relative temporary path placed the cache in the task workspace")
	}
}

func TestHardDeadlineBoundsNonCancelablePreparation(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	req := Request{Commit: strings.Repeat("a", 40)}
	got := runBounded(context.Background(), 20*time.Millisecond, req, func(context.Context) Envelope {
		<-release
		return Envelope{Status: "complete"}
	})
	if got.Status != "timeout" || got.Commit != req.Commit || len(got.Gaps) != 1 || got.Result != nil {
		t.Fatalf("hard deadline: %+v", got)
	}
}

func TestCoverageWarningIsIncomplete(t *testing.T) {
	raw := []byte(`{"schemaVersion":1,"command":"audit","warnings":[{"code":"no_entry_points_found"}]}`)
	got := classify(Envelope{}, "audit", captured{stdout: raw})
	if got.Status != "partial" || len(got.Gaps) != 1 || !json.Valid(got.Result) {
		t.Fatalf("warning was lost: %+v", got)
	}
}

// Run this regression with the private release binary when it is available.
func TestPinnedAnalyzer(t *testing.T) {
	program := os.Getenv("FACTORY_TEST_MANDOLINE")
	if program == "" {
		t.Skip("private Mandoline executable unavailable")
	}
	if !filepath.IsAbs(program) {
		program = filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), program)
	}
	workspace, root, base := checkout(t)
	if err := os.WriteFile(filepath.Join(root, "tracked.py"), []byte("def value():\n    return 43\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, root, "-c", "user.name=fixture", "-c", "user.email=fixture@example.com", "commit", "-qam", "head")
	head := git(t, root, "rev-parse", "HEAD")
	ctx := context.Background()
	scoped := run(ctx, workspace, program, false, Request{Command: "diff", Commit: head, Base: base}, fixtureMain(base))
	if scoped.Status != "complete" || scoped.ToolVersion != toolVersion || !json.Valid(scoped.Result) {
		t.Fatalf("pinned diff: status %s, gaps %v", scoped.Status, scoped.Gaps)
	}
	callers := run(ctx, workspace, program, false, Request{Command: "callers", Commit: head, Base: base}, fixtureMain(base))
	if (callers.Status != "complete" && callers.Status != "partial") || !json.Valid(callers.Result) {
		t.Fatalf("pinned callers: status %s, gaps %v", callers.Status, callers.Gaps)
	}
	main := filepath.Join(workspace, "main")
	if err := os.Rename(root, main); err != nil {
		t.Fatal(err)
	}
	audit := run(ctx, workspace, program, true, Request{Command: "audit", Commit: head}, fixtureMain(head))
	if audit.Status != "partial" || len(audit.Gaps) == 0 || !json.Valid(audit.Result) {
		t.Fatalf("pinned audit: status %s, gaps %v", audit.Status, audit.Gaps)
	}
	if git(t, main, "status", "--short", "--ignored") != "" {
		t.Fatal("analysis changed the checkout")
	}
}

func TestTaskPinLookupUsesAssignedCommit(t *testing.T) {
	assigned := strings.Repeat("a", 40)
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer factory-task-pin" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"main_sha": assigned})
	}))
	defer broker.Close()
	pin, err := readAssignedMain(context.Background(), broker.URL)
	if err != nil || pin != assigned {
		t.Fatalf("task pin=%q err=%v", pin, err)
	}
}

func TestMissingAssignedObjectIsFetchedWithoutChangingTheCheckout(t *testing.T) {
	_, root, base := checkout(t)
	remote := t.TempDir()
	git(t, root, "clone", "--quiet", ".", remote)
	git(t, remote, "config", "uploadpack.allowFilter", "true")
	git(t, remote, "-c", "user.name=fixture", "-c", "user.email=fixture@example.com", "commit", "--allow-empty", "-qm", "assigned main")
	assigned := git(t, remote, "rev-parse", "HEAD")
	// The remote advances again after dispatch. Fetch the assigned SHA even
	// though the caller's checkout and current remote tip both differ.
	git(t, remote, "-c", "user.name=fixture", "-c", "user.email=fixture@example.com", "commit", "--allow-empty", "-qm", "later main")
	env, err := ensureMainObject(context.Background(), root, t.TempDir(), remote, assigned, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifyCheckout(context.Background(), root, assigned, false, Request{Commit: base, Base: base}, env); err != nil {
		t.Fatalf("the assigned main object did not validate the diff: %v", err)
	}
	cmd := exec.Command("/usr/bin/git", "cat-file", "-e", assigned+"^{commit}")
	cmd.Dir = root
	if err := cmd.Run(); err == nil || git(t, root, "rev-parse", "refs/remotes/origin/main") != base {
		t.Fatal("the analysis changed the source checkout")
	}
}

func TestRunCompletesWithFetchedAssignedMain(t *testing.T) {
	workspace, root, base := checkout(t)
	remote := t.TempDir()
	git(t, root, "clone", "--quiet", ".", remote)
	git(t, remote, "config", "uploadpack.allowFilter", "true")
	git(t, remote, "config", "uploadpack.allowAnySHA1InWant", "true")
	git(t, remote, "-c", "user.name=fixture", "-c", "user.email=fixture@example.com", "commit", "--allow-empty", "-qm", "assigned main")
	assigned := git(t, remote, "rev-parse", "HEAD")
	previous := mainRemote
	mainRemote = remote
	t.Cleanup(func() { mainRemote = previous })
	program := filepath.Join(t.TempDir(), "mandoline")
	if err := os.WriteFile(program, []byte(`#!/bin/sh
if [ "$1" = --version ]; then
    echo 'mandoline 0.27.1 fixture'
    exit 0
fi
if [ "$1 $2" = 'pack list' ]; then
    echo '{"command":"pack list","schema_version":1,"registries":[],"bundled":[{"name":"fixture","disabled":false}]}'
    exit 0
fi
if [ "$1 $2 $3" = 'pack taint list' ]; then
    echo '{"libraries":[{"name":"fixture","ecosystem":"go","bundled":true}]}'
    exit 0
fi
printf '{"schemaVersion":1,"command":"slice","base":"%s"}\n' "$5"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	req := Request{Command: "diff", Commit: base, Base: base}
	// The assigned main is absent locally, so both checkout checks need the
	// fetched object store.
	if got := run(context.Background(), workspace, program, false, req, fixtureMain(assigned)); got.Status != "complete" {
		t.Fatalf("analysis with a fetched main: %+v", got)
	}
}

func fixtureMain(commit string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) {
		return commit, nil
	}
}

func checkout(t *testing.T) (string, string, string) {
	t.Helper()
	workspace := t.TempDir()
	t.Setenv("TMPDIR", t.TempDir())
	root := filepath.Join(workspace, "pr")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	git(t, root, "init", "-q")
	git(t, root, "config", "user.name", "fixture")
	git(t, root, "config", "user.email", "fixture@example.com")
	if err := os.WriteFile(filepath.Join(root, "tracked.py"), []byte("def value():\n    return 42\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, root, "add", ".")
	git(t, root, "commit", "-qm", "base")
	commit := git(t, root, "rev-parse", "HEAD")
	git(t, root, "update-ref", "refs/remotes/origin/main", commit)
	return workspace, root, commit
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("/usr/bin/git", args...)
	cmd.Dir = dir
	result, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, result)
	}
	return strings.TrimSpace(string(result))
}

func TestBrokerOriginIsTheTaskPinOrigin(t *testing.T) {
	if BrokerOrigin+"/v1/task-analysis-pin" != taskPinURL || strings.HasSuffix(BrokerOrigin, "/") || strings.Contains(BrokerOrigin, "/v1") {
		t.Fatalf("origin %q", BrokerOrigin)
	}
}

func TestTaskPinResponseBoundaries(t *testing.T) {
	sha := strings.Repeat("a", 40)
	body := `{"main_sha":"` + sha + `"}`
	atLimit := body + strings.Repeat(" ", 1024-len(body))
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"exact limit", atLimit, true},
		{"one byte over", atLimit + " ", false},
		{"empty", "", false},
		{"missing pin", "{}", false},
		{"short SHA", strings.Replace(body, sha, sha[:39], 1), false},
		{"uppercase SHA", strings.Replace(body, sha, strings.ToUpper(sha), 1), false},
		{"unknown field", strings.TrimSuffix(body, "}") + `,"extra":null}`, false},
		{"second value", body + " null", false},
		{"trailing garbage", body + "!", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			got, err := readAssignedMain(context.Background(), server.URL)
			if tc.valid {
				if err != nil || got != sha {
					t.Fatalf("pin = %q, err = %v", got, err)
				}
			} else if err == nil || got != "" {
				t.Fatalf("invalid response returned pin = %q, err = %v", got, err)
			}
		})
	}
}

func TestClassifyCallerResult(t *testing.T) {
	valid := []byte(`{"schemaVersion":1,"command":"slice"}`)
	for _, tc := range []struct {
		name   string
		output captured
		status string
	}{
		{"valid slice", captured{stdout: valid}, "complete"},
		{"empty output", captured{}, "error"},
		{"wrong command", captured{stdout: []byte(`{"schemaVersion":1,"command":"callers"}`)}, "error"},
		{"wrong version", captured{stdout: []byte(`{"schemaVersion":2,"command":"slice"}`)}, "error"},
		{"failed exit with valid result", captured{stdout: valid, err: os.ErrInvalid}, "error"},
		{"missing executable", captured{err: os.ErrNotExist}, "missing_dependency"},
		{"truncated before deadline", captured{stdout: valid, truncated: true, err: context.DeadlineExceeded}, "truncated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := classify(Envelope{Commit: "fixture"}, "callers", tc.output)
			if got.Status != tc.status || got.Commit != "fixture" {
				t.Fatalf("unexpected envelope: %+v", got)
			}
			if tc.status == "complete" {
				if string(got.Result) != string(valid) || len(got.Gaps) != 0 {
					t.Fatalf("unexpected complete result: %+v", got)
				}
			} else if got.Result != nil || len(got.Gaps) != 1 || got.Gaps[0] == "" {
				t.Fatalf("unexpected failure details: %+v", got)
			}
		})
	}
}
