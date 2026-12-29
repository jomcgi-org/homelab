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
	"github.com/jomcgi/homelab/projects/factory/discord/turnplace"
)

// An OpenRouter turn is a Chat Completions call from the bridge itself
// (HOME-2799): no actor and no command-line client.
//
//	bridge -> system prompt + prompt -> OpenRouter -> pinned provider -> model
//	bridge <- answer, tokens and cost <-
//
// Without tools, the model gets text and returns text in one call, so Discord
// text can change what an answer says and nothing else. Only a turn in an open
// channel of a linked server gets tools, and only the peer tools (HOME-2791):
//
//	call with tools -> tool calls -> Bridge.callPeerTool -> results -> next call
//	                -> text: the answer
//	last call, tool_choice: none -> text: the answer

// OpenRouterBase is OpenRouter's API.
const OpenRouterBase = "https://openrouter.ai/api/v1"

const (
	// openRouterTimeout bounds one call, with the model's reasoning.
	openRouterTimeout = 2 * time.Minute
	// openRouterToolTimeout bounds a whole turn with the peer tools, all its
	// calls and tools included.
	openRouterToolTimeout = 3 * time.Minute
	// maxOpenRouterToolSteps bounds the model calls of a turn with the peer
	// tools. The last one sets tool_choice "none", so it gives an answer.
	maxOpenRouterToolSteps = 6
	// maxOpenRouterToolCallsPerStep bounds the tools that run for one message.
	maxOpenRouterToolCallsPerStep = 4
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
	// Peers gives the peer tools (peers.go) to the turns of linked servers.
	Peers bool `json:"peers,omitempty"`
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

// OpenRouterAgent answers each turn with one Chat Completions call, or with a
// few when the turn has the peer tools.
type OpenRouterAgent struct {
	Config  OpenRouterConfig
	BaseURL string // OpenRouterBase when empty
	// KeyFile holds the API key. Each call reads it, so a rotated key applies
	// without a restart.
	KeyFile string
	// Timeout bounds a turn. Zero is openRouterTimeout, or openRouterToolTimeout
	// for a turn with the peer tools.
	Timeout time.Duration
	HTTP    *http.Client
	// Peers runs the peer tools; nil gives no turn a tool. It is always nil for
	// the agent that answers another server, so an ask starts no further ask.
	// invariant: HOME-2791-2
	Peers *Bridge
}

type openRouterRequest struct {
	Model      string               `json:"model"`
	Messages   []openRouterMessage  `json:"messages"`
	Tools      []openRouterTool     `json:"tools,omitempty"`
	ToolChoice string               `json:"tool_choice,omitempty"`
	MaxTokens  int                  `json:"max_tokens"`
	Reasoning  *openRouterReasoning `json:"reasoning,omitempty"`
	Provider   openRouterRouting    `json:"provider"`
}

type openRouterMessage struct {
	Role string `json:"role"`
	// Content is a string, or the content of an earlier response as it came,
	// which is null beside most tool calls.
	Content    any                  `json:"content"`
	ToolCalls  []openRouterToolCall `json:"tool_calls,omitempty"`
	ToolCallID string               `json:"tool_call_id,omitempty"`
	// ReasoningDetails goes back unchanged, so a reasoning model continues its
	// thoughts after a tool call.
	ReasoningDetails json.RawMessage `json:"reasoning_details,omitempty"`
}

type openRouterTool struct {
	Type     string             `json:"type"`
	Function openRouterFunction `json:"function"`
}

type openRouterFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type openRouterToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// openRouterPeerTools is PeerTools in the form of a Chat Completions request.
var openRouterPeerTools = func() []openRouterTool {
	var tools []openRouterTool
	for _, t := range PeerTools {
		tools = append(tools, openRouterTool{Type: "function", Function: openRouterFunction{t.Name, t.Description, t.InputSchema}})
	}
	return tools
}()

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
		Messages:  []openRouterMessage{{Role: "system", Content: c.SystemPrompt}, {Role: "user", Content: prompt}},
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
	Choices []openRouterChoice `json:"choices"`
	Usage   *openRouterUsage   `json:"usage"`
	Error   *openRouterError   `json:"error"`
}

