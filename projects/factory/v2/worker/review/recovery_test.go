package review_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/payloadguard"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

// onePR is a GitHub with one PR of the factory. Its CI is green.
func onePR() *fakeGitHubReader {
	return &fakeGitHubReader{
		pr: review.PullRequest{
			Number: 7, State: "open", Title: "fix: a", Body: "Refs HOME-1", Author: "jomcgi-factory[bot]", AuthorApp: "jomcgi-factory[bot]",
			BaseRef: "main", BaseSHA: "base", HeadRef: "factory/home-1", HeadSHA: "head", HeadRepo: "o/r",
		},
		files:      []review.PullRequestFile{{Path: "a.go", Status: "modified", SHA: "blob-a"}},
		checks:     []review.CheckRun{{ID: 1, Name: "pr-checks", HeadSHA: "head", Status: "completed", Conclusion: review.ConclusionSuccess}},
		comparison: review.CommitComparison{MergeBase: "base"},
		treeSHA:    "tree",
		fileData:   map[string][]byte{"AGENTS.md": []byte("rules")},
	}
}

func reviewerOf(gh review.GitHubReader, store review.ArtifactsStore) (*review.ReviewApplyActivities, *recordingGitHubWriter) {
	writer := &recordingGitHubWriter{}
	return &review.ReviewApplyActivities{
		GitHubReader: gh, GitHubWriter: writer, Artifacts: store, ReviewerModel: "gpt-5.4",
		Policy: review.GatePolicy{
			HumanApprovers: []string{"jomcgi"}, TrustedCommenters: []string{"jomcgi"}, RequiredChecks: []string{"pr-checks"},
		},
	}, writer
}

func publishOf(turnID, manifest string) review.VerifyAndPublishInput {
	return review.VerifyAndPublishInput{Owner: "o", Repo: "r", PRNumber: 7, ExpectedHeadSHA: "head", TurnID: turnID, ManifestSHA256: manifest}
}

func stageOf(head string) review.StageReviewInputsInput {
	return review.StageReviewInputsInput{Owner: "o", Repo: "r", PRNumber: 7, ExpectedHeadSHA: head, TurnID: "t", ReviewerModel: "m"}
}

func readAll(files ...string) review.CoverageReport {
	return review.CoverageReport{Status: "complete", TargetFiles: files, InspectedFiles: files}
}

// A retry reads the same invalid path again, so each activity ends at once. Another
// failure of the read is an outage, and Temporal tries again.
func TestAnInvalidPathEndsTheActivity(t *testing.T) {
	ctx := context.Background()
	for name, call := range map[string]func(*review.ReviewApplyActivities) error{
		"PrepareReview": func(acts *review.ReviewApplyActivities) error {
			_, err := acts.PrepareReview(ctx, review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7, ExpectedHeadSHA: "head", TurnID: "t"})
			return err
		},
		"StageReviewInputs": func(acts *review.ReviewApplyActivities) error {
			_, err := acts.StageReviewInputs(ctx, stageOf("head"))
			return err
		},
		"VerifyAndPublishReview": func(acts *review.ReviewApplyActivities) error {
			in := publishOf("t", "digest")
			in.BasisHash = "basis"
			_, err := acts.VerifyAndPublishReview(ctx, in)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			gh, store := onePR(), newFakeArtifactsStore()
			gh.files[0].Path = "a\nb.go"
			acts, writer := reviewerOf(gh, store)
			// The SDK reads the mark only from the outermost error, as this does.
			appErr, ok := call(acts).(*temporal.ApplicationError)
			if !ok || !appErr.NonRetryable() || appErr.Type() != review.ErrorTypeChangedPath || !errors.Is(appErr, review.ErrChangedPath) {
				t.Errorf("got %v, want an error without a retry", appErr)
			}
			if len(writer.checkRuns) != 0 || len(store.stagedInputs) != 0 {
				t.Errorf("wrote %d checks and %d inputs", len(writer.checkRuns), len(store.stagedInputs))
			}

			acts, _ = reviewerOf(rulesOutage{onePR()}, newFakeArtifactsStore())
			err := call(acts)
			if err == nil || errors.As(err, &appErr) && appErr.NonRetryable() {
				t.Errorf("an outage gives %v, want an error with a retry", err)
			}
		})
	}
}

// rulesOutage is a GitHub that fails each read of the root rules.
type rulesOutage struct{ *fakeGitHubReader }

func (g rulesOutage) GetFileContent(ctx context.Context, owner, repo, name, ref string) ([]byte, error) {
	if name == "AGENTS.md" {
		return nil, conflict.WrapHTTPStatus(http.StatusServiceUnavailable, "github", "outage")
	}
	return g.fakeGitHubReader.GetFileContent(ctx, owner, repo, name, ref)
}

