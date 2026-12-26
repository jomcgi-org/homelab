package artifacts

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// housePage is a page of house-2. Its one fault is old-house.
const housePage = `<!doctype html><html><head>
<link rel="stylesheet" href="/_lib/house-2.css" />
<style>.note { color: var(--muted); }</style>
</head><body><main class="page"><h1>Plain</h1></main></body></html>`

// besideOldHouse returns the faults of a house-2 page but for old-house. Each such
// page must have that one too.
func besideOldHouse(t *testing.T, page string) []fault {
	t.Helper()
	faults := lintPage(page)
	rest := slices.DeleteFunc(slices.Clone(faults), func(f fault) bool { return f.rule == "old-house" })
	if len(rest) != len(faults)-1 {
		t.Errorf("want one old-house, got %.2000q", faults)
	}
	return rest
}

func TestLintPassesTheTemplates(t *testing.T) {
	for _, c := range templates {
		if faults := lintPage(c.page); len(faults) != 0 {
			t.Errorf("%s: unexpected faults %q", c.Name, faults)
		}
	}
}

// A page of house-2 is old, and it has no other fault.
func TestLintNamesAnOldPage(t *testing.T) {
	pages := map[string]string{"house-2": housePage}
	if path := os.Getenv("SELFTEST_PAGE"); path != "" {
		// A rootpath is relative to the workspace root in the runfiles.
		if !filepath.IsAbs(path) {
			path = filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), path)
		}
		page, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		pages["selftest/architecture.html"] = string(page)
	}
	for name, page := range pages {
		if faults := besideOldHouse(t, page); len(faults) != 0 {
			t.Errorf("%s: unexpected faults %q", name, faults)
		}
	}
}

func TestLintWarnsWithoutTheHouseStylesheet(t *testing.T) {
	for _, page := range []string{
		`<html><head><style>body{margin:0}</style></head><body>x</body></html>`,
		`<link rel="stylesheet" href="https://cdn.example.com/house-1.css">`,
		`<link rel="stylesheet" href="/_lib/house-x.css">`,
	} {
		w := lintHTML(page)
		if len(w) != 1 || !strings.Contains(w[0], "house stylesheet") {
			t.Errorf("%q: warnings %q", page, w)
		}
	}
}

// Under LintBlock such a page is not stored, so each stored page is a kit page.
func TestAPageThatIsNoKitPageHasAFault(t *testing.T) {
	const script = `<script>go()</script>`
	for page, want := range map[string]string{
		`<p>Plain</p>`: "house-link",
		`<!doctype html><!-- <link href="/_lib/house-3.css"> -->` + script:                                     "house-link",
		`<!doctype html><!-- <link href="/_lib/house-2.css"> -->` + script:                                     "old-house",
		`<link rel="stylesheet" href="/_lib/house-4.css">` + script:                                            "house-link",
		`<LINK REL="stylesheet" HREF='/_lib/house-4.css?v=1'>` + script:                                        "house-link",
		`<title><link href="/_lib/house-3.css"></title>` + script:                                              "house-link",
		`<textarea><link rel="stylesheet" href=/_lib/house-3.css></textarea>` + script:                         "house-link",
		`<link rel="stylesheet" href="/_lib/house-03.css">` + script:                                           "house-link",
		`<link rel="stylesheet" href="/_lib/house-02.css">` + script:                                           "old-house",
		`<link rel="stylesheet" href="/_lib/house-99999999999999999999.css">` + script:                         "house-link",
		`<link rel="stylesheet" href="https://artifact.jomcgi.dev/_lib/./house-3.css"` + cssPin + `>` + script: "house-link",
	} {
		faults, kit := lint(page)
		if rules := lintError(faults).rules(); kit || !slices.Equal(rules, []string{want}) {
			t.Errorf("want only %s, got %q for %s (kit page: %v)", want, rules, page, kit)
		}
	}

	// This one is a kit page, so it gets the kit rules.
	if rules := rulesOf(`<link rel="stylesheet" href="/_lib/house-3.css">` + script); !slices.Equal(rules, []string{"house-link", "own-script"}) {
		t.Errorf("no host: rules %q", rules)
	}
}

func TestLintNamesEmoji(t *testing.T) {
	page := housePage + "<p>Done \U0001F680 ✅ \U0001F680 ⭐ \U0001F525 \U0001F389 \U0001F44D</p>"
	w := lintError(besideOldHouse(t, page)).texts()
	if len(w) != 1 || !strings.Contains(w[0], "emoji") {
		t.Fatalf("warnings %q", w)
	}
	// Five distinct emoji, in page order, each once.
	if !strings.Contains(w[0], "(\U0001F680 ✅ ⭐ \U0001F525 \U0001F389)") {
		t.Errorf("named emoji: %q", w[0])
	}
}

func TestLintWarnsOnAPrivatePalette(t *testing.T) {
	cases := map[string]string{
		"--bg, --text, --accent":     `<style>:root { --bg: #000; --text: white; --accent: var(--x); --gap: 4px; }</style>`,
		"--card-background, --brand": `<style>:root:not([data-theme="light"]) { --card-background: #fff; --brand: oklch(70% 0.1 200); }</style>`,
		"--ink":                      `<style>@media (prefers-color-scheme: dark) { :root { --ink: #eee; } }</style>`,
	}
	for want, style := range cases {
		w := lintError(besideOldHouse(t, housePage+style)).texts()
		if len(w) != 1 || !strings.Contains(w[0], "("+want+")") {
			t.Errorf("%s: warnings %q", want, w)
		}
	}
	for _, style := range []string{
		`<style>:root { --gap: 4px; --text-size: 18px; }</style>`,
		`<style>.card { --bg: var(--surface); }</style>`,
	} {
		if w := besideOldHouse(t, housePage+style); len(w) != 0 {
			t.Errorf("%s: unexpected warnings %q", style, w)
		}
	}
}

