package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	meshv1 "github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"github.com/jomcgi/homelab/projects/factory/broker/v2grants"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

type options struct {
	listen, dsn, keys, jwksFile, atespace, token, holder, authFile, cert, key string
	tokenReviewURL, kubeCA, kubeBearerFile, tokenAudience, brokerNS, brokerSA string
	brokerCallers, budgetCallers, infraCallers                                string
	metricsListen, accountOnlyAtespaces, infraPoolClasses                     string
	local                                                                     bool
}

func (o *options) flags(fs *flag.FlagSet) {
	fs.StringVar(&o.listen, "listen", "127.0.0.1:0", "meter gRPC listener")
	fs.StringVar(&o.metricsListen, "metrics-listen", "", "HTTP listener for /metrics and /healthz (empty to disable)")
	fs.StringVar(&o.dsn, "dsn", "", "factory_broker_accounting PostgreSQL DSN")
	fs.StringVar(&o.dsn, "postgres-dsn", "", "alias for --dsn")
	fs.StringVar(&o.keys, "jwks-url", os.Getenv("MESH_CHARGE_JWKS_URL"), "dedicated mesh charge JWKS endpoint")
	fs.StringVar(&o.jwksFile, "jwks-file", os.Getenv("MESH_CHARGE_JWKS_FILE"), "mounted public mesh charge JWKS file")
	fs.StringVar(&o.atespace, "default-atespace", os.Getenv("MESH_DEFAULT_ATESPACE"), "atespace for actors without a signed zone")
	fs.StringVar(&o.accountOnlyAtespaces, "account-only-atespaces", "", "atespaces whose calls for a user need no turn grant, comma separated")
	fs.StringVar(&o.token, "auth-token", "", "single broker bearer token (prefer MESH_ADAPTER_AUTH_TOKEN)")
	fs.StringVar(&o.holder, "holder-id", "", "holder bound to the single broker token")
	fs.StringVar(&o.authFile, "auth-file", "", "mounted JSON array of role, holder_id and token credentials")
	fs.StringVar(&o.tokenReviewURL, "kube-tokenreview-url", "", "Kubernetes TokenReview API URL for pod-bound broker tokens")
	fs.StringVar(&o.kubeCA, "kube-ca", "", "CA bundle for Kubernetes TokenReview API")
	fs.StringVar(&o.kubeBearerFile, "kube-bearer-file", "", "mounted bearer file used to call Kubernetes TokenReview")
	fs.StringVar(&o.tokenAudience, "token-audience", "", "expected audience for projected broker ServiceAccount tokens")
	fs.StringVar(&o.brokerNS, "broker-namespace", "", "expected namespace for projected broker ServiceAccount tokens")
	fs.StringVar(&o.brokerSA, "broker-service-account", "", "expected ServiceAccount name for projected broker tokens")
	fs.StringVar(&o.brokerCallers, "broker-callers", "", "additional namespace/serviceaccount pairs for projected broker tokens, comma separated")
	fs.StringVar(&o.budgetCallers, "budget-callers", "", "namespace/serviceaccount pairs that may move budget between envelopes, comma separated")
	fs.StringVar(&o.infraCallers, "infra-callers", "", "namespace/serviceaccount pairs that may only emit infra usage, comma separated")
	fs.StringVar(&o.infraPoolClasses, "infra-pool-classes", "", "pool classes that the infra metrics name in their pool_class label, comma separated")
	fs.StringVar(&o.cert, "tls-cert", "", "server certificate chain")
	fs.StringVar(&o.key, "tls-key", "", "server private key")
	fs.BoolVar(&o.local, "allow-insecure-local", false, "allow plaintext loopback development RPCs with caller authentication")
}

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	var o options
	o.flags(flag.CommandLine)
	flag.Parse()
	if o.dsn == "" {
		o.dsn = os.Getenv("FACTORY_V2_DSN")
	}
	if o.token == "" {
		o.token = os.Getenv("MESH_ADAPTER_AUTH_TOKEN")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := serve(ctx, o); err != nil {
		slog.Error("broker meter stopped", "error", err)
		os.Exit(1)
	}
}

// opaqueList refuses an empty or malformed item, so a typing error cannot
// change which atespaces need a turn grant or add an unsafe metric label.
func opaqueList(flag, list string) ([]string, error) {
	if list == "" {
		return nil, nil
	}
	items := strings.Split(list, ",")
	for _, item := range items {
		if !opaque(item) {
			return nil, fmt.Errorf("invalid --%s item %q", flag, item)
		}
	}
	return items, nil
}

