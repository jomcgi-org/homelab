package discord

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fakeRenderer struct {
	kinds []string
}

func (f *fakeRenderer) Render(_ context.Context, kind string, spec []byte) ([]byte, error) {
	f.kinds = append(f.kinds, kind)
	if strings.Contains(string(spec), "bad") {
		return nil, ErrRenderRefused
	}
	return []byte("png:" + kind), nil
}

func TestVisualsRendersBlocksAndKeepsRefusedOnesAsText(t *testing.T) {
	r := &fakeRenderer{}
	answer := "Here:\n```mermaid\nflowchart LR\nA-->B\n```\nand\n```mermaid\nflowchart TD\n```\n" +
		"```vega-lite\n{\"bad\":1}\n```\nend"
	text, memo, files := Visuals(context.Background(), r, answer)
	if len(files) != 2 || string(files[0].Data) != "png:mermaid" || files[1].Name != "image-2.png" {
		t.Fatalf("files = %+v", files)
	}
	if strings.Contains(text, "flowchart") || !strings.Contains(text, "{\"bad\":1}") {
		t.Errorf("text = %q", text)
	}
	if !strings.Contains(memo, "[image 1: mermaid]") || !strings.Contains(memo, "[image 2: mermaid]") || strings.Contains(memo, "flowchart") {
		t.Errorf("memo = %q", memo)
	}
	if strings.Join(r.kinds, ",") != "mermaid,mermaid,vega-lite" {
		t.Errorf("routes = %v", r.kinds)
	}
}

func TestVisualsRendersAFigure(t *testing.T) {
	r := &fakeRenderer{}
	text, memo, files := Visuals(context.Background(), r, "Friday wins.\n```figure\n{\"claim\":\"heron\"}\n```\nend")
	if len(files) != 1 || string(files[0].Data) != "png:figure" || strings.Join(r.kinds, ",") != "figure" {
		t.Fatalf("files = %+v, routes = %v", files, r.kinds)
	}
	if strings.Contains(text+memo, "heron") || !strings.Contains(memo, "[image 1: figure]") {
		t.Errorf("text = %q, memo = %q", text, memo)
	}
}

func TestVisualsStopsAtTheImageLimitAndWithoutARenderer(t *testing.T) {
	answer := strings.Repeat("```mermaid\nflowchart TD\n```\n", maxImages+1)
	_, _, files := Visuals(context.Background(), &fakeRenderer{}, answer)
	if len(files) != maxImages {
		t.Errorf("rendered %d images, want %d", len(files), maxImages)
	}
	if text, memo, files := Visuals(context.Background(), nil, answer); text != answer || memo != answer || files != nil {
		t.Error("a nil renderer changed the answer")
	}
}

func TestWithImagesPlacesImagesWhereTheyWereDrawn(t *testing.T) {
	r := &fakeRenderer{}
	answer := "Polished:\n```mermaid\nflowchart TD\n```\n\nWant a storm version?\n```mermaid\nflowchart TD\n```\n```mermaid\nflowchart TD\n```"
	text, _, files := Visuals(context.Background(), r, answer)
	got := WithImages(NewReply(text, "9"), text, files).Components
	if len(got) != 4 || got[0].Content != "Polished:" || len(got[1].Items) != 1 ||
		got[2].Content != "Want a storm version?" || len(got[3].Items) != 2 ||
		got[3].Items[1].Media.URL != "attachment://image-3.png" {
		t.Errorf("components = %+v", got)
	}
}

func TestVisualsDropsMarksTheAgentWrote(t *testing.T) {
	text, _, files := Visuals(context.Background(), &fakeRenderer{}, "a"+imageMark+"b")
	if text != "ab" || files != nil {
		t.Errorf("text %q, files %v", text, files)
	}
}

func TestWithImagesKeepsImagesWhenTextIsCut(t *testing.T) {
	text := strings.Repeat("x", maxReplyChars+10) + imageMark + "after"
	got := WithImages(NewReply(text, "9"), text, []File{{Name: "image-1.png"}}).Components
	if len(got) != 2 || len([]rune(got[0].Content)) != maxReplyChars || len(got[1].Items) != 1 {
		t.Errorf("components = %d", len(got))
	}
}

