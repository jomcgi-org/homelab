package pdf_test

import (
	"bytes"
	"compress/zlib"
	"crypto/md5"
	"crypto/rc4"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode/utf16"
)

// file makes a PDF of objects, whose numbers start at 1. The first one is the root.
func file(trailer string, objects ...string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	var at []int
	for i, o := range objects {
		at = append(at, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	start := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, offset := range at {
		fmt.Fprintf(&b, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R %s >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, trailer, start)
	return b.Bytes()
}

func stream(dict, data string) string {
	return fmt.Sprintf("<< /Length %d %s >>\nstream\n%s\nendstream", len(data), dict, data)
}

func deflate(data string) string {
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	_, _ = w.Write([]byte(data))
	_ = w.Close()
	return b.String()
}

func utf16Hex(text string) string {
	var b strings.Builder
	for _, u := range utf16.Encode([]rune(text)) {
		fmt.Fprintf(&b, "%04X", u)
	}
	return b.String()
}

// pages makes a PDF with a title and one line of text on each page.
func pages(title string, texts ...string) []byte {
	return withTrailer("", title, texts...)
}

func withTrailer(trailer, title string, texts ...string) []byte {
	const first = 5 // The object of the first page. Each page has three objects.
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>", "",
		"<< /Title <FEFF" + utf16Hex(title) + "> >>", "<< /Unused true >>",
	}
	var kids strings.Builder
	for i, text := range texts {
		at := first + 3*i
		fmt.Fprintf(&kids, "%d 0 R ", at)
		// The font gives each character of the text a code of its own, from 1.
		var codes, table strings.Builder
		for j, r := range []rune(text) {
			fmt.Fprintf(&codes, "%02X", j+1)
			fmt.Fprintf(&table, "<%02X> <%s>\n", j+1, utf16Hex(string(r)))
		}
		objects = append(objects,
			fmt.Sprintf("<< /Type /Page /Parent 2 0 R /Contents %d 0 R /Resources << /Font << /F1 << /Type /Font /Subtype /Type1 /BaseFont /Helvetica /ToUnicode %d 0 R >> >> >> >>", at+1, at+2),
			stream("", "BT /F1 12 Tf 72 700 Td <"+codes.String()+"> Tj ET"),
			stream("/Filter /FlateDecode", deflate("beginbfchar\n"+table.String()+"endbfchar")))
	}
	objects[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", kids.String(), len(texts))
	return file("/Info 3 0 R "+trailer, objects...)
}

// encrypted makes a PDF whose encryption dictionary is good for the empty password.
func encrypted(text string) []byte {
	pad, _ := hex.DecodeString("28BF4E5E4E758A4164004E56FFFA01082E2E00B6D0683E802F0CA9FE6453697A")
	owner, id := strings.Repeat("o", 32), strings.Repeat("i", 16)
	sum := md5.Sum([]byte(string(pad) + owner + "\xfc\xff\xff\xff" + id))
	c, _ := rc4.NewCipher(sum[:5])
	user := make([]byte, len(pad))
	c.XORKeyStream(user, pad)
	return withTrailer(fmt.Sprintf("/ID [<%x> <%x>] /Encrypt << /Filter /Standard /V 1 /R 2 /O <%x> /U <%x> /P -4 >>", id, id, owner, user), "", text)
}

// The next ones are hostile.

// endless makes the parser follow a chain of tables that is a ring.
func endless() []byte {
	data := pages("", "x")
	at := bytes.LastIndex(data, []byte("\nxref\n")) + 1
	return bytes.Replace(data, []byte("/Info"), fmt.Appendf(nil, "/Prev %d /Info", at), 1)
}

// hungry claims a table with two thousand million objects.
func hungry() []byte {
	head := "%PDF-1.5\n"
	return fmt.Appendf(nil, "%s1 0 obj\n%s\nendobj\nstartxref\n%d\n%%%%EOF\n", head,
		stream("/Type /XRef /Size 2147483647 /W [1 2 1] /Root 1 0 R", "\x00\x00\x00\x00"), len(head))
}

// bomb has a page that is one string of 192 MiB.
func bomb() []byte {
	return file("", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>", "<< /Type /Page /Contents 4 0 R >>",
		stream("/Filter /FlateDecode", deflate("BT ("+strings.Repeat("a", 192<<20))))
}

// loop has a page tree that holds itself.
func loop() []byte {
	return file("", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [2 0 R 2 0 R] /Count 2 >>")
}
