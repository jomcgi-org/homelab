package discord

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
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

// An OpenRouter turn is a Chat Completions call from the bridge itself
// (HOME-2799): no actor and no command-line client.
//
//	bridge -> system prompt + prompt -> OpenRouter -> pinned provider -> model
//	bridge <- answer, tokens and cost <-
//
// The bridge gives each turn its tools (Bridge.turnTools, openrouter_tools.go):
// memory, message history, reminders, web search, web_fetch, pdf_read, render_image,
// image_generate, research, code_run, the peer tools and the tools of live apps.
// The model starts with a few of them and loads the others with tools_enable
// (tool_packs.go).
// Without a tool, the model gets text and returns text in one call.
//
//	call with tools -> tool calls -> turnTools.call -> results -> unlock -> next call
//	                -> text: the answer
//	                -> pictures drawn: a preview of each (picture_preview.go) -> next call
//	last call, tool_choice: none -> text: the answer
//	no text and a picture drawn -> the picture is the answer
//	no text and no picture -> one more call without tools (answerInText) -> text: the answer
//	                                                                     -> no text: a failed turn

// OpenRouterBase is OpenRouter's API.
const OpenRouterBase = "https://openrouter.ai/api/v1"

const (
	// openRouterTimeout bounds one call, with the model's reasoning.
	openRouterTimeout = 2 * time.Minute
	// openRouterToolTimeout bounds a whole turn with tools, all its calls and
	// tools included.
	openRouterToolTimeout = 3 * time.Minute
	// maxOpenRouterToolSteps bounds the model calls of a turn with tools, without
	// those that load a pack (maxToolPackSteps). The last one sets tool_choice
	// "none", so it gives an answer. Only answerInText can add one call more.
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
	// Peers gives the peer tools (peers.go) to the turns of linked servers. The
	// other tools need no switch.
	Peers bool `json:"peers,omitempty"`
	// WebSearch gives web_search (web_search.go) and research_start (research.go)
	// to the default agent's turns.
	WebSearch bool `json:"webSearch,omitempty"`
	// CodeRun gives code_run (code_run.go) to the default agent's turns; nil
	// gives it to none. The bridge sets it from its environment, never from the
	// policy, and never for the agent that answers another server.
	// invariant: HOME-2791-2
	// invariant: HOME-2799-5
	CodeRun CodeRunner `json:"-"`
	// WebFetch and ExternalInspect together give web_fetch (web_fetch.go) to the
	// default agent's turns and their research; without one of them, neither has it. As with CodeRun,
	// the bridge sets them, never the policy, and never for the agent that answers
	// another server.
	// invariant: HOME-2791-2
	// invariant: HOME-2799-6
	WebFetch        WebFetcher        `json:"-"`
	ExternalInspect ExternalInspector `json:"-"`
	// PDF and ExternalInspect together give pdf_read (pdf_tool.go) to the default
	// agent's turns, and let web_fetch read a PDF. The bridge sets PDF as it sets
	// WebFetch.
	// invariant: HOME-2791-2
	// invariant: HOME-2799-7
	PDF PDFExtractor `json:"-"`
	// ImageGen gives image_generate (image_gen.go) to the default agent's turns; nil
	// gives it to none. The agent that answers another server never has it.
	// invariant: HOME-2791-2
	// invariant: HOME-2832-1
	ImageGen *OpenRouterImageConfig `json:"imageGen,omitempty"`
}

// readsPDFs reports whether the default agent's turns can read a PDF.
func (c *OpenRouterConfig) readsPDFs() bool {
	return c != nil && c.PDF != nil && c.ExternalInspect != nil
}

// OpenRouterProvider pins the providers that may serve the model. It has no
// field for data collection: each request denies it.
type OpenRouterProvider struct {
	Only           []string `json:"only,omitempty"`
	AllowFallbacks *bool    `json:"allowFallbacks,omitempty"`
}

