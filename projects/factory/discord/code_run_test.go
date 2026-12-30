package discord

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// evalClient is a client of a fake factory-run, and the file with its token.
func evalClient(t *testing.T, handler http.HandlerFunc) (*FactoryRunEvalClient, string) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("sa-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &FactoryRunEvalClient{URL: server.URL + "/eval", TokenFile: file}, file
}

// invariant: HOME-2799-5
func TestACodeRunSendsOnlyTheScriptAndTheTokenOfNow(t *testing.T) {
	var auth, bodies []string
	client, file := evalClient(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		auth, bodies = append(auth, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization")), append(bodies, string(body))
		_, _ = io.WriteString(w, `{"run_id":"r1","output":"42\n","truncated":true}`)
	})
	for i, token := range []string{"sa-secret", "rotated"} {
		if err := os.WriteFile(file, []byte(token+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := client.RunCode(t.Context(), `print(1 < 2 && "é")`)
		if err != nil || out != (CodeRunResult{Output: "42\n", Truncated: true}) {
			t.Fatalf("%+v, %v", out, err)
		}
		if auth[i] != "POST /eval Bearer "+token || bodies[i] != `{"script":"print(1 < 2 && \"é\")"}`+"\n" {
			t.Errorf("%s, body %s", auth[i], bodies[i])
		}
	}
}

func TestAFailedCodeRunShowsNoTokenAndNoAddress(t *testing.T) {
	answer := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
	}
	for name, c := range map[string]struct {
		handler http.HandlerFunc
		change  func(*FactoryRunEvalClient)
		want    string
	}{
		"busy":         {answer(429, `{"error":"sandbox busy"}`), nil, errCodeRunBusy.Error()},
		"unauthorized": {answer(401, `{"error":"SECRET"}`), nil, "code_run: HTTP 401"},
		"forbidden":    {answer(403, "SECRET"), nil, "code_run: HTTP 403"},
		"unavailable":  {answer(503, "SECRET"), nil, "code_run: HTTP 503"},
		"no JSON":      {answer(200, "SECRET"), nil, "code_run: response is no result"},
		"too long":     {answer(200, `{"output":"`+strings.Repeat("a", maxCodeRunResponse)+`"}`), nil, "code_run: response too long"},
		"no file":      {answer(200, "{}"), func(c *FactoryRunEvalClient) { c.TokenFile += "x" }, "code_run: token not readable"},
		"empty token": {answer(200, "{}"), func(c *FactoryRunEvalClient) {
			_ = os.WriteFile(c.TokenFile, []byte(" \n"), 0o600)
		}, "code_run: the token is empty"},
		"bad token": {answer(200, "{}"), func(c *FactoryRunEvalClient) {
			_ = os.WriteFile(c.TokenFile, []byte("sa-secret\nx"), 0o600)
		}, "code_run: no response from the sandbox service"},
		"refused": {answer(200, "{}"), func(c *FactoryRunEvalClient) {
			c.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
				return nil, errors.New("dial " + r.URL.String() + r.Header.Get("Authorization"))
			})
		}, "code_run: no response from the sandbox service"},
	} {
		client, _ := evalClient(t, c.handler)
		if c.change != nil {
			c.change(client)
		}
		out, err := client.RunCode(t.Context(), "print(1)")
		if err == nil || err.Error() != c.want || out != (CodeRunResult{}) {
			t.Errorf("%s: %+v, %v, want %s", name, out, err, c.want)
		}
	}
}

// invariant: HOME-2799-5
func TestACodeRunFollowsNoRedirect(t *testing.T) {
	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer other.Close()
	for _, status := range []int{301, 302, 303, 307, 308} {
		client, _ := evalClient(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, status) })
		_, err := client.RunCode(t.Context(), "print(1)")
		if err == nil || reached || strings.Contains(err.Error(), "http://") {
			t.Errorf("%d: reached %t, %v", status, reached, err)
		}
	}
}