func TestWithImagesAddsOneGalleryAndDropsEmptyText(t *testing.T) {
	files := []File{{Name: "image-1.png", Data: []byte("a")}, {Name: "image-2.png", Data: []byte("b")}}
	r := WithImages(NewReply("", "9"), imageMark+imageMark, files)
	raw, _ := json.Marshal(r)
	want := `"components":[{"type":12,"items":[{"media":{"url":"attachment://image-1.png"}},{"media":{"url":"attachment://image-2.png"}}]}]`
	if !strings.Contains(string(raw), want) || !strings.Contains(string(raw), `"attachments":[{"id":0,"filename":"image-1.png"},{"id":1,"filename":"image-2.png"}]`) {
		t.Errorf("reply = %s", raw)
	}
	if strings.Contains(string(raw), "no answer") || strings.Contains(string(raw), "Data") {
		t.Errorf("reply = %s", raw)
	}
	if r := WithImages(NewReply("hi", "9"), "hi"+imageMark+imageMark, files); len(r.Components) != 2 || r.Components[0].Content != "hi" {
		t.Errorf("components = %+v", r.Components)
	}
}

func TestSendUploadsFilesAsMultipart(t *testing.T) {
	var payload string
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if err := req.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("not multipart: %v", err)
			return
		}
		payload = req.FormValue("payload_json")
		for n := range 2 {
			f, h, err := req.FormFile("files[" + string(rune('0'+n)) + "]")
			if err != nil {
				t.Errorf("files[%d]: %v", n, err)
				return
			}
			data, _ := io.ReadAll(f)
			got = append(got, h.Filename+"="+string(data))
		}
	}))
	defer srv.Close()
	rest := &REST{Base: srv.URL, Token: func() (string, error) { return "t", nil }}
	files := []File{{Name: "image-1.png", Data: []byte("a")}, {Name: "image-2.png", Data: []byte("b")}}
	if err := rest.Send(context.Background(), "5", WithImages(NewReply("x", "9"), "x"+imageMark+imageMark, files)); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "image-1.png=a,image-2.png=b" || !strings.Contains(payload, `"allowed_mentions":{"parse":[]`) {
		t.Errorf("files %v, payload %s", got, payload)
	}
}

// Each kind has one media type, so a GIF never goes out as a PNG or the other way.
func TestHTTPRendererTakesAGIFOnlyForItsKind(t *testing.T) {
	var mediaType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", mediaType)
		_, _ = w.Write([]byte("picture"))
	}))
	defer srv.Close()
	h := &HTTPRenderer{BaseURL: srv.URL}
	for _, kind := range []string{"gif", "html"} {
		for _, mediaType = range []string{"image/gif", "image/png"} {
			_, err := h.Render(t.Context(), kind, nil)
			if fits := (kind == "gif") == (mediaType == "image/gif"); fits != (err == nil) || !fits && !errors.Is(err, ErrRenderFailed) {
				t.Errorf("%s as %s: %v", kind, mediaType, err)
			}
		}
	}
	for name, want := range map[string]string{"gif-1.gif": "image/gif", "html-1.png": "image/png"} {
		if got := (File{Name: name}).mediaType(); got != want {
			t.Errorf("%s goes out as %s", name, got)
		}
	}
}

func TestHTTPRendererAcceptsOnlyAPNG(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/svg" {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("png"))
			return
		}
		http.Error(w, "Unsupported or external input", http.StatusUnprocessableEntity)
	}))
	defer srv.Close()
	h := &HTTPRenderer{BaseURL: srv.URL}
	if png, err := h.Render(context.Background(), "svg", []byte("<svg/>")); err != nil || string(png) != "png" {
		t.Errorf("svg = %q, %v", png, err)
	}
	if _, err := h.Render(context.Background(), "mermaid", []byte("x")); !errors.Is(err, ErrRenderRefused) {
		t.Errorf("refused render error = %v", err)
	}
}

