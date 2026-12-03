package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/jomcgi/homelab/projects/factory/reviewer/review"
)

// The reviewer wakes on GitHub webhook facts that the receiver commits to
// factory-db (projects/factory/ARCHITECTURE.md, "State and wakeups"). A
// fact names what changed; the engine rereads that PR from GitHub, so a
// stale or repeated fact costs one focused read and never acts on its own.
// A full reconcile every poll interval repairs missed deliveries.

const (
	consumer  = "reviewer"
	factBatch = 500
	// debounce collects the burst of check and status events of one CI run
	// into one focused tick.
	debounce = 250 * time.Millisecond
)

// groupRetries repeat a focused tick after a merge group fact. GitHub's
// merge queue read can lag the merge_group event, and the engine then
// waits for agreeing reads before it posts the group's check.
var groupRetries = []time.Duration{15 * time.Second, 45 * time.Second}

type fact struct {
	Kind     string
	Key      []any
	Data     map[string]any
	Version  int64
	Received time.Time
}

type factStore interface {
	checkpoint(ctx context.Context) (int64, error)
	latest(ctx context.Context) (int64, error)
	facts(ctx context.Context, after int64, limit int) ([]fact, error)
	save(ctx context.Context, version int64) error
}

type waker interface {
	Reconcile(ctx context.Context) bool
	TickFocus(ctx context.Context, f review.Focus) bool
	SlotFreed() <-chan struct{}
	Freed() review.Focus
}

type wakeMetrics struct {
	ticks *prometheus.CounterVec
	lag   prometheus.Histogram
}

func newWakeMetrics(reg prometheus.Registerer) *wakeMetrics {
	m := &wakeMetrics{
		ticks: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_reviewer_github_wakeups_total",
			Help: "Reviewer passes by trigger: fact (webhook facts), freed (a review slot freed), merge_group_retry, reconcile (the full poll).",
		}, []string{"trigger"}),
		lag: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "factory_reviewer_github_event_lag_seconds",
			Help:    "Time from the receiver's commit of a GitHub fact to the end of the reviewer pass that acted on it.",
			Buckets: []float64{0.25, 0.5, 1, 2, 5, 10, 30, 60, 120, 300, 600},
		}),
	}
	reg.MustRegister(m.ticks, m.lag)
	return m
}

// focusOf maps facts to the PRs a focused tick rereads. full is true when a
// fact cannot be mapped to a PR, so only a full pass covers it.
func focusOf(facts []fact, appID int64, commentAuthor string) (f review.Focus, full, groups bool) {
	f = review.Focus{PRs: map[int]bool{}, Heads: map[string]bool{}}
	number := func(v any) int {
		n, _ := v.(float64)
		return int(n)
	}
	for _, x := range facts {
		if len(x.Key) == 0 {
			continue
		}
		switch x.Kind {
		case "pull_request", "pull_request_review":
			if n := number(x.Key[0]); n > 0 {
				f.PRs[n] = true
			}
		case "issue_comment":
			// The reviewer's own comment changes no review state.
			if author, _ := x.Data["author"].(string); author != "" && author == commentAuthor {
				continue
			}
			if n := number(x.Key[0]); n > 0 {
				f.PRs[n] = true
			}
		case "check_run", "check_suite":
			// The reviewer's own check write is not a wakeup.
			if app, _ := x.Data["app"].(float64); appID != 0 && int64(app) == appID {
				continue
			}
			if sha, _ := x.Key[0].(string); sha != "" {
				f.Heads[sha] = true
			}
		case "status":
			if sha, _ := x.Key[0].(string); sha != "" {
				f.Heads[sha] = true
			}
		case "merge_group":
			if action, _ := x.Data["action"].(string); action == "destroyed" {
				continue
			}
			if n := number(x.Data["pr"]); n > 0 {
				f.PRs[n] = true
				groups = true
			} else {
				full = true
			}
		}
	}
	return f, full, groups
}

