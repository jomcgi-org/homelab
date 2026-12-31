package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

// errRefused marks an answer that the same request always gets, so it is fatal.
// ErrConflict is the one for HTTP 409, and errNotFound the one for HTTP 404.
var (
	errRefused  = errors.New("refused")
	errNotFound = fmt.Errorf("%w (HTTP 404)", errRefused)
	ErrConflict = fmt.Errorf("%w: artifact conflict (HTTP 409)", errRefused)
)

// startWindow is how long a turn waits for factory-artifacts before its model
// starts.
const startWindow = 5 * time.Minute

// actorJWTPlaceholder is sent on every outbound factory-artifacts request so
// Substrate's atenet-egress replaces Authorization via replace_headers with a
// minted Actor JWT (turn-agent holds zero real credentials).
const actorJWTPlaceholder = "Bearer actor-jwt"

// factoryRunPlaceholder is the Authorization header that the model CLI sends to
// factory-run. atenet-egress replaces it with an actor JWT for that audience.
const factoryRunPlaceholder = "Bearer placeholder"

// ArtifactsClient communicates outbound with factory-artifacts (or
// factory-artifacts-intsec) through atenet-egress. It holds zero credentials:
// the egress gateway injects the Actor JWT automatically.
type ArtifactsClient struct {
	baseURL    string
	httpClient *http.Client
	retryBase  time.Duration
	giveUp     time.Time // the end of the retries in an outage
}

// NewArtifactsClient constructs an outbound client for baseURL.
func NewArtifactsClient(baseURL string, httpClient *http.Client) (*ArtifactsClient, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if trimmed == "" {
		return nil, errors.New("FACTORY_ARTIFACTS_URL is required")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("invalid FACTORY_ARTIFACTS_URL %q", baseURL)
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 60 * time.Second}
	}
	return &ArtifactsClient{
		baseURL:    trimmed,
		httpClient: httpClient,
		retryBase:  250 * time.Millisecond,
		giveUp:     time.Now().Add(startWindow),
	}, nil
}

// GetAssignment fetches GET /v1/assignment.
func (c *ArtifactsClient) GetAssignment(ctx context.Context) (*Assignment, error) {
	var body []byte
	err := c.doWithRetry(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/v1/assignment", nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", actorJWTPlaceholder)
		return req, nil
	}, func(resp *http.Response) error {
		var readErr error
		body, readErr = io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
		return readErr
	})
	if err != nil {
		return nil, fmt.Errorf("GET /v1/assignment: %w", err)
	}
	var a Assignment
	if err := json.Unmarshal(body, &a); err != nil {
		return nil, fmt.Errorf("decode assignment JSON: %w", err)
	}
	if a.TurnID == "" {
		return nil, errors.New("assignment missing turn_id")
	}
	return &a, nil
}

// WaitRequest waits until the grant has a request after the last one that got a
// turn, but not longer than wait. It returns the number of the newest request.
func (c *ArtifactsClient) WaitRequest(ctx context.Context, after int, wait time.Duration) (int, error) {
	var answer struct {
		Request int `json:"request"`
	}
	endpoint := fmt.Sprintf("%s/v1/requests/wait?after=%d&timeout=%s", c.baseURL, after, wait)
	err := c.doWithRetry(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", actorJWTPlaceholder)
		return req, nil
	}, func(resp *http.Response) error {
		return json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&answer)
	})
	if err != nil {
		return 0, fmt.Errorf("GET /v1/requests/wait: %w", err)
	}
	return answer.Request, nil
}

// GetInput downloads GET /v1/inputs/{name} into dst. Returns found=false on HTTP 404.
func (c *ArtifactsClient) GetInput(ctx context.Context, name string, dst io.Writer) (bool, error) {
	cleanName, err := ValidateRelativePath(name)
	if err != nil {
		return false, fmt.Errorf("invalid input name %q: %w", name, err)
	}
	return c.download(ctx, "/v1/inputs/"+escapePathSegments(cleanName), dst)
}

