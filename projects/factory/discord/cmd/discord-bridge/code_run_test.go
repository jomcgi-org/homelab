package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/discord"
)

func TestCodeRunNeedsTheAddressAndTheToken(t *testing.T) {
	const url, file = "http://factory-run.test:8080/eval", "/var/run/factory-run-eval/token"
	openRouter := &discord.OpenRouterConfig{Model: "m", SystemPrompt: "s"}
	for name, c := range map[string]struct {
		url, file string
		config    *discord.OpenRouterConfig
		on, fails bool
	}{
		"off":           {"", "", openRouter, false, false},
		"on":            {url, file, openRouter, true, false},
		"https":         {"https://factory-run.test/eval", file, openRouter, true, false},
		"no openrouter": {url, file, nil, false, false},
		"no token":      {url, "", openRouter, false, true},
		"no URL":        {"", file, openRouter, false, true},
		"no scheme":     {"factory-run.test:8080/eval", file, openRouter, false, true},
		"other scheme":  {"file:///eval", file, openRouter, false, true},
		"no host":       {"http:///eval", file, openRouter, false, true},
		"credentials":   {"http://user:pass@factory-run.test/eval", file, openRouter, false, true},
	} {
		t.Setenv("FACTORY_RUN_EVAL_URL", c.url)
		t.Setenv("FACTORY_RUN_EVAL_TOKEN_FILE", c.file)
		var out bytes.Buffer
		b := &discord.Bridge{}
		if c.config != nil {
			own := *c.config
			b.Config.OpenRouter = &own
		}
		err := wireCodeRun(slog.New(slog.NewTextHandler(&out, nil)), b)
		on := b.Config.OpenRouter != nil && b.Config.OpenRouter.CodeRun != nil
		if (err != nil) != c.fails || on != c.on || strings.Contains(out.String(), `msg="code_run on"`) != c.on {
			t.Errorf("%s: on %t, %v, log %s", name, on, err, out.String())
		}
		if c.on {
			if got := b.Config.OpenRouter.CodeRun.(*discord.FactoryRunEvalClient); got.URL != c.url || got.TokenFile != c.file {
				t.Errorf("%s: %+v", name, got)
			}
		}
	}
}
