package main

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	personalmcp "github.com/jomcgi/homelab/projects/personal-mcp"
)

// homelabAtespace is the one caller that deploy/application.yaml admits.
const homelabAtespace = "discord-1501965852042330302"

func setValidConfig(t *testing.T) {
	t.Helper()
	t.Setenv("ADDR", "")
	t.Setenv("ADMIN_ADDR", "")
	t.Setenv("ACTOR_JWT_CA_FILE", "")
	t.Setenv("HOME_ASSISTANT_URL", "http://127.0.0.1:8123")
	t.Setenv("HOME_ASSISTANT_TOKEN", "test-token")
	t.Setenv("ACTOR_JWT_ISSUER", "https://idp.example")
	t.Setenv("ACTOR_JWT_AUDIENCE", "personal-mcp")
	t.Setenv("ACTOR_JWT_ATESPACES", homelabAtespace)
	t.Setenv("GRIMOIRE_DATABASE_URL", "")
}

func TestLoadConfigValidation(t *testing.T) {
	t.Run("valid defaults", func(t *testing.T) {
		setValidConfig(t)
		cfg, err := loadConfig()
		if err != nil {
			t.Fatalf("loadConfig() err = %v", err)
		}
		if cfg.Addr != ":8080" || cfg.AdminAddr != ":9090" {
			t.Errorf("addrs = %q / %q, want :8080 / :9090", cfg.Addr, cfg.AdminAddr)
		}
	})

	for _, missing := range []string{"HOME_ASSISTANT_URL", "HOME_ASSISTANT_TOKEN", "ACTOR_JWT_ATESPACES", "ACTOR_JWT_ISSUER", "ACTOR_JWT_AUDIENCE"} {
		t.Run("missing "+missing, func(t *testing.T) {
			setValidConfig(t)
			t.Setenv(missing, "")
			if _, err := loadConfig(); err == nil {
				t.Fatalf("expected error when %s is empty", missing)
			}
		})
	}

	t.Run("invalid HOME_ASSISTANT_URL scheme", func(t *testing.T) {
		setValidConfig(t)
		t.Setenv("HOME_ASSISTANT_URL", "ftp://example.com")
		if _, err := loadConfig(); err == nil {
			t.Fatalf("expected error for non-http scheme")
		}
	})
}

func TestAdminEndpointsAndSeparation(t *testing.T) {
	var ready atomic.Bool
	admin := newAdminMux(&ready)

	rec := httptest.NewRecorder()
	admin.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("/healthz = %d, want 204", rec.Code)
	}

	rec = httptest.NewRecorder()
	admin.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("/readyz when not ready = %d, want 503", rec.Code)
	}

	ready.Store(true)
	rec = httptest.NewRecorder()
	admin.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("/readyz when ready = %d, want 204", rec.Code)
	}

	// MCP mux must not serve /healthz or /readyz.
	mcpMux, err := newMCPMux(config{}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/healthz", "/readyz"} {
		rec = httptest.NewRecorder()
		mcpMux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("mcp mux %s = %d, want 404", path, rec.Code)
		}
	}
}

// issuer is an actor JWT issuer. It answers 503 while down is set.
type issuer struct {
	url  string
	key  *rsa.PrivateKey
	down atomic.Bool
	// asked and sent count the requests for keys and the answers with keys.
	asked, sent atomic.Int32
}

var b64 = base64.RawURLEncoding.EncodeToString

// newIssuer starts an issuer and points the configuration at it.
func newIssuer(t *testing.T) *issuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 3072)
	if err != nil {
		t.Fatal(err)
	}
	i := &issuer{key: key}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		i.asked.Add(1)
		if i.down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": i.url, "jwks_uri": i.url + "/keys"})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		i.sent.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{
				"kid": "k1", "alg": "RS256", "kty": "RSA",
				"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes()),
			}},
		})
	})
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	i.url = srv.URL

	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ACTOR_JWT_ISSUER", i.url)
	t.Setenv("ACTOR_JWT_CA_FILE", caFile)
	return i
}

