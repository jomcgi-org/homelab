package discord

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math/rand"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/run/evalapi"
)

func encodePNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// noise is a picture that no format makes much smaller.
func noise(width, height int) image.Image {
	img, random := image.NewNRGBA(image.Rect(0, 0, width, height)), rand.New(rand.NewSource(1))
	for i := range img.Pix {
		img.Pix[i] = byte(random.Intn(256)) | byte(i%4/3*0xff)
	}
	return img
}

func TestAPreviewIsASmallCopyOfThePicture(t *testing.T) {
	for _, c := range []struct{ width, height, wantWidth, wantHeight int }{
		{2048, 1024, 768, 384},
		{1140, 2280, 384, 768},
		{769, 769, 768, 768},
		{40, 4096, 8, 768},
		{4096, 1, 768, 1},
	} {
		data := pngOf(t, c.width, c.height)
		got, ok := picturePreview(data)
		if !ok || len(got.Data) > maxPreviewBytes {
			t.Fatalf("%dx%d: no preview, or %d bytes", c.width, c.height, len(got.Data))
		}
		img, format, err := image.Decode(bytes.NewReader(got.Data))
		if err != nil || got.MediaType != "image/"+format {
			t.Fatalf("%dx%d: %s is %q: %v", c.width, c.height, got.MediaType, format, err)
		}
		if size := img.Bounds().Size(); size != image.Pt(c.wantWidth, c.wantHeight) {
			t.Errorf("%dx%d: preview of %v", c.width, c.height, size)
		}
	}
	for _, data := range [][]byte{pngOf(t, 40, 30), pngOf(t, previewEdge, previewEdge)} {
		if got, ok := picturePreview(data); !ok || got.MediaType != "image/png" || !bytes.Equal(got.Data, data) {
			t.Errorf("a small picture changed: %s, %d of %d bytes", got.MediaType, len(got.Data), len(data))
		}
	}
	// A small picture with too many bytes gets a smaller encoding, and a photo is a JPEG.
	busy := encodePNG(t, noise(400, 400))
	if got, ok := picturePreview(busy); len(busy) <= maxPreviewBytes || !ok || got.MediaType != "image/jpeg" || len(got.Data) > maxPreviewBytes {
		t.Errorf("a busy picture: %s, %d of %d bytes", got.MediaType, len(got.Data), len(busy))
	}
}

func TestAPictureWithoutAPreview(t *testing.T) {
	for name, data := range map[string][]byte{
		"no PNG":          []byte("heron"),
		"empty":           nil,
		"cut off":         pngOf(t, 2048, 2048)[:60],
		"too many pixels": pngOf(t, 4096, 3073),
		"too many bytes":  encodePNG(t, noise(768, 768)),
	} {
		if got, ok := picturePreview(data); ok {
			t.Errorf("%s: %s, %d bytes", name, got.MediaType, len(got.Data))
		}
	}
	if _, ok := previewMessage([]File{{Name: "svg-1.png", Data: []byte("heron")}}); ok {
		t.Error("a message without an image")
	}
}

// Each pixel of the copy is the average of its area, on a white ground.
func TestShrinkAveragesTheArea(t *testing.T) {
	src := image.NewNRGBA(image.Rect(10, 20, 13, 22)) // 3x2, away from the origin
	draw.Draw(src, src.Rect, image.Black, image.Point{}, draw.Src)
	src.Set(12, 20, color.NRGBA{255, 0, 0, 255})
	src.Set(12, 21, color.NRGBA{}) // Transparent, so white.
	got := shrink(src, 2, 1)
	// The right pixel covers half a black column and the whole last one.
	for x, want := range []color.RGBA{{0, 0, 0, 255}, {170, 85, 85, 255}} {
		if c := got.RGBAAt(x, 0); c != want {
			t.Errorf("pixel %d is %v, want %v", x, c, want)
		}
	}
	same := shrink(src, 3, 2)
	if a, b := same.RGBAAt(2, 0), same.RGBAAt(2, 1); a != (color.RGBA{255, 0, 0, 255}) || b != (color.RGBA{255, 255, 255, 255}) {
		t.Errorf("the same size gives %v and %v", a, b)
	}
}

