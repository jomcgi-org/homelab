package codexchatgpt

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/quota"
)

// AccountID returns the ChatGPT account ID claim from a Codex access token.
func AccountID(token string) (string, bool) {
	return authClaim(token, "chatgpt_account_id")
}

// PlanType reads the reported plan for display.
func PlanType(token string) (string, bool) { return authClaim(token, "chatgpt_plan_type") }

func authClaim(token, name string) (string, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", false
	}
	var claims struct {
		Auth map[string]json.RawMessage `json:"https://api.openai.com/auth"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return "", false
	}
	var value string
	if json.Unmarshal(claims.Auth[name], &value) != nil {
		return "", false
	}
	return value, value != ""
}

type usageWindow struct {
	UsedPercent       *int   `json:"used_percent"`
	WindowSeconds     *int   `json:"limit_window_seconds"`
	ResetAt           *int64 `json:"reset_at"`
	ResetAfterSeconds *int   `json:"reset_after_seconds"`
}

// DecodeUsage parses a ChatGPT backend /wham/usage response into a quota
// observation for the "codex" provider.
func DecodeUsage(body io.Reader, now time.Time) (quota.Observation, error) {
	var payload struct {
		PlanType  string `json:"plan_type"`
		RateLimit *struct {
			Allowed      *bool        `json:"allowed"`
			LimitReached *bool        `json:"limit_reached"`
			Primary      *usageWindow `json:"primary_window"`
			Secondary    *usageWindow `json:"secondary_window"`
		} `json:"rate_limit"`
	}
	decoder := json.NewDecoder(io.LimitReader(body, 64<<10))
	if err := decoder.Decode(&payload); err != nil {
		return quota.Observation{}, err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return quota.Observation{}, errors.New("trailing usage data")
	}
	limit := payload.RateLimit
	if limit == nil || limit.Allowed == nil || limit.LimitReached == nil {
		return quota.Observation{}, errors.New("missing rate limit details")
	}
	obs := quota.Observation{PlanType: strings.TrimSpace(payload.PlanType), Provider: "codex", ObservedAt: now.UTC().Format(time.RFC3339), Status: "allowed"}
	if *limit.LimitReached || !*limit.Allowed {
		obs.Status = "rejected"
	}
	for _, entry := range []struct {
		name   string
		window *usageWindow
	}{{"primary", limit.Primary}, {"secondary", limit.Secondary}} {
		window := entry.window
		if window == nil {
			continue
		}
		if window.UsedPercent == nil || window.WindowSeconds == nil || window.ResetAt == nil || window.ResetAfterSeconds == nil {
			return quota.Observation{}, fmt.Errorf("incomplete %s usage window", entry.name)
		}
		obs.Windows = append(obs.Windows, quota.Window{
			Name: entry.name, UsedPercent: float64(*window.UsedPercent), WindowMinutes: *window.WindowSeconds / 60,
			ResetsAt: time.Unix(*window.ResetAt, 0).UTC().Format(time.RFC3339),
		})
	}
	if obs.Status == "allowed" && len(obs.Windows) == 0 {
		return quota.Observation{}, errors.New("allowed usage has no windows")
	}
	if !quota.ValidObservation(obs, now.UTC()) {
		return quota.Observation{}, errors.New("invalid usage observation")
	}
	return obs, nil
}
