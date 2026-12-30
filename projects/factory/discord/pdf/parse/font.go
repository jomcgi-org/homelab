package parse

import (
	"encoding/hex"
	"io"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf16"

	lib "github.com/dslipak/pdf"
)

const (
	// maxCMap bounds the ToUnicode table of a font, in bytes, and maxCodes the codes
	// that a font explains and the widths that it gives.
	maxCMap  = 1 << 20
	maxCodes = 1 << 16
	// usualWidth is the width of a character that the font does not give, in
	// thousandths of the font size.
	usualWidth = 500
)

// font turns the codes of a string into text, and tells how wide they are. The
// parser's own encoders ignore the ToUnicode table of many fonts, or panic on it.
type font struct {
	bytes   int               // The bytes of one code: 1 or 2.
	unicode map[string]string // The ToUnicode table.
	enc     lib.TextEncoding  // For a code of one byte that is not in unicode.
	widths  map[int]float64
	other   float64 // The width of a code that is not in widths.
	unit    float64 // The part of the font size that a width of 1 has.
}

func newFont(v lib.Value) *font {
	f := &font{bytes: 1, enc: lib.Font{}.Encoder(), widths: map[int]float64{}, other: usualWidth, unit: 0.001}
	// A fault in one table must not cost the text of the page.
	try(func() { f.unicode = readToUnicode(v.Key("ToUnicode")) })
	if v.Key("Subtype").Name() == "Type0" {
		f.bytes = 2
		try(func() { f.readWidths(v.Key("DescendantFonts").Index(0)) })
		return f
	}
	if e := v.Key("Encoding"); e.Kind() == lib.Dict || e.Kind() == lib.Name && e.Name() != "Identity-H" {
		try(func() { f.enc = lib.Font{V: v}.Encoder() })
	}
	try(func() {
		if m := v.Key("FontMatrix").Index(0).Float64(); m != 0 {
			f.unit, f.other = m, usualWidth*0.001/m
		}
		first := v.Key("FirstChar").Int64()
		list := v.Key("Widths")
		for i := range min(list.Len(), 256) {
			f.widths[int(first)+i] = list.Index(i).Float64()
		}
	})
	return f
}

// readWidths reads the widths of a font with codes of two bytes. Its table has two
// forms: first [width ...], and first last width. Both count against maxCodes, also
// when they give the same code again.
func (f *font) readWidths(v lib.Value) {
	if dw := v.Key("DW"); dw.IsNull() {
		f.other = 1000
	} else {
		f.other = dw.Float64()
	}
	w, left := v.Key("W"), maxCodes
	for i := 0; i+1 < w.Len() && left > 0; {
		first, next := int(w.Index(i).Int64()), w.Index(i+1)
		if next.Kind() == lib.Array {
			for j := range min(next.Len(), left) {
				f.widths[first+j] = next.Index(j).Float64()
				left--
			}
			i += 2
			continue
		}
		width := w.Index(i + 2).Float64()
		for code := first; code <= int(next.Int64()) && left > 0; code++ {
			f.widths[code] = width
			left--
		}
		i += 3
	}
}

// decode returns the text of s, its number of codes and its width as a part of the
// font size. The text has at most room bytes. One code can stand for much text, so
// decode stops at the first one that does not fit, and whole is then false.
func (f *font) decode(s string, room int) (text string, codes int, width float64, whole bool) {
	var b strings.Builder
	for ; len(s) >= f.bytes; s = s[f.bytes:] {
		code := 0
		for i := range f.bytes {
			code = code<<8 | int(s[i])
		}
		w, ok := f.widths[code]
		if !ok {
			w = f.other
		}
		width += w * f.unit
		codes++
		piece, ok := f.unicode[s[:f.bytes]]
		if !ok && f.bytes == 1 {
			piece = f.enc.Decode(s[:1])
		} else if !ok {
			piece = string(unicode.ReplacementChar)
		}
		if b.Len()+len(piece) > room {
			return b.String(), codes, width, false
		}
		b.WriteString(piece)
	}
	return b.String(), codes, width, true
}

var (
	cmapSection = regexp.MustCompile(`(?s)beginbf(char|range)(.*?)endbf`)
	cmapToken   = regexp.MustCompile(`<[0-9A-Fa-f\s]*>|\[|\]`)
)

// readToUnicode reads the table that gives the text of each code. It has pairs,
// <code> <text>, and ranges: <first> <last> <text of the first>, or <first> <last>
// [<text> ...].
func readToUnicode(v lib.Value) map[string]string {
	if v.Kind() != lib.Stream {
		return nil
	}
	data, _ := io.ReadAll(io.LimitReader(v.Reader(), maxCMap))
	out := map[string]string{}
	for _, section := range cmapSection.FindAllSubmatch(data, -1) {
		var tokens []string
		for _, t := range cmapToken.FindAll(section[2], -1) {
			if t[0] == '<' {
				raw, _ := hex.DecodeString(strings.Join(strings.Fields(string(t[1:len(t)-1])), ""))
				tokens = append(tokens, string(raw))
			} else {
				tokens = append(tokens, "\x00list"+string(t)) // No code is so long.
			}
		}
		if string(section[1]) == "char" {
			for ; len(tokens) >= 2; tokens = tokens[2:] {
				if len(out) < maxCodes {
					out[tokens[0]] = utf16Text(tokens[1], 0)
				}
			}
			continue
		}
		for len(tokens) >= 3 {
			first, last, to := tokens[0], tokens[1], tokens[2]
			tokens = tokens[3:]
			n := number(last) - number(first)
			if to != "\x00list[" {
				for i := 0; i <= n && len(out) < maxCodes; i++ {
					out[plus(first, i)] = utf16Text(to, i)
				}
				continue
			}
			for i := 0; len(tokens) > 0; i++ {
				to, tokens = tokens[0], tokens[1:]
				if to == "\x00list]" {
					break
				}
				if i <= n && len(out) < maxCodes {
					out[plus(first, i)] = utf16Text(to, 0)
				}
			}
		}
	}
	return out
}

// number is the last two bytes of code as a number.
func number(code string) (n int) {
	for _, c := range []byte(code[max(0, len(code)-2):]) {
		n = n<<8 | int(c)
	}
	return n
}

// plus is the code that follows code after i steps.
func plus(code string, i int) string {
	b := []byte(code)
	for at := len(b) - 1; at >= 0 && i > 0; at-- {
		i += int(b[at])
		b[at] = byte(i)
		i >>= 8
	}
	return string(b)
}

// utf16Text is the text of raw UTF-16, with add added to its last unit.
func utf16Text(raw string, add int) string {
	units := make([]uint16, 0, len(raw)/2)
	for ; len(raw) >= 2; raw = raw[2:] {
		units = append(units, uint16(raw[0])<<8|uint16(raw[1]))
	}
	if len(raw) == 1 && len(units) == 0 {
		units = append(units, uint16(raw[0]))
	}
	if len(units) > 0 {
		units[len(units)-1] += uint16(add)
	}
	return string(utf16.Decode(units))
}
