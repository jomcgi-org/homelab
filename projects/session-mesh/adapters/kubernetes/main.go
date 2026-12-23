package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"os"

	"github.com/jomcgi/homelab/projects/session-mesh/proto/mesh/v1"
	"google.golang.org/grpc"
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

func main() {
	listen := flag.String("listen", "127.0.0.1:0", "TCP address for the gRPC server")
	path := flag.String("fixture", "", "JSON fixture file (defaults to local example)")
	api := flag.String("kube-api-url", "", "Kubernetes API base URL")
	ns := flag.String("kube-namespace", "", "namespace served by this adapter")
	tokenEnv := flag.String("kube-token-env", "", "environment variable with the ServiceAccount bearer token")
	tenant := flag.String("tenant-id", "", "tenant served by this adapter")
	flag.Parse()
	var adapter adapterServer
	var err error
	if *api == "" && *ns == "" && *tokenEnv == "" && *tenant == "" {
		adapter, err = loadServer(*path)
	} else if *path != "" {
		log.Fatal("cannot combine a fixture with live API settings")
	} else {
		adapter, err = newKubeBackend(*api, *ns, *tenant, *tokenEnv)
	}
	if err != nil {
		log.Fatal(err)
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	rpc := grpc.NewServer()
	meshv1.RegisterRuntimeServiceServer(rpc, adapter)
	meshv1.RegisterProvisionerServiceServer(rpc, adapter)
	fmt.Printf("READY %s\n", listener.Addr())
	if err := rpc.Serve(listener); err != nil {
		log.Fatal(err)
	}
}
