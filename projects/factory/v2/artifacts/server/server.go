// Package server implements the HTTP API for factory-artifacts (standard mode)
// and factory-artifacts-intsec (intsec mode) from one Go binary.
package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/broker/auth"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/otlp"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/s3"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/sse"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/store"
	"github.com/jomcgi/homelab/projects/factory/v2/outcome"
)

const (
	ModeStandard   = "standard"
	ModeIntsec     = "intsec"
	IntsecAtespace = "factory-intsec"

	DefaultMaxBlobBytes    int64 = 64 << 20
	MaxUntrackedTarGzBytes int64 = 8 << 20
	MaxManifestBytes       int64 = 1 << 20
	MaxEventBytes          int64 = 256 << 10
	MaxProgressBytes       int64 = 16 << 10
	MaxReserveBytes        int64 = 256 << 10
	MaxGrantTTLSeconds     int64 = 24 * 3600
	// MaxResidentGrantTTLSeconds is the parked TTL of the orchestrator zones in
	// session-mesh. A parked orchestrator keeps its grant for its work item.
	MaxResidentGrantTTLSeconds int64 = 7 * 24 * 3600
	DefaultGrantTTLSeconds     int64 = 3600
	DefaultMaxConcurrency            = 1
	sseKeepaliveInterval             = 15 * time.Second
	maxRelativePathLen               = 256
	maxProgressStatusLen             = 512
)

// Config configures a Server instance.
type Config struct {
	ArgoReleases             func(context.Context) (*outcome.ArgoRelease, error)
	Mode                     string
	Store                    *store.Store
	Objects                  s3.ObjectStore
	ActorVerifier            ActorVerifier
	TokenReviewer            TokenReviewer
	AllowedInternalSubjects  []string
	AllowedInternalSPIFFEIDs []string
	AllowedStreamSubjects    []string
	AllowedStreamSPIFFEIDs   []string
	// CIAttesterSubjects are the ServiceAccounts that can write candidate_ci_v1.
	// Empty: nobody can. No SPIFFE ID and no internal subject is in this list.
	CIAttesterSubjects []string
	// CIReaderSubjects can read candidate_ci_v1, as each internal caller can, and
	// nothing else.
	CIReaderSubjects         []string
	StoryboardReaderSubjects []string
	// CIReaderAtespaces are the atespaces whose actors can read candidate_ci_v1
	// at GET /v1/ci-attestations. Empty: no actor can. No actor can ever write.
	CIReaderAtespaces []string
	OTLPEndpoint      string
	OTLPClient        *http.Client
	Metrics           *Metrics
	MetricsHandler    http.Handler
	MaxBlobBytes      int64
	// MCPCallTimeout is the longest wait for one MCP response. Zero means
	// DefaultMCPCallTimeout.
	MCPCallTimeout time.Duration
	Logger         *slog.Logger
}

// Server serves both internal control-plane endpoints and actor outbound endpoints.
type Server struct {
	argoReleases  func(context.Context) (*outcome.ArgoRelease, error)
	mode          string
	store         *store.Store
	objects       s3.ObjectStore
	actorVerifier ActorVerifier
	internalAuth  *InternalAuth
	hub           *sse.Hub
	mcp           *mcpBroker
	otlpRelay     *otlp.Relay
	metrics       *Metrics
	maxBlobBytes  int64
	logger        *slog.Logger
	mux           *http.ServeMux
	experimentMu  sync.Mutex

	stopWaits context.CancelFunc
	stopping  <-chan struct{}
}

