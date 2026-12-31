package discord

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

func failed(msg string) error { return &TurnFailure{State: kagent.StateFailed, Message: msg} }

func TestClassifyFailure(t *testing.T) {
	cases := []struct {
		err    error
		reason string
		detail string
	}{
		{blockedErr, FailPolicyBlock, "task failed: Hermes turn failed: content_policy_blocked"},
		{noCreditsErr, FailCredits, "task failed: Hermes turn failed: insufficient_credits"},
		{&TurnFailure{State: kagent.StateCanceled, Message: "Hermes turn failed: " + ReasonNoCredits}, FailUnknown, "task canceled: Hermes turn failed: insufficient_credits"},
		{failed("Hermes turn failed: scan_limit"), FailScanLimit, "task failed: Hermes turn failed: scan_limit"},
		{failed("HTTP 503: request exceeds scan work limit"), FailScanLimit, "task failed: HTTP 503: request exceeds scan work limit"},
		{failed("Hermes turn failed: credential_block"), FailCredentialBlock, ""},
		{failed("HTTP 403: request contains a credential pattern"), FailCredentialBlock, ""},
		{failed("Hermes turn failed: rate_limit"), FailRateLimit, ""},
		{failed("HTTP 429: slow down"), FailRateLimit, ""},
		{failed("Hermes turn failed: upstream_error"), FailUpstreamError, ""},
		{failed("HTTP 502: bad gateway"), FailUpstreamError, ""},
		// 2026-11-30 11:02:57Z: the fork publishes no reason for a
		// scanner denial yet.
		{failed("Hermes turn failed"), FailUnknown, "task failed: Hermes turn failed"},
		{&TurnFailure{State: kagent.StateFailed}, FailUnknown, "task failed"},
		{fmt.Errorf("poll: %w", context.DeadlineExceeded), FailTimeout, "no answer before the turn deadline"},
		// An agent that did not start in time never had the task.
		{&AgentUnavailable{Step: "actor not started", Err: context.DeadlineExceeded}, FailAgentUnavailable, "actor not started"},
		{fmt.Errorf("%w: busy", kagent.ErrRejected), FailAgentUnavailable, "kagent: send rejected"},
		{errors.New(`kagent: HTTP 500: {"error":"the prompt said hello"}`), FailAgentUnavailable, "kagent HTTP 500"},
		{errors.New("something else"), FailUnknown, ""},
		{errNoAnswer, FailNoText, "task failed: no answer"},
		{failed("no answer: finish_reason length: render_image failed"), FailNoText, "task failed: no answer: finish_reason length: render_image failed"},
		{failed("finish_reason length: reasoning used the output limit"), FailOutputLimit, ""},
	}
	for _, c := range cases {
		reason, detail := ClassifyFailure(c.err)
		if reason != c.reason || (c.detail != "" && detail != c.detail) {
			t.Errorf("ClassifyFailure(%v) = %q, %q; want %q, %q", c.err, reason, detail, c.reason, c.detail)
		}
	}
	// Agreement with the existing checks.
	for _, err := range []error{blockedErr, noCreditsErr, failed("Hermes turn failed"), &TurnFailure{State: kagent.StateCanceled, Message: ReasonContentPolicy}} {
		r, _ := ClassifyFailure(err)
		if (r == FailPolicyBlock) != ContentBlocked(err) || (r == FailCredits) != CreditsExhausted(err) {
			t.Errorf("%v: reason %q disagrees with ContentBlocked/CreditsExhausted", err, r)
		}
	}
}

// The detail never carries text that a harness did not write in its fixed
// form: a status message with quotes, newlines or other characters is cut
// to the task state.
func TestFailureDetailDropsFreeText(t *testing.T) {
	for _, msg := range []string{
		`HTTP 400: {"error":"your prompt 'tell me a secret' was refused"}`,
		"Hermes turn failed\nuser said: hi",
		strings.Repeat("a", 300),
	} {
		_, detail := ClassifyFailure(failed(msg))
		if detail != "task failed" {
			t.Errorf("detail of %q = %q", msg, detail)
		}
	}
	if _, d := ClassifyFailure(errors.New("prompt text here")); d != "" {
		t.Errorf("detail of an unknown error = %q", d)
	}
}

func TestEveryReasonHasAReplyLine(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range FailureReasons {
		line := FailureReply(r)
		if line == "" || (r != FailUnknown && line == ReplyFailed) || seen[line] {
			t.Errorf("reason %q: line %q", r, line)
		}
		seen[line] = true
	}
	if FailureReply("bogus") != ReplyFailed {
		t.Error("an unknown reason has no fallback line")
	}
	if !strings.Contains(FailureReply(FailScanLimit), "too large to scan") {
		t.Error("the scan limit line does not say why")
	}
}

type failureLog struct {
	mu   sync.Mutex
	rows []archive.Failure
}

