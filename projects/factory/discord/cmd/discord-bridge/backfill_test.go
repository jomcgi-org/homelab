package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"nhooyr.io/websocket"

	"github.com/jomcgi/homelab/projects/factory/discord"
)

func TestNewBackfillReadsTheEnvironment(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	build := func() (*discord.Backfill, error) {
		return newBackfill(log, discord.Config{}, &discord.REST{}, nil, "http://h/", nil, nil)
	}
	if b, err := build(); b != nil || err != nil {
		t.Fatalf("off by default: %v, %v", b, err)
	}
	t.Setenv("BACKFILL_ENABLED", "true")
	b, err := build()
	if err != nil || b.Interval != discord.DefaultBackfillInterval || b.Importer.Workers != 1 ||
		b.Importer.Pace == nil || !b.Importer.SkipIngested || b.Importer.IncludeBots || b.Importer.MaxDocuments != 0 {
		t.Fatalf("defaults = %+v, %v", b, err)
	}
	t.Setenv("BACKFILL_INTERVAL", "90m")
	t.Setenv("BACKFILL_RATE", "0.5")
	t.Setenv("BACKFILL_INCLUDE_BOTS", "true")
	if b, err = build(); err != nil || b.Interval != 90*time.Minute || !b.Importer.IncludeBots {
		t.Fatalf("set values = %+v, %v", b, err)
	}
	for name, bad := range map[string]string{"BACKFILL_INTERVAL": "0s", "BACKFILL_RATE": "-1"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, bad)
			if _, err := build(); err == nil {
				t.Errorf("%s=%s accepted", name, bad)
			}
		})
	}
}

// Discord closes the gateway for good after the bot token changes. The bridge
// must then exit, because only a restart reads the new token.
func TestAFatalGatewayCloseEndsABridgeWithABackfill(t *testing.T) {
	discordAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gateway/bot":
			_, _ = fmt.Fprintf(w, `{"url":"ws://%s/socket"}`, r.Host)
		case "/socket":
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"op":10,"d":{"heartbeat_interval":45000}}`))
			_, _, _ = c.Read(r.Context()) // Identify.
			_ = c.Close(4004, "Authentication failed.")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer discordAPI.Close()

	secret := filepath.Join(t.TempDir(), "secret")
	policy := filepath.Join(t.TempDir(), "policy.json")
	for path, content := range map[string]string{
		secret: "secret",
		policy: `{"guilds":{"200":{"history":true}},"userLimit":{"count":1,"window":"1h"},` +
			`"guildLimit":{"count":1,"window":"1h"},"globalLimit":{"count":1,"window":"1h"},"queueDepth":1}`,
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, value := range map[string]string{
		"BACKFILL_ENABLED":    "true",
		"DISCORD_POLICY_FILE": policy, "DISCORD_TOKEN_FILE": secret,
		"HINDSIGHT_URL": "http://127.0.0.1:1", "HINDSIGHT_KEY_FILE": secret,
		"ARTIFACTS_URL": "http://127.0.0.1:1", "ARTIFACTS_TOKEN_FILE": secret,
		"ATE_ENDPOINT": "dns:///127.0.0.1:1", "ATE_SERVER_NAME": "ate", "ATE_CA_FILE": secret, "ATE_TOKEN_FILE": secret,
		"HEALTH_ADDR": "127.0.0.1:0",
	} {
		t.Setenv(name, value)
	}
	done := make(chan error, 1)
	go func() {
		done <- runContext(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)), runOptions{restBase: discordAPI.URL})
	}()
	select {
	case err := <-done:
		var fatal *discord.FatalError
		if !errors.As(err, &fatal) {
			t.Errorf("the bridge ended with %v, want a fatal gateway close", err)
		}
	case <-time.After(20 * time.Second):
		t.Error("the bridge still runs")
	}
}
