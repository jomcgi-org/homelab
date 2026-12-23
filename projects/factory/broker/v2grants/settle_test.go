// invariant: HOME-2253-1
package v2grants

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
)

const (
	callEstimate = 50_000
	callCost     = 1000*3 + 100*15 // 1,000 input and 100 output tokens
)

// account is what Postgres has counted for a turn.
type account struct {
	active            int
	reserved, settled int64
	states            string // of its reservations, oldest first
}

func (n *turn) expect(t *testing.T, want account) {
	t.Helper()
	var got account
	if err := n.owner.QueryRow(`SELECT active_calls, reserved_spend_micros, settled_spend_micros,
		(SELECT COALESCE(string_agg(state, ' ' ORDER BY created_at), '') FROM factory_v2.turn_reservation)
		FROM factory_v2.turn_grant`).Scan(&got.active, &got.reserved, &got.settled, &got.states); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("account of the turn: %+v, want %+v", got, want)
	}
}

func (n *turn) mustCall(t *testing.T, provider string, want int) {
	t.Helper()
	if rec := n.call(provider); rec.Code != want {
		t.Fatalf("call: %d %s, want %d", rec.Code, rec.Body, want)
	}
}

func (n *turn) mustDrain(t *testing.T, when string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := n.grants.Drain(ctx); err != nil {
		t.Fatalf("%s: %v", when, err)
	}
}

// Postgres makes the reservation, but its answer does not arrive.
func TestReservationWithoutAnAnswerIsReleased(t *testing.T) {
	n := newTurn(t)
	n.grants.firstRetry = time.Hour // the test does the retries
	n.wire.loses.Store(results)
	n.mustCall(t, "codex", http.StatusServiceUnavailable)
	n.wire.loses.Store(nothing)
	n.expect(t, account{active: 1, reserved: callEstimate, states: "reserved"})
	if n.grants.closeEnded() {
		t.Fatal("the reservation is still in the queue after its release")
	}
	n.expect(t, account{states: "released"})
	n.mustCall(t, "codex", http.StatusOK)
}

