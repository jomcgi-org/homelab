package envoymodule

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"text/template"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"nhooyr.io/websocket"
)

// One Envoy process with the module serves these listeners. The first three
// differ only in delayed_close_timeout. direct has the same ORIGINAL_DST cluster
// and no module. fixed has the module with a STATIC cluster and no target
// header. The static process has a fixed upstream and no module.
const (
	tuned       = "tuned"        // delayed_close_timeout: 0.1s
	defaultWait = "default_wait" // the Envoy default, 1s
	noWait      = "no_wait"      // delayed_close_timeout: 0s
	direct      = "direct"
	fixed       = "fixed"
	static      = "static"
)

var (
	listeners   = map[string]string{}
	adminAddr   string
	accessLog   string
	good, evil  *upstream
	control     *plane
	moduleEnvoy *exec.Cmd
	startStatus int // of a request before the first lease
)

type upstream struct {
	addr string
	hits atomic.Int64
	// Handlers of long streams that still run, by path.
	sse, flood, ws, rpc atomic.Int64
}

func fatal(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func TestMain(m *testing.M) {
	good, evil, control = startUpstream(), startUpstream(), startPlane()
	control.holdLeases(true)
	ports := freePorts(8)
	adminAddr = ports[0]
	for i, name := range []string{tuned, defaultWait, noWait, direct, fixed, static} {
		listeners[name] = ports[i+1]
	}
	moduleEnvoy, accessLog = startEnvoy("module", adminAddr, control.path, []listener{
		{Name: tuned, Module: true, DelayedClose: "0.1s"},
		{Name: defaultWait, Module: true},
		{Name: noWait, Module: true, DelayedClose: "0s"},
		{Name: fixed, Module: true, Fixed: true, DelayedClose: "0.1s"},
		{Name: direct, DelayedClose: "0.1s"},
	})
	staticEnvoy, _ := startEnvoy("static", ports[7], "", []listener{{Name: static, Fixed: true, DelayedClose: "0.1s"}})
	resp, err := get(context.Background(), http.DefaultClient, tuned, "/", http.Header{"X-Mesh-Envoy-Grant": {"a.b"}})
	fatal(err)
	resp.Body.Close()
	startStatus = resp.StatusCode

	code := m.Run()
	for _, envoy := range []*exec.Cmd{moduleEnvoy, staticEnvoy} {
		_ = envoy.Process.Signal(os.Interrupt)
		if err := envoy.Wait(); err != nil {
			fmt.Fprintln(os.Stderr, "Envoy did not stop cleanly:", err)
			code = 1
		}
	}
	control.stop()
	os.Exit(code)
}

func freePorts(n int) []string {
	var addrs []string
	for range n {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		fatal(err)
		defer l.Close()
		addrs = append(addrs, l.Addr().String())
	}
	return addrs
}

type listener struct {
	Name, DelayedClose string
	Module             bool
	Fixed              bool // a STATIC cluster in place of ORIGINAL_DST
}

func (l listener) Port() string { return port(listeners[l.Name]) }

func port(addr string) string { return addr[strings.LastIndex(addr, ":")+1:] }

var bootstrap = template.Must(template.New("envoy").Parse(`
admin: {address: {socket_address: {address: 127.0.0.1, port_value: {{.AdminPort}}}}}
{{- if .Socket}}
bootstrap_extensions:
  - name: envoy.bootstrap.dynamic_modules
    typed_config:
      "@type": type.googleapis.com/envoy.extensions.bootstrap.dynamic_modules.v3.DynamicModuleBootstrapExtension
      dynamic_module_config: {name: mesh_envoy, do_not_close: true}
      extension_name: mesh_control
      extension_config:
        "@type": type.googleapis.com/google.protobuf.Struct
        value: {control_socket: {{.Socket}}, control_uid: {{.UID}}}
{{- end}}
static_resources:
  listeners:
{{- range .Listeners}}
    - name: {{.Name}}
      address: {socket_address: {address: 127.0.0.1, port_value: {{.Port}}}}
      filter_chains:
        - filters:
            - name: envoy.filters.network.http_connection_manager
              typed_config:
                "@type": type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager
                stat_prefix: {{.Name}}
                use_remote_address: true
                normalize_path: true
                {{- if .DelayedClose}}
                delayed_close_timeout: {{.DelayedClose}}
                {{- end}}
                {{- if .Module}}
                access_log:
                  - name: envoy.access_loggers.file
                    typed_config:
                      "@type": type.googleapis.com/envoy.extensions.access_loggers.file.v3.FileAccessLog
                      path: {{$.AccessLog}}
                      log_format:
                        text_format_source:
                          inline_string: "%REQ(X-TEST-ID)% %RESPONSE_CODE_DETAILS% original=%REQ(X-ENVOY-ORIGINAL-DST-HOST)% target=%REQ(ATE-TARGET-ACTOR)% grant=%REQ(X-MESH-ENVOY-GRANT)%\n"
                {{- end}}
                upgrade_configs: [{upgrade_type: websocket}]
                route_config:
                  virtual_hosts:
                    - name: all
                      domains: ["*"]
                      routes:
                        {{- if .Module}}
                        # The control plane answers these paths without a grant.
                        - match: {prefix: "/.mesh/"}
                          direct_response: {status: 204}
                          typed_per_filter_config:
                            mesh_stream_proxy:
                              "@type": type.googleapis.com/envoy.config.route.v3.FilterConfig
                              disabled: true
                        {{- end}}
                        - match: {prefix: "/"}
                          route: {cluster: {{if .Fixed}}fixed{{else}}original_dst{{end}}, timeout: 0s}
                http_filters:
                  {{- if .Module}}
                  - name: mesh_stream_proxy
                    typed_config:
                      "@type": type.googleapis.com/envoy.extensions.filters.http.dynamic_modules.v3.DynamicModuleFilter
                      dynamic_module_config: {name: mesh_envoy, do_not_close: true}
                      filter_name: mesh_stream_proxy
                      {{- if not .Fixed}}
                      filter_config:
                        "@type": type.googleapis.com/google.protobuf.StringValue
                        value: '{"upstream_target_header": "Ate-Target-Actor"}'
                      {{- end}}
                  {{- end}}
                  - name: envoy.filters.http.router
                    typed_config:
                      "@type": type.googleapis.com/envoy.extensions.filters.http.router.v3.Router
{{- end}}
  clusters:
    - name: fixed
      connect_timeout: 1s
      type: STATIC
      load_assignment:
        cluster_name: fixed
        endpoints: [{lb_endpoints: [{endpoint: {address: {socket_address: {address: 127.0.0.1, port_value: {{.UpstreamPort}}}}}}]}]
      typed_extension_protocol_options: &protocol
        envoy.extensions.upstreams.http.v3.HttpProtocolOptions:
          "@type": type.googleapis.com/envoy.extensions.upstreams.http.v3.HttpProtocolOptions
          use_downstream_protocol_config: {http_protocol_options: {}, http2_protocol_options: {}}
    - name: original_dst
      connect_timeout: 1s
      type: ORIGINAL_DST
      lb_policy: CLUSTER_PROVIDED
      original_dst_lb_config: {use_http_header: true}
      typed_extension_protocol_options: *protocol
`))

// The command line of an Envoy, and the path of its access log.
func envoyCommand(name, admin, socket string, ls []listener, flags ...string) (*exec.Cmd, string) {
	dir, err := os.MkdirTemp(os.Getenv("TEST_TMPDIR"), name)
	fatal(err)
	log := filepath.Join(dir, "access.log")
	var config bytes.Buffer
	fatal(bootstrap.Execute(&config, map[string]any{
		"AdminPort": port(admin), "Listeners": ls, "Socket": socket, "UID": os.Getuid(),
		"AccessLog": log, "UpstreamPort": port(good.addr),
	}))
	path := filepath.Join(dir, "envoy.yaml")
	fatal(os.WriteFile(path, config.Bytes(), 0o600))
	module, err := filepath.Abs(os.Getenv("MESH_MODULE"))
	fatal(err)
	cmd := exec.Command(os.Getenv("ENVOY_BINARY"), slices.Concat([]string{
		"-c", path, "--concurrency", "2", "--disable-hot-restart", "--file-flush-interval-msec", "20",
		"-l", "warning", "--component-log-level", "dynamic_modules:info",
	}, flags)...)
	cmd.Env = append(os.Environ(), "ENVOY_DYNAMIC_MODULES_SEARCH_PATH="+filepath.Dir(module))
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	// An Envoy that outlives a failed test holds its output open, and Bazel waits.
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	return cmd, log
}

func startEnvoy(name, admin, socket string, ls []listener) (*exec.Cmd, string) {
	cmd, log := envoyCommand(name, admin, socket, ls)
	fatal(cmd.Start())
	end := time.Now().Add(20 * time.Second)
	for {
		if resp, err := http.Get("http://" + admin + "/ready"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return cmd, log
			}
		}
		if time.Now().After(end) {
			fatal(fmt.Errorf("%s Envoy is not ready", name))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

const (
	watchPath = "/bench.Echo/Watch"
	countPath = "/bench.Echo/Count"
)

func startUpstream() *upstream {
	u := &upstream{}
	rpc := grpc.NewServer()
	rpc.RegisterService(&grpc.ServiceDesc{
		ServiceName: "bench.Echo", HandlerType: (*any)(nil),
		Streams: []grpc.StreamDesc{
			{StreamName: "Watch", Handler: u.watch, ServerStreams: true},
			{StreamName: "Count", Handler: count, ServerStreams: true},
		},
	}, u)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-Seen-Host", r.Host)
		_ = json.NewEncoder(w).Encode(r.Header)
	})
	mux.HandleFunc("GET /cookies", func(w http.ResponseWriter, _ *http.Request) { hostileHeaders(w.Header()) })
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		defer track(&u.sse)()
		w.Header().Set("Content-Type", "text/event-stream")
		for {
			if _, err := io.WriteString(w, "data: alive\n\n"); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(interval(r.URL.Query().Get("ms"))):
			}
		}
	})
	mux.HandleFunc("GET /flood", func(w http.ResponseWriter, r *http.Request) {
		defer track(&u.flood)()
		w.Header().Set("Content-Type", "text/event-stream")
		block := bytes.Repeat([]byte("data: flood\n\n"), 4096)
		for r.Context().Err() == nil {
			if _, err := w.Write(block); err != nil {
				return
			}
		}
	})
	mux.HandleFunc("GET /ws", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("hostile") {
			hostileHeaders(w.Header())
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer track(&u.ws)()
		defer c.CloseNow()
		for {
			kind, b, err := c.Read(r.Context())
			if err != nil || c.Write(r.Context(), kind, b) != nil {
				return
			}
		}
	})
	mux.Handle("POST /", rpc)
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	fatal(err)
	u.addr = l.Addr().String()
	server := &http.Server{Protocols: protocols, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.hits.Add(1)
		mux.ServeHTTP(w, r)
	})}
	go func() { _ = server.Serve(l) }()
	return u
}