// New validates cfg and constructs a Server.
// In intsec mode, any non-empty OTLPEndpoint is rejected as a hard startup error.
func New(cfg Config) (*Server, error) {
	if cfg.Mode != ModeStandard && cfg.Mode != ModeIntsec {
		return nil, fmt.Errorf("invalid mode %q: must be %q or %q", cfg.Mode, ModeStandard, ModeIntsec)
	}
	if cfg.Mode == ModeIntsec && cfg.ArgoReleases != nil {
		return nil, errors.New("Argo CD access is forbidden in intsec mode")
	}
	if cfg.Mode == ModeIntsec && strings.TrimSpace(cfg.OTLPEndpoint) != "" {
		return nil, errors.New("otlp relay is forbidden in intsec mode")
	}
	if cfg.Mode == ModeIntsec && len(cfg.CIAttesterSubjects)+len(cfg.CIReaderSubjects)+len(cfg.CIReaderAtespaces) > 0 {
		return nil, errors.New("CI attestations are forbidden in intsec mode")
	}
	if cfg.Store == nil {
		return nil, errors.New("store is required")
	}
	if cfg.Objects == nil {
		return nil, errors.New("object store is required")
	}
	if cfg.ActorVerifier == nil {
		return nil, errors.New("actor verifier is required")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	m := cfg.Metrics
	if m == nil {
		m = NewMetrics()
	}
	maxBlob := cfg.MaxBlobBytes
	if maxBlob <= 0 {
		maxBlob = DefaultMaxBlobBytes
	}

	var otlpRelay *otlp.Relay
	if cfg.Mode == ModeStandard && strings.TrimSpace(cfg.OTLPEndpoint) != "" {
		var err error
		otlpRelay, err = otlp.NewRelay(cfg.OTLPEndpoint)
		if err != nil {
			return nil, err
		}
		if cfg.OTLPClient != nil {
			otlpRelay.Client = cfg.OTLPClient
		}
	}

	streamSubjects := append([]string(nil), cfg.AllowedInternalSubjects...)
	streamSubjects = append(streamSubjects, cfg.AllowedStreamSubjects...)
	streamSPIFFE := append([]string(nil), cfg.AllowedInternalSPIFFEIDs...)
	streamSPIFFE = append(streamSPIFFE, cfg.AllowedStreamSPIFFEIDs...)

	stopping, stopWaits := context.WithCancel(context.Background())
	s := &Server{
		mode:          cfg.Mode,
		store:         cfg.Store,
		argoReleases:  cfg.ArgoReleases,
		objects:       cfg.Objects,
		actorVerifier: cfg.ActorVerifier,
		internalAuth:  &InternalAuth{Reviewer: cfg.TokenReviewer, Logger: logger},
		hub:           sse.NewHub(512),
		mcp:           newMCPBroker(cfg.MCPCallTimeout),
		otlpRelay:     otlpRelay,
		metrics:       m,
		maxBlobBytes:  maxBlob,
		logger:        logger,
		mux:           http.NewServeMux(),
		stopWaits:     stopWaits,
		stopping:      stopping.Done(),
	}

	internal := func(h http.HandlerFunc) http.Handler {
		return s.internalAuth.Require(cfg.AllowedInternalSubjects, cfg.AllowedInternalSPIFFEIDs, h)
	}
	streamAuth := func(h http.HandlerFunc) http.Handler {
		return s.internalAuth.Require(streamSubjects, streamSPIFFE, h)
	}

	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /readyz", s.handleReadyz)
	if cfg.MetricsHandler != nil {
		s.mux.Handle("GET /metrics", cfg.MetricsHandler)
	}

	// Internal control-plane API.
	s.mux.Handle("POST /internal/v1/grants/reserve", internal(s.handleReserveGrant))
	s.mux.Handle("PUT /internal/v1/grants/{turn_id}/inputs/{name...}", internal(s.handleInternalPutInput))
	s.mux.Handle("GET /internal/v1/grants/{turn_id}/inputs/{name...}", internal(s.handleInternalGetInput))
	s.mux.Handle("POST /internal/v1/grants/{turn_id}/activate", internal(s.handleActivateGrant))
	s.mux.Handle("POST /internal/v1/grants/{turn_id}/revoke", internal(s.handleRevokeGrant))
	s.mux.Handle("POST /internal/v1/grants/{turn_id}/abort", internal(s.handleAbortGrantTurn))
	s.mux.Handle("GET /internal/v1/grants", internal(s.handleListGrants))
	s.mux.Handle("GET /internal/v1/grants/{turn_id}", internal(s.handleGetGrant))
	s.mux.Handle("GET /internal/v1/grants/{turn_id}/wait", internal(s.handleWaitGrant))
	s.mux.Handle("GET /internal/v1/turns/{turn_id}/blobs/{name...}", internal(s.handleInternalGetBlob))
	s.mux.Handle("PUT /internal/v1/turns/{turn_id}/blobs/{name...}", internal(s.handleInternalPutBlob))
	s.mux.Handle("GET /v1/turns/{turn_id}/stream", streamAuth(s.handleTurnStream))

	// Review admission, candidate_review_v1, and shadow-diff API: strictly standard mode only.
	if s.mode == ModeStandard {
		s.registerOutcomeRoutes(func(h http.HandlerFunc) http.Handler { return auth.RefuseActors(logger, internal(h)) })
		s.mux.Handle("POST /internal/v1/review/admission/acquire", internal(s.handleReviewAdmissionAcquire))
		s.mux.Handle("POST /internal/v1/review/admission/wait", internal(s.handleReviewAdmissionWait))
		s.mux.Handle("POST /internal/v1/review/admission/{admission_id}/release", internal(s.handleReviewAdmissionRelease))
		s.mux.Handle("POST /internal/v1/review/admission/{admission_id}/cancel", internal(s.handleReviewAdmissionCancel))
		s.mux.Handle("PUT /internal/v1/review/candidates/{basis_hash}", internal(s.handlePutReviewCandidate))
		s.mux.Handle("GET /internal/v1/review/candidates/{basis_hash}", internal(s.handleGetReviewCandidate))
		s.mux.Handle("POST /internal/v1/review/shadow-diffs", internal(s.handleRecordReviewShadowDiff))
		s.mux.Handle("GET /internal/v1/review/shadow-diffs", internal(s.handleListReviewShadowDiffs))

		// candidate_ci_v1 of the trusted CI runner (RFC 5, REV-1).
		ciReaders := slices.Concat(cfg.AllowedInternalSubjects, cfg.CIReaderSubjects)
		s.mux.Handle("POST /internal/v1/ci-attestations", auth.RefuseActors(logger,
			s.internalAuth.Require(cfg.CIAttesterSubjects, nil, http.HandlerFunc(s.handlePutCIAttestation))))
		s.mux.Handle("GET /internal/v1/ci-attestations", auth.RefuseActors(logger,
			s.internalAuth.Require(ciReaders, cfg.AllowedInternalSPIFFEIDs, http.HandlerFunc(s.handleGetCIAttestation))))
		s.mux.Handle("GET /v1/ci-attestations", s.requireCIReaderActor(cfg.CIReaderAtespaces, http.HandlerFunc(s.handleGetCIAttestation)))

		// Work-item stop_generation fencing and external_write_intent API (HOME-138-1).
		s.mux.Handle("POST /internal/v1/work-items/{key}/stop", internal(s.handleStopWorkItem))
		s.mux.Handle("POST /internal/v1/work-items/{key}/intents/reserve", internal(s.handleReserveWriteIntent))
		s.mux.Handle("POST /internal/v1/work-items/{key}/intents/{intent_id}/settle", internal(s.handleSettleWriteIntent))
		s.mux.Handle("GET /internal/v1/work-items/{key}", internal(s.handleGetWorkItemState))

		storyboard := func(h http.HandlerFunc) http.Handler {
			return auth.RefuseActors(logger, s.internalAuth.Require(cfg.StoryboardReaderSubjects, nil, h))
		}
		s.mux.Handle("GET /internal/v1/storyboard/experiments", storyboard(s.handleListExperiments))
		s.mux.Handle("GET /internal/v1/storyboard/experiments/{exp_id}/{name}", storyboard(s.handleStoryboardExperiment))

		// The ledger of an experiment (RFC 4 section 6).
		s.mux.Handle("GET /internal/v1/experiments/{exp_id}/{name}", internal(s.handleGetExperimentObject))
		s.mux.Handle("PUT /internal/v1/experiments/{exp_id}/{name}", internal(s.handlePutExperimentObject))
	}

	// Actor outbound API.
	s.mux.HandleFunc("GET /v1/assignment", s.handleActorAssignment)
	s.mux.HandleFunc("GET /v1/inputs/{name...}", s.handleActorGetInput)
	s.mux.HandleFunc("GET /v1/requests/wait", s.handleActorWaitRequest)
	s.mux.HandleFunc("POST /v1/progress", s.handleActorProgress)
	s.mux.HandleFunc("POST /v1/events", s.handleActorEvents)
	s.mux.HandleFunc("PUT /v1/blobs/{name...}", s.handleActorPutBlob)
	s.mux.HandleFunc("GET /v1/turns/{turn_id}/blobs/{name...}", s.handleActorGetBlob)
	s.mux.HandleFunc("POST /v1/commit", s.handleActorCommit)

	// MCP relay to T3 Code: strictly standard mode only.
	if s.mode == ModeStandard {
		s.mux.HandleFunc("POST /v1/mcp/call", s.handleActorMCPCall)
		s.mux.Handle("POST /internal/v1/turns/{turn_id}/mcp/responses/{call_id}", internal(s.handleInternalMCPResponse))
	}

	// Allowlisted OTLP relay: strictly standard mode only.
	if s.mode == ModeStandard && s.otlpRelay != nil {
		s.mux.HandleFunc("POST /v1/otel/traces", s.handleActorOTLPTraces)
	}

	return s, nil
}

// ServeHTTP dispatches requests to the HTTP mux.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) atespaceAllowed(atespace string) bool {
	if s.mode == ModeIntsec {
		return atespace == IntsecAtespace
	}
	return atespace != "" && atespace != IntsecAtespace
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n"))
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.store.DB.PingContext(ctx); err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "database_unavailable")
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n"))
}

// --- Internal Control API ---

