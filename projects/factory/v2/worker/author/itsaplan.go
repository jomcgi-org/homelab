package author

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
)

const (
	maxItsaplanBodyBytes = 1 << 20
	// A list has the full description of each issue of a column.
	maxItsaplanListBytes = 16 << 20
)

// ItsaplanClient calls the keyed Factory v2 upsert and decision routes in
// projects/factory/chart/files/itsaplan/factory.ts. Every HTTP 409 Conflict is
// wrapped via conflict.WrapHTTPStatus as a non-retryable Temporal error.
type ItsaplanClient struct {
	BaseURL    string
	APIKey     string
	APIKeyFile string
	HTTPClient *http.Client
}

// HumanGateRequest matches PUT /projects/:projectKey/factory-human-gates/:gateKey.
type HumanGateRequest struct {
	Title            string  `json:"title,omitempty"`
	Description      string  `json:"description,omitempty"`
	ColumnID         *int64  `json:"columnId,omitempty"`
	Priority         *string `json:"priority,omitempty"`
	AssigneeUserID   *string `json:"assigneeUserId,omitempty"`
	DelegateUserID   *string `json:"delegateUserId,omitempty"`
	ParentID         *int64  `json:"parentId,omitempty"`
	LabelIDs         []int64 `json:"labelIds,omitempty"`
	AdoptIssueID     *int64  `json:"adoptIssueId,omitempty"`
	ExpectedRevision *int    `json:"expectedRevision,omitempty"`
}

// HumanGateResponse matches the response of PUT .../factory-human-gates/:gateKey.
type HumanGateResponse struct {
	ID       int64  `json:"id"`
	GateKey  string `json:"gateKey"`
	Revision int    `json:"revision"`
	Created  bool   `json:"created"`
	Adopted  bool   `json:"adopted"`
}

// RunReceiptRequest matches PUT /issues/:issueId/factory-run-receipts/:receiptKey.
type RunReceiptRequest struct {
	Body             string         `json:"body,omitempty"`
	RunID            string         `json:"runId,omitempty"`
	TurnID           string         `json:"turnId,omitempty"`
	Status           string         `json:"status,omitempty"`
	Summary          string         `json:"summary,omitempty"`
	Metadata         map[string]any `json:"metadata,omitempty"`
	ExpectedRevision *int           `json:"expectedRevision,omitempty"`
}

// RunReceiptResponse matches the response of PUT .../factory-run-receipts/:receiptKey.
type RunReceiptResponse struct {
	ID         int64  `json:"id"`
	IssueID    int64  `json:"issueId"`
	ReceiptKey string `json:"receiptKey"`
	Revision   int    `json:"revision"`
	Created    bool   `json:"created"`
}

// ProposalRequest matches PUT /projects/:projectKey/factory-proposals/:proposalKey.
type ProposalRequest struct {
	Title            string   `json:"title"`
	Description      string   `json:"description,omitempty"`
	Choices          []string `json:"choices,omitempty"`
	ColumnID         *int64   `json:"columnId,omitempty"`
	Priority         *string  `json:"priority,omitempty"`
	AssigneeUserID   *string  `json:"assigneeUserId,omitempty"`
	DelegateUserID   *string  `json:"delegateUserId,omitempty"`
	ParentID         *int64   `json:"parentId,omitempty"`
	LabelIDs         []int64  `json:"labelIds,omitempty"`
	ExpectedRevision *int     `json:"expectedRevision,omitempty"`
}

// ProposalResponse matches the response of PUT .../factory-proposals/:proposalKey.
type ProposalResponse struct {
	ID          int64   `json:"id"`
	ProposalKey string  `json:"proposalKey"`
	Revision    int     `json:"revision"`
	Created     bool    `json:"created"`
	Decided     bool    `json:"decided"`
	Decision    string  `json:"decision,omitempty"`
	Choice      *string `json:"choice,omitempty"`
}

