package discord

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
)

// image_generate lets a turn make one picture with an image model:
//
//	model -> image_generate(prompt) -> GenerateImage -> OpenRouter /images -> bytes
//	  model <- file name                 bytes -> generatedImages of the turn
//	Bridge.Turn: answer + generatedImages -> one Discord message
//
// The request holds the prompt that the model wrote, and nothing that the bridge
// adds. The model gets no bytes, and a turn that fails posts no picture. No log
// line, error or memory holds the prompt or the response.

const (
	// imageGenTimeout bounds one picture.
	imageGenTimeout = 60 * time.Second
	// maxTurnImageGens bounds the pictures of one turn. A failed call counts too,
	// because it can cost money.
	maxTurnImageGens = 1
	// maxImagePrompt bounds the prompt, in characters.
	maxImagePrompt = 1000
	// imageFallbackMicros is what a call without a cost counts. It is over the price
	// of a picture of the deployed model (2026-12-30): about 34,000 micro-dollars.
	imageFallbackMicros = 50_000
)

// maxImageGenBody has room for a picture of maxImageBytes in base64 and the other
// fields of the response.
var maxImageGenBody = base64.StdEncoding.EncodedLen(maxImageBytes) + 64<<10

// imageGenUserLimit bounds the pictures of one user, except Joe.
var imageGenUserLimit = Limit{Count: 3, Window: time.Hour}

// imageAspectRatios are the shapes that a turn can ask for.
var imageAspectRatios = []string{"1:1", "16:9", "9:16", "4:3", "3:4"}

// imageExtensions maps the type that the bytes of a picture show to its file
// extension. Any other type is refused.
var imageExtensions = map[string]string{"image/png": "png", "image/jpeg": "jpg", "image/webp": "webp"}

// imageGenNote goes with each picture.
const imageGenNote = "This image will be attached to your reply automatically; do not write ASCII art or SVG."

// OpenRouterImageConfig selects the model of image_generate and its providers.
type OpenRouterImageConfig struct {
	Model    string             `json:"model"`
	Provider OpenRouterProvider `json:"provider,omitzero"`
}

func (c *OpenRouterImageConfig) validate() error {
	if c == nil {
		return nil
	}
	if strings.TrimSpace(c.Model) == "" {
		return errors.New("openrouter: imageGen.model is required")
	}
	return c.Provider.validate("imageGen.provider")
}

// ImageGenerator makes a picture (OpenRouterAgent).
type ImageGenerator interface {
	GenerateImage(ctx context.Context, prompt, aspectRatio string) (GeneratedImage, error)
}

// GeneratedImage is a checked picture. Extension comes from its bytes.
type GeneratedImage struct {
	Extension string
	Data      []byte
}

type imageGenRequest struct {
	Model          string            `json:"model"`
	Prompt         string            `json:"prompt"`
	ResponseFormat string            `json:"response_format"`
	AspectRatio    string            `json:"aspect_ratio,omitempty"`
	Provider       openRouterRouting `json:"provider"`
}

type imageGenResponse struct {
	Data []struct {
		B64JSON string `json:"b64_json"`
	} `json:"data"`
	Usage struct {
		Cost float64 `json:"cost"`
	} `json:"usage"`
	Error *openRouterError `json:"error"`
}

var (
	errImageRefused = &toolError{"refused", "The image model gave no picture for this prompt. Tell the author, and that another description can work."}
	errImageTooBig  = errors.New("image_generate: the picture is too large")
	errImageType    = errors.New("image_generate: the response holds no PNG, JPEG or WebP picture")
)

