// invariant: FACT-9

package review_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

// refFiles is a repository: ref, then path, then text. It keeps what it reads.
type refFiles struct {
	files map[string]map[string]string
	fail  string // the read of this path gets HTTP 502

	mu    sync.Mutex
	reads []string
}

func (r *refFiles) GetFileContent(_ context.Context, _, _, name, ref string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads = append(r.reads, ref+":"+name)
	if name == r.fail {
		return nil, conflict.WrapHTTPStatus(http.StatusBadGateway, "github", "")
	}
	text, ok := r.files[ref][name]
	if !ok {
		return nil, conflict.WrapHTTPStatus(http.StatusNotFound, "github", "")
	}
	return []byte(text), nil
}

func TestLoadBaseRules(t *testing.T) {
	changed := func(paths ...string) (out []review.PullRequestFile) {
		for _, p := range paths {
			out = append(out, review.PullRequestFile{Path: p, Status: "modified"})
		}
		return out
	}
	root := map[string]string{"AGENTS.md": "agents", "REVIEW.md": "root"}
	chain := map[string]string{"a/REVIEW.md": "Includes: 1.md", "6.md": "too deep"}
	for i := 1; i <= 5; i++ {
		chain[fmt.Sprintf("%d.md", i)] = fmt.Sprintf("Includes: %d.md", i+1)
	}
	many := map[string]string{"a/REVIEW.md": "Includes: "}
	for i := range 11 {
		many["a/REVIEW.md"] += fmt.Sprintf("m%02d.md,", i)
		many[fmt.Sprintf("m%02d.md", i)] = "m"
	}

	var spread, spreadRules []string
	wide := map[string]string{}
	for i := range 200 {
		spread = append(spread, fmt.Sprintf("d%03d/x.go", i))
		if i%2 == 0 {
			spreadRules = append(spreadRules, fmt.Sprintf("d%03d/REVIEW.md", i))
			wide[spreadRules[len(spreadRules)-1]] = "rule"
		}
	}

	for name, tc := range map[string]struct {
		tip   map[string]string
		files []review.PullRequestFile
		want  []string // beside the files of the root
		note  string   // the text after a/REVIEW.md
	}{
		"each directory above a change": {
			tip:   map[string]string{"a/REVIEW.md": "a", "a/b/REVIEW.md": "b", "other/REVIEW.md": "other"},
			files: changed("a/b/c/x.go", "a/y.go"), want: []string{"a/REVIEW.md", "a/b/REVIEW.md"},
		},
		"many directories": {tip: wide, files: changed(spread...), want: spreadRules},
		"a root file only": {tip: map[string]string{"a/REVIEW.md": "a"}, files: changed("x.go")},
		"both ends of a rename": {
			tip:   map[string]string{"a/REVIEW.md": "a", "b/REVIEW.md": "b"},
			files: []review.PullRequestFile{{Path: "b/x.go", PreviousPath: "a/x.go", Status: "renamed"}},
			want:  []string{"a/REVIEW.md", "b/REVIEW.md"},
		},
		"a removed file": {
			tip:   map[string]string{"a/REVIEW.md": "a"},
			files: []review.PullRequestFile{{Path: "a/x.go", Status: "removed"}}, want: []string{"a/REVIEW.md"},
		},
		"includes after a title": {
			tip:   map[string]string{"a/REVIEW.md": "# A\n\nIncludes: p/one.md, p/two.md\n", "p/one.md": "1", "p/two.md": "2"},
			files: changed("a/x.go"), want: []string{"a/REVIEW.md", "p/one.md", "p/two.md"},
		},
		"no includes after other text": {
			tip:   map[string]string{"a/REVIEW.md": "Text.\nIncludes: p.md\n", "p.md": "1"},
			files: changed("a/x.go"), want: []string{"a/REVIEW.md"},
		},
		"a cycle": {
			tip:   map[string]string{"a/REVIEW.md": "Includes: b/REVIEW.md, a/REVIEW.md", "b/REVIEW.md": "Includes: a/REVIEW.md"},
			files: changed("a/x.go"), want: []string{"a/REVIEW.md", "b/REVIEW.md"},
		},
		"five levels": {tip: chain, files: changed("a/x.go"), want: []string{"1.md", "2.md", "3.md", "4.md", "5.md", "a/REVIEW.md"}},
		"ten includes": {
			tip: many, files: changed("a/x.go"), note: `"m10.md"`,
			want: []string{"a/REVIEW.md", "m00.md", "m01.md", "m02.md", "m03.md", "m04.md", "m05.md", "m06.md", "m07.md", "m08.md", "m09.md"},
		},
		"paths outside the repository": {
			tip:   map[string]string{"a/REVIEW.md": "Includes: ../up.md, /etc/passwd, a/../../up.md, a//b.md, ./c.md, gone.md"},
			files: changed("a/x.go"), want: []string{"a/REVIEW.md"},
			note: `"../up.md", "/etc/passwd", "a/../../up.md", "a//b.md", "./c.md"`,
		},
		"a backslash in a name": {
			tip:   map[string]string{"projects/grimoire/REVIEW.md": "g", `a/b\c/REVIEW.md`: "c"},
			files: changed(`projects/grimoire/foo\bar.txt`, `a/b\c/x.go`), want: []string{"projects/grimoire/REVIEW.md", `a/b\c/REVIEW.md`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			maps.Copy(tc.tip, root)
			repo := &refFiles{files: map[string]map[string]string{"main": tc.tip, "mb": {"INVARIANTS.yaml": "inv"}}}
			got, err := review.LoadBaseRules(context.Background(), repo, review.RulesRequest{Repository: "o/r", BaseRef: "main", MergeBase: "mb", Files: tc.files})
			if err != nil {
				t.Fatal(err)
			}
			rules := map[string][]byte{}
			for _, ex := range got.Excerpts {
				rules[ex.Path] = []byte(tc.tip[ex.Path])
				if ex.Path == "a/REVIEW.md" && !strings.Contains(ex.Content, tc.note) {
					t.Errorf("%s has the text %q, want %q", ex.Path, ex.Content, tc.note)
				}
			}
			want := slices.Sorted(slices.Values(append(tc.want, "AGENTS.md", "REVIEW.md")))
			if paths := slices.Sorted(maps.Keys(rules)); !slices.Equal(paths, want) || len(got.Excerpts) != len(want) {
				t.Errorf("read %v, want %v", paths, want)
			}
			if got.RulesDigest != review.ComputeDigest(rules) {
				t.Error("the digest is not of the files in the excerpts")
			}
			if reads := slices.Sorted(slices.Values(repo.reads)); len(slices.Compact(reads)) != len(repo.reads) {
				t.Errorf("a file was read two times: %v", repo.reads)
			}
		})
	}
}

