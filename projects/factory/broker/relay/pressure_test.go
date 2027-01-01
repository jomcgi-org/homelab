package relay

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/quota"
)

func TestQuotaPressure(t *testing.T) {
	const grantName, shedSpace = "codex-primary", "factory-r-homelab-review"
	start := time.Date(2026, 4, 18, 12, 0, 0, 0, time.UTC)
	soon, later := start.Add(3*time.Hour), start.Add(72*time.Hour)
	stamp := func(at time.Time) string { return at.Format(time.RFC3339) }
	due := start.Add(DefaultQuotaProbeInterval)
	received := stamp(start)
	percent := func(n int) *int { return &n }
	window := func(name string, used float64, reset time.Time) quota.Window {
		return quota.Window{Name: name, UsedPercent: used, WindowMinutes: 300, ResetsAt: stamp(reset)}
	}

	for name, tc := range map[string]struct {
		codex, claude string // the status of each reading, empty for none
		windows       []quota.Window
		claudeWindows []quota.Window
		warningReset  time.Time
		after         time.Duration
		atespace      string
		want          QuotaPressure
	}{
		"no reading": {},
		"the fullest window": {
			codex: "allowed", windows: []quota.Window{window("primary", 12, soon), window("secondary", 64.9, later)},
			want: QuotaPressure{Codex: ProviderPressure{MaxUsedPercent: percent(64), ResetsAt: stamp(later), ReceivedAt: received}},
		},
		"a window that did reset does not count": {
			codex: "allowed", windows: []quota.Window{window("primary", 97, soon), window("secondary", 30, later)}, after: 4 * time.Hour,
			want: QuotaPressure{Codex: ProviderPressure{MaxUsedPercent: percent(30), ResetsAt: stamp(later), ReceivedAt: received}},
		},
		"both warn": {
			codex: "warning", claude: "warning", windows: []quota.Window{window("primary", 82, soon)}, warningReset: soon,
			want: QuotaPressure{
				Codex:  ProviderPressure{MaxUsedPercent: percent(82), Warning: true, ResetsAt: stamp(soon), ReceivedAt: received},
				Claude: ProviderPressure{Warning: true, ResetsAt: stamp(soon), ReceivedAt: received},
			},
		},
		"the warning sheds the named atespace": {
			claude: "warning", warningReset: soon, atespace: shedSpace,
			want: QuotaPressure{Claude: ProviderPressure{Warning: true, ResetsAt: stamp(soon), ShedUntil: stamp(due), ReceivedAt: received}},
		},
		"the window of the warning ended": {
			claude: "warning", warningReset: soon, after: 3 * time.Hour, atespace: shedSpace,
			want: QuotaPressure{Claude: ProviderPressure{ReceivedAt: received}},
		},
		"both refuse": {
			codex: "rejected", claude: "rejected",
			windows: []quota.Window{window("primary", 100, soon), window("secondary", 100, later)}, claudeWindows: []quota.Window{window("unified", 100, soon)},
			want: QuotaPressure{
				// The Codex relay sends one probe before the reset.
				Codex:  ProviderPressure{MaxUsedPercent: percent(100), Exhausted: true, ResetsAt: stamp(later), ShedUntil: stamp(due), ReceivedAt: received},
				Claude: ProviderPressure{MaxUsedPercent: percent(100), Exhausted: true, ResetsAt: stamp(soon), ShedUntil: stamp(soon), ReceivedAt: received},
			},
		},
		"the refusal ended": {
			codex: "rejected", claude: "rejected", after: 4 * time.Hour,
			windows: []quota.Window{window("primary", 100, soon)}, claudeWindows: []quota.Window{window("unified", 100, soon)},
			want: QuotaPressure{Codex: ProviderPressure{ReceivedAt: received}, Claude: ProviderPressure{ReceivedAt: received}},
		},
		"a refusal without a reset": {
			claude: "rejected",
			want:   QuotaPressure{Claude: ProviderPressure{Exhausted: true, ShedUntil: stamp(due), ReceivedAt: received}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			store := quota.NewStore()
			put := func(grant, provider, status string, windows []quota.Window) {
				t.Helper()
				if status == "" {
					return
				}
				obs := quota.Observation{ObservedAt: start.Format(time.RFC3339Nano), Status: status, Windows: windows}
				if err := store.PutGrant(grant, provider, obs, start); err != nil {
					t.Fatal(err)
				}
			}
			put(grantName, QuotaProvider, tc.codex, tc.windows)
			put(ClaudeQuotaProvider, ClaudeQuotaProvider, tc.claude, tc.claudeWindows)
			now := func() time.Time { return start.Add(tc.after) }
			codex := &Relay{Quota: store, Tokens: &grantOnly{grantName}, Now: now}
			claude := &Claude{Quota: store, Now: now, ShedOnWarningAtespaces: []string{shedSpace}}
			if !tc.warningReset.IsZero() {
				claude.warningReset.Store(tc.warningReset.Unix())
			}

			tc.want.Codex.Windows = codex.quotaView(now()).Windows
			tc.want.Claude.Windows = claude.quotaView(now()).Windows

			// A read claims no probe, so the second one is equal.
			for range 2 {
				rec := httptest.NewRecorder()
				PressureHandler(codex, claude).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/quota/pressure?atespace="+tc.atespace, nil))
				want, err := json.Marshal(tc.want)
				if err != nil {
					t.Fatal(err)
				}
				if got := rec.Body.String(); rec.Code != http.StatusOK || got != string(want)+"\n" {
					t.Fatalf("pressure = %d %s, want %s", rec.Code, got, want)
				}
			}
			if codex.lastProbe.Load() != 0 || claude.lastProbe.Load() != 0 {
				t.Fatal("a read claimed a probe")
			}
		})
	}
}

// A consumer must see an unknown percentage as null, not as zero.
func TestQuotaPressureShape(t *testing.T) {
	rec := httptest.NewRecorder()
	PressureHandler(&Relay{}, &Claude{}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/quota/pressure", nil))
	const unknown = `{"max_used_percent":null,"warning":false,"exhausted":false}`
	if want := `{"codex":` + unknown + `,"claude":` + unknown + "}\n"; rec.Body.String() != want {
		t.Fatalf("pressure = %s, want %s", rec.Body, want)
	}
}