// GenerateImage asks the image model for one picture. The cost goes to the
// turnRecord of ctx. Its errors hold no text of the prompt or the response.
// invariant: HOME-2799-1
// invariant: HOME-2799-2
// invariant: HOME-2832-1
func (a *OpenRouterAgent) GenerateImage(ctx context.Context, prompt, aspectRatio string) (GeneratedImage, error) {
	c := a.Config.ImageGen
	if c == nil {
		return GeneratedImage{}, errors.New("image_generate: no image model")
	}
	record, key, err := a.start(ctx)
	if err != nil {
		return GeneratedImage{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, imageGenTimeout)
	defer cancel()
	body, err := json.Marshal(imageGenRequest{
		Model: c.Model, Prompt: prompt, ResponseFormat: "b64_json", AspectRatio: aspectRatio, Provider: c.Provider.routing(),
	})
	if err != nil {
		return GeneratedImage{}, err
	}
	resp, sent, err := a.post(ctx, key, "/images", body)
	if err != nil {
		if sent {
			record.imageCost(0)
		}
		return GeneratedImage{}, err
	}
	defer resp.Body.Close()
	var out imageGenResponse
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxImageGenBody)+1))
	switch {
	case err != nil:
		err = openRouterCallError(ctx, err)
	case len(data) > maxImageGenBody:
		err = errImageTooBig
	case json.Unmarshal(data, &out) != nil:
		// The error of Unmarshal can quote the response.
		err = &TurnFailure{State: kagent.StateFailed, Message: FailUpstreamError}
	}
	// OpenRouter bills no request that it refuses with a 4xx status. After any other
	// answer without a cost, the provider can have made the picture.
	refused := resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout
	if out.Usage.Cost > 0 || !refused {
		record.imageCost(out.Usage.Cost)
	}
	switch {
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity:
		return GeneratedImage{}, errImageRefused
	case resp.StatusCode != http.StatusOK:
		err = out.Error.failure(resp.StatusCode)
	case err == nil && out.Error != nil:
		err = out.Error.failure(http.StatusBadGateway)
	}
	if err != nil {
		if reason, _ := ClassifyFailure(err); reason == FailPolicyBlock {
			return GeneratedImage{}, errImageRefused
		}
		return GeneratedImage{}, err
	}
	if len(out.Data) == 0 || out.Data[0].B64JSON == "" {
		return GeneratedImage{}, errImageRefused
	}
	return decodeImage(out.Data[0].B64JSON)
}

// decodeImage checks the size and the first bytes of a picture. The media type of
// the response does not count.
// invariant: HOME-2832-1
func decodeImage(encoded string) (GeneratedImage, error) {
	if len(encoded) > base64.StdEncoding.EncodedLen(maxImageBytes) {
		return GeneratedImage{}, errImageTooBig
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return GeneratedImage{}, errImageType // The error of the decoder names a byte of the response.
	}
	if len(data) > maxImageBytes {
		return GeneratedImage{}, errImageTooBig
	}
	extension, ok := imageExtensions[http.DetectContentType(data)]
	if !ok {
		return GeneratedImage{}, errImageType
	}
	return GeneratedImage{Extension: extension, Data: data}, nil
}

// imageCost adds the cost of a picture in US dollars, or without one the
// estimate, so no picture stays outside the cost limits.
// invariant: HOME-2799-2
func (r *turnRecord) imageCost(dollars float64) {
	if dollars > 0 {
		r.costMicros += wholeMicros(dollars * 1e6)
	} else {
		r.costMicros += imageFallbackMicros
		r.costEstimated = true
	}
	r.sumUsage()
}

// generatedImages collects the pictures of one turn until Bridge.Turn posts them.
// The tools of a turn run one after the other, so it has no lock.
type generatedImages struct{ files []File }

type generatedImagesKey struct{}

// withGeneratedImages lets the OpenRouter turn of ctx make pictures. A nil g takes
// that away from a call inside an outer turn.
func withGeneratedImages(ctx context.Context, g *generatedImages) context.Context {
	return context.WithValue(ctx, generatedImagesKey{}, g)
}

func generatedImagesOf(ctx context.Context) *generatedImages {
	g, _ := ctx.Value(generatedImagesKey{}).(*generatedImages)
	return g
}

func (g *generatedImages) any() bool { return g != nil && len(g.files) > 0 }

func (g *generatedImages) add(img GeneratedImage) (name string) {
	name = fmt.Sprintf("generated-%d.%s", len(g.files)+1, img.Extension)
	g.files = append(g.files, File{Name: name, Data: img.Data})
	return name
}

// place puts the pictures after the text, the memo and the files of Visuals. The
// memo names each picture and holds no prompt.
func (g *generatedImages) place(text, memo string, files []File) (string, string, []File) {
	if !g.any() {
		return text, memo, files
	}
	if text == svgOnly {
		text = svgNote // There is a picture after all.
	}
	text += "\n\n"
	for _, f := range g.files {
		text += imageMark
		memo += "\n[image: " + f.Name + "]"
	}
	return strings.TrimSpace(text), strings.TrimSpace(memo), append(files, g.files...)
}

