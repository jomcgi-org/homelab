package discord

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Renderer turns a source into a picture (factory-discord-render): a GIF for the kind
// gif, else a PNG.
type Renderer interface {
	Render(ctx context.Context, kind string, spec []byte) ([]byte, error)
}

// Bounds on a reply's images.
const (
	maxImages     = 4
	maxImageBytes = 8 << 20
	renderTimeout = 15 * time.Second
)

// visualBlock is a fenced code block that the renderer draws. The language
// tag names the renderer route.
var visualBlock = regexp.MustCompile("(?s)```[ \\t]*(figure|mermaid|vega-lite|vegalite)[ \\t]*\\r?\\n(.*?)```")

// routes maps a block's language tag to the renderer's route.
var routes = map[string]string{"figure": "figure", "mermaid": "mermaid", "vega-lite": "vega-lite", "vegalite": "vega-lite"}

// imageMark holds a rendered image's place in Visuals' text. Visuals removes
// it from the answer first, so each one in its text is an image.
const imageMark = "\x00"

// svgMark holds a stripped SVG's place in the answer until Visuals writes
// its texts. pollMark is the mark between the two.
const svgMark = "\x02"

// The texts that take the place of an SVG. Discord shows no SVG, and the
// bridge draws none of an answer. render_image draws one (render_tool.go).
const (
	svgMemo = "[svg omitted]"
	svgNote = "-# SVG omitted"
	svgOnly = "I wrote an SVG as text, which Discord cannot show. Ask me to draw it as a picture."
)

var (
	// svgBody is a code block's content that is an SVG document.
	svgBody = regexp.MustCompile(`(?is)^\s*(?:<\?xml.*?\?>\s*|<!--.*?-->\s*|<!doctype\s[^>]*>\s*)*<svg(?:[\s>/]|$)`)
	// midLineFence is a fence with a language tag after other text, such as
	// a list item. Discord opens a code block there too.
	midLineFence = regexp.MustCompile("`{3,}[ \\t]*[A-Za-z][\\w+-]*[ \\t]*$")
	svgTag       = regexp.MustCompile(`(?i)<svg(?:\s[^>]*)?>|</svg\s*>|<svg\s[^>]*$`)
	svgClose     = regexp.MustCompile(`(?i)</svg\s*>`)
	// svgDocument and svgAttribute tell the opening tag of a drawing from
	// one that prose names.
	svgDocument  = regexp.MustCompile(`(?i)\s(?:xmlns|viewbox)\s*=`)
	svgAttribute = regexp.MustCompile(`(?i)^<svg\s+[\w:-]+\s*=`)
	markupTag    = regexp.MustCompile(`<[A-Za-z!?]`)
	nextIsMarkup = regexp.MustCompile(`^\s*<[A-Za-z!?]`)
	// svgGap is a run of stripped SVGs with the space around it. It keeps
	// the indent of the next line.
	svgGap = regexp.MustCompile(`\s*` + svgMark + `(?:\s*` + svgMark + `)*(?:(?:[ \t\r]*\n)+|[ \t]*)`)
)

