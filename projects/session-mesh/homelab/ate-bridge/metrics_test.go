package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const suspended, running = ateapi.ActorState_ACTOR_STATE_SUSPENDED, ateapi.ActorState_ACTOR_STATE_RUNNING

var noWorker = status.Error(codes.ResourceExhausted, "no free worker")

// demandSetup maps atespace dev to a pool, with a clock that the test moves.
func demandSetup(t *testing.T, state ateapi.ActorState, change func(*Config)) (*bridge, *fakeControl, *atomic.Int64) {
	t.Helper()
	base, f := setup(t, state)
	cfg := base.cfg
	cfg.PoolMap = map[string]poolRef{"dev": {Namespace: "apps", Pool: "web"}}
	if change != nil {
		change(&cfg)
	}
	b, err := newBridge(cfg, base.control, base.verifier)
	if err != nil {
		t.Fatal(err)
	}
	var clock atomic.Int64
	b.now = func() time.Time { return time.Unix(1999990000, clock.Load()) }
	b.resumeBackoff, b.resumeBackoffLimit = time.Millisecond, 2*time.Millisecond
	return b, f, &clock
}

func (f *fakeControl) refuse(fn func(n int, a *ateapi.Actor) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resumeErr = fn
}

func (f *fakeControl) resumeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.resumes
}

func wantDemand(t *testing.T, b *bridge, want string) {
	t.Helper()
	wantPoolDemand(t, b, poolRef{Namespace: "apps", Pool: "web"}, want)
}

func wantPoolDemand(t *testing.T, b *bridge, pool poolRef, want string) {
	t.Helper()
	w := httptest.NewRecorder()
	b.demand.handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	line := fmt.Sprintf(`factory_worker_pool_demand{pool=%q,pool_namespace=%q,source="pending"} %s`, pool.Pool, pool.Namespace, want)
	if w.Code != http.StatusOK || !strings.Contains("\n"+w.Body.String(), "\n"+line+"\n") {
		t.Fatalf("missing %q in %d:\n%s", line, w.Code, w.Body)
	}
}

func wake(ctx context.Context, b *bridge) error {
	_, err := b.Wake(ctx, &meshv1.WakeRequest{TenantId: "homelab", ActorUid: "u1", ActivationId: "v7"})
	return err
}

func TestIdlePoolsExportZero(t *testing.T) {
	b, _, _ := demandSetup(t, suspended, func(cfg *Config) {
		cfg.ZoneMap = map[string]string{"dev": "coder", "two": "coder", "three": "coder", "unmapped": "coder"}
		// Two atespaces can share a pool, which must stay one series.
		cfg.PoolMap["two"] = cfg.PoolMap["dev"]
		cfg.PoolMap["three"] = poolRef{Namespace: "other", Pool: "batch"}
	})
	wantDemand(t, b, "0")
	w := httptest.NewRecorder()
	b.demand.handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if n := strings.Count(w.Body.String(), "\nfactory_worker_pool_demand{"); n != 2 {
		t.Fatalf("got %d series, want one for each pool:\n%s", n, w.Body)
	}
	b.demand.hold(actor{space: "dev", uid: "a"}, time.Minute)
	b.demand.hold(actor{space: "two", uid: "b"}, time.Minute)
	b.demand.hold(actor{space: "unmapped", uid: "c"}, time.Minute)
	wantDemand(t, b, "2")
}

