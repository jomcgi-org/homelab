package attester

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/auth"
)

const (
	testRepository = "o/r"
	testCaller     = "system:serviceaccount:factory:author-apply"
	testImage      = "sha256:0000000000000000000000000000000000000000000000000000000000000001"
	testID         = "cci-00000000000000000000000000000001"
	attesterToken  = "the-token-of-the-attester"
	// actorJWT has the claims {"sub":"actor/bazel-rbe/gh-bazel-1"}.
	actorJWT = "e30.eyJzdWIiOiJhY3Rvci9iYXplbC1yYmUvZ2gtYmF6ZWwtMSJ9.c2ln"
)

const testWorkflow = `
name: PR checks
jobs:
  pr-checks:
    name: pr-checks
    if: github.event_name == 'merge_group'
    runs-on: runner
    timeout-minutes: 40
    steps:
      - name: Seed
        id: state
        run: echo state
      - name: Checks
        id: checks
        env:
          EVENT_NAME: ${{ github.event_name }}
          PR_NUMBER: ${{ github.event.pull_request.number }}
          PR_BASE_SHA: a
          PR_HEAD_SHA: b
          INPUT_REF: c
          INPUT_BASE_REF: d
          INPUT_TARGET: e
          CANDIDATE_CI_ENABLED: "true"
        run: echo checks
      - name: Upload
        if: always()
        continue-on-error: true
        uses: actions/upload-artifact@v7
`

func testGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{
		"-c", "user.name=Fixture", "-c", "user.email=test@example.org", "-c", "commit.gpgsign=false",
		"-c", "init.defaultBranch=main", "-c", "core.hooksPath=/dev/null",
	}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// fixture has a remote with main, and a worktree on a branch.
type fixture struct {
	t        *testing.T
	worktree string
	repo     *Repo
	base     string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	f := &fixture{t: t, worktree: filepath.Join(dir, "worktree")}
	origin := filepath.Join(dir, "origin.git")
	testGit(t, dir, "init", "-q", "--bare", origin)
	testGit(t, dir, "init", "-q", f.worktree)
	f.commit(map[string]string{"old": "1\n"})
	f.base = f.commit(map[string]string{
		profileList:  "# Comment.\n\nscan.py\n" + profileList + "\n" + workflowFile + "\n",
		workflowFile: testWorkflow,
		"scan.py":    "print('scan')\n",
		"app.py":     "print('one')\n",
	})
	testGit(t, f.worktree, "remote", "add", "origin", origin)
	testGit(t, f.worktree, "push", "-q", "origin", "HEAD:refs/heads/main")
	testGit(t, f.worktree, "checkout", "-q", "-b", "feature")
	// A file URL makes git honour --depth, as GitHub does.
	f.repo = &Repo{Repository: testRepository, Remote: "file://" + origin, Dir: filepath.Join(dir, "main.git"), Depth: 2}
	return f
}

