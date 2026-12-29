// invariant: HOME-72-1
// invariant: HOME-2121-1
package github

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// MaxCommentBody is the largest comment body the proxy writes, in bytes.
// GitHub takes 65536 characters.
const MaxCommentBody = 65536

// JSON escaping turns one byte into at most six (\u0026).
const jsonExpansion = 6

// maxCommentRequest bounds a create or edit request: the largest body,
// escaped, plus the other fields.
const maxCommentRequest = jsonExpansion*MaxCommentBody + 4096

// maxCommentAnswer bounds an answer the proxy reads whole from GitHub: one
// comment or one pull request.
const maxCommentAnswer = 4 << 20

// FindPages bounds the search for the reviewer's comment: pages of 100,
// oldest first, so 10,000 comments.
const FindPages = 100

// maxFindPage bounds one listing page GitHub sends while the proxy searches
// it. The page is decoded one comment at a time and only the match is kept,
// so this bounds the read, not memory: 100 bodies of 65536 characters at
// six bytes each, plus GitHub's other fields.
const maxFindPage = 48 << 20

// CommentProxy writes the reviewer's PR conversation comments with the
// reviewer App's comment token, which GitHub requires to hold
// pull_requests write and which could therefore approve a PR. The token
// never leaves the broker. The proxy does three things with it: find the
// oldest comment Author wrote on a PR with a given marker, create one on a
// pull request, and edit one that Author wrote. Callers wrap it with TokenReview
// authorization.
type CommentProxy struct {
	inlineMu    sync.Mutex
	inlineLocks map[inlinePR]*inlineLock
	// Minter mints the comment token for a bound repository.
	Minter *Minter
	// Author is the reviewer App's bot login.
	Author string
	Logger *slog.Logger
}

// ProxiedComment is a conversation comment as the proxy returns it.
type ProxiedComment struct {
	ID     int64  `json:"id"`
	Author string `json:"author"`
	Body   string `json:"body"`
}

type ghComment struct {
	ID      int64  `json:"id"`
	Body    string `json:"body"`
	HTMLURL string `json:"html_url"`
	User    struct {
		Login string `json:"login"`
	} `json:"user"`
}

func (c ghComment) proxied() ProxiedComment {
	return ProxiedComment{ID: c.ID, Author: c.User.Login, Body: c.Body}
}

var (
	errGitHubNotFound = errors.New("not found on GitHub")
	errNotAPR         = errors.New("not a pull request")
	errNotOwn         = errors.New("not the reviewer's comment")
	errHeadChanged    = errors.New("review head has changed")
	// errGitHubForbidden is a GraphQL FORBIDDEN answer: the comment token
	// lacks a permission the operation needs. A retry cannot succeed until
	// the reviewer App's permissions change.
	errGitHubForbidden = errors.New("GitHub forbids the operation")
)

func (p *CommentProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodGet:
		p.find(w, r)
	case http.MethodPost:
		if r.URL.Query().Get("inline") == "1" {
			p.inline(w, r)
			return
		}
		p.create(w, r)
	case http.MethodPatch:
		p.update(w, r)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// maxFindPrefix bounds the marker a search matches on.
const maxFindPrefix = 256

// find serves GET ?repository=owner/name&number=N&prefix=P: the oldest
// comment on the PR that Author wrote and whose body starts with P (the
// reviewer's comment marker), or null. It searches at most FindPages pages
// and stops at the first match. complete is false when it stopped at the
// bound with more comments left, so a missing comment is not proven absent.
func (p *CommentProxy) find(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	repo, prefix := q.Get("repository"), q.Get("prefix")
	number, err := strconv.Atoi(q.Get("number"))
	if err != nil || number <= 0 || prefix == "" || len(prefix) > maxFindPrefix {
		p.fail(w, "find", repo, http.StatusBadRequest, "bad_request", nil)
		return
	}
	for page := 1; page <= FindPages; page++ {
		v := url.Values{"per_page": {"100"}, "page": {strconv.Itoa(page)}}
		found, next, err := p.findOnPage(r.Context(), repo, "/issues/"+strconv.Itoa(number)+"/comments?"+v.Encode(), prefix)
		if err != nil {
			p.failCall(w, "find", repo, err)
			return
		}
		if found != nil {
			writeJSON(w, http.StatusOK, map[string]any{"comment": found.proxied(), "complete": true})
			return
		}
		if !next {
			writeJSON(w, http.StatusOK, map[string]any{"comment": nil, "complete": true})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"comment": nil, "complete": false})
}

// findOnPage reads one listing page a comment at a time and keeps only the
// first Author wrote that starts with prefix. A truncated page is an error,
// so it never passes for a complete one.
func (p *CommentProxy) findOnPage(ctx context.Context, repo, path, prefix string) (found *ghComment, next bool, err error) {
	next, err = eachOnPage(ctx, p, repo, path, func(c ghComment) {
		if found == nil && strings.EqualFold(c.User.Login, p.Author) && strings.HasPrefix(c.Body, prefix) {
			found = &c
		}
	})
	if err != nil {
		return nil, false, err
	}
	return found, next, nil
}

// eachOnPage decodes one listing page an item at a time, and reports whether
// GitHub names a next page. A page that does not end in its closing bracket
// is an error.
func eachOnPage[T any](ctx context.Context, p *CommentProxy, repo, path string, visit func(T)) (next bool, err error) {
	resp, err := p.send(ctx, repo, http.MethodGet, path, nil)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if err := answerError(resp, http.MethodGet, path); err != nil {
		return false, err
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxFindPage))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return false, fmt.Errorf("GitHub comment page is not a list: %v", err)
	}
	for dec.More() {
		var item T
		if err := dec.Decode(&item); err != nil {
			return false, fmt.Errorf("decode GitHub comment page: %w", err)
		}
		visit(item)
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim(']') {
		return false, fmt.Errorf("GitHub comment page is incomplete: %v", err)
	}
	return strings.Contains(resp.Header.Get("Link"), `rel="next"`), nil
}

