package artifacts

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	// cssPin and jsPin are the two attributes that each tag of a house file has.
	cssPin = ` integrity="` + kitCSSHash + `" crossorigin="anonymous"`
	jsPin  = ` integrity="` + kitJSHash + `" crossorigin="anonymous"`

	kitLink   = `<link rel="stylesheet" href="https://artifact.jomcgi.dev/_lib/house-3.css"` + cssPin + ` />`
	kitScript = `<script defer src="https://artifact.jomcgi.dev/_lib/house-3.js"` + jsPin + `></script>`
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
	kit := kitPageWith
	same := func(page string) string { return page }
	linkWith := func(attributes string) string {
		return `<link rel="stylesheet" href="https://artifact.jomcgi.dev/_lib/house-3.css"` + attributes + `>`
	}
	scriptWith := func(attributes string) string {
		return `<script defer src="https://artifact.jomcgi.dev/_lib/house-3.js"` + attributes + `></script>`
	}
	// These two set the whole text of the attribute with the address.
	linkAt := func(href string) string { return `<link rel="stylesheet" ` + href + cssPin + `>` }
	scriptAt := func(src string) string { return `<script defer ` + src + jsPin + `></script>` }
	const anonymous = ` crossorigin="anonymous"`
	wrongHash := strings.Replace(kitCSSHash, "sha384-u", "sha384-v", 1)
	for _, c := range []struct {
		rule      string
		page      func(string) string
		bad, good string
	}{
		{"house-link", same, `<p>Plain</p>`, kitLink + `<p>Plain</p>`},
		{"house-link", same, `<link rel="preload" as="style" href="https://artifact.jomcgi.dev/_lib/house-3.css"` + cssPin + `>`, `<link rel="stylesheet" href="https://artifact.jomcgi.dev/_lib/house-3.css"` + cssPin + `>`},
		{"house-link", same, strings.Repeat("<div>", 600) + kitLink, kitLink + strings.Repeat("<div>", 400)},
		{"old-house", same, housePage, kitLink + `<h1>Plain</h1>`},
		{"emoji", kit, "<p>Done \U0001F680</p>", "<p>Done</p>"},

		// The gate refuses an address with no host. On the live host it gives the
		// same file.
		{"house-link", same, `<link rel="stylesheet" href="/_lib/house-3.css"` + cssPin + `>`, kitLink},
		{"house-link", same, `<link rel="stylesheet" href=" /_lib/house-3.css?v=1"` + cssPin + `>`, kitLink},
		{"house-link", kit, `<script defer src="/_lib/house-3.js"` + jsPin + `></script>`, kitScript},

		// The tag of a house file pins the hash of that file.
		{"house-link", same, linkWith(``), kitLinkTag},
		{"house-link", same, linkWith(anonymous), kitLinkTag},
		{"house-link", same, linkWith(` integrity=""` + anonymous), kitLinkTag},
		{"house-link", same, linkWith(` integrity="` + wrongHash + `"` + anonymous), kitLinkTag},
		{"house-link", same, linkWith(` integrity="` + kitJSHash + `"` + anonymous), kitLinkTag},
		{"house-link", same, linkWith(` integrity="` + kitCSSHash + ` ` + wrongHash + `"` + anonymous), kitLinkTag},
		{"house-link", same, linkWith(` integrity="sha256-YWJj"` + anonymous), kitLinkTag},
		{"house-link", same, linkWith(` integrity="` + kitCSSHash + `?x"` + anonymous), kitLinkTag},
		{"house-link", same, linkWith(` integrity="` + kitCSSHash + `"`), kitLinkTag},
		{"house-link", same, linkWith(` integrity="` + kitCSSHash + `" crossorigin`), kitLinkTag},
		{"house-link", same, linkWith(` integrity="` + kitCSSHash + `" crossorigin="use-credentials"`), kitLinkTag},
		{"house-link", same, linkWith(cssPin + ` INTEGRITY="` + wrongHash + `"`), kitLinkTag},
		{"house-link", same, linkWith(cssPin + ` integrity="` + kitCSSHash + `"`), kitLinkTag},
		{"house-link", same, linkWith(cssPin + ` crossorigin="use-credentials"`), kitLinkTag},
		{"house-link", kit, scriptWith(``), kitScriptTag},
		{"house-link", kit, scriptWith(anonymous), kitScriptTag},
		{"house-link", kit, scriptWith(` integrity="` + wrongHash + `"` + anonymous), kitScriptTag},
		{"house-link", kit, scriptWith(` integrity="` + kitCSSHash + `"` + anonymous), kitScriptTag},
		{"house-link", kit, scriptWith(` integrity="` + kitJSHash + `"`), kitScriptTag},
		{"house-link", kit, scriptWith(` integrity="` + kitJSHash + `" crossorigin="use-credentials"`), kitScriptTag},
		{"house-link", kit, scriptWith(jsPin + ` integrity="` + wrongHash + `"`), kitScriptTag},
		{"house-link", kit, scriptWith(jsPin + `/CrossOrigin=anonymous`), kitScriptTag},

		// E: the link of the kit is one that a browser applies.
		{"house-link", same, `<link rel="alternate stylesheet" href="https://artifact.jomcgi.dev/_lib/house-3.css"` + cssPin + `>`, `<link rel=" Stylesheet " href="https://artifact.jomcgi.dev/_lib/house-3.css"` + cssPin + `>`},
		{"house-link", same, `<link rel="stylesheet" media="print" href="https://artifact.jomcgi.dev/_lib/house-3.css"` + cssPin + `>`, `<link rel="stylesheet" href="https://artifact.jomcgi.dev/_lib/house-3.css"` + cssPin + `>`},
		{"house-link", same, `<link rel="stylesheet" disabled href="https://artifact.jomcgi.dev/_lib/house-3.css"` + cssPin + `>`, kitLink},
		{"house-link", same, `<link rel="stylesheet" title="x" href="https://artifact.jomcgi.dev/_lib/house-3.css"` + cssPin + `>`, kitLink},
		{"house-link", same, `<link rel="stylesheet" type="text/plain" href="https://artifact.jomcgi.dev/_lib/house-3.css"` + cssPin + `>`, kitLink},
		{"house-link", same, `<LINK REL="STYLESHEET" TYPE="text/css" HREF="https://artifact.jomcgi.dev/_lib/house-3.css"` + cssPin + `>`, `<LINK REL="STYLESHEET" HREF="https://artifact.jomcgi.dev/_lib/house-3.css"` + cssPin + `>`},
		{"house-link", same, `<link rel="&nbsp;stylesheet" href="https://artifact.jomcgi.dev/_lib/house-3.css"` + cssPin + `>`, "<link rel=\"\tstylesheet\n\" href=\"https://artifact.jomcgi.dev/_lib/house-3.css\"" + cssPin + ">"},
		{"house-link", same, `<link rel="stylesheet preload" href="https://artifact.jomcgi.dev/_lib/house-3.css"` + cssPin + `>`, kitLink},
		{"house-link", same, `<link rel="stylesheet" href="&nbsp;https://artifact.jomcgi.dev/_lib/house-3.css"` + cssPin + `>`, `<link rel="stylesheet" href="https://artifact.jomcgi.dev/_lib/house-3.css"` + cssPin + `>`},
		{"house-link", same, `<select>` + kitLink + `</select>`, kitLink + `<select></select>`},
		{"house-link", kit, `<select></select>` + kitLink, `<select></select>`},

		// A page has one kind of link element.
		{"house-link", kit, `<link rel="preconnect" href="https://example.com">`, `<a href="https://example.com">x</a>`},
		{"house-link", kit, `<LINK REL="DNS-Prefetch" HREF="//example.com">`, `<a href="//example.com">x</a>`},
		{"house-link", kit, `<link rel="icon" href="data:,">`, `<p>x</p>`},
		{"house-link", kit, `<link rel="canonical" href="https://example.com/a">`, `<p>x</p>`},
		{"house-link", kit, `<link itemprop="url" href="https://example.com/a">`, `<p>x</p>`},
		{"house-link", kit, `<link>`, `<p>x</p>`},
		{"own-style", kit, `<LINK REL="Alternate StyleSheet" HREF="https://example.com/a.css">`, `<p>x</p>`},
		{"house-link", same, `<template>` + kitLink + `</b></template>`, `<template></template>` + kitLink},
		{"unknown-class", same, kitLink + `<p class="tile">x</p>`, kitLink + `<!-- <p class="tile">x</p> -->`},

		// A house tag is outside each template, also when a tag is not in order.
		{"house-link", same, `<!doctype html><div><template></div>` + kitLink + `</template></div><p>x</p>`, `<!doctype html>` + kitLink + `<div><template></div></template></div><p>x</p>`},
		{"house-link", same, `<!doctype html><p><template><div></div>` + kitLink + `</template><p>x</p>`, `<!doctype html>` + kitLink + `<p><template><div></div></template><p>x</p>`},
		{"house-link", same, `<!doctype html><table><template><tr>` + kitLink + `</tr></template></table>`, `<!doctype html><b><div></b></div>` + kitLink},
		{"house-link", same, `<!doctype html>` + kitLink + `<div><template></div>` + kitScript + `</template></div><p>x</p>`, `<!doctype html>` + kitLink + kitScript + `<div><template></div></template></div><p>x</p>`},
		{"house-link", same, `<!doctype html>` + kitLink + `<p><template><div></div>` + kitScript + `</template><p>x</p>`, `<!doctype html>` + kitLink + kitScript + `<p><template><div></div></template><p>x</p>`},
		{"house-link", kit, `<template>` + kitScript + `</template>`, `<template></template>` + kitScript},
		// The omitted end tag is valid HTML. The lint is strict there on purpose.
		{"house-link", same, `<!doctype html>` + kitLink + `<template></template><p>a<table></table>` + kitScript, `<!doctype html>` + kitLink + `<template></template><p>a</p><table></table>` + kitScript},

		// The address of a house tag is exact, in the text of the tag too.
		{"house-link", same, linkAt(`href="https://artifact.jomcgi.dev/_lib/house-3.css?v=1"`), linkAt(`href="https://artifact.jomcgi.dev/_lib/house-3.css"`)},
		{"house-link", same, linkAt(`href="https://artifact.jomcgi.dev/_lib/house-3.css?"`), linkAt(`href='https://artifact.jomcgi.dev/_lib/house-3.css'`)},
		{"house-link", same, linkAt(`href="https://artifact.jomcgi.dev/_lib/house-3.css?` + strings.Repeat("a", 200_000) + `"`), linkAt(`href=https://artifact.jomcgi.dev/_lib/house-3.css`)},
		{"house-link", same, linkAt(`href="https://artifact.jomcgi.dev/_lib/house-3.css#a"`), linkAt("HREF\t=\r\n\f 'https://artifact.jomcgi.dev/_lib/house-3.css'")},
		{"house-link", same, linkAt(`href=" https://artifact.jomcgi.dev/_lib/house-3.css "`), linkAt(`href = "https://artifact.jomcgi.dev/_lib/house-3.css"`)},
		{"house-link", same, linkAt(`href=" https://artifact.jomcgi.dev/_lib/house-3.css"`), kitLink},
		{"house-link", same, linkAt("href=\"https://artifact.jomcgi.dev/_lib/house-3.css\n\""), kitLink},
		{"house-link", same, linkAt(`href="https://artifact.jomcgi.dev/_lib/house&#45;3.css"`), kitLink},
		{"house-link", same, linkAt(`href="&#104;ttps://artifact.jomcgi.dev/_lib/house-3.css"`), kitLink},
		{"house-link", same, linkAt(`href="https://artifact.jomcgi.dev/_lib/house&#45;3.css" href="https://artifact.jomcgi.dev/_lib/house-3.css"`), kitLink},
		{"house-link", kit, scriptAt(`src="https://artifact.jomcgi.dev/_lib/house-3.js?v=1"`), scriptAt(`src="https://artifact.jomcgi.dev/_lib/house-3.js"`)},
		{"house-link", kit, scriptAt(`src="https://artifact.jomcgi.dev/_lib/house-3.js?` + strings.Repeat("a", 200_000) + `"`), scriptAt(`src=https://artifact.jomcgi.dev/_lib/house-3.js`)},
		{"house-link", kit, scriptAt(`src="https://artifact.jomcgi.dev/_lib/house-3.js#a"`), scriptAt("SRC\n= 'https://artifact.jomcgi.dev/_lib/house-3.js'")},
		{"house-link", kit, scriptAt(`src=" https://artifact.jomcgi.dev/_lib/house-3.js "`), kitScript},
		{"house-link", kit, scriptAt(`src="https://artifact.jomcgi.dev/_lib/house&#45;3.js"`), kitScript},
		{"house-link", kit, scriptAt(`src="https://artifact.jomcgi.dev/_lib/house&#45;3.js" src="https://artifact.jomcgi.dev/_lib/house-3.js"`), kitScript},

		// The text of a house tag has no character reference in any value.
		{"house-link", kit, `<script defer='` + "\u017f" + `rc="https://artifact.jomcgi.dev/_lib/house-3.js' src="https://artifact.jomcgi.dev/_lib/house&#45;3.js"` + jsPin + `></script>`, kitScript},
		{"house-link", same, linkWith(strings.Replace(cssPin, "sha384", "&#115;ha384", 1)), kitLink},
		{"house-link", kit, scriptWith(strings.Replace(jsPin, "sha384", "&#115;ha384", 1)), kitScript},

		{"own-script", kit, scriptAt(`src="&nbsp;https://artifact.jomcgi.dev/_lib/house-3.js"`), kitScript},
		{"own-script", kit, scriptAt("src=\"https://artifact.jomcgi.dev/_lib/house-3.js\u00a0\""), kitScript},

		// The house script has the attributes of its template and no other.
		{"house-link", kit, scriptWith(jsPin + ` type="text/plain"`), scriptWith(jsPin)},
		{"house-link", kit, scriptWith(jsPin + ` type="module"`), scriptWith(jsPin)},
		{"house-link", kit, scriptWith(jsPin + ` NoModule`), scriptWith(jsPin)},
		{"house-link", kit, scriptWith(jsPin + ` async`), scriptWith(jsPin)},

		// D: each way to a look.
		{"own-style", kit, `<style>p{margin:0}</style>`, `<p>&lt;style&gt;p{color:#fff}&lt;/style&gt;</p>`},
		{"own-style", kit, `<p style="margin:0">x</p>`, `<p data-style="margin:0">x</p>`},
		{"own-style", kit, `<link rel="stylesheet" href="/_lib/other.css">`, `<link rel="stylesheet" href="https://artifact.jomcgi.dev/_lib/house-3.css"` + cssPin + `>`},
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
		{"own-script", kit, `<script>go()</script>`, `<script src="https://artifact.jomcgi.dev/_lib/house-3.js"` + jsPin + `></script>`},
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
		{"own-script", kit, `<frameset cols="*"></frameset>`, `<div></div>`},
		{"own-script", kit, `<template></template><table class="table"><col></table>`, `<table class="table"><col></table><template></template>`},
		{"own-script", kit, `<FRAMESET COLS="*"></FRAMESET>`, `<DIV></DIV>`},
		{"own-script", kit, `<TEMPLATE></TEMPLATE><TABLE CLASS="table"><COL></TABLE>`, `<TABLE CLASS="table"><COL></TABLE><TEMPLATE></TEMPLATE>`},
		{"own-script", kit, `<SELECT></SELECT><TITLE>x</TITLE>`, `<SELECT></SELECT><P TITLE="x">x</P>`},
		{"own-script", kit, `<SELECT></SELECT><XMP>x</XMP>`, `<SELECT></SELECT><PRE>x</PRE>`},

		// These elements and attributes are in no kit page.
		{"own-script", kit, `<noembed><script>go()</script></noembed>`, `<pre>&lt;script&gt;go()&lt;/script&gt;</pre>`},
		{"own-script", kit, `<NoEmbed>x</NoEmbed>`, `<pre>x</pre>`},
		{"own-script", kit, `<noframes><p onclick="go()">x</p></noframes>`, `<p>x</p>`},
		{"own-script", kit, `<NOFRAMES>x</NOFRAMES>`, `<p>x</p>`},
		{"own-script", kit, `<xmp><script>go()</script></xmp>`, `<pre>x</pre>`},
		{"own-script", kit, `<XMP>x</XMP>`, `<pre>x</pre>`},
		{"own-script", kit, `<plaintext><script>go()</script>`, `<pre>x</pre>`},
		{"own-script", kit, `<PlainText>x`, `<pre>x</pre>`},
		{"own-script", kit, `<div><template shadowrootmode="open"><figure>x</figure></template></div>`, `<div><template><figure>x</figure></template></div>`},
		{"own-script", kit, `<TEMPLATE ShadowRootMode=closed></TEMPLATE>`, `<TEMPLATE></TEMPLATE>`},
		{"own-script", kit, `<template shadowroot="open"></template>`, `<template id="shadowroot"></template>`},
		{"own-script", kit, `<p shadowrootclonable>x</p>`, `<p data-shadowroot>x</p>`},
		{"own-script", kit, `<meta name="referrer" content="unsafe-url">`, `<meta name="viewport" content="width=device-width">`},
		{"own-script", kit, `<META NAME=" Referrer&#10;" CONTENT="origin">`, `<META NAME="Description" CONTENT="referrer">`},
		{"own-script", kit, `<a href="https://example.com" referrerpolicy="unsafe-url">x</a>`, `<a href="https://example.com" rel="noreferrer">x</a>`},
		{"own-script", kit, `<IMG SRC="a.png" ALT="A" ReferrerPolicy="origin">`, `<IMG SRC="a.png" ALT="A">`},
		{"own-script", kit, `<meta name="apple-itunes-app" content="app-id=1">`, `<meta name="author" content="x">`},
		{"own-script", kit, `<META NAME="Apple-iTunes-App" CONTENT="app-id=1">`, `<p>x</p>`},
		{"own-script", kit, `<img src="a.png" alt="A" attributionsrc="https://example.com/a">`, `<img src="a.png" alt="A">`},
		{"own-script", kit, `<IMG SRC="a.png" ALT="A" AttributionSrc>`, `<img src="a.png" alt="attributionsrc">`},
		{"own-script", kit, `<a href="https://example.com" attributiondestination="https://example.com">x</a>`, `<a href="https://example.com" data-attribution="x">x</a>`},
		{"own-script", kit, `<video src="data:video/mp4,"></video>`, `<img src="a.png" alt="A">`},
		{"own-script", kit, `<VIDEO></VIDEO>`, `<p>x</p>`},
		{"own-script", kit, `<audio src="data:audio/mpeg,"></audio>`, `<p>x</p>`},
		{"own-script", kit, `<Audio></Audio>`, `<p>x</p>`},
		{"own-script", kit, `<model src="a.usdz"></model>`, `<p>x</p>`},
		{"own-script", kit, `<MODEL></MODEL>`, `<p>x</p>`},
		{"own-script", kit, `<fencedframe></fencedframe>`, `<p>x</p>`},
		{"own-script", kit, `<FencedFrame></FencedFrame>`, `<p>x</p>`},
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

// The lint and each browser agree on where a text or a comment ends, or the page
// has a fault.
func TestAnElementThatBrowsersReadInDifferentWaysIsAFault(t *testing.T) {
	const looseLink = `<link rel="stylesheet" href="https://artifact.jomcgi.dev/_lib/house-3.css">`
	for _, hidden := range []string{`<script>go()</script>`, looseLink, `<p onclick="go()">x</p>`} {
		for _, name := range []string{"noembed", "noframes", "plaintext", "title", "xmp"} {
			start, end := "<"+name+" hidden>", "</"+name+">"
			for _, body := range []string{
				`<select hidden></select>` + start + `<!--` + end + hidden + `<!-- -->`,
				`<select hidden>` + start + `<!--` + end + hidden + `<!-- --></select>`,
				`<select hidden></select>` + start + end,
			} {
				if text := oneFault(t, kitPageWith(body), "own-script"); !strings.Contains(text, "<"+name+"> after a <select>") {
					t.Errorf("text %q for %s", text, body)
				}
			}
		}
		for _, name := range []string{"noembed", "noframes", "plaintext", "textarea", "title", "xmp"} {
			body := `<template><col><` + name + `></template>` + hidden + `</` + name + `>`
			if text := oneFault(t, kitPageWith(body), "own-script"); !strings.Contains(text, "<col> after a <template>") {
				t.Errorf("text %q for %s", text, body)
			}
		}
	}
	for body, want := range map[string]string{
		`<frameset><xmp><frame src="x"></xmp></frameset>`:     "(<frameset>, <xmp>)",
		`<frameset><title><frame src="x"></title></frameset>`: "(<frameset>)",
	} {
		if text := oneFault(t, kitLink+body, "own-script"); !strings.Contains(text, want) {
			t.Errorf("text %q for %s", text, body)
		}
	}

	// The lint reads the content after a select, so the answer names its faults too.
	for _, name := range []string{"noembed", "noframes", "plaintext", "title", "xmp"} {
		body := `<select></select><` + name + `><p class="tile">x</p></` + name + `>`
		if rules := rulesOf(kitPageWith(body)); !slices.Equal(rules, []string{"own-script", "unknown-class"}) {
			t.Errorf("rules %q for %s", rules, body)
		}
	}

	// The title of the page is in its head, before each select.
	if rules := rulesOf(kitPageWith(`<select><option>A</select><textarea>x</textarea>`)); len(rules) != 0 {
		t.Errorf("a select and a title in the head: rules %q", rules)
	}
}

// A house tag that is not exact is a fault beside a good one too, and the text
// says what is wrong with it.
func TestEachHouseTagIsExact(t *testing.T) {
	const (
		notInOrder = " is after a <template>, and the lint cannot follow the order of the tags before it: move it into the head, before each <template>"
		reference  = " has a & in its text: write each value as plain text, with no character reference"
	)
	for tag, want := range map[string]string{
		`<link rel="stylesheet" media="print" href="https://artifact.jomcgi.dev/_lib/house-3.css"` + cssPin + `>`: "<link> has the attribute media",
		`<link rel="preload" href="https://artifact.jomcgi.dev/_lib/house-3.css"` + cssPin + `>`:                  `<link> does not have rel="stylesheet"`,
		`<template>` + kitLink + `</template>`:                         "<link> is inside a <template>",
		`<select></select>` + kitLink:                                  "<link> is after a <select>",
		`<template>` + kitScript + `</template>`:                       "<script> is inside a <template>",
		`<div><template></div>` + kitLink + `</template></div>`:        "<link>" + notInOrder,
		`<p><template><div></div>` + kitLink + `</template>`:           "<link>" + notInOrder,
		`<div><template></div>` + kitScript + `</template></div>`:      "<script>" + notInOrder,
		`<p><template><div></div>` + kitScript + `</template>`:         "<script>" + notInOrder,
		strings.Replace(kitLink, ".css", ".css?v=1", 1):                "<link> does not have the exact address",
		strings.Replace(kitLink, ".css", ".css#a", 1):                  "<link> does not have the exact address",
		strings.Replace(kitLink, "house-3", "house&#45;3", 1):          "<link> does not have the exact address, <link>" + reference,
		strings.Replace(kitLink, "https", " https", 1):                 "<link> does not have the exact address",
		strings.Replace(kitLink, "https://artifact.jomcgi.dev", "", 1): "<link> has no host in its address",
		strings.Replace(kitScript, ".js", ".js?v=1", 1):                "<script> does not have the exact address",
		strings.Replace(kitScript, "house-3", "house&#45;3", 1):        "<script> does not have the exact address, <script>" + reference,
		strings.Replace(kitLink, "sha384", "&#115;ha384", 1):           "<link>" + reference,
		strings.Replace(kitScript, "sha384", "&#115;ha384", 1):         "<script>" + reference,
		`<template></template><p>a<table></table>` + kitScript:         "<script>" + notInOrder,
		strings.Replace(kitScript, "defer", `type="text/plain"`, 1):    "<script> has the attribute type",
	} {
		if text := oneFault(t, kitPageWith(tag), "house-link"); !strings.Contains(text, "("+want+")") {
			t.Errorf("text %q for %s", text, tag)
		}
	}
	// A link with an address that is not exact still makes a kit page.
	page := strings.Replace(kitLink, "house-3", "house&#45;3", 1) + `<p class="tile">x</p>`
	if rules := rulesOf(page); !slices.Equal(rules, []string{"house-link", "unknown-class"}) {
		t.Errorf("rules %q for %s", rules, page)
	}
	text := oneFault(t, kitPageWith(`<link rel="icon" href="data:,">`), "house-link")
	if !strings.Contains(text, `(rel "icon"). Remove it.`) || !strings.Contains(text, kitLinkTag) {
		t.Errorf("another link: text %q", text)
	}
}

func TestEachRuleOfHouse2HasABadPageAndAGoodPage(t *testing.T) {
	for _, c := range []struct{ rule, bad, good string }{
		{"emoji", "<p>Done \U0001F680</p>", "<p>Done</p>"},
		{"own-palette", `<style>:root{--bg:#000}</style>`, `<style>:root{--gap:4px}</style>`},
		{"own-colour", `<p style="color:#fff">x</p>`, `<p style="color:var(--muted)">x</p>`},
	} {
		if rules := lintError(besideOldHouse(t, housePage+c.bad)).rules(); !slices.Equal(rules, []string{c.rule}) {
			t.Errorf("want only %s beside old-house, got %q for %s", c.rule, rules, c.bad)
		}
		if faults := besideOldHouse(t, housePage+c.good); len(faults) != 0 {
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
		if faults := besideOldHouse(t, housePage+part); len(faults) == 0 {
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
		`<link rel="stylesheet" media="all" href="https://artifact.jomcgi.dev/_lib/house-3.css"` + cssPin + `>`,
		`<link rel="stylesheet" disabled href="https://artifact.jomcgi.dev/_lib/house-3.css"` + cssPin + `>`,
		`<template>` + kitLink + `</template>`,
		`<div><template></div>` + kitLink + `</template></div>`,
		`<link rel="stylesheet" href="https://artifact.jomcgi.dev/_lib/house-3.css?v=1"` + cssPin + `>`,
	} {
		text := oneFault(t, link, "house-link")
		if tag := example(text, `<link [^>]*>`); len(rulesOf(tag)) != 0 {
			t.Errorf("link: text %q", text)
		}
	}

	// A page with no link, and one with two tags that are not exact.
	for _, page := range []string{
		`<p>Plain</p>`,
		`<link rel="stylesheet" href="/_lib/house-3.css"><script defer src="/_lib/house-3.js"></script>`,
	} {
		text := oneFault(t, page, "house-link")
		if tag := example(text, `<link [^>]*>`); tag != kitLinkTag || len(rulesOf(tag)) != 0 {
			t.Errorf("house link: text %q", text)
		}
	}
	text = oneFault(t, kitLink+`<script defer src="/_lib/house-3.js"></script>`, "house-link")
	if tag := example(text, `<script .*</script>`); tag != kitScriptTag || len(rulesOf(kitLink+tag)) != 0 ||
		!strings.Contains(text, `(<script> has no host in its address, <script> does not have the integrity hash of its file, <script> does not have crossorigin="anonymous")`) {
		t.Errorf("house script: text %q", text)
	}
}

func TestAHouseScriptWithTextIsAFault(t *testing.T) {
	const content = `<p style="margin:0">x</p><figure>` + source + `</figure>`
	open := `<script defer src="https://artifact.jomcgi.dev/_lib/house-3.js"` + jsPin + ` />`
	start := strings.TrimSuffix(kitScript, "</script>")
	for _, page := range []string{
		kitLink + open + content,
		open + kitLink + content,
		// The page ends before the end tag of the script.
		kitLink + "<p>x</p>" + start,
		kitLink + "<p>x</p>" + start + " \n\t",
		kitLink + "<p>x</p>" + start + "</script",
		kitLink + "<p>x</p>" + start + "</script ",
	} {
		if text := oneFault(t, page, "own-script"); !strings.Contains(text, "Close the house script with </script>") {
			t.Errorf("text %q", text)
		}
	}
	closed := kitLink + "<script defer src=\"https://artifact.jomcgi.dev/_lib/house-3.js\"" + jsPin + ">\n</script>" + content
	if rules := rulesOf(closed); !slices.Equal(rules, []string{"own-style", "figure-claim"}) {
		t.Errorf("closed script: rules %q", rules)
	}
}

func TestATagWithTooManyAttributesEndsTheLint(t *testing.T) {
	tag := func(attributes int) string {
		page := "<p"
		for i := range attributes {
			page += fmt.Sprintf(" a%d", i)
		}
		return page + ">"
	}
	if rules := rulesOf(tag(maxAttrs) + kitLink); len(rules) != 0 {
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
		"house names":  names.String() + kitLink,
		"paint":        housePage + `<p fill="rgb(` + strings.Repeat("1", MaxBytes) + `)">`,
		"palette name": housePage + `<style>:root{--` + strings.Repeat("a", MaxBytes) + `-bg:#000}</style>`,
	} {
		faults := lintPage(page)
		want := 2 // A page of house-2 has old-house too.
		if name == "house names" {
			want = 1
		}
		if size := len(lintError(faults).Error()); len(faults) != want || size > maxAnswer {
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
	if faults := besideOldHouse(t, housePage+deep); len(faults) != 0 {
		t.Errorf("house-2: faults %q", faults)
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
	page := housePage + `<!-- ` + kitLink + ` --><pre>&lt;link href="https://artifact.jomcgi.dev/_lib/house-3.css"&gt;</pre>
<script>go()</script><p class="tile" style="margin:0" onclick="go()">x</p><iframe></iframe><svg></svg>
<figure class="figure"></figure><span data-state="broken"></span>`
	if faults := besideOldHouse(t, page); len(faults) != 0 {
		t.Errorf("faults %q", faults)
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
		var rules, want []string
		if name == "house-2" {
			want = []string{"old-house"}
		}
		best := fastest(limit, func() { rules = rulesOf(page) })
		if !slices.Equal(rules, want) || best > limit {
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
		if strings.HasPrefix(name, "house-2") {
			if rules := lintError(faults).rules(); !slices.Equal(rules, []string{"old-house"}) {
				t.Errorf("%s: rules %q", name, rules)
			}
		} else if good := name == "formatting elements" || name == "end tags"; good != (len(faults) == 0) {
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
