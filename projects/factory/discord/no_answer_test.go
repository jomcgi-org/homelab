package discord

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// refusedDraw is a response that calls render_image with a source that must not leave
// the request.
var refusedDraw = callsTools("", [2]string{"render_image", renderArgs("svg", "secret heron")})

// fiveRefusedDraws takes each tool step of a turn.
var fiveRefusedDraws = slices.Repeat([]string{refusedDraw}, maxOpenRouterToolSteps-1)

// noTextTurn is a fixture whose renderer refuses each picture, with the records of a
// failed turn.
func noTextTurn(t *testing.T) (*toolFixture, *checkRenderer, *fakeReplies, *failureLog) {
	t.Helper()
	f, r := newRenderCheck(t)
	r.err = ErrRenderRefused
	rep, failures := &fakeReplies{}, &failureLog{}
	f.b.Replies, f.b.Failures, f.b.TurnMetrics = rep, failures, NewTurnMetrics(prometheus.NewRegistry())
	f.b.Costs = NewCostLimiter(Config{UserCostLimit: CostLimit{100_000, 24 * time.Hour}}, nil, quiet)
	return f, r, rep, failures
}

// onlyText is the text of the only reply, which has no file.
func onlyText(t *testing.T, rep *fakeReplies) string {
	t.Helper()
	if len(rep.sent) != 1 || len(rep.sent[0].Files) != 0 || len(rep.sent[0].Components) == 0 {
		t.Fatalf("replies %+v", rep.sent)
	}
	return rep.sent[0].Components[0].Content
}

// HOME-2893: each tool step ended in a refused picture, and the last call had no text.
// invariant: HOME-2799-2
func TestATurnWithoutTextGetsOneMoreCallForIt(t *testing.T) {
	f, r, rep, failures := noTextTurn(t)
	const text = "I could not draw it, but a heron is a tall grey bird."
	sent := f.turn(t, openA, append(slices.Clone(fiveRefusedDraws), says(""), says(text))...)
	if len(sent) != maxOpenRouterToolSteps+1 || len(r.kinds) != 5 {
		t.Fatalf("%d calls of the model and %d draws", len(sent), len(r.kinds))
	}
	if got := onlyText(t, rep); got != text {
		t.Errorf("reply %q", got)
	}
	if rows := failures.all(); len(rows) != 0 {
		t.Errorf("failures %+v", rows)
	}
	extra := sent[len(sent)-1]
	var note string
	last := extra.Messages[len(extra.Messages)-1]
	if err := json.Unmarshal(last.Content, &note); err != nil || last.Role != "user" || note != finishInText {
		t.Errorf("the extra call ends with %+v, %v", last, err)
	}
	if extra.ToolChoice != "none" || extra.Provider.DataCollection != "deny" {
		t.Errorf("the extra call has tool_choice %q and data collection %q", extra.ToolChoice, extra.Provider.DataCollection)
	}
	// Five calls of tools cost 10 each, and each of the two others 20.
	if s := f.b.Costs.spent; len(s) != 1 || s[0].CostMicros != 5*10+2*20 {
		t.Errorf("spent %+v", s)
	}
	if out := f.log.String(); !strings.Contains(out, `msg="model call without text" `) ||
		!strings.Contains(out, "finish_reason=stop tool_calls=0 turn_tool_calls=5 failed_tool=render_image picture=false extra_call=false") ||
		strings.Contains(out, "heron") {
		t.Errorf("log %s", out)
	}
}

