package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/substrate/egress-scan/gate/ateapi"
)

const rpcTimeout = 15 * time.Second

type actorID struct{ name, uid string }

type reaper struct {
	atespace, prefix string
	since            map[actorID]time.Time // First observation in DELETING.
	count, oldest    prometheus.Gauge
}

func newReaper(atespace, prefix string, reg prometheus.Registerer) *reaper {
	r := &reaper{atespace: atespace, prefix: prefix}
	r.count = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "ate_ci_runner_deleting_actors",
		Help: "Runner actors in DELETING at the last complete list.",
	})
	r.oldest = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "ate_ci_runner_oldest_deletion_age_seconds",
		Help: "Time the oldest pending runner deletion has taken, or zero when none are pending.",
	})
	prometheus.WrapRegistererWith(prometheus.Labels{"atespace": atespace}, reg).MustRegister(r.count, r.oldest)
	return r
}

// ListActiveRunners includes actors in DELETING, even when the scaleset
// controller has forgotten the failed start. Finish paging before any delete.
func (r *reaper) ListActiveRunners(ctx context.Context, api ateapi.ControlClient) ([]*ateapi.Actor, error) {
	if r.atespace == "" || r.prefix == "" {
		return nil, errors.New("atespace and runner prefix are required")
	}
	ctx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()
	var runners []*ateapi.Actor
	req := &ateapi.ListActorsRequest{Atespace: r.atespace, Options: &ateapi.ListOptions{PageSize: 100}}
	for page := 0; page < 100; page++ {
		resp, err := api.ListActors(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("list actors: %s", status.Code(err))
		}
		for _, a := range resp.GetActors() {
			m := a.GetMetadata()
			if m.GetAtespace() == r.atespace && strings.HasPrefix(m.GetName(), r.prefix) {
				runners = append(runners, a)
			}
		}
		req.Options.PageToken = resp.GetNextPageToken()
		if req.Options.PageToken == "" {
			return runners, nil
		}
	}
	return nil, errors.New("too many pages of actors")
}

// Reap uses only Substrate state to decide what to delete. The local map
// measures age only. A failed delete stays visible on the next pass.
func (r *reaper) Reap(ctx context.Context, api ateapi.ControlClient, now time.Time) error {
	runners, err := r.ListActiveRunners(ctx, api)
	if err != nil {
		return err
	}
	since := make(map[actorID]time.Time)
	oldest := now
	var pending []*ateapi.ResourceMetadata
	for _, a := range runners {
		if a.GetStatus().GetState() != ateapi.ActorState_ACTOR_STATE_DELETING {
			continue
		}
		m := a.GetMetadata()
		// On restart the last update gives a lower bound on time in
		// DELETING. Further updates must not reset an observed deletion.
		id := actorID{m.Name, m.Uid}
		start, ok := r.since[id]
		if !ok {
			start = now
			if ts := m.GetUpdateTime(); ts.IsValid() && ts.Seconds > 0 && ts.AsTime().Before(now) {
				start = ts.AsTime()
			}
		}
		since[id] = start
		if start.Before(oldest) {
			oldest = start
		}
		pending = append(pending, m)
	}
	r.since = since
	r.count.Set(float64(len(pending)))
	r.oldest.Set(now.Sub(oldest).Seconds())

	// A slow restore on one worker must not delay cleanup on the others.
	var deletes errgroup.Group
	deletes.SetLimit(8)
	for _, m := range pending {
		if m.Uid == "" {
			slog.Warn("cannot retry runner deletion without UID", "actor", m.Name)
			continue
		}
		deletes.Go(func() error {
			call, cancel := context.WithTimeout(ctx, rpcTimeout)
			defer cancel()
			_, err := api.DeleteActor(call, &ateapi.DeleteActorRequest{
				Actor:   &ateapi.ObjectRef{Atespace: r.atespace, Name: m.Name},
				Options: &ateapi.DeleteOptions{Uid: m.Uid},
			})
			switch code := status.Code(err); code {
			case codes.OK, codes.NotFound:
			case codes.Aborted:
				slog.Info("runner delete still in progress", "actor", m.Name, "code", code)
			default:
				slog.Warn("runner deletion failed", "actor", m.Name, "code", code)
			}
			return nil
		})
	}
	return deletes.Wait()
}
