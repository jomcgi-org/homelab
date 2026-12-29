package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"os"
	"syscall"
	"testing"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/bridge"
)

// The flag keeps the API without authentication off TCP.
func TestUnixOnlyValueMustBeABoolean(t *testing.T) {
	for value, want := range map[string]bool{"": false, "false": false, "true": true, "1": true} {
		t.Setenv("T3_ATE_API_UNIX_ONLY", value)
		if opts, err := parseFlags(nil); err != nil || opts.apiUnixOnly != want {
			t.Errorf("T3_ATE_API_UNIX_ONLY=%q: unix only = %t, %v; want %t", value, opts.apiUnixOnly, err, want)
		}
	}
	for _, value := range []string{"yes", "on", "enabled"} {
		t.Setenv("T3_ATE_API_UNIX_ONLY", value)
		if opts, err := parseFlags(nil); err == nil {
			t.Errorf("T3_ATE_API_UNIX_ONLY=%q is accepted: the API is served on TCP %q", value, opts.listen)
		}
	}
}

// These are the flags that chart/templates/deployment.yaml passes.
func TestChartFlagsReachTheOptions(t *testing.T) {
	got, err := parseFlags([]string{
		"--config=config", "--artifacts-url=artifacts", "--artifacts-token-file=artifacts-token",
		"--temporal-address=temporal", "--temporal-namespace=namespace", "--temporal-server-name=temporal-name",
		"--temporal-tls-cert=cert", "--temporal-tls-key=key", "--temporal-tls-ca=temporal-ca",
		"--ate-endpoint=ate", "--ate-server-name=ate-name", "--ate-ca-file=ate-ca", "--ate-token-file=ate-token",
		"--t3-mcp-atespaces=t3-operator,other",
		"--unix-socket=socket", "--unix-socket-mode=0600", "--api-unix-only=true", "--listen=", "--probe=/readyz",
	})
	want := options{
		configPath: "config", artifactsURL: "artifacts", artifactsTokenFile: "artifacts-token",
		temporalAddress: "temporal", temporalNamespace: "namespace", temporalServerName: "temporal-name",
		temporalTLSCert: "cert", temporalTLSKey: "key", temporalTLSCA: "temporal-ca",
		ateEndpoint: "ate", ateServerName: "ate-name", ateCAFile: "ate-ca", ateTokenFile: "ate-token",
		t3MCPAtespaces: "t3-operator,other",
		unixSocket:     "socket", unixSocketMode: "0600", apiUnixOnly: true, probePath: "/readyz",
		authMode: "none", authUserHeader: "X-Forwarded-User", authGroupsHeader: "X-Forwarded-Groups",
	}
	if err != nil || got != want {
		t.Errorf("options = %+v, %v; want %+v", got, err, want)
	}
}

func TestT3MCPAtespacesNeverHaveIntsec(t *testing.T) {
	if opts, err := parseFlags(nil); err != nil || opts.t3MCPAtespaces != "" {
		t.Errorf("default = %q, %v; want no atespace", opts.t3MCPAtespaces, err)
	}
	t.Setenv("T3_ATE_T3_MCP_ATESPACES", "t3-operator,factory-intsec")
	opts, err := parseFlags(nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := bridge.ParseT3MCPAtespaces(opts.t3MCPAtespaces); err == nil {
		t.Errorf("factory-intsec is accepted: %v", got)
	}
}

type logLines chan []byte

func (l logLines) Write(line []byte) (int, error) {
	l <- bytes.Clone(line)
	return len(line), nil
}

func TestUnixOnlyBridgeServesNoAPIOnTCP(t *testing.T) {
	t.Chdir(t.TempDir()) // a socket path must be short
	if err := os.WriteFile("config.json", []byte(`{"agents":[{"id":"t3-operator/t3-operator","model":"m"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	log, stopped := make(logLines, 16), make(chan error, 1)
	go func() {
		stopped <- run([]string{"--config=config.json", "--artifacts-url=http://127.0.0.1:1", "--unix-socket=bridge.sock", "--api-unix-only", "--listen=127.0.0.1:0"}, slog.New(slog.NewJSONHandler(log, nil)))
	}()
	var tcp struct{ Addr string }
	for tcp.Addr == "" {
		select {
		case line := <-log:
			if err := json.Unmarshal(line, &tcp); err != nil {
				t.Fatal(err)
			}
		case err := <-stopped:
			t.Fatalf("the bridge does not start: %v", err)
		}
	}

	// A shutdown waits seconds for a kept connection without a request.
	overTCP := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	overSocket := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", "bridge.sock")
	}}}
	for _, tc := range []struct {
		client *http.Client
		url    string
		want   int
	}{
		{overTCP, "http://" + tcp.Addr + "/healthz", http.StatusOK},
		{overTCP, "http://" + tcp.Addr + "/v1/agents", http.StatusNotFound},
		{overSocket, "http://bridge/v1/agents", http.StatusOK},
	} {
		resp, err := tc.client.Get(tc.url)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("%s: HTTP %d, want %d", tc.url, resp.StatusCode, tc.want)
		}
	}
	if err := run([]string{"--unix-socket=bridge.sock", "--probe=/readyz"}, nil); err != nil {
		t.Errorf("the readiness probe fails: %v", err)
	}
	if err := run([]string{"--unix-socket=bridge.sock", "--probe=/v1/typo"}, nil); err == nil {
		t.Error("the probe of an unknown route passes")
	}

	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := <-stopped; err != nil {
		t.Errorf("the bridge stops with an error: %v", err)
	}
}
