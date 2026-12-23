// invariant: HOME-138-1
// invariant: HOME-1513-1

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
	"strconv"
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
)

// WorkItemGenerationRecord mirrors factory-artifacts' work_item_generation response.
type WorkItemGenerationRecord struct {
	WorkItemKey    string    `json:"work_item_key"`
	StopGeneration int64     `json:"stop_generation"`
	State          string    `json:"state"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// WriteIntentRecord mirrors factory-artifacts' external_write_intent response.
type WriteIntentRecord struct {
	IntentID       string     `json:"intent_id"`
	WorkItemKey    string     `json:"work_item_key"`
	StopGeneration int64      `json:"stop_generation"`
	ActionKind     string     `json:"action_kind"`
	PayloadDigest  string     `json:"payload_digest"`
	Status         string     `json:"status"`
	ExternalID     string     `json:"external_id,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	SettledAt      *time.Time `json:"settled_at,omitempty"`
}

// WorkItemStateRecord mirrors GET /internal/v1/work-items/{key}.
type WorkItemStateRecord struct {
	Generation WorkItemGenerationRecord `json:"generation"`
	Intents    []WriteIntentRecord      `json:"intents"`
}

// ReserveIntentRequest is sent to POST /internal/v1/work-items/{key}/intents/reserve.
type ReserveIntentRequest struct {
	IntentID               string `json:"intent_id"`
	ExpectedStopGeneration int64  `json:"expected_stop_generation"`
	ActionKind             string `json:"action_kind"`
	PayloadDigest          string `json:"payload_digest"`
}

// SettleIntentRequest is sent to POST /internal/v1/work-items/{key}/intents/{intent_id}/settle.
type SettleIntentRequest struct {
	Status     string `json:"status"`
	ExternalID string `json:"external_id,omitempty"`
}

// HTTPWorkItemFencingClient implements WorkItemFencingClient against
// factory-artifacts' /internal/v1/work-items/* endpoints.
type HTTPWorkItemFencingClient struct {
	BaseURL    string
	TokenFile  string
	HTTPClient *http.Client
}

var _ WorkItemFencingClient = (*HTTPWorkItemFencingClient)(nil)

func (c *HTTPWorkItemFencingClient) StopWorkItem(ctx context.Context, workItemKey string) (WorkItemGenerationRecord, error) {
	p := "/internal/v1/work-items/" + url.PathEscape(workItemKey) + "/stop"
	var out WorkItemGenerationRecord
	if _, err := c.doJSON(ctx, http.MethodPost, p, nil, &out); err != nil {
		return WorkItemGenerationRecord{}, err
	}
	return out, nil
}

func (c *HTTPWorkItemFencingClient) ReserveWriteIntent(ctx context.Context, workItemKey string, req ReserveIntentRequest) (WriteIntentRecord, bool, error) {
	p := "/internal/v1/work-items/" + url.PathEscape(workItemKey) + "/intents/reserve"
	var out WriteIntentRecord
	status, err := c.doJSON(ctx, http.MethodPost, p, req, &out)
	if err != nil {
		return WriteIntentRecord{}, false, err
	}
	return out, status == http.StatusCreated, nil
}

func (c *HTTPWorkItemFencingClient) SettleWriteIntent(ctx context.Context, workItemKey, intentID string, req SettleIntentRequest) (WriteIntentRecord, error) {
	p := "/internal/v1/work-items/" + url.PathEscape(workItemKey) + "/intents/" + url.PathEscape(intentID) + "/settle"
	var out WriteIntentRecord
	if _, err := c.doJSON(ctx, http.MethodPost, p, req, &out); err != nil {
		return WriteIntentRecord{}, err
	}
	return out, nil
}

func (c *HTTPWorkItemFencingClient) GetWorkItemState(ctx context.Context, workItemKey string) (WorkItemStateRecord, error) {
	p := "/internal/v1/work-items/" + url.PathEscape(workItemKey)
	var out WorkItemStateRecord
	if _, err := c.doJSON(ctx, http.MethodGet, p, nil, &out); err != nil {
		return WorkItemStateRecord{}, err
	}
	return out, nil
}