func TestColdWakeWaitsForAWorkerAndHandsOver(t *testing.T) {
	b, f, clock := demandSetup(t, suspended, nil)
	f.refuse(func(n int, a *ateapi.Actor) error {
		// The demand must exist before ATE looks for a worker.
		wantDemand(t, b, "1")
		switch n {
		case 1:
			return noWorker
		case 2:
			// A later attempt must use the current version.
			a.Metadata.Version++
			return status.Error(codes.Unavailable, "worker starts")
		}
		return nil
	})
	if err := wake(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	if n := f.resumeCount(); n != 3 {
		t.Fatalf("got %d resumes", n)
	}
	wantDemand(t, b, "1")
	clock.Store(int64(defaultWakeHandoffGrace - 1))
	wantDemand(t, b, "1")
	clock.Store(int64(defaultWakeHandoffGrace))
	wantDemand(t, b, "0")
}

func TestRetryReturnsAnActorThatAnotherWakeResumed(t *testing.T) {
	for _, code := range []codes.Code{codes.ResourceExhausted, codes.FailedPrecondition, codes.Aborted} {
		t.Run(code.String(), func(t *testing.T) {
			b, f, clock := demandSetup(t, suspended, nil)
			f.refuse(func(_ int, a *ateapi.Actor) error {
				a.Metadata.Version++
				a.Status.State = running
				return status.Error(code, "lost the race")
			})
			if err := wake(t.Context(), b); err != nil {
				t.Fatal(err)
			}
			if n := f.resumeCount(); n != 1 {
				t.Fatalf("got %d resumes", n)
			}
			wantDemand(t, b, "1")
			clock.Store(int64(defaultWakeHandoffGrace))
			wantDemand(t, b, "0")
		})
	}
}

func TestActiveActorRaisesNoDemand(t *testing.T) {
	calls := map[string]func(*bridge) error{
		"Wake": func(b *bridge) error { return wake(t.Context(), b) },
		"EnsureActor": func(b *bridge) error {
			_, err := b.EnsureActor(t.Context(), &meshv1.EnsureActorRequest{TenantId: "homelab", ActorId: "u1"})
			return err
		},
		"EnsureActor by name": func(b *bridge) error {
			_, err := b.EnsureActor(t.Context(), &meshv1.EnsureActorRequest{TenantId: "homelab", ActorId: "coder/worker"})
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			b, f, clock := demandSetup(t, running, nil)
			repeat := func() {
				t.Helper()
				for range 3 {
					if err := call(b); err != nil {
						t.Fatal(err)
					}
				}
			}
			repeat()
			wantDemand(t, b, "0")
			// A warm call must not extend the grace of an earlier resume.
			b.demand.hold(actor{space: "dev", uid: "u1"}, defaultWakeHandoffGrace)
			clock.Store(int64(defaultWakeHandoffGrace - 1))
			repeat()
			wantDemand(t, b, "1")
			clock.Store(int64(defaultWakeHandoffGrace))
			wantDemand(t, b, "0")
			if n := f.resumeCount(); n != 0 {
				t.Fatalf("got %d resumes", n)
			}
		})
	}
}

func suspend(ctx context.Context, b *bridge, activation string) error {
	_, err := b.Suspend(ctx, &meshv1.SuspendRequest{TenantId: "homelab", ActorUid: "u1", ActivationId: activation})
	return err
}

func (f *fakeControl) state() ateapi.ActorState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.actors["worker"].Status.State
}

func TestSuspendStopsAWakeThatWaitsForAWorker(t *testing.T) {
	for name, id := range map[string]string{"Wake": "", "EnsureActor": "u1", "EnsureActor by name": "coder/worker"} {
		t.Run(name, func(t *testing.T) {
			b, f, _ := demandSetup(t, suspended, nil)
			// Only Suspend can end the wait between two tries.
			b.resumeBackoff, b.resumeBackoffLimit = time.Hour, time.Hour
			refused := make(chan struct{}, 1)
			f.refuse(func(int, *ateapi.Actor) error {
				refused <- struct{}{}
				return noWorker
			})
			done := make(chan error, 1)
			go func() {
				if id == "" {
					done <- wake(t.Context(), b)
					return
				}
				_, err := b.EnsureActor(t.Context(), &meshv1.EnsureActorRequest{TenantId: "homelab", ActorId: id})
				done <- err
			}()
			<-refused
			wantDemand(t, b, "1")
			requireCode(t, suspend(t.Context(), b, "v7"), codes.OK)
			wantDemand(t, b, "0")
			requireCode(t, <-done, codes.Aborted)
			wantDemand(t, b, "0")
			if n := f.resumeCount(); n != 1 || f.state() != suspended {
				t.Fatalf("got %d resumes, state %s", n, f.state())
			}
			if len(b.activeWakes) != 0 {
				t.Fatal("a stopped wake stayed registered")
			}
			// The fence stops earlier wakes only.
			f.refuse(nil)
			if err := wake(t.Context(), b); err != nil {
				t.Fatal(err)
			}
			wantDemand(t, b, "1")
		})
	}
}

type commitOnCancelControl struct {
	ateapi.ControlClient
	inResume chan struct{}
}

func (c commitOnCancelControl) ResumeActor(ctx context.Context, req *ateapi.ResumeActorRequest, opts ...grpc.CallOption) (*ateapi.ResumeActorResponse, error) {
	close(c.inResume)
	<-ctx.Done()
	// Simulate ATE committing the in-flight ResumeActor just as Suspend cancels it.
	return c.ControlClient.ResumeActor(context.Background(), req, opts...)
}