// PrepareReview, StageReviewInputs and VerifyAndPublishReview read the PR at
// different times. They must agree about what the model reviewed.
func TestEachActivityNamesTheSameInput(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		change func(*fakeGitHubReader) // after the model got its input
		stale  bool
	}{
		"no change":                       {func(*fakeGitHubReader) {}, false},
		"a new title":                     {func(gh *fakeGitHubReader) { gh.pr.Title = "fix: b" }, true},
		"another base with other changes": {func(gh *fakeGitHubReader) { gh.files[0].SHA = "blob-b" }, true},
		"a trusted comment": {func(gh *fakeGitHubReader) {
			gh.comments = []review.Comment{{ID: 1, Author: "jomcgi", Body: "Use a lock."}}
		}, true},
		"other rules on the base":      {func(gh *fakeGitHubReader) { gh.fileData["REVIEW.md"] = []byte("new rule") }, true},
		"other invariants on the base": {func(gh *fakeGitHubReader) { gh.fileData["INVARIANTS.yaml"] = []byte("- id: Z\n") }, true},
		"rules of another directory":   {func(gh *fakeGitHubReader) { gh.fileData["other/REVIEW.md"] = []byte("new rule") }, false},
		"the comment of CI from a person's account": {func(gh *fakeGitHubReader) {
			gh.comments = []review.Comment{{ID: 1, Author: "jomcgi", Body: "<!-- helm-manifest-diff -->\n+ replicas: 2"}}
		}, false},
		"the comment of the review": {func(gh *fakeGitHubReader) {
			gh.comments = []review.Comment{{ID: 1, Author: "jomcgi-reviewer[bot]", Body: "### No blocking findings"}}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			gh, store := onePR(), newFakeArtifactsStore()
			acts, writer := reviewerOf(gh, store)
			prep, err := acts.PrepareReview(ctx, review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7, ExpectedHeadSHA: "head", TurnID: "t", Binding: "b"})
			if err != nil {
				t.Fatal(err)
			}
			stage := review.StageReviewInputsInput{
				Owner: "o", Repo: "r", PRNumber: 7, ExpectedHeadSHA: "head", TurnID: "t",
				Binding: "b", ReviewerModel: prep.ReviewerModel, InvariantBaseDigest: prep.InvariantBaseDigest,
			}
			staged, err := acts.StageReviewInputs(ctx, stage)
			if err != nil {
				t.Fatal(err)
			}
			if prep.BasisHash == "" || staged.BasisHash != prep.BasisHash || staged.RulesDigest != prep.RulesDigest {
				t.Errorf("staged input %q with rules %q, prepared input %q with rules %q", staged.BasisHash, staged.RulesDigest, prep.BasisHash, prep.RulesDigest)
			}

			tc.change(gh)
			in := publishOf("t", seedValidBundle(t, store, "t", readAll("a.go"), `{"summary":"ok","findings":[]}`))
			in.Binding, in.ReviewerModel, in.InvariantBaseDigest = "b", prep.ReviewerModel, prep.InvariantBaseDigest
			in.BasisHash, in.RulesDigest = staged.BasisHash, staged.RulesDigest
			pub, err := acts.VerifyAndPublishReview(ctx, in)
			if err != nil || pub.Superseded != tc.stale {
				t.Errorf("published %+v, %v, want superseded = %t", pub, err, tc.stale)
			}
			if tc.stale && (len(writer.checkRuns) != 0 || len(store.candidates) != 0) {
				t.Errorf("wrote %d checks and stored %d reviews of another input", len(writer.checkRuns), len(store.candidates))
			}
			// StageReviewInputs takes the invariants from PrepareReview.
			again, err := acts.PrepareReview(ctx, review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7, ExpectedHeadSHA: "head", TurnID: "t", Binding: "b"})
			if err != nil {
				t.Fatal(err)
			}
			stage.InvariantBaseDigest = again.InvariantBaseDigest
			if staged, err = acts.StageReviewInputs(ctx, stage); err != nil || (staged.BasisHash != prep.BasisHash) != tc.stale {
				t.Errorf("staged %+v, %v, want another input = %t", staged, err, tc.stale)
			}
		})
	}
}

// brokenGitHub does not give the file at path. Without a path it does not list
// the open PRs.
type brokenGitHub struct {
	*fakeGitHubReader
	path string
}

func (b brokenGitHub) GetFileContent(ctx context.Context, owner, repo, p, ref string) ([]byte, error) {
	if p == b.path {
		return nil, conflict.WrapHTTPStatus(http.StatusBadGateway, "github", "")
	}
	return b.fakeGitHubReader.GetFileContent(ctx, owner, repo, p, ref)
}

func (b brokenGitHub) ListOpenPRsForHead(ctx context.Context, owner, repo, headSHA string) ([]int, error) {
	if b.path == "" {
		return nil, conflict.WrapHTTPStatus(http.StatusBadGateway, "github", "")
	}
	return b.fakeGitHubReader.ListOpenPRsForHead(ctx, owner, repo, headSHA)
}

// brokenStore gives no blob, and noStore answers each new review with a status.
type (
	brokenStore struct{ *fakeArtifactsStore }
	noStore     struct {
		*fakeArtifactsStore
		status int
	}
)

func (brokenStore) GetBlob(context.Context, string, string) ([]byte, error) {
	return nil, conflict.WrapHTTPStatus(http.StatusBadGateway, "factory-artifacts", "")
}

func (s noStore) SaveCandidate(context.Context, review.CandidateReview) error {
	return conflict.WrapHTTPStatus(s.status, "factory-artifacts", "")
}

