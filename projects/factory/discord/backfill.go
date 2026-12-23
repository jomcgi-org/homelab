package discord

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// DefaultBackfillInterval is the wait between the end of one backfill pass
// and the start of the next.
const DefaultBackfillInterval = 6 * time.Hour

// maxServerWait bounds the wait for a server's GUILD_CREATE, which follows
// READY. A pass without it would write #unknown-channel into stored days.
const maxServerWait = 30 * time.Second

// Backfill runs the history Importer inside the bridge (HOME-836): one pass
// after the gateway is ready, then one pass each Interval after the last
// pass ends. A pass makes the stored days of each server with `history: true`
// match Discord, in turn. Today is left to live ingest, so a pass after the
// first writes only the days that finished or changed since. A failed server
// or pass logs and waits for the next pass; it never stops the bridge.
type Backfill struct {
	// Importer does the work. Its Workers and Pace set the pass's priority;
	// Observe is the Backfill's own.
	Importer *Importer
	Interval time.Duration
	Metrics  *BackfillMetrics
	Log      *slog.Logger
	// After waits between passes; time.After when nil (tests replace it).
	After func(time.Duration) <-chan time.Time
	Now   func() time.Time
}

// Run waits for ready, then runs passes until ctx ends.
func (b *Backfill) Run(ctx context.Context, ready <-chan struct{}) {
	select {
	case <-ctx.Done():
		return
	case <-ready:
	}
	if b.Metrics != nil {
		b.Importer.Observe = b.Metrics.observe
	}
	for {
		b.pass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-b.after(b.interval()):
		}
	}
}

// pass imports each history server once. A panic ends the pass, not the
// bridge.
func (b *Backfill) pass(ctx context.Context) {
	failed := false
	defer func() {
		if r := recover(); r != nil {
			b.Log.Error("history backfill panicked", "panic", fmt.Sprint(r))
			failed = true
		}
		if ctx.Err() != nil {
			return // Shutdown: the pass did not finish.
		}
		if b.Metrics != nil {
			b.Metrics.finish(failed, b.now())
		}
	}()
	start := b.now()
	var total ImportStats
	for _, gid := range b.Importer.Config.HistoryGuilds() {
		var stats ImportStats
		err := b.awaitServer(ctx, gid)
		if err == nil {
			stats, err = b.Importer.RunGuild(ctx, gid)
		}
		total.add(stats)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			failed = true
			b.Log.Warn("history backfill failed for a server; the next pass tries again",
				"guild", gid, "retained", stats.Retained, "repaired", stats.Repaired,
				"removed", stats.Removed, "skipped", stats.Skipped, "error", err)
			continue
		}
		if b.Metrics != nil {
			b.Metrics.caughtUp(gid, stats.Retained+stats.Repaired+stats.Removed == 0)
		}
	}
	b.Log.Info("history backfill pass finished", "channels", total.Channels, "partial", total.Partial, "retained", total.Retained,
		"repaired", total.Repaired, "removed", total.Removed, "skipped", total.Skipped, "failed", failed,
		"duration", b.now().Sub(start).String(), "next", b.interval().String())
}

func (b *Backfill) awaitServer(ctx context.Context, gid string) error {
	for waited := time.Duration(0); !b.Importer.Places.Cached(gid); waited += time.Second {
		if waited >= maxServerWait {
			return errors.New("the gateway did not send the server")
		}
		if err := b.Importer.sleep(ctx, time.Second); err != nil {
			return err
		}
	}
	return nil
}

func (b *Backfill) interval() time.Duration {
	if b.Interval > 0 {
		return b.Interval
	}
	return DefaultBackfillInterval
}

func (b *Backfill) after(d time.Duration) <-chan time.Time {
	if b.After != nil {
		return b.After(d)
	}
	return time.After(d)
}

func (b *Backfill) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

// BackfillMetrics is the backfill's Prometheus metrics. The guild label
// takes only allowlisted server IDs, from the policy.
type BackfillMetrics struct {
	Documents    *prometheus.CounterVec // guild, outcome
	Passes       *prometheus.CounterVec // result
	LastFinished prometheus.Gauge
	CaughtUp     *prometheus.GaugeVec // guild
}

// NewBackfillMetrics registers the metrics with reg; a nil reg leaves them
// unregistered.
func NewBackfillMetrics(reg prometheus.Registerer) *BackfillMetrics {
	m := &BackfillMetrics{
		Documents: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_discord_backfill_documents_total",
			Help: "Stored channel-days the backfill checked, by guild and outcome (retained: a missing day; repaired: a day that differed from Discord; removed: a day with no message left; skipped: no change).",
		}, []string{"guild", "outcome"}),
		Passes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_discord_backfill_passes_total",
			Help: "Backfill passes that ended, by result (success, failure). A failure is a pass where a server failed.",
		}, []string{"result"}),
		LastFinished: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "factory_discord_backfill_last_pass_finished_timestamp_seconds",
			Help: "Unix time the last backfill pass ended, with any result.",
		}),
		CaughtUp: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "factory_discord_backfill_caught_up",
			Help: "1 when the guild's last successful backfill changed no document: its memory before today matches Discord, in the channels that the bot can read.",
		}, []string{"guild"}),
	}
	if reg != nil {
		reg.MustRegister(m.Documents, m.Passes, m.LastFinished, m.CaughtUp)
	}
	return m
}

func (m *BackfillMetrics) observe(guildID, outcome string) {
	m.Documents.WithLabelValues(guildID, outcome).Inc()
}

func (m *BackfillMetrics) caughtUp(guildID string, done bool) {
	v := 0.0
	if done {
		v = 1
	}
	m.CaughtUp.WithLabelValues(guildID).Set(v)
}

func (m *BackfillMetrics) finish(failed bool, at time.Time) {
	result := "success"
	if failed {
		result = "failure"
	}
	m.Passes.WithLabelValues(result).Inc()
	m.LastFinished.Set(float64(at.Unix()))
}
