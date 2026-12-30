package review_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/temporal"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

// residentHeads reviews the heads of PR 7 with one resident reviewer. Each review
// is a wake of the turn "t".
type residentHeads struct {
	*fakeGitHubReader
	t      *testing.T
	store  *fakeArtifactsStore
	acts   *review.ReviewApplyActivities
	writer *recordingGitHubWriter
	steps  map[string]review.CommitComparison // "<head>...<head>"
	fails  error                              // of a compare of two heads
	wakes  int
	// The session of the actor, and the record of its last review.
	session string
	record  *review.CoverageRef
}

func (r *residentHeads) CompareCommits(ctx context.Context, owner, repo, base, head string) (*review.CommitComparison, error) {
	if step, ok := r.steps[base+"..."+head]; ok {
		return &step, r.fails
	}
	return r.fakeGitHubReader.CompareCommits(ctx, owner, repo, base, head)
}

// newResidentHeads is a PR that changes a.go, b.go and c.go, and removes old.go.
func newResidentHeads(t *testing.T) *residentHeads {
	r := &residentHeads{fakeGitHubReader: onePR(), t: t, store: newFakeArtifactsStore(), steps: map[string]review.CommitComparison{}, session: "s1"}
	r.files = []review.PullRequestFile{changed("a.go"), changed("b.go"), changed("c.go"), {Path: "old.go", Status: "removed", SHA: "x"}}
	r.acts, r.writer = reviewerOf(r, r.store)
	r.acts.ReviewerModel, r.acts.ReviewerCLI = "claude-m", "claude"
	r.acts.FullCheckout, r.acts.BaseRepoDir = true, "/a/mirror"
	r.acts.Resident = &review.ResidentReviewer{Pool: "systrap", Template: "systrap-claude"}
	return r
}

func changed(path string) review.PullRequestFile {
	return review.PullRequestFile{Path: path, Status: "modified", SHA: "sha-" + path, Patch: "@@ -1 +1 @@\n-old\n+new"}
}

func ahead(files ...review.PullRequestFile) review.CommitComparison {
	return review.CommitComparison{Status: "ahead", MergeBase: "ignored", Files: files}
}

// push makes a new head with step as the change since the last one.
func (r *residentHeads) push(head string, step review.CommitComparison) {
	r.steps[r.pr.HeadSHA+"..."+head] = step
	r.pr.HeadSHA, r.checks[0].HeadSHA = head, head
}

func (r *residentHeads) prepares() (review.PrepareReviewResult, error) {
	return r.acts.PrepareReview(r.t.Context(), review.PrepareReviewInput{
		Owner: "o", Repo: "r", PRNumber: 7, ExpectedHeadSHA: r.pr.HeadSHA, TurnID: "t", Coverage: r.record,
	})
}

// commits writes the wake of a review that read files, and gives its manifest.
func (r *residentHeads) commits(findings []review.Finding, files ...string) (key, digest string) {
	r.wakes++
	dir := fmt.Sprintf("wakes/%04d/", r.wakes)
	manifest := review.TurnManifest{TurnID: "t", CLI: "claude", SessionID: r.session, SessionArchived: true}
	put := func(name string, v any) {
		data, ok := v.([]byte)
		if !ok {
			var err error
			if data, err = json.Marshal(v); err != nil {
				r.t.Fatal(err)
			}
		}
		r.store.blobs["t/"+dir+name] = data
		digest = fmt.Sprintf("%x", sha256.Sum256(data))
		manifest.Artifacts = append(manifest.Artifacts, review.ArtifactEntry{Name: dir + name, SHA256: digest, Size: int64(len(data))})
	}
	if findings == nil {
		findings = []review.Finding{}
	}
	report, err := json.Marshal(review.ReviewReport{Summary: "Done.", Findings: findings})
	if err != nil {
		r.t.Fatal(err)
	}
	put("session/cli_state.jsonl.gz", []byte("session after "+dir))
	put("coverage.json", readAll(files...))
	put("result.json", review.TurnResult{TurnID: "t", FinalText: string(report)})
	put("manifest.json", manifest)
	return "turns/t/" + dir + "manifest.json", digest
}

