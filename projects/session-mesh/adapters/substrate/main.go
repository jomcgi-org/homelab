package main

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"strings"

	"github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// Tenant names and addresses are fixture data, including in the local example.
const defaultFixture = `{
  "tokens": {
    "valid": {"tenant_id":"t1","actor_id":"a1","zone":"coder","groups":["eng"],
      "expires_in_seconds":300,"attested_topics":[{"kind":"role","key":"coder"}],
      "actor_uid":"uid-a1","activation_id":"act-1","runtime_ref":"ref-a1",
      "session_epoch":1,"upstream_url":"http://127.0.0.1:9001","parked":false},
    "expired": {"expires_at_unix":0},
    "revoked": {"expires_in_seconds":300,"revoked":true}
  },
  "routes": {
    "r1": {"tenant_id":"t1","route_id":"r1","actor_uid":"uid-a1",
      "activation_id":"act-1","zone":"coder","upstream_url":"http://127.0.0.1:9001"}
  }
}`

type fixture struct {
	Tokens map[string]tokenSpec `json:"tokens"`
	Routes map[string]routeSpec `json:"routes"`
}

type topic struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
}

type tokenSpec struct {
	TenantID         string   `json:"tenant_id"`
	ActorID          string   `json:"actor_id"`
	Zone             string   `json:"zone"`
	Groups           []string `json:"groups"`
	ExpiresInSeconds int64    `json:"expires_in_seconds"`
	ExpiresAtUnix    *int64   `json:"expires_at_unix"`
	Revoked          bool     `json:"revoked"`
	AttestedTopics   []topic  `json:"attested_topics"`
	ActorUID         string   `json:"actor_uid"`
	ActivationID     string   `json:"activation_id"`
	RuntimeRef       string   `json:"runtime_ref"`
	SessionEpoch     uint64   `json:"session_epoch"`
	UpstreamURL      string   `json:"upstream_url"`
	Parked           bool     `json:"parked"`
}

type routeSpec struct {
	TenantID     string `json:"tenant_id"`
	RouteID      string `json:"route_id"`
	ActorUID     string `json:"actor_uid"`
	ActivationID string `json:"activation_id"`
	Zone         string `json:"zone"`
	UpstreamURL  string `json:"upstream_url"`
}

func loadServer(path string) (*server, error) {
	data := []byte(defaultFixture)
	if path != "" {
		var err error
		data, err = os.ReadFile(path)
		if err != nil {
			return nil, err
		}
	}
	var f fixture
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, err
	}
	return newServer(f)
}

// Check the actual bound IP, including wildcard and dual-stack listeners.
// Deploy bearer-authenticated traffic over a protected transport.
func callerAuth(addr net.Addr, token string, live, dev bool) (grpc.UnaryServerInterceptor, error) {
	if token == "" {
		tcp, ok := addr.(*net.TCPAddr)
		if live || (!dev && (!ok || !tcp.IP.IsLoopback())) {
			return nil, fmt.Errorf("live backend or non-loopback listener requires --auth-token or MESH_ADAPTER_AUTH_TOKEN")
		}
		return nil, nil
	}
	if strings.ContainsAny(token, " \t\r\n") {
		return nil, fmt.Errorf("invalid adapter bearer token")
	}
	want := []byte("Bearer " + token)
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		values := metadata.ValueFromIncomingContext(ctx, "authorization")
		if len(values) != 1 || subtle.ConstantTimeCompare([]byte(values[0]), want) != 1 {
			return nil, status.Error(codes.Unauthenticated, "invalid adapter credential")
		}
		return next(ctx, req)
	}, nil
}

func newRPCServer(auth grpc.UnaryServerInterceptor, certFile, keyFile, caFile string) (*grpc.Server, error) {
	interceptor := grpc.UnaryInterceptor(auth)
	if certFile == "" && keyFile == "" && caFile == "" {
		return grpc.NewServer(interceptor), nil
	}
	if certFile == "" || keyFile == "" {
		return nil, fmt.Errorf("TLS requires both -tls-cert and -tls-key")
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	config := &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, err
		}
		config.ClientCAs = x509.NewCertPool()
		if !config.ClientCAs.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no client CA certificates in -tls-ca")
		}
		config.ClientAuth = tls.RequireAndVerifyClientCert
	}
	creds := credentials.NewTLS(config)
	return grpc.NewServer(interceptor, grpc.Creds(creds)), nil
}

