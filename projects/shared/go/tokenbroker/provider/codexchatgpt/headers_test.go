package codexchatgpt

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestParseQuotaHeaders(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	h := http.Header{}
	h.Set("x-codex-plan-type", "plus")
	planOnly, observed := ParseQuotaHeaders(h, http.StatusOK, now)
	if observed || planOnly.PlanType != "plus" {
		t.Fatal("missing standalone plan header")
	}
	h.Set("x-codex-primary-used-percent", "42.5")
	h.Set("x-codex-primary-window-minutes", "300")
	h.Set("x-codex-primary-reset-at", "1800003600")
	h.Set("x-codex-secondary-used-percent", "0")
	obs, ok := ParseQuotaHeaders(h, http.StatusOK, now)
	if !ok || obs.PlanType != "plus" || obs.Status != "allowed" || len(obs.Windows) != 1 {
		t.Fatalf("ParseQuotaHeaders() = %+v, %v", obs, ok)
	}
	w := obs.Windows[0]
	if w.Name != "primary" || w.UsedPercent != 42.5 || w.WindowMinutes != 300 || w.ResetsAt != "2027-01-15T09:00:00Z" {
		t.Fatalf("primary window = %+v", w)
	}

	if _, ok := ParseQuotaHeaders(http.Header{"X-Codex-Turn-State": {"x"}}, http.StatusOK, now); ok {
		t.Fatal("routing headers alone produced an observation")
	}

	rejected := http.Header{}
	rejected.Set("x-codex-rate-limit-reached-type", "primary")
	obs, ok = ParseQuotaHeaders(rejected, http.StatusOK, now)
	if !ok || obs.Status != "rejected" || obs.ReachedType != "primary" {
		t.Fatalf("reached-type observation = %+v, %v", obs, ok)
	}
	obs, ok = ParseQuotaHeaders(http.Header{}, http.StatusTooManyRequests, now)
	if !ok || obs.Status != "rejected" {
		t.Fatalf("429 observation = %+v, %v", obs, ok)
	}
	bad := http.Header{}
	bad.Set("x-codex-primary-used-percent", "NaN")
	if _, ok := ParseQuotaHeaders(bad, http.StatusOK, now); ok {
		t.Fatal("NaN used percent produced an observation")
	}
}

func TestUsagePlan(t *testing.T) {
	obs, err := DecodeUsage(strings.NewReader(`{"plan_type":"team","rate_limit":{"allowed":false,"limit_reached":true}}`), time.Now())
	if err != nil || obs.PlanType != "team" {
		t.Fatalf("plan = %q, err = %v", obs.PlanType, err)
	}
}

func TestTokenPlan(t *testing.T) {
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"https://api.openai.com/auth":{"chatgpt_plan_type":"plus"}}`))
	if plan, ok := PlanType("header." + payload + ".signature"); !ok || plan != "plus" {
		t.Fatalf("plan = %q, ok = %v", plan, ok)
	}
	if _, ok := PlanType("invalid"); ok {
		t.Fatal("invalid token reported a plan")
	}
}

func TestInvalidPrimaryHeaderPreservesSecondary(t *testing.T) {
	for _, raw := range []string{"broken", "NaN", "+Inf", "-Inf", "-0.5"} {
		t.Run(raw, func(t *testing.T) {
			h := http.Header{}
			h.Set("x-codex-primary-used-percent", raw)
			h.Set("x-codex-secondary-used-percent", "0")
			h.Set("x-codex-secondary-window-minutes", "60")
			h.Set("x-codex-secondary-reset-at", "tomorrow")
			obs, ok := ParseQuotaHeaders(h, http.StatusOK, time.Unix(0, 0))
			if !ok || len(obs.Windows) != 1 {
				t.Fatalf("windows = %+v, observed = %v", obs.Windows, ok)
			}
			w := obs.Windows[0]
			if w.Name != "secondary" || w.UsedPercent != 0 || w.WindowMinutes != 60 || w.ResetsAt != "" {
				t.Fatalf("secondary window = %+v", w)
			}
		})
	}
}

func TestUsagePrimaryOnly(t *testing.T) {
	const body = `{"rate_limit":{"allowed":true,"limit_reached":false,"primary_window":{"used_percent":12,"limit_window_seconds":3600,"reset_at":3600,"reset_after_seconds":3600}}}`
	now := time.Unix(0, 0)
	obs, err := DecodeUsage(strings.NewReader(body+"\n"), now)
	if err != nil || len(obs.Windows) != 1 {
		t.Fatalf("windows = %+v, err = %v", obs.Windows, err)
	}
	w := obs.Windows[0]
	if w.Name != "primary" || w.UsedPercent != 12 || w.WindowMinutes != 60 || w.ResetsAt != "1970-01-01T01:00:00Z" {
		t.Fatalf("primary window = %+v", w)
	}
	for _, suffix := range []string{" {}", " null", " !"} {
		if _, err := DecodeUsage(strings.NewReader(body+suffix), now); err == nil {
			t.Errorf("accepted trailing %q", suffix)
		}
	}
}

func TestAccountIDClaims(t *testing.T) {
	for _, tc := range []struct{ payload, want string }{
		{`{"https://api.openai.com/auth":{"chatgpt_account_id":"acct","chatgpt_plan_type":42}}`, "acct"},
		{`{"chatgpt_account_id":"outside"}`, ""},
		{`{"https://api.openai.com/auth":{"chatgpt_account_id":42}}`, ""},
		{`{"https://api.openai.com/auth":{"chatgpt_account_id":null}}`, ""},
		{`{"https://api.openai.com/auth":{"chatgpt_account_id":""}}`, ""},
		{`{`, ""},
	} {
		token := "header." + base64.RawURLEncoding.EncodeToString([]byte(tc.payload)) + ".signature"
		if got, ok := AccountID(token); got != tc.want || ok != (tc.want != "") {
			t.Errorf("AccountID for %s = %q, %v", tc.payload, got, ok)
		}
	}
}