// TurnAssignmentSpec holds actor execution parameters persisted on turn_grant
// and merged into GET /v1/assignment for turn-agent.
type TurnAssignmentSpec struct {
	CLI                string            `json:"cli,omitempty"`
	CLIVersion         string            `json:"cli_version,omitempty"`
	Model              string            `json:"model,omitempty"`
	ReasoningEffort    string            `json:"reasoning_effort,omitempty"`
	Prompt             string            `json:"prompt,omitempty"`
	Command            []string          `json:"command,omitempty"`
	BaseSHA            string            `json:"base_sha,omitempty"`
	SessionID          string            `json:"session_id,omitempty"`
	Resume             bool              `json:"resume,omitempty"`
	Interactive        bool              `json:"interactive,omitempty"`
	MaxLifetimeSeconds int               `json:"max_lifetime_seconds,omitempty"`
	MaxTurns           int               `json:"max_turns,omitempty"`
	ContextWindow      int               `json:"context_window,omitempty"`
	StaticConfigPath   string            `json:"static_config_path,omitempty"`
	Env                map[string]string `json:"env,omitempty"`
	TargetFiles        []string          `json:"target_files,omitempty"`
	T3MCP              bool              `json:"t3_mcp,omitempty"`
}

type reserveGrantRequest struct {
	TurnID           string              `json:"turn_id"`
	WorkflowID       string              `json:"workflow_id"`
	TurnSeq          int                 `json:"turn_seq"`
	Atespace         string              `json:"atespace"`
	PoolNamespace    string              `json:"pool_namespace"`
	PoolName         string              `json:"pool_name"`
	ActorName        string              `json:"actor_name"`
	Generation       int64               `json:"generation"`
	Role             string              `json:"role"`
	ModelAllowlist   []string            `json:"model_allowlist"`
	TaskPin          string              `json:"task_pin"`
	InputKeys        []store.InputRef    `json:"input_keys"`
	Assignment       *TurnAssignmentSpec `json:"assignment,omitempty"`
	OutputPrefix     string              `json:"output_prefix"`
	MaxConcurrency   int                 `json:"max_concurrency"`
	MaxSpendMicros   int64               `json:"max_spend_micros"`
	BudgetMicros     int64               `json:"budget_micros"`
	TTLSeconds       int64               `json:"ttl_seconds"`
	ExpiresInSeconds int64               `json:"expires_in_seconds"`
}

// maxGrantTTL is the longest life of a grant. Only the roles that stay parked
// between turns get more than a day.
func maxGrantTTL(role string) int64 {
	switch role {
	case "orchestrator", "factory_orchestrator", "perf_orchestrator":
		return MaxResidentGrantTTLSeconds
	}
	return MaxGrantTTLSeconds
}

func (s *Server) handleReserveGrant(w http.ResponseWriter, r *http.Request) {
	var req reserveGrantRequest
	if err := decodeStrictJSON(w, r, MaxReserveBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if !s.atespaceAllowed(req.Atespace) {
		writeJSONError(w, http.StatusForbidden, "atespace_forbidden")
		return
	}
	if strings.TrimSpace(req.WorkflowID) == "" {
		req.WorkflowID = req.TurnID
	}
	if strings.TrimSpace(req.OutputPrefix) == "" && strings.TrimSpace(req.TurnID) != "" {
		req.OutputPrefix = "turns/" + strings.Trim(req.TurnID, "/")
	}
	req.OutputPrefix = strings.Trim(req.OutputPrefix, "/")
	if err := validateRelativePath(req.OutputPrefix); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_output_prefix")
		return
	}
	seenInputs := make(map[string]bool, len(req.InputKeys))
	for i := range req.InputKeys {
		req.InputKeys[i].Name = strings.Trim(req.InputKeys[i].Name, "/")
		req.InputKeys[i].S3Key = strings.TrimLeft(req.InputKeys[i].S3Key, "/")
		if err := validateRelativePath(req.InputKeys[i].Name); err != nil || req.InputKeys[i].S3Key == "" {
			writeJSONError(w, http.StatusBadRequest, "invalid_input_keys")
			return
		}
		if seenInputs[req.InputKeys[i].Name] {
			writeJSONError(w, http.StatusBadRequest, "duplicate_input_name")
			return
		}
		seenInputs[req.InputKeys[i].Name] = true
	}
	ttl := req.TTLSeconds
	if ttl == 0 && req.ExpiresInSeconds != 0 {
		ttl = req.ExpiresInSeconds
	}
	if ttl == 0 {
		ttl = DefaultGrantTTLSeconds
	}
	if ttl < 0 || ttl > maxGrantTTL(req.Role) {
		writeJSONError(w, http.StatusBadRequest, "invalid_ttl")
		return
	}
	maxSpend := req.MaxSpendMicros
	if maxSpend == 0 && req.BudgetMicros != 0 {
		maxSpend = req.BudgetMicros
	}
	if req.MaxConcurrency < 0 || maxSpend < 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid_limits")
		return
	}
	if req.MaxConcurrency == 0 {
		req.MaxConcurrency = DefaultMaxConcurrency
	}
	if req.Generation == 0 {
		req.Generation = 1
	}

	assignmentRaw := json.RawMessage(`{}`)
	if req.Assignment != nil {
		encoded, err := json.Marshal(req.Assignment)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_assignment")
			return
		}
		assignmentRaw = encoded
	}

	grant, created, err := s.store.ReserveGrant(r.Context(), store.ReserveGrantParams{
		TurnID:         req.TurnID,
		WorkflowID:     req.WorkflowID,
		TurnSeq:        req.TurnSeq,
		Atespace:       req.Atespace,
		PoolNamespace:  req.PoolNamespace,
		PoolName:       req.PoolName,
		ActorName:      req.ActorName,
		Generation:     req.Generation,
		Role:           req.Role,
		ModelAllowlist: req.ModelAllowlist,
		TaskPin:        req.TaskPin,
		InputKeys:      req.InputKeys,
		Assignment:     assignmentRaw,
		OutputPrefix:   req.OutputPrefix,
		MaxConcurrency: req.MaxConcurrency,
		MaxSpendMicros: maxSpend,
		ExpiresAt:      time.Now().UTC().Add(time.Duration(ttl) * time.Second),
	})
	switch {
	case errors.Is(err, store.ErrInvalidInput):
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	case errors.Is(err, store.ErrConflict):
		writeJSONError(w, http.StatusConflict, "grant_conflict")
		return
	case err != nil:
		s.logger.Error("reserve grant failed", "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, grant)
}

type putInputResponse struct {
	Name      string `json:"name"`
	S3Key     string `json:"s3_key"`
	SHA256    string `json:"sha256"`
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
}

func (s *Server) handleInternalPutInput(w http.ResponseWriter, r *http.Request) {
	turnID := r.PathValue("turn_id")
	if err := validateRelativePath(turnID); err != nil || strings.Contains(turnID, "/") {
		writeJSONError(w, http.StatusBadRequest, "invalid_turn_id")
		return
	}
	name := r.PathValue("name")
	if err := validateRelativePath(name); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_input_name")
		return
	}
	grant, _, _, err := s.store.GetGrant(r.Context(), turnID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "grant_not_found")
		return
	case err != nil:
		s.logger.Error("put input lookup grant failed", "turn_id", turnID, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if !s.atespaceAllowed(grant.Atespace) {
		writeJSONError(w, http.StatusNotFound, "grant_not_found")
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, s.maxBlobBytes+1))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "read_body_failed")
		return
	}
	if int64(len(body)) > s.maxBlobBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "input_too_large")
		return
	}
	sum := sha256.Sum256(body)
	gotSHA := hex.EncodeToString(sum[:])
	if wantSHA := strings.TrimSpace(r.Header.Get("X-Content-SHA256")); wantSHA != "" {
		if !isValidSHA256(strings.ToLower(wantSHA)) {
			writeJSONError(w, http.StatusBadRequest, "invalid_content_sha256")
			return
		}
		if !strings.EqualFold(gotSHA, wantSHA) {
			writeJSONError(w, http.StatusBadRequest, "sha256_mismatch")
			return
		}
	}

	s3Key := "inputs/" + turnID + "/" + name
	ref := store.InputRef{
		Name:   name,
		S3Key:  s3Key,
		SHA256: gotSHA,
		Path:   "/v1/inputs/" + name,
	}
	contentType := r.Header.Get("Content-Type")
	_, created, err := s.store.AddInputKey(r.Context(), turnID, ref, func(ctx context.Context) error {
		return s.objects.Put(ctx, s3Key, body, contentType)
	})
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "grant_not_found")
		return
	case errors.Is(err, store.ErrConflict):
		writeJSONError(w, http.StatusConflict, "input_conflict")
		return
	case errors.Is(err, store.ErrInvalidInput):
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	case err != nil:
		s.logger.Error("put input failed", "turn_id", turnID, "name", name, "err", err)
		writeJSONError(w, http.StatusBadGateway, "input_upload_failed")
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, putInputResponse{
		Name:      ref.Name,
		S3Key:     ref.S3Key,
		SHA256:    ref.SHA256,
		Path:      ref.Path,
		SizeBytes: int64(len(body)),
	})
}

