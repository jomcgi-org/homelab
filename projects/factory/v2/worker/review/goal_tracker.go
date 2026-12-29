package review

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/criteria"
)

// GoalTracker reads HOME issues. A missing issue gives (nil, nil) from
// GetIssue and (false, nil) from IsOpen. A failed read gives an error.
type GoalTracker interface {
	GetIssue(ctx context.Context, key string) (*GoalIssue, error)
	IsOpen(ctx context.Context, key string) (bool, error)
}

type GoalIssue struct {
	ID          int64                `json:"id"`
	Key         string               `json:"identifier"`
	Title       string               `json:"title"`
	Description string               `json:"description"`
	Checklists  []criteria.Checklist `json:"checklists"`
	ColumnID    int64                `json:"columnId"`
	ArchivedAt  *string              `json:"archivedAt"`
	// Only verified authorship of the original text and its edits permits
	// a spike. The issue endpoint supplies no such proof.
	TrustedText bool `json:"-"`
}

var (
	goalRef = regexp.MustCompile(`\bRefs[ \t]+(HOME-[1-9][0-9]*)\b`)
	goalKey = regexp.MustCompile(`\bHOME-[1-9][0-9]*\b`)
)

func validGoalKey(key string) bool {
	number, ok := strings.CutPrefix(key, "HOME-")
	n, err := strconv.ParseInt(number, 10, 64)
	return ok && err == nil && n > 0 && strconv.FormatInt(n, 10) == number
}

// ResolveGoalIssue returns an empty key when the public check cannot use
// private issue evidence. The factory branch takes precedence over all text.
func ResolveGoalIssue(pr PullRequest, commits []Commit, policy GatePolicy) string {
	if pr.Author == "jomcgi-factory[bot]" {
		branch, ok := strings.CutPrefix(pr.HeadRef, "factory/")
		if key := strings.ToUpper(branch); ok && validGoalKey(key) {
			return key
		}
		return ""
	}
	if strings.TrimSpace(pr.Author) == "" || !containsFold(policy.HumanApprovers, pr.Author) {
		return ""
	}
	firstRef := func(text string) string {
		if m := goalRef.FindStringSubmatch(text); m != nil && validGoalKey(m[1]) {
			return m[1]
		}
		return ""
	}
	if key := firstRef(pr.Body); key != "" {
		return key
	}
	for _, commit := range commits {
		if key := firstRef(commit.Message); key != "" {
			return key
		}
	}
	return ""
}

// HTTPGoalTracker reads itsaplan with the reviewer's project key.
type HTTPGoalTracker struct {
	BaseURL    string
	APIKey     string
	APIKeyFile string
	HTTPClient *http.Client
}

func (c *HTTPGoalTracker) GetIssue(ctx context.Context, key string) (*GoalIssue, error) {
	if !validGoalKey(key) {
		return nil, fmt.Errorf("%w: invalid HOME issue key", errOutage)
	}
	var issue GoalIssue
	found, err := c.get(ctx, "/projects/HOME/issues/"+strings.TrimPrefix(key, "HOME-"), &issue)
	if err != nil || !found {
		return nil, err
	}
	if issue.ID <= 0 || issue.Key != key {
		return nil, fmt.Errorf("%w: invalid or moved HOME issue", errOutage)
	}
	return &issue, nil
}

func (c *HTTPGoalTracker) IsOpen(ctx context.Context, key string) (bool, error) {
	issue, err := c.GetIssue(ctx, key)
	if err != nil || issue == nil || issue.ArchivedAt != nil {
		return false, err
	}
	var project struct {
		Columns []struct {
			ID        int64  `json:"id"`
			StateType string `json:"stateType"`
		} `json:"columns"`
	}
	found, err := c.get(ctx, "/projects/HOME", &project)
	if err != nil {
		return false, err
	}
	if found && issue.ColumnID > 0 {
		for _, column := range project.Columns {
			if column.ID == issue.ColumnID {
				switch column.StateType {
				case "backlog", "unstarted", "started":
					return true, nil
				case "completed", "canceled":
					return false, nil
				}
			}
		}
	}
	return false, fmt.Errorf("%w: cannot resolve HOME issue state", errOutage)
}

// get keeps tracker response bodies out of errors. Only a 404 means absent.
func (c *HTTPGoalTracker) get(ctx context.Context, path string, out any) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.BaseURL, "/")+path, nil)
	if err != nil {
		return false, fmt.Errorf("%w: invalid itsaplan URL", errOutage)
	}
	key := strings.TrimSpace(c.APIKey)
	if key == "" && c.APIKeyFile != "" {
		raw, err := os.ReadFile(c.APIKeyFile)
		if err != nil {
			return false, fmt.Errorf("%w: cannot read itsaplan key", errOutage)
		}
		key = strings.TrimSpace(string(raw))
	}
	req.Header.Set("Accept", "application/json")
	if key != "" {
		req.Header.Set("X-API-Key", key)
	}
	client := http.Client{Timeout: 30 * time.Second}
	if c.HTTPClient != nil {
		client = *c.HTTPClient
	}
	// Never forward the project key to a redirect target.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return false, fmt.Errorf("%w: itsaplan request failed: %w", errOutage, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotFound:
		return false, nil
	case http.StatusOK:
		raw, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes+1))
		if err != nil || len(raw) > maxHTTPBodyBytes || json.Unmarshal(raw, out) != nil {
			return false, fmt.Errorf("%w: invalid itsaplan response", errOutage)
		}
		return true, nil
	default:
		return false, fmt.Errorf("%w: itsaplan HTTP %d", errOutage, resp.StatusCode)
	}
}
