package observe

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// MaxQuery bounds a PromQL expression.
	MaxQuery = 2000
	// MaxRange is the longest range query.
	MaxRange = 7 * 24 * time.Hour
	// MaxPoints bounds the points of one range series.
	MaxPoints = 120
	// MaxSeries bounds the series one call returns.
	MaxSeries = 50
	// queryTimeout is Prometheus' own query timeout.
	queryTimeout = "20s"
)

// Prom reads the factory cluster's Prometheus HTTP API.
type Prom struct {
	URL    string
	Client *http.Client
}

func (p *Prom) get(ctx context.Context, path string, q url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(p.URL, "/")+path+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	resp, err := p.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := readAnswer(resp.Body)
	if err != nil {
		return err
	}
	var env struct {
		Status    string          `json:"status"`
		Data      json.RawMessage `json:"data"`
		ErrorType string          `json:"errorType"`
		Error     string          `json:"error"`
	}
	if err := json.Unmarshal(b, &env); err != nil {
		return fmt.Errorf("prometheus %d: not JSON", resp.StatusCode)
	}
	if env.Status != "success" {
		// Prometheus' error names the PromQL problem; the model can fix it.
		return &QueryError{Message: env.ErrorType + ": " + env.Error}
	}
	return json.Unmarshal(env.Data, out)
}

// QueryError is a query Prometheus refused.
type QueryError struct{ Message string }

func (e *QueryError) Error() string { return e.Message }

// MetricsArgs are metrics' arguments.
type MetricsArgs struct {
	Query string `json:"query"`
	Range string `json:"range,omitempty"`
	Step  string `json:"step,omitempty"`
	Time  string `json:"time,omitempty"`
}

// Series is one result series.
type Series struct {
	Labels map[string]string `json:"labels"`
	Value  string            `json:"value,omitempty"`
	// Points are [unix seconds, value] pairs.
	Points [][2]any `json:"points,omitempty"`
}

// MetricsResult is metrics' answer.
type MetricsResult struct {
	ResultType string   `json:"resultType"`
	Time       string   `json:"time,omitempty"`
	Start      string   `json:"start,omitempty"`
	End        string   `json:"end,omitempty"`
	Step       string   `json:"step,omitempty"`
	Series     []Series `json:"series"`
	Scalar     string   `json:"scalar,omitempty"`
	// Count is the number of series. A range query stops at MaxSeries+1.
	Count     int  `json:"count"`
	Truncated bool `json:"truncated,omitempty"`
}

// weeklyUsageQuery projects enum-labelled counters into a fixed seven-day aggregate.
func weeklyUsageQuery(name string) string {
	switch name {
	case "factory_mandoline_calls_total":
		return "sum by (subcommand, outcome) (increase(factory_mandoline_calls_total[7d])) > 0"
	case "factory_mandoline_empty_results_total", "factory_mandoline_scoped_calls_total":
		return "sum by (subcommand) (increase(" + name + "[7d])) > 0"
	}
	return ""
}