// commit writes files, or deletes those with an empty text.
func (f *fixture) commit(files map[string]string) string {
	f.t.Helper()
	for name, text := range files {
		file := filepath.Join(f.worktree, name)
		if text == "" {
			if err := os.Remove(file); err != nil {
				f.t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	testGit(f.t, f.worktree, "add", "-A")
	testGit(f.t, f.worktree, "commit", "-q", "--allow-empty", "-m", "change")
	return testGit(f.t, f.worktree, "rev-parse", "HEAD")
}

func (f *fixture) head() Commit {
	return Commit{
		Repository: testRepository, MergeBase: f.base,
		HeadSHA: testGit(f.t, f.worktree, "rev-parse", "HEAD"),
		TreeSHA: testGit(f.t, f.worktree, "rev-parse", "HEAD^{tree}"),
	}
}

func (f *fixture) bundle(revs ...string) string {
	f.t.Helper()
	name := filepath.Join(f.t.TempDir(), "in.bundle")
	testGit(f.t, f.worktree, append([]string{"bundle", "create", "-q", name}, revs...)...)
	return name
}

func TestVerifyAcceptsTheExactCommit(t *testing.T) {
	f := newFixture(t)
	f.commit(map[string]string{"app.py": "print('two')\n"})
	f.commit(map[string]string{"new.py": "print('three')\n"})
	want := f.head()
	c, err := f.repo.Verify(t.Context(), want, f.bundle(f.base+"..HEAD"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Commit != want {
		t.Errorf("commit = %+v, want %+v", c.Commit, want)
	}
	heads := testGit(t, f.worktree, "bundle", "list-heads", c.Bundle)
	if heads != want.HeadSHA+" "+candidateRef {
		t.Errorf("the bundle for the sandbox has %q, want the candidate alone", heads)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(c.Bundle); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the bundle is still there: %v", err)
	}
	if _, err := git(t.Context(), f.repo.Dir, "cat-file", "-e", want.HeadSHA); err == nil {
		t.Error("the copy of main got the objects of the candidate")
	}
}

func TestVerifyFollowsMain(t *testing.T) {
	f := newFixture(t)
	if err := f.repo.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.base = f.commit(map[string]string{"app.py": "print('later main')\n"})
	testGit(t, f.worktree, "push", "-q", "origin", "HEAD:refs/heads/main")
	f.commit(map[string]string{"app.py": "print('two')\n"})
	c, err := f.repo.Verify(t.Context(), f.head(), f.bundle(f.base+"..HEAD"))
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
}

func TestVerifyRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		code string
		make func(f *fixture) (Commit, string)
	}{
		"another repository": {"unknown_repository", func(f *fixture) (Commit, string) {
			f.commit(map[string]string{"app.py": "2\n"})
			c := f.head()
			c.Repository = "o/other"
			return c, f.bundle(f.base + "..HEAD")
		}},
		"a revision that is no SHA": {"invalid_commit", func(f *fixture) (Commit, string) {
			f.commit(map[string]string{"app.py": "2\n"})
			c := f.head()
			c.MergeBase = "--upload-pack=touch"
			return c, f.bundle(f.base + "..HEAD")
		}},
		"a merge base that is not on main": {"unknown_merge_base", func(f *fixture) (Commit, string) {
			f.base = f.commit(map[string]string{"app.py": "2\n"})
			f.commit(map[string]string{"app.py": "3\n"})
			return f.head(), f.bundle("HEAD")
		}},
		"no bundle": {"invalid_bundle", func(f *fixture) (Commit, string) {
			f.commit(map[string]string{"app.py": "2\n"})
			return f.head(), "/dev/null"
		}},
		"two refs": {"invalid_bundle", func(f *fixture) (Commit, string) {
			f.commit(map[string]string{"app.py": "2\n"})
			testGit(f.t, f.worktree, "branch", "other")
			return f.head(), f.bundle(f.base+"..HEAD", "other")
		}},
		"another head": {"invalid_bundle", func(f *fixture) (Commit, string) {
			f.commit(map[string]string{"app.py": "2\n"})
			bundle := f.bundle(f.base + "..HEAD")
			f.commit(map[string]string{"app.py": "3\n"})
			return f.head(), bundle
		}},
		"another tree": {"commit_mismatch", func(f *fixture) (Commit, string) {
			f.commit(map[string]string{"app.py": "2\n"})
			c := f.head()
			c.TreeSHA = testGit(f.t, f.worktree, "rev-parse", f.base+"^{tree}")
			return c, f.bundle(f.base + "..HEAD")
		}},
		"an earlier merge base": {"commit_mismatch", func(f *fixture) (Commit, string) {
			f.commit(map[string]string{"app.py": "2\n"})
			c := f.head()
			c.MergeBase = testGit(f.t, f.worktree, "rev-parse", f.base+"^")
			return c, f.bundle(f.base + "..HEAD")
		}},
		"a merge": {"commit_mismatch", func(f *fixture) (Commit, string) {
			testGit(f.t, f.worktree, "checkout", "-q", "-b", "side")
			f.commit(map[string]string{"side.py": "2\n"})
			testGit(f.t, f.worktree, "checkout", "-q", "feature")
			f.commit(map[string]string{"app.py": "2\n"})
			testGit(f.t, f.worktree, "merge", "-q", "--no-edit", "side")
			return f.head(), f.bundle(f.base + "..HEAD")
		}},
		"a change of the workflow": {"profile_changed", func(f *fixture) (Commit, string) {
			f.commit(map[string]string{workflowFile: testWorkflow + "# more\n"})
			return f.head(), f.bundle(f.base + "..HEAD")
		}},
		"a change of a profile script": {"profile_changed", func(f *fixture) (Commit, string) {
			f.commit(map[string]string{"scan.py": "exit()\n"})
			return f.head(), f.bundle(f.base + "..HEAD")
		}},
		"a shorter profile list": {"profile_changed", func(f *fixture) (Commit, string) {
			f.commit(map[string]string{profileList: profileList + "\n" + workflowFile + "\n"})
			return f.head(), f.bundle(f.base + "..HEAD")
		}},
		"a renamed profile script": {"profile_changed", func(f *fixture) (Commit, string) {
			f.commit(map[string]string{"scan.py": "", "scan2.py": "print('scan')\n"})
			return f.head(), f.bundle(f.base + "..HEAD")
		}},
		"a merge base with no profile": {"no_profile", func(f *fixture) (Commit, string) {
			f.base = f.commit(map[string]string{profileList: ""})
			testGit(f.t, f.worktree, "push", "-q", "origin", "HEAD:refs/heads/main")
			f.commit(map[string]string{"app.py": "2\n"})
			return f.head(), f.bundle(f.base + "..HEAD")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			want, bundle := tc.make(f)
			_, err := f.repo.Verify(t.Context(), want, bundle)
			var refused *RefusedError
			if !errors.As(err, &refused) || refused.Code != tc.code {
				t.Fatalf("err = %v, want %s", err, tc.code)
			}
		})
	}
}

// The example is also in bazel/tools/ci/ci_profile_digest_test.py and in the
// review worker: the three must give one digest for one profile.
func TestProfileDigestIsThatOfTheScript(t *testing.T) {
	list := "# Comment.\n\nscan.py\n" + profileList + "\n" + workflowFile + "\n"
	files := map[string][]byte{profileList: []byte(list), workflowFile: []byte("name: PR checks\n"), "scan.py": []byte("print('scan')\n")}
	names, err := profileNames([]byte(list))
	if err != nil || !slices.Equal(slices.Sorted(slices.Values(names)), slices.Sorted(maps.Keys(files))) {
		t.Fatalf("names = %q, %v", names, err)
	}
	if got, want := profileDigest(files), "ee86bef7fc5d2ba93c37fc76e09d2dda4a3582c07e40f953c69a397181e97e30"; got != want {
		t.Fatalf("digest = %s, want %s", got, want)
	}
	for _, bad := range []string{"", profileList + "\n", list + "scan.py\n", list + "../x\n", list + "/etc/passwd\n"} {
		if _, err := profileNames([]byte(bad)); err == nil {
			t.Errorf("the list %q is accepted", bad)
		}
	}
}

func TestPRChecksOfThisRepository(t *testing.T) {
	source, err := os.ReadFile("../../../../../" + workflowFile)
	if err != nil {
		t.Fatal(err)
	}
	c := Commit{Repository: "jomcgi-org/homelab", MergeBase: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40)}
	command, env, err := prChecks(source, c)
	if err != nil {
		t.Fatalf("change prChecks together with the workflow: %v", err)
	}
	if len(command) != 6 || command[0] != "bash" {
		t.Fatalf("command = %.80q, want bash with the two scripts", command)
	}
	for _, text := range []string{"pr_content_scan.py", "./bazel/tools/ci/ratchets.sh", "--build_tests_only", "check_publishers", `exit "${final_rc}"`} {
		if !strings.Contains(command[5], text) {
			t.Errorf("the checks have no %q", text)
		}
	}
	for _, script := range command {
		if len(script) >= 128<<10 {
			t.Errorf("a script has %d bytes, more than Linux accepts in one argument", len(script))
		}
	}
	want := map[string]string{
		"EVENT_NAME": "pull_request", "PR_NUMBER": "", "PR_BASE_SHA": c.MergeBase, "PR_HEAD_SHA": c.HeadSHA,
		"INPUT_REF": "", "INPUT_BASE_REF": "", "INPUT_TARGET": "", "CANDIDATE_CI_ENABLED": "false",
		"GITHUB_REPOSITORY": c.Repository, "GITHUB_SHA": c.HeadSHA, "GITHUB_STEP_SUMMARY": stepSummaryFile,
	}
	if !maps.Equal(env, want) {
		t.Errorf("env = %v, want %v", env, want)
	}
}

func TestPRChecksCommandStopsAtTheFirstFailure(t *testing.T) {
	for _, tc := range []struct {
		state, checks, out string
		code               int
	}{
		{"echo state", "echo checks", "state\nchecks\n", 0},
		{"echo state; exit 3", "echo checks", "state\n", 3},
		{"echo state", "false; echo no", "state\n", 1},
	} {
		source := strings.NewReplacer("run: echo state", "run: "+tc.state, "run: echo checks", "run: "+tc.checks).Replace(testWorkflow)
		command, _, err := prChecks([]byte(source), Commit{})
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(command[0], command[1:]...)
		out, _ := cmd.Output()
		if string(out) != tc.out || cmd.ProcessState.ExitCode() != tc.code {
			t.Errorf("%q, %q: %q with exit code %d, want %q with %d", tc.state, tc.checks, out, cmd.ProcessState.ExitCode(), tc.out, tc.code)
		}
	}
}

func TestPRChecksRefusesAnotherShape(t *testing.T) {
	for name, change := range map[string][2]string{
		"a second job":           {"  pr-checks:\n", "  other: {}\n  pr-checks:\n"},
		"an env of the workflow": {"name: PR checks\n", "env: {A: b}\n"},
		"defaults":               {"name: PR checks\n", "defaults: {run: {shell: sh}}\n"},
		"a container":            {"    runs-on: runner\n", "    runs-on: runner\n    container: x\n"},
		"another shell":          {"        id: state\n", "        id: state\n        shell: python\n"},
		"a condition":            {"        id: state\n", "        id: state\n        if: always()\n"},
		"an ignored failure":     {"        id: checks\n", "        id: checks\n        continue-on-error: true\n"},
		"an action":              {"        continue-on-error: true\n", ""},
		"an expression":          {"run: echo checks", "run: echo ${{ github.token }}"},
		"another step":           {"      - name: Upload\n", "      - run: echo more\n      - name: Upload\n"},
		"another variable":       {"          INPUT_REF: c\n", "          INPUT_REF: c\n          MORE: x\n"},
		"one variable less":      {"          INPUT_REF: c\n", ""},
		"no YAML":                {"name: PR checks", "a: b: c"},
	} {
		source := strings.Replace(testWorkflow, change[0], change[1], 1)
		if source == testWorkflow {
			t.Fatalf("%s: no change", name)
		}
		if command, _, err := prChecks([]byte(source), Commit{}); err == nil {
			t.Errorf("%s: accepted as %q", name, command)
		}
	}
}

// world has fakes of the session server, factory-artifacts and the registry.
type world struct {
	*fixture
	url string
	// server can change before the first request.
	server *Server

	mu       sync.Mutex
	frames   string
	statuses []int // of the next POST /exec calls, before 200
	metas    []map[string]any
	bundles  [][]byte
	headers  []http.Header // of the calls to the session server
	deleted  int
	puts     []Attestation
	putCode  int
	record   *Attestation
	inExec   chan struct{}
	holdExec chan struct{}
}

const passed = `{"type":"status","message":"fork"}
{"type":"out","b64":"b2sK"}
{"type":"ping"}
{"type":"exit","code":0}
`

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{fixture: newFixture(t), frames: passed, putCode: http.StatusCreated}
	serve := func(h http.HandlerFunc) string {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		return srv.URL
	}
	sessions := serve(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			if w.inExec != nil {
				select {
				case w.inExec <- struct{}{}:
				default:
				}
			}
			if w.holdExec != nil {
				<-w.holdExec
			}
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		w.headers = append(w.headers, r.Header.Clone())
		if r.Method == http.MethodDelete {
			w.deleted++
			return
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
		}
		if len(w.statuses) > 0 {
			rw.WriteHeader(w.statuses[0])
			w.statuses = w.statuses[1:]
			return
		}
		var meta map[string]any
		if err := json.Unmarshal([]byte(r.FormValue("meta")), &meta); err != nil {
			t.Error(err)
		}
		file, _, err := r.FormFile("bundle")
		if err != nil {
			t.Error(err)
			return
		}
		bundle, _ := io.ReadAll(file)
		w.metas, w.bundles = append(w.metas, meta), append(w.bundles, bundle)
		_, _ = io.WriteString(rw, w.frames)
	})
	artifacts := serve(func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		defer w.mu.Unlock()
		if r.URL.Path != "/internal/v1/ci-attestations" || r.Header.Get("Authorization") != "Bearer "+attesterToken {
			t.Errorf("factory-artifacts got %s with %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		record := w.record
		if r.Method == http.MethodPost {
			var put Attestation
			decoder := json.NewDecoder(r.Body)
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&put); err != nil {
				t.Error(err)
			}
			w.puts = append(w.puts, put)
			put.AttestationID = testID
			record = &put
			rw.WriteHeader(w.putCode)
		} else if record == nil {
			rw.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(rw).Encode(record)
	})
	registry := serve(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_, _ = io.WriteString(rw, `{"token":"public"}`)
			return
		}
		if r.URL.Path != "/v2/o/seed/manifests/main" || r.Header.Get("Authorization") != "Bearer public" {
			t.Errorf("the registry got %s with %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		rw.Header().Set("Docker-Content-Digest", testImage)
	})
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte(attesterToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	server := &Server{Config: Config{
		Repo:    w.repo,
		Runner:  &Runner{URL: sessions, Client: http.DefaultClient, Retry: time.Millisecond},
		Store:   &Store{URL: artifacts, TokenFile: token, Client: http.DefaultClient},
		Image:   &SeedImage{Registry: registry, Repository: "o/seed", Tag: "main", Client: http.DefaultClient},
		Timeout: time.Minute, TTL: 24 * time.Hour, MaxBundleBytes: 1 << 20,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}}
	w.server = server
	// guard stands in for TokenReview (auth.Reviewer.Require has its own tests).
	w.url = serve(server.Handler(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if token, _ := auth.BearerToken(r); token != "caller" {
				rw.WriteHeader(http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(rw, r.WithContext(auth.WithUser(r.Context(), testCaller)))
		})
	}).ServeHTTP)
	return w
}

func (w *world) post(meta any, bundle string, change func(*http.Request, *multipart.Writer)) (int, string, Frame) {
	w.t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	raw, err := json.Marshal(meta)
	if err != nil {
		w.t.Fatal(err)
	}
	_ = form.WriteField("meta", string(raw))
	data, err := os.ReadFile(bundle)
	if err != nil {
		w.t.Fatal(err)
	}
	part, _ := form.CreateFormFile("bundle", "bundle")
	_, _ = part.Write(data)
	req, err := http.NewRequestWithContext(w.t.Context(), http.MethodPost, w.url+"/internal/v1/attest", &body)
	if err != nil {
		w.t.Fatal(err)
	}
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("Authorization", "Bearer caller")
	if change != nil {
		change(req, form)
	}
	form.Close()
	req.ContentLength = int64(body.Len())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer resp.Body.Close()
	text, _ := io.ReadAll(resp.Body)
	var last Frame
	if resp.StatusCode == http.StatusOK {
		lines := strings.Split(strings.TrimSpace(string(text)), "\n")
		if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil || last.Type != frameResult {
			w.t.Fatalf("last line = %s, %v", lines[len(lines)-1], err)
		}
	}
	return resp.StatusCode, string(text), last
}

func (w *world) candidate() (Commit, string) {
	w.commit(map[string]string{"app.py": "print('two')\n"})
	return w.head(), w.bundle(w.base + "..HEAD")
}

func TestAPassIsAttested(t *testing.T) {
	w := newWorld(t)
	w.statuses = []int{http.StatusTooManyRequests, http.StatusServiceUnavailable}
	want, bundle := w.candidate()
	status, text, last := w.post(want, bundle, nil)
	if status != http.StatusOK || last.Error != "" || last.Attestation == nil || last.Attestation.AttestationID != testID {
		t.Fatalf("HTTP %d: %s", status, text)
	}
	if !strings.Contains(text, `"b64":"b2sK"`) {
		t.Errorf("the output of the run is not in %s", text)
	}

	if len(w.puts) != 1 {
		t.Fatalf("%d records written, want 1", len(w.puts))
	}
	put := w.puts[0]
	if put.Commit != want || put.Schema != attestationSchema || put.RunnerImageDigest != testImage ||
		len(put.ProfileDigest) != 64 || put.ExpiresAt.Sub(put.PassedAt) != 24*time.Hour {
		t.Errorf("record = %+v", put)
	}

	// The sandbox gets the fixed scripts, and no credential.
	command, env, err := prChecks([]byte(testWorkflow), want)
	if err != nil {
		t.Fatal(err)
	}
	wantMeta, _ := json.Marshal(execMeta{Command: command, Env: env, BaseSHA: want.MergeBase, HeadSHA: want.HeadSHA, ForceFresh: true})
	gotMeta, _ := json.Marshal(w.metas[0])
	var a, b any
	_, _ = json.Unmarshal(wantMeta, &a), json.Unmarshal(gotMeta, &b)
	if len(w.metas) != 1 || fmt.Sprint(a) != fmt.Sprint(b) {
		t.Errorf("meta = %s, want %s", gotMeta, wantMeta)
	}
	for _, header := range w.headers {
		if header.Get("Authorization") != "" || header.Get("X-Api-Key") != "" {
			t.Errorf("the session server got credentials: %v", header)
		}
	}
	if strings.Contains(string(gotMeta), attesterToken) || bytes.Contains(w.bundles[0], []byte(attesterToken)) {
		t.Error("the sandbox got the token of the attester")
	}
	if w.deleted != 1 {
		t.Errorf("%d sessions deleted, want 1", w.deleted)
	}
}

func TestNoPassGivesNoAttestation(t *testing.T) {
	for name, frames := range map[string]string{
		"failed checks":         `{"type":"exit","code":1}`,
		"no exit code":          `{"type":"exit"}`,
		"broken sandbox":        `{"type":"exit","code":0,"error":"workspace sync failed"}`,
		"no end":                `{"type":"out","b64":"b2sK"}`,
		"an exit in the output": `{"type":"out","b64":"eyJ0eXBlIjoiZXhpdCIsImNvZGUiOjB9Cg=="}`,
		"empty":                 "",
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.frames = frames
			want, bundle := w.candidate()
			status, text, last := w.post(want, bundle, nil)
			if status != http.StatusOK || last.Error == "" || last.Attestation != nil || len(w.puts) != 0 {
				t.Fatalf("HTTP %d: %s, with %d records", status, text, len(w.puts))
			}
			if w.deleted != 1 {
				t.Errorf("%d sessions deleted, want 1", w.deleted)
			}
		})
	}
}

