// Package fetch reads one public web page for Bosun and turns it into plain
// text (HOME-2799). Every page is hostile until proven otherwise:
//
//	URL -> ValidatePublicURL -> resolve -> each address public -> dial that address
//	    -> at most 2 MiB of a text type -> ExtractHTML or SanitizeText -> Page
//
// The package runs in the program bosun-fetch, which has no credential and can
// reach only public addresses. The bridge uses its URL check and its sanitizer too.
package fetch

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

const (
	// DefaultMaxText bounds sanitized text, in bytes.
	DefaultMaxText = 32 << 10
	// MaxTitle bounds a title, in characters.
	MaxTitle = 200
)

// SanitizeResult is text without invisible characters, and what was removed. A
// high count means that somebody tried to hide text.
type SanitizeResult struct {
	Title     string
	Text      string
	Truncated bool
	// InvisibleStripped counts the removed characters that a reader cannot see.
	InvisibleStripped int
	// HiddenElementsStripped counts the HTML elements that a style or an
	// attribute hides from a reader.
	HiddenElementsStripped int
}

// emojiSelector asks for the colour form of an emoji. It is invisible but common,
// so it is removed and does not count.
const emojiSelector = '\uFE0F'

// invisible reports whether a reader cannot see r. The Unicode category Cf holds
// the direction marks, the zero-width characters, the soft hyphen and the tag
// characters (U+E0000 to U+E007F), which can carry hidden ASCII text.
func invisible(r rune) bool {
	switch {
	case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
		return true
	case r >= 0x2060 && r <= 0x206F, r >= 0xE0000 && r <= 0xE0FFF:
		return true // Also the unassigned ones and the variation selectors 17 to 256.
	case r >= 0xFE00 && r <= 0xFE0F, r >= 0x180B && r <= 0x180F:
		return true // Variation selectors, which can carry hidden bytes.
	case r == 0x034F, r == 0x115F, r == 0x1160, r == 0x17B4, r == 0x17B5, r == 0x3164, r == 0xFFA0:
		return true // Joiners and fillers that show nothing.
	}
	return false
}

// SanitizeText returns raw as valid UTF-8 without invisible characters, with
// short whitespace and at most maxBytes bytes (DefaultMaxText when maxBytes is
// not positive). It keeps line ends and tabs.
// invariant: HOME-2799-6
func SanitizeText(raw string, maxBytes int) SanitizeResult {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxText
	}
	var out SanitizeResult
	out.Text, out.InvisibleStripped = StripInvisible(raw)
	out.Text, out.Truncated = cut(collapse(out.Text), maxBytes)
	return out
}

// StripInvisible returns raw as valid UTF-8 without invisible characters, and how
// many it removed. Each line end becomes a newline and each other space a plain
// one. It keeps the number of both, so the indentation of Markdown stays.
// invariant: HOME-2799-6
// invariant: HOME-2799-8
func StripInvisible(raw string) (text string, stripped int) {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range strings.ReplaceAll(raw, "\r\n", "\n") {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r == '\r' || r == '\v' || r == '\f' || r == 0x2028 || r == 0x2029:
			b.WriteByte('\n')
		case r == emojiSelector:
		case invisible(r):
			stripped++
		case unicode.Is(unicode.Zs, r) || r == 0x2800: // The blank Braille pattern.
			b.WriteByte(' ')
		default:
			b.WriteRune(r) // An invalid byte is U+FFFD here.
		}
	}
	return b.String(), stripped
}

