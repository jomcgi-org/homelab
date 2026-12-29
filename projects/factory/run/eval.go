package run

import (
	"bytes"
	"context"
	"crypto/sha256"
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
)

// POST /eval runs one script for an allowlisted ServiceAccount in a fork child
// that has no egress:
//
//	bearer token -> TokenReview -> allowlist -> free slot, or 429
//	  -> create the child without a parent -> deny-all egress policy
//	  -> resume -> run the script -> answer -> delete the child
//
// A failed step ends the request, and the child is deleted.

const (
	// DefaultEvalMaxConcurrent bounds the /eval children in flight, so that they
	// leave slots of the code-runner pool for run(script).
	DefaultEvalMaxConcurrent = 2
	// DefaultEvalTimeout bounds the child of one /eval request, from its
	// creation to the end of its script.
	DefaultEvalTimeout = 20 * time.Second

	maxEvalBodyBytes   = 64 << 10
	maxEvalScriptBytes = 32 << 10
	maxEvalOutputBytes = 16 << 10
	maxEvalErrorBytes  = 1 << 10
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
}

type evalFailure struct {
	RunID string `json:"run_id,omitempty"`
	Error string `json:"error"`
}

// evalRun is what the log line and the span of a request say about it. It has
// no field for the script, its output or the token.
type evalRun struct {
	id, subject, scriptHash string
	scriptBytes             int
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
	script, err := decodeEvalScript(http.MaxBytesReader(w, r.Body, maxEvalBodyBytes))
	if err != nil {
		h.refuse(w, start, run, evalInvalid, http.StatusBadRequest, err.Error())
		return
	}
	sum := sha256.Sum256([]byte(script))
	run.scriptBytes, run.scriptHash = len(script), hex.EncodeToString(sum[:])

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

// decodeEvalScript reads the one field of a request. Its errors are fixed
// texts, because an error of the decoder can quote the body.
func decodeEvalScript(body io.Reader) (string, error) {
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	var in struct {
		Script string `json:"script"`
	}
	if err := dec.Decode(&in); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return "", errors.New("request body exceeds 64 KiB")
		}
		return "", errors.New("request body must be a JSON object with only a script string")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return "", errors.New("request body must be one JSON object of at most 64 KiB")
	}
	if strings.TrimSpace(in.Script) == "" {
		return "", errors.New("script is required")
	}
	if len(in.Script) > maxEvalScriptBytes {
		return "", errors.New("script exceeds 32 KiB")
	}
	return in.Script, nil
}

// eval runs the script in a child of its own. The child never starts without
// its deny-all policy, and gets no MCP endpoint.
// invariant: HOME-928-2
func (h *EvalHandler) eval(w http.ResponseWriter, r *http.Request, start time.Time, run evalRun, script string) {
	ctx, span := otel.Tracer(tracerName).Start(r.Context(), "factory.eval", trace.WithAttributes(
		attribute.String("run.id", run.id),
		attribute.String("caller.subject", run.subject),
		attribute.Int("script.bytes", run.scriptBytes),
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
		span.SetAttributes(attribute.String("run.outcome", outcome))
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
	output, err := h.cfg.Router.Run(runCtx, h.cfg.CodeRunnerAtespace+"/"+child, RunPayload{Script: script, Endpoints: []RunEndpoint{}})
	if err != nil {
		var re *RouterError
		switch {
		case errors.As(err, &re) && re.Kind == "script_error":
			message, _ := boundEvalText(re.Message, maxEvalErrorBytes)
			finish(evalScriptError, http.StatusOK, evalFailure{RunID: run.id, Error: message})
		case errors.As(err, &re) && re.Kind == "timeout":
			finish(evalTimeout, http.StatusOK, evalFailure{RunID: run.id, Error: "Script execution timed out."})
		default:
			finish(evalRouterError, http.StatusBadGateway, evalFailure{RunID: run.id, Error: "sandbox execution failed"})
		}
		return
	}
	output, truncated := boundEvalText(output, maxEvalOutputBytes)
	finish(evalOK, http.StatusOK, evalResult{RunID: run.id, Output: output, Truncated: truncated})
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
