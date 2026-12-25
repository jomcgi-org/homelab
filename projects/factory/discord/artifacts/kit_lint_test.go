package artifacts

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	kitLink   = `<link rel="stylesheet" href="https://artifact.jomcgi.dev/_lib/house-3.css" />`
	kitScript = `<script defer src="https://artifact.jomcgi.dev/_lib/house-3.js"></script>`
	claim     = `<figcaption class="claim">Rounds fell to 1.4 per PR</figcaption>`
	source    = `<p class="source">Source: factory delivery database</p>`
)

func kitPageWith(body string) string {
	return `<!doctype html><html lang="en"><head><title>Plain</title>` + kitLink + kitScript +
		`</head><body><main class="page">` + body + `</main></body></html>`
}

func lintPage(page string) []fault {
	faults, _ := lint(page)
	return faults
}

// lintHTML returns the warnings of LintWarn, for the tests of the old rules.
func lintHTML(page string) []string { return lintError(lintPage(page)).texts() }

func rulesOf(page string) []string { return lintError(lintPage(page)).rules() }

func oneFault(t *testing.T, page, rule string) string {
	t.Helper()
	faults := lintPage(page)
	if len(faults) != 1 || faults[0].rule != rule {
		t.Errorf("want only %s, got %q for %s", rule, faults, page)
		return ""
	}
	return faults[0].text
}