type activateGrantRequest struct {
	ActorUID  string `json:"actor_uid"`
	ActorName string `json:"actor_name,omitempty"`
}

func (s *Server) handleActivateGrant(w http.ResponseWriter, r *http.Request) {
	turnID := r.PathValue("turn_id")
	var req activateGrantRequest
	if err := decodeStrictJSON(w, r, 16<<10, &req); err != nil || strings.TrimSpace(req.ActorUID) == "" {
		writeJSONError(w, http.StatusBadRequest, "actor_uid_required")
		return
	}
	grant, err := s.store.ActivateGrantWithActor(r.Context(), turnID, req.ActorUID, strings.TrimSpace(req.ActorName))
	switch {
	case errors.Is(err, store.ErrInvalidInput):
		writeJSONError(w, http.StatusBadRequest, "actor_uid_required")
		return
	case errors.Is(err, store.ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "grant_not_found")
		return
	case errors.Is(err, store.ErrConflict):
		writeJSONError(w, http.StatusConflict, "grant_conflict")
		return
	case err != nil:
		s.logger.Error("activate grant failed", "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	writeJSON(w, http.StatusOK, grant)
}

func (s *Server) handleRevokeGrant(w http.ResponseWriter, r *http.Request) {
	turnID := r.PathValue("turn_id")
	grant, err := s.store.RevokeGrant(r.Context(), turnID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "grant_not_found")
		return
	case err != nil:
		s.logger.Error("revoke grant failed", "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	s.mcp.cancelTurn(turnID)
	s.hub.Close(turnID)
	writeJSON(w, http.StatusOK, grant)
}

type abortGrantTurnRequest struct {
	AbortGeneration int64 `json:"abort_generation"`
}

// handleAbortGrantTurn asks the resident actor of a grant to stop its current
// turn. The grant stays active, so the actor can take its next request.
func (s *Server) handleAbortGrantTurn(w http.ResponseWriter, r *http.Request) {
	turnID := r.PathValue("turn_id")
	var req abortGrantTurnRequest
	if err := decodeStrictJSON(w, r, MaxProgressBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	grant, err := s.store.AbortGrantTurn(r.Context(), turnID, req.AbortGeneration)
	switch {
	case errors.Is(err, store.ErrInvalidInput):
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
	case errors.Is(err, store.ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "grant_not_found")
	case errors.Is(err, store.ErrGrantInactive):
		writeJSONError(w, http.StatusConflict, "grant_inactive")
	case errors.Is(err, store.ErrConflict):
		writeJSONError(w, http.StatusConflict, "abort_generation_conflict")
	case err != nil:
		s.logger.Error("abort grant turn failed", "turn_id", turnID, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
	default:
		writeJSON(w, http.StatusOK, grant)
	}
}

type grantStatusResponse struct {
	Grant          store.Grant   `json:"grant"`
	Blobs          []store.Blob  `json:"blobs"`
	Commit         *store.Commit `json:"commit,omitempty"`
	Committed      bool          `json:"committed"`
	ManifestKey    string        `json:"manifest_key,omitempty"`
	ManifestSHA256 string        `json:"manifest_sha256,omitempty"`
	Outcome        string        `json:"outcome,omitempty"`
}

// handleListGrants returns the active grants of an atespace. With actor_name it
// returns the grant of that actor in any state, and with workflow_id only the
// grants of that workflow.
func (s *Server) handleListGrants(w http.ResponseWriter, r *http.Request) {
	atespace := strings.TrimSpace(r.URL.Query().Get("atespace"))
	if atespace == "" {
		writeJSONError(w, http.StatusBadRequest, "atespace_required")
		return
	}
	if !s.atespaceAllowed(atespace) {
		writeJSONError(w, http.StatusForbidden, "atespace_forbidden")
		return
	}
	grants, err := s.store.ListGrants(r.Context(), atespace, r.URL.Query().Get("actor_name"), r.URL.Query().Get("workflow_id"))
	if err != nil {
		s.logger.Error("list grants failed", "atespace", atespace, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"grants": grants})
}

func (s *Server) handleGetGrant(w http.ResponseWriter, r *http.Request) {
	if resp, ok := s.readGrantStatus(w, r); ok {
		writeJSON(w, http.StatusOK, resp)
	}
}

// readGrantStatus reads the grant that the path names. When this instance does
// not serve the grant, it writes the error and returns false.
func (s *Server) readGrantStatus(w http.ResponseWriter, r *http.Request) (grantStatusResponse, bool) {
	turnID := r.PathValue("turn_id")
	grant, blobs, commit, err := s.store.GetGrant(r.Context(), turnID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "grant_not_found")
		return grantStatusResponse{}, false
	case err != nil:
		s.logger.Error("get grant failed", "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return grantStatusResponse{}, false
	}
	if !s.atespaceAllowed(grant.Atespace) {
		writeJSONError(w, http.StatusNotFound, "grant_not_found")
		return grantStatusResponse{}, false
	}
	resp := grantStatusResponse{
		Grant:  grant,
		Blobs:  blobs,
		Commit: commit,
	}
	if commit != nil {
		resp.Committed = true
		resp.ManifestKey = strings.TrimRight(grant.OutputPrefix, "/") + "/manifest.json"
		resp.ManifestSHA256 = commit.ManifestSHA256
		resp.Outcome = outcomeFromManifest(commit.ManifestJSON)
	}
	return resp, true
}

func outcomeFromManifest(raw json.RawMessage) string {
	var m struct {
		Outcome  string `json:"outcome"`
		Status   string `json:"status"`
		ExitCode *int   `json:"exit_code"`
		TimedOut bool   `json:"timed_out"`
	}
	if err := json.Unmarshal(raw, &m); err == nil {
		if v := strings.TrimSpace(m.Outcome); v != "" {
			return v
		}
		if v := strings.TrimSpace(m.Status); v != "" {
			return v
		}
		if m.TimedOut {
			return "timed_out"
		}
		if m.ExitCode != nil && *m.ExitCode != 0 {
			return "failed"
		}
	}
	return "succeeded"
}

func (s *Server) handleInternalPutBlob(w http.ResponseWriter, r *http.Request) {
	turnID := r.PathValue("turn_id")
	if err := validateRelativePath(turnID); err != nil || strings.Contains(turnID, "/") {
		writeJSONError(w, http.StatusBadRequest, "invalid_turn_id")
		return
	}
	name := r.PathValue("name")
	if err := validateRelativePath(name); err != nil || name == "manifest.json" {
		writeJSONError(w, http.StatusBadRequest, "invalid_blob_name")
		return
	}
	grant, _, _, err := s.store.GetGrant(r.Context(), turnID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "grant_not_found")
		return
	case err != nil:
		s.logger.Error("internal put blob lookup grant failed", "turn_id", turnID, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if !s.atespaceAllowed(grant.Atespace) {
		writeJSONError(w, http.StatusNotFound, "grant_not_found")
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, s.maxBlobBytes+1))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "read_body_failed")
		return
	}
	if int64(len(body)) > s.maxBlobBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "blob_too_large")
		return
	}
	sum := sha256.Sum256(body)
	gotSHA := hex.EncodeToString(sum[:])
	if wantSHA := strings.TrimSpace(r.Header.Get("X-Content-SHA256")); wantSHA != "" {
		if !isValidSHA256(strings.ToLower(wantSHA)) {
			writeJSONError(w, http.StatusBadRequest, "invalid_content_sha256")
			return
		}
		if !strings.EqualFold(gotSHA, wantSHA) {
			writeJSONError(w, http.StatusBadRequest, "sha256_mismatch")
			return
		}
	}

	prefix := strings.TrimRight(grant.OutputPrefix, "/")
	if prefix == "" {
		prefix = "turns/" + turnID
	}
	s3Key := prefix + "/" + name
	contentType := r.Header.Get("Content-Type")
	blob, created, err := s.store.PutInternalBlob(r.Context(), turnID, name, s3Key, gotSHA, int64(len(body)), func(ctx context.Context) error {
		return s.objects.Put(ctx, s3Key, body, contentType)
	})
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "grant_not_found")
		return
	case errors.Is(err, store.ErrConflict):
		writeJSONError(w, http.StatusConflict, "blob_conflict")
		return
	case err != nil:
		s.logger.Error("internal put blob failed", "turn_id", turnID, "name", name, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}

	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, blob)
}

