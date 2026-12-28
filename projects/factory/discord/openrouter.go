package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptrace"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
)

// An OpenRouter turn is one Chat Completions call from the bridge itself
// (HOME-2799): no actor, no command-line client and no tools.
//
//	bridge -> system prompt + prompt -> OpenRouter -> pinned provider -> model
//	bridge <- answer, tokens and cost <-
//
// The model gets text and returns text, so Discord text can change what an
// answer says and nothing else.

// OpenRouterBase is OpenRouter's API.
const OpenRouterBase = "https://openrouter.ai/api/v1"

const (
	// openRouterTimeout bounds one call, with the model's reasoning.
	openRouterTimeout = 2 * time.Minute
	// openRouterMaxTokens is the default output limit. Reasoning counts in it, so
	// a low limit can leave no room for the answer.
	openRouterMaxTokens = 8192
	// maxOpenRouterBody bounds the response that the bridge reads.
	maxOpenRouterBody = 2 << 20
)

// OpenRouterConfig selects the model of the default agent and its provider.
type OpenRouterConfig struct {
	Model        string `json:"model"`
	SystemPrompt string `json:"systemPrompt"`
	// MaxTokens limits a turn's output, reasoning included; 0 means
	// openRouterMaxTokens.
	MaxTokens int                `json:"maxTokens,omitempty"`
	Reasoning bool               `json:"reasoning,omitempty"`
	Provider  OpenRouterProvider `json:"provider"`
}

// OpenRouterProvider pins the providers that may serve the model. It has no
// field for data collection: each request denies it.
type OpenRouterProvider struct {
	Only           []string `json:"only,omitempty"`
	AllowFallbacks *bool    `json:"allowFallbacks,omitempty"`
}

func (c OpenRouterConfig) validate() error {
	switch {
	case strings.TrimSpace(c.Model) == "":
		return errors.New("openrouter: model is required")
	case strings.TrimSpace(c.SystemPrompt) == "":
		return errors.New("openrouter: systemPrompt is required")
	case c.MaxTokens < 0:
		return fmt.Errorf("openrouter: maxTokens %d is negative", c.MaxTokens)
	}
	for _, p := range c.Provider.Only {
		if strings.TrimSpace(p) == "" {
			return errors.New("openrouter: provider.only has an empty name")
		}
	}
	return nil
}

func (c OpenRouterConfig) maxTokens() int {
	if c.MaxTokens == 0 {
		return openRouterMaxTokens
	}
	return c.MaxTokens
}

// OpenRouterAgent answers each turn with one Chat Completions call.
type OpenRouterAgent struct {
	Config  OpenRouterConfig
	BaseURL string // OpenRouterBase when empty
	// KeyFile holds the API key. Each call reads it, so a rotated key applies
	// without a restart.
	KeyFile string
	Timeout time.Duration // openRouterTimeout when zero
	HTTP    *http.Client
}

type openRouterRequest struct {
	Model     string               `json:"model"`
	Messages  []openRouterMessage  `json:"messages"`
	MaxTokens int                  `json:"max_tokens"`
	Reasoning *openRouterReasoning `json:"reasoning,omitempty"`
	Provider  openRouterRouting    `json:"provider"`
}

type openRouterMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type openRouterReasoning struct {
	Enabled bool `json:"enabled"`
}

type openRouterRouting struct {
	Only           []string `json:"only,omitempty"`
	AllowFallbacks *bool    `json:"allow_fallbacks,omitempty"`
	DataCollection string   `json:"data_collection"`
}

func (c OpenRouterConfig) request(prompt string) openRouterRequest {
	r := openRouterRequest{
		Model:     c.Model,
		Messages:  []openRouterMessage{{"system", c.SystemPrompt}, {"user", prompt}},
		MaxTokens: c.maxTokens(),
		Provider: openRouterRouting{
			Only:           c.Provider.Only,
			AllowFallbacks: c.Provider.AllowFallbacks,
			// invariant: HOME-2799-1
			DataCollection: "deny",
		},
	}
	if c.Reasoning {
		r.Reasoning = &openRouterReasoning{Enabled: true}
	}
	return r
}

// openRouterError is OpenRouter's error object. Its message can quote the
// prompt or the provider, so the bridge does not read it.
type openRouterError struct {
	Code     json.RawMessage `json:"code"`
	Metadata struct {
		// Reasons is set when moderation refused the prompt.
		Reasons []json.RawMessage `json:"reasons"`
	} `json:"metadata"`
}

