package census_test

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/census"
)

type fakeControlServer struct {
	ateapi.UnimplementedControlServer
	mu      sync.Mutex
	pages   map[string]map[string]*ateapi.ListActorsResponse
	failErr error
}

func (f *fakeControlServer) ListActors(ctx context.Context, req *ateapi.ListActorsRequest) (*ateapi.ListActorsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failErr != nil {
		return nil, f.failErr
	}
	md, _ := metadata.FromIncomingContext(ctx)
	if vals := md.Get(census.ATEPreviewHeader); len(vals) == 0 || vals[0] != "true" {
		return nil, status.Error(codes.PermissionDenied, "missing ate-preview-allowed header")
	}
	byToken := f.pages[req.GetAtespace()]
	if byToken == nil {
		return &ateapi.ListActorsResponse{}, nil
	}
	resp := byToken[req.GetOptions().GetPageToken()]
	if resp == nil {
		return &ateapi.ListActorsResponse{}, nil
	}
	return resp, nil
}

func startFakeATE(t *testing.T, srv *fakeControlServer) ateapi.ControlClient {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	grpcSrv := grpc.NewServer()
	ateapi.RegisterControlServer(grpcSrv, srv)
	go func() { _ = grpcSrv.Serve(lis) }()
	t.Cleanup(grpcSrv.Stop)

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial fake ate: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return ateapi.NewControlClient(conn)
}

func makeActor(name string, state ateapi.ActorState, role ateapi.ForkRole) *ateapi.Actor {
	return &ateapi.Actor{
		Metadata: &ateapi.ResourceMetadata{Name: name},
		Status: &ateapi.ActorStatus{
			State: state,
			Fork:  &ateapi.ActorFork{Role: role},
		},
	}
}

func gatherMetrics(t *testing.T, c prometheus.Collector) map[string]float64 {
	t.Helper()
	reg := prometheus.NewRegistry()
	if err := reg.Register(c); err != nil {
		t.Fatalf("register collector: %v", err)
	}
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	out := make(map[string]float64)
	for _, fam := range families {
		for _, m := range fam.GetMetric() {
			key := fam.GetName()
			for _, lp := range m.GetLabel() {
				key += "|" + lp.GetName() + "=" + lp.GetValue()
			}
			out[key] = gaugeValue(m)
		}
	}
	return out
}

func gaugeValue(m *dto.Metric) float64 {
	if m.GetGauge() == nil {
		return -1
	}
	return m.GetGauge().GetValue()
}

func TestCensusPaginationSeedExclusionAndFailClosedStaleness(t *testing.T) {
	srv := &fakeControlServer{
		pages: map[string]map[string]*ateapi.ListActorsResponse{
			"factory-r-homelab": {
				"": {
					Actors: []*ateapi.Actor{
						// Seed must be excluded even when RUNNING.
						makeActor("seed-0", ateapi.ActorState_ACTOR_STATE_RUNNING, ateapi.ForkRole_FORK_ROLE_SEED),
						// Active fork child -> counted (1).
						makeActor("turn-1", ateapi.ActorState_ACTOR_STATE_RUNNING, ateapi.ForkRole_FORK_ROLE_FORK),
						// Suspended -> not counted.
						makeActor("turn-2", ateapi.ActorState_ACTOR_STATE_SUSPENDED, ateapi.ForkRole_FORK_ROLE_FORK),
					},
					NextPageToken: "page-2",
				},
				"page-2": {
					Actors: []*ateapi.Actor{
						// Resuming Systrap/non-seed actor -> counted (2).
						makeActor("turn-3", ateapi.ActorState_ACTOR_STATE_RESUMING, ateapi.ForkRole_FORK_ROLE_UNSPECIFIED),
						// Crashed -> not counted.
						makeActor("turn-4", ateapi.ActorState_ACTOR_STATE_CRASHED, ateapi.ForkRole_FORK_ROLE_FORK),
						// Deleting -> not counted.
						makeActor("turn-5", ateapi.ActorState_ACTOR_STATE_DELETING, ateapi.ForkRole_FORK_ROLE_FORK),
					},
				},
			},
			"factory-r-homelab-planner": {
				"": {
					Actors: []*ateapi.Actor{},
				},
			},
		},
	}

	client := startFakeATE(t, srv)
	now := time.Date(2026, 12, 13, 21, 0, 0, 0, time.UTC)
	exp := census.NewExporter(
		client,
		[]census.Target{
			{Atespace: "factory-r-homelab", PoolNamespace: "factory-r-homelab", Pool: "coder-v2", Spare: 1},
			{Atespace: "factory-r-homelab-planner", PoolNamespace: "factory-r-homelab-planner", Pool: "planner-v2", Spare: 0},
		},
		census.WithClock(func() time.Time { return now }),
		census.WithMaxAge(45*time.Second),
	)

	// Before first poll, no metrics are emitted (fail closed).
	if got := gatherMetrics(t, exp); len(got) != 0 {
		t.Fatalf("expected 0 metrics before first poll, got %v", got)
	}

	if err := exp.PollOnce(context.Background()); err != nil {
		t.Fatalf("PollOnce: %v", err)
	}
	got := gatherMetrics(t, exp)
	want := map[string]float64{
		"factory_worker_pool_demand|pool=coder-v2|pool_namespace=factory-r-homelab|source=actors":           2,
		"factory_worker_pool_spare|pool=coder-v2|pool_namespace=factory-r-homelab":                          1,
		"factory_worker_pool_demand|pool=planner-v2|pool_namespace=factory-r-homelab-planner|source=actors": 0,
		"factory_worker_pool_spare|pool=planner-v2|pool_namespace=factory-r-homelab-planner":                0,
	}
	if len(got) != len(want) {
		t.Fatalf("metric count mismatch: got=%v want=%v", got, want)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("metric %s = %v, want %v", k, got[k], w)
		}
	}

	// Simulate ListActors failure within staleness window: last known demand still holds.
	srv.mu.Lock()
	srv.failErr = status.Error(codes.Unavailable, "ate-api-server restarting")
	srv.mu.Unlock()
	now = now.Add(30 * time.Second)
	if err := exp.PollOnce(context.Background()); err == nil {
		t.Fatal("expected PollOnce error when ListActors fails")
	}
	if got := gatherMetrics(t, exp); len(got) != len(want) {
		t.Fatalf("expected cached metrics within staleness window, got %v", got)
	}

	// Advance past maxAge (45s): stale gauges must disappear (fail closed so HPA never undercounts).
	now = now.Add(20 * time.Second)
	if err := exp.PollOnce(context.Background()); err == nil {
		t.Fatal("expected PollOnce error while ListActors remains unavailable")
	}
	if got := gatherMetrics(t, exp); len(got) != 0 {
		t.Fatalf("expected 0 metrics after exceeding staleness window, got %v", got)
	}
}

