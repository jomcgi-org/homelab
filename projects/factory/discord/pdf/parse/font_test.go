package parse

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	lib "github.com/dslipak/pdf"
)

// object is the PDF object that source spells.
func object(t *testing.T, source string) lib.Value {
	t.Helper()
	head := "%PDF-1.7\n1 0 obj\n"
	body := head + "<< /V " + source + " >>\nendobj\n"
	data := fmt.Sprintf("%sxref\n0 2\n0000000000 65535 f \n%010d 00000 n \ntrailer\n<< /Size 2 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF",
		body, strings.Index(head, "1 0 obj"), len(body))
	r, err := lib.NewReader(bytes.NewReader([]byte(data)), int64(len(data)))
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

// A page whose one string is over the limit keeps the start of it.
func TestAFullTextWriterKeepsTheStart(t *testing.T) {
	content := "BT (" + strings.Repeat("a", maxRawText+5) + ") Tj ET"
	head := "%PDF-1.7\n"
	var b strings.Builder
	var at []int
	b.WriteString(head)
	for i, o := range []string{
		"<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R 3 0 R] /Count 2 >>", "<< /Type /Page /Contents 4 0 R >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content),
	} {
		at = append(at, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	start := b.Len()
	b.WriteString("xref\n0 5\n0000000000 65535 f \n")
	for _, offset := range at {
		fmt.Fprintf(&b, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size 5 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF", start)
	doc, err := Extract([]byte(b.String()))
	if err != nil || !doc.Truncated || doc.PagesRead != 1 || doc.Pages != 2 || strings.Trim(doc.Text, "a") != "" || len(doc.Text) != 32<<10 {
		t.Errorf("%d bytes, %d of %d pages, %t, %v", len(doc.Text), doc.PagesRead, doc.Pages, doc.Truncated, err)
	}
}