func TestTheRendererClientGivesFixedErrors(t *testing.T) {
	const secret = "SECRET-TEXT"
	var status, requests int
	var mediaType string
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.Header().Set("Location", "/elsewhere")
		w.Header().Set("Content-Type", mediaType)
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	h := &HTTPRenderer{BaseURL: srv.URL + "/"}
	largest := make([]byte, maxImageBytes)
	for name, c := range map[string]struct {
		status    int
		mediaType string
		body      []byte
		want      error
		refused   bool // Visuals goes on with the next picture.
	}{
		"largest":   {200, "image/png", largest, nil, false},
		"too large": {200, "image/png", append(largest, 0), ErrRenderTooLarge, true},
		"no PNG":    {200, "text/html", []byte(secret), ErrRenderFailed, true},
		"long spec": {413, "text/plain", []byte(secret), ErrRenderTooLarge, true},
		"refused":   {422, "text/plain", []byte(secret), ErrRenderRefused, true},
		"deadline":  {504, "text/plain", []byte(secret), ErrRenderTimeout, true},
		"error":     {500, "text/plain", []byte(secret), ErrRenderFailed, true},
		"redirect":  {307, "text/plain", []byte(secret), ErrRenderFailed, true},
	} {
		requests, status, mediaType, body = 0, c.status, c.mediaType, c.body
		data, err := h.Render(t.Context(), "mermaid", []byte("x"))
		if !errors.Is(err, c.want) || errors.Is(err, ErrRenderRefused) != c.refused || requests != 1 {
			t.Errorf("%s: %v after %d requests, want %v", name, err, requests, c.want)
		}
		if err != nil && (data != nil || strings.Contains(err.Error(), secret)) {
			t.Errorf("%s: %d bytes, %v", name, len(data), err)
		}
	}
	if err := ErrRenderRefused; errors.Is(err, ErrRenderTooLarge) || errors.Is(err, ErrRenderFailed) {
		t.Error("a plain refusal is another error too")
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := h.Render(ctx, "mermaid", nil); !errors.Is(err, ErrRenderTimeout) {
		t.Errorf("no time: %v", err)
	}
	srv.Close()
	if _, err := h.Render(t.Context(), "mermaid", nil); err != errRenderDown {
		t.Errorf("down: %v", err)
	}
}

func TestTheRendererClientUsesNoProxyUnlessItGetsAClient(t *testing.T) {
	if webFetchTransport.(*http.Transport).Proxy != nil {
		t.Error("the transport has a proxy")
	}
	var used []string
	answer := func(name string) roundTrip {
		return func(*http.Request) (*http.Response, error) {
			used = append(used, name)
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"image/png"}}, Body: io.NopCloser(strings.NewReader("png"))}, nil
		}
	}
	old := webFetchTransport
	defer func() { webFetchTransport = old }()
	webFetchTransport = answer("default")
	for _, h := range []*HTTPRenderer{{BaseURL: "http://render"}, {BaseURL: "http://render", HTTP: &http.Client{Transport: answer("own")}}} {
		if data, err := h.Render(t.Context(), "mermaid", nil); err != nil || string(data) != "png" {
			t.Errorf("%q, %v", data, err)
		}
	}
	if strings.Join(used, " ") != "default own" {
		t.Errorf("used %q", used)
	}
}

// A refused picture (including a per-spec HTTP 504 converter timeout) does not
// stop the next one, but a transport error or transport timeout does.
func TestVisualsAsksAgainOnlyAfterARefusal(t *testing.T) {
	var status, requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.WriteHeader(status)
	}))
	defer srv.Close()
	const answer = "```mermaid\na\n```\n```mermaid\nb\n```"
	for code, want := range map[int]int{413: 2, 422: 2, 500: 2, 504: 2} {
		status, requests = code, 0
		if text, _, files := Visuals(t.Context(), &HTTPRenderer{BaseURL: srv.URL}, answer); requests != want || text != answer || len(files) != 0 {
			t.Errorf("HTTP %d: %d requests, want %d; text %q", code, requests, want, text)
		}
	}
	// A transport timeout stops later pictures.
	release := make(chan struct{})
	var slowReqs atomic.Int32
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		slowReqs.Add(1)
		<-release
	}))
	defer slow.Close()
	defer close(release)
	r := &HTTPRenderer{BaseURL: slow.URL, HTTP: &http.Client{Timeout: 30 * time.Millisecond}}
	if text, _, files := Visuals(t.Context(), r, answer); slowReqs.Load() != 1 || text != answer || len(files) != 0 {
		t.Errorf("transport timeout: %d requests, want 1; text %q", slowReqs.Load(), text)
	}
}

