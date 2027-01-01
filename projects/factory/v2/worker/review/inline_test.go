package review_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

// lineBroker answers as factory-review-broker does: it writes a finding once for
// each head and place.
type lineBroker struct {
	calls   int
	last    []review.LineComment
	created []string // "head path:line id"
	rejects map[string]bool
	err     error
}

func (b *lineBroker) PublishLineComments(_ context.Context, _, _ string, _ int, commitID string, comments []review.LineComment) ([]review.LineCommentResult, error) {
	b.calls++
	b.last = comments
	if b.err != nil {
		return nil, b.err
	}
	var out []review.LineCommentResult
	for _, c := range comments {
		res := review.LineCommentResult{FindingID: c.FindingID, Path: c.Path, Line: c.Line, Status: "rejected"}
		if !b.rejects[c.FindingID] {
			at := fmt.Sprintf("%s %s:%d %s", commitID, c.Path, c.Line, c.FindingID)
			res.Status, res.URL = review.LineUnchanged, "https://github.test/"+c.FindingID
			if !slices.Contains(b.created, at) {
				res.Status, b.created = review.LineCreated, append(b.created, at)
			}
		}
		out = append(out, res)
	}
	return out, nil
}

// inlineHeads is a PR whose diff has the lines 10 to 12 of a.go.
func inlineHeads(t *testing.T) *laterHeads {
	l := newLaterHeads(t)
	l.gh.files[0].Patch = "@@ -10,2 +10,3 @@ func a() {\n a\n+b\n c"
	return l
}

// visible is the comment of the review without its state.
func (l *laterHeads) visible() string {
	text, _, _ := strings.Cut(l.gh.comments[0].Body, "<!-- factory-review-v2:state ")
	return text
}

func wants(t *testing.T, text string, has, hasNot []string) {
	t.Helper()
	for _, s := range has {
		if !strings.Contains(text, s) {
			t.Errorf("%q is not in\n%s", s, text)
		}
	}
	for _, s := range hasNot {
		if strings.Contains(text, s) {
			t.Errorf("%q is in\n%s", s, text)
		}
	}
}

func TestAFindingInTheDiffGetsALineComment(t *testing.T) {
	l := inlineHeads(t)
	in := finding("a.go:race", "high", 11)
	in.Title, in.Detail = "Ask @someone", "Two writers. <!-- x -->\n\nSee @someone."
	l.reviews(found(in, finding("a.go:first", "low", 10), finding("a.go:above", "medium", 9), finding("a.go:below", "medium", 13), finding("a.go:file", "medium", 0),
		review.Finding{ID: "b.go:other", Severity: "medium", Path: "b.go", Line: 11, Title: "Other", Detail: "A detail of b.go:other"},
		review.Finding{ID: "goal", Severity: "medium", Title: "Goal", Detail: "A detail of goal"}))

	want := []review.LineComment{
		{FindingID: "a.go:race", Path: "a.go", Line: 11, Side: "RIGHT", Body: "**[high]** Ask ＠someone\n\nTwo writers. &lt;!-- x -->\n\nSee ＠someone.\n\n<sub>`a.go:race`</sub>"},
		{FindingID: "a.go:first", Path: "a.go", Line: 10, Side: "RIGHT", Body: "**[low]** A title of a.go:first\n\nA detail of a.go:first\n\n<sub>`a.go:first`</sub>"},
	}
	if !slices.Equal(l.writer.last, want) {
		t.Errorf("the line comments are\n%+v, want\n%+v", l.writer.last, want)
	}
	if l.writer.created[0] != "head a.go:11 a.go:race" {
		t.Errorf("created %q, want the reviewed head", l.writer.created)
	}
	wants(t, l.visible(), []string{
		"**Open:** 6 blocking, 1 advisory.",
		"- [high] `a.go:race` `a.go:11`: Ask ＠someone ([line comment](https://github.test/a.go:race))",
		"- [low] `a.go:first` `a.go:10`: A title of a.go:first ([line comment](https://github.test/a.go:first))",
		"A detail of a.go:above", "A detail of a.go:below", "A detail of a.go:file", "A detail of b.go:other", "A detail of goal",
	}, []string{"Two writers", "A detail of a.go:first", "**Fixed**"})
}