type openRouterResponse struct {
	Choices []struct {
		FinishReason string `json:"finish_reason"`
		Message      struct {
			Content json.RawMessage `json:"content"`
			Refusal string          `json:"refusal"`
		} `json:"message"`
		Error *openRouterError `json:"error"`
	} `json:"choices"`
	Usage *openRouterUsage `json:"usage"`
	Error *openRouterError `json:"error"`
}

// openRouterUsage counts a call. PromptTokens includes the cached ones, and
// Cost is in US dollars.
type openRouterUsage struct {
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	PromptDetails    struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	Cost float64 `json:"cost"`
}

// known reports whether the response counted the call.
func (u *openRouterUsage) known() bool {
	return u != nil && (u.PromptTokens > 0 || u.CompletionTokens > 0 || u.Cost > 0)
}

// Turn sends prompt after the system prompt and returns the model's answer. A
// failure holds an HTTP status or a reason code, and no text of the response.
func (a *OpenRouterAgent) Turn(ctx context.Context, _, prompt string) (string, error) {
	record, _ := ctx.Value(turnRecordKey{}).(*turnRecord)
	if record == nil {
		record = &turnRecord{}
	}
	record.model = a.Config.Model

	key, err := a.key()
	if err != nil {
		return "", &AgentUnavailable{Step: "model key not readable", Err: err}
	}
	body, err := json.Marshal(a.Config.request(prompt))
	if err != nil {
		return "", err
	}
	timeout := a.Timeout
	if timeout <= 0 {
		timeout = openRouterTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// The transport can still call this after Do returns.
	var sent atomic.Bool
	traced := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(i httptrace.WroteRequestInfo) { sent.Store(i.Err == nil) },
	})
	base := strings.TrimRight(a.BaseURL, "/")
	if base == "" {
		base = OpenRouterBase
	}
	req, err := http.NewRequestWithContext(traced, http.MethodPost, base+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", &AgentUnavailable{Step: "model request not made", Err: err}
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("HTTP-Referer", "https://bosun.jomcgi.dev")
	req.Header.Set("X-Title", "Homelab Bosun")

	resp, err := a.client().Do(req)
	if err != nil {
		if sent.Load() {
			record.unknownCost(a.Config, len(body))
		}
		return "", openRouterCallError(ctx, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxOpenRouterBody+1))
	if resp.StatusCode != http.StatusOK {
		var refused openRouterResponse
		if err == nil {
			_ = json.Unmarshal(data, &refused) // The status is enough without it.
		}
		return "", refused.Error.failure(resp.StatusCode)
	}
	var out openRouterResponse
	switch {
	case err != nil:
		err = openRouterCallError(ctx, err)
	case len(data) > maxOpenRouterBody || json.Unmarshal(data, &out) != nil:
		// The error of Unmarshal can quote the response.
		err = &TurnFailure{State: kagent.StateFailed, Message: FailUpstreamError}
	}
	switch {
	case out.Usage.known():
		record.knownCost(a.Config.Model, *out.Usage)
	case out.Error == nil:
		record.unknownCost(a.Config, len(body))
	}
	if err != nil {
		return "", err
	}
	return out.answer(a.Config.maxTokens())
}

func (a *OpenRouterAgent) key() (string, error) {
	b, err := os.ReadFile(a.KeyFile)
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(string(b))
	if key == "" {
		return "", errors.New("the key file is empty")
	}
	return key, nil
}

// client follows no redirect, so the key and the prompt reach BaseURL only.
func (a *OpenRouterAgent) client() *http.Client {
	c := http.Client{}
	if a.HTTP != nil {
		c = *a.HTTP
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

// openRouterCallError keeps the end of the turn's context, which
// ClassifyFailure tells apart from a provider that did not answer.
func openRouterCallError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("discord: OpenRouter call: %w", ctx.Err())
	}
	return &AgentUnavailable{Step: "no response from OpenRouter", Err: err}
}

// answer is the text of the first choice, or why there is none. A refusal wins
// over text beside it, so no part of a refused answer reaches Discord.
func (r openRouterResponse) answer(maxTokens int) (string, error) {
	if r.Error != nil {
		return "", r.Error.failure(http.StatusBadGateway)
	}
	if len(r.Choices) == 0 {
		return "", &TurnFailure{State: kagent.StateFailed, Message: FailUpstreamError}
	}
	c := r.Choices[0]
	switch {
	case c.Error != nil:
		return "", c.Error.failure(http.StatusBadGateway)
	case c.FinishReason == "content_filter" || strings.TrimSpace(c.Message.Refusal) != "":
		return "", &TurnFailure{State: kagent.StateFailed, Message: ReasonContentPolicy}
	case c.FinishReason == "error":
		return "", &TurnFailure{State: kagent.StateFailed, Message: FailUpstreamError}
	}
	if text := chatText(c.Message.Content); text != "" {
		return text, nil
	}
	if c.FinishReason == "length" {
		return "", &TurnFailure{State: kagent.StateFailed, Message: fmt.Sprintf(
			"finish_reason length: reasoning used the output limit of %d tokens before an answer", maxTokens)}
	}
	return "", &TurnFailure{State: kagent.StateFailed, Message: "no answer"}
}

