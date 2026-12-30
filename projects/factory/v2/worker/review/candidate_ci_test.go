package review_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

const ciProfileList = "bazel/tools/ci/ci_profile_files.txt"

// ciExample and ciExampleDigest are also in bazel/tools/ci/ci_profile_digest_test.py:
// the worker and pr-checks must give one digest for one profile.
var ciExample = map[string]string{
	ciProfileList:                     "# Comment.\n\nscan.py\n" + ciProfileList + "\n.github/workflows/pr-checks.yml\n",
	".github/workflows/pr-checks.yml": "name: PR checks\n",
	"scan.py":                         "print('scan')\n",
}

const ciExampleDigest = "ee86bef7fc5d2ba93c37fc76e09d2dda4a3582c07e40f953c69a397181e97e30"

// waitingPR is a PR with a profile at its merge base, and no result of pr-checks.
func waitingPR() *fakeGitHubReader {
	gh := onePR()
	gh.checks = nil
	for name, text := range ciExample {
		gh.fileData["base:"+name] = []byte(text)
	}
	return gh
}

func ciRecord() *review.CandidateCI {
	return &review.CandidateCI{
		AttestationID: "cci-1",
		Schema:        review.CandidateCISchema,
		CandidateCIKey: review.CandidateCIKey{
			Repository: "o/r", MergeBase: "base", HeadSHA: "head", TreeSHA: "tree", ProfileDigest: ciExampleDigest,
		},
		ExpiresAt: time.Now().Add(time.Hour),
	}
}

