// Package stream consumes live turn SSE events from factory-artifacts
// (/v1/turns/{turn_id}/stream) for Bosun's direct-ATE worker pools.
package stream

import (
	"bufio"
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
)

// Event mirrors factory-artifacts/sse.Event delivered over GET /v1/turns/{turn_id}/stream.
type Event struct {
	ID        int64           `json:"id"`
	TurnID    string          `json:"turn_id"`
	Type      string          `json:"type"`
	Seq       int64           `json:"seq,omitempty"`
	Text      string          `json:"text,omitempty"`
	ToolName  string          `json:"tool_name,omitempty"`
	ToolID    string          `json:"tool_id,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	Timestamp time.Time       `json:"timestamp"`
}

// Usage captures token accounting reported on "usage" events.
type Usage struct {
	InputTokens  int64 `json:"input_tokens,omitempty"`
	OutputTokens int64 `json:"output_tokens,omitempty"`
	CachedTokens int64 `json:"cached_tokens,omitempty"`
}

// TurnSummary aggregates text, event counts, and usage from a completed SSE stream.
type TurnSummary struct {
	TurnID      string
	Text        string
	LastEventID int64
	EventCount  int
	Usage       Usage
	Done        bool
}

// Client streams incremental turn events from factory-artifacts.
type Client struct {
	BaseURL    string
	TokenFile  string
	HTTPClient *http.Client
}

// NewClient validates baseURL and builds a streaming Client.
func NewClient(baseURL, tokenFile string) (*Client, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("stream: invalid artifacts base url %q", baseURL)
	}
	return &Client{
		BaseURL:    trimmed,
		TokenFile:  strings.TrimSpace(tokenFile),
		HTTPClient: &http.Client{Timeout: 0},
	}, nil
}

// StreamURL returns the canonical SSE endpoint URL for turnID.
func (c *Client) StreamURL(turnID string) (string, error) {
	id := strings.TrimSpace(turnID)
	if id == "" || strings.ContainsAny(id, "/\\ \t\r\n") || id == "." || id == ".." {
		return "", fmt.Errorf("stream: invalid turn_id %q", turnID)
	}
	return c.BaseURL + "/v1/turns/" + url.PathEscape(id) + "/stream", nil
}

// Consume subscribes to GET /v1/turns/{turn_id}/stream starting after lastEventID,
// invokes onEvent for each decoded SSE event, and returns an aggregated TurnSummary.
func (c *Client) Consume(ctx context.Context, turnID string, lastEventID int64, onEvent func(Event) error) (TurnSummary, error) {
	endpoint, err := c.StreamURL(turnID)
	if err != nil {
		return TurnSummary{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return TurnSummary{}, fmt.Errorf("stream: build request: %w", err)
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")
	if lastEventID > 0 {
		req.Header.Set("Last-Event-ID", strconv.FormatInt(lastEventID, 10))
	}
	if c.TokenFile != "" {
		raw, err := os.ReadFile(c.TokenFile)
		if err != nil {
			return TurnSummary{}, fmt.Errorf("stream: read token file: %w", err)
		}
		tok := strings.TrimSpace(string(raw))
		if tok == "" {
			return TurnSummary{}, errors.New("stream: token file is empty")
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	hc := c.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 0}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return TurnSummary{}, fmt.Errorf("stream: dial %s: %w", endpoint, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return TurnSummary{}, fmt.Errorf("stream: unexpected status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	return parseStream(ctx, turnID, resp.Body, onEvent)
}

func parseStream(ctx context.Context, turnID string, r io.Reader, onEvent func(Event) error) (TurnSummary, error) {
	reader := bufio.NewReaderSize(r, 64*1024)
	summary := TurnSummary{TurnID: turnID}
	var textBuf strings.Builder

	var (
		frameID    int64
		frameEvent string
		dataLines  []string
	)

	dispatch := func() (bool, error) {
		if len(dataLines) == 0 {
			frameID = 0
			frameEvent = ""
			return false, nil
		}
		payload := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		id := frameID
		evType := frameEvent
		frameID = 0
		frameEvent = ""

		if strings.TrimSpace(payload) == "" {
			return false, nil
		}
		var ev Event
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			return false, fmt.Errorf("stream: decode event json: %w", err)
		}
		if ev.ID == 0 && id > 0 {
			ev.ID = id
		}
		if ev.Type == "" && evType != "" {
			ev.Type = evType
		}
		if ev.TurnID == "" {
			ev.TurnID = turnID
		}

		if ev.ID > summary.LastEventID {
			summary.LastEventID = ev.ID
		}
		summary.EventCount++

		switch ev.Type {
		case "text":
			textBuf.WriteString(ev.Text)
		case "usage":
			var u Usage
			if len(ev.Payload) > 0 && json.Unmarshal(ev.Payload, &u) == nil {
				summary.Usage.InputTokens += u.InputTokens
				summary.Usage.OutputTokens += u.OutputTokens
				summary.Usage.CachedTokens += u.CachedTokens
			}
		case "done":
			summary.Done = true
		}

		if onEvent != nil {
			if err := onEvent(ev); err != nil {
				return false, err
			}
		}
		return ev.Type == "done", nil
	}

	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			trimmed := strings.TrimRight(line, "\r\n")
			switch {
			case trimmed == "":
				done, derr := dispatch()
				if derr != nil {
					return summary, derr
				}
				if done {
					summary.Text = textBuf.String()
					return summary, nil
				}
			case strings.HasPrefix(trimmed, ":"):
				// SSE comment / keepalive.
			case strings.HasPrefix(trimmed, "id:"):
				rawID := strings.TrimSpace(strings.TrimPrefix(trimmed, "id:"))
				if parsed, perr := strconv.ParseInt(rawID, 10, 64); perr == nil {
					frameID = parsed
				}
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
				if _, derr := dispatch(); derr != nil {
					return summary, derr
				}
				summary.Text = textBuf.String()
				return summary, nil
			}
			if ctx.Err() != nil {
				return summary, ctx.Err()
			}
			return summary, fmt.Errorf("stream: read sse: %w", err)
		}
	}
}
