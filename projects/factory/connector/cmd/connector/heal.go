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
//	claim held healAfter ─▶ Actor CRASHED or SUSPENDED? ─▶ RevertSession as the creator
//	        ▲                                                │ fails, or a SUSPENDED
//	        │                                                │ Actor's claim stays
//	        └──── backoff (healBackoff, doubled) ◀───────────┘ up to healTries, then gave_up
//
// A SUSPENDED Actor under the claim had a suspend that took effect in
// Substrate after kagent stopped waiting for it (on 2026-12-05 after the
// 12-04 DNS outage). Its worker keeps the claim and never retries. kagent's
// RevertSession finishes that claim with the Actor's snapshot (jomcgi-org/kagent
// #19); an older controller returns READY and leaves it. So the healer counts
// cleared_stale only when the claim (session and executor) is gone from a fresh
// cnpg_quiescence_pending sample, and otherwise tries again.
//
// It never deletes a session or a snapshot. A SUSPENDING Actor is left to the
// reaper, which deletes its worker after five minutes; the Actor is then
// CRASHED and the next pass heals it. A RUNNING Actor under the claim had a
// suspend that failed before Substrate took the actor lease (on 2026-12-04 the
// Substrate database name did not resolve). kagent never retries it. The
// runbook front confirms it as user "healer" (autoConfirm), because the
// journal admission policy lets only the front confirm a worker delete.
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

// presentClaimQuery selects every claim in a fresh sample, of any age, and
// the exporter's sentinel row (no session, value 0). The sentinel proves the
// sample is fresh, so an empty claim set means "no claims", not "no data".
func presentClaimQuery() string {
	const metric = `cnpg_quiescence_pending{job="cnpg",namespace="kagent-pg",cluster="kagent-pg"}`
	return "(time() - timestamp(" + metric + ") < 35) and (" + metric + " == 1 or " +
		strings.Replace(metric, "}", `,session=""}`, 1) + ")"
}

// healClaim is one kagent quiescence claim: a session and the claim's executor.
type healClaim struct{ session, executor string }

type healState struct {
	tries   int
	next    time.Time
	done    bool // gave up; counted once
	skipped bool // counted once while the actor is neither CRASHED nor SUSPENDED
	// awaiting holds the claims of a SUSPENDED actor that RevertSession
	// returned READY for. The claims must leave a fresh sample before the
	// healer counts cleared_stale.
	awaiting []string
}

type healer struct {
	owner  string
	claims func(context.Context) ([]healClaim, error)
	// present lists every claim in a fresh sample, to confirm a clear.
	present  func(context.Context) (map[healClaim]bool, error)
	actor    func(context.Context, string) ([]byte, error)
	sessions interface {
		GetSession(context.Context, string) (*kagent.Session, error)
		RevertSession(context.Context, string) (*kagent.Session, error)
	}
	principal func() (string, error)
	now       func() time.Time
	outcomes  *prometheus.CounterVec
	wedged    prometheus.Gauge
	log       *slog.Logger

	mu    sync.Mutex
	state map[string]*healState
}

func newHealMetrics(owner string, reg prometheus.Registerer) (*prometheus.CounterVec, prometheus.Gauge) {
	outcomes := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name:        "factory_runbook_heal_total",
		Help:        "Automatic RevertSession of wedged kagent sessions by outcome (reverted, cleared_stale, failed, gave_up, skipped).",
		ConstLabels: prometheus.Labels{"creator": owner},
	}, []string{"outcome"})
	wedged := prometheus.NewGauge(prometheus.GaugeOpts{
		Name:        "factory_runbook_heal_wedged",
		Help:        "Wedged sessions of this creator that the last heal pass saw.",
		ConstLabels: prometheus.Labels{"creator": owner},
	})
	for _, o := range []string{"reverted", "cleared_stale", "failed", "gave_up", "skipped"} {
		outcomes.WithLabelValues(o)
	}
	reg.MustRegister(outcomes, wedged)
	return outcomes, wedged
}