func TestUnconfirmedEvidenceStaysVisibleWithALineLink(t *testing.T) {
	l := inlineHeads(t)
	f := finding("a.go:race", "high", 11)
	f.Unconfirmed = "No reply\nfrom @ops."
	l.reviews(found(f))
	const note = "Unconfirmed: No reply from ＠ops."
	if len(l.writer.last) != 1 || !strings.Contains(l.writer.last[0].Body, note) {
		t.Fatalf("line comments = %+v", l.writer.last)
	}
	wants(t, l.visible(), []string{"([line comment](", note}, []string{f.Detail})
}

func TestAFindingWithoutALineCommentStaysInFull(t *testing.T) {
	for name, change := range map[string]func(*lineBroker){
		"GitHub refuses the line": func(b *lineBroker) { b.rejects = map[string]bool{"a.go:race": true} },
		"the broker fails":        func(b *lineBroker) { b.err = errors.New("HTTP 502") },
	} {
		t.Run(name, func(t *testing.T) {
			l := inlineHeads(t)
			change(&l.writer.lineBroker)
			if check, _ := l.reviews(found(finding("a.go:race", "high", 11))); passes(check) || l.writer.calls != 1 {
				t.Errorf("the check is %+v after %d calls", check, l.writer.calls)
			}
			wants(t, l.visible(), []string{"- [high] `a.go:race` `a.go:11`: A title of a.go:race\n\n  A detail of a.go:race"}, []string{"line comment"})
		})
	}

	t.Run("two findings with one ID and line", func(t *testing.T) {
		l := inlineHeads(t)
		second := finding("a.go:race", "high", 11)
		second.Detail = "The second detail"
		l.reviews(found(finding("a.go:race", "high", 11), second))
		if len(l.writer.last) != 1 {
			t.Errorf("sent %+v, want one comment for the line", l.writer.last)
		}
		wants(t, l.visible(), []string{"The second detail", "([line comment]("}, []string{"A detail of a.go:race"})
	})

	t.Run("more findings than the broker takes", func(t *testing.T) {
		l := inlineHeads(t)
		var many []review.Finding
		for i := range 30 {
			many = append(many, finding(fmt.Sprintf("a.go:race-%02d", i), "medium", 11))
		}
		l.reviews(found(many...))
		if len(l.writer.last) != 25 {
			t.Errorf("sent %d comments, want 25", len(l.writer.last))
		}
		if n := strings.Count(l.visible(), "([line comment]("); n != 25 {
			t.Errorf("the comment has %d links, want 25", n)
		}
		wants(t, l.visible(), []string{"A detail of a.go:race-25", "A detail of a.go:race-29"}, []string{"A detail of a.go:race-24", "did not fit"})
	})
}

func TestTheCommentShowsOpenAndFixedFindings(t *testing.T) {
	l := inlineHeads(t)
	l.reviews(found(finding("a.go:fixed", "high", 10), finding("a.go:stays", "high", 11), finding("a.go:silent", "high", 12), finding("a.go:mistake", "high", 12)))
	l.push("head-2")
	report := found(finding("a.go:stays", "high", 11))
	report.Previous = []review.PreviousAccount{
		{ID: "a.go:fixed", Status: "fixed"},
		{ID: "a.go:stays", Status: "open"},
		{ID: "a.go:mistake", Status: "justified", Note: "Withdrawn: the caller checks it."},
	}
	l.reviews(report)
	text := l.visible()
	wants(t, text, []string{
		"(`head-2`)", "**Open:** 2 blocking, 0 advisory. **Fixed** since `head`: 1. **Closed without a fix:** 1.",
		"- [high] `a.go:stays` `a.go:11`: A title of a.go:stays ([line comment](",
		"A detail of a.go:silent",
		"- **Fixed:** [high] `a.go:fixed` `a.go:10`: A title of a.go:fixed",
		"- **Withdrawn:** [high] `a.go:mistake`",
	}, nil)
	// The report left out a.go:silent, so its line is from the earlier head.
	if len(l.writer.last) != 1 || l.writer.last[0].FindingID != "a.go:stays" {
		t.Errorf("the line comments of the second head are %+v, want a.go:stays only", l.writer.last)
	}

	// A second publish on the head keeps the threads and the text.
	created := len(l.writer.created)
	l.reads()
	l.publishes(review.VerifyAndPublishInput{Owner: "o", Repo: "r", PRNumber: 7, CandidateReused: true})
	if l.writer.calls != 3 || len(l.writer.created) != created {
		t.Errorf("after %d calls the threads are %q, want no new one", l.writer.calls, l.writer.created)
	}
	if again := l.visible(); again != text {
		t.Errorf("the second publish changed the comment to\n%s", again)
	}
}

