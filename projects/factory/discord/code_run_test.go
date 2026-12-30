package discord

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jomcgi/homelab/projects/factory/run/evalapi"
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
		out, err := client.RunCode(t.Context(), `print(1 < 2 && "é")`, nil)
		if err != nil || !reflect.DeepEqual(out, CodeRunResult{Output: "42\n", Truncated: true}) {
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
		out, err := client.RunCode(t.Context(), "print(1)", nil)
		if err == nil || err.Error() != c.want || !reflect.DeepEqual(out, CodeRunResult{}) {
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
		_, err := client.RunCode(t.Context(), "print(1)", nil)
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

func (f *fakeRunner) RunCode(ctx context.Context, script string, files []evalapi.File) (CodeRunResult, error) {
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
	sent := f.turn(t, closedA, loads("code"), call, call, call, call, says("done"))
	if len(sent) != 6 || len(runner.scripts) != 3 || runner.scripts[0] != "print(6*7) // heron" {
		t.Fatalf("%d calls of the model, scripts %q", len(sent), runner.scripts)
	}
	if want := " code_run"; strings.Contains(toolNames(sent[0]), want) || !strings.HasSuffix(toolNames(sent[1]), want) {
		t.Fatalf("tools %q, then %q", toolNames(sent[0]), toolNames(sent[1]))
	}
	codeRunTool := sent[1].Tools[len(sent[1].Tools)-1].Function
	if !strings.Contains(codeRunTool.Description, "ATTACHMENTS") || !strings.Contains(codeRunTool.Description, "QuickJS") || !strings.Contains(codeRunTool.Description, "no Node.js or Web APIs") {
		t.Errorf("code_run description missing QuickJS boundary: %q", codeRunTool.Description)
	}
	if !strings.Contains(string(codeRunTool.Parameters), "uncaught error drops prior output and pictures") {
		t.Errorf("code_run parameters missing error output note: %s", codeRunTool.Parameters)
	}
	if got, want := sent[2].result(t, 5), `{"output":"42\n","truncated":false,"note":"`+codeRunNote+`"}`; got != want {
		t.Errorf("result %s, want %s", got, want)
	}
	if got := sent[5].result(t, 11); !strings.Contains(got, `{"error":"Not run: at most 3 code runs here.`) {
		t.Errorf("the fourth run gave %s", got)
	}
	if runner.left <= 20*time.Second || runner.left > 30*time.Second {
		t.Errorf("a run has %s", runner.left)
	}
	if log := f.log.String(); strings.Contains(log, "heron") || strings.Contains(log, "42") && strings.Contains(log, "output=") {
		t.Errorf("the log holds the script or its output: %s", log)
	}
	// The next turn has runs of its own.
	f.turn(t, closedA, loads("code"), call, says("done"))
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
		"files":         {`{"script":"1","files":[]}`, "Invalid arguments"},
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
	f.turn(t, openA, loads("code"), wrong, right, right, right, says("done"))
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
	if names := f.turn(t, openA, says("done"))[0].allTools(t); strings.Contains(names, "code_run") {
		t.Errorf("without a runner: tools %q", names)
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

// invariant: HOME-2799-5
func TestCodeRunSendsOnlyThisTurnsFetchedFiles(t *testing.T) {
	f := newTools(t)
	cdn, m := attachmentTurn(t)
	m.GuildID, m.ChannelID = placeGuildA, openA
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 7, 3))); err != nil {
		t.Fatal(err)
	}
	small := make([]byte, evalapi.MaxImageBytes)
	copy(small, buf.Bytes())
	large := append(bytes.Clone(small), 1)
	cdn.files["media.discordapp.net/attachments/1/2/cat.jpg"] = cdnFile{contentType: "image/png", body: small}
	cdn.files["media.discordapp.net/attachments/1/2/dog.jpg"] = cdnFile{contentType: "image/png", body: large}
	f.b.Images = &ImageFetcher{HTTP: cdn.client(t)}
	type request struct {
		Script string         `json:"script"`
		Files  []evalapi.File `json:"files"`
	}
	var requests []request
	client, _ := evalClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req request
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			t.Error(err)
		}
		requests = append(requests, req)
		_, _ = io.WriteString(w, `{"output":"done"}`)
	})
	f.b.Config.OpenRouter.CodeRun = client
	const script = "print(ATTACHMENTS.length)"
	call := callsTools("", [2]string{"code_run", scriptArgs(script)})
	f.b.Agent, _ = scriptedOpenRouter(t, f.b, loads("code"), call, says("done"))
	f.b.Turn(t.Context(), m)
	f.turn(t, openA, loads("code"), call, says("done"))
	if len(cdn.seen) != 4 || len(requests) != 2 || requests[0].Script != script || len(requests[0].Files) != 4 || requests[1].Files != nil {
		t.Fatalf("%d downloads, %d eval calls, wrong script or files", len(cdn.seen), len(requests))
	}
	files := requests[0].Files
	for i, name := range []string{"own", "other"} {
		file := files[i]
		if file.Name != name+".txt" || file.MediaType != "text/plain" || file.Text == nil || *file.Text != name+" secret words" || file.Bytes != len(*file.Text) || file.Truncated {
			t.Errorf("wrong text file %d", i)
		}
	}
	for i, name := range []string{"cat.jpg", "dog.jpg"} {
		file := files[i+2]
		if file.Name != name || file.MediaType != "image/png" || file.Width != 7 || file.Height != 3 || file.Bytes != len(small)+i || file.Text != nil {
			t.Errorf("wrong image metadata %d", i)
		}
	}
	if files[2].Base64 != base64.StdEncoding.EncodeToString(small) || files[3].Base64 != "" {
		t.Fatal("expected bytes only for the small image")
	}
	for _, private := range []string{"own.txt", "secret words", "cat.jpg", files[2].Base64[:20]} {
		if strings.Contains(f.log.String(), private) {
			t.Errorf("log contains %q", private)
		}
	}
}