func TestEachRuleHasABadPageAndAGoodPage(t *testing.T) {
	kit, house2 := kitPageWith, func(body string) string { return housePage + body }
	same := func(page string) string { return page }
	for _, c := range []struct {
		rule      string
		page      func(string) string
		bad, good string
	}{
		{"house-link", same, `<p>Plain</p>`, `<link rel="stylesheet" href="/_lib/house-2.css"><p>Plain</p>`},
		{"house-link", same, `<link rel="preload" as="style" href="/_lib/house-3.css">`, `<link rel="stylesheet" href="/_lib/house-3.css">`},
		{"house-link", same, strings.Repeat("<div>", 600) + kitLink, kitLink + strings.Repeat("<div>", 400)},
		{"old-house", house2, `<script src="/_lib/house-1.js"></script>`, `<script src="/_lib/house-2.js"></script>`},
		{"emoji", house2, "<p>Done \U0001F680</p>", "<p>Done</p>"},
		{"own-palette", house2, `<style>:root{--bg:#000}</style>`, `<style>:root{--gap:4px}</style>`},
		{"own-colour", house2, `<p style="color:#fff">x</p>`, `<p style="color:var(--muted)">x</p>`},

		// E: the link of the kit is one that a browser applies.
		{"house-link", same, `<link rel="alternate stylesheet" href="/_lib/house-3.css">`, `<link rel=" Stylesheet " href="/_lib/house-3.css?v=1">`},
		{"house-link", same, `<link rel="stylesheet" media="print" href="/_lib/house-3.css">`, `<link rel="stylesheet" href="/_lib/house&#45;3.css">`},
		{"house-link", same, `<link rel="stylesheet" disabled href="/_lib/house-3.css">`, `<link rel="stylesheet" title="x" href="/_lib/house-3.css">`},
		{"house-link", same, `<template>` + kitLink + `</b></template>`, `<template></template>` + kitLink},
		{"unknown-class", same, `<link rel="stylesheet" href="/_lib/house&#45;3.css"><p class="tile">x</p>`, `<!-- ` + kitLink + ` --><link rel="stylesheet" href="/_lib/house-2.css"><p class="tile">x</p>`},

		// D: each way to a look.
		{"own-style", kit, `<style>p{margin:0}</style>`, `<p>&lt;style&gt;p{color:#fff}&lt;/style&gt;</p>`},
		{"own-style", kit, `<p style="margin:0">x</p>`, `<p data-style="margin:0">x</p>`},
		{"own-style", kit, `<link rel="stylesheet" href="/_lib/house-2.css">`, `<link rel="stylesheet" href="/_lib/house-3.css">`},
		{"own-style", kit, `<svg viewBox="0 0 9 9">` + strings.Repeat(`<path d="M0 0"/>`, 600) + `</svg>`, `<table class="table" data-chart="bars"></table>`},
		{"own-style", kit, `<math><mi>x</mi></math>`, `<p>x</p>`},
		{"own-style", kit, `<font>x</font>`, `<span>x</span>`},
		{"own-style", kit, `<center>x</center>`, `<div>x</div>`},
		{"own-style", kit, `<marquee>x</marquee>`, `<p>x</p>`},
		{"own-style", kit, `<blink>x</blink>`, `<strong>x</strong>`},
		{"own-style", kit, `<big>x</big>`, `<em>x</em>`},
		{"own-style", kit, `<tt>x</tt>`, `<code>x</code>`},
		{"own-style", kit, `<strike>x</strike>`, `<del>x</del>`},
		{"own-style", kit, `<basefont size="5">`, `<p>x</p>`},
		{"own-style", kit, `<table class="table"><tr><td align="right">1</td></tr></table>`, `<table class="table"><tr><td class="num">1</td></tr></table>`},
		{"own-style", kit, `<table class="table" width="90%"></table>`, `<img src="a.png" alt="A" width="90" height="40">`},
		{"own-style", kit, `<hr height="9">`, `<hr>`},
		{"own-style", kit, `<p VALIGN=top nowrap>x</p>`, `<p title="valign">x</p>`},

		// C: each way to a program.
		{"own-script", kit, `<script>go()</script>`, `<script src="/_lib/house-3.js"></script>`},
		{"own-script", kit, `<script type="application/json">{}</script>`, `<!-- <script>go()</script> -->`},
		{"own-script", kit, `<template><script>go()</script></template>`, `<template><p>x</p></template>`},
		{"own-script", kit, `<select><title><script>go()</script></title></select>`, `<select><option>A<option>B</select>`},
		{"own-script", kit, `<button class="btn" ONCLICK=go()>Go</button>`, `<button class="btn" data-on="1">Go</button>`},
		{"own-script", kit, `<iframe srcdoc="x"></iframe>`, `<p>&lt;iframe&gt;</p>`},
		{"own-script", kit, `<object data="x"></object>`, `<img src="x" alt="X">`},
		{"own-script", kit, `<embed src="x">`, `<img src="x" alt="X">`},
		{"own-script", kit, `<applet></applet>`, `<div></div>`},
		{"own-script", kit, `<portal src="x"></portal>`, `<a href="x">x</a>`},
		{"own-script", kit, `<frame src="x">`, `<a href="x">x</a>`},
		{"own-script", kit, `<noscript><style>p{margin:0}</style></noscript>`, `<p>x</p>`},
		{"own-script", kit, `<meta http-equiv="refresh" content="0;url=x">`, `<meta name="description" content="x">`},
		{"own-script", kit, `<base href="https://example.com/">`, `<a href="https://example.com/">x</a>`},
		{"own-script", kit, "<a href=' \x01Java\tScr&#10;ipt:go()'>x</a>", `<a href="https://example.com/javascript:">x</a>`},
		{"own-script", kit, `<form action="javascript:go()"></form>`, `<form action="/javascript"></form>`},
		{"own-script", kit, `<button formaction="javascript:go()">x</button>`, `<button value="javascript:go()">x</button>`},
		{"own-script", kit, `<a xlink:href="javascript:go()">x</a>`, `<a href="java script:go()">x</a>`},

		{"unknown-class", kit, `<p class="lede tile">x</p>`, `<p class="lede">x</p>`},

		// F: each figure, with or without the class.
		{"figure-claim", kit, `<figure class="figure">` + source + `</figure>`, `<figure class="figure">` + claim + source + `</figure>`},
		{"figure-claim", kit, `<figure class="figure"><figcaption class="claim">&nbsp;</figcaption>` + source + `</figure>`, `<figure class="figure" data-load="failed">` + source + `</figure>`},
		{"figure-claim", kit, `<figure>` + source + `</figure>`, `<figure>` + claim + source + `</figure>`},
		{"figure-claim", kit, `<figure data-load="">` + source + `</figure>`, `<figure data-load="empty">` + source + `</figure>`},
		{"figure-claim", kit, `<figure data-load="done">` + source + `</figure>`, `<figure data-load="loading">` + source + `</figure>`},
		{"figure-claim", kit, `<figure>` + source + `<figure>` + claim + source + `</figure></figure>`, `<figure>` + claim + source + `<figure>` + claim + source + `</figure></figure>`},
		{"figure-source", kit, `<figure class="figure">` + claim + `<table class="table"></table></figure>`, `<figure class="figure">` + claim + `<ol class="flow"></ol></figure>`},
		{"figure-source", kit, `<figure>` + claim + `<p class="source"><!-- later --></p></figure>`, `<figure>` + claim + `<div>` + source + `</div></figure>`},
		{"figure-source", kit, `<figure>` + claim + `<table><tr><td>1<tr><td>2</table></figure>`, `<figure>` + claim + `<table><tr><td>1<tr><td>2</table>` + source + `</figure>`},

		// B: a state and a step only.
		{"state-word", kit, `<span class="state" data-state="waiting">Waiting</span>`, `<ul class="rows"><li class="row" data-state="waiting"></li></ul>`},
		{"state-word", kit, `<span class="state" data-state="failed" aria-label="Failed"></span>`, `<span class="state">12 min old</span>`},
		{"state-word", kit, `<ol class="steps"><li data-state="late"><span class="step-state">Late</span></li></ol>`, `<ol><li data-state="late">x</li></ol>`},
		{"state-word", kit, `<ol class="steps"><li data-state="failed"><span class="step-state">Failed</span></li></ol>`, `<ol class="steps"><li data-state="now"><span class="step-state">Now</span></li></ol>`},
		{"state-word", kit, `<span class="state" data-state="done">Done</span>`, `<span class="state" data-state="shipped">Shipped</span>`},
		{"state-word", kit, `<span class="state" data-state="merge">Merge</span>`, `<span class="state" data-state="merging">Merging</span>`},
		{"state-word", kit, `<span class="state" data-state="cancelled">Cancelled</span>`, `<span class="state" data-state="stopped">Stopped</span>`},
		{"state-word", kit, `<ol class="steps"><li data-state="done"><h3>Build</h3></ol>`, `<ol class="steps"><li data-state="done"><h3>Build</h3><span class="step-state">Done</span></ol>`},
	} {
		oneFault(t, c.page(c.bad), c.rule)
		if faults := lintPage(c.page(c.good)); len(faults) != 0 {
			t.Errorf("%s: unexpected faults %q for %s", c.rule, faults, c.good)
		}
	}
}

