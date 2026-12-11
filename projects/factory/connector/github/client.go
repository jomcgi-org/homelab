// Package github is the factory's GitHub client, shared by the connector and
// the reviewer: REST and GraphQL calls on one repository at a time, with
// installation tokens the broker mints for that repository. It finds, opens
// and updates PRs, reads reviews, review threads, check runs and statuses,
// writes check runs, enqueues PRs in the merge queue and observes their
// merge.
package github

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ErrNotFound is a 404, or a GraphQL NOT_FOUND error.
var ErrNotFound = errors.New("github: not found")

// ErrPRExists is GitHub's 422 for a second PR from the same head branch.
var ErrPRExists = errors.New("github: a pull request already exists for this branch")

// RequestNotSentError reports a failure before the API request was sent.
type RequestNotSentError struct{ Cause error }

func (e *RequestNotSentError) Error() string { return e.Cause.Error() }
func (e *RequestNotSentError) Unwrap() error { return e.Cause }

// HTTPError carries any other non-2xx answer.
type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string { return fmt.Sprintf("github: HTTP %d: %s", e.Status, e.Body) }

// Tokens supplies installation tokens per repository.
type Tokens interface {
	Token(ctx context.Context, repository string) (string, error)
	Invalidate(repository string)
}

// Client calls the GitHub API.
type Client struct {
	// ObserveQuota receives primary quota headers for the installation serving repo.
	ObserveQuota func(repo, resource string, remaining, limit int)
	// ObserveRequest, when set, is told about each answered request, so a
	// caller can count what spends its quota.
	ObserveRequest func(RequestObservation)
	// BaseURL is the REST root, https://api.github.com by default. GraphQL is
	// served at BaseURL + /graphql.
	BaseURL string
	HTTP    *http.Client
	Tokens  Tokens
	// ETags, when set, makes every REST GET conditional (etag.go).
	ETags     *ETagCache
	RateLimit *RateLimit
}

// PullRequest is the part of a PR the factory reads.
type PullRequest struct {
	Number   int
	NodeID   string
	URL      string
	State    string    // open | closed
	MergedAt time.Time // Set by MergedSince for windowed reports.
	Merged   bool
	Draft    bool
	HeadSHA  string
	HeadRef  string
	// HeadRepo is the REST head repository's full name; empty is unknown.
	HeadRepo string
	BaseRef  string
	BaseSHA  string
	Title    string
	// CreatedAt and UpdatedAt come from REST reads only; Body, Author and
	// Labels from REST reads and PullRequestDetail.
	Body      string
	Author    string
	Labels    []string
	CreatedAt time.Time
	UpdatedAt time.Time
	// MergeSHA comes from REST reads of a merged PR only.
	MergeSHA string
}

// NewPullRequest opens a PR.
type NewPullRequest struct {
	Title string
	Head  string // branch in the same repository
	Base  string
	Body  string
}

// PullRequestUpdate changes a PR; nil fields stay.
type PullRequestUpdate struct {
	Body  *string `json:"body,omitempty"`
	State *string `json:"state,omitempty"`
}

// Comparison is the base...head comparison of a branch.
type Comparison struct {
	BaseSHA  string
	BehindBy int
	AheadBy  int
	// Head fields describe the tip, including when comparison commits span pages.
	HeadSHA     string
	HeadSubject string
	HeadMessage string
}

// Review is a submitted PR review.
type Review struct {
	NodeID      string
	State       string // APPROVED | CHANGES_REQUESTED | COMMENTED | DISMISSED | PENDING
	Author      string
	CommitSHA   string
	Body        string
	SubmittedAt time.Time
}

// ReviewThread is an inline review conversation.
type ReviewThread struct {
	NodeID   string
	Resolved bool
	Outdated bool
	Path     string
	Line     int
	Comments []ReviewComment
}

// ReviewComment is one comment in a review thread.
type ReviewComment struct {
	NodeID    string
	Author    string
	Body      string
	CommitSHA string
	URL       string
}

// PullRequestDetail is a PR's state, reviews and threads.
type PullRequestDetail struct {
	LabelsComplete bool
	ReopenCount    *int
	PullRequest
	// HeadMessage is the full message of headRefOid, including git trailers.
	HeadMessage string
	// HeadTree is the git tree of headRefOid. Two heads with one tree hold
	// the same code (HOME-1519).
	HeadTree string
	// HeadParent is the only parent of headRefOid, or empty for a merge
	// commit. A head whose parent is an earlier head did not rebase.
	HeadParent     string
	MergedAt       time.Time
	MergeCommitSHA string
	PreviewSHA     string
	// MergeQueueState is the merge queue entry's state, empty when the PR is
	// not in the queue.
	MergeQueueState string
	Reviews         []Review
	Threads         []ReviewThread

	// MergeGroupSHA is the queue entry's synthetic commit, available while
	// queued. Mergeable is GitHub's MERGEABLE, CONFLICTING or UNKNOWN state.
	MergeGroupSHA string
	Mergeable     string
}

// CheckRun is a check run on a commit.
type CheckRun struct {
	ID         int64
	NodeID     string
	Name       string
	Status     string // queued | in_progress | completed
	Conclusion string // success | failure | neutral | cancelled | skipped | timed_out | action_required
	HeadSHA    string
	AppID      int64
	ExternalID string
	StartedAt  time.Time
	// CompletedAt is zero until the run completes.
	CompletedAt time.Time
	URL         string
	Title       string
	Summary     string
	Text        string
}

// ReviewStatePrefix and ReviewStateSuffix frame the reviewer's persisted state.
// Callers must authenticate the check's App and head before consuming it.
const (
	ReviewStatePrefix       = "<!-- factory-review:state v2 "
	ReviewStateSuffix       = " -->"
	MaxActivationAssessment = 4000
)

