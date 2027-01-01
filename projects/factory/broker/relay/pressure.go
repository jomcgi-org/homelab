package relay

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/quota"
)

// QuotaPressure is the state of both provider windows in one shape. The factory
// paces new work with it (RFC 3 VAL-4). It is advice: each relay still decides
// about each call.
type QuotaPressure struct {
	Codex  ProviderPressure `json:"codex"`
	Claude ProviderPressure `json:"claude"`
}

// ProviderPressure is the stored reading of one provider. A provider without a
// reading has no ReceivedAt and a null MaxUsedPercent.
type ProviderPressure struct {
	// MaxUsedPercent is the highest use of a window that did not reset yet. It
	// is null when the provider reported no percentage, and null does not mean
	// zero. Claude reports one only with a rejection.
	MaxUsedPercent *int `json:"max_used_percent"`
	Warning        bool `json:"warning"`
	Exhausted      bool `json:"exhausted"`
	// ResetsAt is when the refusal, the warning or the fullest window ends.
	ResetsAt string `json:"resets_at,omitempty"`
	// ShedUntil is when a call that the relay refuses now is next worth a try.
	ShedUntil  string             `json:"shed_until,omitempty"`
	ReceivedAt string             `json:"received_at,omitempty"`
	Windows    []quota.ViewWindow `json:"windows,omitempty"`
}

// PressureHandler serves QuotaPressure from the stored readings. It calls no
// provider and claims no probe. As on /claude/quota, the query can name an
// atespace. Claude's ShedUntil then includes the calls that a warning sheds for
// that atespace.
func PressureHandler(codex *Relay, claude *Claude) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(QuotaPressure{
			Codex:  codex.pressure(codex.now()),
			Claude: claude.pressure(claude.now(), r.URL.Query().Get("atespace")),
		})
	})
}

func (rl *Relay) pressure(now time.Time) ProviderPressure {
	view := rl.quotaView(now)
	out := pressure(view)
	if until := quotaReset(view); !until.IsZero() {
		if due := rl.probeDue(rl.lastProbe.Load(), view.ReceivedAt); due.Before(until) {
			until = due
		}
		out.shed(now, until)
	}
	return out
}

func (c *Claude) pressure(now time.Time, atespace string) ProviderPressure {
	view := c.quotaView(now)
	out := pressure(view)
	if unix := c.warningReset.Load(); out.Warning && unix > 0 {
		// The window of the warning can end before the next reading.
		reset := time.Unix(unix, 0).UTC()
		if out.Warning = reset.After(now); out.Warning {
			out.ResetsAt = reset.Format(time.RFC3339)
		}
	}
	out.shed(now, c.shedUntil(now, atespace, view))
	return out
}

func (p *ProviderPressure) shed(now, until time.Time) {
	if until.After(now) {
		p.ShedUntil = until.UTC().Format(time.RFC3339Nano)
	}
}

func pressure(view quota.View) ProviderPressure {
	status := quotaStatus(view)
	out := ProviderPressure{
		MaxUsedPercent: status.MaxUsedPercent, Warning: status.Warning, Exhausted: status.Exhausted,
		ReceivedAt: status.ReceivedAt, Windows: view.Windows,
	}
	if status.Exhausted {
		out.ResetsAt = status.ResetsAt
	} else if reset := fullestReset(view); !reset.IsZero() {
		out.ResetsAt = reset.UTC().Format(time.RFC3339)
	}
	return out
}

// fullestReset is the reset of the most used open window, and the later one of
// two equal windows.
func fullestReset(view quota.View) time.Time {
	var until time.Time
	used := -1.0
	for _, w := range view.Windows {
		reset, err := time.Parse(time.RFC3339, w.ResetsAt)
		if w.Expired || err != nil || w.UsedPercent < used || w.UsedPercent == used && !reset.After(until) {
			continue
		}
		used, until = w.UsedPercent, reset
	}
	return until
}