// The same turn gets the same answer, so a turn that does not pass costs one
// attempt, and the run learns it. The outage of a service says nothing about
// the turn.
func TestRejectedTurnIsNoOutage(t *testing.T) {
	const model = "projects/factory/connector/specs/work_item_writer"
	type env struct {
		acts     *review.ReviewApplyActivities
		gh       *fakeGitHubReader
		store    *fakeArtifactsStore
		coverage review.CoverageReport
		report   string
		head     string // the commit in the manifest
		tree     string
		verifier http.HandlerFunc
	}
	answer := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	const rejected, outage = review.ErrorTypeTurnRejected, "outage"
	for name, tc := range map[string]struct {
		change func(*env)
		want   string
	}{
		"a good turn":                         {func(*env) {}, ""},
		"a good turn with a checkout":         {func(e *env) { e.head, e.tree = "head", "tree" }, ""},
		"the checkout is of another commit":   {func(e *env) { e.head, e.tree = "older", "tree" }, rejected},
		"the checkout has another tree":       {func(e *env) { e.head, e.tree = "head", "other" }, rejected},
		"the model did not read a file":       {func(e *env) { e.coverage = readAll() }, rejected},
		"the report is no JSON":               {func(e *env) { e.report = "All good." }, rejected},
		"a blob is gone":                      {func(e *env) { delete(e.store.blobs, "t/coverage.json") }, rejected},
		"factory-artifacts is down":           {func(e *env) { e.acts.Artifacts = brokenStore{e.store} }, outage},
		"the model run is about another head": {func(e *env) { e.report = strings.Replace(e.report, `:"head"`, `:"other"`, 1) }, rejected},
		"the model run has no file":           {func(e *env) { delete(e.gh.fileData, model+".tla") }, rejected},
		"GitHub is down":                      {func(e *env) { e.acts.GitHubReader = brokenGitHub{e.gh, model + ".tla"} }, outage},
		"GitHub does not list the open PRs":   {func(e *env) { e.acts.GitHubReader = brokenGitHub{e.gh, ""} }, outage},
		"the verifier refuses the run":        {func(e *env) { e.verifier = answer(http.StatusUnprocessableEntity, "") }, rejected},
		"the verifier fails":                  {func(e *env) { e.verifier = answer(http.StatusInternalServerError, "") }, outage},
		"the verifier is busy":                {func(e *env) { e.verifier = answer(http.StatusServiceUnavailable, "") }, outage},
		"the verifier does not answer": {func(e *env) {
			e.verifier = func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }
		}, outage},
		"the verifier did not finish the run": {func(e *env) {
			e.verifier = answer(http.StatusOK, `{"head":"head","mode":"check","config":"work_item_writer.cfg","status":"failed"}`)
		}, rejected},
		"the verifier needs too long": {func(e *env) {
			e.verifier = func(_ http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				<-r.Context().Done()
			}
		}, rejected},
	} {
		t.Run(name, func(t *testing.T) {
			gh, store := onePR(), newFakeArtifactsStore()
			gh.fileData[model+".tla"], gh.fileData[model+".cfg"] = []byte("MODULE"), []byte("INIT Init")
			acts, writer := reviewerOf(gh, store)
			e := env{
				acts: acts, gh: gh, store: store, coverage: readAll("a.go"),
				report:   `{"summary":"ok","findings":[],"model_runs":[{"head":"head","mode":"check","config":"work_item_writer.cfg"}]}`,
				verifier: answer(http.StatusOK, `{"head":"head","mode":"check","config":"work_item_writer.cfg","status":"complete"}`),
			}
			// The change of the bundle must come before its digests, and the change of
			// the store after them.
			tc.change(&e)
			digest := seedValidBundle(t, store, "t", e.coverage, e.report)
			if e.head != "" {
				digest = withCommit(t, store, "t", e.head, e.tree)
			}
			in := publishOf("t", digest)
			tc.change(&e)
			srv := httptest.NewServer(e.verifier)
			t.Cleanup(srv.Close)
			acts.ModelVerifier = &review.HTTPModelVerifier{Endpoint: srv.URL, HTTPClient: &http.Client{Timeout: 200 * time.Millisecond}}

			activity := (&testsuite.WorkflowTestSuite{}).NewTestActivityEnvironment()
			activity.RegisterActivity(acts)
			_, err := activity.ExecuteActivity(acts.VerifyAndPublishReview, in)
			got := ""
			if appErr := (*temporal.ApplicationError)(nil); errors.As(err, &appErr) {
				got = outage
				if appErr.NonRetryable() {
					got = appErr.Type()
				}
			}
			if got != tc.want || (got == "") != (len(writer.checkRuns) == 1) {
				t.Errorf("got %q, want %q, with %d checks: %v", got, tc.want, len(writer.checkRuns), err)
			}
		})
	}
}

// A run of a broken protocol or of a witness ends with a violation, and that is
// no defect of the PR.
func TestModelRunThatMustFail(t *testing.T) {
	for config, want := range map[string]string{
		"work_item_writer.cfg":               review.VerdictChangesRequested,
		"work_item_writer_bug_late_send.cfg": review.VerdictApproved,
		"work_item_writer_witness.cfg":       review.VerdictApproved,
	} {
		t.Run(config, func(t *testing.T) {
			gh, store := onePR(), newFakeArtifactsStore()
			const dir = "projects/factory/connector/specs/"
			gh.fileData[dir+"work_item_writer.tla"], gh.fileData[dir+config] = []byte("MODULE"), []byte("INIT Init")
			acts, _ := reviewerOf(gh, store)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, `{"head":"head","mode":"check","config":%q,"status":"violation","invariant":"I","trace":"e30="}`, config)
			}))
			t.Cleanup(srv.Close)
			acts.ModelVerifier = &review.HTTPModelVerifier{Endpoint: srv.URL}
			report := fmt.Sprintf(`{"summary":"ok","findings":[],"model_runs":[{"head":"head","mode":"check","config":%q}]}`, config)
			pub, err := acts.VerifyAndPublishReview(context.Background(), publishOf("t", seedValidBundle(t, store, "t", readAll("a.go"), report)))
			if err != nil || pub.Verdict != want {
				t.Errorf("got %+v, %v, want %s", pub, err, want)
			}
		})
	}
}

