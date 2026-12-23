// invariant: HOME-72-1
// invariant: HOME-2121-1
package github

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeComments fakes the conversation comment endpoints on
// example-org/homelab: PR 7 and issue 9 exist, comment 100 on PR 7 is the
// bot's, comment 101 on PR 7 is a person's, comment 102 on issue 9 is the
// bot's.
type fakeComments struct {
	mu       sync.Mutex
	comments map[int64]ghCommentFixture
	next     int64
	calls    []string
	tokens   []string
	endless  map[int]bool // always name a next page
	refuse   string       // a token that GitHub no longer accepts
}

type ghCommentFixture struct {
	number int
	pr     bool
	login  string
	body   string
}

const (
	bot    = "jomcgi-factory-review[bot]"
	marker = "<!-- factory-review -->"
)

func newCommentHarness(t *testing.T) (*harness, *fakeComments, *CommentProxy) {
	t.Helper()
	h := newHarness(t)
	f := &fakeComments{next: 200, endless: map[int]bool{}, comments: map[int64]ghCommentFixture{
		100: {number: 7, pr: true, login: bot, body: "<!-- factory-review -->\nold"},
		101: {number: 7, pr: true, login: "someone", body: "a person"},
		102: {number: 9, pr: false, login: bot, body: "<!-- factory-review -->\non an issue"},
	}}
	mint := h.gh.handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/repos/") {
			mint.ServeHTTP(w, r)
			return
		}
		f.serve(t, w, r)
	}))
	t.Cleanup(srv.Close)
	h.minter.App.APIURL = srv.URL
	h.minter.App.Client = srv.Client()
	h.minter.ConnectorPermissions = map[string]string{"issues": "write", "pull_requests": "write"}
	return h, f, &CommentProxy{Minter: h.minter, Author: bot}
}

func (f *fakeComments) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	f.tokens = append(f.tokens, r.Header.Get("Authorization"))
	if f.refuse != "" && r.Header.Get("Authorization") == "Bearer "+f.refuse {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/repos/example-org/homelab")
	if path == r.URL.Path {
		http.NotFound(w, r)
		return
	}
	render := func(id int64, c ghCommentFixture) map[string]any {
		kind := "issues"
		if c.pr {
			kind = "pull"
		}
		return map[string]any{
			"id": id, "body": c.body, "user": map[string]string{"login": c.login},
			"html_url": fmt.Sprintf("https://github.com/example-org/homelab/%s/%d#issuecomment-%d", kind, c.number, id),
		}
	}
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/pulls/"):
		if path != "/pulls/7" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]int{"number": 7})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/issues/comments/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(path, "/issues/comments/"), 10, 64)
		c, ok := f.comments[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(render(id, c))
	case r.Method == http.MethodPatch && strings.HasPrefix(path, "/issues/comments/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(path, "/issues/comments/"), 10, 64)
		var in struct{ Body string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		c := f.comments[id]
		c.body = in.Body
		f.comments[id] = c
		_ = json.NewEncoder(w).Encode(render(id, c))
	case r.Method == http.MethodGet && path == "/issues/2/comments":
		// A page cut off after a whole comment, before its closing bracket.
		_, _ = w.Write([]byte(`[{"id":170,"body":"x","html_url":"https://github.com/example-org/homelab/pull/2","user":{"login":"someone"}}`))
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/comments"):
		number, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path, "/issues/"), "/comments"))
		var all []map[string]any
		for id := int64(100); id < f.next; id++ {
			if c, ok := f.comments[id]; ok && c.number == number {
				all = append(all, render(id, c))
			}
		}
		per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		lo, hi := min((page-1)*per, len(all)), min(page*per, len(all))
		if hi < len(all) || f.endless[number] {
			w.Header().Set("Link", `<https://api.github.com/x?page=next>; rel="next"`)
		}
		out := all[lo:hi]
		if out == nil {
			out = []map[string]any{}
		}
		_ = json.NewEncoder(w).Encode(out)
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/comments"):
		number, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path, "/issues/"), "/comments"))
		var in struct{ Body string }
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &in)
		id := f.next
		f.next++
		f.comments[id] = ghCommentFixture{number: number, pr: true, login: bot, body: in.Body}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(render(id, f.comments[id]))
	default:
		t.Errorf("unexpected GitHub call %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	}
}

func (f *fakeComments) writes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "GET ") {
			out = append(out, c)
		}
	}
	return out
}

