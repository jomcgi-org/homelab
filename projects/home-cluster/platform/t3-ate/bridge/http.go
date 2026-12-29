package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/ate"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

var _ AteController = (*ate.Client)(nil)

const (
	maxControlBodyBytes = 64 << 10 // 64 KiB for JSON control requests
	maxTurnBodyBytes    = 10 << 20 // 10 MiB for turn requests with inline images
	maxMCPBodyBytes     = protocol.MaxMCPResponseBytes
)

// sseKeepaliveInterval controls how often SSE comment keepalives are flushed.
// Overridable in tests.
var sseKeepaliveInterval = 20 * time.Second

// HealthHandler returns an http.Handler serving only /healthz and /readyz.
// Used for the TCP probe listener when --api-unix-only=true.
func HealthHandler() http.Handler {
	mux := http.NewServeMux()
	registerHealthRoutes(mux)
	return mux
}

func registerHealthRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
	})
}

// Handler builds the full bridge HTTP/SSE API handler over svc without
// additional HTTP authentication (for local Unix-socket deployments).
func Handler(svc *Service) http.Handler {
	return HandlerWithAuth(svc, nil)
}

// HandlerWithAuth builds the full bridge HTTP/SSE API handler over svc,
// wrapping all non-health routes with auth when non-nil.
func HandlerWithAuth(svc *Service, auth Authenticator) http.Handler {
	mux := http.NewServeMux()
	registerHealthRoutes(mux)

	mux.HandleFunc("GET /v1/agents", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, svc.AgentsWithContext(r.Context()))
	})

	mux.HandleFunc("GET /v1/threads", func(w http.ResponseWriter, r *http.Request) {
		filter := r.URL.Query().Get("agent")
		if filter == "" {
			filter = r.URL.Query().Get("agentId")
		}
		inc := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("includeDelegated")))
		includeDelegated := inc == "true" || inc == "1"
		resp, err := svc.ListThreadsWithOptions(r.Context(), filter, includeDelegated)
		if err != nil {
			writeServiceError(svc.logger, w, err)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("POST /v1/threads", func(w http.ResponseWriter, r *http.Request) {
		var req protocol.CreateThreadRequest
		if err := decodeJSONBody(w, r, maxControlBodyBytes, true, &req); err != nil {
			writeDecodeError(w, err)
			return
		}
		detail, err := svc.CreateThread(r.Context(), req)
		if err != nil {
			writeServiceError(svc.logger, w, err)
			return
		}
		writeJSON(w, http.StatusCreated, detail)
	})

	mux.HandleFunc("GET /v1/threads/{id}", func(w http.ResponseWriter, r *http.Request) {
		detail, err := svc.GetThread(r.Context(), r.PathValue("id"))
		if err != nil {
			writeServiceError(svc.logger, w, err)
			return
		}
		writeJSON(w, http.StatusOK, detail)
	})

	mux.HandleFunc("GET /v1/threads/{id}/history", func(w http.ResponseWriter, r *http.Request) {
		hist, err := svc.GetHistory(r.Context(), r.PathValue("id"))
		if err != nil {
			writeServiceError(svc.logger, w, err)
			return
		}
		writeJSON(w, http.StatusOK, hist)
	})

	mux.HandleFunc("GET /v1/threads/{id}/watch", func(w http.ResponseWriter, r *http.Request) {
		prepared, err := svc.prepareWatch(r.Context(), r.PathValue("id"))
		if err != nil {
			writeServiceError(svc.logger, w, err)
			return
		}
		serveSSEStream(w, r, svc.logger, prepared.thread.ID, "watch", func(emit func(protocol.TurnEvent) error) error {
			return svc.executeWatch(r.Context(), prepared, emit)
		})
	})

	mux.HandleFunc("POST /v1/threads/{id}/turns", func(w http.ResponseWriter, r *http.Request) {
		var req protocol.TurnRequest
		if err := decodeJSONBody(w, r, maxTurnBodyBytes, false, &req); err != nil {
			writeDecodeError(w, err)
			return
		}

		// Validate session, authorized registry, gone state, and input before
		// committing SSE response headers so rejection produces a clean HTTP status code.
		prepared, err := svc.prepareTurn(r.Context(), r.PathValue("id"), req)
		if err != nil {
			writeServiceError(svc.logger, w, err)
			return
		}

		serveSSEStream(w, r, svc.logger, prepared.thread.ID, "turn", func(emit func(protocol.TurnEvent) error) error {
			return svc.executeTurn(r.Context(), prepared, emit)
		})
	})

	mux.HandleFunc("POST /v1/threads/{id}/turns/{turnId}/mcp/responses/{callId}", func(w http.ResponseWriter, r *http.Request) {
		var resp protocol.MCPCallResponse
		if err := decodeJSONBody(w, r, maxMCPBodyBytes, false, &resp); err != nil {
			writeDecodeError(w, err)
			return
		}
		if err := svc.RespondMCP(r.Context(), r.PathValue("id"), r.PathValue("turnId"), r.PathValue("callId"), resp); err != nil {
			writeServiceError(svc.logger, w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"callId": r.PathValue("callId"), "status": "delivered"})
	})

	mux.HandleFunc("POST /v1/threads/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		var req protocol.CancelRequest
		if err := decodeJSONBody(w, r, maxControlBodyBytes, true, &req); err != nil {
			writeDecodeError(w, err)
			return
		}
		resp, err := svc.CancelTurn(r.Context(), r.PathValue("id"), req.TaskID)
		if err != nil {
			writeServiceError(svc.logger, w, err)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("POST /v1/threads/{id}/suspend", func(w http.ResponseWriter, r *http.Request) {
		var req protocol.SuspendRequest
		if err := decodeJSONBody(w, r, maxControlBodyBytes, true, &req); err != nil {
			writeDecodeError(w, err)
			return
		}
		resp, err := svc.SuspendThread(r.Context(), r.PathValue("id"), req.Mode)
		if err != nil {
			writeServiceError(svc.logger, w, err)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("POST /v1/threads/{id}/revert", func(w http.ResponseWriter, r *http.Request) {
		resp, err := svc.RevertThread(r.Context(), r.PathValue("id"))
		if err != nil {
			writeServiceError(svc.logger, w, err)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("DELETE /v1/threads/{id}", func(w http.ResponseWriter, r *http.Request) {
		q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("force")))
		force := q == "true" || q == "1"
		resp, err := svc.DeleteThread(r.Context(), r.PathValue("id"), force)
		if err != nil {
			writeServiceError(svc.logger, w, err)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("POST /v1/actors/{atespace}/{name}/message", svc.message)

	mux.HandleFunc("GET /v1/actors", func(w http.ResponseWriter, r *http.Request) {
		atespace := r.URL.Query().Get("atespace")
		resp, err := svc.ListActors(r.Context(), atespace)
		if err != nil {
			writeServiceError(svc.logger, w, err)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("GET /v1/actors/{atespace}/{name}", func(w http.ResponseWriter, r *http.Request) {
		resp, err := svc.GetActorDetail(r.Context(), r.PathValue("atespace"), r.PathValue("name"))
		if err != nil {
			writeServiceError(svc.logger, w, err)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("GET /v1/actors/{atespace}/{name}/history", func(w http.ResponseWriter, r *http.Request) {
		hist, err := svc.GetActorHistory(r.Context(), r.PathValue("atespace"), r.PathValue("name"))
		if err != nil {
			writeServiceError(svc.logger, w, err)
			return
		}
		writeJSON(w, http.StatusOK, hist)
	})

	mux.HandleFunc("GET /v1/actors/{atespace}/{name}/watch", func(w http.ResponseWriter, r *http.Request) {
		turn, err := svc.actorTurn(r.Context(), r.PathValue("atespace"), r.PathValue("name"))
		if err != nil {
			writeServiceError(svc.logger, w, err)
			return
		}
		serveSSEStream(w, r, svc.logger, turn.Grant.TurnID, "watch", func(emit func(protocol.TurnEvent) error) error {
			return svc.watchTurn(r.Context(), turn, emit)
		})
	})

	mux.HandleFunc("POST /v1/actors/{atespace}/{name}/suspend", func(w http.ResponseWriter, r *http.Request) {
		var req protocol.SuspendRequest
		if err := decodeJSONBody(w, r, maxControlBodyBytes, true, &req); err != nil {
			writeDecodeError(w, err)
			return
		}
		resp, err := svc.SuspendActorByRef(r.Context(), r.PathValue("atespace"), r.PathValue("name"), req.Mode)
		if err != nil {
			writeServiceError(svc.logger, w, err)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("POST /v1/actors/{atespace}/{name}/revert", func(w http.ResponseWriter, r *http.Request) {
		resp, err := svc.RevertActorByRef(r.Context(), r.PathValue("atespace"), r.PathValue("name"))
		if err != nil {
			writeServiceError(svc.logger, w, err)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	})

	// Factory v2 Temporal workflow attach, /steer, and /decide endpoints.
	mux.HandleFunc("GET /v1/workflows/status", func(w http.ResponseWriter, r *http.Request) {
		workflowID := r.URL.Query().Get("id")
		if workflowID == "" {
			workflowID = r.URL.Query().Get("workflowId")
		}
		resp, err := svc.DescribeWorkflow(r.Context(), workflowID, r.URL.Query().Get("runId"))
		if err != nil {
			writeServiceError(svc.logger, w, err)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("POST /v1/workflows/steer", func(w http.ResponseWriter, r *http.Request) {
		var req protocol.WorkflowSteerRequest
		if err := decodeJSONBody(w, r, maxControlBodyBytes, false, &req); err != nil {
			writeDecodeError(w, err)
			return
		}
		resp, err := svc.SteerWorkflow(r.Context(), req)
		if err != nil {
			writeServiceError(svc.logger, w, err)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("POST /v1/workflows/decide", func(w http.ResponseWriter, r *http.Request) {
		var req protocol.WorkflowDecideRequest
		if err := decodeJSONBody(w, r, maxControlBodyBytes, false, &req); err != nil {
			writeDecodeError(w, err)
			return
		}
		resp, err := svc.DecideWorkflow(r.Context(), req)
		if err != nil {
			writeServiceError(svc.logger, w, err)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	})

	return AuthMiddleware(auth, svc.logger, mux)
}

func serveSSEStream(
	w http.ResponseWriter,
	r *http.Request,
	logger *slog.Logger,
	sessionID string,
	kind string,
	run func(emit func(protocol.TurnEvent) error) error,
) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming_unsupported", "response writer does not support flushing")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	var writeMu sync.Mutex
	writeSSE := func(payload []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		if _, err := w.Write(payload); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}

	emit := func(ev protocol.TurnEvent) error {
		data, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		line := make([]byte, 0, len("data: ")+len(data)+2)
		line = append(line, "data: "...)
		line = append(line, data...)
		line = append(line, '\n', '\n')
		return writeSSE(line)
	}

	stopKeepalive := make(chan struct{})
	var keepaliveWG sync.WaitGroup
	if interval := sseKeepaliveInterval; interval > 0 {
		keepaliveWG.Add(1)
		go func() {
			defer keepaliveWG.Done()
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-stopKeepalive:
					return
				case <-r.Context().Done():
					return
				case <-ticker.C:
					if err := writeSSE([]byte(": keepalive\n\n")); err != nil {
						return
					}
				}
			}
		}()
	}

	streamErr := run(emit)

	close(stopKeepalive)
	keepaliveWG.Wait()

	if streamErr != nil && r.Context().Err() == nil {
		if logger != nil {
			logger.Error(kind+" execution failed", "sessionId", sessionID, "error", streamErr)
		}
		_ = emit(protocol.TurnEvent{
			Type:       protocol.EventDone,
			StopReason: "error",
			Error:      sanitizeClientError(streamErr),
		})
	}
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, limit int64, allowEmpty bool, out any) error {
	if r.Body == nil {
		if allowEmpty {
			return nil
		}
		return fmt.Errorf("%w: empty request body", ErrInvalidInput)
	}
	limited := http.MaxBytesReader(w, r.Body, limit)
	data, err := io.ReadAll(limited)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		if allowEmpty {
			return nil
		}
		return fmt.Errorf("%w: empty request body", ErrInvalidInput)
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("%w: invalid json: %v", ErrInvalidInput, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("%w: unexpected trailing data in json body", ErrInvalidInput)
	}
	return nil
}

func writeDecodeError(w http.ResponseWriter, err error) {
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) {
		writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds maximum allowed size")
		return
	}
	writeError(w, http.StatusBadRequest, "invalid_input", err.Error())
}

func writeServiceError(logger *slog.Logger, w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrInvalidInput):
		writeError(w, http.StatusBadRequest, "invalid_input", err.Error())
	case errors.Is(err, ErrAgentNotAllowed):
		writeError(w, http.StatusForbidden, "agent_not_allowed", err.Error())
	case errors.Is(err, ate.ErrPermissionDenied):
		writeError(w, http.StatusForbidden, "permission_denied", err.Error())
	case errors.Is(err, ErrNotFound), errors.Is(err, ate.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", sanitizeClientError(err))
	case errors.Is(err, ErrSessionGone), errors.Is(err, ErrConflict), errors.Is(err, ErrNoActiveTurn):
		writeError(w, http.StatusConflict, "conflict", sanitizeClientError(err))
	case errors.Is(err, ErrAteUnavailable), errors.Is(err, ErrMeshUnavailable), errors.Is(err, ErrTemporalUnavailable), errors.Is(err, ErrUnavailable), errors.Is(err, ate.ErrUnavailable):
		if logger != nil {
			logger.Warn("bridge upstream unavailable", "error", err)
		}
		writeError(w, http.StatusServiceUnavailable, "unavailable", sanitizeClientError(err))
	case errors.Is(err, context.DeadlineExceeded):
		if logger != nil {
			logger.Warn("bridge request timed out", "error", err)
		}
		writeError(w, http.StatusGatewayTimeout, "timeout", "upstream request timed out")
	case errors.Is(err, context.Canceled):
		writeError(w, http.StatusRequestTimeout, "cancelled", "request cancelled")
	default:
		if logger != nil {
			logger.Error("bridge request failed", "error", err)
		}
		writeError(w, http.StatusInternalServerError, "internal_error", "internal bridge error")
	}
}

func sanitizeClientError(err error) string {
	switch {
	case errors.Is(err, ErrInvalidInput),
		errors.Is(err, ErrAgentNotAllowed),
		errors.Is(err, ErrNotFound),
		errors.Is(err, ErrConflict),
		errors.Is(err, ErrSessionGone),
		errors.Is(err, ErrAteUnavailable),
		errors.Is(err, ErrMeshUnavailable),
		errors.Is(err, ErrTemporalUnavailable),
		errors.Is(err, ErrNoActiveTurn),
		errors.Is(err, ate.ErrPermissionDenied),
		errors.Is(err, ate.ErrNotFound),
		errors.Is(err, ate.ErrUnavailable):
		return err.Error()
	case errors.Is(err, ErrUnavailable):
		return "upstream agent runtime unavailable"
	case errors.Is(err, context.DeadlineExceeded):
		return "upstream request timed out"
	case errors.Is(err, context.Canceled):
		return "request cancelled"
	default:
		return "upstream agent request failed"
	}
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, protocol.ErrorResponse{
		Code:  code,
		Error: msg,
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"code":"internal_error","error":"failed to encode json response"}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}
