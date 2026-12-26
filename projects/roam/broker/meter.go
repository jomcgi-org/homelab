package broker

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
)

const (
	chargeHandleHeader = "X-Mesh-Charge-Handle"

	meterCallLimit = 10 * time.Second
	// meterLease must outlast the longest model call.
	meterLease = time.Hour
	// meteredCallDeadline keeps any metered provider call strictly below
	// meterLease so a stalled stream cannot outlive its reservation.
	meteredCallDeadline = 50 * time.Minute
	// Backoff of a settlement without an answer. The mesh counts a repeated
	// settlement once.
	firstSettleRetry       = 100 * time.Millisecond
	maxSettleRetry         = 5 * time.Second
	defaultLostAdmitWindow = 15 * time.Second
	// maxOpenCalls bounds what an outage of the mesh leaves to settle. At the
	// bound the meter admits no more calls.
	maxOpenCalls = 1000
)

var (
	chargeHandlePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	traceparentPattern  = regexp.MustCompile(`^[0-9a-f]{2}-([0-9a-f]{32})-[0-9a-f]{16}-[0-9a-f]{2}`)

	errMeterToken = errors.New("the session mesh token is not readable")
	errMeterFull  = errors.New("too many calls are not settled")
)

// unmeteredFields can change the model, apply unpriced service tiers, or invoke
// server-side tools with costs outside the token price table.
var unmeteredFields = []string{"models", "preset", "plugins", "service_tier", "tools", "tool_choice", "mcp_servers"}

// actorMeter reserves the cost of each model call of an actor through the
// session mesh and settles it after the call. The charge handle names the user
// request that caused the call, and the mesh finds the user to charge.
type actorMeter struct {
	url, tokenFile  string
	http            *http.Client
	logger          *slog.Logger
	lostAdmitWindow time.Duration // zero: defaultLostAdmitWindow

	mu   sync.Mutex
	open int // admitted, or perhaps admitted, and not settled
}

func newActorMeter(rawURL, tokenFile string, logger *slog.Logger) (*actorMeter, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("roam-broker: ActorMeterURL must be an http or https URL")
	}
	return &actorMeter{
		url:       strings.TrimRight(rawURL, "/"),
		tokenFile: tokenFile,
		logger:    logger,
		http: &http.Client{
			// No proxy and no redirect: the request carries a service credential.
			Transport:     &http.Transport{MaxIdleConnsPerHost: 8, MaxConnsPerHost: 64, IdleConnTimeout: 30 * time.Second},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// charge names who caused a call: the verified actor and its user request.
type charge struct {
	meter  *actorMeter
	actor  actorjwt.Identity
	handle string
	trace  string
}

// chargeFor returns false without exactly one well-formed charge handle.
func (m *actorMeter) chargeFor(r *http.Request, id actorjwt.Identity) (*charge, bool) {
	handles := r.Header.Values(chargeHandleHeader)
	if len(handles) != 1 || !chargeHandlePattern.MatchString(handles[0]) {
		return nil, false
	}
	c := &charge{meter: m, actor: id, handle: handles[0]}
	if match := traceparentPattern.FindStringSubmatch(r.Header.Get("Traceparent")); match != nil {
		c.trace = match[1]
	}
	return c, true
}

type admitRequest struct {
	ChargeHandle   string         `json:"charge_handle"`
	ActorUID       string         `json:"actor_uid"`
	ActivationID   string         `json:"activation_id"`
	SessionID      string         `json:"session_id"`
	RequestID      string         `json:"request_id"`
	TraceID        string         `json:"trace_id"`
	UnitKind       string         `json:"unit_kind"`
	EstimatedUnits int64          `json:"estimated_units"`
	CostBasis      meterCostBasis `json:"cost_basis"`
	TTLSeconds     int            `json:"ttl_seconds"`
}

type meterCostBasis struct {
	Model            string `json:"model"`
	CredentialSource string `json:"credential_source"`
}

type meterTokens struct {
	Input  int64 `json:"input_tokens"` // with the cached tokens
	Cached int64 `json:"cached_tokens"`
	Output int64 `json:"output_tokens"`
}

// settleRequest names the call by its handle, or by the request ID of an
// admission without an answer.
type settleRequest struct {
	Handle         string       `json:"handle,omitempty"`
	IdempotencyKey string       `json:"idempotency_key,omitempty"`
	ActualUnits    *int64       `json:"actual_units,omitempty"`
	Uncertain      bool         `json:"uncertain,omitempty"`
	Tokens         *meterTokens `json:"tokens,omitempty"`
}

// meteredCall is an admitted call. It ends as uncertain unless the broker
// learns its cost, so a lost answer never makes a call free.
type meteredCall struct {
	meter         *actorMeter
	id            string
	model, handle string
	sent          atomic.Bool // a part of the request can be at the provider
	cost          *int64
	tokens        *meterTokens
}

// refusal is the answer to the actor for a call that the meter did not admit.
type refusal struct {
	status int
	code   string
}

func (c *charge) admit(ctx context.Context, model string, estimate int64) (*meteredCall, *refusal) {
	m, id := c.meter, rand.Text()
	in := admitRequest{
		ChargeHandle: c.handle, ActorUID: c.actor.ActorUID, ActivationID: c.actor.ActorUID,
		SessionID: c.actor.ActorName, RequestID: id, TraceID: c.trace,
		UnitKind: "provider_cash_exposure", EstimatedUnits: estimate,
		CostBasis:  meterCostBasis{Model: model, CredentialSource: "openrouter"},
		TTLSeconds: int(meterLease.Seconds()),
	}
	if in.TraceID == "" {
		in.TraceID = id
	}
	err := errMeterFull
	if m.begin() {
		var out struct {
			Allowed bool   `json:"allowed"`
			Handle  string `json:"handle"`
		}
		err = m.post(ctx, "admit", in, &out)
		if err == nil && out.Allowed && out.Handle != "" {
			return &meteredCall{meter: m, id: id, model: model, handle: out.Handle}, nil
		}
		if err == nil {
			err = errors.New("the answer has no admission")
		}
		if finalAnswer(err) || errors.Is(err, errMeterToken) {
			m.end()
		} else {
			// The mesh can hold a reservation. The request ID is all that names it.
			go m.settle(id, settleRequest{IdempotencyKey: id})
		}
	}
	m.logger.Warn("roam-broker meter refused a call", "reservation_id", id, "actor_uid", c.actor.ActorUID, "err", err)
	switch answerStatus(err) {
	case http.StatusPaymentRequired:
		return nil, &refusal{http.StatusPaymentRequired, "user_budget_exceeded"}
	case http.StatusForbidden:
		return nil, &refusal{http.StatusForbidden, "invalid_charge_handle"}
	}
	return nil, &refusal{http.StatusServiceUnavailable, "meter_unavailable"}
}

// watch makes the request report when it can be at the provider.
func (c *meteredCall) watch(req *http.Request) *http.Request {
	return req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		WroteHeaderField: func(string, []string) { c.sent.Store(true) },
		WroteHeaders:     func() { c.sent.Store(true) },
	}))
}