// previews are the text and the images of each user message after the prompt.
func (r sentRequest) previews(t *testing.T) (texts []string, images [][]byte) {
	t.Helper()
	for _, m := range r.Messages[2:] {
		if m.Role != "user" {
			continue
		}
		var text string
		var parts []openRouterPart
		if json.Unmarshal(m.Content, &text) == nil {
			texts = append(texts, text)
			continue
		}
		if err := json.Unmarshal(m.Content, &parts); err != nil || len(parts) < 2 || parts[0].Type != "text" {
			t.Fatalf("content %s: %v", m.Content, err)
		}
		texts = append(texts, parts[0].Text)
		for _, p := range parts[1:] {
			if p.Type != "image_url" || p.ImageURL == nil {
				t.Fatalf("part %+v", p)
			}
			_, encoded, _ := strings.Cut(p.ImageURL.URL, ";base64,")
			data, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil || !strings.HasPrefix(p.ImageURL.URL, "data:image/") {
				t.Fatalf("URL %.40s: %v", p.ImageURL.URL, err)
			}
			images = append(images, data)
		}
	}
	return texts, images
}

func replaceArgs(kind, source, replace string) string {
	raw, _ := json.Marshal(map[string]string{"kind": kind, "source": source, "replace": replace})
	return string(raw)
}

// drawInTurn draws pictures of a size of their own, so that a test can tell them apart.
type drawInTurn struct {
	pngs [][]byte
	errs map[int]error
	n    int
}

func (r *drawInTurn) Render(context.Context, string, []byte) ([]byte, error) {
	i := r.n
	r.n++
	return r.pngs[i%len(r.pngs)], r.errs[i]
}

func newDrawInTurn(t *testing.T) (*toolFixture, *drawInTurn, *fakeReplies) {
	t.Helper()
	f, r, rep := newTools(t), &drawInTurn{errs: map[int]error{}}, &fakeReplies{}
	for i := range 8 {
		r.pngs = append(r.pngs, pngOf(t, 40+i, 30))
	}
	f.b.Render, f.b.Replies = r, rep
	return f, r, rep
}

// The model sees what it drew, repairs it, and sees only the repaired picture then.
// invariant: HOME-2799-1
func TestTheModelSeesAndRepairsItsPicture(t *testing.T) {
	f, r, rep := newDrawInTurn(t)
	mem := &fakeMemory{}
	f.b.Memory = mem
	sent := f.turn(t, openA,
		callsTools("", [2]string{"render_image", renderArgs("svg", "<svg>heron</svg>")}),
		callsTools("", [2]string{"render_image", replaceArgs("html", "<p>heron</p>", "svg-1.png")}),
		callsTools("", [2]string{"memory_recall", `{"query":"lake"}`}),
		says("Here it is."))
	if len(sent) != 4 {
		t.Fatalf("%d calls of the model", len(sent))
	}
	if texts, _ := sent[0].previews(t); len(texts) != 0 {
		t.Errorf("a preview before a picture: %q", texts)
	}
	texts, images := sent[1].previews(t)
	if len(texts) != 1 || !strings.HasPrefix(texts[0], "Preview of svg-1.png, ") || !strings.Contains(texts[0], "call render_image with replace") ||
		len(images) != 1 || !bytes.Equal(images[0], r.pngs[0]) {
		t.Errorf("the first preview: %q, %d images", texts, len(images))
	}
	if roles := sent[1].Messages; roles[3].Role != "tool" || roles[4].Role != "user" {
		t.Errorf("messages %+v", roles)
	}
	for i, r2 := range sent[2:] { // The preview stays while no other picture comes.
		texts, images = r2.previews(t)
		if len(texts) != 2 || texts[0] != previewOmitted || !strings.HasPrefix(texts[1], "Preview of svg-1.png, ") || len(images) != 1 || !bytes.Equal(images[0], r.pngs[1]) {
			t.Errorf("call %d: %q, %d images", i+3, texts, len(images))
		}
	}
	for i, r2 := range sent {
		if r2.Provider.DataCollection != "deny" {
			t.Errorf("call %d: data_collection %q", i+1, r2.Provider.DataCollection)
		}
	}
	if len(rep.sent) != 1 || len(rep.sent[0].Files) != 1 || rep.sent[0].Files[0].Name != "svg-1.png" || !bytes.Equal(rep.sent[0].Files[0].Data, r.pngs[1]) {
		t.Errorf("replies %+v", rep.sent)
	}
	if len(mem.retained) != 1 || strings.Contains(mem.retained[0], "Preview of") || strings.Contains(f.log.String(), "Preview of") || strings.Contains(f.log.String(), "base64") {
		t.Errorf("memory %q, log %s", mem.retained, f.log)
	}
}

