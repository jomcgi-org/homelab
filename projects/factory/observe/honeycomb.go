package observe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type Honeycomb struct {
	KeyFile string
	Client  *http.Client
}

type searchArgs struct {
	Service string            `json:"service"`
	Filters map[string]string `json:"filters"`
	Since   string            `json:"since"`
}

type span struct {
	Trace   string `json:"trace.trace_id"`
	ID      string `json:"trace.span_id"`
	Parent  string `json:"trace.parent_id"`
	Service string `json:"service.name"`
	Name    string `json:"name"`
}

type spanResult struct {
	Spans     []span `json:"spans"`
	Truncated bool   `json:"truncated"`
}

type auditArgs struct {
	Keep         string `json:"keep"`
	User         string `json:"user"`
	Verb         string `json:"verb"`
	Resource     string `json:"resource"`
	Namespace    string `json:"namespace"`
	ResponseCode int    `json:"response_code"`
	Since        string `json:"since"`
}

type auditEvent struct {
	Keep             string `json:"audit.keep"`
	User             string `json:"audit.user"`
	ImpersonatedUser string `json:"audit.impersonated_user,omitempty"`
	Verb             string `json:"audit.verb"`
	Resource         string `json:"audit.resource,omitempty"`
	Subresource      string `json:"audit.subresource,omitempty"`
	Namespace        string `json:"audit.namespace,omitempty"`
	Path             string `json:"audit.path,omitempty"`
	ResponseCode     int    `json:"audit.response_code,omitempty"`
	Count            int    `json:"count"`
}

type auditResult struct {
	Events    []auditEvent `json:"events"`
	Truncated bool         `json:"truncated"`
}

func validAuditKeep(v string) bool {
	switch v {
	case "", "change", "secret", "interactive", "user", "refused":
		return true
	default:
		return false
	}
}