type openRouterChoice struct {
	FinishReason string `json:"finish_reason"`
	Message      struct {
		Content          json.RawMessage      `json:"content"`
		Refusal          string               `json:"refusal"`
		ToolCalls        []openRouterToolCall `json:"tool_calls"`
		ReasoningDetails json.RawMessage      `json:"reasoning_details"`
	} `json:"message"`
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

// peerSource returns the server whose turn gets the peer tools. Only an open
// place of a linked server has them, and the place comes from the bridge.
// invariant: HOME-2791-1
func (a *OpenRouterAgent) peerSource(ctx context.Context) (guild string, ok bool) {
	if a.Peers == nil {
		return "", false
	}
	p, ok := ctx.Value(turnPlaceKey{}).(turnplace.Place)
	if !ok || p == (turnplace.Place{}) || p.Private || !a.Peers.Config.Peers.HasTargets(p.Server) {
		return "", false
	}
	return p.Server, true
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
	guild, peers := a.peerSource(ctx)
	timeout := a.Timeout
	if timeout <= 0 {
		timeout = openRouterTimeout
		if peers {
			timeout = openRouterToolTimeout
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	request := a.Config.request(prompt)
	if peers {
		request.Tools = openRouterPeerTools
	}
	seenIDs := map[string]bool{}
	for step := 1; ; step++ {
		if peers && step == maxOpenRouterToolSteps {
			request.ToolChoice = "none"
		}
		out, err := a.complete(ctx, key, request, record)
		if err != nil {
			return "", err
		}
		choice, err := out.choice()
		if err != nil {
			return "", err
		}
		if !peers || step == maxOpenRouterToolSteps || len(choice.Message.ToolCalls) == 0 {
			return choice.answer(a.Config.maxTokens())
		}
		msgs, err := a.runTools(ctx, guild, step, seenIDs, choice)
		if err != nil {
			return "", err
		}
		request.Messages = append(request.Messages, msgs...)
	}
}

func nextToolCallID(step, index int, reserved map[string]bool) string {
	id := fmt.Sprintf("call_%d_%d", step, index)
	for n := 1; reserved[id]; n++ {
		id = fmt.Sprintf("call_%d_%d_%d", step, index, n)
	}
	reserved[id] = true
	return id
}

// runTools runs the tool calls of one message, and returns that message with a
// result for each call. A refused call is a result too, so the model can go on.
// If the turn context ends, dispatch stops immediately so later calls spend no
// peer quota.
// invariant: HOME-2791-1
func (a *OpenRouterAgent) runTools(ctx context.Context, guild string, step int, seenIDs map[string]bool, c openRouterChoice) ([]openRouterMessage, error) {
	said := openRouterMessage{Role: "assistant"}
	if len(c.Message.Content) > 0 {
		said.Content = c.Message.Content
	}
	if d := c.Message.ReasoningDetails; string(d) != "null" {
		said.ReasoningDetails = d
	}
	reserved := make(map[string]bool, len(seenIDs)+len(c.Message.ToolCalls))
	for id := range seenIDs {
		reserved[id] = true
	}
	for _, call := range c.Message.ToolCalls {
		if call.ID != "" {
			reserved[call.ID] = true
		}
	}
	var results []openRouterMessage
	inMessage := make(map[string]bool, len(c.Message.ToolCalls))
	for i, call := range c.Message.ToolCalls {
		if ctx.Err() != nil {
			return nil, openRouterCallError(ctx, ctx.Err())
		}
		call.Type = "function"
		rawID := call.ID
		duplicate := rawID != "" && inMessage[rawID]
		if rawID != "" {
			inMessage[rawID] = true
		}
		if rawID == "" || duplicate || seenIDs[rawID] {
			call.ID = nextToolCallID(step, i, reserved)
		}
		seenIDs[call.ID] = true
		args := strings.TrimSpace(call.Function.Arguments)
		if args == "" {
			args = "{}"
		}
		// A provider can refuse a request whose earlier arguments are no object.
		var object map[string]json.RawMessage
		if call.Function.Arguments = args; json.Unmarshal([]byte(args), &object) != nil || object == nil {
			call.Function.Arguments = "{}"
		}
		said.ToolCalls = append(said.ToolCalls, call)

		var out any
		refused := errPeerCalls
		switch {
		case duplicate:
			refused = errPeerDuplicate
			a.Peers.Log.InfoContext(ctx, "tool call refused", "from_guild", guild, "reason", refused.reason)
		case i < maxOpenRouterToolCallsPerStep:
			out, refused = a.Peers.callPeerTool(ctx, a.Peers.Log, guild, call.Function.Name, args)
		}
		if ctx.Err() != nil {
			return nil, openRouterCallError(ctx, ctx.Err())
		}
		if refused != nil {
			out = map[string]string{"error": refused.text}
		}
		text, _ := json.Marshal(out)
		results = append(results, openRouterMessage{Role: "tool", ToolCallID: call.ID, Content: string(text)})
	}
	if n := len(c.Message.ToolCalls) - maxOpenRouterToolCallsPerStep; n > 0 {
		a.Peers.Log.InfoContext(ctx, "tool calls refused", "from_guild", guild, "count", n, "reason", errPeerCalls.reason)
	}
	return append([]openRouterMessage{said}, results...), nil
}

// complete makes one call and adds its tokens and cost to record.
func (a *OpenRouterAgent) complete(ctx context.Context, key string, r openRouterRequest, record *turnRecord) (out openRouterResponse, err error) {
	body, err := json.Marshal(r)
	if err != nil {
		return out, err
	}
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
		return out, &AgentUnavailable{Step: "model request not made", Err: err}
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
		return out, openRouterCallError(ctx, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxOpenRouterBody+1))
	if resp.StatusCode != http.StatusOK {
		var refused openRouterResponse
		if err == nil {
			_ = json.Unmarshal(data, &refused) // The status is enough without it.
		}
		return out, refused.Error.failure(resp.StatusCode)
	}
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
	return out, err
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

// choice is the first choice, or why it is of no use. A refusal wins over text
// and tool calls beside it, so no part of a refused answer reaches Discord and
// no tool of it runs.
func (r openRouterResponse) choice() (c openRouterChoice, err error) {
	if r.Error != nil {
		return c, r.Error.failure(http.StatusBadGateway)
	}
	if len(r.Choices) == 0 {
		return c, &TurnFailure{State: kagent.StateFailed, Message: FailUpstreamError}
	}
	c = r.Choices[0]
	switch {
	case c.Error != nil:
		return c, c.Error.failure(http.StatusBadGateway)
	case c.FinishReason == "content_filter" || strings.TrimSpace(c.Message.Refusal) != "":
		return c, &TurnFailure{State: kagent.StateFailed, Message: ReasonContentPolicy}
	case c.FinishReason == "error":
		return c, &TurnFailure{State: kagent.StateFailed, Message: FailUpstreamError}
	}
	return c, nil
}

// answer is the text of a choice, or why there is none.
func (c openRouterChoice) answer(maxTokens int) (string, error) {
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

// knownCost adds a call's tokens and cost to the turn's, for the log line and
// for the cost limits.
func (r *turnRecord) knownCost(model string, u openRouterUsage) {
	r.inputTokens += counted(u.PromptTokens)
	r.outputTokens += counted(u.CompletionTokens)
	r.cacheReadTokens += counted(u.PromptDetails.CachedTokens)
	r.costMicros += u.costMicros(model)
	r.sumUsage()
}

// unknownCost adds the most that a call can cost, when the provider got the
// request and the bridge got no usage. Without it, turns that time out would
// spend money outside the cost limits. A token has at least one byte.
func (r *turnRecord) unknownCost(c OpenRouterConfig, requestBytes int) {
	p := priceOf(c.Model)
	r.costMicros += wholeMicros(float64(requestBytes)*p.input + float64(c.maxTokens())*p.output)
	r.costEstimated = true
	r.sumUsage()
}

// sumUsage sets the log attributes to the sums of all calls so far.
func (r *turnRecord) sumUsage() {
	r.tokens = nil
	if !r.costEstimated || r.inputTokens+r.outputTokens > 0 {
		r.tokens = append(r.tokens, slog.Int64("input_tokens", r.inputTokens), slog.Int64("output_tokens", r.outputTokens))
	}
	if r.cacheReadTokens > 0 {
		r.tokens = append(r.tokens, slog.Int64("cache_read_tokens", r.cacheReadTokens))
	}
	r.tokens = append(r.tokens, slog.Int64("cost_micros", r.costMicros))
	if r.costEstimated {
		r.tokens = append(r.tokens, slog.Bool("cost_estimated", true))
	}
}