func (i *issuer) token(t *testing.T, atespace, aud string) string {
	t.Helper()
	claims, err := json.Marshal(map[string]any{
		"iss": i.url,
		"aud": aud,
		"exp": time.Now().Add(time.Hour).Unix(),
		"sub": "actor/" + atespace + "/session-1",
		"actor.ate.dev": map[string]string{
			"atespace":  atespace,
			"actorName": "session-1",
			"actorUID":  "uid-1",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	signed := b64([]byte(`{"alg":"RS256","kid":"k1"}`)) + "." + b64(claims)
	digest := sha256.Sum256([]byte(signed))
	sig, err := rsa.SignPKCS1v15(rand.Reader, i.key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return signed + "." + b64(sig)
}

// invariant: HOME-1936-1
func TestActorJWTIntegration(t *testing.T) {
	setValidConfig(t)
	t.Setenv("GRIMOIRE_DATABASE_URL", "postgres://campaign_reader@db.example/grimoire")
	idp := newIssuer(t)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	const audience = "personal-mcp"
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	verifier, err := newVerifier(cfg, log)
	if err != nil {
		t.Fatal(err)
	}
	mcpMux, err := newMCPMux(cfg, verifier, log)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name     string
		atespace string
		aud      string
		wantCode int
	}{
		{"homelab server", homelabAtespace, audience, http.StatusOK},
		{"wrong audience", homelabAtespace, "factory-observe", http.StatusUnauthorized},
		// Every other Bosun pool, with a valid token for this audience.
		{"shared agent pool", "factory-discord-agent", audience, http.StatusUnauthorized},
		{"operator pool", "factory-discord-operator", audience, http.StatusUnauthorized},
		{"explorer pool", "discord-explorer", audience, http.StatusUnauthorized},
		{"unsafe pool", "discord-unsafe", audience, http.StatusUnauthorized},
		// The atespace that each other Discord server would get.
		{"server 185442367703220224", "discord-185442367703220224", audience, http.StatusUnauthorized},
		{"server 1290668195249917964", "discord-1290668195249917964", audience, http.StatusUnauthorized},
		{"server 1512814732392927463", "discord-1512814732392927463", audience, http.StatusUnauthorized},
		{"server 1579434484175208529", "discord-1579434484175208529", audience, http.StatusUnauthorized},
		{"longer server ID", homelabAtespace + "0", audience, http.StatusUnauthorized},
		{"factory coder", "factory-r-homelab", audience, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			req.Header.Set("Authorization", "Bearer "+idp.token(t, tc.atespace, tc.aud))
			rec := httptest.NewRecorder()
			mcpMux.ServeHTTP(rec, req)
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d; body = %s", rec.Code, tc.wantCode, rec.Body.String())
			}
			for _, tool := range []string{"heating_status", "campaign_sessions"} {
				if listed := strings.Contains(rec.Body.String(), `"name":"`+tool+`"`); listed != (tc.wantCode == http.StatusOK) {
					t.Errorf("tools/list names %s: %v; body = %s", tool, listed, rec.Body.String())
				}
			}
		})
	}
}

// server is run on two free ports.
type server struct {
	mcp, admin string
	// done gets the result of run.
	done chan error

	listening chan struct{}
	mu        sync.Mutex
	log       strings.Builder
}

// Write keeps the log and reads the ports from the line that names them.
func (s *server) Write(line []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var entry struct {
		Msg, Addr string
		AdminAddr string `json:"admin_addr"`
	}
	if err := json.Unmarshal(line, &entry); err == nil && entry.Msg == "listening" {
		s.mcp, s.admin = "http://"+entry.Addr+"/mcp", "http://"+entry.AdminAddr+"/readyz"
		close(s.listening)
	}
	return s.log.Write(line)
}

func (s *server) logged(text string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Contains(s.log.String(), text)
}

func startServer(t *testing.T) *server {
	t.Helper()
	t.Setenv("ADDR", "127.0.0.1:0")
	t.Setenv("ADMIN_ADDR", "127.0.0.1:0")
	// Without this, a SIGTERM that run does not catch ends the test process.
	caught := make(chan os.Signal, 1)
	signal.Notify(caught, syscall.SIGTERM)
	t.Cleanup(func() { signal.Stop(caught) })
	s := &server{done: make(chan error, 1), listening: make(chan struct{})}
	go func() { s.done <- run(slog.New(slog.NewJSONHandler(s, nil))) }()
	select {
	case <-s.listening:
	case err := <-s.done:
		t.Fatalf("run() = %v", err)
	}
	return s
}

// terminate does what the kubelet does to stop a pod.
func terminate(t *testing.T) {
	t.Helper()
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
}

func (s *server) waitForExit(t *testing.T) {
	t.Helper()
	select {
	case err := <-s.done:
		if err != nil {
			t.Errorf("run() = %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("run() did not return 30 s after SIGTERM")
	}
}

// lower sets a wait of the server for one test.
func lower(t *testing.T, wait *time.Duration, to time.Duration) {
	t.Helper()
	was := *wait
	*wait = to
	t.Cleanup(func() { *wait = was })
}

// ready returns the status of /readyz, or 0 without an answer.
func (s *server) ready() int {
	resp, err := http.Get(s.admin)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

// call returns the status and the body of one MCP request, or 0 without an answer.
func (s *server) call(token, body string) (int, string) {
	req, err := http.NewRequest(http.MethodPost, s.mcp, strings.NewReader(body))
	if err != nil {
		return 0, err.Error()
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, err.Error()
	}
	return resp.StatusCode, string(answer)
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no %s after 30 s", what)
		}
	}
}

// invariant: HOME-1936-1
func TestServerIsReadyWithSigningKeys(t *testing.T) {
	if keyRetry != 5*time.Second {
		t.Errorf("keyRetry = %s, want 5 s", keyRetry)
	}
	lower(t, &keyRetry, 50*time.Millisecond)
	setValidConfig(t)
	idp := newIssuer(t)
	idp.down.Store(true)
	start := time.Now()
	s := startServer(t)
	waitFor(t, "second request to the issuer", func() bool { return idp.asked.Load() > 1 })

	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	bosun := idp.token(t, homelabAtespace, "personal-mcp")
	status := func(token string) int {
		code, _ := s.call(token, list)
		return code
	}
	if ready, code := s.ready(), status(bosun); ready != http.StatusServiceUnavailable || code != http.StatusServiceUnavailable {
		t.Errorf("without keys /readyz = %d and /mcp = %d, want 503 and 503", ready, code)
	}
	if asked, most := idp.asked.Load(), int32(time.Since(start)/keyRetry)+1; asked > most {
		t.Errorf("%d requests to the issuer, want at most %d", asked, most)
	}
	if !s.logged("no actor JWT keys yet") {
		t.Error("the log does not name the missing keys")
	}

	idp.down.Store(false)
	waitFor(t, "readiness", func() bool { return s.ready() == http.StatusNoContent })
	if code := status(bosun); code != http.StatusOK {
		t.Errorf("with keys /mcp = %d, want 200", code)
	}
	if code := status(idp.token(t, "discord-unsafe", "personal-mcp")); code != http.StatusUnauthorized {
		t.Errorf("caller from another atespace = %d, want 401", code)
	}
	if code := status(strings.Repeat("x", 32<<10)); code != http.StatusRequestHeaderFieldsTooLarge {
		t.Errorf("a token of 32 KiB = %d, want 431", code)
	}
	waitFor(t, "refresh of the keys", func() bool { return idp.sent.Load() > 1 })
	terminate(t)
	s.waitForExit(t)
}

func TestConnectionsHaveALimit(t *testing.T) {
	setValidConfig(t)
	idp := newIssuer(t)
	s := startServer(t)
	waitFor(t, "readiness", func() bool { return s.ready() == http.StatusNoContent })
	token := idp.token(t, homelabAtespace, "personal-mcp")
	ping := func() int {
		code, _ := s.call(token, `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
		return code
	}
	var idle []net.Conn
	dial := func() {
		conn, err := net.Dial("tcp", strings.Split(s.mcp, "/")[2])
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		idle = append(idle, conn)
	}
	for range 99 {
		dial()
	}
	if code := ping(); code != http.StatusOK {
		t.Fatalf("connection 100 = %d, want 200", code)
	}

	// An idle connection takes the place of connection 100.
	http.DefaultClient.CloseIdleConnections()
	dial()
	answered := make(chan int, 1)
	go func() { answered <- ping() }()
	select {
	case code := <-answered:
		t.Fatalf("connection 101 = %d, want no answer yet", code)
	case <-time.After(100 * time.Millisecond):
	}
	for _, conn := range idle {
		conn.Close()
	}
	if code := <-answered; code != http.StatusOK {
		t.Errorf("connection 101 = %d, want 200 after the others closed", code)
	}
	terminate(t)
	s.waitForExit(t)
}

func TestShutdownDrainsRunningCalls(t *testing.T) {
	// The budget covers one read, and a pod has 30 seconds to stop.
	if drainBudget <= personalmcp.ReadTimeout || drainBudget >= 30*time.Second {
		t.Errorf("drainBudget = %s", drainBudget)
	}
	for _, tc := range []struct {
		name     string
		budget   time.Duration
		finishes bool
	}{
		{"read that ends in time", time.Minute, true},
		{"read that outlives the budget", 50 * time.Millisecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lower(t, &drainBudget, tc.budget)
			reading, release := make(chan struct{}, 1), make(chan struct{})
			finish := sync.OnceFunc(func() { close(release) })
			ha := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				reading <- struct{}{}
				<-release
				_, _ = io.WriteString(w, "[]")
			}))
			defer ha.Close()
			defer finish()
			setValidConfig(t)
			t.Setenv("HOME_ASSISTANT_URL", ha.URL)
			idp := newIssuer(t)
			s := startServer(t)
			token := idp.token(t, homelabAtespace, "personal-mcp")
			waitFor(t, "readiness", func() bool { return s.ready() == http.StatusNoContent })

			answered := make(chan string, 1)
			go func() {
				_, answer := s.call(token, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"home_state"}}`)
				answered <- answer
			}()
			select {
			case <-reading:
			case answer := <-answered:
				t.Fatalf("the call did not read Home Assistant: %s", answer)
			}
			terminate(t)
			if tc.finishes {
				waitFor(t, "503 from /readyz", func() bool { return s.ready() == http.StatusServiceUnavailable })
				finish()
				if answer := <-answered; !strings.Contains(answer, `"isError":false`) {
					t.Errorf("running call = %s", answer)
				}
			}
			s.waitForExit(t)
			if cut := s.logged("stopped with calls still running"); cut == tc.finishes {
				t.Errorf("log names cut calls: %v", cut)
			}
		})
	}
}

