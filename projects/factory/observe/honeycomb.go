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