// markSVGs replaces each inline SVG in answer with svgMark: a fenced code
// block that holds one, closed or cut off, and a bare drawing outside code
// blocks. The model's token limit can cut an answer off at any place.
func markSVGs(answer string) string {
	answer = strings.ReplaceAll(answer, svgMark, "")
	if !strings.Contains(strings.ToLower(answer), "svg") {
		return answer
	}
	var out strings.Builder
	bare := 0 // The start of the text after the last code block.
	for at := 0; at < len(answer); {
		end := lineEnd(answer, at)
		line := strings.TrimSpace(answer[at:end])
		start := at + strings.Index(answer[at:end], line)
		fence := fenceRun(line)
		if len(fence) < 3 || (fence[0] == '`' && strings.Contains(line[len(fence):], "`")) {
			m := midLineFence.FindStringIndex(line)
			if m == nil || strings.Contains(line[:m[0]], "```") {
				at = end
				continue
			}
			start += m[0]
			fence = fenceRun(line[m[0]:])
		}
		info := strings.TrimSpace(answer[start+len(fence) : end])
		quoted := strings.HasPrefix(line, ">")
		body := end
		at = len(answer)
		tag, _, _ := strings.Cut(strings.ReplaceAll(info, "\t", " "), " ")
		for next := end; next < len(answer); {
			lineStart := next
			next = lineEnd(answer, lineStart)
			isSVG := strings.EqualFold(tag, "svg") || svgBody.MatchString(info) ||
				(body < next && svgBody.MatchString(answer[body:next]))
			if off := closeFence(answer[lineStart:next], fence, quoted, isSVG); off >= 0 {
				at = lineStart + off
				break
			}
		}
		out.WriteString(markBareSVGs(answer[bare:start]))
		if strings.EqualFold(tag, "svg") || svgBody.MatchString(info) || (body < at && svgBody.MatchString(answer[body:at])) {
			out.WriteString(svgMark)
			if strings.HasSuffix(answer[start:at], "\n") {
				out.WriteString("\n")
			}
		} else {
			out.WriteString(answer[start:at])
		}
		bare = at
	}
	out.WriteString(markBareSVGs(answer[bare:]))
	return out.String()
}

// lineEnd returns the offset after the line that starts at at.
func lineEnd(s string, at int) int {
	if n := strings.IndexByte(s[at:], '\n'); n >= 0 {
		return at + n + 1
	}
	return len(s)
}

// closeFence returns the byte offset inside line after a closing fence for
// fence, or -1 if line does not close it. For an SVG block, Discord ends the
// fence at marks starting a line or following </svg> even when prose follows
// on the same line; returning the offset right after the marks preserves that
// prose.
func closeFence(line, fence string, quoted, allowTrailing bool) int {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	if quoted {
		for i < len(line) && (line[i] == '>' || line[i] == ' ' || line[i] == '\t') {
			i++
		}
	}
	mark := fence[0]
	closeAt := func(pos int) int {
		end := pos
		for end < len(line) && line[end] == mark {
			end++
		}
		if end-pos < len(fence) {
			return -1
		}
		if strings.TrimSpace(line[end:]) == "" {
			return len(line)
		}
		if allowTrailing {
			return end
		}
		return -1
	}
	if off := closeAt(i); off >= 0 {
		return off
	}
	if allowTrailing {
		for _, loc := range svgClose.FindAllStringIndex(line[i:], -1) {
			pos := i + loc[1]
			for pos < len(line) && (line[pos] == ' ' || line[pos] == '\t') {
				pos++
			}
			if off := closeAt(pos); off >= 0 {
				return off
			}
		}
	}
	return -1
}

// markBareSVGs replaces each SVG in text, which has no fenced code block.
// Inline code spans are scanned first so an unclosed <svg tag inside backticks
// cannot match past its closing backtick, and a span that only names <svg>
// tags in prose stays.
func markBareSVGs(text string) string {
	var out strings.Builder
	plain := 0
	for i := 0; i < len(text); {
		if text[i] != '`' {
			i++
			continue
		}
		runEnd := i
		for runEnd < len(text) && text[runEnd] == '`' {
			runEnd++
		}
		n := runEnd - i
		closeStart := findCodeSpanEnd(text, runEnd, n)
		if closeStart < 0 {
			i = runEnd
			continue
		}
		out.WriteString(markPlainSVGs(text[plain:i]))
		inner := text[runEnd:closeStart]
		if codeSpanIsSVGDrawing(inner, n) {
			out.WriteString(svgMark)
		} else {
			out.WriteString(text[i : closeStart+n])
		}
		i = closeStart + n
		plain = i
	}
	out.WriteString(markPlainSVGs(text[plain:]))
	return out.String()
}

// findCodeSpanEnd returns the start of the matching run of exactly n backticks
// at or after from, or -1 if none exists.
func findCodeSpanEnd(text string, from, n int) int {
	for i := from; i < len(text); {
		if text[i] != '`' {
			i++
			continue
		}
		end := i
		for end < len(text) && text[end] == '`' {
			end++
		}
		if end-i == n {
			return i
		}
		i = end
	}
	return -1
}

