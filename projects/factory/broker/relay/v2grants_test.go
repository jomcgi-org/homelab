// invariant: FACT-12
package relay

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
)

// recordSettle admits every call at an estimate of 100 microdollars, counts one
// microdollar per token and records how a call settles.
type recordSettle struct {
	allowGrants
	settled string
	used    TokenUsage
}

func (g *recordSettle) RecordUsage(_ string, u TokenUsage) {
	if g.settled != "" {
		panic("usage after the settle")
	}
	g.used = u
}

func (*recordSettle) LookupGrant(context.Context, actorjwt.Identity) (V2Grant, bool, error) {
	return V2Grant{ModelAllowlist: []string{claudeModel}}, true, nil
}

func (g *recordSettle) SettleCall(_ context.Context, _ string, actual *int64, uncertain bool) error {
	g.settled = fmt.Sprintf("uncertain=%t", uncertain)
	if actual != nil {
		g.settled = fmt.Sprintf("%d", *actual)
	}
	return nil
}

func (*recordSettle) EstimateMicros(string, string, int64) int64 { return 100 }

func (*recordSettle) ActualMicros(_, _ string, u TokenUsage) int64 { return u.Input + u.Output }

// A call that ends without its final usage costs at least what the provider
// has reported until then.
func TestCutCallSettlesAtLeastAtTheReportedUsage(t *testing.T) {
	const (
		start = `event: message_start` + "\n" + `data: {"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":%d,"cache_read_input_tokens":20,"output_tokens":1}}}` + "\n\n"
		delta = `event: message_delta` + "\n" + `data: {"type":"message_delta","usage":{"output_tokens":%d}}` + "\n\n"
		stop  = `event: message_stop` + "\n" + `data: {"type":"message_stop"}` + "\n\n"
	)
	for name, tc := range map[string]struct{ stream, want string }{
		"nothing reported":                  {"event: ping\ndata: {\"type\":\"ping\"}\n\n", "uncertain=true"},
		"less than the estimate":            {fmt.Sprintf(start, 30), "uncertain=true"},
		"input above the estimate":          {fmt.Sprintf(start, 500), "521"},
		"output above the estimate":         {fmt.Sprintf(start, 30) + fmt.Sprintf(delta, 400), "450"},
		"a whole answer below the estimate": {fmt.Sprintf(start, 30) + fmt.Sprintf(delta, 4) + stop, "54"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newClaudeHarness(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tc.stream)
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler) // cuts the stream
			})
			grants := &recordSettle{}
			h.V2Grants = grants
			h.ServeHTTP(httptest.NewRecorder(), h.request(t, "/anthropic/v1/messages", claudeBody))
			if grants.settled != tc.want {
				t.Fatalf("settled %q, want %q", grants.settled, tc.want)
			}
			if counted := fmt.Sprint(grants.used.Input + grants.used.Output); tc.want != "uncertain=true" && counted != tc.want {
				t.Fatalf("recorded %s tokens, want %s", counted, tc.want)
			} else if tc.want == "uncertain=true" && counted != "0" {
				t.Fatalf("recorded %s tokens for an uncertain call", counted)
			}
		})
	}
}
