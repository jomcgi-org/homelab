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
	var (
		out  SanitizeResult
		text strings.Builder
	)
	for _, r := range strings.ReplaceAll(raw, "\r\n", "\n") {
		switch {
		case r == '\n' || r == '\t':
			text.WriteRune(r)
		case r == '\r' || r == '\v' || r == '\f' || r == 0x2028 || r == 0x2029:
			text.WriteByte('\n')
		case r == emojiSelector:
		case invisible(r):
			out.InvisibleStripped++
		case unicode.Is(unicode.Zs, r) || r == 0x2800: // The blank Braille pattern.
			text.WriteByte(' ')
		default:
			text.WriteRune(r) // An invalid byte is U+FFFD here.
		}
	}
	out.Text, out.Truncated = cut(collapse(text.String()), maxBytes)
	return out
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
// script or a form uses.
var skipped = map[atom.Atom]bool{
	atom.Script: true, atom.Style: true, atom.Noscript: true, atom.Template: true, atom.Iframe: true,
	atom.Svg: true, atom.Object: true, atom.Embed: true, atom.Canvas: true, atom.Form: true,
	atom.Input: true, atom.Button: true, atom.Select: true, atom.Textarea: true, atom.Datalist: true,
	atom.Audio: true, atom.Video: true, atom.Noembed: true, atom.Noframes: true,
}

// breaks are the line ends before and after a block element.
var breaks = map[atom.Atom]string{
	atom.Br: "\n", atom.Div: "\n", atom.Li: "\n", atom.Tr: "\n", atom.Dt: "\n", atom.Dd: "\n", atom.Hr: "\n",
	atom.Header: "\n", atom.Footer: "\n", atom.Nav: "\n", atom.Aside: "\n", atom.Main: "\n", atom.Figcaption: "\n",
	atom.P: "\n\n", atom.H1: "\n\n", atom.H2: "\n\n", atom.H3: "\n\n", atom.H4: "\n\n", atom.H5: "\n\n", atom.H6: "\n\n",
	atom.Article: "\n\n", atom.Section: "\n\n", atom.Ul: "\n\n", atom.Ol: "\n\n", atom.Dl: "\n\n", atom.Table: "\n\n",
	atom.Pre: "\n\n", atom.Blockquote: "\n\n", atom.Td: " ", atom.Th: " ",
}

// oneSpace makes the whitespace of HTML text what a browser shows.
var oneSpace = strings.NewReplacer("\n", " ", "\r", " ", "\t", " ")

// ExtractHTML returns the title of an HTML page and the text that a reader sees.
// It reads no style sheet, so it finds only what an attribute or an inline style
// hides. The caller bounds r.
// invariant: HOME-2799-6
func ExtractHTML(r io.Reader, maxBytes int) (out SanitizeResult, err error) {
	defer func() {
		if recover() != nil {
			out, err = SanitizeResult{}, errors.New("fetch: the HTML parser failed")
		}
	}()
	// The parser refuses a page that nests deeper than 512 elements, which also
	// bounds the recursion of walk.
	doc, err := html.Parse(r)
	if err != nil {
		return SanitizeResult{}, fmt.Errorf("fetch: HTML: %w", err)
	}
	var (
		text   strings.Builder
		title  string
		hidden int
		walk   func(n *html.Node, pre bool)
	)
	children := func(n *html.Node, pre bool) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, pre)
		}
	}
	walk = func(n *html.Node, pre bool) {
		switch n.Type {
		case html.DocumentNode:
			children(n, pre)
		case html.TextNode:
			if pre {
				text.WriteString(n.Data)
			} else {
				text.WriteString(oneSpace.Replace(n.Data))
			}
		case html.ElementNode:
			switch {
			case skipped[n.DataAtom]:
			case n.DataAtom == atom.Title:
				if title == "" && n.FirstChild != nil {
					title = n.FirstChild.Data
				}
			case n.DataAtom == atom.Head:
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					if c.DataAtom == atom.Title {
						walk(c, false)
					}
				}
			case hides(n):
				if hasVisibleText(n) {
					hidden++
				}
			default:
				gap := breaks[n.DataAtom]
				text.WriteString(gap)
				children(n, pre || n.DataAtom == atom.Pre)
				text.WriteString(gap)
			}
		}
	}
	walk(doc, false)
	out = SanitizeText(text.String(), maxBytes)
	out.Title, out.HiddenElementsStripped = CleanLine(title, MaxTitle), hidden
	out.InvisibleStripped += SanitizeText(title, 0).InvisibleStripped
	return out, nil
}

// hasVisibleText reports whether n contains non-whitespace text outside
// skipped subtrees (script, style, svg, etc.), so empty decorative icons such
// as <span aria-hidden="true"></span> do not count as hidden text payloads.
func hasVisibleText(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		switch c.Type {
		case html.TextNode:
			if strings.TrimSpace(c.Data) != "" {
				return true
			}
		case html.ElementNode:
			if !skipped[c.DataAtom] && hasVisibleText(c) {
				return true
			}
		}
	}
	return false
}

// hides reports whether an attribute or the inline style of n hides it.
func hides(n *html.Node) bool {
	for _, a := range n.Attr {
		switch a.Key {
		case "hidden":
			return true
		case "aria-hidden":
			if strings.EqualFold(strings.TrimSpace(a.Val), "true") {
				return true
			}
		case "style":
			if hidingStyle(a.Val) {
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