func TestNoReportCheck(t *testing.T) {
	store := newFakeArtifactsStore()
	acts, writer := reviewerOf(onePR(), store)
	in := publishOf("t", "")
	in.NoReport, in.NextTurnAt = `coverage status is "partial"`, time.Date(2026, 12, 23, 4, 5, 0, 0, time.UTC)
	pub, err := acts.VerifyAndPublishReview(context.Background(), in)
	if err != nil || len(writer.checkRuns) != 1 {
		t.Fatalf("got %+v, %v with checks %+v", pub, err, writer.checkRuns)
	}
	run := writer.checkRuns[0]
	if pub.Verdict != review.VerdictNoReport || run.Conclusion != review.ConclusionFailure ||
		!strings.Contains(run.Summary, in.NoReport) || !strings.Contains(run.Summary, "2026-12-23 04:05 UTC") {
		t.Errorf("got %+v with check %+v", pub, run)
	}
	if pub.CandidateSaved || len(store.candidates) > 0 {
		t.Errorf("stored a review without a report: %+v", store.candidates)
	}
}

// The INVARIANTS.yaml of the root counts like that of a project.
func TestWeakerInvariantNeedsAPerson(t *testing.T) {
	const live, gone = "invariants:\n  - id: A\n    state: live\n  - id: B\n    state: live\n", "invariants:\n  - id: A\n    state: live\n"
	ctx := context.Background()
	for _, file := range []string{"INVARIANTS.yaml", "projects/a/INVARIANTS.yaml"} {
		for name, tc := range map[string]struct {
			before, after string
			want          bool
		}{
			"a new invariant":   {gone, live, false},
			"an invariant less": {live, gone, true},
		} {
			t.Run(file+"/"+name, func(t *testing.T) {
				gh, store := onePR(), newFakeArtifactsStore()
				gh.files = []review.PullRequestFile{{Path: file, Status: "modified", SHA: "blob"}}
				gh.fileData["base:"+file], gh.fileData["head:"+file] = []byte(tc.before), []byte(tc.after)
				acts, _ := reviewerOf(gh, store)
				prep, err := acts.PrepareReview(ctx, review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7, TurnID: "t"})
				if err != nil || prep.HumanGateNeeded != tc.want {
					t.Errorf("prepared %+v, %v, want a gate = %t", prep, err, tc.want)
				}
				pub, err := acts.VerifyAndPublishReview(ctx, publishOf("t", seedValidBundle(t, store, "t", readAll(file), `{"summary":"ok","findings":[]}`)))
				if err != nil || (pub.Verdict == review.VerdictWaitingHumanGate) != tc.want {
					t.Errorf("published %+v, %v, want a gate = %t", pub, err, tc.want)
				}
			})
		}
	}
}

func TestReviewOfALargePRFitsIntoAPayload(t *testing.T) {
	ctx := context.Background()
	gh, store := onePR(), newFakeArtifactsStore()
	gh.files = nil
	var paths, findings []string
	for i := range 400 {
		paths = append(paths, fmt.Sprintf("projects/a/%s/file_%03d.go", strings.Repeat("d", 60), i))
		gh.files = append(gh.files, review.PullRequestFile{Path: paths[i], Status: "modified", SHA: "blob"})
	}
	for i := range 120 {
		findings = append(findings, fmt.Sprintf(`{"id":"%03d-%s","severity":"high","path":"a.go","line":1,"title":"t"}`, i, strings.Repeat("x", 300)))
	}
	acts, _ := reviewerOf(gh, store)
	prep, err := acts.PrepareReview(ctx, review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7, TurnID: "t"})
	if err != nil || prep.Action != review.ActionReview {
		t.Fatalf("got %+v, %v", prep, err)
	}
	if err := payloadguard.ValidateValues(nil, prep); err != nil {
		t.Errorf("PrepareReviewResult: %v", err)
	}
	in := publishOf("t", seedValidBundle(t, store, "t", readAll(paths...), `{"summary":"ok","findings":[`+strings.Join(findings, ",")+`]}`))
	in.LastReviewedHeadSHA = "older"
	pub, err := acts.VerifyAndPublishReview(ctx, in)
	if err != nil || pub.BlockingCount != len(findings) || len(pub.BlockingIDs) == 0 || len(pub.RoundBlockers) == 0 {
		t.Fatalf("got %+v, %v", pub, err)
	}
	if err := payloadguard.ValidateValues(nil, pub); err != nil {
		t.Errorf("VerifyAndPublishResult: %v", err)
	}
	in.PriorBlockingIDs, in.ClearedFindingIDs = pub.BlockingIDs, pub.BlockingIDs
	if err := payloadguard.ValidateValues(nil, in); err != nil {
		t.Errorf("VerifyAndPublishInput: %v", err)
	}
}

// GitHub removes the commit of a merge group that ended. The other groups of the
// PR get their check all the same.
func TestMergeGroupThatEndedDoesNotStopTheReview(t *testing.T) {
	gone := conflict.WrapHTTPStatus(http.StatusUnprocessableEntity, "github", "No commit found for SHA: group")
	for name, tc := range map[string]struct {
		reads, writes error
		last, earlier string
	}{
		"the last group ended before the read":      {gone, nil, "group", "other"},
		"the last group ended before the write":     {nil, gone, "group", "other"},
		"an earlier group ended before the read":    {gone, nil, "other", "group"},
		"an earlier group ended before the write":   {nil, gone, "other", "group"},
		"GitHub has the commits of both the groups": {nil, nil, "group", "other"},
	} {
		t.Run(name, func(t *testing.T) {
			store := newFakeArtifactsStore()
			acts, writer := reviewerOf(goneGroupReader{onePR(), tc.reads}, store)
			acts.GitHubWriter = goneGroupWriter{writer, tc.writes}
			in := publishOf("t", seedValidBundle(t, store, "t", readAll("a.go"), `{"summary":"ok","findings":[]}`))
			in.MergeGroupHead, in.EarlierGroups = tc.last, []string{tc.earlier}
			pub, err := acts.VerifyAndPublishReview(context.Background(), in)
			want := []string{"head", tc.last, tc.earlier}
			if tc.reads != nil || tc.writes != nil {
				want = []string{"head", "other"}
			}
			var wrote []string
			for _, run := range writer.checkRuns {
				wrote = append(wrote, run.HeadSHA)
			}
			if err != nil || pub.Verdict != review.VerdictApproved || !slices.Equal(wrote, want) {
				t.Errorf("got %+v, %v with the checks of %v, want %v", pub, err, wrote, want)
			}
			if id := pub.PublishedMergeGroupCheckRunID; (id == 7002) != slices.Contains(want, tc.last) {
				t.Errorf("the check of the last group is %d", id)
			}
		})
	}
}

