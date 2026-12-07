package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/reaper"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/protobuf/encoding/protowire"
)

func healActor(atespace string, state uint64) []byte {
	field := func(n protowire.Number, v []byte) []byte {
		return protowire.AppendBytes(protowire.AppendTag(nil, n, protowire.BytesType), v)
	}
	status := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), state)
	return append(field(1, field(1, []byte(atespace))), field(5, status)...)
}

type healSessions struct {
	creator string
	fail    int // RevertSession fails this many times
	reverts []string
	deletes int
}

func (f *healSessions) GetSession(_ context.Context, id string) (*kagent.Session, error) {
	return &kagent.Session{ID: id, Creator: f.creator, State: kagent.RuntimeReady}, nil
}

func (f *healSessions) RevertSession(_ context.Context, id string) (*kagent.Session, error) {
	f.reverts = append(f.reverts, id)
	if f.fail > 0 {
		f.fail--
		return nil, errors.New("unavailable")
	}
	return &kagent.Session{ID: id, Creator: f.creator, State: kagent.RuntimeReady}, nil
}

func newTestHealer(t *testing.T, claims *[]string, actors map[string][]byte, s *healSessions, clock *time.Time) *healer {
	t.Helper()
	outcomes, wedged := newHealMetrics("factory-reviewer", prometheus.NewRegistry())
	held := func() []healClaim {
		out := make([]healClaim, 0, len(*claims))
		for _, id := range *claims {
			out = append(out, healClaim{id, "executor-" + id})
		}
		return out
	}
	return &healer{
		owner:  "factory-reviewer",
		claims: func(context.Context) ([]healClaim, error) { return held(), nil },
		// By default a fresh sample holds exactly the wedged claims.
		present: func(context.Context) (map[healClaim]bool, error) {
			out := map[healClaim]bool{}
			for _, c := range held() {
				out[c] = true
			}
			return out, nil
		},
		actor: func(_ context.Context, id string) ([]byte, error) {
			if p, ok := actors[id]; ok {
				return p, nil
			}
			return nil, sql.ErrNoRows
		},
		sessions:  s,
		principal: func() (string, error) { return "reviewer", nil },
		now:       func() time.Time { return *clock },
		outcomes:  outcomes,
		wedged:    wedged,
		log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		state:     map[string]*healState{},
	}
}

func TestHealerRevertsACrashedWedgedSessionOfItsCreator(t *testing.T) {
	clock := time.Unix(0, 0)
	claims := []string{"s1", "coder", "suspending"}
	actors := map[string][]byte{
		"s1":         healActor("factory-r-homelab-review", 5),
		"coder":      healActor("factory-r-homelab", 5),        // another creator's session
		"suspending": healActor("factory-r-homelab-review", 3), // the reaper's case
	}
	s := &healSessions{creator: "reviewer"}
	h := newTestHealer(t, &claims, actors, s, &clock)
	if err := h.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(s.reverts) != 1 || s.reverts[0] != "s1" {
		t.Fatalf("reverts = %v, want only s1", s.reverts)
	}
	if got := testutil.ToFloat64(h.outcomes.WithLabelValues("reverted")); got != 1 {
		t.Fatalf("reverted = %v, want 1", got)
	}
	if got := testutil.ToFloat64(h.outcomes.WithLabelValues("skipped")); got != 1 {
		t.Fatalf("skipped = %v, want 1 (the suspending actor)", got)
	}
	_ = h.pass(context.Background())
	if got := testutil.ToFloat64(h.outcomes.WithLabelValues("skipped")); got != 1 {
		t.Fatalf("skipped = %v after a second pass, want 1", got)
	}
	if got := testutil.ToFloat64(h.wedged); got != 2 {
		t.Fatalf("wedged = %v, want 2", got)
	}
}