// publishes verifies the review of prep. The next head sees its comment.
func (r *residentHeads) publishes(prep review.PrepareReviewResult, findings []review.Finding, files ...string) (review.VerifyAndPublishResult, error) {
	in := publishOf("t", "")
	in.ManifestKey, in.ManifestSHA256 = r.commits(findings, files...)
	in.ExpectedHeadSHA, in.BasisHash, in.RulesDigest, in.InvariantBaseDigest = r.pr.HeadSHA, prep.BasisHash, prep.RulesDigest, prep.InvariantBaseDigest
	in.ReviewerModel, in.ReviewerCLI, in.Resident = prep.ReviewerModel, prep.ReviewerCLI, true
	if prep.Resident != nil && prep.Resident.SessionID != "" {
		in.Coverage = r.record
	}
	res, err := r.acts.VerifyAndPublishReview(r.t.Context(), in)
	if err == nil {
		r.comments = []review.Comment{{ID: 8001, Author: "jomcgi-factory-review[bot]", Body: r.writer.comments[len(r.writer.comments)-1].Body}}
	}
	return res, err
}

// covers gives the files of the record of res.
func (r *residentHeads) covers(res review.VerifyAndPublishResult) []string {
	r.t.Helper()
	if res.Coverage == nil {
		r.t.Fatal("the review has no coverage record")
	}
	var record review.CoverageRecord
	raw := r.store.blobs[res.Coverage.TurnID+"/"+res.Coverage.Name]
	if err := json.Unmarshal(raw, &record); err != nil || record.HeadSHA != r.pr.HeadSHA || record.SessionID != r.session || record.MergeBase != "base" {
		r.t.Fatalf("the record is %s, %v", raw, err)
	}
	return record.CoveredFiles
}

// firstReview reviews the first head completely.
func (r *residentHeads) firstReview(findings ...review.Finding) {
	r.t.Helper()
	prep, err := r.prepares()
	if err != nil || prep.Resident == nil || prep.Resident.SessionID != "" || prep.Resident.Pool != "systrap" || !slices.Equal(prep.TargetFiles, []string{"a.go", "b.go", "c.go"}) {
		r.t.Fatalf("prepared %+v, %v", prep, err)
	}
	res, err := r.publishes(prep, findings, "a.go", "b.go", "c.go")
	if err != nil {
		r.t.Fatal(err)
	}
	if got := r.covers(res); !slices.Equal(got, []string{"a.go", "b.go", "c.go"}) {
		r.t.Fatalf("the first review covers %q", got)
	}
	r.record = res.Coverage
}

func (r *residentHeads) rejects(err error) {
	r.t.Helper()
	var app *temporal.ApplicationError
	if !errors.As(err, &app) || app.Type() != review.ErrorTypeTurnRejected {
		r.t.Errorf("the review ended with %v, want a rejected turn", err)
	}
}