func doProxy(p *CommentProxy, method, target, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	p.ServeHTTP(rec, httptest.NewRequest(method, target, rd))
	return rec
}

func findComment(t *testing.T, p *CommentProxy, number int) (*ProxiedComment, bool) {
	t.Helper()
	rec := doProxy(p, http.MethodGet, "/github/reviewer-comments?repository=example-org/homelab&prefix="+url.QueryEscape(marker)+"&number="+strconv.Itoa(number), "")
	var out struct {
		Comment  *ProxiedComment `json:"comment"`
		Complete bool            `json:"complete"`
	}
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("find %d = %d %.200s", number, rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "ghs_") {
		t.Fatalf("the proxy answer carries a token: %.200s", rec.Body)
	}
	return out.Comment, out.Complete
}

func (f *fakeComments) listCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, "GET ") && strings.HasSuffix(c, "/comments") {
			n++
		}
	}
	return n
}

// GitHub can refuse a cached token before it expires, and the proxy must then
// ask for another one.
func TestCommentProxyReplacesARefusedToken(t *testing.T) {
	h, f, p := newCommentHarness(t)
	findComment(t, p, 7)
	f.mu.Lock()
	f.refuse = "ghs_fake1"
	f.mu.Unlock()
	if rec := doProxy(p, http.MethodGet, "/github/reviewer-comments?repository=example-org/homelab&prefix=m&number=7", ""); rec.Code != http.StatusBadGateway {
		t.Fatalf("find with a refused token = %d %s", rec.Code, rec.Body)
	}
	for range 2 {
		findComment(t, p, 7)
	}
	if got := len(h.gh.lastRequests()); got != 2 {
		t.Fatalf("%d tokens minted, want the first and its replacement", got)
	}
	// A late refusal of the first token leaves its replacement in place.
	h.minter.forget(Token{Token: "ghs_fake1", Repository: "example-org/homelab"})
	findComment(t, p, 7)
	if got := len(h.gh.lastRequests()); got != 2 {
		t.Fatalf("%d tokens minted after a late refusal, want 2", got)
	}
}

func TestCommentProxyFindsTheBotsOldestComment(t *testing.T) {
	h, f, p := newCommentHarness(t)
	got, complete := findComment(t, p, 7)
	if got == nil || !complete || got.ID != 100 || got.Author != bot || f.listCalls() != 1 {
		t.Fatalf("find = %+v, %v after %d pages", got, complete, f.listCalls())
	}
	// The search used the comment token, minted for that repository with
	// the comment permissions.
	req := h.gh.lastRequests()[0]
	if len(req.Repositories) != 1 || req.Repositories[0] != "homelab" || req.Permissions["pull_requests"] != "write" ||
		f.tokens[0] != "Bearer ghs_fake1" {
		t.Fatalf("mint = %+v, token %q", req, f.tokens[0])
	}
	// A PR with no bot comment and no more pages: none, and complete.
	f.mu.Lock()
	f.comments[150] = ghCommentFixture{number: 5, pr: true, login: "someone", body: "x"}
	f.mu.Unlock()
	if got, complete := findComment(t, p, 5); got != nil || !complete {
		t.Fatalf("no bot comment = %+v, %v", got, complete)
	}
	for _, target := range []string{
		"/github/reviewer-comments?repository=example-org/homelab&prefix=m&number=0",
		"/github/reviewer-comments?repository=example-org/homelab&prefix=m&number=x",
		"/github/reviewer-comments?repository=example-org/homelab&number=7",
		"/github/reviewer-comments?repository=example-org/homelab&number=7&prefix=" + strings.Repeat("m", 257),
	} {
		if rec := doProxy(p, http.MethodGet, target, ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d", target, rec.Code)
		}
	}
	if rec := doProxy(p, http.MethodGet, "/github/reviewer-comments?repository=example-org/other&prefix=m&number=7", ""); rec.Code != http.StatusNotFound ||
		!strings.Contains(rec.Body.String(), "repository_not_bound") {
		t.Fatalf("unbound find = %d %s", rec.Code, rec.Body)
	}
}

