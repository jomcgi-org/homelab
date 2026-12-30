package parse

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	lib "github.com/dslipak/pdf"
)

// document is a PDF of objects, whose numbers start at 1. The first one is the root.
func document(objects ...string) []byte {
	var b strings.Builder
	var at []int
	b.WriteString("%PDF-1.7\n")
	for i, o := range objects {
		at = append(at, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	start := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, offset := range at {
		fmt.Fprintf(&b, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF", len(objects)+1, start)
	return []byte(b.String())
}

func stream(data string) string {
	return fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(data), data)
}

// object is the PDF object that source spells. It may name the others, from 2.
func object(t *testing.T, source string, others ...string) lib.Value {
	t.Helper()
	data := document(append([]string{"<< /V " + source + " >>"}, others...)...)
	r, err := lib.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	return r.Trailer().Key("Root").Key("V")
}

// invariant: HOME-2799-7
func TestAllFormsOfAWidthTableShareOneLimit(t *testing.T) {
	list := func(first, n int) string { return fmt.Sprintf("%d [%s] ", first, strings.Repeat("7 ", n)) }
	for name, c := range map[string]struct {
		table string
		want  int
	}{
		"both forms":           {list(0, 3) + "10 12 7", 6},
		"a long list":          {list(0, maxCodes+9), maxCodes},
		"many lists":           {list(0, maxCodes/2) + list(maxCodes, maxCodes/2) + list(3*maxCodes, 99), maxCodes},
		"a long range":         {"0 2000000000 7", maxCodes},
		"many ranges":          {"0 39999 7 100000 139999 7 200000 239999 7", maxCodes},
		"a range, then a list": {fmt.Sprintf("0 %d 7 ", maxCodes-3) + list(maxCodes, 99), maxCodes},
		"a list, then a range": {list(0, maxCodes-2) + "100000 2000000000 7", maxCodes},
		"the same codes":       {strings.Repeat("0 32767 7 ", 2) + "100000 100009 7", maxCodes / 2},
	} {
		f := &font{bytes: 2, widths: map[int]float64{}}
		f.readWidths(object(t, "<< /W ["+c.table+"] >>"))
		if len(f.widths) != c.want || f.widths[0] != 7 {
			t.Errorf("%s: %d widths, want %d", name, len(f.widths), c.want)
		}
	}
}

// invariant: HOME-2799-7
func TestDecodeStopsWhenItsRoomIsFull(t *testing.T) {
	f := newFont(lib.Value{})
	f.unicode = map[string]string{"b": strings.Repeat("é", 500)}
	for name, c := range map[string]struct {
		raw   string
		room  int
		want  string
		codes int
		whole bool
	}{
		"fits":              {"aaa", 3, "aaa", 3, true},
		"one too many":      {"aaaa", 3, "aaa", 4, false},
		"no room":           {"a", 0, "", 1, false},
		"less than no room": {"a", -2, "", 1, false},
		"nothing":           {"", 0, "", 0, true},
		"a long code":       {"abb", 1500, "a" + f.unicode["b"], 3, false},
		"a huge string":     {strings.Repeat("b", 1<<22), 2500, strings.Repeat("é", 1000), 3, false},
	} {
		text, codes, _, whole := f.decode(c.raw, c.room)
		if text != c.want || codes != c.codes || whole != c.whole {
			t.Errorf("%s: %d bytes of %d codes, %t", name, len(text), codes, whole)
		}
	}
}

// What goes between two texts counts in the limit too.
func TestATextWriterCountsItsSeparators(t *testing.T) {
	for name, c := range map[string]struct {
		room      int
		gap, text string
		want      string
		full      bool
	}{
		"a line fits":            {3, "", "0 -20 Td (bb) Tj", "\nbb", false},
		"one too many":           {2, "", "0 -20 Td (bb) Tj", "\nb", true},
		"room for the line only": {1, "", "0 -20 Td (bb) Tj", "", true},
		"no room":                {0, "", "0 -20 Td (bb) Tj", "", true},
		"a page fits":            {3, "\n\n", "(b) Tj", "\n\nb", false},
		"half of the page mark":  {1, "\n\n", "(b) Tj", "", true},
		"no text":                {0, "", "0 -20 Td () Tj", "", false},
	} {
		var w textWriter
		start := strings.Repeat("a", maxRawText-c.room)
		w.add("", start, 0, 0)
		w.gap = c.gap
		contents := object(t, "2 0 R", stream("BT "+c.text+" ET"))
		if contents.Kind() != lib.Stream {
			t.Fatalf("%s: the contents are no stream", name)
		}
		try(func() { page{contents: contents}.write(&w) })
		if got := strings.TrimPrefix(w.String(), start); got != c.want || w.full != c.full || w.Len() > maxRawText {
			t.Errorf("%s: %d bytes, the end %q, full %t", name, w.Len(), got[:min(len(got), 9)], w.full)
		}
	}
}

// A page whose one string is over the limit keeps the start of it.
func TestAFullTextWriterKeepsTheStart(t *testing.T) {
	doc, err := Extract(document(
		"<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R 3 0 R] /Count 2 >>", "<< /Type /Page /Contents 4 0 R >>",
		stream("BT ("+strings.Repeat("a", maxRawText+5)+") Tj ET")))
	if err != nil || !doc.Truncated || doc.PagesRead != 1 || doc.Pages != 2 || strings.Trim(doc.Text, "a") != "" || len(doc.Text) != 32<<10 {
		t.Errorf("%d bytes, %d of %d pages, %t, %v", len(doc.Text), doc.PagesRead, doc.Pages, doc.Truncated, err)
	}
}
