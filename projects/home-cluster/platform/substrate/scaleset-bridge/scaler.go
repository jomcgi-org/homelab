package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/actions/scaleset"
	"github.com/actions/scaleset/listener"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// JITGenerator is the subset of scaleset.Client needed to mint ephemeral JIT configs.
type JITGenerator interface {
	GenerateJitRunnerConfig(ctx context.Context, jitRunnerSetting *scaleset.RunnerScaleSetJitRunnerSetting, scaleSetID int) (*scaleset.RunnerScaleSetJitRunnerConfig, error)
}

// Each 6 CPU / 10Gi WorkerPool/bazel-rbe pod fits two concurrent 4Gi actors.
const runnersPerWorker = 2

// Scaler implements listener.Scaler by restoring single-use warm Bazel actors on Substrate.
type Scaler struct {
	mu            sync.Mutex
	runners       map[string]runnerStatus
	desiredTarget int
	scaleSetID    int
	minRunners    int
	maxRunners    int
	actorPrefix   string
	spawnTimeout  time.Duration
	jit           JITGenerator
	sessionClient listener.Client
	substrate     SubstrateAPI
	metrics       *Metrics
	logger        *slog.Logger
}

type runnerStatus int

const (
	runnerIdle runnerStatus = iota
	runnerBusy
)

// NewScaler constructs a Scaler bound to a single GitHub runner scale set.
func NewScaler(
	scaleSetID int,
	cfg Config,
	jit JITGenerator,
	sessionClient listener.Client,
	substrate SubstrateAPI,
	metrics *Metrics,
	logger *slog.Logger,
) *Scaler {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	if metrics == nil {
		metrics = NewMetrics()
	}
	return &Scaler{
		runners:       make(map[string]runnerStatus),
		scaleSetID:    scaleSetID,
		minRunners:    cfg.MinRunners,
		maxRunners:    cfg.MaxRunners,
		actorPrefix:   cfg.ActorPrefix,
		spawnTimeout:  cfg.SpawnTimeout,
		jit:           jit,
		sessionClient: sessionClient,
		substrate:     substrate,
		metrics:       metrics,
		logger:        logger,
	}
}

// Scale processes one message batch from the GitHub Actions scale set listener.
func (s *Scaler) Scale(ctx context.Context, msg *scaleset.RunnerScaleSetMessage) error {
	if msg == nil {
		return nil
	}

	if len(msg.JobAvailableMessages) > 0 {
		requestIDs := make([]int64, 0, len(msg.JobAvailableMessages))
		for _, job := range msg.JobAvailableMessages {
			requestIDs = append(requestIDs, job.RunnerRequestID)
		}
		if _, err := s.sessionClient.AcquireJobs(ctx, requestIDs); err != nil {
			return fmt.Errorf("acquire jobs: %w", err)
		}
		s.logger.Info("acquired jobs", slog.Int("count", len(requestIDs)))
	}

	for _, started := range msg.JobStartedMessages {
		s.handleJobStarted(started)
	}

	for _, completed := range msg.JobCompletedMessages {
		s.handleJobCompleted(ctx, completed)
	}

	if msg.Statistics == nil {
		return nil
	}

	return s.reconcileDesiredCount(ctx, msg.Statistics.TotalAssignedJobs)
}

func (s *Scaler) handleJobStarted(job *scaleset.JobStarted) {
	if job == nil {
		return
	}
	s.mu.Lock()
	if _, ok := s.runners[job.RunnerName]; ok {
		s.runners[job.RunnerName] = runnerBusy
	}
	s.mu.Unlock()
	s.logger.Info(
		"job started",
		slog.Int64("runner_request_id", job.RunnerRequestID),
		slog.String("job_id", job.JobID),
		slog.String("runner", job.RunnerName),
	)
}

func (s *Scaler) handleJobCompleted(ctx context.Context, job *scaleset.JobCompleted) {
	if job == nil {
		return
	}
	s.mu.Lock()
	_, tracked := s.runners[job.RunnerName]
	delete(s.runners, job.RunnerName)
	active := len(s.runners)
	desired := s.desiredTarget
	s.mu.Unlock()
	s.updateDemandMetrics(active, desired)
	s.metrics.jobsCompleted.WithLabelValues(job.Result).Inc()

	s.logger.Info(
		"job completed",
		slog.Int64("runner_request_id", job.RunnerRequestID),
		slog.String("job_id", job.JobID),
		slog.String("runner", job.RunnerName),
		slog.String("result", job.Result),
		slog.Bool("tracked", tracked),
	)

	if job.RunnerName != "" && (tracked || strings.HasPrefix(job.RunnerName, s.actorPrefix)) {
		delCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		if err := s.substrate.DeleteRunner(delCtx, job.RunnerName); err != nil {
			s.logger.Warn("delete completed runner actor failed", slog.String("runner", job.RunnerName), slog.String("error", err.Error()))
		}
	}
}