// The search reads pages until the first one holding the bot's comment, and
// at most FindPages; past that bound, nothing found is not complete.
func TestCommentProxyStopsAtTheFirstMatchAndTheBound(t *testing.T) {
	_, f, p := newCommentHarness(t)
	f.mu.Lock()
	for i := range 150 {
		f.comments[int64(300+i)] = ghCommentFixture{number: 6, pr: true, login: "someone", body: "x"}
	}
	f.comments[450] = ghCommentFixture{number: 6, pr: true, login: bot, body: "<!-- factory-review -->\nmine"}
	for i := range 300 {
		f.comments[int64(451+i)] = ghCommentFixture{number: 6, pr: true, login: "someone", body: "x"}
	}
	f.comments[800] = ghCommentFixture{number: 4, pr: true, login: "someone", body: "x"}
	f.endless[4] = true
	f.next = 801
	f.mu.Unlock()
	got, complete := findComment(t, p, 6)
	if got == nil || got.ID != 450 || !complete || f.listCalls() != 2 {
		t.Fatalf("find on page 2 = %+v, %v after %d pages", got, complete, f.listCalls())
	}
	got, complete = findComment(t, p, 4)
	if got != nil || complete || f.listCalls() != 2+FindPages {
		t.Fatalf("find at the bound = %+v, %v after %d pages", got, complete, f.listCalls())
	}
}

func TestCommentProxyDiscardsUnmatchedBodies(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprintf("existing=%v", existing), func(t *testing.T) {
			// Retaining these pages would keep roughly 180 MiB of bodies.
			// Streaming them must keep the heap increase below 64 MiB.
			const pages = 30
			h, _, p := newCommentHarness(t)
			body := strings.Repeat("x", 60<<10)
			heap := make(chan uint64, 1)
			mint := h.gh.handler
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasPrefix(r.URL.Path, "/repos/") {
					mint.ServeHTTP(w, r)
					return
				}
				page, _ := strconv.Atoi(r.URL.Query().Get("page"))
				if page == pages {
					runtime.GC()
					var stats runtime.MemStats
					runtime.ReadMemStats(&stats)
					heap <- stats.HeapAlloc
				} else {
					w.Header().Set("Link", fmt.Sprintf(`</comments?page=%d>; rel="next"`, page+1))
				}
				_, _ = fmt.Fprint(w, "[")
				for i := range 100 {
					if i > 0 {
						_, _ = fmt.Fprint(w, ",")
					}
					login, text := "someone", body
					if existing && page == pages && i == 99 {
						login, text = bot, marker+"\nmatch"
					}
					_, _ = fmt.Fprintf(w, `{"id":%d,"body":%q,"user":{"login":%q}}`, (page-1)*100+i+1, text, login)
				}
				_, _ = fmt.Fprint(w, "]")
			}))
			t.Cleanup(srv.Close)
			h.minter.App.APIURL = srv.URL
			h.minter.App.Client = srv.Client()
			runtime.GC()
			var before runtime.MemStats
			runtime.ReadMemStats(&before)
			comment, complete := findComment(t, p, 7)
			if !complete || (comment != nil) != existing {
				t.Fatalf("found %v, complete %v", comment != nil, complete)
			}
			if existing && (comment.ID != pages*100 || comment.Body != marker+"\nmatch") {
				t.Fatal("lost the matching comment after discarding earlier pages")
			}
			if live := <-heap; live > before.HeapAlloc+(64<<20) {
				t.Fatalf("lookup retained %d bytes above baseline, want at most 64 MiB", live-before.HeapAlloc)
			}
		})
	}
}

func TestCommentProxyCreatesOnlyOnPullRequests(t *testing.T) {
	_, f, p := newCommentHarness(t)
	rec := doProxy(p, http.MethodPost, "/github/reviewer-comments", `{"repository":"example-org/homelab","number":7,"body":"<!-- factory-review -->\nnew"}`)
	var got ProxiedComment
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if rec.Code != http.StatusCreated || got.ID != 200 || got.Author != bot || got.Body != "<!-- factory-review -->\nnew" {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	for _, tc := range []struct {
		body   string
		status int
		code   string
	}{
		{`{"repository":"example-org/homelab","number":9,"body":"on an issue"}`, http.StatusUnprocessableEntity, "not_a_pull_request"},
		{`{"repository":"example-org/other","number":7,"body":"x"}`, http.StatusNotFound, "repository_not_bound"},
		{`{"repository":"example-org/homelab","number":7,"body":"   "}`, http.StatusBadRequest, "bad_request"},
		{`{"repository":"example-org/homelab","number":7,"body":"` + strings.Repeat("a", MaxCommentBody+1) + `"}`, http.StatusBadRequest, "bad_request"},
		{`{"repository":"example-org/homelab","number":7,"body":"x","event":"APPROVE"}`, http.StatusBadRequest, "bad_request"},
	} {
		rec := doProxy(p, http.MethodPost, "/github/reviewer-comments", tc.body)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) {
			t.Fatalf("create %.80s = %d %s, want %d %s", tc.body, rec.Code, rec.Body, tc.status, tc.code)
		}
	}
	if w := f.writes(); len(w) != 1 || w[0] != "POST /repos/example-org/homelab/issues/7/comments" {
		t.Fatalf("GitHub writes = %v", w)
	}
}

