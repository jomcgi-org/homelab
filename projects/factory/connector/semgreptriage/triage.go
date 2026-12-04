// Package semgreptriage is the Semgrep API write-back that services share:
// the reviewer's PR-time triage (HOME-121) and the INTSEC triage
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
	"slices"
	"time"
)

// Base is the Semgrep deployments API.
const Base = "https://semgrep.dev/api/v1/deployments"

// Ignore marks one finding Ignored with a reason and a note. It returns the
// IDs that Semgrep reports as triaged, and true only when that is exactly
// the requested ID. The reviewer's PR-time triage uses this strict check.
// issueType is "sast", "sca" or "secrets".
func Ignore(ctx context.Context, client *http.Client, key, org, issueType string, id int64, reason, note string) ([]int64, bool) {
	ids, ok := post(ctx, client, key, org, issueType, id, reason, note)
	return ids, ok && len(ids) == 1 && ids[0] == id
}

// IgnoreIncluding is Ignore for a finding on main. Semgrep also triages the
// findings with the same fingerprint on other branches, so the answer can
// hold more IDs. It returns true when the answer includes the requested ID;
// the caller records the other IDs.
func IgnoreIncluding(ctx context.Context, client *http.Client, key, org, issueType string, id int64, reason, note string) ([]int64, bool) {
	ids, ok := post(ctx, client, key, org, issueType, id, reason, note)
	return ids, ok && slices.Contains(ids, id)
}

func post(ctx context.Context, client *http.Client, key, org, issueType string, id int64, reason, note string) ([]int64, bool) {
	if key == "" || org == "" || id <= 0 || (issueType != "sast" && issueType != "sca" && issueType != "secrets") {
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
	if updated.Count != len(updated.IDs) {
		return updated.IDs, false
	}
	return updated.IDs, true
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
