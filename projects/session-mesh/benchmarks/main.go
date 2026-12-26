// mesh-bench runs the same workload locally and in restricted Jobs.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

type config struct {
	Mode, Commit, Network, Client, Envoy   string
	Peers                                  []string
	Streams, DurationS, IdleS, ChangesPerS int
	Routes                                 []int
}

func number(key string, fallback int) int {
	if raw := os.Getenv(key); raw != "" {
		n, _ := strconv.Atoi(raw)
		return n
	}
	return fallback
}

func settings(mode string) (config, error) {
	c := config{
		Mode: mode, Commit: os.Getenv("COMMIT_SHA"), Network: os.Getenv("NETWORK"),
		Envoy: os.Getenv("ENVOY_IMAGE"), Client: runtime.Version(),
		Peers:   strings.Split(os.Getenv("PEERS"), ","),
		Streams: number("STREAMS", 2000), DurationS: number("DURATION_S", 60),
		IdleS: number("IDLE_S", 120), ChangesPerS: number("CHANGES_PER_S", 50),
		Routes: []int{100, 1000, 3000},
	}
	if mode == "soak" {
		c.DurationS = number("DURATION_S", 86400)
		c.Routes = []int{3000}
	}
	if mode != "soak" && mode != "bench" || !regexp.MustCompile("^[a-f0-9]{40}$").MatchString(c.Commit) ||
		len(c.Peers) != 3 || c.Network == "" || c.Envoy == "" ||
		c.Streams < 3 || c.DurationS < 1 || c.IdleS < 1 || c.ChangesPerS < 10 || c.ChangesPerS > 50 {
		return c, errors.New("invalid mode, revision, hardware, peers, load or duration")
	}
	for i, p := range c.Peers {
		if !regexp.MustCompile("^[a-zA-Z0-9.-]+$").MatchString(p) || slices.Contains(c.Peers[:i], p) {
			return c, errors.New("invalid or duplicate peer")
		}
	}
	return c, nil
}

type report struct {
	Schema            string
	Config            config
	Started, Finished time.Time
	Hardware          []identity
	Results           []*result
	Error             string
	Passed            bool
}
type result struct {
	Routes, LiveAtEnd        int
	Protocols                map[string]map[string]int64
	Resets                   int64
	Warm, Static, PublishAck distribution
	WarmP99DeltaMs           float64
	ElapsedS                 float64
	Soak                     *soakReport `json:",omitempty"`
}
type distribution struct {
	RawUS               []int64
	P50Ms, P95Ms, P99Ms float64
}

func (d *distribution) summarize() {
	if len(d.RawUS) == 0 {
		return
	}
	a := slices.Clone(d.RawUS)
	slices.Sort(a)
	percentile := func(p int) float64 { return float64(a[(len(a)*p-1)/100]) / 1000 }
	d.P50Ms, d.P95Ms, d.P99Ms = percentile(50), percentile(95), percentile(99)
}
func host(id string) string { return "a-" + id + ".apps.localhost" }
func seed(i int) string     { return fmt.Sprintf("%032x", i+1) }

var client = &http.Client{Timeout: 5 * time.Second, Transport: reuse(), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// Overlapping publications exceed the default of two idle connections per
// host. Each new connection costs a DNS lookup and a handshake.
func reuse() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConns, t.MaxIdleConnsPerHost = 0, 128
	return t
}

func call(addr, path, authority string, input any) ([]byte, error) {
	method := "GET"
	var body io.Reader
	if input != nil {
		method = "POST"
		b, err := json.Marshal(input)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, "http://"+addr+path, body)
	if err != nil {
		return nil, err
	}
	if authority != "" {
		req.Host = authority
	}
	req.Header.Set("X-Mesh-Authorization", credential)
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s%s: %s: %.200q", addr, path, resp.Status, b)
	}
	return b, err
}

func probe(addr, id string) error {
	b, err := call(addr, "/", host(id), nil)
	if err != nil {
		return err
	}
	if string(b) != id {
		return fmt.Errorf("%s: unexpected route", addr)
	}
	return nil
}

type object = map[string]any