// ActivationAssessment is an independent reviewer's instruction, including the
// remaining step and its precondition. The service binds it to the reviewed head.
type ActivationAssessment struct {
	HeadSHA string `json:"headSha"`
	Text    string `json:"text"`
}

// GoalAssessment binds private feedback to the public review checkpoint.
type GoalAssessment struct {
	Head          string `json:"head"`
	Digest        string `json:"digest"`
	ReplyRevision int64  `json:"replyRevision,omitempty"`
	Issue         string `json:"-"`
}

// ReviewedGoal reads an unambiguous, current checkpoint. Its caller must
// authenticate the check's App, external ID, and head.
func ReviewedGoal(text, head, issue string) *GoalAssessment {
	var state struct {
		Goal          *GoalAssessment `json:"goal"`
		GoalKey       string          `json:"goalKey"`
		IssueDigest   string          `json:"issueDigest"`
		IssuesPending bool            `json:"issuesPending"`
		Incomplete    bool            `json:"incomplete"`
		Overflow      bool            `json:"overflow"`
	}
	if !decodeReviewState(text, &state) || state.Goal == nil ||
		state.GoalKey == "" || (issue != "" && state.GoalKey != issue) ||
		state.Goal.Head != head || state.Goal.Digest != state.IssueDigest ||
		state.IssueDigest == "" || state.IssuesPending || state.Incomplete || state.Overflow {
		return nil
	}
	state.Goal.Issue = state.GoalKey
	return state.Goal
}

func (a *ActivationAssessment) Valid(head string) bool {
	return a != nil && head != "" && a.HeadSHA == head && strings.TrimSpace(a.Text) != "" &&
		strings.TrimSpace(a.Text) != "none" && len(a.Text) <= MaxActivationAssessment
}

// ReviewedActivation reads only an unambiguous, bounded assessment for head.
// It does not establish trust in the check that carried it.
func ReviewedActivation(text, head string) *ActivationAssessment {
	var state struct {
		Activation *ActivationAssessment `json:"activation"`
	}
	if !decodeReviewState(text, &state) || !state.Activation.Valid(head) {
		return nil
	}
	return state.Activation
}

// MaxReviewRounds bounds the round record that ReviewedRounds returns.
const MaxReviewRounds = 32 << 10

// ReviewedRounds reads the reviewer's observe-only round record of head
// (HOME-1519) as raw JSON, or nil without one for that head. It does not
// establish trust in the check that carried it, and delivery never reads it.
func ReviewedRounds(text, head string) json.RawMessage {
	var state struct {
		Rounds json.RawMessage `json:"rounds"`
	}
	if !decodeReviewState(text, &state) || len(state.Rounds) == 0 || len(state.Rounds) > MaxReviewRounds {
		return nil
	}
	var r struct {
		Head string `json:"head"`
	}
	if json.Unmarshal(state.Rounds, &r) != nil || head == "" || r.Head != head {
		return nil
	}
	return state.Rounds
}

type DeferredFinding struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
}

// BlockingIDs reads actionable findings from a completed, authenticated reviewer check.
func BlockingIDs(text string) []string {
	var state struct {
		Blocking   []struct{ ID string }
		Incomplete bool
	}
	if !decodeReviewState(text, &state) || state.Incomplete {
		return nil
	}
	ids := make([]string, 0, len(state.Blocking))
	for _, f := range state.Blocking {
		ids = append(ids, f.ID)
	}
	return ids
}

func ReviewedDeferred(text string) []DeferredFinding {
	var state struct {
		Deferred []DeferredFinding `json:"deferred"`
	}
	if !decodeReviewState(text, &state) {
		return nil
	}
	return state.Deferred
}

// ReviewedFinding is a finding as the reviewer's persisted state keeps it.
type ReviewedFinding struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
}

// ReviewedBlockingFindings reads the findings that block the reviewed head,
// the medium findings deferred at the review cap (still unresolved),
// whether its human gate applies (a gate record or a human-gate finding)
// and whether the review was incomplete, from the reviewer's persisted
// state. The state's blocking list holds no advisory, optional or deferred
// finding. ok is false when the text holds no readable state. It does not
// establish trust in the check that carried it.
func ReviewedBlockingFindings(text string) (blocking, capped []ReviewedFinding, gated, incomplete, ok bool) {
	var state struct {
		Blocking   *[]ReviewedFinding `json:"blocking"`
		Capped     []ReviewedFinding  `json:"capped"`
		Gate       json.RawMessage    `json:"gate"`
		Incomplete bool               `json:"incomplete"`
	}
	if !decodeReviewState(text, &state) || state.Blocking == nil {
		return nil, nil, false, false, false
	}
	gate := strings.TrimSpace(string(state.Gate))
	gated = gate != "" && gate != "null"
	for _, list := range [][]ReviewedFinding{*state.Blocking, state.Capped} {
		for _, f := range list {
			gated = gated || isHumanGate(f.ID)
		}
	}
	return *state.Blocking, state.Capped, gated, state.Incomplete, true
}

