package envoymodule

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"nhooyr.io/websocket"
)

const (
	cutLimit = 500 * time.Millisecond
	samples  = 20
)

// An open stream. ended gets the error that the client saw, and the time.
type open struct {
	handle string
	ended  chan end
}

type end struct {
	at  time.Time
	err error
}

func (o open) wait(t testing.TB) end {
	t.Helper()
	select {
	case e := <-o.ended:
		return e
	case <-time.After(5 * time.Second):
		t.Fatal("the client still has its stream 5 s after the cut")
		return end{}
	}
}

func (o open) wantAlive(t testing.TB, p *plane) {
	t.Helper()
	select {
	case e := <-o.ended:
		t.Fatalf("a cut ended another stream: %v", e.err)
	default:
		p.wantHandle(t, o.handle, true)
	}
}

// Reads until the stream fails. Returns after the third message arrived.
func follow(t testing.TB, handle string, next func() error) open {
	t.Helper()
	for range 3 {
		if err := next(); err != nil {
			t.Fatalf("the stream did not start: %v", err)
		}
	}
	o := open{handle, make(chan end, 1)}
	go func() {
		for {
			if err := next(); err != nil {
				o.ended <- end{time.Now(), err}
				return
			}
		}
	}()
	return o
}

func do(ctx context.Context, client *http.Client, method, listener, target string, h http.Header) (*http.Response, error) {
	r, err := http.NewRequestWithContext(ctx, method, "http://"+listeners[listener]+target, nil)
	if err != nil {
		return nil, err
	}
	r.Header = h
	return client.Do(r)
}

func get(ctx context.Context, client *http.Client, listener, target string, h http.Header) (*http.Response, error) {
	return do(ctx, client, http.MethodGet, listener, target, h)
}

// One request, with its whole body.
func fetch(t testing.TB, method, listener, target string, h http.Header) (*http.Response, string) {
	t.Helper()
	resp, err := do(testContext(t), http.DefaultClient, method, listener, target, h)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(b)
}

// A kind of long stream. open starts one with the given changes to its grant.
type kind struct {
	name string
	open func(t testing.TB, p *plane, listener, route string, ms int, change ...func(claims)) open
}

var kinds = []kind{{"SSE", openSSE}, {"WebSocket", openWS}, {"gRPC", openGRPC}}

func openSSE(t testing.TB, p *plane, listener, route string, ms int, change ...func(claims)) open {
	t.Helper()
	handle, target := newHandle(), fmt.Sprintf("/events?ms=%d", ms)
	client := &http.Client{Transport: &http.Transport{}}
	resp, err := get(testContext(t), client, listener, target, p.headers(http.MethodGet, listener, target, route, handle, change...))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close(); client.CloseIdleConnections() })
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" || resp.ProtoMajor != 1 {
		t.Fatalf("bad SSE response: %s %v", resp.Status, resp.Header)
	}
	lines := bufio.NewReader(resp.Body)
	return follow(t, handle, func() error {
		for {
			line, err := lines.ReadString('\n')
			if err != nil || strings.HasPrefix(line, "data: ") {
				return err
			}
		}
	})
}

func dialWS(t testing.TB, listener, target string, h http.Header) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	return websocket.Dial(testContext(t), "ws://"+listeners[listener]+target, &websocket.DialOptions{HTTPHeader: h})
}

func openWS(t testing.TB, p *plane, listener, route string, ms int, change ...func(claims)) open {
	t.Helper()
	handle, ctx := newHandle(), testContext(t)
	c, resp, err := dialWS(t, listener, "/ws", p.headers(http.MethodGet, listener, "/ws", route, handle, change...))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.CloseNow() })
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("no upgrade: %s", resp.Status)
	}
	go func() {
		for n := 1; c.Write(ctx, websocket.MessageText, []byte(fmt.Sprint(n))) == nil; n++ {
			time.Sleep(time.Duration(ms) * time.Millisecond)
		}
	}()
	n := 0
	return follow(t, handle, func() error {
		n++
		_, got, err := c.Read(ctx)
		if err == nil && string(got) != fmt.Sprint(n) {
			return fmt.Errorf("bad echo %q, want %d", got, n)
		}
		return err
	})
}

// All gRPC streams of one listener share a connection.
var grpcConns = map[string]*grpc.ClientConn{}