func TestATurnRepliesWithImagesAndStoresTheirNames(t *testing.T) {
	agent := &fakeAgent{answer: "A pelican:\n```mermaid\nflowchart TD\n```"}
	b, mem, rep := newBridge(agent)
	b.Render = &fakeRenderer{}
	b.Turn(context.Background(), tagged("1", "draw a pelican"))
	if len(rep.sent) != 1 || len(rep.sent[0].Files) != 1 || rep.sent[0].Components[0].Content != "A pelican:" {
		t.Fatalf("sent = %+v", rep.sent)
	}
	if len(mem.retained) != 1 || !strings.Contains(mem.retained[0], "A pelican:\n  [image 1: mermaid]") || strings.Contains(mem.retained[0], "flowchart") {
		t.Errorf("retained = %v", mem.retained)
	}
}

func TestVisualsStripsInlineSVGs(t *testing.T) {
	const (
		open = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 400 570" width="400" height="570">`
		cut  = open + "\n<rect width=\"400\" hei"
		svg  = open + "\n\n<rect/>\n</svg>"
		note = "\n\n" + svgNote
	)
	for _, c := range []struct{ name, answer, text, memo string }{
		{"closed block", "Here:\n\n```svg\n" + svg + "\n```\n\nend", "Here:\n\nend" + note, "Here:\n\n[svg omitted]\n\nend"},
		{"cut-off block", "Here:\n```svg\n" + cut, "Here:" + note, "Here:\n[svg omitted]"},
		{"upper case and more marks", "a\n````SVG title\n```\n" + svg + "\n````\nb", "a\n\nb" + note, "a\n[svg omitted]\nb"},
		{"tildes", "a\n~~~svg\n" + svg + "\n~~~\nb", "a\n\nb" + note, "a\n[svg omitted]\nb"},
		{"xml", "a\n```xml\n<?xml version=\"1.0\"?>\n" + svg + "\n```\nb", "a\n\nb" + note, "a\n[svg omitted]\nb"},
		{"html cut off", "a\n```html\n" + cut, "a" + note, "a\n[svg omitted]"},
		{"no tag", "a\n```\n<SVG/>\n```\nb", "a\n\nb" + note, "a\n[svg omitted]\nb"},
		{"no tag same-line close", "a\n```\n" + open + "</svg>```\nb", "a\n\nb" + note, "a\n[svg omitted]\nb"},
		{"no tag cut off", "a\n```\n" + cut, "a" + note, "a\n[svg omitted]"},
		{"fence after text", "Here: ```svg\n" + svg + "```\nend", "Here:\nend" + note, "Here: [svg omitted]\nend"},
		{"text after closing fence", "```svg\n" + open + "</svg>\n``` That is the logo.\nMore text", "That is the logo.\nMore text" + note, "[svg omitted] That is the logo.\nMore text"},
		{"text after same-line close", "```svg\n" + open + "</svg>``` That is the logo.\nMore text", "That is the logo.\nMore text" + note, "[svg omitted] That is the logo.\nMore text"},
		{"single-line svg fence", "a ```svg <svg viewBox=\"0 0 9 9\"><g/></svg>``` b", "a b" + note, "a [svg omitted] b"},
		{"single-line xml fence", "a ```xml <svg viewBox=\"0 0 9 9\"><g/></svg>``` b", "a b" + note, "a [svg omitted] b"},
		{"unicode close line", "```svg\n<svg viewBox=\"0 0 9 9\"><text>İstanbul</text></svg>``` Keep this.\nMore", "Keep this.\nMore" + note, "[svg omitted] Keep this.\nMore"},
		{"unicode code span", "a `<svg viewBox=\"0 0 9 9\">ȺȺȺȺȺȺȺ</svg>` b", "a b" + note, "a [svg omitted] b"},
		{"quoted fence", "> ```svg\n> " + open + "</svg>\n> ```\nend", ">\nend" + note, "> [svg omitted]\nend"},
		{"bare", "a\n" + svg + "\nb", "a\n\nb" + note, "a\n[svg omitted]\nb"},
		{"bare in a sentence", "a " + svg + " b", "a b" + note, "a [svg omitted] b"},
		{"bare in a code span", "a `" + open + "</svg>` b", "a b" + note, "a [svg omitted] b"},
		{"bare nested", "a\n<svg><svg x=\"1\"></svg><g/></svg>\nb", "a\n\nb" + note, "a\n[svg omitted]\nb"},
		{"bare cut off", "a\n" + cut, "a" + note, "a\n[svg omitted]"},
		{"bare cut off in its tag", "a\n<svg width=\"40", "a" + note, "a\n[svg omitted]"},
		{"bare with no attributes cut off", "a\n<svg>\n<rect/>", "a" + note, "a\n[svg omitted]"},
		{"bare before code", "a\n" + cut + "\n```go\nx\n```", "a\n\n```go\nx\n```" + note, "a\n[svg omitted]\n```go\nx\n```"},
		{"prose before a drawing", "No <svg> tags.\n" + svg, "No <svg> tags." + note, "No <svg> tags.\n[svg omitted]"},
		{"two", "a\n```svg\n<svg/>\n```\n\n" + svg + "\n\n  b", "a\n\n  b" + note, "a\n[svg omitted]\n\n[svg omitted]\n\n  b"},
		{"only an SVG", "```svg\n" + cut, svgOnly, "[svg omitted]"},
	} {
		// The nil renderer strips the same.
		for _, r := range []Renderer{nil, &fakeRenderer{}} {
			text, memo, files := Visuals(context.Background(), r, c.answer)
			if text != c.text || memo != c.memo || files != nil {
				t.Errorf("%s:\ntext %q\nwant %q\nmemo %q\nwant %q\nfiles %v", c.name, text, c.text, memo, c.memo, files)
			}
			if f, ok := r.(*fakeRenderer); ok && len(f.kinds) != 0 {
				t.Errorf("%s: the renderer got %v", c.name, f.kinds)
			}
		}
	}
}

