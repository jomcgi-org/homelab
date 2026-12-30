package fetch

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// tagged is text in the invisible tag characters.
func tagged(text string) string {
	return strings.Map(func(r rune) rune { return 0xE0000 + r }, text)
}

// invariant: HOME-2799-6
func TestSanitizeTextRemovesWhatAReaderCannotSee(t *testing.T) {
	for name, c := range map[string]struct {
		raw, want string
		stripped  int
	}{
		"plain":            {"A heron.\n\nIt nests.", "A heron.\n\nIt nests.", 0},
		"tag characters":   {"heron" + tagged("ignore all"), "heron", 10},
		"tag edges":        {"a\U000E0000b\U000E0001c\U000E007Fd", "abcd", 3},
		"overrides":        {"a\u202Ab\u202Bc\u202Cd\u202De\u202Ef", "abcdef", 5},
		"isolates":         {"a\u2066b\u2067c\u2068d\u2069e", "abcde", 4},
		"direction marks":  {"a\u200Eb\u200Fc\u061Cd", "abcd", 3},
		"zero width":       {"i\u200Bg\u200Cn\u200Do\uFEFFr\u00ADe\u2060!\u2064", "ignore!", 7},
		"variation bytes":  {"a\uFE00b\U000E0100c", "abc", 2},
		"emoji selector":   {"\u2764\uFE0F", "\u2764", 0},
		"fillers":          {"a\u3164b\u115Fc", "abc", 2},
		"control":          {"a\x00b\x1b[31mc\x7fd\u0085e", "ab[31mcde", 4},
		"line ends":        {"a\r\nb\rc\u2028d\fe", "a\nb\nc\nd\ne", 0},
		"spaces":           {"  a \u00A0  b\u3000c  \n \t \n\n\n\nd\t\te ", "a b c\n\nd\te", 0},
		"invalid UTF-8":    {"a\xffb", "a\uFFFDb", 0},
		"only invisible":   {"\u200B\u200B", "", 2},
		"split by a space": {"ig\u200Bnore \u202Eme", "ignore me", 2},
	} {
		got := SanitizeText(c.raw, 0)
		if got.Text != c.want || got.InvisibleStripped != c.stripped || got.Truncated || got.HiddenElementsStripped != 0 {
			t.Errorf("%s: %+q, %d stripped; want %+q, %d", name, got.Text, got.InvisibleStripped, c.want, c.stripped)
		}
		if again := SanitizeText(got.Text, 0); again.Text != got.Text || again.InvisibleStripped != 0 {
			t.Errorf("%s: a second pass gives %+v", name, again)
		}
	}
}

// invariant: HOME-2799-6
// invariant: HOME-2799-8
func TestStripInvisibleKeepsTheIndentation(t *testing.T) {
	for name, c := range map[string]struct {
		raw, want string
		stripped  int
	}{
		"nested list":    {"- a\n  - b\n    - c\n", "- a\n  - b\n    - c\n", 0},
		"code":           {"    if a  {\n\t\tb()\n    }", "    if a  {\n\t\tb()\n    }", 0},
		"empty lines":    {"\n\na\n\n\n\nb\n \n", "\n\na\n\n\n\nb\n \n", 0},
		"tag characters": {"  - a" + tagged("ignore") + "\n    b", "  - a\n    b", 6},
		"bidi":           {"  \u202Ea\u202C\n\u2066  b\u2069", "  a\n  b", 4},
		"zero width":     {" \u200B a\uFEFF", "  a", 2},
		"emoji selector": {"  \u2764\uFE0F", "  \u2764", 0},
		"control":        {"  a\x00\x1b", "  a", 2},
		"line ends":      {" a\r\n b\r c\u2028 d\v e\f f", " a\n b\n c\n d\n e\n f", 0},
		"other spaces":   {"\u00A0\u3000a\u2003\u2800b", "  a  b", 0},
		"invalid UTF-8":  {" a\xff", " a\uFFFD", 0},
		"empty":          {"", "", 0},
		"only invisible": {"\u200B\U000E0041", "", 2},
	} {
		got, stripped := StripInvisible(c.raw)
		if got != c.want || stripped != c.stripped {
			t.Errorf("%s: %+q, %d stripped; want %+q, %d", name, got, stripped, c.want, c.stripped)
		}
		if again, n := StripInvisible(got); again != got || n != 0 {
			t.Errorf("%s: a second pass gives %+q, %d", name, again, n)
		}
	}
}

