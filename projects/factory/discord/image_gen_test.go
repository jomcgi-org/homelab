package discord

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	pngBytes  = "\x89PNG\r\n\x1a\npelican"
	jpegBytes = "\xff\xd8\xff\xe0pelican"
	webpBytes = "RIFF\x10\x00\x00\x00WEBPVP8 pelican"
)

// fakeImages makes one picture for each call.
type fakeImages struct {
	prompts, ratios []string
	err             error
}

func (g *fakeImages) GenerateImage(_ context.Context, prompt, ratio string) (GeneratedImage, error) {
	g.prompts, g.ratios = append(g.prompts, prompt), append(g.ratios, ratio)
	if g.err != nil {
		return GeneratedImage{}, g.err
	}
	return GeneratedImage{Extension: "png", Data: []byte(pngBytes)}, nil
}

// newImages is newTools with image_generate, and with the replies and the memory of
// the bridge at hand.
func newImages(t *testing.T) (*toolFixture, *fakeImages, *fakeReplies, *fakeMemory) {
	t.Helper()
	f, g, rep, mem := newTools(t), &fakeImages{}, &fakeReplies{}, &fakeMemory{}
	f.b.Config.OpenRouter.ImageGen, f.b.ImageGen = &OpenRouterImageConfig{Model: "i"}, g
	f.b.Replies, f.b.Memory = rep, mem
	return f, g, rep, mem
}

func imageArgs(prompt string) string {
	raw, _ := json.Marshal(map[string]string{"prompt": prompt})
	return string(raw)
}

// pictures is a response with one picture. more goes after the data.
func pictures(data, more string) string {
	return `{"created":1,"data":[{"b64_json":"` + base64.StdEncoding.EncodeToString([]byte(data)) + `","media_type":"image/png"}]` + more + `}`
}

// imageAgent is an agent whose image API is h.
func imageAgent(t *testing.T, h http.HandlerFunc) *OpenRouterAgent {
	c := deployedModel
	c.ImageGen = &OpenRouterImageConfig{Model: "google/gemini-3.1-flash-lite-image"}
	return openRouterFixture(t, c, h)
}

func generate(ctx context.Context, a *OpenRouterAgent, ratio string) (GeneratedImage, *turnRecord, error) {
	record := &turnRecord{}
	out, err := a.GenerateImage(context.WithValue(ctx, turnRecordKey{}, record), "a pelican", ratio)
	return out, record, err
}

// invariant: HOME-2799-1
// invariant: HOME-2799-2
// invariant: HOME-2832-1
func TestAPictureRequestHoldsOnlyItsPrompt(t *testing.T) {
	var got map[string]any
	var header http.Header
	var path string
	a := imageAgent(t, func(w http.ResponseWriter, r *http.Request) {
		got, header, path = nil, r.Header, r.Method+" "+r.URL.Path
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, pictures(pngBytes, `,"usage":{"cost":0.0336}`))
	})
	out, record, err := generate(t.Context(), a, "16:9")
	if err != nil || out.Extension != "png" || string(out.Data) != pngBytes {
		t.Fatalf("picture %+v, %v", out, err)
	}
	want := map[string]any{
		"model": "google/gemini-3.1-flash-lite-image", "prompt": "a pelican", "response_format": "b64_json", "aspect_ratio": "16:9",
		"provider": map[string]any{"data_collection": "deny"},
	}
	if path != "POST /api/v1/images" || !reflect.DeepEqual(got, want) {
		t.Errorf("%s with %v\nwant %v", path, got, want)
	}
	if header.Get("Authorization") != "Bearer "+testKey || header.Get("HTTP-Referer") == "" || header.Get("X-Title") == "" {
		t.Errorf("headers %v", header)
	}
	if record.costMicros != 33_600 || record.costEstimated || record.model != deployedModel.Model {
		t.Errorf("record %+v", record)
	}

	// The policy can pin the provider, and cannot allow data collection.
	if err := json.Unmarshal([]byte(`{"model":"i","provider":{"only":["p"],"allowFallbacks":false,"data_collection":"allow","dataCollection":"allow"}}`), a.Config.ImageGen); err != nil {
		t.Fatal(err)
	}
	if _, _, err := generate(t.Context(), a, ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["aspect_ratio"]; ok || !reflect.DeepEqual(got["provider"], map[string]any{"only": []any{"p"}, "allow_fallbacks": false, "data_collection": "deny"}) {
		t.Errorf("request %v", got)
	}
}

