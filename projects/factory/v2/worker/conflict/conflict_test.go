package conflict_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
)

func TestIsConflict(t *testing.T) {
	cErr := conflict.WrapHTTPStatus(http.StatusConflict, "itsaplan", "revision mismatch")
	if !conflict.IsConflict(cErr) {
		t.Fatalf("expected IsConflict=true for 409 error, got false: %v", cErr)
	}
	wrapped := fmt.Errorf("upsert gate: %w", cErr)
	if !conflict.IsConflict(wrapped) {
		t.Fatalf("expected IsConflict=true for wrapped 409 error")
	}

	retryable := conflict.WrapHTTPStatus(http.StatusServiceUnavailable, "factory-artifacts", "upstream busy")
	if retryable == nil || conflict.IsConflict(retryable) {
		t.Fatalf("expected retryable non-conflict error for 503, got %v", retryable)
	}

	missing := conflict.WrapHTTPStatus(http.StatusNotFound, "factory-artifacts", "blob_not_found")
	if !errors.Is(missing, conflict.ErrNotFound) || errors.Is(retryable, conflict.ErrNotFound) || errors.Is(cErr, conflict.ErrNotFound) {
		t.Fatalf("expected ErrNotFound only for 404, got %v, %v and %v", missing, retryable, cErr)
	}
	forbidden := conflict.WrapHTTPStatus(http.StatusForbidden, "itsaplan", "cannot create labels")
	if !errors.Is(forbidden, conflict.ErrForbidden) || errors.Is(missing, conflict.ErrForbidden) || errors.Is(forbidden, conflict.ErrRefused) {
		t.Fatalf("expected ErrForbidden (not ErrRefused) only for 403, got %v", forbidden)
	}
	for status, refused := range map[int]bool{
		http.StatusBadRequest: true, http.StatusNotFound: true, http.StatusUnprocessableEntity: true,
		// A new token or a later try can end these.
		http.StatusUnauthorized: false, http.StatusForbidden: false, http.StatusTooManyRequests: false, http.StatusBadGateway: false,
	} {
		if err := conflict.WrapHTTPStatus(status, "github", ""); errors.Is(err, conflict.ErrRefused) != refused {
			t.Errorf("HTTP %d: refused = %t, want %t", status, !refused, refused)
		}
	}

	if okErr := conflict.WrapHTTPStatus(http.StatusOK, "itsaplan", ""); okErr != nil {
		t.Fatalf("expected nil for 200, got %v", okErr)
	}
	if conflict.IsConflict(nil) {
		t.Error("expected IsConflict(nil) == false")
	}
	if conflict.IsConflict(errors.New("plain error")) {
		t.Error("expected IsConflict(plain) == false")
	}
	// A retryable ApplicationError with the same type must NOT satisfy IsConflict.
	retryableApp := temporal.NewApplicationError("Conflict", conflict.ErrorTypeConflict)
	if conflict.IsConflict(retryableApp) {
		t.Error("expected retryable ApplicationError to return IsConflict=false")
	}
}

func TestConflictErrorIsNotRetriedByTemporal(t *testing.T) {
	var attempts atomic.Int32
	activityFn := func(_ context.Context) error {
		attempts.Add(1)
		return conflict.WrapHTTPStatus(http.StatusConflict, "factory-artifacts", "digest mismatch on turn_id")
	}
	workflowFn := func(ctx workflow.Context) error {
		ao := workflow.ActivityOptions{
			StartToCloseTimeout: 10 * time.Second,
			RetryPolicy: &temporal.RetryPolicy{
				InitialInterval: time.Millisecond,
				MaximumAttempts: 5,
			},
		}
		return workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, ao), activityFn).Get(ctx, nil)
	}

	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.RegisterWorkflow(workflowFn)
	env.RegisterActivity(activityFn)
	env.ExecuteWorkflow(workflowFn)

	if !env.IsWorkflowCompleted() {
		t.Fatal("expected workflow to complete")
	}
	err := env.GetWorkflowError()
	if err == nil {
		t.Fatal("expected workflow error on 409 Conflict")
	}
	if !conflict.IsConflict(err) {
		t.Fatalf("expected workflow error to unwrap as IsConflict, got %v", err)
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("expected exactly 1 activity attempt (non-retryable 409), got %d", got)
	}
}
