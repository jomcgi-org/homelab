package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	factoryrun "github.com/jomcgi/homelab/projects/factory/run"
)

func TestParseFlagsValidation(t *testing.T) {
	for _, key := range []string{"CATALOG_FILE", "ADDR", "METRICS_ADDR", "CODE_RUNNER_ATESPACE"} {
		t.Setenv(key, "")
	}
	if _, err := parseFlags(nil); err == nil || !strings.Contains(err.Error(), "--catalog-file") {
		t.Fatalf("expected missing --catalog-file error, got %v", err)
	}
	cfg, err := parseFlags([]string{
		"--catalog-file=/etc/factory-run/catalog.yaml",
		"--ate-api-endpoint=dns:///api.ate-system.svc:443",
		"--ate-api-server-name=api.ate-system.svc",
		"--ate-api-token-file=/var/run/secrets/ate/token",
		"--router-url=https://router.ate-system.svc:443",
		"--router-server-name=router.ate-system.svc",
		"--ca-file=/run/servicedns/trust-bundle.pem",
		"--router-cert-file=/run/podcert/credential-bundle.pem",
	})
	if err != nil {
		t.Fatalf("valid flags failed: %v", err)
	}
	if cfg.Addr != ":8080" || cfg.MetricsAddr != ":9090" || cfg.CodeRunnerAtespace != "code-runner" {
		t.Errorf("unexpected defaults: %+v", cfg)
	}
}

func setRequiredEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"CATALOG_FILE", "ATE_API_ENDPOINT", "ATE_API_SERVER_NAME", "ATE_API_TOKEN_FILE",
		"ROUTER_URL", "ROUTER_SERVER_NAME", "CA_FILE", "ROUTER_CERT_FILE",
	} {
		t.Setenv(key, key)
	}
}

func TestParseFlagsRequiredValues(t *testing.T) {
	setRequiredEnv(t)
	for _, tc := range []struct{ key, want string }{
		{"CATALOG_FILE", "--catalog-file"},
		{"ATE_API_ENDPOINT", "--ate-api-endpoint"},
		{"ATE_API_SERVER_NAME", "--ate-api-server-name"},
		{"ATE_API_TOKEN_FILE", "--ate-api-token-file"},
		{"ROUTER_URL", "--router-url"},
		{"ROUTER_SERVER_NAME", "--router-server-name"},
		{"CA_FILE", "--ca-file"},
		{"ROUTER_CERT_FILE", "--router-cert-file"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			t.Setenv(tc.key, " \t ")
			if _, err := parseFlags(nil); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected missing %s, got %v", tc.want, err)
			}
		})
	}
}

func TestParseFlagsMalformedArguments(t *testing.T) {
	setRequiredEnv(t)
	for _, tc := range []struct{ arg, want string }{
		{"--unknown", "flag provided but not defined"},
		{"--addr", "flag needs an argument"},
		{"--run-timeout=10", "invalid value"},
		{"--call-timeout=", "invalid value"},
		{"--discover-ttl=9223372036854775808ns", "invalid value"},
		{"--catalog-file=", "--catalog-file is required"},
	} {
		t.Run(tc.arg, func(t *testing.T) {
			if _, err := parseFlags([]string{tc.arg}); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
		})
	}
}