// Without a path, the review would miss the rules above it.
func TestLoadBaseRulesNeedsEachChangedPath(t *testing.T) {
	for _, name := range []string{"../escape", "/a/x.go", "a/../../x.go", "a//x.go", "a/x\n.go", "a/x\x00.go", "a/x\u0085.go", ".."} {
		repo := &refFiles{files: map[string]map[string]string{"main": {"REVIEW.md": "root", "a/REVIEW.md": "a"}}}
		for _, f := range []review.PullRequestFile{{Path: name}, {Path: "a/y.go", PreviousPath: name, Status: "renamed"}} {
			_, err := review.LoadBaseRules(context.Background(), repo, review.RulesRequest{
				Repository: "o/r", BaseRef: "main", MergeBase: "mb", Files: []review.PullRequestFile{{Path: "a/x.go"}, f},
			})
			if !errors.Is(err, review.ErrChangedPath) || len(repo.reads) != 0 {
				t.Errorf("%q gives %v after %d reads, want an invalid path and no read", name, err, len(repo.reads))
			}
		}
	}
}

// The rules are from the tip of the base, and the invariant files from the merge
// base. A read of the head would let a PR choose its own rules.
func TestLoadBaseRulesReadsNoHead(t *testing.T) {
	repo := &refFiles{files: map[string]map[string]string{
		"main": {"REVIEW.md": "root", "a/REVIEW.md": "Includes: p.md", "p.md": "p"},
		"mb":   {"INVARIANTS.yaml": "root", "a/INVARIANTS.yaml": "old"},
	}}
	req := review.RulesRequest{Repository: "o/r", BaseRef: "main", MergeBase: "mb", Files: []review.PullRequestFile{
		{Path: "a/REVIEW.md", Status: "modified"}, {Path: "b/INVARIANTS.yaml", PreviousPath: "a/INVARIANTS.yaml", Status: "renamed"},
	}}
	got, err := review.LoadBaseRules(context.Background(), repo, req)
	if err != nil {
		t.Fatal(err)
	}
	for _, read := range repo.reads {
		ref, name, _ := strings.Cut(read, ":")
		if want := map[bool]string{true: "mb", false: "main"}[strings.HasSuffix(name, "INVARIANTS.yaml")]; ref != want {
			t.Errorf("%s is from %s, want %s", name, ref, want)
		}
	}
	if want := review.ComputeDigest(map[string][]byte{"INVARIANTS.yaml": []byte("root"), "a/INVARIANTS.yaml": []byte("old")}); got.InvariantDigest != want {
		t.Error("the invariant digest is not of the two files of the merge base")
	}
	for _, name := range []string{"REVIEW.md", "a/REVIEW.md", "p.md", "INVARIANTS.yaml", "a/INVARIANTS.yaml"} {
		repo.fail = name
		if _, err := review.LoadBaseRules(context.Background(), repo, req); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("an outage at %s gives %v, want an error", name, err)
		}
	}
}