func decodeReviewState(text string, state any) bool {
	if len(text) > 65535 || strings.Count(text, ReviewStatePrefix) != 1 {
		return false
	}
	_, rest, _ := strings.Cut(text, ReviewStatePrefix)
	encoded, _, ok := strings.Cut(rest, ReviewStateSuffix)
	if !ok {
		return false
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	return err == nil && json.Unmarshal(data, state) == nil
}

// ReviewedCap reads a reviewer check's cap reading (HOME-756): whether the
// review applied the cap, how many findings still block outside the human
// gate, and the incomplete flag. ok is false without one unambiguous state.
// It does not establish trust in the check that carried it.
func ReviewedCap(text string) (applied bool, blocking int, incomplete, ok bool) {
	if len(text) > 65535 || strings.Count(text, ReviewStatePrefix) != 1 {
		return false, 0, false, false
	}
	_, rest, _ := strings.Cut(text, ReviewStatePrefix)
	encoded, _, found := strings.Cut(rest, ReviewStateSuffix)
	if !found {
		return false, 0, false, false
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	var state struct {
		ReviewCap  string            `json:"review_cap"`
		Blocking   []json.RawMessage `json:"blocking"`
		Incomplete bool              `json:"incomplete"`
	}
	if err != nil || json.Unmarshal(data, &state) != nil {
		return false, 0, false, false
	}
	return state.ReviewCap == "applied", len(state.Blocking), state.Incomplete, true
}

// HumanGateID is the reviewer's finding ID for the human gate
// (reviewer/review/gate.go).
const HumanGateID = "human-gate"

// ReviewedBlocking reads a reviewer check's blocking findings: whether one
// is critical, whether the human gate is among them, how many others block,
// and the incomplete flag. ok is false without one unambiguous state. It
// does not establish trust in the check that carried it (HOME-566).
func ReviewedBlocking(text string) (critical, gate bool, others int, incomplete, ok bool) {
	var state struct {
		Blocking []struct {
			ID       string `json:"id"`
			Severity string `json:"severity"`
		} `json:"blocking"`
		Incomplete bool `json:"incomplete"`
	}
	if !decodeReviewState(text, &state) {
		return false, false, 0, false, false
	}
	for _, f := range state.Blocking {
		switch {
		case isHumanGate(f.ID):
			gate = true
		default:
			others++
			critical = critical || strings.EqualFold(f.Severity, "critical")
		}
	}
	return critical, gate, others, state.Incomplete, true
}

// isHumanGate matches the reviewer's isGate: a rule segment of the ID,
// after an optional "path:" prefix, starts with the human-gate ID.
func isHumanGate(id string) bool {
	parts := strings.Split(strings.ToLower(id), ":")
	if len(parts) > 1 {
		parts = parts[1:]
	}
	for _, p := range parts {
		if strings.HasPrefix(strings.TrimSpace(p), HumanGateID) {
			return true
		}
	}
	return false
}

// Status is a commit status, the latest per context.
type Status struct {
	NodeID      string
	Context     string
	State       string // success | failure | error | pending
	Creator     string
	Description string
	URL         string
	SHA         string
}

func (c *Client) base() string {
	if c.BaseURL == "" {
		return "https://api.github.com"
	}
	return strings.TrimSuffix(c.BaseURL, "/")
}

// do sends one call with the repository's token. A 401 drops the cached
// token and tries once more with a fresh one.
func (c *Client) do(ctx context.Context, repo, method, path string, body, out any) error {
	return c.send(ctx, repo, method, path, body, out, true, sendPolicy{})
}

// doUncached is do without the ETag cache, for large reads of immutable
// resources that would only crowd it.
func (c *Client) doUncached(ctx context.Context, repo, method, path string, body, out any) error {
	return c.send(ctx, repo, method, path, body, out, false, sendPolicy{})
}

type sendPolicy struct {
	before         func() error
	retryForbidden bool
}

func (c *Client) send(ctx context.Context, repo, method, path string, body, out any, cache bool, policy sendPolicy) error {
	for try := 0; ; try++ {
		if err := c.RateLimit.check(path); err != nil {
			return &RequestNotSentError{Cause: err}
		}
		if policy.before != nil {
			if err := policy.before(); err != nil {
				return err
			}
		}
		err := c.once(ctx, repo, method, path, body, out, cache)
		var h *HTTPError
		if try == 0 && errors.As(err, &h) && (h.Status == http.StatusUnauthorized || (policy.retryForbidden && h.Status == http.StatusForbidden)) {
			c.Tokens.Invalidate(repo)
			continue
		}
		return err
	}
}

func (c *Client) once(ctx context.Context, repo, method, path string, body, out any, cache bool) error {
	tok, err := c.Tokens.Token(ctx, repo)
	if err != nil {
		return &RequestNotSentError{Cause: err}
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return &RequestNotSentError{Cause: err}
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base()+path, rd)
	if err != nil {
		return &RequestNotSentError{Cause: err}
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	var cached []byte
	conditional := cache && method == http.MethodGet && c.ETags != nil
	if conditional {
		if etag, b, ok := c.ETags.get(path); ok {
			req.Header.Set("If-None-Match", etag)
			cached = b
		}
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	if err := c.RateLimit.check(path); err != nil {
		return &RequestNotSentError{Cause: err}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if c.ObserveQuota != nil {
		remaining, re := strconv.Atoi(resp.Header.Get("X-RateLimit-Remaining"))
		limit, le := strconv.Atoi(resp.Header.Get("X-RateLimit-Limit"))
		resource := resp.Header.Get("X-RateLimit-Resource")
		if re == nil && le == nil && limit > 0 && remaining >= 0 && resource != "" {
			c.ObserveQuota(repo, resource, remaining, limit)
		}
	}
	c.RateLimit.observe(req, resp, body, data)
	if c.ObserveRequest != nil {
		c.ObserveRequest(RequestObservation{
			Operation: githubOperation(req.URL.EscapedPath(), body),
			Kind:      requestKind(method, path, cache, conditional, cached != nil, resp.StatusCode),
		})
	}
	if err != nil {
		return err
	}
	status := resp.StatusCode
	if conditional {
		switch {
		case status == http.StatusNotModified && cached != nil:
			// Unchanged since the cached read; GitHub charges no rate limit.
			c.ETags.observe(true)
			data, status = cached, http.StatusOK
		case status == http.StatusOK:
			if cached != nil {
				c.ETags.observe(false)
			}
			if etag := resp.Header.Get("ETag"); etag != "" {
				c.ETags.put(path, etag, data)
			}
		}
	}
	switch {
	case status == http.StatusNotFound:
		return ErrNotFound
	case status == http.StatusUnprocessableEntity && bytes.Contains(data, []byte("already exists")):
		return ErrPRExists
	case status < 200 || status > 299:
		return &HTTPError{Status: status, Body: truncate(string(data), 300)}
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

func repoPath(repo string) string {
	owner, name, _ := strings.Cut(repo, "/")
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
}

type restPull struct {
	Number    int        `json:"number"`
	NodeID    string     `json:"node_id"`
	HTMLURL   string     `json:"html_url"`
	State     string     `json:"state"`
	Draft     bool       `json:"draft"`
	Title     string     `json:"title"`
	Body      *string    `json:"body"`
	MergedAt  *string    `json:"merged_at"`
	MergeSHA  *string    `json:"merge_commit_sha"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt *time.Time `json:"updated_at"`
	Merged    bool       `json:"merged"`
	User      login      `json:"user"`
	Labels    []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Head struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"base"`
}

func (p restPull) pr() *PullRequest {
	pr := &PullRequest{
		Number: p.Number, NodeID: p.NodeID, URL: p.HTMLURL, State: p.State, Draft: p.Draft, Title: p.Title,
		Merged: p.Merged || p.MergedAt != nil, HeadSHA: p.Head.SHA, HeadRef: p.Head.Ref, BaseRef: p.Base.Ref, BaseSHA: p.Base.SHA,
		Author: p.User.Login, CreatedAt: p.CreatedAt,
	}
	if p.Body != nil {
		pr.Body = *p.Body
	}
	if p.Head.Repo != nil {
		pr.HeadRepo = p.Head.Repo.FullName
	}
	if p.MergeSHA != nil && pr.Merged {
		pr.MergeSHA = *p.MergeSHA
	}
	if p.UpdatedAt != nil {
		pr.UpdatedAt = *p.UpdatedAt
	}
	for _, l := range p.Labels {
		pr.Labels = append(pr.Labels, l.Name)
	}
	return pr
}

// FindPullRequest returns the PR whose head is branch in repo, or nil. An
// open PR wins; otherwise the newest merged, then the newest closed one.
func (c *Client) FindPullRequest(ctx context.Context, repo, branch string) (*PullRequest, error) {
	owner, _, _ := strings.Cut(repo, "/")
	q := url.Values{"head": {owner + ":" + branch}, "state": {"all"}, "per_page": {"100"}}
	var pulls []restPull
	if err := c.do(ctx, repo, http.MethodGet, repoPath(repo)+"/pulls?"+q.Encode(), nil, &pulls); err != nil {
		return nil, err
	}
	var best *PullRequest
	rank := func(p *PullRequest) int {
		switch {
		case p.State == "open":
			return 2
		case p.Merged:
			return 1
		}
		return 0
	}
	for _, rp := range pulls {
		p := rp.pr()
		if p.HeadRef != branch {
			continue
		}
		if best == nil || rank(p) > rank(best) || (rank(p) == rank(best) && p.Number > best.Number) {
			best = p
		}
	}
	return best, nil
}

// CreatePullRequest opens a PR. A PR that already exists for the head is
// ErrPRExists; the caller finds it instead.
func (c *Client) CreatePullRequest(ctx context.Context, repo string, n NewPullRequest) (*PullRequest, error) {
	var out restPull
	body := map[string]any{"title": n.Title, "head": n.Head, "base": n.Base, "body": n.Body, "maintainer_can_modify": false}
	if err := c.do(ctx, repo, http.MethodPost, repoPath(repo)+"/pulls", body, &out); err != nil {
		return nil, err
	}
	return out.pr(), nil
}

// UpdatePullRequest edits a PR's body or state.
func (c *Client) UpdatePullRequest(ctx context.Context, repo string, number int, u PullRequestUpdate) (*PullRequest, error) {
	var out restPull
	if err := c.do(ctx, repo, http.MethodPatch, repoPath(repo)+"/pulls/"+strconv.Itoa(number), u, &out); err != nil {
		return nil, err
	}
	return out.pr(), nil
}

// CloseStoppedPullRequest rechecks eligibility and writer ownership before
// each PATCH, including a retry after credential refresh.
func (c *Client) CloseStoppedPullRequest(ctx context.Context, repo string, number int, before func() error) error {
	closed := "closed"
	return c.send(ctx, repo, http.MethodPatch, repoPath(repo)+"/pulls/"+strconv.Itoa(number),
		PullRequestUpdate{State: &closed}, nil, false, sendPolicy{before: before})
}

// Compare reports how far head is ahead of base. A missing branch is
// ErrNotFound.
func (c *Client) Compare(ctx context.Context, repo, base, head string) (*Comparison, error) {
	return c.CompareWithAttempts(ctx, repo, base, head, nil)
}

// CompareWithAttempts calls before for each send, including credential retries.
func (c *Client) CompareWithAttempts(ctx context.Context, repo, base, head string, before func() error) (*Comparison, error) {
	var out struct {
		BaseCommit struct {
			SHA string `json:"sha"`
		} `json:"base_commit"`
		BehindBy int `json:"behind_by"`
		AheadBy  int `json:"ahead_by"`
		Commits  []struct {
			SHA    string `json:"sha"`
			Commit struct {
				Message string `json:"message"`
			} `json:"commit"`
		} `json:"commits"`
	}
	// Without pagination GitHub includes the newest commit last even when
	// it limits the comparison to 250 commits. Page one has no such guarantee.
	path := repoPath(repo) + "/compare/" + url.PathEscape(base) + "..." + url.PathEscape(head)
	if err := c.send(ctx, repo, http.MethodGet, path, nil, &out, true, sendPolicy{before: before, retryForbidden: before != nil}); err != nil {
		return nil, err
	}
	cmp := &Comparison{BaseSHA: out.BaseCommit.SHA, BehindBy: out.BehindBy, AheadBy: out.AheadBy}
	if n := len(out.Commits); n > 0 {
		last := out.Commits[n-1]
		cmp.HeadSHA = last.SHA
		cmp.HeadMessage = last.Commit.Message
	}
	cmp.HeadSubject, _, _ = strings.Cut(cmp.HeadMessage, "\n")
	return cmp, nil
}

// CheckRuns lists the latest check run per name on a commit.
func (c *Client) CheckRuns(ctx context.Context, repo, sha string) ([]CheckRun, error) {
	return c.ListCheckRuns(ctx, repo, sha, CheckRunFilter{})
}

// Statuses lists the latest commit status per context. It reads the list
// endpoint, newest first, and keeps each context's first entry: the combined
// /commits/{sha}/status endpoint omits each status's creator, so a check
// bound to a statusCreator could never match it. Statuses past the first
// 100 are not read.
func (c *Client) Statuses(ctx context.Context, repo, sha string) ([]Status, error) {
	path := repoPath(repo) + "/commits/" + url.PathEscape(sha) + "/statuses?per_page=100"
	var out []commitStatus
	if err := c.do(ctx, repo, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	sts := make([]Status, 0, len(out))
	seen := make(map[string]bool, len(out))
	for _, s := range out {
		if seen[s.Context] {
			continue // an older status for a context already listed
		}
		seen[s.Context] = true
		sts = append(sts, Status{
			NodeID: s.NodeID, Context: s.Context, State: s.State, Creator: s.Creator.Login,
			Description: s.Description, URL: s.TargetURL, SHA: sha,
		})
	}
	return sts, nil
}

type commitStatus struct {
	NodeID      string `json:"node_id"`
	Context     string `json:"context"`
	State       string `json:"state"`
	Description string `json:"description"`
	TargetURL   string `json:"target_url"`
	Creator     struct {
		Login string `json:"login"`
	} `json:"creator"`
}

// StatusFrom reads newest first until the requested creator and context match.
func (c *Client) StatusFrom(ctx context.Context, repo, sha, name, creator string, retryForbidden bool, before func(int) error) (string, error) {
	status, err := c.StatusDetailFrom(ctx, repo, sha, name, creator, retryForbidden, before)
	return status.State, err
}

func (c *Client) StatusDetailFrom(ctx context.Context, repo, sha, name, creator string, retryForbidden bool, before func(int) error) (Status, error) {
	for page := 1; ; page++ {
		var out []commitStatus
		path := fmt.Sprintf("%s/commits/%s/statuses?per_page=100&page=%d", repoPath(repo), url.PathEscape(sha), page)
		err := c.send(ctx, repo, http.MethodGet, path, nil, &out, true, sendPolicy{before: func() error { return before(page) }, retryForbidden: retryForbidden})
		if err != nil {
			return Status{}, err
		}
		for _, s := range out {
			if s.Context == name && strings.EqualFold(s.Creator.Login, creator) {
				return Status{Context: s.Context, State: s.State, Creator: s.Creator.Login, SHA: sha, URL: s.TargetURL}, nil
			}
		}
		if len(out) < 100 {
			return Status{}, nil
		}
	}
}

type gqlError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

func (c *Client) graphql(ctx context.Context, repo, query string, vars map[string]any, out any) error {
	return c.graphqlWithPolicy(ctx, repo, query, vars, out, sendPolicy{})
}

func (c *Client) graphqlWithPolicy(ctx context.Context, repo, query string, vars map[string]any, out any, policy sendPolicy) error {
	var body json.RawMessage
	if err := c.send(ctx, repo, http.MethodPost, "/graphql", map[string]any{"query": query, "variables": vars}, &body, false, policy); err != nil {
		return err
	}
	return decodeGraphQLResponse(body, out)
}

// Keep the first reported error across repeated errors members.
type gqlResponseErrors []gqlError

func (errs *gqlResponseErrors) UnmarshalJSON(raw []byte) error {
	var entries []gqlError
	if err := json.Unmarshal(raw, &entries); err != nil {
		return err
	}
	if len(*errs) == 0 {
		*errs = entries
	}
	return nil
}

func decodeGraphQLResponse(body []byte, out any) error {
	var resp struct {
		Data   json.RawMessage   `json:"data"`
		Errors gqlResponseErrors `json:"errors"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return err
	}
	if len(resp.Errors) > 0 {
		e := resp.Errors[0]
		if e.Type == "NOT_FOUND" {
			return fmt.Errorf("%w: %s", ErrNotFound, e.Message)
		}
		return fmt.Errorf("github: graphql %s: %s", e.Type, e.Message)
	}
	if len(resp.Data) == 0 || bytes.Equal(resp.Data, []byte("null")) {
		return errors.New("github: graphql response missing data")
	}
	return json.Unmarshal(resp.Data, out)
}

const pullRequestQuery = `query PullRequestDetail($owner: String!, $name: String!, $number: Int!, $limited: [ID!]!) {
  limited: nodes(ids: $limited) {
    ... on PullRequestReview { id state body submittedAt author { login } commit { oid } pullRequest { id } }
  }
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      id number url state merged mergedAt isDraft title body headRefOid headRefName headRepository { nameWithOwner } baseRefName baseRefOid mergeable
      author { __typename login }
      reopenEvents: timelineItems(last: 1, itemTypes: [REOPENED_EVENT]) { totalCount }
      mergeCommit { oid }
      potentialMergeCommit { oid parents(first: 2) { nodes { oid } } }
      commits(last: 1) { nodes { commit { oid message tree { oid } parents(first: 2) { nodes { oid } } } } }
      mergeQueueEntry { state headCommit { oid } }
      labels(first: 100) { nodes { name } pageInfo { hasNextPage } }
      reviews(last: 100) {
        nodes { id state body submittedAt author { login } commit { oid } }
      }
      reviewThreads(last: 100) {
        nodes {
          id isResolved isOutdated path line
          comments(first: 50) { nodes { id body url author { login } commit { oid } } }
        }
      }
    }
  }
}`

type login struct {
	Type  string `json:"__typename"`
	Login string `json:"login"`
}

type oid struct {
	OID string `json:"oid"`
}

// PullRequestDetail reads a PR's state, merge queue entry, labels, reviews
// and review threads with GraphQL.
func (c *Client) PullRequestDetail(ctx context.Context, repo string, number int) (*PullRequestDetail, error) {
	return c.PullRequestDetailWithReviews(ctx, repo, number, nil, false, nil)
}

func (c *Client) PullRequestDetailWithReviews(ctx context.Context, repo string, number int, limited []string, retryForbidden bool, before func() error) (*PullRequestDetail, error) {
	if (len(limited) > 0 || retryForbidden) && before == nil {
		return nil, errors.New("targeted review read requires an attempt callback")
	}
	owner, name, _ := strings.Cut(repo, "/")
	type reviewNode struct {
		ID          string     `json:"id"`
		State       string     `json:"state"`
		Body        string     `json:"body"`
		SubmittedAt *time.Time `json:"submittedAt"`
		Author      *login     `json:"author"`
		Commit      *oid       `json:"commit"`
		PullRequest *struct{ ID string }
	}
	if limited == nil {
		limited = []string{}
	}
	var out struct {
		Limited    []reviewNode
		Repository struct {
			PullRequest *struct {
				ID             string     `json:"id"`
				Number         int        `json:"number"`
				URL            string     `json:"url"`
				State          string     `json:"state"`
				Merged         bool       `json:"merged"`
				MergedAt       *time.Time `json:"mergedAt"`
				IsDraft        bool       `json:"isDraft"`
				Title          string     `json:"title"`
				Body           string     `json:"body"`
				HeadRefOid     string     `json:"headRefOid"`
				HeadRepository struct {
					NameWithOwner string `json:"nameWithOwner"`
				} `json:"headRepository"`
				HeadRefName          string `json:"headRefName"`
				BaseRefName          string `json:"baseRefName"`
				BaseRefOid           string `json:"baseRefOid"`
				Mergeable            string `json:"mergeable"`
				Author               *login `json:"author"`
				PotentialMergeCommit *struct {
					OID     string
					Parents struct{ Nodes []oid }
				}
				ReopenEvents struct {
					TotalCount *int `json:"totalCount"`
				} `json:"reopenEvents"`
				MergeCommit     *oid `json:"mergeCommit"`
				MergeQueueEntry *struct {
					State      string `json:"state"`
					HeadCommit *oid   `json:"headCommit"`
				} `json:"mergeQueueEntry"`
				Commits struct {
					Nodes []struct {
						Commit struct {
							OID     string `json:"oid"`
							Message string `json:"message"`
							Tree    oid    `json:"tree"`
							Parents struct {
								Nodes []oid `json:"nodes"`
							} `json:"parents"`
						} `json:"commit"`
					} `json:"nodes"`
				} `json:"commits"`
				Labels struct {
					PageInfo struct {
						HasNextPage *bool `json:"hasNextPage"`
					} `json:"pageInfo"`
					Nodes []struct {
						Name string `json:"name"`
					} `json:"nodes"`
				} `json:"labels"`
				Reviews struct {
					Nodes []reviewNode `json:"nodes"`
				} `json:"reviews"`
				ReviewThreads struct {
					Nodes []struct {
						ID         string `json:"id"`
						IsResolved bool   `json:"isResolved"`
						IsOutdated bool   `json:"isOutdated"`
						Path       string `json:"path"`
						Line       *int   `json:"line"`
						Comments   struct {
							Nodes []struct {
								ID     string `json:"id"`
								Body   string `json:"body"`
								URL    string `json:"url"`
								Author *login `json:"author"`
								Commit *oid   `json:"commit"`
							} `json:"nodes"`
						} `json:"comments"`
					} `json:"nodes"`
				} `json:"reviewThreads"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := c.graphqlWithPolicy(ctx, repo, pullRequestQuery, map[string]any{"owner": owner, "name": name, "number": number, "limited": limited}, &out, sendPolicy{before: before, retryForbidden: retryForbidden}); err != nil {
		return nil, err
	}
	p := out.Repository.PullRequest
	if p == nil {
		return nil, ErrNotFound
	}
	d := &PullRequestDetail{PullRequest: PullRequest{
		Number: p.Number, NodeID: p.ID, URL: p.URL, State: strings.ToLower(p.State), Merged: p.Merged,
		HeadRepo: p.HeadRepository.NameWithOwner, Draft: p.IsDraft, Title: p.Title, Body: p.Body, HeadSHA: p.HeadRefOid, HeadRef: p.HeadRefName, BaseRef: p.BaseRefName, BaseSHA: p.BaseRefOid,
	}}
	d.LabelsComplete = p.Labels.PageInfo.HasNextPage != nil && !*p.Labels.PageInfo.HasNextPage
	d.ReopenCount = p.ReopenEvents.TotalCount
	d.Mergeable = p.Mergeable
	if p.Author != nil {
		d.Author = p.Author.Login
		if p.Author.Type == "Bot" {
			d.Author = strings.TrimSuffix(d.Author, "[bot]") + "[bot]"
		}
	}
	if n := p.Commits.Nodes; len(n) == 1 && n[0].Commit.OID == p.HeadRefOid {
		d.HeadMessage, d.HeadTree = n[0].Commit.Message, n[0].Commit.Tree.OID
		if p := n[0].Commit.Parents.Nodes; len(p) == 1 {
			d.HeadParent = p[0].OID
		}
	}
	if d.State == "merged" {
		d.State, d.Merged = "closed", true
	}
	if p.MergedAt != nil {
		d.MergedAt = *p.MergedAt
	}
	if preview := p.PotentialMergeCommit; preview != nil && len(preview.Parents.Nodes) == 2 && preview.Parents.Nodes[0].OID == d.BaseSHA && preview.Parents.Nodes[1].OID == d.HeadSHA {
		d.PreviewSHA = preview.OID
	}
	if p.MergeCommit != nil {
		d.MergeCommitSHA = p.MergeCommit.OID
	}
	if p.MergeQueueEntry != nil {
		d.MergeQueueState = p.MergeQueueEntry.State
		if p.MergeQueueEntry.HeadCommit != nil {
			d.MergeGroupSHA = p.MergeQueueEntry.HeadCommit.OID
		}
	}
	for _, l := range p.Labels.Nodes {
		d.Labels = append(d.Labels, l.Name)
	}
	seen := make(map[string]bool)
	for _, r := range p.Reviews.Nodes {
		seen[r.ID] = true
	}
	for _, r := range out.Limited {
		if r.PullRequest != nil && r.PullRequest.ID == p.ID && r.State == "CHANGES_REQUESTED" && !seen[r.ID] {
			p.Reviews.Nodes = append(p.Reviews.Nodes, r)
		}
	}
	for _, r := range p.Reviews.Nodes {
		rv := Review{NodeID: r.ID, State: r.State, Body: r.Body}
		if r.Author != nil {
			rv.Author = r.Author.Login
		}
		if r.Commit != nil {
			rv.CommitSHA = r.Commit.OID
		}
		if r.SubmittedAt != nil {
			rv.SubmittedAt = *r.SubmittedAt
		}
		d.Reviews = append(d.Reviews, rv)
	}
	sort.SliceStable(d.Reviews, func(i, j int) bool { return d.Reviews[i].SubmittedAt.Before(d.Reviews[j].SubmittedAt) })
	for _, t := range p.ReviewThreads.Nodes {
		th := ReviewThread{NodeID: t.ID, Resolved: t.IsResolved, Outdated: t.IsOutdated, Path: t.Path}
		if t.Line != nil {
			th.Line = *t.Line
		}
		for _, cm := range t.Comments.Nodes {
			rc := ReviewComment{NodeID: cm.ID, Body: cm.Body, URL: cm.URL}
			if cm.Author != nil {
				rc.Author = cm.Author.Login
			}
			if cm.Commit != nil {
				rc.CommitSHA = cm.Commit.OID
			}
			th.Comments = append(th.Comments, rc)
		}
		d.Threads = append(d.Threads, th)
	}
	return d, nil
}

const enqueueMutation = `mutation EnqueuePullRequest($id: ID!, $head: GitObjectID!) {
  enqueuePullRequest(input: {pullRequestId: $id, expectedHeadOid: $head}) {
    mergeQueueEntry { state }
  }
}`

// EnqueueReviewedPullRequest checks the destination immediately before the
// head-conditional mutation. GitHub can still retarget the PR between requests.
func (c *Client) EnqueueReviewedPullRequest(ctx context.Context, repo, nodeID, headSHA, baseBranch string) (string, error) {
	if baseBranch != "main" {
		return "", errors.New("github: connector enqueue requires a main binding")
	}
	const query = `query EnqueueBase($id: ID!) { node(id: $id) { ... on PullRequest { baseRefName } } }`
	var out struct {
		Node struct {
			BaseRefName string
		}
	}
	if err := c.graphql(ctx, repo, query, map[string]any{"id": nodeID}, &out); err != nil {
		return "", err
	}
	if out.Node.BaseRefName != baseBranch {
		return "", errors.New("github: pull request no longer targets the reviewed base")
	}
	return c.EnqueuePullRequest(ctx, repo, nodeID, headSHA)
}

// EnqueuePullRequest adds a PR to the merge queue, only while its head is
// headSHA, and returns the entry's state.
func (c *Client) EnqueuePullRequest(ctx context.Context, repo, nodeID, headSHA string) (string, error) {
	var out struct {
		EnqueuePullRequest struct {
			MergeQueueEntry *struct {
				State string `json:"state"`
			} `json:"mergeQueueEntry"`
		} `json:"enqueuePullRequest"`
	}
	if err := c.graphql(ctx, repo, enqueueMutation, map[string]any{"id": nodeID, "head": headSHA}, &out); err != nil {
		return "", err
	}
	if e := out.EnqueuePullRequest.MergeQueueEntry; e != nil {
		return e.State, nil
	}
	return "", errors.New("github: enqueuePullRequest returned no merge queue entry")
}

const dequeueMutation = `mutation DequeuePullRequest($id: ID!) {
  dequeuePullRequest(input: {id: $id}) { mergeQueueEntry { state } }
}`

// DequeuePullRequest removes a PR from the merge queue.
func (c *Client) DequeuePullRequest(ctx context.Context, repo, nodeID string) error {
	var out json.RawMessage
	return c.graphql(ctx, repo, dequeueMutation, map[string]any{"id": nodeID}, &out)
}

// MergeQueueRemoval is a PR's latest RemovedFromMergeQueueEvent. GitHub
// sets Reason to strings such as failed_checks, merge_conflict,
// invalid_merge_commit, manual and merged.
type MergeQueueRemoval struct {
	Reason string
	At     time.Time
}

const removalQuery = `query MergeQueueRemoval($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      timelineItems(last: 1, itemTypes: [REMOVED_FROM_MERGE_QUEUE_EVENT]) {
        nodes { ... on RemovedFromMergeQueueEvent { reason createdAt } }
      }
    }
  }
}`

// MergeQueueRemoval returns the PR's latest merge queue removal, or nil
// when the queue never removed it.
func (c *Client) MergeQueueRemoval(ctx context.Context, repo string, number int) (*MergeQueueRemoval, error) {
	owner, name, _ := strings.Cut(repo, "/")
	var out struct {
		Repository struct {
			PullRequest *struct {
				TimelineItems struct {
					Nodes []struct {
						Reason    string    `json:"reason"`
						CreatedAt time.Time `json:"createdAt"`
					} `json:"nodes"`
				} `json:"timelineItems"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := c.graphql(ctx, repo, removalQuery, map[string]any{"owner": owner, "name": name, "number": number}, &out); err != nil {
		return nil, err
	}
	pr := out.Repository.PullRequest
	if pr == nil {
		return nil, fmt.Errorf("%w: pull request %s#%d", ErrNotFound, repo, number)
	}
	nodes := pr.TimelineItems.Nodes
	if len(nodes) == 0 {
		return nil, nil
	}
	n := nodes[len(nodes)-1]
	return &MergeQueueRemoval{Reason: n.Reason, At: n.CreatedAt}, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// ActivationTrailer accepts one Activation entry, with git's indented
// continuation lines, as the last entry of the final trailer block. Prose,
// empty values and duplicates do not establish the agent's decision.
func ActivationTrailer(message string) (string, bool) {
	message = strings.TrimSpace(strings.ReplaceAll(message, "\r\n", "\n"))
	i := strings.LastIndex(message, "\n\n")
	if i < 0 {
		return "", false
	}
	var entries [][]string
	for _, line := range strings.Split(message[i+2:], "\n") {
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			if len(entries) == 0 || strings.HasPrefix(strings.TrimSpace(line), "Activation:") {
				return "", false
			}
			entries[len(entries)-1] = append(entries[len(entries)-1], line)
			continue
		}
		if !trailerRE.MatchString(line) {
			return "", false // prose: the final paragraph is no trailer block
		}
		entries = append(entries, []string{line})
	}
	for _, entry := range entries[:len(entries)-1] {
		if strings.HasPrefix(entry[0], "Activation:") {
			return "", false
		}
	}
	last := entries[len(entries)-1]
	value, ok := strings.CutPrefix(last[0], "Activation:")
	if !ok || strings.TrimSpace(value) == "" {
		return "", false
	}
	value = strings.TrimSpace(value)
	for _, line := range last[1:] {
		value += " " + strings.TrimSpace(line)
	}
	if beforeMergeRE.MatchString(value) {
		return "", false
	}
	return value, true
}

var beforeMergeRE = regexp.MustCompile(`(?i)\b(?:before\s+(?:(?:this|the)\s+(?:pr|change)\s+(?:is\s+)?)?merg(?:e|ing|es|ed)|pre[- ]merge|prior to merg(?:e|ing))\b`)

var trailerRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*:`)

// RequestObservation is one answered GitHub request. Operation names the
// endpoint without repository names or IDs; Kind says what it cost.
type RequestObservation struct {
	Operation string
	// Kind is one of: not_modified (a 304, free), changed (a conditional
	// read with a new body), first_read (a cacheable read with no cached
	// ETag: after a restart or an eviction), uncached (a read that skips
	// the cache), write, graphql (the GraphQL budget, including GraphQL
	// errors in a 200) or error (any other status of 300 or more; a 401
	// costs no quota).
	Kind string
}

func requestKind(method, path string, cache, conditional, cached bool, status int) string {
	switch {
	case status == http.StatusNotModified && cached:
		return "not_modified"
	case status >= 300:
		return "error"
	case path == "/graphql":
		return "graphql"
	case method != http.MethodGet:
		return "write"
	case !cache:
		return "uncached"
	case conditional && cached:
		return "changed"
	case conditional:
		return "first_read"
	}
	return "uncached"
}

// These patterns mirror the secret and internal-marker rules in
// bazel/tools/ci/pr_content_scan.py. For a title, discard the entire
// subject on a match so surrounding context cannot disclose more details.
var privateSubject = regexp.MustCompile(strings.Join([]string{
	`gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{40,}`,
	`(?:AKIA|ASIA)[A-Z0-9]{16}|-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----`,
	`\.svc\.cluster\.local|op:` + `//|vaults/[\pL\pN_-]+/items/`,
	`\b(?:10\.\d{1,3}|172\.(?:1[6-9]|2\d|3[01])|192\.168)(?:\.\d{1,3}){2}\b`,
	`\b(?:node|brick)-\d+\b|\bs3:` + `//`,
	`[\pL\pN_-]+\.internal\b`,
	`\b[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)*_(?:TOKEN|SECRET|PASSWORD|PASSPHRASE|API_KEY|PRIVATE_KEY)[ \t]*[=:][ \t]*\S`,
}, "|"))

// PrivateSubject reports whether publishing the subject could expose private data.
func PrivateSubject(subject string) bool { return privateSubject.MatchString(subject) }

// RegressionRows selects complete public claims for both the PR and the goal reviewer.
func RegressionRows(message string) string {
	const budget = 4000
	var rows strings.Builder
	for line := range strings.SplitSeq(message, "\n") {
		value, ok := strings.CutPrefix(line, "Regression: ")
		if !ok || len(value) > 1024 || PrivateSubject(value) {
			continue
		}
		fields := strings.Split(value, "|")
		if len(fields) != 3 || slices.ContainsFunc(fields, func(s string) bool { return strings.TrimSpace(s) == "" }) {
			continue
		}
		if rows.Len() > 0 {
			if rows.Len()+1+len(value) > budget {
				break
			}
			rows.WriteByte('\n')
		}
		rows.WriteString(value)
	}
	return rows.String()
}