// DecideProposalRequest matches POST /projects/:projectKey/factory-proposals/:proposalKey/decide
// replacing Markdown choice/changelog scraping (HOME-644-1, HOME-538-1).
type DecideProposalRequest struct {
	Decision         string  `json:"decision"`
	Choice           string  `json:"choice,omitempty"`
	Comment          string  `json:"comment,omitempty"`
	ColumnID         *int64  `json:"columnId,omitempty"`
	AssigneeUserID   *string `json:"assigneeUserId,omitempty"`
	DelegateUserID   *string `json:"delegateUserId,omitempty"`
	ExpectedRevision *int    `json:"expectedRevision,omitempty"`
	IdempotencyKey   string  `json:"idempotencyKey,omitempty"`
}

// DecideProposalResponse matches the response of POST .../decide.
type DecideProposalResponse struct {
	ID          int64   `json:"id"`
	CommentID   int64   `json:"commentId"`
	ProposalKey string  `json:"proposalKey"`
	Decision    string  `json:"decision"`
	Choice      *string `json:"choice,omitempty"`
	Revision    int     `json:"revision"`
	Decided     bool    `json:"decided"`
	Created     bool    `json:"created"`
}

// CommentRequest matches PUT /issues/:issueId/factory-comments/:idempotencyKey.
type CommentRequest struct {
	Body             string `json:"body"`
	ReplyToID        *int64 `json:"replyToId,omitempty"`
	ExpectedRevision *int   `json:"expectedRevision,omitempty"`
}

// CommentResponse matches the response of PUT .../factory-comments/:idempotencyKey.
type CommentResponse struct {
	ID             int64  `json:"id"`
	IssueID        int64  `json:"issueId"`
	IdempotencyKey string `json:"idempotencyKey"`
	Revision       int    `json:"revision"`
	Created        bool   `json:"created"`
}

// KeyedTrackerClient is the interface consumed by AuthorApplyActivities and stop
// compensation for all keyed itsaplan writes.
type KeyedTrackerClient interface {
	PutHumanGate(ctx context.Context, projectKey, gateKey string, req HumanGateRequest) (HumanGateResponse, error)
	PutRunReceipt(ctx context.Context, issueID int64, receiptKey string, req RunReceiptRequest) (RunReceiptResponse, error)
	PutProposal(ctx context.Context, projectKey, proposalKey string, req ProposalRequest) (ProposalResponse, error)
	DecideProposal(ctx context.Context, projectKey, proposalKey string, req DecideProposalRequest) (DecideProposalResponse, error)
	PutComment(ctx context.Context, issueID int64, idempotencyKey string, req CommentRequest) (CommentResponse, error)
}

var (
	_ KeyedTrackerClient = (*ItsaplanClient)(nil)
	_ IssueReader        = (*ItsaplanClient)(nil)
	_ IssueCompleter     = (*ItsaplanClient)(nil)
	_ FeatureTracker     = (*ItsaplanClient)(nil)
)

// GetIssueDetail adds comments to the issue only for the author turn.
// Admission polls GetIssue directly so a feed outage cannot hide blockers.
func (c *ItsaplanClient) GetIssueDetail(ctx context.Context, issueID int64) (*IssueDetail, error) {
	detail, err := c.GetIssue(ctx, issueID)
	if err != nil {
		return nil, err
	}
	q := url.Values{"filter": {"comments"}, "limit": {"100"}, "order": {"desc"}}
	for range 100 {
		var page struct {
			Items []struct {
				Body      string `json:"body"`
				CreatedAt string `json:"createdAt"`
				Author    struct {
					Name string `json:"name"`
				} `json:"author"`
			} `json:"items"`
			NextCursor json.RawMessage `json:"nextCursor"`
		}
		path := fmt.Sprintf("/issues/%d/feed?%s", issueID, q.Encode())
		if err := c.doJSON(ctx, http.MethodGet, path, nil, &page); err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			if body := strings.TrimSpace(item.Body); body != "" {
				detail.Comments = append(detail.Comments, IssueComment{
					Author: item.Author.Name, Body: body, CreatedAt: item.CreatedAt,
				})
				if len(detail.Comments) == maxIssueComments {
					return detail, nil
				}
			}
		}
		cursor := string(page.NextCursor)
		if cursor == "" || cursor == "null" {
			return detail, nil
		}
		q.Set("cursor", cursor)
	}
	return nil, fmt.Errorf("itsaplan: issue %d exceeds 100 comment pages", issueID)
}