type (
	goneGroupReader struct {
		*fakeGitHubReader
		err error
	}
	goneGroupWriter struct {
		*recordingGitHubWriter
		err error
	}
)

func (g goneGroupReader) ListCheckRuns(ctx context.Context, owner, repo, headSHA string) ([]review.CheckRun, error) {
	if headSHA == "group" && g.err != nil {
		return nil, g.err
	}
	return g.fakeGitHubReader.ListCheckRuns(ctx, owner, repo, headSHA)
}

func (g goneGroupWriter) CreateCheckRun(ctx context.Context, owner, repo string, req review.CheckRunWrite) (*review.CheckRun, error) {
	if req.HeadSHA == "group" && g.err != nil {
		return nil, g.err
	}
	return g.recordingGitHubWriter.CreateCheckRun(ctx, owner, repo, req)
}

// A group that ended has no check that passes. An outage says nothing about the
// check, and the queue can merge the group meanwhile.
func TestPrepareReadsTheChecksOfTheMergeGroup(t *testing.T) {
	for status, outage := range map[int]bool{http.StatusUnprocessableEntity: false, http.StatusBadGateway: true} {
		acts, _ := reviewerOf(goneGroupReader{onePR(), conflict.WrapHTTPStatus(status, "github", "")}, newFakeArtifactsStore())
		prep, err := acts.PrepareReview(context.Background(), review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7, TurnID: "t", MergeGroupHead: "group"})
		if (err != nil) != outage || prep.Passes {
			t.Errorf("HTTP %d: prepared %+v, %v, want an error = %t", status, prep, err, outage)
		}
	}
}

// GitHub reports +0/-0 without a diff for a binary file, and also for a text file
// of a large PR. So the reviewer must open each file that is not removed.
func TestFileWithoutADiffIsATarget(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[
			{"filename": "a.go", "status": "modified", "additions": 1, "deletions": 0, "patch": "+a"},
			{"filename": "charts/a.tgz", "status": "added", "additions": 0, "deletions": 0},
			{"filename": "gone.go", "status": "removed", "additions": 0, "deletions": 9, "patch": "-a"},
			{"filename": "large.yaml", "status": "modified", "additions": 0, "deletions": 0},
			{"filename": "new.go", "previous_filename": "old.go", "status": "renamed", "additions": 0, "deletions": 0},
			{"filename": "too_long_for_a_patch.json", "status": "modified", "additions": 9000, "deletions": 1}
		]`))
	}))
	defer srv.Close()
	files, err := (&review.HTTPGitHubClient{BaseURL: srv.URL}).ListPullRequestFiles(ctx, "o", "r", 7)
	if err != nil {
		t.Fatal(err)
	}
	gh, store := onePR(), newFakeArtifactsStore()
	gh.files = files
	acts, _ := reviewerOf(gh, store)
	prep, err := acts.PrepareReview(ctx, review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7, TurnID: "t"})
	want := []string{"a.go", "charts/a.tgz", "large.yaml", "new.go", "too_long_for_a_patch.json"}
	if err != nil || !slices.Equal(prep.TargetFiles, want) {
		t.Errorf("the reviewer must open %v, %v, want %v", prep.TargetFiles, err, want)
	}
	for _, unread := range append(want, "") {
		read := slices.DeleteFunc(slices.Clone(want), func(name string) bool { return name == unread })
		_, err := acts.VerifyAndPublishReview(ctx, publishOf("t", seedValidBundle(t, store, "t", readAll(read...), `{"summary":"ok","findings":[]}`)))
		if (err == nil) != (unread == "") {
			t.Errorf("the turn did not open %q, and the publish gives %v", unread, err)
		}
	}
	text := review.BuildReviewPrompt(review.PromptInput{Repository: "o/r", ChangedFiles: files})
	for _, line := range []string{
		"- a.go (modified, +1/-0)", "- charts/a.tgz (added, +0/-0, no diff)", "- large.yaml (modified, +0/-0, no diff)",
		"- new.go (renamed from old.go, +0/-0, no diff)", "- too_long_for_a_patch.json (modified, +9000/-1, no diff)",
		"This includes each file marked `no diff`, such as a binary file, a renamed file or a file with too many changes. Its line counts can be wrong. For a binary file that `Read` cannot show, one call is enough.",
		"Report each other part of the change that you did not read as `unreviewed` at high, and name the paths.",
	} {
		if !strings.Contains(text, line+"\n") {
			t.Errorf("the text for the model has no line %q", line)
		}
	}
}

// Only a text with one complete report is a review. The check and the next turn
// name the reason.
func TestReportMustBeComplete(t *testing.T) {
	const report = `{"summary":"ok","findings":[{"id":"a","severity":"high","title":"t"}]}`
	fenced := func(blocks ...string) string {
		return "Text.\n```json\n" + strings.Join(blocks, "\n```\nText.\n```json\n") + "\n```\n"
	}
	for name, tc := range map[string]struct {
		text string
		want string // a part of the error
	}{
		"the report":                       {report, ""},
		"a report in a fence":              {fenced(report), ""},
		"a report in a plain fence":        {strings.ReplaceAll(fenced(report), "```json", "```"), ""},
		"a quoted file and a report":       {fenced(`{"replicas": 2}`, report), ""},
		"a report without a finding":       {`{"summary":"ok","findings":[]}`, ""},
		"a report that quotes a fence":     {fenced(strings.Replace(report, `"t"`, "\"Use ```{}``` here\"", 1)), ""},
		"no text":                          {"", "0 reports"},
		"no JSON":                          {"All good.", "0 reports"},
		"an empty object":                  {`{}`, "0 reports"},
		"no findings list":                 {`{"summary":"ok"}`, "0 reports"},
		"null as the findings list":        {`{"summary":"ok","findings":null}`, "0 reports"},
		"no summary":                       {`{"summary":" ","findings":[]}`, "no summary"},
		"two reports":                      {fenced(report, `{"summary":"ok","findings":[]}`), "2 reports"},
		"two reports in plain fences":      {strings.ReplaceAll(fenced(report, report), "```json", "```"), "2 reports"},
		"a report and a block that breaks": {fenced(report, `{"summary":`), "decode"},
		"text after a report":              {report + " One more thing.", "decode"},
		"two reports in one fence":         {fenced(`{"summary":"ok","findings":[]}` + "\n" + report), "does not end"},
		"a correction in the fence":        {fenced(`{"summary":"ok","findings":[]}` + "\nOn reflection, a.go is wrong."), "does not end"},
		"a fence without an end":           {"```json\n" + report, "does not end"},
		"two reports in JSON fences":       {fenced(`{"summary":"ok","findings":[]}`) + strings.Replace(fenced(report), "json", "JSON5", 1), "2 reports"},
		"a finding without an ID":          {`{"summary":"ok","findings":[{"severity":"high"}]}`, "missing id"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := review.ParseReviewReport(tc.text)
			if tc.want == "" && (err != nil || got.Summary != "ok") || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("got %+v, %v, want an error with %q", got, err, tc.want)
			}
		})
	}
	err := review.ValidateCoverage(review.CoverageReport{Status: "partial", SkippedFiles: []string{"a.tgz"}}, nil)
	if err == nil || !strings.Contains(err.Error(), "a.tgz") {
		t.Errorf("got %v, want the name of the file", err)
	}
}