func TestCommentProxyEditsOnlyTheBotsPRComments(t *testing.T) {
	_, f, p := newCommentHarness(t)
	rec := doProxy(p, http.MethodPatch, "/github/reviewer-comments", `{"repository":"example-org/homelab","id":100,"body":"<!-- factory-review -->\nnew"}`)
	var got ProxiedComment
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if rec.Code != http.StatusOK || got.ID != 100 || got.Body != "<!-- factory-review -->\nnew" {
		t.Fatalf("update = %d %s", rec.Code, rec.Body)
	}
	for _, tc := range []struct {
		body   string
		status int
		code   string
	}{
		{`{"repository":"example-org/homelab","id":101,"body":"x"}`, http.StatusForbidden, "not_the_reviewers_comment"},
		{`{"repository":"example-org/homelab","id":102,"body":"x"}`, http.StatusForbidden, "not_the_reviewers_comment"},
		{`{"repository":"example-org/homelab","id":999,"body":"x"}`, http.StatusNotFound, "not_found"},
		{`{"repository":"example-org/homelab","id":0,"body":"x"}`, http.StatusBadRequest, "bad_request"},
	} {
		rec := doProxy(p, http.MethodPatch, "/github/reviewer-comments", tc.body)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) {
			t.Fatalf("update %s = %d %s, want %d %s", tc.body, rec.Code, rec.Body, tc.status, tc.code)
		}
	}
	if w := f.writes(); len(w) != 1 || w[0] != "PATCH /repos/example-org/homelab/issues/comments/100" {
		t.Fatalf("GitHub writes = %v", w)
	}
}

func TestCommentProxyServesNothingElse(t *testing.T) {
	_, f, p := newCommentHarness(t)
	for _, m := range []string{http.MethodPut, http.MethodDelete} {
		if rec := doProxy(p, m, "/github/reviewer-comments", `{}`); rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s = %d", m, rec.Code)
		}
	}
	if len(f.writes()) != 0 {
		t.Fatalf("GitHub writes = %v", f.writes())
	}
}

// Escaping can make a valid body six times longer on the wire: a create or
// edit near the size limit, and a search over a page of the largest
// comments, still go through.
func TestCommentProxyHandlesEscapedNearLimitComments(t *testing.T) {
	_, f, p := newCommentHarness(t)
	big := strings.Repeat("&", 60000)
	req, _ := json.Marshal(map[string]any{"repository": "example-org/homelab", "number": 7, "body": big})
	if len(req) < 6*60000 {
		t.Fatalf("request is %d bytes; the test needs an escaped body", len(req))
	}
	if rec := doProxy(p, http.MethodPost, "/github/reviewer-comments", string(req)); rec.Code != http.StatusCreated {
		t.Fatalf("escaped create = %d %.200s", rec.Code, rec.Body)
	}
	req, _ = json.Marshal(map[string]any{"repository": "example-org/homelab", "id": 100, "body": big})
	if rec := doProxy(p, http.MethodPatch, "/github/reviewer-comments", string(req)); rec.Code != http.StatusOK {
		t.Fatalf("escaped update = %d %.200s", rec.Code, rec.Body)
	}
	// A page larger than any whole-answer bound is searched a comment at a
	// time: 30 comments of 65536 characters, escaped to six bytes each, is
	// about 11 MiB, and the bot's comment comes last.
	f.mu.Lock()
	for i := range 30 {
		f.comments[int64(300+i)] = ghCommentFixture{number: 8, pr: true, login: "someone", body: strings.Repeat("&", MaxCommentBody)}
	}
	f.comments[330] = ghCommentFixture{number: 8, pr: true, login: bot, body: marker + "\n" + strings.Repeat("&", MaxCommentBody-len(marker)-1)}
	f.next = 331
	f.mu.Unlock()
	got, complete := findComment(t, p, 8)
	if got == nil || got.ID != 330 || !complete || len(got.Body) != MaxCommentBody {
		t.Fatalf("find on a large page = %v, %v", got != nil, complete)
	}
}

