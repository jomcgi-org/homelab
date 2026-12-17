package author

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

const (
	defaultAuthorGitHubBaseURL = "https://api.github.com"
	maxAuthorGitHubBodyBytes   = 4 << 20
)

// HTTPArtifactsAdapter adapts review.HTTPArtifactsStore to AuthorArtifactsStore.
type HTTPArtifactsAdapter struct {
	Store *review.HTTPArtifactsStore
}

var _ AuthorArtifactsStore = (*HTTPArtifactsAdapter)(nil)

func (a *HTTPArtifactsAdapter) PutInput(ctx context.Context, turnID, name string, data []byte, contentType string) (activities.InputRef, error) {
	if a.Store == nil {
		return activities.InputRef{}, errors.New("author artifacts store not configured")
	}
	return a.Store.PutInput(ctx, turnID, name, data, contentType)
}

func (a *HTTPArtifactsAdapter) PutBlob(ctx context.Context, turnID, name string, data []byte, contentType string) (string, error) {
	if a.Store == nil {
		return "", errors.New("author artifacts store not configured")
	}
	return a.Store.PutBlob(ctx, turnID, name, data, contentType)
}

func (a *HTTPArtifactsAdapter) GetBlob(ctx context.Context, turnID, name string) ([]byte, string, error) {
	if a.Store == nil {
		return nil, "", errors.New("author artifacts store not configured")
	}
	data, err := a.Store.GetBlob(ctx, turnID, name)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:]), nil
}

func (a *HTTPArtifactsAdapter) SaveReviewCandidate(ctx context.Context, cand review.CandidateReview) error {
	if a.Store == nil {
		return errors.New("author artifacts store not configured")
	}
	return a.Store.SaveCandidate(ctx, cand)
}

// HTTPGitHubClient implements AuthorGitHubClient against the GitHub REST and
// GraphQL APIs using short-lived repository-scoped Author App tokens minted by
// factory-broker (/github/connector-token).
type HTTPGitHubClient struct {
	BaseURL    string
	Tokens     TokenSource
	HTTPClient *http.Client
}

var _ AuthorGitHubClient = (*HTTPGitHubClient)(nil)

func (c *HTTPGitHubClient) baseURL() string {
	if u := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/"); u != "" {
		return u
	}
	return defaultAuthorGitHubBaseURL
}

func (c *HTTPGitHubClient) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (c *HTTPGitHubClient) doJSON(ctx context.Context, owner, repo, method, relPath string, reqBody, respOut any) error {
	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(raw)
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
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAuthorGitHubBodyBytes))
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

