package main

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	authv3 "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"google.golang.org/grpc/codes"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/substrate/egress-scan/detect"
)

// llmBody returns an Anthropic Messages API request body of at most size bytes
// and close to it: a system prompt, chat turns and browser tool results. The
// text is escaped JSON (new lines, quotes, Unicode), so the scanner also scans
// the decoded strings. Every line holds a word that starts the keyword filter
// of the rules (token, key, secret, password, auth), which is the slow case.
// tail goes at the end of the last message.
func llmBody(size int, tail string) []byte {
	lines := []string{
		`Joe: can you check the "deploy" for the auth service? The token refresh failed again.`,
		"Bot: The pod restarted at 10:02. The log says: `password rotation skipped, key not found`.",
		`<div class="post"><a href="https://example.com/docs/api-keys">API keys</a> — rotate every 90 days.</div>`,
		"```go\nfunc handler(w http.ResponseWriter, r *http.Request) {\n\tsecret := os.Getenv(\"APP_SECRET\")\n\t_ = secret\n}\n```",
		"Résumé of the thread: café meeting at 19:00, bring the Wi-Fi password card 🙂",
		`{"level":"info","msg":"bearer auth ok","user":"scott","latency_ms":42}`,
		"Page text: Sign in with your credentials. Forgot your password? Reset it from the account page.",
	}
	build := func(textSize int) []byte {
		var text strings.Builder
		for i := 0; text.Len() < textSize; i++ {
			fmt.Fprintf(&text, "[%d] %s\n", i, lines[i%len(lines)])
		}
		chunk := text.String()
		part := len(chunk) / 8
		type block struct {
			Type      string `json:"type"`
			Text      string `json:"text,omitempty"`
			ToolUseID string `json:"tool_use_id,omitempty"`
			Content   string `json:"content,omitempty"`
		}
		type message struct {
			Role    string  `json:"role"`
			Content []block `json:"content"`
		}
		req := struct {
			Model     string    `json:"model"`
			MaxTokens int       `json:"max_tokens"`
			System    string    `json:"system"`
			Messages  []message `json:"messages"`
		}{Model: "claude-opus-4-5", MaxTokens: 8192, System: chunk[:part]}
		for i := 1; i < 8; i++ {
			text := chunk[i*part : (i+1)*part]
			if i == 7 {
				text += tail
			}
			if i%2 == 1 {
				req.Messages = append(req.Messages, message{Role: "user", Content: []block{{Type: "text", Text: text}}})
				continue
			}
			req.Messages = append(req.Messages, message{Role: "user", Content: []block{{Type: "tool_result", ToolUseID: fmt.Sprintf("toolu_%02d", i), Content: text}}})
		}
		body, err := json.Marshal(req)
		if err != nil {
			panic(err)
		}
		return body
	}
	textSize := size
	for {
		body := build(textSize)
		if len(body) <= size {
			return body
		}
		// Escapes make the body larger than the text.
		textSize = textSize * size / len(body) * 99 / 100
	}
}

func llmCheck(body []byte, route string) *authv3.CheckRequest {
	check := request(&authv3.AttributeContext_HttpRequest{
		Method: "POST", Path: "/v1/messages", Host: "api.abliteration.ai",
		Headers: map[string]string{"content-type": "application/json"},
		Size:    int64(len(body)), RawBody: body,
	})
	if route != "" {
		check.Attributes.ContextExtensions = map[string]string{contextRoute: route}
	}
	return check
}