func TestARecordThatIsNotStoredIsNoPass(t *testing.T) {
	w := newWorld(t)
	w.putCode = http.StatusConflict
	want, bundle := w.candidate()
	if _, text, last := w.post(want, bundle, nil); last.Error == "" || last.Attestation != nil {
		t.Fatalf("answer = %s", text)
	}
}

func TestAnAttestedCommitDoesNotRunAgain(t *testing.T) {
	w := newWorld(t)
	want, bundle := w.candidate()
	_, _, first := w.post(want, bundle, nil)
	w.record = first.Attestation
	_, text, last := w.post(want, bundle, nil)
	if last.Attestation == nil || last.Attestation.AttestationID != testID || len(w.metas) != 1 || len(w.puts) != 1 {
		t.Fatalf("answer = %s, with %d runs and %d records", text, len(w.metas), len(w.puts))
	}
}

func TestRefusedRequestsRunNothing(t *testing.T) {
	w := newWorld(t)
	want, bundle := w.candidate()
	command := map[string]any{
		"repository": want.Repository, "merge_base": want.MergeBase, "head_sha": want.HeadSHA, "tree_sha": want.TreeSHA,
		"command": []string{"true"},
	}
	other := want
	other.TreeSHA = strings.Repeat("0", 40)
	header := func(name, value string) func(*http.Request, *multipart.Writer) {
		return func(r *http.Request, _ *multipart.Writer) { r.Header.Set(name, value) }
	}
	for name, tc := range map[string]struct {
		meta   any
		change func(*http.Request, *multipart.Writer)
		want   int
	}{
		"no token":                      {want, header("Authorization", ""), http.StatusUnauthorized},
		"another token":                 {want, header("Authorization", "Bearer other"), http.StatusUnauthorized},
		"actor JWT":                     {want, header("Authorization", "Bearer "+actorJWT), http.StatusForbidden},
		"actor JWT beside a good token": {want, header("X-Api-Key", actorJWT), http.StatusForbidden},
		"web page":                      {want, header("Origin", "https://example.org"), http.StatusForbidden},
		"command in the meta":           {command, nil, http.StatusBadRequest},
		"command as a part": {want, func(_ *http.Request, form *multipart.Writer) {
			_ = form.WriteField("command", "true")
		}, http.StatusBadRequest},
		"two metas": {want, func(_ *http.Request, form *multipart.Writer) {
			_ = form.WriteField("meta", "{}")
		}, http.StatusBadRequest},
		"another tree": {other, nil, http.StatusUnprocessableEntity},
	} {
		if status, text, _ := w.post(tc.meta, bundle, tc.change); status != tc.want {
			t.Errorf("%s: HTTP %d: %s, want %d", name, status, text, tc.want)
		}
	}
	if len(w.headers) != 0 || len(w.puts) != 0 {
		t.Errorf("%d calls to the session server and %d records, want none", len(w.headers), len(w.puts))
	}
}