// The extra call runs once. When it has no text too, the reply names the step that
// failed, and the reason is no_text in the metric and in the row. A tool that the
// model calls there does not run, and none of its text gets into a log.
func TestAnEmptyExtraCallNamesWhatFailed(t *testing.T) {
	calls := strings.Replace(refusedDraw, `"finish_reason":"tool_calls"`, `"finish_reason":"secret heron"`, 1)
	for name, c := range map[string]struct{ last, finish, log string }{
		"empty":        {says(""), "stop", "finish_reason=stop tool_calls=0"},
		"output limit": {strings.Replace(says(""), `"stop"`, `"length"`, 1), "length", "finish_reason=length tool_calls=0"},
		"a tool call":  {calls, "other", "finish_reason=other tool_calls=1"},
	} {
		f, r, rep, failures := noTextTurn(t)
		sent := f.turn(t, openA, append(slices.Clone(fiveRefusedDraws), c.last)...)
		if len(sent) != maxOpenRouterToolSteps+1 || len(r.kinds) != 5 {
			t.Errorf("%s: %d calls of the model and %d draws", name, len(sent), len(r.kinds))
		}
		if got := onlyText(t, rep); got != failedSteps["render_image"] || !strings.Contains(got, "couldn't draw the picture") || got == ReplyFailed {
			t.Errorf("%s: reply %q", name, got)
		}
		rows := failures.all()
		if len(rows) != 1 || rows[0].Reason != FailNoText || rows[0].Detail != "task failed: no answer: finish_reason "+c.finish+": render_image failed" {
			t.Errorf("%s: rows %+v", name, rows)
		}
		if n := testutil.ToFloat64(f.b.TurnMetrics.Failures.WithLabelValues(FailAgentNormal, FailNoText)); n != 1 {
			t.Errorf("%s: counter %v", name, n)
		}
		out := f.log.String()
		if strings.Count(out, c.log+" turn_tool_calls=5 ") != 2 || strings.Count(out, "extra_call=true") != 1 || strings.Contains(out, "heron") {
			t.Errorf("%s: log %s", name, out)
		}
	}
}

// All calls of a turn, the extra one too, share one deadline.
func TestTheExtraCallHasTheDeadlineOfTheTurn(t *testing.T) {
	f, _, rep, failures := noTextTurn(t)
	a, _ := scriptedOpenRouter(t, f.b, refusedDraw)
	responses := []string{refusedDraw, says("")}
	var ends []time.Time
	a.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		end, _ := r.Context().Deadline()
		if ends = append(ends, end); len(ends) > len(responses) {
			<-r.Context().Done() // The extra call uses up the time.
			return nil, r.Context().Err()
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(responses[len(ends)-1]))}, nil
	})}
	a.Timeout, f.b.Agent = 2*time.Second, a
	m := tagged("700000000000000001", "hello")
	m.GuildID, m.ChannelID = placeGuildA, openA
	f.b.Turn(t.Context(), m)
	if len(ends) != 3 || ends[0].IsZero() || !ends[1].Equal(ends[0]) || !ends[2].Equal(ends[0]) {
		t.Errorf("deadlines %v", ends)
	}
	if got, rows := onlyText(t, rep), failures.all(); got != FailureReply(FailTimeout) || len(rows) != 1 || rows[0].Reason != FailTimeout {
		t.Errorf("reply %q, rows %+v", got, rows)
	}
}

// The error of an extra call keeps its own reason. One without a reason of its own
// leaves the step that failed.
func TestAFailedExtraCall(t *testing.T) {
	for code, want := range map[int][2]string{
		400: {FailNoText, failedSteps["render_image"]},
		429: {FailRateLimit, FailureReply(FailRateLimit)},
		502: {FailUpstreamError, FailureReply(FailUpstreamError)},
	} {
		f, _, rep, failures := noTextTurn(t)
		sent := f.turn(t, openA, refusedDraw, says(""), fmt.Sprintf(`{"error":{"code":%d,"message":"secret heron"}}`, code))
		rows := failures.all()
		if got := onlyText(t, rep); len(sent) != 3 || got != want[1] || len(rows) != 1 || rows[0].Reason != want[0] || strings.Contains(f.log.String(), "heron") {
			t.Errorf("%d: %d calls, reply %q, rows %+v, log %s", code, len(sent), got, rows, f.log)
		}
	}
	f, _, rep, failures := noTextTurn(t)
	f.turn(t, openA, refusedDraw, says(""), `{"choices":[{"finish_reason":"content_filter","message":{"content":"secret heron"}}]}`)
	if rows := failures.all(); len(rows) != 1 || rows[0].Reason != FailPolicyBlock || strings.Contains(onlyText(t, rep), "heron") {
		t.Errorf("a refused extra call: rows %+v, replies %+v", rows, rep.sent)
	}
}

// A picture can be the whole answer, also when the output limit ended the last call.
func TestADrawnPictureNeedsNoExtraCall(t *testing.T) {
	for _, last := range []string{says(""), strings.Replace(says(""), `"stop"`, `"length"`, 1)} {
		f, r, rep, failures := noTextTurn(t)
		r.err = nil
		sent := f.turn(t, openA, refusedDraw, last)
		if len(sent) != 2 || len(rep.sent) != 1 || len(rep.sent[0].Files) != 1 || len(failures.all()) != 0 {
			t.Errorf("%d calls, replies %+v, failures %+v", len(sent), rep.sent, failures.all())
		}
	}
}

