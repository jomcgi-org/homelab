package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// MaxWebhookText is Discord's limit for one message's content.
const MaxWebhookText = 2000

// Webhook posts plain messages to the Discord webhook that factory alerts
// use (1Password item factory-alerts-discord). The URL is read from File on
// every post, so a rotation needs no restart. Errors never contain the URL.
type Webhook struct {
	File string
	HTTP *http.Client
}

// Post sends content with mentions and link embeds off.
func (w Webhook) Post(ctx context.Context, content string) error {
	if content == "" || len(content) > MaxWebhookText {
		return errors.New("webhook: invalid content length")
	}
	raw, err := os.ReadFile(w.File)
	if err != nil {
		return errors.New("webhook: cannot read the URL file")
	}
	u, err := url.Parse(strings.TrimSpace(string(raw)))
	if err != nil || u.Scheme != "https" || (u.Host != "discord.com" && u.Host != "discordapp.com") || !strings.HasPrefix(u.Path, "/api/webhooks/") || u.User != nil {
		return errors.New("webhook: URL is not a Discord webhook")
	}
	body, err := json.Marshal(map[string]any{
		"content":          content,
		"allowed_mentions": map[string]any{"parse": []string{}},
		"flags":            4, // SUPPRESS_EMBEDS
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return errors.New("webhook: invalid request")
	}
	req.Header.Set("Content-Type", "application/json")
	client := w.HTTP
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("webhook: transport failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return errors.New("webhook: Discord returned " + resp.Status)
	}
	return nil
}
