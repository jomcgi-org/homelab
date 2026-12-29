package main

import (
	"slices"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// refusal is the limit that refused a call. The caller gets ResourceExhausted
// without the reason. The log and broker_meter_refusals_total have it.
type refusal string

const (
	// refusedBudget is an empty or missing account of a tenant or an atespace.
	// It stops every caller of that scope.
	refusedBudget refusal = "budget_account"
	// The other accounts belong to one user, or to one feature or work item.
	refusedUserAccount refusal = "user_account"
	refusedEnvelope    refusal = "envelope"
	refusedTokenCap    refusal = "token_cap"
	refusedOther       refusal = "other"
)

// grantRefusals are the reasons of broker_reserve_call. All of them concern one
// turn.
var grantRefusals = []refusal{
	"grant_not_found", "grant_revoked", "grant_expired", "grant_inactive", "model_not_allowed",
	"concurrency_exceeded", "budget_exceeded", "reservation_conflict", "invalid_request",
}

var refusals = append([]refusal{refusedBudget, refusedUserAccount, refusedEnvelope, refusedTokenCap, refusedOther}, grantRefusals...)

func (r refusal) Error() string { return "grant unavailable: " + string(r) }

func (r refusal) GRPCStatus() *status.Status {
	return status.New(codes.ResourceExhausted, "grant unavailable")
}

// refusedGrant keeps the reasons bounded, because they become a metric label.
func refusedGrant(reason string) refusal {
	if r := refusal(reason); slices.Contains(grantRefusals, r) {
		return r
	}
	return refusedOther
}

func refusedAccount(path string) refusal {
	switch {
	case strings.HasSuffix(path, "/factory-pool") || strings.Contains(path, "/factory-pool/"):
		return refusedEnvelope
	case strings.Contains(path, "/user="):
		return refusedUserAccount
	}
	return refusedBudget
}
