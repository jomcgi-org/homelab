package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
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
	goalReplyPollInterval = 10 * time.Second
	consumer              = "reviewer"
	factBatch             = 500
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

type replyTarget struct {
	repo string
	pr   int
}

type factStore interface {
	pendingReplies(context.Context) (map[replyTarget]int64, error)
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
func consume(ctx context.Context, eng waker, st factStore, wake <-chan *pq.Notification, reconcile, replyPoll <-chan time.Time,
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
	versions := map[replyTarget]int64{}
	goalPR := func(n *pq.Notification) replyTarget {
		if n == nil || n.Channel != "factory_goal_reply" {
			return replyTarget{}
		}
		repo, number, ok := strings.Cut(n.Extra, "#")
		pr, err := strconv.Atoi(number)
		if !ok || repo == "" || err != nil || pr <= 0 {
			return replyTarget{}
		}
		// Suppress another poll of the same delivery while its pass runs.
		qctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		target := replyTarget{repo, pr}
		rows, err := st.pendingReplies(qctx)
		if err == nil {
			versions[target] = rows[target]
		}
		return target
	}
	// Each row survives a missed notification or process restart. versions
	// keeps the delivery ID of each row this process has woken for, so a row
	// that stays (an overdue late reply, or one whose check does not yet name
	// its revision) wakes once, not on every poll. A new delivery ID wakes
	// again. Until the connector confirms delivery, a negative ID retries
	// on each poll outside reply discovery, including after a lost POST response.
	pollReplies := func(retryPending bool) []replyTarget {
		qctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		rows, err := st.pendingReplies(qctx)
		if err != nil {
			log.Warn("cannot read pending goal replies", "error", err)
			return nil
		}
		for pr := range versions {
			if _, ok := rows[pr]; !ok {
				delete(versions, pr)
			}
		}
		var changed []replyTarget
		for pr, id := range rows {
			if versions[pr] != id || (retryPending && id < 0) {
				versions[pr] = id
				changed = append(changed, pr)
			}
		}
		return changed
	}
	// Run one engine pass at a time. A new reply takes priority over
	// interrupted replies, which resume before ordinary discovery.
	factWake := make(chan struct{}, 1)
	run := func(pass func(context.Context) bool, pending []replyTarget) bool {
		for ctx.Err() == nil {
			work := pass
			reply := len(pending) > 0
			var focus review.Focus
			if reply {
				target := pending[len(pending)-1]
				focus = review.Focus{Repository: target.repo, PRs: map[int]bool{target.pr: true}}
				m.ticks.WithLabelValues("goal_reply").Inc()
				work = func(ctx context.Context) bool {
					return timed("focused", func() bool { return eng.TickFocus(ctx, focus) })
				}
			} else if work == nil {
				return true
			}
			scanCtx, cancel := review.ScanContext(ctx)
			done := make(chan bool, 1)
			go func() { done <- work(scanCtx) }()
		wait:
			for {
				select {
				case ok := <-done:
					cancel()
					if !reply {
						return ok
					}
					if !ok {
						delete(versions, pending[len(pending)-1])
					}
					// Keep the row's delivery ID in versions: the connector clears
					// the row only on exact revision evidence, and a repeat wake
					// would cancel every running scan on each poll.
					pending = pending[:len(pending)-1]
					break wait
				case <-replyPoll:
					next := pollReplies(!reply)
					if len(next) == 0 {
						continue
					}
					cancel()
					<-done
					for _, pr := range next {
						if i := slices.Index(pending, pr); i >= 0 {
							pending = slices.Delete(pending, i, i+1)
						}
						pending = append(pending, pr)
					}
					break wait
				case n := <-wake:
					if next := goalPR(n); next.pr > 0 {
						cancel()
						<-done
						if idx := slices.Index(pending, next); idx >= 0 {
							pending = slices.Delete(pending, idx, idx+1)
						}
						pending = append(pending, next)
						break wait
					}
					select {
					case factWake <- struct{}{}:
					default:
					}
				}
			}
		}
		return false
	}
	scan := func(pass func(context.Context) bool) bool { return run(pass, nil) }
	goalReply := func(n *pq.Notification) {
		if pr := goalPR(n); pr.pr > 0 {
			run(nil, []replyTarget{pr})
		}
	}
	focused := func(trigger string, f review.Focus) {
		m.ticks.WithLabelValues(trigger).Inc()
		if !timed("focused", func() bool {
			return scan(func(ctx context.Context) bool { return eng.TickFocus(ctx, f) })
		}) {
			keepUnread(f)
		}
	}
	fullPass := func() bool {
		return timed("full", func() bool { return scan(eng.Reconcile) })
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
		var prs []int
		listed := scan(func(ctx context.Context) bool {
			var ok bool
			prs, ok = eng.OpenPRs(ctx)
			return ok
		})
		if reconciles%fullEvery == 0 || !listed {
			complete, wasFull = fullPass(), true
		} else {
			complete = true
			for i := 0; i < len(prs) && ctx.Err() == nil; i += reconcileChunk {
				chunk := review.Focus{PRs: map[int]bool{}}
				for _, n := range prs[i:min(i+reconcileChunk, len(prs))] {
					chunk.PRs[n] = true
				}
				if !timed("chunk", func() bool { return scan(func(ctx context.Context) bool { return eng.TickFocus(ctx, chunk) }) }) {
					complete = false
					keepUnread(chunk)
				}
				select {
				case <-factWake:
					drain()
				case n := <-wake:
					goalReply(n)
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
		case n := <-wake:
			goalReply(n)
			// Gather the rest of a burst, then read every fact it committed.
			timer := time.NewTimer(debounce)
		gather:
			for {
				select {
				case n := <-wake:
					goalReply(n)
				case <-timer.C:
					break gather
				case <-ctx.Done():
					timer.Stop()
					break gather
				}
			}
			drain()
		case <-factWake:
			drain()
		case <-replyPoll:
			run(nil, pollReplies(true))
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

func (p pgFacts) pendingReplies(ctx context.Context) (map[replyTarget]int64, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT repository, pr, CASE WHEN posted THEN delivery_id ELSE -delivery_id END FROM goal_reply_wake`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pending := map[replyTarget]int64{}
	for rows.Next() {
		var pr replyTarget
		var id int64
		if err := rows.Scan(&pr.repo, &pr.pr, &id); err != nil {
			return nil, err
		}
		pending[pr] = id
	}
	return pending, rows.Err()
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
		if err := listener.Listen("factory_goal_reply"); err != nil {
			log.Warn("cannot listen for goal replies", "error", err)
		}
		if err := listener.Listen("github_state"); err != nil {
			log.Warn("cannot listen for GitHub state", "error", err)
		}
	}()
	t := time.NewTicker(poll)
	defer t.Stop()
	defer eng.Wait()
	log.Info("reviewer wakes on GitHub webhook facts", "reconcile", poll.String())
	replyPoll := time.NewTicker(goalReplyPollInterval)
	defer replyPoll.Stop()
	return consume(ctx, eng, pgFacts{db}, listener.Notify, t.C, replyPoll.C, appID, commentAuthor, newWakeMetrics(reg), log)
}