// ATE can commit a wake's ResumeActor just as Suspend cancels it. Because the
// cancelled wake itself returned the replacement activation from v7, Suspend
// stops that replacement activation too.
func TestSuspendAlsoStopsAnActorThatTheWakeResumed(t *testing.T) {
	b, f, _ := demandSetup(t, suspended, nil)
	inResume := make(chan struct{})
	b.control = commitOnCancelControl{ControlClient: b.control, inResume: inResume}
	done := make(chan error, 1)
	go func() { done <- wake(t.Context(), b) }()
	<-inResume
	requireCode(t, suspend(t.Context(), b, "v7"), codes.OK)
	requireCode(t, <-done, codes.Aborted)
	wantDemand(t, b, "0")
	if f.state() != suspended || f.suspends != 1 {
		t.Fatalf("state %s after %d suspends", f.state(), f.suspends)
	}
}

// A cancelled wake that did not produce the new activation must not let a stale
// Suspend stop an unrelated replacement activation.
func TestSuspendRefusesUnrelatedActivationChangeDuringWake(t *testing.T) {
	b, f, _ := demandSetup(t, suspended, nil)
	b.resumeBackoff = time.Hour
	refused := make(chan struct{}, 1)
	f.refuse(func(int, *ateapi.Actor) error {
		refused <- struct{}{}
		return noWorker
	})
	done := make(chan error, 1)
	go func() { done <- wake(t.Context(), b) }()
	<-refused
	gets := 0
	f.mu.Lock()
	f.onGet = func(a *ateapi.Actor) {
		if gets++; gets == 2 {
			a.Metadata.Version++
			a.Status.State = running
		}
	}
	f.mu.Unlock()
	requireCode(t, suspend(t.Context(), b, "v7"), codes.NotFound)
	requireCode(t, <-done, codes.Aborted)
	wantDemand(t, b, "0")
	if f.state() != running || f.suspends != 0 {
		t.Fatalf("state %s after %d suspends", f.state(), f.suspends)
	}
}

// Without a wake to stop, a newer activation is not part of the request.
func TestSuspendRefusesAnActivationThatChanged(t *testing.T) {
	b, f, _ := demandSetup(t, running, nil)
	gets := 0
	f.onGet = func(a *ateapi.Actor) {
		if gets++; gets == 2 {
			a.Metadata.Version++
		}
	}
	requireCode(t, suspend(t.Context(), b, "v7"), codes.NotFound)
	if f.suspends != 0 {
		t.Fatal("suspended a newer activation")
	}
}

func TestAStaleWakeNeitherResumesNorHoldsDemand(t *testing.T) {
	b, f, _ := demandSetup(t, suspended, nil)
	// A Suspend between the lookup and the resume.
	gen := b.suspendCount()
	a, err := b.lookup(t.Context(), "u1")
	requireCode(t, err, codes.OK)
	requireCode(t, suspend(t.Context(), b, "v7"), codes.OK)
	_, err = b.resume(t.Context(), a, gen)
	requireCode(t, err, codes.Aborted)
	requireCode(t, b.holdDemand(a, gen, time.Minute), codes.Aborted)
	wantDemand(t, b, "0")
	if n := f.resumeCount(); n != 0 {
		t.Fatalf("got %d resumes", n)
	}
	// A Suspend with an old activation must not stop a wake.
	gen = b.suspendCount()
	requireCode(t, suspend(t.Context(), b, "v6"), codes.NotFound)
	_, err = b.resume(t.Context(), a, gen)
	requireCode(t, err, codes.OK)
}

func TestDemandHasAHardLimit(t *testing.T) {
	b, _, clock := demandSetup(t, suspended, nil)
	for i := range maxDemandEntries + 5 {
		b.demand.hold(actor{space: "dev", uid: strconv.Itoa(i)}, time.Minute)
	}
	full := strconv.Itoa(maxDemandEntries)
	wantDemand(t, b, full)
	// A known actor can still renew its demand.
	b.demand.hold(actor{space: "dev", uid: "0"}, time.Hour)
	wantDemand(t, b, full)
	// Expired entries make room without a scrape.
	clock.Store(int64(time.Minute))
	b.demand.hold(actor{space: "dev", uid: "late"}, time.Minute)
	if n := len(b.demand.deadlines); n != 2 {
		t.Fatalf("got %d entries", n)
	}
	wantDemand(t, b, "2")
}

