package main

import (
	"context"
	"errors"
	"testing"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

func TestReconcileTreasury(t *testing.T) {
	cfg := roles.Config{Role: roles.RoleAuthorRunner, FactoryOrchestratorEnabled: true}
	f := &fakeRunReader{}
	reconcile := func() {
		t.Helper()
		if err := reconcileTreasuryWorkflow(t.Context(), f, cfg); err != nil {
			t.Fatal(err)
		}
	}
	reconcile()
	if len(f.started) != 1 || f.started[0] != "treasury/homelab" {
		t.Fatalf("starts %v", f.started)
	}
	if in := f.lastIn.(workflows.TreasuryInput); !in.BudgetEnabled || in.Binding != "homelab" || in.Project != "HOME" {
		t.Fatalf("input %+v", in)
	}
	f.info = run(t, enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, "")
	reconcile()
	cfg.FactoryOrchestratorEnabled = false
	reconcile()
	cfg.Role = roles.RoleAuthorApply
	reconcile()
	if len(f.started) != 1 || len(f.stops) != 2 || f.stops[0] != workflows.SignalTreasuryStop {
		t.Fatalf("starts %v, stops %v", f.started, f.stops)
	}
}

type treasuryTemporal struct {
	fakeRunReader
	opts        client.UpdateWorkflowOptions
	err, getErr error
}
type treasuryHandle struct {
	client.WorkflowUpdateHandle
	err error
}

func (f *treasuryTemporal) UpdateWorkflow(_ context.Context, in client.UpdateWorkflowOptions) (client.WorkflowUpdateHandle, error) {
	f.opts = in
	return treasuryHandle{err: f.getErr}, f.err
}

func (h treasuryHandle) Get(_ context.Context, out any) error {
	switch r := out.(type) {
	case *author.TreasuryPacingResponse:
		r.Pacing.Mode = author.PacingNormal
	case *author.TreasuryFundsResponse:
		r.Approved = true
	}
	return h.err
}

func TestLiveTreasury(t *testing.T) {
	f := &treasuryTemporal{}
	c := &liveTreasuryClient{Temporal: f}
	req := author.TreasuryFundsRequest{IdempotencyKey: "run"}
	res, err := c.RequestFunds(t.Context(), "homelab", req)
	if err != nil || !res.Approved || f.opts.WorkflowID != "treasury/homelab" || f.opts.UpdateID != "" || f.opts.UpdateName != workflows.UpdateTreasuryRequestFunds || f.opts.WaitForStage != client.WorkflowUpdateStageCompleted || f.opts.Args[0] != req {
		t.Fatalf("funds %+v, %+v, %v", res, f.opts, err)
	}
	query := author.TreasuryPacingRequest{Tool: "codex"}
	r, err := c.QueryPacing(t.Context(), "homelab", query)
	if err != nil || r.Pacing.Mode != author.PacingNormal || f.opts.UpdateID != "" || f.opts.UpdateName != workflows.UpdateTreasuryQueryPacing || f.opts.Args[0] != query {
		t.Fatalf("pacing %+v, %+v, %v", r, f.opts, err)
	}
	f.err = serviceerror.NewNotFound("not started")
	if _, err = c.QueryPacing(t.Context(), "homelab", query); !errors.Is(err, author.ErrTreasuryNotRunning) {
		t.Fatal(err)
	}
	f.getErr, f.err = f.err, nil
	if _, err = c.RequestFunds(t.Context(), "homelab", req); !errors.Is(err, author.ErrTreasuryNotRunning) {
		t.Fatal(err)
	}
	f.getErr = errors.New("outage")
	if _, err = c.QueryPacing(t.Context(), "homelab", query); !errors.Is(err, f.getErr) {
		t.Fatal(err)
	}
}

func TestLiveTreasuryRetriesWithFreshUpdateID(t *testing.T) {
	f := &treasuryTemporal{getErr: errors.New("InspectTreasury failed")}
	c := &liveTreasuryClient{Temporal: f}
	req := author.TreasuryFundsRequest{
		Consumer: "factory-orchestrator", TargetPool: author.PoolKey, Units: 10, IdempotencyKey: "escalation-key",
	}
	for i := range 3 {
		got, err := c.RequestFunds(t.Context(), "homelab", req)
		if f.opts.UpdateID != "" || f.opts.Args[0] != req {
			t.Fatalf("attempt %d: %+v", i, f.opts)
		}
		if i == 0 {
			if !errors.Is(err, f.getErr) {
				t.Fatalf("first attempt: %v", err)
			}
			f.getErr = nil
		} else if err != nil || !got.Approved {
			t.Fatalf("attempt %d: %+v, %v", i, got, err)
		}
	}
}