func (s *Server) handleInternalGetBlob(w http.ResponseWriter, r *http.Request) {
	s.serveBlob(w, r, r.PathValue("turn_id"))
}

// handleActorGetBlob returns a blob of the actor's own turn, also after its
// commit, so that the actor can verify what it uploaded. The grant selects the
// turn. The path must name the same turn.
func (s *Server) handleActorGetBlob(w http.ResponseWriter, r *http.Request) {
	_, grant, ok := s.authenticateActor(w, r, true)
	if !ok {
		return
	}
	if r.PathValue("turn_id") != grant.TurnID {
		s.metrics.ActorRejections.WithLabelValues(s.mode, "turn_forbidden").Inc()
		writeJSONError(w, http.StatusForbidden, "turn_forbidden")
		return
	}
	s.serveBlob(w, r, grant.TurnID)
}

// serveBlob returns the blob of the request path from a turn that the caller
// may read.
func (s *Server) serveBlob(w http.ResponseWriter, r *http.Request, turnID string) {
	name := r.PathValue("name")
	if err := validateRelativePath(name); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_blob_name")
		return
	}
	blob, err := s.store.GetBlob(r.Context(), turnID, name)
	switch {
	case errors.Is(err, store.ErrNotFound):
		if name == "manifest.json" {
			grant, _, commit, gErr := s.store.GetGrant(r.Context(), turnID)
			if errors.Is(gErr, store.ErrNotFound) || (gErr == nil && (!s.atespaceAllowed(grant.Atespace) || commit == nil)) {
				writeJSONError(w, http.StatusNotFound, "blob_not_found")
				return
			}
			if gErr != nil {
				s.logger.Error("get grant for manifest blob failed", "err", gErr)
				writeJSONError(w, http.StatusInternalServerError, "internal_error")
				return
			}
			manifestKey := strings.TrimRight(grant.OutputPrefix, "/") + "/manifest.json"
			data, oErr := s.objects.Get(r.Context(), manifestKey)
			if errors.Is(oErr, s3.ErrNotFound) {
				writeJSONError(w, http.StatusNotFound, "blob_not_found")
				return
			}
			if oErr != nil {
				s.logger.Error("s3 get manifest.json failed", "turn_id", turnID, "err", oErr)
				writeJSONError(w, http.StatusBadGateway, "storage_unavailable")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Content-SHA256", commit.ManifestSHA256)
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
			return
		}
		writeJSONError(w, http.StatusNotFound, "blob_not_found")
		return
	case err != nil:
		s.logger.Error("get blob metadata failed", "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	data, err := s.objects.Get(r.Context(), blob.S3Key)
	if errors.Is(err, s3.ErrNotFound) {
		writeJSONError(w, http.StatusNotFound, "blob_not_found")
		return
	}
	if err != nil {
		s.logger.Error("s3 get blob failed", "turn_id", turnID, "name", name, "err", err)
		writeJSONError(w, http.StatusBadGateway, "storage_unavailable")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-SHA256", blob.SHA256)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handleTurnStream(w http.ResponseWriter, r *http.Request) {
	turnID := r.PathValue("turn_id")
	grant, _, _, err := s.store.GetGrant(r.Context(), turnID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "grant_not_found")
		return
	case err != nil:
		s.logger.Error("stream lookup grant failed", "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if !s.atespaceAllowed(grant.Atespace) {
		writeJSONError(w, http.StatusNotFound, "grant_not_found")
		return
	}

	var lastID int64
	if raw := strings.TrimSpace(r.Header.Get("Last-Event-ID")); raw != "" {
		if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil && parsed > 0 {
			lastID = parsed
		}
	}

	replay, ch, unsub := s.hub.Subscribe(turnID, lastID)
	defer unsub()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	_ = rc.Flush()

	writeEvent := func(ev sse.Event) error {
		body, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.ID, ev.Type, body); err != nil {
			return err
		}
		return rc.Flush()
	}

	for _, ev := range replay {
		if err := writeEvent(ev); err != nil {
			return
		}
		if ev.Type == "done" {
			return
		}
	}
	if ch == nil {
		return
	}

	ticker := time.NewTicker(sseKeepaliveInterval)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			if _, err := io.WriteString(w, ": keepalive\n\n"); err != nil {
				return
			}
			_ = rc.Flush()
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if err := writeEvent(ev); err != nil {
				return
			}
			if ev.Type == "done" {
				return
			}
		}
	}
}