// A session of almost 512 KiB is clean with each detector, and a credential at
// its end still denies, inside a route deadline. The deadline here is wide so a
// slow CI runner passes; the log line gives the cost (README.md "Route
// deadlines" has the numbers).
func TestLargeLLMBodyScansUnderARouteDeadline(t *testing.T) {
	fixture := "gh" + "p_" + "8Jdm9u1Qa7bWdF2p7XZ9sWy7Qnf2gXMbRFqa"
	for _, name := range detectorNames {
		t.Run(name, func(t *testing.T) {
			server := newTestScanner(t, name, nil)
			server.routeDeadlines = map[string]time.Duration{"abliteration": 10 * time.Second}
			body := llmBody(maxBody-1024, "")
			begin := time.Now()
			reply, err := server.Check(context.Background(), llmCheck(body, "abliteration"))
			if err != nil || reply.GetStatus().GetCode() != int32(codes.OK) {
				t.Fatalf("clean %d KiB session denied: %v %v", len(body)>>10, reply.GetStatus(), err)
			}
			t.Logf("%s: %d KiB clean session scanned in %s", name, len(body)>>10, time.Since(begin))

			reply, err = server.Check(context.Background(), llmCheck(llmBody(maxBody-1024, " token="+fixture), "abliteration"))
			if err != nil || reply.GetDeniedResponse().GetStatus().GetCode() != typev3.StatusCode_Forbidden {
				t.Fatalf("credential at the end of the session: %v %v", reply.GetStatus(), err)
			}
		})
	}
}

// slowDetector takes delay for each call, or stops at the deadline.
type slowDetector struct{ delay time.Duration }

func (slowDetector) Name() string { return "slow" }

func (d slowDetector) Detect(ctx context.Context, _ detect.Input) ([]detect.Finding, error) {
	select {
	case <-time.After(d.delay):
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestRouteDeadlineReplacesTheDetectorDeadline(t *testing.T) {
	host := detect.NewHost(slowDetector{delay: 150 * time.Millisecond}, detect.Config{
		Name: "slow", Mode: detect.ModeEnforce, FailureMode: detect.FailDeny,
		Limits: detect.Limits{MaxInputBytes: maxBody, Deadline: 50 * time.Millisecond},
	})
	server := &scanner{host: host, slots: make(chan struct{}, 8), routeDeadlines: map[string]time.Duration{"abliteration": 2 * time.Second}}
	body := []byte(`{"messages":[{"role":"user","content":"hello"}]}`)
	for _, tc := range []struct {
		route string
		code  codes.Code
	}{
		{route: "abliteration", code: codes.OK},
		// Any other route, or none, keeps the detector deadline and fails closed.
		{route: "hindsight", code: codes.ResourceExhausted},
		{route: "", code: codes.ResourceExhausted},
	} {
		reply, err := server.Check(context.Background(), llmCheck(body, tc.route))
		if err != nil || codes.Code(reply.GetStatus().GetCode()) != tc.code {
			t.Errorf("route %q: got %v %v, want %v", tc.route, reply.GetStatus(), err, tc.code)
		}
	}
}

func TestParseRouteDeadlines(t *testing.T) {
	got, err := parseRouteDeadlines("abliteration=2s, browser=500ms")
	if err != nil || len(got) != 2 || got["abliteration"] != 2*time.Second || got["browser"] != 500*time.Millisecond {
		t.Fatalf("got %v %v", got, err)
	}
	if got, err := parseRouteDeadlines(""); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v %v", got, err)
	}
	for _, bad := range []string{"abliteration", "abliteration=0s", "abliteration=-1s", "abliteration=soon", "Bad=1s", "=1s", "a=1s,a=2s"} {
		if _, err := parseRouteDeadlines(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// BenchmarkLLMBody gives the scan cost of a session near the 512 KiB gateway
// cap: go test -run '^$' -bench LLMBody -benchmem.
func BenchmarkLLMBody(b *testing.B) {
	body := llmBody(maxBody-1024, "")
	for _, name := range detectorNames {
		b.Run(name, func(b *testing.B) {
			host, err := detect.New(detect.Config{
				Name: name, Mode: detect.ModeEnforce, FailureMode: detect.FailDeny,
				Limits: detect.Limits{MaxInputBytes: maxBody, Deadline: time.Minute},
			})
			if err != nil {
				b.Fatal(err)
			}
			server := &scanner{host: host, slots: make(chan struct{}, 8)}
			check := llmCheck(body, "")
			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			runtime.GC()
			for b.Loop() {
				reply, err := server.Check(context.Background(), check)
				if err != nil || reply.GetStatus().GetCode() != int32(codes.OK) {
					b.Fatalf("%v %v", reply.GetStatus(), err)
				}
			}
		})
	}
}