// failsRead answers one kind of read with a status.
type failsRead struct {
	*fakeGitHubReader
	read   string
	status int
}

func (f failsRead) ListPullRequestCommits(ctx context.Context, owner, repo string, number int, headSHA string) ([]review.Commit, error) {
	if f.read == "commits" {
		return nil, conflict.WrapHTTPStatus(f.status, "github", "")
	}
	return f.fakeGitHubReader.ListPullRequestCommits(ctx, owner, repo, number, headSHA)
}

func (f failsRead) ListHeadRefActivity(ctx context.Context, owner, repo, headRef string) ([]review.RefActivity, error) {
	if f.read == "activity" {
		return nil, conflict.WrapHTTPStatus(f.status, "github", "")
	}
	return f.fakeGitHubReader.ListHeadRefActivity(ctx, owner, repo, headRef)
}

func (f failsRead) GetFileContent(ctx context.Context, owner, repo, path, ref string) ([]byte, error) {
	if f.read == path {
		return nil, conflict.WrapHTTPStatus(f.status, "github", "")
	}
	return f.fakeGitHubReader.GetFileContent(ctx, owner, repo, path, ref)
}

// An outage of GitHub is no missing evidence: without the authorship the check of
// a queued PR would fail at once.
func TestAuthorshipDuringAnOutage(t *testing.T) {
	const approved, reviewed, outage = review.ActionAuthorApproved, review.ActionReview, ""
	for name, tc := range map[string]struct {
		read   string
		status int
		want   string
	}{
		"GitHub answers":                    {"", 0, approved},
		"the commits have an outage":        {"commits", 502, outage},
		"the pushes have an outage":         {"activity", 502, outage},
		"the Renovate config has an outage": {"renovate.json", 502, outage},
		"no Renovate config":                {"renovate.json", 404, approved},
		"GitHub refuses the commits":        {"commits", 422, reviewed},
		"GitHub does not have the pushes":   {"activity", 404, reviewed},
	} {
		t.Run(name, func(t *testing.T) {
			gh := onePR()
			gh.pr.Author, gh.pr.AuthorApp = "jomcgi", ""
			gh.refActivity = []review.RefActivity{{Ref: "refs/heads/factory/home-1", Type: "branch_creation", ActorLogin: "jomcgi", After: "head"}}
			acts, _ := reviewerOf(failsRead{gh, tc.read, tc.status}, newFakeArtifactsStore())
			acts.Policy.AuthorApprovedEnabled = true
			prep, err := acts.PrepareReview(context.Background(), review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7, TurnID: "t"})
			if (err != nil) != (tc.want == outage) || prep.Action != tc.want {
				t.Errorf("got %q, %v, want %q", prep.Action, err, tc.want)
			}
		})
	}
}

