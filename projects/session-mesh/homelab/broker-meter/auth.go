package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"

	meshv1 "github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type credential struct {
	Role   string `json:"role"`
	Holder string `json:"holder_id"`
	Token  string `json:"token"`
}

type principal struct{ role, holder string }

type callers struct {
	local  bool
	tokens map[[32]byte]principal
}

func (a *callers) configure(creds []credential) error {
	a.tokens = make(map[[32]byte]principal)
	for _, c := range creds {
		key := sha256.Sum256([]byte(c.Token))
		if _, exists := a.tokens[key]; exists || c.Token == "" || strings.ContainsAny(c.Token, " \t\r\n") {
			return errors.New("invalid service credential")
		}
		switch c.Role {
		case "broker":
			if !opaque(c.Holder) {
				return errors.New("broker credential requires a holder ID")
			}
		case "recovery", "infra", "turn":
			if c.Holder != "" {
				return errors.New("only brokers have holder IDs")
			}
		default:
			return errors.New("unknown meter service role")
		}
		a.tokens[key] = principal{c.Role, c.Holder}
	}
	if len(a.tokens) == 0 && !a.local {
		return errors.New("meter service credentials required")
	}
	return nil
}

var denied = status.Error(codes.PermissionDenied, "meter caller cannot perform this operation")

func (a callers) authenticate(ctx context.Context) (principal, error) {
	if a.local {
		return principal{role: "local"}, nil
	}
	values := metadata.ValueFromIncomingContext(ctx, "authorization")
	if len(values) == 1 {
		if raw, ok := strings.CutPrefix(values[0], "Bearer "); ok {
			if p, found := a.tokens[sha256.Sum256([]byte(raw))]; found {
				return p, nil
			}
		}
	}
	return principal{}, status.Error(codes.Unauthenticated, "meter service credential required")
}

func (p principal) owns(holder string) bool {
	return p.role == "local" || (p.role == "broker" && p.holder == holder)
}

func (p principal) emits(e *meshv1.UsageEvent, settling bool) bool {
	// Only Settle verifies a durable attempt, holder and signed attribution.
	if e.GetTokens() != nil && !settling {
		return false
	}
	switch p.role {
	case "local":
		return true
	case "broker", "recovery":
		return e.GetTokens() != nil
	case "turn":
		return e.GetTurn() != nil
	case "infra":
		return e.GetInfra() != nil
	}
	return false
}
