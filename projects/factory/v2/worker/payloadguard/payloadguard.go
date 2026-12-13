// Package payloadguard enforces the Factory v2 16 KiB payload size cap and
// rejects raw untrusted content fields (prompt, diff, transcript) across both
// Temporal DataConverter codecs and Client/Worker interceptors.
package payloadguard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	commonpb "go.temporal.io/api/common/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

const (
	// MaxPayloadBytes is the hard upper bound on serialized Temporal payload bytes (16 KiB).
	MaxPayloadBytes = 16 * 1024

	// ErrorTypePayloadRejected is the non-retryable Temporal ApplicationError type for rejected payloads.
	ErrorTypePayloadRejected = "PayloadGuardRejected"
)

var forbiddenKeys = map[string]struct{}{
	"prompt":         {},
	"raw_prompt":     {},
	"diff":           {},
	"raw_diff":       {},
	"transcript":     {},
	"raw_transcript": {},
}

// IsForbiddenKey reports whether key (case-insensitive) is barred from Temporal workflow history.
func IsForbiddenKey(key string) bool {
	_, ok := forbiddenKeys[strings.ToLower(strings.TrimSpace(key))]
	return ok
}

// ValidatePayloads checks every payload (and aggregate byte size) against MaxPayloadBytes
// and recursively inspects JSON objects for forbidden raw content keys.
func ValidatePayloads(payloads []*commonpb.Payload) error {
	var totalBytes int
	for i, p := range payloads {
		if p == nil {
			continue
		}
		n := len(p.GetData())
		if n > MaxPayloadBytes {
			return rejectf("payload[%d] size %d bytes exceeds limit of %d bytes", i, n, MaxPayloadBytes)
		}
		totalBytes += n
		if totalBytes > MaxPayloadBytes {
			return rejectf("aggregate payload size %d bytes exceeds limit of %d bytes", totalBytes, MaxPayloadBytes)
		}
		if err := inspectPayloadData(p.GetData(), i); err != nil {
			return err
		}
	}
	return nil
}

// ValidateValues encodes args using dc (defaulting to converter.GetDefaultDataConverter())
// and validates every resulting payload.
func ValidateValues(dc converter.DataConverter, args ...any) error {
	if len(args) == 0 {
		return nil
	}
	if dc == nil {
		dc = converter.GetDefaultDataConverter()
	}
	payloads, err := dc.ToPayloads(args...)
	if err != nil {
		// If dc itself already rejected via our codec, preserve the rejection error.
		var appErr *temporal.ApplicationError
		if errors.As(err, &appErr) && appErr.Type() == ErrorTypePayloadRejected {
			return err
		}
		return rejectf("encode payloads for validation: %v", err)
	}
	if payloads == nil {
		return nil
	}
	return ValidatePayloads(payloads.GetPayloads())
}

func inspectPayloadData(data []byte, idx int) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil
	}
	// Only JSON objects and arrays can carry JSON keys.
	if trimmed[0] != '{' && trimmed[0] != '[' {
		return nil
	}
	var parsed any
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		// Not valid JSON (e.g. arbitrary binary payload starting with '{'); size cap already applied.
		return nil
	}
	if badPath, badKey, found := findForbiddenKey(parsed, ""); found {
		return rejectf("payload[%d] contains forbidden raw content key %q at %s", idx, badKey, badPath)
	}
	return nil
}

func findForbiddenKey(v any, path string) (string, string, bool) {
	switch node := v.(type) {
	case map[string]any:
		for k, val := range node {
			childPath := k
			if path != "" {
				childPath = path + "." + k
			}
			if IsForbiddenKey(k) {
				return childPath, k, true
			}
			if p, bk, found := findForbiddenKey(val, childPath); found {
				return p, bk, true
			}
		}
	case []any:
		for i, elem := range node {
			childPath := fmt.Sprintf("%s[%d]", path, i)
			if p, bk, found := findForbiddenKey(elem, childPath); found {
				return p, bk, true
			}
		}
	}
	return "", "", false
}

