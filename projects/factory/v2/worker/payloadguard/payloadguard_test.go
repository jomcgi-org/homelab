package payloadguard_test

import (
	"context"
	"strings"
	"testing"
	"time"

	commonpb "go.temporal.io/api/common/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/payloadguard"
)

func TestValidatePayloadsSizeBoundary(t *testing.T) {
	exact := &commonpb.Payload{Data: make([]byte, payloadguard.MaxPayloadBytes)}
	if err := payloadguard.ValidatePayloads([]*commonpb.Payload{exact}); err != nil {
		t.Fatalf("exact 16 KiB payload should be accepted: %v", err)
	}

	over := &commonpb.Payload{Data: make([]byte, payloadguard.MaxPayloadBytes+1)}
	if err := payloadguard.ValidatePayloads([]*commonpb.Payload{over}); err == nil {
		t.Fatal("16 KiB + 1 byte payload must be rejected")
	}

	// Two 9 KiB payloads exceed aggregate 16 KiB cap.
	halfA := &commonpb.Payload{Data: make([]byte, 9000)}
	halfB := &commonpb.Payload{Data: make([]byte, 9000)}
	if err := payloadguard.ValidatePayloads([]*commonpb.Payload{halfA, halfB}); err == nil {
		t.Fatal("aggregate payloads exceeding 16 KiB must be rejected")
	}
}

func TestValidatePayloadsForbiddenKeys(t *testing.T) {
	forbidden := []string{"prompt", "raw_prompt", "diff", "raw_diff", "transcript", "raw_transcript", "PROMPT", "Raw_Diff"}
	for _, key := range forbidden {
		// Top-level key
		top := map[string]any{key: "value", "turn_id": "t-1"}
		if err := payloadguard.ValidateValues(nil, top); err == nil {
			t.Errorf("expected top-level key %q to be rejected", key)
		}
		// Nested object key
		nested := map[string]any{"meta": map[string]any{"inner": map[string]any{key: "value"}}}
		if err := payloadguard.ValidateValues(nil, nested); err == nil {
			t.Errorf("expected nested key %q to be rejected", key)
		}
		// Array-nested object key
		inArray := map[string]any{"items": []any{map[string]any{"ok": true}, map[string]any{key: "value"}}}
		if err := payloadguard.ValidateValues(nil, inArray); err == nil {
			t.Errorf("expected array-nested key %q to be rejected", key)
		}
	}

	// Compact safe receipt passes.
	safe := map[string]any{
		"turn_id":          "turn-001",
		"manifest_sha256":  "abc123",
		"artifact_key":     "v2/runs/hash/0001-turn-001/manifest.json",
		"prompt_sha256":    "deadbeef",
		"transcript_bytes": 4096,
	}
	if err := payloadguard.ValidateValues(nil, safe); err != nil {
		t.Fatalf("expected compact safe payload to pass: %v", err)
	}
}

func TestGuardedDataConverterEncodeAndDecode(t *testing.T) {
	dc := payloadguard.NewGuardedDataConverter(nil)

	if _, err := dc.ToPayloads(map[string]any{"turn_id": "ok"}); err != nil {
		t.Fatalf("ToPayloads safe: %v", err)
	}
	if _, err := dc.ToPayloads(map[string]any{"raw_prompt": "secret"}); err == nil {
		t.Fatal("expected ToPayloads to reject forbidden key")
	}
	if _, err := dc.ToPayloads(strings.Repeat("a", payloadguard.MaxPayloadBytes+10)); err == nil {
		t.Fatal("expected ToPayloads to reject >16 KiB string")
	}

	// Simulate an unguarded caller producing a forbidden payload and verify Decode rejects it.
	rawDC := converter.GetDefaultDataConverter()
	badPayloads, err := rawDC.ToPayloads(map[string]any{"nested": map[string]any{"transcript": "lines"}})
	if err != nil {
		t.Fatalf("raw ToPayloads: %v", err)
	}
	var out map[string]any
	if err := dc.FromPayloads(badPayloads, &out); err == nil {
		t.Fatal("expected guarded FromPayloads to reject forbidden key on decode")
	}
}

type noopClientOutbound struct {
	interceptor.ClientOutboundInterceptorBase
	called int
}

func (n *noopClientOutbound) ExecuteWorkflow(context.Context, *interceptor.ClientExecuteWorkflowInput) (client.WorkflowRun, error) {
	n.called++
	return nil, nil
}