// create serves POST {repository, number, body}: a comment on a pull
// request. An issue number is refused.
func (p *CommentProxy) create(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Repository string `json:"repository"`
		Number     int    `json:"number"`
		Body       string `json:"body"`
	}
	if !p.decode(w, r, "create", &in) {
		return
	}
	if in.Number <= 0 || !validBody(in.Body) {
		p.fail(w, "create", in.Repository, http.StatusBadRequest, "bad_request", nil)
		return
	}
	ctx := r.Context()
	var pr struct {
		Number int `json:"number"`
	}
	if err := p.call(ctx, in.Repository, http.MethodGet, "/pulls/"+strconv.Itoa(in.Number), nil, &pr); err != nil {
		if errors.Is(err, errGitHubNotFound) {
			err = errNotAPR
		}
		p.failCall(w, "create", in.Repository, err)
		return
	}
	var out ghComment
	if err := p.call(ctx, in.Repository, http.MethodPost, "/issues/"+strconv.Itoa(in.Number)+"/comments",
		map[string]string{"body": in.Body}, &out); err != nil {
		p.failCall(w, "create", in.Repository, err)
		return
	}
	p.logger().InfoContext(ctx, "reviewer comment created", "repository", in.Repository, "pr", in.Number, "comment", out.ID)
	writeJSON(w, http.StatusCreated, out.proxied())
}

// update serves PATCH {repository, id, body}: a new body for a comment on a
// pull request that Author wrote. Any other comment is refused.
func (p *CommentProxy) update(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Repository string `json:"repository"`
		ID         int64  `json:"id"`
		Body       string `json:"body"`
	}
	if !p.decode(w, r, "update", &in) {
		return
	}
	if in.ID <= 0 || !validBody(in.Body) {
		p.fail(w, "update", in.Repository, http.StatusBadRequest, "bad_request", nil)
		return
	}
	ctx := r.Context()
	path := "/issues/comments/" + strconv.FormatInt(in.ID, 10)
	var cur ghComment
	if err := p.call(ctx, in.Repository, http.MethodGet, path, nil, &cur); err != nil {
		p.failCall(w, "update", in.Repository, err)
		return
	}
	if !strings.EqualFold(cur.User.Login, p.Author) || !strings.Contains(cur.HTMLURL, "/pull/") {
		p.failCall(w, "update", in.Repository, errNotOwn)
		return
	}
	var out ghComment
	if err := p.call(ctx, in.Repository, http.MethodPatch, path, map[string]string{"body": in.Body}, &out); err != nil {
		p.failCall(w, "update", in.Repository, err)
		return
	}
	writeJSON(w, http.StatusOK, out.proxied())
}

func validBody(b string) bool {
	return strings.TrimSpace(b) != "" && len(b) <= MaxCommentBody
}

func (p *CommentProxy) decode(w http.ResponseWriter, r *http.Request, op string, v any) bool {
	limit := int64(maxCommentRequest)
	switch op {
	case "inline":
		// Inline batches include escaped bodies and hashed IDs from a report of up to 1 MiB.
		limit = 32 << 20
	case opReview:
		limit = maxReviewRequest
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		p.fail(w, op, "", http.StatusBadRequest, "bad_request", err)
		return false
	}
	return true
}

