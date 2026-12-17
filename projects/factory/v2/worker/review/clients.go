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
	BaseURL                string
	Tokens                 TokenSource
	CommentProxyURL        string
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

func (c *HTTPGitHubClient) do(ctx context.Context, owner, repo, method, relPath string, reqBody any, respOut any) error {
	var bodyReader io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL()+relPath, bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Tokens != nil {
		tok, err := c.Tokens.Token(ctx, owner+"/"+repo)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("github %s %s: HTTP %d: %s", method, relPath, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if respOut != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, respOut); err != nil {
			return fmt.Errorf("decode github response %s: %w", relPath, err)
		}
	}
	return nil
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
	}, nil
}

// ListPullRequestFiles lists changed files for a PR.
func (c *HTTPGitHubClient) ListPullRequestFiles(ctx context.Context, owner, repo string, prNumber int) ([]PullRequestFile, error) {
	var wire []struct {
		Filename         string `json:"filename"`
		PreviousFilename string `json:"previous_filename"`
		Status           string `json:"status"`
		Additions        int    `json:"additions"`
		Deletions        int    `json:"deletions"`
		SHA              string `json:"sha"`
		Patch            string `json:"patch"`
	}
	p := fmt.Sprintf("/repos/%s/%s/pulls/%d/files?per_page=100", url.PathEscape(owner), url.PathEscape(repo), prNumber)
	if err := c.do(ctx, owner, repo, http.MethodGet, p, nil, &wire); err != nil {
		return nil, err
	}
	out := make([]PullRequestFile, 0, len(wire))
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
	return out, nil
}