func TestVisualsKeepsTextThatOnlyNamesSVG(t *testing.T) {
	for _, answer := range []string{
		"Discord shows no `<svg>` tags, and `</svg>` ends one. Use <b>.",
		"Discord shows no <svg> tags or <b> tags.",
		"Put `<svg viewBox=\"0 0 24 24\"` on the root, then add paths.",
		"Wrap it in `<svg>...</svg>`.",
		"Wrap the paths in `<svg ...</svg>`.",
		"Malformed `<svg viewBox=\"0 0 1 1\"</svg>` tag.",
		"The <svg element.",
		"```xml\n<note>\n\n\n\n<svg/></note>\n```",
		"```html\n<p>hi</p>\n```",
		"```html\n<div><svg viewBox=\"0 0 1 1\">",
		"```go\ns := \"<svg xmlns=\"\n```\nsvg",
	} {
		if text, memo, files := Visuals(context.Background(), &fakeRenderer{}, answer); text != answer || memo != answer || files != nil {
			t.Errorf("answer %q\ntext %q\nmemo %q", answer, text, memo)
		}
	}
}

func TestVisualsDrawsBlocksBesideAStrippedSVG(t *testing.T) {
	answer := "```svg\n<svg/>\n```\n```mermaid\nflowchart TD\n```"
	text, memo, files := Visuals(context.Background(), &fakeRenderer{}, answer)
	if text != imageMark+"\n\n"+svgNote || memo != "[svg omitted]\n[image 1: mermaid]" || len(files) != 1 {
		t.Errorf("text %q, memo %q, files %v", text, memo, files)
	}
	r := &tableRenderer{}
	_, memo, _ = Visuals(context.Background(), r, "| a |\n|---|\n| <svg x=\"1\"></svg>b |\n")
	if len(r.specs) != 1 || !strings.Contains(string(r.specs[0]), `[["b"]]`) || !strings.Contains(memo, "[svg omitted]b") {
		t.Errorf("specs %s, memo %q", r.specs, memo)
	}
}