// invariant: HOME-2832-1
func TestOnlyAKnownPictureTypeIsAccepted(t *testing.T) {
	exact := pngBytes + strings.Repeat("a", maxImageBytes-len(pngBytes))
	for name, c := range map[string]struct {
		data, extension string
		err             error
	}{
		"png": {pngBytes, "png", nil}, "jpeg": {jpegBytes, "jpg", nil}, "webp": {webpBytes, "webp", nil},
		"largest":   {exact, "png", nil},
		"too large": {exact + "a", "", errImageTooBig},
		"far over":  {exact + exact, "", errImageTooBig},
		"gif":       {"GIF89a" + leaked, "", errImageType},
		"svg":       {"<svg>" + leaked, "", errImageType},
		"html":      {"<!doctype html>" + leaked, "", errImageType},
	} {
		out, _, err := generate(t.Context(), imageAgent(t, answers(200, pictures(c.data, ""))), "")
		if !errors.Is(err, c.err) || out.Extension != c.extension || (c.err == nil) != (string(out.Data) == c.data) {
			t.Errorf("%s: extension %q, %d bytes, %v", name, out.Extension, len(out.Data), err)
		}
	}
	if _, err := decodeImage("not base64 " + leaked); err != errImageType {
		t.Errorf("no base64: %v", err)
	}
}

// invariant: HOME-2799-2
func TestAPictureNeverEscapesTheCostLimits(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
		cost   int64
		failed bool
	}{
		"cost":              {200, pictures(pngBytes, `,"usage":{"cost":0.03}`), 30_000, false},
		"no usage":          {200, pictures(pngBytes, ""), imageFallbackMicros, false},
		"no cost":           {200, pictures(pngBytes, `,"usage":{"cost":null}`), imageFallbackMicros, false},
		"negative cost":     {200, pictures(pngBytes, `,"usage":{"cost":-1}`), imageFallbackMicros, false},
		"broken response":   {200, leaked, imageFallbackMicros, true},
		"no picture":        {200, `{"data":[],"usage":{"cost":0.001}}`, 1000, true},
		"error with 200":    {200, `{"error":{"code":502,"message":"` + leaked + `"}}`, imageFallbackMicros, true},
		"provider failed":   {502, `{"error":{"code":502,"message":"` + leaked + `"}}`, imageFallbackMicros, true},
		"provider timeout":  {408, `{}`, imageFallbackMicros, true},
		"redirect":          {307, `{}`, imageFallbackMicros, true},
		"refused":           {400, `{"error":{"code":400,"message":"` + leaked + `"}}`, 0, true},
		"no credits":        {402, `{"error":{"code":402,"message":"` + leaked + `"}}`, 0, true},
		"refused with cost": {400, `{"error":{"code":400},"usage":{"cost":0.01}}`, 10_000, true},
	} {
		out, record, err := generate(t.Context(), imageAgent(t, answers(c.status, c.body)), "")
		estimated := c.cost == imageFallbackMicros
		if record.costMicros != c.cost || record.costEstimated != estimated || (err != nil) != c.failed || c.failed && out.Data != nil {
			t.Errorf("%s: cost %d (estimated %t), %v; want %d", name, record.costMicros, record.costEstimated, err, c.cost)
		}
		if err != nil && strings.Contains(err.Error(), "quoted") {
			t.Errorf("%s: the error quotes the response: %v", name, err)
		}
	}

	// The provider has the request when the time ends.
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	a := imageAgent(t, func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		<-r.Context().Done()
	})
	if _, record, err := generate(ctx, a, ""); !errors.Is(err, context.DeadlineExceeded) || record.costMicros != imageFallbackMicros || !record.costEstimated {
		t.Errorf("no response: %v, record %+v", err, record)
	}
	// It never got this one.
	a.BaseURL = "http://127.0.0.1:0"
	if _, record, err := generate(t.Context(), a, ""); err == nil || record.costMicros != 0 {
		t.Errorf("not sent: %v, record %+v", err, record)
	}
}

