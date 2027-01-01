package author

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestDeliveryBody(t *testing.T) {
	const message = "fix: retry the check\r\n\r\nA transient failure stopped the queue.\r\nRetry once.\r\n\r\nTests: go test ./...\nActivation: restart the worker\nFollow-up: verify the queue\nRound-limit: reached\nCloses HOME-21-2\nRefs HOME-21\nRefs HOME-21-2"
	body := deliveryBody(" HOME-21-2 ", message, " 2 files changed, 5 insertions(+), 1 deletion(-)\n", "passed")
	for _, want := range []string{
		"## Summary\n\nA transient failure stopped the queue. Retry once.",
		"## Changes\n\n2 files changed, 5 insertions(+), 1 deletion(-)",
		"Pre-bundle checks passed.", "Tests: go test ./...", "Activation: restart the worker",
		"Follow-up: verify the queue", "Round-limit: reached", "Closes HOME-21-2", "Refs HOME-21\n",
		"https://factory-plan.jomcgi.dev/factory/issue/HOME-21-2",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %q", want, body)
		}
	}
	if !strings.HasPrefix(body, "Factory delivery for HOME-21-2.\n") || !strings.HasSuffix(body, "\nRefs HOME-21-2\n") || strings.Count(body, "Refs HOME-21-2") != 1 {
		t.Fatalf("delivery markers changed: %q", body)
	}
}

func TestDeliveryBodyFallback(t *testing.T) {
	body := deliveryBody("HOME-9", "", "", "skipped")
	if strings.Contains(body, "##") || strings.Contains(body, "passed") || !strings.HasSuffix(body, "Refs HOME-9\n") {
		t.Fatal(body)
	}
	if body := deliveryBody("HOME-9", "fix: recover the queue\n\nRefs HOME-9", "", ""); !strings.Contains(body, "fix: recover the queue") {
		t.Fatal(body)
	}
}

func TestDeliveryBodyBounds(t *testing.T) {
	message := "feat: large change\n\n" + strings.Repeat("café ", 5000) + "\n" + strings.Repeat("Tests: "+strings.Repeat("test ", 100)+"\n", 30) + "Activation: none"
	body := deliveryBody("HOME-9", message, " 100000 files changed", "passed")
	if len(body) > 4096 || !utf8.ValidString(body) || !strings.Contains(body, "…") || !strings.Contains(body, "Activation: none") || !strings.HasSuffix(body, "Refs HOME-9\n") {
		t.Fatalf("bad truncation (%d bytes): %q", len(body), body)
	}
}

func TestDeliveryBodyOmitsUnsafeInput(t *testing.T) {
	for _, raw := range []string{
		"EXAMPLE_VAR=private-value", "db_password: hidden", `{"token":"hidden"}`, "export HOME=/root", "Authorization: Bearer hidden",
		"Activation: password: hidden", "ghp_example", "-----BEGIN EXAMPLE-----",
		"Private comment: hidden", "![image](https://example.invalid)", "<!-- hidden -->",
		"@reviewers", "bad\xff", strings.Repeat("too large ", 7000),
		"opaqueSecret9a8b7c6d5e4f3g2h1i0j9k8l",
	} {
		if got, want := deliveryBody("HOME-9", "fix: something\n\n"+raw, "1 file changed", "private status"), deliveryBody("HOME-9", "", "1 file changed", ""); got != want {
			t.Errorf("unexpected public text in %q", got)
		}
	}
	if strings.Contains(deliveryBody("HOME-9\nprivate", "", "", ""), "private") {
		t.Error("invalid issue key reached the body")
	}
}

func TestDeliveryBodyAllowsLongTestNamesAndSHAs(t *testing.T) {
	const message = "fix: revert regression\n\nReverts 565f322c567890abcdef1234567890abcdef1234 after review.\n\nTests: TestPrePushReviewReadsTheInspectedRules\nActivation: none"
	body := deliveryBody("HOME-9", message, "1 file changed", "passed")
	for _, want := range []string{
		"Reverts 565f322c567890abcdef1234567890abcdef1234 after review.",
		"Tests: TestPrePushReviewReadsTheInspectedRules",
		"Activation: none",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %q", want, body)
		}
	}
}

func TestDeliveryBodyWrappedTrailers(t *testing.T) {
	const message = "feat: enable flag\n\nActivation: enable the flag\n  after the migration completes\nTests: go test ./...\n\twith BuildBuddy\n"
	body := deliveryBody("HOME-9", message, "1 file changed", "passed")
	if !strings.Contains(body, "## Summary\n\nfeat: enable flag\n") {
		t.Errorf("wrapped continuation leaked into summary: %q", body)
	}
	if !strings.Contains(body, "Activation: enable the flag after the migration completes\n") {
		t.Errorf("wrapped Activation note was truncated: %q", body)
	}
	if !strings.Contains(body, "Tests: go test ./... with BuildBuddy\n") {
		t.Errorf("wrapped Tests note was truncated: %q", body)
	}
}

func TestDeliveryBodyMultiCommitPreservesInitialRationale(t *testing.T) {
	msgs := []string{
		"feat: add retry loop\n\nPrevent merge-queue ejections on transient TLS errors.\n\nActivation: old step\nRefs HOME-9",
		"fix: handle nil case from review\n\nTests: TestRetryLoop\nActivation: restart worker",
	}
	body := deliveryBodyFromCommits("HOME-9", msgs, "2 files changed", "passed")
	if !strings.Contains(body, "## Summary\n\nPrevent merge-queue ejections on transient TLS errors.\n") {
		t.Errorf("lost initial rationale in %q", body)
	}
	if strings.Contains(body, "handle nil case") {
		t.Errorf("later fix commit overwrote summary in %q", body)
	}
	if !strings.Contains(body, "Activation: restart worker") || strings.Contains(body, "Activation: old step") {
		t.Errorf("expected newest Activation trailer in %q", body)
	}
	if !strings.Contains(body, "Tests: TestRetryLoop") {
		t.Errorf("expected newest Tests trailer in %q", body)
	}
}