// All pictures of one message go into one preview message, those of a script too.
func TestThePicturesOfOneStepShareAPreviewMessage(t *testing.T) {
	f, r, rep := newDrawInTurn(t)
	f.b.Config.OpenRouter.CodeRun = &fakeRunner{run: func(string) (CodeRunResult, error) {
		return CodeRunResult{Artifacts: []evalapi.Artifact{{Kind: "svg", Source: "a"}, {Kind: "html", Source: "b"}}}, nil
	}}
	sent := f.turn(t, openA, loads("code"),
		callsTools("", [2]string{"render_image", renderArgs("mermaid", "x")}, [2]string{"code_run", scriptArgs("emit()")}),
		callsTools("", [2]string{"render_image", replaceArgs("html", "c", "svg-2.png")}),
		says("done"))
	texts, images := sent[2].previews(t)
	if len(texts) != 1 || !strings.HasPrefix(texts[0], "Preview of mermaid-1.png, svg-2.png, html-3.png, ") || len(images) != 3 || !bytes.Equal(images[2], r.pngs[2]) {
		t.Errorf("%q, %d images", texts, len(images))
	}
	texts, images = sent[3].previews(t)
	if len(texts) != 2 || texts[0] != previewOmitted || len(images) != 1 || !bytes.Equal(images[0], r.pngs[3]) {
		t.Errorf("after the repair: %q, %d images", texts, len(images))
	}
	if files := rep.sent[0].Files; len(files) != 3 || !bytes.Equal(files[1].Data, r.pngs[3]) || !bytes.Equal(files[0].Data, r.pngs[0]) {
		t.Errorf("%d files", len(files))
	}
}

// The last call has no tools, so a preview could change nothing there.
func TestTheLastCallGetsNoNewPreview(t *testing.T) {
	f, r, _ := newDrawInTurn(t)
	recall := callsTools("", [2]string{"memory_recall", `{"query":"lake"}`})
	draw := callsTools("", [2]string{"render_image", renderArgs("svg", "x")})
	sent := f.turn(t, openA, recall, draw, recall, recall, draw, says("done"))
	if len(sent) != maxOpenRouterToolSteps || sent[5].ToolChoice != "none" || r.n != 2 {
		t.Fatalf("%d calls of the model, %d renders", len(sent), r.n)
	}
	if texts, images := sent[4].previews(t); len(texts) != 1 || len(images) != 1 {
		t.Errorf("the fifth call: %q, %d images", texts, len(images))
	}
	if texts, images := sent[5].previews(t); len(texts) != 1 || texts[0] != previewOmitted || len(images) != 0 {
		t.Errorf("the last call: %q, %d images", texts, len(images))
	}
}

// A replacement takes the place of its picture also when the answer is full, and it
// counts as a call.
func TestAReplacementTakesNoPlaceOfItsOwn(t *testing.T) {
	f, r, rep := newDrawInTurn(t)
	draw := [2]string{"render_image", renderArgs("mermaid", "x")}
	replace := [2]string{"render_image", replaceArgs("html", "y", "mermaid-2.png")}
	sent := f.turn(t, openA, callsTools("", draw, draw, draw, draw), callsTools("", replace, replace, replace), says("done"))
	want := fmt.Sprintf(`{"ok":true,"kind":"html","filename":"mermaid-2.png","width_px":44,"height_px":30,"bytes":%d,"note":%q}`, len(r.pngs[4]), renderReplaceNote+" "+renderImageNote)
	if got := sent[2].result(t, 9); got != want {
		t.Errorf("%s\nwant %s", got, want)
	}
	if got := sent[2].result(t, 11); !strings.Contains(got, "at most 6 calls of render_image") || r.n != 6 {
		t.Errorf("the seventh call: %s after %d renders", got, r.n)
	}
	var names []string
	for _, file := range rep.sent[0].Files {
		names = append(names, file.Name)
	}
	if strings.Join(names, " ") != "mermaid-1.png mermaid-2.png mermaid-3.png mermaid-4.png" || !bytes.Equal(rep.sent[0].Files[1].Data, r.pngs[5]) {
		t.Errorf("files %q", names)
	}
}