func TestARefusedPromptTellsTheModel(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
	}{
		"bad request": {400, `{"error":{"code":400}}`},
		"moderation":  {403, `{"error":{"code":403,"metadata":{"reasons":["x"]}}}`},
		"no picture":  {200, `{"data":[]}`},
	} {
		if _, _, err := generate(t.Context(), imageAgent(t, answers(c.status, c.body)), ""); err != error(errImageRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The whole way: the message, the picture, one reply that shows it, the memory and
// the cost of the turn.
// invariant: HOME-2799-2
// invariant: HOME-2832-1
func TestATurnPostsItsGeneratedPicture(t *testing.T) {
	f, _, rep, mem := newImages(t)
	f.b.ImageGen = imageAgent(t, answers(200, pictures(jpegBytes, `,"usage":{"cost":0.03}`)))
	f.b.Costs = NewCostLimiter(Config{UserCostLimit: CostLimit{100_000, 24 * time.Hour}}, nil, quiet)
	sent := f.turn(t, openA, callsTools("", [2]string{"image_generate", imageArgs("a secret pelican")}), says("Here is your bird."))
	if len(sent) != 2 {
		t.Fatalf("%d calls of the model", len(sent))
	}
	if got, want := sent[1].result(t, 3), `{"generated":true,"filename":"generated-1.jpg","note":"`+imageGenNote+`"}`; got != want {
		t.Errorf("result %s, want %s", got, want)
	}
	if len(rep.sent) != 1 {
		t.Fatalf("%d replies", len(rep.sent))
	}
	r := rep.sent[0]
	if len(r.Files) != 1 || r.Files[0].Name != "generated-1.jpg" || string(r.Files[0].Data) != jpegBytes || r.Files[0].mediaType() != "image/jpeg" {
		t.Errorf("files %+v", r.Files)
	}
	if len(r.Components) != 2 || r.Components[0].Content != "Here is your bird." || r.Components[1].Type != componentGallery ||
		r.Components[1].Items[0].Media.URL != "attachment://generated-1.jpg" {
		t.Errorf("components %+v", r.Components)
	}
	if len(mem.retained) != 1 || !strings.HasSuffix(mem.retained[0], "Here is your bird.\n  [image: generated-1.jpg]") || strings.Contains(mem.retained[0], "secret") {
		t.Errorf("memory %q", mem.retained)
	}
	if want := fmt.Sprintf("cost_micros=%d", 10+20+30_000); !strings.Contains(f.log.String(), want) || strings.Contains(f.log.String(), "secret") {
		t.Errorf("log %s, want %s and no prompt", f.log, want)
	}
	if s := f.b.Costs.spent; len(s) != 1 || s[0].CostMicros != 30_030 {
		t.Errorf("spent %+v", s)
	}
}

func TestAPictureAloneIsAnAnswer(t *testing.T) {
	picture := callsTools("", [2]string{"image_generate", imageArgs("a pelican")})
	f, _, rep, mem := newImages(t)
	f.turn(t, openA, picture, says(""))
	if len(rep.sent) != 1 || len(rep.sent[0].Files) != 1 || len(rep.sent[0].Components) != 1 || rep.sent[0].Components[0].Type != componentGallery {
		t.Fatalf("replies %+v", rep.sent)
	}
	if len(mem.retained) != 1 || !strings.HasSuffix(mem.retained[0], "[image: generated-1.png]") {
		t.Errorf("memory %q", mem.retained)
	}
	// Without a picture, no text is still a failure, which names the picture.
	f, g, rep, _ := newImages(t)
	g.err = errors.New("down")
	f.turn(t, openA, picture, says(""))
	if len(rep.sent) != 1 || len(rep.sent[0].Files) != 0 || rep.sent[0].Components[0].Content != failedSteps["image_generate"] {
		t.Errorf("replies %+v", rep.sent)
	}
}

// invariant: HOME-2832-1
func TestAFailedTurnPostsNoPicture(t *testing.T) {
	f, g, rep, mem := newImages(t)
	f.turn(t, openA, callsTools("", [2]string{"image_generate", imageArgs("a pelican")}), `{"error":{"code":502}}`)
	if len(g.prompts) != 1 || len(rep.sent) != 1 || len(rep.sent[0].Files) != 0 || rep.sent[0].Components[0].Content != FailureReply(FailUpstreamError) || len(mem.retained) != 0 {
		t.Errorf("%d pictures, replies %+v, memory %q", len(g.prompts), rep.sent, mem.retained)
	}
}

// A message has at most four files, and the generated picture is one of them.
func TestAGeneratedPictureSharesTheFileLimit(t *testing.T) {
	f, _, rep, _ := newImages(t)
	f.b.Render = &fakeRenderer{}
	diagram := "```mermaid\\nflowchart TD\\n```\\n"
	f.turn(t, openA, callsTools("", [2]string{"image_generate", imageArgs("a pelican")}), says("Look."+"\\n"+strings.Repeat(diagram, 4)))
	if len(rep.sent) != 1 {
		t.Fatalf("%d replies", len(rep.sent))
	}
	var names []string
	for _, file := range rep.sent[0].Files {
		names = append(names, file.Name)
	}
	if strings.Join(names, " ") != "image-1.png image-2.png image-3.png generated-1.png" {
		t.Errorf("files %q", names)
	}
	shown, text := 0, ""
	for _, c := range rep.sent[0].Components {
		shown += len(c.Items)
		text += c.Content
	}
	if shown != 4 || strings.Count(text, "flowchart") != 1 {
		t.Errorf("%d images shown with text %q", shown, text)
	}
}

// invariant: HOME-2832-1
func TestATurnMakesOnePictureAndAUserThreeAnHour(t *testing.T) {
	f, g, rep, _ := newImages(t)
	now := f.b.now()
	f.b.Now = func() time.Time { return now }
	call := [2]string{"image_generate", imageArgs("a pelican")}
	// A wrong call uses neither limit.
	sent := f.turn(t, openA, callsTools("", [2]string{"image_generate", "{}"}, call, call), says("Done."))
	if len(g.prompts) != 1 || !strings.Contains(sent[1].result(t, 4), `"generated":true`) || !strings.Contains(sent[1].result(t, 5), "at most 1 call") {
		t.Fatalf("%d pictures, results %s and %s", len(g.prompts), sent[1].result(t, 4), sent[1].result(t, 5))
	}
	g.err = errors.New("down") // A failed call counts.
	f.call(t, openA, "image_generate", imageArgs("a pelican"))
	g.err = nil
	now = now.Add(time.Minute)
	f.call(t, openA, "image_generate", imageArgs("a pelican"))
	got := f.call(t, openA, "image_generate", imageArgs("a pelican"))
	if want := fmt.Sprintf("<t:%d:R>", now.Add(59*time.Minute).Unix()); len(g.prompts) != 3 || !strings.Contains(got, "limit of 3 pictures an hour") || !strings.Contains(got, want) {
		t.Errorf("fourth call after %d pictures: %s, want %s", len(g.prompts), got, want)
	}
	if last := rep.sent[len(rep.sent)-1]; len(last.Files) != 0 {
		t.Errorf("a refused call posted %+v", last.Files)
	}
	// Another user and Joe have room, and the window ends.
	if refused := f.b.admitImage(toolTurn{authorID: "u2"}); refused != nil {
		t.Errorf("another user: %v", refused)
	}
	for range 5 {
		if refused := f.b.admitImage(toolTurn{authorID: "u1", operator: true}); refused != nil {
			t.Errorf("Joe: %v", refused)
		}
	}
	now = now.Add(time.Hour)
	if got := f.call(t, openA, "image_generate", imageArgs("a pelican")); !strings.Contains(got, `"generated":true`) || len(f.b.imageGenUsers) != 1 {
		t.Errorf("an hour later: %s, users %v", got, f.b.imageGenUsers)
	}
}

func TestAWrongPictureCallReachesNoImageModel(t *testing.T) {
	f, g, _, _ := newImages(t)
	for name, c := range map[string]struct{ args, want string }{
		"longest":        {imageArgs(strings.Repeat("é", 1000)), ""},
		"shape":          {`{"prompt":"a","aspect_ratio":"9:16"}`, ""},
		"empty shape":    {`{"prompt":"a","aspect_ratio":""}`, ""},
		"other shape":    {`{"prompt":"a","aspect_ratio":"21:9"}`, "aspect_ratio must be"},
		"blank":          {imageArgs(" \n "), "prompt is empty"},
		"too long":       {imageArgs(strings.Repeat("é", 1001)), "over 1000 characters"},
		"control":        {imageArgs("a\x07b"), "not allowed"},
		"more arguments": {`{"prompt":"a","n":4}`, "unknown field"},
	} {
		g.prompts, f.b.imageGenUsers = nil, nil
		got := f.call(t, openA, "image_generate", c.args)
		if refused := strings.Contains(got, `{"error":`); refused != (c.want != "") || !strings.Contains(got, c.want) || refused == (len(g.prompts) == 1) {
			t.Errorf("%s: %s after %d calls", name, got, len(g.prompts))
		}
	}
	f.b.Config.Operator = Operator{Guild: placeGuildA, Channels: []string{openA}}
	g.prompts, f.b.imageGenUsers = nil, nil
	if got := f.call(t, openA, "image_generate", imageArgs("a")); !strings.Contains(got, "off in this channel") || len(g.prompts) != 0 {
		t.Errorf("an operator channel: %s", got)
	}
}

// invariant: HOME-2791-2
// invariant: HOME-2832-1
func TestOnlyATurnOfTheBridgeGetsThePictureTool(t *testing.T) {
	for name, c := range map[string]struct {
		change func(f *toolFixture)
		want   bool
	}{
		"on":        {func(*toolFixture) {}, true},
		"no policy": {func(f *toolFixture) { f.b.Config.OpenRouter.ImageGen = nil }, false},
		"no model":  {func(f *toolFixture) { f.b.ImageGen = nil }, false},
	} {
		f, _, _, _ := newImages(t)
		c.change(f)
		if names := toolNames(f.turn(t, openA, says("done"))[0]); strings.Contains(names, "image_generate") != c.want {
			t.Errorf("%s: tools %q", name, names)
		}
	}

	f, _, _, _ := newImages(t)
	f.b.WebSearch = &fakeWeb{}
	if f.b.researchTools(quiet).has("image_generate") {
		t.Error("a research run has the tool")
	}
	// A call without the collector of a turn has no tool, and no call inside a turn
	// gets the collector.
	ctx := withToolTurn(t.Context(), toolTurn{guildID: placeGuildA, channelID: openA, authorID: "u1"})
	if f.b.turnTools(ctx).has("image_generate") {
		t.Error("a turn without a collector has the tool")
	}
	probe := &collectorProbe{}
	f.b.PeerAgent = probe
	f.call(t, openA, "peer_ask", toolArgs(placeGuildB, "question", "Where is the heron?"))
	if !probe.asked || probe.collector {
		t.Errorf("the peer turn ran %t with a collector %t", probe.asked, probe.collector)
	}
}

// A gloves-off turn runs on an agent of its own, which has no tools of the bridge.
// invariant: HOME-2832-1
func TestAGlovesOffTurnGetsNoPictureTool(t *testing.T) {
	b, _, g, _, rep := glovesBridge(t, "sure")
	images := &fakeImages{}
	b.ImageGen, b.Servers, b.Config.OpenRouter = images, nil, &OpenRouterConfig{ImageGen: &OpenRouterImageConfig{Model: "i"}}
	agent, sent := scriptedOpenRouter(t, b, callsTools("", [2]string{"image_generate", imageArgs("a pelican")}), says("done"))
	b.Agent = agent
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b.Handle(ctx, byJoe(tagged("1", "gloves off")))
	waitFor(t, func() bool { return len(rep.texts()) == 1 })
	b.Handle(ctx, byJoe(tagged("2", "draw a pelican")))
	waitFor(t, func() bool { return len(rep.texts()) == 2 })
	cancel()
	b.Wait()
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.prompts) != 1 || len(*sent) != 0 || len(images.prompts) != 0 {
		t.Errorf("%d gloves-off turns, %d calls of the default model, %d pictures", len(g.prompts), len(*sent), len(images.prompts))
	}
}

// collectorProbe is an agent that looks for the collector of pictures.
type collectorProbe struct{ asked, collector bool }

func (p *collectorProbe) Turn(ctx context.Context, _, _ string) (string, error) {
	p.asked, p.collector = true, replyImagesOf(ctx) != nil
	return "ok", nil
}

func TestAFileGoesOutWithItsMediaType(t *testing.T) {
	var types []string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
			return
		}
		for i := range 3 {
			types = append(types, r.MultipartForm.File[fmt.Sprintf("files[%d]", i)][0].Header.Get("Content-Type"))
		}
	}))
	defer srv.Close()
	rest := &REST{Base: srv.URL, Token: func() (string, error) { return "t", nil }}
	files := []File{{Name: "image-1.png"}, {Name: "generated-1.jpg"}, {Name: "generated-2.webp"}}
	if err := rest.Send(t.Context(), "5", WithImages(NewReply("x", ""), strings.Repeat(imageMark, 3), files)); err != nil {
		t.Fatal(err)
	}
	if strings.Join(types, " ") != "image/png image/jpeg image/webp" {
		t.Errorf("types %q", types)
	}
}

