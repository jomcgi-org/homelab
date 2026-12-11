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