func TestTheTemplatesLinkTheNewestHouse(t *testing.T) {
	// LIB_NAMES lists the files projects/factory/discord/libs serves.
	names := strings.Fields(os.Getenv("LIB_NAMES"))
	if len(names) == 0 {
		t.Skip("LIB_NAMES is set only under Bazel")
	}
	newest := 0
	for _, name := range names {
		if n := houseVersion("/_lib/" + name); n > newest {
			newest = n
		}
	}
	if newest == 0 || newestHouse != newest {
		t.Errorf("the templates link house-%d; the libs serve house-%d", newestHouse, newest)
	}
}

func TestLintWarnsOnAnOldHouseVersion(t *testing.T) {
	old := fmt.Sprintf("house-%d", newestHouse-1)
	page := fmt.Sprintf(`<link rel="stylesheet" href="/_lib/%s.css"><script src="/_lib/%s.js"></script>`, old, old)
	w := lintHTML(page)
	want := fmt.Sprintf("(%s.css, %s.js); the newest is house-%d", old, old, newestHouse)
	if len(w) != 1 || !strings.Contains(w[0], want) {
		t.Errorf("warnings %q, want one naming %q", w, want)
	}
	// Beside the link of the kit, an old stylesheet is also a style of the page.
	if rules := rulesOf(kitPageWith(`<link rel="stylesheet" href="/_lib/house-2.css">`)); !slices.Equal(rules, []string{"own-style", "old-house"}) {
		t.Errorf("a kit page with house-2: rules %q", rules)
	}
}

func TestLintNamesColourLiterals(t *testing.T) {
	cases := map[string]string{
		// A style block, with a hex fallback, rgb() and a nested rule.
		"#e5e7eb, rgba(…)": `<style>.story { border-top: 1px solid var(--line, #e5e7eb); }
@media (min-width: 40rem) { .x:hover { background: rgba(0, 0, 0, 0.1); } }</style>`,
		// Style and SVG paint attributes.
		"#FFF, hsl(…), #2a78d6": `<p style="color:#FFF;background:hsl(0 0% 50%)">x</p><svg><rect fill="#2a78d6" stroke="currentColor"/></svg>`,
		// A chart spec: a condition and a scale range, not the data.
		"#2A78D6, #9CA3AF, #EDA100": `<script type="application/json" class="vega-lite">{"data":{"values":[{"k":"#123","n":1}]},
"mark":"bar","encoding":{"color":{"condition":{"test":"datum.k=='a'","value":"#2A78D6"},"value":"#9CA3AF"},
"fill":{"scale":{"range":["#2A78D6","#EDA100"]}}}}</script>`,
		// A Mermaid style line.
		"#DBEAFE": "<pre class=\"mermaid\">flowchart TD\n  A --> B\n  style A fill:#DBEAFE\n</pre>",
	}
	for want, extra := range cases {
		w := lintError(besideOldHouse(t, housePage+extra)).texts()
		if len(w) != 1 || !strings.Contains(w[0], "("+want+")") {
			t.Errorf("%s: warnings %q", want, w)
		}
	}
	for _, extra := range []string{
		// An id selector, a fragment link, an SVG url() and an entity.
		`<style>#add { color: var(--accent); } .g { fill: url(#fade); }</style><a href="#add">&#123;</a>`,
		// Data labels in a chart and a Mermaid node label.
		`<script type="application/json" class="vega-lite">{"data":{"values":[{"pr":"#8805"}]},"mark":"bar"}</script>`,
		// Issue numbers outside colour keys: a sort order, a domain and a filter.
		`<script type="application/json" class="vega-lite">{"mark":"bar","transform":[{"filter":{"field":"pr","equal":"#8805"}}],
"encoding":{"x":{"field":"pr","sort":["#8805","#8807"],"scale":{"domain":["#101","#202"]}}}}</script>`,
		"<pre class=\"mermaid\">flowchart TD\n  A[PR #8805] --> B\n</pre>",
		`<svg><path fill="none" stroke="currentColor"/></svg>`,
	} {
		if w := besideOldHouse(t, housePage+extra); len(w) != 0 {
			t.Errorf("%s: unexpected warnings %q", extra, w)
		}
	}
}

func TestPutReturnsWarningsAndStoresTheFile(t *testing.T) {
	srv, fake := setup(t)
	put := func(path, content string) []any {
		t.Helper()
		res := call(t, srv.URL, "put", map[string]any{"path": path, "content": content})
		if res["isError"] != false {
			t.Fatalf("put %s failed: %v", path, res)
		}
		if string(fake.objects[guild+"/"+channel+"/"+path].body) != content {
			t.Fatalf("put %s did not store the file", path)
		}
		w, _ := res["structuredContent"].(map[string]any)["warnings"].([]any)
		return w
	}
	if w := put("off.html", "<style>:root{--bg:#000}</style><p>\U0001F680</p>"); len(w) != 3 {
		t.Errorf("off-house page: warnings %v, want 3", w)
	}
	if w := put("house.html", kitPageWith("<h1>Plain</h1>")); len(w) != 0 {
		t.Errorf("house page: warnings %v", w)
	}
	if w := put("old.html", housePage); len(w) != 1 || !strings.Contains(w[0].(string), "old house version (house-2.css)") {
		t.Errorf("house-2 page: warnings %v", w)
	}
	if w := put("notes.md", "# Notes \U0001F680\n:root{--bg:#000}"); len(w) != 0 {
		t.Errorf("markdown: warnings %v", w)
	}
}