// The reviewer of H1 reads only what changed until H2. Without one of its reads, or
// in another session, the review of H2 is rejected (REV-3).
func TestALaterHeadNeedsOnlyTheChangedFiles(t *testing.T) {
	bug := func(id, path string) review.Finding {
		return review.Finding{ID: id, Severity: "high", Path: path, Line: 1, Title: "A bug", Detail: "It fails."}
	}
	removed := func(path string) review.PullRequestFile {
		return review.PullRequestFile{Path: path, Status: "removed", SHA: "x"}
	}
	for name, tc := range map[string]struct {
		open   []review.Finding
		step   review.CommitComparison
		files  []review.PullRequestFile // of the PR at H2, if they are others
		reads  []string
		covers []string
	}{
		"one file": {
			step: ahead(changed("a.go")), reads: []string{"a.go"}, covers: []string{"a.go", "b.go", "c.go"},
		},
		"a file with an open finding": {
			open: []review.Finding{bug("b.go:bug", "b.go")},
			step: ahead(changed("a.go")), reads: []string{"a.go", "b.go"}, covers: []string{"a.go", "b.go", "c.go"},
		},
		"an open finding in a file that the PR does not change": {
			open: []review.Finding{bug("caller.go:bug", "caller.go"), bug("gone.go:bug", "gone.go")},
			step: ahead(changed("a.go")), reads: []string{"a.go", "caller.go"}, covers: []string{"a.go", "b.go", "c.go", "caller.go"},
		},
		"a new file": {
			step: ahead(changed("d.go")), files: []review.PullRequestFile{changed("a.go"), changed("b.go"), changed("c.go"), changed("d.go")},
			reads: []string{"d.go"}, covers: []string{"a.go", "b.go", "c.go", "d.go"},
		},
		"a new file of the PR that the step does not have": {
			step: ahead(changed("a.go")), files: []review.PullRequestFile{changed("a.go"), changed("b.go"), changed("c.go"), changed("d.go")},
			reads: []string{"a.go", "d.go"}, covers: []string{"a.go", "b.go", "c.go", "d.go"},
		},
		"a file with a new name": {
			step:  ahead(review.PullRequestFile{Path: "b2.go", PreviousPath: "b.go", Status: "renamed", SHA: "x"}),
			files: []review.PullRequestFile{changed("a.go"), changed("b2.go"), changed("c.go")},
			reads: []string{"b2.go"}, covers: []string{"a.go", "b2.go", "c.go"},
		},
		"a file that is gone": {
			open: []review.Finding{bug("b.go:bug", "b.go")},
			step: ahead(changed("a.go"), removed("b.go")), files: []review.PullRequestFile{changed("a.go"), removed("b.go"), changed("c.go")},
			reads: []string{"a.go"}, covers: []string{"a.go", "c.go"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			start := func() (*residentHeads, review.PrepareReviewResult) {
				r := newResidentHeads(t)
				r.fileData["caller.go"] = []byte("package a")
				r.firstReview(tc.open...)
				r.push("head-2", tc.step)
				if tc.files != nil {
					r.files = tc.files
				}
				prep, err := r.prepares()
				if err != nil || prep.Action != review.ActionReview || prep.Resident == nil || prep.Resident.SessionID != "s1" || !slices.Equal(prep.TargetFiles, tc.reads) {
					t.Fatalf("prepared %+v, %v, want the reads %q", prep, err, tc.reads)
				}
				return r, prep
			}
			r, prep := start()
			res, err := r.publishes(prep, nil, tc.reads...)
			if err != nil {
				t.Fatal(err)
			}
			if got := r.covers(res); !slices.Equal(got, tc.covers) {
				t.Errorf("the review covers %q, want %q", got, tc.covers)
			}
			for i, skipped := range tc.reads {
				r, prep := start()
				reads := append(slices.Delete(slices.Clone(tc.reads), i, i+1), "other.go")
				if _, err := r.publishes(prep, nil, reads...); err == nil {
					t.Errorf("a review passes that did not read %s", skipped)
				} else {
					r.rejects(err)
				}
			}
			r, prep = start()
			r.session = "s2"
			_, err = r.publishes(prep, nil, tc.reads...)
			r.rejects(err)
		})
	}
}