func TestReviewUsesBaseRulesAndMergeBaseInvariants(t *testing.T) {
	gh, store := onePR(), newFakeArtifactsStore()
	gh.comparison.MergeBase = "fork"
	gh.files = []review.PullRequestFile{changed("INVARIANTS.yaml")}
	const old = "invariants:\n- id: A-1\n  state: live\n"
	gh.fileData = map[string][]byte{
		"main:REVIEW.md":       []byte("Rule on main"),
		"head:REVIEW.md":       []byte("Rule on the PR"),
		"fork:INVARIANTS.yaml": []byte(old),
		"base:INVARIANTS.yaml": []byte("invariants: []"),
		"head:INVARIANTS.yaml": []byte("invariants: []"),
	}
	acts, _ := reviewerOf(gh, store)
	prep, err := acts.PrepareReview(t.Context(), prepareOf(""))
	if err != nil {
		t.Fatal(err)
	}
	if prep.RulesDigest != review.ComputeDigest(map[string][]byte{"REVIEW.md": []byte("Rule on main")}) ||
		prep.InvariantBaseDigest != review.ComputeDigest(map[string][]byte{"INVARIANTS.yaml": []byte(old)}) ||
		!prep.HumanGateNeeded {
		t.Fatalf("the PR removed an invariant from the merge base: %+v", prep)
	}
	stage := stageOf("head")
	stage.InvariantBaseDigest, stage.ReviewerModel = prep.InvariantBaseDigest, prep.ReviewerModel
	staged, err := acts.StageReviewInputs(t.Context(), stage)
	prompt := string(store.stagedInputs["t/prompt.md"])
	if err != nil || staged.BasisHash != prep.BasisHash || !strings.Contains(prompt, "Rule on main") || strings.Contains(prompt, "Rule on the PR") {
		t.Fatalf("staged rules differ from the base branch: %+v, %v", staged, err)
	}
	in := publishOf("t", seedValidBundle(t, store, "t", readAll("INVARIANTS.yaml"), `{"summary":"ok","findings":[]}`))
	in.BasisHash = staged.BasisHash
	if pub, err := acts.VerifyAndPublishReview(t.Context(), in); err != nil || pub.Verdict != review.VerdictWaitingHumanGate {
		t.Fatalf("the removed invariant needs approval: %+v, %v", pub, err)
	}
}

func TestReviewNeedsTheMergeBase(t *testing.T) {
	for _, req := range []review.RulesRequest{
		{Repository: "o/r", BaseRef: "main"},
		{Repository: "o/r", MergeBase: "fork"},
	} {
		if _, err := review.LoadBaseRules(t.Context(), &refFiles{}, req); err == nil {
			t.Errorf("loaded rules without both refs: %+v", req)
		}
	}

	gh, store := onePR(), newFakeArtifactsStore()
	gh.comparison.MergeBase = "" // The base branch tip is still available.
	acts, writer := reviewerOf(gh, store)
	if _, err := acts.PrepareReview(t.Context(), prepareOf("")); err == nil {
		t.Error("prepared a review without the merge base")
	}
	if _, err := acts.StageReviewInputs(t.Context(), stageOf("head")); err == nil || len(store.stagedInputs) != 0 {
		t.Error("staged a review without the merge base")
	}
	in := publishOf("t", seedValidBundle(t, store, "t", readAll("a.go"), `{"summary":"ok","findings":[]}`))
	if _, err := acts.VerifyAndPublishReview(t.Context(), in); err == nil || len(writer.checkRuns) != 0 {
		t.Error("published a review without the merge base")
	}
}

