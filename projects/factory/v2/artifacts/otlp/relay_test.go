package otlp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestScrubDropsDisallowedAttributesAndForwardsAllowlist(t *testing.T) {
	input := `{
		"resourceSpans": [{
			"resource": {
				"attributes": [
					{"key": "service.name", "value": {"stringValue": "turn-agent"}},
					{"key": "secret.env", "value": {"stringValue": "TOP_SECRET"}}
				]
			},
			"scopeSpans": [{
				"spans": [{
					"traceId": "0102030405060708090a0b0c0d0e0f10",
					"spanId": "0102030405060708",
					"name": "llm.turn",
					"attributes": [
						{"key": "gen_ai.request.model", "value": {"stringValue": "claude-sonnet-4-5"}},
						{"key": "gen_ai.usage.input_tokens", "value": {"intValue": "420"}},
						{"key": "gen_ai.prompt", "value": {"stringValue": "PRIVATE_PROMPT_BODY"}},
						{"key": "diff", "value": {"stringValue": "SENSITIVE_DIFF"}},
						{"key": "transcript", "value": {"stringValue": "FULL_TRANSCRIPT"}},
						{"key": "http.request.body", "value": {"stringValue": "RAW_BODY"}},
						{"key": "factory.turn_id", "value": {"stringValue": "spoofed-turn"}}
					],
					"events": [{
						"name": "tool",
						"attributes": [
							{"key": "factory.step", "value": {"stringValue": "exec"}},
							{"key": "tool.output", "value": {"stringValue": "LEAKED_TOOL_OUTPUT"}}
						]
					}]
				}]
			}]
		}]
	}`

	var forwarded string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/traces" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		b, _ := io.ReadAll(r.Body)
		forwarded = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	relay, err := NewRelay(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	count, err := relay.Forward(context.Background(), []byte(input), "real-turn-1", "wf-1", "coder")
	if err != nil {
		t.Fatalf("Forward failed: %v", err)
	}
	if count != 1 {
		t.Fatalf("relayed span count = %d, want 1", count)
	}
	for _, forbidden := range []string{"TOP_SECRET", "PRIVATE_PROMPT_BODY", "SENSITIVE_DIFF", "FULL_TRANSCRIPT", "RAW_BODY", "LEAKED_TOOL_OUTPUT", "spoofed-turn"} {
		if strings.Contains(forwarded, forbidden) {
			t.Errorf("scrubbed OTLP payload leaked %q: %s", forbidden, forwarded)
		}
	}
	for _, allowed := range []string{"turn-agent", "claude-sonnet-4-5", "real-turn-1", "wf-1", "coder", "exec"} {
		if !strings.Contains(forwarded, allowed) {
			t.Errorf("scrubbed OTLP payload missing expected %q: %s", allowed, forwarded)
		}
	}
}