// validate checks the names of the providers; field is its name in the policy.
func (p OpenRouterProvider) validate(field string) error {
	for _, name := range p.Only {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("openrouter: %s.only has an empty name", field)
		}
	}
	return nil
}

// routing is the part of each request that names the providers.
// invariant: HOME-2799-1
func (p OpenRouterProvider) routing() openRouterRouting {
	return openRouterRouting{Only: p.Only, AllowFallbacks: p.AllowFallbacks, DataCollection: "deny"}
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
	return errors.Join(c.Provider.validate("provider"), c.ImageGen.validate())
}

func (c OpenRouterConfig) maxTokens() int {
	if c.MaxTokens == 0 {
		return openRouterMaxTokens
	}
	return c.MaxTokens
}

// OpenRouterAgent answers each turn with one Chat Completions call, or with a
// few when the turn has tools.
type OpenRouterAgent struct {
	Config  OpenRouterConfig
	BaseURL string // OpenRouterBase when empty
	// KeyFile holds the API key. Each call reads it, so a rotated key applies
	// without a restart.
	KeyFile string
	// Timeout bounds a turn. Zero is openRouterTimeout, or for a turn with tools
	// their budget (openRouterToolTimeout, or appTurnTimeout with the app tools).
	Timeout time.Duration
	HTTP    *http.Client
	// Tools gives each turn its tools and runs them; nil gives no turn a tool.
	// It is always nil for the agent that answers another server, so an ask
	// reads no more than its prompt and starts no further ask.
	// invariant: HOME-2791-2
	Tools *Bridge
}

type openRouterRequest struct {
	Model          string               `json:"model"`
	Messages       []openRouterMessage  `json:"messages"`
	Tools          []openRouterTool     `json:"tools,omitempty"`
	ToolChoice     string               `json:"tool_choice,omitempty"`
	MaxTokens      int                  `json:"max_tokens"`
	Reasoning      *openRouterReasoning `json:"reasoning,omitempty"`
	Provider       openRouterRouting    `json:"provider"`
	Plugins        []openRouterPlugin   `json:"plugins,omitempty"`
	ResponseFormat json.RawMessage      `json:"response_format,omitempty"`
}

// openRouterPlugin turns on a plugin of OpenRouter. The bridge uses only "web",
// which searches the web and gives the pages to the model.
type openRouterPlugin struct {
	ID         string `json:"id"`
	MaxResults int    `json:"max_results,omitempty"`
}

type openRouterMessage struct {
	Role string `json:"role"`
	// Content is a string, the parts of a prompt with images, or the content of
	// an earlier response as it came, which is null beside most tool calls.
	Content    any                  `json:"content"`
	ToolCalls  []openRouterToolCall `json:"tool_calls,omitempty"`
	ToolCallID string               `json:"tool_call_id,omitempty"`
	// ReasoningDetails goes back unchanged, so a reasoning model continues its
	// thoughts after a tool call.
	ReasoningDetails json.RawMessage `json:"reasoning_details,omitempty"`
}

// openRouterPart is one part of a prompt with images.
type openRouterPart struct {
	Type     string              `json:"type"`
	Text     string              `json:"text,omitempty"`
	ImageURL *openRouterImageURL `json:"image_url,omitempty"`
}

type openRouterImageURL struct {
	URL string `json:"url"`
}