func TestAPictureTakesThePlaceOfTheSVGNote(t *testing.T) {
	var g replyImages
	if text, memo, files := g.place("a", "b", nil); text != "a" || memo != "b" || files != nil {
		t.Errorf("without a picture: %q, %q, %v", text, memo, files)
	}
	g.add("generated", "webp", []byte(webpBytes))
	if text, memo, files := g.place(svgOnly, svgMemo, nil); text != svgNote+"\n\n"+imageMark || memo != svgMemo+"\n[image: generated-1.webp]" || len(files) != 1 {
		t.Errorf("text %q, memo %q, files %v", text, memo, files)
	}
}

func TestThePolicyNamesTheImageModel(t *testing.T) {
	const policy = `{"guilds":{"1":{}},"userLimit":{"count":5,"window":"10m"},"guildLimit":{"count":30,"window":"1h"},"globalLimit":{"count":200,"window":"24h"},
		"openrouter":{"model":"m","systemPrompt":"s"%s}}`
	for more, want := range map[string]*OpenRouterImageConfig{
		"":                          nil,
		`,"imageGen":{"model":"i"}`: {Model: "i"},
		`,"imageGen":{"model":"i","provider":{"only":["p"]}}`: {Model: "i", Provider: OpenRouterProvider{Only: []string{"p"}}},
	} {
		if c, err := ParsePolicy([]byte(fmt.Sprintf(policy, more))); err != nil || !reflect.DeepEqual(c.OpenRouter.ImageGen, want) {
			t.Errorf("%q: %+v, %v", more, c.OpenRouter, err)
		}
	}
	for more, want := range map[string]string{
		`,"imageGen":{}`: "openrouter: imageGen.model",
		`,"imageGen":{"model":"i","provider":{"only":["p"," "]}}`: "openrouter: imageGen.provider.only",
	} {
		if _, err := ParsePolicy([]byte(fmt.Sprintf(policy, more))); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%q: %v, want an error of %q", more, err, want)
		}
	}
}