// Postgres makes the reservation after the broker has stopped waiting. Here the
// read deadline ends the wait, so the broker asks for no cancel.
func TestLateReservationIsReleased(t *testing.T) {
	n := newTurn(t)
	n.grants.firstRetry = time.Hour
	unlock := n.lock(t, grantRow)
	n.mustCall(t, "codex", http.StatusServiceUnavailable)
	if !n.grants.closeEnded() {
		t.Fatal("the broker forgot a reserve that still waits for its lock")
	}
	n.expect(t, account{})
	unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for made := false; !made; {
		if err := n.owner.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM factory_v2.turn_reservation)`).Scan(&made); err != nil {
			t.Fatal(err)
		}
	}
	n.expect(t, account{active: 1, reserved: callEstimate, states: "reserved"})
	if n.grants.closeEnded() {
		t.Fatal("the late reservation is still in the queue after its release")
	}
	n.expect(t, account{states: "released"})
	n.mustCall(t, "codex", http.StatusOK)
}

// A reserve that never reached Postgres has nothing to release. The broker
// asks for as long as it can still arrive.
func TestReserveThatNeverArrivedIsForgotten(t *testing.T) {
	n := newTurn(t)
	n.grants.firstRetry = time.Hour
	n.wire.loses.Store(everything)
	n.mustCall(t, "codex", http.StatusServiceUnavailable)
	n.wire.loses.Store(nothing)
	if !n.grants.closeEnded() {
		t.Fatal("the broker forgot a reserve that can still arrive")
	}
	n.grants.ended[0].since = time.Now().Add(-lateReserve)
	if n.grants.closeEnded() {
		t.Fatal("the broker still asks for a reserve that cannot arrive any more")
	}
}

// One answer is enough after Postgres itself has ended the reserve.
func TestCancelledReserveIsForgotten(t *testing.T) {
	n := newTurn(t)
	n.grants.limit, n.grants.firstRetry = time.Second, time.Hour
	unlock := n.lock(t, grantRow)
	defer unlock()
	n.mustCall(t, "codex", http.StatusServiceUnavailable)
	if n.grants.closeEnded() {
		t.Fatal("the broker still asks for a reserve that Postgres has cancelled")
	}
}

// Postgres does not confirm a settle. The call must neither keep its slot nor
// count twice, and a later fault must not find the retries stopped.
func TestSettleIsRepeatedUntilPostgresConfirmsIt(t *testing.T) {
	n := newTurn(t)
	n.grants.limit = time.Second
	want := account{}
	for _, fault := range []struct {
		name   string
		inject func() (heal func())
	}{
		{"the link is broken", func() func() {
			n.wire.loses.Store(everything)
			return func() { n.wire.loses.Store(nothing) }
		}},
		{"the result is lost", func() func() {
			n.wire.loses.Store(results)
			return func() { n.wire.loses.Store(nothing) }
		}},
		{"the statement waits for a lock", func() func() { return n.lock(t, reservations) }},
	} {
		var heal func()
		n.atProvider = func() { heal = fault.inject() }
		n.mustCall(t, "claude", http.StatusOK)
		n.atProvider = nil
		heal()
		n.mustDrain(t, fault.name)
		n.mustCall(t, "claude", http.StatusOK)
		want.settled += 2 * callCost
		want.states = strings.TrimSpace(want.states + " settled settled")
		n.expect(t, want)
	}
}

func TestDrainWaitsForOpenCalls(t *testing.T) {
	n := newTurn(t)
	arrived, finish := make(chan struct{}), make(chan struct{})
	n.atProvider = func() { close(arrived); <-finish }
	first := make(chan int, 1)
	go func() { first <- n.call("claude").Code }()
	<-arrived
	n.mustCall(t, "claude", http.StatusTooManyRequests)
	expired, cancel := context.WithCancel(t.Context())
	cancel()
	if err := n.grants.Drain(expired); err == nil {
		t.Fatal("Drain did not wait for the open call")
	}
	close(finish)
	if code := <-first; code != http.StatusOK {
		t.Fatalf("open call: %d", code)
	}
	n.mustDrain(t, "after the open call")
}

// At shutdown the broker closes the connections of the calls that are still
// open. Their real cost is not known, so the estimate stays reserved.
func TestCutCallKeepsItsEstimate(t *testing.T) {
	n := newTurn(t)
	arrived, finish := make(chan struct{}), make(chan struct{})
	n.atProvider = func() { close(arrived); <-finish }
	defer close(finish)
	broker := httptest.NewServer(n.claude)
	defer broker.Close()
	go func() {
		req := n.request("claude")
		req.RequestURI = ""
		req.URL, _ = url.Parse(broker.URL + req.URL.Path)
		if resp, err := broker.Client().Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	<-arrived
	if err := broker.Config.Close(); err != nil {
		t.Fatal(err)
	}
	n.mustDrain(t, "after the cut")
	n.expect(t, account{reserved: callEstimate, states: "uncertain"})
}

// noPostgres returns a store whose statements all fail. The test does the
// retries.
func noPostgres(t *testing.T) *Store {
	t.Helper()
	db, err := open("host=127.0.0.1 port=1 sslmode=disable", time.Second) // nothing listens there
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &Store{DB: db, firstRetry: time.Hour}
}

// A reserve that was never sent has nothing to release.
func TestReserveForACallerThatLeftIsNotRepeated(t *testing.T) {
	grants := noPostgres(t)
	caller, leave := context.WithCancel(t.Context())
	reserve := func() (open int) {
		t.Helper()
		if _, err := grants.ReserveCall(caller, "call", actorjwt.Identity{ActorUID: "uid"}, "codex", "model", callEstimate); err == nil {
			t.Fatal("reserved without Postgres")
		}
		return grants.running + len(grants.ended)
	}
	if open := reserve(); open != 1 {
		t.Fatalf("%d open calls after a reserve without an answer, want 1", open)
	}
	leave()
	if open := reserve(); open != 1 {
		t.Fatalf("%d open calls after a reserve that was never sent, want still 1", open)
	}
}

// An outage must not leave work without end.
func TestEndedCallsAreBounded(t *testing.T) {
	grants := noPostgres(t)
	for range maxEnded + 1 {
		if err := grants.SettleCall(t.Context(), "call", nil, true); err == nil {
			t.Fatal("settled without Postgres")
		}
	}
	if len(grants.ended) != maxEnded {
		t.Fatalf("%d calls in the queue, want %d", len(grants.ended), maxEnded)
	}
	grants.ended = grants.ended[:2]
	grants.ended[0].reservationID, grants.ended[1].reservationID = "first", "second"
	grants.closeEnded()
	if grants.ended[0].reservationID != "second" {
		t.Fatal("a call that failed again stays in front of the next one")
	}
	for i := range grants.ended {
		grants.ended[i].since = time.Now().Add(-retryFor)
	}
	grants.closeEnded()
	if grants.closeEnded() {
		t.Fatalf("%d calls in the queue after %s", len(grants.ended), retryFor)
	}
}