func TestPermanentResumeErrorClearsDemand(t *testing.T) {
	for _, code := range []codes.Code{
		codes.NotFound, codes.InvalidArgument, codes.PermissionDenied, codes.FailedPrecondition, codes.Internal,
	} {
		t.Run(code.String(), func(t *testing.T) {
			b, f, _ := demandSetup(t, suspended, nil)
			f.refuse(func(n int, _ *ateapi.Actor) error {
				if n == 1 {
					return noWorker
				}
				return status.Error(code, "refused")
			})
			requireCode(t, wake(t.Context(), b), code)
			if n := f.resumeCount(); n != 2 {
				t.Fatalf("got %d resumes", n)
			}
			wantDemand(t, b, "0")
		})
	}
}

func TestActorDeletedDuringTheWaitClearsDemand(t *testing.T) {
	b, f, _ := demandSetup(t, suspended, nil)
	f.refuse(func(int, *ateapi.Actor) error {
		delete(f.actors, "worker")
		return noWorker
	})
	requireCode(t, wake(t.Context(), b), codes.NotFound)
	wantDemand(t, b, "0")
}

func TestResumeTimeoutKeepsDemand(t *testing.T) {
	b, f, clock := demandSetup(t, suspended, func(cfg *Config) { cfg.ResumeRetryTimeout = 50 * time.Millisecond })
	f.refuse(func(int, *ateapi.Actor) error { return noWorker })
	requireCode(t, wake(t.Context(), b), codes.ResourceExhausted)
	if n := f.resumeCount(); n < 2 {
		t.Fatalf("got %d resumes", n)
	}
	clock.Store(int64(defaultWakeDemandTTL - 1))
	wantDemand(t, b, "1")
	clock.Store(int64(defaultWakeDemandTTL))
	wantDemand(t, b, "0")
}

func TestFlightTimeoutKeepsDemand(t *testing.T) {
	b, f, _ := demandSetup(t, suspended, nil)
	b.flightTimeout = 50 * time.Millisecond
	f.mu.Lock()
	f.resumeGate = make(chan struct{})
	f.mu.Unlock()
	requireCode(t, wake(t.Context(), b), codes.DeadlineExceeded)
	wantDemand(t, b, "1")
}