// PrepareReview and StageReviewInputs give the reviewer the rules of the changed
// directories, and an outage of one of them stops the review.
func TestReviewReadsScopedRules(t *testing.T) {
	gh, store := onePR(), newFakeArtifactsStore()
	gh.files[0].Path = "projects/x/a.go"
	gh.fileData["projects/x/REVIEW.md"] = []byte("Includes: shared.md\nScoped rule.")
	gh.fileData["shared.md"] = []byte("Shared rule.")
	acts, _ := reviewerOf(gh, store)
	prep, err := acts.PrepareReview(context.Background(), review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7, TurnID: "t"})
	if err != nil {
		t.Fatal(err)
	}
	staged, err := acts.StageReviewInputs(context.Background(), stageOf("head"))
	if err != nil {
		t.Fatal(err)
	}
	if prep.RulesDigest != staged.RulesDigest {
		t.Error("the two activities have other rules")
	}
	for _, want := range []string{"Scoped rule.", "Shared rule."} {
		if !strings.Contains(string(store.stagedInputs["t/prompt.md"]), want) {
			t.Errorf("the prompt does not have %q", want)
		}
	}
	acts.GitHubReader = brokenGitHub{gh, "projects/x/REVIEW.md"}
	if _, err := acts.PrepareReview(context.Background(), review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7, TurnID: "t"}); err == nil {
		t.Error("no error for a scoped file that GitHub does not give")
	}
}

// The rules of a project are in the prompt of its own changes only, and the
// review before the push selects the same rules.
func TestPromptHasTheRulesOfItsProjectOnly(t *testing.T) {
	const grimoire, hikes = "Grimoire rule.", "Hikes rule."
	for changed, want := range map[string]struct{ has, hasNot string }{
		"projects/grimoire/api/x.go": {has: grimoire, hasNot: hikes},
		"projects/hikes/x.go":        {has: hikes, hasNot: grimoire},
	} {
		t.Run(changed, func(t *testing.T) {
			gh, store := onePR(), newFakeArtifactsStore()
			gh.files[0].Path = changed
			gh.fileData["projects/grimoire/REVIEW.md"] = []byte(grimoire)
			gh.fileData["projects/hikes/REVIEW.md"] = []byte(hikes)
			acts, _ := reviewerOf(gh, store)
			staged, err := acts.StageReviewInputs(context.Background(), stageOf("head"))
			if err != nil {
				t.Fatal(err)
			}
			prompt := string(store.stagedInputs["t/prompt.md"])
			if !strings.Contains(prompt, want.has) || strings.Contains(prompt, want.hasNot) {
				t.Errorf("the prompt must have %q and not %q:\n%s", want.has, want.hasNot, prompt)
			}
			before, err := review.LoadBaseRules(context.Background(), gh, review.RulesRequest{
				Repository: "o/r", BaseRef: "main", MergeBase: "base", Files: gh.files,
			})
			if err != nil {
				t.Fatal(err)
			}
			if before.RulesDigest != staged.RulesDigest {
				t.Error("the reviews before and after the push have other rules")
			}
		})
	}
}

// An edit of a scoped REVIEW.md on the base starts a new review of the changes
// below it, and of no other change.
func TestScopedRuleEditChangesTheBasisHash(t *testing.T) {
	for changed, wantNew := range map[string]bool{"projects/grimoire/api/x.go": true, "projects/hikes/x.go": false} {
		t.Run(changed, func(t *testing.T) {
			gh := onePR()
			gh.files[0].Path = changed
			acts, _ := reviewerOf(gh, newFakeArtifactsStore())
			hashWith := func(rule string) string {
				gh.fileData["projects/grimoire/REVIEW.md"] = []byte(rule)
				prep, err := acts.PrepareReview(context.Background(), review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7, TurnID: "t"})
				if err != nil {
					t.Fatal(err)
				}
				if prep.BasisHash == "" {
					t.Fatal("no basis hash")
				}
				return prep.BasisHash
			}
			if isNew := hashWith("Old rule.") != hashWith("New rule."); isNew != wantNew {
				t.Errorf("the edit gives a new basis hash: %v, want %v", isNew, wantNew)
			}
		})
	}
}

// GitHub answers with a list for a directory. An include of one is no outage.
func TestADirectoryIsNoFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"name":"x"}]`))
	}))
	defer srv.Close()
	gh := &review.HTTPGitHubClient{BaseURL: srv.URL, HTTPClient: srv.Client()}
	if _, err := gh.GetFileContent(context.Background(), "o", "r", "docs", "main"); !errors.Is(err, conflict.ErrNotFound) {
		t.Errorf("error %v, want a missing file", err)
	}
}