func TestAKitFaultNamesWhatWasFound(t *testing.T) {
	text := oneFault(t, kitPageWith(`<figure class="figure">`+claim+source+`</figure><figure class="figure">`+source+`</figure>`), "figure-claim")
	if !strings.Contains(text, "(figure 2)") {
		t.Errorf("text %q", text)
	}
	text = oneFault(t, kitPageWith(`<p class="a b a c d e f">x</p>`), "unknown-class")
	if !strings.Contains(text, "classes: a, b, c, d, e.") {
		t.Errorf("text %q", text)
	}
	text = oneFault(t, kitPageWith(`<p class="state" data-state="`+strings.Repeat("x\n", 90)+`">x</p>`), "state-word")
	if strings.Contains(text, "\n") || len(text) > 600 {
		t.Errorf("text %q", text)
	}
}

// The kit has no icon library.
func TestTheEmojiTextOfAKitPageNamesNoIcon(t *testing.T) {
	if text := oneFault(t, kitPageWith("\U0001F680"), "emoji"); strings.Contains(text, "ucide") {
		t.Errorf("text %q", text)
	}
}

// The two colour rules do not read a kit page. Each place where they find a
// colour is a fault of another rule there.
func TestAKitPageHasNoPlaceForAColour(t *testing.T) {
	for part, rule := range map[string]string{
		`<style>:root{--bg:#000} p{color:#fff}</style>`:                         "own-style",
		`<p style="color:#fff">x</p>`:                                           "own-style",
		`<svg><rect fill="#fff"/></svg>`:                                        "own-style",
		`<table bgcolor="#ffffff"></table>`:                                     "own-style",
		`<p color="#ffffff">x</p>`:                                              "own-style",
		`<script type="application/json">{"mark":{"color":"#ffffff"}}</script>`: "own-script",
		"<pre class=\"mermaid\">\nstyle A fill:#ffffff\n</pre>":                 "unknown-class",
	} {
		if rules := rulesOf(housePage + part); len(rules) == 0 {
			t.Errorf("house-2: no colour fault for %s", part)
		}
		oneFault(t, kitPageWith(part), rule)
	}
	code := `<pre class="code">&lt;p style="color:#fff"&gt; fill="#ffffff" :root{--bg:#000}</pre>`
	if rules := rulesOf(kitPageWith(code)); len(rules) != 0 {
		t.Errorf("rules %q for a colour that is code", rules)
	}
}

