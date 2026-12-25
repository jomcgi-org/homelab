// invariant: FACT-12
package relay

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
)

const (
	ErrV2GrantDenied      = "v2_grant_denied"
	ErrV2GrantLimit       = "v2_grant_limit_exceeded"
	ErrV2GrantUnavailable = "v2_grant_unavailable"
)

// V2Grant holds the broker-visible fields returned by factory_v2.broker_lookup_grant.
type V2Grant struct {
	TurnID         string
	Role           string
	ModelAllowlist []string
	TaskPin        string
	State          string
	MaxConcurrency int
	MaxSpendMicros int64
}

// V2Reservation is the atomic decision returned by factory_v2.broker_reserve_call.
type V2Reservation struct {
	ID              string
	TurnID          string
	Allowed         bool
	Reason          string
	RemainingMicros int64
}

// V2GrantEnforcer integrates factory-broker with factory_v2 durable grants
// via SECURITY DEFINER functions (FACT-12). It limits the time of each of its
// calls to Postgres. It also owns each reservation until Postgres has closed it:
// after an error from ReserveCall or SettleCall the caller has nothing to undo.
type V2GrantEnforcer interface {
	LookupGrant(ctx context.Context, id actorjwt.Identity) (V2Grant, bool, error)
	ReserveCall(ctx context.Context, reservationID string, id actorjwt.Identity, provider, model string, estimatedMicros int64) (V2Reservation, error)
	SettleCall(ctx context.Context, reservationID string, actualMicros *int64, uncertain bool) error
	EstimateMicros(provider, model string, requestBytes int64) int64
	ActualMicros(provider, model string, u TokenUsage) int64
}

// V2UsageRecorder is an optional part of a V2GrantEnforcer that reports token
// counts with the spend. The guard calls it before SettleCall.
type V2UsageRecorder interface {
	RecordUsage(reservationID string, u TokenUsage)
}

func writeV2ReserveRejection(w http.ResponseWriter, reason string) outcome {
	switch reason {
	case "concurrency_exceeded", "budget_exceeded":
		w.Header().Set("Retry-After", "5")
		return writeError(w, http.StatusTooManyRequests, ErrV2GrantLimit, reason, nil)
	default:
		return writeError(w, http.StatusForbidden, ErrV2GrantDenied, reason, nil)
	}
}

// v2CallGuard tracks one reserved v2 provider call and settles it on exit.
type v2CallGuard struct {
	enforcer      V2GrantEnforcer
	reservationID string
	provider      string
	model         string
	estimated     int64
	logger        *slog.Logger

	dispatched    bool
	observer      *tokenObserver
	observedUsage *TokenUsage
	cleanZero     bool
	settled       bool
}

func newV2CallGuard(ctx context.Context, w http.ResponseWriter, enforcer V2GrantEnforcer, logger *slog.Logger, id actorjwt.Identity, provider, model string, estimated int64) (*v2CallGuard, outcome, bool) {
	if strings.TrimSpace(id.ActorUID) == "" {
		return nil, writeError(w, http.StatusForbidden, ErrV2GrantDenied, "missing_actor_uid", nil), false
	}
	resID := uuid.NewString()
	res, err := enforcer.ReserveCall(ctx, resID, id, provider, model, estimated)
	if err != nil {
		if logger != nil {
			logger.Error("v2 grant reserve failed", "provider", provider, "actor", id.Subject, "err", err)
		}
		w.Header().Set("Retry-After", "5")
		return nil, writeError(w, http.StatusServiceUnavailable, ErrV2GrantUnavailable, "v2_grant_unavailable", nil), false
	}
	if !res.Allowed {
		return nil, writeV2ReserveRejection(w, res.Reason), false
	}
	return &v2CallGuard{
		enforcer:      enforcer,
		reservationID: resID,
		provider:      provider,
		model:         model,
		estimated:     estimated,
		logger:        logger,
	}, outcome{}, true
}

func (g *v2CallGuard) settle(reqCtx context.Context) {
	if g == nil || g.settled {
		return
	}
	g.settled = true

	// Detach from request cancellation so client disconnects still settle
	// (recording uncertain spend conservatively in Postgres).
	ctx := context.WithoutCancel(reqCtx)

	var (
		actual    *int64
		uncertain bool
		used      *TokenUsage
	)
	switch {
	case !g.dispatched:
		// Call failed before reaching upstream provider: release reservation cleanly.
		actual = nil
		uncertain = false
	case g.observedUsage != nil:
		cost := g.enforcer.ActualMicros(g.provider, g.model, *g.observedUsage)
		actual = &cost
		uncertain = false
		used = g.observedUsage
	case g.cleanZero:
		zero := int64(0)
		actual = &zero
		uncertain = false
	default:
		// Dispatched upstream but completed without observed usage (network
		// error, timeout, client cancel, or truncated stream): mark uncertain
		// so estimated spend remains conservatively reserved until reconciled.
		actual = nil
		uncertain = true
		// The usage that the provider did report can cost more already.
		if u, ok := g.observer.reported(); ok {
			if cost := g.enforcer.ActualMicros(g.provider, g.model, u); cost > g.estimated {
				actual, uncertain, used = &cost, false, &u
			}
		}
	}
	if recorder, ok := g.enforcer.(V2UsageRecorder); ok && used != nil {
		recorder.RecordUsage(g.reservationID, *used)
	}

	if err := g.enforcer.SettleCall(ctx, g.reservationID, actual, uncertain); err != nil && g.logger != nil {
		g.logger.Warn("v2 grant settle failed", "reservation_id", g.reservationID, "uncertain", uncertain, "err", err)
	}
}
