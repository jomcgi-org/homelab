package homemanager

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	modelCallTimeout = 180 * time.Second
	maxModelAnswer   = 4 << 20
	maxOutputTokens  = 16_000
)

// modelClient calls the model broker with the OpenAI chat completions format.
// The broker holds the provider key, so this client has no credential.
type modelClient struct {
	url        string
	model      string
	http       *http.Client
	retryAfter time.Duration
}

func newModelClient(brokerURL, model string) *modelClient {
	return &modelClient{
		url: brokerURL + "/chat/completions", model: model,
		http: &http.Client{Timeout: modelCallTimeout}, retryAfter: 2 * time.Second,
	}
}

type modelMessage struct {
	Role       string      `json:"role"`
	Content    *string     `json:"content"`
	ToolCalls  []modelCall `json:"tool_calls,omitempty"`
	ToolCallID string      `json:"tool_call_id,omitempty"`
	// ReasoningDetails go back to the provider unchanged between tool rounds.
	ReasoningDetails json.RawMessage `json:"reasoning_details,omitempty"`
}

type modelCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type modelRequest struct {
	Model      string          `json:"model"`
	Messages   []modelMessage  `json:"messages"`
	Tools      json.RawMessage `json:"tools"`
	ToolChoice string          `json:"tool_choice"`
	MaxTokens  int             `json:"max_tokens"`
}

// complete asks for one answer. It tries again once when the broker is busy.
func (c *modelClient) complete(ctx context.Context, messages []modelMessage, toolChoice string) (modelMessage, error) {
	body, err := json.Marshal(modelRequest{c.model, messages, toolSchemas, toolChoice, maxOutputTokens})
	if err != nil {
		return modelMessage{}, err
	}
	message, status, err := c.post(ctx, body)
	if status == http.StatusServiceUnavailable || status == http.StatusTooManyRequests {
		select {
		case <-ctx.Done():
			return modelMessage{}, ctx.Err()
		case <-time.After(c.retryAfter):
		}
		message, _, err = c.post(ctx, body)
	}
	return message, err
}

func (c *modelClient) post(ctx context.Context, body []byte) (modelMessage, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return modelMessage{}, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return modelMessage{}, 0, fmt.Errorf("model broker: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxModelAnswer))
	if err != nil {
		return modelMessage{}, resp.StatusCode, fmt.Errorf("model broker: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return modelMessage{}, resp.StatusCode, fmt.Errorf("model broker: status %d: %.200s", resp.StatusCode, raw)
	}
	var answer struct {
		Choices []struct {
			Message modelMessage `json:"message"`
		} `json:"choices"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return modelMessage{}, resp.StatusCode, fmt.Errorf("model broker: %w", err)
	}
	if len(answer.Choices) == 0 {
		return modelMessage{}, resp.StatusCode, fmt.Errorf("model broker: no answer: %.200s", answer.Error)
	}
	message := answer.Choices[0].Message
	message.Role = "assistant"
	return message, resp.StatusCode, nil
}
