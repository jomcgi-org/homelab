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

// The model sees the start and the middle of a GIF, with each frame on top of the last.
func TestAPreviewOfAGIFShowsTwoMoments(t *testing.T) {
	red, blue := color.RGBA{255, 0, 0, 255}, color.RGBA{0, 0, 255, 255}
	for _, c := range []struct {
		width, height int
		size          image.Point
		middle        image.Point // The top left corner of the second moment.
	}{
		{100, 200, image.Pt(204, 200), image.Pt(104, 0)},
		{200, 100, image.Pt(200, 204), image.Pt(0, 104)},
		{760, 1024, image.Pt(768, 516), image.Pt(386, 0)},
	} {
		got, ok := picturePreview(gifOf(t, c.width, c.height, red, color.Black, blue, color.Black))
		img, format, err := image.Decode(bytes.NewReader(got.Data))
		if !ok || err != nil || got.MediaType != "image/"+format || format == "gif" || len(got.Data) > maxPreviewBytes {
			t.Fatalf("%dx%d: %s, %v", c.width, c.height, got.MediaType, err)
		}
		if size := img.Bounds().Size(); size != c.size {
			t.Errorf("%dx%d: preview of %v", c.width, c.height, size)
		}
		// Three quarters into the second moment, the red of the first frame is still there.
		side := 3 * (c.size.X - c.middle.X) / 4
		for at, want := range map[image.Point]color.RGBA{
			image.Pt(5, 5): red, c.middle.Add(image.Pt(5, 5)): blue, c.middle.Add(image.Pt(side, 5)): red,
		} {
			r, g, b, _ := img.At(at.X, at.Y).RGBA()
			for i, v := range []uint32{r, g, b} {
				if d := int(v>>8) - int([]uint8{want.R, want.G, want.B}[i]); d < -9 || d > 9 {
					t.Errorf("%dx%d: %v is %d %d %d, want %v", c.width, c.height, at, r>>8, g>>8, b>>8, want)
					break
				}
			}
		}
	}
	// What the decoder would need, and not only the canvas, has a bound.
	if _, ok := gifMoments(nil, gifShape{1024, 1024, 60, 4*maxPreviewPixels + 1}); ok {
		t.Error("a GIF of too many pixels has a preview")
	}
	broken := gifOf(t, 40, 30, red)
	broken[len(broken)-4] ^= 0xff
	if _, ok := completeGIF(broken); ok {
		if got, ok := picturePreview(broken[:len(broken)-1]); ok {
			t.Errorf("a cut-off GIF: %s", got.MediaType)
		}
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

// A picture that becomes a GIF, or stops to be one, keeps its place and gets the extension
// that fits. The old name is gone then.
// invariant: HOME-2832-1
func TestAReplacementOfTheOtherTypeChangesTheExtension(t *testing.T) {
	f, r := newRenderCheck(t)
	rep := &fakeReplies{}
	f.b.Replies, r.gif = rep, gifOf(t, 50, 30, color.Black, color.White)
	draw := func(args string) string { return callsTools("", [2]string{"render_image", args}) }
	sent := f.turn(t, openA,
		callsTools("", [2]string{"render_image", renderArgs("html", "a")}, [2]string{"render_image", renderArgs("svg", "b")}),
		draw(replaceArgs("gif", "c", "html-1.png")),
		draw(replaceArgs("gif", "d", "html-1.gif")),
		draw(replaceArgs("html", "e", "html-1.png")),
		says("done"))
	if got := sent[2].result(t, 7); !strings.Contains(got, `"filename":"html-1.gif"`) || !strings.Contains(got, "This picture replaced html-1.png. "+renderImageNote) {
		t.Errorf("to a GIF: %s", got)
	}
	texts, images := sent[2].previews(t)
	if last := texts[len(texts)-1]; !strings.HasPrefix(last, "Preview of html-1.gif, ") || !strings.Contains(last, "A GIF shows its start, then its middle") ||
		!strings.Contains(last, "Check all four edges for stray white borders or cut-off content") || len(images) != 1 {
		t.Errorf("the preview: %q, %d images", texts, len(images))
	}
	if first, _ := sent[1].previews(t); strings.Contains(first[0], "A GIF") {
		t.Errorf("the preview of PNGs: %q", first)
	}
	if got := sent[4].result(t, 13); !strings.Contains(got, "are: html-1.gif, svg-2.png.") {
		t.Errorf("the old name: %s", got)
	}
	if files := rep.sent[0].Files; len(files) != 2 || files[0].Name != "html-1.gif" || !bytes.Equal(files[0].Data, r.gif) || files[1].Name != "svg-2.png" {
		t.Errorf("replies %+v", rep.sent)
	}

	pictures := &replyImages{}
	for _, step := range []struct {
		kind string
		slot int
		want string
	}{{"gif", newPicture, "gif-1.gif"}, {"html", 0, "gif-1.png"}, {"gif", 0, "gif-1.gif"}} {
		if out, err := pictures.render(t.Context(), r, step.kind, "x", step.slot); err != nil || out.Filename != step.want {
			t.Errorf("%+v: %+v, %v", step, out, err)
		}
	}
	if names := pictures.drawnNames(); len(names) != 1 || len(pictures.drawn) != 1 || len(pictures.takeUnseen()) != 1 {
		t.Errorf("names %q of %v", names, pictures.drawn)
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
			"figure (first choice for data, charts and flows", "with no trend or ranking, use prose", "Over time: line", "Ranked names: hbars", "Weekdays, hours: bars",
			"Two series for each bucket: paired", "3 to 12 series over time: multiples", "quota: meter", "Exact columns: table", "at most 12 nodes: flow",
			"{label,value:text or number,delta?:text,lead?:true}", "These six take unit?", "null in rows is a gap", "focal?:row label", "focal?:series",
			"table {columns,rows:[[text]],bars?:[column],focal_row?:first cell}", "totals and chart into one figure", "Use the apps pack", "source: where the data is from",
			"vega-lite (only a plot that no form shows", "mermaid (only a sequence, gantt or class diagram on request",
			"html (any other picture with text: a meme, a caption", "CSS wraps its text", "an inline <svg> in the page",
			"Fill the 380 px body. Pad inside.", `width="100%" and viewBox`,
			"svg (only a drawing with little or no text", "wide margins", "feTurbulence", "replace set to its filename",
			"gif (only when someone asks for motion", "@keyframes that loop", "at most 1024 px high", "transform-origin in viewBox px",
		},
		codeGuide:           {"Use html for anything else with text", "SVG text never wraps", "feTurbulence", "Use gif only for something that must move", "set transform-origin to its joint", "call render_image with replace"},
		renderAdvice["svg"]: {"use html with an inline <svg>"},
	} {
		for _, phrase := range phrases {
			if !strings.Contains(text, phrase) {
				t.Errorf("no %q in %q", phrase, text)
			}
		}
	}
	for _, order := range [][2]string{{"figure (", "vega-lite ("}, {"figure (", "html ("}, {"html (", "svg ("}} {
		if strings.Index(about, order[0]) > strings.Index(about, order[1]) {
			t.Errorf("%s comes before %s", order[1], order[0])
		}
	}
}
