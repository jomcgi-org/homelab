package main

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// route is one way from the client to the fixture on 127.0.0.1:8081.
type route struct {
	name  string
	envoy int // the port of its Envoy
	mesh  int // the port of its control plane, or 0
	// The options of the Envoy module, as Elixir and as YAML.
	module, config string
	ingress        string // more ingress settings
	browser        bool   // a session cookie and no bearer token
	shares         bool   // the Envoy and the control plane of the route before it
}

// One replica has each of these until the end of the test.
const (
	replyKID = "bench"
	// A bearer token leaves the cache after this time, so D asks again. The
	// SWR window covers the check of an endpoint, so no request waits for one.
	caches = `, caller_cache_ttl_ms: 9500, endpoint_ttl_ms: 20000, endpoint_stale_while_revalidate_ms: 9000`
)

var replyKey = []byte("loopback benchmark, 32 bytes key")

// TestLoopbackLatency compares one warm GET at a time on each path. It runs
// the published release, the generated bootstrap and the real Envoy.
func TestLoopbackLatency(t *testing.T) {
	const warmup, requests = 500, 5000
	work, err := os.MkdirTemp("/tmp", "mesh") // a socket path has 107 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(work) })
	release := unpack(t, work)

	f := fixture{upstream: "http://127.0.0.1:8081"}
	server := f.server()
	server.Addr = "127.0.0.1:8081"
	go server.ListenAndServe()
	t.Cleanup(func() { server.Close() })

	module := func(name string, fast bool) (elixir, yaml string) {
		socket := filepath.Join(work, name+".sock")
		const cluster = `, upstream_cluster_address: "127.0.0.1", upstream_cluster_port: 8081`
		options := fmt.Sprintf("control_socket: %q, fast_path: %t", socket, fast) + cluster
		return options, "enabled: true, " + options
	}
	thin, thinYAML := module("thin", false)
	cached, cachedYAML := module("cached", false)
	fast, fastYAML := module("fast", true)
	routes := []route{
		{name: "A: static Envoy", envoy: 8082},
		{name: "B: ext_authz + StreamProxy", envoy: 8080, mesh: 4000},
		{name: "C: Slice 1, ext_authz + module", envoy: 8180, mesh: 4100, module: thin, config: thinYAML},
		{name: "C+: C with the caches of D", envoy: 8280, mesh: 4200, module: cached, config: cachedYAML, ingress: caches},
		{name: "D: Slice 2, cached bearer", envoy: 8380, mesh: 4300, module: fast, config: fastYAML, ingress: caches},
		{name: "E: Slice 2, browser cookie", envoy: 8380, mesh: 4300, browser: true, shares: true},
	}
	t.Setenv("MESH_REPLY_KEY", replyKID+":"+base64.StdEncoding.EncodeToString(replyKey))
	cookie := session(t, seed(0))
	for i, r := range routes {
		if r.shares {
			continue
		}
		dir := filepath.Join(work, fmt.Sprint(i))
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		var bootstrap []byte
		if r.mesh == 0 {
			raw, err := os.ReadFile(os.Getenv("BASELINE"))
			if err != nil {
				t.Fatal(err)
			}
			bootstrap = []byte(strings.NewReplacer("fixture.session-mesh-bench.svc", "127.0.0.1", "LOGICAL_DNS", "STATIC").Replace(string(raw)))
		} else {
			bootstrap = startMesh(t, release, dir, r)
		}
		path := filepath.Join(dir, "envoy.yaml")
		if err := os.WriteFile(path, bootstrap, 0o600); err != nil {
			t.Fatal(err)
		}
		start(t, nil, os.Getenv("ENVOY_BINARY"), "-c", path, "--concurrency", "2", "--disable-hot-restart", "--base-id", fmt.Sprint(i), "-l", "error")
	}

	get := func(r route) error { return get(r, cookie) }
	for _, r := range routes {
		deadline := time.Now().Add(90 * time.Second)
		for err := get(r); err != nil; err = get(r) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: %v", r.name, err)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	// The module paths have no hop through the BEAM proxy.
	for _, r := range routes {
		if r.mesh == 0 {
			continue
		}
		port := r.mesh + 1
		c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if (err == nil) != (r.module == "" && !r.shares) {
			t.Fatalf("proxy port %d of %s: open=%v", port, r.name, err == nil)
		}
		if err == nil {
			c.Close()
		}
	}

	times := make([]distribution, len(routes))
	asked := make([]int, len(routes))
	for i := range warmup + requests {
		if i == warmup {
			for k, r := range routes {
				asked[k] = -authorizations(t, r)
			}
		}
		for j := range routes {
			k := (i + j) % len(routes) // no path always runs first
			began := time.Now()
			if err := get(routes[k]); err != nil {
				t.Fatalf("%s: %v", routes[k].name, err)
			}
			if i >= warmup {
				times[k].RawUS = append(times[k].RawUS, time.Since(began).Microseconds())
			}
		}
	}
	for k, r := range routes {
		asked[k] += authorizations(t, r)
		times[k].summarize()
	}
	row := func(name, number string, d distribution) {
		format := strings.ReplaceAll("LATENCY %-32s p50=# p95=# p99=# ms", "#", number)
		t.Logf(format, name, d.P50Ms, d.P95Ms, d.P99Ms)
	}
	t.Logf("LATENCY %d warm GETs for each path, one at a time, %d CPUs", requests, runtime.NumCPU())
	for k, r := range routes {
		row(r.name, "%.3f", times[k])
	}
	for from, name := range []string{"A", "B", "C"} {
		for k, r := range routes[from+1:] {
			a, b := times[from+1+k], times[from]
			other, _, _ := strings.Cut(r.name, ":")
			row("delta "+other+" - "+name, "%+.3f", distribution{P50Ms: a.P50Ms - b.P50Ms, P95Ms: a.P95Ms - b.P95Ms, P99Ms: a.P99Ms - b.P99Ms})
		}
	}
	// D and E share one control plane, and only D has a token that expires.
	t.Logf("LATENCY ext_authz requests: B %d, C %d, C+ %d, D and E %d", asked[1], asked[2], asked[3], asked[4])
	for k := 1; k < 4; k++ {
		if asked[k] < requests {
			t.Errorf("%s: %d ext_authz requests for %d GETs", routes[k].name, asked[k], requests)
		}
	}
	if asked[4] > requests/100 {
		t.Errorf("the warm path asked the control plane %d times", asked[4])
	}
	logMetrics(t, times[4], times[5])
}

// get sends one GET with the credential of the path.
func get(r route, cookie string) error {
	addr := fmt.Sprintf("127.0.0.1:%d", r.envoy)
	if !r.browser {
		return probe(addr, seed(0))
	}
	req, err := http.NewRequest("GET", "http://"+addr+"/", nil)
	if err != nil {
		return err
	}
	req.Host = host(seed(0))
	req.Header.Set("Cookie", cookie)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err == nil && (resp.StatusCode != http.StatusOK || string(body) != seed(0)) {
		err = fmt.Errorf("%s with a cookie: %s: %.200q", addr, resp.Status, body)
	}
	return err
}

// session signs the cookie that Mesh.Ingress.Login gives to a browser. Mesh.Keys
// derives the key from the reply key.
func session(t *testing.T, id string) string {
	t.Helper()
	mac := hmac.New(sha256.New, replyKey)
	mac.Write([]byte("mesh-session-jwt-ed25519-v1"))
	key := ed25519.NewKeyFromSeed(mac.Sum(nil))
	encode := base64.RawURLEncoding.EncodeToString
	kid := sha256.Sum256([]byte("mesh-jwt:" + replyKID))
	part := func(v object) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return encode(b)
	}
	token := part(object{"alg": "EdDSA", "typ": "mesh-session+jwt", "kid": encode(kid[:])}) + "." + part(object{
		"iss": "mesh", "exp": time.Now().Add(time.Hour).Unix(), "route_id": id, "embed": false,
		"tenant_id": "bench", "actor_id": "driver", "zone": "client", "groups": []string{},
	})
	return "__Host-mesh-session=" + token + "." + encode(ed25519.Sign(key, []byte(token)))
}

