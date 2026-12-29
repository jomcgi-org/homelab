package envoymodule

import (
	"bufio"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The control plane of the tests: the server side of the version 1 protocol,
// and the signer of the grants.
type plane struct {
	path   string
	hellos atomic.Int64

	mu      sync.Mutex
	conn    net.Conn
	hold    bool // do not start a lease after a hello
	leased  bool
	renews  bool
	epoch   uint64
	keys    int
	kid     string
	key     []byte
	request uint64
	replies map[uint64]chan handleResult
}

type message map[string]any

type handleResult struct {
	Type          string  `json:"type"`
	V             int     `json:"v"`
	ReqID         uint64  `json:"req_id"`
	Open          bool    `json:"open"`
	TenantID      string  `json:"tenant_id"`
	RouteID       string  `json:"route_id"`
	RouteEpoch    uint64  `json:"route_epoch"`
	OwnerActorUID string  `json:"owner_actor_uid"`
	ActivationID  string  `json:"activation_id"`
	RuntimeRef    *string `json:"runtime_ref"`
	ActorID       string  `json:"actor_id"`
	ActorUID      string  `json:"actor_uid"`
	Zone          string  `json:"zone"`
	ExpiresAtMS   uint64  `json:"expires_at_ms"`
	StreamID      uint64  `json:"stream_id"`
}

const leaseTTL = 20 * time.Second

func startPlane() *plane {
	// A socket path has at most 107 bytes, so TEST_TMPDIR can be too long.
	dir, err := os.MkdirTemp("/tmp", "mesh")
	fatal(err)
	p := &plane{path: filepath.Join(dir, "control.sock"), replies: map[uint64]chan handleResult{}}
	l, err := net.Listen("unix", p.path)
	fatal(err)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go p.serve(c)
		}
	}()
	go func() {
		for range time.Tick(leaseTTL / 4) {
			p.mu.Lock()
			if p.leased && p.renews {
				p.send(message{"type": "lease", "epoch": p.epoch, "ttl_ms": leaseTTL.Milliseconds()})
			}
			p.mu.Unlock()
		}
	}()
	return p
}

func (p *plane) serve(c net.Conn) {
	defer c.Close()
	lines := bufio.NewScanner(c)
	if !lines.Scan() || lines.Text() != `{"type":"hello","v":1}` {
		fatal(fmt.Errorf("bad hello %q", lines.Text()))
	}
	p.mu.Lock()
	p.conn = c
	if !p.hold {
		p.lease(leaseTTL)
	}
	p.mu.Unlock()
	p.hellos.Add(1)
	for lines.Scan() {
		var r handleResult
		err := json.Unmarshal(lines.Bytes(), &r)
		// control_test.rs checks the numbers.
		if err == nil && r.Type == "stats" {
			continue
		}
		if err != nil || r.Type != "handle_result" {
			fatal(fmt.Errorf("bad reply %q", lines.Text()))
		}
		p.mu.Lock()
		reply := p.replies[r.ReqID]
		delete(p.replies, r.ReqID)
		p.mu.Unlock()
		if reply != nil {
			reply <- r
		}
	}
	p.mu.Lock()
	if p.conn == c {
		p.conn, p.leased = nil, false
	}
	p.mu.Unlock()
}

// The caller holds mu. A lost connection shows itself in serve.
func (p *plane) send(messages ...any) {
	for _, m := range messages {
		line, isText := m.(string)
		if !isText {
			b, err := json.Marshal(m)
			fatal(err)
			line = string(b)
		}
		if p.conn != nil {
			_, _ = p.conn.Write([]byte(line + "\n"))
		}
	}
}

// Sends a new key. The caller holds mu.
func (p *plane) rotate() {
	p.keys++
	p.kid, p.key = fmt.Sprintf("key-%d", p.keys), make([]byte, 32)
	_, _ = rand.Read(p.key)
	p.send(message{"type": "grant_key", "v": 1, "kid": p.kid, "key_b64": base64.StdEncoding.EncodeToString(p.key)})
}

// Starts a lease with a new epoch and a new key. The caller holds mu.
func (p *plane) lease(ttl time.Duration) {
	p.epoch++
	p.rotate()
	p.send(message{"type": "lease", "epoch": p.epoch, "ttl_ms": ttl.Milliseconds()})
	p.leased, p.renews = true, ttl == leaseTTL
}

func (p *plane) do(t testing.TB, f func()) {
	t.Helper()
	eventually(t, "the control connection", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.conn == nil {
			return false
		}
		f()
		return true
	})
}

