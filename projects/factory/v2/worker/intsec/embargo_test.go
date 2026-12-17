package intsec_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/intsec"
)

func TestEnforceSemgrepSyncRouteHOME392(t *testing.T) {
	if err := intsec.EnforceSemgrepSyncRoute("/projects/INTSEC/semgrep-findings"); err != nil {
		t.Fatalf("dedicated route rejected: %v", err)
	}
	if err := intsec.EnforceSemgrepSyncRoute("/api/projects/INTSEC/semgrep-findings"); err != nil {
		t.Fatalf("api dedicated route rejected: %v", err)
	}
	if err := intsec.EnforceSemgrepSyncRoute("/projects/INTSEC/factory-semgrep"); err != nil {
		t.Fatalf("factory-semgrep project route rejected: %v", err)
	}
	if err := intsec.EnforceSemgrepSyncRoute("/api/projects/INTSEC/factory-semgrep"); err != nil {
		t.Fatalf("api factory-semgrep project route rejected: %v", err)
	}
	if err := intsec.EnforceSemgrepSyncRoute("/issues/42/factory-semgrep"); err != nil {
		t.Fatalf("factory-semgrep issue route rejected: %v", err)
	}
	for _, bad := range []string{
		"/projects/INTSEC/issues",
		"/projects/HOME/issues",
		"/issues",
		"/projects/INTSEC/semgrep-findings/extra",
	} {
		if err := intsec.EnforceSemgrepSyncRoute(bad); err == nil {
			t.Errorf("expected HOME-392-1 violation for route %q", bad)
		}
	}
}

func TestPublicChannelEmbargoAndSecurityWithholding(t *testing.T) {
	// Clean HOME non-security item passes.
	if err := intsec.CheckPublicChannelEmbargo("HOME", "factory-r-homelab", []string{"delivery"}, "Merged PR #9100."); err != nil {
		t.Fatalf("clean public item rejected: %v", err)
	}
	// security label MUST be withheld.
	if err := intsec.CheckPublicChannelEmbargo("HOME", "factory-r-homelab", []string{"Security"}, "Harden parser"); err == nil {
		t.Fatal("expected security-labeled issue to be withheld")
	}
	// INTSEC project MUST be withheld.
	if err := intsec.CheckPublicChannelEmbargo("INTSEC", "", nil, "Summary"); err == nil {
		t.Fatal("expected INTSEC project item to be withheld")
	}
	// factory-intsec atespace MUST be withheld.
	if err := intsec.CheckPublicChannelEmbargo("HOME", "factory-intsec", nil, "Summary"); err == nil {
		t.Fatal("expected factory-intsec item to be withheld")
	}
	// Raw marker / INTSEC key / token in text MUST be withheld.
	for _, leaky := range []string{
		"Semgrep finding ID: sast/12345\n",
		"See INTSEC-42 for details",
		"token ghp_1234567890abcdefghij1234567890",
	} {
		if err := intsec.CheckPublicChannelEmbargo("HOME", "factory-r-homelab", nil, leaky); err == nil {
			t.Errorf("expected leaky payload %q to be blocked", leaky)
		}
	}
}

func TestNeutralHomeTicketValidationAndBuilder(t *testing.T) {
	desc := "Semgrep finding ID: sast/4242\n\n    {\"rule\":\"python.lang.security.audit.dangerous-subprocess-use\",\"location\":\"projects/trips/app/runner.py:88\",\"package\":\"pyyaml\"}\n"
	f, ok := intsec.ParseFinding(77, "INTSEC-77", desc)
	if !ok || f.Product != "sast" || f.SemgrepID != 4242 || f.Key != "sast/4242" {
		t.Fatalf("ParseFinding = (%+v, %v)", f, ok)
	}

	// Leaky titles MUST be rejected.
	for _, badTitle := range []string{
		"Fix CVE-2026-1234 in trips",
		"Fix subprocess injection in projects/trips",
		"Fix runner.py command issue",
		"Upgrade pyyaml dependency",
		"Address Semgrep finding in trips",
		"Fix xss in projects/trips",
		"Fix x/crypto usage in trips",
	} {
		if err := intsec.ValidateNeutralTitle(badTitle, f); err == nil {
			t.Errorf("expected leaky title %q to be rejected", badTitle)
		}
	}

	// Neutral title + neutral body succeeds and attaches security label.
	ticket, err := intsec.BuildNeutralHomeTicket("HOME", f, intsec.TriageVerdict{
		Issue:   77,
		Verdict: intsec.VerdictReal,
		Title:   "Harden argument handling in projects/trips",
		Note:    "Confirmed unquoted shell arg in runner",
	}, "t-0123456789abcdef", "joe")
	if err != nil {
		t.Fatalf("BuildNeutralHomeTicket(real): %v", err)
	}
	if !slices.Contains(ticket.Labels, intsec.SecurityLabel) {
		t.Fatalf("expected security label on HOME ticket, got %v", ticket.Labels)
	}
	if strings.Contains(ticket.Body, "INTSEC-77") || strings.Contains(ticket.Body, "subprocess") || strings.Contains(ticket.Body, "runner.py") {
		t.Fatalf("HOME ticket body leaked sensitive details: %q", ticket.Body)
	}

	// Body leak checks catch raw payloads, INTSEC keys, and exploit terms.
	if err := intsec.ValidateNeutralHomeTicket("Harden argument handling in projects/trips", "See INTSEC-77 for exploit payload", f); err == nil {
		t.Fatal("expected leaky HOME body to be rejected")
	}

	// Dependabot parsing extracts GHSA + alert numbers.
	depDesc := "Semgrep finding ID: dependabot/GHSA-2345-6789-cfgh\n\n    [{\"alert\":11,\"package\":\"lodash\"},{\"alert\":12,\"package\":\"lodash\"}]\n"
	df, ok := intsec.ParseFinding(88, "INTSEC-88", depDesc)
	if !ok || df.Product != "dependabot" || !slices.Equal(df.Alerts, []int64{11, 12}) {
		t.Fatalf("ParseFinding(dependabot) = (%+v, %v)", df, ok)
	}
}
