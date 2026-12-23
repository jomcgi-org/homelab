// invariant: FACT-12
// Package v2grants connects factory-broker (as factory_broker_accounting) to
// the factory_v2 database using narrow SECURITY DEFINER functions for durable
// turn grants, model allowlists, task pins, and atomic concurrency/budget
// reservations that survive broker restarts.
package v2grants

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/lib/pq"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/broker/auth"
	"github.com/jomcgi/homelab/projects/factory/broker/relay"
)

const (
	// DefaultCallEstimateMicros is the conservative per-call spend reservation
	// in microdollars ($0.05) when no override is configured.
	DefaultCallEstimateMicros int64 = 50_000
	taskPinTimeout                  = 4 * time.Second
)

var commitID = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Store calls factory_v2.broker_* SECURITY DEFINER functions as
// factory_broker_accounting. It implements relay.V2GrantEnforcer. Open its DB
// with Open, which bounds the wait for Postgres.
type Store struct {
	DB                    *sql.DB
	DefaultEstimateMicros int64
	Logger                *slog.Logger

	mu       sync.Mutex
	running  int      // calls that hold a reservation
	ended    []ending // calls whose reservation is not closed yet, next try first
	retrying bool

	limit, firstRetry time.Duration // the constants when zero
}

// bound gives one statement its time limit.
func (s *Store) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, cmp.Or(s.limit, callLimit))
}

// LookupGrant resolves an active, unexpired v2 turn grant by
// (atespace, actor_uid, actor_name). Empty actor_uid always fails closed.
func (s *Store) LookupGrant(ctx context.Context, id actorjwt.Identity) (relay.V2Grant, bool, error) {
	if s == nil || s.DB == nil {
		return relay.V2Grant{}, false, errors.New("v2 grant store not configured")
	}
	if strings.TrimSpace(id.ActorUID) == "" || id.Atespace == "" || id.ActorName == "" {
		return relay.V2Grant{}, false, nil
	}
	ctx, cancel := s.bound(ctx)
	defer cancel()
	var g relay.V2Grant
	err := s.DB.QueryRowContext(ctx, `
		SELECT turn_id, role, model_allowlist, task_pin, state, max_concurrency, max_spend_micros
		FROM factory_v2.broker_lookup_grant($1, $2, $3)`,
		id.Atespace, id.ActorUID, id.ActorName,
	).Scan(&g.TurnID, &g.Role, pq.Array(&g.ModelAllowlist), &g.TaskPin, &g.State, &g.MaxConcurrency, &g.MaxSpendMicros)
	if errors.Is(err, sql.ErrNoRows) {
		return relay.V2Grant{}, false, nil
	}
	if err != nil {
		return relay.V2Grant{}, false, err
	}
	if g.ModelAllowlist == nil {
		g.ModelAllowlist = []string{}
	}
	return g, true, nil
}

// ReserveCall atomically checks grant state, model allowlist, concurrency, and
// spend budget and records a durable reservation before dialing upstream. After
// an error it releases in the background what Postgres may have reserved.
func (s *Store) ReserveCall(ctx context.Context, reservationID string, id actorjwt.Identity, provider, model string, estimatedMicros int64) (relay.V2Reservation, error) {
	if s == nil || s.DB == nil {
		return relay.V2Reservation{}, errors.New("v2 grant store not configured")
	}
	if strings.TrimSpace(id.ActorUID) == "" {
		return relay.V2Reservation{ID: reservationID, Allowed: false, Reason: "missing_actor_uid"}, nil
	}
	ctx, cancel := s.bound(ctx)
	defer cancel()
	// The caller has left before anything went to Postgres.
	if err := ctx.Err(); err != nil {
		return relay.V2Reservation{}, err
	}
	var res relay.V2Reservation
	res.ID = reservationID
	s.track(1)
	err := s.DB.QueryRowContext(ctx, `
		SELECT allowed, reason, turn_id, remaining_micros
		FROM factory_v2.broker_reserve_call($1, $2, $3, $4, $5, $6, $7)`,
		reservationID, id.Atespace, id.ActorUID, id.ActorName, provider, model, estimatedMicros,
	).Scan(&res.Allowed, &res.Reason, &res.TurnID, &res.RemainingMicros)
	if err != nil {
		// Postgres ends a statement with its own error. After any other error
		// it can still make the reservation.
		var answer *pq.Error
		s.closeLater(ending{reservationID: reservationID, unanswered: !errors.As(err, &answer)})
		return relay.V2Reservation{}, err
	}
	if !res.Allowed {
		s.track(-1)
	}
	return res, nil
}

