package artifacts

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

		{"own-style", kit, `<style>p{margin:0}</style>`, `<p>A style</p>`},
		{"own-style", kit, `<p style="margin:0">x</p>`, `<p data-style="margin:0">x</p>`},
		{"own-style", kit, `<link rel="stylesheet" href="/_lib/house-2.css">`, `<link rel="stylesheet" href="/_lib/house-3.css">`},
		{"own-style", kit, `<noscript><style>p{margin:0}</style></noscript>`, `<noscript><p>x</p></noscript>`},
		{"own-script", kit, `<script>go()</script>`, `<script src="/_lib/house-3.js"></script>`},
		{"own-script", kit, `<script type="application/json">{}</script>`, `<!-- <script>go()</script> -->`},
		{"own-script", kit, `<button class="btn" ONCLICK=go()>Go</button>`, `<button class="btn" data-on="1">Go</button>`},
		{"unknown-class", same, `<link rel="stylesheet" href="/_lib/house-3.css?v=1"><p class="tile">x</p>`, `<link rel="stylesheet" href="/_lib/house-3.css?v=1"><p class="lede">x</p>`},
		{"unknown-class", kit, `<p class="lede tile">x</p>`, `<p class="lede">x</p>`},
		{"figure-claim", kit, `<figure class="figure">` + source + `</figure>`, `<figure class="figure">` + claim + source + `</figure>`},
		{"figure-claim", kit, `<figure class="figure"><figcaption class="claim">&nbsp;</figcaption>` + source + `</figure>`, `<figure class="figure" data-load="failed">` + source + `</figure>`},
		{"figure-source", kit, `<figure class="figure">` + claim + `<table class="table"></table></figure>`, `<figure class="figure">` + claim + `<ol class="flow"></ol></figure>`},
		{"figure-source", kit, `<figure class="figure">` + claim + `<p class="source"><!-- later --></p></figure>`, `<figure class="figure">` + claim + `<div>` + source + `</div></figure>`},
		{"state-word", kit, `<span class="state" data-state="broken">Broken</span>`, `<span class="state" data-state="failed">Failed</span>`},
		{"state-word", kit, `<span class="state" data-state="failed" aria-label="Failed"></span>`, `<span class="state">12 min old</span>`},
		{"state-word", kit, `<ol class="steps"><li data-state="done"><h3>Build</h3></li></ol>`, `<ol class="steps"><li data-state="done"><h3>Build</h3><span class="step-state">Done</span></li></ol>`},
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
	text = oneFault(t, kitPageWith(`<p data-state="`+strings.Repeat("x\n", 90)+`">x</p>`), "state-word")
	if strings.Contains(text, "\n") || len(text) > 500 {
		t.Errorf("text %q", text)
	}
}

// The kit has no icon library and none of the house-2 tokens.
func TestOldRulesNameNoOldPartOnAKitPage(t *testing.T) {
	faults := lintPage(kitPageWith("<style>:root{--bg:#000} p{color:#fff}</style>\U0001F680"))
	if got := strings.Join(lintError(faults).rules(), " "); got != "own-style emoji own-palette own-colour" {
		t.Errorf("rules %s", got)
	}
	for _, f := range faults {
		if strings.Contains(f.text, "var(--") || strings.Contains(f.text, "ucide") {
			t.Errorf("%s: %q", f.rule, f.text)
		}
	}
}

func TestAPageOfHouse2GetsNoKitRule(t *testing.T) {
	page := housePage + `<!-- /_lib/house-3.css --><pre>&lt;link href="/_lib/house-3.css"&gt;</pre>
<script>go()</script><p class="tile" style="margin:0" onclick="go()">x</p>
<figure class="figure"></figure><span data-state="broken"></span>`
	if rules := rulesOf(page); len(rules) != 0 {
		t.Errorf("rules %q", rules)
	}
}

// KIT_PAGES has each page of the kit of this commit.
func TestThePagesOfTheKitHaveNoFault(t *testing.T) {
	paths := strings.Fields(os.Getenv("KIT_PAGES"))
	if len(paths) == 0 {
		t.Skip("KIT_PAGES is set only under Bazel")
	}
	for _, path := range paths {
		file, err := os.ReadFile(filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), path))
		if err != nil {
			t.Fatal(err)
		}
		page := strings.ReplaceAll(string(file), "/_lib/kit.", "/_lib/house-3.")
		if doc, err := kitPage(page); doc == nil {
			t.Errorf("%s does not link the kit (%v)", path, err)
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
		Store:    &Store{S3: client, BaseURL: artifactHost, Servers: map[string]bool{guild: true}, Lint: LintBlock},
		Verifier: fakeVerifier{},
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	t.Cleanup(srv.Close)
	put := func(path, content string) (string, map[string]any) {
		t.Helper()
		calls.Store(0)
		res := call(t, srv.URL, "put", map[string]any{"server": guild, "channel": channel, "path": path, "content": content})
		return res["content"].([]any)[0].(map[string]any)["text"].(string), res
	}
	object := func(path string) string { return string(fake.objects[guild+"/"+channel+"/"+path].body) }

	good := kitPageWith(`<p class="lede">x</p>`)
	if _, res := put("a.html", good); res["isError"] != false || calls.Load() != 1 || object("a.html") != good {
		t.Fatalf("good page: %d calls, %v", calls.Load(), res)
	}

	bad := kitPageWith(`<style>:root{--bg:#000} p{color:#fff}</style><script>go()</script><p class="tile">` + "\U0001F680" +
		`</p><figure class="figure"></figure><p data-state="broken"></p><script src="/_lib/house-1.js"></script>`)
	faults := lintPage(bad)
	text, res := put("a.html", bad)
	if res["isError"] != true || res["structuredContent"] != nil || calls.Load() != 0 {
		t.Fatalf("bad page: %d calls, %v", calls.Load(), res)
	}
	if object("a.html") != good {
		t.Error("the file from before did not stay")
	}
	lines := strings.Split(text, "\n")
	if len(faults) != 10 || len(lines) != len(faults)+2 || lines[0] != "The page was not stored." ||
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
	if _, res := put("notes.md", "# Notes \U0001F680"); res["isError"] != false || calls.Load() != 1 {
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

// One run in time passes, so another test on the runner does not fail this one.
func TestALargePageIsLintedInTime(t *testing.T) {
	const limit = 50 * time.Millisecond
	item := `<li class="row"><p class="row-title">` + strings.Repeat("a word ", 9) + "</p></li>\n"
	page := kitPageWith(`<ul class="rows">` + strings.Repeat(item, 2500) + `</ul>`)
	if len(page) < 256<<10 {
		t.Fatalf("the page has %d bytes", len(page))
	}
	best := time.Hour
	for run := 0; run < 20 && best > limit; run++ {
		start := time.Now()
		if rules := rulesOf(page); len(rules) != 0 {
			t.Fatalf("rules %q", rules)
		}
		best = min(best, time.Since(start))
	}
	if best > limit {
		t.Errorf("the lint took %v, want under %v", best, limit)
	}
}
