package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// pngOf is a PNG of this size.
func pngOf(t *testing.T, width, height int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, width, height))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// checkRenderer keeps each kind and source, and answers with png, or with err.
type checkRenderer struct {
	kinds, sources []string
	png            []byte
	err            error
}

func (r *checkRenderer) Render(_ context.Context, kind string, spec []byte) ([]byte, error) {
	r.kinds, r.sources = append(r.kinds, kind), append(r.sources, string(spec))
	return r.png, r.err
}

func renderArgs(kind, source string) string {
	raw, _ := json.Marshal(map[string]string{"kind": kind, "source": source})
	return string(raw)
}

func newRenderCheck(t *testing.T) (*toolFixture, *checkRenderer) {
	t.Helper()
	f, r := newTools(t), &checkRenderer{png: pngOf(t, 40, 30)}
	f.b.Render = r
	return f, r
}

func TestARenderCheckGivesTheSizeOfThePicture(t *testing.T) {
	const chart, diagram = "{\n\t\"mark\": \"bar\", \"title\": \"heron\"\n}", "flowchart TD\n\tA[heron] --> B\n"
	f, r := newRenderCheck(t)
	for _, c := range []struct {
		kind, source  string
		width, height int
		note          string
	}{
		{"vega-lite", chart, 40, 30, ""},
		{"mermaid", diagram, wideRender, tallRender, ""},
		{"mermaid", diagram, 40, tallRender + 1, "very tall"},
		{"vega-lite", chart, wideRender + 1, 30, "very wide"},
	} {
		r.kinds, r.sources, r.png = nil, nil, pngOf(t, c.width, c.height)
		got := f.call(t, closedA, "render_check", renderArgs(c.kind, c.source))
		want := fmt.Sprintf(`{"ok":true,"kind":%q,"width_px":%d,"height_px":%d,"bytes":%d`, c.kind, c.width, c.height, len(r.png))
		if !strings.HasPrefix(got, want) || strings.Contains(got, `"note"`) != (c.note != "") || !strings.Contains(got, c.note) {
			t.Errorf("%s: %s, want %s and %q", c.kind, got, want, c.note)
		}
		if len(r.kinds) != 1 || r.kinds[0] != c.kind || r.sources[0] != c.source {
			t.Errorf("%s: rendered %q %q", c.kind, r.kinds, r.sources)
		}
	}
	if out := f.log.String(); strings.Contains(out, "heron") || !strings.Contains(out, "kind=vega-lite ok=true width_px=40 height_px=30 bytes=") {
		t.Errorf("log %s", out)
	}
}

// The answers of the real service, through the real client.
func TestARenderCheckSaysWhyThereIsNoPicture(t *testing.T) {
	const secret = "SECRET-TEXT"
	var status int
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "http://example.com/"+secret)
		if status == http.StatusOK {
			w.Header().Set("Content-Type", "image/png")
		}
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	const (
		tooLarge    = `{"ok":false,"reason":"too_large","message":"The spec or rendered image exceeds the size limit; simplify it."}`
		timeout     = `{"ok":false,"reason":"timeout","message":"The renderer timed out; simplify the diagram or chart."}`
		unavailable = `{"ok":false,"reason":"unavailable","message":"The renderer is unavailable right now."}`
	)
	refused := func(kind string) string {
		return `{"ok":false,"reason":"refused","message":"` + renderAdvice[kind] + `"}`
	}
	validPNG := pngOf(t, 40, 30)
	badCRC := append([]byte(nil), validPNG...)
	badCRC[len(badCRC)-1] ^= 0xff
	for name, c := range map[string]struct {
		kind   string
		status int
		body   []byte
		want   string
	}{
		"refused chart":     {"vega-lite", 422, []byte(secret), refused("vega-lite")},
		"refused diagram":   {"mermaid", 422, []byte(secret), refused("mermaid")},
		"large spec":        {"mermaid", 413, []byte(secret), tooLarge},
		"large picture":     {"mermaid", 200, make([]byte, maxImageBytes+1), tooLarge},
		"deadline":          {"mermaid", 504, []byte(secret), timeout},
		"renderer error":    {"mermaid", 500, []byte(secret), unavailable},
		"unknown route":     {"mermaid", 404, []byte(secret), unavailable},
		"redirect":          {"mermaid", 302, []byte(secret), unavailable},
		"no PNG":            {"mermaid", 200, []byte(secret), unavailable},
		"an empty PNG":      {"mermaid", 200, nil, unavailable},
		"a cut-off picture": {"mermaid", 200, validPNG[:20], unavailable},
		"header-only PNG":   {"mermaid", 200, validPNG[:33], unavailable},
		"missing IEND PNG":  {"mermaid", 200, validPNG[:len(validPNG)-12], unavailable},
		"corrupt CRC PNG":   {"mermaid", 200, badCRC, unavailable},
		"trailing bytes":    {"mermaid", 200, append(append([]byte(nil), validPNG...), 0), unavailable},
	} {
		f := newTools(t)
		f.b.Render = &HTTPRenderer{BaseURL: srv.URL}
		status, body = c.status, c.body
		if got := f.call(t, closedA, "render_check", renderArgs(c.kind, "heron")); got != c.want {
			t.Errorf("%s: %s\nwant %s", name, got, c.want)
		}
		if out := f.log.String(); strings.Contains(out, secret) || strings.Contains(out, "heron") || !strings.Contains(out, "ok=false reason=") {
			t.Errorf("%s: log %s", name, out)
		}
	}
	srv.Close()
	f := newTools(t)
	f.b.Render = &HTTPRenderer{BaseURL: srv.URL}
	if got := f.call(t, closedA, "render_check", renderArgs("mermaid", "heron")); got != unavailable || strings.Contains(f.log.String(), "127.0.0.1") {
		t.Errorf("down: %s, log %s", got, f.log)
	}
	// Any other Renderer has the same limit, and its errors stay out of the result.
	f, r := newRenderCheck(t)
	r.png = make([]byte, maxImageBytes+1)
	if got := f.call(t, closedA, "render_check", renderArgs("mermaid", "heron")); got != tooLarge {
		t.Errorf("another renderer: %s", got)
	}
	r.err = errors.New(secret)
	if got := f.call(t, closedA, "render_check", renderArgs("mermaid", "heron")); got != unavailable || strings.Contains(f.log.String(), secret) {
		t.Errorf("another error: %s, log %s", got, f.log)
	}
	if advice := renderAdvice["vega-lite"]; !strings.Contains(advice, "inline data only") || !strings.Contains(advice, "4096") || strings.Contains(advice, "Mermaid") {
		t.Errorf("advice on a chart: %s", advice)
	}
	if advice := renderAdvice["mermaid"]; !strings.Contains(advice, "%%{ init") || !strings.Contains(advice, "frontmatter") || strings.Contains(advice, "Vega") {
		t.Errorf("advice on a diagram: %s", advice)
	}
}