// SettleCall transitions a reservation to settled, released, or uncertain.
// When uncertain is true, active_calls is decremented while estimated spend
// stays conservatively reserved in Postgres until reconciled. After an error it
// settles again in the background.
func (s *Store) SettleCall(ctx context.Context, reservationID string, actualMicros *int64, uncertain bool) error {
	if s == nil || s.DB == nil {
		return errors.New("v2 grant store not configured")
	}
	end := ending{reservationID: reservationID, uncertain: uncertain}
	if actualMicros != nil {
		end.actual = sql.NullInt64{Int64: *actualMicros, Valid: true}
	}
	if _, err := s.close(ctx, end); err != nil {
		s.closeLater(end)
		return err
	}
	s.track(-1)
	return nil
}

// EstimateMicros returns the conservative microdollar estimate to reserve
// before dispatching a provider call.
func (s *Store) EstimateMicros(_ string, _ string, requestBytes int64) int64 {
	if s != nil && s.DefaultEstimateMicros > 0 {
		return s.DefaultEstimateMicros
	}
	est := DefaultCallEstimateMicros
	if requestBytes > 0 {
		// About 4 bytes per token and $3 per million input tokens, which is
		// 3 microdollars per token.
		est += requestBytes / 4 * 3
	}
	return est
}

// ActualMicros converts observed token counts into conservative microdollars.
func (s *Store) ActualMicros(_ string, _ string, u relay.TokenUsage) int64 {
	uncached := u.Input - u.CachedInput
	if uncached < 0 {
		uncached = 0
	}
	// Conservative blended rate: $3/M uncached input, $0.30/M cached input, $15/M output.
	// The factors are in thousandths of a microdollar per token.
	micros := (uncached*3000 + u.CachedInput*300 + u.Output*15000) / 1000
	if micros == 0 && (u.Input > 0 || u.Output > 0) {
		return 1
	}
	if micros < 0 {
		return 0
	}
	return micros
}

// TaskPinHandler serves GET /v1/task-analysis-pin for both v2 actors (resolving
// task_pin from factory_v2.broker_lookup_grant) and legacy session-* actors
// (delegating to legacy when non-nil).
func TaskPinHandler(verifier relay.Verifier, grants relay.V2GrantEnforcer, legacy http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.URL.RawQuery != "" || r.ContentLength != 0 {
			http.Error(w, "unexpected request parameters", http.StatusBadRequest)
			return
		}
		raw, ok := auth.BearerToken(r)
		if !ok || len(r.Header.Values("Authorization")) != 1 {
			http.Error(w, "actor token required", http.StatusUnauthorized)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), taskPinTimeout)
		defer cancel()
		id, err := verifier.Verify(ctx, raw)
		if err != nil {
			http.Error(w, "actor token rejected", http.StatusUnauthorized)
			return
		}
		if id.SessionID() != "" {
			if legacy != nil {
				legacy.ServeHTTP(w, r)
				return
			}
			http.Error(w, "task pin unavailable", http.StatusForbidden)
			return
		}
		if grants == nil {
			http.Error(w, "task pin unavailable", http.StatusForbidden)
			return
		}
		if strings.TrimSpace(id.ActorUID) == "" {
			http.Error(w, "actor uid required", http.StatusForbidden)
			return
		}
		g, found, err := grants.LookupGrant(ctx, id)
		if err != nil {
			http.Error(w, "task pin unavailable", http.StatusServiceUnavailable)
			return
		}
		if !found || g.TaskPin == "" {
			http.Error(w, "task pin not found", http.StatusNotFound)
			return
		}
		if !commitID.MatchString(g.TaskPin) {
			http.Error(w, "task pin unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"main_sha": g.TaskPin})
	})
}
