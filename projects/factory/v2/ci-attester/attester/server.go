// Package attester runs the full pr-checks profile for a commit that is not on
// GitHub yet, and records a pass as candidate_ci_v1 (RFC 5, REV-1).
//
// The caller names a commit and sends its objects. It never names a command.
package attester

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/auth"
)

const (
	maxMetaBytes = 4 << 10
	pingPeriod   = 15 * time.Second

	// defaultReceiveTimeout is enough for a bundle of the maximum size at 5 Mbit/s
	// or more. A caller in the cluster needs some seconds.
	defaultReceiveTimeout = 2 * time.Minute
)

// Config has the parts of a Server.
type Config struct {
	Repo   *Repo
	Runner *Runner
	Store  *Store
	Image  *SeedImage
	// Timeout limits one run, with its wait for a worker.
	Timeout time.Duration
	// ReceiveTimeout limits the upload of one request. Zero is 2 minutes.
	ReceiveTimeout time.Duration
	// TTL is the life of a record. factory-artifacts accepts 24 hours at most.
	TTL            time.Duration
	MaxBundleBytes int64
	Logger         *slog.Logger
}

// Server attests one commit at a time.
type Server struct {
	Config
	busy sync.Mutex
}

// Handler serves POST /internal/v1/attest. guard authenticates the caller. An
// actor JWT is refused before that.
func (s *Server) Handler(guard func(http.Handler) http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("POST /internal/v1/attest", auth.RefuseActors(s.Logger, guard(http.HandlerFunc(s.attest))))
	ok := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") }
	mux.HandleFunc("GET /healthz", ok)
	mux.HandleFunc("GET /readyz", ok)
	return mux
}

func (s *Server) attest(w http.ResponseWriter, r *http.Request) {
	// A web page can reach a port-forward on the localhost of a developer.
	if r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" {
		writeError(w, http.StatusForbidden, "forbidden", "")
		return
	}
	if !s.busy.TryLock() {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "busy", "another commit is in a run")
		return
	}
	defer s.busy.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), s.Timeout)
	defer cancel()

	// An upload that stops must not keep the lock. After an error the deadline
	// stays, because net/http then reads the rest of the body before the answer.
	conn := http.NewResponseController(w)
	if err := conn.SetReadDeadline(time.Now().Add(cmp.Or(s.ReceiveTimeout, defaultReceiveTimeout))); err != nil {
		s.Logger.Error("no read deadline", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "")
		return
	}
	want, bundle, err := s.receive(w, r)
	if bundle != "" {
		defer os.Remove(bundle)
	}
	if err == nil {
		// The deadline is only for the upload. During the run net/http reads the
		// connection to see if the caller is gone, and an error there ends the run.
		err = conn.SetReadDeadline(time.Time{})
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		writeError(w, http.StatusRequestTimeout, "upload_timeout", "the upload took too long")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	log := s.Logger.With("caller", auth.User(ctx), "merge_base", want.MergeBase, "head_sha", want.HeadSHA)
	candidate, err := s.Repo.Verify(ctx, want, bundle)
	var refused *RefusedError
	switch {
	case errors.As(err, &refused):
		log.Info("commit refused", "code", refused.Code, "detail", refused.Detail)
		writeError(w, http.StatusUnprocessableEntity, refused.Code, refused.Detail)
		return
	case err != nil:
		log.Error("commit not verified", "err", err)
		writeError(w, http.StatusServiceUnavailable, "verify_unavailable", "")
		return
	}
	defer candidate.Close()

	out := newStream(w)
	defer out.keepAlive()()
	last := s.run(ctx, log, candidate, out.send)
	last.Type = frameResult
	out.send(last)
}