// codeSpanIsSVGDrawing reports whether an inline code span holds a complete
// SVG drawing rather than prose naming an SVG tag. For a run of three or more
// backticks, a single-line fenced block with an svg/xml/html language tag is
// checked the same way.
func codeSpanIsSVGDrawing(inner string, ticks int) bool {
	s := strings.TrimSpace(inner)
	if ticks >= 3 {
		if tag, rest, ok := strings.Cut(strings.ReplaceAll(s, "\t", " "), " "); ok {
			switch {
			case strings.EqualFold(tag, "svg"):
				return true
			case strings.EqualFold(tag, "xml") || strings.EqualFold(tag, "html"):
				s = strings.TrimSpace(rest)
			}
		}
	}
	if !svgBody.MatchString(s) {
		return false
	}
	open := svgTag.FindStringIndex(s)
	if open == nil {
		return false
	}
	tag := s[open[0]:open[1]]
	if strings.HasSuffix(tag, "/>") {
		return svgDocument.MatchString(tag)
	}
	if !strings.HasSuffix(tag, ">") {
		return false
	}
	closes := svgClose.FindAllStringIndex(s, -1)
	if len(closes) == 0 {
		return false
	}
	lastClose := closes[len(closes)-1]
	if lastClose[0] < open[1] || lastClose[1] != len(s) {
		return false
	}
	body := s[open[1]:lastClose[0]]
	return svgDocument.MatchString(tag) || markupTag.MatchString(body)
}

// markPlainSVGs replaces each bare SVG in text, which contains neither fenced
// code blocks nor inline code spans. One with no end goes up to the end of
// text when it looks like a drawing. A tag that prose names stays.
func markPlainSVGs(text string) string {
	tags := svgTag.FindAllStringIndex(text, -1)
	var out strings.Builder
	last := 0
	for i, t := range tags {
		tag := text[t[0]:t[1]]
		if t[0] < last || tag[1] == '/' {
			continue
		}
		start, end := t[0], -1
		if strings.HasSuffix(tag, "/>") {
			end = t[1]
		} else {
			depth := 0
			for _, u := range tags[i:] {
				switch inner := text[u[0]:u[1]]; {
				case strings.HasSuffix(inner, "/>"):
				case inner[1] == '/':
					depth--
				default:
					depth++
				}
				if depth == 0 {
					end = u[1]
					break
				}
			}
		}
		if end < 0 {
			after := text[t[1]:]
			if !svgDocument.MatchString(tag) &&
				!(svgAttribute.MatchString(tag) && (!strings.HasSuffix(tag, ">") || markupTag.MatchString(after))) &&
				!nextIsMarkup.MatchString(after) {
				continue
			}
			end = len(strings.TrimRight(text, " \t\r\n"))
		}
		out.WriteString(text[last:start])
		out.WriteString(svgMark)
		last = end
	}
	out.WriteString(text[last:])
	return out.String()
}

// dropSVGMarks removes the marks from marked and closes the gaps.
func dropSVGMarks(marked string) string {
	return svgGap.ReplaceAllStringFunc(marked, func(gap string) string {
		switch n := strings.Count(gap, "\n"); {
		case n > 1:
			return "\n\n"
		case n == 1:
			return "\n"
		case strings.TrimLeft(gap, " \t") != gap:
			return " "
		}
		return ""
	})
}

// Visuals renders the first maxImages diagram, chart and table images in an
// answer. A rendered block or table leaves the text and becomes
// a PNG; imageMark keeps its place, so WithImages shows it where the agent
// drew it. A block the renderer refuses stays as text. A table the renderer
// does not draw, past the image limit or without a renderer, becomes an
// aligned monospace table, because Discord shows no Markdown tables. memo is
// the text to store in memory: the answer with each rendered block named,
// not its source, and each table as the agent wrote it. No SVG source stays
// in either text.
func Visuals(ctx context.Context, r Renderer, answer string) (text, memo string, files []File) {
	return visuals(ctx, r, answer, maxImages)
}