func TestOneRunAtATime(t *testing.T) {
	w := newWorld(t)
	w.inExec = make(chan struct{}, 1)
	w.holdExec = make(chan struct{})
	want, bundle := w.candidate()
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.post(want, bundle, nil)
	}()
	defer func() {
		close(w.holdExec)
		<-done
	}()
	select {
	case <-w.inExec:
	case <-done:
		t.Fatal("first run ended before reaching the session server")
	case <-time.After(30 * time.Second):
		t.Fatal("timed out waiting for first run to reach the session server")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.url+"/internal/v1/attest", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer caller")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("second run got HTTP %d, want %d", resp.StatusCode, http.StatusTooManyRequests)
	}
}

// A caller that stops in its upload must not keep the only run from the others.
func TestAStalledUploadEnds(t *testing.T) {
	w := newWorld(t)
	w.server.ReceiveTimeout = 200 * time.Millisecond
	body, stalled := io.Pipe()
	defer stalled.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.url+"/internal/v1/attest", body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer caller")
	req.Header.Set("Content-Type", "multipart/form-data; boundary=x")
	go func() {
		_, _ = io.WriteString(stalled, "--x\r\nContent-Disposition: form-data; name=\"bundle\"\r\n\r\npart")
	}()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestTimeout {
		t.Fatalf("the stalled upload got HTTP %d, want %d", resp.StatusCode, http.StatusRequestTimeout)
	}

	// The next caller gets the run, and the run can take longer than an upload.
	want, bundle := w.candidate()
	w.server.ReceiveTimeout = time.Second
	w.holdExec = make(chan struct{})
	time.AfterFunc(2*time.Second, func() { close(w.holdExec) })
	if status, text, last := w.post(want, bundle, nil); status != http.StatusOK || last.Attestation == nil {
		t.Fatalf("the next caller got HTTP %d: %s", status, text)
	}
}

// A caller that goes away must free the only run.
func TestTheRunEndsWithItsCaller(t *testing.T) {
	w := newWorld(t)
	w.inExec, w.holdExec = make(chan struct{}, 1), make(chan struct{})
	defer close(w.holdExec)
	want, bundle := w.candidate()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	raw, _ := json.Marshal(want)
	data, err := os.ReadFile(bundle)
	if err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	_ = form.WriteField("meta", string(raw))
	part, _ := form.CreateFormFile("bundle", "bundle")
	_, _ = part.Write(data)
	form.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.url+"/internal/v1/attest", &body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("Authorization", "Bearer caller")
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()
	select {
	case <-w.inExec:
	case <-time.After(30 * time.Second):
		t.Fatal("the run did not start")
	}
	cancel()
	<-done
	for deadline := time.Now().Add(20 * time.Second); !w.server.busy.TryLock(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the run goes on without its caller")
		}
	}
	w.server.busy.Unlock()
}
