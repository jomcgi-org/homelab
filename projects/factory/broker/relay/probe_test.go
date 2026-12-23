package relay

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/broker/internal/fakes"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/quota"
)

// blockedRelay starts a relay whose quota reading blocks calls and is old
// enough for a probe. Its provider waits for answer.
func blockedRelay(t *testing.T, name string, grants V2GrantEnforcer, answer <-chan struct{}) (call func(actor string) (status int, refusal string), provided func() int) {
	t.Helper()
	block := func(store *quota.Store, grant, provider, status string) {
		t.Helper()
		seen := time.Now().UTC().Add(-DefaultQuotaProbeInterval - time.Minute)
		if err := store.PutGrant(grant, provider, quota.Observation{
			Provider: provider, Status: status, ObservedAt: seen.Format(time.RFC3339),
			Windows: []quota.Window{{Name: "primary", UsedPercent: 100, WindowMinutes: 10080, ResetsAt: seen.Add(48 * time.Hour).Format(time.RFC3339)}},
		}, seen); err != nil {
			t.Fatal(err)
		}
	}
	result := func(status int, body io.Reader) (int, string) {
		var fields map[string]string
		_ = json.NewDecoder(body).Decode(&fields)
		return status, fields["factory_error"]
	}
	if name == "claude" {
		h := newClaudeHarness(t, func(http.ResponseWriter, *http.Request) { <-answer })
		h.V2Grants, h.Quota = grants, quota.NewStore()
		h.ShedOnWarningAtespaces = []string{"factory-intsec"}
		block(h.Quota, ClaudeQuotaProvider, ClaudeQuotaProvider, "warning")
		return func(string) (int, string) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, h.request(t, "/anthropic/v1/messages", claudeBody))
			return result(rec.Code, rec.Body)
		}, func() int { return int(h.calls.Load()) }
	}
	h := newHarness(t, true)
	h.handler.V2Grants = grants
	h.backend.set(func(b *backend) { b.respond = func(w http.ResponseWriter, _ *http.Request) { <-answer; sse(w, nil) } })
	block(h.quota, "codex-primary", QuotaProvider, "rejected")
	return func(actor string) (int, string) {
		resp := h.post("/v1/responses", h.signer.Sign(t, fakes.ActorClaims(h.idp.URL, audience, "factory-homelab", actor, time.Now())))
		return result(resp.StatusCode, resp.Body)
	}, h.backend.count
}

// busyOnce refuses the first call, as for a turn whose one call still runs.
type busyOnce struct {
	recordSettle
	refused bool
}

func (g *busyOnce) ReserveCall(ctx context.Context, id string, actor actorjwt.Identity, provider, model string, estimate int64) (V2Reservation, error) {
	if !g.refused {
		g.refused = true
		return V2Reservation{Reason: "concurrency_exceeded"}, nil
	}
	return g.recordSettle.ReserveCall(ctx, id, actor, provider, model, estimate)
}

// A call that the broker refuses for its own reasons leaves the probe to the
// next one.
func TestRefusedCallKeepsTheProbe(t *testing.T) {
	for _, name := range []string{"codex", "claude"} {
		t.Run(name, func(t *testing.T) {
			answer := make(chan struct{})
			close(answer)
			call, provided := blockedRelay(t, name, &busyOnce{}, answer)
			if status, refusal := call("author-1"); refusal != ErrV2GrantLimit || provided() != 0 {
				t.Fatalf("busy turn: %d %s, %d calls reached the provider", status, refusal, provided())
			}
			if status, refusal := call("author-1"); status != http.StatusOK || provided() != 1 {
				t.Fatalf("next call: %d %s, %d calls reached the provider", status, refusal, provided())
			}
		})
	}
}

// meet lets two calls continue only after both have their reservation.
type meet struct {
	recordSettle
	arrived atomic.Int32
	both    chan struct{}
}

func (g *meet) ReserveCall(_ context.Context, id string, _ actorjwt.Identity, _, _ string, _ int64) (V2Reservation, error) {
	if g.arrived.Add(1) == 2 {
		close(g.both)
	}
	select {
	case <-g.both:
		return V2Reservation{ID: id, Allowed: true}, nil
	case <-time.After(10 * time.Second):
		return V2Reservation{}, errors.New("the other call was refused before its reservation")
	}
}

func (*meet) SettleCall(context.Context, string, *int64, bool) error { return nil }

func TestOneOfTwoCallsGetsTheProbe(t *testing.T) {
	for _, name := range []string{"codex", "claude"} {
		t.Run(name, func(t *testing.T) {
			answer := make(chan struct{})
			call, provided := blockedRelay(t, name, &meet{both: make(chan struct{})}, answer)
			codes := make(chan int, 2)
			for _, actor := range []string{"author-1", "author-2"} {
				go func() {
					status, _ := call(actor)
					codes <- status
				}()
			}
			next := func() int {
				select {
				case code := <-codes:
					return code
				case <-time.After(20 * time.Second):
					return 0
				}
			}
			// The probe waits for its answer, so the refused call ends first.
			refused := next()
			close(answer)
			if probe := next(); refused != http.StatusTooManyRequests || probe != http.StatusOK || provided() != 1 {
				t.Fatalf("answers %d and %d, %d calls reached the provider", refused, probe, provided())
			}
		})
	}
}
