package review

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
)

const (
	defaultGitHubAPIBaseURL  = "https://api.github.com"
	defaultReviewerTokenPath = "/github/reviewer-token"
	tokenRefreshMargin       = 15 * time.Minute
	maxHTTPBodyBytes         = 4 << 20

	// maxBlobBytes is the largest blob that factory-artifacts takes
	// (DefaultMaxBlobBytes in ../../artifacts/server). The base.bundle of a turn
	// is the whole tree of the repository, about 16 MB for homelab.
	maxBlobBytes = 64 << 20
)

// BrokerTokenSource fetches short-lived repository-scoped Reviewer App tokens
// from factory-review-broker using a projected ServiceAccount JWT (HOME-294-1).
type BrokerTokenSource struct {
	BaseURL    string
	TokenPath  string
	BearerFile string
	HTTPClient *http.Client
	Now        func() time.Time

	mu    sync.Mutex
	cache map[string]cachedBrokerToken
}

type cachedBrokerToken struct {
	token     string
	expiresAt time.Time
}

// Token returns a valid installation token for repository ("owner/repo").
func (s *BrokerTokenSource) Token(ctx context.Context, repository string) (string, error) {
	if strings.TrimSpace(s.BaseURL) == "" {
		return "", errors.New("review broker URL not configured")
	}
	key := strings.ToLower(strings.TrimSpace(repository))
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}

	s.mu.Lock()
	if c, ok := s.cache[key]; ok && c.expiresAt.Sub(now()) > tokenRefreshMargin {
		s.mu.Unlock()
		return c.token, nil
	}
	s.mu.Unlock()

	p := strings.TrimSpace(s.TokenPath)
	if p == "" {
		p = defaultReviewerTokenPath
	}
	u := strings.TrimRight(s.BaseURL, "/") + p + "?" + url.Values{"repository": {repository}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(s.BearerFile) != "" {
		raw, err := os.ReadFile(s.BearerFile)
		if err != nil {
			return "", fmt.Errorf("read review broker bearer token: %w", err)
		}
		if tok := strings.TrimSpace(string(raw)); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	hc := s.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch reviewer token: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("review broker HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("decode review broker token: %w", err)
	}
	if strings.TrimSpace(out.Token) == "" {
		return "", errors.New("review broker returned empty token")
	}
	if out.ExpiresAt.IsZero() {
		out.ExpiresAt = now().Add(30 * time.Minute)
	}

	s.mu.Lock()
	if s.cache == nil {
		s.cache = map[string]cachedBrokerToken{}
	}
	s.cache[key] = cachedBrokerToken{token: out.Token, expiresAt: out.ExpiresAt}
	s.mu.Unlock()
	return out.Token, nil
}

// HTTPGitHubClient implements both GitHubReader and GitHubWriter using a
// scoped TokenSource (factory-review-broker). When CommentProxyURL is set,
// UpsertReviewComment routes PR conversation comment lookup, creation, and
// updates through factory-review-broker's CommentProxy (/github/reviewer-comments)
// so the comment write token never leaves the broker (HOME-294-1).
type HTTPGitHubClient struct {
	BaseURL         string
	Tokens          TokenSource
	CommentProxyURL string
	// LineCommentURL is /github/reviewer-review-comments of the same broker.
	LineCommentURL         string
	CommentProxyBearerFile string
	HTTPClient             *http.Client
}

func (c *HTTPGitHubClient) baseURL() string {
	if u := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/"); u != "" {
		return u
	}
	return defaultGitHubAPIBaseURL
}

func (c *HTTPGitHubClient) client() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 30 * time.Second}
}

const maxGitHubPages = 50

func (c *HTTPGitHubClient) do(ctx context.Context, owner, repo, method, relPath string, reqBody any, respOut any) error {
	_, err := c.doWithHeaders(ctx, owner, repo, method, relPath, reqBody, respOut)
	return err
}

func (c *HTTPGitHubClient) doWithHeaders(ctx context.Context, owner, repo, method, target string, reqBody any, respOut any) (http.Header, error) {
	var bodyReader io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return nil, err
		}
		bodyReader = bytes.NewReader(b)
	}
	fullURL := target
	if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
		fullURL = c.baseURL() + target
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Tokens != nil {
		tok, err := c.Tokens.Token(ctx, owner+"/"+repo)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil {
		return nil, err
	}
	if err := conflict.WrapHTTPStatus(resp.StatusCode, "github "+method+" "+target, strings.TrimSpace(string(raw))); err != nil {
		return nil, err
	}
	if respOut != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, respOut); err != nil {
			return nil, fmt.Errorf("decode github response %s: %w", target, err)
		}
	}
	return resp.Header, nil
}

// parseNextLink extracts the rel="next" URL from an HTTP Link header, rejecting
// cross-origin redirects so pagination never leaks bearer tokens off-host.
func parseNextLink(linkHeader, baseURL string) string {
	if strings.TrimSpace(linkHeader) == "" {
		return ""
	}
	baseParsed, _ := url.Parse(baseURL)
	for _, part := range strings.Split(linkHeader, ",") {
		part = strings.TrimSpace(part)
		if !strings.Contains(part, `rel="next"`) {
			continue
		}
		start := strings.IndexByte(part, '<')
		end := strings.IndexByte(part, '>')
		if start < 0 || end <= start+1 {
			continue
		}
		nextRaw := strings.TrimSpace(part[start+1 : end])
		nextParsed, err := url.Parse(nextRaw)
		if err != nil {
			continue
		}
		if baseParsed != nil && nextParsed.IsAbs() && !strings.EqualFold(nextParsed.Host, baseParsed.Host) {
			continue
		}
		return nextRaw
	}
	return ""
}