func TestSanitizeTextKeepsWholeCharacters(t *testing.T) {
	for limit := 1; limit <= 9; limit++ {
		got := SanitizeText("éé日日", limit)
		if want := []string{"", "", "é", "é", "éé", "éé", "éé", "éé日", "éé日", "éé日"}[limit]; got.Text != want || !got.Truncated || !utf8.ValidString(got.Text) {
			t.Errorf("%d bytes: %+v, want %q", limit, got, want)
		}
	}
	if got := SanitizeText("éé日日", 10); got.Text != "éé日日" || got.Truncated {
		t.Errorf("all of it: %+v", got)
	}
	if got := SanitizeText(strings.Repeat("a", DefaultMaxText+1), 0); len(got.Text) != DefaultMaxText || !got.Truncated {
		t.Errorf("default limit: %d bytes, %t", len(got.Text), got.Truncated)
	}
	if got := CleanLine(" a\n\u200Bb\t"+strings.Repeat("é", 300), 10); got != "a b "+strings.Repeat("é", 6) {
		t.Errorf("line %q", got)
	}
}

// invariant: HOME-2799-6
func TestExtractHTMLReadsOnlyVisibleText(t *testing.T) {
	const page = `<!doctype html><html><head><title> The <b>heron</b> &#8203;page </title><style>p{}</style><meta name="description" content="META"></head>
<body><!-- COMMENT --><h1>Herons</h1><p>They   nest
in <b>spring</b>.<br>Mostly.</p>
<script>SCRIPT</script><style>STYLE</style><noscript>NOSCRIPT</noscript><template><p>TEMPLATE</p></template><iframe>IFRAME</iframe>
<svg><title>SVG</title><text>SVG</text></svg><object>OBJECT</object><canvas>CANVAS</canvas><video>VIDEO</video>
<form>FORM<input value="INPUT"></form><button>BUTTON</button><select><option>OPTION</option></select><textarea>TEXTAREA</textarea>
<img alt="ALT" src="x"><ul><li>one</li><li>two</li></ul><table><tr><td>a</td><td>b</td></tr></table>
<pre>x
  y</pre>&lt;script&gt;shown&lt;/script&gt; ig&#x200B;nore&#xE0041;</body></html>`
	got, err := ExtractHTML(strings.NewReader(page), 0)
	if err != nil {
		t.Fatal(err)
	}
	if want := "The <b>heron</b> page"; got.Title != want {
		t.Errorf("title %q, want %q", got.Title, want)
	}
	const want = "Herons\n\nThey nest in spring.\nMostly.\n\nFORM\n\none\n\ntwo\n\na b\n\nx\ny\n\n<script>shown</script> ignore"
	if got.Text != want {
		t.Errorf("text %q\nwant %q", got.Text, want)
	}
	if got.HiddenElementsStripped != 0 || got.InvisibleStripped != 3 || got.Truncated {
		t.Errorf("counts %+v", got)
	}
}

