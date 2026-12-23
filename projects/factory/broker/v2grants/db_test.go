package v2grants

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A model call needs an answer from Postgres before it goes to the provider.
func TestCallWithoutAnAnswerFromPostgresIsRefused(t *testing.T) {
	for fault, inject := range map[string]func(*testing.T, *turn) (heal func()){
		"the link is broken": func(_ *testing.T, n *turn) func() {
			n.wire.loses.Store(everything)
			return func() { n.wire.loses.Store(nothing) }
		},
		"the statement waits for a lock": func(t *testing.T, n *turn) func() { return n.lockReservations(t) },
	} {
		for _, provider := range []string{"claude", "codex"} {
			t.Run(provider+", "+fault, func(t *testing.T) {
				n := newTurn(t)
				if rec := n.call(provider); rec.Code != http.StatusOK {
					t.Fatalf("call before the fault: %d %s", rec.Code, rec.Body)
				}
				n.grants.limit = 500 * time.Millisecond
				heal := inject(t, n)
				answer := make(chan *httptest.ResponseRecorder, 1)
				go func() { answer <- n.call(provider) }()
				select {
				case rec := <-answer:
					if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "5" || !strings.Contains(rec.Body.String(), "v2_grant_unavailable") {
						t.Fatalf("call during the fault: %d %v %s", rec.Code, rec.Header(), rec.Body)
					}
				case <-time.After(30 * time.Second):
					t.Fatal("the call still waits for Postgres after 30 seconds")
				}
				if calls := n.providerCalls.Load(); calls != 1 {
					t.Fatalf("%d calls reached the provider, want only the one before the fault", calls)
				}
				heal()
				n.grants.limit = 0
				if rec := n.call(provider); rec.Code != http.StatusOK {
					t.Fatalf("call after the fault: %d %s", rec.Code, rec.Body)
				}
			})
		}
	}
}

func TestOpenKeepsTheConnectionStringOutOfItsError(t *testing.T) {
	_, err := Open("postgres://broker:hunter2@db:port/factory_v2")
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("Open: %v", err)
	}
}
