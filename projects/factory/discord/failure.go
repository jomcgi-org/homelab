package discord

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

// Failed turn reasons (HOME-504). Each failed turn gets one
// code from this closed set, from the error the bridge sees: the failure that
// a turn's command reports (harness text, never model or Discord text), a
// context deadline, or an agent that did not run. The code goes into the reply, a
// Prometheus counter and the archive's discord_turn_failure table, so a
// later turn can say why an earlier one failed.
//
//	error -> ClassifyFailure -> reason
//	  reply line (failureReply)  -> Discord
//	  counter {agent, reason}    -> Prometheus
//	  row (archive.Failure)      -> factory-db -> turn_failures tool
//
// The kagent fork's Hermes adapter publishes only allowlisted reasons in
// the status message (kagent#9, kagent#11): content_policy_blocked and
// insufficient_credits today. The other codes match the reason the fork
// would publish for them, and the egress scanner's own denial text; until
// the fork publishes them, a scanner denial is "Hermes turn failed" and
// classifies as unknown.
const (
	FailScanLimit        = "scan_limit"
	FailCredentialBlock  = "credential_block"
	FailPolicyBlock      = "policy_block"
	FailCredits          = "credits"
	FailRateLimit        = "rate_limit"
	FailUpstreamError    = "upstream_error"
	FailTimeout          = "timeout"
	FailAgentUnavailable = "agent_unavailable"
	FailNoText           = "no_text"      // the model finished without text or a picture
	FailOutputLimit      = "output_limit" // the output limit came before the text
	FailUnknown          = "unknown"
)

// FailureReasons is the closed set of reason codes, in match order.
var FailureReasons = []string{
	FailScanLimit, FailCredentialBlock, FailPolicyBlock, FailCredits, FailRateLimit,
	FailUpstreamError, FailTimeout, FailAgentUnavailable, FailNoText, FailOutputLimit, FailUnknown,
}

// Failure agents: which agent's turn failed.
const (
	FailAgentNormal   = "normal"
	FailAgentGloves   = "gloves"
	FailAgentOperator = "operator"
)

// statusMatches map text in a failed task's status message to a reason, in
// order. Each entry is a fixed reason code a harness may publish, or fixed
// text of the egress scanner (projects/platform-factory/substrate/egress-scan,
// scan.go) or of a provider error summary ("HTTP 429: ...").
var statusMatches = []struct{ text, reason string }{
	{ReasonContentPolicy, FailPolicyBlock},
	{ReasonNoCredits, FailCredits},
	{FailScanLimit, FailScanLimit},
	{"scan work limit", FailScanLimit},
	{FailCredentialBlock, FailCredentialBlock},
	{"credential pattern", FailCredentialBlock},
	{FailRateLimit, FailRateLimit},
	{"HTTP 429", FailRateLimit},
	// The broker has no login, or no grant, for the turn.
	{"HTTP 401", FailAgentUnavailable},
	{"HTTP 403", FailAgentUnavailable},
	{FailUpstreamError, FailUpstreamError},
	// The bridge writes these two (openrouter.go, direct_ate_turn.go).
	{"no answer", FailNoText},
	{"finish_reason length", FailOutputLimit},
}

// upstreamStatus is a provider error summary with a 5xx status.
var upstreamStatus = regexp.MustCompile(`\bHTTP 5[0-9][0-9]\b`)

// safeStatus is a status message that is safe to keep as detail: words,
// spaces, colons and reason codes only. A harness writes it; a message with
// any other character is not kept, so no quoted text can pass.
var safeStatus = regexp.MustCompile(`^[A-Za-z0-9_ :.-]{1,200}$`)

// stateName is an A2A task state, such as failed or canceled.
var stateName = regexp.MustCompile(`^[a-z_]{1,30}$`)

// MaxFailureDetail bounds a failure's detail.
const MaxFailureDetail = 200

// AgentUnavailable is a turn whose agent did not run or did not finish. Step is
// fixed text, which a failure's detail shows; Err is for the log only.
type AgentUnavailable struct {
	Step string
	Err  error
}

