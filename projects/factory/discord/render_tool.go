package discord

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image/png"
	"log/slog"
	"strings"
	"sync/atomic"
)

// Two tools draw a source with factory-discord-render, which has no egress:
//
//	turn         -> render_image(kind, source, replace) -> PNG or GIF -> replyImages -> the answer
//	research run -> render_check(kind, source) -> PNG, which nobody keeps
//	  model <- its size, or a fixed reason and what to repair
//
// A report comes in posts of its own, so Visuals draws the blocks of its text, and a
// run only checks them. The model gets no text of the renderer, and only a turn gets a
// preview of its pictures (picture_preview.go).

const (
	// maxRenderChecks bounds the checks of one research run.
	maxRenderChecks = 4
	// maxRenderCalls bounds the calls of render_image in one turn, those with replace
	// included. It leaves room to repair a source beside maxImages pictures.
	maxRenderCalls = 6
	// maxRenderSource is LIMIT of factory-discord-render (render/src/main.rs), in bytes.
	maxRenderSource = 65536
	// A PNG over one of these sides is hard to read on a phone. The renderer makes a
	// usual drawing about 2048 pixels wide.
	tallRender = 2600
	wideRender = 2400
)

// renderAdvice says for each kind what to repair after a refusal, as the renderer
// checks it (render/src/main.rs and render/src/html.rs).
var renderAdvice = map[string]string{
	"vega-lite": "The renderer refused the chart. Check that it is valid JSON and a valid Vega-Lite spec, with inline data only: " +
		"no url or href key and no image mark, and width and height at most 4096.",
	"mermaid": "The renderer refused the diagram. Check the Mermaid syntax. Use no %%{ init, no YAML frontmatter (---), " +
		"no link, URL, href or click, and no HTML tag, and keep the picture under 4096 pixels on each side.",
	"svg": "The renderer refused the SVG. Check that it is one complete and well-formed <svg> with the xmlns http://www.w3.org/2000/svg " +
		"and a viewBox, or a width and height, of at most 4096 on each side. Escape & and < in text. " +
		"Use no <script>, <image>, <foreignObject>, <!DOCTYPE>, entity or @import, and let each href and url() name only a #id of the same SVG. " +
		"For a picture with more than a few words, use html with an inline <svg> instead.",
	"table": "The renderer refused the table. Check that it is a JSON object with only columns (1 to 12 texts), rows (at most 100 lists, each with one text for each column) " +
		"and, when needed, align (left, center or right for each column). Write each number as a text, and keep a cell under 1000 characters.",
	"html": "The renderer refused the HTML. Use no <script>, <img>, <link>, <meta>, <form> or frame, no @import but \"tailwindcss\", no src, " +
		"and let each href and url() name only a #id of the same page: no outside URL, image or font. " +
		"Name only the fonts 'Source Sans 3', 'Source Serif 4' and 'DejaVu Sans Mono', in quotes, and no generic monospace. Check each CSS property and value. " +
		"Keep the source under 64 KiB and the page under 1365 px high (4096 px in the picture), with few nested layers, blurs and shadows.",
	"gif": "The renderer refused the GIF. Its source is a page of the kind html with the same rules, and something in it must move: " +
		"put @keyframes in a <style>, and animation with a duration and infinite on the part that moves. " +
		"Use no transform-box, no will-change, no <animate> and no <script>. Check each CSS property and value. " +
		"Keep the page under 1024 px high, with few moving parts, blurs and shadows. For a picture that does not move, use html.",
}

// pictureExtension is the file extension of a drawn kind, and the end of its media type.
func pictureExtension(kind string) string {
	if kind == "gif" {
		return "gif"
	}
	return "png"
}

// renderImageNote goes with each picture that render attached.
const renderImageNote = "Attached to your reply automatically; do not repeat the source block in your reply."

// renderReplaceNote goes before it when the picture replaced another.
const renderReplaceNote = "This picture replaced the earlier one with this filename."

