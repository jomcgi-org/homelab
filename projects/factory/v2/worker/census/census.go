// Package census polls Agent Substrate via ateapi.ListActors (zero Substrate
// Postgres access) every 15 seconds to export HPA actor demand and spare metrics.
package census

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc/metadata"

	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
)

const (
	// ATEPreviewHeader is required by Substrate's ateapi ControlService.
	ATEPreviewHeader = "ate-preview-allowed"
	// DemandSourceActors matches prometheus-adapter's factory_worker_pool_workers_wanted query.
	DemandSourceActors = "actors"

	// DefaultInterval is the HPA actor census poll cadence (15s).
	DefaultInterval = 15 * time.Second

	// DefaultMaxAge is the staleness window (3 intervals = 45s), matching factory-reaper.
	// Once exceeded without a clean poll, Collect omits the target's series so HPA fails closed
	// rather than undercounting active actors.
	DefaultMaxAge = 45 * time.Second

	listPageSize = 100
	maxPages     = 100
)

// Target configures one Substrate atespace mapped to a WorkerPool HPA series.
type Target struct {
	Atespace      string
	PoolNamespace string
	Pool          string
	Spare         int
}

type sample struct {
	active int
	taken  time.Time
	valid  bool
}

// Exporter polls ateapi.ControlClient.ListActors for configured targets and implements
// prometheus.Collector for factory_worker_pool_demand{source="actors"} and factory_worker_pool_spare.
type Exporter struct {
	client   ateapi.ControlClient
	targets  []Target
	interval time.Duration
	maxAge   time.Duration
	now      func() time.Time
	logger   *slog.Logger

	mu      sync.RWMutex
	samples map[int]sample

	demandDesc *prometheus.Desc
	spareDesc  *prometheus.Desc
}

// Option customizes an Exporter.
type Option func(*Exporter)

// WithInterval sets the polling cadence (defaults to 15s).
func WithInterval(d time.Duration) Option {
	return func(e *Exporter) {
		if d > 0 {
			e.interval = d
		}
	}
}

// WithMaxAge sets the fail-closed staleness window (defaults to 45s).
func WithMaxAge(d time.Duration) Option {
	return func(e *Exporter) {
		if d > 0 {
			e.maxAge = d
		}
	}
}

// WithClock overrides time.Now for deterministic tests.
func WithClock(fn func() time.Time) Option {
	return func(e *Exporter) {
		if fn != nil {
			e.now = fn
		}
	}
}

// WithLogger sets the structured logger.
func WithLogger(l *slog.Logger) Option {
	return func(e *Exporter) {
		if l != nil {
			e.logger = l
		}
	}
}

// NewExporter creates a new ListActors HPA census exporter.
func NewExporter(client ateapi.ControlClient, targets []Target, opts ...Option) *Exporter {
	copied := make([]Target, len(targets))
	copy(copied, targets)
	e := &Exporter{
		client:   client,
		targets:  copied,
		interval: DefaultInterval,
		maxAge:   DefaultMaxAge,
		now:      time.Now,
		logger:   slog.Default(),
		samples:  make(map[int]sample, len(copied)),
		demandDesc: prometheus.NewDesc(
			"factory_worker_pool_demand",
			"Active non-seed Agent Substrate actors per WorkerPool.",
			[]string{"pool_namespace", "pool", "source"},
			nil,
		),
		spareDesc: prometheus.NewDesc(
			"factory_worker_pool_spare",
			"Configured spare workers an autoscaler adds while a pool has demand.",
			[]string{"pool_namespace", "pool"},
			nil,
		),
	}
	for _, opt := range opts {
		opt(e)
	}
	return e
}

// IsActiveDemand reports whether actor should be counted toward live pool demand.
// Seed actors (FORK_ROLE_SEED) are excluded; RUNNING, RESUMING, SUSPENDING, and
// REVERTING actors still hold a worker slot and are counted.
func IsActiveDemand(actor *ateapi.Actor) bool {
	if actor == nil || actor.GetStatus() == nil {
		return false
	}
	if actor.GetStatus().GetFork().GetRole() == ateapi.ForkRole_FORK_ROLE_SEED {
		return false
	}
	switch actor.GetStatus().GetState() {
	case ateapi.ActorState_ACTOR_STATE_RUNNING,
		ateapi.ActorState_ACTOR_STATE_RESUMING,
		ateapi.ActorState_ACTOR_STATE_SUSPENDING,
		ateapi.ActorState_ACTOR_STATE_REVERTING:
		return true
	default:
		return false
	}
}