// A browser shows the words of each part, or can show them, though the tags are
// in a wrong order. So the lint finds no fault in the content.
func TestTagsInAWrongOrderMakeNoFault(t *testing.T) {
	failed := `<span class="state" data-state="failed">`
	for _, body := range []string{
		`<figure><b><figcaption class="claim"></b>Words</figcaption>` + source + `</figure>`,
		`<figure><span><figcaption class="claim"></span>Words</figcaption>` + source + `</figure>`,
		`<figure><span><figure></span>` + source + `</figure>` + claim + source + `</figure>`,
		`<figure>` + source + `<table><tr><td><figure>` + claim + source + `<td></table>` + claim + `</figure>`,
		`<figure>` + source + `<table><tr><td><figure><td>` + claim + source,
		`<div><table><tr><td class="state" data-state="failed"></div>Failed</td></tr></table></div>`,
		`<div><td class="state" data-state="failed"></td></div>`,
		`<p class="state" data-state="failed"></body>Failed`,
		`<b>` + failed + `</b>Failed</span>`,
		`<ol class="steps"><li data-state="done"><b></li><span class="step-state">Done</span></b></ol>`,
		`<ul><li>` + failed + `<ul></li>Failed</ul></span></ul>`,
		`<template><figure></figure>` + failed + `</span></template>`,
		`</p></div></main>` + failed + `Failed</span>`,
	} {
		if rules := rulesOf(kitPageWith(body)); len(rules) != 0 {
			t.Errorf("rules %q for %s", rules, body)
		}
	}
}

// Each page has an element with no end tag where HTML makes that tag optional.
func TestAnOptionalEndTagHidesNoFault(t *testing.T) {
	failed := `<span class="state" data-state="failed"></span>`
	for _, before := range []string{
		`<p>x`,
		`<ul><li>x<li>x</ul>`,
		`<ul><li><p>x</ul>`,
		`<dl><dt>x<dd>x<dt>x<dd><p>x</dl>`,
		`<table><caption>x</caption><thead><tr><th>x<tbody><tr><td>x<td><p>x<tr><td>x</table>`,
		`<select><option>x<option>x</select>`,
	} {
		if rules := rulesOf(kitPageWith(before + "<div>" + failed + "</div>")); !slices.Equal(rules, []string{"state-word"}) {
			t.Errorf("rules %q after %s", rules, before)
		}
	}
}