// Each precondition of REV-3 that fails gives a full review: PrepareReview names
// each file, and VerifyAndPublishReview takes no less, also when it still gets the
// record.
func TestALaterHeadNeedsEachFileWithoutTheProof(t *testing.T) {
	step := ahead(changed("a.go"))
	tamper := func(r *residentHeads, name string, data []byte) { r.store.blobs["t/"+name] = data }
	for name, change := range map[string]func(r *residentHeads){
		"no record":            func(r *residentHeads) { r.record = nil },
		"the merge base moved": func(r *residentHeads) { r.comparison.MergeBase = "base-2" },
		"the rules moved":      func(r *residentHeads) { r.fileData["AGENTS.md"] = []byte("other rules") },
		"the invariants moved": func(r *residentHeads) { r.fileData["base:INVARIANTS.yaml"] = []byte("invariants: []\n") },
		"another model":        func(r *residentHeads) { r.acts.ReviewerModel = "claude-n" },
		"a force push": func(r *residentHeads) {
			r.steps["head...head-2"] = review.CommitComparison{Status: "diverged", Files: step.Files}
		},
		"a merge": func(r *residentHeads) {
			r.steps["head...head-2"] = review.CommitComparison{Status: "ahead", Merged: true, Files: step.Files}
		},
		"no file in the step":  func(r *residentHeads) { r.steps["head...head-2"] = ahead() },
		"GitHub cuts the step": func(r *residentHeads) { r.steps["head...head-2"] = ahead(slices.Repeat(step.Files, 300)...) },
		"GitHub lost the head": func(r *residentHeads) { r.fails = conflict.WrapHTTPStatus(http.StatusNotFound, "github", "") },
		"the comment is gone":  func(r *residentHeads) { r.comments = nil },
		"the record is gone":   func(r *residentHeads) { delete(r.store.blobs, "t/"+r.record.Name) },
		"the record is another": func(r *residentHeads) {
			tamper(r, r.record.Name, append(slices.Clone(r.store.blobs["t/"+r.record.Name]), ' '))
		},
		"no checkout of the PR":  func(r *residentHeads) { r.acts.FullCheckout = false },
		"a record of other head": func(r *residentHeads) { other := *r.record; other.HeadSHA = "head-0"; r.record = &other },
	} {
		t.Run(name, func(t *testing.T) {
			start := func() (*residentHeads, review.PrepareReviewResult) {
				r := newResidentHeads(t)
				r.firstReview()
				r.push("head-2", step)
				change(r)
				prep, err := r.prepares()
				if err != nil || prep.Resident == nil || prep.Resident.SessionID != "" || !slices.Equal(prep.TargetFiles, []string{"a.go", "b.go", "c.go"}) {
					t.Fatalf("prepared %+v, %v, want a full review", prep, err)
				}
				// The publish must not trust the record that it gets.
				prep.Resident.SessionID = "s1"
				return r, prep
			}
			r, prep := start()
			_, err := r.publishes(prep, nil, "a.go")
			r.rejects(err)
			r, prep = start()
			if _, err := r.publishes(prep, nil, "a.go", "b.go", "c.go"); err != nil {
				t.Errorf("a full review ended with %v", err)
			}
		})
	}
}

// A lost archive cannot resume, so the next actor starts with a full review. An
// outage of GitHub is no reason for one.
func TestALaterHeadWithoutItsSession(t *testing.T) {
	for name, archive := range map[string][]byte{"gone": nil, "other bytes": []byte("other")} {
		r := newResidentHeads(t)
		r.firstReview()
		r.push("head-2", ahead(changed("a.go")))
		key := "t/wakes/0001/session/cli_state.jsonl.gz"
		if archive == nil {
			delete(r.store.blobs, key)
		} else {
			r.store.blobs[key] = archive
		}
		if prep, err := r.prepares(); err != nil || prep.Resident.SessionID != "" || len(prep.TargetFiles) != 3 {
			t.Errorf("%s: prepared %+v, %v, want a full review", name, prep, err)
		}
	}
	r := newResidentHeads(t)
	r.firstReview()
	r.push("head-2", ahead(changed("a.go")))
	r.fails = errors.New("GitHub is down")
	if _, err := r.prepares(); err == nil {
		t.Error("an outage of GitHub gives a review")
	}
}