func (h *Honeycomb) audit(ctx context.Context, args auditArgs) (auditResult, error) {
	var result auditResult
	window := 24 * time.Hour
	if args.Since != "" {
		d, err := time.ParseDuration(args.Since)
		if err != nil || d < time.Second || d > 168*time.Hour {
			return result, &ParamError{"since", "must be between 1s and 168h"}
		}
		window = d
	}
	if !validAuditKeep(args.Keep) {
		return result, &ParamError{"keep", "must be one of change, secret, interactive, user, refused"}
	}
	if args.ResponseCode < 0 || args.ResponseCode > 599 {
		return result, &ParamError{"response_code", "must be between 100 and 599"}
	}
	if args.ResponseCode > 0 && args.ResponseCode < 100 {
		return result, &ParamError{"response_code", "must be between 100 and 599"}
	}

	filters := []map[string]any{
		{"column": "deployment.environment", "op": "=", "value": "factory"},
		{"column": "service.name", "op": "=", "value": "factory-k8s-logs"},
		{"column": "audit.keep", "op": "exists"},
	}
	addStr := func(column, value string) {
		if value != "" {
			filters = append(filters, map[string]any{"column": column, "op": "=", "value": value})
		}
	}
	addStr("audit.keep", args.Keep)
	addStr("audit.user", args.User)
	addStr("audit.verb", args.Verb)
	addStr("audit.resource", args.Resource)
	addStr("audit.namespace", args.Namespace)
	if args.ResponseCode > 0 {
		filters = append(filters, map[string]any{"column": "audit.response_code", "op": "=", "value": args.ResponseCode})
	}
	key, err := os.ReadFile(h.KeyFile)
	if err != nil {
		return result, err
	}

	var query, run struct{ ID string }
	spec := map[string]any{
		"time_range": int(window.Seconds()),
		"filters":    filters,
		"breakdowns": []string{
			"audit.keep",
			"audit.user",
			"audit.impersonated_user",
			"audit.verb",
			"audit.resource",
			"audit.subresource",
			"audit.namespace",
			"audit.path",
			"audit.response_code",
		},
		"calculations": []map[string]string{{"op": "COUNT"}},
		"orders":       []map[string]string{{"op": "COUNT", "order": "descending"}},
		"limit":        101,
	}
	if err = h.request(ctx, key, "POST", "queries/__all__", spec, &query); err != nil {
		return result, err
	}
	if query.ID == "" {
		return result, errors.New("missing query id")
	}
	if err = h.request(ctx, key, "POST", "query_results/__all__", map[string]any{"query_id": query.ID, "disable_series": true}, &run); err != nil {
		return result, err
	}
	if run.ID == "" {
		return result, errors.New("missing result id")
	}
	for {
		var page struct {
			Complete bool
			Data     struct {
				Results []struct {
					Data struct {
						auditEvent
						Count int `json:"COUNT"`
					}
				}
			}
		}
		if err = h.request(ctx, key, "GET", "query_results/__all__/"+url.PathEscape(run.ID), nil, &page); err != nil {
			return result, err
		}
		if page.Complete {
			result.Events = []auditEvent{}
			for i, row := range page.Data.Results {
				if i == 100 {
					result.Truncated = true
					break
				}
				ev := row.Data.auditEvent
				ev.Count = row.Data.Count
				result.Events = append(result.Events, ev)
			}
			return result, nil
		}
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (h *Honeycomb) query(ctx context.Context, args searchArgs, traceID string) (spanResult, error) {
	var result spanResult
	window := time.Hour
	if traceID != "" {
		window = 24 * time.Hour
	}
	if args.Since != "" {
		d, err := time.ParseDuration(args.Since)
		if err != nil || d < time.Second || d > 24*time.Hour {
			return result, &ParamError{"since", "must be between 1s and 24h"}
		}
		window = d
	}
	filters := []map[string]string{}
	add := func(column, value string) {
		filters = append(filters, map[string]string{"column": column, "op": "=", "value": value})
	}
	add("deployment.environment", "factory")
	filters = append(filters, map[string]string{"column": "trace.span_id", "op": "exists"})
	if traceID != "" {
		add("trace.trace_id", traceID)
	} else {
		if args.Service == "" {
			return result, &ParamError{"service", "required"}
		}
		add("service.name", args.Service)
	}
	for k, v := range args.Filters {
		add(k, v)
	}
	key, err := os.ReadFile(h.KeyFile)
	if err != nil {
		return result, err
	}

	var query, run struct{ ID string }
	spec := map[string]any{
		"time_range":   int(window.Seconds()),
		"filters":      filters,
		"breakdowns":   []string{"trace.trace_id", "trace.span_id", "trace.parent_id", "service.name", "name"},
		"calculations": []map[string]string{{"op": "COUNT"}},
		"limit":        101,
	}
	if err = h.request(ctx, key, "POST", "queries/__all__", spec, &query); err != nil {
		return result, err
	}
	if query.ID == "" {
		return result, errors.New("missing query id")
	}
	if err = h.request(ctx, key, "POST", "query_results/__all__", map[string]any{"query_id": query.ID, "disable_series": true}, &run); err != nil {
		return result, err
	}
	if run.ID == "" {
		return result, errors.New("missing result id")
	}
	for {
		var page struct {
			Complete bool
			Data     struct{ Results []struct{ Data span } }
		}
		if err = h.request(ctx, key, "GET", "query_results/__all__/"+url.PathEscape(run.ID), nil, &page); err != nil {
			return result, err
		}
		if page.Complete {
			result.Spans = []span{}
			for i, row := range page.Data.Results {
				if i == 100 {
					result.Truncated = true
					break
				}
				result.Spans = append(result.Spans, row.Data)
			}
			return result, nil
		}
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (h *Honeycomb) request(ctx context.Context, key []byte, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://api.honeycomb.io/1/"+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("X-Honeycomb-Team", strings.TrimSpace(string(key)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return errors.New("Honeycomb query request failed")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return errors.New("invalid Honeycomb response")
	}
	return json.Unmarshal(data, out)
}

func NewHoneycomb(keyFile string) *Honeycomb {
	return &Honeycomb{KeyFile: keyFile, Client: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}
