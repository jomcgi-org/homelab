package main

import (
	"context"
	"errors"
	"fmt"

	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

type liveTreasuryClient struct{ Temporal workflowStarter }

func (c *liveTreasuryClient) update(ctx context.Context, binding, name string, in, out any) error {
	u, ok := c.Temporal.(workflowUpdater)
	if !ok {
		return errors.New("the Temporal client cannot update Treasury")
	}
	// Let Temporal assign a fresh update ID. It also caches failed updates.
	// Treasury deduplicates completed decisions by the request key.
	id := workflows.TreasuryWorkflowID(binding)
	h, err := u.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{WorkflowID: id, UpdateID: "", UpdateName: name, Args: []any{in}, WaitForStage: client.WorkflowUpdateStageCompleted})
	if err == nil {
		err = h.Get(ctx, out)
	}
	var missing *serviceerror.NotFound
	if errors.As(err, &missing) {
		return author.ErrTreasuryNotRunning
	}
	if err != nil {
		return fmt.Errorf("update %s: %w", id, err)
	}
	return nil
}

func (c *liveTreasuryClient) RequestFunds(ctx context.Context, binding string, in author.TreasuryFundsRequest) (out author.TreasuryFundsResponse, err error) {
	err = c.update(ctx, binding, workflows.UpdateTreasuryRequestFunds, in, &out)
	return
}

func (c *liveTreasuryClient) QueryPacing(ctx context.Context, binding string, in author.TreasuryPacingRequest) (out author.TreasuryPacingResponse, err error) {
	// Each read needs a fresh update ID so Temporal recomputes the projection.
	err = c.update(ctx, binding, workflows.UpdateTreasuryQueryPacing, in, &out)
	return
}

func reconcileTreasuryWorkflow(ctx context.Context, temporal workflowStarter, cfg roles.Config) error {
	if cfg.Role != roles.RoleAuthorRunner {
		return nil
	}
	id := workflows.TreasuryWorkflowID("homelab")
	if !cfg.FactoryOrchestratorEnabled {
		return signalOpen(ctx, temporal, id, workflows.SignalTreasuryStop, struct{}{})
	}
	_, err := startOnce(ctx, temporal, id, "", workflows.TreasuryWorkflow, workflows.TreasuryInput{Binding: "homelab", Project: defaultHomeProject, BudgetEnabled: true})
	return err
}
