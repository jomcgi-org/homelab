// Command t3-ate-bridge runs the in-cluster HTTP/SSE bridge between node-local
// T3 ACP clients, direct Agent Substrate (ate.dev) turns streaming SSE from
// factory-artifacts, and the Factory v2 Temporal control plane.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/ate"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/bridge"
)

type options struct {
	configPath                         string
	artifactsURL                       string
	artifactsTokenFile                 string
	temporalAddress                    string
	temporalNamespace                  string
	temporalServerName                 string
	temporalTLSCert                    string
	temporalTLSKey                     string
	temporalTLSCA                      string
	ateEndpoint                        string
	ateServerName                      string
	ateCAFile                          string
	ateTokenFile                       string
	sessionMeshActorHost               string
	meshURL, meshTokenFile, meshCAFile string
	sessionMeshAtespaces               string
	remoteExecActorHost                string
	remoteExecPort                     int
	remoteExecAudience                 string
	remoteExecAtespaces                string
	t3MCPAtespaces                     string
	unixSocket                         string
	unixSocketMode                     string
	listen                             string
	apiUnixOnly                        bool
	probePath                          string
	authMode                           string
	authTokenFile                      string
	authUserHeader                     string
	authGroupsHeader                   string
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(os.Args[1:], logger); err != nil {
		logger.Error("t3-ate-bridge exited with error", "error", err)
		os.Exit(1)
	}
}