// movesHead shows the new head only after the final read of the publish.
type movesHead struct {
	*fakeGitHubReader
	writer *recordingGitHubWriter
	moved  string
}

func (m movesHead) GetPullRequest(ctx context.Context, owner, repo string, number int) (*review.PullRequest, error) {
	pr, err := m.fakeGitHubReader.GetPullRequest(ctx, owner, repo, number)
	if err == nil && m.writer.calls > 0 && m.moved != "" {
		pr.HeadSHA = m.moved
	}
	return pr, err
}

func TestAStaleHeadGetsNoReview(t *testing.T) {
	for name, moved := range map[string]string{"GitHub shows the new head": "head-2", "GitHub shows the old head": ""} {
		t.Run(name, func(t *testing.T) {
			gh, store := onePR(), newFakeArtifactsStore()
			gh.files[0].Patch = "@@ -1 +1,3 @@\n a\n+b\n+c"
			acts, writer := reviewerOf(gh, store)
			acts.GitHubReader = movesHead{gh, writer, moved}
			writer.err = fmt.Errorf("comment proxy POST: HTTP 409: %w", review.ErrHeadChanged)
			text, _ := json.Marshal(review.ReviewReport{Summary: "s", Findings: []review.Finding{finding("a.go:race", "high", 2)}})
			res, err := acts.VerifyAndPublishReview(context.Background(), publishOf("t", seedValidBundle(t, store, "t", readAll("a.go"), string(text))))
			if moved != "" && (err != nil || !res.Superseded || res.CurrentHeadSHA != moved) {
				t.Errorf("got %+v, %v, want the run to go to the new head", res, err)
			}
			if moved == "" && !errors.Is(err, review.ErrHeadChanged) {
				t.Errorf("got %+v, %v, want an error for a retry", res, err)
			}
			if writer.calls != 1 || len(writer.checkRuns)+len(writer.comments) > 0 {
				t.Errorf("%d calls, %d checks and %d comments", writer.calls, len(writer.checkRuns), len(writer.comments))
			}
		})
	}
}

func TestPublishLineCommentsUsesTheBroker(t *testing.T) {
	bearer := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(bearer, []byte("pod-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	comments := []review.LineComment{{FindingID: "a.go:race", Path: "a.go", Line: 11, Side: "RIGHT", Body: "text"}}
	status, answer := http.StatusOK, `{"commit_id":"head","comments":[{"finding_id":"a.go:race","path":"a.go","line":11,"side":"RIGHT","status":"created","id":5,"url":"https://github.test/5"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got any
		err := json.NewDecoder(r.Body).Decode(&got)
		raw, _ := json.Marshal(got) // sorts the fields
		const want = `{"comments":[{"body":"text","finding_id":"a.go:race","line":11,"path":"a.go","side":"RIGHT"}],"commit_id":"head","number":7,"repository":"o/r"}`
		if err != nil || r.Method != http.MethodPost || r.URL.Path != "/github/reviewer-review-comments" || r.Header.Get("Authorization") != "Bearer pod-token" || string(raw) != want {
			t.Errorf("%s %s with %s, %v", r.Method, r.URL, raw, err)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	client := &review.HTTPGitHubClient{LineCommentURL: srv.URL + "/github/reviewer-review-comments", CommentProxyBearerFile: bearer}
	publish := func() ([]review.LineCommentResult, error) {
		return client.PublishLineComments(context.Background(), "o", "r", 7, "head", comments)
	}

	got, err := publish()
	if want := (review.LineCommentResult{FindingID: "a.go:race", Path: "a.go", Line: 11, Status: review.LineCreated, URL: "https://github.test/5"}); err != nil || len(got) != 1 || got[0] != want {
		t.Errorf("got %+v, %v, want %+v", got, err, want)
	}
	status, answer = http.StatusConflict, `{"factory_error":"head_changed"}`
	if _, err := publish(); !errors.Is(err, review.ErrHeadChanged) {
		t.Errorf("HTTP 409 gives %v", err)
	}
	status, answer = http.StatusBadGateway, `{"factory_error":"github_comment_failed"}`
	if _, err := publish(); err == nil || errors.Is(err, review.ErrHeadChanged) {
		t.Errorf("HTTP 502 gives %v", err)
	}
	client.LineCommentURL = ""
	if _, err := publish(); err == nil {
		t.Error("a client without a broker gives no error")
	}
}