// PollOnce queries ateapi.ListActors (paginated) for every configured target and updates
// the Prometheus collector cache. Targets whose RPC fails retain their previous sample
// until maxAge expires, after which Collect omits them (failing closed).
func (e *Exporter) PollOnce(ctx context.Context) error {
	if e.client == nil {
		e.InvalidateAll()
		return errors.New("census: ateapi client is nil")
	}
	var firstErr error
	for i, target := range e.targets {
		count, err := e.countAtespace(ctx, target.Atespace)
		if err != nil {
			e.logger.Warn("ateapi.ListActors census poll failed",
				"atespace", target.Atespace,
				"pool", target.Pool,
				"err", err,
			)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		e.mu.Lock()
		e.samples[i] = sample{
			active: count,
			taken:  e.now(),
			valid:  true,
		}
		e.mu.Unlock()
	}
	return firstErr
}

func (e *Exporter) countAtespace(ctx context.Context, atespace string) (int, error) {
	outCtx := metadata.AppendToOutgoingContext(ctx, ATEPreviewHeader, "true")
	active := 0
	var pageToken string
	for page := 0; page < maxPages; page++ {
		resp, err := e.client.ListActors(outCtx, &ateapi.ListActorsRequest{
			Atespace: atespace,
			Options: &ateapi.ListOptions{
				PageSize:  listPageSize,
				PageToken: pageToken,
			},
		})
		if err != nil {
			return 0, fmt.Errorf("list actors %q page %d: %w", atespace, page, err)
		}
		for _, actor := range resp.GetActors() {
			if IsActiveDemand(actor) {
				active++
			}
		}
		next := resp.GetNextPageToken()
		if next == "" {
			return active, nil
		}
		if next == pageToken {
			return 0, fmt.Errorf("list actors %q returned repeated page token %q", atespace, next)
		}
		pageToken = next
	}
	return 0, fmt.Errorf("list actors %q exceeded %d pages", atespace, maxPages)
}

// InvalidateAll clears all cached census samples immediately so Collect emits nothing.
func (e *Exporter) InvalidateAll() {
	e.mu.Lock()
	defer e.mu.Unlock()
	clear(e.samples)
}

// Run polls immediately and then on every interval tick until ctx is cancelled.
func (e *Exporter) Run(ctx context.Context) {
	if len(e.targets) == 0 {
		<-ctx.Done()
		return
	}
	_ = e.PollOnce(ctx)
	ticker := time.NewTicker(e.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = e.PollOnce(ctx)
		}
	}
}

// Describe implements prometheus.Collector.
func (e *Exporter) Describe(ch chan<- *prometheus.Desc) {
	ch <- e.demandDesc
	ch <- e.spareDesc
}

// Collect implements prometheus.Collector.
// Any target without a valid sample within maxAge emits NO series (fail closed).
func (e *Exporter) Collect(ch chan<- prometheus.Metric) {
	now := e.now()
	e.mu.RLock()
	defer e.mu.RUnlock()

	// Several atespaces can share one pool. Publish its spare once and
	// suppress the whole series when any part of its demand is unknown.
	type poolKey struct{ namespace, name string }
	type total struct {
		active, spare int
		stale         bool
	}
	pools := make(map[poolKey]total)
	for i, target := range e.targets {
		key := poolKey{target.PoolNamespace, target.Pool}
		t := pools[key]
		s := e.samples[i]
		t.stale = t.stale || !s.valid || now.Sub(s.taken) > e.maxAge
		t.active += s.active
		t.spare = max(t.spare, target.Spare)
		pools[key] = t
	}
	for key, t := range pools {
		if t.stale {
			continue
		}
		ch <- prometheus.MustNewConstMetric(
			e.demandDesc,
			prometheus.GaugeValue,
			float64(t.active),
			key.namespace,
			key.name,
			DemandSourceActors,
		)
		ch <- prometheus.MustNewConstMetric(
			e.spareDesc,
			prometheus.GaugeValue,
			float64(t.spare),
			key.namespace,
			key.name,
		)
	}
}