// A new review can take hours, and the merge queue does not wait for it. So a
// check that passes fails first, when the PR needs a person now.
func TestHoldBeforeTheReview(t *testing.T) {
	const pass, fail, none = review.ConclusionSuccess, review.ConclusionFailure, ""
	ctx := context.Background()
	for name, tc := range map[string]struct {
		pr, group, earlier string // the checks of the review
		label              string
		approved           bool
		runs               bool   // each commit has a newer check that runs
		shadow             string // who sets shadow mode: the "worker" or the "run"
		passes             bool
		fails              bool // the check of each commit fails
	}{
		"no check yet":                      {label: "hold", fails: true},
		"a hold on a PR that passes":        {pr: pass, label: "hold", passes: true, fails: true},
		"a hold on a PR in the merge queue": {pr: pass, group: pass, label: "hold", passes: true, fails: true},
		"a newer check runs":                {pr: pass, group: pass, label: "hold", runs: true, passes: true, fails: true},
		"only the merge group passes":       {pr: fail, group: pass, label: "hold", passes: true, fails: true},
		"only an earlier group passes":      {pr: fail, group: fail, earlier: pass, label: "hold", passes: true, fails: true},
		"a hold on a PR that fails":         {pr: fail, group: fail, earlier: fail, label: "hold", fails: true},
		"no hold":                           {pr: pass, group: pass, passes: true},
		"another label":                     {pr: pass, group: pass, label: "docs", passes: true},
		"a person approved the head":        {pr: pass, group: pass, label: "hold", approved: true, passes: true},
		"shadow mode of the worker":         {pr: pass, group: pass, label: "hold", shadow: "worker"},
		"shadow mode of the run":            {pr: pass, group: pass, label: "hold", shadow: "run"},
	} {
		t.Run(name, func(t *testing.T) {
			gh, store := onePR(), newFakeArtifactsStore()
			gh.pr.Labels = []string{tc.label}
			gh.checksBySHA = map[string][]review.CheckRun{}
			for sha, conclusion := range map[string]string{"head": tc.pr, "group": tc.group, "earlier": tc.earlier} {
				if conclusion != none {
					gh.checksBySHA[sha] = []review.CheckRun{
						{ID: 1, Name: review.DefaultCheckName, HeadSHA: sha, Status: "completed", Conclusion: fail},
						{ID: 2, Name: review.DefaultCheckName, HeadSHA: sha, Status: "completed", Conclusion: conclusion},
					}
				}
				if tc.runs {
					gh.checksBySHA[sha] = append(gh.checksBySHA[sha], review.CheckRun{ID: 3, Name: review.DefaultCheckName, HeadSHA: sha, Status: "in_progress"})
				}
			}
			if tc.approved {
				gh.reviews = []review.PullRequestReview{{Author: "jomcgi", State: "APPROVED", CommitSHA: "head"}}
			}
			acts, writer := reviewerOf(gh, store)
			acts.Policy.HumanGateLabels, acts.DefaultShadowMode = []string{"hold"}, tc.shadow == "worker"
			prep, err := acts.PrepareReview(ctx, review.PrepareReviewInput{
				Owner: "o", Repo: "r", PRNumber: 7, TurnID: "t", MergeGroupHead: "group", EarlierGroups: []string{"earlier"},
				ShadowMode: tc.shadow == "run",
			})
			if err != nil || prep.Action != review.ActionReview || prep.Passes != tc.passes {
				t.Errorf("prepared %+v, %v, want a check that passes = %t", prep, err, tc.passes)
			}

			in := publishOf("", "")
			in.GateOnly, in.MergeGroupHead, in.EarlierGroups = true, "group", []string{"earlier"}
			in.ShadowMode = tc.shadow == "run"
			pub, err := acts.VerifyAndPublishReview(ctx, in)
			want, writes := "", []string(nil)
			if tc.fails {
				want, writes = review.VerdictWaitingHumanGate, []string{"head", "group", "earlier"}
			}
			var wrote []string
			for _, run := range writer.checkRuns {
				wrote = append(wrote, run.HeadSHA)
				if run.Conclusion != fail {
					t.Errorf("the check of %s is %s", run.HeadSHA, run.Conclusion)
				}
				if run.HeadSHA == "head" && !strings.Contains(run.Summary, "A new review of this head is not complete yet.") {
					t.Errorf("the check says %q", run.Summary)
				}
			}
			if err != nil || pub.Verdict != want || !slices.Equal(wrote, writes) || len(store.candidates) > 0 {
				t.Errorf("published %+v, %v with the checks of %v, want %q and %v", pub, err, wrote, want, writes)
			}
		})
	}
}

// The store of the reviews only saves turns. A review that it does not take gets
// its check, and one that expired during a round starts a new round.
func TestReviewThatIsNotStored(t *testing.T) {
	ctx := context.Background()
	for status, stored := range map[int]bool{
		http.StatusOK: true, http.StatusConflict: false, http.StatusRequestEntityTooLarge: false,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			store := newFakeArtifactsStore()
			acts, writer := reviewerOf(onePR(), noStore{store, status})
			prep, err := acts.PrepareReview(ctx, review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7, TurnID: "t"})
			if err != nil {
				t.Fatal(err)
			}
			in := publishOf("t", seedValidBundle(t, store, "t", readAll("a.go"), `{"summary":"ok","findings":[]}`))
			in.BasisHash, in.RulesDigest, in.InvariantBaseDigest = prep.BasisHash, prep.RulesDigest, prep.InvariantBaseDigest
			pub, err := acts.VerifyAndPublishReview(ctx, in)
			if err != nil || pub.Verdict != review.VerdictApproved || pub.CandidateSaved != stored || len(writer.checkRuns) != 1 {
				t.Errorf("got %+v, %v with checks %+v, want stored = %t", pub, err, writer.checkRuns, stored)
			}
			in.CandidateReused = true
			if pub, err = acts.VerifyAndPublishReview(ctx, in); err != nil || !pub.Superseded {
				t.Errorf("got %+v, %v without the stored review, want a new round", pub, err)
			}
		})
	}
}

