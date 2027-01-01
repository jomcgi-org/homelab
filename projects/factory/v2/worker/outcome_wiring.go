package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/jomcgi/homelab/projects/factory/v2/outcome"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
)

type httpOutcomeAuditorClient struct {
	BaseURL    string
	TokenFile  string
	HTTPClient *http.Client
}

var (
	_ schedules.EscapeScanStore = (*httpOutcomeAuditorClient)(nil)
	_ schedules.FixVerdictStore = (*httpOutcomeAuditorClient)(nil)
)

func (c *httpOutcomeAuditorClient) request(ctx context.Context, path string, in, out any) error {
	if c == nil || c.BaseURL == "" {
		return errors.New("outcome auditor: missing artifacts URL")
	}
	method := http.MethodGet
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		method = http.MethodPost
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, body)
	if err != nil {
		return err
	}
	if c.TokenFile != "" {
		tok, err := os.ReadFile(c.TokenFile)
		if err != nil {
			return err
		}
		if len(bytes.TrimSpace(tok)) == 0 {
			return errors.New("empty service account token")
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	}
	req.Header.Set("Content-Type", "application/json")
	client := c.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxLiveHTTPBytes+1))
	if err != nil {
		return err
	}
	if err := conflict.WrapHTTPStatus(resp.StatusCode, "outcome "+method+" "+path, ""); err != nil {
		return err
	}
	if len(raw) > maxLiveHTTPBytes {
		return errors.New("outcome response too large")
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

const (
	auditorPath = "/internal/v1/outcome/"
	scanPath    = auditorPath + "escape-scans/"
	fixesPath   = auditorPath + "fix-verdicts"
	passesPath  = "/internal/v1/passes/"
)

func utcParam(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
func (c *httpOutcomeAuditorClient) NextDueScan(ctx context.Context, now time.Time) (*schedules.DueEscapeScan, error) {
	var d *schedules.DueEscapeScan
	err := c.request(ctx, scanPath+"next?now="+utcParam(now), nil, &d)
	return d, err
}

func (c *httpOutcomeAuditorClient) PersistScanBound(ctx context.Context, id string, since, until time.Time) error {
	return c.request(ctx, scanPath+url.PathEscape(id)+"/bound", outcome.ScanBound{Since: since, Until: until}, nil)
}

func (c *httpOutcomeAuditorClient) CommitEscapePage(ctx context.Context, id string, found []schedules.EscapeFinding, next time.Time, sha string, done, partial bool, at time.Time) error {
	return c.request(ctx, scanPath+url.PathEscape(id)+"/commit", outcome.ScanPage{Found: found, Next: next, NextSHA: sha, Done: done, Partial: partial, At: at}, nil)
}

func (c *httpOutcomeAuditorClient) DeferScan(ctx context.Context, id string, retry time.Time) error {
	return c.request(ctx, scanPath+url.PathEscape(id)+"/failure", outcome.ScanFailure{RetryAt: retry, DeferOnly: true}, nil)
}

func (c *httpOutcomeAuditorClient) RecordScanFailure(ctx context.Context, id string, retry time.Time) error {
	return c.request(ctx, scanPath+url.PathEscape(id)+"/failure", outcome.ScanFailure{RetryAt: retry}, nil)
}

func (c *httpOutcomeAuditorClient) ListDueFixes(ctx context.Context, project string, before time.Time, limit int) ([]schedules.FixRecord, error) {
	return c.listFixes(ctx, url.Values{"project": {project}, "due_before": {utcParam(before)}, "limit": {strconv.Itoa(limit)}})
}

func (c *httpOutcomeAuditorClient) listFixes(ctx context.Context, q url.Values) ([]schedules.FixRecord, error) {
	var rows []schedules.FixRecord
	err := c.request(ctx, fixesPath+"?"+q.Encode(), nil, &rows)
	return rows, err
}

func (c *httpOutcomeAuditorClient) GetRelease(ctx context.Context) (*schedules.ArgoRelease, error) {
	var release *schedules.ArgoRelease
	err := c.request(ctx, auditorPath+"argo-release", nil, &release)
	return release, err
}

func (c *httpOutcomeAuditorClient) FindMergedPR(ctx context.Context, key string) (*schedules.MergedFixPR, error) {
	var pr *schedules.MergedFixPR
	err := c.request(ctx, fixesPath+"/"+url.PathEscape(key)+"/merged-pr", nil, &pr)
	return pr, err
}

func (c *httpOutcomeAuditorClient) IsPRReverted(ctx context.Context, key string, pr int) (bool, error) {
	var reverted bool
	err := c.request(ctx, fixesPath+"/"+url.PathEscape(key)+"/reverted?pr_number="+strconv.Itoa(pr), nil, &reverted)
	return reverted, err
}

func (c *httpOutcomeAuditorClient) ReadSettlement(ctx context.Context, r schedules.FixRecord) (schedules.FixSettlementStatus, error) {
	var st schedules.FixSettlementStatus
	err := c.request(ctx, fixesPath+"/"+url.PathEscape(r.IssueKey)+"/settlement", nil, &st)
	return st, err
}

func (c *httpOutcomeAuditorClient) MeasureMetric(ctx context.Context, project, metric string, from, to time.Time) (schedules.MetricMeasurement, error) {
	var m schedules.MetricMeasurement
	q := url.Values{"project": {project}, "metric": {metric}, "from": {utcParam(from)}, "to": {utcParam(to)}}
	err := c.request(ctx, auditorPath+"metrics/measure?"+q.Encode(), nil, &m)
	return m, err
}

func (c *httpOutcomeAuditorClient) transition(ctx context.Context, key string, t outcome.Transition) error {
	return c.request(ctx, fixesPath+"/"+url.PathEscape(key)+"/transition", t, nil)
}

func (c *httpOutcomeAuditorClient) MarkMerged(ctx context.Context, key string, pr schedules.MergedFixPR) error {
	return c.transition(ctx, key, outcome.Transition{Action: "mark_merged", PR: pr})
}

func (c *httpOutcomeAuditorClient) MarkDropped(ctx context.Context, key, from, reason string) error {
	return c.transition(ctx, key, outcome.Transition{Action: "mark_dropped", FromState: from, Reason: reason})
}

func (c *httpOutcomeAuditorClient) MarkObserving(ctx context.Context, key string, at time.Time, revision string, end time.Time) error {
	return c.transition(ctx, key, outcome.Transition{Action: "mark_observing", At: at, Revision: revision, WindowEnd: end})
}

func (c *httpOutcomeAuditorClient) ExtendWindow(ctx context.Context, key string, expected, end time.Time) error {
	return c.transition(ctx, key, outcome.Transition{Action: "extend_window", ExpectedWindowEnd: expected, WindowEnd: end})
}

func (c *httpOutcomeAuditorClient) WriteVerdictOnce(ctx context.Context, key string, end time.Time, out schedules.FixOutcome, before, after schedules.MetricMeasurement, at time.Time) (bool, error) {
	var written bool
	err := c.request(ctx, fixesPath+"/"+url.PathEscape(key)+"/transition", outcome.Transition{Action: "write_verdict_once", ExpectedWindowEnd: end, Outcome: out, Before: before, After: after, At: at}, &written)
	return written, err
}

func (c *httpOutcomeAuditorClient) MarkCommented(ctx context.Context, key string, at time.Time) error {
	return c.transition(ctx, key, outcome.Transition{Action: "mark_commented", At: at})
}

func (c *httpOutcomeAuditorClient) TouchChecked(ctx context.Context, key string, at time.Time) error {
	return c.transition(ctx, key, outcome.Transition{Action: "touch_checked", At: at})
}

func (c *httpOutcomeAuditorClient) GetPassState(ctx context.Context, name string) (outcome.PassState, error) {
	var st outcome.PassState
	err := c.request(ctx, passesPath+url.PathEscape(name)+"/state", nil, &st)
	return st, err
}

func (c *httpOutcomeAuditorClient) getRun(ctx context.Context, turn string) (*outcome.PassRun, error) {
	var r *outcome.PassRun
	err := c.request(ctx, passesPath+"runs/"+url.PathEscape(turn)+"/receipt", nil, &r)
	return r, err
}

func (c *httpOutcomeAuditorClient) summary(ctx context.Context) (outcome.Summary, error) {
	var a outcome.Summary
	err := c.request(ctx, auditorPath+"summary", nil, &a)
	return a, err
}

type outcomeAuditorMetrics struct {
	rate, available, perMerge, perMergeAvailable, stepIns, merges prometheus.Gauge
	defects, verdicts                                             *prometheus.GaugeVec
	runs                                                          *prometheus.CounterVec
}

func newOutcomeAuditorMetrics(reg prometheus.Registerer) *outcomeAuditorMetrics {
	gauge := func(name, help string) prometheus.Gauge {
		return prometheus.NewGauge(prometheus.GaugeOpts{Name: "factory_v2_" + name, Help: help})
	}
	m := &outcomeAuditorMetrics{
		rate:              gauge("escape_rate_14d", "Confirmed defects per factory merge in the latest complete UTC week."),
		available:         gauge("escape_rate_14d_available", "Whether a complete merge week exists."),
		perMerge:          gauge("human_step_ins_per_merged_item_7d", "Human interventions per merged factory item in seven days."),
		perMergeAvailable: gauge("human_step_ins_per_merged_item_7d_available", "Whether a seven-day step-in rate is available."),
		stepIns:           gauge("human_step_ins_7d", "Human interventions in seven days."),
		merges:            gauge("factory_merges_7d", "Distinct factory items merged in seven days."),
		defects:           prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "factory_v2_escaped_defects_total", Help: "Defects by current classification."}, []string{"state"}),
		verdicts:          prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "factory_v2_fix_verdicts_total", Help: "Fixes by current state and verdict."}, []string{"state", "verdict"}),
		runs:              prometheus.NewCounterVec(prometheus.CounterOpts{Name: "factory_v2_scheduled_pass_runs_total", Help: "Durable scheduled pass outcomes."}, []string{"pass_name", "status"}),
	}
	if reg != nil {
		reg.MustRegister(m.rate, m.available, m.perMerge, m.perMergeAvailable, m.stepIns, m.merges, m.defects, m.verdicts, m.runs)
	}
	return m
}