// free is for a call that the provider refused or never got.
func (c *meteredCall) free() { c.cost = new(int64) }

func (c *meteredCall) used(u tokenUsage) {
	cost := costMicros(c.model, u)
	c.cost = &cost
	c.tokens = &meterTokens{Input: u.prompt(), Cached: u.cacheRead, Output: u.output}
}

// finish settles in the background, because the actor waits for the end of its
// answer until the handler returns.
func (c *meteredCall) finish() {
	in := settleRequest{Handle: c.handle, ActualUnits: c.cost, Uncertain: c.cost == nil, Tokens: c.tokens}
	go c.meter.settle(c.id, in)
}

func (m *actorMeter) begin() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.open >= maxOpenCalls {
		return false
	}
	m.open++
	return true
}

func (m *actorMeter) end() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.open--
}

func (m *actorMeter) lostWindow() time.Duration {
	if m.lostAdmitWindow > 0 {
		return m.lostAdmitWindow
	}
	return defaultLostAdmitWindow
}

// settle repeats a settlement until the mesh answers it. For a lost admission
// (no handle, only idempotency_key), 404 is retried across lostWindow() in case
// the remote admit RPC is still completing or a peer is briefly partitioned.
func (m *actorMeter) settle(id string, in settleRequest) {
	defer m.end()
	start := time.Now()
	if in.Handle == "" {
		// The admission can still be on its way.
		time.Sleep(firstSettleRetry)
	}
	for wait := firstSettleRetry; ; wait = min(2*wait, maxSettleRetry) {
		err := m.post(context.Background(), "settle", in, nil)
		switch {
		case err == nil:
			return
		case in.Handle == "" && answerStatus(err) == http.StatusNotFound:
			if time.Since(start) >= m.lostWindow() {
				return // the admission did not take effect within the uncertainty window
			}
		case finalAnswer(err) || time.Since(start) >= meterLease:
			m.logger.Error("roam-broker settlement given up", "reservation_id", id, "err", err)
			return
		}
		time.Sleep(wait)
	}
}

// drain waits until the mesh has confirmed each call.
func (m *actorMeter) drain(ctx context.Context) error {
	for {
		m.mu.Lock()
		open := m.open
		m.mu.Unlock()
		if open == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%d model calls are not settled", open)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// meterAnswer is an answer of the session mesh other than 200.
type meterAnswer struct {
	code int
	body string
}

func (e *meterAnswer) Error() string {
	return fmt.Sprintf("session mesh status %d: %q", e.code, e.body)
}

// answerStatus returns the status of an answer, and zero without one.
func answerStatus(err error) int {
	if answer, ok := errors.AsType[*meterAnswer](err); ok {
		return answer.code
	}
	return 0
}

// finalAnswer reports an answer that no retry can change. A server error and a
// lost answer say nothing about what the mesh holds.
func finalAnswer(err error) bool {
	code := answerStatus(err)
	return code >= 400 && code < 500
}

func (m *actorMeter) post(ctx context.Context, action string, in, out any) error {
	// The kubelet replaces the token before it expires, so read it each time.
	token, err := readTokenFile(m.tokenFile)
	if err != nil {
		return fmt.Errorf("%w: %w", errMeterToken, err)
	}
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, meterCallLimit)
	defer cancel()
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
		// The mesh answers with a fixed reason, never with input.
		return &meterAnswer{code: resp.StatusCode, body: string(answer[:min(len(answer), 200)])}
	}
	if out != nil && json.Unmarshal(answer, out) != nil {
		return fmt.Errorf("session mesh %s: the answer is not JSON", action)
	}
	return nil
}

// meteredMaxTokens validates the forwarded body for metered actor calls. It
// requires an explicit integer max_tokens within [1, maxMeteredOutputTokens] so
// the upstream ceiling always matches the worst-case reservation, and rejects
// unpriced request options.
func meteredMaxTokens(body []byte) (int64, string) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil {
		return 0, "invalid_json"
	}
	for _, name := range unmeteredFields {
		if _, ok := fields[name]; ok {
			return 0, "field_not_allowed"
		}
	}
	raw, ok := fields["max_tokens"]
	if !ok {
		return 0, "invalid_max_tokens"
	}
	var n float64
	if json.Unmarshal(raw, &n) != nil || n < 1 || n > maxMeteredOutputTokens || float64(int64(n)) != n {
		return 0, "invalid_max_tokens"
	}
	return int64(n), ""
}
