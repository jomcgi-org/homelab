package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Alert is one firing alert from Prometheus's /api/v1/alerts.
type Alert struct {
	Labels      map[string]string
	Annotations map[string]string
	ActiveAt    time.Time
}

// Name is the alert's alertname label.
func (a Alert) Name() string { return a.Labels["alertname"] }

// Key is the alert's identity: every label, sorted. Prometheus's ALERTS
// series carries the same labels plus alertstate.
func Key(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		if k != "alertstate" && k != "__name__" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(strconv.Quote(labels[k]))
		b.WriteByte(',')
	}
	return b.String()
}

// Prometheus reads alerts and their history from one Prometheus.
type Prometheus struct {
	BaseURL string
	HTTP    *http.Client
}

func (p *Prometheus) get(ctx context.Context, path string, query url.Values, out any) error {
	u := strings.TrimRight(p.BaseURL, "/") + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	resp, err := p.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("prometheus %s: %w", path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("prometheus %s: %w", path, err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("prometheus %s: HTTP %d", path, resp.StatusCode)
	}
	var envelope struct {
		Status string          `json:"status"`
		Data   json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return fmt.Errorf("prometheus %s: %w", path, err)
	}
	if envelope.Status != "success" {
		return fmt.Errorf("prometheus %s: status %q", path, envelope.Status)
	}
	return json.Unmarshal(envelope.Data, out)
}

// Firing returns the alerts in state firing. Pending alerts are left out.
func (p *Prometheus) Firing(ctx context.Context) ([]Alert, error) {
	var data struct {
		Alerts []struct {
			Labels      map[string]string `json:"labels"`
			Annotations map[string]string `json:"annotations"`
			State       string            `json:"state"`
			ActiveAt    time.Time         `json:"activeAt"`
		} `json:"alerts"`
	}
	if err := p.get(ctx, "/api/v1/alerts", nil, &data); err != nil {
		return nil, err
	}
	var out []Alert
	for _, a := range data.Alerts {
		if a.State != "firing" || a.Labels["alertname"] == "" {
			continue
		}
		out = append(out, Alert{Labels: a.Labels, Annotations: a.Annotations, ActiveAt: a.ActiveAt})
	}
	return out, nil
}

// step is the resolution of the history query.
const step = 5 * time.Minute

// FiringTime returns, by alert key, how long each alert fired in the
// window. It counts the 5-minute steps at which the ALERTS series was
// firing, so a restart of Prometheus or a short gap between firings does
// not reset the total.
func (p *Prometheus) FiringTime(ctx context.Context, window time.Duration) (map[string]time.Duration, error) {
	query := fmt.Sprintf(`count_over_time(ALERTS{alertstate="firing"}[%ds:%ds])`, int(window.Seconds()), int(step.Seconds()))
	var data struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Metric map[string]string `json:"metric"`
			Value  [2]any            `json:"value"`
		} `json:"result"`
	}
	if err := p.get(ctx, "/api/v1/query", url.Values{"query": {query}}, &data); err != nil {
		return nil, err
	}
	if data.ResultType != "vector" {
		return nil, errors.New("prometheus: history query returned no vector")
	}
	out := make(map[string]time.Duration, len(data.Result))
	for _, r := range data.Result {
		raw, ok := r.Value[1].(string)
		if !ok {
			return nil, errors.New("prometheus: history value is not a string")
		}
		n, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return nil, fmt.Errorf("prometheus: history value: %w", err)
		}
		out[Key(r.Metric)] += time.Duration(n) * step
	}
	return out, nil
}
