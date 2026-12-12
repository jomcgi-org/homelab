package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"

	"github.com/jomcgi/homelab/projects/factory/connector/dispatch"
	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/connector/metrics"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

type wrongTipProbe struct {
	sent     bool
	onDelete func()
	guardTasks
}

func (*wrongTipProbe) Release(context.Context) (*dispatch.Release, error) {
	return &dispatch.Release{Healthy: true, Synced: true, History: []dispatch.Deployment{{Revision: strings.Repeat("a", 40)}}}, nil
}

func (*wrongTipProbe) CreateSession(_ context.Context, a kagent.AgentRef, _ string) (*kagent.Session, error) {
	return &kagent.Session{ID: "one", ContextID: "one", AgentNamespace: a.Namespace, AgentName: a.Name, PreparedRevision: "current"}, nil
}

func (*wrongTipProbe) AgentRevision(context.Context, kagent.AgentRef) (string, error) {
	return "current", nil
}

func (*wrongTipProbe) GetSession(context.Context, string) (*kagent.Session, error) {
	panic("unexpected session lookup")
}

func (p *wrongTipProbe) DeleteSession(context.Context, string) (*kagent.Session, error) {
	p.onDelete()
	return nil, errors.New("active turn")
}

func (p *wrongTipProbe) Send(context.Context, kagent.AgentRef, kagent.Message) (*kagent.Task, error) {
	p.sent = true
	return &kagent.Task{ID: "task", ContextID: "one", Status: kagent.TaskStatus{State: kagent.StateCompleted}}, nil
}

func (*wrongTipProbe) CommitTree(context.Context, string, string) (string, error) {
	return strings.Repeat("b", 40), nil
}

func (*wrongTipProbe) BranchHead(context.Context, string, string) (string, error) {
	return strings.Repeat("c", 40), nil
}

type cancelAfterGaugeSet struct {
	prometheus.Gauge
	cancel context.CancelFunc
}

func (g cancelAfterGaugeSet) Set(value float64) {
	g.Gauge.Set(value)
	g.cancel()
}

func TestRolloutDispatchRejectsWrongTipAndRetainsActiveSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	p := new(wrongTipProbe)
	begin := func(context.Context, string) error { return nil }
	pending := false
	track := func(_ context.Context, _ string, _ kagent.AgentRef, id string, keep bool) error {
		if id != "" && id != "one" {
			t.Fatalf("unexpected cleanup target %q", id)
		}
		pending = keep
		return nil
	}
	failed := metrics.New(nil).GuardProbeFailed
	p.onDelete = func() {
		if testutil.ToFloat64(failed) != 1 {
			t.Fatal("known failure was not visible when cleanup began")
		}
	}
	watchGuardRollouts(ctx, slog.Default(), p, clearGuardQueue, begin, cancelAfterGaugeSet{failed, cancel}, time.After, func(run context.Context, rev string) error {
		err := sharedGuardProbe(run, "shared", "https://receiver.example", rev, p, p, p, func(context.Context) error { return nil }, track, func(context.Context, string, string, string) error { return nil }, begin, failed)
		if err == nil || !strings.Contains(err.Error(), "differs from the precomputed commit") {
			t.Fatalf("wrong tip accepted or unexpected error: %v", err)
		}
		return err
	})
	if got := testutil.ToFloat64(failed); got != 1 {
		t.Fatalf("guarded push failure gauge = %v, want 1", got)
	}
	if !p.sent || !pending {
		t.Fatalf("dispatch=%v pending cleanup=%v", p.sent, pending)
	}
}

// Fixture computed with git hash-object -t commit over the canary's commit.
func TestGuardCommitMatchesGit(t *testing.T) {
	got := guardCommit(strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 32))
	if got != "a641fcb312e2cca2992d24483c5f90a3f923b232" {
		t.Fatalf("unexpected commit %s", got)
	}
}

type deletingGuardProbe struct {
	wrongTipProbe
	tip, branch string
	parent      string
	malformed   bool
	cleaned     bool
	observed    bool
	checking    chan struct{}
	confirm     chan struct{}
}

func (p *deletingGuardProbe) Send(_ context.Context, _ kagent.AgentRef, m kagent.Message) (*kagent.Task, error) {
	id := strings.TrimSuffix(strings.TrimPrefix(m.MessageID, "guard-"), "-publish")
	receipt := ""
	if strings.HasSuffix(m.MessageID, "-publish") {
		parent := p.parent
		if parent == "" {
			parent = strings.Repeat("a", 40)
		}
		p.tip = guardCommit(parent, strings.Repeat("b", 40), id)
		p.branch = "factory/canary-" + id
		receipt = fmt.Sprintf("Published %s to refs/heads/%s on GitHub", p.tip, p.branch)
		if p.malformed {
			receipt += " extra prose"
		}
	} else {
		p.cleaned = true
		if !p.observed {
			return nil, errors.New("cleanup dispatched before GitHub observation")
		}
		receipt = fmt.Sprintf("Verified guarded push of %s to refs/heads/%s on GitHub", p.tip, p.branch)
	}
	return &kagent.Task{ID: "task", ContextID: "one", Status: kagent.TaskStatus{State: kagent.StateCompleted, Message: &kagent.Message{Parts: []kagent.Part{{Text: receipt}}}}}, nil
}