func TestCodeRunKeepsTruncationAndUnknownImageSizes(t *testing.T) {
	files := codeRunFiles([]TurnTextFile{
		{Filename: "data.csv", MediaType: "text/csv", Content: "é", Truncated: true},
		{Filename: "empty.json", MediaType: "application/json"},
	}, []TurnImage{{Filename: "partial.png", MediaType: "image/png", Data: []byte("PNG")}})
	if files[0].MediaType != "text/csv" || !files[0].Truncated || files[0].Bytes != 2 ||
		files[1].Text == nil || *files[1].Text != "" || files[1].MediaType != "application/json" ||
		files[2].Width != 0 || files[2].Height != 0 || files[2].Base64 != "UE5H" {
		t.Errorf("unexpected files: %+v", files)
	}
}

func TestCodeRunWebPDimensions(t *testing.T) {
	for _, header := range []string{
		"VP8X\x0a\x00\x00\x00\x00\x00\x00\x00\x06\x00\x00\x02\x00\x00",
		"VP8L\x0a\x00\x00\x00\x2f\x06\x80\x00\x00\x00\x00\x00\x00\x00",
		"VP8 \x0a\x00\x00\x00\x00\x00\x00\x9d\x01\x2a\x07\x00\x03\x00",
	} {
		w, h := codeImageSize([]byte("RIFF\x16\x00\x00\x00WEBP" + header))
		if w != 7 || h != 3 {
			t.Errorf("%q size %dx%d", header[:4], w, h)
		}
	}
}

// drawByKind is a renderer whose errors depend on the kind.
type drawByKind struct {
	png    []byte
	errs   map[string]error
	called []string
}

func (r *drawByKind) Render(_ context.Context, kind string, _ []byte) ([]byte, error) {
	r.called = append(r.called, kind)
	return r.png, r.errs[kind]
}