// The page that follows the text of a fault has no such fault.
func TestAFaultTextShowsAGoodPage(t *testing.T) {
	example := func(text, pattern string) string {
		t.Helper()
		found := regexp.MustCompile(pattern).FindString(text)
		if found == "" {
			t.Errorf("no example in %q", text)
		}
		return found
	}
	for _, body := range []string{
		`<ol class="steps"><li data-state="done"><h3>Build</h3></li></ol>`,
		`<ol class="steps"><li data-state="done"><span class="state" data-state="shipped">Shipped</span></li></ol>`,
	} {
		text := oneFault(t, kitPageWith(body), "state-word")
		if step := example(text, `<li .*</li>`); len(rulesOf(kitPageWith(`<ol class="steps">`+step+`</ol>`))) != 0 || !strings.Contains(text, "values: done, next, now.") {
			t.Errorf("step: text %q", text)
		}
	}
	text := oneFault(t, kitPageWith(`<span class="state" data-state="failed"></span>`), "state-word")
	if state := example(text, `<span .*</span>`); len(rulesOf(kitPageWith(state))) != 0 || !strings.Contains(text, "values: blocked, failed, merged, merging, queued, review, running, shipped, stopped.") {
		t.Errorf("state: text %q", text)
	}
	for _, link := range []string{
		`<link rel="stylesheet" media="all" href="/_lib/house-3.css">`,
		`<link rel="stylesheet" disabled href="/_lib/house-3.css">`,
		`<template>` + kitLink + `</template>`,
	} {
		text := oneFault(t, link, "house-link")
		if tag := example(text, `<link [^>]*>`); len(rulesOf(tag)) != 0 {
			t.Errorf("link: text %q", text)
		}
	}
}

func TestAHouseScriptWithTextIsAFault(t *testing.T) {
	const content = `<p style="margin:0">x</p><figure>` + source + `</figure>`
	open := `<script defer src="/_lib/house-3.js" />`
	for _, page := range []string{kitLink + open + content, open + kitLink + content} {
		if text := oneFault(t, page, "own-script"); !strings.Contains(text, "Close the house script with </script>") {
			t.Errorf("text %q", text)
		}
	}
	closed := kitLink + "<script defer src=\"/_lib/house-3.js\">\n</script>" + content
	if rules := rulesOf(closed); !slices.Equal(rules, []string{"own-style", "figure-claim"}) {
		t.Errorf("closed script: rules %q", rules)
	}
}

func TestATagWithTooManyAttributesEndsTheLint(t *testing.T) {
	tag := func(attributes int) string {
		page := housePage + "<p"
		for i := range attributes {
			page += fmt.Sprintf(" a%d", i)
		}
		return page + ">"
	}
	if rules := rulesOf(tag(maxAttrs)); len(rules) != 0 {
		t.Errorf("%d attributes: rules %q", maxAttrs, rules)
	}
	if text := oneFault(t, tag(maxAttrs+1)+kitLink, "house-link"); !strings.HasPrefix(text, "The lint cannot read the page") {
		t.Errorf("text %q", text)
	}
}

func TestAnAnswerHasABound(t *testing.T) {
	var names strings.Builder
	for i := range 2000 {
		fmt.Fprintf(&names, "/_lib/house-%s1.css ", strings.Repeat("0", i%1000))
	}
	for name, page := range map[string]string{
		"house names":  housePage + names.String(),
		"paint":        housePage + `<p fill="rgb(` + strings.Repeat("1", MaxBytes) + `)">`,
		"palette name": housePage + `<style>:root{--` + strings.Repeat("a", MaxBytes) + `-bg:#000}</style>`,
	} {
		faults := lintPage(page)
		if size := len(lintError(faults).Error()); len(faults) != 1 || size > maxAnswer {
			t.Errorf("%s: %d faults, %d bytes", name, len(faults), size)
		}
	}
	faults := bound(slices.Repeat([]fault{{"a", strings.Repeat("x", 5000)}}, 9))
	if texts := lintError(faults).texts(); len(texts) != 4 || len(strings.Join(texts, "")) > maxAnswer || !strings.HasPrefix(texts[3], "6 more faults are not shown") {
		t.Errorf("%d texts, the last is %q", len(texts), texts[len(texts)-1])
	}
}