func serve(ctx context.Context, o options) error {
	if o.dsn == "" {
		return errors.New("missing --dsn or FACTORY_V2_DSN")
	}
	accountOnly, err := opaqueList("account-only-atespaces", o.accountOnlyAtespaces)
	if err != nil {
		return err
	}
	poolClasses, err := opaqueList("infra-pool-classes", o.infraPoolClasses)
	if err != nil {
		return err
	}
	for _, class := range poolClasses {
		if class == poolUnknown || class == poolUnspecified {
			return fmt.Errorf("reserved --infra-pool-classes item %q", class)
		}
	}
	var verifier *chargeVerifier
	switch {
	case o.keys != "" && o.jwksFile != "":
		return errors.New("specify only one of --jwks-url or --jwks-file")
	case o.jwksFile != "":
		var err error
		verifier, err = newChargeVerifierFile(o.jwksFile)
		if err != nil {
			return fmt.Errorf("invalid --jwks-file or MESH_CHARGE_JWKS_FILE: %w", err)
		}
	default:
		u, err := url.Parse(o.keys)
		if err != nil || (u.Scheme != "https" && !(o.local && u.Scheme == "http")) || u.Host == "" || u.User != nil {
			return errors.New("invalid --jwks-url or MESH_CHARGE_JWKS_URL")
		}
		verifier, err = newChargeVerifier(nil, o.keys)
		if err != nil {
			return err
		}
	}
	var creds []credential
	if o.authFile != "" {
		data, err := os.ReadFile(o.authFile)
		if err != nil || json.Unmarshal(data, &creds) != nil {
			return errors.New("cannot load meter credentials")
		}
	}
	if o.token != "" {
		creds = append(creds, credential{Role: "broker", Holder: o.holder, Token: o.token})
	}
	var auth callers
	if o.tokenReviewURL != "" {
		podVerifier, err := newKubeTokenReviewVerifier(tokenReviewConfig{
			url:            o.tokenReviewURL,
			caFile:         o.kubeCA,
			bearerFile:     o.kubeBearerFile,
			audience:       o.tokenAudience,
			namespace:      o.brokerNS,
			serviceAccount: o.brokerSA,
			brokerCallers:  o.brokerCallers,
			budgetCallers:  o.budgetCallers,
			infraCallers:   o.infraCallers,
		})
		if err != nil {
			return err
		}
		auth.pod = podVerifier
	}
	if err := auth.configure(creds); err != nil {
		return err
	}
	var opts []grpc.ServerOption
	if o.local {
		host, _, err := net.SplitHostPort(o.listen)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			return errors.New("insecure mode requires a loopback address")
		}
	} else {
		reloader, err := newServerTLSReloader(o.cert, o.key)
		if err != nil {
			return errors.New("valid --tls-cert and --tls-key required")
		}
		opts = append(opts, grpc.Creds(credentials.NewTLS(&tls.Config{
			MinVersion:         tls.VersionTLS13,
			GetConfigForClient: reloader.getConfigForClient,
		})))
	}
	db, err := v2grants.Open(o.dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	ledger := postgresLedger{db}
	meter := newBridge(ledger, verifier, o.atespace, nil)
	meter.auth = auth
	meter.accountOnly = accountOnly
	meter.metrics = newMeterMetrics(poolClasses...)
	if err := meter.sweep(ctx); err != nil {
		return err
	}
	if err := meter.ReplayPendingUsage(ctx); err != nil {
		slog.WarnContext(ctx, "meter usage replay pending")
	}
	listener, err := net.Listen("tcp", o.listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	done := make(chan error, 2)
	if o.metricsListen != "" {
		web, err := net.Listen("tcp", o.metricsListen)
		if err != nil {
			return err
		}
		srv := &http.Server{Handler: meter.metrics.handler(ledger), ReadHeaderTimeout: 5 * time.Second}
		go func() {
			if err := srv.Serve(web); !errors.Is(err, http.ErrServerClosed) {
				done <- err
			}
		}()
		defer func() {
			// ctx is already done here, so the drain needs its own deadline.
			drain, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = srv.Shutdown(drain)
		}()
	}
	opts = append(opts, grpc.UnaryInterceptor(meter.metrics.countRPC))
	rpc := grpc.NewServer(opts...)
	meshv1.RegisterMeterServiceServer(rpc, meter)
	go func() { done <- rpc.Serve(listener) }()
	fmt.Printf("READY %s\n", listener.Addr())
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-ticker.C:
			if err := meter.sweep(ctx); err != nil {
				slog.WarnContext(ctx, "meter sweep pending")
			}
			if err := meter.ReplayPendingUsage(ctx); err != nil {
				slog.WarnContext(ctx, "meter usage replay pending")
			}
		case <-ctx.Done():
			// Other replicas continue to serve these leases.
			rpc.GracefulStop()
			return nil
		}
	}
}

type serverTLSReloader struct {
	certFile string
	keyFile  string

	mu        sync.Mutex
	certPEM   []byte
	keyPEM    []byte
	serverCfg *tls.Config
}

func newServerTLSReloader(certFile, keyFile string) (*serverTLSReloader, error) {
	if certFile == "" || keyFile == "" {
		return nil, errors.New("missing tls cert or key")
	}
	r := &serverTLSReloader{certFile: certFile, keyFile: keyFile}
	if _, err := r.reload(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *serverTLSReloader) reload() (*tls.Config, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	certPEM, err := os.ReadFile(r.certFile)
	if err != nil {
		return nil, err
	}
	keyPEM, err := os.ReadFile(r.keyFile)
	if err != nil {
		return nil, err
	}
	if r.serverCfg != nil && bytes.Equal(certPEM, r.certPEM) && bytes.Equal(keyPEM, r.keyPEM) {
		return r.serverCfg, nil
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, err
	}
	cfg := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
	}
	r.certPEM = certPEM
	r.keyPEM = keyPEM
	r.serverCfg = cfg
	return cfg, nil
}

func (r *serverTLSReloader) getConfigForClient(*tls.ClientHelloInfo) (*tls.Config, error) {
	cfg, err := r.reload()
	if err == nil {
		return cfg, nil
	}
	r.mu.Lock()
	fallback := r.serverCfg
	r.mu.Unlock()
	if fallback != nil {
		slog.Warn("meter TLS reload failed, retaining previous server certificate", "error", err)
		return fallback, nil
	}
	return nil, err
}