// run returns the last frame. Only an exit code of 0 gives an attestation.
func (s *Server) run(ctx context.Context, log *slog.Logger, c *Candidate, progress func(Frame)) Frame {
	fail := func(what string, err error) Frame {
		log.Error(what, "err", err)
		return Frame{Error: what + ": " + err.Error()}
	}
	key := attestationKey{Commit: c.Commit, ProfileDigest: c.ProfileDigest}
	found, err := s.Store.Find(ctx, key)
	if err != nil {
		return fail("the attestation lookup failed", err)
	}
	if found != nil {
		log.Info("commit already attested", "attestation_id", found.AttestationID)
		return Frame{Attestation: found}
	}
	// seedRefresh follows this tag, so the sandbox can still have the image
	// before it for some minutes after a new one.
	image, err := s.Image.Digest(ctx)
	if err != nil {
		return fail("the seed image has no digest", err)
	}
	start := time.Now()
	code, err := s.Runner.Run(ctx, c, progress)
	if err != nil {
		return fail("the run did not finish", err)
	}
	log.Info("pr-checks finished", "exit_code", code, "seconds", int(time.Since(start).Seconds()))
	if code != 0 {
		return Frame{Code: &code, Error: fmt.Sprintf("pr-checks failed with exit code %d", code)}
	}
	now := time.Now().UTC()
	saved, err := s.Store.Put(ctx, Attestation{
		Schema: attestationSchema, attestationKey: key, RunnerImageDigest: image,
		PassedAt: now, ExpiresAt: now.Add(s.TTL),
	})
	if err != nil {
		return fail("the attestation was not stored", err)
	}
	log.Info("commit attested", "attestation_id", saved.AttestationID)
	return Frame{Code: &code, Attestation: saved}
}

// receive reads the parts meta (JSON) and bundle of a multipart body. Any other
// part or field is an error, so nobody can think that a command had an effect.
func (s *Server) receive(w http.ResponseWriter, r *http.Request) (want Commit, bundle string, err error) {
	r.Body = http.MaxBytesReader(w, r.Body, s.MaxBundleBytes+maxMetaBytes+4<<10)
	form, err := r.MultipartReader()
	if err != nil {
		return want, "", err
	}
	seen := map[string]bool{}
	for {
		part, err := form.NextRawPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return want, bundle, err
		}
		name := part.FormName()
		if seen[name] {
			return want, bundle, fmt.Errorf("two parts have the name %q", name)
		}
		seen[name] = true
		switch name {
		case "meta":
			raw, err := io.ReadAll(io.LimitReader(part, maxMetaBytes))
			if err != nil {
				return want, bundle, err
			}
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&want); err != nil {
				return want, bundle, fmt.Errorf("meta: %w", err)
			}
		case "bundle":
			if bundle, err = save(part); err != nil {
				return want, bundle, err
			}
		default:
			return want, bundle, fmt.Errorf("unknown part %q", name)
		}
	}
	if !seen["meta"] || !seen["bundle"] {
		return want, bundle, errors.New("the parts meta and bundle are required")
	}
	return want, bundle, nil
}

func save(part *multipart.Part) (string, error) {
	f, err := os.CreateTemp("", "upload-*.bundle")
	if err != nil {
		return "", err
	}
	_, err = io.Copy(f, part)
	return f.Name(), errors.Join(err, f.Close())
}

func writeError(w http.ResponseWriter, status int, code, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"factory_error": code, "detail": detail})
}

// stream writes frames as NDJSON. Its pings keep an idle port-forward open.
type stream struct {
	mu  sync.Mutex
	w   http.ResponseWriter
	enc *json.Encoder
}

func newStream(w http.ResponseWriter) *stream {
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	return &stream{w: w, enc: json.NewEncoder(w)}
}

func (s *stream) send(f Frame) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.enc.Encode(f)
	_ = http.NewResponseController(s.w).Flush()
}

// keepAlive returns a function that stops the pings and waits for the last one.
func (s *stream) keepAlive() func() {
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(pingPeriod)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				s.send(Frame{Type: framePing})
			}
		}
	}()
	return func() { close(stop); <-done }
}