// The caller of a cold wake has a shorter deadline than the resume. Its next
// call must join the wait in progress.
func TestCancelledCallerLeavesTheColdWakeRunning(t *testing.T) {
	b, f, _ := demandSetup(t, suspended, nil)
	var free atomic.Bool
	f.refuse(func(int, *ateapi.Actor) error {
		if free.Load() {
			return nil
		}
		return noWorker
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	requireCode(t, wake(ctx, b), codes.DeadlineExceeded)
	wantDemand(t, b, "1")
	joined := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() { done <- wake(&waiter{Context: t.Context(), joined: joined}, b) }()
	<-joined
	free.Store(true)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestSuspendClearsDemand(t *testing.T) {
	b, _, _ := demandSetup(t, suspended, nil)
	if err := wake(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	wantDemand(t, b, "1")
	stop := func(activation string) {
		t.Helper()
		_, err := b.Suspend(t.Context(), &meshv1.SuspendRequest{TenantId: "homelab", ActorUid: "u1", ActivationId: activation})
		requireCode(t, err, codes.OK)
		wantDemand(t, b, "0")
	}
	stop("v8")
	b.demand.hold(actor{space: "dev", uid: "u1"}, time.Minute)
	wantDemand(t, b, "1")
	stop("v9")
}

func TestDemandCountsActorsAndNotWakes(t *testing.T) {
	b, f, _ := demandSetup(t, suspended, nil)
	f.mu.Lock()
	f.actors["second"] = &ateapi.Actor{
		Metadata: &ateapi.ResourceMetadata{Atespace: "dev", Name: "second", Uid: "u2", Version: 3},
		Status:   &ateapi.ActorStatus{State: suspended},
	}
	gate := make(chan struct{})
	f.resumeGate = gate
	f.mu.Unlock()
	const callers = 5
	joined := make(chan struct{}, 2*callers)
	done := make(chan error, 2*callers)
	for _, req := range []*meshv1.WakeRequest{
		{TenantId: "homelab", ActorUid: "u1", ActivationId: "v7"},
		{TenantId: "homelab", ActorUid: "u2", ActivationId: "v3"},
	} {
		for range callers {
			go func() {
				_, err := b.Wake(&waiter{Context: t.Context(), joined: joined}, req)
				done <- err
			}()
		}
	}
	for range 2 * callers {
		<-joined
	}
	for deadline := time.Now().Add(10 * time.Second); f.resumeCount() < 2; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the two actors did not reach ATE")
		}
	}
	wantDemand(t, b, "2")
	close(gate)
	for range 2 * callers {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if n := f.resumeCount(); n != 2 {
		t.Fatalf("got %d resumes", n)
	}
	wantDemand(t, b, "2")
}

func TestResumeRetriesWithoutAPool(t *testing.T) {
	b, f, _ := demandSetup(t, suspended, func(cfg *Config) { cfg.PoolMap = nil })
	f.refuse(func(n int, _ *ateapi.Actor) error {
		if n == 1 {
			return noWorker
		}
		return nil
	})
	if err := wake(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	if len(b.demand.deadlines) != 0 {
		t.Fatal("an atespace without a pool raised demand")
	}
}

func TestPoolMapValidation(t *testing.T) {
	base, _ := setup(t, suspended)
	for raw, ok := range map[string]bool{
		`{}`: true,
		`{"dev":{"namespace":"apps","pool":"web"}}`:             true,
		`{"unknown":{"namespace":"apps","pool":"web"}}`:         false,
		`{"dev":{"pool":"web"}}`:                                false,
		`{"dev":{"namespace":"apps"}}`:                          false,
		`{"dev":{"namespace":"apps/x","pool":"web"}}`:           false,
		`{"dev":{"namespace":"apps","pool":".."}}`:              false,
		`{"dev":{"namespace":"apps","pool":"web 2"}}`:           false,
		`{"dev":{"namespace":"apps","pool":"web","spare":"1"}}`: false,
		`{"dev":"web"}`: false,
		`{} {}`:         false,
		``:              false,
	} {
		pools, err := parsePoolMap(raw)
		if err == nil {
			cfg := base.cfg
			cfg.PoolMap = pools
			_, err = newBridge(cfg, base.control, base.verifier)
		}
		if (err == nil) != ok {
			t.Errorf("pool map %q: %v", raw, err)
		}
	}
}

func TestResumeDurations(t *testing.T) {
	b, _, _ := demandSetup(t, suspended, nil)
	if b.cfg.WakeDemandTTL != 120*time.Second || b.cfg.WakeHandoffGrace != 45*time.Second ||
		b.cfg.ResumeRetryTimeout != 90*time.Second || b.flightTimeout != 100*time.Second {
		t.Fatalf("defaults: %+v, flight %s", b.cfg, b.flightTimeout)
	}
	b, _, _ = demandSetup(t, suspended, func(cfg *Config) { cfg.ResumeRetryTimeout = time.Second })
	if b.flightTimeout != 30*time.Second {
		t.Fatalf("flight timeout %s", b.flightTimeout)
	}
	cfg := b.cfg
	cfg.WakeDemandTTL = -time.Second
	if _, err := newBridge(cfg, b.control, b.verifier); err == nil {
		t.Fatal("accepted a negative duration")
	}
}

func TestServeMetricsListener(t *testing.T) {
	for name, enabled := range map[string]bool{"enabled": true, "disabled": false} {
		t.Run(name, func(t *testing.T) {
			b, _, _ := demandSetup(t, suspended, nil)
			free, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			addr := free.Addr().String()
			free.Close()
			rpc, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			listen := ""
			if enabled {
				listen = addr
			}
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			done := make(chan error, 1)
			go func() { done <- serve(ctx, grpc.NewServer(), rpc, listen, b.demand.handler()) }()
			get := func(path string) (string, error) {
				resp, err := http.Get("http://" + addr + path)
				if err != nil {
					return "", err
				}
				defer resp.Body.Close()
				body, err := io.ReadAll(resp.Body)
				if err == nil && resp.StatusCode != http.StatusOK {
					err = errors.New(resp.Status)
				}
				return string(body), err
			}
			if enabled {
				var body string
				for range 100 {
					if body, err = get("/healthz"); err == nil {
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				if err != nil || strings.TrimSpace(body) != "ok" {
					t.Fatalf("healthz = %q, %v", body, err)
				}
				if body, err = get("/metrics"); err != nil || !strings.Contains(body, `source="pending"} 0`) {
					t.Fatalf("metrics = %q, %v", body, err)
				}
			}
			stop()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if _, err := get("/healthz"); err == nil {
				t.Fatal("the metrics listener answers without serve")
			}
			if _, err := net.Dial("tcp", rpc.Addr().String()); err == nil {
				t.Fatal("the gRPC listener outlived serve")
			}
		})
	}
}

func TestServeReportsAMetricsListenError(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	rpc, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := serve(t.Context(), grpc.NewServer(), rpc, taken.Addr().String(), nil); err == nil {
		t.Fatal("ignored a metrics address in use")
	}
}

// A wake and a suspend of a factory actor move the demand of its own Systrap
// pool. They leave the egress policy that its runner gave it, although the zone
// of coders has a policy for live apps (RFC 2 section 4.4).
func TestFactoryWakeRaisesItsPoolAndNeverTouchesEgress(t *testing.T) {
	coder := poolRef{Namespace: "substrate-coder-v2-systrap", Pool: "coder-v2-systrap"}
	reviewer := poolRef{Namespace: "substrate-reviewer-v2-systrap", Pool: "reviewer-v2-systrap"}
	orchestrator := poolRef{Namespace: "substrate-orchestrator-v2", Pool: "orchestrator-v2"}
	liveApps := poolRef{Namespace: "live-apps", Pool: "live-apps"}
	policies, err := parseEgressPolicyMap(testPolicyMap)
	if err != nil {
		t.Fatal(err)
	}
	pools := map[string]poolRef{
		"factory-r-homelab":                      coder,
		"factory-r-homelab-review":               reviewer,
		"factory-r-homelab-orchestrator":         orchestrator,
		"factory-r-homelab-factory-orchestrator": orchestrator,
		"live-apps":                              liveApps,
	}
	for space, pool := range pools {
		if space == "live-apps" {
			continue
		}
		for _, hasPolicy := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s policy=%t", space, hasPolicy), func(t *testing.T) {
				b, f, _ := demandSetup(t, suspended, func(cfg *Config) {
					cfg.ZoneMap = map[string]string{
						"factory-r-homelab": "coder", "factory-r-homelab-review": "reviewer",
						"factory-r-homelab-orchestrator":         "orchestrator",
						"factory-r-homelab-factory-orchestrator": "factory_orchestrator",
						"live-apps":                              "coder",
					}
					cfg.TemplateMap = map[string]*ateapi.ObjectRef{"coder": {Atespace: "live-apps", Name: "live-app"}}
					cfg.EgressPolicyMap, cfg.PoolMap = policies, pools
				})
				var runner *ateapi.EgressPolicy
				f.mu.Lock()
				f.actors["worker"].Metadata.Atespace = space
				// A write fails the wake. Without this, a create would pass.
				f.policyErr = status.Error(codes.PermissionDenied, "the bridge wrote an egress policy")
				if hasPolicy {
					runner = &ateapi.EgressPolicy{
						Metadata: &ateapi.ResourceMetadata{Atespace: space, Name: egressPolicyName, Uid: "runner", Version: 3},
						Rules:    policies["coder"].Rules[:1],
					}
					f.policies = map[string]*ateapi.EgressPolicy{"worker": proto.CloneOf(runner)}
				}
				f.mu.Unlock()
				only := func(want string) {
					t.Helper()
					for _, other := range pools {
						if other == pool {
							wantPoolDemand(t, b, other, want)
						} else {
							wantPoolDemand(t, b, other, "0")
						}
					}
				}
				only("0")
				f.refuse(func(n int, _ *ateapi.Actor) error {
					only("1") // The pool can scale from zero while ATE has no worker.
					if n == 1 {
						return noWorker
					}
					return nil
				})
				if err := wake(t.Context(), b); err != nil {
					t.Fatal(err)
				}
				only("1")
				requireCode(t, suspend(t.Context(), b, "v8"), codes.OK)
				only("0")

				f.mu.Lock()
				defer f.mu.Unlock()
				if f.resumes != 2 || f.suspends != 1 || f.actors["worker"].Status.State != suspended {
					t.Errorf("%d resumes, %d suspends, %s", f.resumes, f.suspends, f.actors["worker"].Status.State)
				}
				if got := f.policies["worker"]; !proto.Equal(got, runner) {
					t.Errorf("egress policy %v, want %v", got, runner)
				}
			})
		}
	}
}