func (f *failureLog) RecordFailure(_ context.Context, r archive.Failure) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows = append(f.rows, r)
	return nil
}

func (f *failureLog) all() []archive.Failure {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]archive.Failure(nil), f.rows...)
}

// A failed normal turn says why, counts the reason and keeps a row with
// its message and detail.
func TestAFailedTurnSaysWhyAndIsRecorded(t *testing.T) {
	b, _, rep := newBridge(&fakeAgent{err: failed("HTTP 503: request exceeds scan work limit")})
	log := &failureLog{}
	b.Failures, b.TurnMetrics = log, NewTurnMetrics(prometheus.NewRegistry())
	b.Turn(context.Background(), tagged("7", "a long question"))
	if len(rep.sent) != 1 || rep.sent[0].Components[0].Content != FailureReply(FailScanLimit) {
		t.Fatalf("sent %+v, want the scan limit line", rep.sent)
	}
	rows := log.all()
	if len(rows) != 1 || rows[0].Agent != FailAgentNormal || rows[0].Reason != FailScanLimit ||
		rows[0].ChannelID != channel || rows[0].MessageID != "7" || rows[0].GuildID != guild || rows[0].Detail == "" {
		t.Fatalf("rows = %+v", rows)
	}
	if strings.Contains(rows[0].Detail, "long question") {
		t.Errorf("detail holds message text: %q", rows[0].Detail)
	}
	if got := testutil.ToFloat64(b.TurnMetrics.Failures.WithLabelValues(FailAgentNormal, FailScanLimit)); got != 1 {
		t.Errorf("counter = %v", got)
	}
}

// A blocked turn keeps its own reply and is recorded as policy_block.
func TestABlockedTurnIsRecordedAsPolicyBlock(t *testing.T) {
	b, _, rep := newBridge(&fakeAgent{err: blockedErr})
	log := &failureLog{}
	b.Failures = log
	b.Turn(context.Background(), tagged("8", "spicy"))
	if len(rep.sent) != 1 || rep.sent[0].Components[0].Content != ReplyBlocked {
		t.Fatalf("sent %+v, want the blocked reply", rep.sent)
	}
	if rows := log.all(); len(rows) != 1 || rows[0].Reason != FailPolicyBlock {
		t.Errorf("rows = %+v", rows)
	}
}

// A failed gloves-off turn says why with the gloves-off footer, and its row
// keeps only the server, reason and time (one-way, HOME-938).
func TestAFailedGlovesOffTurnKeepsOnlyTheReason(t *testing.T) {
	b, _, rep, _, ctx, cancel := creditsBridge(t, failed("Hermes turn failed: scan_limit"))
	defer cancel()
	log := &failureLog{}
	b.Failures, b.TurnMetrics = log, NewTurnMetrics(nil)
	b.Handle(ctx, byJoe(tagged("2", "a long joke")))
	waitFor(t, func() bool { return len(rep.texts()) == 2 })
	cancel()
	b.Wait()
	if got := rep.texts()[1]; !strings.HasPrefix(got, FailureReply(FailScanLimit)) || !IsUnsafeReply(got) {
		t.Errorf("reply = %q", got)
	}
	rows := log.all()
	if len(rows) != 1 || rows[0].Agent != FailAgentGloves || rows[0].Reason != FailScanLimit || rows[0].GuildID != guild ||
		rows[0].ChannelID != "" || rows[0].MessageID != "" || rows[0].Detail != "" {
		t.Errorf("rows = %+v, want only server, reason and time", rows)
	}
	if got := testutil.ToFloat64(b.TurnMetrics.Failures.WithLabelValues(FailAgentGloves, FailScanLimit)); got != 1 {
		t.Errorf("counter = %v", got)
	}
}

// Out of credits keeps the notice and 🔄 flow, and is recorded.
func TestNoCreditsIsRecordedAndKeepsTheNotice(t *testing.T) {
	b, _, rep, _, ctx, cancel := creditsBridge(t, noCreditsErr)
	defer cancel()
	log := &failureLog{}
	b.Failures = log
	b.Handle(ctx, byJoe(tagged("2", "a joke")))
	waitFor(t, func() bool { return len(rep.texts()) == 2 })
	cancel()
	b.Wait()
	if got := rep.texts()[1]; !strings.HasPrefix(got, ReplyNoCredits) {
		t.Errorf("notice = %q", got)
	}
	if rows := log.all(); len(rows) != 1 || rows[0].Reason != FailCredits || rows[0].Agent != FailAgentGloves {
		t.Errorf("rows = %+v", rows)
	}
}

func TestTurnMetricsStartAtZero(t *testing.T) {
	reg := prometheus.NewRegistry()
	NewTurnMetrics(reg)
	n, err := testutil.GatherAndCount(reg, "factory_discord_turn_failures_total")
	if err != nil || n != 3*len(FailureReasons) {
		t.Errorf("series = %d (%v), want every agent and reason", n, err)
	}
}