// Metrics runs one PromQL query: instant, or over range ending now (or at
// time) with step.
func (r *Reader) Metrics(ctx context.Context, a MetricsArgs, now time.Time) (MetricsResult, error) {
	q := strings.TrimSpace(a.Query)
	if q == "" || len(q) > MaxQuery {
		return MetricsResult{}, &ParamError{"query", fmt.Sprintf("one PromQL expression of 1 to %d characters", MaxQuery)}
	}
	if r.mandolineUsage {
		q = weeklyUsageQuery(q)
		if q == "" || a.Time != "" || a.Range != "" || a.Step != "" {
			return MetricsResult{}, &ParamError{"query", "supply a weekly Mandoline counter without time, range or step"}
		}
	} else if r.restricted {
		// kube_pod_info labels the pod namespace. Application series label the controller namespace.
		if q != "kube_pod_info" || len(r.Namespaces) == 0 {
			return MetricsResult{}, &ParamError{"query", "supply kube_pod_info for the allowed namespaces"}
		}
		names := r.Namespaces.List()
		for i, ns := range names {
			names[i] = regexp.QuoteMeta(ns)
		}
		q += "{namespace=~" + strconv.Quote(strings.Join(names, "|")) + "}"
	}
	end := now
	if a.Time != "" {
		t, err := time.Parse(time.RFC3339, a.Time)
		if err != nil {
			return MetricsResult{}, &ParamError{"time", "RFC 3339, such as 2026-11-30T09:00:00Z"}
		}
		end = t
	}
	values := url.Values{"query": {q}, "timeout": {queryTimeout}}
	if a.Range == "" {
		if a.Step != "" {
			return MetricsResult{}, &ParamError{"step", "needs range"}
		}
		values.Set("time", strconv.FormatInt(end.Unix(), 10))
		var data struct {
			ResultType string          `json:"resultType"`
			Result     json.RawMessage `json:"result"`
		}
		if err := r.Prom.get(ctx, "/api/v1/query", values, &data); err != nil {
			return MetricsResult{}, err
		}
		out := MetricsResult{ResultType: data.ResultType, Time: end.UTC().Format(time.RFC3339)}
		switch data.ResultType {
		case "vector":
			// A broad query has megabytes of series, and decoded they need several times
			// their size. So decode only the series that the answer shows.
			var vec []json.RawMessage
			if err := json.Unmarshal(data.Result, &vec); err != nil {
				return MetricsResult{}, err
			}
			out.Count, out.Truncated = len(vec), len(vec) > MaxSeries
			for _, raw := range vec[:min(len(vec), MaxSeries)] {
				var s struct {
					Metric map[string]string `json:"metric"`
					Value  [2]any            `json:"value"`
				}
				if err := json.Unmarshal(raw, &s); err != nil {
					return MetricsResult{}, err
				}
				out.Series = append(out.Series, Series{Labels: s.Metric, Value: fmt.Sprint(s.Value[1])})
			}
		case "scalar", "string":
			var v [2]any
			if err := json.Unmarshal(data.Result, &v); err != nil {
				return MetricsResult{}, err
			}
			out.Scalar = fmt.Sprint(v[1])
		case "matrix":
			return MetricsResult{}, &ParamError{"query", "a range selector such as up[5m] needs a function such as rate"}
		}
		if out.Series == nil {
			out.Series = []Series{}
		}
		return out, nil
	}
	rng, err := time.ParseDuration(a.Range)
	if err != nil || rng <= 0 || rng > MaxRange {
		return MetricsResult{}, &ParamError{"range", "a duration such as 1h or 24h, at most 168h"}
	}
	minStep := rng / MaxPoints
	step := minStep
	if a.Step != "" {
		if step, err = time.ParseDuration(a.Step); err != nil || step <= 0 {
			return MetricsResult{}, &ParamError{"step", "a duration such as 1m or 5m"}
		}
		if step < minStep {
			step = minStep
		}
	}
	if step < time.Second {
		step = time.Second
	}
	step = step.Round(time.Second)
	start := end.Add(-rng)
	values.Set("start", strconv.FormatInt(start.Unix(), 10))
	values.Set("end", strconv.FormatInt(end.Unix(), 10))
	values.Set("step", strconv.Itoa(int(step.Seconds())))
	// A broad range query has megabytes of series. One over the limit shows that
	// there are more.
	values.Set("limit", strconv.Itoa(MaxSeries+1))
	var data struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Metric map[string]string `json:"metric"`
			Values [][2]any          `json:"values"`
		} `json:"result"`
	}
	if err := r.Prom.get(ctx, "/api/v1/query_range", values, &data); err != nil {
		return MetricsResult{}, err
	}
	out := MetricsResult{
		ResultType: data.ResultType,
		Start:      start.UTC().Format(time.RFC3339),
		End:        end.UTC().Format(time.RFC3339),
		Step:       step.String(),
		Count:      len(data.Result),
		Series:     []Series{},
	}
	for i, s := range data.Result {
		if i == MaxSeries {
			out.Truncated = true
			break
		}
		pts := s.Values
		if len(pts) > MaxPoints+1 {
			pts, out.Truncated = pts[len(pts)-MaxPoints-1:], true
		}
		out.Series = append(out.Series, Series{Labels: s.Metric, Points: pts})
	}
	return out, nil
}

// Alert is one pending or firing alert.
type Alert struct {
	Name        string            `json:"name"`
	State       string            `json:"state"`
	Since       string            `json:"since,omitempty"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations,omitempty"`
	Value       string            `json:"value,omitempty"`
}

// AlertsResult is alerts' answer.
type AlertsResult struct {
	Alerts    []Alert `json:"alerts"`
	Count     int     `json:"count"`
	Truncated bool    `json:"truncated,omitempty"`
}

// AlertsArgs are alerts' arguments.
type AlertsArgs struct {
	State string `json:"state,omitempty"`
}

// maxAlerts bounds the alerts one call returns.
const maxAlerts = 50

// Alerts lists Prometheus' pending and firing alerts.
func (r *Reader) Alerts(ctx context.Context, a AlertsArgs) (AlertsResult, error) {
	switch a.State {
	case "", "firing", "pending":
	default:
		return AlertsResult{}, &ParamError{"state", "firing, pending or empty for both"}
	}
	var data struct {
		Alerts []struct {
			Labels      map[string]string `json:"labels"`
			Annotations map[string]string `json:"annotations"`
			State       string            `json:"state"`
			ActiveAt    string            `json:"activeAt"`
			Value       string            `json:"value"`
		} `json:"alerts"`
	}
	if err := r.Prom.get(ctx, "/api/v1/alerts", url.Values{}, &data); err != nil {
		return AlertsResult{}, err
	}
	out := AlertsResult{Alerts: []Alert{}}
	for _, al := range data.Alerts {
		if (r.restricted && !r.Namespaces[al.Labels["namespace"]]) || (a.State != "" && al.State != a.State) {
			continue
		}
		out.Count++
		if len(out.Alerts) == maxAlerts {
			out.Truncated = true
			continue
		}
		name := al.Labels["alertname"]
		labels := map[string]string{}
		for k, v := range al.Labels {
			if k != "alertname" {
				labels[k] = v
			}
		}
		out.Alerts = append(out.Alerts, Alert{
			Name: name, State: al.State, Since: al.ActiveAt, Labels: labels,
			Annotations: al.Annotations, Value: al.Value,
		})
	}
	return out, nil
}
