// Package semgreptriage is the Semgrep API write-back that services share:
// the reviewer's PR-time triage (HOME-121) and the daily INTSEC triage
// (HOME-86). The caller holds the key and chooses the finding ID itself;
// model text never reaches the ID or the triage state.
package semgreptriage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// Base is the Semgrep deployments API.
const Base = "https://semgrep.dev/api/v1/deployments"

// Ignore marks one finding Ignored with a reason and a note. It returns the
// IDs that Semgrep reports as triaged, and true only when that is exactly
// the requested ID. issueType is "sast" or "sca".
func Ignore(ctx context.Context, client *http.Client, key, org, issueType string, id int64, reason, note string) ([]int64, bool) {
	if key == "" || org == "" || id <= 0 || (issueType != "sast" && issueType != "sca") {
		return nil, false
	}
	body, _ := json.Marshal(map[string]any{"issue_type": issueType, "limit": 1, "issue_ids": []int64{id}, "new_triage_state": "ignored", "new_triage_reason": reason, "new_note": note})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, Base+"/"+org+"/triage", bytes.NewReader(body))
	if err != nil {
		return nil, false
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	var updated struct {
		Count int     `json:"num_triaged"`
		IDs   []int64 `json:"triaged_issues"`
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&updated) != nil {
		return nil, false
	}
	return updated.IDs, updated.Count == 1 && len(updated.IDs) == 1 && updated.IDs[0] == id
}

// Deployment reads the key's one Semgrep deployment, or the one named slug
// when slug is set, and returns its slug escaped for a path. Any failure is
// an error: the caller reports Semgrep unavailable.
func Deployment(ctx context.Context, client *http.Client, key, slug string) (string, error) {
	if key == "" {
		return "", errors.New("missing Semgrep key")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, Base, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Semgrep deployments returned %d", resp.StatusCode)
	}
	var orgs struct{ Deployments []struct{ Slug string } }
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&orgs); err != nil {
		return "", err
	}
	var found []string
	for _, d := range orgs.Deployments {
		if d.Slug != "" && (slug == "" || d.Slug == slug) {
			found = append(found, d.Slug)
		}
	}
	if len(found) != 1 {
		return "", errors.New("ambiguous Semgrep deployment")
	}
	return url.PathEscape(found[0]), nil
}

// Client returns an HTTP client that never follows a redirect, so the key
// never reaches another host.
func Client(transport http.RoundTripper) *http.Client {
	return &http.Client{Timeout: 10 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
