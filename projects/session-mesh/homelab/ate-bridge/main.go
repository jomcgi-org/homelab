package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// Read the projected ServiceAccount token on every call so rotation does
// not require a restart. Never forward the mesh caller's JWT to ATE.
type ateCredentials struct{ tokenFile string }

func (ateCredentials) RequireTransportSecurity() bool { return true }

func (c ateCredentials) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	headers := map[string]string{"ate-preview-allowed": "true"}
	if c.tokenFile != "" {
		raw, err := os.ReadFile(c.tokenFile)
		if err != nil {
			return nil, err
		}
		token := strings.TrimSpace(string(raw))
		if token == "" {
			return nil, fmt.Errorf("ATE bearer token file is empty")
		}
		headers["authorization"] = "Bearer " + token
	}
	return headers, nil
}

// tlsReloader reloads the server certificate chain and optional client CA
// bundle from disk whenever cert-manager rotates the mounted Secret files.
type tlsReloader struct {
	certFile, keyFile, caFile string

	mu        sync.Mutex
	certPEM   []byte
	keyPEM    []byte
	caPEM     []byte
	serverCfg *tls.Config
}

func newTLSReloader(certFile, keyFile, caFile string) (*tlsReloader, error) {
	r := &tlsReloader{certFile: certFile, keyFile: keyFile, caFile: caFile}
	if _, err := r.reload(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *tlsReloader) reload() (*tls.Config, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	certPEM, err := os.ReadFile(r.certFile)
	if err != nil {
		return nil, fmt.Errorf("read --tls-cert: %w", err)
	}
	keyPEM, err := os.ReadFile(r.keyFile)
	if err != nil {
		return nil, fmt.Errorf("read --tls-key: %w", err)
	}
	var caPEM []byte
	if r.caFile != "" {
		caPEM, err = os.ReadFile(r.caFile)
		if err != nil {
			return nil, fmt.Errorf("read --tls-ca: %w", err)
		}
	}

	if r.serverCfg != nil &&
		bytes.Equal(certPEM, r.certPEM) &&
		bytes.Equal(keyPEM, r.keyPEM) &&
		bytes.Equal(caPEM, r.caPEM) {
		return r.serverCfg, nil
	}

	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("load server TLS credentials: %w", err)
	}
	cfg := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
	}
	if r.caFile != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caPEM) {
			return nil, fmt.Errorf("no client CA certificates in --tls-ca")
		}
		cfg.ClientCAs = pool
		cfg.ClientAuth = tls.RequireAndVerifyClientCert
	}
	r.certPEM = certPEM
	r.keyPEM = keyPEM
	r.caPEM = caPEM
	r.serverCfg = cfg
	return cfg, nil
}

func (r *tlsReloader) getConfigForClient(*tls.ClientHelloInfo) (*tls.Config, error) {
	cfg, err := r.reload()
	if err == nil {
		return cfg, nil
	}
	// Keep serving the last valid credentials if a rotation briefly exposes a
	// mismatched cert/key pair before both mounted files update together.
	r.mu.Lock()
	fallback := r.serverCfg
	r.mu.Unlock()
	if fallback != nil {
		log.Printf("tls reload failed; keeping previous credentials: %v", err)
		return fallback, nil
	}
	return nil, err
}

func newRPCServer(certFile, keyFile, caFile, token string) (*grpc.Server, error) {
	if certFile == "" || keyFile == "" {
		return nil, fmt.Errorf("inbound gRPC TLS requires both --tls-cert and --tls-key")
	}
	reloader, err := newTLSReloader(certFile, keyFile, caFile)
	if err != nil {
		return nil, err
	}
	tlsCfg := &tls.Config{
		MinVersion:         tls.VersionTLS13,
		GetConfigForClient: reloader.getConfigForClient,
	}
	opts := []grpc.ServerOption{grpc.Creds(credentials.NewTLS(tlsCfg))}
	if token == "" {
		if caFile == "" {
			return nil, fmt.Errorf("inbound caller authentication requires --tls-ca or --auth-token / MESH_ADAPTER_AUTH_TOKEN")
		}
		return grpc.NewServer(opts...), nil
	}
	if strings.ContainsAny(token, " \t\r\n") {
		return nil, fmt.Errorf("invalid adapter bearer token")
	}
	want := []byte("Bearer " + token)
	opts = append(opts, grpc.UnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		values := metadata.ValueFromIncomingContext(ctx, "authorization")
		if len(values) != 1 || subtle.ConstantTimeCompare([]byte(values[0]), want) != 1 {
			return nil, status.Error(codes.Unauthenticated, "invalid adapter credential")
		}
		return next(ctx, req)
	}))
	return grpc.NewServer(opts...), nil
}