// send starts one REST request for a bound repository with the comment
// token.
func (p *CommentProxy) send(ctx context.Context, repo, method, path string, body any) (*http.Response, error) {
	tok, err := p.Minter.ConnectorToken(ctx, repo)
	if err != nil {
		return nil, err
	}
	var rd io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(data)
	}
	a := p.Minter.App
	endpoint := "/repos/" + repo + path
	if path == "/graphql" {
		endpoint = path
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(a.APIURL, "/")+endpoint, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok.Token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.client().Do(req)
	if err == nil && resp.StatusCode == http.StatusUnauthorized {
		p.Minter.forget(tok)
	}
	return resp, err
}

// call sends one REST request and decodes its answer whole.
func (p *CommentProxy) call(ctx context.Context, repo, method, path string, body, out any) error {
	resp, err := p.send(ctx, repo, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := answerError(resp, method, path); err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCommentAnswer+1))
	if err != nil {
		return err
	}
	if len(data) > maxCommentAnswer {
		return fmt.Errorf("GitHub %s %s: answer over %d bytes", method, path, maxCommentAnswer)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decode GitHub answer: %w", err)
	}
	return nil
}

// answerError is nil for a 2xx answer.
func answerError(resp *http.Response, method, path string) error {
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return errGitHubNotFound
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		err := refusal(method+" "+strings.SplitN(path, "?", 2)[0], resp)
		if resp.StatusCode == http.StatusUnprocessableEntity {
			return unprocessable{err}
		}
		return err
	}
	return nil
}

// unprocessable is a 422 answer to a repository call. A 422 for the token
// itself does not have this type.
type unprocessable struct{ error }

func (p *CommentProxy) failCall(w http.ResponseWriter, op, repo string, err error) {
	switch {
	case errors.Is(err, errUnbound):
		p.fail(w, op, repo, http.StatusNotFound, "repository_not_bound", nil)
	case errors.Is(err, errGitHubNotFound):
		p.fail(w, op, repo, http.StatusNotFound, "not_found", nil)
	case errors.Is(err, errNotAPR):
		p.fail(w, op, repo, http.StatusUnprocessableEntity, "not_a_pull_request", nil)
	case errors.Is(err, errHeadChanged):
		p.fail(w, op, repo, http.StatusConflict, "head_changed", nil)
	case errors.Is(err, errNotOwn):
		p.fail(w, op, repo, http.StatusForbidden, "not_the_reviewers_comment", nil)
	case errors.Is(err, errGitHubForbidden):
		p.fail(w, op, repo, http.StatusForbidden, "github_forbidden", err)
	default:
		p.fail(w, op, repo, http.StatusBadGateway, "github_comment_failed", err)
	}
}

func (p *CommentProxy) fail(w http.ResponseWriter, op, repo string, status int, code string, err error) {
	if err != nil {
		p.logger().Warn("reviewer comment refused", "op", op, "repository", repo, "status", status, "err", err)
	}
	writeJSON(w, status, map[string]string{"factory_error": code})
}

