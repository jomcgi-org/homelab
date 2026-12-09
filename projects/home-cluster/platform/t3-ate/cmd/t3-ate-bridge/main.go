// Command t3-ate-bridge runs the in-cluster HTTP/SSE bridge between node-local
// T3 ACP clients, kagent A2A/SessionService, and the Agent Substrate control API.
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

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/ate"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/bridge"
)

type options struct {
	configPath          string
	kagentURL           string
	kagentGRPC          string
	kagentTokenFile     string
	kagentTokenAudience string
	kubeAPIURL          string
	kubeTokenFile       string
	kubeCAFile          string
	ateEndpoint         string
	ateServerName       string
	ateCAFile           string
	ateTokenFile        string
	unixSocket          string
	unixSocketMode      string
	listen              string
	apiUnixOnly         bool
	probePath           string
	authMode            string
	authTokenFile       string
	authUserHeader      string
	authGroupsHeader    string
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
	if opts.kagentURL == "" {
		return errors.New("missing required --kagent-url / T3_ATE_KAGENT_URL")
	}
	if opts.kagentGRPC == "" {
		return errors.New("missing required --kagent-grpc / T3_ATE_KAGENT_GRPC")
	}
	if opts.apiUnixOnly && opts.unixSocket == "" {
		return errors.New("--api-unix-only requires --unix-socket / T3_ATE_UNIX_SOCKET")
	}
	if opts.unixSocket == "" && opts.listen == "" {
		return errors.New("at least one of --unix-socket or --listen must be set")
	}

	cfg, err := bridge.LoadConfig(opts.configPath)
	if err != nil {
		return err
	}

	var kagentTokens *kagent.TokenSource
	if opts.kagentTokenFile != "" {
		kagentTokens = &kagent.TokenSource{Path: opts.kagentTokenFile}
	}

	sessions, err := kagent.DialSessions(opts.kagentGRPC, kagentTokens)
	if err != nil {
		return fmt.Errorf("dial kagent sessions: %w", err)
	}
	defer func() { _ = sessions.Close() }()

	a2a := &kagent.A2A{
		BaseURL:     opts.kagentURL,
		Tokens:      kagentTokens,
		SendTimeout: kagent.CoderSendTimeout,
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

	svc, err := bridge.NewService(*cfg, sessions, a2a, ateCtl, logger)
	if err != nil {
		return err
	}

	if cfg.DiscoverAllAgents {
		if opts.kubeTokenFile == "" {
			logger.Warn("discoverAllAgents configured but --kube-token-file is empty; dynamic cluster kagent agent discovery disabled")
		} else {
			discoverer, derr := bridge.NewKubeAgentDiscoverer(bridge.KubeAgentDiscovererConfig{
				APIServerURL:    opts.kubeAPIURL,
				CallerTokenFile: opts.kubeTokenFile,
				CAFile:          opts.kubeCAFile,
			})
			if derr != nil {
				return fmt.Errorf("init kube agent discoverer: %w", derr)
			}
			svc.SetAgentDiscoverer(discoverer)
			logger.Info("enabled dynamic cluster kagent agent discovery",
				"excludeNamespaces", cfg.ExcludeNamespaces,
				"excludeAgents", cfg.ExcludeAgents)
		}
	}

	if len(cfg.DelegatedIdentities) > 0 {
		if opts.kubeTokenFile == "" {
			logger.Warn("delegatedIdentities configured but --kube-token-file is empty; delegated factory kagent sessions disabled",
				"count", len(cfg.DelegatedIdentities))
		} else {
			minter, merr := bridge.NewTokenRequestMinter(bridge.TokenRequestConfig{
				APIServerURL:    opts.kubeAPIURL,
				CallerTokenFile: opts.kubeTokenFile,
				CAFile:          opts.kubeCAFile,
				Audience:        opts.kagentTokenAudience,
			})
			if merr != nil {
				return fmt.Errorf("init kube tokenrequest minter: %w", merr)
			}
			for _, ident := range cfg.DelegatedIdentities {
				tokSrc := minter.TokenSource(ident.Namespace, ident.ServiceAccount)
				dSessions, derr := kagent.DialSessions(opts.kagentGRPC, tokSrc)
				if derr != nil {
					return fmt.Errorf("dial delegated kagent sessions for %s: %w", ident.Key(), derr)
				}
				defer func(c *kagent.Sessions) { _ = c.Close() }(dSessions)
				dA2A := &kagent.A2A{
					BaseURL:     opts.kagentURL,
					Tokens:      tokSrc,
					SendTimeout: kagent.CoderSendTimeout,
				}
				if addErr := svc.AddDelegatedClient(bridge.DelegatedClient{
					Owner:    ident.Key(),
					AgentIDs: ident.AgentIDs,
					Sessions: dSessions,
					A2A:      dA2A,
				}); addErr != nil {
					return addErr
				}
				logger.Info("registered delegated factory identity", "owner", ident.Key(), "agents", ident.AgentIDs)
			}
		}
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
		// Tighten umask around bind so the socket inode never briefly appears
		// world-accessible before Chmod applies the requested mode.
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

func parseFlags(args []string) (options, error) {
	fs := flag.NewFlagSet("t3-ate-bridge", flag.ContinueOnError)
	var opts options

	fs.StringVar(&opts.configPath, "config", firstEnv("T3_ATE_CONFIG"), "Path to JSON bridge config file (env: T3_ATE_CONFIG)")
	fs.StringVar(&opts.kagentURL, "kagent-url", firstEnv("T3_ATE_KAGENT_URL"), "kagent A2A HTTP base URL (env: T3_ATE_KAGENT_URL)")
	fs.StringVar(&opts.kagentGRPC, "kagent-grpc", firstEnv("T3_ATE_KAGENT_GRPC"), "kagent SessionService gRPC target (env: T3_ATE_KAGENT_GRPC)")
	fs.StringVar(&opts.kagentTokenFile, "kagent-token-file", firstEnv("T3_ATE_KAGENT_TOKEN_FILE"), "Path to projected bearer token for kagent (env: T3_ATE_KAGENT_TOKEN_FILE)")
	fs.StringVar(&opts.kagentTokenAudience, "kagent-token-audience", envOrDefault("T3_ATE_KAGENT_TOKEN_AUDIENCE", "kagent-invocation"), "Audience requested when minting delegated kagent tokens (env: T3_ATE_KAGENT_TOKEN_AUDIENCE)")
	fs.StringVar(&opts.kubeAPIURL, "kube-api-url", envOrDefault("T3_ATE_KUBE_API_URL", "https://kubernetes.default.svc:443"), "Kubernetes API server URL for delegated ServiceAccount TokenRequests (env: T3_ATE_KUBE_API_URL)")
	fs.StringVar(&opts.kubeTokenFile, "kube-token-file", firstEnv("T3_ATE_KUBE_TOKEN_FILE"), "Path to projected kube-apiserver bearer token for TokenRequest minting (env: T3_ATE_KUBE_TOKEN_FILE)")
	fs.StringVar(&opts.kubeCAFile, "kube-ca-file", firstEnv("T3_ATE_KUBE_CA_FILE"), "Path to Kubernetes API server CA bundle (env: T3_ATE_KUBE_CA_FILE)")
	fs.StringVar(&opts.ateEndpoint, "ate-endpoint", firstEnv("T3_ATE_ATE_ENDPOINT", "T3_ATE_ENDPOINT"), "Agent Substrate control gRPC endpoint (env: T3_ATE_ATE_ENDPOINT / T3_ATE_ENDPOINT)")
	fs.StringVar(&opts.ateServerName, "ate-server-name", firstEnv("T3_ATE_ATE_SERVER_NAME", "T3_ATE_SERVER_NAME"), "TLS server name for Agent Substrate control API (env: T3_ATE_ATE_SERVER_NAME / T3_ATE_SERVER_NAME)")
	fs.StringVar(&opts.ateCAFile, "ate-ca-file", firstEnv("T3_ATE_ATE_CA_FILE", "T3_ATE_CA_FILE"), "Path to CA bundle for Agent Substrate TLS (env: T3_ATE_ATE_CA_FILE / T3_ATE_CA_FILE)")
	fs.StringVar(&opts.ateTokenFile, "ate-token-file", firstEnv("T3_ATE_ATE_TOKEN_FILE", "T3_ATE_TOKEN_FILE"), "Path to projected bearer token for Agent Substrate (env: T3_ATE_ATE_TOKEN_FILE / T3_ATE_TOKEN_FILE)")
	fs.StringVar(&opts.unixSocket, "unix-socket", firstEnv("T3_ATE_UNIX_SOCKET"), "Unix domain socket path to serve the bridge API (env: T3_ATE_UNIX_SOCKET)")
	fs.StringVar(&opts.unixSocketMode, "unix-socket-mode", envOrDefault("T3_ATE_UNIX_SOCKET_MODE", "0660"), "Octal file permissions for the Unix socket (env: T3_ATE_UNIX_SOCKET_MODE)")
	fs.StringVar(&opts.listen, "listen", envOrDefault("T3_ATE_LISTEN", ":8080"), "TCP address to listen on (env: T3_ATE_LISTEN)")
	fs.BoolVar(&opts.apiUnixOnly, "api-unix-only", envBool("T3_ATE_API_UNIX_ONLY", false), "Serve only /healthz and /readyz on TCP; serve API exclusively on Unix socket (env: T3_ATE_API_UNIX_ONLY)")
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

func envBool(key string, def bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return b
}
