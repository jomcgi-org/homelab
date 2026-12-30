package run

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/jomcgi/homelab/projects/factory/broker/auth"
	"github.com/jomcgi/homelab/projects/factory/run/evalapi"
)

// POST /eval runs one script for an allowlisted ServiceAccount in a fork child
// that has no egress:
//
//	bearer token -> TokenReview -> allowlist -> free slot, or 429
//	  -> create the child without a parent -> deny-all egress policy
//	  -> resume -> run emitPreamble and the script -> takeArtifacts -> answer
//	  -> delete the child
//
// A failed step ends the request, and the child is deleted.

const (
	// DefaultEvalMaxConcurrent bounds the /eval children in flight, so that they
	// leave slots of the code-runner pool for run(script).
	DefaultEvalMaxConcurrent = 2
	// DefaultEvalTimeout bounds the child of one /eval request, from its
	// creation to the end of its script.
	DefaultEvalTimeout = 20 * time.Second

	maxEvalBodyBytes       = 1 << 20
	maxEvalScriptBodyBytes = 64 << 10
	maxEvalScriptBytes     = 32 << 10
	maxEvalOutputBytes     = 16 << 10
	maxEvalErrorBytes      = 1 << 10
	// evalCreateAttempts bounds the tries to find a free child name.
	evalCreateAttempts = 3
	evalRetryAfter     = "5"
)

// The outcomes of an /eval request, for its log line, span and metrics.
const (
	evalOK              = "ok"
	evalInvalid         = "invalid"
	evalUnauthenticated = "unauthenticated"
	evalForbidden       = "forbidden"
	evalReviewError     = "review_error"
	evalBusy            = "busy"
	evalCreateError     = "create_error"
	evalEgressError     = "egress_error"
	evalResumeError     = "resume_error"
	evalScriptError     = "script_error"
	evalTimeout         = "timeout"
	evalRouterError     = "router_error"
	evalCanceled        = "canceled"
)

// TokenReviewer returns the Kubernetes username of a bearer token
// (auth.Reviewer). A token that is not valid gives auth.ErrUnauthenticated.
type TokenReviewer interface {
	Review(ctx context.Context, token string) (string, error)
}

// EvalConfig configures an EvalHandler.
type EvalConfig struct {
	Reviewer TokenReviewer
	// AllowedSubjects are the exact usernames that may call, such as
	// system:serviceaccount:<namespace>:<name>.
	AllowedSubjects    []string
	Actors             ActorAPI
	Router             Router
	Metrics            *Metrics
	Log                *slog.Logger
	CodeRunnerAtespace string
	MaxConcurrent      int
	Timeout            time.Duration
	// NewRunID replaces the random run ID in tests.
	NewRunID func() string
}

// EvalHandler serves POST /eval.
type EvalHandler struct {
	cfg EvalConfig
	// slots holds one token for each child in flight.
	slots chan struct{}
}

