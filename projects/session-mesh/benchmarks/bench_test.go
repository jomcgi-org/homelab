package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestRealStreams(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := (&fixture{}).server()
	go srv.Serve(l)
	defer srv.Close()
	for _, p := range protocols {
		t.Run(p, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			ready := false
			err := stream(ctx, p, l.Addr().String(), host(seed(0)), func() { ready = true; cancel() })
			if !ready {
				t.Fatalf("no validated payload: %v", err)
			}
		})
	}
}

func TestFirstResetNamesItsCause(t *testing.T) {
	var tr traffic
	tr.stop = func() {}
	tr.byProtocol[2].reset("GOAWAY")
	tr.byProtocol[2].reset("later")
	if got := *tr.byProtocol[2].first.Load(); got != "GOAWAY" {
		t.Fatal(got)
	}
	r := result{Routes: 100}
	tr.finish(&r)
	b, err := json.Marshal(r)
	if err != nil || strings.Contains(string(b), "GOAWAY") {
		t.Fatal("the report schema changed", string(b), err)
	}
}

func TestReport(t *testing.T) {
	t.Setenv("COMMIT_SHA", strings.Repeat("a", 40))
	t.Setenv("NETWORK", "loopback")
	t.Setenv("PEERS", "a,b,c")
	t.Setenv("ENVOY_IMAGE", "mock")
	c, err := settings("soak")
	if err != nil || c.DurationS != 86400 || c.Streams != 2000 {
		t.Fatal(c, err)
	}
	d := distribution{RawUS: []int64{3000, 1000, 2000}}
	d.summarize()
	if d.P50Ms != 2 || d.P95Ms != 3 || d.P99Ms != 3 {
		t.Fatal(d)
	}
	b, err := json.Marshal(report{Schema: "mesh-bench/v1", Config: c, Results: []*result{{Warm: d, Soak: &soakReport{}}}})
	var out object
	if err != nil || json.Unmarshal(b, &out) != nil || out["Schema"] != "mesh-bench/v1" || out["Results"].([]any)[0].(object)["Warm"].(object)["P99Ms"] != 3.0 {
		t.Fatal(string(b), err)
	}
	if _, err = metrics(""); err == nil {
		t.Fatal("accepted absent gauges")
	}
}

type transport func(*http.Request) (*http.Response, error)

func (fn transport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestRollingSoak(t *testing.T) {
	old := client
	t.Cleanup(func() { client = old })
	idle := false
	versions := map[string]string{"a": "old", "b": "old", "c": "old"}
	client = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		name := r.URL.Hostname()
		version := versions[name]
		var body string
		switch r.URL.Path {
		case "/identity":
			b, _ := json.Marshal(identity{Node: name, Boot: name + version, Image: version, CPU: "mock", MemoryKB: 1, CPUs: 1, Peers: 2})
			body = string(b)
		case "/metrics":
			body = "process_resident_memory_bytes 1\nbeam_process_count 1\nsession_mesh_stream_proxy_active_streams 1\nsession_mesh_routes_live 3000\nsession_mesh_meter_overage_pending 0\n"
			if idle {
				body = strings.Replace(body, "active_streams 1", "active_streams 0", 1)
			}
		case "/.mesh/meter/admit":
			body = `{"allowed":true,"handle":"ok"}`
		case "/.mesh/meter/settle":
			body = `{"status":"settled","overage_units":1}`
		case "/readyz":
			body = "ok"
		default:
			t.Fatalf("unexpected endpoint %s", r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	c := config{Peers: []string{"a", "b", "c"}, Streams: 3, DurationS: 1}
	before, err := sample(c, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := range before.Nodes {
		before.Nodes[i].Streams = 0
	}
	s := &soakReport{Before: before}
	r := result{Soak: s}
	var traffic traffic
	traffic.byProtocol[0].live.Store(3)
	if err = soak(c, &r, &traffic); err != nil {
		t.Fatal(err)
	}
	idle = true
	if err = s.compare(c); err != nil {
		t.Fatal(err)
	}
	last, err := cluster(c)
	if err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"c", "b", "a"} {
		versions[name] = "new"
		if err = s.observe(c, last, i); err != nil {
			t.Fatal(err)
		}
	}
	if !s.Mixed || !s.Complete || s.Overages != 1 || len(s.Samples) != 1 {
		t.Fatal(s)
	}
	versions["b"] = "repair"
	if err = s.observe(c, last, 5); err == nil {
		t.Fatal("accepted extra restart")
	}
	s.Before.Nodes[0].Processes = 0
	if err = s.compare(c); err == nil {
		t.Fatal("accepted process growth")
	}
}