// drainTimeout is below the 30 s that Kubernetes gives a pod to stop. A shared
// resume can outlive it, and the caller then tries again on the new pod.
const drainTimeout = 10 * time.Second

// serve runs the gRPC server, and the metrics server when metricsListen is
// set, until ctx ends or one of them fails.
func serve(ctx context.Context, rpc *grpc.Server, listener net.Listener, metricsListen string, metrics http.Handler) error {
	defer listener.Close()
	done := make(chan error, 2)
	if metricsListen != "" {
		web, err := net.Listen("tcp", metricsListen)
		if err != nil {
			return err
		}
		srv := &http.Server{Handler: metrics, ReadHeaderTimeout: 5 * time.Second}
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
	go func() { done <- rpc.Serve(listener) }()
	fmt.Printf("READY %s\n", listener.Addr())
	select {
	case err := <-done:
		rpc.Stop()
		return err
	case <-ctx.Done():
		force := time.AfterFunc(drainTimeout, rpc.Stop)
		defer force.Stop()
		rpc.GracefulStop()
		return nil
	}
}

func main() {
	var cfg Config
	var jwt actorjwt.Options
	listen := flag.String("listen", "127.0.0.1:0", "TCP address for the mesh gRPC server")
	tlsCert := flag.String("tls-cert", "", "gRPC server certificate chain (PEM)")
	tlsKey := flag.String("tls-key", "", "gRPC server private key (PEM)")
	tlsCA := flag.String("tls-ca", "", "require client certificates signed by this CA bundle (PEM)")
	authToken := flag.String("auth-token", "", "caller bearer token (defaults to MESH_ADAPTER_AUTH_TOKEN)")
	flag.StringVar(&cfg.TenantID, "tenant-id", "homelab", "tenant served by this bridge")
	api := flag.String("ate-api-addr", os.Getenv("ATE_API_ADDR"), "ATE control gRPC target")
	ca := flag.String("ate-api-ca-file", os.Getenv("ATE_API_CA_FILE"), "ATE TLS CA bundle (default system roots)")
	serverName := flag.String("ate-api-server-name", os.Getenv("ATE_API_SERVER_NAME"), "ATE TLS server name (default target host)")
	token := flag.String("ate-api-token-file", os.Getenv("ATE_API_TOKEN_FILE"), "projected ATE ServiceAccount token")
	flag.StringVar(&cfg.RouterBaseURL, "router-base-url", os.Getenv("ATENET_ROUTER_URL"), "atenet router base URL")
	flag.StringVar(&cfg.RouterMode, "router-mode", "path", "select the actor by UID in the path or by ate-target-actor header (path, header)")
	flag.StringVar(&jwt.Issuer, "jwt-issuer", os.Getenv("ACTOR_JWT_ISSUER"), "actor JWT issuer")
	flag.StringVar(&jwt.Audience, "jwt-audience", os.Getenv("ACTOR_JWT_AUDIENCE"), "actor JWT audience")
	flag.StringVar(&jwt.CAFile, "jwt-ca-file", os.Getenv("ACTOR_JWT_CA_FILE"), "actor JWT issuer CA bundle")
	zones := flag.String("zone-map", "{}", "JSON object mapping atespaces to zones")
	serviceCallers := flag.String("service-callers", "{}", "JSON object mapping namespace/serviceaccount to non-admin zones")
	serviceAudience := flag.String("service-token-audience", "", "expected audience for projected service caller ServiceAccount tokens")
	kubeTokenReviewURL := flag.String("kube-tokenreview-url", "", "Kubernetes TokenReview API URL for projected service caller tokens")
	kubeCA := flag.String("kube-ca", "", "CA bundle for Kubernetes TokenReview API")
	kubeBearerFile := flag.String("kube-bearer-file", "", "mounted bearer token file used to call Kubernetes TokenReview")
	admins := flag.String("human-admin-zones", "human_operator", "comma-separated human-only policy zones")
	templates := flag.String("template-map", "{}", "JSON object mapping zones to ATE template references")
	egressPolicies := flag.String("egress-policy-map", "{}", "JSON object mapping zones to the protojson ATE EgressPolicy of their new actors")
	flag.StringVar(&cfg.ClusterDomain, "cluster-domain", "cluster.local", "Kubernetes cluster DNS domain appended to .svc hostnames in egress policies")
	metricsListen := flag.String("metrics-listen", "", "HTTP listener for /metrics and /healthz (empty to disable)")
	pools := flag.String("pool-map", "{}", "JSON object mapping atespaces to the namespace and pool of their WorkerPool")
	flag.DurationVar(&cfg.WakeDemandTTL, "wake-demand-ttl", defaultWakeDemandTTL, "how long a wake without a worker keeps the demand of its pool")
	flag.DurationVar(&cfg.WakeHandoffGrace, "wake-handoff-grace", defaultWakeHandoffGrace, "how long a resumed actor keeps the demand of its pool")
	flag.DurationVar(&cfg.ResumeRetryTimeout, "resume-retry-timeout", defaultResumeRetryTimeout, "how long one resume waits for a worker")
	flag.Parse()
	if *authToken == "" {
		*authToken = os.Getenv("MESH_ADAPTER_AUTH_TOKEN")
	}
	for _, zone := range strings.Split(*admins, ",") {
		cfg.HumanAdminZones = append(cfg.HumanAdminZones, strings.TrimSpace(zone))
	}
	if *api == "" {
		log.Fatal("--ate-api-addr is required")
	}
	if err := json.Unmarshal([]byte(*zones), &cfg.ZoneMap); err != nil {
		log.Fatalf("invalid --zone-map: %v", err)
	}
	if err := json.Unmarshal([]byte(*serviceCallers), &cfg.ServiceCallers); err != nil {
		log.Fatalf("invalid --service-callers: %v", err)
	}
	if err := json.Unmarshal([]byte(*templates), &cfg.TemplateMap); err != nil {
		log.Fatalf("invalid --template-map: %v", err)
	}
	poolMap, err := parsePoolMap(*pools)
	if err != nil {
		log.Fatalf("invalid --pool-map: %v", err)
	}
	cfg.PoolMap = poolMap
	policies, err := parseEgressPolicyMap(*egressPolicies)
	if err != nil {
		log.Fatalf("invalid --egress-policy-map: %v", err)
	}
	cfg.EgressPolicyMap = policies
	server, err := newRPCServer(*tlsCert, *tlsKey, *tlsCA, *authToken)
	if err != nil {
		log.Fatal(err)
	}
	jwt.RequireActorUID = true
	verifier, err := actorjwt.New(jwt)
	if err != nil {
		log.Fatal(err)
	}
	transport := credentials.NewTLS(&tls.Config{ServerName: *serverName, MinVersion: tls.VersionTLS13})
	if *ca != "" {
		transport, err = credentials.NewClientTLSFromFile(*ca, *serverName)
		if err != nil {
			log.Fatal(err)
		}
	}
	conn, err := grpc.NewClient(*api, grpc.WithTransportCredentials(transport),
		grpc.WithPerRPCCredentials(ateCredentials{tokenFile: *token}))
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()
	b, err := newBridge(cfg, ateapi.NewControlClient(conn), verifier)
	if err != nil {
		log.Fatal(err)
	}
	if len(cfg.ServiceCallers) > 0 {
		svcVerifier, err := newKubeServiceVerifier(kubeServiceVerifierConfig{
			url:        *kubeTokenReviewURL,
			caFile:     *kubeCA,
			bearerFile: *kubeBearerFile,
			audience:   *serviceAudience,
			allowed:    cfg.ServiceCallers,
		})
		if err != nil {
			log.Fatal(err)
		}
		b.serviceVerifier = svcVerifier
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	meshv1.RegisterRuntimeServiceServer(server, b)
	meshv1.RegisterProvisionerServiceServer(server, b)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go verifier.Run(ctx)
	if err := serve(ctx, server, listener, *metricsListen, b.demand.handler()); err != nil {
		log.Fatal(err)
	}
}
