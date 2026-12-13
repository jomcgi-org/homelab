// Package otlp implements an allowlisted OTLP HTTP/JSON trace relay for
// standard-mode factory-artifacts. Every attribute not on the explicit
// allowlist (including prompts, diffs, transcripts, and bodies) is dropped
// before forwarding.
package otlp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// MaxPayloadBytes bounds one OTLP relay request body.
const MaxPayloadBytes = 256 << 10

// AllowedResourceAttributes are the only resource attributes forwarded.
var AllowedResourceAttributes = map[string]bool{
	"service.name":    true,
	"service.version": true,
	"factory.role":    true,
}

// AllowedSpanAttributes are the only span and event attributes forwarded.
// Prompt, diff, transcript, body, tool input/output, and arbitrary text
// attributes are strictly excluded.
var AllowedSpanAttributes = map[string]bool{
	"gen_ai.system":                        true,
	"gen_ai.request.model":                 true,
	"gen_ai.response.model":                true,
	"gen_ai.usage.input_tokens":            true,
	"gen_ai.usage.output_tokens":           true,
	"gen_ai.usage.cache_read.input_tokens": true,
	"http.request.method":                  true,
	"http.response.status_code":            true,
	"error.type":                           true,
	"factory.turn_id":                      true,
	"factory.workflow_id":                  true,
	"factory.role":                         true,
	"factory.step":                         true,
}

type keyValue struct {
	Key   string          `json:"key"`
	Value json.RawMessage `json:"value"`
}

type spanEvent struct {
	TimeUnixNano           string     `json:"timeUnixNano,omitempty"`
	Name                   string     `json:"name,omitempty"`
	Attributes             []keyValue `json:"attributes,omitempty"`
	DroppedAttributesCount uint32     `json:"droppedAttributesCount,omitempty"`
}

type span struct {
	TraceID                string          `json:"traceId,omitempty"`
	SpanID                 string          `json:"spanId,omitempty"`
	ParentSpanID           string          `json:"parentSpanId,omitempty"`
	Name                   string          `json:"name,omitempty"`
	Kind                   int             `json:"kind,omitempty"`
	StartTimeUnixNano      string          `json:"startTimeUnixNano,omitempty"`
	EndTimeUnixNano        string          `json:"endTimeUnixNano,omitempty"`
	Attributes             []keyValue      `json:"attributes,omitempty"`
	DroppedAttributesCount uint32          `json:"droppedAttributesCount,omitempty"`
	Events                 []spanEvent     `json:"events,omitempty"`
	Status                 json.RawMessage `json:"status,omitempty"`
}

type scopeSpans struct {
	Scope json.RawMessage `json:"scope,omitempty"`
	Spans []span          `json:"spans,omitempty"`
}

type resource struct {
	Attributes             []keyValue `json:"attributes,omitempty"`
	DroppedAttributesCount uint32     `json:"droppedAttributesCount,omitempty"`
}

type resourceSpans struct {
	Resource   *resource    `json:"resource,omitempty"`
	ScopeSpans []scopeSpans `json:"scopeSpans,omitempty"`
}

type tracePayload struct {
	ResourceSpans []resourceSpans `json:"resourceSpans"`
}

// Relay scrubs OTLP/HTTP JSON trace payloads against AllowedSpanAttributes and
// forwards them to Endpoint.
type Relay struct {
	Endpoint string
	Client   *http.Client
}

// NewRelay validates endpoint and constructs a Relay.
func NewRelay(endpoint string) (*Relay, error) {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("otlp endpoint must be an http(s) URL")
	}
	return &Relay{
		Endpoint: strings.TrimRight(endpoint, "/"),
		Client:   &http.Client{Timeout: 10 * time.Second},
	}, nil
}

// Scrub parses an OTLP JSON trace payload, filters resource/span/event
// attributes to the allowlist, attaches trusted turn metadata, and returns
// the scrubbed JSON bytes plus span count.
func Scrub(raw []byte, turnID, workflowID, role string) ([]byte, int, error) {
	var in tracePayload
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&in); err != nil {
		return nil, 0, fmt.Errorf("decode otlp payload: %w", err)
	}
	spanCount := 0
	for i := range in.ResourceSpans {
		rs := &in.ResourceSpans[i]
		if rs.Resource != nil {
			kept, dropped := filterAttrs(rs.Resource.Attributes, AllowedResourceAttributes)
			rs.Resource.Attributes = kept
			rs.Resource.DroppedAttributesCount += dropped
		}
		for j := range rs.ScopeSpans {
			ss := &rs.ScopeSpans[j]
			for k := range ss.Spans {
				sp := &ss.Spans[k]
				spanCount++
				kept, dropped := filterAttrs(sp.Attributes, AllowedSpanAttributes)
				// Overwrite/attach authoritative turn attributes from the verified grant.
				kept = setStringAttr(kept, "factory.turn_id", turnID)
				if workflowID != "" {
					kept = setStringAttr(kept, "factory.workflow_id", workflowID)
				}
				if role != "" {
					kept = setStringAttr(kept, "factory.role", role)
				}
				sp.Attributes = kept
				sp.DroppedAttributesCount += dropped
				for e := range sp.Events {
					ev := &sp.Events[e]
					ek, ed := filterAttrs(ev.Attributes, AllowedSpanAttributes)
					ev.Attributes = ek
					ev.DroppedAttributesCount += ed
				}
			}
		}
	}
	out, err := json.Marshal(in)
	if err != nil {
		return nil, 0, err
	}
	return out, spanCount, nil
}

// Forward scrubs raw and POSTs it to the configured OTLP HTTP traces endpoint.
func (r *Relay) Forward(ctx context.Context, raw []byte, turnID, workflowID, role string) (int, error) {
	scrubbed, count, err := Scrub(raw, turnID, workflowID, role)
	if err != nil {
		return 0, err
	}
	target := r.Endpoint
	if !strings.HasSuffix(target, "/v1/traces") {
		target += "/v1/traces"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(scrubbed))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	client := r.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 != 2 {
		return 0, fmt.Errorf("otlp upstream HTTP %d", resp.StatusCode)
	}
	return count, nil
}

func filterAttrs(in []keyValue, allow map[string]bool) ([]keyValue, uint32) {
	if len(in) == 0 {
		return nil, 0
	}
	out := make([]keyValue, 0, len(in))
	var dropped uint32
	for _, kv := range in {
		if allow[kv.Key] {
			out = append(out, kv)
		} else {
			dropped++
		}
	}
	return out, dropped
}

func setStringAttr(attrs []keyValue, key, val string) []keyValue {
	encoded, _ := json.Marshal(map[string]string{"stringValue": val})
	for i := range attrs {
		if attrs[i].Key == key {
			attrs[i].Value = encoded
			return attrs
		}
	}
	return append(attrs, keyValue{Key: key, Value: encoded})
}
