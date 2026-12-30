// Package parse reads the text of a PDF. It runs only in the child process of
// bosun-pdf (projects/factory/discord/pdf), because a hostile PDF can make the
// parser loop, panic or fill the memory. No other program may import it.
package parse

import (
	"bytes"
	"cmp"
	"errors"
	"math"
	"slices"
	"strings"

	lib "github.com/dslipak/pdf"

	"github.com/jomcgi/homelab/projects/factory/discord/fetch"
	"github.com/jomcgi/homelab/projects/factory/discord/pdf"
)

const (
	// maxRawText bounds the text of all pages before the sanitizer, in bytes.
	maxRawText = 1 << 20
	// maxNodes and maxDepth bound the walk through the page tree, which can hold a
	// loop.
	maxNodes = 4096
	maxDepth = 64
	// How far the next text is from the last one when they are two words, and two
	// lines, as parts of the font size. Text that starts over backGap before the end
	// of the last text is a new word too, such as the next line of a list.
	wordGap = 0.16
	backGap = 0.5
	lineGap = 0.3
)

// Extract returns the text of the first pages of a PDF. It changes data. Each error
// is a *pdf.Error. It reads the text in the order of the file, and it cannot tell
// text that the page hides, such as white or tiny text. It reads no image.
// invariant: HOME-2799-7
func Extract(data []byte) (doc pdf.Document, err error) {
	if !fetch.IsPDF(data) {
		return pdf.Document{}, &pdf.Error{Reason: pdf.ReasonNotPDF}
	}
	doc, err = pdf.Document{}, &pdf.Error{Reason: pdf.ReasonUnreadable}
	try(func() { doc, err = extract(usual(data)) })
	return doc, err
}

// try runs f and reports whether it ended without a panic. The parser panics on
// each fault of a PDF.
func try(f func()) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	f()
	return true
}

// usual makes data what the parser accepts: a header of version 1.7, and nothing
// after the last end mark.
func usual(data []byte) []byte {
	if i := bytes.LastIndex(data, []byte("%%EOF")); i >= 0 {
		data = data[:i+len("%%EOF")]
	}
	if len(data) > 8 {
		copy(data, "%PDF-1.7")
		if data[8] != '\r' {
			data[8] = '\n'
		}
	}
	return data
}

func extract(data []byte) (pdf.Document, error) {
	r, err := lib.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		// The parser has a type for one of its errors only.
		if errors.Is(err, lib.ErrInvalidPassword) || strings.Contains(err.Error(), "encrypt") || strings.Contains(err.Error(), "missing ID in trailer") {
			return pdf.Document{}, &pdf.Error{Reason: pdf.ReasonEncrypted}
		}
		return pdf.Document{}, &pdf.Error{Reason: pdf.ReasonUnreadable}
	}
	// Also a PDF that opens without a password: its author did not want it read by a
	// program, and the parser does not know each cipher.
	if slices.Contains(r.Trailer().Keys(), "Encrypt") {
		return pdf.Document{}, &pdf.Error{Reason: pdf.ReasonEncrypted}
	}

	root := r.Trailer().Key("Root").Key("Pages")
	var pages pageList
	pages.add(root, lib.Value{}, 0)
	var text textWriter
	read, whole := 0, !pages.cut
	for _, p := range pages.list[:min(len(pages.list), pdf.MaxPDFPages)] {
		if text.full {
			break
		}
		before := text.Len()
		text.gap = "\n\n"
		// A page with a fault keeps the text before the fault.
		ok := try(func() { p.write(&text) })
		whole = whole && ok
		if ok || text.Len() > before {
			read++
		}
	}
	if read == 0 {
		return pdf.Document{}, &pdf.Error{Reason: pdf.ReasonUnreadable}
	}
	var title string
	try(func() { title = r.Trailer().Key("Info").Key("Title").Text() })

	clean := fetch.SanitizeText(text.String(), fetch.DefaultMaxText)
	// U+FFFD is a character that the font of the PDF does not explain.
	if strings.Trim(clean.Text, "� \t\n") == "" {
		return pdf.Document{}, &pdf.Error{Reason: pdf.ReasonNoText}
	}
	total := max(len(pages.list), int(min(root.Key("Count").Int64(), math.MaxInt32)))
	return pdf.Document{
		Title: fetch.CleanLine(title, fetch.MaxTitle), Text: clean.Text,
		Pages: total, PagesRead: read,
		Truncated:         !whole || total > read || text.full || clean.Truncated,
		InvisibleStripped: clean.InvisibleStripped + fetch.SanitizeText(title, 0).InvisibleStripped,
	}, nil
}

// page is one page with the resources that it has or inherits.
type page struct{ contents, resources lib.Value }

// pageList holds the first pages of a page tree, and one more than Extract reads.
type pageList struct {
	list  []page
	nodes int
	cut   bool // Something of the tree is missing.
}

