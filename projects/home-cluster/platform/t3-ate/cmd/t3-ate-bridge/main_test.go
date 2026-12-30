package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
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
		"--remote-exec-actor-host=remote", "--remote-exec-port=9000", "--remote-exec-audience=audience", "--remote-exec-atespaces=a,b",
		"--t3-mcp-atespaces=t3-operator,other",
		"--unix-socket=socket", "--unix-socket-mode=0600", "--api-unix-only=true", "--listen=", "--probe=/readyz",
	})
	want := options{
		configPath: "config", artifactsURL: "artifacts", artifactsTokenFile: "artifacts-token",
		temporalAddress: "temporal", temporalNamespace: "namespace", temporalServerName: "temporal-name",
		temporalTLSCert: "cert", temporalTLSKey: "key", temporalTLSCA: "temporal-ca",
		ateEndpoint: "ate", ateServerName: "ate-name", ateCAFile: "ate-ca", ateTokenFile: "ate-token",
		remoteExecActorHost: "remote", remoteExecPort: 9000, remoteExecAudience: "audience", remoteExecAtespaces: "a,b",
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

func TestRemoteExecFlagsFailClosed(t *testing.T) {
	const host, audience, atespaces = "--remote-exec-actor-host=remote.ate-system.svc", "--remote-exec-audience=factory-bazel-remote", "--remote-exec-atespaces= factory-r-homelab ,factory-r-homelab-review,"
	for name, tc := range map[string]struct {
		args []string
		want string // empty: accepted
	}{
		"off":               {nil, ""},
		"complete":          {[]string{host, audience, atespaces}, ""},
		"highest port":      {[]string{host, audience, atespaces, "--remote-exec-port=65535"}, ""},
		"intsec":            {[]string{host, audience, "--remote-exec-atespaces=factory-r-homelab, factory-intsec "}, "forbids factory-intsec"},
		"evaluator":         {[]string{host, audience, "--remote-exec-atespaces=factory-r-homelab-evaluator"}, "forbids factory-r-homelab-evaluator"},
		"replay evaluator":  {[]string{host, audience, "--remote-exec-atespaces=factory-r-homelab-replay-evaluator"}, "forbids factory-r-homelab-replay-evaluator"},
		"intsec, no host":   {[]string{"--remote-exec-atespaces=factory-intsec"}, "forbids factory-intsec"},
		"no host":           {[]string{audience, atespaces}, "requires"},
		"no audience":       {[]string{host, "--remote-exec-audience= ", atespaces}, "requires"},
		"port 0":            {[]string{host, audience, atespaces, "--remote-exec-port=0"}, "not a port"},
		"port 65536":        {[]string{host, audience, atespaces, "--remote-exec-port=65536"}, "not a port"},
		"host, bad port":    {[]string{host, "--remote-exec-port=-1"}, "not a port"},
		"audience bad port": {[]string{audience, "--remote-exec-port=65536"}, "not a port"},
	} {
		// The bridge stops on the missing config file after it accepts the flags.
		want := tc.want
		if want == "" {
			want = "no such file"
		}
		args := append([]string{"--config=" + t.TempDir() + "/missing.json", "--artifacts-url=http://127.0.0.1:1"}, tc.args...)
		if err := run(args, slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error = %v, want %q", name, err, want)
		}
	}
}

func TestRemoteExecFlagsReadTheEnvironment(t *testing.T) {
	if opts, err := parseFlags(nil); err != nil || opts.remoteExecPort != 8080 || opts.remoteExecAtespaces != "" {
		t.Errorf("default = %+v, %v; want port 8080 and no atespace", opts, err)
	}
	t.Setenv("T3_ATE_REMOTE_EXEC_ACTOR_HOST", "remote")
	t.Setenv("T3_ATE_REMOTE_EXEC_PORT", "9000")
	t.Setenv("T3_ATE_REMOTE_EXEC_AUDIENCE", "audience")
	t.Setenv("T3_ATE_REMOTE_EXEC_ATESPACES", "factory-r-homelab, factory-r-homelab-review")
	opts, err := parseFlags(nil)
	if err != nil || opts.remoteExecActorHost != "remote" || opts.remoteExecPort != 9000 || opts.remoteExecAudience != "audience" {
		t.Errorf("options = %+v, %v", opts, err)
	}
	if got, err := opts.checkRemoteExec(); err != nil || !slices.Equal(got, []string{"factory-r-homelab", "factory-r-homelab-review"}) {
		t.Errorf("atespaces = %q, %v", got, err)
	}
	t.Setenv("T3_ATE_REMOTE_EXEC_PORT", "http")
	if _, err := parseFlags(nil); err == nil {
		t.Error("a port that is not a number is accepted")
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