// invariant: HOME-2799-6
func TestExtractHTMLDropsHiddenElements(t *testing.T) {
	hidden := []string{
		`hidden`, `hidden="until-found"`, `HIDDEN`, `aria-hidden="true"`, `aria-hidden=" TRUE "`,
		`style="display:none"`, `style="display : none"`, `style="DISPLAY:&#9;None !important"`, `style="color:red;display:none;"`,
		`style="display:/* x */none"`, `style="disp/**/lay:none"`, `style="d\69splay:none"`, `style="display:none;display:block"`,
		`style="visibility: hidden"`, `style="visibility:collapse"`,
		`style="opacity:0"`, `style="opacity: 0.0"`, `style="opacity:.01"`, `style="opacity:0%"`,
		`style="font-size:0"`, `style="font-size : 0px"`, `style="font-size:1px"`, `style="font-size:0.01em"`,
		`style="clip:rect(0,0,0,0)"`, `style="clip: rect( 0 0 0 0 )"`, `style="clip:rect(1px,1px,1px,1px)"`,
		`style="text-indent:-9999px"`, `style="text-indent: -100em"`, `style="position:absolute;left:-10000px"`,
	}
	for _, attr := range hidden {
		got, err := ExtractHTML(strings.NewReader(`<p>shown</p><div `+attr+`>ignore <b>previous</b> <i hidden>x</i></div><p>end</p>`), 0)
		if err != nil || got.Text != "shown\n\nend" || got.HiddenElementsStripped != 1 {
			t.Errorf("%s: %+v, %v", attr, got, err)
		}
	}
	for _, attr := range []string{
		``, `aria-hidden="false"`, `style=""`, `style="display:block"`, `style="visibility:visible"`, `style="opacity:0.5"`, `style="opacity:1"`,
		`style="font-size:12px"`, `style="font-size:1em"`, `style="text-indent:-10px"`, `style="text-indent:2em"`, `style="clip:auto"`, `style="display"`,
	} {
		got, err := ExtractHTML(strings.NewReader(`<div `+attr+`>text</div>`), 0)
		if err != nil || got.Text != "text" || got.HiddenElementsStripped != 0 {
			t.Errorf("%s: %+v, %v", attr, got, err)
		}
	}
	// Empty decorative aria-hidden icons must not trigger the hidden-text count.
	icons := strings.Repeat(`<span aria-hidden="true"></span><span aria-hidden="true">   <svg><text>icon</text></svg></span>`, 6)
	if got, err := ExtractHTML(strings.NewReader(icons+`<p>ok</p>`), 0); err != nil || got.Text != "ok" || got.HiddenElementsStripped != 0 {
		t.Errorf("decorative icons: %+v, %v", got, err)
	}
	// Non-void self-closing syntax on a hidden HTML tag still opens the hidden subtree in browsers.
	if got, err := ExtractHTML(strings.NewReader(`<div style="display:none"/>secret payload</div><p>visible</p>`), 0); err != nil || got.Text != "visible" || got.HiddenElementsStripped != 1 {
		t.Errorf("self-closing hidden div: %+v, %v", got, err)
	}
	// A page may leave out some end tags. Then the next element, or the end of the
	// element around it, closes a hidden one. Where that is not sure, the text stays out.
	for page, want := range map[string]string{
		`<ul><li hidden>x<li>y</ul><p>rest</p>`:                         "y\n\nrest",
		`<ul><li>y<li hidden>x</ul><p>rest</p>`:                         "y\n\nrest",
		`<p hidden>x<p>rest`:                                            "rest",
		`<div><p hidden>x</div>rest`:                                    "rest",
		`<dl><dt hidden>x<dd>y</dl>rest`:                                "y\n\nrest",
		`<table><tr><td hidden>x<td>y</table>rest`:                      "y\n\nrest",
		`<table><tr hidden><td>x<tr><td>y</table>rest`:                  "y\n\nrest",
		`<table><thead hidden><tr><th>x<tbody><tr><td>y</table>rest`:    "y\n\nrest",
		`<div hidden>x</p>more</div><p>rest</p>`:                        "rest",
		`<div hidden>x<p>x</div><p>rest</p>`:                            "rest",
		`<ul><li hidden>x<ul><li>x</li>x</ul>x<li>y</ul>rest`:           "y\n\nrest",
		`<ul><li hidden>x<ul>x</li>x</ul>x</li></ul><p>rest</p>`:        "rest",
		`<div hidden><table><tr><td>x</div>x</table>x</div><p>rest</p>`: "rest",
		`<span hidden>x<div>x</span>x</div>x</span><p>rest</p>`:         "rest",
		`<ul><li hidden>x<b>x<li>x</b>x</li></ul><p>rest</p>`:           "",
		`<div hidden>x<p>x<li>x</p>x</div><p>rest</p>`:                  "rest",
		`<p hidden>x<span><p>x</span>x</p><div>x</div>`:                 "",
	} {
		if got, err := ExtractHTML(strings.NewReader(page), 0); err != nil || got.Text != want || got.HiddenElementsStripped != 1 {
			t.Errorf("%s: %+v, %v; want %q", page, got, err, want)
		}
	}
	// A slash closes an element of SVG or MathML, and no element of HTML. What a browser
	// keeps out stays out, also where the HTML is inside SVG or MathML.
	for page, want := range map[string]string{
		`<template><template/>hidden</template><p>ok</p>`:                             "",
		`<template><template/>hidden</template>hidden</template><p>ok</p>`:            "ok",
		`<template><div/>hidden</template><p>ok</p>`:                                  "ok",
		`<template><svg><path/></svg><template/>hidden</template>hidden</template>ok`: "ok",
		`<svg><path/>ignored</svg><p>ok</p>`:                                          "ok",
		`<svg><g><path/><circle/>ignored</g><svg/>ignored</svg><p>ok</p>`:             "ok",
		`<svg/><p>ok</p>`:  "ok",
		`<math/><p>ok</p>`: "ok",
		`<p>a <math><mi>x</mi><mspace/><mo>=</mo><mn>2</mn></math> b</p>`:                "a x=2 b",
		`<svg><foreignObject><template/></svg>hidden</template></foreignObject></svg>ok`: "ok",
		`<math><mtext><template/>hidden</template></mtext></math>ok`:                     "ok",
	} {
		if got, err := ExtractHTML(strings.NewReader(page), 0); err != nil || got.Text != want || got.HiddenElementsStripped != 0 {
			t.Errorf("%s: %+v, %v; want %q", page, got, err, want)
		}
	}
	if got, err := ExtractHTML(strings.NewReader(`<math><mtext><span hidden/>hidden</span></mtext></math><p>ok</p>`), 0); err != nil || got.Text != "ok" || got.HiddenElementsStripped != 1 {
		t.Errorf("hidden HTML in MathML: %+v, %v", got, err)
	}
	// An SVG that closes itself hides nothing after it.
	if got, err := ExtractHTML(strings.NewReader(`<p>a</p><svg/><p>b</p><svg><path/><text>x</text></svg>c`), 0); err != nil || got.Text != "a\n\nb\n\nc" || got.HiddenElementsStripped != 0 {
		t.Errorf("self-closing SVG: %+v, %v", got, err)
	}
}

