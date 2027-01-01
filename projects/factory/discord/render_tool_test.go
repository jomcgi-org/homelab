package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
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

// gifOf is a GIF of this size with one frame for each colour, for a tenth of a second
// each. A frame after the first holds only its left half, as those of the renderer hold
// only what changed.
func gifOf(t *testing.T, width, height int, colours ...color.Color) []byte {
	t.Helper()
	movie := &gif.GIF{Config: image.Config{Width: width, Height: height}}
	for i, c := range colours {
		frame := image.Rect(0, 0, width, height)
		if i > 0 {
			frame.Max.X = width / 2
		}
		movie.Image = append(movie.Image, image.NewPaletted(frame, color.Palette{c}))
		movie.Delay = append(movie.Delay, 10)
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, movie); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// checkRenderer keeps each kind and source, and answers with png, or with err. For the
// kind gif it answers with gif when that is set.
type checkRenderer struct {
	kinds, sources []string
	png, gif       []byte
	err            error
}

func (r *checkRenderer) Render(_ context.Context, kind string, spec []byte) ([]byte, error) {
	r.kinds, r.sources = append(r.kinds, kind), append(r.sources, string(spec))
	if kind == "gif" && r.gif != nil {
		return r.gif, r.err
	}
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

// check runs one render_check with the tools of a research run.
func (f *toolFixture) check(ctx context.Context, args string) string {
	out, refused := f.b.researchTools(f.b.Log).call(ctx, "render_check", args)
	if refused != nil {
		out = map[string]string{"error": refused.text}
	}
	return toolResult(out)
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
		{"figure", chart, 40, 30, ""},
		{"mermaid", diagram, wideRender, tallRender, ""},
		{"mermaid", diagram, 40, tallRender + 1, "very tall"},
		{"vega-lite", chart, wideRender + 1, 30, "very wide"},
	} {
		r.kinds, r.sources, r.png = nil, nil, pngOf(t, c.width, c.height)
		got := f.check(t.Context(), renderArgs(c.kind, c.source))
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
		"refused figure":    {"figure", 422, []byte(secret), refused("figure")},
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
		if got := f.check(t.Context(), renderArgs(c.kind, "heron")); got != c.want {
			t.Errorf("%s: %s\nwant %s", name, got, c.want)
		}
		if out := f.log.String(); strings.Contains(out, secret) || strings.Contains(out, "heron") || !strings.Contains(out, "ok=false reason=") {
			t.Errorf("%s: log %s", name, out)
		}
	}
	srv.Close()
	f := newTools(t)
	f.b.Render = &HTTPRenderer{BaseURL: srv.URL}
	if got := f.check(t.Context(), renderArgs("mermaid", "heron")); got != unavailable || strings.Contains(f.log.String(), "127.0.0.1") {
		t.Errorf("down: %s, log %s", got, f.log)
	}
	// Any other Renderer has the same limit, and its errors stay out of the result.
	f, r := newRenderCheck(t)
	r.png = make([]byte, maxImageBytes+1)
	if got := f.check(t.Context(), renderArgs("mermaid", "heron")); got != tooLarge {
		t.Errorf("another renderer: %s", got)
	}
	r.err = errors.New(secret)
	if got := f.check(t.Context(), renderArgs("mermaid", "heron")); got != unavailable || strings.Contains(f.log.String(), secret) {
		t.Errorf("another error: %s, log %s", got, f.log)
	}
	if advice := renderAdvice["figure"]; !strings.Contains(advice, "claim") || !strings.Contains(advice, "CJK") {
		t.Errorf("advice on a figure: %s", advice)
	}
	if advice := renderAdvice["vega-lite"]; !strings.Contains(advice, "inline data only") || !strings.Contains(advice, "4096") || strings.Contains(advice, "Mermaid") {
		t.Errorf("advice on a chart: %s", advice)
	}
	if advice := renderAdvice["mermaid"]; !strings.Contains(advice, "%%{ init") || !strings.Contains(advice, "frontmatter") || strings.Contains(advice, "Vega") {
		t.Errorf("advice on a diagram: %s", advice)
	}
}

func TestPageRefusalsGiveOnlyFixedAdviceAndLogTheCause(t *testing.T) {
	const source = "private-caption"
	const diagnostic = "private-diagnostic"
	for _, tc := range []struct {
		body, cause, advice string
	}{
		{"blocked_input", "blocked_input", "#id"},
		{"unsupported_css", "unsupported_css", "transform-origin"},
		{"missing_font_or_glyph", "missing_font_or_glyph", "var(--font-sans)"},
		{"page_too_high", "page_too_high", "1024"},
		{"no_motion", "no_motion", "translateY"},
		{"Unsupported or external input", "", "must move"},
		{"unsupported_css\n" + diagnostic, "", "must move"},
		{"no_motion" + strings.Repeat(" ", 100) + source, "", "must move"},
		{diagnostic, "", "must move"},
	} {
		t.Run(tc.advice, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			f := newTools(t)
			f.b.Render = &HTTPRenderer{BaseURL: srv.URL}
			_, err := f.b.Render.Render(t.Context(), "gif", []byte(source))
			if !errors.Is(err, ErrRenderRefused) || err.Error() != ErrRenderRefused.Error() {
				t.Fatal("expected a fixed refusal")
			}
			result := f.call(t, openA, "render_image", renderArgs("gif", source))
			var out renderRefusal
			if json.Unmarshal([]byte(result), &out) != nil || out.OK || out.Reason != "refused" ||
				string(out.Cause) != tc.cause || !strings.Contains(out.Message, tc.advice) {
				t.Error("wrong refusal or repair advice")
			}
			log := f.log.String()
			want := "kind=gif ok=false reason=refused"
			if tc.cause != "" {
				want += " cause=" + tc.cause
			}
			if !strings.Contains(log, "render checked") || !strings.Contains(log, want) ||
				strings.Contains(log, " cause=") != (tc.cause != "") {
				t.Error("wrong cause in render checked")
			}
			if strings.Contains(log+result, source) || strings.Contains(log+result, diagnostic) {
				t.Error("source or renderer output reached the model or the log")
			}
		})
	}
}