func (c *ItsaplanClient) GetIssue(ctx context.Context, issueID int64) (*IssueDetail, error) {
	if issueID <= 0 {
		return nil, errors.New("itsaplan: issueID is required")
	}
	var wire struct {
		ID          int64  `json:"id"`
		Identifier  string `json:"identifier"`
		Title       string `json:"title"`
		Description string `json:"description"`
		BlockedBy   []struct {
			ID         int64  `json:"id"`
			Identifier string `json:"identifier"`
			Title      string `json:"title"`
			Archived   bool   `json:"archived"`
			Column     *struct {
				Category string `json:"category"`
			} `json:"column"`
			Labels []struct {
				Name string `json:"name"`
			} `json:"labels"`
			SubIssues []struct {
				ID         int64  `json:"id"`
				Identifier string `json:"identifier"`
				Title      string `json:"title"`
				Archived   bool   `json:"archived"`
				Column     *struct {
					Category string `json:"category"`
				} `json:"column"`
			} `json:"subIssues"`
		} `json:"blockedBy"`
		Links []struct {
			Kind      string `json:"kind"`
			Direction string `json:"direction"`
			Issue     *struct {
				ID         int64  `json:"id"`
				Identifier string `json:"identifier"`
				Title      string `json:"title"`
				ColumnID   int64  `json:"columnId"`
				Archived   bool   `json:"archived"`
			} `json:"issue"`
		} `json:"links"`
	}
	p := fmt.Sprintf("/issues/%d", issueID)
	if err := c.doJSON(ctx, http.MethodGet, p, nil, &wire); err != nil {
		return nil, err
	}
	detail := &IssueDetail{
		ID:          wire.ID,
		Identifier:  wire.Identifier,
		Title:       wire.Title,
		Description: wire.Description,
	}
	seenBlocker := make(map[int64]bool, len(wire.BlockedBy))
	for _, b := range wire.BlockedBy {
		seenBlocker[b.ID] = true
		st := ""
		if b.Column != nil {
			st = b.Column.Category
		}
		var labels []string
		for _, l := range b.Labels {
			if strings.TrimSpace(l.Name) != "" {
				labels = append(labels, l.Name)
			}
		}
		var subs []BlockerSubIssue
		for _, sub := range b.SubIssues {
			sst := ""
			if sub.Column != nil {
				sst = sub.Column.Category
			}
			subs = append(subs, BlockerSubIssue{
				ID:         sub.ID,
				Identifier: sub.Identifier,
				Title:      sub.Title,
				StateType:  sst,
				Archived:   sub.Archived,
			})
		}
		detail.Blockers = append(detail.Blockers, BlockerInfo{
			ID:         b.ID,
			Identifier: b.Identifier,
			Title:      b.Title,
			StateType:  st,
			Archived:   b.Archived,
			Labels:     labels,
			SubIssues:  subs,
		})
	}
	for _, lk := range wire.Links {
		kind := strings.ToLower(strings.TrimSpace(lk.Kind))
		dir := strings.ToLower(strings.TrimSpace(lk.Direction))
		isBlocker := (kind == "blocks" && dir == "inward") || (kind == "blocked_by" && dir != "inward")
		if !isBlocker || lk.Issue == nil || seenBlocker[lk.Issue.ID] {
			continue
		}
		seenBlocker[lk.Issue.ID] = true
		st := "unstarted"
		switch lk.Issue.ColumnID {
		case 4:
			st = "completed"
		case 5:
			st = "canceled"
		}
		detail.Blockers = append(detail.Blockers, BlockerInfo{
			ID:         lk.Issue.ID,
			Identifier: lk.Issue.Identifier,
			Title:      lk.Issue.Title,
			StateType:  st,
			Archived:   lk.Issue.Archived,
		})
	}
	return detail, nil
}