// The coverage of the third head is that of the first two and its own reads.
func TestCoverageGrowsOverTheHeads(t *testing.T) {
	r := newResidentHeads(t)
	r.firstReview()
	for _, next := range []struct{ head, file string }{{"head-2", "a.go"}, {"head-3", "b.go"}} {
		r.push(next.head, ahead(changed(next.file)))
		prep, err := r.prepares()
		if err != nil || !slices.Equal(prep.TargetFiles, []string{next.file}) {
			t.Fatalf("%s: prepared %+v, %v", next.head, prep, err)
		}
		res, err := r.publishes(prep, nil, next.file)
		if err != nil {
			t.Fatalf("%s: %v", next.head, err)
		}
		if got := r.covers(res); !slices.Equal(got, []string{"a.go", "b.go", "c.go"}) {
			t.Errorf("%s covers %q", next.head, got)
		}
		r.record = res.Coverage
	}
}

// The open findings are those of the last review, so an older record is no proof. A
// file that the reviewer read before it was a part of the PR needs a new read.
func TestTheRecordIsOfTheLastReview(t *testing.T) {
	r := newResidentHeads(t)
	r.firstReview()
	old := r.record
	r.push("head-2", ahead(changed("a.go")))
	prep, err := r.prepares()
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.publishes(prep, nil, "a.go", "caller.go")
	if err != nil {
		t.Fatal(err)
	}
	r.push("head-3", ahead(changed("b.go")))
	r.steps["head...head-3"] = ahead(changed("a.go"), changed("b.go"))
	r.record = old
	if prep, err = r.prepares(); err != nil || prep.Resident.SessionID != "" || len(prep.TargetFiles) != 3 {
		t.Errorf("an older record: prepared %+v, %v", prep, err)
	}
	r.record = res.Coverage
	r.files = append(r.files, changed("caller.go"))
	if prep, err = r.prepares(); err != nil || !slices.Equal(prep.TargetFiles, []string{"b.go", "caller.go"}) {
		t.Errorf("a file that was read before: prepared %+v, %v", prep, err)
	}
}

// Resident mode is for the Claude reviewer of the config only.
func TestWhoReviewsInAResidentActor(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(r *residentHeads)
		in     review.PrepareReviewInput
		want   bool
	}{
		"Claude":               {want: true},
		"the mode is off":      {change: func(r *residentHeads) { r.acts.Resident = nil }},
		"no template":          {change: func(r *residentHeads) { r.acts.Resident.Template = "" }},
		"Codex":                {change: func(r *residentHeads) { r.acts.ReviewerCLI = "codex" }},
		"a pool of the run":    {in: review.PrepareReviewInput{PoolKey: "p"}},
		"a template of an run": {in: review.PrepareReviewInput{ReviewerTemplate: "x"}},
	} {
		r := newResidentHeads(t)
		if tc.change != nil {
			tc.change(r)
		}
		tc.in.Owner, tc.in.Repo, tc.in.PRNumber, tc.in.ExpectedHeadSHA, tc.in.TurnID = "o", "r", 7, "head", "t"
		prep, err := r.acts.PrepareReview(t.Context(), tc.in)
		if err != nil || prep.Action != review.ActionReview || (prep.Resident != nil) != tc.want {
			t.Errorf("%s: prepared %+v, %v", name, prep, err)
		}
		if tc.want && !strings.Contains(prep.Resident.Topics, `"o/r#7"`) {
			t.Errorf("%s: the topics are %s", name, prep.Resident.Topics)
		}
	}
}