func (c *HTTPWorkItemFencingClient) doJSON(ctx context.Context, method, path string, body any, out any) (int, error) {
	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if base == "" {
		return 0, errors.New("factory-artifacts base URL not configured")
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, reader)
	if err != nil {
		return 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if strings.TrimSpace(c.TokenFile) != "" {
		tokBytes, err := os.ReadFile(c.TokenFile)
		if err != nil {
			return 0, fmt.Errorf("read artifacts bearer token: %w", err)
		}
		if tok := strings.TrimSpace(string(tokBytes)); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	hc := c.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, err
	}
	if resp.StatusCode == http.StatusConflict {
		var errBody struct {
			FactoryError string `json:"factory_error"`
			Error        string `json:"error"`
		}
		if json.Unmarshal(raw, &errBody) == nil && (errBody.FactoryError == "stale_generation" || errBody.Error == "stale_generation") {
			return resp.StatusCode, temporal.NewNonRetryableApplicationError("stale_generation", "StaleGeneration", ErrStaleGeneration)
		}
		return resp.StatusCode, conflict.WrapHTTPStatus(resp.StatusCode, "factory-artifacts", strings.TrimSpace(string(raw)))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, conflict.WrapHTTPStatus(resp.StatusCode, "factory-artifacts", strings.TrimSpace(string(raw)))
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}

// IsStaleGeneration reports whether err indicates a stop_generation fencing rejection.
func IsStaleGeneration(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrStaleGeneration) {
		return true
	}
	var appErr *temporal.ApplicationError
	if errors.As(err, &appErr) {
		return appErr.Type() == "StaleGeneration" || strings.Contains(appErr.Message(), "stale_generation")
	}
	return false
}

// CompensateStoppedWorkItem implements HOME-138-1 reconciliation after a work
// item stop:
//  1. Dequeues any late merge-queue enqueue intents or active PR merge-queue entries.
//  2. Reconciles late-created open PRs (from recorded intents or branch lookup):
//     posts an explanatory stop comment and closes each open PR.
//  3. Records already-merged PRs via keyed itsaplan comment WITHOUT ever moving
//     the stopped issue to Done.
//  4. Settles every reconciled external_write_intent as compensated.
func CompensateStoppedWorkItem(
	ctx context.Context,
	fencing WorkItemFencingClient,
	gh AuthorGitHubClient,
	tracker KeyedTrackerClient,
	in StopCompensationInput,
) (StopCompensationResult, error) {
	res := StopCompensationResult{
		MovedIssueToDone: false,
	}
	owner, repo, err := splitRepository(in.Repository)
	if err != nil {
		return res, err
	}

	var intents []WriteIntentRecord
	if fencing != nil {
		// RecordStopGeneration created the row, so each error is an outage.
		// The run tries again: an unread intent or branch can hide an open PR.
		st, err := fencing.GetWorkItemState(ctx, in.WorkItemKey)
		if err != nil {
			return res, fmt.Errorf("stop compensation read intents: %w", err)
		}
		intents = st.Intents
	}

	// Collect candidate PR numbers and node IDs from both input and recorded intents.
	prSet := map[int]string{}
	if in.PRNumber > 0 {
		prSet[in.PRNumber] = in.PRNodeID
	}
	for _, it := range intents {
		if it.Status == IntentStatusCompensated || it.Status == IntentStatusAborted {
			continue
		}
		if num, nodeID := parseExternalPRRef(it.ExternalID); num > 0 {
			if _, ok := prSet[num]; !ok || prSet[num] == "" {
				prSet[num] = nodeID
			}
		}
	}

	// Reconcile any late-created open PR on the branch whose create response was lost (HOME-138-1).
	if gh != nil && strings.TrimSpace(in.Branch) != "" {
		found, err := gh.FindOpenPullRequestByBranch(ctx, owner, repo, in.Branch)
		if err != nil {
			return res, fmt.Errorf("stop compensation find PR of %s: %w", in.Branch, err)
		}
		if found != nil && found.Number > 0 {
			if _, ok := prSet[found.Number]; !ok || prSet[found.Number] == "" {
				prSet[found.Number] = found.NodeID
			}
		}
	}

	// Reconcile every discovered PR.
	for prNum, nodeID := range prSet {
		if gh == nil {
			continue
		}
		pr, err := gh.GetPullRequest(ctx, owner, repo, prNum)
		if err != nil {
			return res, fmt.Errorf("stop compensation read PR #%d: %w", prNum, err)
		}
		if pr.NodeID != "" {
			nodeID = pr.NodeID
		}
		if pr.InMergeQueue && nodeID != "" {
			if err := gh.DequeuePullRequest(ctx, owner, repo, nodeID); err != nil {
				return res, fmt.Errorf("stop compensation dequeue PR #%d: %w", prNum, err)
			}
			res.DequeuedPRNumbers = append(res.DequeuedPRNumbers, prNum)
		}
		switch {
		case pr.Merged:
			// Record already-merged PR without moving the stopped issue to Done.
			res.MergedPRNumbers = append(res.MergedPRNumbers, prNum)
			if tracker != nil && in.IssueID > 0 {
				key := fmt.Sprintf("stop-comp-merged-g%d-pr%d", in.StopGeneration, prNum)
				body := fmt.Sprintf(
					"Work item %s was stopped (generation %d), but PR #%d was already merged on GitHub. "+
						"Recorded for operator visibility without moving the stopped issue to Done.",
					in.IssueKey, in.StopGeneration, prNum,
				)
				cResp, err := tracker.PutComment(ctx, in.IssueID, key, CommentRequest{Body: body})
				if err != nil {
					return res, fmt.Errorf("stop compensation record merged PR #%d: %w", prNum, err)
				}
				res.RecordedCommentID = cResp.ID
			}
		case strings.EqualFold(pr.State, "open"):
			comment := fmt.Sprintf(
				"Closing PR #%d because work item %s was stopped (stop_generation=%d, requested_by=%s, reason=%s).",
				prNum, in.IssueKey, in.StopGeneration, in.RequestedBy, in.Reason,
			)
			if err := commentOnce(ctx, fencing, in, prNum, func() error {
				_, err := gh.CommentPullRequest(ctx, owner, repo, prNum, comment)
				return err
			}); err != nil {
				return res, fmt.Errorf("stop compensation comment PR #%d: %w", prNum, err)
			}
			if err := gh.ClosePullRequest(ctx, owner, repo, prNum); err != nil {
				return res, fmt.Errorf("stop compensation close PR #%d: %w", prNum, err)
			}
			res.ClosedPRNumbers = append(res.ClosedPRNumbers, prNum)
		}
	}

	// Mark every active/settled intent compensated in Postgres.
	if fencing != nil {
		for _, it := range intents {
			if it.Status == IntentStatusCompensated || it.Status == IntentStatusAborted || it.ActionKind == IntentActionStopComment {
				continue
			}
			if _, err := fencing.SettleWriteIntent(ctx, in.WorkItemKey, it.IntentID, SettleIntentRequest{
				Status:     IntentStatusCompensated,
				ExternalID: it.ExternalID,
			}); err != nil {
				return res, fmt.Errorf("stop compensation settle intent %s: %w", it.IntentID, err)
			}
			res.CompensatedCount++
		}
	}

	res.Summary = fmt.Sprintf(
		"stopped gen=%d: dequeued=%d closed=%d merged_recorded=%d intents=%d",
		in.StopGeneration, len(res.DequeuedPRNumbers), len(res.ClosedPRNumbers), len(res.MergedPRNumbers), res.CompensatedCount,
	)
	return res, nil
}

// commentOnce posts the comment that explains why a PR closes. The
// compensation tries again for a day, so an intent records that GitHub has
// the comment.
func commentOnce(ctx context.Context, fencing WorkItemFencingClient, in StopCompensationInput, prNum int, post func() error) error {
	if fencing == nil {
		return post()
	}
	id := fmt.Sprintf("stop-comment:%s:g%d:pr%d", in.WorkItemKey, in.StopGeneration, prNum)
	it, _, err := fencing.ReserveWriteIntent(ctx, in.WorkItemKey, ReserveIntentRequest{
		IntentID:               id,
		ExpectedStopGeneration: in.StopGeneration,
		ActionKind:             IntentActionStopComment,
		PayloadDigest:          digestStrings(in.Repository, fmt.Sprint(prNum)),
	})
	if err != nil {
		return err
	}
	if it.Status == IntentStatusSettled {
		return nil
	}
	if err := post(); err != nil {
		return err
	}
	_, err = fencing.SettleWriteIntent(ctx, in.WorkItemKey, id, SettleIntentRequest{
		Status:     IntentStatusSettled,
		ExternalID: formatExternalPRRef(prNum, ""),
	})
	return err
}

func parseExternalPRRef(ext string) (int, string) {
	ext = strings.TrimSpace(ext)
	if ext == "" {
		return 0, ""
	}
	// Format: "pr#<number>" or "pr#<number>:<nodeID>"
	if !strings.HasPrefix(ext, "pr#") {
		return 0, ""
	}
	rest := strings.TrimPrefix(ext, "pr#")
	numPart, nodeID, _ := strings.Cut(rest, ":")
	n, err := strconv.Atoi(strings.TrimSpace(numPart))
	if err != nil || n <= 0 {
		return 0, ""
	}
	return n, strings.TrimSpace(nodeID)
}

func formatExternalPRRef(prNumber int, nodeID string) string {
	if strings.TrimSpace(nodeID) != "" {
		return fmt.Sprintf("pr#%d:%s", prNumber, strings.TrimSpace(nodeID))
	}
	return fmt.Sprintf("pr#%d", prNumber)
}