func (e *AgentUnavailable) Error() string { return "discord: " + e.Step + ": " + e.Err.Error() }

func (e *AgentUnavailable) Unwrap() error { return e.Err }

// ClassifyFailure returns the reason code of a failed turn's error and a
// short detail. The detail is fixed text, a kagent error name or a harness
// status message that passes safeStatus; it never holds prompt, model or
// Discord text.
func ClassifyFailure(err error) (reason, detail string) {
	if err == nil {
		return FailUnknown, ""
	}
	var f *TurnFailure
	if errors.As(err, &f) {
		state := strings.ToLower(strings.TrimPrefix(f.State, "TASK_STATE_"))
		if !stateName.MatchString(state) {
			state = "ended"
		}
		detail = "task " + state
		if safeStatus.MatchString(f.Message) {
			detail += ": " + f.Message
		}
		detail = cut(detail, MaxFailureDetail)
		for _, m := range statusMatches {
			if strings.Contains(f.Message, m.text) {
				if (m.reason == FailPolicyBlock || m.reason == FailCredits) && f.State != kagent.StateFailed {
					continue // As ContentBlocked and CreditsExhausted.
				}
				return m.reason, detail
			}
		}
		if upstreamStatus.MatchString(f.Message) {
			return FailUpstreamError, detail
		}
		return FailUnknown, detail
	}
	var u *AgentUnavailable
	switch {
	case errors.Is(err, context.Canceled):
		return FailUnknown, "turn cancelled"
	case errors.As(err, &u):
		return FailAgentUnavailable, u.Step
	case errors.Is(err, context.DeadlineExceeded):
		return FailTimeout, "no answer before the turn deadline"
	}
	for _, s := range []error{kagent.ErrPlacementWait, kagent.ErrNotAccepted, kagent.ErrRejected, kagent.ErrAmbiguous, kagent.ErrTaskNotFound, kagent.ErrResponseTooLarge} {
		if errors.Is(err, s) {
			return FailAgentUnavailable, s.Error()
		}
	}
	if strings.HasPrefix(err.Error(), "kagent: HTTP ") {
		// "kagent: HTTP <status>: <body>"; the body is not kept.
		status, _, _ := strings.Cut(strings.TrimPrefix(err.Error(), "kagent: HTTP "), ":")
		return FailAgentUnavailable, cut("kagent HTTP "+status, MaxFailureDetail)
	}
	return FailUnknown, ""
}

// failureLines are the reply lines, one per reason. policy_block on a
// normal turn and credits on a gloves-off turn keep their own flows
// (offer.go, credits.go); these lines are for the other cases.
var failureLines = map[string]string{
	FailScanLimit:        "The egress scanner refused this request: it was too large to scan.",
	FailCredentialBlock:  "The egress scanner refused this request: it looked like it held a credential.",
	FailPolicyBlock:      "The model's safety filter refused this request.",
	FailCredits:          "The model provider refused this request: the account is out of credits.",
	FailRateLimit:        "The model provider is rate limiting me; try again in a few minutes.",
	FailUpstreamError:    "The model provider failed to answer; try again in a few minutes.",
	FailTimeout:          "I ran out of time on that answer; try again, or ask for less.",
	FailAgentUnavailable: "My agent was not available; try again in a minute.",
	FailNoText:           "The model finished without an answer; try again, or ask in another way.",
	FailOutputLimit:      "I reached my output limit before I could write the answer; ask for less, or for one part at a time.",
	FailUnknown:          ReplyFailed,
}