func TestParseFlagsEnvironmentAndOverrides(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("CATALOG_FILE", " catalog.yaml\n")
	t.Setenv("ADDR", ":1234")
	t.Setenv("METRICS_ADDR", " \t ")
	cfg, err := parseFlags([]string{"--addr=:4321", "--run-timeout=1ns", "--call-timeout=0", "--discover-ttl=1m30s"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CatalogFile != "catalog.yaml" || cfg.Addr != ":4321" || cfg.MetricsAddr != ":9090" {
		t.Errorf("catalog = %q, addr = %q, metrics = %q", cfg.CatalogFile, cfg.Addr, cfg.MetricsAddr)
	}
	if cfg.RunTimeout != time.Nanosecond || cfg.CallTimeout != 0 || cfg.DiscoverTTL != 90*time.Second {
		t.Errorf("run timeout = %v, call timeout = %v, discovery TTL = %v", cfg.RunTimeout, cfg.CallTimeout, cfg.DiscoverTTL)
	}
}

func TestServeStartupErrors(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	t.Setenv("ACTOR_JWT_ISSUER", "")
	for _, tc := range []struct{ name, atespaces, catalog, want string }{
		{"empty allowlist", " ,\t, ", "", "ACTOR_JWT_ATESPACES is required"},
		{"missing catalog", "one", "", "read catalog file"},
		{"malformed catalog", "one", "callers: [", "parse catalog"},
		{"empty catalog", "one", "{}", "catalog must configure at least one caller"},
		{"second caller absent", " one, , two ", "callers: {one: {}}", `entry "two" has no caller policy`},
		{"missing verifier issuer", " one ", "callers: {one: {}}", "actor JWT issuer and audience are required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ACTOR_JWT_ATESPACES", tc.atespaces)
			path := filepath.Join(t.TempDir(), "catalog.yaml")
			if tc.catalog != "" {
				if err := os.WriteFile(path, []byte(tc.catalog), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := serve(config{CatalogFile: path}, slog.Default()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
		})
	}
}

func listen(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

// waitClosed waits until the port refuses connections.
func waitClosed(t *testing.T, addr string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			return
		}
		_ = conn.Close()
	}
	t.Fatalf("%s still accepts connections", addr)
}

// startHTTP runs serveHTTP with the handler on the MCP port. The stop function
// stands for SIGTERM.
func startHTTP(t *testing.T, handler http.Handler, drain, cleanup time.Duration) (addr string, stop context.CancelFunc, done <-chan error) {
	t.Helper()
	mcpLn, adminLn := listen(t), listen(t)
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	errc := make(chan error, 1)
	go func() {
		errc <- serveHTTP(ctx, &http.Server{Handler: handler}, mcpLn, &http.Server{}, adminLn, drain, cleanup)
	}()
	return mcpLn.Addr().String(), stop, errc
}

// post sends one MCP request and returns the body of the answer, or the error.
func post(addr, body string) <-chan string {
	answer := make(chan string, 1)
	go func() {
		req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/mcp", strings.NewReader(body))
		if err != nil {
			answer <- err.Error()
			return
		}
		req.Header.Set("Authorization", "Bearer token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			answer <- err.Error()
			return
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		answer <- fmt.Sprintf("%s %v", b, err)
	}()
	return answer
}

type anyCaller struct{}

func (anyCaller) Verify(context.Context, string) (actorjwt.Identity, error) {
	return actorjwt.Identity{Atespace: "one"}, nil
}

// endlessChild is the control plane and the router of a child whose script runs
// until its request is canceled.
type endlessChild struct {
	running chan struct{}
	deleted atomic.Bool
}

func (*endlessChild) Create(context.Context, string, actorjwt.Identity, string) error { return nil }
func (*endlessChild) Resume(context.Context, string) error                            { return nil }

func (c *endlessChild) Run(ctx context.Context, _ string, _ factoryrun.RunPayload) (string, error) {
	close(c.running)
	<-ctx.Done()
	return "", &factoryrun.RouterError{Kind: "timeout"}
}

func (c *endlessChild) Delete(ctx context.Context, _ string) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(50 * time.Millisecond):
		c.deleted.Store(true)
		return nil
	}
}

func TestStopDeletesTheChildOfARunThatIsCut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.yaml")
	if err := os.WriteFile(path, []byte("callers: {one: {}}"), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog, err := factoryrun.LoadCatalogFile(path)
	if err != nil {
		t.Fatal(err)
	}
	child := &endlessChild{running: make(chan struct{})}
	addr, stop, done := startHTTP(t, &factoryrun.Handler{
		Catalog: catalog, Verifier: anyCaller{}, Actors: child, Router: child, Log: slog.New(slog.DiscardHandler),
	}, 10*time.Millisecond, 10*time.Second)

	answer := post(addr, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"run","arguments":{"script":"work()"}}}`)
	<-child.running
	stop()
	if err := <-done; err != nil {
		t.Errorf("serveHTTP = %v", err)
	}
	if !child.deleted.Load() {
		t.Error("the servers stopped before the child was deleted")
	}
	if got := <-answer; !strings.Contains(got, `"isError":true`) {
		t.Errorf("answer = %q, want a tool error", got)
	}
}

func TestStopLetsAnOpenRequestFinish(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	addr, stop, done := startHTTP(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		fmt.Fprintf(w, "finished, canceled: %t", r.Context().Err() != nil)
	}), time.Minute, time.Minute)

	answer := post(addr, "")
	<-started
	stop()
	waitClosed(t, addr)
	close(release)
	if got := <-answer; got != "finished, canceled: false <nil>" {
		t.Errorf("answer = %q", got)
	}
	if err := <-done; err != nil {
		t.Errorf("serveHTTP = %v", err)
	}
}

func TestStopReportsARequestThatDoesNotEnd(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	addr, stop, done := startHTTP(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(started)
		<-release
	}), time.Millisecond, 20*time.Millisecond)

	post(addr, "")
	<-started
	stop()
	if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("serveHTTP = %v, want %v", err, context.DeadlineExceeded)
	}
}

func TestAFailedServerStopsTheOther(t *testing.T) {
	mcpLn, adminLn := listen(t), listen(t)
	_ = adminLn.Close()
	err := serveHTTP(context.Background(), &http.Server{}, mcpLn, &http.Server{}, adminLn, time.Minute, time.Minute)
	if !errors.Is(err, net.ErrClosed) {
		t.Errorf("serveHTTP = %v, want %v", err, net.ErrClosed)
	}
	waitClosed(t, mcpLn.Addr().String())
}

func TestStopEndsBeforeKubernetesKillsTheProcess(t *testing.T) {
	if total := drainTimeout + cleanupTimeout + flushTimeout; total >= 30*time.Second {
		t.Errorf("a stop can take %s", total)
	}
}
