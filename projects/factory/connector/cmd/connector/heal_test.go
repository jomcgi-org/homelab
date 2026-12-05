package main

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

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
	return &healer{
		owner:  "factory-reviewer",
		claims: func(context.Context) ([]string, error) { return *claims, nil },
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

// A suspend that failed before Substrate took the actor lease leaves the
// actor RUNNING under the claim. The healer hands it to the runbook action
// once per backoff step. A busy journal slot spends no try.
func TestHealerEscalatesARunningWedgedSession(t *testing.T) {
	clock := time.Unix(0, 0)
	claims := []string{"run", "suspending", "other"}
	actors := map[string][]byte{
		"run":        healActor("factory-r-homelab-review", 2),
		"suspending": healActor("factory-r-homelab-review", 3),
		"other":      healActor("factory-r-homelab", 2), // another creator's session
	}
	s := &healSessions{creator: "reviewer"}
	h := newTestHealer(t, &claims, actors, s, &clock)
	var escalated []string
	busy := true
	h.escalate = func(_ context.Context, id string) error {
		if busy {
			return errRecoveryBusy
		}
		escalated = append(escalated, id)
		return nil
	}
	step := func(d time.Duration) {
		clock = clock.Add(d)
		if err := h.pass(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	step(0)
	step(time.Minute)
	if len(escalated) != 0 || h.state["run"].tries != 0 {
		t.Fatalf("busy slot spent a try: escalated %v, tries %d", escalated, h.state["run"].tries)
	}
	busy = false
	step(time.Minute)
	step(time.Minute) // inside the 5 min backoff
	if len(escalated) != 1 || escalated[0] != "run" {
		t.Fatalf("escalated = %v, want [run] once", escalated)
	}
	if len(s.reverts) != 0 {
		t.Fatalf("reverted a running session directly: %v", s.reverts)
	}
	if got := testutil.ToFloat64(h.outcomes.WithLabelValues("escalated")); got != 1 {
		t.Fatalf("escalated = %v, want 1", got)
	}
	if got := testutil.ToFloat64(h.outcomes.WithLabelValues("skipped")); got != 1 {
		t.Fatalf("skipped = %v, want 1 (the suspending actor)", got)
	}
	// The runbook action deleted the worker: the actor is CRASHED and the
	// healer's own revert path takes over at the next try.
	actors["run"] = healActor("factory-r-homelab-review", 5)
	step(5 * time.Minute)
	if len(s.reverts) != 1 || s.reverts[0] != "run" {
		t.Fatalf("reverts = %v, want [run]", s.reverts)
	}
}

func TestHealerWithoutEscalationSkipsARunningSession(t *testing.T) {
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
