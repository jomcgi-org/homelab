package broker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
)

// ActorVerifier checks a Substrate actor JWT.
type ActorVerifier interface {
	Verify(ctx context.Context, raw string) (actorjwt.Identity, error)
}

// ActorAuth configures who may use the actor listener.
type ActorAuth struct {
	Issuer    string
	Audience  string
	CAFile    string
	Atespaces []string
	Logger    *slog.Logger
}

// NewActorVerifier refuses an incomplete configuration, so a broker with an
// actor listener never starts without its access rules.
func NewActorVerifier(auth ActorAuth) (*actorjwt.Verifier, error) {
	issuer, err := url.Parse(auth.Issuer)
	if err != nil || issuer.Scheme != "https" || issuer.Host == "" {
		return nil, errors.New("roam-broker: the actor JWT issuer must be an https URL")
	}
	if strings.TrimSpace(auth.Audience) == "" {
		return nil, errors.New("roam-broker: the actor JWT audience is required")
	}
	if err := checkAtespaces(auth.Atespaces); err != nil {
		return nil, err
	}
	verifier, err := actorjwt.New(actorjwt.Options{
		Issuer:           auth.Issuer,
		Audience:         auth.Audience,
		CAFile:           auth.CAFile,
		AllowedAtespaces: auth.Atespaces,
		RequireActorUID:  true,
		Logger:           auth.Logger,
	})
	if err != nil {
		return nil, fmt.Errorf("roam-broker: %w", err)
	}
	return verifier, nil
}

func checkAtespaces(atespaces []string) error {
	if len(atespaces) == 0 {
		return errors.New("roam-broker: at least one actor atespace is required")
	}
	for _, a := range atespaces {
		if a == "" || strings.TrimSpace(a) != a {
			return fmt.Errorf("roam-broker: invalid actor atespace %q", a)
		}
	}
	return nil
}

// ActorHandler serves OpenRouter Messages calls from Substrate actors. It has
// no other route: Roam's MCP proxy, model list and chat completions stay on
// DataHandler.
func (b *Broker) ActorHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		refuse := func(status int, code string, attrs ...any) {
			writeJSONError(w, status, code)
			b.logCall(r, "", status, start, attrs...)
		}
		// A present header is enough: an empty Origin also comes from no actor.
		if len(r.Header.Values("Origin")) != 0 {
			refuse(http.StatusForbidden, "origin_forbidden")
			return
		}
		if r.Method != http.MethodPost || (r.URL.Path != "/api/v1/v1/messages" && r.URL.Path != "/api/v1/messages") {
			refuse(http.StatusNotFound, "not_found")
			return
		}
		id, err := b.verifyActor(r)
		if err != nil {
			status, code := http.StatusUnauthorized, "unauthorized"
			reason := "missing"
			if rejected, ok := errors.AsType[*actorjwt.Error](err); ok {
				reason = rejected.Reason
			}
			switch reason {
			case actorjwt.ReasonAtespace:
				status, code = http.StatusForbidden, "atespace_forbidden"
			case actorjwt.ReasonKeysUnavailable:
				status, code = http.StatusServiceUnavailable, "actor_keys_unavailable"
			}
			refuse(status, code, "reason", reason)
			return
		}
		var payer *charge
		if b.actorMeter != nil {
			var ok bool
			if payer, ok = b.actorMeter.chargeFor(r, id); !ok {
				refuse(http.StatusUnauthorized, "missing_charge_handle", "actor_uid", id.ActorUID)
				return
			}
		}
		model, status := b.handleInference(w, r, "/v1/messages", true, b.actorSlots, payer)
		b.logCall(r, model, status, start, "actor", id.Atespace+"/"+id.ActorName, "actor_uid", id.ActorUID)
	})
}

func (b *Broker) verifyActor(r *http.Request) (actorjwt.Identity, error) {
	if b.actorVerifier == nil {
		return actorjwt.Identity{}, errors.New("no actor verifier")
	}
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return actorjwt.Identity{}, errors.New("one Authorization header is required")
	}
	scheme, token, _ := strings.Cut(values[0], " ")
	if !strings.EqualFold(scheme, "Bearer") || token == "" {
		return actorjwt.Identity{}, errors.New("a bearer token is required")
	}
	id, err := b.actorVerifier.Verify(r.Context(), token)
	if err != nil {
		return actorjwt.Identity{}, err
	}
	if !slices.Contains(b.actorAtespaces, id.Atespace) {
		return actorjwt.Identity{}, &actorjwt.Error{Reason: actorjwt.ReasonAtespace}
	}
	return id, nil
}