// fakeRunner answers each script with run.
type fakeRunner struct {
	scripts []string
	left    time.Duration
	run     func(script string) (CodeRunResult, error)
}

func (f *fakeRunner) RunCode(ctx context.Context, script string) (CodeRunResult, error) {
	f.scripts = append(f.scripts, script)
	if end, ok := ctx.Deadline(); ok {
		f.left = time.Until(end)
	}
	if f.run == nil {
		return CodeRunResult{Output: "42\n"}, nil
	}
	return f.run(script)
}

func scriptArgs(script string) string {
	raw, _ := json.Marshal(map[string]string{"script": script})
	return string(raw)
}

// invariant: HOME-2799-5
func TestATurnRunsAtMostThreeScripts(t *testing.T) {
	f, runner := newTools(t), &fakeRunner{}
	f.b.Config.OpenRouter.CodeRun = runner
	call := callsTools("", [2]string{"code_run", scriptArgs("print(6*7) // heron")})
	sent := f.turn(t, closedA, call, call, call, call, says("done"))
	if len(sent) != 5 || len(runner.scripts) != 3 || runner.scripts[0] != "print(6*7) // heron" {
		t.Fatalf("%d calls of the model, scripts %q", len(sent), runner.scripts)
	}
	if want := " code_run"; !strings.HasSuffix(toolNames(sent[0]), want) {
		t.Fatalf("tools %q", toolNames(sent[0]))
	}
	codeRunTool := sent[0].Tools[len(sent[0].Tools)-1].Function
	if !strings.Contains(codeRunTool.Description, "QuickJS") || !strings.Contains(codeRunTool.Description, "no Node.js or Web APIs") {
		t.Errorf("code_run description missing QuickJS boundary: %q", codeRunTool.Description)
	}
	if !strings.Contains(string(codeRunTool.Parameters), "uncaught error drops prior output") {
		t.Errorf("code_run parameters missing error output note: %s", codeRunTool.Parameters)
	}
	if got, want := sent[1].result(t, 3), `{"output":"42\n","truncated":false,"note":"`+codeRunNote+`"}`; got != want {
		t.Errorf("result %s, want %s", got, want)
	}
	if got := sent[4].result(t, 9); !strings.Contains(got, `{"error":"Not run: at most 3 code runs here.`) {
		t.Errorf("the fourth run gave %s", got)
	}
	if runner.left <= 20*time.Second || runner.left > 30*time.Second {
		t.Errorf("a run has %s", runner.left)
	}
	if log := f.log.String(); strings.Contains(log, "heron") || strings.Contains(log, "42") && strings.Contains(log, "output=") {
		t.Errorf("the log holds the script or its output: %s", log)
	}
	// The next turn has runs of its own.
	f.turn(t, closedA, call, says("done"))
	if len(runner.scripts) != 4 {
		t.Errorf("%d scripts", len(runner.scripts))
	}
}

func TestAWrongScriptIsNotSentAndDoesNotCount(t *testing.T) {
	f, runner := newTools(t), &fakeRunner{}
	f.b.Config.OpenRouter.CodeRun = runner
	for name, c := range map[string]struct{ args, want string }{
		"empty":         {scriptArgs(""), "script is empty."},
		"blank":         {scriptArgs(" \n\t"), "script is empty."},
		"no script":     {`{}`, "script is empty."},
		"too long":      {scriptArgs(strings.Repeat("é", 8193)), "script is over 16384 bytes."},
		"unknown field": {`{"script":"1","endpoints":[]}`, "Invalid arguments"},
		"no string":     {`{"script":1}`, "Invalid arguments"},
	} {
		got := f.call(t, openA, "code_run", c.args)
		if !strings.Contains(got, c.want) {
			t.Errorf("%s: %s", name, got)
		}
		if name == "unknown field" && strings.Contains(got, "endpoints") {
			t.Errorf("unknown field name leaked: %s", got)
		}
	}
	if len(runner.scripts) != 0 {
		t.Errorf("scripts %q", runner.scripts)
	}
	wrong, right := callsTools("", [2]string{"code_run", scriptArgs("")}), callsTools("", [2]string{"code_run", scriptArgs("print(1)")})
	f.turn(t, openA, wrong, right, right, right, says("done"))
	if len(runner.scripts) != 3 {
		t.Errorf("%d scripts after a wrong one, want 3", len(runner.scripts))
	}
	if f.call(t, openA, "code_run", scriptArgs(strings.Repeat("a", 16384))); len(runner.scripts) != 4 {
		t.Error("a script of 16 KiB was not sent")
	}
}