func TestCensusIsActiveDemandIncludesSuspendingAndReverting(t *testing.T) {
	for _, st := range []ateapi.ActorState{
		ateapi.ActorState_ACTOR_STATE_RUNNING,
		ateapi.ActorState_ACTOR_STATE_RESUMING,
		ateapi.ActorState_ACTOR_STATE_SUSPENDING,
		ateapi.ActorState_ACTOR_STATE_REVERTING,
	} {
		if !census.IsActiveDemand(makeActor("a", st, ateapi.ForkRole_FORK_ROLE_FORK)) {
			t.Errorf("IsActiveDemand(%v) = false, want true", st)
		}
	}
	if census.IsActiveDemand(makeActor("a", ateapi.ActorState_ACTOR_STATE_SUSPENDED, ateapi.ForkRole_FORK_ROLE_FORK)) {
		t.Errorf("IsActiveDemand(SUSPENDED) = true, want false")
	}
}

func TestSharedPoolNeedsFreshSamplesFromBothAtespaces(t *testing.T) {
	now := time.Now()
	actor := makeActor("turn", ateapi.ActorState_ACTOR_STATE_RUNNING, ateapi.ForkRole_FORK_ROLE_UNSPECIFIED)
	srv := &fakeControlServer{pages: map[string]map[string]*ateapi.ListActorsResponse{
		"feature": {"": {Actors: []*ateapi.Actor{actor}}},
		"factory": {"": {Actors: []*ateapi.Actor{actor}}},
	}}
	e := census.NewExporter(startFakeATE(t, srv), []census.Target{
		{Atespace: "feature", PoolNamespace: "ns", Pool: "shared", Spare: 1},
		{Atespace: "factory", PoolNamespace: "ns", Pool: "shared", Spare: 1},
	}, census.WithClock(func() time.Time { return now }))
	if err := e.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := gatherMetrics(t, e)
	if len(got) != 2 || got["factory_worker_pool_demand|pool=shared|pool_namespace=ns|source=actors"] != 2 || got["factory_worker_pool_spare|pool=shared|pool_namespace=ns"] != 1 {
		t.Fatalf("shared pool: %v", got)
	}
	now = now.Add(census.DefaultMaxAge + time.Second)
	srv.mu.Lock()
	srv.pages["feature"] = map[string]*ateapi.ListActorsResponse{"": {NextPageToken: "again"}, "again": {NextPageToken: "again"}}
	srv.mu.Unlock()
	if err := e.PollOnce(context.Background()); err == nil {
		t.Fatal("expected failed feature poll")
	}
	if got := gatherMetrics(t, e); len(got) != 0 {
		t.Fatalf("partial pool: %v", got)
	}
}