func (m *outcomeAuditorMetrics) refresh(a outcome.Summary) {
	if m == nil {
		return
	}
	m.available.Set(0)
	if a.EscapeRate != nil {
		m.rate.Set(*a.EscapeRate)
		m.available.Set(1)
	}
	if a.StepInsPerMergedItem != nil {
		m.perMerge.Set(*a.StepInsPerMergedItem)
		m.perMergeAvailable.Set(1)
	} else {
		m.perMerge.Set(0)
		m.perMergeAvailable.Set(0)
	}
	m.stepIns.Set(float64(a.StepIns7d))
	m.merges.Set(float64(a.FactoryMerges7d))
	for _, state := range []string{"confirmed", "unconfirmed", "rejected", "candidate"} {
		m.defects.WithLabelValues(state).Set(float64(a.DefectCounts[state]))
	}
	m.verdicts.Reset()
	for _, v := range a.VerdictCounts {
		m.verdicts.WithLabelValues(v.State, v.Verdict).Set(float64(v.Count))
	}
}

func (b *liveAgentPassBackend) record(ctx context.Context, r outcome.PassRun) error {
	if b.Outcome == nil {
		return nil
	}
	var changed bool
	if err := b.Outcome.request(ctx, passesPath+"runs", r, &changed); err != nil {
		return fmt.Errorf("record pass: %w", err)
	}
	if changed && b.Metrics != nil && r.Status != "staged" {
		b.Metrics.runs.WithLabelValues(r.PassName, r.Status).Inc()
	}
	return nil
}
