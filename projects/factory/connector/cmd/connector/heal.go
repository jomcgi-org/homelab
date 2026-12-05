package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/reaper"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Self-healing of wedged kagent sessions (HOME-1536). A suspend that crashes
// (a full ate disk, a failed snapshot upload, a worker removed by a
// scale-down) leaves the Actor CRASHED and kagent's quiescence claim in place.
// The session then refuses every send until RevertSession, the README
// "KagentSessionsWedged" step 4. The healer does that step for its creator:
//
//	claim held healAfter ─▶ Actor CRASHED? ─▶ RevertSession as the creator
//	        ▲                                     │ fails
//	        └──── backoff (healBackoff, doubled) ◀┘ up to healTries, then gave_up
//
// It never deletes a session or a snapshot. A SUSPENDING Actor is left to the
// reaper, which deletes its worker after five minutes; the Actor is then
// CRASHED and the next pass heals it. A RUNNING Actor under the claim had a
// suspend that failed before Substrate took the actor lease (on 2026-12-04 the
// Substrate database name did not resolve). kagent never retries it, so the
// healer escalates it to the runbook action: the same journaled, UID-fenced
// worker delete and revert as the runbook button, with its Discord audit.
//
//	claim held healAfter, Actor RUNNING ─▶ escalate ─▶ worker deleted ─▶ CRASHED ─▶ revert
//
// KagentSessionsWedged fires on a claim older than the whole schedule, so it
// pages only when healing failed or the healer is down.
const (
	healAfter   = 10 * time.Minute
	healTries   = 3
	healBackoff = 5 * time.Minute
	healEvery   = time.Minute
)

// healOwner maps a session's Substrate atespace to the creator whose token can
// revert it, as revertBackend.targets maps worker namespaces.
func healOwner(atespace string) string {
	switch atespace {
	case "factory-r-homelab":
		return "factory-connector"
	case "factory-r-homelab-review":
		return "factory-reviewer"
	}
	return ""
}

// wedgedClaimQuery selects claims present now and healAfter ago, with a fresh
// sample, like lockedClaimQuery.
func wedgedClaimQuery() string {
	const metric = `cnpg_quiescence_pending{job="cnpg",namespace="kagent-pg",cluster="kagent-pg"}`
	return "(time() - timestamp(" + metric + ") < 35) and (" + metric + " == 1) and (" + metric + " offset " +
		strings.TrimSuffix(healAfter.String(), "0s") + " == 1)"
}

type healState struct {
	tries   int
	next    time.Time
	done    bool // gave up; counted once
	skipped bool // counted once while the actor is not CRASHED
}

type healer struct {
	owner    string
	claims   func(context.Context) ([]string, error)
	actor    func(context.Context, string) ([]byte, error)
	sessions interface {
		GetSession(context.Context, string) (*kagent.Session, error)
		RevertSession(context.Context, string) (*kagent.Session, error)
	}
	principal func() (string, error)
	// escalate submits the runbook action for a running wedged session. It
	// returns errRecoveryBusy while the creator's journal slot is in use. Nil
	// leaves running actors alone.
	escalate func(context.Context, string) error
	now      func() time.Time
	outcomes *prometheus.CounterVec
	wedged   prometheus.Gauge
	log      *slog.Logger

	mu    sync.Mutex
	state map[string]*healState
}

func newHealMetrics(owner string, reg prometheus.Registerer) (*prometheus.CounterVec, prometheus.Gauge) {
	outcomes := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name:        "factory_runbook_heal_total",
		Help:        "Automatic healing of wedged kagent sessions by outcome (reverted, escalated, failed, gave_up, skipped).",
		ConstLabels: prometheus.Labels{"creator": owner},
	}, []string{"outcome"})
	wedged := prometheus.NewGauge(prometheus.GaugeOpts{
		Name:        "factory_runbook_heal_wedged",
		Help:        "Wedged sessions of this creator that the last heal pass saw.",
		ConstLabels: prometheus.Labels{"creator": owner},
	})
	for _, o := range []string{"reverted", "escalated", "failed", "gave_up", "skipped"} {
		outcomes.WithLabelValues(o)
	}
	reg.MustRegister(outcomes, wedged)
	return outcomes, wedged
}

