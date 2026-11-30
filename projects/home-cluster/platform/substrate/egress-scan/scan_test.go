package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	authv3 "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/substrate/egress-scan/detect"
)

// Every detector registered by detectors.go runs the same request table.
var detectorNames = []string{"gitleaks", "betterleaks"}

type checkCase struct {
	name    string
	target  string
	media   string
	body    string
	headers map[string]string
	partial bool
	status  typev3.StatusCode
}

func TestCheck(t *testing.T) {
	// A synthetic example of a recognized credential format.
	fixture := "gh" + "p_" + "8Jdm9u1Qa7bWdF2p7XZ9sWy7Qnf2gXMbRFqa"
	escaped := `\u0067` + fixture[1:]
	cases := []checkCase{
		{name: "clean MCP call", target: "/mcp/homelab/", media: "application/json", body: `{"jsonrpc":"2.0","method":"tools/call","params":{"name":"retain","arguments":{"content":"Test passed"}}}`},
		{name: "escape decoded", target: "/", media: "application/json", body: `{"content":"` + escaped + `"}`, status: typev3.StatusCode_Forbidden},
		{name: "suppression ignored", target: "/", media: "text/plain", body: fixture + " # gitleaks:allow", status: typev3.StatusCode_Forbidden},
		{name: "duplicate keys scanned", target: "/", media: "application/json", body: `{"content":"` + escaped + `","content":"clean"}`, status: typev3.StatusCode_Forbidden},
		{name: "query decoded", target: "/?label=%67" + fixture[1:], status: typev3.StatusCode_Forbidden},
		{name: "path decoded", target: "/%67" + fixture[1:], status: typev3.StatusCode_Forbidden},
		{name: "joined header", target: "/", headers: map[string]string{"x-extra-label": "one," + fixture}, status: typev3.StatusCode_Forbidden},
		{name: "authorization placeholder", target: "/", headers: map[string]string{"authorization": "Bearer -"}},
		{name: "compressed", target: "/", media: "text/plain", body: "clean", headers: map[string]string{"content-encoding": "gzip"}, status: typev3.StatusCode_UnsupportedMediaType},
		{name: "binary format", target: "/", media: "application/octet-stream", body: "content", status: typev3.StatusCode_UnsupportedMediaType},
		{name: "malformed JSON", target: "/", media: "application/json", body: `{"content":`, status: typev3.StatusCode_BadRequest},
		{name: "multiple JSON documents", target: "/", media: "application/json", body: `{"content":"clean"} {"name":"retain"}`, status: typev3.StatusCode_BadRequest},
		{name: "partial", target: "/", media: "text/plain", body: "partial", partial: true, status: typev3.StatusCode_BadRequest},
		{name: "size limit", target: "/", media: "text/plain", body: strings.Repeat("x", maxBody+1), status: typev3.StatusCode_PayloadTooLarge},
	}

	for _, name := range detectorNames {
		server := newTestScanner(t, name, nil)
		t.Run(name, func(t *testing.T) { runCheckCases(t, server, cases, fixture) })
	}
}

func runCheckCases(t *testing.T, server *scanner, cases []checkCase, fixture string) {
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := &authv3.AttributeContext_HttpRequest{
				Method: "POST", Path: tc.target, RawBody: []byte(tc.body),
				Size: int64(len(tc.body)), Headers: map[string]string{},
			}
			for name, value := range tc.headers {
				req.Headers[name] = value
			}
			if tc.media != "" {
				req.Headers["content-type"] = tc.media
			}
			if tc.partial {
				req.Size = -1
			}
			result, err := server.Check(context.Background(), request(req))
			if err != nil {
				t.Fatal(err)
			}
			if tc.status == 0 {
				if result.GetStatus().GetCode() != int32(codes.OK) || result.GetDeniedResponse() != nil {
					t.Fatalf("clean request blocked with code %d", result.GetStatus().GetCode())
				}
				return
			}
			if result.GetStatus().GetCode() == int32(codes.OK) || result.GetDeniedResponse().GetStatus().GetCode() != tc.status {
				t.Fatalf("denied HTTP status %d, want %d", result.GetDeniedResponse().GetStatus().GetCode(), tc.status)
			}
			if strings.Contains(result.String(), fixture) {
				t.Error("denial includes credential")
			}
		})
	}
}

func TestBothDetectorsAreRegistered(t *testing.T) {
	registered := strings.Join(detect.Names(), ",")
	for _, name := range detectorNames {
		if !strings.Contains(registered, name) {
			t.Errorf("detector %s is not registered by detectors.go (registered: %s)", name, registered)
		}
	}
}

func TestDetectorFindingsAndFailuresAreCounted(t *testing.T) {
	registry := prometheus.NewRegistry()
	backend := newTestScanner(t, "gitleaks", nil)
	checked := newMeteredScanner(backend, registry)
	fixture := "gh" + "p_" + "8Jdm9u1Qa7bWdF2p7XZ9sWy7Qnf2gXMbRFqa"
	send := func(body string) {
		_, err := checked.Check(context.Background(), request(&authv3.AttributeContext_HttpRequest{
			Method: "POST", Path: "/", Headers: map[string]string{"content-type": "text/plain"},
			Size: int64(len(body)), RawBody: []byte(body),
		}))
		if err != nil {
			t.Fatal(err)
		}
	}
	send("clean text")
	send("token=" + fixture)
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]float64{}
	for _, family := range families {
		for _, sample := range family.GetMetric() {
			labels := map[string]string{}
			for _, l := range sample.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			if family.GetName() == "factory_egress_scan_detector_findings_total" {
				found[labels["detector"]+"/"+labels["class"]+"/"+labels["mode"]+"/"+labels["route"]+"/"+labels["source"]] += sample.GetCounter().GetValue()
				if strings.Contains(labels["rule"], fixture) {
					t.Error("a rule label holds the credential")
				}
			}
		}
	}
	if found["gitleaks/block/enforce/other/unknown"] != 1 {
		t.Fatalf("detector findings: %v", found)
	}
}

