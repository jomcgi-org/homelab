package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord"
)

func TestRunRejectsInvalidConfiguration(t *testing.T) {
	required := []string{
		"DISCORD_POLICY_FILE", "DISCORD_TOKEN_FILE",
		"HINDSIGHT_URL", "HINDSIGHT_KEY_FILE",
		"ARTIFACTS_URL", "ARTIFACTS_TOKEN_FILE",
		"ATE_ENDPOINT", "ATE_SERVER_NAME", "ATE_CA_FILE", "ATE_TOKEN_FILE",
		"HEALTH_ADDR",
	}
	for _, key := range required {
		t.Setenv(key, "placeholder")
	}
	t.Setenv("ARTIFACTS_URL", "http://factory-artifacts.factory.svc:8080")
	path := filepath.Join(t.TempDir(), "policy.json")
	t.Setenv("DISCORD_POLICY_FILE", path)
	for _, key := range required {
		t.Run("missing_"+key, func(t *testing.T) {
			t.Setenv(key, "")
			if err := run(slog.Default()); err == nil || err.Error() != key+" is not set" {
				t.Fatalf("missing %s: got %v", key, err)
			}
		})
	}
	if err := run(slog.Default()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing policy: got %v", err)
	}
	for _, tc := range []struct{ name, policy, want string }{
		{"truncated", "{", "policy:"},
		{"missing limits", "{}", "userLimit:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.policy), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := run(slog.Default()); err == nil || !strings.HasPrefix(err.Error(), tc.want) {
				t.Fatalf("got %v, want error starting with %q", err, tc.want)
			}
		})
	}

	const policy = `{"userLimit":{"count":1,"window":"1s"},"guildLimit":{"count":1,"window":"1s"},"globalLimit":{"count":1,"window":"1s"}}`
	if err := os.WriteFile(path, []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Run("invalid_artifacts_url", func(t *testing.T) {
		t.Setenv("ARTIFACTS_URL", "not-a-url")
		if err := run(slog.Default()); err == nil || !strings.Contains(err.Error(), "invalid artifacts base url") {
			t.Fatalf("invalid ARTIFACTS_URL: got %v", err)
		}
	})
}