func TestATurnCanRepairAndAttachARefusedGIF(t *testing.T) {
	data := gifOf(t, 40, 30, color.Black, color.White)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte("fill-box")) {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = io.WriteString(w, "unsupported_css")
			return
		}
		w.Header().Set("Content-Type", "image/gif")
		_, _ = w.Write(data)
	}))
	defer srv.Close()
	f, rep := newTools(t), &fakeReplies{}
	f.b.Render, f.b.Replies = &HTTPRenderer{BaseURL: srv.URL}, rep
	draw := func(style string) string {
		page := "<style>@keyframes wave{50%{transform:rotate(15deg)}}.hand{animation:wave 1.6s infinite;" + style +
			"}</style><svg viewBox='0 0 40 30'><g class='hand'><circle cx='20' cy='5' r='5'/></g></svg>"
		return callsTools("", [2]string{"render_image", renderArgs("gif", page)})
	}
	sent := f.turn(t, openA, draw("transform-box:fill-box;transform-origin:center"),
		draw("transform-origin:20px 20px"), says("Ahoy!"))
	var guide string
	for _, tool := range sent[0].Tools {
		if tool.Function.Name == "render_image" {
			guide = tool.Function.Description
		}
	}
	for _, text := range []string{"transform-box", "will-change", "<animate>", "transform-origin in viewBox px", "@keyframes"} {
		if !strings.Contains(guide, text) {
			t.Errorf("render_image lacks %q", text)
		}
	}
	if !strings.Contains(sent[1].result(t, 3), "transform-origin") {
		t.Error("the model did not get a repair for the pivot")
	}
	if len(rep.sent) != 1 || len(rep.sent[0].Files) != 1 || rep.sent[0].Files[0].Name != "gif-1.gif" ||
		!bytes.Equal(rep.sent[0].Files[0].Data, data) {
		t.Error("expected one repaired GIF on the reply")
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
	if got := f.check(ctx, renderArgs("mermaid", "heron")); !strings.Contains(got, `"reason":"timeout"`) {
		t.Error(got)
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
		got := f.check(t.Context(), c.args)
		if c.ok != strings.HasPrefix(got, `{"ok":true`) || c.ok != (len(r.kinds) == 1) || !c.ok && got != `{"error":"`+errRenderArguments.text+`"}` {
			t.Errorf("%s: %s after %d renders", name, got, len(r.kinds))
		}
		if !c.ok && !strings.Contains(f.log.String(), "reason=bad_arguments") || strings.Contains(f.log.String(), "heron") {
			t.Errorf("%s: log %s", name, f.log)
		}
	}
}