func run(args []string, logger *slog.Logger) error {
	opts, err := parseFlags(args)
	if err != nil {
		return err
	}

	if opts.probePath != "" {
		return runUnixProbe(opts.unixSocket, opts.probePath)
	}

	if opts.configPath == "" {
		return errors.New("missing required --config / T3_ATE_CONFIG")
	}
	if opts.artifactsURL == "" {
		return errors.New("missing required --artifacts-url / T3_ATE_ARTIFACTS_URL")
	}
	if opts.apiUnixOnly && opts.unixSocket == "" {
		return errors.New("--api-unix-only requires --unix-socket / T3_ATE_UNIX_SOCKET")
	}
	if opts.unixSocket == "" && opts.listen == "" {
		return errors.New("at least one of --unix-socket or --listen must be set")
	}

	remoteExecAtespaces, err := opts.checkRemoteExec()
	if err != nil {
		return err
	}

	cfg, err := bridge.LoadConfig(opts.configPath)
	if err != nil {
		return err
	}

	artifactsClient, err := bridge.NewHTTPArtifactsClient(opts.artifactsURL, opts.artifactsTokenFile)
	if err != nil {
		return fmt.Errorf("init factory-artifacts client: %w", err)
	}

	var ateCtl bridge.AteController
	if opts.ateEndpoint != "" {
		ateClient, err := ate.Dial(ate.DialConfig{
			Endpoint:   opts.ateEndpoint,
			ServerName: opts.ateServerName,
			CAFile:     opts.ateCAFile,
			TokenFile:  opts.ateTokenFile,
		})
		if err != nil {
			return fmt.Errorf("dial ate control api: %w", err)
		}
		defer func() { _ = ateClient.Close() }()
		ateCtl = ateClient
	}

	var temporalCtl bridge.TemporalController
	if opts.temporalAddress != "" {
		ns := opts.temporalNamespace
		if ns == "" {
			ns = cfg.TemporalNamespace
		}
		tc, err := bridge.DialTemporal(bridge.TemporalConfig{
			Address:     opts.temporalAddress,
			Namespace:   ns,
			ServerName:  opts.temporalServerName,
			TLSCertFile: opts.temporalTLSCert,
			TLSKeyFile:  opts.temporalTLSKey,
			TLSCAFile:   opts.temporalTLSCA,
		})
		if err != nil {
			return fmt.Errorf("dial temporal server: %w", err)
		}
		defer tc.Close()
		temporalCtl = tc
	}

	var meshAtespaces []string
	for _, part := range strings.Split(opts.sessionMeshAtespaces, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			if trimmed == "factory-intsec" {
				return errors.New("session-mesh-atespaces forbids factory-intsec")
			}
			meshAtespaces = append(meshAtespaces, trimmed)
		}
	}

	t3MCPAtespaces, err := bridge.ParseT3MCPAtespaces(opts.t3MCPAtespaces)
	if err != nil {
		return err
	}

	runner := &bridge.DirectATETurnRunner{
		Artifacts:            artifactsClient,
		Ate:                  ateCtl,
		ArtifactsURL:         opts.artifactsURL,
		SessionMeshActorHost: opts.sessionMeshActorHost,
		SessionMeshAtespaces: meshAtespaces,
		RemoteExecActorHost:  opts.remoteExecActorHost,
		RemoteExecPort:       int32(opts.remoteExecPort),
		RemoteExecAudience:   opts.remoteExecAudience,
		RemoteExecAtespaces:  remoteExecAtespaces,
		T3MCPAtespaces:       t3MCPAtespaces,
		Logger:               logger,
	}
	svc, err := bridge.NewService(*cfg, bridge.NewMemoryThreadStore(), runner, ateCtl, temporalCtl, logger)
	if err != nil {
		return err
	}

	svc.Mesh, err = bridge.NewMeshClient(opts.meshURL, opts.meshTokenFile, opts.meshCAFile)
	if err != nil {
		logger.Warn("operator mesh disabled", "error", err)
	}

	auth, err := bridge.NewAuthenticator(bridge.AuthConfig{
		Mode:         opts.authMode,
		TokenFile:    opts.authTokenFile,
		UserHeader:   opts.authUserHeader,
		GroupsHeader: opts.authGroupsHeader,
	})
	if err != nil {
		return err
	}

	apiHandler := bridge.HandlerWithAuth(svc, auth)
	healthHandler := bridge.HealthHandler()

	type runningServer struct {
		name string
		srv  *http.Server
		ln   net.Listener
	}
	var servers []runningServer

	if opts.unixSocket != "" {
		modeVal, err := strconv.ParseUint(opts.unixSocketMode, 8, 32)
		if err != nil {
			return fmt.Errorf("invalid --unix-socket-mode %q: %w", opts.unixSocketMode, err)
		}
		if dir := filepath.Dir(opts.unixSocket); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o750); err != nil {
				return fmt.Errorf("create unix socket parent dir %q: %w", dir, err)
			}
		}
		if fi, statErr := os.Lstat(opts.unixSocket); statErr == nil {
			if fi.Mode()&os.ModeSocket == 0 {
				return fmt.Errorf("refusing to remove non-socket path %q", opts.unixSocket)
			}
			if err := os.Remove(opts.unixSocket); err != nil {
				return fmt.Errorf("remove stale unix socket %q: %w", opts.unixSocket, err)
			}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return fmt.Errorf("stat unix socket %q: %w", opts.unixSocket, statErr)
		}
		oldMask := syscall.Umask(0o177)
		ln, err := net.Listen("unix", opts.unixSocket)
		syscall.Umask(oldMask)
		if err != nil {
			return fmt.Errorf("listen unix %q: %w", opts.unixSocket, err)
		}
		if err := os.Chmod(opts.unixSocket, os.FileMode(modeVal)); err != nil {
			_ = ln.Close()
			_ = os.Remove(opts.unixSocket)
			return fmt.Errorf("chmod unix socket %q: %w", opts.unixSocket, err)
		}
		defer func() { _ = os.Remove(opts.unixSocket) }()

		servers = append(servers, runningServer{
			name: "unix",
			ln:   ln,
			srv: &http.Server{
				Handler:           apiHandler,
				ReadHeaderTimeout: 10 * time.Second,
				IdleTimeout:       120 * time.Second,
			},
		})
		logger.Info("listening on unix socket", "path", opts.unixSocket, "mode", opts.unixSocketMode)
	}

	if opts.listen != "" {
		h := apiHandler
		role := "api"
		if opts.apiUnixOnly {
			h = healthHandler
			role = "health-only"
		}
		ln, err := net.Listen("tcp", opts.listen)
		if err != nil {
			for _, rs := range servers {
				_ = rs.ln.Close()
			}
			return fmt.Errorf("listen tcp %q: %w", opts.listen, err)
		}
		servers = append(servers, runningServer{
			name: "tcp-" + role,
			ln:   ln,
			srv: &http.Server{
				Handler:           h,
				ReadHeaderTimeout: 10 * time.Second,
				IdleTimeout:       120 * time.Second,
			},
		})
		logger.Info("listening on tcp", "addr", ln.Addr().String(), "mode", role)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, len(servers))
	var wg sync.WaitGroup
	for _, rs := range servers {
		wg.Add(1)
		go func(rs runningServer) {
			defer wg.Done()
			if err := rs.srv.Serve(rs.ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- fmt.Errorf("%s server: %w", rs.name, err)
			}
		}(rs)
	}

	var serveErr error
	select {
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	case err := <-errCh:
		serveErr = err
		logger.Error("listener failed, shutting down", "error", err)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, rs := range servers {
		if err := rs.srv.Shutdown(shutdownCtx); err != nil {
			logger.Warn("server shutdown error", "server", rs.name, "error", err)
		}
	}
	wg.Wait()
	return serveErr
}

