package observe

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type honeycombStub func(*http.Request) (*http.Response, error)

func (f honeycombStub) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHoneycombTools(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, args, column, value string }{
		{"traces", `{"service":"broker","filters":{"stage":"review"},"since":"30m"}`, "service.name", "broker"},
		{"trace", `{"id":"abc"}`, "trace.trace_id", "abc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hc := NewHoneycomb(file)
			hc.Client.Transport = honeycombStub(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host != "api.honeycomb.io" || r.Header.Get("X-Honeycomb-Team") != "stub" {
					t.Fatal("unexpected destination or key")
				}
				var reply string
				switch r.URL.Path {
				case "/1/queries/__all__":
					var q struct {
						Filters []map[string]string
						Limit   int
						Window  int `json:"time_range"`
					}
					if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
						t.Fatal(err)
					}
					found := map[string]string{}
					for _, f := range q.Filters {
						if f["op"] == "=" {
							found[f["column"]] = f["value"]
						}
					}
					if found["deployment.environment"] != "factory" || found[tc.column] != tc.value || q.Limit != 101 {
						t.Fatal(q)
					}
					if tc.name == "traces" && (found["stage"] != "review" || q.Window != 1800) {
						t.Fatal(q)
					}
					reply = `{"id":"q"}`
				case "/1/query_results/__all__":
					reply = `{"id":"r"}`
				case "/1/query_results/__all__/r":
					row := `{"data":{"trace.span_id":"child","trace.parent_id":"root","name":"token=test-secret"}}`
					reply = `{"complete":true,"data":{"results":[` + strings.Repeat(row+",", 100) + row + `]}}`
				default:
					t.Fatal(r.URL.Path)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(reply))}, nil
			})
			h := &Handler{Reader: &Reader{Honeycomb: hc}, Verifier: fakeVerifier{}, Log: slog.Default()}
			body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, tc.name, tc.args)
			_, out := call(t, h, "Bearer test", body)
			res := out["result"].(map[string]any)
			data := res["structuredContent"].(map[string]any)
			spans := data["spans"].([]any)
			if len(spans) != 100 || data["truncated"] != true || spans[0].(map[string]any)["trace.parent_id"] != "root" {
				t.Fatal("incorrect span tree or bound")
			}
			encoded, _ := json.Marshal(res)
			if strings.Contains(string(encoded), "test-secret") || !strings.Contains(string(encoded), Redacted) {
				t.Fatal("redaction failed")
			}
			h.Reader.MaxResponse = 600
			_, out = call(t, h, "Bearer test", body)
			small := out["result"].(map[string]any)["structuredContent"].(map[string]any)
			encoded, _ = json.Marshal(small)
			if len(encoded) > 600 || small["truncated"] != true || len(small["spans"].([]any)) == 0 {
				t.Fatal("byte cap lost structured spans")
			}
		})
	}
}

func TestHoneycombK8sAudit(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	hc := NewHoneycomb(file)
	hc.Client.Transport = honeycombStub(func(r *http.Request) (*http.Response, error) {
		var reply string
		switch r.URL.Path {
		case "/1/queries/__all__":
			var q struct {
				Filters []map[string]any
				Limit   int
				Window  int `json:"time_range"`
			}
			if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
				t.Fatal(err)
			}
			eq := map[string]any{}
			hasKeepExists := false
			for _, f := range q.Filters {
				if f["op"] == "exists" && f["column"] == "audit.keep" {
					hasKeepExists = true
				}
				if f["op"] == "=" {
					eq[f["column"].(string)] = f["value"]
				}
			}
			if !hasKeepExists || eq["deployment.environment"] != "factory" || eq["service.name"] != "factory-k8s-logs" {
				t.Fatalf("missing mandatory audit filters: %v", q.Filters)
			}
			if eq["audit.keep"] != "refused" || eq["audit.user"] != "alice" || eq["audit.namespace"] != "factory" || eq["audit.response_code"] != float64(403) || q.Window != 168*3600 || q.Limit != 101 {
				t.Fatalf("unexpected query: %+v", q)
			}
			reply = `{"id":"qa"}`
		case "/1/query_results/__all__":
			reply = `{"id":"ra"}`
		case "/1/query_results/__all__/ra":
			row := `{"data":{"audit.keep":"refused","audit.user":"alice","audit.verb":"get","audit.resource":"secrets","audit.namespace":"factory","audit.path":"/api/v1/token=test-secret","audit.response_code":403,"COUNT":5}}`
			reply = `{"complete":true,"data":{"results":[` + strings.Repeat(row+",", 100) + row + `]}}`
		default:
			t.Fatal(r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(reply))}, nil
	})
	h := &Handler{Reader: &Reader{Honeycomb: hc}, Verifier: fakeVerifier{}, Log: slog.Default()}
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"k8s_audit","arguments":{"keep":"refused","user":"alice","namespace":"factory","response_code":403,"since":"168h"}}}`
	_, out := call(t, h, "Bearer test", body)
	res := out["result"].(map[string]any)
	data := res["structuredContent"].(map[string]any)
	events := data["events"].([]any)
	if len(events) != 100 || data["truncated"] != true || events[0].(map[string]any)["count"] != float64(5) {
		t.Fatalf("unexpected audit events: %v", data)
	}
	encoded, _ := json.Marshal(res)
	if strings.Contains(string(encoded), "test-secret") || !strings.Contains(string(encoded), Redacted) {
		t.Fatal("redaction failed on audit events")
	}
	h.Reader.MaxResponse = 600
	_, out = call(t, h, "Bearer test", body)
	small := out["result"].(map[string]any)["structuredContent"].(map[string]any)
	encoded, _ = json.Marshal(small)
	if len(encoded) > 600 || small["truncated"] != true || len(small["events"].([]any)) == 0 {
		t.Fatal("byte cap lost structured audit events")
	}
	// Reject out-of-range since and unknown keep values.
	for _, bad := range []string{
		`{"since":"169h"}`,
		`{"keep":"pod-logs"}`,
		`{"response_code":42}`,
	} {
		req := fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"k8s_audit","arguments":%s}}`, bad)
		_, errOut := call(t, h, "Bearer test", req)
		if errOut["result"].(map[string]any)["isError"] != true {
			t.Fatalf("expected error for %s, got %v", bad, errOut)
		}
	}
}