// TestRunStartsWithBosunBridgeEnvAndServesHealthzReadyz verifies that
// discord-bridge starts cleanly with ONLY the env vars injected by
// projects/bosun/chart/templates/bridge.yaml (zero KAGENT_* vars and no
// FACTORY_NOTIFY_PASSWORD_FILE when bridge.notify.enabled is false), and
// serves 200 OK on both /healthz and /readyz.
func TestRunStartsWithBosunBridgeEnvAndServesHealthzReadyz(t *testing.T) {
	dir := t.TempDir()
	policyPath := filepath.Join(dir, "policy.json")
	tokenPath := filepath.Join(dir, "discord-token")
	hindsightKeyPath := filepath.Join(dir, "hindsight-key")
	artifactsTokenPath := filepath.Join(dir, "artifacts-token")
	ateTokenPath := filepath.Join(dir, "ate-token")
	operatorUserPath := filepath.Join(dir, "operator-user-id")

	const bosunPolicy = `{
		"directAte": {
			"artifactsUrl": "http://factory-artifacts.factory.svc:8080",
			"streamPathTemplate": "/v1/turns/{turn_id}/stream",
			"pools": {
				"agent": {"atespace": "factory-discord-agent", "pool": "bosun", "class": "interactive", "hermesCheckpoint": false, "mcpServers": ["bosun-artifacts"]},
				"operator": {"atespace": "factory-discord-operator", "pool": "bosun-operator", "class": "interactive", "hermesCheckpoint": false},
				"homelab": {"atespace": "discord-1501965852042330302", "pool": "homelab", "class": "interactive", "hermesCheckpoint": true},
				"explorer": {"atespace": "discord-explorer", "pool": "explorer", "class": "explorer", "hermesCheckpoint": false},
				"unsafe": {"atespace": "discord-unsafe", "pool": "unsafe", "class": "unsafe", "hermesCheckpoint": false, "mcpServers": ["bosun-artifacts"]}
			}
		},
		"guilds": {
			"1501965852042330302": {"history": true, "ingest": true, "ingestSince": "2026-11-27"}
		},
		"userLimit": {"count": 60, "window": "1h"},
		"guildLimit": {"count": 60, "window": "1h"},
		"globalLimit": {"count": 300, "window": "24h"},
		"userCostLimit": {"micros": 100000, "window": "24h"},
		"globalCostLimit": {"micros": 1000000, "window": "24h"},
		"queueDepth": 3,
		"users": "operator"
	}`
	for p, content := range map[string]string{
		policyPath:         bosunPolicy,
		tokenPath:          "fake-bot-token\n",
		hindsightKeyPath:   "fake-hindsight-key\n",
		artifactsTokenPath: "fake-artifacts-jwt\n",
		ateTokenPath:       "fake-ate-jwt\n",
		operatorUserPath:   "123456789012345678\n",
	} {
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Fake Discord REST endpoint so startup makes zero external network calls.
	fakeDiscord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/applications/@me":
			_, _ = w.Write([]byte(`{"id":"app1"}`))
		case "/applications/app1/commands":
			_, _ = w.Write([]byte(`[]`))
		case "/gateway/bot":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fakeDiscord.Close()

	// Exact env vars from projects/bosun/chart/templates/bridge.yaml with
	// bridge.notify.enabled=false and zero KAGENT_* env vars.
	for _, k := range []string{"KAGENT_URL", "KAGENT_GRPC", "KAGENT_TOKEN_FILE", "KAGENT_AGENT", "FACTORY_NOTIFY_PASSWORD_FILE", "NOTIFY_PASSWORD_FILE"} {
		t.Setenv(k, "")
	}
	t.Setenv("DISCORD_POLICY_FILE", policyPath)
	t.Setenv("DISCORD_TOKEN_FILE", tokenPath)
	t.Setenv("DISCORD_OPERATOR_USER_FILE", operatorUserPath)
	t.Setenv("HINDSIGHT_URL", "http://hindsight-api.hindsight-discord.svc:8888")
	t.Setenv("HINDSIGHT_KEY_FILE", hindsightKeyPath)
	t.Setenv("ARTIFACTS_URL", "http://factory-artifacts.factory.svc:8080")
	t.Setenv("ARTIFACTS_TOKEN_FILE", artifactsTokenPath)
	t.Setenv("ATE_ENDPOINT", "dns:///api.ate-system.svc:443")
	t.Setenv("ATE_SERVER_NAME", "api.ate-system.svc")
	// Optional ClusterTrustBundle may not exist yet on first boot.
	t.Setenv("ATE_CA_FILE", filepath.Join(dir, "missing-trust-bundle.pem"))
	t.Setenv("ATE_TOKEN_FILE", ateTokenPath)
	t.Setenv("HEALTH_ADDR", "127.0.0.1:0")
	t.Setenv("DISCORD_DRAIN_TIMEOUT", "1s")
	t.Setenv("DISCORD_CATCHUP_WINDOW", "15m")
	t.Setenv("DISCORD_RENDER_URL", "http://factory-discord-render.factory-discord.svc:8080")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	addrCh := make(chan string, 1)
	errCh := make(chan error, 1)
	warnings := &warningLog{}
	log := slog.New(slog.NewTextHandler(warnings, &slog.HandlerOptions{Level: slog.LevelWarn}))
	var defaultServers []string
	var costs *discord.CostLimiter
	go func() {
		errCh <- runContext(ctx, log, runOptions{
			restBase: fakeDiscord.URL,
			onListen: func(addr string) { addrCh <- addr },
			onBridge: func(b *discord.Bridge) { defaultServers, costs = mcpServersOf(t, b.Agent), b.Costs },
		})
	}()

	var addr string
	select {
	case addr = <-addrCh:
	case err := <-errCh:
		t.Fatalf("bridge exited before listening: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for health server to listen")
	}

	if !slices.Equal(defaultServers, []string{"bosun-artifacts"}) {
		t.Errorf("the default agent has MCP servers %q", defaultServers)
	}
	if costs == nil || costs.User != (discord.CostLimit{Micros: 100_000, Window: 24 * time.Hour}) ||
		costs.Global != (discord.CostLimit{Micros: 1_000_000, Window: 24 * time.Hour}) || costs.Store != nil {
		t.Errorf("cost limiter = %+v, want the policy's limits and no store without an archive", costs)
	}
	if got := warnings.String(); strings.Count(got, "place-bound") != 1 || !strings.Contains(got, "pool=unsafe server=bosun-artifacts") {
		t.Errorf("log %s", got)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	for _, ep := range []string{"/healthz", "/readyz", "/metrics"} {
		resp, err := client.Get("http://" + addr + ep)
		if err != nil {
			t.Fatalf("GET %s failed: %v", ep, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", ep, resp.StatusCode)
		}
	}

	// POST /notify must fail closed (403) when FACTORY_NOTIFY_PASSWORD_FILE is absent.
	notifyReq, err := http.NewRequest(http.MethodPost, "http://"+addr+"/notify", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	notifyReq.SetBasicAuth("factory-connector", "anything")
	notifyResp, err := client.Do(notifyReq)
	if err != nil {
		t.Fatalf("POST /notify failed: %v", err)
	}
	_ = notifyResp.Body.Close()
	if notifyResp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /notify status = %d, want 403", notifyResp.StatusCode)
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("bridge exited with error on cancel: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for bridge shutdown")
	}
}

// warningLog keeps the log of a bridge that runs.
type warningLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *warningLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *warningLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func TestDurationEnv(t *testing.T) {
	const key = "DISCORD_DRAIN_TIMEOUT"
	for _, tc := range []struct {
		input   string
		want    time.Duration
		invalid bool
	}{
		{"", time.Minute, false},
		{"0s", 0, false},
		{"1ns", time.Nanosecond, false},
		{"5", 0, true},
		{"9223372036854775808ns", 0, true},
	} {
		t.Run(tc.input, func(t *testing.T) {
			t.Setenv(key, tc.input)
			got, err := durationEnv(key, time.Minute)
			if got != tc.want || (err != nil) != tc.invalid || (err != nil && !strings.HasPrefix(err.Error(), key+":")) {
				t.Fatalf("durationEnv(%q) = %v, %v", tc.input, got, err)
			}
		})
	}
}

func TestFileValueRereadsMountedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "value")
	read := fileValue(path)
	if got, err := read(); got != "" || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file: got %q, %v", got, err)
	}
	for _, tc := range []struct{ content, want string }{
		{" first\n", "first"},
		{" \t\n", ""},
		{"second\n", "second"},
	} {
		if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := read()
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Fatalf("after writing %q: got %q, %v", tc.content, got, err)
		}
	}
}