func prepare(t *testing.T, acts *review.ReviewApplyActivities) review.PrepareReviewResult {
	t.Helper()
	res, err := acts.PrepareReview(context.Background(), review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7, ExpectedHeadSHA: "head", TurnID: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != review.ActionReview {
		t.Fatalf("Action = %q, want a review", res.Action)
	}
	return res
}

func TestCIProfileDigestIsThatOfTheScript(t *testing.T) {
	gh := waitingPR()
	got, err := review.CIProfileDigest(context.Background(), gh, "o", "r", "base")
	if err != nil || got != ciExampleDigest {
		t.Fatalf("digest = %q, %v, want %q", got, err, ciExampleDigest)
	}
	for name := range ciExample {
		changed := waitingPR()
		changed.fileData["base:"+name] = append(changed.fileData["base:"+name], "# changed\n"...)
		if got, err := review.CIProfileDigest(context.Background(), changed, "o", "r", "base"); err != nil || got == ciExampleDigest {
			t.Errorf("a change of %s gives %q, %v, want another digest", name, got, err)
		}
	}
	tooMany := ciProfileList + "\n"
	for i := range 64 {
		tooMany += fmt.Sprintf("f%d\n", i)
		gh.fileData[fmt.Sprintf("base:f%d", i)] = []byte("x")
	}
	for name, list := range map[string]string{
		"empty":      "",
		"not itself": "scan.py\n",
		"twice":      ciProfileList + "\nscan.py\nscan.py\n",
		"parent":     ciProfileList + "\n../scan.py\n",
		"absolute":   ciProfileList + "\n/scan.py\n",
		"no file":    ciProfileList + "\ngone.py\n",
		"too many":   tooMany,
	} {
		gh.fileData["base:"+ciProfileList] = []byte(list)
		if got, err := review.CIProfileDigest(context.Background(), gh, "o", "r", "base"); err == nil {
			t.Errorf("%s: digest = %q, want an error", name, got)
		}
	}
}

// REV-2: a record of the exact head starts the turn. Each other case waits.
func TestPrepareReviewStartsOnAnAttestedHead(t *testing.T) {
	prChecks := []string{"pr-checks"}
	run := func(status, conclusion string) []review.CheckRun {
		return []review.CheckRun{{ID: 1, Name: "pr-checks", HeadSHA: "head", Status: status, Conclusion: conclusion}}
	}
	for name, tc := range map[string]struct {
		change  func(*review.ReviewApplyActivities, *fakeGitHubReader, *fakeArtifactsStore)
		pending []string
		lookups int
	}{
		"a record": {lookups: 1},
		"a record while pr-checks runs": {
			change: func(_ *review.ReviewApplyActivities, gh *fakeGitHubReader, _ *fakeArtifactsStore) {
				gh.checks = run("in_progress", "")
			},
			lookups: 1,
		},
		"another required check": {
			change: func(a *review.ReviewApplyActivities, _ *fakeGitHubReader, _ *fakeArtifactsStore) {
				a.Policy.RequiredChecks = []string{"pr-checks", "scan"}
			},
			pending: []string{"scan"}, lookups: 1,
		},
		"the flag is off": {
			change: func(a *review.ReviewApplyActivities, _ *fakeGitHubReader, _ *fakeArtifactsStore) {
				a.CandidateCIEnabled = false
			},
			pending: prChecks,
		},
		"pr-checks failed": {
			change: func(_ *review.ReviewApplyActivities, gh *fakeGitHubReader, _ *fakeArtifactsStore) {
				gh.checks = run("completed", "failure")
			},
			pending: prChecks,
		},
		"no record": {
			change: func(_ *review.ReviewApplyActivities, _ *fakeGitHubReader, s *fakeArtifactsStore) {
				s.candidateCI = nil
			},
			pending: prChecks, lookups: 1,
		},
		"factory-artifacts is down": {
			change: func(_ *review.ReviewApplyActivities, _ *fakeGitHubReader, s *fakeArtifactsStore) {
				s.ciErr = errors.New("down")
			},
			pending: prChecks, lookups: 1,
		},
		"no profile at the merge base": {
			change: func(_ *review.ReviewApplyActivities, gh *fakeGitHubReader, _ *fakeArtifactsStore) {
				delete(gh.fileData, "base:"+ciProfileList)
			},
			pending: prChecks,
		},
		"an expired record": {
			change: func(_ *review.ReviewApplyActivities, _ *fakeGitHubReader, s *fakeArtifactsStore) {
				s.candidateCI.ExpiresAt = time.Now().Add(-time.Second)
			},
			pending: prChecks, lookups: 1,
		},
		"another schema": {
			change: func(_ *review.ReviewApplyActivities, _ *fakeGitHubReader, s *fakeArtifactsStore) {
				s.candidateCI.Schema = "candidate_ci_v2"
			},
			pending: prChecks, lookups: 1,
		},
		"a record of another head": {
			change: func(_ *review.ReviewApplyActivities, _ *fakeGitHubReader, s *fakeArtifactsStore) {
				s.candidateCI.HeadSHA = "other"
			},
			pending: prChecks, lookups: 1,
		},
		"a record of another tree": {
			change: func(_ *review.ReviewApplyActivities, _ *fakeGitHubReader, s *fakeArtifactsStore) {
				s.candidateCI.TreeSHA = "other"
			},
			pending: prChecks, lookups: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			gh, store := waitingPR(), newFakeArtifactsStore()
			store.candidateCI = ciRecord()
			acts, _ := reviewerOf(gh, store)
			acts.CandidateCIEnabled = true
			if tc.change != nil {
				tc.change(acts, gh, store)
			}
			res := prepare(t, acts)
			if !slices.Equal(res.PendingRequiredChecks, tc.pending) {
				t.Errorf("PendingRequiredChecks = %q, want %q", res.PendingRequiredChecks, tc.pending)
			}
			if res.RequiredChecksGreen {
				t.Error("RequiredChecksGreen = true, but GitHub has no passing pr-checks")
			}
			wantID := ""
			if !slices.Contains(tc.pending, "pr-checks") {
				wantID = "cci-1"
			}
			if res.CandidateCIAttestationID != wantID {
				t.Errorf("CandidateCIAttestationID = %q, want %q", res.CandidateCIAttestationID, wantID)
			}
			if len(store.ciKeys) != tc.lookups {
				t.Fatalf("%d lookups, want %d", len(store.ciKeys), tc.lookups)
			}
			if tc.lookups > 0 && store.ciKeys[0] != ciRecord().CandidateCIKey {
				t.Errorf("looked up %+v, want %+v", store.ciKeys[0], ciRecord().CandidateCIKey)
			}
		})
	}
}

// profileReads counts the reads of the profile list.
type profileReads struct {
	*fakeGitHubReader
	n int
}

