// Package stateproxy keeps the shared state of each live app in Garage. An app
// names no key: the proxy takes the key from the actor JWT that Substrate's
// egress gateway writes. projects/live-app/ARCHITECTURE.md has the design.
package stateproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
)

const (
	// server.mjs caps key+value bytes at 8 MiB and keys at 2000 (each <= 200
	// chars, no control chars). JSON quoting and escaping add at most ~408 KiB,
	// so 9 MiB of compacted state JSON admits every valid migrated SQLite DB.
	maxBody  = 10 << 20
	maxState = 9 << 20
	// maxObject is the largest state in its {"rev":...,"state":...} wrapper.
	maxObject = maxState + 64
	// maxRev is the largest integer that JavaScript holds exactly.
	maxRev = 1<<53 - 1
)

// Config names the issuer of the actor JWTs and the bucket of the state.
type Config struct {
	Issuer    string
	Audience  string
	CAFile    string
	Atespaces []string
	Store     *S3
	Logger    *slog.Logger
}

// Server answers the state calls of the actors.
type Server struct {
	verifier *actorjwt.Verifier
	store    *S3
	log      *slog.Logger
	ready    atomic.Bool

	mu     sync.Mutex
	actors map[string]*actorState
}

// actorState holds the revision that the bucket has for one actor. Its mutex
// orders the calls of the actor, so an actor also has at most one body in the
// memory of the proxy.
type actorState struct {
	mu    sync.Mutex
	known bool
	rev   int64
}

// New refuses an incomplete configuration. An empty list of atespaces would
// admit the actors of each atespace.
func New(cfg Config) (*Server, error) {
	issuer, err := url.Parse(cfg.Issuer)
	if err != nil || issuer.Scheme != "https" || issuer.Host == "" {
		return nil, errors.New("the actor JWT issuer must be an https URL")
	}
	if len(cfg.Atespaces) == 0 {
		return nil, errors.New("at least one actor atespace is required")
	}
	for _, atespace := range cfg.Atespaces {
		if !validName(atespace) {
			return nil, fmt.Errorf("invalid actor atespace %q", atespace)
		}
	}
	if cfg.Store == nil {
		return nil, errors.New("a store is required")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	verifier, err := actorjwt.New(actorjwt.Options{
		Issuer:           cfg.Issuer,
		Audience:         cfg.Audience,
		CAFile:           cfg.CAFile,
		AllowedAtespaces: cfg.Atespaces,
		RequireActorUID:  true,
		Logger:           cfg.Logger,
	})
	if err != nil {
		return nil, err
	}
	return &Server{verifier: verifier, store: cfg.Store, log: cfg.Logger, actors: map[string]*actorState{}}, nil
}

// Run loads the issuer keys and verifies bucket access, which makes the server
// ready, and then refreshes keys until ctx ends.
func (s *Server) Run(ctx context.Context) {
	var keysReady, bucketReady bool
	for wait := time.Second; !keysReady || !bucketReady; wait = min(2*wait, 30*time.Second) {
		if !keysReady {
			if err := s.verifier.Refresh(ctx); err != nil {
				s.log.Error("actor JWT key set fetch failed", "err", err)
			} else {
				keysReady = true
			}
		}
		if !bucketReady {
			if err := s.store.HeadBucket(ctx); err != nil {
				s.log.Error("bucket check failed", "err", err)
			} else {
				bucketReady = true
			}
		}
		if keysReady && bucketReady {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
	s.ready.Store(true)
	s.verifier.Run(ctx)
}

// Handler serves the probes and the state.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !s.ready.Load() {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, "ready\n")
	})
	mux.HandleFunc("GET /v1/state", s.forActor(s.get))
	mux.HandleFunc("PUT /v1/state", s.forActor(s.put))
	return mux
}

// answer is one response. err is for the log only, and holds no state value.
type answer struct {
	status int
	body   []byte
	err    error
}

func refuse(status int, code string, err error) answer {
	return answer{status, fmt.Appendf(nil, `{"ok":false,"error":%q}`, code), err}
}

// forActor verifies the actor and runs one of its calls at a time.
func (s *Server) forActor(call func(http.ResponseWriter, *http.Request, string, *actorState) answer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		key, a := s.objectKey(r)
		if a.status == 0 {
			state := s.actor(key)
			state.mu.Lock()
			defer state.mu.Unlock()
			a = call(w, r, key, state)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(a.status)
		_, _ = w.Write(a.body)
		attrs := []any{"method", r.Method, "status", a.status, "ms", time.Since(start).Milliseconds()}
		if key != "" {
			attrs = append(attrs, "key", key)
		}
		if a.err != nil {
			attrs = append(attrs, "err", a.err)
		}
		s.log.Info("state call", attrs...)
	}
}

func (s *Server) actor(key string) *actorState {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.actors[key]
	if state == nil {
		state = &actorState{}
		s.actors[key] = state
	}
	return state
}

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)

func validName(name string) bool {
	return namePattern.MatchString(name) && !strings.Contains(name, "..")
}