// The search matches the bot login and the marker: an older bot comment
// without the marker is passed over, and a page cut off before its closing
// bracket is an error, never a complete search.
func TestCommentProxyMatchesTheMarkerAndRejectsTruncatedPages(t *testing.T) {
	_, f, p := newCommentHarness(t)
	f.mu.Lock()
	f.comments[160] = ghCommentFixture{number: 3, pr: true, login: bot, body: "a note without the marker"}
	f.comments[161] = ghCommentFixture{number: 3, pr: true, login: bot, body: marker + "\nthe review"}
	f.mu.Unlock()
	if got, complete := findComment(t, p, 3); got == nil || got.ID != 161 || !complete {
		t.Fatalf("find past an unmarked bot comment = %+v, %v", got, complete)
	}
	rec := doProxy(p, http.MethodGet, "/github/reviewer-comments?repository=example-org/homelab&prefix="+url.QueryEscape(marker)+"&number=2", "")
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "github_comment_failed") {
		t.Fatalf("truncated page = %d %s", rec.Code, rec.Body)
	}
}

func TestInlineReviewLifecycle(t *testing.T) {
	h, _, p := newCommentHarness(t)
	head := strings.Repeat("a", 40)
	var nodes []map[string]any
	rejectResolve := true
	wantComments := 25
	var posted, resolved, replies int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/graphql":
			var in struct {
				Query     string
				Variables map[string]any
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Error(err)
			}
			if strings.HasPrefix(in.Query, "mutation") {
				if in.Variables["id"] != "old" {
					t.Error(in.Variables)
				}
				if strings.Contains(in.Query, "addPullRequestReviewThreadReply") {
					if in.Variables["body"] != "Cleared on "+head+"." {
						t.Error("wrong clearance head")
					}
					replies++
					nodes[0]["latest"] = map[string]any{"nodes": []map[string]any{{"author": gqlActor(bot), "body": in.Variables["body"]}}}
				} else {
					if rejectResolve {
						rejectResolve = false
						http.Error(w, "try again", http.StatusServiceUnavailable)
						return
					}
					resolved++
					nodes[0]["isResolved"] = true
					nodes[0]["resolvedBy"] = gqlActor(bot)
				}
				fmt.Fprint(w, `{"data":{}}`)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"headRefOid": head, "reviewThreads": map[string]any{"nodes": nodes}}}}})
		case "/repos/example-org/homelab/pulls/7/reviews":
			var in struct {
				Event    string
				Comments []map[string]any
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if r.Method != "POST" || in.Event != "COMMENT" || len(in.Comments) != wantComments {
				t.Errorf("unexpected review %s: %d", in.Event, len(in.Comments))
			}
			for _, c := range in.Comments {
				posted++
				nodes = append(nodes, testThread(fmt.Sprint(posted), bot, c["body"].(string), head))
			}
			fmt.Fprint(w, `{"id":42}`)
		default:
			if !strings.HasPrefix(r.URL.Path, "/app/") {
				t.Errorf("unexpected operation %s", r.URL.Path)
			}
			h.gh.handler.ServeHTTP(w, r)
		}
	}))
	defer srv.Close()
	h.minter.App.APIURL = srv.URL
	nodes = append(nodes, testThread("old", bot, inlinePrefix+strings.Repeat("0", 64)+" -->\nold", "prior"), testThread("someone", "human", inlinePrefix+strings.Repeat("c", 64)+" -->\nother", "prior"))
	in := map[string]any{"repository": "example-org/homelab", "number": 7, "head": head}
	var items []map[string]any
	var active []string
	for i := 1; i <= 26; i++ {
		key := fmt.Sprintf("%064x", i)
		active = append(active, key)
		items = append(items, map[string]any{"key": key, "path": "a", "start": 1, "end": 1, "body": strings.Repeat("x", 16000)})
	}
	in["fixed"] = []string{strings.Repeat("0", 64)}
	nodes = append(nodes, testThread("unaccounted", bot, inlinePrefix+strings.Repeat("d", 64)+" -->\nopen", "prior"))
	in["findings"], in["active"] = items, active
	send := func() {
		body, _ := json.Marshal(in)
		w := doProxy(p, "POST", "/?inline=1", string(body))
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	body, _ := json.Marshal(in)
	if w := doProxy(p, "POST", "/?inline=1", string(body)); w.Code != http.StatusBadGateway {
		t.Fatalf("resolution failure status = %d", w.Code)
	}

	send()
	if posted != 25 || resolved != 1 {
		t.Fatal(posted, resolved)
	}
	// A person resolved a persisting finding without changing the code.
	nodes[3]["isResolved"] = true
	nodes[3]["resolvedBy"] = gqlActor("someone")
	// On a later head the existing 25 persist without another notification.
	head = strings.Repeat("b", 40)
	in["head"] = head
	in["findings"] = items[:25]
	send()
	if posted != 25 || resolved != 1 {
		t.Fatal(posted, resolved)
	}
	// The first key returns on a new line after its earlier thread was cleared.
	key := strings.Repeat("0", 64)
	in["active"] = append(active, key)
	in["fixed"] = nil
	in["findings"] = []map[string]any{{"key": key, "path": "new.go", "start": 3, "end": 3, "body": "new occurrence"}}
	wantComments = 1
	send()
	send()
	if posted != 26 || resolved != 1 || replies != 1 {
		t.Fatal(posted, resolved)
	}
}

