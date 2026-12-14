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
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrConflict is returned when factory-artifacts responds with HTTP 409 Conflict,
// which is always fatal and non-retryable.
var ErrConflict = errors.New("artifact conflict (HTTP 409)")

// actorJWTPlaceholder is sent on every outbound factory-artifacts request so
// Substrate's atenet-egress replaces Authorization via replace_headers with a
// minted Actor JWT (turn-agent holds zero real credentials).
const actorJWTPlaceholder = "Bearer actor-jwt"

// ArtifactsClient communicates outbound with factory-artifacts (or
// factory-artifacts-intsec) through atenet-egress. It holds zero credentials:
// the egress gateway injects the Actor JWT automatically.
type ArtifactsClient struct {
	baseURL    string
	httpClient *http.Client
	maxRetries int
	retryBase  time.Duration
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
		maxRetries: 4,
		retryBase:  250 * time.Millisecond,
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

// GetInput downloads GET /v1/inputs/{name} into dst. Returns found=false on HTTP 404.
func (c *ArtifactsClient) GetInput(ctx context.Context, name string, dst io.Writer) (bool, error) {
	cleanName, err := ValidateRelativePath(name)
	if err != nil {
		return false, fmt.Errorf("invalid input name %q: %w", name, err)
	}
	endpoint := c.baseURL + "/v1/inputs/" + escapePathSegments(cleanName)

	var found bool
	err = c.doWithRetry(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", actorJWTPlaceholder)
		return req, nil
	}, func(resp *http.Response) error {
		if resp.StatusCode == http.StatusNotFound {
			found = false
			return nil
		}
		found = true
		_, copyErr := io.Copy(dst, resp.Body)
		return copyErr
	})
	if err != nil {
		return false, fmt.Errorf("GET /v1/inputs/%s: %w", cleanName, err)
	}
	return found, nil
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

// PostProgress sends a liveness heartbeat to POST /v1/progress.
func (c *ArtifactsClient) PostProgress(ctx context.Context, report ProgressReport) error {
	payload, err := json.Marshal(report)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/progress", bytes.NewReader(payload))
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
	return fmt.Errorf("POST /v1/progress status %d", resp.StatusCode)
}

// PutBlob uploads data to PUT /v1/blobs/{name} with X-Content-SHA256, retrying
// transient 5xx responses and failing immediately on HTTP 409 Conflict.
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

func (c *ArtifactsClient) doWithRetry(ctx context.Context, buildReq func() (*http.Request, error), onSuccess func(*http.Response) error) error {
	var lastErr error
	attempts := c.maxRetries + 1
	if attempts < 1 {
		attempts = 1
	}
	for attempt := 0; attempt < attempts; attempt++ {
		req, err := buildReq()
		if err != nil {
			return err
		}
		resp, err := c.httpClient.Do(req)
		if err != nil {
			lastErr = err
			if attempt < attempts-1 && ctx.Err() == nil {
				sleepWithContext(ctx, c.backoff(attempt))
				continue
			}
			return lastErr
		}

		// Allow 2xx and 404 (handled by caller for optional inputs).
		if (resp.StatusCode >= 200 && resp.StatusCode < 300) || resp.StatusCode == http.StatusNotFound {
			err := onSuccess(resp)
			_ = resp.Body.Close()
			return err
		}

		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()

		if resp.StatusCode == http.StatusConflict {
			return fmt.Errorf("%w: %s", ErrConflict, strings.TrimSpace(string(errBody)))
		}
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
			lastErr = fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
			if attempt < attempts-1 && ctx.Err() == nil {
				sleepWithContext(ctx, c.backoff(attempt))
				continue
			}
			return lastErr
		}
		// Other 4xx errors are non-retryable.
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}
	return lastErr
}

func (c *ArtifactsClient) backoff(attempt int) time.Duration {
	base := c.retryBase
	if base <= 0 {
		base = 250 * time.Millisecond
	}
	d := base << attempt
	if d > 5*time.Second {
		return 5 * time.Second
	}
	return d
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