var (
	errRenderArguments = &toolError{"bad_arguments", fmt.Sprintf(
		"Invalid arguments: pass a JSON object with kind (vega-lite or mermaid) and source (1 to %d bytes, without a NUL byte).", maxRenderSource)}
	errRenderImageArguments = &toolError{"bad_arguments", fmt.Sprintf(
		"Invalid arguments: pass a JSON object with kind (svg, mermaid, vega-lite, table, html or gif), source (a string of 1 to %d bytes, without a NUL byte) and, only to change a picture of this answer, replace (its filename).", maxRenderSource)}
)

// renderSource reports whether the renderer can take source.
func renderSource(source string) bool {
	return source != "" && len(source) <= maxRenderSource && !strings.Contains(source, "\x00")
}

// renderChecked is the result of a render that gave a picture. Filename is set when
// the picture goes out with the answer.
type renderChecked struct {
	OK       bool   `json:"ok"`
	Kind     string `json:"kind"`
	Filename string `json:"filename,omitempty"`
	WidthPX  int    `json:"width_px"`
	HeightPX int    `json:"height_px"`
	Bytes    int    `json:"bytes"`
	Note     string `json:"note,omitempty"`
}

// renderRefusal is the result of a render that gave none. Kind is set for a picture
// of code_run.
type renderRefusal struct {
	OK      bool   `json:"ok"`
	Kind    string `json:"kind,omitempty"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

// refusedRender is the result for err, a fixed text that holds nothing of err.
func refusedRender(ctx context.Context, kind string, err error) renderRefusal {
	switch {
	case errors.Is(err, errReplyFull):
		return renderRefusal{Reason: "limit", Message: fmt.Sprintf("Not attached: the reply has %d pictures already, which is the limit. To change one, call render_image with replace set to its filename.", maxImages)}
	case errors.Is(err, errRenderSource):
		return renderRefusal{Reason: "bad_source", Message: "The picture has an unknown kind or no usable source."}
	case errors.Is(err, ErrRenderTooLarge):
		return renderRefusal{Reason: "too_large", Message: "The spec or rendered image exceeds the size limit; simplify it."}
	case ctx.Err() != nil || errors.Is(err, ErrRenderTimeout):
		message := "The renderer timed out; simplify the diagram or chart."
		if kind == "svg" || kind == "html" {
			message = "The renderer timed out; simplify the picture. Use no feTurbulence, no displacement filter and no large blur."
		}
		if kind == "gif" {
			message = "The renderer timed out; simplify the animation. Use fewer elements, a loop under 3 seconds, no blur and no large moving background."
		}
		return renderRefusal{Reason: "timeout", Message: message}
	case errors.Is(err, ErrRenderRefused) && !errors.Is(err, ErrRenderFailed):
		return renderRefusal{Reason: "refused", Message: renderAdvice[kind]}
	}
	return renderRefusal{Reason: "unavailable", Message: "The renderer is unavailable right now."}
}

// completePNG verifies that data is a complete PNG stream from its signature
// through IHDR, at least one IDAT chunk, and a zero-length IEND chunk with valid
// CRCs and no trailing bytes, using O(1) memory (no pixel buffer allocation).
func completePNG(data []byte) bool {
	const sig = "\x89PNG\r\n\x1a\n"
	if len(data) < len(sig)+12 || string(data[:len(sig)]) != sig {
		return false
	}
	var seenIHDR, seenIDAT bool
	for off := len(sig); off < len(data); {
		if len(data)-off < 12 {
			return false
		}
		n := binary.BigEndian.Uint32(data[off : off+4])
		if uint64(n) > uint64(len(data)-off-12) {
			return false
		}
		body := data[off+4 : off+8+int(n)]
		wantCRC := binary.BigEndian.Uint32(data[off+8+int(n) : off+12+int(n)])
		if crc32.ChecksumIEEE(body) != wantCRC {
			return false
		}
		off += 12 + int(n)
		switch string(body[:4]) {
		case "IHDR":
			if seenIHDR || n != 13 {
				return false
			}
			seenIHDR = true
		case "IDAT":
			if !seenIHDR {
				return false
			}
			seenIDAT = true
		case "IEND":
			return seenIHDR && seenIDAT && n == 0 && off == len(data)
		default:
			if !seenIHDR {
				return false
			}
		}
	}
	return false
}

// gifShape is what the blocks of a GIF say about it. Pixels adds up the areas of its
// frames, so it bounds the memory that a decoder needs.
type gifShape struct {
	width, height, frames, pixels int
}

// completeGIF verifies that data is a complete GIF89a stream: its header, each block
// up to the trailer, at least one frame, all frames inside the canvas, and no trailing
// bytes. As completePNG, it allocates no pixel buffer.
func completeGIF(data []byte) (shape gifShape, ok bool) {
	const header = 13
	if len(data) < header || string(data[:6]) != "GIF89a" {
		return gifShape{}, false
	}
	le := binary.LittleEndian
	shape.width, shape.height = int(le.Uint16(data[6:])), int(le.Uint16(data[8:]))
	if shape.width == 0 || shape.height == 0 {
		return gifShape{}, false
	}
	// colours is the size of the colour table that flags announce.
	colours := func(flags byte) int {
		if flags&0x80 == 0 {
			return 0
		}
		return 3 << (flags&7 + 1)
	}
	// blocks is the place after the data blocks that start at off, or -1.
	blocks := func(off int) int {
		for off < len(data) {
			n := int(data[off])
			if off++; n == 0 {
				return off
			}
			off += n
		}
		return -1
	}
	for off := header + colours(data[10]); off >= 0 && off < len(data); {
		switch data[off] {
		case 0x21: // An extension: a label, then data blocks.
			off = blocks(off + 2)
		case 0x2c: // A frame: its place, a colour table, a code size, then data blocks.
			if len(data)-off < 10 {
				return gifShape{}, false
			}
			left, top := int(le.Uint16(data[off+1:])), int(le.Uint16(data[off+3:]))
			width, height := int(le.Uint16(data[off+5:])), int(le.Uint16(data[off+7:]))
			if width == 0 || height == 0 || left+width > shape.width || top+height > shape.height {
				return gifShape{}, false
			}
			shape.frames++
			shape.pixels += width * height
			off = blocks(off + 11 + colours(data[off+9]))
		case 0x3b: // The trailer.
			return shape, shape.frames > 0 && off == len(data)-1
		default:
			return gifShape{}, false
		}
	}
	return gifShape{}, false
}

// pictureSize is the size of a complete picture of kind.
func pictureSize(kind string, data []byte) (width, height int, ok bool) {
	if pictureExtension(kind) == "gif" {
		shape, ok := completeGIF(data)
		return shape.width, shape.height, ok
	}
	size, err := png.DecodeConfig(bytes.NewReader(data)) // An empty picture is an error too.
	return size.Width, size.Height, err == nil && size.Width > 0 && size.Height > 0 && completePNG(data)
}

// drawPicture draws source once and returns a complete PNG or GIF and its size.
func drawPicture(ctx context.Context, r Renderer, kind, source string) ([]byte, renderChecked, error) {
	data, err := r.Render(ctx, kind, []byte(source))
	if err != nil {
		return nil, renderChecked{}, err
	}
	if len(data) > maxImageBytes {
		return nil, renderChecked{}, ErrRenderTooLarge
	}
	width, height, ok := pictureSize(kind, data)
	if !ok {
		return nil, renderChecked{}, ErrRenderFailed
	}
	out := renderChecked{OK: true, Kind: kind, WidthPX: width, HeightPX: height, Bytes: len(data)}
	switch {
	case height > tallRender:
		out.Note = "This picture is very tall. Most people read it on a phone, so keep it compact."
	case width > wideRender:
		out.Note = "This picture is very wide. Most people read it on a phone, so keep it compact."
	}
	return data, out, nil
}

// decodeRenderArgs decodes the arguments of both tools with exact case-sensitive keys,
// matching the JSON schema: "kind", "source" and, when replace is not nil, an optional
// "replace".
func decodeRenderArgs(args string, replace *string) (kind, source string, ok bool) {
	var raw map[string]json.RawMessage
	if decodeArgs(args, &raw) != nil {
		return "", "", false
	}
	if value, has := raw["replace"]; has && replace != nil {
		if json.Unmarshal(value, replace) != nil {
			return "", "", false
		}
		delete(raw, "replace")
	}
	if len(raw) != 2 {
		return "", "", false
	}
	kRaw, hasK := raw["kind"]
	sRaw, hasS := raw["source"]
	if !hasK || !hasS {
		return "", "", false
	}
	if json.Unmarshal(kRaw, &kind) != nil || json.Unmarshal(sRaw, &source) != nil {
		return "", "", false
	}
	return kind, source, true
}

// logRender logs what a tool drew: the kind, the reason and the size, and no text of
// the source.
func logRender(ctx context.Context, log *slog.Logger, kind string, out renderChecked, refused *renderRefusal) {
	if refused != nil {
		log.InfoContext(ctx, "render checked", "kind", kind, "ok", false, "reason", refused.Reason)
		return
	}
	log.InfoContext(ctx, "render checked", "kind", kind, "ok", true, "width_px", out.WidthPX, "height_px", out.HeightPX, "bytes", out.Bytes)
}

// addRenderImageTool lets a turn draw pictures for its answer. Only Bridge.Turn gives
// an OpenRouter turn a collector, so no other turn gets the tool.
// invariant: HOME-2791-2
func addRenderImageTool(t *turnTools, r Renderer, pictures *replyImages) {
	if r == nil || pictures == nil {
		return
	}
	var used atomic.Int64
	log := t.log.With("tool", "render_image")
	t.addWithin(renderTimeout, "render_image",
		fmt.Sprintf("Draw a picture and attach it to your answer. On a refusal, it says what to repair. "+
			"Kinds: html (the default for any picture with text: a meme, a caption, a card, a calendar or a layout. "+
			"The page is 380 px wide and CSS wraps its text. Draw an illustration as an inline <svg> in the page, and put the words in HTML elements. CSS with flexbox, grid, gradients and shadows, Tailwind utilities in tw=\"...\" and not in class, inline SVG; no script, image, font file or outside URL. "+
			"Fonts: var(--font-sans) is the default, var(--font-serif) for titles, var(--font-mono). House colours: var(--color-ink), ink2, surface, band, hairline, focal, comparison, tint-focal, tint-comparison, also as tw=\"text-ink2\"); "+
			"mermaid (a diagram); vega-lite (a chart, a JSON spec with inline data only); "+
			"table (JSON {\"columns\":[...],\"rows\":[[...]]}, each cell a string); "+
			"svg (only a drawing with little or no text: one <svg> with xmlns and viewBox, a background rect first, no script, image or outside link. "+
			"SVG <text> never wraps and is cut off at the edge of the viewBox, so keep it short with wide margins. feTurbulence and displacement filters are slow and time out); "+
			"gif (a short animation that loops, when someone asks for a GIF or for motion; for anything still, use html. The source is a page as for html, with CSS @keyframes, such as "+
			"<style>@keyframes hop{50%%{transform:translateY(-40px)}}</style><svg viewBox=\"0 0 300 200\"><g style=\"animation:hop 1s ease-in-out infinite\">...</g></svg>. "+
			"Let each duration fit into one loop of 1 to 3 seconds, and end each motion where it starts. To turn a part, set transform-origin to its joint in viewBox px, such as 150px 90px. "+
			"No transform-box, will-change, <animate> or script, and at most 1024 px high). "+
			"You then get a preview of the picture. To repair a flaw in it, call again with the whole new source and replace set to its filename. "+
			"At most %d pictures and %d calls for each answer.", maxImages, maxRenderCalls),
		json.RawMessage(fmt.Sprintf(`{"type":"object","properties":{`+
			`"kind":{"type":"string","enum":["html","mermaid","vega-lite","table","svg","gif"]},`+
			`"source":{"type":"string","minLength":1,"maxLength":%d,"description":"The source as text, without a code fence."},`+
			`"replace":{"type":"string","description":"Only to change a picture that you drew for this answer: its filename, such as html-1.png. The new picture takes its place."}},`+
			`"required":["kind","source"],"additionalProperties":false}`, maxRenderSource)),
		func(ctx context.Context, args string) (any, error) {
			var replace string
			kind, source, ok := decodeRenderArgs(args, &replace)
			if !ok || renderAdvice[kind] == "" || !renderSource(source) {
				return nil, errRenderImageArguments
			}
			slot := newPicture
			if replace != "" {
				if slot = pictures.slot(replace); slot == newPicture {
					return nil, errNoPicture(pictures.drawnNames())
				}
			}
			if used.Add(1) > maxRenderCalls {
				return nil, &toolError{"limit", fmt.Sprintf("Not run: at most %d calls of render_image here. Answer with what you have.", maxRenderCalls)}
			}
			out, err := pictures.render(ctx, r, kind, source, slot)
			if err != nil {
				refused := refusedRender(ctx, kind, err)
				logRender(ctx, log, kind, out, &refused)
				if slot != newPicture {
					refused.Message += " Your answer still has the earlier " + replace + "."
				}
				return refused, nil
			}
			logRender(ctx, log, kind, out, nil)
			return out, nil
		})
}

// errNoPicture refuses a replace that names none of the pictures in names.
func errNoPicture(names []string) *toolError {
	have := "Nothing is drawn for this answer yet."
	if len(names) > 0 {
		have = "The drawn pictures of this answer are: " + strings.Join(names, ", ") + "."
	}
	return &toolError{"bad_arguments", "Invalid arguments: replace names no drawn picture. " + have + " Leave replace out to draw a new picture."}
}

// addRenderCheckTool lets a research run try a picture, at most limit times.
// invariant: HOME-2791-2
// invariant: HOME-2799-4
func addRenderCheckTool(t *turnTools, r Renderer, limit int64) {
	var used atomic.Int64
	log := t.log.With("tool", "render_check")
	t.addWithin(renderTimeout, "render_check",
		fmt.Sprintf("Check that a vega-lite chart or a mermaid diagram draws, before you put it in your answer. It returns the size of the picture, or why there is none and what to repair. "+
			"It posts nothing: put the source that passed in your answer, unchanged, in a code block tagged with its kind. At most %d calls.", limit),
		json.RawMessage(fmt.Sprintf(`{"type":"object","properties":{`+
			`"kind":{"type":"string","enum":["vega-lite","mermaid"]},`+
			`"source":{"type":"string","minLength":1,"maxLength":%d,"description":"The Vega-Lite spec as JSON text, or the Mermaid diagram, without the code fence."}},`+
			`"required":["kind","source"],"additionalProperties":false}`, maxRenderSource)),
		func(ctx context.Context, args string) (any, error) {
			kind, source, ok := decodeRenderArgs(args, nil)
			if !ok || kind != "vega-lite" && kind != "mermaid" || !renderSource(source) {
				return nil, errRenderArguments
			}
			if used.Add(1) > limit {
				return nil, &toolError{"limit", fmt.Sprintf("Not run: at most %d calls of render_check here. Answer with what you have.", limit)}
			}
			_, out, err := drawPicture(ctx, r, kind, source)
			if err != nil {
				refused := refusedRender(ctx, kind, err)
				logRender(ctx, log, kind, out, &refused)
				return refused, nil
			}
			logRender(ctx, log, kind, out, nil)
			return out, nil
		})
}