// A later request has its own directory with the new workspace, the files and the
// prompt. The first request of a new actor resumes the archived session.
func TestStageALaterHead(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-qb", "main")
	base := commit(t, dir, "a.go", "old")
	git(t, dir, "checkout", "-qb", "change")
	one := commit(t, dir, "b.go", "one")
	two := commit(t, dir, "a.go", "two")

	r := newResidentHeads(t)
	store := &writeOnce{fakeArtifactsStore: r.store}
	r.acts.Artifacts, r.acts.BaseRepoDir = store, dir
	r.pr.HeadSHA, r.pr.BaseSHA, r.pr.HeadRef, r.checks[0].HeadSHA = one, base, "change", one
	r.comparison.MergeBase = base
	r.files = []review.PullRequestFile{changed("a.go"), changed("b.go")}
	prep, err := r.prepares()
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.publishes(prep, []review.Finding{{ID: "b.go:bug", Severity: "high", Path: "b.go", Line: 1, Title: "A bug", Detail: "It fails."}}, "a.go", "b.go")
	if err != nil || res.Coverage == nil {
		t.Fatalf("published %+v, %v", res, err)
	}
	r.record = res.Coverage
	r.push(two, ahead(changed("a.go")))
	if prep, err = r.prepares(); err != nil || prep.Resident.SessionID != "s1" {
		t.Fatalf("prepared %+v, %v", prep, err)
	}

	stage := func(turn string, request int, coverage *review.CoverageRef) review.StageReviewInputsResult {
		t.Helper()
		clear(r.store.stagedInputs)
		in := stageOf(two)
		in.TurnID, in.Request, in.Resident, in.Coverage = turn, request, true, coverage
		in.ReviewerModel, in.ReviewerCLI, in.InvariantBaseDigest = prep.ReviewerModel, prep.ReviewerCLI, prep.InvariantBaseDigest
		out, err := r.acts.StageReviewInputs(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	out := stage("t", 2, r.record)
	want := []string{"t/requests/0002/base.bundle", "t/requests/0002/patch.bundle", "t/requests/0002/prompt.md", "t/requests/0002/target_files.json", "t/requests/0002/untracked.tar.gz"}
	if got := inputNames(store); !slices.Equal(got, want) || out.Coverage == nil {
		t.Errorf("staged %q with the coverage %+v, want %q", got, out.Coverage, want)
	}
	if last := out.StagedInputs[len(out.StagedInputs)-1].Name; last != "requests/0002/prompt.md" || out.PromptInputName != last {
		t.Errorf("the last input is %s, and it starts the turn", last)
	}
	if got := string(r.store.stagedInputs["t/requests/0002/target_files.json"]); got != `["a.go","b.go"]` {
		t.Errorf("the files are %s", got)
	}
	prompt := string(r.store.stagedInputs["t/requests/0002/prompt.md"])
	for _, text := range []string{"## Changes Since Your Last Review", "## Files To Read Again", "You reviewed `" + one + "`", "b.go:bug", "do not call `attach`"} {
		if !strings.Contains(prompt, text) {
			t.Errorf("the prompt does not have %q", text)
		}
	}

	// Without the record the same request asks for each file.
	if out = stage("t2", 2, nil); out.Coverage != nil || strings.Contains(string(r.store.stagedInputs["t2/requests/0002/prompt.md"]), "Files To Read Again") {
		t.Errorf("a full request has the coverage %+v or the prompt of a delta", out.Coverage)
	}

	stage("t3", 1, r.record)
	if got := string(r.store.stagedInputs["t3/session/cli_state.jsonl.gz"]); got != "session after wakes/0001/" {
		t.Errorf("a new actor resumes %q", got)
	}
	if r.store.stagedInputs["t3/prompt.md"] == nil || r.store.stagedInputs["t3/target_files.json"] != nil {
		t.Errorf("a new actor gets %q", inputNames(store))
	}

	// The prompt wakes the actor, so without quota there is none.
	r.acts.ClaudeQuota = shedFor{until: time.Now().Add(time.Hour)}
	if out = stage("t", 3, r.record); out.QuotaRetryAt.IsZero() || len(r.store.stagedInputs) != 0 {
		t.Errorf("without quota the request 3 gets %q, %+v", inputNames(store), out)
	}
	r.acts.ClaudeQuota = nil

	// The assignment of a new actor names the session and its files, so they must
	// still hold. The prompt of a kept actor can ask for each file instead.
	r.fileData["AGENTS.md"] = []byte("other rules")
	if out = stage("t4", 1, r.record); !out.Superseded || len(r.store.stagedInputs) != 0 {
		t.Errorf("a new actor gets %q after the rules moved, %+v", inputNames(store), out)
	}
	if out = stage("t", 3, r.record); out.Superseded || out.Coverage != nil {
		t.Errorf("a kept actor gets %+v after the rules moved", out)
	}
}
