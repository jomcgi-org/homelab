// invariant: HOME-72-1
package github

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

var (
	headA = strings.Repeat("a", 40)
	headB = strings.Repeat("b", 40)
)

// fakeReview fakes the review comment endpoints of PR 7. Lines over 100 are
// outside the diff.
type fakeReview struct {
	mu       sync.Mutex
	head     string
	comments []map[string]any
	writes   []string
	payloads []map[string]any
	fail     map[string]int // status by method and path
	endless  bool
	cut      bool // end the listing before its closing bracket
}

func (f *fakeReview) add(login, body, path, side, head string, line int) map[string]any {
	id := 500 + len(f.comments)
	c := map[string]any{
		"id": id, "body": body, "path": path, "side": side, "original_line": line, "original_commit_id": head,
		// GitHub clears the current line when it is outdated.
		"line": nil, "commit_id": f.head,
		"user":     map[string]string{"login": login},
		"html_url": fmt.Sprintf("https://github.com/example-org/homelab/pull/7#discussion_r%d", id),
	}
	f.comments = append(f.comments, c)
	return c
}

func (f *fakeReview) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/repos/example-org/homelab")
	call := r.Method + " " + path
	if r.Method != http.MethodGet {
		f.writes = append(f.writes, call)
	}
	if status := f.fail[call]; status != 0 {
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"message":%q}`, quoted)
		return
	}
	var in map[string]any
	if r.Method != http.MethodGet {
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.payloads = append(f.payloads, in)
	}
	switch {
	case call == "GET /pulls/7":
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "head": map[string]string{"sha": f.head}})
	case call == "GET /pulls/7/comments":
		per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		lo, hi := min((page-1)*per, len(f.comments)), min(page*per, len(f.comments))
		if hi < len(f.comments) || f.endless {
			w.Header().Set("Link", `<https://api.github.com/x?page=next>; rel="next"`)
		}
		data, _ := json.Marshal(append([]map[string]any{}, f.comments[lo:hi]...))
		if f.cut {
			data = data[:len(data)-1]
		}
		_, _ = w.Write(data)
	case call == "POST /pulls/7/comments":
		if in["line"].(float64) > 100 {
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `{"message":%q}`, quoted)
			return
		}
		c := f.add(bot, in["body"].(string), in["path"].(string), in["side"].(string), in["commit_id"].(string), int(in["line"].(float64)))
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(c)
	case strings.HasPrefix(call, "PATCH /pulls/comments/"):
		for _, c := range f.comments {
			if strings.HasSuffix(path, fmt.Sprintf("/%d", c["id"])) {
				c["body"] = in["body"]
				_ = json.NewEncoder(w).Encode(c)
				return
			}
		}
		http.NotFound(w, r)
	default:
		http.NotFound(w, r)
	}
}

func newReviewHarness(t *testing.T) (*harness, *fakeReview, *CommentProxy, *bytes.Buffer) {
	t.Helper()
	h, _, p := newCommentHarness(t)
	f := &fakeReview{head: headA, fail: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/repos/") {
			f.serve(w, r)
			return
		}
		h.gh.handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	h.minter.App.APIURL = srv.URL
	log := &bytes.Buffer{}
	p.Logger = slog.New(slog.NewJSONHandler(log, nil))
	return h, f, p, log
}

func lineComment(id string, line int) map[string]any {
	return map[string]any{"finding_id": id, "path": "a.go", "line": line, "side": "RIGHT", "body": "text of " + id}
}

func publish(t *testing.T, p *CommentProxy, repo, head string, comments ...map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"repository": repo, "number": 7, "commit_id": head, "comments": comments})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	p.PublishReviewComments(rec, httptest.NewRequest(http.MethodPost, "/github/reviewer-review-comments", bytes.NewReader(body)))
	if strings.Contains(rec.Body.String(), "ghs_") || strings.Contains(rec.Body.String(), quoted) {
		t.Fatalf("the answer has a token or GitHub's message: %s", rec.Body)
	}
	return rec
}