func TestARunChecksAtMostFourPictures(t *testing.T) {
	f, r := newRenderCheck(t)
	tools := f.b.researchTools(f.b.Log)
	for i := range 6 {
		kind := "mermaid"
		if i == 0 {
			kind = "svg" // A wrong call does not count.
		}
		_, refused := tools.call(t.Context(), "render_check", renderArgs(kind, "x"))
		if (refused != nil) != (i == 0 || i == 5) || i == 5 && !strings.Contains(refused.text, "at most 4 calls of render_check") {
			t.Errorf("call %d: %v", i, refused)
		}
	}
	if len(r.kinds) != 4 {
		t.Errorf("%d renders", len(r.kinds))
	}
}

// The picture goes out with the answer, and the memory and the log hold no source.
// invariant: HOME-2832-1
func TestATurnAttachesTheImageThatItDraws(t *testing.T) {
	sources := map[string]string{
		"figure":    `{"claim":"heron","form":"meter","value":1,"max":2,"label":"heron","source":"x"}`,
		"svg":       `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 9 9"><text>heron</text></svg>`,
		"mermaid":   "flowchart TD\n\tA[heron] --> B\n",
		"vega-lite": `{"mark":"bar","title":"heron"}`,
		"table":     `{"columns":["heron"],"rows":[["1"]]}`,
		"html":      `<p tw="p-2">heron</p>`,
		"gif":       `<p tw="animate-bounce">heron</p>`,
	}
	for kind, source := range sources {
		f, r := newRenderCheck(t)
		rep, mem := &fakeReplies{}, &fakeMemory{}
		f.b.Replies, f.b.Memory = rep, mem
		name, data := kind+"-1.png", r.png
		if kind == "gif" {
			r.gif = gifOf(t, 40, 30, color.Black, color.White)
			name, data = "gif-1.gif", r.gif
		}
		sent := f.turn(t, closedA, callsTools("", [2]string{"render_image", renderArgs(kind, source)}), says("Here it is."))
		want := fmt.Sprintf(`{"ok":true,"kind":%q,"filename":%q,"width_px":40,"height_px":30,"bytes":%d,"note":%q}`, kind, name, len(data), renderImageNote)
		if got := sent[1].result(t, 3); got != want {
			t.Errorf("%s: %s, want %s", kind, got, want)
		}
		if len(r.kinds) != 1 || r.kinds[0] != kind || r.sources[0] != source {
			t.Errorf("rendered %q %q", r.kinds, r.sources)
		}
		if len(rep.sent) != 1 || len(rep.sent[0].Files) != 1 || rep.sent[0].Files[0].Name != name || !bytes.Equal(rep.sent[0].Files[0].Data, data) {
			t.Fatalf("%s: replies %+v", kind, rep.sent)
		}
		if len(mem.retained) != 1 || !strings.HasSuffix(mem.retained[0], "Here it is.\n  [image: "+name+"]") {
			t.Errorf("%s: memory %q", kind, mem.retained)
		}
		if out := f.log.String(); strings.Contains(out, "heron") || !strings.Contains(out, "kind="+kind+" ok=true width_px=40") {
			t.Errorf("%s: log %s", kind, out)
		}
	}

	f, r := newRenderCheck(t)
	r.png = pngOf(t, 40, tallRender+1)
	if got := f.call(t, openA, "render_image", renderArgs("svg", "<svg/>")); !strings.Contains(got, renderImageNote+" This picture is very tall.") {
		t.Errorf("a tall picture: %s", got)
	}
}