func (p *CommentProxy) logger() *slog.Logger {
	if p.Logger != nil {
		return p.Logger
	}
	return slog.Default()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type inlineRequest struct {
	Repository string
	Number     int
	Head       string
	Findings   []struct {
		Key, Path, Body string
		Start, End      int
	}
	Active    []string
	Fixed     []string
	ClearedAt map[string]string
}

const inlinePrefix = "<!-- factory-review:inline "

// actor is a GraphQL author. GraphQL returns a Bot login without the "[bot]"
// suffix that REST and the configured login carry, so Name restores it from
// the type.
type actor struct {
	Login    string
	Typename string `json:"__typename"`
}

func (a actor) Name() string {
	if a.Typename == "Bot" && !strings.HasSuffix(a.Login, "[bot]") {
		return a.Login + "[bot]"
	}
	return a.Login
}

type inlineThread struct {
	ID         string
	IsResolved bool
	ResolvedBy actor
	Latest     struct {
		Nodes []struct {
			Body   string
			Author actor
		}
	}
	Comments struct {
		Nodes []struct {
			URL            string
			Body           string
			Author         actor
			OriginalCommit struct{ Oid string }
		}
	}
}

// cleared reports a service clearance. A person can resolve a discussion
// while the review still reports its finding.
func (t inlineThread) cleared(author string) bool {
	if !t.IsResolved {
		return false
	}
	if strings.EqualFold(t.ResolvedBy.Name(), author) {
		return true
	}
	if len(t.Latest.Nodes) != 1 {
		return false
	}
	last := t.Latest.Nodes[0]
	if !strings.EqualFold(last.Author.Name(), author) {
		return false
	}
	head, ok := strings.CutPrefix(last.Body, "Cleared on ")
	if !ok || len(head) != 41 || head[40] != '.' {
		return false
	}
	_, err := hex.DecodeString(head[:40])
	return err == nil
}

// graphqlError is GitHub's refusal of one GraphQL operation, with the reasons
// GitHub gave. It matches errGitHubForbidden when a reason has that type.
type graphqlError struct {
	op      string
	reasons []graphqlReason
}

// graphqlReason leaves out GitHub's message, as refusal does.
type graphqlReason struct{ Type string }

// graphqlType is the form of GitHub's error types, such as RATE_LIMIT.
var graphqlType = regexp.MustCompile(`^[A-Z_]{1,40}$`)

// maxGraphQLReasons bounds the reasons in one log line.
const maxGraphQLReasons = 3

func (e *graphqlError) Error() string {
	var s strings.Builder
	s.WriteString("GitHub review thread operation failed: " + e.op)
	for i, r := range e.reasons {
		if i == maxGraphQLReasons {
			fmt.Fprintf(&s, "; and %d more", len(e.reasons)-i)
			break
		}
		typ := r.Type
		if !graphqlType.MatchString(typ) {
			typ = "no known type"
		}
		s.WriteString("; " + typ)
	}
	return s.String()
}

func (e *graphqlError) Is(target error) bool {
	return target == errGitHubForbidden && slices.ContainsFunc(e.reasons, func(r graphqlReason) bool { return r.Type == "FORBIDDEN" })
}

// graphql sends one GraphQL operation. op names it in a refusal.
func (p *CommentProxy) graphql(ctx context.Context, repo, op, query string, vars map[string]any, out any) error {
	var resp struct {
		Data   json.RawMessage
		Errors []graphqlReason
	}
	if err := p.call(ctx, repo, http.MethodPost, "/graphql", map[string]any{"query": query, "variables": vars}, &resp); err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	if len(resp.Errors) > 0 {
		return &graphqlError{op: op, reasons: resp.Errors}
	}
	if out != nil {
		return json.Unmarshal(resp.Data, out)
	}
	return nil
}

func (p *CommentProxy) threads(ctx context.Context, in inlineRequest) (map[string]inlineThread, int, error) {
	owner, name, ok := strings.Cut(in.Repository, "/")
	if !ok {
		return nil, 0, errNotAPR
	}
	vars := map[string]any{"owner": owner, "repo": name, "number": in.Number}
	threads := map[string]inlineThread{}
	count := 0
	// Four pairs of maximum-size, JSON-escaped comments fit in maxCommentAnswer.
	for page := 0; page < 500; page++ {
		var data struct {
			Repository struct {
				PullRequest struct {
					HeadRefOid    string
					ReviewThreads struct {
						Nodes    []inlineThread
						PageInfo struct {
							HasNextPage bool
							EndCursor   string
						}
					}
				}
			}
		}
		err := p.graphql(ctx, in.Repository, "list review threads", `query($owner:String!,$repo:String!,$number:Int!,$after:String){repository(owner:$owner,name:$repo){pullRequest(number:$number){headRefOid reviewThreads(first:4,after:$after){nodes{id isResolved resolvedBy{__typename login} latest:comments(last:1){nodes{body author{__typename login}}} comments(first:1){nodes{url body author{__typename login} originalCommit{oid}}}} pageInfo{hasNextPage endCursor}}}}}`, vars, &data)
		if err != nil {
			return nil, 0, err
		}
		pr := data.Repository.PullRequest
		if pr.HeadRefOid != in.Head {
			return nil, 0, errors.New("review head has changed")
		}
		for _, t := range pr.ReviewThreads.Nodes {
			if len(t.Comments.Nodes) == 0 {
				continue
			}
			root := t.Comments.Nodes[0]
			marker, _, _ := strings.Cut(root.Body, "\n")
			key, found := strings.CutPrefix(marker, inlinePrefix)
			if !found || !strings.HasSuffix(key, " -->") || !strings.EqualFold(root.Author.Name(), p.Author) {
				continue
			}
			key = strings.TrimSuffix(key, " -->")
			if existing, ok := threads[key]; !ok || existing.IsResolved || !t.IsResolved {
				threads[key] = t
			}
			if root.OriginalCommit.Oid == in.Head {
				count++
			}
		}
		if !pr.ReviewThreads.PageInfo.HasNextPage {
			return threads, count, nil
		}
		vars["after"] = pr.ReviewThreads.PageInfo.EndCursor
	}
	return nil, 0, errors.New("incomplete review thread listing")
}

type inlinePR struct {
	repository string
	number     int
}

type inlineLock struct {
	mu    sync.Mutex
	users int // holder and waiters, protected by CommentProxy.inlineMu
}

func (p *CommentProxy) lockInline(pr inlinePR) func() {
	p.inlineMu.Lock()
	if p.inlineLocks == nil {
		p.inlineLocks = make(map[inlinePR]*inlineLock)
	}
	entry := p.inlineLocks[pr]
	if entry == nil {
		entry = &inlineLock{}
		p.inlineLocks[pr] = entry
	}
	entry.users++
	p.inlineMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		p.inlineMu.Lock()
		entry.users--
		if entry.users == 0 {
			delete(p.inlineLocks, pr)
		}
		p.inlineMu.Unlock()
	}
}