var authorized = regexp.MustCompile(`(?m)^session_mesh_ingress_requests_total\{[^}]*mode="ext_authz"[^}]*\} (\d+)$`)

// authorizations counts the ext_authz requests that a control plane answered.
func authorizations(t *testing.T, r route) (total int) {
	t.Helper()
	if r.mesh == 0 {
		return 0
	}
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/metrics", r.mesh))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	for _, match := range authorized.FindAllSubmatch(body, -1) {
		n, err := strconv.Atoi(string(match[1]))
		if err != nil {
			t.Fatal(err)
		}
		total += n
	}
	return total
}

// unpack installs the published release with its Erlang runtime.
func unpack(t *testing.T, work string) string {
	t.Helper()
	// Without OTP_INSTALL, the Erlang of the image runs the release.
	cmd := exec.Command("bash", "-euc", `
		if [ -n "$OTP_INSTALL" ]; then
			cp -RL "$(dirname "$OTP_INSTALL")"/. "$0/otp/"
			"$0/otp/Install" -minimal "$0/otp" >/dev/null
		fi
		tar -xf "$RELEASE_TAR" -C "$0"`, work)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("unpack: %v: %s", err, out)
	}
	t.Setenv("PATH", work+"/otp/bin:"+os.Getenv("PATH"))
	t.Setenv("HOME", work)
	t.Setenv("LANG", "C.UTF-8")
	t.Setenv("RELEASE_DISTRIBUTION", "none")
	t.Setenv("ERL_CRASH_DUMP_BYTES", "0")
	t.Setenv("ENVOY_DYNAMIC_MODULES_SEARCH_PATH", filepath.Dir(absolute(t, os.Getenv("MESH_MODULE"))))
	return work + "/opt/session_mesh/bin/session_mesh"
}