// Only a complete GIF89a passes, and only for the kind gif.
func TestOnlyACompleteGIFIsAnAnimation(t *testing.T) {
	whole := gifOf(t, 40, 30, color.Black, color.White, color.Black)
	shape, ok := completeGIF(whole)
	if want := (gifShape{40, 30, 3, 40*30 + 2*20*30}); !ok || shape != want {
		t.Errorf("%+v, %v, want %+v", shape, ok, want)
	}
	for i := range whole { // Each cut-off copy ends inside a block or before the trailer.
		if _, ok := completeGIF(whole[:i]); ok {
			t.Errorf("complete after %d of %d bytes", i, len(whole))
		}
	}
	changed := func(at int, value byte) []byte {
		data := bytes.Clone(whole)
		data[at] = value
		return data
	}
	for name, data := range map[string][]byte{
		"no picture":             []byte("GIF89a, or not"),
		"GIF87a":                 changed(4, '7'),
		"no width":               changed(6, 0),
		"a frame off the canvas": changed(6, 39),
		"trailing bytes":         append(bytes.Clone(whole), 0),
		"no frame":               append(bytes.Clone(whole[:10]), 0, 0, 0, 0x3b),
		"a PNG":                  pngOf(t, 40, 30),
	} {
		f, r := newRenderCheck(t)
		r.gif = data
		if _, _, err := drawPicture(t.Context(), r, "gif", "x"); !errors.Is(err, ErrRenderFailed) {
			t.Errorf("%s: %v, log %s", name, err, f.log)
		}
	}
	_, r := newRenderCheck(t)
	r.png = whole
	if _, _, err := drawPicture(t.Context(), r, "html", "x"); !errors.Is(err, ErrRenderFailed) {
		t.Errorf("a GIF for another kind: %v", err)
	}
	r.gif = make([]byte, maxImageBytes+1)
	if _, _, err := drawPicture(t.Context(), r, "gif", "x"); !errors.Is(err, ErrRenderTooLarge) {
		t.Errorf("a large GIF: %v", err)
	}
	if got := refusedRender(t.Context(), "gif", ErrRenderTimeout).Message; !strings.Contains(got, "simplify the animation") {
		t.Errorf("a slow GIF: %s", got)
	}
}

// Raw SVG never reaches Discord, also beside a picture.
func TestAnSVGInTheAnswerStaysOutBesideItsPicture(t *testing.T) {
	f, _ := newRenderCheck(t)
	rep := &fakeReplies{}
	f.b.Replies = rep
	f.turn(t, openA, callsTools("", [2]string{"render_image", renderArgs("svg", "<svg/>")}), says("```svg\\n<svg viewBox='0 0 1 1'><g/></svg>\\n```"))
	if len(rep.sent) != 1 || len(rep.sent[0].Files) != 1 || rep.sent[0].Components[0].Content != svgNote {
		t.Errorf("replies %+v", rep.sent)
	}
}

func TestARefusedImageIsNotAttached(t *testing.T) {
	for _, kind := range []string{"figure", "svg", "mermaid", "vega-lite", "table", "html", "gif"} {
		f, r := newRenderCheck(t)
		rep := &fakeReplies{}
		f.b.Replies, r.err = rep, ErrRenderRefused
		got := f.call(t, openA, "render_image", renderArgs(kind, "heron"))
		if want := toolResult(renderRefusal{Reason: "refused", Message: renderAdvice[kind]}); got != want || renderAdvice[kind] == "" {
			t.Errorf("%s: %s, want %s", kind, got, want)
		}
		if len(rep.sent) != 1 || len(rep.sent[0].Files) != 0 || strings.Contains(f.log.String(), "heron") {
			t.Errorf("%s: replies %+v, log %s", kind, rep.sent, f.log)
		}
	}
	for _, rule := range []string{"viewBox", "4096", "<script>", "<image>", "<foreignObject>", "<!DOCTYPE>", "href", "url()"} {
		if !strings.Contains(renderAdvice["svg"], rule) {
			t.Errorf("the advice on an SVG has no %s", rule)
		}
	}
	for _, rule := range []string{
		"claim", "form", "source", "line, bars, hbars, paired, multiples, meter, table and flow", "start at zero", "12 nodes",
		"null for a gap", "table, flow and stats alone do not", "In a table, write each cell as a string", "value is a string or a number, delta a string and lead true",
		"stands in the data once", "an index from 0", "with a comma only before each three digits",
	} {
		if !strings.Contains(renderAdvice["figure"], rule) {
			t.Errorf("the advice on a figure has no %s", rule)
		}
	}
	for _, rule := range []string{"<script>", "outside URL", "image or font", "64 KiB", "4096"} {
		if !strings.Contains(renderAdvice["html"], rule) {
			t.Errorf("the advice on HTML has no %s", rule)
		}
	}
	for _, rule := range []string{"must move", "@keyframes", "infinite", "transform-box", "<script>", "1024"} {
		if !strings.Contains(renderAdvice["gif"], rule) {
			t.Errorf("the advice on a GIF has no %s", rule)
		}
	}
	f, r := newRenderCheck(t)
	for name, args := range map[string]string{
		"another kind": renderArgs("png", "heron"),
		"a path":       renderArgs("../svg", "heron"),
		"empty":        renderArgs("svg", ""),
		"NUL":          renderArgs("svg", "a\x00"),
		"too long":     renderArgs("svg", strings.Repeat("a", maxRenderSource+1)),
		"no string":    `{"kind":"table","source":{"columns":[]}}`,
	} {
		if got := f.call(t, openA, "render_image", args); got != `{"error":"`+errRenderImageArguments.text+`"}` || len(r.kinds) != 0 {
			t.Errorf("%s: %s after %d renders", name, got, len(r.kinds))
		}
	}
}