type githubPullWire struct {
	Number  int    `json:"number"`
	NodeID  string `json:"node_id"`
	HTMLURL string `json:"html_url"`
	Title   string `json:"title"`
	Body    string `json:"body"`
	State   string `json:"state"`
	Merged  bool   `json:"merged"`
	Head    struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"base"`
}

func (w githubPullWire) toRecord() *PullRequestRecord {
	return &PullRequestRecord{
		Number:  w.Number,
		NodeID:  w.NodeID,
		URL:     w.HTMLURL,
		Title:   w.Title,
		Body:    w.Body,
		State:   w.State,
		Merged:  w.Merged,
		HeadRef: w.Head.Ref,
		HeadSHA: w.Head.SHA,
		BaseRef: w.Base.Ref,
		BaseSHA: w.Base.SHA,
	}
}

func (c *HTTPGitHubClient) GetPullRequest(ctx context.Context, owner, repo string, number int) (*PullRequestRecord, error) {
	var wire githubPullWire
	p := fmt.Sprintf("/repos/%s/%s/pulls/%d", url.PathEscape(owner), url.PathEscape(repo), number)
	if err := c.doJSON(ctx, owner, repo, http.MethodGet, p, nil, &wire); err != nil {
		return nil, err
	}
	rec := wire.toRecord()
	c.enrichPullRequestDelivery(ctx, owner, repo, number, rec)
	return rec, nil
}

// enrichPullRequestDelivery populates merge-queue state, required check rollup,
// review approval / changes-requested feedback, and merge-queue removal details
// via GitHub GraphQL (best-effort when GraphQL is unavailable in minimal mocks).
func (c *HTTPGitHubClient) enrichPullRequestDelivery(ctx context.Context, owner, repo string, number int, rec *PullRequestRecord) {
	if rec == nil || rec.Merged || strings.EqualFold(rec.State, "closed") {
		return
	}
	payload := map[string]any{
		"query": `query($owner: String!, $repo: String!, $number: Int!) {
  repository(owner: $owner, name: $repo) {
    pullRequest(number: $number) {
      reviewDecision
      mergeQueueEntry { state }
      commits(last: 1) {
        nodes {
          commit {
            statusCheckRollup { state }
          }
        }
      }
      reviews(last: 10) {
        nodes {
          state
          body
          author { login }
        }
      }
      timelineItems(last: 5, itemTypes: [REMOVED_FROM_MERGE_QUEUE_EVENT]) {
        nodes {
          ... on RemovedFromMergeQueueEvent {
            reason
            createdAt
          }
        }
      }
    }
  }
}`,
		"variables": map[string]any{
			"owner":  owner,
			"repo":   repo,
			"number": number,
		},
	}
	var resp struct {
		Data struct {
			Repository struct {
				PullRequest struct {
					ReviewDecision  string `json:"reviewDecision"`
					MergeQueueEntry *struct {
						State string `json:"state"`
					} `json:"mergeQueueEntry"`
					Commits struct {
						Nodes []struct {
							Commit struct {
								StatusCheckRollup *struct {
									State string `json:"state"`
								} `json:"statusCheckRollup"`
							} `json:"commit"`
						} `json:"nodes"`
					} `json:"commits"`
					Reviews struct {
						Nodes []struct {
							State  string `json:"state"`
							Body   string `json:"body"`
							Author struct {
								Login string `json:"login"`
							} `json:"author"`
						} `json:"nodes"`
					} `json:"reviews"`
					TimelineItems struct {
						Nodes []struct {
							Reason    string `json:"reason"`
							CreatedAt string `json:"createdAt"`
						} `json:"nodes"`
					} `json:"timelineItems"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := c.doJSON(ctx, owner, repo, http.MethodPost, "/graphql", payload, &resp); err != nil || len(resp.Errors) > 0 {
		return
	}
	pr := resp.Data.Repository.PullRequest
	rec.InMergeQueue = pr.MergeQueueEntry != nil && strings.TrimSpace(pr.MergeQueueEntry.State) != ""
	rec.ReviewApproved = strings.EqualFold(strings.TrimSpace(pr.ReviewDecision), "APPROVED")
	if len(pr.Commits.Nodes) > 0 && pr.Commits.Nodes[0].Commit.StatusCheckRollup != nil {
		st := strings.ToUpper(strings.TrimSpace(pr.Commits.Nodes[0].Commit.StatusCheckRollup.State))
		rec.RequiredChecksGreen = st == "SUCCESS"
	}
	if strings.EqualFold(strings.TrimSpace(pr.ReviewDecision), "CHANGES_REQUESTED") {
		var notes []string
		for _, rv := range pr.Reviews.Nodes {
			if strings.EqualFold(strings.TrimSpace(rv.State), "CHANGES_REQUESTED") && strings.TrimSpace(rv.Body) != "" {
				notes = append(notes, fmt.Sprintf("%s: %s", rv.Author.Login, strings.TrimSpace(rv.Body)))
			}
		}
		if len(notes) > 0 {
			rec.FeedbackSummary = strings.Join(notes, "\n\n")
		} else {
			rec.FeedbackSummary = "changes requested on PR"
		}
	}
	if !rec.InMergeQueue && len(pr.TimelineItems.Nodes) > 0 {
		last := pr.TimelineItems.Nodes[len(pr.TimelineItems.Nodes)-1]
		if reason := strings.TrimSpace(last.Reason); reason != "" {
			rec.RemovalReason = reason
			rec.RemovalCIFailure = strings.Contains(strings.ToUpper(reason), "MERGE_CHECKS_FAILED") ||
				strings.Contains(strings.ToUpper(reason), "CHECKS_FAILED")
			if ts, err := time.Parse(time.RFC3339, strings.TrimSpace(last.CreatedAt)); err == nil {
				rec.RemovalAt = ts
			}
		}
	}
}

// ListOpenPullRequests returns open PRs for HOME-1741-1 blocker admission.
func (c *HTTPGitHubClient) ListOpenPullRequests(ctx context.Context, owner, repo string) ([]OpenPullSummary, error) {
	p := fmt.Sprintf("/repos/%s/%s/pulls?state=open&per_page=100", url.PathEscape(owner), url.PathEscape(repo))
	var list []githubPullWire
	if err := c.doJSON(ctx, owner, repo, http.MethodGet, p, nil, &list); err != nil {
		return nil, err
	}
	out := make([]OpenPullSummary, 0, len(list))
	for _, w := range list {
		out = append(out, OpenPullSummary{
			Number: w.Number,
			Title:  w.Title,
			Body:   w.Body,
		})
	}
	return out, nil
}

func (c *HTTPGitHubClient) FindOpenPullRequestByBranch(ctx context.Context, owner, repo, branch string) (*PullRequestRecord, error) {
	q := url.Values{
		"state": {"open"},
		"head":  {owner + ":" + strings.TrimPrefix(branch, "refs/heads/")},
	}
	p := fmt.Sprintf("/repos/%s/%s/pulls?%s", url.PathEscape(owner), url.PathEscape(repo), q.Encode())
	var list []githubPullWire
	if err := c.doJSON(ctx, owner, repo, http.MethodGet, p, nil, &list); err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	return list[0].toRecord(), nil
}