// visuals is Visuals with room for limit images.
func visuals(ctx context.Context, r Renderer, answer string, limit int) (text, memo string, files []File) {
	answer = markSVGs(strings.ReplaceAll(answer, imageMark, ""))
	if strings.Contains(answer, svgMark) {
		defer func() {
			text = strings.TrimSpace(dropSVGMarks(text))
			memo = strings.TrimSpace(strings.ReplaceAll(memo, svgMark, svgMemo))
			if text == "" && len(files) == 0 {
				text = svgOnly
			} else {
				text += "\n\n" + svgNote
			}
		}()
	}
	tables := findTables(answer)
	if r == nil && len(tables) == 0 {
		return answer, answer, nil
	}
	type item struct {
		start, end int
		kind       string
		spec       []byte
		table      *markdownTable
	}
	var items []item
	for _, m := range visualBlock.FindAllStringSubmatchIndex(answer, -1) {
		items = append(items, item{start: m[0], end: m[1], kind: routes[answer[m[2]:m[3]]], spec: []byte(answer[m[4]:m[5]])})
	}
	for i := range tables {
		t := &tables[i]
		items = append(items, item{start: t.start, end: t.end, kind: "table", spec: t.spec(), table: t})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].start < items[j].start })
	// After a timeout or a connection error the renderer is not tried
	// again, so a slow renderer delays the reply once, not once per item.
	down := false
	render := func(it item) []byte {
		if r == nil || down || len(files) >= limit {
			return nil
		}
		rctx, cancel := context.WithTimeout(ctx, renderTimeout)
		defer cancel()
		png, err := r.Render(rctx, it.kind, it.spec)
		if err != nil && !errors.Is(err, ErrRenderRefused) {
			down = true
		}
		if err != nil || len(png) == 0 || len(png) > maxImageBytes {
			return nil
		}
		return png
	}
	var out, mem strings.Builder
	last := 0
	for _, it := range items {
		if it.start < last {
			continue
		}
		source := answer[it.start:it.end]
		out.WriteString(answer[last:it.start])
		mem.WriteString(answer[last:it.start])
		last = it.end
		png := render(it)
		switch {
		case png != nil:
			out.WriteString(imageMark)
			if it.table != nil {
				mem.WriteString(source)
			} else {
				fmt.Fprintf(&mem, "[image %d: %s]", len(files)+1, it.kind)
			}
			files = append(files, File{Name: fmt.Sprintf("image-%d.png", len(files)+1), Data: png})
		case it.table != nil:
			out.WriteString(it.table.monospace())
			mem.WriteString(source)
		default:
			out.WriteString(source)
			mem.WriteString(source)
		}
	}
	out.WriteString(answer[last:])
	mem.WriteString(answer[last:])
	return strings.TrimSpace(out.String()), strings.TrimSpace(mem.String()), files
}

// WithImages places files in a reply at their marks in text: each run of
// text becomes a text display and each run of images one media gallery, in
// answer order. Text past Discord's limit is cut; the images stay.
func WithImages(r Reply, text string, files []File) Reply {
	if len(files) == 0 {
		return r
	}
	r.Components = nil
	budget := maxReplyChars
	var gallery *ReplyComponent
	for n, part := range strings.Split(text, imageMark) {
		if part = strings.TrimSpace(part); part != "" && budget > 0 {
			if utf8.RuneCountInString(part) > budget {
				part = string([]rune(part)[:budget-1]) + "…"
			}
			budget -= utf8.RuneCountInString(part)
			r.Components = append(r.Components, ReplyComponent{Type: componentText, Content: part})
			gallery = nil
		}
		if n >= len(files) {
			continue
		}
		if gallery == nil {
			r.Components = append(r.Components, ReplyComponent{Type: componentGallery})
			gallery = &r.Components[len(r.Components)-1]
		}
		var item MediaItem
		item.Media.URL = "attachment://" + files[n].Name
		gallery.Items = append(gallery.Items, item)
		r.Attachments = append(r.Attachments, ReplyAttachment{ID: n, Filename: files[n].Name})
	}
	r.Files = files
	return r
}