// A turn has six calls, and an answer four pictures of all tools together.
// invariant: HOME-2832-1
func TestATurnDrawsAtMostFourPictures(t *testing.T) {
	draw := [2]string{"render_image", renderArgs("mermaid", "x")}
	f, r := newRenderCheck(t)
	rep, paid := &fakeReplies{}, &fakeImages{}
	f.b.Replies, f.b.ImageGen, f.b.Config.OpenRouter.ImageGen = rep, paid, &OpenRouterImageConfig{Model: "i"}
	table := "| a | b |\\n|---|---|\\n| 1 | 2 |"
	sent := f.turn(t, openA, callsTools("", draw, draw, draw, draw), callsTools("", draw, [2]string{"image_generate", imageArgs("a")}), says(table))
	if got := sent[2].result(t, 9); !strings.Contains(got, `"ok":false,"reason":"limit"`) || len(r.kinds) != 4 {
		t.Errorf("the fifth picture: %s after %d renders", got, len(r.kinds))
	}
	if got := sent[2].result(t, 10); !strings.Contains(got, "4 pictures already") || len(paid.prompts) != 0 {
		t.Errorf("a paid picture past the limit: %s", got)
	}
	if len(rep.sent) != 1 || len(rep.sent[0].Files) != 4 || !strings.Contains(rep.sent[0].Components[0].Content, "```") {
		t.Errorf("replies %+v", rep.sent)
	}

	f, r = newRenderCheck(t)
	r.err = ErrRenderRefused
	sent = f.turn(t, openA, callsTools("", draw, draw, draw, draw), callsTools("", draw, draw, draw), says("done"))
	if got := sent[2].result(t, 10); !strings.Contains(got, "at most 6 calls of render_image") || len(r.kinds) != 6 {
		t.Errorf("the seventh call: %s after %d renders", got, len(r.kinds))
	}
}

// A failed turn posts no picture, and a picture alone is an answer.
// invariant: HOME-2832-1
func TestADrawnPictureFollowsItsTurn(t *testing.T) {
	draw := callsTools("", [2]string{"render_image", renderArgs("mermaid", "x")})
	for last, files := range map[string]int{`{"error":{"code":502}}`: 0, says(""): 1} {
		f, r := newRenderCheck(t)
		rep := &fakeReplies{}
		f.b.Replies = rep
		f.turn(t, openA, draw, last)
		if len(r.kinds) != 1 || len(rep.sent) != 1 || len(rep.sent[0].Files) != files {
			t.Errorf("%s: %d renders, replies %+v", last, len(r.kinds), rep.sent)
		}
	}
}

// invariant: HOME-2791-2
func TestOnlyTheTurnsOfTheBridgeDraw(t *testing.T) {
	f := newTools(t)
	if sent := f.turn(t, openA, says("done")); strings.Contains(toolNames(sent[0]), "render_") {
		t.Errorf("without a renderer: tools %q", toolNames(sent[0]))
	}
	f, r := newRenderCheck(t)
	if f.b.turnTools(t.Context()).has("render_image") || f.b.researchTools(quiet).has("render_image") {
		t.Error("a turn without a collector or a research run has render_image")
	}
	answerer, answered := scriptedOpenRouter(t, nil, callsTools(`"content":"At the lake.",`, [2]string{"render_image", renderArgs("mermaid", "x")}))
	f.b.PeerAgent = answerer
	sent := f.turn(t, openA, loads("peers"), callsTools("", [2]string{"peer_ask", toolArgs(placeGuildB, "question", "Where is the heron?")}), says("done"))
	if names := toolNames(sent[0]); !strings.Contains(names, "render_image") || strings.Contains(names, "render_check") {
		t.Errorf("a turn has %q", names)
	}
	if got := sent[2].result(t, 5); !strings.Contains(got, "At the lake.") || len(*answered) != 1 || (*answered)[0].hasTools || len(r.kinds) != 0 {
		t.Errorf("answer %s after %d calls, %d renders", got, len(*answered), len(r.kinds))
	}
}
