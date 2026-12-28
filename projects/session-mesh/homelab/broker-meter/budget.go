package main

import (
	"context"
	"math"
	"regexp"
	"strings"
	"time"

	meshv1 "github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// The operations of factory_v2.mesh_meter_move_budget.
const (
	opAllocate = "allocate"
	opTransfer = "transfer"
	opReclaim  = "reclaim"
)

const maxReason = 1024

var (
	invalidBudget  = status.Error(codes.InvalidArgument, "invalid budget request")
	unknownAccount = status.Error(codes.NotFound, "unknown budget account")
	overdrawn      = status.Error(codes.ResourceExhausted, "not enough available budget")
	accountPath    = regexp.MustCompile("^tenant=[a-zA-Z0-9_.=/-]+$")
)

// budgetMove is one request of a move. A reclaim takes all free units, so it
// has no units of its own.
type budgetMove struct {
	op, requestID, from, to string
	units                   int64
	reason, caller          string
}

// budgetReceipt is the part of the audit record that a response needs.
type budgetReceipt struct {
	Amount int64          `json:"amount"`
	From   accountBalance `json:"from"`
	To     accountBalance `json:"to"`
}

type accountBalance struct {
	Path        string    `json:"path"`
	Funded      int64     `json:"funded"`
	Used        int64     `json:"used"`
	Allocated   int64     `json:"allocated"`
	DailyBudget int64     `json:"daily_budget"`
	RefilledAt  time.Time `json:"refilled_at"`
}

func (a accountBalance) proto() *meshv1.AccountBalance {
	return &meshv1.AccountBalance{
		Path: a.Path, Funded: uint64(a.Funded), Used: uint64(a.Used), Allocated: uint64(a.Allocated),
		Available: uint64(a.Funded - a.Used - a.Allocated), DailyBudget: uint64(a.DailyBudget),
		RefilledAt: timestamppb.New(a.RefilledAt),
	}
}

// envelopePath is the root of the budget tree of a tenant. The SQL function
// moves units only inside this tree.
func envelopePath(tenant string) string { return "tenant=" + tenant + "/factory-pool" }

// budgetCaller admits only the role that applies budget decisions. A broker can
// spend, but it cannot fund itself.
func (b *bridge) budgetCaller(ctx context.Context) (string, error) {
	p, err := b.auth.authenticate(ctx)
	if err != nil {
		return "", err
	}
	switch p.role {
	case "local":
		return p.role, nil
	case "budget":
		return p.role + "/" + p.holder, nil
	}
	return "", denied
}

func (b *bridge) move(ctx context.Context, m budgetMove, units uint64) (budgetReceipt, error) {
	var out budgetReceipt
	caller, err := b.budgetCaller(ctx)
	if err != nil {
		return out, err
	}
	// The SQL function checks the paths and the relation between them.
	if !opaque(m.requestID) || !validAccount(m.from) || !validAccount(m.to) || strings.TrimSpace(m.reason) == "" ||
		len(m.reason) > maxReason || strings.ContainsRune(m.reason, 0) ||
		m.op != opReclaim && (units == 0 || units > math.MaxInt64) {
		return out, invalidBudget
	}
	m.units, m.caller = int64(units), caller
	err = b.store.update(ctx, func(tx ledgerTx) error {
		var err error
		out, err = tx.move(m)
		return err
	})
	return out, err
}

func validAccount(path string) bool { return len(path) <= 1024 && accountPath.MatchString(path) }

func (b *bridge) Allocate(ctx context.Context, q *meshv1.AllocateRequest) (*meshv1.AllocateResponse, error) {
	r, err := b.move(ctx, budgetMove{
		op: opAllocate, requestID: q.GetRequestId(), from: q.GetParentPath(), to: q.GetChildPath(), reason: q.GetReason(),
	}, q.GetAmountUnits())
	if err != nil {
		return nil, err
	}
	return &meshv1.AllocateResponse{Parent: r.From.proto(), Child: r.To.proto()}, nil
}

func (b *bridge) Transfer(ctx context.Context, q *meshv1.TransferRequest) (*meshv1.TransferResponse, error) {
	r, err := b.move(ctx, budgetMove{
		op: opTransfer, requestID: q.GetRequestId(), from: q.GetFromPath(), to: q.GetToPath(), reason: q.GetReason(),
	}, q.GetAmountUnits())
	if err != nil {
		return nil, err
	}
	return &meshv1.TransferResponse{Source: r.From.proto(), Destination: r.To.proto()}, nil
}

func (b *bridge) Reclaim(ctx context.Context, q *meshv1.ReclaimRequest) (*meshv1.ReclaimResponse, error) {
	r, err := b.move(ctx, budgetMove{
		op: opReclaim, requestID: q.GetRequestId(), from: q.GetChildPath(), to: q.GetParentPath(), reason: q.GetReason(),
	}, 0)
	if err != nil {
		return nil, err
	}
	return &meshv1.ReclaimResponse{ReclaimedUnits: uint64(r.Amount), Child: r.From.proto(), Parent: r.To.proto()}, nil
}

func (b *bridge) GetBalance(ctx context.Context, q *meshv1.GetBalanceRequest) (*meshv1.GetBalanceResponse, error) {
	if _, err := b.budgetCaller(ctx); err != nil {
		return nil, err
	}
	if !validAccount(q.GetPath()) {
		return nil, invalidBudget
	}
	var a accountBalance
	err := b.store.update(ctx, func(tx ledgerTx) error {
		var found bool
		var err error
		if a, found, err = tx.balance(q.Path); err != nil {
			return err
		}
		if !found {
			return unknownAccount
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &meshv1.GetBalanceResponse{Balance: a.proto()}, nil
}
