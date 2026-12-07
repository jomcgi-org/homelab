package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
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

// unreadRetryAfter spaces retries of PRs a pass could not read.
var unreadRetryAfter = 30 * time.Second

// reconcileChunk is the PRs one reconcile chunk rereads; fullEvery is how
// often a reconcile is one full pass instead.
const (
	reconcileChunk = 10
	fullEvery      = 6
)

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
	OpenPRs(ctx context.Context) ([]int, bool)
	TickFocus(ctx context.Context, f review.Focus) bool
	SlotFreed() <-chan struct{}
	Freed() review.Focus
}

type wakeMetrics struct {
	ticks  *prometheus.CounterVec
	lag    prometheus.Histogram
	passes *prometheus.HistogramVec
}

func newWakeMetrics(reg prometheus.Registerer) *wakeMetrics {
	m := &wakeMetrics{
		ticks: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_reviewer_github_wakeups_total",
			Help: "Reviewer passes by trigger: fact (webhook facts), freed (a review slot freed), merge_group_retry, unread_retry, reconcile (the full poll).",
		}, []string{"trigger"}),
		lag: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "factory_reviewer_github_event_lag_seconds",
			Help:    "Time from the receiver's commit of a GitHub fact to the end of the reviewer pass that acted on it.",
			Buckets: []float64{0.25, 0.5, 1, 2, 5, 10, 30, 60, 120, 300, 600},
		}),
	}
	m.passes = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "factory_reviewer_github_pass_seconds",
		Help:    "Duration of reviewer passes by kind: focused (named PRs), chunk (one reconcile chunk) or full.",
		Buckets: []float64{0.5, 1, 2, 5, 10, 20, 30, 60, 120, 300, 600},
	}, []string{"kind"})
	reg.MustRegister(m.ticks, m.lag, m.passes)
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
// and saves the checkpoint after each batch. PRs a pass could not read are
// retried from memory every unreadRetryAfter and by the reconcile.
// reconcile fires the full pass that repairs missed deliveries.
func consume(ctx context.Context, eng waker, st factStore, wake <-chan *pq.Notification, reconcile <-chan time.Time,
	appID int64, commentAuthor string, m *wakeMetrics, log *slog.Logger,
) error {
	cp, known := int64(0), false
	// queued holds the PRs of recent merge group facts for groupRetries.
	queued := review.Focus{PRs: map[int]bool{}}
	var retry <-chan time.Time
	step := 0
	// unread holds the PRs of passes that could not read every PR, for
	// unreadRetry. The checkpoint still moves past their facts, so one PR
	// that stays unreadable (say, under a quota pause) never hides newer
	// facts; the reconcile is the backstop.
	unread := review.Focus{PRs: map[int]bool{}, Heads: map[string]bool{}}
	var unreadRetry <-chan time.Time
	keepUnread := func(f review.Focus) {
		for n := range f.PRs {
			unread.PRs[n] = true
		}
		for h := range f.Heads {
			unread.Heads[h] = true
		}
		if unreadRetry == nil {
			unreadRetry = time.After(unreadRetryAfter)
		}
	}
	takeUnread := func(into review.Focus) review.Focus {
		if into.PRs == nil {
			into.PRs = map[int]bool{}
		}
		if into.Heads == nil {
			into.Heads = map[string]bool{}
		}
		for n := range unread.PRs {
			into.PRs[n] = true
		}
		for h := range unread.Heads {
			into.Heads[h] = true
		}
		unread = review.Focus{PRs: map[int]bool{}, Heads: map[string]bool{}}
		unreadRetry = nil
		return into
	}
	timed := func(kind string, pass func() bool) bool {
		start := time.Now()
		defer func() { m.passes.WithLabelValues(kind).Observe(time.Since(start).Seconds()) }()
		return pass()
	}
	focused := func(trigger string, f review.Focus) {
		m.ticks.WithLabelValues(trigger).Inc()
		if !timed("focused", func() bool { return eng.TickFocus(ctx, f) }) {
			keepUnread(f)
		}
	}
	fullPass := func() bool {
		return timed("full", func() bool { return eng.Reconcile(ctx) })
	}
	var drain func()
	reconciles := 0
	// covered is the latest fact a running reconcile covers; a drain
	// during it starts above it, not at the older checkpoint.
	var covered int64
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
	// reconcileNow rereads every open PR. A full pass takes minutes with
	// 100+ open PRs and the engine runs one pass at a time, so most
	// reconciles reread the PRs in chunks and handle new facts between
	// chunks. Every fullEvery-th reconcile is one full pass, which also
	// refreshes the queue snapshot and the comment-limit notices.
	reconcileNow := func() {
		readCheckpoint()
		qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		latest, err := st.latest(qctx)
		cancel()
		m.ticks.WithLabelValues("reconcile").Inc()
		reconciles++
		if err == nil {
			covered = latest
			defer func() { covered = 0 }()
		}
		complete, wasFull := false, false
		prs, listed := eng.OpenPRs(ctx)
		if reconciles%fullEvery == 0 || !listed {
			complete, wasFull = fullPass(), true
		} else {
			complete = true
			for i := 0; i < len(prs) && ctx.Err() == nil; i += reconcileChunk {
				chunk := review.Focus{PRs: map[int]bool{}}
				for _, n := range prs[i:min(i+reconcileChunk, len(prs))] {
					chunk.PRs[n] = true
				}
				if !timed("chunk", func() bool { return eng.TickFocus(ctx, chunk) }) {
					complete = false
					keepUnread(chunk)
				}
				select {
				case <-wake:
					drain()
				default:
				}
			}
		}
		// Facts committed before this pass are covered by it. PRs it could
		// not read wait in unread for their retry.
		if complete && wasFull {
			takeUnread(review.Focus{})
		}
		if err == nil {
			save(latest)
		}
	}
	drain = func() {
		readCheckpoint()
		for known && ctx.Err() == nil {
			qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			facts, err := st.facts(qctx, max(cp, covered), factBatch)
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
				if retry == nil {
					step, retry = 0, time.After(groupRetries[0])
				}
			}
			if full {
				m.ticks.WithLabelValues("reconcile").Inc()
				if !fullPass() {
					keepUnread(focus)
				}
			} else {
				focused("fact", takeUnread(focus))
			}
			now := time.Now()
			for _, x := range facts {
				if !x.Received.IsZero() {
					m.lag.Observe(now.Sub(x.Received).Seconds())
				}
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
			focused("merge_group_retry", queued)
			if step++; step < len(groupRetries) {
				retry = time.After(groupRetries[step] - groupRetries[step-1])
			} else {
				retry, queued = nil, review.Focus{PRs: map[int]bool{}}
			}
		case <-unreadRetry:
			focused("unread_retry", takeUnread(review.Focus{}))
		case <-eng.SlotFreed():
			// A review ended: enqueue its pass, or start a head that waited.
			focused("freed", eng.Freed())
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

// Transaction-scoped advisory locks arbitrate acquisition. The durable deadline
// protects operations already dispatched when PostgreSQL drops a backend.
// Release removes the deadline only after the last local user finishes.
type pgClaims struct {
	conn   *sql.Conn
	cancel context.CancelFunc
	owner  string
	ttl    time.Duration
	mu     sync.Mutex
	refs   map[string]int
}

func newPGClaims(ctx context.Context, conn *sql.Conn, cancel context.CancelFunc, ttl time.Duration) (*pgClaims, error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Serialize concurrent cold starts before creating the table in the
	// reviewer-owned database.
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(1868)`); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS reviewer_claim (key text PRIMARY KEY, owner text NOT NULL, expires_at timestamptz NOT NULL)`); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM reviewer_claim WHERE expires_at <= clock_timestamp()`); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	var id [16]byte
	rand.Read(id[:])
	return &pgClaims{conn: conn, cancel: cancel, owner: fmt.Sprintf("%x", id), ttl: ttl, refs: map[string]int{}}, nil
}

func (p *pgClaims) renew(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	res, err := p.conn.ExecContext(ctx, `UPDATE reviewer_claim SET expires_at=clock_timestamp()+$2*interval '1 millisecond' WHERE owner=$1 AND expires_at>clock_timestamp()`, p.owner, p.ttl.Milliseconds())
	if err == nil {
		var n int64
		n, err = res.RowsAffected()
		if err == nil && n != int64(len(p.refs)) {
			err = errors.New("reviewer claim expired")
		}
	}
	if err != nil && ctx.Err() == nil {
		p.cancel()
	}
	return err
}

func (p *pgClaims) drop(ctx context.Context, keys []string) {
	for _, key := range keys {
		p.refs[key]--
		if p.refs[key] == 0 {
			delete(p.refs, key)
			if _, err := p.conn.ExecContext(ctx, `DELETE FROM reviewer_claim WHERE key=$1 AND owner=$2`, key, p.owner); err != nil {
				p.cancel()
				return
			}
		}
	}
}

func (p *pgClaims) acquireKey(ctx context.Context, key string) (sql.Result, error) {
	if p.refs[key] > 0 {
		// A paused worker cannot regain a key that expired and was released
		// or claimed by a peer while it was suspended.
		return p.conn.ExecContext(ctx, `UPDATE reviewer_claim SET expires_at=clock_timestamp()+$3*interval '1 millisecond'
 WHERE key=$1 AND owner=$2 AND expires_at>clock_timestamp()`, key, p.owner, p.ttl.Milliseconds())
	}
	// The statement releases its advisory lock at commit, so even a
	// silent dead connection cannot keep the claim past expires_at.
	return p.conn.ExecContext(ctx, `INSERT INTO reviewer_claim AS c (key,owner,expires_at)
            SELECT $1::text,$2::text,clock_timestamp()+$3*interval '1 millisecond'
            WHERE pg_try_advisory_xact_lock(hashtextextended($1,0))
            ON CONFLICT (key) DO UPDATE SET owner=excluded.owner,expires_at=excluded.expires_at
            WHERE (c.owner=$2 AND c.expires_at>clock_timestamp()) OR (c.owner<>$2 AND c.expires_at<=clock_timestamp())`, key, p.owner, p.ttl.Milliseconds())
}

func (p *pgClaims) try(ctx context.Context, repo string, number int, head string) (func(), bool) {
	sessionCtx := ctx
	ctx, done := context.WithTimeout(ctx, min(p.ttl/4, 5*time.Second))
	defer done()
	p.mu.Lock()
	defer p.mu.Unlock()
	var held []string
	for _, key := range []string{fmt.Sprintf("reviewer/%s/pr/%d", strings.ToLower(repo), number), "reviewer/" + strings.ToLower(repo) + "/head/" + head} {
		res, err := p.acquireKey(ctx, key)
		if err != nil {
			p.cancel()
			return nil, false
		}
		n, err := res.RowsAffected()
		if err != nil {
			p.cancel()
			return nil, false
		}
		if n == 0 {
			if p.refs[key] > 0 {
				p.cancel()
			}
			p.drop(ctx, held)
			return nil, false
		}
		held = append(held, key)
		p.refs[key]++
	}
	return func() {
		// On shutdown the last RPC may have been cancelled in flight. Leave
		// its handover deadline in place even if the database is reachable.
		if sessionCtx.Err() != nil {
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		release, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer done()
		p.drop(release, held)
	}, true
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
	claimDB, err := sql.Open("postgres", dsn)
	if err != nil {
		return errors.New("open reviewer claim database")
	}
	defer claimDB.Close()
	endpoint.Path = "/factory_connector"
	dsn = endpoint.String()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return errors.New("open reviewer database")
	}
	defer db.Close()
	db.SetMaxOpenConns(3)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	conn, err := claimDB.Conn(ctx)
	if err != nil {
		return errors.New("open reviewer claim session")
	}
	defer conn.Close()
	// Bound server-side detection when a node disappears without a TCP FIN.
	seconds := max(1, int(poll.Seconds()/4))
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("SET tcp_keepalives_idle = %d; SET tcp_keepalives_interval = %d; SET tcp_keepalives_count = 2", seconds, seconds)); err != nil {
		return errors.New("configure reviewer claim session")
	}
	// A peer waits one lease after backend loss. Bound each outbound call
	// to half a lease, measured from before renewal, leaving time to drain.
	ttl := min(poll/2, 3*time.Minute)
	claims, err := newPGClaims(ctx, conn, cancel, ttl)
	if err != nil {
		return errors.New("initialize reviewer claims")
	}
	eng.ClaimSession = ctx
	eng.ClaimWriteTimeout = ttl / 2
	eng.VerifyClaimSession = claims.renew
	// A worker can be cancelled while retaining a claim for its comment.
	// Only failure of the shared session should stop all workers.
	eng.ClaimPR = func(_ context.Context, repo string, number int, head string) (func(), bool) {
		return claims.try(ctx, repo, number, head)
	}
	// Detect a lost backend even while a worker runs between polling passes.
	go func() {
		interval := min(ttl/4, 5*time.Second)
		heartbeat := time.NewTicker(max(interval, time.Millisecond))
		defer heartbeat.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-heartbeat.C:
				probe, done := context.WithTimeout(ctx, min(ttl/4, 5*time.Second))
				// Cancel workers independently if a stalled backend or claim
				// mutex delays the renewal goroutine.
				watchdog := context.AfterFunc(probe, cancel)
				err := claims.renew(probe)
				watchdog()
				done()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()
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