// failedSteps are the replies of a no_text turn, by the tool that failed or by the
// pack of that tool (tool_packs.go).
var failedSteps = map[string]string{
	"render_image":   "I couldn't draw the picture; ask for a simpler one, or for the answer in text.",
	"image_generate": "I couldn't make the picture; try another description, or ask for the answer in text.",
	"code":           "I couldn't run the script for that answer; try again, or ask for a simpler calculation.",
	"web_search":     "I couldn't search the web for that answer; try again in a few minutes.",
	"web_fetch":      "I couldn't read the web page; try another link, or paste the text.",
	"pdf_read":       "I couldn't read the PDF; try again, or paste the part that matters.",
	"memory_recall":  "I couldn't search my memories for that answer; try again in a few minutes.",
	"history_search": "I couldn't search the messages for that answer; try again, or name the channel and the day.",
	"images":         "I couldn't search the images for that answer. Try again or name the channel and day.",
	"apps":           "I couldn't finish the work on the app; ask for the list of apps, then try again.",
	"notes":          "I couldn't finish the work on the notes; ask for the list of notes, then try again.",
	"reminders":      "I couldn't finish the work on the reminders; ask for your reminders, then try again.",
	"stats":          "I couldn't read the counts or messages for that answer; try again, or ask about fewer days.",
	"peers":          "I couldn't reach the linked server; try again in a few minutes.",
	"research":       "I couldn't start the research; try again in a few minutes.",
	"requests":       "I couldn't finish the work on the feature request; ask for its status, then try again.",
}

// failureText is the reply line of a failed turn: for no_text, the step that failed.
func failureText(reason string, err error) string {
	var f *TurnFailure
	if reason == FailNoText && errors.As(err, &f) {
		step := f.Tool
		if pack := packOf(step); pack != nil {
			step = pack.name
		}
		if line, ok := failedSteps[step]; ok {
			return line
		}
	}
	return FailureReply(reason)
}

// FailureReply is the reply line of a failed turn's reason.
func FailureReply(reason string) string {
	if s, ok := failureLines[reason]; ok {
		return s
	}
	return ReplyFailed
}

// FailureRecorder keeps failed turns (archive.Store.RecordFailure).
type FailureRecorder interface {
	RecordFailure(ctx context.Context, f archive.Failure) error
}

// TurnMetrics is the bridge's turn metrics.
type TurnMetrics struct {
	Failures *prometheus.CounterVec // agent, reason
}

// NewTurnMetrics registers the metrics with reg; a nil reg leaves them
// unregistered. Every agent and reason starts at zero, so a rate query sees
// the first failure.
func NewTurnMetrics(reg prometheus.Registerer) *TurnMetrics {
	m := &TurnMetrics{
		Failures: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_discord_turn_failures_total",
			Help: "Failed Discord turns, by agent (normal, gloves, operator) and reason code (failure.go).",
		}, []string{"agent", "reason"}),
	}
	for _, a := range []string{FailAgentNormal, FailAgentGloves, FailAgentOperator} {
		for _, r := range FailureReasons {
			m.Failures.WithLabelValues(a, r)
		}
	}
	if reg != nil {
		reg.MustRegister(m.Failures)
	}
	return m
}

// failureWriteTimeout bounds one failure row's write.
const failureWriteTimeout = 5 * time.Second

// turnFailed classifies err, counts it, keeps its row and returns its
// reason. A gloves-off failure keeps only its server, reason and time: no
// channel, message or detail, so nothing of a gloves-off turn reaches a
// normal turn through the turn_failures tool (one-way, HOME-938).
func (b *Bridge) turnFailed(ctx context.Context, l *slog.Logger, m Message, agent string, err error) string {
	reason, detail := ClassifyFailure(err)
	l.WarnContext(ctx, "turn failed", "reason", reason, "error", err)
	if b.TurnMetrics != nil {
		b.TurnMetrics.Failures.WithLabelValues(agent, reason).Inc()
	}
	if b.Failures == nil {
		return reason
	}
	f := archive.Failure{At: b.now(), GuildID: m.GuildID, Agent: agent, Reason: reason}
	if agent != FailAgentGloves {
		f.ChannelID, f.MessageID, f.Detail = m.ChannelID, m.ID, detail
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), failureWriteTimeout)
	defer cancel()
	if werr := b.Failures.RecordFailure(wctx, f); werr != nil {
		l.WarnContext(ctx, "turn failure not recorded", "reason", reason, "error", werr)
	}
	return reason
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
