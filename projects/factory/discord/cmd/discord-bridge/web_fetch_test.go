package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/discord"
)

// invariant: HOME-2799-6
func TestWebFetchNeedsAnAddress(t *testing.T) {
	const url = "http://bosun-fetch.test:8080"
	for name, c := range map[string]struct {
		url                   string
		openRouter, on, fails bool
	}{
		"off":           {"", true, false, false},
		"on":            {url, true, true, false},
		"https":         {"https://bosun-fetch.test", true, true, false},
		"no openrouter": {url, false, false, false},
		"no scheme":     {"bosun-fetch.test:8080", true, false, true},
		"other scheme":  {"file:///fetch", true, false, true},
		"no host":       {"http:///fetch", true, false, true},
		"credentials":   {"http://user:pass@bosun-fetch.test", true, false, true},
		"query":         {url + "/?a=b", true, false, true},
	} {
		t.Setenv("BOSUN_FETCH_URL", c.url)
		t.Setenv("OPENROUTER_API_KEY_FILE", "/key")
		var out bytes.Buffer
		log := slog.New(slog.NewTextHandler(&out, nil))
		b := &discord.Bridge{}
		if c.openRouter {
			b.Config.OpenRouter = &discord.OpenRouterConfig{Model: "m", SystemPrompt: "s"}
		}
		err := wireWebFetch(log, b)
		on := b.Config.OpenRouter != nil && b.Config.OpenRouter.WebFetch != nil
		if (err != nil) != c.fails || on != c.on || strings.Contains(out.String(), `msg="web_fetch on"`) != c.on {
			t.Errorf("%s: on %t, %v, log %s", name, on, err, out.String())
		}
		if err := wireOpenRouter(log, b); err != nil {
			t.Fatal(err)
		}
		if reads := b.Config.OpenRouter != nil && b.Config.OpenRouter.ExternalInspect != nil; reads != c.on {
			t.Errorf("%s: a reader %t", name, reads)
		}
		if c.on && b.Config.OpenRouter.WebFetch.(*discord.WebFetchClient).BaseURL != c.url {
			t.Errorf("%s: %+v", name, b.Config.OpenRouter.WebFetch)
		}
	}
}