func TestLoadConfigBoundaries(t *testing.T) {
	setValidConfig(t)
	for _, tc := range []struct{ name, key, value, want string }{
		{"malformed escape", "HOME_ASSISTANT_URL", "https://example.invalid/%zz", "HOME_ASSISTANT_URL must be an http or https URL"},
		{"missing host", "HOME_ASSISTANT_URL", "http:///api", "HOME_ASSISTANT_URL must be an http or https URL"},
		{"blank token", "HOME_ASSISTANT_TOKEN", " \t ", "HOME_ASSISTANT_TOKEN is required"},
		{"empty allowlist entries", "ACTOR_JWT_ATESPACES", " ,\t,, ", "ACTOR_JWT_ATESPACES is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			if _, err := loadConfig(); err == nil || err.Error() != tc.want {
				t.Fatalf("loadConfig() error = %v, want %q", err, tc.want)
			}
		})
	}

	t.Run("spaced overrides", func(t *testing.T) {
		t.Setenv("ADDR", " :8001 ")
		t.Setenv("ADMIN_ADDR", "\t:9001 ")
		t.Setenv("ACTOR_JWT_ATESPACES", ", first, , second ,")
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Addr != ":8001" || cfg.AdminAddr != ":9001" || !slices.Equal(cfg.Atespaces, []string{"first", "second"}) {
			t.Errorf("unexpected addresses or allowlist: %q, %q, %q", cfg.Addr, cfg.AdminAddr, cfg.Atespaces)
		}
	})
}