// A session that never heals gets healTries reverts, spaced by a doubling
// backoff, then one gave_up, and nothing more.
func TestHealerBacksOffAndGivesUpAfterTheCap(t *testing.T) {
	clock := time.Unix(0, 0)
	claims := []string{"s1"}
	actors := map[string][]byte{"s1": healActor("factory-r-homelab-review", 5)}
	s := &healSessions{creator: "reviewer", fail: 100}
	h := newTestHealer(t, &claims, actors, s, &clock)
	step := func(d time.Duration) {
		clock = clock.Add(d)
		if err := h.pass(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	step(0)
	step(time.Minute) // inside the 5 min backoff
	if len(s.reverts) != 1 {
		t.Fatalf("reverts = %d after the backoff, want 1", len(s.reverts))
	}
	step(5 * time.Minute)
	step(9 * time.Minute) // inside the 10 min backoff
	step(time.Minute)
	if len(s.reverts) != healTries {
		t.Fatalf("reverts = %d, want %d", len(s.reverts), healTries)
	}
	for i := 0; i < 5; i++ {
		step(time.Hour)
	}
	if len(s.reverts) != healTries || s.deletes != 0 {
		t.Fatalf("reverts = %d, deletes = %d; want the cap and no deletes", len(s.reverts), s.deletes)
	}
	if got := testutil.ToFloat64(h.outcomes.WithLabelValues("gave_up")); got != 1 {
		t.Fatalf("gave_up = %v, want 1", got)
	}
	if got := testutil.ToFloat64(h.outcomes.WithLabelValues("failed")); got != healTries {
		t.Fatalf("failed = %v, want %d", got, healTries)
	}
	// A pass that cannot read the actor keeps the schedule: no extra tries.
	delete(actors, "s1")
	step(time.Hour)
	actors["s1"] = healActor("factory-r-homelab-review", 5)
	step(time.Hour)
	if len(s.reverts) != healTries || testutil.ToFloat64(h.outcomes.WithLabelValues("gave_up")) != 1 {
		t.Fatalf("reverts = %d after an unreadable pass, want %d and one gave_up", len(s.reverts), healTries)
	}
	// The claim clears: a later wedge of the same session starts again.
	claims = nil
	step(time.Minute)
	claims = []string{"s1"}
	s.fail = 0
	step(time.Minute)
	if len(s.reverts) != healTries+1 {
		t.Fatalf("reverts = %d after a new wedge, want %d", len(s.reverts), healTries+1)
	}
}

func TestHealerRefusesAnotherCreatorsSession(t *testing.T) {
	clock := time.Unix(0, 0)
	claims := []string{"s1"}
	actors := map[string][]byte{"s1": healActor("factory-r-homelab-review", 5)}
	s := &healSessions{creator: "someone-else"}
	h := newTestHealer(t, &claims, actors, s, &clock)
	_ = h.pass(context.Background())
	if len(s.reverts) != 0 {
		t.Fatalf("reverted %v as the wrong creator", s.reverts)
	}
	if got := testutil.ToFloat64(h.outcomes.WithLabelValues("failed")); got != 1 {
		t.Fatalf("failed = %v, want 1", got)
	}
}

func TestWedgedClaimQueryLooksBackHealAfter(t *testing.T) {
	if q := wedgedClaimQuery(); !strings.Contains(q, "offset 10m == 1") || !strings.Contains(q, "< 35") {
		t.Fatalf("query = %s", q)
	}
}

// A RUNNING actor is the front autoConfirm's case; the healer never reverts it.
func TestHealerSkipsARunningSession(t *testing.T) {
	clock := time.Unix(0, 0)
	claims := []string{"run"}
	actors := map[string][]byte{"run": healActor("factory-r-homelab-review", 2)}
	s := &healSessions{creator: "reviewer"}
	h := newTestHealer(t, &claims, actors, s, &clock)
	_ = h.pass(context.Background())
	if len(s.reverts) != 0 || testutil.ToFloat64(h.outcomes.WithLabelValues("skipped")) != 1 {
		t.Fatalf("reverts = %v, skipped = %v", s.reverts, testutil.ToFloat64(h.outcomes.WithLabelValues("skipped")))
	}
}

// A SUSPENDED actor under a wedged claim had a suspend that took effect after
// kagent stopped waiting (2026-12-05). The healer reverts it as its creator and
// counts cleared_stale once the claim leaves a fresh sample.
func TestHealerClearsTheStaleClaimOfASuspendedSession(t *testing.T) {
	clock := time.Unix(0, 0)
	claims := []string{"s1"}
	actors := map[string][]byte{"s1": healActor("factory-r-homelab-review", reaper.StateSuspended)}
	s := &healSessions{creator: "reviewer"}
	h := newTestHealer(t, &claims, actors, s, &clock)
	if err := h.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(s.reverts) != 1 || s.reverts[0] != "s1" {
		t.Fatalf("reverts = %v, want s1", s.reverts)
	}
	if got := testutil.ToFloat64(h.outcomes.WithLabelValues("cleared_stale")); got != 0 {
		t.Fatalf("cleared_stale = %v before the claim left the sample, want 0", got)
	}
	// The claim leaves the wedged query, but the sample is stale: no count yet.
	claims = nil
	h.present = func(context.Context) (map[healClaim]bool, error) { return nil, errors.New("stale sample") }
	clock = clock.Add(time.Minute)
	if err := h.pass(context.Background()); err == nil {
		t.Fatal("pass hid the failed present query")
	}
	if got := testutil.ToFloat64(h.outcomes.WithLabelValues("cleared_stale")); got != 0 {
		t.Fatalf("cleared_stale = %v without a fresh sample, want 0", got)
	}
	// A fresh sample without the claim confirms the clear, once.
	h.present = func(context.Context) (map[healClaim]bool, error) { return map[healClaim]bool{}, nil }
	for i := 0; i < 2; i++ {
		clock = clock.Add(time.Minute)
		if err := h.pass(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if got := testutil.ToFloat64(h.outcomes.WithLabelValues("cleared_stale")); got != 1 {
		t.Fatalf("cleared_stale = %v, want 1", got)
	}
	for _, o := range []string{"reverted", "failed", "skipped", "gave_up"} {
		if got := testutil.ToFloat64(h.outcomes.WithLabelValues(o)); got != 0 {
			t.Fatalf("%s = %v, want 0", o, got)
		}
	}
	if len(h.state) != 0 {
		t.Fatalf("state = %v after the clear, want none", h.state)
	}
}

// An older kagent controller returns READY for a SUSPENDED actor and leaves
// the claim. Each later try counts failed, and the cap still applies.
func TestHealerRetriesASuspendedSessionWhoseClaimStays(t *testing.T) {
	clock := time.Unix(0, 0)
	claims := []string{"s1"}
	actors := map[string][]byte{"s1": healActor("factory-r-homelab-review", reaper.StateSuspended)}
	s := &healSessions{creator: "reviewer"}
	h := newTestHealer(t, &claims, actors, s, &clock)
	for i := 0; i < 8; i++ {
		if err := h.pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		clock = clock.Add(10 * time.Minute)
	}
	if len(s.reverts) != healTries {
		t.Fatalf("reverts = %d, want %d", len(s.reverts), healTries)
	}
	if got := testutil.ToFloat64(h.outcomes.WithLabelValues("failed")); got != healTries {
		t.Fatalf("failed = %v, want %d", got, healTries)
	}
	if got := testutil.ToFloat64(h.outcomes.WithLabelValues("gave_up")); got != 1 {
		t.Fatalf("gave_up = %v, want 1", got)
	}
	if got := testutil.ToFloat64(h.outcomes.WithLabelValues("cleared_stale")); got != 0 {
		t.Fatalf("cleared_stale = %v, want 0", got)
	}
}

// The healer acts only on claims older than healAfter: promClaims reads the
// wedged query, which needs the claim now and healAfter ago. Evaluate it on
// scrapes: a claim held 5 min is in a fresh sample but not wedged.
func TestWedgedClaimQuerySkipsAClaimYoungerThanHealAfter(t *testing.T) {
	labels := `job="cnpg",namespace="kagent-pg",cluster="kagent-pg"`
	suite := fmt.Sprintf(`evaluation_interval: 1m
tests:
- interval: 1m
  input_series:
  - series: 'cnpg_quiescence_pending{%[1]s,session="old",executor="one"}'
    values: '1x15'
  - series: 'cnpg_quiescence_pending{%[1]s,session="young",executor="one"}'
    values: '_x10 1x5'
  - series: 'cnpg_quiescence_pending{%[1]s}'
    values: '0x15'
  promql_expr_test:
  - expr: '%[2]s'
    eval_time: 15m
    exp_samples:
    - labels: '{%[1]s,session="old",executor="one"}'
      value: 0
  - expr: '%[3]s'
    eval_time: 15m
    exp_samples:
    - labels: '{%[1]s,session="old",executor="one"}'
      value: 0
    - labels: '{%[1]s,session="young",executor="one"}'
      value: 0
    - labels: '{%[1]s}'
      value: 0
`, labels, wedgedClaimQuery(), presentClaimQuery())
	file := filepath.Join(t.TempDir(), "claims.yml")
	if err := os.WriteFile(file, []byte(suite), 0o600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(promtoolPath(t), "test", "rules", file).CombinedOutput(); err != nil {
		t.Fatalf("promtool: %v: %s", err, output)
	}
}

// A stale sample drops the sentinel with the claims, so promPresent reports
// no data instead of "claim gone".
func TestPresentClaimQueryDropsAStaleSample(t *testing.T) {
	labels := `job="cnpg",namespace="kagent-pg",cluster="kagent-pg"`
	suite := fmt.Sprintf(`evaluation_interval: 1m
tests:
- interval: 1m
  input_series:
  - series: 'cnpg_quiescence_pending{%[1]s,session="old",executor="one"}'
    values: '1x10'
  - series: 'cnpg_quiescence_pending{%[1]s}'
    values: '0x10'
  promql_expr_test:
  - expr: '%[2]s'
    eval_time: 15m
    exp_samples: []
`, labels, presentClaimQuery())
	file := filepath.Join(t.TempDir(), "stale.yml")
	if err := os.WriteFile(file, []byte(suite), 0o600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(promtoolPath(t), "test", "rules", file).CombinedOutput(); err != nil {
		t.Fatalf("promtool: %v: %s", err, output)
	}
}

// A young claim on a SUSPENDED actor is in the fresh sample only. The healer
// neither reverts it nor counts any outcome.
func TestHealerSkipsAClaimYoungerThanHealAfter(t *testing.T) {
	clock := time.Unix(0, 0)
	claims := []string{}
	actors := map[string][]byte{"young": healActor("factory-r-homelab-review", reaper.StateSuspended)}
	s := &healSessions{creator: "reviewer"}
	h := newTestHealer(t, &claims, actors, s, &clock)
	h.present = func(context.Context) (map[healClaim]bool, error) {
		return map[healClaim]bool{{"young", "executor-young"}: true}, nil
	}
	if err := h.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(s.reverts) != 0 {
		t.Fatalf("reverted %v, a claim younger than healAfter", s.reverts)
	}
	for _, o := range []string{"reverted", "cleared_stale", "failed", "skipped", "gave_up"} {
		if got := testutil.ToFloat64(h.outcomes.WithLabelValues(o)); got != 0 {
			t.Fatalf("%s = %v, want 0", o, got)
		}
	}
}