func (p *plane) command(t testing.TB, messages ...any) {
	t.Helper()
	p.do(t, func() { p.send(messages...) })
}

// Returns with a live lease.
func (p *plane) ready(t testing.TB) {
	t.Helper()
	p.do(t, func() {
		p.hold = false
		if !p.leased || !p.renews {
			p.lease(leaseTTL)
		}
	})
	p.sync(t)
}

func (p *plane) expire(t testing.TB) {
	t.Helper()
	p.do(t, func() {
		p.leased = false
		p.send(message{"type": "expire"})
	})
}

func (p *plane) disconnect(t testing.TB) {
	t.Helper()
	p.do(t, func() {
		p.conn.Close()
		p.conn, p.leased = nil, false
	})
}

func (p *plane) holdLeases(hold bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.hold = hold
}

func (p *plane) lookup(t testing.TB, handle string) handleResult {
	t.Helper()
	reply := make(chan handleResult, 1)
	p.do(t, func() {
		p.request++
		p.replies[p.request] = reply
		p.send(message{"type": "lookup_handle", "req_id": p.request, "handle": handle})
	})
	select {
	case r := <-reply:
		return r
	case <-time.After(5 * time.Second):
		t.Fatalf("no answer for the handle %s", handle)
		return handleResult{}
	}
}

// Returns after the module applied each earlier command.
func (p *plane) sync(t testing.TB) { t.Helper(); p.lookup(t, "none") }

// Cuts, and returns when a new grant is newer than the cut.
func (p *plane) cut(t testing.TB, scope string, fields message) {
	t.Helper()
	m := message{"type": "cut", "scope": scope, "reason": "test"}
	for k, v := range fields {
		m[k] = v
	}
	p.command(t, m)
	p.sync(t)
	time.Sleep(2 * time.Millisecond)
}

func (p *plane) wantHandle(t testing.TB, handle string, open bool) {
	t.Helper()
	if r := p.lookup(t, handle); r.Open != open {
		t.Fatalf("handle %s: got open %v, want %v", handle, r.Open, open)
	}
}

// ---- grants ----

type claims map[string]any

var serial atomic.Int64

func newHandle() string { return fmt.Sprintf("handle-%d", serial.Add(1)) }

func nowMS() int64 { return time.Now().UnixMilli() }

// Each route has its own tenant, owner and user, so one test never cuts the
// streams of another.
func routeClaims(method, listener, target, route, handle string) claims {
	path, _, _ := strings.Cut(target, "?")
	host, _, err := net.SplitHostPort(listeners[listener])
	fatal(err)
	upstream := claims{"mode": "original_dst", "addr": good.addr, "host": route + ".app.example"}
	if listener == fixed {
		upstream = claims{"mode": "cluster", "addr": nil, "host": nil}
	}
	return claims{
		"jti": fmt.Sprintf("jti-%d", serial.Add(1)), "exp_ms": nowMS() + 5000,
		"method": method, "host": host, "path": path,
		"route_id": route, "route_epoch": 3, "tenant_id": "tenant-" + route,
		"owner_actor_uid": "owner-" + route, "activation_id": "activation-" + route, "runtime_ref": "space/" + route,
		"principal":     claims{"actor_id": "id-" + route, "actor_uid": "user-" + route, "zone": "human", "expires_at_ms": nowMS() + 3600_000},
		"charge_handle": handle, "upstream": upstream, "csp": "frame-ancestors 'none'", "challenge": nil,
	}
}

func seal(key []byte, c claims) string {
	b, err := json.Marshal(c)
	fatal(err)
	signed := base64.RawURLEncoding.EncodeToString(b)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(signed))
	return signed + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// Signs with the current key and epoch, unless the claims name others.
func (p *plane) sign(c claims) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := c["epoch"]; !ok {
		c["epoch"] = p.epoch
	}
	if _, ok := c["kid"]; !ok {
		c["kid"] = p.kid
	}
	return seal(p.key, c)
}

// The headers of a request that ext_authz allowed.
func (p *plane) headers(method, listener, target, route, handle string, change ...func(claims)) http.Header {
	c := routeClaims(method, listener, target, route, handle)
	for _, f := range change {
		f(c)
	}
	return http.Header{"X-Mesh-Envoy-Grant": {p.sign(c)}}
}

func (p *plane) stop() { _ = os.RemoveAll(filepath.Dir(p.path)) }