func TestAFailedReplacementKeepsThePicture(t *testing.T) {
	for reason, err := range map[string]error{"refused": ErrRenderRefused, "timeout": ErrRenderTimeout} {
		f, r, rep := newDrawInTurn(t)
		r.errs[1] = err
		sent := f.turn(t, openA, callsTools("", [2]string{"render_image", renderArgs("svg", "x")}),
			callsTools("", [2]string{"render_image", replaceArgs("svg", "y", "svg-1.png")}), says("done"))
		if got := sent[2].result(t, 6); !strings.Contains(got, `"ok":false,"reason":"`+reason+`"`) || !strings.Contains(got, "Your answer still has the earlier svg-1.png.") {
			t.Errorf("%s: %s", reason, got)
		}
		if files := rep.sent[0].Files; len(files) != 1 || !bytes.Equal(files[0].Data, r.pngs[0]) {
			t.Errorf("%s: %d files", reason, len(files))
		}
		if texts, images := sent[2].previews(t); len(texts) != 1 || texts[0] == previewOmitted || len(images) != 1 {
			t.Errorf("%s: %q, %d images", reason, texts, len(images))
		}
	}
}

func TestAWrongReplaceDrawsNothing(t *testing.T) {
	f, r, _ := newDrawInTurn(t)
	if got := f.call(t, openA, "render_image", replaceArgs("svg", "x", "svg-1.png")); !strings.Contains(got, "Nothing is drawn for this answer yet.") || r.n != 0 {
		t.Errorf("without a picture: %s after %d renders", got, r.n)
	}
	for name, args := range map[string]string{
		"another name": replaceArgs("svg", "x", "svg-2.png"),
		"a paid one":   replaceArgs("svg", "x", "generated-2.png"),
	} {
		pictures := &replyImages{}
		tools := turnTools{log: f.b.Log}
		addRenderImageTool(&tools, r, pictures)
		if _, refused := tools.call(t.Context(), "render_image", renderArgs("svg", "x")); refused != nil {
			t.Fatal(refused)
		}
		pictures.add("generated", "png", []byte("paid"))
		before := r.n
		_, refused := tools.call(t.Context(), "render_image", args)
		if refused == nil || refused.reason != "bad_arguments" || !strings.Contains(refused.text, "are: svg-1.png.") || r.n != before {
			t.Errorf("%s: %v after %d renders", name, refused, r.n-before)
		}
	}
	for name, args := range map[string]string{
		"no string": `{"kind":"svg","source":"x","replace":1}`,
		"more":      `{"kind":"svg","source":"x","replace":"svg-1.png","heron":1}`,
		"uppercase": `{"kind":"svg","source":"x","Replace":"svg-1.png"}`,
	} {
		before := r.n
		if got := f.call(t, openA, "render_image", args); got != `{"error":"`+errRenderImageArguments.text+`"}` || r.n != before {
			t.Errorf("%s: %s", name, got)
		}
	}
	// An empty one is a new picture, and a research run replaces nothing.
	if got := f.call(t, openA, "render_image", replaceArgs("svg", "x", "")); !strings.HasPrefix(got, `{"ok":true`) {
		t.Errorf("an empty replace: %s", got)
	}
	if got := f.check(t.Context(), replaceArgs("mermaid", "x", "mermaid-1.png")); got != `{"error":"`+errRenderArguments.text+`"}` {
		t.Errorf("a research run: %s", got)
	}
}

// The model picks html for text, and learns what cuts SVG text off.
func TestTheToolSaysWhichKindFitsText(t *testing.T) {
	f, _ := newRenderCheck(t)
	tools := f.turn(t, openA, says("done"))[0].Tools
	var about string
	for _, tool := range tools {
		if tool.Function.Name == "render_image" {
			about = tool.Function.Description
		}
	}
	for text, phrases := range map[string][]string{
		about: {
			"html (the default for any picture with text: a meme, a caption", "CSS wraps its text", "an inline <svg> in the page",
			"svg (only a drawing with little or no text", "wide margins", "feTurbulence", "replace set to its filename",
		},
		codeGuide:           {"Use html for anything with text", "SVG text never wraps", "feTurbulence", "call render_image with replace"},
		renderAdvice["svg"]: {"use html with an inline <svg>"},
	} {
		for _, phrase := range phrases {
			if !strings.Contains(text, phrase) {
				t.Errorf("no %q in %q", phrase, text)
			}
		}
	}
	if strings.Index(about, "html (") > strings.Index(about, "svg (") {
		t.Error("svg comes before html")
	}
}
