package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/credentials"

	"github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"nhooyr.io/websocket"
)

// Only the deterministic seed range has a runtime fallback. A churn probe
// must see the MCP publication, even on a replica that missed its delta.
type fixture struct {
	meshv1.UnimplementedRuntimeServiceServer
	meshv1.UnimplementedMeterServiceServer
	upstream string
	faults   sync.Map
}

func binding() *meshv1.RuntimeBinding {
	return &meshv1.RuntimeBinding{ActorUid: "fixture", ActivationId: "one", RuntimeRef: "echo"}
}

func (f *fixture) VerifyCaller(_ context.Context, r *meshv1.VerifyCallerRequest) (*meshv1.VerifyCallerResponse, error) {
	if r.Credential != "fixture" {
		return nil, status.Error(codes.Unauthenticated, "unknown fixture")
	}
	return &meshv1.VerifyCallerResponse{Principal: &meshv1.Principal{
		TenantId: "bench", ActorId: "driver", Zone: "client", RuntimeBinding: binding(),
		ExpiresAt: timestamppb.New(time.Now().Add(48 * time.Hour)),
	}}, nil
}

func (f *fixture) LookupRoute(_ context.Context, r *meshv1.LookupRouteRequest) (*meshv1.LookupRouteResponse, error) {
	n, err := strconv.ParseUint(r.RouteId, 16, 32)
	if err != nil || n < 1 || n > 3000 || r.TenantId != "bench" {
		return nil, status.Error(codes.NotFound, "no route")
	}
	return &meshv1.LookupRouteResponse{TenantId: "bench", ActorUid: "fixture", Zone: "sandbox", Endpoint: "echo", RouteEpoch: uint64(time.Now().UnixMicro())}, nil
}

func (f *fixture) ResolveEndpoint(_ context.Context, r *meshv1.ResolveEndpointRequest) (*meshv1.ResolveEndpointResponse, error) {
	if r.TenantId != "bench" || r.ActorUid != "fixture" || r.Endpoint != "echo" {
		return nil, status.Error(codes.NotFound, "no endpoint")
	}
	return &meshv1.ResolveEndpointResponse{RuntimeBinding: binding(), UpstreamUri: f.upstream}, nil
}

// No money moves. Fail the first one-unit overage reservation and let
// the real broker journal and retry it. Normal reservations cost ten.
func (f *fixture) Reserve(_ context.Context, r *meshv1.ReserveRequest) (*meshv1.ReserveResponse, error) {
	if r.MinUnits == 1 && f.failOnce(r.RequestId) {
		return nil, status.Error(codes.Unavailable, "overage fault")
	}
	return &meshv1.ReserveResponse{ReservationId: r.RequestId, FencingEpoch: 1, GrantedUnits: r.MinUnits, ExpiresAt: timestamppb.New(time.Now().Add(time.Duration(r.TtlSeconds) * time.Second))}, nil
}

func (f *fixture) Settle(_ context.Context, r *meshv1.SettleRequest) (*meshv1.SettleResponse, error) {
	return &meshv1.SettleResponse{SettleSeq: r.SettleSeq, AuthorizedThroughUnits: r.AuthorizedThroughUnits, Final: r.Final, ExpiresAt: timestamppb.New(time.Now().Add(time.Hour))}, nil
}

const echoPath = "/bench.Echo/Watch"

func echo(_ any, s grpc.ServerStream) error {
	var request wrapperspb.StringValue
	if err := s.RecvMsg(&request); err != nil {
		return err
	}
	for {
		if err := s.SendMsg(&request); err != nil {
			return err
		}
		select {
		case <-s.Context().Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}

func (f *fixture) adapters() error {
	cred, err := credentials.NewServerTLSFromFile("/tls/tls.crt", "/tls/tls.key")
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", ":50051")
	if err != nil {
		return err
	}
	rpc := grpc.NewServer(grpc.Creds(cred))
	meshv1.RegisterRuntimeServiceServer(rpc, f)
	meshv1.RegisterMeterServiceServer(rpc, f)
	return rpc.Serve(l)
}

func (f *fixture) server() *http.Server {
	rpc := grpc.NewServer()
	if f.upstream == "http://127.0.0.1:8081" {
		meshv1.RegisterRuntimeServiceServer(rpc, f)
		meshv1.RegisterMeterServiceServer(rpc, f)
	}
	rpc.RegisterService(&grpc.ServiceDesc{ServiceName: "bench.Echo", HandlerType: (*any)(nil), Streams: []grpc.StreamDesc{{StreamName: "Watch", Handler: echo, ServerStreams: true}}}, f)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Mesh-Route-Id")
		if id == "" {
			id = strings.TrimPrefix(strings.Split(r.Host, ".")[0], "a-")
		}
		fmt.Fprint(w, id)
	})
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for {
			if _, err := fmt.Fprint(w, "data: alive\n\n"); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(time.Second):
			}
		}
	})
	mux.HandleFunc("GET /ws", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			kind, b, err := c.Read(r.Context())
			if err != nil || c.Write(r.Context(), kind, b) != nil {
				return
			}
		}
	})
	mux.Handle("POST /", rpc)
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	return &http.Server{
		Addr: ":8081", Handler: mux, Protocols: protocols, ReadHeaderTimeout: 5 * time.Second,
		// Longer than the idle limit of each client, so the client closes first.
		IdleTimeout: 2 * time.Minute,
	}
}

func (f *fixture) failOnce(key string) bool {
	if _, loaded := f.faults.LoadOrStore(key, true); loaded {
		return false
	}
	time.AfterFunc(time.Minute, func() { f.faults.Delete(key) })
	return true
}