func track(n *atomic.Int64) func() {
	n.Add(1)
	return func() { n.Add(-1) }
}

func interval(ms string) time.Duration {
	n, err := strconv.Atoi(ms)
	if err != nil {
		n = 20
	}
	return time.Duration(n) * time.Millisecond
}

func (u *upstream) watch(_ any, s grpc.ServerStream) error {
	defer track(&u.rpc)()
	var request wrapperspb.StringValue
	if err := s.RecvMsg(&request); err != nil {
		return err
	}
	for {
		if err := s.SendMsg(&request); err != nil {
			return err
		}
		select {
		case <-s.Context().Done():
			return nil
		case <-time.After(interval(request.Value)):
		}
	}
}

func count(_ any, s grpc.ServerStream) error {
	var request wrapperspb.StringValue
	if err := s.RecvMsg(&request); err != nil {
		return err
	}
	for range 5 {
		if err := s.SendMsg(&request); err != nil {
			return err
		}
	}
	s.SetTrailer(metadata.Pairs("x-count", "5"))
	return nil
}

func hostileHeaders(h http.Header) {
	h["Set-Cookie"] = []string{
		"app=1; Path=/; HttpOnly", "toss=1; Domain=app.example", "__Host-mesh-session=x; Path=/; Secure",
		"second=2; SameSite=Lax", "Mesh-a=1", "__SECURE-MESH-a=1", "c=3; Path=/; dOmAiN =.app.example",
	}
	h["Content-Security-Policy"] = []string{"frame-ancestors *", "default-src *"}
	h["X-Robots-Tag"] = []string{"all", "index"}
}

func eventually(t testing.TB, what string, ok func() bool) {
	t.Helper()
	start := time.Now()
	for !ok() {
		if time.Since(start) > 5*time.Second {
			t.Fatalf("timeout: %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func testContext(t testing.TB) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	return ctx
}
