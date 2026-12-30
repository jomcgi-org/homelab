package bridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// TurnAssignmentSpec matches factory-artifacts's assignment payload for interactive turns.
type TurnAssignmentSpec struct {
	CLI         string            `json:"cli,omitempty"`
	Model       string            `json:"model,omitempty"`
	Prompt      string            `json:"prompt,omitempty"`
	SessionID   string            `json:"session_id,omitempty"`
	Resume      bool              `json:"resume,omitempty"`
	Interactive bool              `json:"interactive,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	T3MCP       bool              `json:"t3_mcp,omitempty"`
}

// InputRef names a stored object that a turn gets as an input. factory-artifacts
// describes the blobs of a turn with the same fields.
type InputRef struct {
	Name   string `json:"name"`
	S3Key  string `json:"s3_key"`
	SHA256 string `json:"sha256,omitempty"`
}

// ReserveGrantRequest reserves a direct-ATE turn grant on factory-artifacts.
type ReserveGrantRequest struct {
	TurnID         string              `json:"turn_id"`
	WorkflowID     string              `json:"workflow_id"`
	TurnSeq        int                 `json:"turn_seq,omitempty"`
	Atespace       string              `json:"atespace"`
	PoolNamespace  string              `json:"pool_namespace"`
	PoolName       string              `json:"pool_name"`
	ActorName      string              `json:"actor_name"`
	Generation     int64               `json:"generation"`
	Role           string              `json:"role"`
	ModelAllowlist []string            `json:"model_allowlist"`
	InputKeys      []InputRef          `json:"input_keys,omitempty"`
	Assignment     *TurnAssignmentSpec `json:"assignment,omitempty"`
}

// GrantReceipt is the compact grant record returned by factory-artifacts.
type GrantReceipt struct {
	TurnID    string `json:"turn_id"`
	Atespace  string `json:"atespace"`
	ActorName string `json:"actor_name"`
	ActorUID  string `json:"actor_uid,omitempty"`
	Status    string `json:"status,omitempty"`
}

// GrantRef names the turn of one actor.
type GrantRef struct {
	TurnID     string `json:"turn_id"`
	WorkflowID string `json:"workflow_id"`
	ActorName  string `json:"actor_name"`
	State      string `json:"state"`
}

// TurnStatus is the part of a grant and its commit that a reader of a turn needs.
type TurnStatus struct {
	Grant struct {
		TurnID     string `json:"turn_id"`
		WorkflowID string `json:"workflow_id"`
		Role       string `json:"role"`
		State      string `json:"state"`
		Assignment struct {
			Prompt      string `json:"prompt"`
			Interactive bool   `json:"interactive"`
		} `json:"assignment"`
		ExpiresAt time.Time  `json:"expires_at"`
		RevokedAt *time.Time `json:"revoked_at"`
	} `json:"grant"`
	Blobs  []InputRef `json:"blobs"`
	Commit *struct {
		Manifest json.RawMessage `json:"manifest_json"`
	} `json:"commit"`
	Committed bool   `json:"committed"`
	Outcome   string `json:"outcome"`
}

// ArtifactsClient abstracts factory-artifacts's grant, input, blob and live SSE stream APIs.
type ArtifactsClient interface {
	ReserveGrant(ctx context.Context, req ReserveGrantRequest) (*GrantReceipt, error)
	ActivateGrant(ctx context.Context, turnID, actorName, actorUID string) error
	RevokeGrant(ctx context.Context, turnID, reason string) error
	StreamTurn(ctx context.Context, turnID string, lastEventID int64, onEvent func(protocol.TurnEvent) error) error
	// ListGrants returns the active grants of an atespace, or with an actorName
	// the grant of that actor in any state.
	ListGrants(ctx context.Context, atespace, actorName string) ([]GrantRef, error)
	GetTurn(ctx context.Context, turnID string) (*TurnStatus, error)
	OpenInput(ctx context.Context, turnID, name string) (io.ReadCloser, error)
	OpenBlob(ctx context.Context, turnID, name string) (io.ReadCloser, error)
	// RespondMCP answers a pending MCP call of the actor of a turn.
	RespondMCP(ctx context.Context, turnID, callID string, resp protocol.MCPCallResponse) error
}

// HTTPArtifactsClient calls factory-artifacts over HTTP with a projected SA token.
type HTTPArtifactsClient struct {
	BaseURL     string
	TokenFile   string
	ControlHTTP *http.Client
	StreamHTTP  *http.Client
}

// NewHTTPArtifactsClient validates baseURL and builds an HTTPArtifactsClient.
func NewHTTPArtifactsClient(baseURL, tokenFile string) (*HTTPArtifactsClient, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("bridge: invalid artifacts url %q", baseURL)
	}
	return &HTTPArtifactsClient{
		BaseURL:     trimmed,
		TokenFile:   strings.TrimSpace(tokenFile),
		ControlHTTP: &http.Client{Timeout: 30 * time.Second},
		StreamHTTP:  &http.Client{Timeout: 0},
	}, nil
}

func (c *HTTPArtifactsClient) applyAuth(req *http.Request) error {
	if c.TokenFile == "" {
		return nil
	}
	raw, err := os.ReadFile(c.TokenFile)
	if err != nil {
		return fmt.Errorf("bridge: read artifacts token %q: %w", c.TokenFile, err)
	}
	tok := strings.TrimSpace(string(raw))
	if tok == "" {
		return errors.New("bridge: artifacts token file is empty")
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	return nil
}

// ReserveGrant calls POST /internal/v1/grants/reserve.
func (c *HTTPArtifactsClient) ReserveGrant(ctx context.Context, req ReserveGrantRequest) (*GrantReceipt, error) {
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("bridge: marshal reserve grant: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/internal/v1/grants/reserve", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if err := c.applyAuth(httpReq); err != nil {
		return nil, err
	}
	hc := c.ControlHTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("%w: reserve grant: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return nil, mapArtifactsStatus(resp.StatusCode, resp.Body)
	}
	var out GrantReceipt
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("bridge: decode grant receipt: %w", err)
	}
	return &out, nil
}

// ActivateGrant calls POST /internal/v1/grants/{turn_id}/activate to bind the
// Substrate actor's UID and name before ResumeActor starts the turn.
func (c *HTTPArtifactsClient) ActivateGrant(ctx context.Context, turnID, actorName, actorUID string) error {
	if err := protocol.ValidateSessionID(turnID); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if strings.TrimSpace(actorUID) == "" {
		return fmt.Errorf("%w: activate grant requires actor_uid", ErrInvalidInput)
	}
	body, err := json.Marshal(struct {
		ActorUID  string `json:"actor_uid"`
		ActorName string `json:"actor_name,omitempty"`
	}{
		ActorUID:  strings.TrimSpace(actorUID),
		ActorName: strings.TrimSpace(actorName),
	})
	if err != nil {
		return err
	}
	endpoint := c.BaseURL + "/internal/v1/grants/" + url.PathEscape(turnID) + "/activate"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if err := c.applyAuth(httpReq); err != nil {
		return err
	}
	hc := c.ControlHTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(httpReq)
	if err != nil {
		return fmt.Errorf("%w: activate grant: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return mapArtifactsStatus(resp.StatusCode, resp.Body)
	}
	return nil
}

// RevokeGrant calls POST /internal/v1/grants/{turn_id}/revoke.
func (c *HTTPArtifactsClient) RevokeGrant(ctx context.Context, turnID, reason string) error {
	if err := protocol.ValidateSessionID(turnID); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	body, err := json.Marshal(map[string]string{"reason": reason})
	if err != nil {
		return err
	}
	endpoint := c.BaseURL + "/internal/v1/grants/" + url.PathEscape(turnID) + "/revoke"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if err := c.applyAuth(httpReq); err != nil {
		return err
	}
	hc := c.ControlHTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(httpReq)
	if err != nil {
		return fmt.Errorf("%w: revoke grant: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusNotFound {
		return mapArtifactsStatus(resp.StatusCode, resp.Body)
	}
	return nil
}

// RespondMCP calls POST /internal/v1/turns/{turn_id}/mcp/responses/{call_id}.
func (c *HTTPArtifactsClient) RespondMCP(ctx context.Context, turnID, callID string, resp protocol.MCPCallResponse) error {
	for _, id := range []string{turnID, callID} {
		if err := protocol.ValidateSessionID(id); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidInput, err)
		}
	}
	body, err := resp.Encode()
	if err != nil {
		return fmt.Errorf("%w: encode mcp response: %v", ErrInvalidInput, err)
	}
	endpoint := c.BaseURL + "/internal/v1/turns/" + url.PathEscape(turnID) + "/mcp/responses/" + url.PathEscape(callID)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if err := c.applyAuth(httpReq); err != nil {
		return err
	}
	hc := c.ControlHTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	httpResp, err := hc.Do(httpReq)
	if err != nil {
		return fmt.Errorf("%w: respond mcp: %v", ErrUnavailable, err)
	}
	defer httpResp.Body.Close()
	if httpResp.StatusCode != http.StatusOK {
		return mapArtifactsStatus(httpResp.StatusCode, httpResp.Body)
	}
	return nil
}

// ListGrants calls GET /internal/v1/grants.
func (c *HTTPArtifactsClient) ListGrants(ctx context.Context, atespace, actorName string) ([]GrantRef, error) {
	query := url.Values{"atespace": {atespace}}
	if actorName != "" {
		query.Set("actor_name", actorName)
	}
	var out struct {
		Grants []GrantRef `json:"grants"`
	}
	if err := c.getJSON(ctx, "/internal/v1/grants?"+query.Encode(), &out); err != nil {
		return nil, err
	}
	return out.Grants, nil
}

// GetTurn calls GET /internal/v1/grants/{turn_id}.
func (c *HTTPArtifactsClient) GetTurn(ctx context.Context, turnID string) (*TurnStatus, error) {
	var out TurnStatus
	if err := c.getJSON(ctx, "/internal/v1/grants/"+url.PathEscape(turnID), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// OpenInput calls GET /internal/v1/grants/{turn_id}/inputs/{name}.
func (c *HTTPArtifactsClient) OpenInput(ctx context.Context, turnID, name string) (io.ReadCloser, error) {
	return c.get(ctx, "/internal/v1/grants/"+url.PathEscape(turnID)+"/inputs/"+url.PathEscape(name))
}

// OpenBlob calls GET /internal/v1/turns/{turn_id}/blobs/{name}.
func (c *HTTPArtifactsClient) OpenBlob(ctx context.Context, turnID, name string) (io.ReadCloser, error) {
	return c.get(ctx, "/internal/v1/turns/"+url.PathEscape(turnID)+"/blobs/"+url.PathEscape(name))
}

func (c *HTTPArtifactsClient) getJSON(ctx context.Context, path string, out any) error {
	body, err := c.get(ctx, path)
	if err != nil {
		return err
	}
	defer body.Close()
	if err := json.NewDecoder(body).Decode(out); err != nil {
		return fmt.Errorf("bridge: decode artifacts reply: %w", err)
	}
	return nil
}

func (c *HTTPArtifactsClient) get(ctx context.Context, path string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return nil, err
	}
	if err := c.applyAuth(req); err != nil {
		return nil, err
	}
	hc := c.ControlHTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: read artifacts: %v", ErrUnavailable, err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, mapArtifactsStatus(resp.StatusCode, resp.Body)
	}
	return resp.Body, nil
}

// artifactsSSEEvent matches projects/factory/v2/artifacts/sse.Event.
type artifactsSSEEvent struct {
	ID       int64           `json:"id"`
	TurnID   string          `json:"turn_id"`
	Type     string          `json:"type"`
	Seq      int64           `json:"seq,omitempty"`
	Text     string          `json:"text,omitempty"`
	ToolName string          `json:"tool_name,omitempty"`
	ToolID   string          `json:"tool_id,omitempty"`
	Payload  json.RawMessage `json:"payload,omitempty"`
}

// StreamTurn subscribes to GET /v1/turns/{turn_id}/stream on factory-artifacts
// and translates each SSE frame into a protocol.TurnEvent.
func (c *HTTPArtifactsClient) StreamTurn(ctx context.Context, turnID string, lastEventID int64, onEvent func(protocol.TurnEvent) error) error {
	if err := protocol.ValidateSessionID(turnID); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	endpoint := c.BaseURL + "/v1/turns/" + url.PathEscape(turnID) + "/stream"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")
	if lastEventID > 0 {
		req.Header.Set("Last-Event-ID", strconv.FormatInt(lastEventID, 10))
	}
	if err := c.applyAuth(req); err != nil {
		return err
	}
	hc := c.StreamHTTP
	if hc == nil {
		hc = &http.Client{Timeout: 0}
	}
	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: stream turn: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return mapArtifactsStatus(resp.StatusCode, resp.Body)
	}
	return decodeArtifactsSSE(ctx, turnID, resp.Body, onEvent)
}

func decodeArtifactsSSE(ctx context.Context, turnID string, r io.Reader, onEvent func(protocol.TurnEvent) error) error {
	reader := bufio.NewReaderSize(r, 64*1024)
	var (
		frameEvent string
		dataLines  []string
	)
	dispatch := func() (bool, error) {
		if len(dataLines) == 0 {
			frameEvent = ""
			return false, nil
		}
		raw := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		evType := frameEvent
		frameEvent = ""
		if strings.TrimSpace(raw) == "" {
			return false, nil
		}
		var src artifactsSSEEvent
		if err := json.Unmarshal([]byte(raw), &src); err != nil {
			return false, fmt.Errorf("bridge: decode artifacts sse event: %w", err)
		}
		if src.Type == "" {
			src.Type = evType
		}
		if src.TurnID == "" {
			src.TurnID = turnID
		}
		ev := translateArtifactsEvent(src)
		if onEvent != nil {
			if err := onEvent(ev); err != nil {
				return false, err
			}
		}
		return ev.Type == protocol.EventDone, nil
	}

	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			trimmed := strings.TrimRight(line, "\r\n")
			switch {
			case trimmed == "":
				done, derr := dispatch()
				if derr != nil {
					return derr
				}
				if done {
					return nil
				}
			case strings.HasPrefix(trimmed, ":"):
				// SSE keepalive comment.
			case strings.HasPrefix(trimmed, "event:"):
				frameEvent = strings.TrimSpace(strings.TrimPrefix(trimmed, "event:"))
			case strings.HasPrefix(trimmed, "data:"):
				data := strings.TrimPrefix(trimmed, "data:")
				if strings.HasPrefix(data, " ") {
					data = data[1:]
				}
				dataLines = append(dataLines, data)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				_, derr := dispatch()
				return derr
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("bridge: read artifacts sse: %w", err)
		}
	}
}

func translateArtifactsEvent(src artifactsSSEEvent) protocol.TurnEvent {
	ev := protocol.TurnEvent{
		Type:   src.Type,
		TaskID: src.TurnID,
		Text:   src.Text,
	}
	switch src.Type {
	case protocol.EventToolCall:
		ev.ToolCallID = src.ToolID
		ev.ToolName = src.ToolName
		ev.ToolStatus = protocol.ToolStatusInProgress
		if len(src.Payload) > 0 {
			var input any
			if json.Unmarshal(src.Payload, &input) == nil {
				ev.ToolInput = input
			}
		}
	case protocol.EventToolResult:
		ev.ToolCallID = src.ToolID
		ev.ToolName = src.ToolName
		ev.ToolStatus = protocol.ToolStatusCompleted
		if len(src.Payload) > 0 {
			var res struct {
				Status string `json:"status"`
				Output any    `json:"output"`
			}
			if json.Unmarshal(src.Payload, &res) == nil && (res.Status != "" || res.Output != nil) {
				if res.Status != "" {
					ev.ToolStatus = res.Status
				}
				ev.ToolOutput = res.Output
			} else {
				var out any
				if json.Unmarshal(src.Payload, &out) == nil {
					ev.ToolOutput = out
				}
			}
		} else if src.Text != "" {
			ev.ToolOutput = src.Text // turn-agent sends its summary of the output as text
		}
	case protocol.EventMCPRequest:
		ev.MCPCallID, ev.MCPMethod = src.ToolID, src.ToolName
		var call struct {
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(src.Payload, &call) == nil {
			ev.MCPParams = call.Params
		}
	case protocol.EventUsage:
		if len(src.Payload) > 0 {
			var u struct {
				InputTokens  int64 `json:"input_tokens"`
				OutputTokens int64 `json:"output_tokens"`
				CachedTokens int64 `json:"cached_tokens"`
			}
			if json.Unmarshal(src.Payload, &u) == nil {
				ev.InputTokens = u.InputTokens
				ev.OutputTokens = u.OutputTokens
				ev.CachedTokens = u.CachedTokens
			}
		}
	case protocol.EventDone:
		ev.StopReason = protocol.StopEndTurn
		ev.TaskState = "COMPLETED"
		if len(src.Payload) > 0 {
			var d struct {
				StopReason string `json:"stop_reason"`
				TaskState  string `json:"task_state"`
				Error      string `json:"error"`
			}
			if json.Unmarshal(src.Payload, &d) == nil {
				if d.StopReason != "" {
					ev.StopReason = d.StopReason
				}
				if d.TaskState != "" {
					ev.TaskState = d.TaskState
				}
				if d.Error != "" {
					ev.Error = d.Error
				}
			}
		}
	}
	return ev
}

// mapArtifactsStatus turns a refusal of factory-artifacts into a bridge error.
// The caller of the bridge sees the text, so it holds only the error code of
// factory-artifacts, never another part of the body.
func mapArtifactsStatus(code int, body io.Reader) error {
	var reply struct {
		Code string `json:"factory_error"`
	}
	if err := json.NewDecoder(io.LimitReader(body, 2048)).Decode(&reply); err != nil || reply.Code == "" {
		reply.Code = http.StatusText(code)
	}
	switch code {
	case http.StatusNotFound:
		return fmt.Errorf("%w: %s", ErrNotFound, reply.Code)
	case http.StatusConflict:
		return fmt.Errorf("%w: %s", ErrConflict, reply.Code)
	case http.StatusBadRequest:
		return fmt.Errorf("%w: %s", ErrInvalidInput, reply.Code)
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("%w: artifacts auth rejected (%d)", ErrAgentNotAllowed, code)
	default:
		return fmt.Errorf("%w: artifacts returned %d", ErrUnavailable, code)
	}
}
