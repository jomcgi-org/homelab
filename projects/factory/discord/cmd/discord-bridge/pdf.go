package main

import (
	"errors"
	"log/slog"
	"net/url"
	"os"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/discord"
)

// wirePDF turns on the pdf_read tool of OpenRouter turns (discord/pdf_tool.go), and
// the PDFs of web_fetch, with DISCORD_PDF_URL, the address of bosun-pdf. It runs
// before wireOpenRouter, which adds the reader that inspects the text of each PDF.
// invariant: HOME-2799-7
func wirePDF(log *slog.Logger, b *discord.Bridge) error {
	target := strings.TrimSpace(os.Getenv("DISCORD_PDF_URL"))
	if target == "" {
		return nil
	}
	if u, err := url.Parse(target); err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("pdf_read: DISCORD_PDF_URL must be an http:// or https:// URL without credentials or a query")
	}
	if b.Config.OpenRouter == nil {
		log.Warn("pdf_read ignored: only OpenRouter turns have it, and the policy sets no openrouter")
		return nil
	}
	b.Config.OpenRouter.PDF = &discord.PDFClient{BaseURL: target}
	log.Info("pdf_read on")
	return nil
}