func testThread(id, author, body, head string) map[string]any {
	return map[string]any{"id": id, "comments": map[string]any{"nodes": []map[string]any{{"url": "https://github.com/example-org/homelab/pull/7#discussion_r123", "body": body, "author": gqlActor(author), "originalCommit": map[string]string{"oid": head}}}}}
}

// gqlActor mirrors GraphQL: a Bot login arrives without the "[bot]" suffix
// and the type says it is a bot.
func gqlActor(login string) map[string]string {
	if name, ok := strings.CutSuffix(login, "[bot]"); ok {
		return map[string]string{"__typename": "Bot", "login": name}
	}
	return map[string]string{"__typename": "User", "login": login}
}

// inlineResolveHarness serves one cleared thread that already has its
// clearance reply, so the inline operation sends only the resolve mutation.
// answer is GitHub's answer to that mutation.
func inlineResolveHarness(t *testing.T, answer string) (p *CommentProxy, log *bytes.Buffer, body string, mutations *[]map[string]any) {
	t.Helper()
	h, _, p := newCommentHarness(t)
	head, cleared := strings.Repeat("a", 40), strings.Repeat("b", 40)
	key := strings.Repeat("0", 64)
	thread := testThread("PRRT_old", bot, inlinePrefix+key+" -->\nold", "prior")
	thread["latest"] = map[string]any{"nodes": []map[string]any{{"author": gqlActor(bot), "body": "Cleared on " + cleared + "."}}}
	var sent []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/graphql" {
			if !strings.HasPrefix(r.URL.Path, "/app/") {
				t.Errorf("unexpected operation %s", r.URL.Path)
			}
			h.gh.handler.ServeHTTP(w, r)
			return
		}
		var in map[string]any
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		if strings.HasPrefix(in["query"].(string), "mutation") {
			if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
				t.Errorf("mutation sent as %s with authorization %q", r.Method, r.Header.Get("Authorization"))
			}
			sent = append(sent, in)
			fmt.Fprint(w, answer)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"headRefOid": head, "reviewThreads": map[string]any{"nodes": []map[string]any{thread}}}}}})
	}))
	t.Cleanup(srv.Close)
	h.minter.App.APIURL = srv.URL
	log = &bytes.Buffer{}
	p.Logger = slog.New(slog.NewJSONHandler(log, nil))
	data, _ := json.Marshal(map[string]any{"repository": "example-org/homelab", "number": 7, "head": head, "fixed": []string{key}, "clearedAt": map[string]string{key: cleared}})
	return p, log, string(data), &sent
}

func TestInlineResolveSendsTheThreadMutation(t *testing.T) {
	p, _, body, sent := inlineResolveHarness(t, `{"data":{"resolveReviewThread":{"thread":{"id":"PRRT_old"}}}}`)
	if w := doProxy(p, "POST", "/?inline=1", body); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	if len(*sent) != 1 {
		t.Fatalf("mutations = %d, want only the resolve", len(*sent))
	}
	got := (*sent)[0]
	if got["query"] != `mutation($id:ID!){resolveReviewThread(input:{threadId:$id}){thread{id}}}` {
		t.Errorf("query = %v", got["query"])
	}
	if vars, _ := got["variables"].(map[string]any); len(vars) != 1 || vars["id"] != "PRRT_old" {
		t.Errorf("variables = %v", got["variables"])
	}
}