// addImageTool lets a turn make a picture for its answer. Only Bridge.Turn gives an
// OpenRouter turn a collector, so a research run, a gloves-off turn and the turn that
// answers a peer ask never get the tool.
// invariant: HOME-2791-2
// invariant: HOME-2832-1
func (b *Bridge) addImageTool(ctx context.Context, t *turnTools, turn toolTurn) {
	images := generatedImagesOf(ctx)
	if c := b.Config.OpenRouter; c == nil || c.ImageGen == nil || b.ImageGen == nil || images == nil ||
		turn.guildID == "" || turn.channelID == "" || turn.authorID == "" {
		return
	}
	var used atomic.Int64
	log := t.log.With("tool", "image_generate")
	ratios, _ := json.Marshal(imageAspectRatios)
	t.addWithin(imageGenTimeout, "image_generate",
		fmt.Sprintf("Make a picture with an image model, such as a drawing, a cartoon or a meme. It is attached to your answer. "+
			"Use it only when the author asks for a picture; for a chart or a diagram, use a vega-lite or mermaid block. "+
			"The prompt goes to an outside image model: describe the scene in general words. Never put text of a private channel, a memory or a note, "+
			"the real name or ID of a member, or other personal data in it. At most %d picture for each answer.", maxTurnImageGens),
		json.RawMessage(fmt.Sprintf(`{"type":"object","properties":{`+
			`"prompt":{"type":"string","minLength":1,"maxLength":%d,"description":"What the picture shows, and its style, complete in itself."},`+
			`"aspect_ratio":{"type":"string","enum":%s,"description":"The shape of the picture. Leave it out for the default."}},`+
			`"required":["prompt"],"additionalProperties":false}`, maxImagePrompt, ratios)),
		func(ctx context.Context, args string) (any, error) {
			var a struct {
				Prompt      string `json:"prompt"`
				AspectRatio string `json:"aspect_ratio"`
			}
			if err := decodeArgs(args, &a); err != nil {
				return nil, err
			}
			prompt, err := cleanText("prompt", a.Prompt, maxImagePrompt)
			if err != nil {
				return nil, err
			}
			if a.AspectRatio != "" && !slices.Contains(imageAspectRatios, a.AspectRatio) {
				return nil, &toolError{"bad_arguments", "aspect_ratio must be one of " + strings.Join(imageAspectRatios, ", ") + "."}
			}
			if b.operatorChannel(ctx, turn.guildID, turn.channelID) {
				return nil, &toolError{"operator_channel", "Pictures are off in this channel."}
			}
			if used.Add(1) > maxTurnImageGens {
				return nil, &toolError{"limit", fmt.Sprintf("Not run: at most %d call of image_generate for each answer. Answer with what you have.", maxTurnImageGens)}
			}
			if refused := b.admitImage(turn); refused != nil {
				return nil, refused
			}
			img, err := b.ImageGen.GenerateImage(ctx, prompt, a.AspectRatio)
			if err != nil {
				return nil, err
			}
			name := images.add(img)
			log.InfoContext(ctx, "image generated", "type", img.Extension, "bytes", len(img.Data))
			return struct {
				Generated bool   `json:"generated"`
				Filename  string `json:"filename"`
				Note      string `json:"note"`
			}{true, name, imageGenNote}, nil
		})
}

// admitImage counts a picture against the hourly limit of its author, or says when
// the next one is allowed. Joe has no such limit. A call that fails later counts too.
// invariant: HOME-2832-1
func (b *Bridge) admitImage(turn toolTurn) *toolError {
	if turn.operator {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	for user, starts := range b.imageGenUsers {
		if starts = within(starts, now, imageGenUserLimit.Window); len(starts) == 0 {
			delete(b.imageGenUsers, user)
		} else {
			b.imageGenUsers[user] = starts
		}
	}
	recent := b.imageGenUsers[turn.authorID]
	if len(recent) >= imageGenUserLimit.Count {
		return &toolError{"user_limit", fmt.Sprintf("Not run: the author reached the limit of %d pictures an hour. Tell the author to try again <t:%d:R> (keep this time tag as it is).",
			imageGenUserLimit.Count, recent[0].Add(imageGenUserLimit.Window).Unix())}
	}
	if b.imageGenUsers == nil {
		b.imageGenUsers = map[string][]time.Time{}
	}
	b.imageGenUsers[turn.authorID] = append(recent, now)
	return nil
}