// GetPullRequest rereads authoritative PR state directly from GitHub.
func (c *HTTPGitHubClient) GetPullRequest(ctx context.Context, owner, repo string, prNumber int) (*PullRequest, error) {
	var wire struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
		Body   string `json:"body"`
		State  string `json:"state"`
		Merged bool   `json:"merged"`
		Draft  bool   `json:"draft"`
		User   struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"user"`
		Base struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"base"`
		Head struct {
			Ref  string `json:"ref"`
			SHA  string `json:"sha"`
			Repo struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"head"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
		UpdatedAt time.Time `json:"updated_at"`
	}
	p := fmt.Sprintf("/repos/%s/%s/pulls/%d", url.PathEscape(owner), url.PathEscape(repo), prNumber)
	if err := c.do(ctx, owner, repo, http.MethodGet, p, nil, &wire); err != nil {
		return nil, err
	}
	state := wire.State
	if wire.Merged {
		state = "merged"
	}
	labels := make([]string, 0, len(wire.Labels))
	for _, l := range wire.Labels {
		labels = append(labels, l.Name)
	}
	authorApp := ""
	if strings.EqualFold(wire.User.Type, "Bot") || strings.HasSuffix(wire.User.Login, "[bot]") {
		authorApp = wire.User.Login
	}
	return &PullRequest{
		Number:    wire.Number,
		Title:     wire.Title,
		Body:      wire.Body,
		State:     state,
		Draft:     wire.Draft,
		Author:    wire.User.Login,
		AuthorApp: authorApp,
		BaseRef:   wire.Base.Ref,
		BaseSHA:   wire.Base.SHA,
		HeadRef:   wire.Head.Ref,
		HeadSHA:   wire.Head.SHA,
		HeadRepo:  wire.Head.Repo.FullName,
		Labels:    labels,
		UpdatedAt: wire.UpdatedAt,
	}, nil
}

// ListPullRequestFiles lists all changed files for a PR across pages.
func (c *HTTPGitHubClient) ListPullRequestFiles(ctx context.Context, owner, repo string, prNumber int) ([]PullRequestFile, error) {
	type fileWire struct {
		Filename         string `json:"filename"`
		PreviousFilename string `json:"previous_filename"`
		Status           string `json:"status"`
		Additions        int    `json:"additions"`
		Deletions        int    `json:"deletions"`
		SHA              string `json:"sha"`
		Patch            string `json:"patch"`
	}
	next := fmt.Sprintf("/repos/%s/%s/pulls/%d/files?per_page=100", url.PathEscape(owner), url.PathEscape(repo), prNumber)
	var out []PullRequestFile
	for page := 0; page < maxGitHubPages && next != ""; page++ {
		var wire []fileWire
		hdr, err := c.doWithHeaders(ctx, owner, repo, http.MethodGet, next, nil, &wire)
		if err != nil {
			return nil, err
		}
		for _, f := range wire {
			out = append(out, PullRequestFile{
				Path:         f.Filename,
				PreviousPath: f.PreviousFilename,
				Status:       f.Status,
				Additions:    f.Additions,
				Deletions:    f.Deletions,
				SHA:          f.SHA,
				Patch:        f.Patch,
			})
		}
		next = parseNextLink(hdr.Get("Link"), c.baseURL())
	}
	return out, nil
}

// ListPullRequestComments lists all PR issue comments across pages.
func (c *HTTPGitHubClient) ListPullRequestComments(ctx context.Context, owner, repo string, prNumber int) ([]Comment, error) {
	type commentWire struct {
		ID   int64 `json:"id"`
		User struct {
			Login string `json:"login"`
		} `json:"user"`
		PerformedViaGitHubApp *struct {
			ID int64 `json:"id"`
		} `json:"performed_via_github_app"`
		Body      string `json:"body"`
		UpdatedAt string `json:"updated_at"`
	}
	next := fmt.Sprintf("/repos/%s/%s/issues/%d/comments?per_page=100", url.PathEscape(owner), url.PathEscape(repo), prNumber)
	var out []Comment
	for page := 0; page < maxGitHubPages && next != ""; page++ {
		var wire []commentWire
		hdr, err := c.doWithHeaders(ctx, owner, repo, http.MethodGet, next, nil, &wire)
		if err != nil {
			return nil, err
		}
		for _, item := range wire {
			var appID int64
			if item.PerformedViaGitHubApp != nil {
				appID = item.PerformedViaGitHubApp.ID
			}
			out = append(out, Comment{
				ID:          item.ID,
				Author:      item.User.Login,
				AuthorAppID: appID,
				Body:        item.Body,
				UpdatedAt:   item.UpdatedAt,
			})
		}
		next = parseNextLink(hdr.Get("Link"), c.baseURL())
	}
	return out, nil
}

// ListPullRequestReviews lists all PR reviews across pages.
func (c *HTTPGitHubClient) ListPullRequestReviews(ctx context.Context, owner, repo string, prNumber int) ([]PullRequestReview, error) {
	type reviewWire struct {
		ID          int64  `json:"id"`
		NodeID      string `json:"node_id"`
		State       string `json:"state"`
		CommitID    string `json:"commit_id"`
		Body        string `json:"body"`
		SubmittedAt string `json:"submitted_at"`
		User        struct {
			Login string `json:"login"`
		} `json:"user"`
	}
	next := fmt.Sprintf("/repos/%s/%s/pulls/%d/reviews?per_page=100", url.PathEscape(owner), url.PathEscape(repo), prNumber)
	var out []PullRequestReview
	for page := 0; page < maxGitHubPages && next != ""; page++ {
		var wire []reviewWire
		hdr, err := c.doWithHeaders(ctx, owner, repo, http.MethodGet, next, nil, &wire)
		if err != nil {
			return nil, err
		}
		for _, item := range wire {
			ts, _ := time.Parse(time.RFC3339, item.SubmittedAt)
			out = append(out, PullRequestReview{
				ID:          item.ID,
				NodeID:      item.NodeID,
				Author:      item.User.Login,
				State:       item.State,
				CommitSHA:   item.CommitID,
				Body:        item.Body,
				SubmittedAt: ts,
			})
		}
		next = parseNextLink(hdr.Get("Link"), c.baseURL())
	}
	return out, nil
}