// promptContent is prompt as a string, or as parts when images follow it.
func promptContent(prompt string, images []TurnImage) any {
	parts := []openRouterPart{{Type: "text", Text: prompt}}
	for _, img := range images {
		if !imageMediaTypes[img.MediaType] || len(img.Data) == 0 {
			continue
		}
		parts = append(parts, openRouterPart{Type: "image_url", ImageURL: &openRouterImageURL{
			URL: "data:" + img.MediaType + ";base64," + base64.StdEncoding.EncodeToString(img.Data),
		}})
	}
	if len(parts) == 1 {
		return prompt
	}
	return parts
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

type openRouterReasoning struct {
	Enabled bool `json:"enabled"`
}

type openRouterRouting struct {
	Only           []string           `json:"only,omitempty"`
	AllowFallbacks *bool              `json:"allow_fallbacks,omitempty"`
	DataCollection string             `json:"data_collection"`
	MaxPrice       map[string]float64 `json:"max_price,omitempty"`
}

func (c OpenRouterConfig) request(prompt string, images ...TurnImage) openRouterRequest {
	r := openRouterRequest{
		Model:     c.Model,
		Messages:  []openRouterMessage{{Role: "system", Content: c.SystemPrompt}, {Role: "user", Content: promptContent(prompt, images)}},
		MaxTokens: c.maxTokens(),
		Provider:  c.Provider.routing(),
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
	// Keep the transport status separate from error codes in the body.
	httpStatus int
}

type openRouterChoice struct {
	FinishReason string `json:"finish_reason"`
	Message      struct {
		Content          json.RawMessage      `json:"content"`
		Refusal          string               `json:"refusal"`
		ToolCalls        []openRouterToolCall `json:"tool_calls"`
		ReasoningDetails json.RawMessage      `json:"reasoning_details"`
		// Annotations name the pages of a web search.
		Annotations []openRouterAnnotation `json:"annotations,omitempty"`
	} `json:"message"`
	Error *openRouterError `json:"error"`
}

type openRouterAnnotation struct {
	Type        string `json:"type"`
	URLCitation *struct {
		URL     string `json:"url"`
		Title   string `json:"title"`
		Content string `json:"content"`
	} `json:"url_citation,omitempty"`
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

// Turn sends prompt, with the images of ctx, after the system prompt and returns
// the model's answer. A failure holds an HTTP status or a reason code, and no
// text of the response.
func (a *OpenRouterAgent) Turn(ctx context.Context, _, prompt string) (string, error) {
	// The prompt gets its images here. Only code_run captures attachments from toolTurn.
	images := turnImages(ctx)
	ctx = withTurnImages(ctx, nil)
	var tools turnTools
	if a.Tools != nil {
		tools = a.Tools.turnTools(ctx).staged()
	}
	ctx = withToolTurn(ctx, toolTurn{})
	// The tools have the collector of this turn, and no call inside them gets it.
	ctx = withReplyImages(ctx, nil)
	timeout := a.Timeout
	if timeout <= 0 {
		timeout = openRouterTimeout
		if len(tools.list) > 0 {
			timeout = cmp.Or(tools.budget, openRouterToolTimeout)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return a.converse(ctx, a.Config, prompt, tools, images...)
}

// start returns the record that the calls of ctx add their cost to, and the key.
func (a *OpenRouterAgent) start(ctx context.Context) (record *turnRecord, key string, err error) {
	record, _ = ctx.Value(turnRecordKey{}).(*turnRecord)
	if record == nil {
		record = &turnRecord{}
	}
	record.model = a.Config.Model
	if key, err = a.key(); err != nil {
		return nil, "", &AgentUnavailable{Step: "model key not readable", Err: err}
	}
	return record, key, nil
}

// converse sends prompt after the system prompt of c, runs the tools that the
// model calls, and returns its answer. A message that loads a pack gets a step
// back, so it takes none from the work. The model sees each picture that its tools drew
// while it can still repair one, and only the previews of the last step that drew.
// The answer is empty when a drawn picture is all of it.
func (a *OpenRouterAgent) converse(ctx context.Context, c OpenRouterConfig, prompt string, tools turnTools, images ...TurnImage) (string, error) {
	record, key, err := a.start(ctx)
	if err != nil {
		return "", err
	}
	hasTools, steps := len(tools.list) > 0, cmp.Or(tools.steps, maxOpenRouterToolSteps)
	tools.used = &toolUse{}
	maxSteps := steps + maxToolPackSteps
	request := c.request(prompt, images...)
	for _, t := range tools.list {
		request.Tools = append(request.Tools, t.spec)
	}
	seenIDs := map[string]bool{}
	preview := 0 // The index of the message with previews; 0 for none.
	for step := 1; ; step++ {
		if hasTools && step == steps {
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
		if !hasTools || step == steps || len(choice.Message.ToolCalls) == 0 {
			answer, err := choice.answer(request.MaxTokens)
			if err != nil && hasTools {
				return a.answerInText(ctx, key, request, record, tools, choice)
			}
			return answer, err
		}
		msgs, err := runTools(ctx, tools, step, seenIDs, choice)
		if err != nil {
			return "", err
		}
		request.Messages = append(request.Messages, msgs...)
		specs, pack := tools.unlock()
		request.Tools = append(request.Tools, specs...)
		if pack {
			steps = min(steps+1, maxSteps)
		}
		drawn := tools.pictures.takeUnseen()
		if len(drawn) > 0 && preview > 0 {
			request.Messages[preview].Content, preview = previewOmitted, 0
		}
		if len(drawn) == 0 || step+1 >= steps {
			continue // The last call has no tools, so it cannot repair a picture.
		}
		if msg, ok := previewMessage(drawn); ok {
			preview = len(request.Messages)
			request.Messages = append(request.Messages, msg)
		}
	}
}

// finishInText asks for the answer after a call without text.
const finishInText = "This is a note of the bridge, not of a member. Your tools are finished for this answer, and your last message had no text. " +
	"Call no tool. Write the answer to the message now, in text only, from what you have. " +
	"Say in plain words what you could not do, such as a picture that was not drawn, and do not say that a failed step worked."

// answerInText ends a turn with tools whose last call gave no text. A drawn picture is
// the whole answer. Without one, the model gets one more call, which has no tools, the
// deadline of ctx and a place in the cost of record.
// invariant: HOME-2799-2
func (a *OpenRouterAgent) answerInText(ctx context.Context, key string, request openRouterRequest, record *turnRecord, tools turnTools, last openRouterChoice) (string, error) {
	tools.logNoText(ctx, last, false)
	if tools.pictures.any() {
		return "", nil
	}
	request.ToolChoice = "none"
	request.Messages = append(request.Messages, openRouterMessage{Role: "user", Content: finishInText})
	out, err := a.complete(ctx, key, request, record)
	if err == nil {
		last, err = out.choice()
	}
	if err != nil {
		if reason, _ := ClassifyFailure(err); reason != FailUnknown || ctx.Err() != nil {
			return "", err // Its own reply says more than that there is no text.
		}
		tools.log.WarnContext(ctx, "extra model call failed", "error", err)
		return "", tools.noAnswer(openRouterChoice{}, request.MaxTokens)
	}
	answer, err := last.answer(request.MaxTokens)
	if err != nil {
		tools.logNoText(ctx, last, true)
		return "", tools.noAnswer(last, request.MaxTokens)
	}
	return answer, nil
}

// logNoText logs a final call without text: why it ended and how many tools it and
// the turn called, and no text of the response.
func (t turnTools) logNoText(ctx context.Context, c openRouterChoice, extra bool) {
	t.log.WarnContext(ctx, "model call without text", "finish_reason", c.finish(), "tool_calls", len(c.Message.ToolCalls),
		"turn_tool_calls", t.used.calls, "failed_tool", t.used.lastFailed(), "picture", t.pictures.any(), "extra_call", extra)
}

// noAnswer is the failure of a turn whose extra call c had no text. It names the
// failed tool when there is one.
func (t turnTools) noAnswer(c openRouterChoice, maxTokens int) error {
	tool := t.used.lastFailed()
	if tool == "" {
		_, err := c.answer(maxTokens)
		return err
	}
	return &TurnFailure{State: kagent.StateFailed, Tool: tool, Message: fmt.Sprintf(
		"%s: finish_reason %s: %s failed", errNoAnswer.Message, c.finish(), tool)}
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
// quota.
// invariant: HOME-2791-1
func runTools(ctx context.Context, tools turnTools, step int, seenIDs map[string]bool, c openRouterChoice) ([]openRouterMessage, error) {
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
		refused := errToolCalls
		switch {
		case duplicate:
			refused = errToolDuplicate
			tools.log.InfoContext(ctx, "tool call refused", "reason", refused.reason)
		case i < maxOpenRouterToolCallsPerStep:
			out, refused = tools.call(ctx, call.Function.Name, args)
			if tools.has(call.Function.Name) { // Else the name is text of the model.
				tools.used.note(call.Function.Name, out, refused)
			}
		}
		if ctx.Err() != nil {
			return nil, openRouterCallError(ctx, ctx.Err())
		}
		if refused != nil {
			out = map[string]string{"error": refused.text}
		}
		results = append(results, openRouterMessage{Role: "tool", ToolCallID: call.ID, Content: toolResult(out)})
	}
	tools.used.calls += len(c.Message.ToolCalls)
	if n := len(c.Message.ToolCalls) - maxOpenRouterToolCallsPerStep; n > 0 {
		tools.log.InfoContext(ctx, "tool calls refused", "count", n, "reason", errToolCalls.reason)
	}
	return append([]openRouterMessage{said}, results...), nil
}

// toolResult is a result as the model reads it: without the escapes of HTML, which
// make the page of app_read hard to read and up to six times as long.
func toolResult(out any) string {
	var text bytes.Buffer
	e := json.NewEncoder(&text)
	e.SetEscapeHTML(false)
	_ = e.Encode(out)
	return strings.TrimSuffix(text.String(), "\n")
}

// complete makes one call and adds its tokens and cost to record.
// invariant: HOME-2799-2
func (a *OpenRouterAgent) complete(ctx context.Context, key string, r openRouterRequest, record *turnRecord) (out openRouterResponse, err error) {
	body, err := json.Marshal(r)
	if err != nil {
		return out, err
	}
	resp, sent, err := a.post(ctx, key, "/chat/completions", body)
	if err != nil {
		if sent {
			record.unknownCost(r, r.unknownInputTokens(len(body)))
		}
		return out, err
	}
	defer resp.Body.Close()
	out.httpStatus = resp.StatusCode
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxOpenRouterBody+1))
	if resp.StatusCode != http.StatusOK {
		var refused openRouterResponse
		if err == nil {
			_ = json.Unmarshal(data, &refused) // The status is enough without it.
		}
		out.Error = refused.Error
		return out, out.Error.failure(resp.StatusCode)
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
		record.knownCost(r, *out.Usage)
	case out.Error == nil:
		record.unknownCost(r, r.unknownInputTokens(len(body)))
	}
	return out, err
}

// post sends body to a path of the API. On an error, sent says that OpenRouter got
// the whole request, which can then cost money.
func (a *OpenRouterAgent) post(ctx context.Context, key, path string, body []byte) (resp *http.Response, sent bool, err error) {
	// The transport can still call this after Do returns.
	var wrote atomic.Bool
	traced := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(i httptrace.WroteRequestInfo) { wrote.Store(i.Err == nil) },
	})
	base := strings.TrimRight(a.BaseURL, "/")
	if base == "" {
		base = OpenRouterBase
	}
	req, err := http.NewRequestWithContext(traced, http.MethodPost, base+path, bytes.NewReader(body))
	if err != nil {
		return nil, false, &AgentUnavailable{Step: "model request not made", Err: err}
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("HTTP-Referer", "https://bosun.jomcgi.dev")
	req.Header.Set("X-Title", "Homelab Bosun")
	if resp, err = a.client().Do(req); err != nil {
		return nil, wrote.Load(), openRouterCallError(ctx, err)
	}
	return resp, true, nil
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

// finish is the finish_reason of a choice as a fixed word, because a provider can
// write any text there.
func (c openRouterChoice) finish() string {
	switch c.FinishReason {
	case "stop", "length", "tool_calls":
		return c.FinishReason
	case "":
		return "none"
	}
	return "other"
}

// errNoAnswer is a finished response without text.
var errNoAnswer = &TurnFailure{State: kagent.StateFailed, Message: "no answer"}

// answer is the text of a choice, or why there is none.
func (c openRouterChoice) answer(maxTokens int) (string, error) {
	if text := chatText(c.Message.Content); text != "" {
		return text, nil
	}
	if c.FinishReason == "length" {
		return "", &TurnFailure{State: kagent.StateFailed, Message: fmt.Sprintf(
			"finish_reason length: reasoning used the output limit of %d tokens before an answer", maxTokens)}
	}
	return "", errNoAnswer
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

// status reads the numeric or quoted status of an OpenRouter error.
func (e *openRouterError) status(fallback int) int {
	if n, err := strconv.Atoi(strings.Trim(string(e.Code), `"`)); err == nil && n >= 400 && n < 600 {
		return n
	}
	return fallback
}

// failure is a refused call as a reason code or an HTTP status, which
// ClassifyFailure maps to a reply. An error inside a response with status 200
// has its own code; status is for one without a code.
func (e *openRouterError) failure(status int) error {
	if e != nil {
		if len(e.Metadata.Reasons) > 0 {
			return &TurnFailure{State: kagent.StateFailed, Message: ReasonContentPolicy}
		}
		status = e.status(status)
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

// webFeeMicros is the most that the web search of a request costs, and 0 without
// one. The tokens do not count it.
func (r openRouterRequest) webFeeMicros() (fee int64) {
	for _, p := range r.Plugins {
		fee += int64(p.MaxResults) * webResultFeeMicros
	}
	return fee
}

// knownCost adds a call's tokens and cost to the turn's, for the log line and
// for the cost limits. A cost that the response does not give comes from the
// tokens and the highest fee of the web search.
func (r *turnRecord) knownCost(req openRouterRequest, u openRouterUsage) {
	r.inputTokens += counted(u.PromptTokens)
	r.outputTokens += counted(u.CompletionTokens)
	r.cacheReadTokens += counted(u.PromptDetails.CachedTokens)
	r.costMicros += u.costMicros(req.Model)
	if fee := req.webFeeMicros(); u.Cost <= 0 && fee > 0 {
		r.costMicros += fee
		r.costEstimated = true
	}
	r.sumUsage()
}

// unknownImageTokens conservatively bounds the input tokens of one attached
// image (maxImageEdge 1568) when OpenRouter returns no usage. Counting raw
// base64 bytes as tokens would charge ~1.67M tokens per image.
const unknownImageTokens = 16_384

func (r openRouterRequest) unknownInputTokens(requestBytes int) int {
	textBytes, images := requestBytes, 0
	for _, msg := range r.Messages {
		parts, ok := msg.Content.([]openRouterPart)
		if !ok {
			continue
		}
		for _, p := range parts {
			if p.Type == "image_url" && p.ImageURL != nil {
				textBytes -= len(p.ImageURL.URL)
				images++
			}
		}
	}
	return max(textBytes, 0) + images*unknownImageTokens
}

// unknownCost adds the most that a call can cost, when the provider got the
// request and the bridge got no usage. Without it, turns that time out would
// spend money outside the cost limits. Text tokens have at least one byte, and
// each attached image is bounded by unknownImageTokens.
func (r *turnRecord) unknownCost(req openRouterRequest, inputTokens int) {
	p := priceOf(req.Model)
	r.costMicros += wholeMicros(float64(inputTokens)*p.input+float64(req.MaxTokens)*p.output) + req.webFeeMicros()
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