func TestRunHidesAnInvalidDatabaseURL(t *testing.T) {
	setValidConfig(t)
	// Invalid listen addresses also keep a regression from starting a server.
	t.Setenv("ADDR", "invalid")
	t.Setenv("ADMIN_ADDR", "invalid")
	t.Setenv("GRIMOIRE_DATABASE_URL", " postgres://campaign_reader:hunter2@db.example:port/grimoire ")
	if err := run(slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil || err.Error() != "GRIMOIRE_DATABASE_URL: not a valid PostgreSQL URL" {
		t.Fatalf("run() error = %v, want one that hides the URL", err)
	}
}

func TestRunRejectsInvalidCA(t *testing.T) {
	setValidConfig(t)
	// Invalid listen addresses also keep a regression from starting a server.
	t.Setenv("ADDR", "invalid")
	t.Setenv("ADMIN_ADDR", "invalid")
	t.Setenv("ACTOR_JWT_ISSUER", "://invalid")
	ca := filepath.Join(t.TempDir(), "ca.pem")
	t.Setenv("ACTOR_JWT_CA_FILE", " "+ca+" ")
	if err := os.WriteFile(ca, []byte("invalid PEM"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil || err.Error() != "actor JWT CA file holds no certificates" {
		t.Fatalf("run() error = %v, want invalid CA contents", err)
	}
}