func published(t *testing.T, p *CommentProxy, head string, comments ...map[string]any) (results []reviewResult, statuses string) {
	t.Helper()
	rec := publish(t, p, "example-org/homelab", head, comments...)
	var out struct {
		CommitID string         `json:"commit_id"`
		Comments []reviewResult `json:"comments"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK || out.CommitID != head {
		t.Fatalf("publish = %d %s", rec.Code, rec.Body)
	}
	var all []string
	for _, r := range out.Comments {
		all = append(all, r.Status)
	}
	return out.Comments, strings.Join(all, " ")
}

func TestReviewCommentsCreateOnTheHead(t *testing.T) {
	_, f, p, _ := newReviewHarness(t)
	ranged := lineComment("two", 9)
	ranged["side"], ranged["start_line"] = "LEFT", 4
	single := lineComment("three", 12)
	single["start_line"], single["start_side"] = 12, "RIGHT"
	results, statuses := published(t, p, headA, lineComment("one", 3), ranged, single)
	if statuses != "created created created" {
		t.Fatal(statuses)
	}
	if r := results[1]; r.FindingID != "two" || r.Path != "a.go" || r.Line != 9 || r.Side != "LEFT" || r.ID != 501 || !strings.HasSuffix(r.URL, "#discussion_r501") {
		t.Fatalf("result = %+v", r)
	}
	// One write each, on the endpoint without a review event.
	if want := slices.Repeat([]string{"POST /pulls/7/comments"}, 3); !slices.Equal(f.writes, want) {
		t.Fatal(f.writes)
	}
	one, two, three := f.payloads[0], f.payloads[1], f.payloads[2]
	if one["commit_id"] != headA || one["path"] != "a.go" || one["line"] != 3.0 || one["side"] != "RIGHT" ||
		one["body"] != inlinePrefix+findingKey("one")+" -->\ntext of one" || one["event"] != nil || one["start_line"] != nil {
		t.Fatalf("payload = %v", one)
	}
	if two["start_line"] != 4.0 || two["start_side"] != "LEFT" {
		t.Fatalf("range payload = %v", two)
	}
	if three["start_line"] != nil || three["start_side"] != nil {
		t.Fatalf("a range of one line was sent: %v", three)
	}
}

func TestReviewCommentsAreIdempotentOnOneHead(t *testing.T) {
	_, f, p, _ := newReviewHarness(t)
	// Comments that do not count: another author, an earlier head, a reply.
	mark := func(id string) string { return inlinePrefix + findingKey(id) + " -->\ntext of " + id }
	f.add("someone", mark("one"), "a.go", "RIGHT", headA, 3)
	f.add(bot, mark("one"), "a.go", "RIGHT", headB, 3)
	f.add(bot, mark("one"), "a.go", "RIGHT", headA, 3)["in_reply_to_id"] = 1
	// The bot's comments are on the second page.
	for range 100 {
		f.add("someone", "talk", "a.go", "RIGHT", headA, 1)
	}
	one, two := lineComment("one", 3), lineComment("two", 5)
	first, statuses := published(t, p, headA, one, two)
	if statuses != "created created" {
		t.Fatal(statuses)
	}
	f.writes = nil
	again, statuses := published(t, p, headA, one, two)
	if statuses != "unchanged unchanged" || len(f.writes) != 0 || again[0].ID != first[0].ID || again[1].URL != first[1].URL {
		t.Fatal(statuses, f.writes, again)
	}
	// A new text edits the comment in place.
	two["body"] = "new text"
	changed, statuses := published(t, p, headA, one, two)
	if statuses != "unchanged updated" || changed[1].ID != first[1].ID || !slices.Equal(f.writes, []string{fmt.Sprintf("PATCH /pulls/comments/%d", first[1].ID)}) {
		t.Fatal(statuses, f.writes, changed)
	}
	// The same finding on another line, or on a new head, is another comment.
	if _, statuses = published(t, p, headA, lineComment("one", 4)); statuses != "created" {
		t.Fatal(statuses)
	}
	f.head = headB
	if _, statuses = published(t, p, headB, two); statuses != "created" {
		t.Fatal(statuses)
	}
}

func TestReviewCommentsRejectOnlyTheUnplaceableLine(t *testing.T) {
	_, f, p, log := newReviewHarness(t)
	in := []map[string]any{lineComment("one", 3), lineComment("outside", 101), lineComment("two", 5)}
	results, statuses := published(t, p, headA, in...)
	if statuses != "created rejected created" || results[1].FindingID != "outside" || results[1].ID != 0 || results[1].URL != "" {
		t.Fatal(statuses, results)
	}
	if strings.Contains(log.String(), quoted) {
		t.Fatalf("GitHub's message reached the log: %s", log)
	}
	if _, statuses = published(t, p, headA, in...); statuses != "unchanged rejected unchanged" || len(f.comments) != 2 {
		t.Fatal(statuses, len(f.comments))
	}
}

func TestReviewCommentsFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		set    func(*fakeReview)
		status int
		code   string
		writes int
	}{
		{"head changed", func(f *fakeReview) { f.head = headB }, http.StatusConflict, "head_changed", 0},
		{"not a PR", func(f *fakeReview) { f.fail["GET /pulls/7"] = 404 }, http.StatusUnprocessableEntity, "not_a_pull_request", 0},
		{"listing fails", func(f *fakeReview) { f.fail["GET /pulls/7/comments"] = 503 }, http.StatusBadGateway, "github_comment_failed", 0},
		{"listing is refused", func(f *fakeReview) { f.fail["GET /pulls/7/comments"] = 422 }, http.StatusBadGateway, "github_comment_failed", 0},
		{"listing is cut off", func(f *fakeReview) { f.cut = true }, http.StatusBadGateway, "github_comment_failed", 0},
		{"listing has no end", func(f *fakeReview) { f.endless = true }, http.StatusBadGateway, "github_comment_failed", 0},
		{"create is limited", func(f *fakeReview) { f.fail["POST /pulls/7/comments"] = 403 }, http.StatusBadGateway, "github_comment_failed", 1},
		{"create fails", func(f *fakeReview) { f.fail["POST /pulls/7/comments"] = 500 }, http.StatusBadGateway, "github_comment_failed", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, f, p, log := newReviewHarness(t)
			tc.set(f)
			w := publish(t, p, "example-org/homelab", headA, lineComment("one", 3), lineComment("two", 5))
			if w.Code != tc.status || !strings.Contains(w.Body.String(), `"`+tc.code+`"`) || len(f.writes) != tc.writes {
				t.Fatal(w.Code, w.Body, f.writes)
			}
			if strings.Contains(log.String(), quoted) || strings.Contains(log.String(), "ghs_") {
				t.Fatalf("log has a token or GitHub's message: %s", log)
			}
		})
	}
}

// A 422 for the installation token is a broker fault. It must not look like
// a line outside the diff.
func TestReviewCommentsDoNotRejectForARefusedToken(t *testing.T) {
	h, f, p, _ := newReviewHarness(t)
	h.minter.ConnectorMinLife = 1 << 62 // mint for each call
	mint, calls := h.gh.handler, 0
	h.gh.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls++; calls > 2 { // the PR, the listing, then the write
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		mint.ServeHTTP(w, r)
	})
	if w := publish(t, p, "example-org/homelab", headA, lineComment("one", 3)); w.Code != http.StatusBadGateway || calls != 3 || len(f.writes) != 0 {
		t.Fatal(w.Code, w.Body, calls, f.writes)
	}
}

func TestReviewCommentsRefuseBadRequests(t *testing.T) {
	with := func(k string, v any) []map[string]any {
		c := lineComment("one", 3)
		c[k] = v
		return []map[string]any{c}
	}
	var many []map[string]any
	for i := range MaxReviewComments + 1 {
		many = append(many, lineComment("one", i+1))
	}
	reversed := with("start_line", 4)
	for name, tc := range map[string]struct {
		head     string
		comments []map[string]any
	}{
		"short head":        {"aaaa", with("line", 3)},
		"no comments":       {headA, nil},
		"too many":          {headA, many},
		"duplicate":         {headA, []map[string]any{lineComment("one", 3), lineComment("one", 3)}},
		"no finding ID":     {headA, with("finding_id", " ")},
		"long finding ID":   {headA, with("finding_id", strings.Repeat("x", maxFindingID+1))},
		"no path":           {headA, with("path", "")},
		"control in path":   {headA, with("path", "a\nb")},
		"line zero":         {headA, with("line", 0)},
		"unknown side":      {headA, with("side", "BOTH")},
		"empty body":        {headA, with("body", " \n")},
		"long body":         {headA, with("body", strings.Repeat("x", MaxCommentBody))},
		"side with no line": {headA, with("start_side", "LEFT")},
		"reversed range":    {headA, reversed},
		"unknown field":     {headA, with("event", "APPROVE")},
		"over the size":     {headA, with("body", strings.Repeat("x", maxReviewRequest))},
	} {
		t.Run(name, func(t *testing.T) {
			_, f, p, _ := newReviewHarness(t)
			if w := publish(t, p, "example-org/homelab", tc.head, tc.comments...); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"bad_request"`) || len(f.writes) != 0 {
				t.Fatal(w.Code, w.Body, f.writes)
			}
		})
	}
	h, f, p, _ := newReviewHarness(t)
	if w := publish(t, p, "example-org/other", headA, lineComment("one", 3)); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"repository_not_bound"`) || len(f.writes) != 0 || len(h.gh.lastRequests()) != 0 {
		t.Fatal(w.Code, w.Body, f.writes)
	}
	for _, method := range []string{http.MethodGet, http.MethodPatch, http.MethodDelete} {
		rec := httptest.NewRecorder()
		p.PublishReviewComments(rec, httptest.NewRequest(method, "/", nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatal(method, rec.Code)
		}
	}
}

func TestConcurrentReviewPublishesPostOnce(t *testing.T) {
	_, f, p, _ := newReviewHarness(t)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if w := publish(t, p, "example-org/homelab", headA, lineComment("one", 3)); w.Code != http.StatusOK {
				t.Error(w.Code, w.Body)
			}
		})
	}
	wg.Wait()
	if len(f.comments) != 1 {
		t.Fatalf("created %d comments", len(f.comments))
	}
}
