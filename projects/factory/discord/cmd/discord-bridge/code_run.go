package main

import (
	"errors"
	"log/slog"
	"net/url"
	"os"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/discord"
)

// wireCodeRun turns on the code_run tool of OpenRouter turns (discord/code_run.go)
// with FACTORY_RUN_EVAL_URL and FACTORY_RUN_EVAL_TOKEN_FILE. The bridge does not
// start with only one of them. It runs before wireOpenRouter, which copies the
// configuration to the agents.
func wireCodeRun(log *slog.Logger, b *discord.Bridge) error {
	target, token := strings.TrimSpace(os.Getenv("FACTORY_RUN_EVAL_URL")), strings.TrimSpace(os.Getenv("FACTORY_RUN_EVAL_TOKEN_FILE"))
	if target == "" && token == "" {
		return nil
	}
	if target == "" || token == "" {
		return errors.New("code_run: FACTORY_RUN_EVAL_URL and FACTORY_RUN_EVAL_TOKEN_FILE are required together")
	}
	if u, err := url.Parse(target); err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return errors.New("code_run: FACTORY_RUN_EVAL_URL must be an http:// or https:// URL without credentials")
	}
	if b.Config.OpenRouter == nil {
		log.Warn("code_run ignored: only OpenRouter turns have it, and the policy sets no openrouter")
		return nil
	}
	b.Config.OpenRouter.CodeRun = &discord.FactoryRunEvalClient{URL: target, TokenFile: token}
	log.Info("code_run on")
	return nil
}