// CompleteIssue moves a merged work item to the project's completed (Done)
// column and clears its delegate so reconcilers never re-dispatch it after
// Temporal workflow retention expires.
func (c *ItsaplanClient) CompleteIssue(ctx context.Context, projectKey string, issueID int64) error {
	if strings.TrimSpace(projectKey) == "" || issueID <= 0 {
		return errors.New("itsaplan: projectKey and issueID are required")
	}
	proj, err := c.GetProject(ctx, projectKey)
	if err != nil {
		return err
	}
	var doneColID int64
	for _, col := range proj.Columns {
		if strings.EqualFold(strings.TrimSpace(col.StateType), "completed") ||
			strings.EqualFold(strings.TrimSpace(col.Name), "done") {
			doneColID = col.ID
			break
		}
	}
	if doneColID == 0 {
		return fmt.Errorf("itsaplan: no completed column found in project %q", projectKey)
	}
	body := map[string]any{
		"columnId":       doneColID,
		"delegateUserId": nil,
	}
	return c.doJSON(ctx, http.MethodPatch, fmt.Sprintf("/issues/%d", issueID), body, nil)
}

// FeatureTracker is the part of the tracker that the orchestrator intents use.
type FeatureTracker interface {
	KeyedTrackerClient
	IssueReader
	IssueCompleter
	GetProject(ctx context.Context, projectKey string) (*TrackerProject, error)
	GetTrackerIssue(ctx context.Context, issueID int64) (*TrackerIssue, error)
	FindTrackerIssue(ctx context.Context, projectKey, issueKey string) (*TrackerIssue, error)
	ListTrackerIssues(ctx context.Context, projectKey string, columnID int64) ([]TrackerIssue, error)
	PatchIssue(ctx context.Context, issueID int64, fields map[string]any) error
	BlockIssue(ctx context.Context, blockerID, issueID int64) error
	CreateLabel(ctx context.Context, projectKey, name string) (int64, error)
}

// TrackerProject has the columns, labels and members of a project.
type TrackerProject struct {
	Columns []struct {
		ID        int64  `json:"id"`
		Name      string `json:"name"`
		StateType string `json:"stateType"`
	} `json:"columns"`
	Labels []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"labels"`
	Assignees []struct {
		UserID   string `json:"userId"`
		Username string `json:"username"`
		Kind     string `json:"kind"`
	} `json:"assignees"`
}

// TrackerIssueRef names a parent, a sub-issue or a linked issue.
type TrackerIssueRef struct {
	ID         int64  `json:"id"`
	Identifier string `json:"identifier"`
	Title      string `json:"title"`
	ColumnID   int64  `json:"columnId"`
	Archived   bool   `json:"archived"`
}

// TrackerIssue is GET /issues/{id} with its owner, parent and sub-issues.
type TrackerIssue struct {
	TrackerIssueRef
	Description    string            `json:"description"`
	Priority       *string           `json:"priority"`
	AssigneeUserID *string           `json:"assigneeUserId"`
	ArchivedAt     *string           `json:"archivedAt"`
	LabelIDs       []int64           `json:"labelIds"`
	ParentID       *int64            `json:"parentId"`
	Parent         *TrackerIssueRef  `json:"parent"`
	Subtasks       []TrackerIssueRef `json:"subtasks"`
	Labels         []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"labels"`
	Checklists []struct {
		Title string `json:"title"`
		Items []struct {
			Content string `json:"content"`
		} `json:"items"`
	} `json:"checklists"`
	Links []struct {
		Kind      string           `json:"kind"`
		Direction string           `json:"direction"`
		Issue     *TrackerIssueRef `json:"issue"`
	} `json:"links"`
}