func dialGRPC(t testing.TB, listener string) *grpc.ClientConn {
	t.Helper()
	if conn := grpcConns[listener]; conn != nil {
		return conn
	}
	conn, err := grpc.NewClient("passthrough:///"+listeners[listener], grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	grpcConns[listener] = conn
	return conn
}

func call(t testing.TB, listener, method, message string, h http.Header) (grpc.ClientStream, error) {
	t.Helper()
	ctx := testContext(t)
	for name, values := range h {
		for _, value := range values {
			ctx = metadata.AppendToOutgoingContext(ctx, name, value)
		}
	}
	s, err := dialGRPC(t, listener).NewStream(ctx, &grpc.StreamDesc{ServerStreams: true}, method)
	if err != nil {
		return nil, err
	}
	// EOF means that the RPC already ended. RecvMsg has its status.
	if err := s.SendMsg(wrapperspb.String(message)); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return s, s.CloseSend()
}

func openGRPC(t testing.TB, p *plane, listener, route string, ms int, change ...func(claims)) open {
	t.Helper()
	handle := newHandle()
	s, err := call(t, listener, watchPath, fmt.Sprint(ms), p.headers(http.MethodPost, listener, watchPath, route, handle, change...))
	if err != nil {
		t.Fatal(err)
	}
	return follow(t, handle, func() error { return s.RecvMsg(new(wrapperspb.StringValue)) })
}

// The status of an RPC that the module must refuse.
func refusal(t testing.TB, h http.Header) codes.Code {
	t.Helper()
	s, err := call(t, tuned, countPath, "alive", h)
	if err == nil {
		err = s.RecvMsg(new(wrapperspb.StringValue))
	}
	return status.Code(err)
}

func millis(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func report(t testing.TB, what string, times []time.Duration, last error) {
	t.Helper()
	slices.Sort(times)
	t.Logf("CUT %-34s n=%d min=%.3f p50=%.3f max=%.3f ms; client saw: %v", what, len(times),
		millis(times[0]), millis(times[len(times)/2]), millis(times[len(times)-1]), last)
	if longest := times[len(times)-1]; longest >= cutLimit || times[0] < 0 {
		t.Errorf("%s: the cuts took %s to %s, want 0 to %s", what, times[0], longest, cutLimit)
	}
}

func TestNoLeaseAtStart(t *testing.T) {
	if startStatus != http.StatusServiceUnavailable {
		t.Fatalf("got %d before the first lease, want 503", startStatus)
	}
}

// ---- cuts ----

// Times one cut of one stream, n times. The time starts before the command.
func TestRouteCutLatency(t *testing.T) {
	control.ready(t)
	for _, k := range kinds {
		other := k.open(t, control, tuned, "bystander", 20)
		var times []time.Duration
		var last error
		for range samples {
			o := k.open(t, control, tuned, "victim", 5)
			control.wantHandle(t, o.handle, true)
			began := time.Now()
			control.cut(t, "route", message{"tenant_id": "tenant-victim", "route_id": "victim"})
			control.wantHandle(t, o.handle, false)
			e := o.wait(t)
			times, last = append(times, e.at.Sub(began)), e.err
		}
		report(t, k.name+", route", times, last)
		other.wantAlive(t, control)
	}
	control.cut(t, "all", nil)
	eventually(t, "the upstream handlers end", func() bool {
		return good.sse.Load() == 0 && good.ws.Load() == 0 && good.rpc.Load() == 0
	})
}

func TestCutScopes(t *testing.T) {
	control.ready(t)
	for _, k := range kinds {
		for scope, fields := range map[string]func(open) message{
			"principal": func(open) message { return message{"tenant_id": "tenant-victim", "actor_uid": "user-victim"} },
			"tenant":    func(open) message { return message{"tenant_id": "tenant-victim"} },
			"stream":    func(o open) message { return message{"stream_id": control.lookup(t, o.handle).StreamID} },
		} {
			victim := k.open(t, control, tuned, "victim", 5)
			other := k.open(t, control, tuned, "bystander", 20)
			// The right id in the wrong tenant matches nothing.
			control.cut(t, "route", message{"tenant_id": "tenant-other", "route_id": "victim"})
			control.cut(t, "principal", message{"tenant_id": "tenant-other", "actor_uid": "user-victim"})
			victim.wantAlive(t, control)

			m := fields(victim)
			began := time.Now()
			control.cut(t, scope, m)
			control.wantHandle(t, victim.handle, false)
			e := victim.wait(t)
			report(t, k.name+", "+scope, []time.Duration{e.at.Sub(began)}, e.err)
			other.wantAlive(t, control)
			control.cut(t, "all", nil)
			other.wait(t)
		}
	}
}

func TestCredentialExpiry(t *testing.T) {
	control.ready(t)
	for _, k := range kinds {
		expires := nowMS() + 700
		victim := k.open(t, control, tuned, "victim", 5, func(c claims) { c["principal"].(claims)["expires_at_ms"] = expires })
		other := k.open(t, control, tuned, "victim", 20)
		victim.wantAlive(t, control)
		e := victim.wait(t)
		report(t, k.name+", credential expiry", []time.Duration{e.at.Sub(time.UnixMilli(expires))}, e.err)
		control.wantHandle(t, victim.handle, false)
		other.wantAlive(t, control)
	}
	control.cut(t, "all", nil)
}

// Each way to lose the lease ends every stream, and new requests get a 503.
func TestLeaseLoss(t *testing.T) {
	old := control.headers(http.MethodGet, tuned, "/", "a", newHandle())
	for _, loss := range []struct {
		name string
		lose func() time.Time
	}{
		{"expire", func() time.Time { began := time.Now(); control.expire(t); return began }},
		{"disconnect", func() time.Time { began := time.Now(); control.disconnect(t); return began }},
		// Nothing sends a command here: the lease lapses because nobody renews it.
		{"lapse", func() time.Time { return time.Time{} }},
	} {
		control.ready(t)
		// The connection of the last two comes back without a lease.
		control.holdLeases(true)
		var lapses time.Time
		if loss.name == "lapse" {
			const ttl = 1500 * time.Millisecond
			// The module counts whole milliseconds, so its deadline can be 1 ms early.
			lapses = time.Now().Add(ttl - time.Millisecond)
			control.do(t, func() { control.lease(ttl) })
			control.sync(t)
		}
		opened := map[string]open{}
		for _, k := range kinds {
			opened[k.name] = k.open(t, control, tuned, "a", 5)
		}
		old = control.headers(http.MethodGet, tuned, "/", "a", newHandle())
		began := loss.lose()
		if loss.name == "lapse" {
			began = lapses
		}
		for name, o := range opened {
			e := o.wait(t)
			report(t, name+", "+loss.name, []time.Duration{e.at.Sub(began)}, e.err)
		}
		for _, o := range opened {
			control.wantHandle(t, o.handle, false)
		}
		if resp, body := fetch(t, http.MethodGet, tuned, "/", old); resp.StatusCode != 503 || body != "lease expired" {
			t.Errorf("%s: GET: %s %q, want 503", loss.name, resp.Status, body)
		}
		h := control.headers(http.MethodGet, tuned, "/ws", "a", newHandle())
		if _, resp, err := dialWS(t, tuned, "/ws", h); err == nil || resp == nil || resp.StatusCode != 503 {
			t.Errorf("%s: WebSocket: %v %v, want 503", loss.name, resp, err)
		}
		h = control.headers(http.MethodPost, tuned, countPath, "a", newHandle())
		if code := refusal(t, h); code != codes.Unavailable {
			t.Errorf("%s: gRPC: %v, want Unavailable", loss.name, code)
		}
		eventually(t, "the upstream handlers end", func() bool {
			return good.sse.Load() == 0 && good.ws.Load() == 0 && good.rpc.Load() == 0
		})
		// A new lease does not bring the old grant back.
		control.ready(t)
		if resp, _ := fetch(t, http.MethodGet, tuned, "/", old); resp.StatusCode != 403 {
			t.Errorf("%s: an old grant: %s, want 403", loss.name, resp.Status)
		}
		if resp, _ := fetch(t, http.MethodGet, tuned, "/", control.headers(http.MethodGet, tuned, "/", "a", newHandle())); resp.StatusCode != 200 {
			t.Errorf("%s: a new grant: %s, want 200", loss.name, resp.Status)
		}
	}
}

// ---- the control protocol ----

func TestLookupHandle(t *testing.T) {
	control.ready(t)
	expires := nowMS() + 3600_000
	for _, k := range kinds {
		o := k.open(t, control, tuned, "victim", 5, func(c claims) { c["principal"].(claims)["expires_at_ms"] = expires })
		r := control.lookup(t, o.handle)
		ref := "space/victim"
		if r.RuntimeRef == nil || *r.RuntimeRef != ref || r.StreamID == 0 {
			t.Fatalf("%s: %+v", k.name, r)
		}
		r.RuntimeRef, r.StreamID, r.ReqID = nil, 0, 0
		if want := (handleResult{
			Type: "handle_result", Open: true, TenantID: "tenant-victim", RouteID: "victim", RouteEpoch: 3,
			OwnerActorUID: "owner-victim", ActivationID: "activation-victim",
			ActorID: "id-victim", ActorUID: "user-victim", Zone: "human", ExpiresAtMS: uint64(expires),
		}); r != want {
			t.Errorf("%s: got %+v, want %+v", k.name, r, want)
		}
		control.cut(t, "route", message{"route_id": "victim"})
		if r := control.lookup(t, o.handle); r != (handleResult{Type: "handle_result", ReqID: r.ReqID}) {
			t.Errorf("%s: a cut stream has %+v", k.name, r)
		}
		o.wait(t)
	}
	// The client ends the stream.
	ctx, cancel := context.WithCancel(testContext(t))
	handle := newHandle()
	resp, err := get(ctx, &http.Client{Transport: &http.Transport{}}, tuned, "/events", control.headers(http.MethodGet, tuned, "/events", "a", handle))
	if err != nil {
		t.Fatal(err)
	}
	control.wantHandle(t, handle, true)
	cancel()
	resp.Body.Close()
	eventually(t, "the handle of an aborted request goes away", func() bool { return !control.lookup(t, handle).Open })
}

func TestProtocolErrorsFailClosed(t *testing.T) {
	control.ready(t)
	o := openSSE(t, control, tuned, "a", 5)
	control.command(t, message{"type": "from_the_future", "v": 1, "x": message{}}, message{"type": "lease", "epoch": control.epoch, "ttl_ms": 1})
	o.wantAlive(t, control)
	for name, line := range map[string]any{
		"not JSON":       "nonsense",
		"new version":    message{"type": "expire", "v": 2},
		"new cut":        message{"type": "cut", "scope": "galaxy"},
		"incomplete cut": message{"type": "cut", "scope": "route"},
		"old epoch":      message{"type": "lease", "epoch": 1, "ttl_ms": 60000},
		"short key":      message{"type": "grant_key", "kid": "k", "key_b64": "AAAA"},
	} {
		control.ready(t)
		o := openSSE(t, control, tuned, "a", 5)
		hellos := control.hellos.Load()
		control.command(t, line)
		o.wait(t)
		eventually(t, name+": a new connection", func() bool { return control.hellos.Load() == hellos+1 })
		control.ready(t)
	}
}

func TestKeyRotation(t *testing.T) {
	control.ready(t)
	first := control.headers(http.MethodGet, tuned, "/", "a", newHandle())
	last := control.headers(http.MethodGet, tuned, "/", "a", newHandle())
	control.do(t, control.rotate)
	control.sync(t)
	for name, h := range map[string]http.Header{"old key": first, "new key": control.headers(http.MethodGet, tuned, "/", "a", newHandle())} {
		if resp, _ := fetch(t, http.MethodGet, tuned, "/", h); resp.StatusCode != 200 {
			t.Errorf("%s: %s, want 200", name, resp.Status)
		}
	}
	control.do(t, control.rotate)
	control.sync(t)
	if resp, _ := fetch(t, http.MethodGet, tuned, "/", last); resp.StatusCode != 403 {
		t.Errorf("the key before the last two: %s, want 403", resp.Status)
	}
}

// ---- grants ----

// What the access log has for one refused request.
func logged(t testing.TB, id string) string {
	t.Helper()
	var line string
	eventually(t, "the access log line of "+id, func() bool {
		b, _ := os.ReadFile(accessLog)
		for l := range strings.Lines(string(b)) {
			if rest, ok := strings.CutPrefix(l, id+" "); ok {
				line = strings.TrimSpace(rest)
				return true
			}
		}
		return false
	})
	return line
}

// The client adds its own copy of every header that only the module may set.
func forge(h http.Header) http.Header {
	h.Set("X-Test-Id", fmt.Sprintf("test-%d", serial.Add(1)))
	h["X-Envoy-Original-Dst-Host"] = []string{evil.addr, evil.addr}
	h["Ate-Target-Actor"] = []string{"victim", "victim-2"}
	return h
}

func TestRefusedGrants(t *testing.T) {
	control.ready(t)
	signed := func(change ...func(claims)) []string {
		return control.headers(http.MethodGet, tuned, "/", "a", newHandle(), change...)["X-Mesh-Envoy-Grant"]
	}
	set := func(field string, value any) []string { return signed(func(c claims) { c[field] = value }) }
	used := signed()
	if resp, _ := fetch(t, http.MethodGet, tuned, "/", http.Header{"X-Mesh-Envoy-Grant": used}); resp.StatusCode != 200 {
		t.Fatalf("the first use: %s", resp.Status)
	}
	// Good claims with the signature of other claims.
	_, mac, _ := strings.Cut(signed()[0], ".")
	control.mu.Lock()
	wrongKey := claims{"kid": control.kid}
	control.mu.Unlock()
	b, _ := json.Marshal(wrongKey)
	hits := good.hits.Load()
	for name, c := range map[string]struct {
		grant   []string
		status  int
		details string
	}{
		"no grant":          {nil, 403, "mesh_no_grant"},
		"two grants":        {append(signed(), signed()...), 403, "mesh_no_grant"},
		"garbage":           {[]string{"garbage"}, 403, "mesh_bad_grant"},
		"replay":            {used, 403, "mesh_grant_replayed"},
		"wrong key":         {[]string{seal(make([]byte, 32), wrongKey)}, 403, "mesh_bad_signature"},
		"wrong claims":      {[]string{base64.RawURLEncoding.EncodeToString(b) + "." + mac}, 403, "mesh_bad_signature"},
		"wrong key id":      {set("kid", "other"), 403, "mesh_bad_signature"},
		"wrong epoch":       {set("epoch", 1), 403, "mesh_wrong_epoch"},
		"expired":           {set("exp_ms", nowMS()-1), 403, "mesh_grant_expired"},
		"long life":         {set("exp_ms", nowMS()+60_000), 403, "mesh_grant_too_long"},
		"wrong method":      {set("method", "POST"), 403, "mesh_wrong_request"},
		"wrong host":        {set("host", "127.0.0.2"), 403, "mesh_wrong_request"},
		"wrong path":        {set("path", "/other"), 403, "mesh_wrong_request"},
		"no route":          {set("route_id", nil), 403, "mesh_bad_grant"},
		"dead credential":   {set("principal", claims{"actor_id": "i", "actor_uid": "u", "zone": "z", "expires_at_ms": nowMS() - 1}), 403, "mesh_credential_expired"},
		"no target":         {set("runtime_ref", nil), 502, "mesh_bad_upstream"},
		"bad target":        {set("runtime_ref", "a b"), 502, "mesh_bad_upstream"},
		"no address":        {set("upstream", claims{"mode": "original_dst", "addr": nil}), 502, "mesh_bad_upstream"},
		"address is a name": {set("upstream", claims{"mode": "original_dst", "addr": "localhost:80"}), 502, "mesh_bad_upstream"},
	} {
		h := forge(http.Header{})
		if c.grant != nil {
			h["X-Mesh-Envoy-Grant"] = c.grant
		}
		resp, body := fetch(t, http.MethodGet, tuned, "/", h)
		if resp.StatusCode != c.status || strings.Contains(body, "mesh_") {
			t.Errorf("%s: %s %q, want %d", name, resp.Status, body, c.status)
		}
		// No verified value replaced the forged ones here, so this shows the
		// removal alone.
		if got, want := logged(t, h.Get("X-Test-Id")), c.details+" original=- target=- grant=-"; got != want {
			t.Errorf("%s: logged %q, want %q", name, got, want)
		}
	}
	if n := good.hits.Load() - hits + evil.hits.Load(); n != 0 {
		t.Errorf("%d refused requests reached an upstream", n)
	}
}

// A grant that the control plane made before a cut must not outlive it.
func TestCutRefusesAnOlderGrant(t *testing.T) {
	control.ready(t)
	h := control.headers(http.MethodGet, tuned, "/", "victim", newHandle())
	control.cut(t, "route", message{"route_id": "victim"})
	if resp, _ := fetch(t, http.MethodGet, tuned, "/", h); resp.StatusCode != 403 {
		t.Errorf("a grant from before the cut: %s, want 403", resp.Status)
	}
	if resp, _ := fetch(t, http.MethodGet, tuned, "/", control.headers(http.MethodGet, tuned, "/", "victim", newHandle())); resp.StatusCode != 200 {
		t.Errorf("a grant from after the cut: %s, want 200", resp.Status)
	}
}

// Envoy gives a local answer the gRPC status 0 without the work of the module.
func TestRefusedGRPC(t *testing.T) {
	control.ready(t)
	headers := func(change ...func(claims)) http.Header {
		return control.headers(http.MethodPost, tuned, countPath, "a", newHandle(), change...)
	}
	for name, c := range map[string]struct {
		h    http.Header
		want codes.Code
	}{
		"no grant":    {nil, codes.PermissionDenied},
		"wrong path":  {headers(func(c claims) { c["path"] = watchPath }), codes.PermissionDenied},
		"no upstream": {headers(func(c claims) { c["runtime_ref"] = nil }), codes.Unavailable},
		"challenge": {headers(func(c claims) {
			c["challenge"] = claims{"status": 200, "headers": [][]string{{"grpc-status", "0"}}, "body": ""}
		}), codes.PermissionDenied},
	} {
		if got := refusal(t, c.h); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func TestChallenge(t *testing.T) {
	control.ready(t)
	hits := good.hits.Load()
	page := "<p>This sandbox serves untrusted content.</p>"
	headers := func() http.Header {
		return forge(control.headers(http.MethodGet, tuned, "/", "a", newHandle(), func(c claims) {
			for _, field := range []string{"route_id", "route_epoch", "tenant_id", "principal", "charge_handle", "upstream", "csp"} {
				delete(c, field)
			}
			c["challenge"] = claims{"status": 200, "body": page, "headers": [][]string{
				{"content-type", "text/html; charset=utf-8"},
				{"x-robots-tag", "noindex"},
				{"content-length", "1"},
				{"content-security-policy", "frame-ancestors 'none'"},
				{"set-cookie", "__Host-mesh-a=1; Path=/; Secure"},
				{"set-cookie", "b=2"},
			}}
		}))
	}
	h := headers()
	resp, body := fetch(t, http.MethodGet, tuned, "/", h)
	want := map[string][]string{
		"Content-Type": {"text/html; charset=utf-8"}, "X-Robots-Tag": {"noindex"}, "Content-Length": {fmt.Sprint(len(page))},
		"Content-Security-Policy": {"frame-ancestors 'none'"}, "Set-Cookie": {"__Host-mesh-a=1; Path=/; Secure", "b=2"},
	}
	for name, values := range want {
		if !slices.Equal(resp.Header[name], values) {
			t.Errorf("%s: %q, want %q", name, resp.Header[name], values)
		}
	}
	if resp.StatusCode != 200 || body != page {
		t.Errorf("got %s %q", resp.Status, body)
	}
	if got := logged(t, h.Get("X-Test-Id")); got != "mesh_challenge original=- target=- grant=-" {
		t.Errorf("logged %q", got)
	}
	if resp, body := fetch(t, http.MethodGet, tuned, "/", h); resp.StatusCode != 403 || body != "forbidden" {
		t.Errorf("a replay: %s %q, want 403", resp.Status, body)
	}
	if n := good.hits.Load() - hits + evil.hits.Load(); n != 0 {
		t.Errorf("a challenge reached an upstream %d times", n)
	}
}

// ---- headers ----

func seenBy(t testing.TB, listener string, h http.Header) http.Header {
	t.Helper()
	resp, body := fetch(t, http.MethodGet, listener, "/", h)
	var seen http.Header
	if err := json.Unmarshal([]byte(body), &seen); err != nil || resp.StatusCode != 200 {
		t.Fatalf("%s %q %v", resp.Status, body, err)
	}
	return seen
}

func TestRequestHeaders(t *testing.T) {
	control.ready(t)
	// Without the module the same header reaches the other upstream.
	if resp, _ := fetch(t, http.MethodGet, direct, "/", forge(http.Header{})); resp.StatusCode != 200 || evil.hits.Swap(0) != 1 {
		t.Fatalf("the control request proves nothing: %s", resp.Status)
	}
	private := []string{
		"X-Mesh-Authorization", "X-Mesh-Forged", "X-Runtime-Owner", "X-Actor-Uid", "X-Forwarded-For", "X-Forwarded-Proto",
		"Forwarded", "Via", "X-Real-Ip", "X-Envoy-External-Address", "Tracestate", "Baggage",
	}
	forged := func(listener, handle string) http.Header {
		h := forge(control.headers(http.MethodGet, listener, "/", "a", handle))
		h["X-Mesh-Route-Id"] = []string{"victim", "victim"}
		h["X-Mesh-Charge-Handle"] = []string{"stolen"}
		h["X-Mesh-Target-Actor-Uid"] = []string{"victim"}
		h["X-Mesh-Target-Activation-Id"] = []string{"victim"}
		h["X-Mesh-User"] = []string{"from ext_authz"}
		h["Traceparent"] = []string{"from ext_authz"}
		h["Authorization"] = []string{"Basic app"}
		for _, name := range private {
			h[name] = []string{"secret", "secret"}
		}
		return h
	}
	check := func(seen http.Header, want map[string][]string) {
		t.Helper()
		for name, values := range want {
			if !slices.Equal(seen[name], values) {
				t.Errorf("%s: %q, want %q", name, seen[name], values)
			}
		}
	}
	handle := newHandle()
	seen := seenBy(t, tuned, forged(tuned, handle))
	for _, name := range private {
		if len(seen[name]) != 0 {
			t.Errorf("the upstream sees %s: %q", name, seen[name])
		}
	}
	check(seen, map[string][]string{
		"Traceparent": {"from ext_authz"}, "Authorization": {"Basic app"},
		"X-Envoy-Original-Dst-Host": {good.addr}, "Ate-Target-Actor": {"space/a"}, "X-Mesh-Envoy-Grant": nil,
		"X-Mesh-Route-Id": {"a"}, "X-Mesh-Charge-Handle": {handle}, "X-Mesh-Target-Actor-Uid": {"owner-a"},
		"X-Mesh-Target-Activation-Id": {"activation-a"}, "X-Mesh-User": {"from ext_authz"}, "X-Seen-Host": {"a.app.example"},
	})
	// The module sets no destination here. Without the removal, the upstream
	// would see the forged one.
	check(seenBy(t, fixed, forged(fixed, handle)), map[string][]string{
		"X-Envoy-Original-Dst-Host": nil, "X-Mesh-Envoy-Grant": nil, "X-Mesh-Route-Id": {"a"}, "X-Mesh-Charge-Handle": {handle},
		"X-Seen-Host": {listeners[fixed]},
	})
	if n := evil.hits.Load(); n != 0 {
		t.Errorf("a forged header reached the other upstream %d times", n)
	}
}

func TestResponseHeaders(t *testing.T) {
	control.ready(t)
	check := func(what string, h http.Header, csp []string) {
		t.Helper()
		for name, want := range map[string][]string{
			"Set-Cookie":   {"app=1; Path=/; HttpOnly", "second=2; SameSite=Lax"},
			"X-Robots-Tag": {"noindex"}, "Content-Security-Policy": csp,
		} {
			if !slices.Equal(h[name], want) {
				t.Errorf("%s: %s: %q, want %q", what, name, h[name], want)
			}
		}
	}
	csp := "frame-ancestors https://chat.example"
	embed := func(c claims) { c["csp"] = csp }
	resp, _ := fetch(t, http.MethodGet, tuned, "/cookies", control.headers(http.MethodGet, tuned, "/cookies", "a", newHandle(), embed))
	check("GET", resp.Header, []string{csp})

	c, resp, err := dialWS(t, tuned, "/ws?hostile", control.headers(http.MethodGet, tuned, "/ws", "a", newHandle(), embed))
	if err != nil {
		t.Fatal(err)
	}
	c.CloseNow()
	check("101", resp.Header, []string{"frame-ancestors *", "default-src *"})
}

func TestControlPathsNeedNoGrant(t *testing.T) {
	if resp, _ := fetch(t, http.MethodGet, tuned, "/.mesh/login", http.Header{}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("got %s, want the direct response", resp.Status)
	}
}

func TestGRPCTrailers(t *testing.T) {
	control.ready(t)
	handle := newHandle()
	s, err := call(t, tuned, countPath, "alive", control.headers(http.MethodPost, tuned, countPath, "grpc", handle))
	if err != nil {
		t.Fatal(err)
	}
	messages := 0
	for {
		if err = s.RecvMsg(new(wrapperspb.StringValue)); err != nil {
			break
		}
		messages++
	}
	if !errors.Is(err, io.EOF) || messages != 5 || !slices.Equal(s.Trailer().Get("x-count"), []string{"5"}) {
		t.Fatalf("got %d messages, trailer %v, error %v", messages, s.Trailer(), err)
	}
	eventually(t, "the handle of a finished RPC goes away", func() bool { return !control.lookup(t, handle).Open })

	// grpc-go hides grpc-status, so read it as an HTTP/2 trailer.
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	client := &http.Client{Transport: &http.Transport{Protocols: protocols}}
	defer client.CloseIdleConnections()
	r, err := http.NewRequestWithContext(testContext(t), http.MethodPost, "http://"+listeners[tuned]+countPath,
		strings.NewReader("\x00\x00\x00\x00\x00")) // one empty message
	if err != nil {
		t.Fatal(err)
	}
	r.Header = control.headers(http.MethodPost, tuned, countPath, "grpc", newHandle())
	r.Header.Set("Content-Type", "application/grpc")
	r.Header.Set("TE", "trailers")
	resp, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatal(err)
	}
	if resp.ProtoMajor != 2 || resp.Trailer.Get("Grpc-Status") != "0" || resp.Trailer.Get("X-Count") != "5" {
		t.Fatalf("%s trailers %v", resp.Proto, resp.Trailer)
	}
}

// ---- how Envoy closes ----

// A raw client that never reads or writes after the upgrade. It sees the close
// itself, not an effect of its next write.
func TestIdleWebSocketCloseByListener(t *testing.T) {
	control.ready(t)
	eventually(t, "no other WebSocket", func() bool { return good.ws.Load() == 0 })
	for _, listener := range []string{tuned, noWait, defaultWait} {
		c, err := net.Dial("tcp", listeners[listener])
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		handle := newHandle()
		h := control.headers(http.MethodGet, listener, "/ws", "ws", handle)
		fmt.Fprintf(c, "GET /ws HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n"+
			"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n"+
			"x-mesh-envoy-grant: %s\r\n\r\n", listeners[listener], h.Get("X-Mesh-Envoy-Grant"))
		b := bufio.NewReader(c)
		resp, err := http.ReadResponse(b, nil)
		if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("no upgrade: %v %v", resp, err)
		}
		control.wantHandle(t, handle, true)
		eventually(t, "the upstream WebSocket starts", func() bool { return good.ws.Load() == 1 })
		began := time.Now()
		control.command(t, message{"type": "cut", "scope": "route", "route_id": "ws"})
		eventually(t, "the upstream WebSocket ends", func() bool { return good.ws.Load() == 0 })
		released := time.Since(began)
		control.wantHandle(t, handle, false)
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, err = b.ReadByte()
		took := time.Since(began)
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			t.Fatalf("%s: the socket stays open", listener)
		}
		t.Logf("CLOSE idle WebSocket on %-12s client=%.3f ms, upstream=%.3f ms; client saw: %v",
			listener, millis(took), millis(released), err)
		if listener != defaultWait && took >= cutLimit {
			t.Errorf("%s: the close took %s", listener, took)
		}
		// This pins the reason for the setting. If it fails, Envoy closes
		// sooner now and the listener can drop delayed_close_timeout.
		if listener == defaultWait && took < cutLimit {
			t.Errorf("the default delayed_close_timeout now closes in %s", took)
		}
	}
}

// The client stops reading, so Envoy holds data that it cannot flush.
func TestStalledClientCut(t *testing.T) {
	control.ready(t)
	for listener, conn := range grpcConns {
		conn.Close()
		delete(grpcConns, listener)
	}
	active := func(listener string) string {
		resp, err := http.Get("http://" + adminAddr + "/stats?filter=^http." + listener + ".downstream_cx_active$")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		_, value, _ := strings.Cut(strings.TrimSpace(string(b)), ": ")
		return value
	}
	for _, listener := range []string{tuned, noWait} {
		http.DefaultClient.CloseIdleConnections()
		eventually(t, "no other connection", func() bool { return active(listener) == "0" })
		c, err := net.Dial("tcp", listeners[listener])
		if err != nil {
			t.Fatal(err)
		}
		handle := newHandle()
		h := control.headers(http.MethodGet, listener, "/flood", "stall", handle)
		fmt.Fprintf(c, "GET /flood HTTP/1.1\r\nHost: %s\r\nx-mesh-envoy-grant: %s\r\n\r\n", listeners[listener], h.Get("X-Mesh-Envoy-Grant"))
		if resp, err := http.ReadResponse(bufio.NewReader(c), nil); err != nil || resp.StatusCode != 200 {
			t.Fatal(resp, err)
		}
		time.Sleep(500 * time.Millisecond) // fill each buffer on the path
		control.wantHandle(t, handle, true)
		began := time.Now()
		control.command(t, message{"type": "cut", "scope": "route", "route_id": "stall"})
		eventually(t, "the upstream flood ends", func() bool { return good.flood.Load() == 0 })
		released := time.Since(began)
		closed := false
		for !closed && time.Since(began) < 3*time.Second {
			closed = active(listener) == "0"
			time.Sleep(time.Millisecond)
		}
		t.Logf("CLOSE stalled client on %-9s upstream=%.3f ms, downstream closed=%v after %.3f ms",
			listener, millis(released), closed, millis(time.Since(began)))
		if released >= cutLimit {
			t.Errorf("%s: the upstream ran for %s", listener, released)
		}
		if want := listener == tuned; closed != want {
			t.Errorf("%s: downstream closed=%v, want %v", listener, closed, want)
		}
		c.Close()
	}
}

// ---- load and shutdown ----

// Requests, client aborts, cuts, expiries and lost connections at the same time.
func TestChurnLeavesNoStream(t *testing.T) {
	control.ready(t)
	ctx, stop := context.WithTimeout(testContext(t), 3*time.Second)
	defer stop()
	var wg sync.WaitGroup
	var handles [8][]string
	var admitted, ended [8]int
	for i := range handles {
		wg.Go(func() {
			client := &http.Client{Transport: &http.Transport{}}
			defer client.CloseIdleConnections()
			for ctx.Err() == nil {
				target := "/"
				if len(handles[i])%2 == 0 {
					target = "/events?ms=1"
				}
				handle := newHandle()
				handles[i] = append(handles[i], handle)
				resp, err := get(ctx, client, noWait, target, control.headers(http.MethodGet, noWait, target, "churn", handle))
				if err != nil {
					ended[i]++
					continue
				}
				if resp.StatusCode == 200 {
					admitted[i]++
				}
				_, _ = io.CopyN(io.Discard, resp.Body, 200)
				resp.Body.Close()
			}
		})
	}
	cuts := 0
	for ctx.Err() == nil {
		cuts++
		time.Sleep(3 * time.Millisecond)
		control.command(t, message{"type": "cut", "scope": "route", "route_id": "churn"})
		switch {
		case cuts%200 == 0:
			control.disconnect(t)
			control.ready(t)
		case cuts%50 == 0:
			control.expire(t)
			control.ready(t)
		}
	}
	wg.Wait()
	control.ready(t)
	total, ok, short := 0, 0, 0
	for i, mine := range handles {
		total, ok, short = total+len(mine), ok+admitted[i], short+ended[i]
		for _, handle := range mine {
			// Envoy can still be about to notice the last aborts.
			eventually(t, "the registry forgets "+handle, func() bool { return !control.lookup(t, handle).Open })
		}
	}
	t.Logf("CHURN %d requests, %d admitted, %d ended early, %d cuts", total, ok, short, cuts)
	if ok < 100 {
		t.Errorf("only %d requests got through", ok)
	}
	if err := moduleEnvoy.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("Envoy is gone: %v", err)
	}
}