// pass handles every wedged claim once. The try count lives in memory: a
// restart gives each session a new schedule, and the alert still pages on
// the claim's age.
func (h *healer) pass(ctx context.Context) error {
	claims, err := h.claims(ctx)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	// A session keeps its schedule while the query still returns its claim,
	// even if one pass cannot read its actor.
	listed := map[string][]string{}
	var sessions []string
	for _, c := range claims {
		if _, ok := listed[c.session]; !ok {
			sessions = append(sessions, c.session)
		}
		listed[c.session] = append(listed[c.session], c.executor)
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
		if st.awaiting != nil {
			// RevertSession returned READY, but the claim is still wedged.
			st.awaiting = nil
			h.outcomes.WithLabelValues("failed").Inc()
			h.log.Warn("heal revert left the claim of a suspended actor", "creator", h.owner, "session", id, "try", st.tries)
		}
		if st.tries >= healTries {
			st.done = true
			h.outcomes.WithLabelValues("gave_up").Inc()
			h.log.Error("gave up healing a wedged session; a person must revert it", "creator", h.owner, "session", id, "tries", st.tries)
			continue
		}
		if state != reaper.StateCrashed && state != reaper.StateSuspended {
			// SUSPENDING is left to the reaper, RUNNING to the front's autoConfirm.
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
		if state == reaper.StateSuspended {
			st.awaiting = listed[id]
			h.log.Info("reverted a suspended session; confirming its claim cleared", "creator", h.owner, "session", id, "try", st.tries)
			continue
		}
		h.outcomes.WithLabelValues("reverted").Inc()
		h.log.Info("healed a wedged session", "creator", h.owner, "session", id, "try", st.tries)
	}
	var present map[healClaim]bool
	var presentErr error
	for id, st := range h.state {
		if _, ok := listed[id]; ok {
			continue
		}
		if st.awaiting != nil {
			// The wedged query also drops a claim when its sample is stale,
			// so confirm the clear against a fresh sample.
			if present == nil && presentErr == nil {
				if present, presentErr = h.present(ctx); presentErr != nil {
					errs = append(errs, presentErr)
				}
			}
			if presentErr != nil || stillHeld(present, id, st.awaiting) {
				continue // confirm on a later pass
			}
			h.outcomes.WithLabelValues("cleared_stale").Inc()
			h.log.Info("cleared the stale claim of a suspended session", "creator", h.owner, "session", id, "try", st.tries)
		}
		delete(h.state, id) // claim cleared: a new wedge starts a new schedule
	}
	h.wedged.Set(float64(mine))
	return errors.Join(errs...)
}

func stillHeld(present map[healClaim]bool, session string, executors []string) bool {
	for _, e := range executors {
		if present[healClaim{session, e}] {
			return true
		}
	}
	return false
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

// promClaims lists the wedged claims from Prometheus.
func promClaims(ctx context.Context) ([]healClaim, error) {
	rows, err := claimRows(ctx, wedgedClaimQuery())
	if err != nil {
		return nil, errors.New("wedged claim query failed")
	}
	var out []healClaim
	for _, row := range rows {
		if s := row["session"]; s != "" {
			out = append(out, healClaim{s, row["executor"]})
		}
	}
	return out, nil
}

// promPresent lists every claim in a fresh sample from Prometheus.
func promPresent(ctx context.Context) (map[healClaim]bool, error) {
	rows, err := claimRows(ctx, presentClaimQuery())
	if err != nil {
		return nil, errors.New("present claim query failed")
	}
	out := map[healClaim]bool{}
	fresh := false
	for _, row := range rows {
		if row["session"] == "" {
			fresh = true
			continue
		}
		out[healClaim{row["session"], row["executor"]}] = true
	}
	if !fresh {
		return nil, errors.New("claim sample is stale")
	}
	return out, nil
}

// startHealer runs the heal loop beside the creator's journal loop and serves
// its metrics on :9091 (scrape job factory-runbook-heal).
func startHealer(owner string, db *sql.DB, sessions *kagent.Sessions, source *kagent.TokenSource, log *slog.Logger) {
	reg := prometheus.NewRegistry()
	outcomes, wedged := newHealMetrics(owner, reg)
	h := &healer{
		owner:   owner,
		claims:  promClaims,
		present: promPresent,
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