// ListPullRequestComments lists PR issue comments.
func (c *HTTPGitHubClient) ListPullRequestComments(ctx context.Context, owner, repo string, prNumber int) ([]Comment, error) {
	var wire []struct {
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
	p := fmt.Sprintf("/repos/%s/%s/issues/%d/comments?per_page=100", url.PathEscape(owner), url.PathEscape(repo), prNumber)
	if err := c.do(ctx, owner, repo, http.MethodGet, p, nil, &wire); err != nil {
		return nil, err
	}
	out := make([]Comment, 0, len(wire))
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
	return out, nil
}

// ListPullRequestReviews lists PR reviews.
func (c *HTTPGitHubClient) ListPullRequestReviews(ctx context.Context, owner, repo string, prNumber int) ([]PullRequestReview, error) {
	var wire []struct {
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
	p := fmt.Sprintf("/repos/%s/%s/pulls/%d/reviews?per_page=100", url.PathEscape(owner), url.PathEscape(repo), prNumber)
	if err := c.do(ctx, owner, repo, http.MethodGet, p, nil, &wire); err != nil {
		return nil, err
	}
	out := make([]PullRequestReview, 0, len(wire))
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
	return out, nil
}

// ListPullRequestCommits lists PR commits.
func (c *HTTPGitHubClient) ListPullRequestCommits(ctx context.Context, owner, repo string, prNumber int, _ string) ([]Commit, error) {
	var wire []struct {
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
	p := fmt.Sprintf("/repos/%s/%s/pulls/%d/commits?per_page=100", url.PathEscape(owner), url.PathEscape(repo), prNumber)
	if err := c.do(ctx, owner, repo, http.MethodGet, p, nil, &wire); err != nil {
		return nil, err
	}
	out := make([]Commit, 0, len(wire))
	for _, item := range wire {
		out = append(out, Commit{
			SHA:         item.SHA,
			AuthorEmail: item.Commit.Author.Email,
			AuthorLogin: item.Author.Login,
			Message:     item.Commit.Message,
		})
	}
	return out, nil
}

// ListCheckRuns lists check runs for exact headSHA.
func (c *HTTPGitHubClient) ListCheckRuns(ctx context.Context, owner, repo, headSHA string) ([]CheckRun, error) {
	var wire struct {
		CheckRuns []struct {
			ID         int64  `json:"id"`
			Name       string `json:"name"`
			HeadSHA    string `json:"head_sha"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			HTMLURL    string `json:"html_url"`
			App        struct {
				ID int64 `json:"id"`
			} `json:"app"`
			Output struct {
				Title   string `json:"title"`
				Summary string `json:"summary"`
				Text    string `json:"text"`
			} `json:"output"`
		} `json:"check_runs"`
	}
	p := fmt.Sprintf("/repos/%s/%s/commits/%s/check-runs?per_page=100", url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(headSHA))
	if err := c.do(ctx, owner, repo, http.MethodGet, p, nil, &wire); err != nil {
		return nil, err
	}
	out := make([]CheckRun, 0, len(wire.CheckRuns))
	for _, item := range wire.CheckRuns {
		out = append(out, CheckRun{
			ID:         item.ID,
			Name:       item.Name,
			AppID:      item.App.ID,
			HeadSHA:    item.HeadSHA,
			Status:     item.Status,
			Conclusion: item.Conclusion,
			Title:      item.Output.Title,
			Summary:    item.Output.Summary,
			Text:       item.Output.Text,
			URL:        item.HTMLURL,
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
	files := make([]PullRequestFile, 0, len(wire.Files))
	for _, f := range wire.Files {
		files = append(files, PullRequestFile{
			Path:         f.Filename,
			PreviousPath: f.PreviousFilename,
			Status:       f.Status,
			Additions:    f.Additions,
			Deletions:    f.Deletions,
			SHA:          f.SHA,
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
	if err := c.do(ctx, owner, repo, http.MethodGet, p, nil, &wire); err != nil {
		return nil, err
	}
	if strings.EqualFold(wire.Encoding, "base64") {
		cleaned := strings.ReplaceAll(wire.Content, "\n", "")
		return base64.StdEncoding.DecodeString(cleaned)
	}
	return []byte(wire.Content), nil
}

// ListHeadRefActivity fetches branch activity for authorApproved push-chain verification.
func (c *HTTPGitHubClient) ListHeadRefActivity(ctx context.Context, owner, repo, headRef string) ([]RefActivity, error) {
	var wire []struct {
		Ref          string `json:"ref"`
		ActivityType string `json:"activity_type"`
		Before       string `json:"before"`
		After        string `json:"after"`
		Actor        struct {
			Login string `json:"login"`
		} `json:"actor"`
	}
	p := fmt.Sprintf("/repos/%s/%s/activity?ref=%s&per_page=100", url.PathEscape(owner), url.PathEscape(repo), url.QueryEscape(headRef))
	if err := c.do(ctx, owner, repo, http.MethodGet, p, nil, &wire); err != nil {
		return nil, err
	}
	out := make([]RefActivity, 0, len(wire))
	for _, item := range wire {
		out = append(out, RefActivity{
			Ref:        item.Ref,
			Type:       item.ActivityType,
			Before:     item.Before,
			After:      item.After,
			ActorLogin: item.Actor.Login,
		})
	}
	return out, nil
}

// ListOpenPRsForHead returns open non-draft PR numbers currently pointing at headSHA.
func (c *HTTPGitHubClient) ListOpenPRsForHead(ctx context.Context, owner, repo, headSHA string) ([]int, error) {
	var wire []struct {
		Number int  `json:"number"`
		Draft  bool `json:"draft"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	p := fmt.Sprintf("/repos/%s/%s/pulls?state=open&per_page=100", url.PathEscape(owner), url.PathEscape(repo))
	if err := c.do(ctx, owner, repo, http.MethodGet, p, nil, &wire); err != nil {
		return nil, err
	}
	var out []int
	for _, pr := range wire {
		if !pr.Draft && pr.Head.SHA == headSHA {
			out = append(out, pr.Number)
		}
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

func (c *HTTPGitHubClient) doCommentProxy(ctx context.Context, method, query string, reqBody any, respOut any) error {
	endpoint := strings.TrimRight(strings.TrimSpace(c.CommentProxyURL), "/")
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
	resp, err := c.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil {
		return err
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
	return &http.Client{Timeout: 30 * time.Second}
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
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil {
		return nil, err
	}
	if statusErr := conflict.WrapHTTPStatus(resp.StatusCode, "factory-artifacts", strings.TrimSpace(string(data))); statusErr != nil {
		return nil, statusErr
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
	if strings.TrimSpace(wire.TurnID) != "" && strings.TrimSpace(wire.FindingsBlobKey) != "" {
		rawBlob, err := s.GetBlob(ctx, wire.TurnID, wire.FindingsBlobKey)
		if err != nil {
			return nil, false, fmt.Errorf("fetch candidate findings blob %s/%s: %w", wire.TurnID, wire.FindingsBlobKey, err)
		}
		if want := strings.TrimSpace(wire.FindingsSHA256); want != "" {
			if got := sha256Hex(rawBlob); !strings.EqualFold(got, want) {
				return nil, false, fmt.Errorf("candidate findings blob sha256 mismatch: got %s, want %s", got, want)
			}
		}
		var turnRes TurnResult
		if err := json.Unmarshal(rawBlob, &turnRes); err == nil && strings.TrimSpace(turnRes.FinalText) != "" {
			report, parseErr := ParseReviewReport(turnRes.FinalText)
			if parseErr != nil {
				return nil, false, fmt.Errorf("parse candidate findings report: %w", parseErr)
			}
			cand.Findings = report.Findings
		} else {
			report, parseErr := ParseReviewReport(string(rawBlob))
			if parseErr != nil {
				return nil, false, fmt.Errorf("parse candidate findings blob: %w", parseErr)
			}
			cand.Findings = report.Findings
		}
	}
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