func mcp(peer, tool string, args object) (string, error) {
	b, err := call(peer+":4000", "/mcp", "", object{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": object{"name": tool, "arguments": args}})
	if err != nil {
		return "", fmt.Errorf("%s: %w", tool, err)
	}
	var reply struct {
		Result struct {
			StructuredContent *struct {
				RouteID string `json:"route_id"`
				Removed bool
				State   string
			}
		}
	}
	if err = json.Unmarshal(b, &reply); err != nil {
		return "", err
	}
	v := reply.Result.StructuredContent
	if v == nil || tool == "expose" && len(v.RouteID) != 32 || tool == "unexpose" && !v.Removed || tool == "attach" && v.State != "attached" {
		return "", fmt.Errorf("invalid %s response", tool)
	}
	return v.RouteID, nil
}

// Envoy has a static wildcard, so the observable ACK is successful
// data-plane delivery on every replica, not a synthetic xDS response.
func publication(peers []string) (int64, error) {
	start := time.Now()
	id, err := mcp(peers[0], "expose", object{"endpoint": "echo", "allow_zones": []string{"client"}})
	if err != nil {
		return 0, err
	}
	for _, p := range peers {
		for {
			err = probe(p+":8080", id)
			if err == nil || time.Since(start) > 3*time.Second {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err != nil {
			break
		}
	}
	elapsed := time.Since(start).Microseconds()
	_, cleanup := mcp(peers[0], "unexpose", object{"route_id": id})
	return elapsed, errors.Join(err, cleanup)
}

func churn(c config, start, end time.Time, r *result) error {
	// Each transient exposure and its retirement are two route changes.
	interval := 2 * time.Second / time.Duration(c.ChangesPerS)
	type ack struct {
		us  int64
		err error
	}
	replies := make(chan ack, 128)
	count := 0
	var first error
	receive := func() {
		a := <-replies
		count--
		if a.err != nil {
			if first == nil {
				first = a.err
			}
		} else {
			r.PublishAck.RawUS = append(r.PublishAck.RawUS, a.us)
		}
	}
	for at := start; at.Before(end); at = at.Add(interval) {
		if count == cap(replies) {
			receive()
		}
		if first != nil || time.Since(at) > interval {
			if first == nil {
				first = errors.New("publication schedule missed")
			}
			break
		}
		time.Sleep(time.Until(at))
		count++
		go func() { us, err := publication(c.Peers); replies <- ack{us, err} }()
	}
	for count > 0 {
		receive()
	}
	r.PublishAck.summarize()
	return first
}

func warm(c config, r *result) error {
	for _, p := range c.Peers {
		for _, port := range []string{":8080", ":8082"} {
			if err := probe(p+port, seed(0)); err != nil {
				return err
			}
		}
	}
	if _, err := mcp(c.Peers[0], "attach", object{}); err != nil {
		return err
	}
	start := time.Now()
	end := start.Add(time.Duration(c.DurationS) * time.Second)
	done := make(chan error, 1)
	go func() { done <- churn(c, start, end, r) }()
	var err error
	for i := 0; time.Now().Before(end) && err == nil; i++ {
		p, id := c.Peers[i%3], seed(i%r.Routes)
		for k := range 2 {
			d, port := &r.Warm, ":8080"
			if (i+k)%2 == 1 {
				d, port = &r.Static, ":8082"
			}
			begin := time.Now()
			if err = probe(p+port, id); err != nil {
				break
			}
			d.RawUS = append(d.RawUS, time.Since(begin).Microseconds())
		}
		time.Sleep(3 * time.Millisecond)
	}
	err = errors.Join(err, <-done)
	r.ElapsedS = time.Since(start).Seconds()
	_, detach := mcp(c.Peers[0], "detach", object{})
	r.Warm.summarize()
	r.Static.summarize()
	r.WarmP99DeltaMs = r.Warm.P99Ms - r.Static.P99Ms
	if err != nil || detach != nil {
		return errors.Join(err, detach)
	}
	if len(r.Warm.RawUS) < r.Routes || len(r.PublishAck.RawUS) == 0 ||
		c.Mode == "bench" && (r.PublishAck.P99Ms >= 2000 || r.WarmP99DeltaMs >= 5) {
		return errors.New("insufficient coverage or RFC latency threshold missed")
	}
	return nil
}

func run(c config, out *report) error {
	hw, err := cluster(c)
	if err != nil {
		return err
	}
	out.Hardware = hw
	var failures []error
	for _, routes := range c.Routes {
		r := &result{Routes: routes}
		out.Results = append(out.Results, r)
		// Seed once through the first replica. Verify replication separately.
		for i := range routes {
			if i%50 == 0 {
				time.Sleep(75 * time.Millisecond)
			}
			if err = probe(c.Peers[0]+":8080", seed(i)); err != nil {
				return fmt.Errorf("seed %d of %d routes: %w", i+1, routes, err)
			}
		}
		if err = waitRoutes(c, routes); err != nil {
			return err
		}
		if c.Mode == "soak" {
			time.Sleep(time.Duration(c.IdleS) * time.Second)
			r.Soak = &soakReport{}
			if r.Soak.Before, err = sample(c, 0); err != nil {
				return err
			}
		}
		var t traffic
		err = t.start(c, routes)
		if err == nil {
			if c.Mode == "bench" {
				err = warm(c, r)
			} else {
				err = soak(c, r, &t)
			}
		}
		t.finish(r)
		if c.Mode == "soak" {
			time.Sleep(time.Duration(c.IdleS) * time.Second)
			err = errors.Join(err, r.Soak.compare(c))
		}
		if r.LiveAtEnd != c.Streams || c.Mode == "bench" && r.Resets != 0 {
			err = errors.Join(err, errors.New("stream target missed"))
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%d routes: %w", routes, err))
		}
	}
	return errors.Join(failures...)
}

func main() {
	mode := ""
	if len(os.Args) == 2 {
		mode = os.Args[1]
	}
	if mode == "smoke" {
		if err := smoke(); err != nil {
			panic(err)
		}
		return
	}
	if mode == "fixture" {
		f := fixture{upstream: os.Getenv("UPSTREAM_URL")}
		go func() { panic(f.adapters()) }()
		if err := f.server().ListenAndServe(); err != nil {
			panic(err)
		}
	}
	c, err := settings(mode)
	out := report{Schema: "mesh-bench/v1", Config: c, Started: time.Now().UTC()}
	if err == nil {
		err = run(c, &out)
	}
	out.Finished = time.Now().UTC()
	out.Passed = err == nil
	if err != nil {
		out.Error = err.Error()
	}
	if json.NewEncoder(os.Stdout).Encode(out) != nil || !out.Passed {
		os.Exit(1)
	}
}

// smoke is confined to the local test release. It cannot produce RFC evidence.
func smoke() error {
	const peer = "127.0.0.1"
	f := fixture{upstream: "http://127.0.0.1:8081"}
	srv := f.server()
	srv.Addr = peer + ":8081"
	go srv.ListenAndServe()
	defer srv.Close()
	c := config{Mode: "smoke", Peers: []string{peer, peer, peer}, Streams: 9, DurationS: 1, ChangesPerS: 10}
	for range 30 {
		if _, err := info(peer); err == nil {
			break
		}
		time.Sleep(time.Second)
	}
	if _, err := info(peer); err != nil {
		return err
	}
	if err := probe(peer+":8080", seed(0)); err != nil {
		return err
	}
	var t traffic
	r := result{Routes: 1, Soak: &soakReport{}}
	err := t.start(c, 1)
	if err == nil {
		err = func() error {
			if e := warm(c, &r); e != nil {
				return e
			}
			if e := r.Soak.meter(peer, 0, 1); e != nil {
				return e
			}
			s, e := sample(c, 0)
			if e != nil {
				return e
			}
			if s.Nodes[0].Streams != 9 || s.Nodes[0].Routes != 1 {
				return fmt.Errorf("bad load sample: %+v", s)
			}
			return nil
		}()
	}
	t.finish(&r)
	if err != nil {
		return err
	}
	if r.Resets != 0 || r.LiveAtEnd != c.Streams || len(r.Static.RawUS) == 0 || len(r.PublishAck.RawUS) != 5 {
		return errors.New("stream reset during smoke")
	}
	return json.NewEncoder(os.Stdout).Encode(report{Schema: "mesh-bench/v1", Config: c, Results: []*result{&r}})
}