func (p *profileReads) GetFileContent(ctx context.Context, owner, repo, name, ref string) ([]byte, error) {
	if name == ciProfileList {
		p.n++
	}
	return p.fakeGitHubReader.GetFileContent(ctx, owner, repo, name, ref)
}

func TestTheProfileOfAMergeBaseIsReadOnce(t *testing.T) {
	gh, store := &profileReads{fakeGitHubReader: waitingPR()}, newFakeArtifactsStore()
	acts, _ := reviewerOf(gh, store)
	acts.CandidateCIEnabled = true
	for range 3 {
		prepare(t, acts)
	}
	if gh.n != 1 || len(store.ciKeys) != 3 {
		t.Fatalf("%d reads of the profile for %d lookups, want 1 for 3", gh.n, len(store.ciKeys))
	}
}

// A record starts a turn, and it never makes the review check green: only the
// required checks of GitHub do.
func TestAttestedHeadStillNeedsTheRequiredChecks(t *testing.T) {
	gh, store := waitingPR(), newFakeArtifactsStore()
	store.candidateCI = ciRecord()
	acts, writer := reviewerOf(gh, store)
	acts.CandidateCIEnabled = true
	if res := prepare(t, acts); len(res.PendingRequiredChecks) != 0 {
		t.Fatalf("PendingRequiredChecks = %q, want none", res.PendingRequiredChecks)
	}
	manifest := seedValidBundle(t, store, "t", readAll("a.go"), `{"summary":"ok","findings":[]}`)

	res, err := acts.VerifyAndPublishReview(context.Background(), publishOf("t", manifest))
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict != review.VerdictWaitingCI {
		t.Fatalf("Verdict = %q before pr-checks, want %q", res.Verdict, review.VerdictWaitingCI)
	}
	for _, c := range writer.checkRuns {
		if c.Conclusion == review.ConclusionSuccess {
			t.Fatalf("a passing review check before pr-checks: %+v", c)
		}
	}

	gh.checks = onePR().checks
	if res, err = acts.VerifyAndPublishReview(context.Background(), publishOf("t", manifest)); err != nil || res.Verdict != review.VerdictApproved {
		t.Fatalf("Verdict = %q, %v after pr-checks, want %q", res.Verdict, err, review.VerdictApproved)
	}
}

func TestFetchCandidateCI(t *testing.T) {
	key := ciRecord().CandidateCIKey
	for name, tc := range map[string]struct {
		status int
		body   string
		found  bool
		fails  bool
	}{
		"a record":  {status: http.StatusOK, body: `{"attestation_id":"cci-1","schema":"candidate_ci_v1","head_sha":"head","runner_image_digest":"sha256:0","expires_at":"2026-12-30T12:00:00Z"}`, found: true},
		"no record": {status: http.StatusNotFound, body: `{"error":"attestation_not_found"}`},
		"refused":   {status: http.StatusForbidden, body: `{"error":"forbidden"}`, fails: true},
		"no JSON":   {status: http.StatusOK, body: "<html>", fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			var query url.Values
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/internal/v1/ci-attestations" {
					t.Errorf("%s %s", r.Method, r.URL.Path)
				}
				query = r.URL.Query()
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			got, found, err := (&review.HTTPArtifactsStore{BaseURL: srv.URL}).FetchCandidateCI(context.Background(), key)
			if found != tc.found || (err != nil) != tc.fails {
				t.Fatalf("found=%v err=%v", found, err)
			}
			if tc.found && (got.AttestationID != "cci-1" || got.HeadSHA != "head" || got.ExpiresAt.IsZero()) {
				t.Errorf("record = %+v", got)
			}
			want := url.Values{
				"repository": {"o/r"}, "merge_base": {"base"}, "head_sha": {"head"}, "tree_sha": {"tree"}, "profile_digest": {ciExampleDigest},
			}
			if !reflect.DeepEqual(query, want) {
				t.Errorf("query = %v, want %v", query, want)
			}
		})
	}
	if _, _, err := (&review.HTTPArtifactsStore{}).FetchCandidateCI(context.Background(), key); err == nil {
		t.Error("no URL gives no error")
	}
}