func TestOnePageIsInTheLintAtATime(t *testing.T) {
	linting.Lock()
	done := make(chan struct{})
	go func() {
		lintPage(housePage)
		close(done)
	}()
	select {
	case <-done:
		t.Error("a second page was in the lint")
	case <-time.After(100 * time.Millisecond):
	}
	linting.Unlock()
	<-done
}

func TestADeepPage(t *testing.T) {
	deep := strings.Repeat("<div>", maxDepth+1)
	for _, page := range []string{kitLink + deep, deep + kitLink, deep + strings.Repeat("</div>", maxDepth+1) + kitLink} {
		if faults := lintPage(page); len(faults) != 1 || !strings.HasPrefix(faults[0].text, "The lint cannot read the page") {
			t.Errorf("faults %q", faults)
		}
	}
	if rules := rulesOf(housePage + deep); len(rules) != 0 {
		t.Errorf("house-2: rules %q", rules)
	}
	open := kitPageWith(strings.Repeat("<p>x<br><ul><li>x<li>x</ul><table><tr><td>x<tr><td>x</table>", maxDepth))
	if rules := rulesOf(open); len(rules) != 0 {
		t.Errorf("optional end tags: rules %q", rules)
	}
}

func TestAPanicIsAFault(t *testing.T) {
	faults := guard(func() []fault { panic("boom") })
	if len(faults) != 1 || !strings.HasPrefix(faults[0].text, "The lint cannot read the page") || strings.Contains(faults[0].text, "boom") {
		t.Errorf("faults %q", faults)
	}
}

func TestAPageOfHouse2GetsNoKitRule(t *testing.T) {
	page := housePage + `<!-- /_lib/house-3.css --><pre>&lt;link href="/_lib/house-3.css"&gt;</pre>
<script>go()</script><p class="tile" style="margin:0" onclick="go()">x</p><iframe></iframe><svg></svg>
<figure class="figure"></figure><span data-state="broken"></span>`
	if rules := rulesOf(page); len(rules) != 0 {
		t.Errorf("rules %q", rules)
	}
}

// KIT_PAGES has each page of the kit of this commit.
func TestThePagesOfTheKitHaveNoFault(t *testing.T) {
	paths := strings.Fields(os.Getenv("KIT_PAGES"))
	if len(paths) == 0 {
		t.Fatal("KIT_PAGES names no page; the BUILD file sets it")
	}
	for _, path := range paths {
		file, err := os.ReadFile(filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), path))
		if err != nil {
			t.Fatal(err)
		}
		page := strings.ReplaceAll(string(file), "/_lib/kit.", "/_lib/house-3.")
		if _, kit := lintKit(page); !kit {
			t.Errorf("%s does not link the kit", path)
		}
		for _, f := range lintPage(page) {
			t.Errorf("%s: %s: %s", path, f.rule, f.text)
		}
	}
}