func (n *noopClientOutbound) SignalWorkflow(context.Context, *interceptor.ClientSignalWorkflowInput) error {
	n.called++
	return nil
}

func (n *noopClientOutbound) SignalWithStartWorkflow(context.Context, *interceptor.ClientSignalWithStartWorkflowInput) (client.WorkflowRun, error) {
	n.called++
	return nil, nil
}

func TestClientOutboundInterceptor(t *testing.T) {
	guard := payloadguard.NewInterceptor(nil)
	next := &noopClientOutbound{}
	outbound := guard.InterceptClient(next)

	// Allowed call reaches next.
	if _, err := outbound.ExecuteWorkflow(context.Background(), &interceptor.ClientExecuteWorkflowInput{
		Args: []any{map[string]any{"turn_id": "1"}},
	}); err != nil {
		t.Fatalf("allowed ExecuteWorkflow failed: %v", err)
	}
	if next.called != 1 {
		t.Fatalf("expected next.called=1, got %d", next.called)
	}

	// Forbidden key blocked before reaching next.
	if _, err := outbound.ExecuteWorkflow(context.Background(), &interceptor.ClientExecuteWorkflowInput{
		Args: []any{map[string]any{"diff": "--- a\n+++ b"}},
	}); err == nil {
		t.Fatal("expected ExecuteWorkflow with diff key to fail")
	}
	if next.called != 1 {
		t.Fatalf("expected blocked ExecuteWorkflow not to reach next, called=%d", next.called)
	}

	// Oversized signal blocked before reaching next.
	if err := outbound.SignalWorkflow(context.Background(), &interceptor.ClientSignalWorkflowInput{
		SignalName: "update",
		Arg:        strings.Repeat("x", payloadguard.MaxPayloadBytes+1),
	}); err == nil {
		t.Fatal("expected oversized SignalWorkflow to fail")
	}
	if next.called != 1 {
		t.Fatalf("expected blocked SignalWorkflow not to reach next, called=%d", next.called)
	}

	// Forbidden signal arg on SignalWithStartWorkflow blocked.
	if _, err := outbound.SignalWithStartWorkflow(context.Background(), &interceptor.ClientSignalWithStartWorkflowInput{
		SignalName: "webhook",
		SignalArg:  map[string]any{"raw_transcript": "text"},
		Args:       []any{map[string]any{"id": "ok"}},
	}); err == nil {
		t.Fatal("expected SignalWithStartWorkflow with raw_transcript to fail")
	}
	if next.called != 1 {
		t.Fatalf("expected blocked SignalWithStartWorkflow not to reach next, called=%d", next.called)
	}
}

func TestWorkerInboundInterceptorInWorkflowTestSuite(t *testing.T) {
	echoAct := func(_ context.Context, in map[string]any) (map[string]any, error) {
		return in, nil
	}
	echoWF := func(ctx workflow.Context, in map[string]any) (map[string]any, error) {
		ao := workflow.ActivityOptions{StartToCloseTimeout: 5 * time.Second}
		var out map[string]any
		if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, ao), echoAct, in).Get(ctx, &out); err != nil {
			return nil, err
		}
		return out, nil
	}

	// 1. Valid payload succeeds through worker interceptor.
	{
		var s testsuite.WorkflowTestSuite
		env := s.NewTestWorkflowEnvironment()
		env.SetWorkerOptions(worker.Options{
			Interceptors: []interceptor.WorkerInterceptor{payloadguard.NewInterceptor(nil)},
		})
		env.RegisterWorkflow(echoWF)
		env.RegisterActivity(echoAct)
		env.ExecuteWorkflow(echoWF, map[string]any{"turn_id": "ok"})
		if err := env.GetWorkflowError(); err != nil {
			t.Fatalf("expected valid payload workflow to succeed: %v", err)
		}
	}

	// 2. Forbidden key rejected on worker inbound ExecuteWorkflow.
	{
		var s testsuite.WorkflowTestSuite
		env := s.NewTestWorkflowEnvironment()
		env.SetWorkerOptions(worker.Options{
			Interceptors: []interceptor.WorkerInterceptor{payloadguard.NewInterceptor(nil)},
		})
		env.RegisterWorkflow(echoWF)
		env.RegisterActivity(echoAct)
		env.ExecuteWorkflow(echoWF, map[string]any{"prompt": "do not store raw prompt"})
		if err := env.GetWorkflowError(); err == nil {
			t.Fatal("expected workflow inbound interceptor to reject forbidden prompt key")
		}
	}
}