// NewEvalHandler refuses a configuration that would admit no caller, or run
// without a limit.
func NewEvalHandler(cfg EvalConfig) (*EvalHandler, error) {
	switch {
	case cfg.Reviewer == nil || cfg.Actors == nil || cfg.Router == nil:
		return nil, errors.New("eval: reviewer, actor API and router are required")
	case len(cfg.AllowedSubjects) == 0 || slices.Contains(cfg.AllowedSubjects, ""):
		return nil, errors.New("eval: at least one allowed subject is required, and none may be empty")
	case cfg.MaxConcurrent < 1:
		return nil, errors.New("eval: the concurrency limit must be at least 1")
	case cfg.Timeout <= 0:
		return nil, errors.New("eval: the timeout must be positive")
	}
	if cfg.CodeRunnerAtespace == "" {
		cfg.CodeRunnerAtespace = DefaultCodeRunnerAtespace
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.NewRunID == nil {
		cfg.NewRunID = uuid.NewString
	}
	return &EvalHandler{cfg: cfg, slots: make(chan struct{}, cfg.MaxConcurrent)}, nil
}

type evalResult struct {
	RunID     string `json:"run_id"`
	Output    string `json:"output"`
	Truncated bool   `json:"truncated"`
	// Artifacts are the sources that the script gave to emit (emit.go).
	Artifacts []evalapi.Artifact `json:"artifacts,omitempty"`
}

type evalFailure struct {
	RunID string `json:"run_id,omitempty"`
	Error string `json:"error"`
}

// evalRun is what the log line and the span of a request say about it. It has
// no field for the script, its output, its artifacts, the files or the token.
type evalRun struct {
	id, subject, scriptHash           string
	scriptBytes, fileCount, fileBytes int
	artifactCount, artifactBytes      int
}

// ServeHTTP checks the caller before it reads the body, and the body before it
// takes a slot.
// invariant: HOME-928-2
func (h *EvalHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	run := evalRun{id: h.cfg.NewRunID()}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		h.refuse(w, start, run, evalInvalid, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	token, ok := auth.BearerToken(r)
	if !ok {
		h.refuse(w, start, run, evalUnauthenticated, http.StatusUnauthorized, "unauthenticated")
		return
	}
	subject, err := h.cfg.Reviewer.Review(r.Context(), token)
	switch {
	case errors.Is(err, auth.ErrUnauthenticated):
		h.refuse(w, start, run, evalUnauthenticated, http.StatusUnauthorized, "unauthenticated")
		return
	case err != nil:
		h.cfg.Log.Error("eval token review failed", "run_id", run.id, "reason", reviewErrorReason(err))
		h.refuse(w, start, run, evalReviewError, http.StatusServiceUnavailable, "authentication unavailable")
		return
	}
	run.subject = subject
	if !slices.Contains(h.cfg.AllowedSubjects, subject) {
		h.refuse(w, start, run, evalForbidden, http.StatusForbidden, "forbidden")
		return
	}
	script, err := decodeEvalScript(http.MaxBytesReader(w, r.Body, maxEvalBodyBytes), &run)
	if err != nil {
		h.refuse(w, start, run, evalInvalid, http.StatusBadRequest, err.Error())
		return
	}

	select {
	case h.slots <- struct{}{}:
		// The slot is free only after the child is deleted.
		defer func() { <-h.slots }()
	default:
		w.Header().Set("Retry-After", evalRetryAfter)
		h.refuse(w, start, run, evalBusy, http.StatusTooManyRequests, "sandbox busy; try again shortly")
		return
	}
	h.eval(w, r, start, run, script)
}

// decodeEvalScript returns fixed errors because the decoder can quote the body.
// Hash only the original script, before adding any private data.
func decodeEvalScript(body io.Reader, run *evalRun) (string, error) {
	data, err := io.ReadAll(body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return "", errors.New("request body exceeds 1 MiB")
		}
		return "", errors.New("could not read request body")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var in struct {
		Script string          `json:"script"`
		Files  json.RawMessage `json:"files"`
	}
	if err := dec.Decode(&in); err != nil {
		return "", errors.New("expected a script string and optional files array")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return "", errors.New("request body must be one JSON object")
	}
	if strings.TrimSpace(in.Script) == "" {
		return "", errors.New("script is required")
	}
	if len(in.Script) > maxEvalScriptBytes {
		return "", errors.New("script exceeds 32 KiB")
	}
	if in.Files == nil && len(data) > maxEvalScriptBodyBytes {
		return "", errors.New("request body exceeds 64 KiB")
	}
	sum := sha256.Sum256([]byte(in.Script))
	run.scriptBytes, run.scriptHash = len(in.Script), hex.EncodeToString(sum[:])
	if in.Files == nil {
		return in.Script, nil
	}
	files, err := decodeEvalFiles(in.Files)
	if err != nil {
		return "", err
	}
	run.fileCount = len(files)
	for _, file := range files {
		run.fileBytes += file.Bytes
	}

	// Only the JSON encoder writes file data into the source. It escapes line
	// separators too. The descriptor defaults to non-writable and non-configurable.
	raw, err := json.Marshal(files)
	if err != nil {
		return "", errors.New("cannot encode files")
	}
	return `Object.defineProperty(globalThis, "ATTACHMENTS", {value: Object.freeze(` + string(raw) +
		`.map(({media_type: mediaType, ...file}) => Object.freeze({...file, mediaType})))});
` + in.Script, nil
}

// Decode one file at a time so an array of tiny objects cannot allocate an
// unbounded slice. The limits match the bridge's per-turn download limits.
func decodeEvalFiles(raw []byte) ([]evalapi.File, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return nil, errors.New("files must be an array")
	}
	files := make([]evalapi.File, 0, 8)
	var texts, images, textBytes, imageBytes int
	for dec.More() {
		if len(files) == 8 {
			return nil, errors.New("too many files")
		}
		// A name from Discord has at most 80 runes and a trailing ellipsis.
		f := evalapi.File{Bytes: -1}
		if err := dec.Decode(&f); err != nil || f.Name == "" || len(f.Name) > 324 ||
			f.MediaType == "" || len(f.MediaType) > 128 || f.Bytes < 0 {
			return nil, errors.New("invalid file")
		}
		if strings.HasPrefix(f.MediaType, "image/") {
			images++
			if images > 4 || f.Text != nil || f.Bytes == 0 || f.Bytes > 3_750_000 ||
				f.Width < 0 || f.Height < 0 || (f.Width == 0) != (f.Height == 0) {
				return nil, errors.New("invalid image metadata")
			}
			imageBytes += f.Bytes
			if imageBytes > 5_000_000 {
				return nil, errors.New("images exceed turn limit")
			}
			if f.Base64 != "" {
				if f.Bytes > evalapi.MaxImageBytes || len(f.Base64) != base64.StdEncoding.EncodedLen(f.Bytes) {
					return nil, errors.New("invalid image size")
				}
				data, err := base64.StdEncoding.Strict().DecodeString(f.Base64)
				if err != nil || len(data) != f.Bytes {
					return nil, errors.New("invalid image data")
				}
			}
		} else {
			texts++
			if texts > 4 || f.Text == nil || len(*f.Text) != f.Bytes || f.Bytes > 32<<10 ||
				f.Base64 != "" || f.Width != 0 || f.Height != 0 {
				return nil, errors.New("invalid text file")
			}
			textBytes += f.Bytes
			if textBytes > 64<<10 {
				return nil, errors.New("text files exceed turn limit")
			}
		}
		files = append(files, f)
	}
	// The outer decoder has already checked the whole JSON value.
	return files, nil
}

// eval runs the script in a child of its own. The child never starts without
// its deny-all policy, and gets no MCP endpoint.
// invariant: HOME-928-2
func (h *EvalHandler) eval(w http.ResponseWriter, r *http.Request, start time.Time, run evalRun, script string) {
	ctx, span := otel.Tracer(tracerName).Start(r.Context(), "factory.eval", trace.WithAttributes(
		attribute.String("run.id", run.id),
		attribute.String("caller.subject", run.subject),
		attribute.Int("script.bytes", run.scriptBytes),
		attribute.Int("files.count", run.fileCount),
		attribute.Int("files.bytes", run.fileBytes),
		attribute.String("script.sha256", run.scriptHash),
	))
	defer span.End()
	runCtx, cancel := context.WithTimeout(ctx, h.cfg.Timeout)
	defer cancel()
	if h.cfg.Metrics != nil {
		h.cfg.Metrics.ChildrenActive.Inc()
		defer h.cfg.Metrics.ChildrenActive.Dec()
	}
	finish := func(outcome string, status int, body any) {
		if outcome != evalOK && r.Context().Err() != nil {
			outcome = evalCanceled
		}
		span.SetAttributes(
			attribute.String("run.outcome", outcome),
			attribute.Int("artifacts.count", run.artifactCount),
			attribute.Int("artifacts.bytes", run.artifactBytes),
		)
		if outcome != evalOK {
			span.SetStatus(otelcodes.Error, outcome)
		}
		h.record(start, run, outcome)
		writeEval(w, status, body)
	}
	// unavailable ends a request whose child did not start.
	unavailable := func(op, outcome string, err error) {
		h.stepFailed(op, run.id, err)
		finish(outcome, http.StatusServiceUnavailable, evalFailure{RunID: run.id, Error: "sandbox unavailable; try again later"})
	}

	child, err := h.createChild(runCtx, run.id)
	if err != nil {
		unavailable("create", evalCreateError, err)
		return
	}
	defer h.deleteChild(ctx, run.id, child)
	if err := h.cfg.Actors.SetDenyAllEgress(runCtx, child); err != nil {
		unavailable("egress_policy", evalEgressError, err)
		return
	}
	if err := h.cfg.Actors.Resume(runCtx, child); err != nil {
		unavailable("resume", evalResumeError, err)
		return
	}
	mark := rand.Text()
	output, err := h.cfg.Router.Run(runCtx, h.cfg.CodeRunnerAtespace+"/"+child, RunPayload{Script: emitPreamble(mark) + script, Endpoints: []RunEndpoint{}})
	if err != nil {
		var re *RouterError
		switch {
		case errors.As(err, &re) && re.Kind == "script_error":
			// A parser diagnostic or a thrown error can quote a file.
			message := "Script execution failed."
			if e := emitError(re.Message); e != "" {
				message = e
			} else if run.fileCount == 0 {
				message, _ = boundEvalText(re.Message, maxEvalErrorBytes)
			}
			finish(evalScriptError, http.StatusOK, evalFailure{RunID: run.id, Error: message})
		case errors.As(err, &re) && re.Kind == "timeout":
			finish(evalTimeout, http.StatusOK, evalFailure{RunID: run.id, Error: "Script execution timed out."})
		default:
			finish(evalRouterError, http.StatusBadGateway, evalFailure{RunID: run.id, Error: "sandbox execution failed"})
		}
		return
	}
	output, artifacts, err := takeArtifacts(output, mark)
	if err != nil {
		finish(evalRouterError, http.StatusBadGateway, evalFailure{RunID: run.id, Error: "sandbox execution failed"})
		return
	}
	run.artifactCount = len(artifacts)
	for _, a := range artifacts {
		run.artifactBytes += len(a.Source)
	}
	output, truncated := boundEvalText(output, maxEvalOutputBytes)
	finish(evalOK, http.StatusOK, evalResult{RunID: run.id, Output: output, Truncated: truncated, Artifacts: artifacts})
}

// boundEvalText returns at most limit bytes of valid UTF-8, and whether it cut
// the text.
func boundEvalText(text string, limit int) (string, bool) {
	text = strings.ToValidUTF8(text, "�")
	bounded := truncateUTF8(text, limit)
	return bounded, len(bounded) < len(text)
}

// createChild creates a child with a free name. Without a successful Create
// reply, ownership is unproven and DeleteActor has no UID precondition, so
// failed or ambiguous create attempts are never deleted here.
func (h *EvalHandler) createChild(ctx context.Context, runID string) (string, error) {
	var err error
	for attempt := range evalCreateAttempts {
		// The first name holds the run ID, so an operator can find the child.
		child := evalChildName(runID)
		if attempt > 0 {
			child = evalChildName(uuid.NewString())
		}
		if err = h.cfg.Actors.CreateIsolated(ctx, child); err == nil {
			return child, nil
		}
		if !errors.Is(err, ErrActorExists) {
			break
		}
	}
	return "", err
}

func reviewErrorReason(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return "review_failed"
	}
}