func TestBlockStoresNoPageWithAFault(t *testing.T) {
	fake := &fakeS3{objects: map[string]stored{}}
	var calls atomic.Int32
	s3srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fake.ServeHTTP(w, r)
	}))
	t.Cleanup(s3srv.Close)
	client, err := NewS3(s3srv.URL, "garage", "bosun-artifacts", "GKtest", "secret")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&Handler{
		Store:    &Store{S3: client, BaseURL: artifactHost, Servers: map[string]bool{guild: true}, Lint: LintBlock, Limits: roomy},
		Verifier: fakeVerifier{},
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	t.Cleanup(srv.Close)
	put := func(path, content string) (string, map[string]any) {
		t.Helper()
		calls.Store(0)
		res := call(t, srv.URL, "put", map[string]any{"path": path, "content": content})
		return res["content"].([]any)[0].(map[string]any)["text"].(string), res
	}
	object := func(path string) string { return string(fake.objects[guild+"/"+channel+"/"+path].body) }

	good := kitPageWith(`<p class="lede">x</p>`)
	if _, res := put("a.html", good); res["isError"] != false || calls.Load() != 2 || object("a.html") != good {
		t.Fatalf("good page: %d calls, %v", calls.Load(), res)
	}

	bad := kitPageWith(`<style>:root{--bg:#000} p{color:#fff}</style><script>go()</script><p class="tile">` + "\U0001F680" +
		`</p><figure class="figure"></figure><p class="state" data-state="broken"></p><script src="/_lib/house-1.js"></script>`)
	faults := lintPage(bad)
	text, res := put("a.html", bad)
	if res["isError"] != true || res["structuredContent"] != nil || calls.Load() != 0 {
		t.Fatalf("bad page: %d calls, %v", calls.Load(), res)
	}
	if object("a.html") != good {
		t.Error("the file from before did not stay")
	}
	lines := strings.Split(text, "\n")
	if len(faults) != 8 || len(lines) != len(faults)+2 || lines[0] != "The page was not stored." ||
		lines[len(lines)-1] != "Fix the page and put it again." {
		t.Fatalf("%d faults, answer %q", len(faults), text)
	}
	for i, f := range faults {
		if lines[i+1] != f.rule+": "+f.text {
			t.Errorf("line %q, want fault %q", lines[i+1], f)
		}
	}

	// A fault of an old rule blocks too, and a file that is not HTML never does.
	if text, _ := put("b.html", housePage+"\U0001F680"); calls.Load() != 0 || !strings.Contains(text, "\nemoji: ") {
		t.Errorf("house-2 page with an emoji: %d calls, %q", calls.Load(), text)
	}
	if _, res := put("notes.md", "# Notes \U0001F680"); res["isError"] != false || calls.Load() != 2 {
		t.Errorf("markdown: %d calls, %v", calls.Load(), res)
	}
}

func TestParseLintMode(t *testing.T) {
	for value, want := range map[string]LintMode{"": LintWarn, "warn": LintWarn, "block": LintBlock} {
		if got, err := ParseLintMode(value); got != want || err != nil {
			t.Errorf("%q: %q, %v", value, got, err)
		}
	}
	for _, value := range []string{"Block", "off", " "} {
		if got, err := ParseLintMode(value); err == nil {
			t.Errorf("%q: %q and no error", value, got)
		}
	}
}

// fastest returns the shortest of a few runs, so another test on the runner
// does not fail a limit. It stops at the first run under the limit.
func fastest(limit time.Duration, run func()) time.Duration {
	best := time.Hour
	for n := 0; n < 20 && best > limit; n++ {
		start := time.Now()
		run()
		best = min(best, time.Since(start))
	}
	return best
}

