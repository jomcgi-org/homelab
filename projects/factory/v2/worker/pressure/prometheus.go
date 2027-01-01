package pressure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// PrometheusProvider reads both recording rules at the same evaluation time.
// Prometheus already averages the working set over five minutes. Read the
// current level so disk pressure and quota changes take effect immediately.
// On a failed query it returns a degraded normal snapshot and an error for logging.
type PrometheusProvider struct {
	URL    string
	Client *http.Client
}

func (p PrometheusProvider) Read(ctx context.Context) (Snapshot, error) {
	fallback := Snapshot{Level: LevelNormal, Degraded: true}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	const query = `{__name__=~"cluster_pressure_level|cluster_pressure_degraded"}`
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.URL+"/api/v1/query?query="+url.QueryEscape(query), nil)
	if err != nil {
		return fallback, err
	}
	client := p.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return fallback, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fallback, fmt.Errorf("Prometheus returned HTTP %d", resp.StatusCode)
	}
	var result struct {
		Status string
		Data   struct {
			ResultType string
			Result     []struct {
				Metric map[string]string
				Value  []json.RawMessage
			}
		}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&result); err != nil {
		return fallback, err
	}
	if result.Status != "success" || result.Data.ResultType != "vector" || len(result.Data.Result) != 2 {
		return fallback, errors.New("missing cluster pressure rules")
	}
	var s Snapshot
	for _, row := range result.Data.Result {
		var value string
		if len(row.Value) != 2 || json.Unmarshal(row.Value[1], &value) != nil {
			return fallback, errors.New("invalid cluster pressure sample")
		}
		switch row.Metric["__name__"] {
		case "cluster_pressure_level":
			level, ok := map[string]Level{"0": LevelNormal, "1": LevelShedElastic, "2": LevelShedDelivery}[value]
			if !ok || s.Level != "" {
				return fallback, errors.New("invalid cluster pressure level")
			}
			s.Level = level
		case "cluster_pressure_degraded":
			if value != "0" && value != "1" {
				return fallback, errors.New("invalid cluster pressure health")
			}
			s.Degraded = value == "1"
		default:
			return fallback, errors.New("unexpected cluster pressure metric")
		}
	}
	if s.Level == "" {
		return fallback, errors.New("missing cluster pressure level")
	}
	return s, nil
}