// --- Actor Outbound API ---

// verifyActor checks the actor JWT and its atespace. It does not look for a grant.
func (s *Server) verifyActor(w http.ResponseWriter, r *http.Request) (actorjwt.Identity, bool) {
	raw, ok := auth.BearerToken(r)
	if !ok {
		s.metrics.ActorRejections.WithLabelValues(s.mode, actorjwt.ReasonMalformed).Inc()
		writeJSONError(w, http.StatusUnauthorized, "actor_unauthenticated")
		return actorjwt.Identity{}, false
	}
	id, err := s.actorVerifier.Verify(r.Context(), raw)
	if err != nil {
		reason := "error"
		var jwtErr *actorjwt.Error
		if errors.As(err, &jwtErr) {
			reason = jwtErr.Reason
		}
		s.metrics.ActorRejections.WithLabelValues(s.mode, reason).Inc()
		// Without a key set no token can be checked, so this is no refusal.
		if reason == actorjwt.ReasonKeysUnavailable {
			w.Header().Set("Retry-After", "30")
			writeJSONError(w, http.StatusServiceUnavailable, "actor_keys_unavailable")
			return actorjwt.Identity{}, false
		}
		writeJSONError(w, http.StatusUnauthorized, "actor_unauthenticated")
		return actorjwt.Identity{}, false
	}
	// Fail closed on empty ActorUID regardless of ActorVerifier options.
	if strings.TrimSpace(id.ActorUID) == "" {
		s.metrics.ActorRejections.WithLabelValues(s.mode, "missing_actor_uid").Inc()
		writeJSONError(w, http.StatusUnauthorized, "actor_uid_required")
		return actorjwt.Identity{}, false
	}
	if !s.atespaceAllowed(id.Atespace) {
		s.metrics.ActorRejections.WithLabelValues(s.mode, "atespace_forbidden").Inc()
		writeJSONError(w, http.StatusForbidden, "atespace_forbidden")
		return actorjwt.Identity{}, false
	}
	return id, true
}

func (s *Server) authenticateActor(w http.ResponseWriter, r *http.Request, allowCommitted bool) (actorjwt.Identity, store.Grant, bool) {
	id, ok := s.verifyActor(w, r)
	if !ok {
		return actorjwt.Identity{}, store.Grant{}, false
	}

	grant, err := s.store.LookupActorGrant(r.Context(), id.Atespace, id.ActorUID, id.ActorName)
	if errors.Is(err, store.ErrNotFound) {
		s.metrics.ActorRejections.WithLabelValues(s.mode, "grant_not_found").Inc()
		writeJSONError(w, http.StatusForbidden, "grant_not_found")
		return actorjwt.Identity{}, store.Grant{}, false
	}
	if err != nil {
		s.logger.Error("lookup actor grant failed", "err", err)
		writeJSONError(w, http.StatusServiceUnavailable, "grant_lookup_unavailable")
		return actorjwt.Identity{}, store.Grant{}, false
	}

	if grant.RevokedAt != nil || grant.State == "revoked" {
		s.metrics.ActorRejections.WithLabelValues(s.mode, "grant_revoked").Inc()
		writeJSONError(w, http.StatusForbidden, "grant_revoked")
		return actorjwt.Identity{}, store.Grant{}, false
	}
	if !grant.ExpiresAt.After(time.Now()) || grant.State == "expired" {
		s.metrics.ActorRejections.WithLabelValues(s.mode, "grant_expired").Inc()
		writeJSONError(w, http.StatusForbidden, "grant_expired")
		return actorjwt.Identity{}, store.Grant{}, false
	}
	if grant.State == "committed" && allowCommitted {
		return id, grant, true
	}
	if grant.State != "active" {
		s.metrics.ActorRejections.WithLabelValues(s.mode, "grant_inactive").Inc()
		writeJSONError(w, http.StatusForbidden, "grant_inactive")
		return actorjwt.Identity{}, store.Grant{}, false
	}
	return id, grant, true
}

type assignmentInput struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256,omitempty"`
	Path   string `json:"path"`
}

type assignmentResponse struct {
	TurnID             string            `json:"turn_id"`
	WorkflowID         string            `json:"workflow_id"`
	TurnSeq            int               `json:"turn_seq"`
	Atespace           string            `json:"atespace"`
	ActorName          string            `json:"actor_name"`
	ActorUID           string            `json:"actor_uid"`
	Role               string            `json:"role"`
	ModelAllowlist     []string          `json:"model_allowlist"`
	TaskPin            string            `json:"task_pin"`
	OutputPrefix       string            `json:"output_prefix"`
	ExpiresAt          time.Time         `json:"expires_at"`
	Inputs             []assignmentInput `json:"inputs"`
	CLI                string            `json:"cli,omitempty"`
	CLIVersion         string            `json:"cli_version,omitempty"`
	Model              string            `json:"model,omitempty"`
	ReasoningEffort    string            `json:"reasoning_effort,omitempty"`
	Prompt             string            `json:"prompt,omitempty"`
	Command            []string          `json:"command,omitempty"`
	BaseSHA            string            `json:"base_sha,omitempty"`
	SessionID          string            `json:"session_id,omitempty"`
	Resume             bool              `json:"resume,omitempty"`
	Interactive        bool              `json:"interactive,omitempty"`
	MaxLifetimeSeconds int               `json:"max_lifetime_seconds,omitempty"`
	MaxTurns           int               `json:"max_turns,omitempty"`
	ContextWindow      int               `json:"context_window,omitempty"`
	StaticConfigPath   string            `json:"static_config_path,omitempty"`
	Env                map[string]string `json:"env,omitempty"`
	TargetFiles        []string          `json:"target_files,omitempty"`
	T3MCP              bool              `json:"t3_mcp,omitempty"`
	AbortGeneration    int64             `json:"abort_generation,omitempty"`
}

func (s *Server) handleActorAssignment(w http.ResponseWriter, r *http.Request) {
	_, grant, ok := s.authenticateActor(w, r, false)
	if !ok {
		return
	}
	inputs := make([]assignmentInput, 0, len(grant.InputKeys))
	for _, in := range grant.InputKeys {
		path := in.Path
		if path == "" {
			path = "/v1/inputs/" + in.Name
		}
		inputs = append(inputs, assignmentInput{
			Name:   in.Name,
			SHA256: in.SHA256,
			Path:   path,
		})
	}
	var spec TurnAssignmentSpec
	if len(grant.Assignment) > 0 {
		_ = json.Unmarshal(grant.Assignment, &spec)
	}
	writeJSON(w, http.StatusOK, assignmentResponse{
		TurnID:             grant.TurnID,
		WorkflowID:         grant.WorkflowID,
		TurnSeq:            grant.TurnSeq,
		Atespace:           grant.Atespace,
		ActorName:          grant.ActorName,
		ActorUID:           grant.ActorUID,
		Role:               grant.Role,
		ModelAllowlist:     grant.ModelAllowlist,
		TaskPin:            grant.TaskPin,
		OutputPrefix:       grant.OutputPrefix,
		ExpiresAt:          grant.ExpiresAt,
		Inputs:             inputs,
		CLI:                spec.CLI,
		CLIVersion:         spec.CLIVersion,
		Model:              spec.Model,
		ReasoningEffort:    spec.ReasoningEffort,
		Prompt:             spec.Prompt,
		Command:            spec.Command,
		BaseSHA:            spec.BaseSHA,
		SessionID:          spec.SessionID,
		Resume:             spec.Resume,
		Interactive:        spec.Interactive,
		MaxLifetimeSeconds: spec.MaxLifetimeSeconds,
		MaxTurns:           spec.MaxTurns,
		ContextWindow:      spec.ContextWindow,
		StaticConfigPath:   spec.StaticConfigPath,
		Env:                spec.Env,
		TargetFiles:        spec.TargetFiles,
		T3MCP:              spec.T3MCP,
		AbortGeneration:    grant.AbortGeneration,
	})
}