// pass handles every wedged claim once. The try count lives in memory: a
// restart gives each session a new schedule, and the alert still pages on
// the claim's age.
func (h *healer) pass(ctx context.Context) error {
	sessions, err := h.claims(ctx)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	// A session keeps its schedule while the query still returns its claim,
	// even if one pass cannot read its actor.
	listed := map[string]bool{}
	for _, id := range sessions {
		listed[id] = true
	}
	var errs []error
	mine := 0
	for _, id := range sessions {
		proto, err := h.actor(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		space, state, err := reaper.ActorState(proto)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if healOwner(space) != h.owner {
			continue
		}
		mine++
		st := h.state[id]
		if st == nil {
			st = &healState{}
			h.state[id] = st
		}
		if st.done || h.now().Before(st.next) {
			continue
		}
		if st.tries >= healTries {
			st.done = true
			h.outcomes.WithLabelValues("gave_up").Inc()
			h.log.Error("gave up healing a wedged session; a person must revert it", "creator", h.owner, "session", id, "tries", st.tries)
			continue
		}
		if state == reaper.StateRunning && h.escalate != nil {
			err := h.escalate(ctx, id)
			if errors.Is(err, errRecoveryBusy) {
				continue // another recovery holds the slot; no try is spent
			}
			st.tries++
			st.next = h.now().Add(healBackoff << (st.tries - 1))
			if err != nil {
				h.outcomes.WithLabelValues("failed").Inc()
				h.log.Warn("heal escalation failed", "creator", h.owner, "session", id, "try", st.tries, "error", err)
				continue
			}
			h.outcomes.WithLabelValues("escalated").Inc()
			h.log.Info("escalated a running wedged session to the runbook action", "creator", h.owner, "session", id, "try", st.tries)
			continue
		}
		if state != reaper.StateCrashed {
			// SUSPENDING: the reaper settles it.
			if !st.skipped {
				st.skipped = true
				h.outcomes.WithLabelValues("skipped").Inc()
			}
			continue
		}
		st.tries++
		st.next = h.now().Add(healBackoff << (st.tries - 1))
		if err := h.revert(ctx, id); err != nil {
			h.outcomes.WithLabelValues("failed").Inc()
			h.log.Warn("heal revert failed", "creator", h.owner, "session", id, "try", st.tries, "error", err)
			continue
		}
		h.outcomes.WithLabelValues("reverted").Inc()
		h.log.Info("healed a wedged session", "creator", h.owner, "session", id, "try", st.tries)
	}
	for id := range h.state {
		if !listed[id] {
			delete(h.state, id) // claim cleared: a new wedge starts a new schedule
		}
	}
	h.wedged.Set(float64(mine))
	return errors.Join(errs...)
}

// revert checks that the session is this creator's, then sends RevertSession.
func (h *healer) revert(ctx context.Context, id string) error {
	principal, err := h.principal()
	if err != nil {
		return err
	}
	s, err := h.sessions.GetSession(ctx, id)
	if err != nil {
		return err
	}
	if s.ID != id || s.Creator != principal {
		return errors.New("creator mismatch")
	}
	restored, err := h.sessions.RevertSession(ctx, id)
	if err != nil {
		return err
	}
	if restored.ID != id || restored.State != kagent.RuntimeReady {
		return errors.New("session readiness unconfirmed")
	}
	return nil
}

func (h *healer) run() {
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		if err := h.pass(ctx); err != nil {
			h.log.Warn("heal pass incomplete", "creator", h.owner, "error", err)
		}
		cancel()
		time.Sleep(healEvery)
	}
}

// promClaims lists the sessions of wedged claims from Prometheus.
func promClaims(ctx context.Context) ([]string, error) {
	rows, err := claimRows(ctx, wedgedClaimQuery())
	if err != nil {
		return nil, errors.New("wedged claim query failed")
	}
	seen := map[string]bool{}
	var out []string
	for _, row := range rows {
		if s := row["session"]; s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out, nil
}

// startHealer runs the heal loop beside the creator's journal loop and serves
// its metrics on :9091 (scrape job factory-runbook-heal).
func startHealer(owner string, db *sql.DB, sessions *kagent.Sessions, source *kagent.TokenSource, escalate func(context.Context, string) error, log *slog.Logger) {
	reg := prometheus.NewRegistry()
	outcomes, wedged := newHealMetrics(owner, reg)
	h := &healer{
		owner:  owner,
		claims: promClaims,
		actor: func(ctx context.Context, session string) ([]byte, error) {
			var proto []byte
			err := db.QueryRowContext(ctx, "SELECT proto FROM public.reaper_actors() WHERE name=$1", "session-"+session).Scan(&proto)
			return proto, err
		},
		sessions: sessions,
		principal: func() (string, error) {
			token, err := source.Token()
			if err != nil {
				return "", err
			}
			return kagent.TokenPrincipal(token, os.Getenv("KAGENT_AUTHORITY"))
		},
		escalate: escalate,
		now:      time.Now,
		outcomes: outcomes,
		wedged:   wedged,
		log:      log,
		state:    map[string]*healState{},
	}
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	srv := &http.Server{Addr: ":9091", Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { log.Error("heal metrics server stopped", "error", srv.ListenAndServe()) }()
	go h.run()
}