// A stored review without its report is no review: the run pays for a new turn.
func TestStoredReviewNeedsItsReport(t *testing.T) {
	report := `{"summary":"ok","findings":[{"id":"a","severity":"high","title":"t"}],"model_runs":[{"head":"head","mode":"check","config":"work_item_writer.cfg"}]}`
	blob, _ := json.Marshal(review.TurnResult{TurnID: "t", FinalText: report})
	noReport, _ := json.Marshal(review.TurnResult{TurnID: "t", FinalText: "All good."})
	for name, tc := range map[string]struct {
		status int
		blob   []byte
		digest []byte // of the blob that the review names
		found  bool
		outage bool
	}{
		"the report":                {status: http.StatusOK, blob: blob, digest: blob, found: true},
		"no report in the blob":     {status: http.StatusOK, blob: noReport, digest: noReport},
		"another blob":              {status: http.StatusOK, blob: blob, digest: noReport},
		"the blob is gone":          {status: http.StatusNotFound, digest: blob},
		"factory-artifacts is down": {status: http.StatusBadGateway, digest: blob, outage: true},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/internal/v1/turns/t/blobs/result.json" {
					w.WriteHeader(tc.status)
					_, _ = w.Write(tc.blob)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"basis_hash": "basis", "repo_key": "o/r", "turn_id": "t", "coverage_complete": true,
					"findings_blob_key": "result.json", "findings_sha256": fmt.Sprintf("%x", sha256.Sum256(tc.digest)),
				})
			}))
			defer srv.Close()
			cand, found, err := (&review.HTTPArtifactsStore{BaseURL: srv.URL}).FetchCandidate(context.Background(), "basis")
			if found != tc.found || (err != nil) != tc.outage {
				t.Fatalf("got %+v, %t, %v, want found = %t and an outage = %t", cand, found, err, tc.found, tc.outage)
			}
			if found && (len(cand.Findings) != 1 || len(cand.ModelRuns) != 1) {
				t.Errorf("got %+v, want the findings and the model runs of the report", cand)
			}
		})
	}
}

// shedFor is a broker that sheds the Claude calls of one atespace for a time.
type shedFor struct {
	atespace string
	until    time.Time
}

func (s shedFor) ClaudeShedUntil(_ context.Context, atespace string) time.Time {
	if atespace != s.atespace {
		return time.Time{}
	}
	return s.until
}

// Only a new Claude turn waits for quota (HOME-2778).
func TestQuotaRetryAt(t *testing.T) {
	const space = "factory-r-homelab-review"
	ctx, now := context.Background(), time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		cli, atespace string
		shed          time.Duration // until the broker accepts a call
		joe           bool          // the authorship pass applies
		action        string
		wait          time.Duration
	}{
		"the broker sheds the reviewer":      {cli: "claude", atespace: space, shed: 20 * time.Minute, action: review.ActionReview, wait: 20 * time.Minute},
		"the quota is gone for days":         {cli: "claude", atespace: space, shed: 72 * time.Hour, action: review.ActionReview, wait: 30 * time.Minute},
		"the time is near":                   {cli: "claude", atespace: space, shed: time.Millisecond, action: review.ActionReview, wait: time.Minute},
		"a probe is due":                     {cli: "claude", atespace: space, shed: -time.Second, action: review.ActionReview},
		"another atespace":                   {cli: "claude", atespace: "factory-r-other", shed: time.Hour, action: review.ActionReview},
		"a Codex reviewer":                   {cli: "codex", atespace: space, shed: time.Hour, action: review.ActionReview},
		"the authorship pass needs no model": {cli: "claude", atespace: space, shed: time.Hour, joe: true, action: review.ActionAuthorApproved},
	} {
		t.Run(name, func(t *testing.T) {
			gh := onePR()
			if tc.joe {
				gh.pr.Author, gh.pr.AuthorApp = "jomcgi", ""
				gh.refActivity = []review.RefActivity{{Ref: "refs/heads/factory/home-1", Type: "branch_creation", ActorLogin: "jomcgi", After: "head"}}
			}
			acts, _ := reviewerOf(gh, newFakeArtifactsStore())
			acts.Policy.AuthorApprovedEnabled = true
			acts.Now = func() time.Time { return now }
			acts.ReviewerCLI, acts.ReviewerAtespace = tc.cli, tc.atespace
			acts.ClaudeQuota = shedFor{space, now.Add(tc.shed)}
			var want time.Time
			if tc.wait > 0 {
				want = now.Add(tc.wait)
			}
			prep, err := acts.PrepareReview(ctx, review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7, TurnID: "t"})
			if err != nil || prep.Action != tc.action || !prep.QuotaRetryAt.Equal(want) {
				t.Errorf("PrepareReview: %q waits until %s, %v, want %q until %s", prep.Action, prep.QuotaRetryAt, err, tc.action, want)
			}
			if tc.joe {
				return
			}
			staged, err := acts.StageReviewInputs(ctx, review.StageReviewInputsInput{Owner: "o", Repo: "r", PRNumber: 7, TurnID: "t"})
			if err != nil || !staged.QuotaRetryAt.Equal(want) {
				t.Errorf("StageReviewInputs waits until %s, %v, want %s", staged.QuotaRetryAt, err, want)
			}
		})
	}
}