// consume runs the reviewer from webhook facts until ctx ends. It starts
// with a full pass, then acts on each batch of facts above its checkpoint
// and saves the checkpoint only after a pass that read every focused PR.
// reconcile fires the full pass that repairs missed deliveries.
func consume(ctx context.Context, eng waker, st factStore, wake <-chan *pq.Notification, reconcile <-chan time.Time,
	appID int64, commentAuthor string, m *wakeMetrics, log *slog.Logger,
) error {
	cp, known := int64(0), false
	// queued holds the PRs of recent merge group facts for groupRetries.
	queued := review.Focus{PRs: map[int]bool{}}
	var retry <-chan time.Time
	step := 0
	readCheckpoint := func() {
		if known {
			return
		}
		qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		v, err := st.checkpoint(qctx)
		if err != nil {
			log.Warn("cannot read the reviewer's GitHub checkpoint", "error", err)
			return
		}
		cp, known = v, true
	}
	save := func(v int64) {
		if !known || v <= cp {
			return
		}
		qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := st.save(qctx, v); err != nil {
			log.Warn("cannot save the reviewer's GitHub checkpoint", "error", err)
			return
		}
		cp = v
	}
	reconcileNow := func() {
		readCheckpoint()
		qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		latest, err := st.latest(qctx)
		cancel()
		m.ticks.WithLabelValues("reconcile").Inc()
		// Facts committed before this pass are covered by it.
		if eng.Reconcile(ctx) && err == nil {
			save(latest)
		}
	}
	drain := func() {
		readCheckpoint()
		for known && ctx.Err() == nil {
			qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			facts, err := st.facts(qctx, cp, factBatch)
			cancel()
			if err != nil {
				log.Warn("cannot read GitHub facts", "error", err)
				return
			}
			if len(facts) == 0 {
				return
			}
			focus, full, groups := focusOf(facts, appID, commentAuthor)
			if groups {
				for n := range focus.PRs {
					queued.PRs[n] = true
				}
				step, retry = 0, time.After(groupRetries[0])
			}
			var complete bool
			if full {
				m.ticks.WithLabelValues("reconcile").Inc()
				complete = eng.Reconcile(ctx)
			} else {
				m.ticks.WithLabelValues("fact").Inc()
				complete = eng.TickFocus(ctx, focus)
			}
			now := time.Now()
			for _, x := range facts {
				if !x.Received.IsZero() {
					m.lag.Observe(now.Sub(x.Received).Seconds())
				}
			}
			if !complete {
				// The next wakeup or reconcile retries these facts.
				return
			}
			save(facts[len(facts)-1].Version)
			if len(facts) < factBatch {
				return
			}
		}
	}

	reconcileNow()
	drain()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-wake:
			// Gather the rest of a burst, then read every fact it committed.
			timer := time.NewTimer(debounce)
		gather:
			for {
				select {
				case <-wake:
				case <-timer.C:
					break gather
				case <-ctx.Done():
					timer.Stop()
					break gather
				}
			}
			drain()
		case <-reconcile:
			reconcileNow()
			drain()
		case <-retry:
			m.ticks.WithLabelValues("merge_group_retry").Inc()
			eng.TickFocus(ctx, queued)
			if step++; step < len(groupRetries) {
				retry = time.After(groupRetries[step] - groupRetries[step-1])
			} else {
				retry, queued = nil, review.Focus{PRs: map[int]bool{}}
			}
		case <-eng.SlotFreed():
			// A review ended: enqueue its pass, or start a head that waited.
			m.ticks.WithLabelValues("freed").Inc()
			eng.TickFocus(ctx, eng.Freed())
		}
	}
	return ctx.Err()
}

type pgFacts struct{ db *sql.DB }

func (p pgFacts) checkpoint(ctx context.Context) (int64, error) {
	var v int64
	err := p.db.QueryRowContext(ctx, `SELECT change_version FROM github_consumer_checkpoint WHERE consumer = $1`, consumer).Scan(&v)
	return v, err
}

func (p pgFacts) latest(ctx context.Context) (int64, error) {
	var v int64
	err := p.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(change_version), 0) FROM github_fact`).Scan(&v)
	return v, err
}

func (p pgFacts) facts(ctx context.Context, after int64, limit int) ([]fact, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT kind, object_key, fact, change_version, received_at FROM github_fact
		WHERE change_version > $1 ORDER BY change_version LIMIT $2`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []fact
	for rows.Next() {
		var f fact
		var key, data []byte
		if err := rows.Scan(&f.Kind, &key, &data, &f.Version, &f.Received); err != nil {
			return nil, err
		}
		// A malformed row still advances the checkpoint; reconcile covers it.
		_ = json.Unmarshal(key, &f.Key)
		_ = json.Unmarshal(data, &f.Data)
		out = append(out, f)
	}
	return out, rows.Err()
}

func (p pgFacts) save(ctx context.Context, version int64) error {
	_, err := p.db.ExecContext(ctx, `UPDATE github_consumer_checkpoint SET change_version = GREATEST(change_version, $2) WHERE consumer = $1`, consumer, version)
	return err
}

// runGitHubState replaces Engine.Run when webhook wakeups are on.
func runGitHubState(ctx context.Context, dsn string, eng *review.Engine, poll time.Duration, appID int64, commentAuthor string,
	reg prometheus.Registerer, log *slog.Logger,
) error {
	// The provisioned login URL names the reviewer's own database. The
	// receiver commits facts and sends notifications in factory_connector.
	endpoint, err := url.Parse(dsn)
	if err != nil || endpoint.Host == "" {
		return errors.New("invalid reviewer database URL")
	}
	endpoint.Path = "/factory_connector"
	dsn = endpoint.String()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return errors.New("open reviewer database")
	}
	defer db.Close()
	db.SetMaxOpenConns(2)
	listener := pq.NewListener(dsn, time.Second, time.Minute, func(ev pq.ListenerEventType, err error) {
		if err != nil {
			log.Warn("GitHub state listener", "event", int(ev), "error", strings.TrimSpace(err.Error()))
		}
	})
	defer listener.Close()
	// Listen blocks while Postgres is down. Reconcile polls cover that time,
	// and the listener's reconnect sends a nil notification, which drains.
	go func() {
		if err := listener.Listen("github_state"); err != nil {
			log.Warn("cannot listen for GitHub state", "error", err)
		}
	}()
	t := time.NewTicker(poll)
	defer t.Stop()
	defer eng.Wait()
	log.Info("reviewer wakes on GitHub webhook facts", "reconcile", poll.String())
	return consume(ctx, eng, pgFacts{db}, listener.Notify, t.C, appID, commentAuthor, newWakeMetrics(reg), log)
}