// evalChildName never equals a name of childActorName, which starts with "fr-".
func evalChildName(runID string) string {
	return "eval-" + strings.ReplaceAll(strings.ToLower(runID), "-", "")
}

// deleteChild deletes the child, also when ctx is over.
func (h *EvalHandler) deleteChild(ctx context.Context, runID, child string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if err := h.cfg.Actors.Delete(ctx, child); err != nil && !errors.Is(err, ErrActorNotFound) {
		h.stepFailed("delete", runID, err)
	}
}

// stepFailed logs a failed control plane call. ActorAPI keeps only the gRPC
// code in its errors.
func (h *EvalHandler) stepFailed(op, runID string, err error) {
	if h.cfg.Metrics != nil {
		h.cfg.Metrics.ATEErrors.WithLabelValues(op).Inc()
	}
	h.cfg.Log.Warn("eval child step failed", "run_id", runID, "op", op, "err", err)
}

// refuse ends a request that gets no child.
func (h *EvalHandler) refuse(w http.ResponseWriter, start time.Time, run evalRun, outcome string, status int, message string) {
	h.record(start, run, outcome)
	writeEval(w, status, evalFailure{Error: message})
}

// record logs and counts a request.
func (h *EvalHandler) record(start time.Time, run evalRun, outcome string) {
	took := time.Since(start)
	if m := h.cfg.Metrics; m != nil {
		m.Requests.WithLabelValues("eval", outcome).Inc()
		m.Duration.WithLabelValues("eval").Observe(took.Seconds())
	}
	h.cfg.Log.Info("eval finished",
		"run_id", run.id,
		"subject", run.subject,
		"script_bytes", run.scriptBytes,
		"file_count", run.fileCount,
		"file_bytes", run.fileBytes,
		"artifact_count", run.artifactCount,
		"artifact_bytes", run.artifactBytes,
		"script_sha256", run.scriptHash,
		"duration_ms", took.Milliseconds(),
		"outcome", outcome,
	)
}

// writeEval sends the whole answer at once, so that the caller does not wait
// for the deletion of the child.
func writeEval(w http.ResponseWriter, status int, body any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	// The HTML escapes make some output up to six times as long.
	enc.SetEscapeHTML(false)
	if err := enc.Encode(body); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
	_ = http.NewResponseController(w).Flush()
}