func TestALargePageIsLintedInTime(t *testing.T) {
	const limit = 250 * time.Millisecond // Quadratic work costs seconds.
	fill := strings.Repeat("a word ", 6)
	css := strings.Repeat(".note { color: var(--muted); margin: 0 1rem; }\n", 200)
	spec := strings.Repeat(`{"k":"#123","n":1},`, 500) + `{"k":"a","n":2}`
	for name, page := range map[string]string{
		"house-2": housePage + "<style>" + css + `</style><pre class="mermaid">` + strings.Repeat("A --> B\n", 500) +
			`</pre><script type="application/json">{"data":{"values":[` + spec + `]},"mark":"bar"}</script>` +
			strings.Repeat(`<li class="row"><p class="note">`+fill+"</p></li>\n", 3200),
		"kit": kitPageWith(strings.Repeat(`<figure class="figure">`+claim+`<ul class="rows"><li class="row" data-state="a">`+
			`<p class="row-title lede more">`+fill+fill+fill+`</p><span class="state" data-state="failed">Failed</span></li>`+
			`<li>`+fill+`</li></ul>`+source+"</figure>\n", 625)),
	} {
		if elements := strings.Count(page, "</"); len(page) < 256<<10 || elements < 5000 {
			t.Fatalf("%s: %d bytes and %d elements", name, len(page), elements)
		}
		var rules []string
		best := fastest(limit, func() { rules = rulesOf(page) })
		if len(rules) != 0 || best > limit {
			t.Errorf("%s: %v for %d bytes, want under %v; rules %q", name, best, len(page), limit, rules)
		}
	}
}

// Each page is small enough to put, and it cost much time or memory when the
// lint built a tree.
func TestAHostilePageHasABound(t *testing.T) {
	const limit = 500 * time.Millisecond
	filled := func(start, fill, end string) string {
		page := kitLink + start
		return page + strings.Repeat(fill, (MaxBytes-len(page)-len(end))/len(fill)) + end
	}
	var formatting, classes, attributes strings.Builder
	for i := range 400 {
		fmt.Fprintf(&formatting, "<b id=%d>", i)
	}
	for i := 0; classes.Len() < 1<<20; i++ {
		fmt.Fprintf(&classes, "c%d ", i)
	}
	// Each name has 3 bytes, so 1 MiB has 262,144 names.
	const letters = "!\"#$%&'()*+,-.0123456789:;<?@[\\]^_`abcdefghijklmnopqrstuvwxyz{|}~"
	for i := 0; attributes.Len() < 1<<20; i++ {
		n := len(letters)
		attributes.Write([]byte{letters[i/n/n%n], letters[i/n%n], letters[i%n], ' '})
	}
	for name, page := range map[string]string{
		"formatting elements":  filled("<p>"+formatting.String(), "<p>x", ""),
		"nested steps":         filled(strings.Repeat(`<ol class="steps"><li data-state="done">`, 240), "<i></i>", strings.Repeat("</li></ol>", 240)),
		"classes":              filled(`<p class="`+classes.String()+`">`, "<i></i>", "</p>"),
		"nested claims":        filled("<figure>"+strings.Repeat(`<div class="claim">`, 480), "<i></i>", strings.Repeat("</div>", 480)+"</figure>"),
		"end tags":             filled(strings.Repeat("<b>", 500), "</i>", ""),
		"attributes":           filled("<p "+attributes.String()+">", "<p a>", "</p>"),
		"house-2 rules":        `<link rel="stylesheet" href="/_lib/house-2.css"><style>` + strings.Repeat("{}", 1_048_000) + "</style>",
		"house-2 declarations": `<link rel="stylesheet" href="/_lib/house-2.css"><style>p{` + strings.Repeat("a:;", 699_000) + "}</style>",
	} {
		if len(page) > MaxBytes || len(page) < MaxBytes-2000 {
			t.Fatalf("%s: %d bytes", name, len(page))
		}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		faults := lintPage(page)
		runtime.ReadMemStats(&after)
		if good := name == "formatting elements" || name == "end tags" || strings.HasPrefix(name, "house-2"); good != (len(faults) == 0) {
			t.Errorf("%s: faults %q", name, faults)
		}
		best := fastest(limit, func() { lintPage(page) })
		memory := uint64(32 << 20)
		if name == "attributes" {
			memory = 96 << 20 // The tokenizer reads the whole tag before the pass can stop.
		}
		if used := after.TotalAlloc - before.TotalAlloc; best > limit || used > memory {
			t.Errorf("%s: %v and %d MiB, want under %v and %d MiB", name, best, used>>20, limit, memory>>20)
		}
	}
}