// ListPullRequestCommits lists all PR commits across pages.
func (c *HTTPGitHubClient) ListPullRequestCommits(ctx context.Context, owner, repo string, prNumber int, _ string) ([]Commit, error) {
	type commitWire struct {
		SHA    string `json:"sha"`
		Author struct {
			Login string `json:"login"`
		} `json:"author"`
		Commit struct {
			Message string `json:"message"`
			Author  struct {
				Email string `json:"email"`
			} `json:"author"`
		} `json:"commit"`
	}
	next := fmt.Sprintf("/repos/%s/%s/pulls/%d/commits?per_page=100", url.PathEscape(owner), url.PathEscape(repo), prNumber)
	var out []Commit
	for page := 0; page < maxGitHubPages && next != ""; page++ {
		var wire []commitWire
		hdr, err := c.doWithHeaders(ctx, owner, repo, http.MethodGet, next, nil, &wire)
		if err != nil {
			return nil, err
		}
		for _, item := range wire {
			out = append(out, Commit{
				SHA:         item.SHA,
				AuthorEmail: item.Commit.Author.Email,
				AuthorLogin: item.Author.Login,
				Message:     item.Commit.Message,
			})
		}
		next = parseNextLink(hdr.Get("Link"), c.baseURL())
	}
	return out, nil
}