// add walks the tree itself. The parser's own Reader.Page never ends for a tree
// with a wrong count or a loop.
func (l *pageList) add(node, resources lib.Value, depth int) {
	if len(l.list) > pdf.MaxPDFPages {
		return
	}
	if l.nodes++; l.nodes > maxNodes || depth > maxDepth {
		l.cut = true
		return
	}
	if own := node.Key("Resources"); !own.IsNull() {
		resources = own
	}
	kids := node.Key("Kids")
	if kids.Kind() != lib.Array {
		if node.Kind() == lib.Dict {
			l.list = append(l.list, page{node.Key("Contents"), resources})
		}
		return
	}
	for i := range kids.Len() {
		if l.nodes > maxNodes || len(l.list) > pdf.MaxPDFPages {
			return
		}
		if !try(func() { l.add(kids.Index(i), resources, depth+1) }) {
			l.cut = true
		}
	}
}

// errFull ends a page when the textWriter is full.
var errFull = errors.New("parse: enough text")

// textWriter collects text. page.write bounds it by maxRawText bytes, with what goes
// between two texts. It reads places, not only
// operators, because many programs give each word or each letter a place of its own
// and write no space.
type textWriter struct {
	strings.Builder
	full bool
	gap  string  // Goes before the next text, whatever its place.
	x, y float64 // The end of the last text.
}

// before is what separates the text so far from text that starts at x on the line y,
// in letters of height em.
func (w *textWriter) before(x, y, em float64) string {
	switch {
	case w.Len() == 0:
		return ""
	case w.gap != "":
		return w.gap
	case math.Abs(y-w.y) > lineGap*em:
		return "\n"
	case x-w.x > wordGap*em || x-w.x < -backGap*em:
		return " "
	}
	return ""
}

// add writes gap and then text, which ends at end on the line y. Without text, it
// writes nothing.
func (w *textWriter) add(gap, text string, end, y float64) {
	if text == "" {
		return
	}
	w.WriteString(gap)
	w.WriteString(text)
	w.gap, w.x, w.y = "", end, y
}

// write adds the text of p. It reads the operators itself, because the parser's own
// GetPlainText takes no page with more than one content stream and joins words.
func (p page) write(w *textWriter) {
	streams := []lib.Value{p.contents}
	if p.contents.Kind() == lib.Array {
		streams = streams[:0]
		for i := range p.contents.Len() {
			streams = append(streams, p.contents.Index(i))
		}
	}
	var (
		fonts = map[string]*font{}
		f     = newFont(lib.Value{})
		// The font size, the line height, and what goes after each letter and word.
		size, leading, letter, word = 1.0, 0.0, 0.0, 0.0
		// The start of the line and the scale of the text matrix, and the way from
		// that start.
		x, y, sx, sy, pen = 0.0, 0.0, 1.0, 1.0, 0.0
	)
	move := func(right, down float64) { x, y, pen = x+right*sx, y+down*sy, 0 }
	show := func(raw string) {
		em := math.Abs(size * sy)
		gap := w.before(x+pen*sx, y, em)
		text, codes, width, whole := f.decode(raw, maxRawText-w.Len()-len(gap))
		pen += width*size + float64(codes)*letter + float64(strings.Count(raw, " "))*word
		w.add(gap, text, x+pen*sx, y)
		if !whole {
			w.full = true
			panic(errFull)
		}
	}
	for _, s := range streams {
		if s.Kind() != lib.Stream {
			continue // An empty page has no stream.
		}
		lib.Interpret(s, func(stack *lib.Stack, op string) {
			args := make([]lib.Value, stack.Len())
			for i := len(args) - 1; i >= 0; i-- {
				args[i] = stack.Pop()
			}
			arg := func(i int) lib.Value {
				if i < len(args) {
					return args[i]
				}
				return lib.Value{}
			}
			switch op {
			case "BT":
				x, y, sx, sy, pen = 0, 0, 1, 1, 0
			case "cm":
				w.gap = cmp.Or(w.gap, "\n") // The places before and after do not compare.
			case "Tf":
				name := arg(0).Name()
				if f = fonts[name]; f == nil {
					f = newFont(p.resources.Key("Font").Key(name))
					fonts[name] = f
				}
				size = arg(1).Float64()
			case "TL":
				leading = arg(0).Float64()
			case "Tc":
				letter = arg(0).Float64()
			case "Tw":
				word = arg(0).Float64()
			case "Td":
				move(arg(0).Float64(), arg(1).Float64())
			case "TD":
				leading = -arg(1).Float64()
				move(arg(0).Float64(), arg(1).Float64())
			case "Tm":
				sx, sy, x, y, pen = arg(0).Float64(), arg(3).Float64(), arg(4).Float64(), arg(5).Float64(), 0
			case "T*":
				move(0, -leading)
			case "Tj":
				show(arg(0).RawString())
			case "'":
				move(0, -leading)
				show(arg(0).RawString())
			case "\"":
				word, letter = arg(0).Float64(), arg(1).Float64()
				move(0, -leading)
				show(arg(2).RawString())
			case "TJ":
				for i := range arg(0).Len() {
					switch part := arg(0).Index(i); part.Kind() {
					case lib.String:
						show(part.RawString())
					case lib.Integer, lib.Real:
						pen -= part.Float64() / 1000 * size
					}
				}
			}
		})
	}
}