// HTTPRenderer calls factory-discord-render.
type HTTPRenderer struct {
	BaseURL string
	// HTTP replaces the default client, which uses no proxy and follows no redirect.
	HTTP *http.Client
}

// The errors of a render. Those that wrap ErrRenderRefused concern one spec or one
// answer, so Visuals goes on with the next picture. After any other error, Visuals
// stops asking the renderer.
var (
	// ErrRenderRefused is a renderer answer other than a picture.
	ErrRenderRefused = errors.New("discord: renderer refused the spec")
	// ErrRenderTooLarge is a spec or a picture over its size limit.
	ErrRenderTooLarge = fmt.Errorf("%w: too large", ErrRenderRefused)
	// ErrRenderFailed is an answer that says nothing about the spec, such as HTTP 500.
	ErrRenderFailed = fmt.Errorf("%w: no usable answer", ErrRenderRefused)
	// ErrRenderTimeout is a render that took too long, in the renderer or on the way.
	ErrRenderTimeout = errors.New("discord: renderer timed out")
	// ErrRenderSpecTimeout is HTTP 504 from the renderer for one spec's deadline:
	// it wraps ErrRenderRefused so Visuals still tries later pictures, and
	// ErrRenderTimeout so the drawing tools report a timeout.
	ErrRenderSpecTimeout = fmt.Errorf("%w: %w", ErrRenderRefused, ErrRenderTimeout)
	// errRenderDown is a renderer that gave no answer.
	errRenderDown = errors.New("discord: no response from the renderer")
)

// renderCallError is a fixed error for err, whose text can hold the address.
func renderCallError(ctx context.Context, err error) error {
	var late net.Error
	if ctx.Err() != nil || errors.As(err, &late) && late.Timeout() {
		return ErrRenderTimeout
	}
	return errRenderDown
}

// A page refusal carries only an exact code shared with the renderer. Keep
// ErrRenderRefused in the chain so a later picture still gets its turn.
type renderCause string

func (renderCause) Error() string { return ErrRenderRefused.Error() }
func (renderCause) Unwrap() error { return ErrRenderRefused }

func pageRefusal(body io.Reader) error {
	// The limit exceeds every code. A valid prefix with trailing data fails too.
	b, err := io.ReadAll(io.LimitReader(body, 64))
	if cause := renderCause(b); err == nil && pageAdvice[cause] != "" {
		return cause
	}
	return ErrRenderRefused
}

// Render posts spec to the kind's route and returns the picture. Errors hold
// no text from the request, the network or the renderer.
func (h *HTTPRenderer) Render(ctx context.Context, kind string, spec []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(h.BaseURL, "/")+"/"+kind, bytes.NewReader(spec))
	if err != nil {
		return nil, errors.New("discord: render request not made")
	}
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	var client http.Client
	if h.HTTP != nil {
		client = *h.HTTP
		if client.CheckRedirect == nil {
			client.CheckRedirect = noRedirect
		}
	} else {
		client = http.Client{
			Transport:     webFetchTransport,
			Timeout:       renderTimeout,
			CheckRedirect: noRedirect,
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, renderCallError(ctx, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusRequestEntityTooLarge:
		return nil, ErrRenderTooLarge
	case http.StatusUnprocessableEntity:
		if kind == "gif" || kind == "html" || kind == "figure" {
			return nil, pageRefusal(resp.Body)
		}
		return nil, ErrRenderRefused
	case http.StatusGatewayTimeout:
		return nil, ErrRenderSpecTimeout
	default:
		return nil, fmt.Errorf("%w: HTTP %d", ErrRenderFailed, resp.StatusCode)
	}
	if resp.Header.Get("Content-Type") != "image/"+pictureExtension(kind) {
		return nil, ErrRenderFailed
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageBytes+1))
	if err != nil {
		return nil, renderCallError(ctx, err)
	}
	if len(data) > maxImageBytes {
		return nil, ErrRenderTooLarge
	}
	return data, nil
}