func (s *Scaler) reconcileDesiredCount(ctx context.Context, assignedJobs int) error {
	desired := min(s.maxRunners, s.minRunners+assignedJobs)
	s.mu.Lock()
	current := len(s.runners)
	s.desiredTarget = desired
	s.mu.Unlock()
	s.updateDemandMetrics(current, desired)

	if desired <= current {
		return nil
	}

	scaleUp := desired - current
	s.logger.Info(
		"scaling up Bazel runners",
		slog.Int("current", current),
		slog.Int("desired", desired),
		slog.Int("scale_up", scaleUp),
	)

	for range scaleUp {
		if err := s.startRunner(ctx); err != nil {
			if isResourceExhausted(err) {
				s.logger.Warn(
					"worker pool at capacity; keeping active runners and waiting for free slot",
					slog.Int("active_runners", s.activeCount()),
					slog.Int("desired", desired),
					slog.String("error", err.Error()),
				)
				return nil
			}
			return err
		}
	}
	return nil
}

func workersForRunners(runners int) int {
	if runners <= 0 {
		return 0
	}
	return (runners + runnersPerWorker - 1) / runnersPerWorker
}

func (s *Scaler) updateDemandMetrics(active, desired int) {
	s.metrics.runnersActive.Set(float64(active))
	actorWorkers := workersForRunners(active)
	desiredWorkers := workersForRunners(desired)
	pendingWorkers := max(0, desiredWorkers-actorWorkers)
	s.metrics.SetPoolDemand(actorWorkers, pendingWorkers)
}

func (s *Scaler) activeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.runners)
}

func isResourceExhausted(err error) bool {
	type grpcStatus interface {
		GRPCStatus() *status.Status
	}
	var gs grpcStatus
	if errors.As(err, &gs) {
		return gs.GRPCStatus().Code() == codes.ResourceExhausted
	}
	return false
}

func (s *Scaler) startRunner(ctx context.Context) error {
	spawnCtx := ctx
	var cancel context.CancelFunc
	if s.spawnTimeout > 0 {
		spawnCtx, cancel = context.WithTimeout(ctx, s.spawnTimeout)
		defer cancel()
	}

	tpl, err := s.substrate.ActiveSeedTemplate(spawnCtx)
	if err != nil {
		s.metrics.forksTotal.WithLabelValues("no_seed").Inc()
		return fmt.Errorf("find warm seed: %w", err)
	}

	name := s.actorPrefix + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	jitCfg, err := s.jit.GenerateJitRunnerConfig(
		spawnCtx,
		&scaleset.RunnerScaleSetJitRunnerSetting{
			Name: name,
		},
		s.scaleSetID,
	)
	if err != nil {
		s.metrics.forksTotal.WithLabelValues("jit_error").Inc()
		return fmt.Errorf("generate JIT runner config for %s: %w", name, err)
	}

	dur, err := s.substrate.SpawnRunner(spawnCtx, name, tpl, jitCfg.EncodedJITConfig)
	if err != nil {
		s.metrics.forksTotal.WithLabelValues("fork_error").Inc()
		return fmt.Errorf("spawn forked runner %s from %s: %w", name, tpl, err)
	}

	s.mu.Lock()
	s.runners[name] = runnerIdle
	active := len(s.runners)
	desired := s.desiredTarget
	s.mu.Unlock()

	s.updateDemandMetrics(active, desired)
	s.metrics.forksTotal.WithLabelValues("ok").Inc()
	s.metrics.forkDuration.Observe(dur.Seconds())

	s.logger.Info(
		"forked Bazel runner started",
		slog.String("runner", name),
		slog.String("template", tpl),
		slog.Duration("fork_duration", dur),
		slog.Int("active_runners", active),
	)
	return nil
}

// Reap deletes exited/crashed fork children and prunes vanished runners from local state.
func (s *Scaler) Reap(ctx context.Context) {
	activeOnCluster, exited, err := s.substrate.ListActiveRunners(ctx)
	if err != nil {
		s.logger.Warn("reap list actors failed", slog.String("error", err.Error()))
		return
	}

	for _, name := range exited {
		if err := s.substrate.DeleteRunner(ctx, name); err != nil {
			s.logger.Warn("reap delete exited actor failed", slog.String("runner", name), slog.String("error", err.Error()))
		} else {
			s.logger.Info("reaped exited runner actor", slog.String("runner", name))
			s.metrics.reapedTotal.Inc()
		}
	}

	s.mu.Lock()
	for name := range s.runners {
		if !activeOnCluster[name] {
			delete(s.runners, name)
		}
	}
	active := len(s.runners)
	desired := s.desiredTarget
	s.mu.Unlock()
	s.updateDemandMetrics(active, desired)
}

// Shutdown deletes any remaining tracked child actors on bridge termination.
func (s *Scaler) Shutdown(ctx context.Context) {
	s.mu.Lock()
	names := make([]string, 0, len(s.runners))
	for name := range s.runners {
		names = append(names, name)
	}
	clear(s.runners)
	s.desiredTarget = 0
	s.mu.Unlock()
	s.updateDemandMetrics(0, 0)

	for _, name := range names {
		if err := s.substrate.DeleteRunner(ctx, name); err != nil {
			s.logger.Warn("shutdown delete actor failed", slog.String("runner", name), slog.String("error", err.Error()))
		}
	}
}

var _ listener.Scaler = (*Scaler)(nil)
