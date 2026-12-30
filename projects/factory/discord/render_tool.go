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
	"strings"
	"sync/atomic"
)

// render_check lets a turn or a research run try a chart or a diagram before it puts
// it in its answer:
//
//	model -> render_check(kind, source) -> factory-discord-render (no egress) -> PNG
//	  model <- its size, or a fixed reason and what to repair
//
// Visuals draws the block of the answer again. The model gets no picture and no text
// of the renderer.

const (
	// maxRenderChecks bounds the checks of one turn or one research run.
	maxRenderChecks = 4
	// maxRenderSource is LIMIT of factory-discord-render (render/src/main.rs), in bytes.
	maxRenderSource = 65536
	// A PNG over one of these sides is hard to read on a phone. The renderer makes a
	// usual drawing about 2048 pixels wide.
	tallRender = 2600
	wideRender = 2400
)

// renderAdvice says for each kind what to repair after a refusal, as the renderer
// checks it (inline_chart and diagram_allowed in render/src/main.rs).
var renderAdvice = map[string]string{
	"vega-lite": "The renderer refused the chart. Check that it is valid JSON and a valid Vega-Lite spec, with inline data only: " +
		"no url or href key and no image mark, and width and height at most 4096.",
	"mermaid": "The renderer refused the diagram. Check the Mermaid syntax. Use no %%{ init, no YAML frontmatter (---), " +
		"no link, URL, href or click, and no HTML tag, and keep the picture under 4096 pixels on each side.",
}

var errRenderArguments = &toolError{"bad_arguments", fmt.Sprintf(
	"Invalid arguments: pass a JSON object with kind (vega-lite or mermaid) and source (1 to %d bytes, without a NUL byte).", maxRenderSource)}

// renderChecked is the result of a check that gave a picture.
type renderChecked struct {
	OK       bool   `json:"ok"`
	Kind     string `json:"kind"`
	WidthPX  int    `json:"width_px"`
	HeightPX int    `json:"height_px"`
	Bytes    int    `json:"bytes"`
	Note     string `json:"note,omitempty"`
}

// renderRefusal is the result of a check that gave none.
type renderRefusal struct {
	OK      bool   `json:"ok"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

// refusedRender is the result for err, a fixed text that holds nothing of err.
func refusedRender(ctx context.Context, kind string, err error) renderRefusal {
	switch {
	case errors.Is(err, ErrRenderTooLarge):
		return renderRefusal{Reason: "too_large", Message: "The spec or rendered image exceeds the size limit; simplify it."}
	case ctx.Err() != nil || errors.Is(err, ErrRenderTimeout):
		return renderRefusal{Reason: "timeout", Message: "The renderer timed out; simplify the diagram or chart."}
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

// checkRender draws source once and returns the size of its picture.
func checkRender(ctx context.Context, r Renderer, kind, source string) (renderChecked, error) {
	data, err := r.Render(ctx, kind, []byte(source))
	if err != nil {
		return renderChecked{}, err
	}
	if len(data) > maxImageBytes {
		return renderChecked{}, ErrRenderTooLarge
	}
	size, err := png.DecodeConfig(bytes.NewReader(data)) // An empty picture is an error too.
	if err != nil || size.Width <= 0 || size.Height <= 0 || !completePNG(data) {
		return renderChecked{}, ErrRenderFailed
	}
	out := renderChecked{OK: true, Kind: kind, WidthPX: size.Width, HeightPX: size.Height, Bytes: len(data)}
	switch {
	case size.Height > tallRender:
		out.Note = "This picture is very tall. Most people read it on a phone, so keep it compact."
	case size.Width > wideRender:
		out.Note = "This picture is very wide. Most people read it on a phone, so keep it compact."
	}
	return out, nil
}

// decodeRenderArgs decodes render_check arguments with exact case-sensitive keys
// ("kind" and "source" only), matching the JSON schema.
func decodeRenderArgs(args string) (kind, source string, ok bool) {
	var raw map[string]json.RawMessage
	if decodeArgs(args, &raw) != nil || len(raw) != 2 {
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

// addRenderCheckTool lets a turn or a research run try a picture, at most limit times.
// The turn that answers a peer ask has no tools, so it never gets this one. The log
// gets the kind, the reason and the size, and no text of the source.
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
			kind, source, ok := decodeRenderArgs(args)
			if !ok || renderAdvice[kind] == "" || source == "" || len(source) > maxRenderSource || strings.Contains(source, "\x00") {
				return nil, errRenderArguments
			}
			if used.Add(1) > limit {
				return nil, &toolError{"limit", fmt.Sprintf("Not run: at most %d calls of render_check here. Answer with what you have.", limit)}
			}
			out, err := checkRender(ctx, r, kind, source)
			if err != nil {
				refused := refusedRender(ctx, kind, err)
				log.InfoContext(ctx, "render checked", "kind", kind, "ok", false, "reason", refused.Reason)
				return refused, nil
			}
			log.InfoContext(ctx, "render checked", "kind", kind, "ok", true, "width_px", out.WidthPX, "height_px", out.HeightPX, "bytes", out.Bytes)
			return out, nil
		})
}