func rejectf(format string, args ...any) error {
	return temporal.NewNonRetryableApplicationError(fmt.Sprintf(format, args...), ErrorTypePayloadRejected, nil)
}

// Codec implements converter.PayloadCodec, validating payloads on both Encode and Decode.
type Codec struct{}

var _ converter.PayloadCodec = (*Codec)(nil)

// Encode validates outbound payloads before they enter Temporal history.
func (c *Codec) Encode(payloads []*commonpb.Payload) ([]*commonpb.Payload, error) {
	if err := ValidatePayloads(payloads); err != nil {
		return nil, err
	}
	return payloads, nil
}

// Decode validates inbound payloads before workflow or activity execution consumes them.
func (c *Codec) Decode(payloads []*commonpb.Payload) ([]*commonpb.Payload, error) {
	if err := ValidatePayloads(payloads); err != nil {
		return nil, err
	}
	return payloads, nil
}

// NewGuardedDataConverter wraps parent (or Temporal's default converter when nil)
// with the 16 KiB + forbidden-key PayloadCodec.
func NewGuardedDataConverter(parent converter.DataConverter) converter.DataConverter {
	if parent == nil {
		parent = converter.GetDefaultDataConverter()
	}
	return converter.NewCodecDataConverter(parent, &Codec{})
}

// Interceptor enforces payload bounds on both Client outbound calls and Worker inbound calls.
type Interceptor struct {
	interceptor.InterceptorBase
	dc converter.DataConverter
}

var _ interceptor.Interceptor = (*Interceptor)(nil)

// NewInterceptor constructs a Client+Worker Temporal interceptor using dc (defaulting to
// converter.GetDefaultDataConverter()) to inspect serialized arguments and results.
func NewInterceptor(dc converter.DataConverter) *Interceptor {
	if dc == nil {
		dc = converter.GetDefaultDataConverter()
	}
	return &Interceptor{dc: dc}
}

// InterceptClient wraps outbound Temporal client workflow calls.
func (g *Interceptor) InterceptClient(next interceptor.ClientOutboundInterceptor) interceptor.ClientOutboundInterceptor {
	return &clientOutboundInterceptor{
		ClientOutboundInterceptorBase: interceptor.ClientOutboundInterceptorBase{Next: next},
		dc:                            g.dc,
	}
}

// InterceptWorkflow wraps inbound workflow invocations (start, signal, query, update).
func (g *Interceptor) InterceptWorkflow(_ workflow.Context, next interceptor.WorkflowInboundInterceptor) interceptor.WorkflowInboundInterceptor {
	return &workflowInboundInterceptor{
		WorkflowInboundInterceptorBase: interceptor.WorkflowInboundInterceptorBase{Next: next},
		dc:                             g.dc,
	}
}

// InterceptActivity wraps inbound activity executions and validates inputs and return values.
func (g *Interceptor) InterceptActivity(_ context.Context, next interceptor.ActivityInboundInterceptor) interceptor.ActivityInboundInterceptor {
	return &activityInboundInterceptor{
		ActivityInboundInterceptorBase: interceptor.ActivityInboundInterceptorBase{Next: next},
		dc:                             g.dc,
	}
}

type clientOutboundInterceptor struct {
	interceptor.ClientOutboundInterceptorBase
	dc converter.DataConverter
}

func (c *clientOutboundInterceptor) ExecuteWorkflow(ctx context.Context, in *interceptor.ClientExecuteWorkflowInput) (client.WorkflowRun, error) {
	if err := ValidateValues(c.dc, in.Args...); err != nil {
		return nil, err
	}
	return c.Next.ExecuteWorkflow(ctx, in)
}

func (c *clientOutboundInterceptor) SignalWorkflow(ctx context.Context, in *interceptor.ClientSignalWorkflowInput) error {
	if in.Arg != nil {
		if err := ValidateValues(c.dc, in.Arg); err != nil {
			return err
		}
	}
	return c.Next.SignalWorkflow(ctx, in)
}