func (c *ItsaplanClient) GetProject(ctx context.Context, projectKey string) (*TrackerProject, error) {
	if strings.TrimSpace(projectKey) == "" {
		return nil, errors.New("itsaplan: projectKey is required")
	}
	var out TrackerProject
	if err := c.doJSON(ctx, http.MethodGet, "/projects/"+url.PathEscape(strings.TrimSpace(projectKey)), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *ItsaplanClient) GetTrackerIssue(ctx context.Context, issueID int64) (*TrackerIssue, error) {
	if issueID <= 0 {
		return nil, errors.New("itsaplan: issueID is required")
	}
	var out TrackerIssue
	if err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/issues/%d", issueID), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FindTrackerIssue reads an issue of any column by its key, or nil when the
// project has none. The search ranks an exact key first.
func (c *ItsaplanClient) FindTrackerIssue(ctx context.Context, projectKey, issueKey string) (*TrackerIssue, error) {
	if strings.TrimSpace(projectKey) == "" || strings.TrimSpace(issueKey) == "" {
		return nil, errors.New("itsaplan: projectKey and issueKey are required")
	}
	var hits []TrackerIssueRef
	path := fmt.Sprintf("/projects/%s/issues/search?q=%s&limit=20", url.PathEscape(strings.TrimSpace(projectKey)), url.QueryEscape(issueKey))
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &hits); err != nil {
		return nil, err
	}
	for _, hit := range hits {
		if hit.Identifier == issueKey {
			return c.GetTrackerIssue(ctx, hit.ID)
		}
	}
	return nil, nil
}

// ListTrackerIssues lists the issues of one column. A row has no links and no
// sub-issues, so read an issue with GetTrackerIssue before a decision on it.
func (c *ItsaplanClient) ListTrackerIssues(ctx context.Context, projectKey string, columnID int64) ([]TrackerIssue, error) {
	if strings.TrimSpace(projectKey) == "" || columnID <= 0 {
		return nil, errors.New("itsaplan: projectKey and columnID are required")
	}
	var out []TrackerIssue
	path := fmt.Sprintf("/projects/%s/issues?columnId=%d&limit=500", url.PathEscape(strings.TrimSpace(projectKey)), columnID)
	if err := c.doJSONUpTo(ctx, maxItsaplanListBytes, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *ItsaplanClient) PatchIssue(ctx context.Context, issueID int64, fields map[string]any) error {
	if issueID <= 0 || len(fields) == 0 {
		return errors.New("itsaplan: issueID and fields are required")
	}
	return c.doJSON(ctx, http.MethodPatch, fmt.Sprintf("/issues/%d", issueID), fields, nil)
}

// BlockIssue links blockerID as a blocker of issueID. itsaplan answers 409 for
// a link that exists.
func (c *ItsaplanClient) BlockIssue(ctx context.Context, blockerID, issueID int64) error {
	if blockerID <= 0 || issueID <= 0 {
		return errors.New("itsaplan: both issues of a link are required")
	}
	err := c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/issues/%d/links", blockerID),
		map[string]any{"targetIssueId": issueID, "kind": "blocks"}, nil)
	if conflict.IsConflict(err) {
		return nil
	}
	return err
}

func (c *ItsaplanClient) CreateLabel(ctx context.Context, projectKey, name string) (int64, error) {
	if strings.TrimSpace(projectKey) == "" || strings.TrimSpace(name) == "" {
		return 0, errors.New("itsaplan: projectKey and label name are required")
	}
	var out struct {
		ID int64 `json:"id"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/projects/"+url.PathEscape(projectKey)+"/labels", map[string]string{"name": name}, &out); err != nil {
		return 0, err
	}
	if out.ID <= 0 {
		return 0, fmt.Errorf("itsaplan: label %q has no ID", name)
	}
	return out.ID, nil
}

func (c *ItsaplanClient) PutHumanGate(ctx context.Context, projectKey, gateKey string, req HumanGateRequest) (HumanGateResponse, error) {
	if strings.TrimSpace(projectKey) == "" || strings.TrimSpace(gateKey) == "" {
		return HumanGateResponse{}, errors.New("itsaplan: projectKey and gateKey are required")
	}
	p := fmt.Sprintf("/projects/%s/factory-human-gates/%s", url.PathEscape(projectKey), url.PathEscape(gateKey))
	var out HumanGateResponse
	if err := c.doJSON(ctx, http.MethodPut, p, req, &out); err != nil {
		return HumanGateResponse{}, err
	}
	return out, nil
}

func (c *ItsaplanClient) PutRunReceipt(ctx context.Context, issueID int64, receiptKey string, req RunReceiptRequest) (RunReceiptResponse, error) {
	if issueID <= 0 || strings.TrimSpace(receiptKey) == "" {
		return RunReceiptResponse{}, errors.New("itsaplan: issueID and receiptKey are required")
	}
	p := fmt.Sprintf("/issues/%d/factory-run-receipts/%s", issueID, url.PathEscape(receiptKey))
	var out RunReceiptResponse
	if err := c.doJSON(ctx, http.MethodPut, p, req, &out); err != nil {
		return RunReceiptResponse{}, err
	}
	return out, nil
}

func (c *ItsaplanClient) PutProposal(ctx context.Context, projectKey, proposalKey string, req ProposalRequest) (ProposalResponse, error) {
	if strings.TrimSpace(projectKey) == "" || strings.TrimSpace(proposalKey) == "" {
		return ProposalResponse{}, errors.New("itsaplan: projectKey and proposalKey are required")
	}
	p := fmt.Sprintf("/projects/%s/factory-proposals/%s", url.PathEscape(projectKey), url.PathEscape(proposalKey))
	var out ProposalResponse
	if err := c.doJSON(ctx, http.MethodPut, p, req, &out); err != nil {
		return ProposalResponse{}, err
	}
	return out, nil
}

func (c *ItsaplanClient) DecideProposal(ctx context.Context, projectKey, proposalKey string, req DecideProposalRequest) (DecideProposalResponse, error) {
	if strings.TrimSpace(projectKey) == "" || strings.TrimSpace(proposalKey) == "" || strings.TrimSpace(req.Decision) == "" {
		return DecideProposalResponse{}, errors.New("itsaplan: projectKey, proposalKey, and decision are required")
	}
	p := fmt.Sprintf("/projects/%s/factory-proposals/%s/decide", url.PathEscape(projectKey), url.PathEscape(proposalKey))
	var out DecideProposalResponse
	if err := c.doJSON(ctx, http.MethodPost, p, req, &out); err != nil {
		return DecideProposalResponse{}, err
	}
	return out, nil
}

func (c *ItsaplanClient) PutComment(ctx context.Context, issueID int64, idempotencyKey string, req CommentRequest) (CommentResponse, error) {
	if issueID <= 0 || strings.TrimSpace(idempotencyKey) == "" || strings.TrimSpace(req.Body) == "" {
		return CommentResponse{}, errors.New("itsaplan: issueID, idempotencyKey, and body are required")
	}
	p := fmt.Sprintf("/issues/%d/factory-comments/%s", issueID, url.PathEscape(idempotencyKey))
	var out CommentResponse
	if err := c.doJSON(ctx, http.MethodPut, p, req, &out); err != nil {
		return CommentResponse{}, err
	}
	return out, nil
}

func (c *ItsaplanClient) doJSON(ctx context.Context, method, path string, body any, out any) error {
	return c.doJSONUpTo(ctx, maxItsaplanBodyBytes, method, path, body, out)
}

func (c *ItsaplanClient) doJSONUpTo(ctx context.Context, maxBytes int64, method, path string, body any, out any) error {
	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if base == "" {
		return errors.New("itsaplan base URL not configured")
	}
	var bodyReader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("itsaplan marshal request: %w", err)
		}
		bodyReader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, bodyReader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	apiKey, err := c.resolveAPIKey()
	if err != nil {
		return err
	}
	if apiKey != "" {
		req.Header.Set("x-api-key", apiKey)
	}

	hc := c.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("itsaplan %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	if err != nil {
		return fmt.Errorf("itsaplan read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		detail := strings.TrimSpace(string(raw))
		if detail == "" {
			detail = http.StatusText(resp.StatusCode)
		}
		return conflict.WrapHTTPStatus(resp.StatusCode, "itsaplan", detail)
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("itsaplan decode %s %s: %w", method, path, err)
		}
	}
	return nil
}

func (c *ItsaplanClient) resolveAPIKey() (string, error) {
	if key := strings.TrimSpace(c.APIKey); key != "" {
		return key, nil
	}
	if path := strings.TrimSpace(c.APIKeyFile); path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("read itsaplan API key file: %w", err)
		}
		return strings.TrimSpace(string(raw)), nil
	}
	return "", nil
}
