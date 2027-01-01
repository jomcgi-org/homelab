// Package clusterop is the ClusterOperator of the factory (HOME-2905). It
// reviews the capacity that a pull request asks for, and it detects incidents
// of the cluster and of the factory pipeline. Each decision is deterministic:
// no model reads the data. Only activities call this package.
package clusterop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	queryTimeout  = 5 * time.Second
	maxQueryBytes = 2 << 20
)

// Sample is one series of an instant query.
type Sample struct {
	Labels map[string]string
	Value  float64
}

// Querier runs an instant PromQL query. An empty result is no error.
type Querier interface {
	Query(ctx context.Context, promql string) ([]Sample, error)
}

// Prometheus reads the HTTP API. The network policy admits only GET of
// /api/v1/query.
type Prometheus struct {
	URL    string
	Client *http.Client
}

var _ Querier = Prometheus{}

func (p Prometheus) Query(ctx context.Context, promql string) ([]Sample, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.URL+"/api/v1/query?query="+url.QueryEscape(promql), nil)
	if err != nil {
		return nil, err
	}
	client := p.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxQueryBytes+1))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Prometheus returned HTTP %d", resp.StatusCode)
	}
	if len(raw) > maxQueryBytes {
		return nil, errors.New("the Prometheus result is too large")
	}
	var body struct {
		Status string
		Data   struct {
			ResultType string
			Result     []struct {
				Metric map[string]string
				Value  []json.RawMessage
			}
		}
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("decode the Prometheus result: %w", err)
	}
	if body.Status != "success" || body.Data.ResultType != "vector" {
		return nil, fmt.Errorf("Prometheus gave %q with a %q", body.Status, body.Data.ResultType)
	}
	out := make([]Sample, 0, len(body.Data.Result))
	for _, row := range body.Data.Result {
		var text string
		if len(row.Value) != 2 || json.Unmarshal(row.Value[1], &text) != nil {
			return nil, errors.New("a Prometheus sample has no value")
		}
		v, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return nil, fmt.Errorf("parse a Prometheus sample: %w", err)
		}
		if math.IsNaN(v) || math.IsInf(v, 0) {
			continue // such as a ratio with a zero limit
		}
		out = append(out, Sample{Labels: row.Metric, Value: v})
	}
	return out, nil
}

// reader runs queries one after the other and notes the ones that failed.
type reader struct {
	q       Querier
	missing []string
	errs    []error
}

func (r *reader) read(ctx context.Context, name, promql string) []Sample {
	rows, err := r.q.Query(ctx, promql)
	if err != nil {
		r.missing = append(r.missing, name)
		r.errs = append(r.errs, fmt.Errorf("query %s: %w", name, err))
		return nil
	}
	return rows
}

// must also notes a query that found no series.
func (r *reader) must(ctx context.Context, name, promql string) []Sample {
	failed := len(r.errs)
	rows := r.read(ctx, name, promql)
	if len(rows) == 0 && len(r.errs) == failed {
		r.missing = append(r.missing, name)
	}
	return rows
}