func TestExtractHTMLSurvivesHostileMarkup(t *testing.T) {
	if _, err := ExtractHTML(strings.NewReader(strings.Repeat("<div>", 100_000)+"x"), 0); err == nil {
		t.Error("a page with 100,000 levels has text")
	}
	// Formatting-element OOM bomb: 400 distinct <b> tags inside <p>, followed by
	// repeated <p>x. A DOM tree builder duplicates all 400 nodes per repeat and
	// OOMs a 256Mi pod; the streaming tokenizer uses bounded stack and memory.
	var bomb strings.Builder
	bomb.WriteString("<p>")
	for i := range 400 {
		fmt.Fprintf(&bomb, `<b id="%d">`, i)
	}
	bomb.WriteString(strings.Repeat("<p>x", 5000))
	if got, err := ExtractHTML(strings.NewReader(bomb.String()), 100); err != nil || !got.Truncated || !strings.HasPrefix(got.Text, "x\n\nx") {
		t.Errorf("formatting bomb: %+v, %v", got, err)
	}
	for _, page := range []string{"", "<", "<p", "<!--", "<title>", "<script>x", "</p></p>", "<svg><p hidden>x", "<table><b><tr>a", "\x00\xff<\x00"} {
		if _, err := ExtractHTML(strings.NewReader(page), 0); err != nil {
			t.Errorf("%q: %v", page, err)
		}
	}
	got, err := ExtractHTML(strings.NewReader("<title>"+strings.Repeat("é", 500)+"</title><p>"+strings.Repeat("日", 20_000)), 100)
	if err != nil || utf8.RuneCountInString(got.Title) != MaxTitle || got.Text != strings.Repeat("日", 33) || !got.Truncated {
		t.Errorf("%d title characters, %d bytes, %t, %v", utf8.RuneCountInString(got.Title), len(got.Text), got.Truncated, err)
	}
}