// chatText reads a message's content: a string, or a list of parts.
func chatText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return strings.TrimSpace(text)
	}
	var parts []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(content, &parts) // Anything else has no text.
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return strings.TrimSpace(b.String())
}

// failure is a refused call as a reason code or an HTTP status, which
// ClassifyFailure maps to a reply. An error inside a response with status 200
// has its own code; status is for one without a code.
func (e *openRouterError) failure(status int) error {
	if e != nil {
		if len(e.Metadata.Reasons) > 0 {
			return &TurnFailure{State: kagent.StateFailed, Message: ReasonContentPolicy}
		}
		if n, err := strconv.Atoi(strings.Trim(string(e.Code), `"`)); err == nil && n >= 400 && n < 600 {
			status = n
		}
	}
	switch status {
	case http.StatusPaymentRequired:
		return &TurnFailure{State: kagent.StateFailed, Message: "HTTP 402 " + ReasonNoCredits}
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return fmt.Errorf("discord: OpenRouter answered HTTP %d: %w", status, context.DeadlineExceeded)
	}
	return &TurnFailure{State: kagent.StateFailed, Message: "HTTP " + strconv.Itoa(status)}
}

// modelPrice is a model's price in US dollars for one million tokens, which is
// also the price of one token in millionths of a dollar.
type modelPrice struct{ input, output, cacheRead float64 }

// openRouterPrices has the published prices (2026-12-28) for a response without
// a cost. unknownPrice is for each other model.
var (
	openRouterPrices = map[string]modelPrice{
		"qwen/qwen4-35b-a3b": {input: 0.03, output: 0.18, cacheRead: 0.0015},
	}
	unknownPrice = modelPrice{input: 4, output: 20, cacheRead: 4}
)

func priceOf(model string) modelPrice {
	if p, ok := openRouterPrices[model]; ok {
		return p
	}
	return unknownPrice
}

// maxCounted keeps a count or a cost from a response far inside an int64.
const maxCounted = 1 << 40

func counted(n int64) int64 { return min(max(n, 0), maxCounted) }

// wholeMicros rounds a cost up to at least one micro-dollar. It does not round
// up for the error of a binary fraction.
func wholeMicros(micros float64) int64 {
	return int64(min(max(math.Ceil(micros-1e-6), 1), maxCounted))
}

func (u openRouterUsage) costMicros(model string) int64 {
	if u.Cost > 0 {
		return wholeMicros(u.Cost * 1e6)
	}
	p, input := priceOf(model), counted(u.PromptTokens)
	cached := min(counted(u.PromptDetails.CachedTokens), input)
	return wholeMicros(float64(input-cached)*p.input + float64(cached)*p.cacheRead + float64(counted(u.CompletionTokens))*p.output)
}

// knownCost keeps a call's tokens and cost, for the log line and for the cost
// limits.
func (r *turnRecord) knownCost(model string, u openRouterUsage) {
	r.inputTokens, r.outputTokens = counted(u.PromptTokens), counted(u.CompletionTokens)
	r.costMicros = u.costMicros(model)
	r.tokens = append(r.tokens, slog.Int64("input_tokens", r.inputTokens), slog.Int64("output_tokens", r.outputTokens))
	if cached := counted(u.PromptDetails.CachedTokens); cached > 0 {
		r.tokens = append(r.tokens, slog.Int64("cache_read_tokens", cached))
	}
	r.tokens = append(r.tokens, slog.Int64("cost_micros", r.costMicros))
}

// unknownCost counts the most that a call can cost, when the provider got the
// request and the bridge got no usage. Without it, turns that time out would
// spend money outside the cost limits. A token has at least one byte.
func (r *turnRecord) unknownCost(c OpenRouterConfig, requestBytes int) {
	p := priceOf(c.Model)
	r.costMicros = wholeMicros(float64(requestBytes)*p.input + float64(c.maxTokens())*p.output)
	r.tokens = append(r.tokens, slog.Int64("cost_micros", r.costMicros), slog.Bool("cost_estimated", true))
}
