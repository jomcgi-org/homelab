package envoymodule

import (
	"io"
	"math"
	"net/http"
	"runtime"
	"slices"
	"testing"
	"time"
)

// Compares one warm GET at a time on three paths. direct has the ORIGINAL_DST
// cluster without the module, so it separates the cost of each.
func TestWarmGETLatency(t *testing.T) {
	const warmup, requests, perProtocol = 500, 5000, 5
	control.ready(t)
	paths := []string{static, direct, tuned}
	for _, path := range paths {
		if path == direct {
			continue // it shares its Envoy process with tuned
		}
		for range perProtocol {
			for _, k := range kinds {
				k.open(t, control, path, "bench", 100)
			}
		}
	}

	clients := map[string]*http.Client{}
	times := map[string][]time.Duration{}
	for _, path := range paths {
		clients[path] = &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 1}}
		defer clients[path].CloseIdleConnections()
	}
	ctx := testContext(t)
	for i := range warmup + requests {
		for j := range paths {
			path := paths[(i+j)%len(paths)] // no path always runs first
			// Every path sends the same headers. The signing is not in the time.
			h := control.headers(http.MethodGet, path, "/", "bench", newHandle())
			if path == direct {
				h.Set("x-envoy-original-dst-host", good.addr)
			}
			began := time.Now()
			resp, err := get(ctx, clients[path], path, "/", h)
			if err != nil {
				t.Fatal(err)
			}
			_, err = io.Copy(io.Discard, resp.Body)
			took := time.Since(began)
			resp.Body.Close()
			if err != nil || resp.StatusCode != http.StatusOK {
				t.Fatal(resp.Status, err)
			}
			if i >= warmup {
				times[path] = append(times[path], took)
			}
		}
	}
	percentile := func(path string, p float64) float64 {
		s := times[path]
		return millis(s[int(math.Ceil(float64(len(s))*p/100))-1])
	}
	for _, path := range paths {
		slices.Sort(times[path])
	}
	names := map[string]string{static: "static Envoy", direct: "ORIGINAL_DST, no module", tuned: "ORIGINAL_DST + libmesh_envoy.so"}
	t.Logf("LATENCY %d warm GETs for each path, %d streams open on each Envoy, %d CPUs", requests, 3*perProtocol, runtime.NumCPU())
	for _, path := range paths {
		t.Logf("LATENCY %-32s p50=%.3f p95=%.3f p99=%.3f max=%.3f ms, delta p50=%+.3f p95=%+.3f p99=%+.3f ms", names[path],
			percentile(path, 50), percentile(path, 95), percentile(path, 99), percentile(path, 100),
			percentile(path, 50)-percentile(static, 50), percentile(path, 95)-percentile(static, 95), percentile(path, 99)-percentile(static, 99))
	}
	control.cut(t, "route", message{"route_id": "bench"})
}