func (s *Server) handleActorGetInput(w http.ResponseWriter, r *http.Request) {
	_, grant, ok := s.authenticateActor(w, r, false)
	if !ok {
		return
	}
	s.serveInput(w, r, grant)
}

// handleInternalGetInput returns a staged input, such as prompt.md, also after
// the turn ended.
func (s *Server) handleInternalGetInput(w http.ResponseWriter, r *http.Request) {
	turnID := r.PathValue("turn_id")
	grant, _, _, err := s.store.GetGrant(r.Context(), turnID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.logger.Error("get input lookup grant failed", "turn_id", turnID, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err != nil || !s.atespaceAllowed(grant.Atespace) {
		writeJSONError(w, http.StatusNotFound, "grant_not_found")
		return
	}
	s.serveInput(w, r, grant)
}

// serveInput returns the input of the request path if the grant lists it.
func (s *Server) serveInput(w http.ResponseWriter, r *http.Request, grant store.Grant) {
	name := r.PathValue("name")
	if err := validateRelativePath(name); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_input_name")
		return
	}
	var match *store.InputRef
	for i := range grant.InputKeys {
		if grant.InputKeys[i].Name == name {
			match = &grant.InputKeys[i]
			break
		}
	}
	if match == nil {
		writeJSONError(w, http.StatusForbidden, "input_not_allowed")
		return
	}
	data, err := s.objects.Get(r.Context(), match.S3Key)
	if errors.Is(err, s3.ErrNotFound) {
		writeJSONError(w, http.StatusNotFound, "input_not_found")
		return
	}
	if err != nil {
		s.logger.Error("s3 get input failed", "turn_id", grant.TurnID, "name", name, "err", err)
		writeJSONError(w, http.StatusBadGateway, "storage_unavailable")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	if match.SHA256 != "" {
		w.Header().Set("X-Content-SHA256", match.SHA256)
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

type progressRequest struct {
	TurnID    string `json:"turn_id,omitempty"`
	Status    string `json:"status,omitempty"`
	Phase     string `json:"phase,omitempty"`
	Message   string `json:"message,omitempty"`
	Step      string `json:"step,omitempty"`
	Timestamp string `json:"timestamp,omitempty"`
}

// progressResponse carries the abort generation of the grant of the caller, so
// that a resident turn-agent stops a turn that the control plane aborted.
type progressResponse struct {
	Status          string `json:"status"`
	AbortGeneration int64  `json:"abort_generation"`
}

func (s *Server) handleActorProgress(w http.ResponseWriter, r *http.Request) {
	_, grant, ok := s.authenticateActor(w, r, false)
	if !ok {
		return
	}
	var req progressRequest
	if err := decodeStrictJSON(w, r, MaxProgressBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if req.TurnID != "" && req.TurnID != grant.TurnID {
		writeJSONError(w, http.StatusBadRequest, "turn_id_mismatch")
		return
	}
	status := strings.TrimSpace(req.Status)
	if status == "" {
		status = strings.TrimSpace(req.Phase)
	}
	if status == "" {
		status = "heartbeat"
	}
	if len(status) > maxProgressStatusLen {
		status = status[:maxProgressStatusLen]
	}
	abortGeneration, err := s.store.RecordProgress(r.Context(), grant.TurnID, status)
	if errors.Is(err, store.ErrGrantInactive) {
		writeJSONError(w, http.StatusForbidden, "grant_inactive")
		return
	}
	if err != nil {
		s.logger.Error("record progress failed", "turn_id", grant.TurnID, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	writeJSON(w, http.StatusOK, progressResponse{Status: "ok", AbortGeneration: abortGeneration})
}

type eventRequest struct {
	TurnID    string          `json:"turn_id,omitempty"`
	Type      string          `json:"type"`
	Seq       int64           `json:"seq,omitempty"`
	Timestamp string          `json:"timestamp,omitempty"`
	Text      string          `json:"text,omitempty"`
	ToolName  string          `json:"tool_name,omitempty"`
	ToolID    string          `json:"tool_id,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

func (s *Server) handleActorEvents(w http.ResponseWriter, r *http.Request) {
	_, grant, ok := s.authenticateActor(w, r, false)
	if !ok {
		return
	}
	var req eventRequest
	if err := decodeStrictJSON(w, r, MaxEventBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if req.TurnID != "" && req.TurnID != grant.TurnID {
		writeJSONError(w, http.StatusBadRequest, "turn_id_mismatch")
		return
	}
	// Only POST /v1/mcp/call publishes mcp_request, after it checks t3_mcp.
	if !sse.AllowedEventTypes[req.Type] || req.Type == mcpRequestEvent {
		writeJSONError(w, http.StatusBadRequest, "invalid_event_type")
		return
	}
	var ts time.Time
	if rawTS := strings.TrimSpace(req.Timestamp); rawTS != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, rawTS); err == nil {
			ts = parsed
		}
	}
	ev := s.hub.PublishEvent(sse.Event{
		TurnID:    grant.TurnID,
		Type:      req.Type,
		Seq:       req.Seq,
		Text:      req.Text,
		ToolName:  req.ToolName,
		ToolID:    req.ToolID,
		Payload:   req.Payload,
		Timestamp: ts,
	})
	s.metrics.Events.WithLabelValues(s.mode, req.Type).Inc()
	writeJSON(w, http.StatusOK, map[string]any{"event_id": ev.ID, "type": ev.Type})
}

func (s *Server) handleActorPutBlob(w http.ResponseWriter, r *http.Request) {
	_, grant, ok := s.authenticateActor(w, r, true)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if err := validateRelativePath(name); err != nil || name == "manifest.json" {
		writeJSONError(w, http.StatusBadRequest, "invalid_blob_name")
		return
	}
	wantSHA := strings.TrimSpace(r.Header.Get("X-Content-SHA256"))
	if !isValidSHA256(wantSHA) {
		writeJSONError(w, http.StatusBadRequest, "invalid_content_sha256")
		return
	}
	limit := s.maxBlobBytes
	if name == "untracked.tar.gz" && limit > MaxUntrackedTarGzBytes {
		limit = MaxUntrackedTarGzBytes
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "read_body_failed")
		return
	}
	if int64(len(body)) > limit {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "blob_too_large")
		return
	}
	sum := sha256.Sum256(body)
	gotSHA := hex.EncodeToString(sum[:])
	if gotSHA != wantSHA {
		s.metrics.BlobUploads.WithLabelValues(s.mode, "sha256_mismatch").Inc()
		writeJSONError(w, http.StatusBadRequest, "sha256_mismatch")
		return
	}

	s3Key := strings.TrimRight(grant.OutputPrefix, "/") + "/" + name
	contentType := r.Header.Get("Content-Type")
	blob, created, err := s.store.PutBlob(r.Context(), grant.TurnID, name, s3Key, gotSHA, int64(len(body)), func(ctx context.Context) error {
		return s.objects.Put(ctx, s3Key, body, contentType)
	})
	switch {
	case errors.Is(err, store.ErrConflict):
		s.metrics.BlobUploads.WithLabelValues(s.mode, "conflict").Inc()
		writeJSONError(w, http.StatusConflict, "blob_conflict")
		return
	case errors.Is(err, store.ErrGrantInactive):
		s.metrics.BlobUploads.WithLabelValues(s.mode, "inactive").Inc()
		writeJSONError(w, http.StatusForbidden, "grant_inactive")
		return
	case err != nil:
		s.metrics.BlobUploads.WithLabelValues(s.mode, "error").Inc()
		s.logger.Error("put blob failed", "turn_id", grant.TurnID, "name", name, "err", err)
		writeJSONError(w, http.StatusBadGateway, "blob_upload_failed")
		return
	}
	if created {
		s.metrics.BlobUploads.WithLabelValues(s.mode, "created").Inc()
		writeJSON(w, http.StatusCreated, blob)
		return
	}
	s.metrics.BlobUploads.WithLabelValues(s.mode, "idempotent").Inc()
	writeJSON(w, http.StatusOK, blob)
}

type commitArtifactRef struct {
	Name      string `json:"name"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
	Size      int64  `json:"size,omitempty"`
}

type commitManifest struct {
	TurnID    string                  `json:"turn_id,omitempty"`
	Blobs     []store.ManifestBlobRef `json:"blobs"`
	Artifacts []commitArtifactRef     `json:"artifacts"`
}

func (s *Server) handleActorCommit(w http.ResponseWriter, r *http.Request) {
	_, grant, ok := s.authenticateActor(w, r, true)
	if !ok {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, MaxManifestBytes+1))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "read_body_failed")
		return
	}
	if int64(len(raw)) > MaxManifestBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "manifest_too_large")
		return
	}
	var manifest commitManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_manifest")
		return
	}
	if manifest.TurnID != "" && manifest.TurnID != grant.TurnID {
		writeJSONError(w, http.StatusBadRequest, "turn_id_mismatch")
		return
	}
	requiredBlobs := manifest.Blobs
	if len(requiredBlobs) == 0 && len(manifest.Artifacts) > 0 {
		requiredBlobs = make([]store.ManifestBlobRef, 0, len(manifest.Artifacts))
		for _, a := range manifest.Artifacts {
			size := a.SizeBytes
			if size == 0 {
				size = a.Size
			}
			requiredBlobs = append(requiredBlobs, store.ManifestBlobRef{
				Name:      a.Name,
				SHA256:    a.SHA256,
				SizeBytes: size,
			})
		}
	}
	for _, ref := range requiredBlobs {
		if err := validateRelativePath(ref.Name); err != nil || !isValidSHA256(strings.ToLower(ref.SHA256)) {
			writeJSONError(w, http.StatusBadRequest, "invalid_manifest_blob")
			return
		}
	}

	sum := sha256.Sum256(raw)
	manifestSHA := hex.EncodeToString(sum[:])
	manifestKey := strings.TrimRight(grant.OutputPrefix, "/") + "/manifest.json"

	commit, created, err := s.store.CommitTurn(r.Context(), grant.TurnID, manifestSHA, raw, requiredBlobs, func(ctx context.Context) error {
		return s.objects.Put(ctx, manifestKey, raw, "application/json")
	})
	switch {
	case errors.Is(err, store.ErrMissingBlob):
		s.metrics.Commits.WithLabelValues(s.mode, "missing_blob").Inc()
		writeJSONError(w, http.StatusBadRequest, "missing_blob")
		return
	case errors.Is(err, store.ErrConflict):
		s.metrics.Commits.WithLabelValues(s.mode, "conflict").Inc()
		writeJSONError(w, http.StatusConflict, "commit_conflict")
		return
	case errors.Is(err, store.ErrGrantInactive):
		s.metrics.Commits.WithLabelValues(s.mode, "inactive").Inc()
		writeJSONError(w, http.StatusForbidden, "grant_inactive")
		return
	case err != nil:
		s.metrics.Commits.WithLabelValues(s.mode, "error").Inc()
		s.logger.Error("commit turn failed", "turn_id", grant.TurnID, "err", err)
		writeJSONError(w, http.StatusBadGateway, "commit_failed")
		return
	}
	if created {
		s.metrics.Commits.WithLabelValues(s.mode, "committed").Inc()
	} else {
		s.metrics.Commits.WithLabelValues(s.mode, "idempotent").Inc()
	}
	writeJSON(w, http.StatusOK, commit)
}

func (s *Server) handleActorOTLPTraces(w http.ResponseWriter, r *http.Request) {
	if s.mode == ModeIntsec || s.otlpRelay == nil {
		writeJSONError(w, http.StatusNotFound, "not_found")
		return
	}
	_, grant, ok := s.authenticateActor(w, r, false)
	if !ok {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, otlp.MaxPayloadBytes+1))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "read_body_failed")
		return
	}
	if int64(len(raw)) > otlp.MaxPayloadBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "payload_too_large")
		return
	}
	count, err := s.otlpRelay.Forward(r.Context(), raw, grant.TurnID, grant.WorkflowID, grant.Role)
	if err != nil {
		s.metrics.OTLPSpans.WithLabelValues("error").Inc()
		writeJSONError(w, http.StatusBadGateway, "otlp_relay_failed")
		return
	}
	if count > 0 {
		s.metrics.OTLPSpans.WithLabelValues("relayed").Add(float64(count))
	}
	writeJSON(w, http.StatusOK, map[string]int{"relayed_spans": count})
}

// --- Helpers ---

func validateRelativePath(p string) error {
	if p == "" || len(p) > maxRelativePathLen {
		return errors.New("invalid path length")
	}
	if strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") || strings.Contains(p, "\\") || strings.ContainsRune(p, 0) {
		return errors.New("invalid path characters")
	}
	segments := strings.Split(p, "/")
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return errors.New("invalid path segment")
		}
		for i := 0; i < len(seg); i++ {
			ch := seg[i]
			valid := ('a' <= ch && ch <= 'z') || ('A' <= ch && ch <= 'Z') || ('0' <= ch && ch <= '9') ||
				ch == '.' || ch == '_' || ch == '-'
			if !valid {
				return errors.New("invalid character in path")
			}
		}
	}
	return nil
}

func isValidSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < 64; i++ {
		ch := s[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
			return false
		}
	}
	return true
}

func decodeStrictJSON(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"factory_error": code})
}