// Envoy stops while streams are open and cuts arrive. A cut that met a
// destroyed worker would crash it.
func TestShutdownDuringCuts(t *testing.T) {
	const doomed = "doomed"
	for range 5 {
		p, ports := startPlane(), freePorts(2)
		defer p.stop()
		listeners[doomed] = ports[1]
		envoy, _ := startEnvoy(doomed, ports[0], p.path, []listener{{Name: doomed, Module: true, DelayedClose: "0.1s"}})
		p.ready(t)
		var opened []open
		for range 5 {
			opened = append(opened, openSSE(t, p, doomed, "a", 1), openWS(t, p, doomed, "b", 1))
		}
		stop := make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() {
			for n := 0; ; n++ {
				select {
				case <-stop:
					return
				default:
				}
				p.mu.Lock()
				p.send(message{"type": "cut", "scope": "stream", "stream_id": n / 100}, message{"type": "lookup_handle", "req_id": 0, "handle": "x"})
				p.mu.Unlock()
				time.Sleep(20 * time.Microsecond)
			}
		})
		time.Sleep(20 * time.Millisecond)
		began := time.Now()
		_ = envoy.Process.Signal(syscall.SIGTERM)
		exited := make(chan error, 1)
		go func() { exited <- envoy.Wait() }()
		select {
		case err := <-exited:
			if err != nil {
				t.Errorf("Envoy did not stop cleanly: %v", err)
			}
			t.Logf("SHUTDOWN with streams and cuts took %.3f ms", millis(time.Since(began)))
		case <-time.After(5 * time.Second):
			_ = envoy.Process.Kill()
			t.Fatal("Envoy still runs 5 s after SIGTERM")
		}
		close(stop)
		wg.Wait()
		for _, o := range opened {
			o.wait(t)
		}
	}
}

func TestConfigValidation(t *testing.T) {
	run := func(socket string) error {
		cmd, _ := envoyCommand("validate", "127.0.0.1:0", socket, []listener{{Name: tuned, Module: true}}, "--mode", "validate")
		return cmd.Run()
	}
	// No control plane listens there: a check of the configuration needs none.
	if err := run("/nonexistent/control.sock"); err != nil {
		t.Errorf("a good configuration: %v", err)
	}
	var exit *exec.ExitError
	for name, socket := range map[string]string{"no bootstrap extension": "", "relative socket path": "control.sock"} {
		if err := run(socket); !errors.As(err, &exit) {
			t.Errorf("%s: got %v, want a refusal", name, err)
		}
	}
}
