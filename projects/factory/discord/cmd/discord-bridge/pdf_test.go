package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/discord"
)

// invariant: HOME-2799-7
func TestPDFReadNeedsAnAddress(t *testing.T) {
	const url = "http://bosun-pdf.test:8080"
	for name, c := range map[string]struct {
		url                   string
		openRouter, on, fails bool
	}{
		"off":           {"", true, false, false},
		"on":            {url, true, true, false},
		"https":         {"https://bosun-pdf.test", true, true, false},
		"no openrouter": {url, false, false, false},
		"no scheme":     {"bosun-pdf.test:8080", true, false, true},
		"other scheme":  {"file:///extract", true, false, true},
		"no host":       {"http:///extract", true, false, true},
		"credentials":   {"http://user:pass@bosun-pdf.test", true, false, true},
		"query":         {url + "/?a=b", true, false, true},
	} {
		t.Setenv("DISCORD_PDF_URL", c.url)
		t.Setenv("OPENROUTER_API_KEY_FILE", "/key")
		var out bytes.Buffer
		log := slog.New(slog.NewTextHandler(&out, nil))
		b := &discord.Bridge{}
		if c.openRouter {
			b.Config.OpenRouter = &discord.OpenRouterConfig{Model: "m", SystemPrompt: "s"}
		}
		err := wirePDF(log, b)
		on := b.Config.OpenRouter != nil && b.Config.OpenRouter.PDF != nil
		if (err != nil) != c.fails || on != c.on || strings.Contains(out.String(), `msg="pdf_read on"`) != c.on {
			t.Errorf("%s: on %t, %v, log %s", name, on, err, out.String())
		}
		if err := wireOpenRouter(log, b); err != nil {
			t.Fatal(err)
		}
		if reads := b.Config.OpenRouter != nil && b.Config.OpenRouter.ExternalInspect != nil; reads != c.on {
			t.Errorf("%s: a reader %t", name, reads)
		}
		if c.on && b.Config.OpenRouter.PDF.(*discord.PDFClient).BaseURL != c.url {
			t.Errorf("%s: %+v", name, b.Config.OpenRouter.PDF)
		}
	}
}