// checkRemoteExec returns the atespaces whose actors can call
// factory-bazel-remote, and refuses a configuration that is not complete.
func (o options) checkRemoteExec() ([]string, error) {
	atespaces, err := bridge.ParseRemoteExecAtespaces(o.remoteExecAtespaces)
	if err != nil {
		return nil, err
	}
	host, audience := strings.TrimSpace(o.remoteExecActorHost), strings.TrimSpace(o.remoteExecAudience)
	if len(atespaces) > 0 && (host == "" || audience == "") {
		return nil, errors.New("--remote-exec-atespaces requires --remote-exec-actor-host and --remote-exec-audience")
	}
	if (host != "" || audience != "") && (o.remoteExecPort < 1 || o.remoteExecPort > 65535) {
		return nil, fmt.Errorf("--remote-exec-port %d is not a port", o.remoteExecPort)
	}
	return atespaces, nil
}

func parseFlags(args []string) (options, error) {
	fs := flag.NewFlagSet("t3-ate-bridge", flag.ContinueOnError)
	var opts options
	apiUnixOnly, err := envBool("T3_ATE_API_UNIX_ONLY")
	if err != nil {
		return options{}, err
	}
	remoteExecPort, err := envInt("T3_ATE_REMOTE_EXEC_PORT", 8080)
	if err != nil {
		return options{}, err
	}

	fs.StringVar(&opts.configPath, "config", firstEnv("T3_ATE_CONFIG"), "Path to JSON bridge config file (env: T3_ATE_CONFIG)")
	fs.StringVar(&opts.artifactsURL, "artifacts-url", firstEnv("T3_ATE_ARTIFACTS_URL"), "factory-artifacts HTTP base URL for direct-ATE SSE streaming (env: T3_ATE_ARTIFACTS_URL)")
	fs.StringVar(&opts.artifactsTokenFile, "artifacts-token-file", firstEnv("T3_ATE_ARTIFACTS_TOKEN_FILE"), "Path to projected bearer token for factory-artifacts (env: T3_ATE_ARTIFACTS_TOKEN_FILE)")
	fs.StringVar(&opts.temporalAddress, "temporal-address", firstEnv("T3_ATE_TEMPORAL_ADDRESS"), "Temporal frontend host:port (env: T3_ATE_TEMPORAL_ADDRESS)")
	fs.StringVar(&opts.temporalNamespace, "temporal-namespace", envOrDefault("T3_ATE_TEMPORAL_NAMESPACE", "factory"), "Temporal namespace (env: T3_ATE_TEMPORAL_NAMESPACE)")
	fs.StringVar(&opts.temporalServerName, "temporal-server-name", firstEnv("T3_ATE_TEMPORAL_SERVER_NAME"), "Temporal TLS server name (env: T3_ATE_TEMPORAL_SERVER_NAME)")
	fs.StringVar(&opts.temporalTLSCert, "temporal-tls-cert", firstEnv("T3_ATE_TEMPORAL_TLS_CERT"), "Path to podidentity.podcert.ate.dev client certificate bundle (env: T3_ATE_TEMPORAL_TLS_CERT)")
	fs.StringVar(&opts.temporalTLSKey, "temporal-tls-key", firstEnv("T3_ATE_TEMPORAL_TLS_KEY"), "Path to podidentity.podcert.ate.dev client key PEM (defaults to cert bundle; env: T3_ATE_TEMPORAL_TLS_KEY)")
	fs.StringVar(&opts.temporalTLSCA, "temporal-tls-ca", firstEnv("T3_ATE_TEMPORAL_TLS_CA"), "Path to servicedns.podcert.ate.dev CA trust bundle for Temporal TLS (env: T3_ATE_TEMPORAL_TLS_CA)")
	fs.StringVar(&opts.ateEndpoint, "ate-endpoint", firstEnv("T3_ATE_ATE_ENDPOINT", "T3_ATE_ENDPOINT"), "Agent Substrate control gRPC endpoint (env: T3_ATE_ATE_ENDPOINT / T3_ATE_ENDPOINT)")
	fs.StringVar(&opts.ateServerName, "ate-server-name", firstEnv("T3_ATE_ATE_SERVER_NAME", "T3_ATE_SERVER_NAME"), "TLS server name for Agent Substrate control API (env: T3_ATE_ATE_SERVER_NAME / T3_ATE_SERVER_NAME)")
	fs.StringVar(&opts.ateCAFile, "ate-ca-file", firstEnv("T3_ATE_ATE_CA_FILE", "T3_ATE_CA_FILE"), "Path to CA bundle for Agent Substrate TLS (env: T3_ATE_ATE_CA_FILE / T3_ATE_CA_FILE)")
	fs.StringVar(&opts.ateTokenFile, "ate-token-file", firstEnv("T3_ATE_ATE_TOKEN_FILE", "T3_ATE_TOKEN_FILE"), "Path to projected bearer token for Agent Substrate (env: T3_ATE_ATE_TOKEN_FILE / T3_ATE_TOKEN_FILE)")
	fs.StringVar(&opts.meshURL, "mesh-url", "", "Operator mesh MCP endpoint")
	fs.StringVar(&opts.meshTokenFile, "mesh-token-file", "", "Operator mesh bearer token file")
	fs.StringVar(&opts.meshCAFile, "mesh-ca-file", "", "Operator mesh TLS CA bundle")
	fs.StringVar(&opts.sessionMeshActorHost, "session-mesh-actor-host", firstEnv("T3_ATE_SESSION_MESH_ACTOR_HOST"), "Actor-facing host for session-mesh MCP egress policy (env: T3_ATE_SESSION_MESH_ACTOR_HOST)")
	fs.StringVar(&opts.sessionMeshAtespaces, "session-mesh-atespaces", firstEnv("T3_ATE_SESSION_MESH_ATESPACES"), "Comma-separated atespaces allowed to access session-mesh (env: T3_ATE_SESSION_MESH_ATESPACES)")
	fs.StringVar(&opts.remoteExecActorHost, "remote-exec-actor-host", firstEnv("T3_ATE_REMOTE_EXEC_ACTOR_HOST"), "Actor-facing host for factory-bazel-remote egress policy (env: T3_ATE_REMOTE_EXEC_ACTOR_HOST)")
	fs.IntVar(&opts.remoteExecPort, "remote-exec-port", remoteExecPort, "Port of factory-bazel-remote for the egress policy (env: T3_ATE_REMOTE_EXEC_PORT)")
	fs.StringVar(&opts.remoteExecAudience, "remote-exec-audience", firstEnv("T3_ATE_REMOTE_EXEC_AUDIENCE"), "Actor JWT audience for factory-bazel-remote (env: T3_ATE_REMOTE_EXEC_AUDIENCE)")
	fs.StringVar(&opts.remoteExecAtespaces, "remote-exec-atespaces", firstEnv("T3_ATE_REMOTE_EXEC_ATESPACES"), "Comma-separated atespaces allowed to access factory-bazel-remote (env: T3_ATE_REMOTE_EXEC_ATESPACES)")
	fs.StringVar(&opts.t3MCPAtespaces, "t3-mcp-atespaces", envOrDefault("T3_ATE_T3_MCP_ATESPACES", ""), "Comma-separated atespaces whose actors can call T3 Code tools, none by default (env: T3_ATE_T3_MCP_ATESPACES)")
	fs.StringVar(&opts.unixSocket, "unix-socket", firstEnv("T3_ATE_UNIX_SOCKET"), "Unix domain socket path to serve the bridge API (env: T3_ATE_UNIX_SOCKET)")
	fs.StringVar(&opts.unixSocketMode, "unix-socket-mode", envOrDefault("T3_ATE_UNIX_SOCKET_MODE", "0660"), "Octal file permissions for the Unix socket (env: T3_ATE_UNIX_SOCKET_MODE)")
	fs.StringVar(&opts.listen, "listen", envOrDefault("T3_ATE_LISTEN", ":8080"), "TCP address to listen on (env: T3_ATE_LISTEN)")
	fs.BoolVar(&opts.apiUnixOnly, "api-unix-only", apiUnixOnly, "Serve only /healthz and /readyz on TCP; serve API exclusively on Unix socket (env: T3_ATE_API_UNIX_ONLY)")
	fs.StringVar(&opts.probePath, "probe", "", "Probe the given health path (e.g. /healthz or /readyz) over --unix-socket and exit")
	fs.StringVar(&opts.authMode, "auth-mode", envOrDefault("T3_ATE_AUTH_MODE", "none"), "Inbound auth mode: none, bearer, or header (env: T3_ATE_AUTH_MODE)")
	fs.StringVar(&opts.authTokenFile, "auth-token-file", firstEnv("T3_ATE_AUTH_TOKEN_FILE"), "Path to shared bearer token file for --auth-mode=bearer (env: T3_ATE_AUTH_TOKEN_FILE)")
	fs.StringVar(&opts.authUserHeader, "auth-user-header", envOrDefault("T3_ATE_AUTH_USER_HEADER", "X-Forwarded-User"), "Trusted user identity header for --auth-mode=header (env: T3_ATE_AUTH_USER_HEADER)")
	fs.StringVar(&opts.authGroupsHeader, "auth-groups-header", envOrDefault("T3_ATE_AUTH_GROUPS_HEADER", "X-Forwarded-Groups"), "Trusted groups header for --auth-mode=header (env: T3_ATE_AUTH_GROUPS_HEADER)")

	if err := fs.Parse(args); err != nil {
		return options{}, err
	}
	return opts, nil
}

func runUnixProbe(socketPath, path string) error {
	if socketPath == "" {
		return errors.New("--probe requires --unix-socket")
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", socketPath)
			},
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://t3-ate-bridge.unix"+path, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("probe %s via %s: %w", path, socketPath, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("probe %s returned status %d", path, resp.StatusCode)
	}
	return nil
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func envOrDefault(key, def string) string {
	if v, ok := os.LookupEnv(key); ok {
		return strings.TrimSpace(v)
	}
	return def
}

func envInt(key string, def int) (int, error) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s=%q is not a number", key, v)
	}
	return n, nil
}

// envBool refuses a value that it cannot read. A guess would serve the API
// without authentication on TCP.
func envBool(key string) (bool, error) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s=%q is not a boolean", key, v)
	}
	return b, nil
}