func TestCheckOverGRPC(t *testing.T) {
	backend := newTestScanner(t, "gitleaks", nil)
	registry := prometheus.NewRegistry()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer(grpc.MaxRecvMsgSize(maxCheckMessage))
	t.Cleanup(server.Stop)
	authv3.RegisterAuthorizationServer(server, newMeteredScanner(backend, registry))
	go server.Serve(listener)

	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	client := authv3.NewAuthorizationClient(conn)

	check := func() (*authv3.CheckResponse, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		return client.Check(ctx, request(&authv3.AttributeContext_HttpRequest{Method: "GET", Path: "/"}))
	}
	result, err := check()
	if err != nil || result.GetStatus().GetCode() != int32(codes.OK) {
		t.Fatalf("wire check did not pass: %v", err)
	}

	for range cap(backend.slots) {
		backend.slots <- struct{}{}
	}
	result, err = check()
	if err != nil || result.GetDeniedResponse().GetStatus().GetCode() != typev3.StatusCode_ServiceUnavailable {
		t.Fatalf("saturated check did not deny: %v", err)
	}

	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	if len(families) != 3 {
		t.Fatalf("unexpected metric families: %v", families)
	}
	for _, family := range families {
		if family.GetName() == "factory_egress_scan_detector_info" {
			info := family.GetMetric()
			if len(info) != 1 || info[0].GetGauge().GetValue() != 1 || len(info[0].GetLabel()) != 3 {
				t.Fatalf("detector info series: %v", info)
			}
			continue
		}
		for _, sample := range family.GetMetric() {
			labels := map[string]string{}
			for _, l := range sample.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			wantLabels := 3 // outcome, route, source
			if family.GetName() == "factory_egress_scan_check_duration_seconds" {
				wantLabels = 2 // outcome, route
			}
			if len(labels) != wantLabels || labels["route"] != labelOther {
				t.Fatalf("scan sample labels %v: want outcome and route (other, there is no host) and, for the counter, source", labels)
			}
			if _, has := labels["source"]; has && labels["source"] != labelUnknown {
				t.Fatalf("source %q without a gateway identity", labels["source"])
			}
			var want float64
			if outcome := labels["outcome"]; outcome == "allowed" || outcome == "capacity_limited" {
				want = 1
			}
			var count float64
			switch family.GetName() {
			case "factory_egress_scan_checks_total":
				count = sample.GetCounter().GetValue()
			case "factory_egress_scan_check_duration_seconds":
				count = float64(sample.GetHistogram().GetSampleCount())
			default:
				t.Fatalf("unexpected metric family %s", family.GetName())
			}
			if count != want {
				t.Fatalf("%s for %s = %v, want %v", family.GetName(), labels["outcome"], count, want)
			}
		}
	}
}

func TestDenseMatchesReleaseScanSlot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gitleaks.toml")
	if err := os.WriteFile(path, []byte(`[[rules]]
id = 'synthetic-marker'
regex = '(?m)^MARK:([a-z]+)'
[[rules.allowlists]]
regexTarget = 'line'
regexes = ['approved-line']
`), 0o600); err != nil {
		t.Fatal(err)
	}
	backend := newTestScanner(t, "gitleaks", map[string]string{"rules": path})
	backend.slots = make(chan struct{}, 1)
	check := func(body string, code codes.Code) {
		t.Helper()
		reply, err := backend.Check(context.Background(), request(&authv3.AttributeContext_HttpRequest{
			Method: "POST", Path: "/", Headers: map[string]string{"content-type": "text/plain"},
			Size: int64(len(body)), RawBody: []byte(body),
		}))
		if err != nil || codes.Code(reply.GetStatus().GetCode()) != code {
			t.Fatalf("expected %v, got %v: %v", code, reply.GetStatus(), err)
		}
	}
	check("MARK:example approved-line MARK:other", codes.OK)
	check("MARK:example approved-line\nMARK:other", codes.PermissionDenied)
	check(strings.Repeat("MARK:other\n", 25000), codes.PermissionDenied)
	check(strings.Repeat("MARK:example approved-line\n", 17000), codes.ResourceExhausted)
	check("clean text", codes.OK)
}

func request(http *authv3.AttributeContext_HttpRequest) *authv3.CheckRequest {
	return &authv3.CheckRequest{Attributes: &authv3.AttributeContext{
		Request: &authv3.AttributeContext_Request{Http: http},
	}}
}

func newTestScanner(t *testing.T, name string, options map[string]string) *scanner {
	t.Helper()
	host, err := detect.New(detect.Config{
		Name:        name,
		Mode:        detect.ModeEnforce,
		FailureMode: detect.FailDeny,
		Limits:      detect.Limits{MaxInputBytes: maxBody, Deadline: maxScanTime},
		Options:     options,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &scanner{host: host, slots: make(chan struct{}, 8)}
}