func TestARenderCheckEndsWithItsTime(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-release
	}))
	defer srv.Close()
	defer close(release)
	f := newTools(t)
	f.b.Render = &HTTPRenderer{BaseURL: srv.URL}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	out, refused := f.b.turnTools(ctx).call(ctx, "render_check", renderArgs("mermaid", "heron"))
	if got := toolResult(out); refused != nil || !strings.Contains(got, `"reason":"timeout"`) {
		t.Errorf("%s, %v", got, refused)
	}
}

func TestAWrongRenderCheckReachesNoRenderer(t *testing.T) {
	for name, c := range map[string]struct {
		args string
		ok   bool
	}{
		"longest":        {renderArgs("mermaid", strings.Repeat("a", maxRenderSource)), true},
		"tab and lines":  {renderArgs("mermaid", "flowchart TD\r\n\tA-->B\n"), true},
		"too long":       {renderArgs("mermaid", strings.Repeat("a", maxRenderSource+1)), false},
		"too many bytes": {renderArgs("mermaid", strings.Repeat("é", maxRenderSource/2+1)), false},
		"NUL":            {renderArgs("mermaid", "heron\x00"), false},
		"no source":      {renderArgs("mermaid", ""), false},
		"no kind":        {`{"source":"heron"}`, false},
		"another kind":   {renderArgs("svg", "heron"), false},
		"a path":         {renderArgs("../mermaid", "heron"), false},
		"an alias":       {renderArgs("vegalite", "heron"), false},
		"more":           {`{"kind":"mermaid","source":"x","heron":1}`, false},
		"uppercase keys": {`{"KIND":"mermaid","SOURCE":"heron"}`, false},
		"no JSON":        {`heron`, false},
	} {
		f, r := newRenderCheck(t)
		got := f.call(t, closedA, "render_check", c.args)
		if c.ok != strings.HasPrefix(got, `{"ok":true`) || c.ok != (len(r.kinds) == 1) || !c.ok && got != `{"error":"`+errRenderArguments.text+`"}` {
			t.Errorf("%s: %s after %d renders", name, got, len(r.kinds))
		}
		if !c.ok && !strings.Contains(f.log.String(), "reason=bad_arguments") || strings.Contains(f.log.String(), "heron") {
			t.Errorf("%s: log %s", name, f.log)
		}
	}
}

func TestATurnChecksAtMostFourPictures(t *testing.T) {
	f, r := newRenderCheck(t)
	check, wrong := [2]string{"render_check", renderArgs("mermaid", "x")}, [2]string{"render_check", renderArgs("svg", "x")}
	sent := f.turn(t, openA, callsTools("", wrong, check, check, check), callsTools("", check, check), says("done"))
	if len(sent) != 3 || len(r.kinds) != 4 {
		t.Fatalf("%d calls of the model, %d renders", len(sent), len(r.kinds))
	}
	if got := sent[2].result(t, 8); !strings.HasPrefix(got, `{"ok":true`) {
		t.Errorf("the fourth check: %s", got)
	}
	if got := sent[2].result(t, 9); !strings.Contains(got, "at most 4 calls of render_check") {
		t.Errorf("the fifth check: %s", got)
	}
	// The next turn has its own four.
	f.turn(t, openA, callsTools("", check), says("done"))
	if len(r.kinds) != 5 {
		t.Errorf("%d renders", len(r.kinds))
	}
}

// invariant: HOME-2791-2
func TestOnlyTheTurnsOfTheBridgeGetTheRenderCheck(t *testing.T) {
	f := newTools(t)
	if sent := f.turn(t, openA, says("done")); strings.Contains(toolNames(sent[0]), "render_check") {
		t.Errorf("without a renderer: tools %q", toolNames(sent[0]))
	}
	f, r := newRenderCheck(t)
	answerer, answered := scriptedOpenRouter(t, nil, callsTools(`"content":"At the lake.",`, [2]string{"render_check", renderArgs("mermaid", "x")}))
	f.b.PeerAgent = answerer
	sent := f.turn(t, openA, loads("peers"), callsTools("", [2]string{"peer_ask", toolArgs(placeGuildB, "question", "Where is the heron?")}), says("done"))
	if !strings.Contains(toolNames(sent[0]), "render_check") {
		t.Errorf("a turn has %q", toolNames(sent[0]))
	}
	if got := sent[2].result(t, 5); !strings.Contains(got, "At the lake.") || len(*answered) != 1 || (*answered)[0].hasTools || len(r.kinds) != 0 {
		t.Errorf("answer %s after %d calls, %d renders", got, len(*answered), len(r.kinds))
	}
}
