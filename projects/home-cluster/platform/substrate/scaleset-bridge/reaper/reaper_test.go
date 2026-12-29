package main

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/substrate/egress-scan/gate/ateapi"
)

const (
	space    = "bazel-rbe"
	prefix   = "gh-bazel-"
	deleting = ateapi.ActorState_ACTOR_STATE_DELETING
	resuming = ateapi.ActorState_ACTOR_STATE_RESUMING
	running  = ateapi.ActorState_ACTOR_STATE_RUNNING
)

func actor(name string, state ateapi.ActorState) *ateapi.Actor {
	return &ateapi.Actor{
		Metadata: &ateapi.ResourceMetadata{Atespace: space, Name: name, Uid: "uid-" + name},
		Status:   &ateapi.ActorStatus{State: state},
	}
}

// Substrate reserves a worker on resume. A timed-out rollback leaves the
// actor in DELETING and holds the reservation until a delete completes.
type fakeSubstrate struct {
	ateapi.ControlClient
	mu        sync.Mutex
	actors    []*ateapi.Actor
	workerUID string
	fail      map[string]codes.Code
	calls     []string
	pageError bool
}

func (s *fakeSubstrate) ListActors(_ context.Context, req *ateapi.ListActorsRequest, _ ...grpc.CallOption) (*ateapi.ListActorsResponse, error) {
	if req.Atespace != space {
		return nil, status.Error(codes.InvalidArgument, "wrong atespace")
	}
	if len(s.actors) > 1 {
		if req.Options.GetPageToken() == "" {
			return &ateapi.ListActorsResponse{Actors: s.actors[:1], NextPageToken: "next"}, nil
		}
		if s.pageError {
			return nil, status.Error(codes.Unavailable, "second page unavailable")
		}
		return &ateapi.ListActorsResponse{Actors: s.actors[1:]}, nil
	}
	return &ateapi.ListActorsResponse{Actors: s.actors}, nil
}

func (s *fakeSubstrate) DeleteActor(ctx context.Context, req *ateapi.DeleteActorRequest, _ ...grpc.CallOption) (*ateapi.Actor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	name := req.Actor.Name
	s.calls = append(s.calls, name)
	for i, a := range s.actors {
		m := a.Metadata
		if name != m.Name || req.Actor.Atespace != m.Atespace {
			continue
		}
		if req.Options.GetUid() == "" || req.Options.GetUid() != m.Uid {
			return nil, status.Error(codes.FailedPrecondition, "wrong UID")
		}
		if a.Status.State == resuming {
			// The snapshot is still unpacking. The first delete commits
			// DELETING, then blocks until the caller gives up.
			a.Status.State = deleting
			<-ctx.Done()
			return nil, status.FromContextError(ctx.Err()).Err()
		}
		if code := s.fail[name]; code != codes.OK {
			return nil, status.Error(code, "delete incomplete")
		}
		if m.Uid == s.workerUID {
			s.workerUID = ""
		}
		s.actors = append(s.actors[:i], s.actors[i+1:]...)
		return a, nil
	}
	return nil, status.Error(codes.NotFound, "already deleted")
}

// Model the external controller's start and its bounded rollback on timeout
// or shutdown. Only the actor and worker reservation survive the controller.
func (s *fakeSubstrate) start(ctx context.Context) error {
	a := actor("gh-bazel-start", resuming)
	s.actors = []*ateapi.Actor{a}
	s.workerUID = a.Metadata.Uid
	<-ctx.Done()
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	_, err := s.DeleteActor(rollback, &ateapi.DeleteActorRequest{
		Actor:   &ateapi.ObjectRef{Atespace: space, Name: a.Metadata.Name},
		Options: &ateapi.DeleteOptions{Uid: a.Metadata.Uid},
	})
	return err
}

func (s *fakeSubstrate) checkRollback(t *testing.T, err error) {
	t.Helper()
	if status.Code(err) != codes.DeadlineExceeded || s.workerUID == "" || len(s.actors) != 1 || s.actors[0].Status.State != deleting {
		t.Fatalf("rollback = %v, worker = %q, actors = %v", err, s.workerUID, s.actors)
	}
}

func (s *fakeSubstrate) checkReleased(t *testing.T) {
	t.Helper()
	if s.workerUID != "" || len(s.actors) != 0 || len(s.calls) != 2 {
		t.Fatalf("worker = %q, actors = %v, deletes = %v", s.workerUID, s.actors, s.calls)
	}
}

func checkMetrics(t *testing.T, reg *prometheus.Registry, count, age float64) {
	t.Helper()
	got, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{"ate_ci_runner_deleting_actors": count, "ate_ci_runner_oldest_deletion_age_seconds": age}
	if len(got) != len(want) {
		t.Fatalf("got metrics %v, want %v", got, want)
	}
	for _, family := range got {
		m := family.Metric[0]
		if value, ok := want[family.GetName()]; !ok || m.Gauge.GetValue() != value ||
			len(m.Label) != 1 || m.Label[0].GetName() != "atespace" || m.Label[0].GetValue() != space {
			t.Errorf("got %v, want %v for %s", family, want, space)
		}
	}
}

func TestReapAfterRollbackTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reg := prometheus.NewRegistry()
		r := newReaper(space, prefix, reg)
		api := &fakeSubstrate{}
		start, cancel := context.WithTimeout(t.Context(), 180*time.Second)
		defer cancel()
		api.checkRollback(t, api.start(start))
		if err := r.Reap(t.Context(), api, time.Now()); err != nil {
			t.Fatal(err)
		}
		api.checkReleased(t)
		checkMetrics(t, reg, 1, 0)
		if err := r.Reap(t.Context(), api, time.Now()); err != nil {
			t.Fatal(err)
		}
		checkMetrics(t, reg, 0, 0)
	})
}

func TestFirstReapAfterRestartDuringStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := &fakeSubstrate{}
		old := newReaper(space, prefix, prometheus.NewRegistry())
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		done := make(chan error, 1)
		go func() { done <- api.start(ctx) }()
		synctest.Wait()
		if err := old.Reap(ctx, api, time.Now()); err != nil || len(api.calls) != 0 || api.workerUID == "" {
			t.Fatalf("interfered with start: %v, deletes %v", err, api.calls)
		}
		stop()
		api.checkRollback(t, <-done)

		fresh := newReaper(space, prefix, prometheus.NewRegistry())
		if err := fresh.Reap(t.Context(), api, time.Now()); err != nil {
			t.Fatal(err)
		}
		api.checkReleased(t)
	})
}

func TestReapRetriesAbortedAndTracksAgeByUID(t *testing.T) {
	now := time.Now().UTC()
	reg := prometheus.NewRegistry()
	r := newReaper(space, prefix, reg)
	busy := actor("gh-bazel-busy", deleting)
	busy.Metadata.UpdateTime = timestamppb.New(now.Add(-9 * time.Minute))
	api := &fakeSubstrate{
		actors: []*ateapi.Actor{actor("gh-bazel-ready", deleting), busy},
		fail:   map[string]codes.Code{busy.Metadata.Name: codes.Aborted},
	}
	if err := r.Reap(t.Context(), api, now); err != nil {
		t.Fatal(err)
	}
	if len(api.calls) != 2 || len(api.actors) != 1 || api.actors[0] != busy {
		t.Fatalf("wanted only the busy actor to remain: %v, %v", api.actors, api.calls)
	}
	checkMetrics(t, reg, 2, 540)
	busy.Metadata.UpdateTime = timestamppb.New(now)
	delete(api.fail, busy.Metadata.Name)
	if err := r.Reap(t.Context(), api, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	checkMetrics(t, reg, 1, 660)
	if len(api.actors) != 0 || len(api.calls) != 3 {
		t.Fatalf("wanted retry after Aborted, got %v, %v", api.actors, api.calls)
	}

	replacement := actor(busy.Metadata.Name, deleting)
	replacement.Metadata.Uid = "replacement"
	replacement.Metadata.CreateTime = timestamppb.New(now.Add(-24 * time.Hour))
	api.actors = []*ateapi.Actor{replacement}
	if err := r.Reap(t.Context(), api, now.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	checkMetrics(t, reg, 1, 0)
}

func TestReapRequiresCompleteListAndOnlyDeletesOwnPendingActors(t *testing.T) {
	foreign := actor("gh-bazel-foreign", deleting)
	foreign.Metadata.Atespace = "elsewhere"
	api := &fakeSubstrate{
		actors: []*ateapi.Actor{
			actor("gh-bazel-first", deleting), actor("dev-bazel-session", deleting),
			actor("bazel-tag-refresh-maint", deleting), foreign, actor("gh-bazel-live", running),
			actor("gh-bazel-next", deleting),
		},
		pageError: true,
	}
	r := newReaper(space, prefix, prometheus.NewRegistry())
	if err := r.Reap(t.Context(), api, time.Now()); err == nil || len(api.calls) != 0 {
		t.Fatalf("incomplete list: err %v, deletes %v", err, api.calls)
	}
	api.pageError = false
	if err := r.Reap(t.Context(), api, time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(api.calls) != 2 || len(api.actors) != 4 || api.actors[0].Metadata.Name != "dev-bazel-session" || api.actors[3].Metadata.Name != "gh-bazel-live" {
		t.Fatalf("wrong actors after reap: %v, deletes %v", api.actors, api.calls)
	}
}

func TestReapRequiresPrefixAndUID(t *testing.T) {
	a := actor("gh-bazel-pending", deleting)
	api := &fakeSubstrate{actors: []*ateapi.Actor{a}}
	r := newReaper(space, "", prometheus.NewRegistry())
	if err := r.Reap(t.Context(), api, time.Now()); err == nil || len(api.calls) != 0 {
		t.Fatalf("empty prefix: err %v, deletes %v", err, api.calls)
	}

	reg := prometheus.NewRegistry()
	r = newReaper(space, prefix, reg)
	a.Metadata.Uid = ""
	now := time.Now()
	if err := r.Reap(t.Context(), api, now); err != nil || len(api.calls) != 0 {
		t.Fatalf("missing UID: err %v, deletes %v", err, api.calls)
	}
	// Keep reporting a deletion that the reaper cannot safely retry.
	if err := r.Reap(t.Context(), api, now.Add(11*time.Minute)); err != nil || len(api.calls) != 0 {
		t.Fatalf("missing UID on retry: err %v, deletes %v", err, api.calls)
	}
	checkMetrics(t, reg, 1, 660)
}