// Without a failed tool, the reason comes from the extra call.
func TestNoTextWithoutAFailedTool(t *testing.T) {
	limit := strings.Replace(says(""), `"stop"`, `"length"`, 1)
	for last, reason := range map[string]string{says(""): FailNoText, limit: FailOutputLimit} {
		f, _, rep, failures := noTextTurn(t)
		sent := f.turn(t, openA, last)
		rows := failures.all()
		if got := onlyText(t, rep); len(sent) != 2 || got != FailureReply(reason) || len(rows) != 1 || rows[0].Reason != reason {
			t.Errorf("%s: %d calls, reply %q, rows %+v", reason, len(sent), got, rows)
		}
	}
}

// A refused picture and a failed script are results for the model, not refused calls.
func TestTheFailedToolIsTheLastOneThatDidNotWork(t *testing.T) {
	refused := codeRunAnswer{Artifacts: []any{renderChecked{OK: true}, renderRefusal{Reason: "refused"}}}
	type call struct {
		tool    string
		out     any
		refused *toolError
	}
	for name, c := range map[string]struct {
		calls []call
		want  string
	}{
		"none":                          {nil, ""},
		"worked":                        {[]call{{"web_search", "x", nil}}, ""},
		"refused call":                  {[]call{{"web_search", nil, errToolFailed}, {"memory_recall", "x", nil}}, "web_search"},
		"refused picture":               {[]call{{"render_image", renderRefusal{}, nil}}, "render_image"},
		"failed script":                 {[]call{{"code_run", codeRunFailure{}, nil}}, "code_run"},
		"refused emit":                  {[]call{{"code_run", refused, nil}}, "render_image"},
		"script without picture":        {[]call{{"code_run", codeRunAnswer{}, nil}}, ""},
		"worked later":                  {[]call{{"web_search", nil, errToolFailed}, {"code_run", codeRunFailure{}, nil}, {"code_run", codeRunAnswer{}, nil}}, "web_search"},
		"the latest":                    {[]call{{"code_run", codeRunFailure{}, nil}, {"web_search", nil, errToolFailed}, {"code_run", codeRunFailure{}, nil}}, "code_run"},
		"limit after success":           {[]call{{"web_search", "x", nil}, {"web_search", nil, &toolError{"limit", "at most 3"}}}, ""},
		"already_started after success": {[]call{{"research_start", "ok", nil}, {"research_start", nil, errResearchRepeat}}, ""},
		"render limit after success":    {[]call{{"render_image", renderChecked{OK: true}, nil}, {"render_image", renderRefusal{Reason: "limit"}, nil}}, ""},
		"repaired render_check":         {[]call{{"render_check", renderRefusal{Reason: "refused"}, nil}, {"render_check", renderChecked{OK: true}, nil}}, ""},
		"unrepaired render_check":       {[]call{{"render_check", renderRefusal{Reason: "refused"}, nil}}, "render_check"},
	} {
		var u toolUse
		for _, call := range c.calls {
			u.note(call.tool, call.out, call.refused)
		}
		if got := u.lastFailed(); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// Each tool that a turn can have gives a reply of its own when it fails.
func TestEachToolHasAReplyForItsFailure(t *testing.T) {
	f := newAllTools(t)
	names := f.message(t, func(m *Message) {
		m.ChannelID, m.Attachments = openA, []Attachment{pdfFile("a.pdf")}
	}, says("done"))[0].allTools(t)
	for _, tool := range append(strings.Fields(names), "image_generate", "web_fetch") {
		if tool == "tools_enable" {
			continue // No step of the answer.
		}
		err := &TurnFailure{State: "TASK_STATE_FAILED", Message: errNoAnswer.Message, Tool: tool}
		if got := failureText(FailNoText, err); got == FailureReply(FailNoText) || !strings.HasPrefix(got, "I couldn't ") || got == ReplyFailed {
			t.Errorf("%s: %q", tool, got)
		}
		if got := failureText(FailTimeout, err); got != FailureReply(FailTimeout) {
			t.Errorf("%s with a timeout: %q", tool, got)
		}
	}
	if got := failureText(FailNoText, errNoAnswer); got != FailureReply(FailNoText) {
		t.Errorf("without a tool: %q", got)
	}
}