func (c *clientOutboundInterceptor) SignalWithStartWorkflow(ctx context.Context, in *interceptor.ClientSignalWithStartWorkflowInput) (client.WorkflowRun, error) {
	if in.SignalArg != nil {
		if err := ValidateValues(c.dc, in.SignalArg); err != nil {
			return nil, err
		}
	}
	if err := ValidateValues(c.dc, in.Args...); err != nil {
		return nil, err
	}
	return c.Next.SignalWithStartWorkflow(ctx, in)
}

func (c *clientOutboundInterceptor) QueryWorkflow(ctx context.Context, in *interceptor.ClientQueryWorkflowInput) (converter.EncodedValue, error) {
	if err := ValidateValues(c.dc, in.Args...); err != nil {
		return nil, err
	}
	return c.Next.QueryWorkflow(ctx, in)
}

func (c *clientOutboundInterceptor) UpdateWorkflow(ctx context.Context, in *interceptor.ClientUpdateWorkflowInput) (client.WorkflowUpdateHandle, error) {
	if err := ValidateValues(c.dc, in.Args...); err != nil {
		return nil, err
	}
	return c.Next.UpdateWorkflow(ctx, in)
}

type workflowInboundInterceptor struct {
	interceptor.WorkflowInboundInterceptorBase
	dc converter.DataConverter
}

func (w *workflowInboundInterceptor) ExecuteWorkflow(ctx workflow.Context, in *interceptor.ExecuteWorkflowInput) (any, error) {
	if err := ValidateValues(w.dc, in.Args...); err != nil {
		return nil, err
	}
	res, err := w.Next.ExecuteWorkflow(ctx, in)
	if err != nil {
		return nil, err
	}
	if res != nil {
		if vErr := ValidateValues(w.dc, res); vErr != nil {
			return nil, vErr
		}
	}
	return res, nil
}

func (w *workflowInboundInterceptor) HandleSignal(ctx workflow.Context, in *interceptor.HandleSignalInput) error {
	if in.Arg != nil {
		if err := ValidatePayloads(in.Arg.GetPayloads()); err != nil {
			return err
		}
	}
	return w.Next.HandleSignal(ctx, in)
}

func (w *workflowInboundInterceptor) HandleQuery(ctx workflow.Context, in *interceptor.HandleQueryInput) (any, error) {
	if err := ValidateValues(w.dc, in.Args...); err != nil {
		return nil, err
	}
	res, err := w.Next.HandleQuery(ctx, in)
	if err != nil {
		return nil, err
	}
	if res != nil {
		if vErr := ValidateValues(w.dc, res); vErr != nil {
			return nil, vErr
		}
	}
	return res, nil
}

func (w *workflowInboundInterceptor) ValidateUpdate(ctx workflow.Context, in *interceptor.UpdateInput) error {
	if err := ValidateValues(w.dc, in.Args...); err != nil {
		return err
	}
	return w.Next.ValidateUpdate(ctx, in)
}

func (w *workflowInboundInterceptor) ExecuteUpdate(ctx workflow.Context, in *interceptor.UpdateInput) (any, error) {
	if err := ValidateValues(w.dc, in.Args...); err != nil {
		return nil, err
	}
	res, err := w.Next.ExecuteUpdate(ctx, in)
	if err != nil {
		return nil, err
	}
	if res != nil {
		if vErr := ValidateValues(w.dc, res); vErr != nil {
			return nil, vErr
		}
	}
	return res, nil
}

type activityInboundInterceptor struct {
	interceptor.ActivityInboundInterceptorBase
	dc converter.DataConverter
}

func (a *activityInboundInterceptor) ExecuteActivity(ctx context.Context, in *interceptor.ExecuteActivityInput) (any, error) {
	if err := ValidateValues(a.dc, in.Args...); err != nil {
		return nil, err
	}
	res, err := a.Next.ExecuteActivity(ctx, in)
	if err != nil {
		return nil, err
	}
	if res != nil {
		if vErr := ValidateValues(a.dc, res); vErr != nil {
			return nil, vErr
		}
	}
	return res, nil
}
