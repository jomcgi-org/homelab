package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

const fidelityCfgPath = "specs/model.cfg"

var fidelityBlocking = map[string]any{"summary": "Changes the model.", "findings": []any{
	map[string]any{"id": "specs/model.cfg:correctness", "severity": "high", "path": fidelityCfgPath, "line": 2, "title": "Breaks the model"},
}}

// fidelityReview reviews PR 7, whose head changes specs/model.cfg to
// headCfg, and returns the completed check.
func fidelityReview(t *testing.T, headCfg string, reply map[string]any, setup func(*harness)) (*harness, *fakeCheck) {
	t.Helper()
	h := newHarness(t)
	for p, data := range fidelityBase() {
		h.gh.baseFiles[p] = string(data)
	}
	h.gh.headFiles[shaA+":"+fidelityCfgPath] = headCfg
	h.gh.addPR(&fakePR{Number: 7, Head: shaA, Files: []github.PullRequestFile{{Path: fidelityCfgPath, Status: "modified", Additions: 1, Deletions: 1}}})
	if setup != nil {
		setup(h)
	}
	e, ctx, _ := h.start()
	h.k.finish(runReview(t, h, e, ctx, 7, shaA), kagent.StateCompleted, report(t, reply))
	eventually(t, "the completed review", func() bool {
		return h.gh.check(shaA).Status == "completed" && testutil.ToFloat64(h.m.InFlight) == 0
	})
	return h, h.gh.check(shaA)
}

// verdict is everything a check decides: its conclusion, title, summary,
// annotations and state, without the observe-mode record.
func verdict(t *testing.T, c *fakeCheck) string {
	t.Helper()
	st, ok := LoadState(c.Text)
	if !ok {
		t.Fatalf("the check keeps no state: %s", c.Text)
	}
	st.Fidelity = nil
	state, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	notes, _ := json.Marshal(c.Annotations)
	comment := recordedComment(c.Text)
	// The observe-mode blocks are the one allowed difference.
	for _, block := range []string{"Spec fidelity", "Arbiter"} {
		if i := strings.Index(comment, "\n\n<details>\n<summary>"+block+" · observe only"); i >= 0 {
			comment = comment[:i] + comment[i+strings.Index(comment[i:], "</details>\n")+len("</details>\n"):]
		}
	}
	return strings.Join([]string{c.Conclusion, c.Title, c.Summary, string(notes), string(state), strings.TrimSpace(comment)}, "\n---\n")
}