func dialMeter(endpoint, caFile, serverName string) (*grpc.ClientConn, error) {
	tlsConfig := &tls.Config{
		MinVersion: tls.VersionTLS13,
		ServerName: serverName,
	}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("read -meter-tls-ca: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no CA certificates in -meter-tls-ca")
		}
		tlsConfig.RootCAs = pool
	}
	return grpc.NewClient(endpoint, grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)))
}

func main() {
	cert := flag.String("tls-cert", "", "gRPC server certificate chain (PEM)")
	key := flag.String("tls-key", "", "gRPC server private key (PEM)")
	ca := flag.String("tls-ca", "", "require client certificates signed by this CA bundle (PEM)")
	authToken := flag.String("auth-token", "", "caller bearer token (defaults to MESH_ADAPTER_AUTH_TOKEN)")
	dev := flag.Bool("allow-insecure-local", false, "allow unauthenticated in-memory development listeners")
	listen := flag.String("listen", "127.0.0.1:0", "TCP address for the gRPC server")
	path := flag.String("fixture", "", "JSON fixture file (defaults to local example)")
	api := flag.String("api-url", "", "Substrate API base URL")
	router := flag.String("router-base-url", "", "runtime router base URL")
	tenant := flag.String("tenant-id", "", "tenant served by this adapter")
	tokenEnv := flag.String("api-token-env", "", "optional environment variable with the API bearer token")
	apiCA := flag.String("api-tls-ca", "", "PEM CA bundle for --api-url (default system roots)")
	meter := flag.String("meter-endpoint", "", "TLS gRPC meter target (host:port) for trusted JSON samples on stdin")
	meterCA := flag.String("meter-tls-ca", "", "CA bundle (PEM) for -meter-endpoint (default system roots)")
	meterServerName := flag.String("meter-tls-server-name", "", "TLS server name override for -meter-endpoint")
	flag.Parse()
	if *authToken == "" {
		*authToken = os.Getenv("MESH_ADAPTER_AUTH_TOKEN")
	}
	liveBackend := *api != "" || *router != "" || *tenant != "" || *tokenEnv != "" || *apiCA != "" || *meter != ""
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	auth, err := callerAuth(listener.Addr(), *authToken, liveBackend, *dev || *path != "")
	if err != nil {
		log.Fatal(err)
	}
	rpc, err := newRPCServer(auth, *cert, *key, *ca)
	if err != nil {
		log.Fatal(err)
	}
	var adapter adapterServer
	if !liveBackend {
		adapter, err = loadServer(*path)
	} else if *path != "" {
		log.Fatal("cannot combine a fixture with live API settings")
	} else {
		var live *httpBackend
		live, err = newHTTPBackend(*api, *router, *tenant, *tokenEnv, *apiCA)
		adapter = live
		if err == nil && *meter != "" {
			meterToken := os.Getenv("MESH_METER_AUTH_TOKEN")
			if meterToken == "" || strings.ContainsAny(meterToken, " \t\r\n") {
				log.Fatal("--meter-endpoint requires a valid MESH_METER_AUTH_TOKEN")
			}
			conn, dialErr := dialMeter(*meter, *meterCA, *meterServerName)
			if dialErr != nil {
				log.Fatalf("invalid meter endpoint: %v", dialErr)
			}
			defer conn.Close()
			go func() {
				ctx := metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer "+meterToken)
				if err := live.streamComputeSamples(ctx, os.Stdin, meshv1.NewMeterServiceClient(conn)); err != nil {
					log.Printf("compute sample stream stopped (%s)", status.Code(err))
				}
			}()
		}
	}
	if err != nil {
		log.Fatal(err)
	}
	meshv1.RegisterRuntimeServiceServer(rpc, adapter)
	meshv1.RegisterProvisionerServiceServer(rpc, adapter)
	fmt.Printf("READY %s\n", listener.Addr())
	if err := rpc.Serve(listener); err != nil {
		log.Fatal(err)
	}
}