// The bridge draws what a script emits, and tells the model about each picture.
// invariant: HOME-2799-5
// invariant: HOME-2832-1
func TestACodeRunAttachesWhatItsScriptEmits(t *testing.T) {
	artifacts := []evalapi.Artifact{{Kind: "svg", Source: "<svg>heron</svg>"}, {Kind: "table", Source: "heron"}, {Kind: "../heron", Source: "x"}, {Kind: "mermaid", Source: "heron"}}
	body, _ := json.Marshal(map[string]any{"output": "drawn\n", "truncated": false, "artifacts": artifacts})
	client, _ := evalClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) })
	const script = "emit('svg', heron)"
	call := callsTools("", [2]string{"code_run", scriptArgs(script)})

	f, rep, mem := newTools(t), &fakeReplies{}, &fakeMemory{}
	r := &drawByKind{png: pngOf(t, 40, 30), errs: map[string]error{"table": ErrRenderRefused}}
	f.b.Render, f.b.Replies, f.b.Memory, f.b.Config.OpenRouter.CodeRun = r, rep, mem, client
	sent := f.turn(t, openA, loads("code"), call, says("Look."))
	picture := func(kind string, n int) string {
		return fmt.Sprintf(`{"ok":true,"kind":%q,"filename":"%s-%d.png","width_px":40,"height_px":30,"bytes":%d,"note":%q}`, kind, kind, n, len(r.png), renderImageNote)
	}
	want := `{"output":"drawn\n","truncated":false,"artifacts":[` + picture("svg", 1) + "," +
		toolResult(renderRefusal{Kind: "table", Reason: "refused", Message: renderAdvice["table"]}) +
		`,{"ok":false,"kind":"unknown","reason":"bad_source","message":"The picture has an unknown kind or no usable source."},` +
		picture("mermaid", 2) + `],"note":"` + codeRunNote + `"}`
	if got := sent[2].result(t, 5); got != want {
		t.Errorf("result %s\nwant %s", got, want)
	}
	if strings.Join(r.called, " ") != "svg table mermaid" {
		t.Errorf("rendered %q", r.called)
	}
	if len(rep.sent) != 1 || len(rep.sent[0].Files) != 2 || rep.sent[0].Files[1].Name != "mermaid-2.png" {
		t.Errorf("replies %+v", rep.sent)
	}
	if len(mem.retained) != 1 || !strings.HasSuffix(mem.retained[0], "[image: svg-1.png]\n  [image: mermaid-2.png]") {
		t.Errorf("memory %q", mem.retained)
	}
	if strings.Contains(f.log.String(), "heron") {
		t.Errorf("log %s", f.log)
	}

	// The pictures of all runs and of render_image share the limit of one answer.
	artifacts = []evalapi.Artifact{{Kind: "svg", Source: "a"}, {Kind: "svg", Source: "b"}, {Kind: "svg", Source: "c"}}
	body, _ = json.Marshal(map[string]any{"artifacts": artifacts})
	r.called = nil
	sent = f.turn(t, openA, loads("code"), callsTools("", [2]string{"render_image", renderArgs("mermaid", "x")}, [2]string{"code_run", scriptArgs(script)}, [2]string{"code_run", scriptArgs(script)}), says("Look."))
	if got := sent[2].result(t, 7); strings.Count(got, `"reason":"limit"`) != 3 || len(r.called) != 4 || len(rep.sent[1].Files) != 4 {
		t.Errorf("%s after %d renders, %d files", got, len(r.called), len(rep.sent[1].Files))
	}

	// A renderer that gives no answer is asked once, and no renderer is no crash.
	for _, down := range []Renderer{&drawByKind{errs: map[string]error{"svg": ErrRenderTimeout}}, nil} {
		f.b.Render = down
		sent = f.turn(t, openA, loads("code"), call, says("done"))
		got := sent[2].result(t, 5)
		if d, ok := down.(*drawByKind); ok && (len(d.called) != 1 || strings.Count(got, `"reason":"timeout"`) != 3) {
			t.Errorf("a slow renderer: %s after %d calls", got, len(d.called))
		} else if !ok && strings.Count(got, `"reason":"unavailable"`) != 3 {
			t.Errorf("no renderer: %s", got)
		}
		if last := rep.sent[len(rep.sent)-1]; len(last.Files) != 0 {
			t.Errorf("files %+v", last.Files)
		}
	}
}

// The largest answer of factory-run fits, also when JSON escapes each byte.
func TestTheLargestCodeRunAnswerFits(t *testing.T) {
	body, _ := json.Marshal(CodeRunResult{
		Output:    strings.Repeat("\x01", maxCodeRunOutput),
		Artifacts: []evalapi.Artifact{{Kind: "svg", Source: strings.Repeat("\x01", evalapi.MaxArtifactBytes)}},
	})
	client, _ := evalClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) })
	out, err := client.RunCode(t.Context(), "1", nil)
	if err != nil || len(out.Artifacts) != 1 || len(out.Artifacts[0].Source) != evalapi.MaxArtifactBytes {
		t.Errorf("%d bytes: %v", len(body), err)
	}
}
