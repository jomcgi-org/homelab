package itsaplan

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
)

type NewIssue struct {
	AssigneeUserID string `json:"assigneeUserId,omitempty"`
	DelegateUserID string `json:"delegateUserId,omitempty"`
	Priority       string `json:"priority,omitempty"`
	Title          string `json:"title"`
	Description    string `json:"description"`
	ColumnID       int64  `json:"columnId"`
	// ParentID files the issue as a subtask; LabelIDs labels it on create.
	ParentID int64   `json:"parentId,omitempty"`
	LabelIDs []int64 `json:"labelIds,omitempty"`
}

// CreateIssue deliberately leaves delegation until the real identifier is
// available and the final description can name it. itsaplan has no create
// idempotency key; the caller journals the send and reconciles its marker.
func (c *Client) CreateIssue(ctx context.Context, project string, in NewIssue) (*Issue, error) {
	var out Issue
	if err := c.do(ctx, c.Coordinator, http.MethodPost, "/projects/"+url.PathEscape(project)+"/issues", in, &out); err != nil {
		return nil, err
	}
	if out.ID <= 0 || out.Identifier == "" {
		return nil, errors.New("itsaplan: create returned no issue identity")
	}
	return &out, nil
}

// CreateAssessment replays the tracker transaction keyed by parent and work item.
func (c *Client) CreateAssessment(ctx context.Context, parent, work int64) (*Issue, error) {
	var out Issue
	err := c.do(ctx, c.Coordinator, http.MethodPost, "/issues/"+strconv.FormatInt(parent, 10)+"/factory-assessment", map[string]string{"workId": strconv.FormatInt(work, 10)}, &out)
	if err == nil && (out.ID <= 0 || out.Identifier == "") {
		err = errors.New("assessment receipt lacks issue identity")
	}
	return &out, err
}

type IssueUpdate struct {
	Position       *float64 `json:"position,omitempty"`
	StartDate      *string  `json:"startDate,omitempty"`
	LabelIDs       []int64  `json:"labelIds,omitempty"`
	Description    *string  `json:"description,omitempty"`
	DelegateUserID *string  `json:"delegateUserId,omitempty"`
	AssigneeUserID *string  `json:"assigneeUserId,omitempty"`
	ColumnID       *int64   `json:"columnId,omitempty"`
	// Priority is urgent, high, medium or low. Triage sets it (HOME-386).
	Priority *string `json:"priority,omitempty"`
}

func (c *Client) UpdateIssue(ctx context.Context, id int64, in IssueUpdate) error {
	return c.do(ctx, c.Coordinator, http.MethodPatch, "/issues/"+strconv.FormatInt(id, 10), in, nil)
}

// RestoreTriageField writes only the field changed by the audited operation.
func (c *Client) RestoreTriageField(ctx context.Context, issueID, actionID int64, op string) error {
	return c.do(ctx, c.Coordinator, http.MethodPost, "/issues/"+strconv.FormatInt(issueID, 10)+"/factory-triage-revert", map[string]string{"op": op, "actionId": strconv.FormatInt(actionID, 10)}, nil)
}

func (c *Client) RestoreLegacyPriority(ctx context.Context, issueID, actionID int64, audit json.RawMessage) error {
	return c.do(ctx, c.Coordinator, http.MethodPost, "/issues/"+strconv.FormatInt(issueID, 10)+"/factory-triage-revert", map[string]any{"actionId": strconv.FormatInt(actionID, 10), "op": "set_priority", "legacy": audit}, nil)
}

// SearchIssues searches descriptions too, including archived issues. Hits
// are only candidates: the caller reads each description for its exact marker.
func (c *Client) SearchIssues(ctx context.Context, project, marker string) ([]Issue, error) {
	var out []Issue
	q := url.Values{"q": {marker}, "limit": {"500"}}
	if err := c.do(ctx, c.Coordinator, http.MethodGet, "/projects/"+url.PathEscape(project)+"/issues/search?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	if out == nil || len(out) >= 500 {
		return nil, errors.New("itsaplan: incomplete issue search")
	}
	return out, nil
}

func (c *Client) CreateReviewFollowup(ctx context.Context, project, key string, issue NewIssue) error {
	request := struct {
		NewIssue
		Key string `json:"key"`
	}{issue, key}
	var receipt struct {
		ID int64 `json:"id"`
	}
	if err := c.do(ctx, c.Coordinator, http.MethodPost, "/projects/"+url.PathEscape(project)+"/factory-review-followups", request, &receipt); err != nil {
		return err
	}
	if receipt.ID <= 0 {
		return errors.New("missing review follow-up receipt")
	}
	return nil
}

type TriageRequest struct {
	BeforePriority string   `json:"beforePriority"`
	ReceiptOnly    bool     `json:"receiptOnly"`
	Priority       string   `json:"priority"`
	Position       float64  `json:"position"`
	Column         int64    `json:"column"`
	ActionID       string   `json:"actionId"`
	Op             string   `json:"op"`
	Target         string   `json:"target"`
	UpdatedAt      string   `json:"updatedAt"`
	Delegate       string   `json:"delegate"`
	Slots          int      `json:"slots"`
	Writers        []string `json:"writers"`
	Partition      [][]int  `json:"partition"`
	LocalRefusal   string   `json:"localRefusal"`
}

func (c *Client) ApplyTriage(ctx context.Context, id int64, req TriageRequest) (string, error) {
	var out struct{ Result, Check string }
	err := c.do(ctx, c.Coordinator, http.MethodPost, "/issues/"+strconv.FormatInt(id, 10)+"/factory-triage-v2", req, &out)
	if err != nil {
		return "", err
	}
	switch out.Result {
	case "done", "stale", "observed":
		return out.Result, nil
	case "refused":
		if out.Check != "" {
			return "refused/" + out.Check, nil
		}
	}
	return "", errors.New("invalid board action receipt")
}
