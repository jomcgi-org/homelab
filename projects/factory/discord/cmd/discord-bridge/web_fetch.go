package main

import (
	"errors"
	"log/slog"
	"net/url"
	"os"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/discord"
)

// wireWebFetch turns on the web_fetch tool of OpenRouter turns (discord/web_fetch.go)
// with BOSUN_FETCH_URL, the address of bosun-fetch. It runs before wireOpenRouter,
// which adds the reader that inspects each page.
func wireWebFetch(log *slog.Logger, b *discord.Bridge) error {
	target := strings.TrimSpace(os.Getenv("BOSUN_FETCH_URL"))
	if target == "" {
		return nil
	}
	if u, err := url.Parse(target); err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("web_fetch: BOSUN_FETCH_URL must be an http:// or https:// URL without credentials or a query")
	}
	if b.Config.OpenRouter == nil {
		log.Warn("web_fetch ignored: only OpenRouter turns have it, and the policy sets no openrouter")
		return nil
	}
	b.Config.OpenRouter.WebFetch = &discord.WebFetchClient{BaseURL: target}
	log.Info("web_fetch on")
	return nil
}