// The observe guarantee (docs/agents/evolution.md): a head with weakening
// deltas, and a head whose observation is unavailable, get the same
// conclusion, findings, human gate and state as a head with no delta. This
// test fails when a delta reaches the gate, a finding or the conclusion.
func TestFidelityObservationLeavesTheVerdictUnchanged(t *testing.T) {
	clean := fidelityCFG + "\\* a comment\n"
	weakened := strings.Replace(strings.Replace(fidelityCFG, "    OneWriter\n", "", 1), "MaxEpoch = 2", "MaxEpoch = 1", 1)
	for name, reply := range map[string]map[string]any{"passing": passing, "blocking": fidelityBlocking} {
		t.Run(name, func(t *testing.T) {
			_, control := fidelityReview(t, clean, reply, nil)
			if st, _ := LoadState(control.Text); st.Fidelity == nil || st.Fidelity.Status != FidelityClean {
				t.Fatalf("control observation = %+v", st.Fidelity)
			}
			want := verdict(t, control)

			h, c := fidelityReview(t, weakened, reply, nil)
			st, _ := LoadState(c.Text)
			if st.Fidelity == nil || st.Fidelity.Status != FidelityDeltas || !st.Fidelity.weakening() {
				t.Fatalf("observation = %+v", st.Fidelity)
			}
			if got := verdict(t, c); got != want {
				t.Fatalf("deltas changed the verdict:\n%s\nwant:\n%s", got, want)
			}
			if st.Gate.Needed() || h.gh.check(shaA).Conclusion != control.Conclusion {
				t.Fatalf("deltas reached the gate or the conclusion: %+v %s", st.Gate, c.Conclusion)
			}

			_, c = fidelityReview(t, weakened, reply, func(h *harness) {
				h.gh.failWith("GET /repos/"+testRepo+"/contents/"+fidelityCfgPath, 502)
			})
			if st, _ := LoadState(c.Text); st.Fidelity == nil || st.Fidelity.Status != FidelityUnavailable {
				t.Fatalf("observation after a failed read = %+v", st.Fidelity)
			}
			if got := verdict(t, c); got != want {
				t.Fatalf("an unavailable observation changed the verdict:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

func TestFidelityObservationIsRecorded(t *testing.T) {
	weakened := strings.Replace(fidelityCFG, "    OneWriter\n", "", 1)
	h, c := fidelityReview(t, weakened, passing, nil)
	st, _ := LoadState(c.Text)
	want := &FidelityObservation{Status: FidelityDeltas, Deltas: []FidelityRef{{Kind: DeltaInvariantRemoved, File: fidelityCfgPath}}}
	if !reflect.DeepEqual(st.Fidelity, want) {
		t.Fatalf("state = %+v, want %+v", st.Fidelity, want)
	}
	if n := testutil.ToFloat64(h.m.ObservedBlocks.WithLabelValues("homelab", "fidelity", "deltas")); n != 1 {
		t.Fatalf("observed blocks = %v, want 1", n)
	}
	if log := h.log.String(); !strings.Contains(log, `"msg":"observed gate"`) || !strings.Contains(log, `"gate":"fidelity"`) ||
		!strings.Contains(log, `"mode":"observe"`) || !strings.Contains(log, `"kinds":["invariant_removed"]`) {
		t.Fatalf("no structured line for the observation:\n%s", log)
	}
	comment := recordedComment(c.Text)
	block := "<details>\n<summary>Spec fidelity · observe only · 1 delta</summary>\n\n" +
		"The reviewer records these and blocks nothing: they do not change this review's result.\n\n" +
		"- `invariant_removed` in `specs/model.cfg`\n\n</details>\n"
	if !strings.Contains(comment, block) {
		t.Fatalf("comment has no fidelity block:\n%s", comment)
	}
	// Kinds and paths only: no text of the PR's files reaches the comment.
	if strings.Contains(comment, "OneWriter") || strings.Contains(c.Summary, "fidelity") {
		t.Fatalf("file text or the record reached the public output:\n%s\n%s", comment, c.Summary)
	}

	// A head out of scope keeps no record and counts nothing.
	h = newHarness(t)
	addPR7(h)
	e, ctx, _ := h.start()
	completeReview(t, h, runReview(t, h, e, ctx, 7, shaA), shaA, "review of a head with no model file")
	c = h.gh.check(shaA)
	if st, _ := LoadState(c.Text); st.Fidelity != nil || strings.Contains(recordedComment(c.Text), "Spec fidelity") ||
		strings.Contains(h.log.String(), "observed gate") {
		t.Fatalf("a head out of scope was recorded: %+v", st.Fidelity)
	}
}

// fidelityFiles is a RulesReader over two snapshots.
type fidelityFiles struct {
	base, head map[string]string
	fail       map[string]error
	truncated  bool
	panics     bool
	reads      []string
}

func (f *fidelityFiles) BranchHead(context.Context, string, string) (string, error) {
	return "base", nil
}

func (f *fidelityFiles) Tree(_ context.Context, _, ref string) (*github.Tree, error) {
	if err := f.fail["tree"]; err != nil {
		return nil, err
	}
	t := &github.Tree{Files: map[string]bool{}, Symlinks: map[string]bool{}, Truncated: f.truncated}
	for p := range f.base {
		t.Files[p] = true
	}
	return t, nil
}

func (f *fidelityFiles) FileContent(_ context.Context, _, p, ref string) ([]byte, error) {
	if f.panics {
		panic("parser bug")
	}
	f.reads = append(f.reads, ref+":"+p)
	if err := f.fail[p]; err != nil {
		return nil, err
	}
	side := f.base
	if ref == "head" {
		side = f.head
	}
	data, ok := side[p]
	if !ok {
		return nil, github.ErrNotFound
	}
	return []byte(data), nil
}

func fidelitySnapshot() map[string]string {
	out := map[string]string{}
	for p, data := range fidelityBase() {
		out[p] = string(data)
	}
	return out
}

func observeFiles(t *testing.T, f *fidelityFiles, files ...github.PullRequestFile) (*harness, *fidelity) {
	t.Helper()
	h := newHarness(t)
	e := h.engine()
	if f.head == nil {
		f.head = maps.Clone(f.base)
	}
	return h, e.observeFidelity(context.Background(), f, &e.cfg.Bindings[0], "base", "head", files, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestFidelityObservationScope(t *testing.T) {
	modified := func(p string) github.PullRequestFile { return github.PullRequestFile{Path: p, Status: "modified"} }
	t.Run("out of scope", func(t *testing.T) {
		f := &fidelityFiles{base: fidelitySnapshot()}
		f.base["other/BUILD"] = "tlc_test(name = \"x\")\n"
		_, got := observeFiles(t, f, modified("src/other.go"), modified("other/BUILD"), modified("README.md"))
		if got != nil {
			t.Fatalf("a head with no model file was observed: %+v", got)
		}
		// Only the lock is read to decide the scope.
		if !reflect.DeepEqual(f.reads, []string{"base:specs/tla-manifest.lock.json"}) {
			t.Fatalf("reads = %q", f.reads)
		}
	})
	t.Run("anchored file", func(t *testing.T) {
		f := &fidelityFiles{base: fidelitySnapshot()}
		_, got := observeFiles(t, f, modified("src/engine.go"), modified("src/other.go"))
		want := []FidelityRef{{Kind: DeltaAnchoredFileTouched, File: "src/engine.go"}}
		if got == nil || got.Status != FidelityDeltas || !reflect.DeepEqual(got.Deltas, want) || got.weakening() {
			t.Fatalf("observation = %+v", got)
		}
		if got.full[0].Spec != "specs/model.tla" || !reflect.DeepEqual(got.full[0].Anchors, []string{"Claim", "Release"}) {
			t.Fatalf("delta = %+v", got.full[0])
		}
		// The anchored file's bytes are not read.
		if !reflect.DeepEqual(f.reads, []string{"base:specs/tla-manifest.lock.json"}) {
			t.Fatalf("reads = %q", f.reads)
		}
	})
	t.Run("lock added at head", func(t *testing.T) {
		f := &fidelityFiles{base: fidelitySnapshot()}
		f.head = maps.Clone(f.base)
		delete(f.base, "specs/tla-manifest.lock.json")
		_, got := observeFiles(t, f, github.PullRequestFile{Path: "specs/tla-manifest.lock.json", Status: "added"}, modified("src/engine.go"))
		if got == nil || len(got.Deltas) != 1 || got.Deltas[0].Kind != DeltaAnchoredFileTouched {
			t.Fatalf("observation = %+v", got)
		}
	})
	t.Run("BUILD beside a module", func(t *testing.T) {
		f := &fidelityFiles{base: fidelitySnapshot()}
		f.head = maps.Clone(f.base)
		f.head["specs/BUILD"] = strings.Replace(fidelityBUILD, "        expect = \"fail\",\n", "", 1)
		_, got := observeFiles(t, f, modified("specs/BUILD"))
		if got == nil || len(got.Deltas) != 2 || got.Deltas[0].Kind != DeltaExpectFailDropped || !got.weakening() {
			t.Fatalf("observation = %+v", got)
		}
	})
	t.Run("module with its sibling configs", func(t *testing.T) {
		f := &fidelityFiles{base: fidelitySnapshot()}
		f.head = maps.Clone(f.base)
		f.head["specs/model.tla"] = strings.Replace(fidelityTLA, "Fenced(e) == epoch = e", "Fenced(e) == TRUE", 1)
		_, got := observeFiles(t, f, modified("specs/model.tla"))
		want := []FidelityRef{{Kind: DeltaInvariantChanged, File: "specs/model.tla"}}
		if got == nil || !reflect.DeepEqual(got.Deltas, want) || got.full[0].Detail != "Fenced: operator that invariant OneWriter uses, changed" {
			t.Fatalf("observation = %+v", got)
		}
	})
	t.Run("renamed module", func(t *testing.T) {
		f := &fidelityFiles{base: fidelitySnapshot()}
		f.head = maps.Clone(f.base)
		delete(f.head, "specs/model.tla")
		f.head["specs/renamed.tla"] = fidelityTLA
		_, got := observeFiles(t, f, github.PullRequestFile{Path: "specs/renamed.tla", PreviousPath: "specs/model.tla", Status: "renamed"})
		want := []FidelityRef{{Kind: DeltaSpecRemoved, File: "specs/model.tla"}}
		if got == nil || !reflect.DeepEqual(got.Deltas, want) {
			t.Fatalf("observation = %+v", got)
		}
	})
	t.Run("clean", func(t *testing.T) {
		f := &fidelityFiles{base: fidelitySnapshot()}
		f.head = maps.Clone(f.base)
		f.head[fidelityCfgPath] = fidelityCFG + "    Extra\n"
		f.head["specs/model_more.cfg"] = fidelityCFG
		_, got := observeFiles(t, f, modified(fidelityCfgPath), github.PullRequestFile{Path: "specs/model_more.cfg", Status: "added"})
		if got == nil || got.Status != FidelityClean || len(got.Deltas) != 0 {
			t.Fatalf("observation = %+v", got)
		}
	})
}

// Past a bound, and after a failed read, the observation is unavailable. It
// is never clean and never nil: an enforcing gate must fail closed on it.
func TestFidelityObservationBoundsAndFailuresAreUnavailable(t *testing.T) {
	modified := func(p string) github.PullRequestFile { return github.PullRequestFile{Path: p, Status: "modified"} }
	weakened := strings.Replace(fidelityCFG, "    OneWriter\n", "", 1)
	for name, tc := range map[string]struct {
		setup  func(*fidelityFiles) []github.PullRequestFile
		reason string
		errors float64
	}{
		"too many files": {reason: fidelityTooManyFiles, setup: func(f *fidelityFiles) []github.PullRequestFile {
			var files []github.PullRequestFile
			for i := range maxFidelityFiles/2 + 1 {
				p := fmt.Sprintf("specs/model_%d.cfg", i)
				f.base[p], f.head[p] = fidelityCFG, weakened
				files = append(files, modified(p))
			}
			return files
		}},
		"too many bytes": {reason: fidelityTooManyBytes, setup: func(f *fidelityFiles) []github.PullRequestFile {
			f.head[fidelityCfgPath] = weakened + "\\* " + strings.Repeat("x", maxFidelityBytes)
			return []github.PullRequestFile{modified(fidelityCfgPath)}
		}},
		"a file over the Contents API limit": {reason: fidelityTooManyBytes, setup: func(f *fidelityFiles) []github.PullRequestFile {
			f.fail[fidelityCfgPath] = github.ErrTooLarge
			return []github.PullRequestFile{modified(fidelityCfgPath)}
		}},
		"too many locks": {reason: fidelityTooManyLocks, setup: func(f *fidelityFiles) []github.PullRequestFile {
			for i := range maxFidelityLocks {
				f.base[fmt.Sprintf("specs%d/tla-manifest.lock.json", i)] = fidelityLockJSON
			}
			return []github.PullRequestFile{modified(fidelityCfgPath)}
		}},
		"file read fails": {reason: fidelityFetchFailed, errors: 1, setup: func(f *fidelityFiles) []github.PullRequestFile {
			f.fail[fidelityCfgPath] = errors.New("502")
			return []github.PullRequestFile{modified(fidelityCfgPath)}
		}},
		"tree read fails": {reason: fidelityFetchFailed, errors: 1, setup: func(f *fidelityFiles) []github.PullRequestFile {
			f.fail["tree"] = errors.New("502")
			return []github.PullRequestFile{modified(fidelityCfgPath)}
		}},
		"truncated tree": {reason: fidelityFetchFailed, setup: func(f *fidelityFiles) []github.PullRequestFile {
			f.truncated = true
			return []github.PullRequestFile{modified(fidelityCfgPath)}
		}},
		"head file missing": {reason: fidelityFetchFailed, setup: func(f *fidelityFiles) []github.PullRequestFile {
			return []github.PullRequestFile{{Path: "specs/tla-manifest.lock.json", Status: "modified"}}
		}},
		"the audit panics": {reason: fidelityAuditFailed, setup: func(f *fidelityFiles) []github.PullRequestFile {
			f.panics = true
			return []github.PullRequestFile{modified(fidelityCfgPath)}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fidelityFiles{base: fidelitySnapshot(), fail: map[string]error{}}
			f.head = maps.Clone(f.base)
			f.head[fidelityCfgPath] = weakened
			if name == "head file missing" {
				delete(f.head, "specs/tla-manifest.lock.json")
			}
			files := tc.setup(f)
			h, got := observeFiles(t, f, files...)
			if got == nil || got.Status != FidelityUnavailable || got.Reason != tc.reason || len(got.Deltas) != 0 {
				t.Fatalf("observation = %+v, want unavailable (%s)", got, tc.reason)
			}
			if n := testutil.ToFloat64(h.m.GitHubErrors.WithLabelValues("homelab", "fidelity")); n != tc.errors {
				t.Fatalf("GitHub errors = %v, want %v", n, tc.errors)
			}
			// An unavailable observation counts as a head an enforcing gate holds.
			e := h.engine()
			e.recordFidelity(context.Background(), &e.cfg.Bindings[0], got, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if n := testutil.ToFloat64(h.m.ObservedBlocks.WithLabelValues("homelab", "fidelity", "unavailable")); n != 1 {
				t.Fatalf("observed blocks = %v, want 1", n)
			}
			if block := fidelityComment(got.observation()); !strings.Contains(block, "observe only · unavailable") || !strings.Contains(block, "`"+tc.reason+"`") {
				t.Fatalf("comment block = %q", block)
			}
		})
	}
}

func TestFidelityStoredDeltasAreBounded(t *testing.T) {
	f := &fidelityFiles{base: fidelitySnapshot()}
	f.head = maps.Clone(f.base)
	var files []github.PullRequestFile
	for i := range maxFidelityStored + 5 {
		p := fmt.Sprintf("specs/model_%02d.cfg", i)
		f.base[p] = fidelityCFG
		delete(f.head, p)
		files = append(files, github.PullRequestFile{Path: p, Status: "removed"})
	}
	_, got := observeFiles(t, f, files...)
	if got == nil || len(got.Deltas) != maxFidelityStored || got.Omitted != 5 || len(got.full) != maxFidelityStored+5 {
		t.Fatalf("observation = %+v", got)
	}
	block := fidelityComment(got.observation())
	if !strings.Contains(block, "observe only · 25 deltas") || !strings.Contains(block, "- 5 more\n") || strings.Count(block, "`config_removed`") != maxFidelityStored {
		t.Fatalf("comment block = %q", block)
	}
	// A path is PR text: it stays inside one code span.
	hostile := fidelityComment(&FidelityObservation{Status: FidelityDeltas, Deltas: []FidelityRef{{Kind: DeltaSpecRemoved, File: "a`</details>\n@joe <b>.tla"}}})
	if strings.Count(hostile, "`") != 4 || strings.Contains(hostile, "\n@joe") {
		t.Fatalf("a hostile path left its code span: %q", hostile)
	}
}

// The observe-mode record is the first thing a full state drops, so it
// never costs a finding or marks a state incomplete.
func TestEncodeStateDropsTheFidelityRecordFirst(t *testing.T) {
	record := &FidelityObservation{Status: FidelityDeltas}
	for i := range maxFidelityStored {
		record.Deltas = append(record.Deltas, FidelityRef{Kind: DeltaInvariantChanged, File: fmt.Sprintf("specs/%s_%d.tla", strings.Repeat("m", 200), i)})
	}
	st := State{Blocking: []Finding{{ID: "x.go:correctness", Severity: SeverityHigh, Title: "Breaks"}}}
	for len(encodeState(st)) <= maxState-100 {
		st.OptionalIDs = append(st.OptionalIDs, fmt.Sprintf("x.go:optional-%d", len(st.OptionalIDs)))
	}
	if len(encodeState(st)) > maxState {
		t.Fatal("the fixture state does not fit before the record is added")
	}
	want := encodeState(st)
	st.Fidelity = record
	got := encodeState(st)
	if got != want {
		t.Fatal("a state at its bound changed when the fidelity record was added")
	}
	if loaded, _ := LoadState(got); loaded.Fidelity != nil || loaded.Incomplete || len(loaded.OptionalIDs) != len(st.OptionalIDs) {
		t.Fatalf("loaded state = %+v", loaded)
	}
	// With room, the record is kept.
	st.OptionalIDs = nil
	if loaded, _ := LoadState(encodeState(st)); !reflect.DeepEqual(loaded.Fidelity, record) {
		t.Fatalf("the record was not kept: %+v", loaded.Fidelity)
	}
}

func TestTreeMemoReadsEachTreeOnce(t *testing.T) {
	h := newHarness(t)
	h.gh.baseFiles["a.go"] = "package a"
	e := h.engine()
	memo := &treeMemo{GitHub: e.gh}
	for range 3 {
		if tree, err := memo.Tree(context.Background(), testRepo, "base-1"); err != nil || !tree.Files["a.go"] {
			t.Fatalf("tree = %+v, %v", tree, err)
		}
	}
	if n := h.gh.countCalls("GET /repos/" + testRepo + "/git/trees/"); n != 1 {
		t.Fatalf("tree reads = %d, want 1", n)
	}
	// A failed read is not kept.
	h.gh.failWith("GET /repos/"+testRepo+"/git/trees/base-2", 502)
	if _, err := memo.Tree(context.Background(), testRepo, "base-2"); err == nil {
		t.Fatal("a failed tree read gave a tree")
	}
}