// GetBlob downloads GET /v1/blobs/{name}, a blob that this turn uploaded, into
// dst. Returns found=false on HTTP 404.
func (c *ArtifactsClient) GetBlob(ctx context.Context, name string, dst io.Writer) (bool, error) {
	cleanName, err := ValidateRelativePath(name)
	if err != nil {
		return false, fmt.Errorf("invalid blob name %q: %w", name, err)
	}
	return c.download(ctx, "/v1/blobs/"+escapePathSegments(cleanName), dst)
}

func (c *ArtifactsClient) download(ctx context.Context, path string, dst io.Writer) (bool, error) {
	endpoint := c.baseURL + path
	var data []byte
	err := c.doWithRetry(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", actorJWTPlaceholder)
		return req, nil
	}, func(resp *http.Response) error {
		var body io.Reader = resp.Body
		if strings.HasPrefix(path, "/v1/inputs/") && strings.HasSuffix(path, "/"+evaluation.HistoryInput) {
			body = io.LimitReader(body, evaluation.MaxHistoryBytes+1)
		}
		if path == "/v1/inputs/"+evaluation.HoldoutInput {
			body = io.LimitReader(body, evaluation.MaxHoldoutBytes+1)
		}
		var readErr error
		data, readErr = io.ReadAll(body)
		return readErr
	})
	if errors.Is(err, errNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("GET %s: %w", path, err)
	}
	_, err = dst.Write(data)
	return true, err
}

// PostEvent sends one incremental stream event to POST /v1/events.
func (c *ArtifactsClient) PostEvent(ctx context.Context, evt StreamEvent) error {
	payload, err := json.Marshal(evt)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/events", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", actorJWTPlaceholder)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return fmt.Errorf("POST /v1/events status %d", resp.StatusCode)
}

// t3MCPCallTimeout is longer than the wait of factory-artifacts for T3 Code, so
// that the reason of a timeout comes from there.
const t3MCPCallTimeout = 100 * time.Second

// maxT3MCPResponseBytes is above the 2 MiB that factory-artifacts takes from T3
// Code, because its JSON encoder escapes some characters.
const maxT3MCPResponseBytes = 16 << 20

// CallT3MCP relays one MCP call to T3 Code through POST /v1/mcp/call. It returns
// the result or the MCP error. It does not try again: a tool call can have an
// effect.
func (c *ArtifactsClient) CallT3MCP(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, *MCPError, error) {
	payload, err := marshalUnescaped(struct {
		Method string          `json:"method"`
		Params json.RawMessage `json:"params,omitempty"`
	}{method, params})
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, t3MCPCallTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/mcp/call", bytes.NewReader(payload))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Authorization", actorJWTPlaceholder)
	req.Header.Set("Content-Type", "application/json")
	httpClient := *c.httpClient
	httpClient.Timeout = 0 // The context has the longer limit.

	var out struct {
		Result json.RawMessage `json:"result"`
		Error  *MCPError       `json:"error"`
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("POST /v1/mcp/call: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, nil, fmt.Errorf("POST /v1/mcp/call status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxT3MCPResponseBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("read /v1/mcp/call: %w", err)
	}
	if len(raw) > maxT3MCPResponseBytes {
		return nil, nil, errors.New("the response of /v1/mcp/call is too large")
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, nil, fmt.Errorf("decode /v1/mcp/call: %w", err)
	}
	return out.Result, out.Error, nil
}

