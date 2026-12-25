// invariant: FACT-12
package meshmeter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

type subject struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type costBasis struct {
	Model            string `json:"model"`
	CredentialSource string `json:"credential_source"`
}

type admitRequest struct {
	Subjects       []subject `json:"subjects"`
	UnitKind       string    `json:"unit_kind"`
	EstimatedUnits int64     `json:"estimated_units"`
	RequestID      string    `json:"request_id"`
	ActorUID       string    `json:"actor_uid"`
	ActivationID   string    `json:"activation_id"`
	SessionID      string    `json:"session_id"`
	TraceID        string    `json:"trace_id"`
	CostBasis      costBasis `json:"cost_basis"`
	TTLSeconds     int       `json:"ttl_seconds"`
}

type admission struct {
	Allowed      bool   `json:"allowed"`
	Handle       string `json:"handle"`
	GrantedUnits int64  `json:"granted_units"`
}

type tokens struct {
	Input  int64 `json:"input_tokens"`
	Cached int64 `json:"cached_tokens"`
	Output int64 `json:"output_tokens"`
}

// settleRequest names the call by its handle, or by the request ID of an
// admission without an answer.
type settleRequest struct {
	Handle         string  `json:"handle,omitempty"`
	IdempotencyKey string  `json:"idempotency_key,omitempty"`
	ActualUnits    *int64  `json:"actual_units"`
	Uncertain      bool    `json:"uncertain"`
	Tokens         *tokens `json:"tokens,omitempty"`
}

// statusError is an answer of the session mesh other than 200.
type statusError struct {
	action, body string
	code         int
}

func (e *statusError) Error() string {
	return fmt.Sprintf("session mesh %s: status %d: %q", e.action, e.code, e.body)
}

// answered returns the status of an answer, and zero without one.
func answered(err error) int {
	var status *statusError
	if errors.As(err, &status) {
		return status.code
	}
	return 0
}

// final reports an answer that no retry can change. A server error and a lost
// answer say nothing about what the session mesh holds.
func final(err error) bool {
	code := answered(err)
	return code != 0 && code < http.StatusInternalServerError
}

func httpClient() *http.Client {
	return &http.Client{
		// No proxy: the request carries a service credential.
		Transport:     &http.Transport{MaxIdleConnsPerHost: 8, MaxConnsPerHost: 64, IdleConnTimeout: 30 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// errCredential ends a request before it is sent.
var errCredential = errors.New("the projected token is not readable")

// credential reads the projected token as it is at each call. The kubelet
// replaces the file before the token expires.
func credential(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%w: %w", errCredential, err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", fmt.Errorf("%w: it is empty", errCredential)
	}
	return token, nil
}

func (m *Meter) post(ctx context.Context, action string, in, out any) error {
	token, err := credential(m.tokenFile)
	if err != nil {
		return err
	}
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.url+"/"+action, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.http.Do(req)
	if err != nil {
		return fmt.Errorf("session mesh %s: %w", action, err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return fmt.Errorf("session mesh %s: %w", action, err)
	}
	if resp.StatusCode != http.StatusOK {
		// The session mesh answers with a fixed reason, never with input.
		return &statusError{action: action, code: resp.StatusCode, body: string(answer[:min(len(answer), 200)])}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(answer, out); err != nil {
		return fmt.Errorf("session mesh %s: the answer is not JSON", action)
	}
	return nil
}