func absolute(t *testing.T, path string) string {
	t.Helper()
	path, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// startMesh starts one control plane and returns the bootstrap of its Envoy.
func startMesh(t *testing.T, release, dir string, r route) []byte {
	t.Helper()
	module, option := "", ""
	if r.module != "" {
		module, option = fmt.Sprintf(", envoy_module: {%s}", r.config), fmt.Sprintf(", envoy_module: [%s]", r.module)
	}
	files := map[string]string{
		"mesh.yaml": fmt.Sprintf(`
http: {ip: "127.0.0.1", port: %d}
wedges:
  ingress: {enabled: true, sandbox_domain: apps.localhost, auth_host: auth.bench.invalid, interstitial_enabled: false, proxy_port: %d%s%s}
adapters:
  runtime: {transport: grpc, endpoint: "127.0.0.1:8081"}
`, r.mesh, r.mesh+1, r.ingress, module),
		"policy.yaml": `
version: 1
tenants:
  bench:
    rules:
      - {from_zone: client, to_zone: sandbox, capabilities: [discover, route]}
`,
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := append(os.Environ(), "RELEASE_TMP="+dir, "MESH_CONFIG="+dir+"/mesh.yaml", "MESH_POLICY="+dir+"/policy.yaml")
	eval := exec.Command(release, "eval", fmt.Sprintf(
		`IO.write(Mesh.Ingress.EnvoyBootstrap.yaml(bind_address: "127.0.0.1", port: %d, control_port: %d, proxy_port: %d, admin_port: %d%s))`,
		r.envoy, r.mesh, r.mesh+1, r.envoy+1000, option))
	eval.Env = env
	bootstrap, err := eval.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("bootstrap: %v: %s", err, exit.Stderr)
		}
		t.Fatal(err)
	}
	start(t, env, release, "start")
	deadline := time.Now().Add(60 * time.Second)
	for {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", r.mesh))
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return bootstrap
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: the release does not start: %v", r.name, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// start runs a process group until the end of the test.
func start(t *testing.T, env []string, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Env, cmd.Stderr = env, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		cmd.Wait()
	})
}