// PostProgress sends a liveness heartbeat to POST /v1/progress. It returns the
// abort generation of the grant, or 0 from a server that does not send one.
func (c *ArtifactsClient) PostProgress(ctx context.Context, report ProgressReport) (int64, error) {
	payload, err := json.Marshal(report)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/progress", bytes.NewReader(payload))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", actorJWTPlaceholder)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, fmt.Errorf("POST /v1/progress status %d", resp.StatusCode)
	}
	if err != nil || len(bytes.TrimSpace(body)) == 0 {
		return 0, err
	}
	var answer struct {
		AbortGeneration int64 `json:"abort_generation"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return 0, fmt.Errorf("POST /v1/progress answer: %w", err)
	}
	return answer.AbortGeneration, nil
}

// PutBlob uploads data to PUT /v1/blobs/{name} with X-Content-SHA256. It waits
// through an outage, and fails immediately on HTTP 409 Conflict.
func (c *ArtifactsClient) PutBlob(ctx context.Context, name string, data []byte) (string, error) {
	cleanName, err := ValidateRelativePath(name)
	if err != nil {
		return "", fmt.Errorf("invalid blob name %q: %w", name, err)
	}
	sum := sha256.Sum256(data)
	sumHex := hex.EncodeToString(sum[:])
	endpoint := c.baseURL + "/v1/blobs/" + escapePathSegments(cleanName)

	err = c.doWithRetry(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		req.ContentLength = int64(len(data))
		req.Header.Set("Authorization", actorJWTPlaceholder)
		req.Header.Set("X-Content-SHA256", sumHex)
		req.Header.Set("Content-Type", "application/octet-stream")
		return req, nil
	}, func(resp *http.Response) error {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("PUT /v1/blobs/%s: %w", cleanName, err)
	}
	return sumHex, nil
}

// Commit finalizes the turn by posting manifest.json to POST /v1/commit.
func (c *ArtifactsClient) Commit(ctx context.Context, manifest Manifest) error {
	payload, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(sum[:])

	err = c.doWithRetry(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/commit", bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.ContentLength = int64(len(payload))
		req.Header.Set("Authorization", actorJWTPlaceholder)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Content-SHA256", sumHex)
		return req, nil
	}, func(resp *http.Response) error {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil
	})
	if err != nil {
		return fmt.Errorf("POST /v1/commit: %w", err)
	}
	return nil
}

// doWithRetry sends a request until factory-artifacts takes or refuses it. Each
// other end can be an outage, so it tries again until giveUp.
func (c *ArtifactsClient) doWithRetry(ctx context.Context, buildReq func() (*http.Request, error), onSuccess func(*http.Response) error) error {
	for attempt := 0; ; attempt++ {
		req, err := buildReq()
		if err != nil {
			return err
		}
		err = c.send(req, onSuccess)
		if err == nil || errors.Is(err, errRefused) {
			return err
		}
		wait := c.backoff(attempt)
		if ctx.Err() != nil || time.Now().Add(wait).After(c.giveUp) {
			return err
		}
		if attempt == 0 {
			log.Printf("turn-agent: trying again until %s: %v", c.giveUp.UTC().Format(time.RFC3339), err)
		}
		sleepWithContext(ctx, wait)
	}
}

func (c *ArtifactsClient) send(req *http.Request, onSuccess func(*http.Response) error) error {
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return onSuccess(resp)
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	detail := strings.TrimSpace(string(raw))
	switch resp.StatusCode {
	case http.StatusConflict:
		return fmt.Errorf("%w: %s", ErrConflict, detail)
	case http.StatusNotFound:
		return fmt.Errorf("%w: %s", errNotFound, detail)
	case http.StatusRequestTimeout, http.StatusTooManyRequests:
	case http.StatusUnauthorized:
		// The gateway adds the token, so the turn has no fault in this.
	default:
		if resp.StatusCode < 500 {
			return fmt.Errorf("%w (HTTP %d): %s", errRefused, resp.StatusCode, detail)
		}
	}
	return fmt.Errorf("HTTP %d: %s", resp.StatusCode, detail)
}

func (c *ArtifactsClient) backoff(attempt int) time.Duration {
	base := c.retryBase
	if base <= 0 {
		base = 250 * time.Millisecond
	}
	return min(base<<min(attempt, 10), 5*time.Second)
}

func sleepWithContext(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func escapePathSegments(cleanRel string) string {
	parts := strings.Split(cleanRel, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}