func TestWhatTheModelReadsOfAScript(t *testing.T) {
	f := newTools(t)
	runner := &fakeRunner{}
	f.b.Config.OpenRouter.CodeRun = runner
	note := `"note":"` + codeRunNote + `"}`
	for name, c := range map[string]struct {
		out  CodeRunResult
		err  error
		want string
	}{
		"script error": {CodeRunResult{Error: "x is not defined"}, nil, `{"error":"x is not defined",` + note},
		"timeout":      {CodeRunResult{Error: "Script execution timed out."}, nil, `{"error":"Script execution timed out.",` + note},
		"no output":    {CodeRunResult{}, nil, `{"output":"","truncated":false}`},
		"truncated":    {CodeRunResult{Output: "a", Truncated: true}, nil, `{"output":"a","truncated":true,` + note},
		"control":      {CodeRunResult{Output: "a\x00\x1b\tb\r\n"}, nil, `{"output":"a\tb\n","truncated":false,` + note},
		"busy":         {CodeRunResult{}, errCodeRunBusy, `{"error":"The sandbox is busy; try again shortly."}`},
		"failed":       {CodeRunResult{}, errors.New("code_run: HTTP 401"), `{"error":"` + errToolFailed.text + `"}`},
	} {
		runner.run = func(string) (CodeRunResult, error) { return c.out, c.err }
		if got := f.call(t, openA, "code_run", scriptArgs("print(1)")); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}

	runner.run = func(string) (CodeRunResult, error) {
		return CodeRunResult{Output: "a" + strings.Repeat("é", 9000)}, nil
	}
	var got CodeRunResult
	if err := json.Unmarshal([]byte(f.call(t, openA, "code_run", scriptArgs("print(1)"))), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Output) != 16383 || !got.Truncated || !utf8.ValidString(got.Output) {
		t.Errorf("%d bytes, truncated %t", len(got.Output), got.Truncated)
	}
}

// The turn that answers another server has no code_run, also when the policy of
// both agents is the same.
// invariant: HOME-2791-2
// invariant: HOME-2799-5
func TestOnlyTheTurnsOfTheBridgeGetCodeRun(t *testing.T) {
	f, runner := newTools(t), &fakeRunner{}
	if sent := f.turn(t, openA, says("done")); strings.Contains(toolNames(sent[0]), "code_run") {
		t.Errorf("without a runner: tools %q", toolNames(sent[0]))
	}
	f.b.Config.OpenRouter.CodeRun = runner
	answerer, answered := scriptedOpenRouter(t, nil, callsTools(`"content":"At the lake.",`, [2]string{"code_run", scriptArgs("print(1)")}))
	answerer.Config.CodeRun = runner
	f.b.PeerAgent = answerer
	got := f.call(t, openA, "peer_ask", toolArgs(placeGuildB, "question", "Where is the heron?"))
	if !strings.Contains(got, "At the lake.") || len(*answered) != 1 || (*answered)[0].hasTools || len(runner.scripts) != 0 {
		t.Errorf("answer %s after %d calls, scripts %q", got, len(*answered), runner.scripts)
	}
}

func TestThePolicyCannotSetCodeRun(t *testing.T) {
	var c OpenRouterConfig
	if err := json.Unmarshal([]byte(`{"model":"m","systemPrompt":"s","CodeRun":{},"codeRun":{}}`), &c); err != nil || c.CodeRun != nil {
		t.Errorf("%+v, %v", c.CodeRun, err)
	}
}