// ListCheckRuns lists all check runs and latest commit statuses for exact headSHA.
func (c *HTTPGitHubClient) ListCheckRuns(ctx context.Context, owner, repo, headSHA string) ([]CheckRun, error) {
	type checkRunsPage struct {
		CheckRuns []struct {
			ID         int64  `json:"id"`
			Name       string `json:"name"`
			HeadSHA    string `json:"head_sha"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			HTMLURL    string `json:"html_url"`
			ExternalID string `json:"external_id"`
			App        struct {
				ID   int64  `json:"id"`
				Slug string `json:"slug"`
			} `json:"app"`
			Output struct {
				Title   string `json:"title"`
				Summary string `json:"summary"`
				Text    string `json:"text"`
			} `json:"output"`
		} `json:"check_runs"`
	}
	next := fmt.Sprintf("/repos/%s/%s/commits/%s/check-runs?per_page=100", url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(headSHA))
	var out []CheckRun
	for page := 0; page < maxGitHubPages && next != ""; page++ {
		var wire checkRunsPage
		hdr, err := c.doWithHeaders(ctx, owner, repo, http.MethodGet, next, nil, &wire)
		if err != nil {
			return nil, err
		}
		for _, item := range wire.CheckRuns {
			out = append(out, CheckRun{
				ID:         item.ID,
				Name:       item.Name,
				AppID:      item.App.ID,
				AppSlug:    item.App.Slug,
				ExternalID: item.ExternalID,
				HeadSHA:    item.HeadSHA,
				Status:     item.Status,
				Conclusion: item.Conclusion,
				Title:      item.Output.Title,
				Summary:    item.Output.Summary,
				Text:       item.Output.Text,
				URL:        item.HTMLURL,
			})
		}
		next = parseNextLink(hdr.Get("Link"), c.baseURL())
	}

	// Also read GitHub commit statuses (newest first) so required checks posted
	// via the Statuses API (such as BuildBuddy pr-checks) are visible to
	// EvaluateRequiredChecks. Marked IsStatus=true so EvaluateSemgrep ignores them.
	type commitStatusItem struct {
		ID          int64  `json:"id"`
		Context     string `json:"context"`
		State       string `json:"state"`
		Description string `json:"description"`
		TargetURL   string `json:"target_url"`
	}
	statusPath := fmt.Sprintf("/repos/%s/%s/commits/%s/statuses?per_page=100", url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(headSHA))
	var statuses []commitStatusItem
	if err := c.do(ctx, owner, repo, http.MethodGet, statusPath, nil, &statuses); err != nil {
		return nil, err
	}
	seenStatus := make(map[string]bool, len(statuses))
	for _, item := range statuses {
		if item.Context == "" || seenStatus[item.Context] {
			continue
		}
		seenStatus[item.Context] = true
		status := "completed"
		conclusion := ""
		switch item.State {
		case "success":
			conclusion = ConclusionSuccess
		case "failure", "error":
			conclusion = ConclusionFailure
		case "pending":
			status = "in_progress"
		}
		out = append(out, CheckRun{
			ID:         item.ID,
			Name:       item.Context,
			HeadSHA:    headSHA,
			Status:     status,
			Conclusion: conclusion,
			Summary:    item.Description,
			URL:        item.TargetURL,
			IsStatus:   true,
		})
	}
	return out, nil
}

// CompareCommits compares base...head on GitHub.
func (c *HTTPGitHubClient) CompareCommits(ctx context.Context, owner, repo, base, head string) (*CommitComparison, error) {
	var wire struct {
		Status          string `json:"status"`
		MergeBaseCommit struct {
			SHA string `json:"sha"`
		} `json:"merge_base_commit"`
		Commits []struct {
			Parents []struct {
				SHA string `json:"sha"`
			} `json:"parents"`
		} `json:"commits"`
		Files []struct {
			Filename         string `json:"filename"`
			PreviousFilename string `json:"previous_filename"`
			Status           string `json:"status"`
			Additions        int    `json:"additions"`
			Deletions        int    `json:"deletions"`
			SHA              string `json:"sha"`
			Patch            string `json:"patch"`
		} `json:"files"`
	}
	p := fmt.Sprintf("/repos/%s/%s/compare/%s...%s", url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(base), url.PathEscape(head))
	if err := c.do(ctx, owner, repo, http.MethodGet, p, nil, &wire); err != nil {
		return nil, err
	}
	merged := false
	for _, cm := range wire.Commits {
		if len(cm.Parents) > 1 {
			merged = true
			break
		}
	}
	var files []PullRequestFile // nil when the answer has no list
	if wire.Files != nil {
		files = make([]PullRequestFile, 0, len(wire.Files))
	}
	for _, f := range wire.Files {
		files = append(files, PullRequestFile{
			Path:         f.Filename,
			PreviousPath: f.PreviousFilename,
			Status:       f.Status,
			Additions:    f.Additions,
			Deletions:    f.Deletions,
			SHA:          f.SHA,
			Patch:        f.Patch,
		})
	}
	return &CommitComparison{
		Status:    wire.Status,
		MergeBase: wire.MergeBaseCommit.SHA,
		Merged:    merged,
		Files:     files,
	}, nil
}

// GetCommitTree returns the git tree SHA of commit sha.
func (c *HTTPGitHubClient) GetCommitTree(ctx context.Context, owner, repo, sha string) (string, error) {
	var wire struct {
		Commit struct {
			Tree struct {
				SHA string `json:"sha"`
			} `json:"tree"`
		} `json:"commit"`
	}
	p := fmt.Sprintf("/repos/%s/%s/commits/%s", url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(sha))
	if err := c.do(ctx, owner, repo, http.MethodGet, p, nil, &wire); err != nil {
		return "", err
	}
	return wire.Commit.Tree.SHA, nil
}

// GetFileContent reads a repository file at ref via GitHub Contents API.
func (c *HTTPGitHubClient) GetFileContent(ctx context.Context, owner, repo, filePath, ref string) ([]byte, error) {
	var wire struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	p := fmt.Sprintf("/repos/%s/%s/contents/%s?ref=%s", url.PathEscape(owner), url.PathEscape(repo), escapePathSegments(filePath), url.QueryEscape(ref))
	var raw json.RawMessage
	if err := c.do(ctx, owner, repo, http.MethodGet, p, nil, &raw); err != nil {
		return nil, err
	}
	if bytes.HasPrefix(raw, []byte("[")) { // GitHub lists a directory
		return nil, fmt.Errorf("%s is a directory: %w", filePath, conflict.ErrNotFound)
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil, fmt.Errorf("decode %s: %w", filePath, err)
	}
	if strings.EqualFold(wire.Encoding, "base64") {
		cleaned := strings.ReplaceAll(wire.Content, "\n", "")
		return base64.StdEncoding.DecodeString(cleaned)
	}
	return []byte(wire.Content), nil
}

// ListHeadRefActivity fetches all branch activity pages for authorApproved push-chain verification.
func (c *HTTPGitHubClient) ListHeadRefActivity(ctx context.Context, owner, repo, headRef string) ([]RefActivity, error) {
	type activityWire struct {
		Ref          string `json:"ref"`
		ActivityType string `json:"activity_type"`
		Before       string `json:"before"`
		After        string `json:"after"`
		Actor        struct {
			Login string `json:"login"`
		} `json:"actor"`
	}
	next := fmt.Sprintf("/repos/%s/%s/activity?ref=%s&per_page=100", url.PathEscape(owner), url.PathEscape(repo), url.QueryEscape(headRef))
	var out []RefActivity
	for page := 0; page < maxGitHubPages && next != ""; page++ {
		var wire []activityWire
		hdr, err := c.doWithHeaders(ctx, owner, repo, http.MethodGet, next, nil, &wire)
		if err != nil {
			return nil, err
		}
		for _, item := range wire {
			out = append(out, RefActivity{
				Ref:        item.Ref,
				Type:       item.ActivityType,
				Before:     item.Before,
				After:      item.After,
				ActorLogin: item.Actor.Login,
			})
		}
		next = parseNextLink(hdr.Get("Link"), c.baseURL())
	}
	return out, nil
}

// ListOpenPRsForHead returns open non-draft PR numbers currently pointing at headSHA across all pages.
func (c *HTTPGitHubClient) ListOpenPRsForHead(ctx context.Context, owner, repo, headSHA string) ([]int, error) {
	type pullWire struct {
		Number int  `json:"number"`
		Draft  bool `json:"draft"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	next := fmt.Sprintf("/repos/%s/%s/pulls?state=open&per_page=100", url.PathEscape(owner), url.PathEscape(repo))
	var out []int
	for page := 0; page < maxGitHubPages && next != ""; page++ {
		var wire []pullWire
		hdr, err := c.doWithHeaders(ctx, owner, repo, http.MethodGet, next, nil, &wire)
		if err != nil {
			return nil, err
		}
		for _, pr := range wire {
			if !pr.Draft && pr.Head.SHA == headSHA {
				out = append(out, pr.Number)
			}
		}
		next = parseNextLink(hdr.Get("Link"), c.baseURL())
	}
	return out, nil
}

// CreateCheckRun publishes a GitHub check run against exact req.HeadSHA.
func (c *HTTPGitHubClient) CreateCheckRun(ctx context.Context, owner, repo string, req CheckRunWrite) (*CheckRun, error) {
	payload := map[string]any{
		"name":        req.Name,
		"head_sha":    req.HeadSHA,
		"external_id": req.ExternalID,
		"status":      req.Status,
	}
	if req.Conclusion != "" {
		payload["conclusion"] = req.Conclusion
	}
	if req.StartedAt != nil {
		payload["started_at"] = req.StartedAt.UTC().Format(time.RFC3339)
	}
	if req.CompletedAt != nil {
		payload["completed_at"] = req.CompletedAt.UTC().Format(time.RFC3339)
	}
	if req.Title != "" || req.Summary != "" || req.Text != "" {
		payload["output"] = map[string]any{
			"title":   req.Title,
			"summary": req.Summary,
			"text":    req.Text,
		}
	}
	var wire struct {
		ID         int64  `json:"id"`
		Name       string `json:"name"`
		HeadSHA    string `json:"head_sha"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		HTMLURL    string `json:"html_url"`
	}
	p := fmt.Sprintf("/repos/%s/%s/check-runs", url.PathEscape(owner), url.PathEscape(repo))
	if err := c.do(ctx, owner, repo, http.MethodPost, p, payload, &wire); err != nil {
		return nil, err
	}
	return &CheckRun{
		ID:         wire.ID,
		Name:       wire.Name,
		HeadSHA:    wire.HeadSHA,
		Status:     wire.Status,
		Conclusion: wire.Conclusion,
		URL:        wire.HTMLURL,
	}, nil
}

// UpsertReviewComment posts or updates the review summary comment on a PR.
// When CommentProxyURL is configured, it uses factory-review-broker's CommentProxy
// (/github/reviewer-comments, HOME-294-1); otherwise it falls back to direct GitHub REST calls.
func (c *HTTPGitHubClient) UpsertReviewComment(ctx context.Context, owner, repo string, prNumber int, req CommentWrite) (int64, error) {
	if strings.TrimSpace(c.CommentProxyURL) != "" {
		return c.upsertReviewCommentViaProxy(ctx, owner, repo, prNumber, req)
	}
	if req.Marker != "" {
		comments, err := c.ListPullRequestComments(ctx, owner, repo, prNumber)
		if err == nil {
			for _, existing := range comments {
				if strings.Contains(existing.Body, req.Marker) {
					var updated struct {
						ID int64 `json:"id"`
					}
					p := fmt.Sprintf("/repos/%s/%s/issues/comments/%d", url.PathEscape(owner), url.PathEscape(repo), existing.ID)
					if err := c.do(ctx, owner, repo, http.MethodPatch, p, map[string]string{"body": req.Body}, &updated); err != nil {
						return 0, err
					}
					return updated.ID, nil
				}
			}
		}
	}
	var created struct {
		ID int64 `json:"id"`
	}
	p := fmt.Sprintf("/repos/%s/%s/issues/%d/comments", url.PathEscape(owner), url.PathEscape(repo), prNumber)
	if err := c.do(ctx, owner, repo, http.MethodPost, p, map[string]string{"body": req.Body}, &created); err != nil {
		return 0, err
	}
	return created.ID, nil
}

// lineCommentTimeout covers one GitHub write for each comment.
const lineCommentTimeout = 75 * time.Second

// PublishLineComments sends the comments to factory-review-broker, which holds the
// write token. There is no direct call to GitHub.
func (c *HTTPGitHubClient) PublishLineComments(ctx context.Context, owner, repo string, prNumber int, commitID string, comments []LineComment) ([]LineCommentResult, error) {
	payload := struct {
		Repository string        `json:"repository"`
		Number     int           `json:"number"`
		CommitID   string        `json:"commit_id"`
		Comments   []LineComment `json:"comments"`
	}{owner + "/" + repo, prNumber, commitID, comments}
	var out struct {
		Comments []LineCommentResult `json:"comments"`
	}
	client := c.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: lineCommentTimeout}
	}
	if err := c.doBroker(ctx, client, c.LineCommentURL, http.MethodPost, "", payload, &out); err != nil {
		return nil, err
	}
	return out.Comments, nil
}

func (c *HTTPGitHubClient) doCommentProxy(ctx context.Context, method, query string, reqBody any, respOut any) error {
	return c.doBroker(ctx, c.client(), c.CommentProxyURL, method, query, reqBody, respOut)
}

func (c *HTTPGitHubClient) doBroker(ctx context.Context, client *http.Client, endpoint, method, query string, reqBody any, respOut any) error {
	endpoint = strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if endpoint == "" {
		return errors.New("comment proxy URL not configured")
	}
	var bodyReader io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint+query, bodyReader)
	if err != nil {
		return err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if strings.TrimSpace(c.CommentProxyBearerFile) != "" {
		raw, err := os.ReadFile(c.CommentProxyBearerFile)
		if err != nil {
			return fmt.Errorf("read comment proxy bearer token: %w", err)
		}
		if tok := strings.TrimSpace(string(raw)); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusConflict {
		return fmt.Errorf("comment proxy %s: HTTP 409: %w", method, ErrHeadChanged)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("comment proxy %s: HTTP %d: %s", method, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if respOut != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, respOut); err != nil {
			return fmt.Errorf("decode comment proxy %s response: %w", method, err)
		}
	}
	return nil
}

func (c *HTTPGitHubClient) upsertReviewCommentViaProxy(ctx context.Context, owner, repo string, prNumber int, req CommentWrite) (int64, error) {
	repoKey := owner + "/" + repo
	if prefix := strings.TrimSpace(req.Marker); prefix != "" {
		q := url.Values{
			"repository": {repoKey},
			"number":     {strconv.Itoa(prNumber)},
			"prefix":     {prefix},
		}
		var found struct {
			Comment *struct {
				ID     int64  `json:"id"`
				Author string `json:"author"`
				Body   string `json:"body"`
			} `json:"comment"`
			Complete *bool `json:"complete"`
		}
		if err := c.doCommentProxy(ctx, http.MethodGet, "?"+q.Encode(), nil, &found); err != nil {
			return 0, err
		}
		if found.Comment != nil && found.Comment.ID > 0 {
			var updated struct {
				ID int64 `json:"id"`
			}
			payload := struct {
				Repository string `json:"repository"`
				ID         int64  `json:"id"`
				Body       string `json:"body"`
			}{
				Repository: repoKey,
				ID:         found.Comment.ID,
				Body:       req.Body,
			}
			if err := c.doCommentProxy(ctx, http.MethodPatch, "", payload, &updated); err != nil {
				return 0, err
			}
			return updated.ID, nil
		}
		if found.Complete != nil && !*found.Complete {
			return 0, fmt.Errorf("comment proxy lookup for %s#%d incomplete; refusing to create duplicate comment", repoKey, prNumber)
		}
	}

	var created struct {
		ID int64 `json:"id"`
	}
	payload := struct {
		Repository string `json:"repository"`
		Number     int    `json:"number"`
		Body       string `json:"body"`
	}{
		Repository: repoKey,
		Number:     prNumber,
		Body:       req.Body,
	}
	if err := c.doCommentProxy(ctx, http.MethodPost, "", payload, &created); err != nil {
		return 0, err
	}
	return created.ID, nil
}

// --- factory-artifacts Internal HTTP Client ---------------------------------

// artifactsTimeout is longer than the 60 seconds that factory-artifacts gives
// Garage for one object, so a slow upload of base.bundle can end.
const artifactsTimeout = 90 * time.Second

// HTTPArtifactsStore implements ArtifactsStore against factory-artifacts internal API.
type HTTPArtifactsStore struct {
	BaseURL    string
	TokenFile  string
	HTTPClient *http.Client
}

func (s *HTTPArtifactsStore) client() *http.Client {
	if s.HTTPClient != nil {
		return s.HTTPClient
	}
	return &http.Client{Timeout: artifactsTimeout}
}

func (s *HTTPArtifactsStore) attachBearer(req *http.Request) error {
	if strings.TrimSpace(s.TokenFile) == "" {
		return nil
	}
	raw, err := os.ReadFile(s.TokenFile)
	if err != nil {
		return fmt.Errorf("read artifacts token file: %w", err)
	}
	if tok := strings.TrimSpace(string(raw)); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	return nil
}

// PutInput stages an input blob on factory-artifacts via PUT /internal/v1/grants/{turn_id}/inputs/{name}.
func (s *HTTPArtifactsStore) PutInput(ctx context.Context, turnID, name string, data []byte, contentType string) (activities.InputRef, error) {
	base := strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
	if base == "" {
		return activities.InputRef{}, errors.New("factory-artifacts URL not configured")
	}
	sum := sha256.Sum256(data)
	sumHex := hex.EncodeToString(sum[:])
	p := "/internal/v1/grants/" + url.PathEscape(turnID) + "/inputs/" + escapePathSegments(name)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, base+p, bytes.NewReader(data))
	if err != nil {
		return activities.InputRef{}, err
	}
	if strings.TrimSpace(contentType) == "" {
		contentType = "application/octet-stream"
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("X-Content-SHA256", sumHex)
	req.ContentLength = int64(len(data))
	if err := s.attachBearer(req); err != nil {
		return activities.InputRef{}, err
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return activities.InputRef{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return activities.InputRef{}, err
	}
	if statusErr := conflict.WrapHTTPStatus(resp.StatusCode, "factory-artifacts", strings.TrimSpace(string(body))); statusErr != nil {
		return activities.InputRef{}, statusErr
	}
	var out activities.InputRef
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &out); err != nil {
			return activities.InputRef{}, err
		}
	}
	if out.Name == "" {
		out.Name = name
	}
	if out.SHA256 == "" {
		out.SHA256 = sumHex
	}
	return out, nil
}

// PutBlob uploads a control-plane turn blob via PUT /internal/v1/turns/{turn_id}/blobs/{name}
// (safe across reserved, active, and committed grant states).
func (s *HTTPArtifactsStore) PutBlob(ctx context.Context, turnID, name string, data []byte, contentType string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
	if base == "" {
		return "", errors.New("factory-artifacts URL not configured")
	}
	sum := sha256.Sum256(data)
	sumHex := hex.EncodeToString(sum[:])
	p := "/internal/v1/turns/" + url.PathEscape(turnID) + "/blobs/" + escapePathSegments(name)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, base+p, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(contentType) == "" {
		contentType = "application/octet-stream"
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("X-Content-SHA256", sumHex)
	req.ContentLength = int64(len(data))
	if err := s.attachBearer(req); err != nil {
		return "", err
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return "", err
	}
	if statusErr := conflict.WrapHTTPStatus(resp.StatusCode, "factory-artifacts", strings.TrimSpace(string(body))); statusErr != nil {
		return "", statusErr
	}
	return sumHex, nil
}

// GetGrant reads the record of a turn grant via GET /internal/v1/grants/{turn_id}.
func (s *HTTPArtifactsStore) GetGrant(ctx context.Context, turnID string, out any) error {
	return s.grants(ctx, http.MethodGet, "/"+url.PathEscape(turnID), nil, out)
}

// WorkflowGrant is one grant in the list of a workflow.
type WorkflowGrant struct {
	TurnID     string `json:"turn_id"`
	WorkflowID string `json:"workflow_id"`
	State      string `json:"state"`
}

// ListWorkflowGrants reads the reserved and active grants of a workflow, the
// newest first.
func (s *HTTPArtifactsStore) ListWorkflowGrants(ctx context.Context, atespace, workflowID string) ([]WorkflowGrant, error) {
	var out struct {
		Grants []WorkflowGrant `json:"grants"`
	}
	query := url.Values{"atespace": {atespace}, "workflow_id": {workflowID}}
	err := s.grants(ctx, http.MethodGet, "?"+query.Encode(), nil, &out)
	return out.Grants, err
}

// AbortGrantTurn raises the abort generation of an active grant to generation.
func (s *HTTPArtifactsStore) AbortGrantTurn(ctx context.Context, turnID string, generation int64) error {
	body, err := json.Marshal(map[string]int64{"abort_generation": generation})
	if err != nil {
		return err
	}
	return s.grants(ctx, http.MethodPost, "/"+url.PathEscape(turnID)+"/abort", body, &struct{}{})
}

// grants calls the grant API of factory-artifacts.
func (s *HTTPArtifactsStore) grants(ctx context.Context, method, path string, in []byte, out any) error {
	base := strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
	if base == "" {
		return errors.New("factory-artifacts URL not configured")
	}
	req, err := http.NewRequestWithContext(ctx, method, base+"/internal/v1/grants"+path, bytes.NewReader(in))
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if err := s.attachBearer(req); err != nil {
		return err
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// The record of a resident grant lists the blobs of each wake.
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if statusErr := conflict.WrapHTTPStatus(resp.StatusCode, "factory-artifacts", strings.TrimSpace(string(body))); statusErr != nil {
		return statusErr
	}
	return json.Unmarshal(body, out)
}

// GetBlob downloads a committed turn blob via GET /internal/v1/turns/{turn_id}/blobs/{name}.
func (s *HTTPArtifactsStore) GetBlob(ctx context.Context, turnID, name string) ([]byte, error) {
	base := strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
	if base == "" {
		return nil, errors.New("factory-artifacts URL not configured")
	}
	p := "/internal/v1/turns/" + url.PathEscape(turnID) + "/blobs/" + escapePathSegments(name)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+p, nil)
	if err != nil {
		return nil, err
	}
	if err := s.attachBearer(req); err != nil {
		return nil, err
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBlobBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBlobBytes {
		return nil, fmt.Errorf("factory-artifacts: blob %s of turn %s is larger than %d bytes", name, turnID, maxBlobBytes)
	}
	if statusErr := conflict.WrapHTTPStatus(resp.StatusCode, "factory-artifacts", strings.TrimSpace(string(data))); statusErr != nil {
		return nil, statusErr
	}
	return data, nil
}

// GetExperimentObject reads one object of an experiment.
func (s *HTTPArtifactsStore) GetExperimentObject(ctx context.Context, expID, name string) ([]byte, error) {
	return s.experimentObject(ctx, http.MethodGet, expID, name, nil)
}

// PutExperimentObject writes one object of an experiment. factory-artifacts
// refuses another body, except that log.jsonl can get more lines.
func (s *HTTPArtifactsStore) PutExperimentObject(ctx context.Context, expID, name string, data []byte) error {
	_, err := s.experimentObject(ctx, http.MethodPut, expID, name, data)
	return err
}

func (s *HTTPArtifactsStore) experimentObject(ctx context.Context, method, expID, name string, in []byte) ([]byte, error) {
	base := strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
	if base == "" {
		return nil, errors.New("factory-artifacts URL not configured")
	}
	req, err := http.NewRequestWithContext(ctx, method, base+"/internal/v1/experiments/"+url.PathEscape(expID)+"/"+url.PathEscape(name), bytes.NewReader(in))
	if err != nil {
		return nil, err
	}
	if err := s.attachBearer(req); err != nil {
		return nil, err
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBlobBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBlobBytes {
		return nil, fmt.Errorf("factory-artifacts: %s of experiment %s is larger than %d bytes", name, expID, maxBlobBytes)
	}
	if err := conflict.WrapHTTPStatus(resp.StatusCode, "factory-artifacts", strings.TrimSpace(string(data[:min(len(data), 512)]))); err != nil {
		return nil, err
	}
	return data, nil
}

type reviewCandidateWire struct {
	BasisHash        string    `json:"basis_hash"`
	RepoKey          string    `json:"repo_key"`
	AuthorApp        string    `json:"author_app"`
	Branch           string    `json:"branch"`
	CommitSHA        string    `json:"commit_sha"`
	TreeSHA          string    `json:"tree_sha"`
	MergeBase        string    `json:"merge_base"`
	RulesDigest      string    `json:"rules_digest"`
	TurnID           string    `json:"turn_id"`
	FindingsBlobKey  string    `json:"findings_blob_key"`
	FindingsSHA256   string    `json:"findings_sha256"`
	CoverageComplete bool      `json:"coverage_complete"`
	UnresolvedHold   bool      `json:"unresolved_hold"`
	CreatedAt        time.Time `json:"created_at,omitempty"`
}

type putReviewCandidateWire struct {
	BasisHash        string `json:"basis_hash,omitempty"`
	RepoKey          string `json:"repo_key"`
	AuthorApp        string `json:"author_app"`
	Branch           string `json:"branch"`
	CommitSHA        string `json:"commit_sha"`
	TreeSHA          string `json:"tree_sha"`
	MergeBase        string `json:"merge_base"`
	RulesDigest      string `json:"rules_digest"`
	TurnID           string `json:"turn_id"`
	FindingsBlobKey  string `json:"findings_blob_key"`
	FindingsSHA256   string `json:"findings_sha256"`
	CoverageComplete bool   `json:"coverage_complete"`
	UnresolvedHold   bool   `json:"unresolved_hold"`
}

type recordShadowDiffWire struct {
	RepoKey         string          `json:"repo_key"`
	PRNumber        int             `json:"pr_number"`
	HeadSHA         string          `json:"head_sha"`
	V2Verdict       string          `json:"v2_verdict"`
	V2RoundClass    string          `json:"v2_round_class"`
	V2FindingsCount int             `json:"v2_findings_count"`
	V2BlockingCount int             `json:"v2_blocking_count"`
	V2GatesJSON     json.RawMessage `json:"v2_gates_json,omitempty"`
	V2MergeGroup    bool            `json:"v2_merge_group"`
	V1Verdict       string          `json:"v1_verdict,omitempty"`
	V1FindingsCount int             `json:"v1_findings_count,omitempty"`
	V1GatesJSON     json.RawMessage `json:"v1_gates_json,omitempty"`
	ParityOK        bool            `json:"parity_ok"`
	DiffSummary     string          `json:"diff_summary,omitempty"`
}

func packCandidateDigests(rulesDigest, invariantDigest string) string {
	r := strings.TrimSpace(rulesDigest)
	inv := strings.TrimSpace(invariantDigest)
	if inv == "" {
		return r
	}
	return r + "|" + inv
}

func unpackCandidateDigests(packed string) (string, string) {
	if r, inv, ok := strings.Cut(packed, "|"); ok {
		return strings.TrimSpace(r), strings.TrimSpace(inv)
	}
	return strings.TrimSpace(packed), ""
}

// FetchCandidate queries GET /internal/v1/review/candidates/{basis_hash} and
// verifies + hydrates the findings from the referenced committed turn blob.
// A review without a readable report is no review.
func (s *HTTPArtifactsStore) FetchCandidate(ctx context.Context, basisHash string) (*CandidateReview, bool, error) {
	base := strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
	if base == "" {
		return nil, false, errors.New("factory-artifacts URL not configured")
	}
	p := "/internal/v1/review/candidates/" + url.PathEscape(basisHash)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+p, nil)
	if err != nil {
		return nil, false, err
	}
	if err := s.attachBearer(req); err != nil {
		return nil, false, err
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, false, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil {
		return nil, false, err
	}
	if statusErr := conflict.WrapHTTPStatus(resp.StatusCode, "factory-artifacts", strings.TrimSpace(string(body))); statusErr != nil {
		return nil, false, statusErr
	}
	var wire reviewCandidateWire
	if err := json.Unmarshal(body, &wire); err != nil {
		return nil, false, fmt.Errorf("decode candidate review: %w", err)
	}
	rulesDigest, invariantDigest := unpackCandidateDigests(wire.RulesDigest)
	cand := &CandidateReview{
		CandidateID:      wire.TurnID,
		BasisHash:        wire.BasisHash,
		Repository:       wire.RepoKey,
		AuthorApp:        wire.AuthorApp,
		Branch:           wire.Branch,
		CommitSHA:        wire.CommitSHA,
		TreeSHA:          wire.TreeSHA,
		MergeBase:        wire.MergeBase,
		RulesDigest:      rulesDigest,
		InvariantDigest:  invariantDigest,
		CoverageStatus:   "incomplete",
		CoverageComplete: wire.CoverageComplete,
		UnresolvedHold:   wire.UnresolvedHold,
		FindingsBlobKey:  wire.FindingsBlobKey,
		FindingsSHA256:   wire.FindingsSHA256,
		CreatedAt:        wire.CreatedAt,
	}
	if wire.CoverageComplete {
		cand.CoverageStatus = "complete"
	}
	rawBlob, err := s.GetBlob(ctx, wire.TurnID, wire.FindingsBlobKey)
	if errors.Is(err, conflict.ErrRefused) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, fmt.Errorf("fetch candidate findings blob %s/%s: %w", wire.TurnID, wire.FindingsBlobKey, err)
	}
	text := string(rawBlob)
	var turnRes TurnResult
	if err := json.Unmarshal(rawBlob, &turnRes); err == nil && strings.TrimSpace(turnRes.FinalText) != "" {
		text = turnRes.FinalText
	}
	report, err := ParseReviewReport(text)
	if err != nil || !strings.EqualFold(sha256Hex(rawBlob), strings.TrimSpace(wire.FindingsSHA256)) {
		return nil, false, nil
	}
	cand.Findings, cand.Previous, cand.ModelRuns = report.Findings, report.Previous, report.ModelRuns
	return cand, true, nil
}

// SaveCandidate persists a candidate_review_v1 record via PUT /internal/v1/review/candidates/{basis_hash}.
func (s *HTTPArtifactsStore) SaveCandidate(ctx context.Context, cand CandidateReview) error {
	base := strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
	if base == "" {
		return errors.New("factory-artifacts URL not configured")
	}
	blobKey := strings.TrimSpace(cand.FindingsBlobKey)
	if blobKey == "" {
		blobKey = "result.json"
	}
	blobSHA := strings.TrimSpace(cand.FindingsSHA256)
	if blobSHA == "" {
		rawFindings, _ := json.Marshal(ReviewReport{Findings: cand.Findings})
		blobSHA = sha256Hex(rawFindings)
	}
	wire := putReviewCandidateWire{
		BasisHash:        cand.BasisHash,
		RepoKey:          cand.Repository,
		AuthorApp:        cand.AuthorApp,
		Branch:           cand.Branch,
		CommitSHA:        cand.CommitSHA,
		TreeSHA:          cand.TreeSHA,
		MergeBase:        cand.MergeBase,
		RulesDigest:      packCandidateDigests(cand.RulesDigest, cand.InvariantDigest),
		TurnID:           cand.CandidateID,
		FindingsBlobKey:  blobKey,
		FindingsSHA256:   blobSHA,
		CoverageComplete: cand.CoverageComplete,
		UnresolvedHold:   cand.UnresolvedHold,
	}
	raw, err := json.Marshal(wire)
	if err != nil {
		return err
	}
	p := "/internal/v1/review/candidates/" + url.PathEscape(cand.BasisHash)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, base+p, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := s.attachBearer(req); err != nil {
		return err
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	return conflict.WrapHTTPStatus(resp.StatusCode, "factory-artifacts", strings.TrimSpace(string(body)))
}

// RecordShadowDiff persists a structured shadow diff via POST /internal/v1/review/shadow-diffs.
func (s *HTTPArtifactsStore) RecordShadowDiff(ctx context.Context, rec ShadowDiffRecord) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
	if base == "" {
		return "", errors.New("factory-artifacts URL not configured")
	}
	roundClass := "initial"
	if len(rec.RoundBlockers) > 0 {
		roundClass = "later"
	}
	v2Gates := json.RawMessage(`[]`)
	if rec.V2HumanGate {
		v2Gates = json.RawMessage(`["human_gate"]`)
	}
	v1Gates := json.RawMessage(`[]`)
	if rec.V1HumanGate {
		v1Gates = json.RawMessage(`["human_gate"]`)
	}
	summary := "match"
	if len(rec.Differences) > 0 {
		parts := make([]string, 0, len(rec.Differences))
		for _, d := range rec.Differences {
			parts = append(parts, fmt.Sprintf("%s:v1=%s,v2=%s", d.Field, d.V1Value, d.V2Value))
		}
		summary = strings.Join(parts, "; ")
	}
	wire := recordShadowDiffWire{
		RepoKey:         rec.Repository,
		PRNumber:        rec.PRNumber,
		HeadSHA:         rec.HeadSHA,
		V2Verdict:       rec.V2Verdict,
		V2RoundClass:    roundClass,
		V2FindingsCount: rec.V2BlockingCount,
		V2BlockingCount: rec.V2BlockingCount,
		V2GatesJSON:     v2Gates,
		V2MergeGroup:    rec.MergeGroupActive,
		V1Verdict:       rec.V1Verdict,
		V1FindingsCount: rec.V1BlockingCount,
		V1GatesJSON:     v1Gates,
		ParityOK:        rec.ParityMatch,
		DiffSummary:     summary,
	}
	raw, err := json.Marshal(wire)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/internal/v1/review/shadow-diffs", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := s.attachBearer(req); err != nil {
		return "", err
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return "", err
	}
	if statusErr := conflict.WrapHTTPStatus(resp.StatusCode, "factory-artifacts", strings.TrimSpace(string(body))); statusErr != nil {
		return "", statusErr
	}
	var out struct {
		DiffID json.RawMessage `json:"diff_id"`
		ID     json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal(body, &out)
	for _, rawID := range []json.RawMessage{out.DiffID, out.ID} {
		if len(rawID) == 0 {
			continue
		}
		var strID string
		if err := json.Unmarshal(rawID, &strID); err == nil && strID != "" {
			return strID, nil
		}
		var numID int64
		if err := json.Unmarshal(rawID, &numID); err == nil && numID > 0 {
			return strconv.FormatInt(numID, 10), nil
		}
	}
	return strconv.FormatInt(rec.RecordedAt.UnixNano(), 10), nil
}

func escapePathSegments(cleanRel string) string {
	parts := strings.Split(strings.Trim(cleanRel, "/"), "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}
