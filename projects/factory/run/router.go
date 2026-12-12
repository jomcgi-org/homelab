package run

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

const (
	targetActorHeader = "ate-target-actor"
	// MaxOutputBytes caps both run() and call() output at 64 KiB, matching
	// code-runner's sandbox print budget.
	MaxOutputBytes = 64 << 10
)

// RunPayload is the JSON body sent to code-runner's POST /run endpoint.
type RunPayload struct {
	Script    string        `json:"script"`
	Endpoints []RunEndpoint `json:"endpoints"`
}

// Router sends a script execution payload to a single-use code-runner child
// actor via Substrate's atenet-router.
type Router interface {
	Run(ctx context.Context, target string, payload RunPayload) (string, error)
}

// RouterError categorizes a failed router or child script call.
type RouterError struct {
	Kind    string
	Status  int
	Message string
}

func (e *RouterError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Status != 0 {
		return fmt.Sprintf("router call failed: %s (status %d)", e.Kind, e.Status)
	}
	return "router call failed: " + e.Kind
}

// HTTPRouter posts /run payloads to a child actor through atenet-router mTLS.
type HTTPRouter struct {
	legacyEndpoints bool
	baseURL         string
	client          *http.Client
	maxResponse     int64
}

// NewHTTPRouter builds an HTTPRouter targeting an https atenet-router URL with
// mTLS client certificates.
func NewHTTPRouter(rawURL, template string, tlsCfg *tls.Config, maxResponse int64) (*HTTPRouter, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return nil, errors.New("router url must be an https URL without credentials")
	}
	if maxResponse <= 0 {
		maxResponse = MaxOutputBytes
	}
	transport := &http.Transport{
		Proxy:                  nil,
		DialContext:            (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		TLSClientConfig:        tlsCfg,
		TLSHandshakeTimeout:    5 * time.Second,
		MaxIdleConns:           16,
		MaxIdleConnsPerHost:    16,
		IdleConnTimeout:        30 * time.Second,
		MaxResponseHeaderBytes: 16 << 10,
		DisableCompression:     true,
	}
	return &HTTPRouter{
		legacyEndpoints: template == "code-runner",
		baseURL:         strings.TrimRight(u.String(), "/"),
		client: &http.Client{
			Transport:     transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		maxResponse: maxResponse,
	}, nil
}

func (r *HTTPRouter) Run(ctx context.Context, target string, payload RunPayload) (string, error) {
	if payload.Endpoints == nil {
		payload.Endpoints = []RunEndpoint{}
	}
	var wire any = payload
	if r.legacyEndpoints {
		urls := []string{}
		for _, ep := range payload.Endpoints {
			urls = append(urls, ep.URL)
		}
		wire = struct {
			Script    string   `json:"script"`
			Endpoints []string `json:"endpoints"`
		}{payload.Script, urls}
	}
	body, err := json.Marshal(wire)
	if err != nil {
		return "", &RouterError{Kind: "marshal"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.baseURL+"/run", bytes.NewReader(body))
	if err != nil {
		return "", &RouterError{Kind: "request"}
	}
	req.Header.Set(targetActorHeader, target)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "factory-run")

	resp, err := r.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", &RouterError{Kind: "timeout", Message: "script execution timed out"}
		}
		return "", &RouterError{Kind: "transport", Message: "code-runner router unreachable"}
	}
	defer resp.Body.Close()

	data, readErr := io.ReadAll(io.LimitReader(resp.Body, r.maxResponse+1))
	if readErr != nil {
		if ctx.Err() != nil {
			return "", &RouterError{Kind: "timeout", Message: "script execution timed out"}
		}
		return "", &RouterError{Kind: "read", Message: "failed reading script output"}
	}

	if resp.StatusCode == http.StatusBadRequest {
		// code-runner/server.mjs returns 400 with the bounded script error text.
		msg := strings.TrimSpace(truncateUTF8(string(data), 1024))
		if msg == "" {
			msg = "script execution failed"
		}
		return "", &RouterError{Kind: "script_error", Status: resp.StatusCode, Message: msg}
	}
	if resp.StatusCode != http.StatusOK {
		return "", &RouterError{Kind: "status", Status: resp.StatusCode}
	}
	for _, operation := range strings.Split(resp.Header.Get("X-Factory-Operations"), ",") {
		switch operation {
		case "browser", "extract", "decide":
			trace.SpanFromContext(ctx).SetAttributes(attribute.Bool("run.used."+operation, true))
		}
	}
	if int64(len(data)) > r.maxResponse {
		return truncateUTF8(string(data), int(r.maxResponse)) + fmt.Sprintf("\n[truncated at %d bytes]", r.maxResponse), nil
	}
	return string(data), nil
}

// truncateUTF8 trims s to at most limit bytes without splitting a UTF-8 rune.
func truncateUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := s[:limit]
	for len(cut) > 0 && cut[len(cut)-1]&0xC0 == 0x80 {
		cut = cut[:len(cut)-1]
	}
	if len(cut) > 0 && cut[len(cut)-1] >= 0xC0 {
		cut = cut[:len(cut)-1]
	}
	return cut
}