// objectKey takes the key from the verified claims only.
func (s *Server) objectKey(r *http.Request) (string, answer) {
	unauthorized := func(err error) (string, answer) {
		return "", refuse(http.StatusUnauthorized, "unauthorized", err)
	}
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return unauthorized(errors.New("one Authorization header is required"))
	}
	scheme, token, _ := strings.Cut(values[0], " ")
	if !strings.EqualFold(scheme, "Bearer") || token == "" {
		return unauthorized(errors.New("a bearer token is required"))
	}
	id, err := s.verifier.Verify(r.Context(), token)
	if err != nil {
		if rejected, ok := errors.AsType[*actorjwt.Error](err); ok {
			switch rejected.Reason {
			case actorjwt.ReasonAtespace:
				return "", refuse(http.StatusForbidden, "atespace_forbidden", err)
			case actorjwt.ReasonKeysUnavailable:
				return "", refuse(http.StatusServiceUnavailable, "actor_keys_unavailable", err)
			}
		}
		return unauthorized(err)
	}
	if !validName(id.Atespace) || !validName(id.ActorName) {
		return "", refuse(http.StatusForbidden, "invalid_actor_name", nil)
	}
	return id.Atespace + "/" + id.ActorName + "/state.json", answer{}
}

func (s *Server) get(_ http.ResponseWriter, r *http.Request, key string, a *actorState) answer {
	object, err := s.load(r.Context(), key, a)
	switch {
	case err != nil:
		return refuse(http.StatusBadGateway, "storage_error", err)
	case object == nil:
		return refuse(http.StatusNotFound, "not_found", nil)
	}
	return answer{status: http.StatusOK, body: object}
}

// load reads the object of the actor and keeps its revision. An absent object
// has revision 0. A failed or malformed read clears any cached revision so a
// later PUT must re-read before writing.
func (s *Server) load(ctx context.Context, key string, a *actorState) ([]byte, error) {
	a.known = false
	object, err := s.store.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	if object == nil {
		a.known, a.rev = true, 0
		return nil, nil
	}
	var stored struct {
		Rev   int64           `json:"rev"`
		State json.RawMessage `json:"state"`
	}
	// The error of the decoder can quote the object, so the log does not get it.
	if json.Unmarshal(object, &stored) != nil || stored.Rev < 1 || stored.Rev > maxRev || !isObject(stored.State) {
		return nil, errors.New("the stored object is not a state")
	}
	a.known, a.rev = true, stored.Rev
	return object, nil
}

func (s *Server) put(w http.ResponseWriter, r *http.Request, key string, a *actorState) answer {
	if kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || kind != "application/json" {
		return refuse(http.StatusUnsupportedMediaType, "unsupported_media_type", nil)
	}
	expected, rev, object, refused := readChange(http.MaxBytesReader(w, r.Body, maxBody))
	if refused.status != 0 {
		return refused
	}

	// A write that started must end with a known result, also when the app
	// closes its connection.
	ctx := context.WithoutCancel(r.Context())
	if !a.known {
		if _, err := s.load(ctx, key, a); err != nil {
			return refuse(http.StatusBadGateway, "storage_error", err)
		}
	}
	if expected != a.rev {
		return answer{status: http.StatusConflict, body: fmt.Appendf(nil, `{"ok":false,"error":"conflict","currentRev":%d}`, a.rev)}
	}
	if err := s.store.Put(ctx, key, object); err != nil {
		// The bucket can have the old object or the new one. The next call reads it.
		a.known = false
		return refuse(http.StatusBadGateway, "storage_error", err)
	}
	a.rev = rev
	return answer{status: http.StatusOK, body: fmt.Appendf(nil, `{"ok":true,"rev":%d}`, rev)}
}

// readChange reads the body of a PUT and returns the object to store. A refusal
// does not say what the decoder found, because that can be a state value.
func readChange(body io.Reader) (expected, rev int64, object []byte, refused answer) {
	fail := func(status int, code string) (int64, int64, []byte, answer) {
		return 0, 0, nil, refuse(status, code, nil)
	}
	var change struct {
		ExpectedRev *int64          `json:"expectedRev"`
		Rev         *int64          `json:"rev"`
		State       json.RawMessage `json:"state"`
	}
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&change)
	if err == nil {
		// Only the end of the body may follow the object.
		if _, err = decoder.Token(); err == io.EOF {
			err = nil
		} else if err == nil {
			err = errors.New("more than one JSON value")
		}
	}
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return fail(http.StatusRequestEntityTooLarge, "body_too_large")
	}
	if err != nil || !utf8.Valid(change.State) {
		return fail(http.StatusBadRequest, "invalid_json")
	}
	if change.ExpectedRev == nil || change.Rev == nil {
		return fail(http.StatusBadRequest, "invalid_rev")
	}
	expected, rev = *change.ExpectedRev, *change.Rev
	// The first write can start at any revision: the app then moves its old
	// local state here.
	if expected < 0 || rev < 1 || rev > maxRev || (rev != expected+1 && expected != 0) {
		return fail(http.StatusBadRequest, "invalid_rev")
	}
	if !isObject(change.State) {
		return fail(http.StatusBadRequest, "invalid_state")
	}
	out := bytes.NewBuffer(make([]byte, 0, len(change.State)+64))
	fmt.Fprintf(out, `{"rev":%d,"state":`, rev)
	before := out.Len()
	if json.Compact(out, change.State) != nil {
		return fail(http.StatusBadRequest, "invalid_json")
	}
	if out.Len()-before > maxState {
		return fail(http.StatusRequestEntityTooLarge, "state_too_large")
	}
	out.WriteByte('}')
	return expected, rev, out.Bytes(), answer{}
}

func isObject(raw json.RawMessage) bool {
	return len(raw) > 0 && raw[0] == '{'
}
