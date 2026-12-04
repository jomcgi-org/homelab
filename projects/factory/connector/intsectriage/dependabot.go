package intsectriage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// GitHubAlerts is the Dependabot alerts API for one repository. Token
// returns the job's installation token; it is read on each call, so a
// refreshed Secret takes effect in a long run.
type GitHubAlerts struct {
	// BaseURL is https://api.github.com, or a test server.
	BaseURL string
	// Repo is owner/name.
	Repo   string
	Token  func() (string, error)
	Client *http.Client
}

// Dismiss reads the alert, checks that it belongs to ghsa and is open, and
// dismisses it.
func (g *GitHubAlerts) Dismiss(ctx context.Context, number int64, ghsa, reason, comment string) error {
	if number <= 0 || ghsa == "" || reason == "" {
		return errors.New("missing alert, advisory or reason")
	}
	url := strings.TrimSuffix(g.BaseURL, "/") + "/repos/" + g.Repo + "/dependabot/alerts/" + strconv.FormatInt(number, 10)
	var alert struct {
		State    string `json:"state"`
		Advisory struct {
			GHSA string `json:"ghsa_id"`
		} `json:"security_advisory"`
	}
	if err := g.do(ctx, http.MethodGet, url, nil, &alert); err != nil {
		return err
	}
	if !strings.EqualFold(alert.Advisory.GHSA, ghsa) {
		return fmt.Errorf("alert %d is not for the finding's advisory", number)
	}
	if alert.State != "open" {
		return nil
	}
	body, _ := json.Marshal(map[string]string{"state": "dismissed", "dismissed_reason": reason, "dismissed_comment": comment})
	return g.do(ctx, http.MethodPatch, url, body, nil)
}

func (g *GitHubAlerts) do(ctx context.Context, method, url string, body []byte, out any) error {
	token, err := g.Token()
	if err != nil || token == "" {
		return errors.New("the Dependabot token is not available")
	}
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("GitHub %s returned %d", method, resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}