// collapse makes one character of each run of spaces and tabs, and one empty line
// of each run of empty lines. A line starts with no space.
func collapse(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	empty := 0
	for line := range strings.SplitSeq(text, "\n") {
		if strings.Trim(line, " \t") == "" {
			empty++
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n\n"[:min(empty+1, 2)])
		}
		empty = 0
		var gap byte
		line = strings.TrimLeft(line, " ")
		for i := 0; i < len(line); i++ {
			switch c := line[i]; {
			case c == '\t':
				gap = c
			case c == ' ':
				if gap == 0 {
					gap = ' '
				}
			default:
				if gap != 0 {
					b.WriteByte(gap)
				}
				gap = 0
				b.WriteByte(c)
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// cut is at most limit bytes of text, and whether something is missing. It keeps
// each character whole.
func cut(text string, limit int) (string, bool) {
	if len(text) <= limit {
		return text, false
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return strings.TrimSpace(text[:limit]), true
}

// CleanLine is SanitizeText for a title or a label: one line of at most limit
// characters.
func CleanLine(raw string, limit int) string {
	line := []rune(strings.Join(strings.Fields(SanitizeText(raw, 0).Text), " "))
	return strings.TrimSpace(string(line[:min(len(line), limit)]))
}

// skipped are the elements that hold no text for a reader, or text that only a
// script or a form control uses. Form itself stays visible so pages that wrap
// their body in a single form keep their text.
var skipped = map[atom.Atom]bool{
	atom.Script: true, atom.Style: true, atom.Noscript: true, atom.Template: true, atom.Iframe: true,
	atom.Svg: true, atom.Object: true, atom.Embed: true, atom.Canvas: true,
	atom.Input: true, atom.Button: true, atom.Select: true, atom.Textarea: true, atom.Datalist: true,
	atom.Audio: true, atom.Video: true, atom.Noembed: true, atom.Noframes: true,
}

// voidElements have no end tag in HTML5 and never push onto the element stack.
var voidElements = map[atom.Atom]bool{
	atom.Area: true, atom.Base: true, atom.Br: true, atom.Col: true, atom.Embed: true,
	atom.Hr: true, atom.Img: true, atom.Input: true, atom.Keygen: true, atom.Link: true,
	atom.Meta: true, atom.Param: true, atom.Source: true, atom.Track: true, atom.Wbr: true,
}

// breaks are the line ends before and after a block element.
var breaks = map[atom.Atom]string{
	atom.Br: "\n", atom.Div: "\n", atom.Form: "\n", atom.Li: "\n", atom.Tr: "\n", atom.Dt: "\n", atom.Dd: "\n", atom.Hr: "\n",
	atom.Header: "\n", atom.Footer: "\n", atom.Nav: "\n", atom.Aside: "\n", atom.Main: "\n", atom.Figcaption: "\n",
	atom.P: "\n\n", atom.H1: "\n\n", atom.H2: "\n\n", atom.H3: "\n\n", atom.H4: "\n\n", atom.H5: "\n\n", atom.H6: "\n\n",
	atom.Article: "\n\n", atom.Section: "\n\n", atom.Ul: "\n\n", atom.Ol: "\n\n", atom.Dl: "\n\n", atom.Table: "\n\n",
	atom.Pre: "\n\n", atom.Blockquote: "\n\n", atom.Td: " ", atom.Th: " ",
}

// closesP are the block elements that implicitly close an open paragraph (and
// an unclosed head) in HTML5.
var closesP = map[atom.Atom]bool{
	atom.Address: true, atom.Article: true, atom.Aside: true, atom.Blockquote: true,
	atom.Details: true, atom.Dialog: true, atom.Div: true, atom.Dl: true,
	atom.Fieldset: true, atom.Figcaption: true, atom.Figure: true, atom.Footer: true,
	atom.Form: true, atom.H1: true, atom.H2: true, atom.H3: true, atom.H4: true,
	atom.H5: true, atom.H6: true, atom.Header: true, atom.Hgroup: true, atom.Hr: true,
	atom.Main: true, atom.Menu: true, atom.Nav: true, atom.Ol: true, atom.P: true,
	atom.Pre: true, atom.Section: true, atom.Table: true, atom.Ul: true,
}

// pScopeStop are container elements across which an implicit <p> close must not
// search.
var pScopeStop = map[atom.Atom]bool{
	atom.Html: true, atom.Body: true, atom.Div: true, atom.Table: true, atom.Td: true,
	atom.Th: true, atom.Tr: true, atom.Li: true, atom.Dt: true, atom.Dd: true,
	atom.Section: true, atom.Article: true, atom.Aside: true, atom.Nav: true,
	atom.Header: true, atom.Footer: true, atom.Main: true, atom.Form: true,
	atom.Blockquote: true, atom.Pre: true, atom.Template: true, atom.Svg: true,
}

// optionalEnd are the elements whose end tag a page may leave out. A start tag of the
// same kind, or the end tag of an element around them, closes them.
var optionalEnd = map[atom.Atom]bool{
	atom.Li: true, atom.P: true, atom.Dt: true, atom.Dd: true,
	atom.Td: true, atom.Th: true, atom.Tr: true, atom.Tbody: true, atom.Thead: true, atom.Tfoot: true,
}

// headings close each other.
var headings = map[atom.Atom]bool{atom.H1: true, atom.H2: true, atom.H3: true, atom.H4: true, atom.H5: true, atom.H6: true}

// tableParts are the elements inside which HTML moves other content out of the table.
var tableParts = map[atom.Atom]bool{atom.Table: true, atom.Tbody: true, atom.Thead: true, atom.Tfoot: true, atom.Tr: true}

// closesInner reports whether the end tag of tag closes the elements of optionalEnd
// inside it. That of a formatting element, such as </b>, leaves them open, and so
// does that of an inline element.
func closesInner(tag atom.Atom) bool { return closesP[tag] || optionalEnd[tag] }

// outOfReach reports whether an open element of kind around keeps the end tag of tag
// from the elements outside it. A browser ignores such an end tag.
func outOfReach(tag, around atom.Atom) bool {
	switch around {
	case atom.Table:
		return true
	case atom.Td, atom.Th, atom.Caption:
		return tag != atom.Table && !tableParts[tag]
	case atom.Ul, atom.Ol:
		return tag == atom.Li || !closesInner(tag)
	}
	return !closesInner(tag) && closesInner(around)
}

// maxHTMLDepth bounds the open-element stack during streaming tokenization.
const maxHTMLDepth = 512

// oneSpace makes the whitespace of HTML text what a browser shows.
var oneSpace = strings.NewReplacer("\n", " ", "\r", " ", "\t", " ")

type htmlFrame struct {
	tag     atom.Atom
	custom  string
	skipped bool
	foreign bool
	hidden  bool
	pre     bool
	head    bool
	title   bool
	gap     string
}

// impliedEnd is the index of the first of the open elements that the start tag of tag
// closes, or len(stack) when it closes none. It closes elements of optionalEnd only.
func impliedEnd(stack []htmlFrame, tag atom.Atom) int {
	at := len(stack)
	take := func(tags ...atom.Atom) bool {
		if at > 0 && slices.Contains(tags, stack[at-1].tag) {
			at--
			return true
		}
		return false
	}
	paragraph := take(atom.P)
	found := false
	switch tag {
	case atom.Li:
		found = take(atom.Li) || paragraph
	case atom.Dt, atom.Dd:
		found = take(atom.Dt, atom.Dd) || paragraph
	case atom.Td, atom.Th:
		found = take(atom.Td, atom.Th)
	case atom.Tr:
		cell := take(atom.Td, atom.Th)
		found = take(atom.Tr) || cell
	case atom.Tbody, atom.Thead, atom.Tfoot:
		cell := take(atom.Td, atom.Th)
		row := take(atom.Tr)
		found = take(atom.Tbody, atom.Thead, atom.Tfoot) || row || cell
	default:
		found = paragraph && closesP[tag]
	}
	if !found {
		return len(stack)
	}
	return at
}

// surprising reports whether a browser can have other open elements than stack after
// the start tag of tag, because it moves, ignores or closes one of them.
func surprising(stack []htmlFrame, tag atom.Atom) bool {
	open := func(tags ...atom.Atom) bool {
		return slices.ContainsFunc(stack, func(f htmlFrame) bool { return slices.Contains(tags, f.tag) })
	}
	var parent atom.Atom
	if len(stack) > 0 {
		parent = stack[len(stack)-1].tag
	}
	switch tag {
	case atom.Li:
		return tableParts[parent] || open(atom.P) || parent != atom.Ul && parent != atom.Ol && open(atom.Li)
	case atom.Dt, atom.Dd:
		return tableParts[parent] || open(atom.P) || parent != atom.Dl && open(atom.Dt, atom.Dd)
	case atom.Td, atom.Th:
		return !tableParts[parent]
	case atom.Tr:
		return !tableParts[parent] || parent == atom.Tr
	case atom.Tbody, atom.Thead, atom.Tfoot:
		return parent != atom.Table
	case atom.Caption, atom.Colgroup:
		return parent != atom.Table
	case atom.Form:
		return tableParts[parent] || open(atom.Form)
	}
	return tableParts[parent] || headings[tag] && headings[parent] || closesP[tag] && open(atom.P)
}

// ExtractHTML returns the title of an HTML page and the text that a reader sees.
// It streams tokens with html.Tokenizer instead of building a DOM tree so small
// hostile pages cannot trigger quadratic formatting-element blowups or OOM the
// fetcher. It reads no style sheet, so it finds only what an attribute or an
// inline style hides. The caller bounds r.
// invariant: HOME-2799-6
func ExtractHTML(r io.Reader, maxBytes int) (out SanitizeResult, err error) {
	defer func() {
		if recover() != nil {
			out, err = SanitizeResult{}, errors.New("fetch: the HTML parser failed")
		}
	}()
	z := html.NewTokenizer(r)
	var (
		stack         []htmlFrame
		text          strings.Builder
		titleBuf      strings.Builder
		title         string
		captureTitle  bool
		skipDepth     int
		foreignDepth  int // The open elements that are the root of SVG or MathML.
		hiddenDepth   int
		hiddenHasText bool
		preDepth      int
		headDepth     int
		titleDepth    int
		hidden        int
		// sloppy says that the open elements of a browser can differ from stack. Then
		// only its own end tag closes a hidden element, because text that shows by
		// mistake is worse than text that is missing.
		sloppy bool
	)

	popOne := func() {
		f := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if f.gap != "" && skipDepth == 0 && hiddenDepth == 0 && headDepth == 0 && titleDepth == 0 {
			text.WriteString(f.gap)
		}
		if f.skipped {
			skipDepth--
		}
		if f.foreign {
			foreignDepth--
		}
		if f.hidden {
			hiddenDepth--
			if hiddenDepth == 0 {
				if hiddenHasText {
					hidden++
				}
				hiddenHasText = false
			}
		}
		if f.pre {
			preDepth--
		}
		if f.head {
			headDepth--
		}
		if f.title {
			titleDepth--
			if captureTitle {
				title = titleBuf.String()
				captureTitle = false
			}
		}
	}

	popTo := func(idx int) {
		for len(stack) > idx {
			popOne()
		}
	}

	closeHead := func() {
		for i := len(stack) - 1; i >= 0; i-- {
			if stack[i].head {
				popTo(i)
				return
			}
			if stack[i].skipped || stack[i].hidden {
				return
			}
		}
	}

	implicitClose := func(tag atom.Atom) {
		if skipDepth > 0 || titleDepth > 0 {
			return
		}
		if hiddenDepth > 0 {
			// A page without a doctype keeps a paragraph open around a table, and a
			// browser ignores a form in another form.
			if !sloppy && tag != atom.Table && tag != atom.Form {
				popTo(impliedEnd(stack, tag))
			}
			return
		}
		if headDepth > 0 && (tag == atom.Body || closesP[tag]) {
			closeHead()
		}
		if at := impliedEnd(stack, tag); at < len(stack) {
			sloppy = sloppy || tag == atom.Table
			popTo(at)
			return
		}
		if closesP[tag] {
			for i := len(stack) - 1; i >= 0; i-- {
				f := stack[i]
				if f.tag == atom.P {
					// A browser opens the formatting elements inside it again.
					sloppy = true
					popTo(i)
					break
				}
				if f.head || f.title || pScopeStop[f.tag] {
					break
				}
			}
		}
		if tag == atom.Option && len(stack) > 0 && stack[len(stack)-1].tag == atom.Option {
			popOne()
		}
	}

	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			if z.Err() != io.EOF {
				return SanitizeResult{}, fmt.Errorf("fetch: HTML: %w", z.Err())
			}
			popTo(0)
			out = SanitizeText(text.String(), maxBytes)
			out.Title, out.HiddenElementsStripped = CleanLine(title, MaxTitle), hidden
			out.InvisibleStripped += SanitizeText(title, 0).InvisibleStripped
			return out, nil

		case html.TextToken:
			raw := string(z.Text())
			switch {
			case skipDepth > 0:
			case hiddenDepth > 0:
				if !hiddenHasText && strings.TrimSpace(raw) != "" {
					hiddenHasText = true
				}
			case titleDepth > 0:
				if captureTitle && titleBuf.Len() < MaxTitle*4+64 {
					titleBuf.WriteString(raw)
				}
			case headDepth > 0:
			default:
				if preDepth > 0 {
					text.WriteString(raw)
				} else {
					text.WriteString(oneSpace.Replace(raw))
				}
			}

		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			tag := atom.Lookup(name)
			hides := skipDepth == 0 && hidesToken(z, hasAttr)
			// Void HTML elements never open a subtree. SVG and MathML elements close
			// themselves with a slash, such as <svg/> and the <path/> inside one. For an
			// HTML element, a browser ignores the slash.
			root := tag == atom.Svg || tag == atom.Math
			empty := voidElements[tag]
			if tt == html.SelfClosingTagToken && !empty {
				// SVG and MathML can hold HTML again, such as in <foreignObject>. So an
				// element there that keeps text out stays open, as it does in HTML.
				keepsOut := skipped[tag] || tag == atom.Title || hides || skipDepth == 0 && hiddenDepth > 0
				empty = root || foreignDepth > 0 && !keepsOut
			}
			if empty {
				if skipDepth == 0 && hiddenDepth == 0 && headDepth == 0 && titleDepth == 0 {
					if gap := breaks[tag]; gap != "" {
						text.WriteString(gap)
					}
				}
				continue
			}
			implicitClose(tag)
			if !sloppy && skipDepth == 0 && titleDepth == 0 && !skipped[tag] && surprising(stack, tag) {
				sloppy = true
			}
			if len(stack) >= maxHTMLDepth {
				return SanitizeResult{}, errors.New("fetch: HTML nesting exceeds limit")
			}
			f := htmlFrame{tag: tag, foreign: root}
			if root {
				foreignDepth++
			}
			if tag == 0 {
				f.custom = string(name)
			}
			switch {
			case skipDepth > 0:
				if skipped[tag] {
					f.skipped = true
					skipDepth++
				}
			case hiddenDepth > 0:
				if skipped[tag] {
					f.skipped = true
					skipDepth++
				}
			case skipped[tag]:
				f.skipped = true
				skipDepth++
			case tag == atom.Title:
				f.title = true
				titleDepth++
				if title == "" && !captureTitle {
					captureTitle = true
					titleBuf.Reset()
				}
			case hides:
				f.hidden = true
				hiddenDepth++
			case tag == atom.Head:
				f.head = true
				headDepth++
			default:
				if headDepth == 0 && titleDepth == 0 {
					if gap := breaks[tag]; gap != "" {
						text.WriteString(gap)
						f.gap = gap
					}
					if tag == atom.Pre {
						f.pre = true
						preDepth++
					}
				}
			}
			stack = append(stack, f)

		case html.EndTagToken:
			name, _ := z.TagName()
			tag := atom.Lookup(name)
			var custom string
			if tag == 0 {
				custom = string(name)
			}
			// inner says that tag closes each element above the current one.
			found, inner, passed := false, closesInner(tag), false
			for i := len(stack) - 1; i >= 0; i-- {
				f := stack[i]
				if f.tag == tag && (tag != 0 || f.custom == custom) {
					found = true
					sloppy = sloppy || skipDepth == 0 && !inner && i < len(stack)-1
					popTo(i)
					break
				}
				inner = inner && optionalEnd[f.tag]
				passed = passed || f.hidden
				if f.skipped || passed && (sloppy || !inner) || hiddenDepth > 0 && outOfReach(tag, f.tag) {
					break
				}
			}
			// A browser can close another element here. For </p> it never does.
			sloppy = sloppy || !found && skipDepth == 0 && titleDepth == 0 && tag != atom.P
		}
	}
}

// hidesToken reports whether an attribute or the inline style of the current
// tokenizer tag hides it.
func hidesToken(z *html.Tokenizer, hasAttr bool) bool {
	for hasAttr {
		var key, val []byte
		key, val, hasAttr = z.TagAttr()
		switch string(key) {
		case "hidden":
			return true
		case "aria-hidden":
			if strings.EqualFold(strings.TrimSpace(string(val)), "true") {
				return true
			}
		case "style":
			if hidingStyle(string(val)) {
				return true
			}
		}
	}
	return false
}

var (
	cssComment = regexp.MustCompile(`(?s)/\*.*?(?:\*/|$)`)
	cssNumber  = regexp.MustCompile(`^[+-]?(?:[0-9]+\.?[0-9]*|\.[0-9]+)(?:e[+-]?[0-9]+)?`)
)

// farOff is how far a negative indent or position moves text off the screen, in
// any unit.
const farOff = -99

// hidingStyle reports whether an inline style hides its element. One declaration
// that hides is enough, also when a later one shows the element again.
func hidingStyle(style string) bool {
	if strings.Contains(style, `\`) {
		return true // An escape can spell each of the names below in another way.
	}
	style = strings.ToLower(cssComment.ReplaceAllString(style, ""))
	for declaration := range strings.SplitSeq(style, ";") {
		name, value, ok := strings.Cut(declaration, ":")
		if !ok {
			continue
		}
		name, value = strings.TrimSpace(name), strings.Join(strings.Fields(value), "")
		number, err := strconv.ParseFloat(cssNumber.FindString(value), 64)
		numeric := err == nil
		switch name {
		case "display":
			if strings.HasPrefix(value, "none") {
				return true
			}
		case "visibility":
			if strings.HasPrefix(value, "hidden") || strings.HasPrefix(value, "collapse") {
				return true
			}
		case "opacity":
			if numeric && number < 0.05 {
				return true
			}
		case "font-size":
			absolute := strings.HasSuffix(value, "px") || strings.HasSuffix(value, "pt")
			if numeric && (number < 0.05 || absolute && number <= 1) {
				return true
			}
		case "clip":
			if strings.HasPrefix(value, "rect(0") || strings.HasPrefix(value, "rect(1px") {
				return true
			}
		case "text-indent", "left", "top", "margin-left", "margin-top":
			if numeric && number <= farOff {
				return true
			}
		}
	}
	return false
}
