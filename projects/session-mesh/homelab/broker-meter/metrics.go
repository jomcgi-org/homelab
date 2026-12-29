package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"path"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const scrapeTimeout = 3 * time.Second

// meterMetrics holds the counters of this process. No label names an actor, a
// request, a reservation or a token.
type meterMetrics struct {
	rpcs         *prometheus.CounterVec
	refusals     *prometheus.CounterVec
	tokens       *prometheus.CounterVec
	refills      prometheus.Counter
	scrapeErrors prometheus.Counter
}

func newMeterMetrics() *meterMetrics {
	m := &meterMetrics{
		rpcs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "broker_meter_rpc_requests_total",
			Help: "Meter RPCs by method and gRPC status code.",
		}, []string{"method", "code"}),
		refusals: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "broker_meter_refusals_total",
			Help: "Reserve and Settle calls that a limit refused, by the limit.",
		}, []string{"reason"}),
		tokens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "broker_meter_usage_tokens_total",
			Help: "Tokens in committed usage events by model and kind. Cached tokens are part of the input tokens.",
		}, []string{"model", "kind"}),
		refills: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "broker_meter_refills_total",
			Help: "Account rows that this replica topped up to their daily budget.",
		}),
		scrapeErrors: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "broker_meter_scrape_errors_total",
			Help: "Failed ledger reads during a metrics scrape.",
		}),
	}
	// increase() does not count the first sample of a new series, so an alert
	// on the first refusal needs each series to start at zero.
	for _, method := range []string{"Reserve", "Settle", "EmitUsage", "Allocate", "Transfer", "Reclaim", "GetBalance"} {
		for c := codes.OK; c <= codes.Unauthenticated; c++ {
			m.rpcs.WithLabelValues(method, c.String())
		}
	}
	for _, r := range refusals {
		m.refusals.WithLabelValues(string(r))
	}
	return m
}

func (m *meterMetrics) countRPC(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
	resp, err := next(ctx, req)
	m.rpcs.WithLabelValues(path.Base(info.FullMethod), status.Code(err).String()).Inc()
	if refused := refusal(""); errors.As(err, &refused) {
		m.refusals.WithLabelValues(string(refused)).Inc()
	}
	return resp, err
}

// countTokens takes events that the ledger committed. A replayed event is not
// among them. The model of a token event equals the model of its reservation.
func (m *meterMetrics) countTokens(events []UsageEnvelope) {
	for _, e := range events {
		if e.Tokens == nil {
			continue
		}
		for kind, n := range map[string]uint64{
			"input": e.Tokens.InputTokens, "cached": e.Tokens.CachedTokens, "output": e.Tokens.OutputTokens,
		} {
			m.tokens.WithLabelValues(e.Tokens.Model, kind).Add(float64(n))
		}
	}
}

func (m *meterMetrics) handler(store LedgerStore) http.Handler {
	reg := prometheus.NewRegistry()
	reg.MustRegister(m.rpcs, m.refusals, m.tokens, m.refills, m.scrapeErrors, ledgerCollector{store, m.scrapeErrors})
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok\n"))
	})
	return mux
}

var (
	accountFunded = accountDesc("funded_microdollars", "Total microdollars ever funded for the account prefix.")
	accountUsed   = accountDesc("used_microdollars", "Microdollars spent or held by the account prefix.")
	accountLeft   = accountDesc("remaining_microdollars", "Microdollars that the account prefix can still reserve.")
	accountBudget = accountDesc("daily_budget_microdollars", "Rolling budget per UTC day. Zero means no refill.")
	accountRefill = accountDesc("last_refill_timestamp_seconds", "Unix time of the last refill of the account prefix.")
	activeHolds   = prometheus.NewDesc("broker_meter_active_reservations", "Reservations with an open lease.", nil, nil)
	pendingUsage  = prometheus.NewDesc("broker_meter_pending_usage_events", "Committed usage events that wait for delivery.", nil, nil)
)

func accountDesc(name, help string) *prometheus.Desc {
	return prometheus.NewDesc("broker_meter_account_"+name, help, []string{"path"}, nil)
}

// ledgerCollector reads the ledger on each scrape. A failed read exports no
// gauge, because a stale or zero balance would look like a real one.
type ledgerCollector struct {
	store  LedgerStore
	errors prometheus.Counter
}

func (c ledgerCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{accountFunded, accountUsed, accountLeft, accountBudget, accountRefill, activeHolds, pendingUsage} {
		ch <- d
	}
}

func (c ledgerCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), scrapeTimeout)
	defer cancel()
	s, err := c.store.snapshot(ctx)
	if err != nil {
		c.errors.Inc()
		slog.Warn("meter ledger scrape failed", "error", err)
		return
	}
	gauge := func(d *prometheus.Desc, v int64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, float64(v), labels...)
	}
	for _, a := range s.accounts {
		gauge(accountFunded, a.funded, a.path)
		gauge(accountUsed, a.used, a.path)
		gauge(accountLeft, a.funded-a.used, a.path)
		gauge(accountBudget, a.dailyBudget, a.path)
		gauge(accountRefill, a.refilledAt.Unix(), a.path)
	}
	gauge(activeHolds, s.active)
	gauge(pendingUsage, s.pending)
}