func (c *HTTPGitHubClient) CreatePullRequest(ctx context.Context, owner, repo, title, body, headBranch, baseBranch string) (*PullRequestRecord, error) {
	payload := map[string]any{
		"title": title,
		"body":  body,
		"head":  strings.TrimPrefix(headBranch, "refs/heads/"),
		"base":  strings.TrimPrefix(baseBranch, "refs/heads/"),
	}
	p := fmt.Sprintf("/repos/%s/%s/pulls", url.PathEscape(owner), url.PathEscape(repo))
	var wire githubPullWire
	if err := c.doJSON(ctx, owner, repo, http.MethodPost, p, payload, &wire); err != nil {
		return nil, err
	}
	return wire.toRecord(), nil
}

func (c *HTTPGitHubClient) UpdatePullRequest(ctx context.Context, owner, repo string, number int, title, body string) (*PullRequestRecord, error) {
	payload := map[string]any{
		"title": title,
		"body":  body,
	}
	p := fmt.Sprintf("/repos/%s/%s/pulls/%d", url.PathEscape(owner), url.PathEscape(repo), number)
	var wire githubPullWire
	if err := c.doJSON(ctx, owner, repo, http.MethodPatch, p, payload, &wire); err != nil {
		return nil, err
	}
	return wire.toRecord(), nil
}

func (c *HTTPGitHubClient) CommentPullRequest(ctx context.Context, owner, repo string, number int, body string) (int64, error) {
	payload := map[string]string{"body": body}
	p := fmt.Sprintf("/repos/%s/%s/issues/%d/comments", url.PathEscape(owner), url.PathEscape(repo), number)
	var wire struct {
		ID int64 `json:"id"`
	}
	if err := c.doJSON(ctx, owner, repo, http.MethodPost, p, payload, &wire); err != nil {
		return 0, err
	}
	return wire.ID, nil
}

func (c *HTTPGitHubClient) ClosePullRequest(ctx context.Context, owner, repo string, number int) error {
	payload := map[string]string{"state": "closed"}
	p := fmt.Sprintf("/repos/%s/%s/pulls/%d", url.PathEscape(owner), url.PathEscape(repo), number)
	return c.doJSON(ctx, owner, repo, http.MethodPatch, p, payload, nil)
}

func (c *HTTPGitHubClient) EnqueuePullRequest(ctx context.Context, owner, repo, prNodeID, expectedHeadSHA, _ string) (string, error) {
	payload := map[string]any{
		"query": `mutation($id: ID!, $oid: GitObjectID!) { enqueuePullRequest(input: {pullRequestId: $id, expectedHeadOid: $oid}) { mergeQueueEntry { state } } }`,
		"variables": map[string]any{
			"id":  prNodeID,
			"oid": expectedHeadSHA,
		},
	}
	var resp struct {
		Data struct {
			EnqueuePullRequest struct {
				MergeQueueEntry struct {
					State string `json:"state"`
				} `json:"mergeQueueEntry"`
			} `json:"enqueuePullRequest"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := c.doJSON(ctx, owner, repo, http.MethodPost, "/graphql", payload, &resp); err != nil {
		return "", err
	}
	if len(resp.Errors) > 0 {
		return "", fmt.Errorf("github graphql enqueuePullRequest: %s", resp.Errors[0].Message)
	}
	return resp.Data.EnqueuePullRequest.MergeQueueEntry.State, nil
}

func (c *HTTPGitHubClient) DequeuePullRequest(ctx context.Context, owner, repo, prNodeID string) error {
	payload := map[string]any{
		"query": `mutation($id: ID!) { dequeuePullRequest(input: {id: $id}) { mergeQueueEntry { id } } }`,
		"variables": map[string]any{
			"id": prNodeID,
		},
	}
	var resp struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := c.doJSON(ctx, owner, repo, http.MethodPost, "/graphql", payload, &resp); err != nil {
		return err
	}
	if len(resp.Errors) > 0 {
		return fmt.Errorf("github graphql dequeuePullRequest: %s", resp.Errors[0].Message)
	}
	return nil
}

func (c *HTTPGitHubClient) GetRefSHA(ctx context.Context, owner, repo, ref string) (string, error) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(ref), "refs/")
	p := fmt.Sprintf("/repos/%s/%s/git/ref/%s", url.PathEscape(owner), url.PathEscape(repo), trimmed)
	var wire struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := c.doJSON(ctx, owner, repo, http.MethodGet, p, nil, &wire); err != nil {
		return "", err
	}
	return wire.Object.SHA, nil
}