// quoted stands for text of a review comment that GitHub quotes in an error.
const quoted = "text of the comment"

// refusalLog returns the error in the proxy's one log line, and checks that
// neither the line nor the answer to the reviewer has the quoted text.
func refusalLog(t *testing.T, log *bytes.Buffer, answer *httptest.ResponseRecorder) string {
	t.Helper()
	var line struct{ Msg, Err string }
	if err := json.Unmarshal(log.Bytes(), &line); err != nil || line.Msg != "reviewer comment refused" {
		t.Fatalf("log is not one refusal: %v: %s", err, log)
	}
	if strings.Contains(log.String(), quoted) {
		t.Errorf("GitHub's message reached the log: %s", log)
	}
	if strings.Contains(answer.Body.String(), quoted) {
		t.Errorf("GitHub's message reached the reviewer: %s", answer.Body)
	}
	return line.Err
}

func TestRefusedCallsReportTheStatus(t *testing.T) {
	const repo = "/repos/example-org/homelab"
	find := "/?repository=example-org/homelab&number=7&prefix=x"
	comment := `{"repository":"example-org/homelab","number":7,"body":"` + quoted + `"}`
	edit := `{"repository":"example-org/homelab","id":100,"body":"` + quoted + `"}`
	head := strings.Repeat("a", 40)
	inline := fmt.Sprintf(`{"repository":"example-org/homelab","number":7,"head":%q,"findings":[{"key":%q,"path":"a","start":1,"end":1,"body":%q}]}`, head, strings.Repeat("1", 64), quoted)
	for _, tc := range []struct {
		method, target, body string
		refused              string // the GitHub call that fails
		status               int
		header               http.Header
		want                 string
	}{
		{"GET", find, "", "GET " + repo + "/issues/7/comments", 503, http.Header{"Retry-After": {"60"}}, "GitHub GET /issues/7/comments: HTTP 503"},
		{"POST", "/", comment, "GET " + repo + "/pulls/7", 403, http.Header{"X-RateLimit-Remaining": {"0"}}, "GitHub GET /pulls/7: HTTP 403, rate limited"},
		{"POST", "/", comment, "POST " + repo + "/issues/7/comments", 429, http.Header{"Retry-After": {"60"}}, "GitHub POST /issues/7/comments: HTTP 429, rate limited"},
		{"PATCH", "/", edit, "PATCH " + repo + "/issues/comments/100", 403, http.Header{"X-RateLimit-Remaining": {"10"}}, "GitHub PATCH /issues/comments/100: HTTP 403"},
		{"POST", "/?inline=1", inline, "POST " + repo + "/pulls/7/reviews", 422, http.Header{"X-RateLimit-Remaining": {"0"}}, "GitHub POST /pulls/7/reviews: HTTP 422"},
		{"POST", "/?inline=1", inline, "POST /graphql", 502, nil, "list review threads: GitHub POST /graphql: HTTP 502"},
		{"GET", find, "", "POST /app/installations/678/access_tokens", 422, nil, "GitHub installation token for example-org/homelab: HTTP 422"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			h, _, p := newCommentHarness(t)
			var log bytes.Buffer
			p.Logger = slog.New(slog.NewJSONHandler(&log, nil))
			github, err := url.Parse(h.minter.App.APIURL)
			if err != nil {
				t.Fatal(err)
			}
			pass := httputil.NewSingleHostReverseProxy(github)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case tc.refused:
					maps.Copy(w.Header(), tc.header)
					w.WriteHeader(tc.status)
					fmt.Fprintf(w, `{"message":%q}`, "Invalid body: "+quoted)
				case "POST /graphql":
					fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"headRefOid":%q}}}}`, head)
				default:
					pass.ServeHTTP(w, r)
				}
			}))
			defer srv.Close()
			h.minter.App.APIURL = srv.URL
			w := doProxy(p, tc.method, tc.target, tc.body)
			if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), `"github_comment_failed"`) {
				t.Errorf("answer = %d %s", w.Code, w.Body)
			}
			if got := refusalLog(t, &log, w); got != tc.want {
				t.Errorf("logged %q, want %q", got, tc.want)
			}
		})
	}
}

func TestInlineResolveReportsTheErrorType(t *testing.T) {
	for _, tc := range []struct {
		name, answer string
		status       int
		code, reason string
	}{
		{"forbidden", `{"type":"FORBIDDEN","path":["resolveReviewThread"],"message":"` + quoted + `"}`, http.StatusForbidden, "github_forbidden", "FORBIDDEN"},
		{"other", `{"type":"NOT_FOUND","message":"` + quoted + `"}`, http.StatusBadGateway, "github_comment_failed", "NOT_FOUND"},
		{"no type", `{"message":"` + quoted + `"}`, http.StatusBadGateway, "github_comment_failed", "no known type"},
		{"type is text", `{"type":"` + quoted + `"}`, http.StatusBadGateway, "github_comment_failed", "no known type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, log, body, _ := inlineResolveHarness(t, `{"data":{"resolveReviewThread":null},"errors":[`+tc.answer+`]}`)
			w := doProxy(p, "POST", "/?inline=1", body)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), `"`+tc.code+`"`) {
				t.Fatal(w.Code, w.Body.String())
			}
			want := "GitHub review thread operation failed: resolve review thread PRRT_old; " + tc.reason
			if got := refusalLog(t, log, w); got != want {
				t.Errorf("logged %q, want %q", got, want)
			}
		})
	}
}

func TestGraphQLErrorBoundsItsReasons(t *testing.T) {
	err := &graphqlError{op: "resolve review thread x"}
	for range maxGraphQLReasons + 2 {
		err.reasons = append(err.reasons, graphqlReason{Type: strings.Repeat("M", 1000)})
	}
	if msg := err.Error(); len(msg) > 200 || !strings.Contains(msg, "; and 2 more") {
		t.Fatal(len(msg), msg)
	}
	if errors.Is(err, errGitHubForbidden) {
		t.Fatal("an untyped refusal passed for a forbidden one")
	}
}

func TestConcurrentInlineReviews(t *testing.T) {
	h, _, p := newCommentHarness(t)
	head := strings.Repeat("a", 40)
	key := strings.Repeat("1", 64)
	reading := make(chan struct{})
	release := make(chan struct{})
	var first sync.Once
	var mu sync.Mutex
	var nodes []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/graphql":
			var in struct{ Variables struct{ Number int } }
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Error(err)
			}
			var threads []map[string]any
			if in.Variables.Number == 7 {
				first.Do(func() { close(reading); <-release })
				mu.Lock()
				threads = append(threads, nodes...)
				mu.Unlock()
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"headRefOid": head, "reviewThreads": map[string]any{"nodes": threads}}}}})
		case "/repos/example-org/homelab/pulls/7/reviews":
			mu.Lock()
			nodes = append(nodes, testThread("finding", bot, inlinePrefix+key+" -->\ntext", head))
			mu.Unlock()
			fmt.Fprint(w, `{"id":42}`)
		case "/repos/example-org/homelab/pulls/8/reviews":
			fmt.Fprint(w, `{"id":43}`)
		default:
			h.gh.handler.ServeHTTP(w, r)
		}
	}))
	defer srv.Close()
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	h.minter.App.APIURL = srv.URL
	send := func(number int) <-chan *httptest.ResponseRecorder {
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			body := fmt.Sprintf(`{"repository":"example-org/homelab","head":%q,"number":%d,"findings":[{"key":%q,"path":"a","start":1,"end":1,"body":"text"}]}`, head, number, key)
			done <- doProxy(p, "POST", "/?inline=1", body)
		}()
		return done
	}
	check := func(done <-chan *httptest.ResponseRecorder) {
		t.Helper()
		select {
		case w := <-done:
			if w.Code != 200 {
				t.Fatal(w.Code, w.Body.String())
			}
		case <-time.After(5 * time.Second):
			t.Fatal("inline update blocked")
		}
	}
	a := send(7)
	select {
	case <-reading:
	case <-time.After(5 * time.Second):
		t.Fatal("first PR never reached thread listing")
	}
	b := send(7)
	check(send(8))
	unblock()
	check(a)
	check(b)
	if len(nodes) != 1 {
		t.Fatalf("created %d finding threads", len(nodes))
	}
	if len(p.inlineLocks) != 0 {
		t.Fatalf("retained %d PR locks", len(p.inlineLocks))
	}
}
