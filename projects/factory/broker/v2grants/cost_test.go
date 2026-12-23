package v2grants

import (
	"testing"

	"github.com/jomcgi/homelab/projects/factory/broker/relay"
)

const dollar int64 = 1_000_000 // microdollars

func TestActualMicrosFollowsTheRates(t *testing.T) {
	const million = 1_000_000
	for name, tc := range map[string]struct {
		usage relay.TokenUsage
		want  int64
	}{
		"$3 per million uncached input tokens":  {relay.TokenUsage{Input: million}, 3 * dollar},
		"$0.30 per million cached input tokens": {relay.TokenUsage{Input: million, CachedInput: million}, 3 * dollar / 10},
		"$15 per million output tokens":         {relay.TokenUsage{Output: million}, 15 * dollar},
		"cached input is part of the input":     {relay.TokenUsage{Input: 30_000, CachedInput: 20_000, Output: 1_000}, 30_000 + 6_000 + 15_000},
		"a call that cost something":            {relay.TokenUsage{Input: 1, CachedInput: 1}, 1},
		"no tokens":                             {relay.TokenUsage{}, 0},
	} {
		if got := (&Store{}).ActualMicros("claude", "claude-sonnet-4-5", tc.usage); got != tc.want {
			t.Errorf("%s: %d microdollars, want %d", name, got, tc.want)
		}
	}
}

func TestEstimateMicrosCoversTheRequest(t *testing.T) {
	const million = 1_000_000
	for name, tc := range map[string]struct {
		store        *Store
		requestBytes int64
		want         int64
	}{
		"no body":                           {&Store{}, 0, DefaultCallEstimateMicros},
		"4 MB are about a million tokens":   {&Store{}, 4 * million, DefaultCallEstimateMicros + 3*dollar},
		"a configured estimate stays as is": {&Store{DefaultEstimateMicros: 7}, 4 * million, 7},
	} {
		if got := tc.store.EstimateMicros("codex", "gpt-5-codex", tc.requestBytes); got != tc.want {
			t.Errorf("%s: %d microdollars, want %d", name, got, tc.want)
		}
	}
}
