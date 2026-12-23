package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"strings"

	"github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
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

func main() {
	var cfg Config
	var jwt actorjwt.Options
	listen := flag.String("listen", "127.0.0.1:0", "TCP address for the mesh gRPC server")
	flag.StringVar(&cfg.TenantID, "tenant-id", "homelab", "tenant served by this bridge")
	api := flag.String("ate-api-addr", os.Getenv("ATE_API_ADDR"), "ATE control gRPC target")
	ca := flag.String("ate-api-ca-file", os.Getenv("ATE_API_CA_FILE"), "ATE TLS CA bundle (default system roots)")
	serverName := flag.String("ate-api-server-name", os.Getenv("ATE_API_SERVER_NAME"), "ATE TLS server name (default target host)")
	token := flag.String("ate-api-token-file", os.Getenv("ATE_API_TOKEN_FILE"), "projected ATE ServiceAccount token")
	flag.StringVar(&cfg.RouterBaseURL, "router-base-url", os.Getenv("ATENET_ROUTER_URL"), "atenet router base URL")
	flag.StringVar(&jwt.Issuer, "jwt-issuer", os.Getenv("ACTOR_JWT_ISSUER"), "actor JWT issuer")
	flag.StringVar(&jwt.Audience, "jwt-audience", os.Getenv("ACTOR_JWT_AUDIENCE"), "actor JWT audience")
	flag.StringVar(&jwt.CAFile, "jwt-ca-file", os.Getenv("ACTOR_JWT_CA_FILE"), "actor JWT issuer CA bundle")
	zones := flag.String("zone-map", "{}", "JSON object mapping atespaces to zones")
	admins := flag.String("human-admin-zones", "human_operator", "comma-separated human-only policy zones")
	templates := flag.String("template-map", "{}", "JSON object mapping zones to ATE template references")
	flag.Parse()
	for _, zone := range strings.Split(*admins, ",") {
		cfg.HumanAdminZones = append(cfg.HumanAdminZones, strings.TrimSpace(zone))
	}
	if *api == "" {
		log.Fatal("--ate-api-addr is required")
	}
	if err := json.Unmarshal([]byte(*zones), &cfg.ZoneMap); err != nil {
		log.Fatalf("invalid --zone-map: %v", err)
	}
	if err := json.Unmarshal([]byte(*templates), &cfg.TemplateMap); err != nil {
		log.Fatalf("invalid --template-map: %v", err)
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
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	server := grpc.NewServer()
	meshv1.RegisterRuntimeServiceServer(server, b)
	meshv1.RegisterProvisionerServiceServer(server, b)
	go verifier.Run(context.Background())
	fmt.Printf("READY %s\n", listener.Addr())
	if err := server.Serve(listener); err != nil {
		log.Fatal(err)
	}
}