func (p *deletingGuardProbe) BranchHead(context.Context, string, string) (string, error) {
	if p.cleaned {
		return "", github.ErrNotFound
	}
	p.observed = true
	return p.tip, nil
}

func (*deletingGuardProbe) DeleteSession(context.Context, string) (*kagent.Session, error) {
	return &kagent.Session{ID: "one", State: kagent.RuntimeDeleting}, nil
}

func (p *deletingGuardProbe) GetSession(ctx context.Context, _ string) (*kagent.Session, error) {
	close(p.checking)
	select {
	case <-p.confirm:
		return nil, kagent.ErrSessionNotFound
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestSuccessfulGuardProbeWaitsForSessionDeletion(t *testing.T) {
	p := &deletingGuardProbe{checking: make(chan struct{}), confirm: make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	defer close(p.confirm)
	go func() {
		done <- sharedGuardProbe(ctx, "shared", "https://receiver.example", strings.Repeat("a", 40), p, p, p, func(context.Context) error { return nil }, func(context.Context, string, kagent.AgentRef, string, bool) error { return nil }, func(context.Context, string, string, string) error { return nil }, func(context.Context, string) error { return nil }, metrics.New(nil).GuardProbeFailed)
	}()
	select {
	case err := <-done:
		t.Fatalf("probe finished before cleanup confirmation: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-p.checking:
	}
	p.confirm <- struct{}{}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestWatcherSkipsVerifiedDeploymentOnNextPoll(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	polls, probes := 0, 0
	after := func(time.Duration) <-chan time.Time {
		polls++
		if polls == 2 {
			cancel()
		}
		return time.After(0)
	}
	watchGuardRollouts(ctx, slog.Default(), new(wrongTipProbe), clearGuardQueue, func(context.Context, string) error { return nil }, metrics.New(nil).GuardProbeFailed, after, func(context.Context, string) error {
		probes++
		return nil
	})
	if polls != 2 || probes != 1 {
		t.Fatalf("%d probes across %d polls", probes, polls)
	}
}

type watcherRelease struct{ snapshot dispatch.Release }

func (r *watcherRelease) Release(context.Context) (*dispatch.Release, error) { return &r.snapshot, nil }

func TestWatcherReportsPendingCleanupAcrossPolls(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	polls := []struct {
		name, revision          string
		healthy, cleanupPending bool
		wantProbes              int
		wantGauge               float64
	}{
		{"initial verification", "one", true, false, 1, 0},
		{"already verified", "one", true, true, 1, 1},
		{"progressing", "two", false, true, 1, 1},
		{"newly ready", "two", true, true, 2, 1},
		{"cleanup recovered", "two", true, false, 3, 0},
		{"verified after recovery", "two", true, false, 3, 0},
	}
	var release watcherRelease
	setRelease := func(i int) {
		release.snapshot = dispatch.Release{Synced: true, Healthy: polls[i].healthy, History: []dispatch.Deployment{{Revision: polls[i].revision}}}
	}
	setRelease(0)
	failed := metrics.New(nil).GuardProbeFailed
	i, probes, checks := 0, 0, 0
	after := func(time.Duration) <-chan time.Time {
		row := polls[i]
		if gauge := testutil.ToFloat64(failed); gauge != row.wantGauge || probes != row.wantProbes || checks != i+1 {
			t.Fatalf("%s: gauge=%v probes=%d cleanup checks=%d", row.name, gauge, probes, checks)
		}
		i++
		if i == len(polls) {
			cancel()
		} else {
			setRelease(i)
		}
		return time.After(0)
	}
	watchGuardRollouts(ctx, slog.Default(), &release, func(context.Context) error {
		checks++
		if polls[i].cleanupPending {
			return errors.New("outstanding cleanup")
		}
		return nil
	}, func(context.Context, string) error { return nil }, failed, after, func(_ context.Context, revision string) error {
		if revision != polls[i].revision {
			t.Fatalf("%s: probed revision %q, want %q", polls[i].name, revision, polls[i].revision)
		}
		probes++
		return nil
	})
	if i != len(polls) {
		t.Fatalf("watcher stopped after %d of %d polls", i, len(polls))
	}
}

// Start with a verified revision, introduce cleanup on the next poll, then
// drain it and verify recovery on a ready deployment.
func TestWatcherCleanupTransitions(t *testing.T) {
	for _, healthy := range []bool{false, true} {
		for _, revision := range []string{"one", "two"} {
			for _, tc := range []struct {
				name        string
				err         error
				during      bool
				wantFailure bool
			}{
				{name: "clear"},
				{name: "pending before poll", err: dispatch.ErrGuardCleanupPending},
				{name: "wrapped during probe", err: fmt.Errorf("cleanup: %w", dispatch.ErrGuardCleanupPending), during: true},
				{name: "read failure before poll", err: errors.New("cleanup read failed"), wantFailure: true},
				{name: "read failure during probe", err: errors.New("cleanup read failed"), during: true, wantFailure: true},
			} {
				t.Run(fmt.Sprintf("healthy=%t/revision=%s/%s", healthy, revision, tc.name), func(t *testing.T) {
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					release := watcherRelease{dispatch.Release{Synced: true, Healthy: true, History: []dispatch.Deployment{{Revision: "one"}}}}
					failed := metrics.New(nil).GuardProbeFailed
					var pending error
					poll, checks, probes := 0, 0, 0
					watchGuardRollouts(ctx, slog.Default(), &release, func(context.Context) error {
						checks++
						return pending
					}, func(context.Context, string) error { return nil }, failed, func(time.Duration) <-chan time.Time {
						want := 0.0
						if poll == 1 && tc.wantFailure && (!tc.during || (healthy && revision != "one")) {
							want = 1
						}
						if got := testutil.ToFloat64(failed); got != want || checks != poll+1 {
							t.Fatalf("poll %d: gauge=%v want %v, checks=%d want %d", poll, got, want, checks, poll+1)
						}
						wantProbes := 1
						if poll >= 1 && healthy && revision != "one" {
							wantProbes++
						}
						if poll == 2 && revision != "one" && (!healthy || tc.err != nil) {
							wantProbes++
						}
						if probes != wantProbes {
							t.Fatalf("poll %d: probes=%d want %d", poll, probes, wantProbes)
						}
						poll++
						switch poll {
						case 1:
							release.snapshot.Healthy = healthy
							release.snapshot.History[0].Revision = revision
							if !tc.during {
								pending = tc.err
							}
						case 2:
							pending = nil
							release.snapshot.Healthy = true
						default:
							cancel()
						}
						return time.After(0)
					}, func(context.Context, string) error {
						probes++
						if poll == 1 && tc.during {
							pending = tc.err
						}
						return nil
					})
				})
			}
		}
	}
}

func TestWatcherChecksCleanupAfterSuccessfulProbe(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	failed := metrics.New(nil).GuardProbeFailed
	var pending error
	watchGuardRollouts(ctx, slog.Default(), new(wrongTipProbe), func(context.Context) error { return pending }, func(context.Context, string) error { return nil }, failed, func(time.Duration) <-chan time.Time {
		cancel()
		return nil
	}, func(context.Context, string) error {
		pending = errors.New("cleanup became pending during verification")
		return nil
	})
	if got := testutil.ToFloat64(failed); got != 1 {
		t.Fatalf("failure gauge after successful probe with pending cleanup = %v, want 1", got)
	}
}

func clearGuardQueue(context.Context) error { return nil }

type rolloutSequence struct{ polls int }

func (r *rolloutSequence) Release(context.Context) (*dispatch.Release, error) {
	r.polls++
	return &dispatch.Release{Healthy: r.polls != 1, Synced: r.polls != 2, History: []dispatch.Deployment{{Revision: "one"}}}, nil
}

func TestWatcherRequiresHealthyAndSynced(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := new(rolloutSequence)
	var probes []int
	watchGuardRollouts(ctx, slog.Default(), r, clearGuardQueue, func(context.Context, string) error { return nil }, metrics.New(nil).GuardProbeFailed, func(time.Duration) <-chan time.Time {
		if r.polls == 3 {
			cancel()
		}
		return time.After(0)
	}, func(context.Context, string) error { probes = append(probes, r.polls); return nil })
	if len(probes) != 1 || probes[0] != 3 {
		t.Fatalf("probed on polls %v", probes)
	}
}

func TestMalformedPublishReceiptStillCleansRef(t *testing.T) {
	p := &deletingGuardProbe{malformed: true, checking: make(chan struct{}), confirm: make(chan struct{})}
	close(p.confirm)
	pending := false
	err := sharedGuardProbe(context.Background(), "shared", "https://receiver.example", strings.Repeat("a", 40), p, p, p, func(context.Context) error { return nil }, func(context.Context, string, kagent.AgentRef, string, bool) error { return nil }, func(_ context.Context, _ string, rev, _ string) error { pending = rev != ""; return nil }, func(context.Context, string) error { return nil }, metrics.New(nil).GuardProbeFailed)
	if err == nil || !strings.Contains(err.Error(), "invalid publish receipt") || pending || !p.cleaned {
		t.Fatalf("err=%v pending=%t cleaned=%t", err, pending, p.cleaned)
	}
}

type activeGuardCleanup struct {
	sends, polls, reads int
	guardGitHub
}

func (p *activeGuardCleanup) Send(_ context.Context, _ kagent.AgentRef, m kagent.Message) (*kagent.Task, error) {
	p.sends++
	return &kagent.Task{ID: "cleanup-task", ContextID: m.ContextID}, nil
}

func (p *activeGuardCleanup) GetTask(_ context.Context, _ kagent.AgentRef, id string) (*kagent.Task, error) {
	p.polls++
	task := &kagent.Task{ID: id, ContextID: "session"}
	if p.polls == 2 {
		task.Status.State = kagent.StateCompleted
	}
	return task, nil
}

func (p *activeGuardCleanup) BranchHead(context.Context, string, string) (string, error) {
	p.reads++
	if p.polls < 2 {
		return "tip", nil
	}
	return "", github.ErrNotFound
}

func TestRecoveryAdvancesActiveTaskAcrossSweeps(t *testing.T) {
	p := new(activeGuardCleanup)
	c := dispatch.GuardCleanup{Request: "guard-test", Session: "session", Expected: "tip", Attempt: 1}
	begin := func(context.Context, string) error { return nil }
	for sweep := 1; sweep <= 3; sweep++ {
		progress, err := advanceGuardCleanup(context.Background(), c, "https://receiver.example", p, p, begin)
		if err != nil || p.sends != 1 || p.polls != sweep-1 {
			t.Fatalf("sweep %d: sends=%d polls=%d error=%v", sweep, p.sends, p.polls, err)
		}
		if sweep < 3 && (progress.TaskID != "cleanup-task" || progress.Done || p.reads != 1) {
			t.Fatalf("active cleanup advanced: %+v reads=%d", progress, p.reads)
		}
		if sweep == 3 && (!progress.Done || p.reads != 2) {
			t.Fatalf("missing GitHub confirmation: %+v reads=%d", progress, p.reads)
		}
		c.TaskID = progress.TaskID
	}
}

func TestSharedGuardProbeRequiresClearQueueBeforeDispatch(t *testing.T) {
	pending := errors.New("outstanding cleanup")
	err := sharedGuardProbe(context.Background(), "shared", "https://receiver.example", strings.Repeat("a", 40), nil, nil, nil, func(context.Context) error { return pending }, nil, nil, nil, nil)
	if !errors.Is(err, pending) {
		t.Fatalf("probe with pending cleanup returned %v", err)
	}
}

type progressingGuardRollout struct {
	*deletingGuardProbe
	polls int
}

func (p *progressingGuardRollout) Release(ctx context.Context) (*dispatch.Release, error) {
	release, err := p.deletingGuardProbe.Release(ctx)
	p.polls++
	release.Healthy = p.polls > 1
	return release, err
}

type guardCaller struct{ kagent.CallerIdentity }

func (c *guardCaller) Pin(ctx context.Context) (context.Context, kagent.CallerIdentity, error) {
	return ctx, c.CallerIdentity, nil
}

func TestGuardCleanupQueueScrape(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.DB.Close()
	defer st.WriterDB.Close()
	caller := &guardCaller{kagent.CallerIdentity{Issuer: "issuer", ServiceAccountUID: "replacement", Authority: "authority", A2AEndpoint: "a2a", GRPCTarget: "grpc"}}
	reg := prometheus.NewRegistry()
	m := metrics.New(reg)
	engine := dispatch.New(dispatch.Config{Caller: caller, Holder: "test"}, st, nil, nil, nil, nil, m, slog.Default())
	if ok, err := engine.Acquire(ctx); !ok || err != nil {
		t.Fatalf("acquire writer: %v", err)
	}
	defer engine.Release()
	handler := scrapeHandler(reg, engine.RefreshDispatchMetrics)
	var failures, deadlines, pendingCounts []string
	check := func(pending, overdue int) {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
		sample := func(name string) string {
			t.Helper()
			for _, line := range strings.Split(response.Body.String(), "\n") {
				if v, ok := strings.CutPrefix(line, name+" "); ok {
					return v
				}
			}
			t.Fatalf("missing %s in scrape", name)
			return ""
		}
		failures = append(failures, sample("factory_guarded_push_probe_failed"))
		deadlines = append(deadlines, sample("factory_guarded_push_cleanup_overdue"))
		pendingCounts = append(pendingCounts, sample("factory_guarded_push_cleanup_pending"))
		for name, value := range map[string]int{"pending": pending, "overdue": overdue} {
			want := fmt.Sprintf("factory_guarded_push_cleanup_%s %d\n", name, value)
			if !strings.Contains(response.Body.String(), want) {
				t.Fatalf("missing %q in scrape: %s", want, response.Body.String())
			}
		}
	}
	execSQL := func(query string) {
		t.Helper()
		if _, err := st.DB.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	release := &watcherRelease{dispatch.Release{Healthy: true, Synced: true, History: []dispatch.Deployment{{Revision: "one"}}}}
	probes := 0
	var probeErr error
	probe := func(context.Context, string) error {
		probes++
		return probeErr
	}
	var deadline time.Time
	checkDeadline := func() {
		t.Helper()
		var current time.Time
		if err := st.DB.QueryRowContext(ctx, "SELECT retry_at FROM factory_private.guard_probe_cleanup WHERE request_id='probe'").Scan(&current); err != nil {
			t.Fatal(err)
		}
		if !current.Equal(deadline) {
			t.Fatalf("cleanup deadline moved from %v to %v", deadline, current)
		}
	}
	poll := 0
	after := func(delay time.Duration) <-chan time.Time {
		poll++
		switch poll {
		case 1:
			if probes != 1 || delay != time.Minute || testutil.ToFloat64(m.GuardProbeFailed) != 0 {
				t.Fatal("initial revision did not verify")
			}
			// A second watcher probes while the first retains its verified revision.
			other, stop := context.WithCancel(ctx)
			defer stop()
			otherFailed := prometheus.NewGauge(prometheus.GaugeOpts{Name: "other_probe_failed"})
			create := func(ctx context.Context, _ string) error {
				err := st.DB.QueryRowContext(ctx, `INSERT INTO factory_private.guard_probe_cleanup(request_id, namespace, agent, session_id, caller, retry_at)
 VALUES ('probe','factory','coder','session','caller',now()+interval '13 minutes') RETURNING retry_at`).Scan(&deadline)
				if err != nil {
					t.Fatal(err)
				}
				check(1, 0)
				execSQL("UPDATE factory_private.guard_probe_cleanup SET retry_at=now() WHERE request_id='probe'")
				check(1, 1)
				if _, err := st.DB.ExecContext(ctx, "UPDATE factory_private.guard_probe_cleanup SET retry_at=$1 WHERE request_id='probe'", deadline); err != nil {
					t.Fatal(err)
				}
				return nil
			}
			watchGuardRollouts(other, slog.Default(), release, engine.CheckGuardCleanup, func(context.Context, string) error { return nil }, otherFailed, func(delay time.Duration) <-chan time.Time {
				if delay != 5*time.Minute || testutil.ToFloat64(otherFailed) != 0 {
					t.Fatal("successful probe hid cleanup created during the probe")
				}
				stop()
				return nil
			}, create)
		case 2:
			check(1, 0)
			checkDeadline()
			if probes != 1 || testutil.ToFloat64(m.GuardProbeFailed) != 0 {
				t.Fatal("verified revision missed pending cleanup")
			}
		case 3:
			checkDeadline()
			if probes != 1 || delay != 5*time.Minute || testutil.ToFloat64(m.GuardProbeFailed) != 0 {
				t.Fatal("successful retry masked pending cleanup")
			}
			release.snapshot.Healthy = false
			execSQL("UPDATE factory_private.guard_probe_cleanup SET retry_at=now() WHERE request_id='probe'")
		case 4, 5:
			check(1, 1)
			if delay != 5*time.Minute || probes != 1 || testutil.ToFloat64(m.GuardProbeFailed) != 0 {
				t.Fatal("progressing rollout cleared cleanup failure or dispatched a probe")
			}
			if poll == 4 {
				break
			}
			execSQL("UPDATE factory_private.guard_probe_cleanup SET retirement_evidence='verified' WHERE request_id='probe'")
			release.snapshot.Healthy = true
		case 6:
			check(0, 0)
			if probes != 1 || testutil.ToFloat64(m.GuardProbeFailed) != 0 {
				t.Fatal("rollout did not verify after retirement")
			}
			release.snapshot.History = append(release.snapshot.History, dispatch.Deployment{Revision: "two"})
			probeErr = errors.New("verification failed")
		case 7:
			check(0, 0)
			if probes != 2 || delay != 5*time.Minute {
				t.Fatal("failed probe did not schedule retry")
			}
			probeErr = nil
		case 8:
			check(0, 0)
			if probes != 3 || delay != time.Minute {
				t.Fatal("probe retry did not recover")
			}
			cancel()
		}
		return time.After(0)
	}
	watchGuardRollouts(run, slog.Default(), release, engine.CheckGuardCleanup, func(context.Context, string) error { return nil }, m.GuardProbeFailed, after, probe)
	t.Run("firing alert across cleanup lifecycle", func(t *testing.T) {
		tool := promtoolPath(t)
		rule := "projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector.yml"
		if root := os.Getenv("TEST_SRCDIR"); root != "" {
			rule = filepath.Join(root, os.Getenv("TEST_WORKSPACE"), rule)
		} else {
			rule = filepath.Join("../../../../..", rule)
		}
		rule, err := filepath.Abs(rule)
		if err != nil {
			t.Fatal(err)
		}
		suite := fmt.Sprintf(`rule_files: [%q]
evaluation_interval: 1m
tests:
- interval: 1m
  input_series:
  - series: factory_guarded_push_probe_failed
    values: %q
  - series: factory_guarded_push_cleanup_overdue
    values: %q
  - series: factory_guarded_push_cleanup_pending
    values: %q
  promql_expr_test:
`, rule, strings.Join(failures, " "), strings.Join(deadlines, " "), strings.Join(pendingCounts, " "))
		for minute, firing := range []int{0, 1, 0, 1, 1, 0, 1, 0} {
			suite += fmt.Sprintf(`  - expr: 'count(ALERTS{alertname=~"FactoryGuardedPush(ProbeFailed|CleanupOverdue)",alertstate="firing"}) or vector(0)'
    eval_time: %dm
    exp_samples: [{labels: '{}', value: %d}]
`, minute, firing)
		}
		path := filepath.Join(t.TempDir(), "cleanup.yml")
		if err := os.WriteFile(path, []byte(suite), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(tool, "test", "rules", path).CombinedOutput(); err != nil {
			t.Fatalf("cleanup alert lifecycle: %v\n%s", err, out)
		}
	})
}

func TestReplacementCallerVerifiesNextRolloutAfterRetiredCleanup(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.DB.Close()
	defer st.WriterDB.Close()
	caller := &guardCaller{kagent.CallerIdentity{Issuer: "issuer", ServiceAccountUID: "original", Authority: "authority", A2AEndpoint: "a2a", GRPCTarget: "grpc"}}
	m := metrics.New(nil)
	engine := dispatch.New(dispatch.Config{Caller: caller, Holder: "test"}, st, nil, nil, nil, nil, m, slog.Default())
	if ok, err := engine.Acquire(ctx); !ok || err != nil {
		t.Fatalf("acquire writer: %v", err)
	}
	defer engine.Release()
	const request = "guard-old"
	if err := engine.TrackGuardSession(ctx, request, kagent.AgentRef{Namespace: "factory-r-homelab", Name: "shared"}, "old-session", true); err != nil {
		t.Fatal(err)
	}
	if err := engine.SetGuardRef(ctx, request, strings.Repeat("c", 40), strings.Repeat("d", 40)); err != nil {
		t.Fatal(err)
	}
	caller.ServiceAccountUID = "replacement"
	p := &deletingGuardProbe{checking: make(chan struct{}), confirm: make(chan struct{})}
	close(p.confirm)
	// A restarted watcher has a fresh gauge and an outstanding older rollout.
	begin := func(context.Context, string) error { return nil }
	var polls int
	run, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	after := func(time.Duration) <-chan time.Time {
		polls++
		switch polls {
		case 1, 2:
			if p.branch != "" || testutil.ToFloat64(m.GuardProbeFailed) != 0 {
				t.Fatal("replacement dispatched or cleared alert before retired cleanup")
			}
			if polls == 1 {
				break
			}
			if _, err := st.DB.Exec("UPDATE factory_private.guard_probe_cleanup SET retirement_evidence='confirmed session and ref absent' WHERE request_id=$1", request); err != nil {
				t.Fatal(err)
			}
		case 3:
			cancel()
		}
		return time.After(0)
	}
	watchGuardRollouts(run, slog.Default(), &progressingGuardRollout{deletingGuardProbe: p}, engine.CheckGuardCleanup, begin, m.GuardProbeFailed, after, func(ctx context.Context, revision string) error {
		return sharedGuardProbe(ctx, "shared", "https://receiver.example", revision, p, p, p, engine.CheckGuardCleanup, engine.TrackGuardSession, engine.SetGuardRef, begin, m.GuardProbeFailed)
	})
	if polls != 3 || !p.cleaned || testutil.ToFloat64(m.GuardProbeFailed) != 0 {
		t.Fatalf("replacement rollout failed after reconciliation: polls=%d cleaned=%t failed=%v", polls, p.cleaned, testutil.ToFloat64(m.GuardProbeFailed))
	}
}

type interruptedPublish struct {
	*deletingGuardProbe
	absentReads int
}

func (p *interruptedPublish) BranchHead(ctx context.Context, repo, branch string) (string, error) {
	if branch != p.branch {
		return "", errors.New("unexpected cleanup ref")
	}
	tip, err := p.deletingGuardProbe.BranchHead(ctx, repo, branch)
	if errors.Is(err, github.ErrNotFound) {
		p.absentReads++
	}
	return tip, err
}

func (p interruptedPublish) Send(ctx context.Context, a kagent.AgentRef, msg kagent.Message) (*kagent.Task, error) {
	if strings.HasSuffix(msg.MessageID, "-cleanup") {
		return nil, errors.New("cleanup unavailable")
	}
	return p.deletingGuardProbe.Send(ctx, a, msg)
}

type sweepSession struct {
	dispatch.Sessions
	deletes int
}

func (s *sweepSession) DeleteSession(_ context.Context, id string) (*kagent.Session, error) {
	if id != "one" {
		return nil, errors.New("unexpected session")
	}
	s.deletes++
	if s.deletes == 1 {
		return &kagent.Session{ID: id, State: kagent.RuntimeDeleting}, nil
	}
	return nil, kagent.ErrSessionNotFound
}

type resumedCleanup struct {
	activeGuardCleanup
	older *deletingGuardProbe
}

func (r *resumedCleanup) GetTask(_ context.Context, _ kagent.AgentRef, id string) (*kagent.Task, error) {
	if id != "cleanup-task" {
		return nil, errors.New("unexpected recovery task")
	}
	r.polls++
	r.older.cleaned = true
	return &kagent.Task{ID: id, ContextID: "one", Status: kagent.TaskStatus{State: kagent.StateCompleted}}, nil
}

func TestMalformedReceiptAcrossWriterRestartAndNextRollout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := store.Open(pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.DB.Close()
	defer st.WriterDB.Close()
	now := time.Now()
	cfg := dispatch.Config{Caller: &guardCaller{kagent.CallerIdentity{Issuer: "issuer", ServiceAccountUID: "uid", Authority: "authority", A2AEndpoint: "a2a", GRPCTarget: "grpc"}}, Holder: "original", Now: func() time.Time { return now }}
	older := &interruptedPublish{deletingGuardProbe: &deletingGuardProbe{parent: strings.Repeat("c", 40), malformed: true}}
	recovery := &resumedCleanup{older: older.deletingGuardProbe}
	sessions := new(sweepSession)
	const origin = "https://receiver.example"
	begin := func(context.Context, string) error { return nil }
	m := metrics.New(nil)
	start := func() *dispatch.Engine {
		e := dispatch.New(cfg, st, nil, nil, sessions, nil, m, slog.Default())
		if ok, err := e.Acquire(ctx); err != nil || !ok {
			t.Fatalf("acquire %s: %v", cfg.Holder, err)
		}
		e.RecoverGuardRef = func(ctx context.Context, c dispatch.GuardCleanup) (dispatch.GuardProgress, error) {
			return advanceGuardCleanup(ctx, c, origin, recovery, older, begin)
		}
		return e
	}
	e := start()
	sweep := func() {
		now = now.Add(11 * time.Minute)
		if _, err := st.DB.Exec("UPDATE factory_private.guard_probe_cleanup SET retry_at=now()"); err != nil {
			t.Fatal(err)
		}
		if err := e.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	err = sharedGuardProbe(ctx, "shared", origin, older.parent, older, older, older, e.CheckGuardCleanup, e.TrackGuardSession, e.SetGuardRef, begin, m.GuardProbeFailed)
	if err == nil || !older.observed || testutil.ToFloat64(m.GuardProbeFailed) != 1 {
		t.Fatalf("malformed publish: observed=%t err=%v", older.observed, err)
	}
	sweep()
	if recovery.sends != 1 || recovery.polls != 0 || sessions.deletes != 0 {
		t.Fatal("first sweep did not leave an active recovery task")
	}
	e.Release()
	cfg.Holder = "replacement"
	m = metrics.New(nil)
	e = start()
	defer e.Release()
	newer := &progressingGuardRollout{deletingGuardProbe: &deletingGuardProbe{checking: make(chan struct{}), confirm: make(chan struct{})}}
	close(newer.confirm)
	after := func(time.Duration) <-chan time.Time {
		if newer.polls <= 3 && (testutil.ToFloat64(m.GuardProbeFailed) != 0 || newer.branch != "") {
			t.Fatalf("new rollout cleared failure or dispatched on poll %d", newer.polls)
		}
		switch newer.polls {
		case 2:
			sweep()
			if recovery.sends != 1 || recovery.polls != 1 || older.absentReads != 1 || sessions.deletes != 1 {
				t.Fatal("writer failed to resume the stored task and request session deletion")
			}
		case 3:
			sweep()
			if sessions.deletes != 2 {
				t.Fatal("writer did not confirm session absence")
			}
		case 4:
			cancel()
		}
		return time.After(0)
	}
	watchGuardRollouts(ctx, slog.Default(), newer, e.CheckGuardCleanup, begin, m.GuardProbeFailed, after, func(ctx context.Context, revision string) error {
		return sharedGuardProbe(ctx, "shared", origin, revision, newer, newer, newer, e.CheckGuardCleanup, e.TrackGuardSession, e.SetGuardRef, begin, m.GuardProbeFailed)
	})
	if newer.polls != 4 || !newer.cleaned || testutil.ToFloat64(m.GuardProbeFailed) != 0 {
		t.Fatal("new revision did not verify after cleanup")
	}
}

type failingGuardSend struct {
	sends int
}

func (f *failingGuardSend) Send(context.Context, kagent.AgentRef, kagent.Message) (*kagent.Task, error) {
	f.sends++
	return nil, context.DeadlineExceeded
}

func (f *failingGuardSend) GetTask(context.Context, kagent.AgentRef, string) (*kagent.Task, error) {
	return nil, errors.New("unexpected GetTask")
}

func TestAdvanceGuardCleanupCompletesWithoutSendWhenRefAbsent(t *testing.T) {
	probe := &interruptedPublish{deletingGuardProbe: &deletingGuardProbe{
		branch:  "factory/canary-0123456789abcdef0123456789abcdef",
		cleaned: true,
	}}
	tasks := &failingGuardSend{}
	var checks []string
	begin := func(_ context.Context, op string) error {
		checks = append(checks, op)
		return nil
	}
	progress, err := advanceGuardCleanup(context.Background(), dispatch.GuardCleanup{
		Agent:    kagent.AgentRef{Namespace: "factory-r-homelab", Name: "homelab-codex"},
		Session:  "sess-1",
		Request:  "guard-0123456789abcdef0123456789abcdef",
		Revision: strings.Repeat("a", 40),
		Expected: strings.Repeat("b", 40),
		Attempt:  159,
	}, "https://receiver.example", tasks, probe, begin)
	if err != nil {
		t.Fatalf("advanceGuardCleanup returned error: %v", err)
	}
	if !progress.Done {
		t.Fatalf("progress = %+v, want Done=true", progress)
	}
	if tasks.sends != 0 {
		t.Fatalf("tasks.sends = %d, want 0 when canary ref is already absent", tasks.sends)
	}
	if probe.absentReads != 1 || len(checks) != 1 || !strings.HasSuffix(checks[0], "/check") {
		t.Fatalf("unexpected precheck behavior: absentReads=%d checks=%v", probe.absentReads, checks)
	}
}

func FuzzGuardRolloutPolls(f *testing.F) {
	const (
		healthy byte = 1 << iota
		synced
		nextRevision
		pendingBefore
		pendingDuring
		probeFails
		readFails
		wrapped
		ready = healthy | synced
	)
	f.Add([]byte{ready, ready | pendingBefore, healthy, ready})
	f.Add([]byte{ready | pendingDuring, ready | probeFails, ready, ready | nextRevision})
	f.Add([]byte{ready, ready | pendingBefore | nextRevision, ready, ready | nextRevision})
	f.Add([]byte{ready | probeFails, ready | wrapped | pendingDuring, ready})
	f.Add([]byte{ready, ready | readFails | pendingBefore, ready | wrapped | pendingBefore, ready})
	f.Fuzz(func(t *testing.T, polls []byte) {
		if len(polls) == 0 || len(polls) > 64 {
			return
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var release watcherRelease
		var poll int
		var pending, probed, checked bool
		prepare := func(flags byte) {
			revision := "one"
			if flags&nextRevision != 0 {
				revision = "two"
			}
			release.snapshot = dispatch.Release{Healthy: flags&healthy != 0, Synced: flags&synced != 0, History: []dispatch.Deployment{{Revision: revision}}}
			pending = flags&pendingBefore != 0
			probed, checked = false, false
		}
		prepare(polls[0])
		failed := prometheus.NewGauge(prometheus.GaugeOpts{Name: "failed"})
		var wantGauge float64
		var verified string
		check := func(context.Context) error {
			checked = true
			if pending {
				if polls[poll]&readFails != 0 {
					return errors.New("cleanup read failed")
				}
				if polls[poll]&wrapped != 0 {
					return fmt.Errorf("cleanup: %w", dispatch.ErrGuardCleanupPending)
				}
				return dispatch.ErrGuardCleanupPending
			}
			return nil
		}
		probe := func(context.Context, string) error {
			if checked {
				t.Fatal("cleanup check preceded probe")
			}
			probed = true
			pending = pending || polls[poll]&pendingDuring != 0
			if polls[poll]&probeFails != 0 {
				return errors.New("probe failed")
			}
			return nil
		}
		tick := make(chan time.Time)
		close(tick)
		after := func(time.Duration) <-chan time.Time {
			flags := polls[poll]
			revision := release.snapshot.History[0].Revision
			wantProbe := flags&ready == ready && revision != verified
			if probed != wantProbe {
				t.Fatalf("poll %d: probed=%t want %t", poll, probed, wantProbe)
			}
			switch {
			case probed && flags&probeFails != 0:
				wantGauge, verified = 1, ""
			case pending && flags&readFails != 0:
				wantGauge = 1
			case !pending && flags&ready == ready:
				wantGauge, verified = 0, revision
			}
			if got := testutil.ToFloat64(failed); got != wantGauge || (!checked && !(probed && flags&probeFails != 0)) {
				t.Fatalf("poll %d: gauge=%v want %v, cleanup checked=%t", poll, got, wantGauge, checked)
			}
			poll++
			if poll == len(polls) {
				cancel()
			} else {
				prepare(polls[poll])
			}
			return tick
		}
		watchGuardRollouts(ctx, slog.Default(), &release, check, func(context.Context, string) error { return nil }, failed, after, probe)
	})
}