func (p *CommentProxy) inline(w http.ResponseWriter, r *http.Request) {
	var in inlineRequest
	if !p.decode(w, r, "inline", &in) {
		return
	}
	if in.Number <= 0 || in.Head == "" {
		p.fail(w, "inline", in.Repository, 400, "bad_request", nil)
		return
	}
	unlock := p.lockInline(inlinePR{strings.ToLower(in.Repository), in.Number})
	defer unlock()
	ctx := r.Context()
	threads, count, err := p.threads(ctx, in)
	if err != nil {
		p.failCall(w, "inline", in.Repository, err)
		return
	}
	for key, t := range threads {
		if !slices.Contains(in.Fixed, key) || slices.Contains(in.Active, key) || t.Comments.Nodes[0].OriginalCommit.Oid == in.Head {
			continue
		}
		head := in.ClearedAt[key]
		if head == "" {
			head = in.Head
		} else if head != in.Head {
			if _, err := hex.DecodeString(head); err != nil || len(head) != 40 {
				p.fail(w, "inline", in.Repository, http.StatusBadRequest, "bad_clearance_head", nil)
				return
			}
		}
		body := "Cleared on " + head + "."
		replied := len(t.Latest.Nodes) == 1 && strings.EqualFold(t.Latest.Nodes[0].Author.Name(), p.Author) && t.Latest.Nodes[0].Body == body
		if t.IsResolved && (replied || strings.EqualFold(t.ResolvedBy.Name(), p.Author)) {
			continue
		}
		if !replied {
			err = p.graphql(ctx, in.Repository, "reply to review thread "+t.ID, `mutation($id:ID!,$body:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$id,body:$body}){comment{id}}}`, map[string]any{"id": t.ID, "body": body}, nil)
			if err != nil {
				p.failCall(w, "inline", in.Repository, err)
				return
			}
		}
		err = p.graphql(ctx, in.Repository, "resolve review thread "+t.ID, `mutation($id:ID!){resolveReviewThread(input:{threadId:$id}){thread{id}}}`, map[string]any{"id": t.ID}, nil)
		if err != nil {
			p.failCall(w, "inline", in.Repository, err)
			return
		}
	}
	var comments []map[string]any
	for _, f := range in.Findings {
		if t, ok := threads[f.Key]; count >= 25 || ok && (!t.cleared(p.Author) || t.Comments.Nodes[0].OriginalCommit.Oid == in.Head) {
			continue
		}
		body := inlinePrefix + f.Key + " -->\n" + f.Body
		if len(f.Key) != 64 || strings.ContainsAny(f.Key, "\r\n") || !validBody(body) || f.Start < 1 || f.End < f.Start {
			p.fail(w, "inline", in.Repository, 400, "bad_finding", nil)
			return
		}
		c := map[string]any{"path": f.Path, "line": f.End, "side": "RIGHT", "body": body}
		if f.Start != f.End {
			c["start_line"] = f.Start
			c["start_side"] = "RIGHT"
		}
		comments = append(comments, c)
		count++
	}
	if len(comments) > 0 {
		var out struct{ ID int64 }
		err = p.call(ctx, in.Repository, http.MethodPost, fmt.Sprintf("/pulls/%d/reviews", in.Number), map[string]any{"commit_id": in.Head, "event": "COMMENT", "body": "Review findings on changed lines.", "comments": comments}, &out)
		if err == nil {
			threads, _, err = p.threads(ctx, in)
		}
		if err != nil {
			p.failCall(w, "inline", in.Repository, err)
			return
		}
	}
	links := map[string]int64{}
	for _, key := range in.Active {
		if t, ok := threads[key]; ok {
			_, fragment, ok := strings.Cut(t.Comments.Nodes[0].URL, "#discussion_r")
			if ok {
				id, err := strconv.ParseInt(fragment, 10, 64)
				if err == nil {
					links[key] = id
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, links)
}
