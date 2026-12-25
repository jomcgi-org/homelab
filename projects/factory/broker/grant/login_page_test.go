package grant

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func getLoginPage(t *testing.T) (http.Header, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	newHarness(t).mgr.AdminHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/codex/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("login page = %d %s", rec.Code, rec.Body)
	}
	return rec.Header(), rec.Body.String()
}

func TestLoginPage(t *testing.T) {
	header, page := getLoginPage(t)
	if len(header) != 2 || header.Get("Content-Type") != "text/html; charset=utf-8" || header.Get("X-Frame-Options") != "DENY" {
		t.Errorf("headers = %v", header)
	}
	for _, once := range []string{
		`id="start"`, `id="state"`, `id="verify"`, `id="code"`,
		"<style", "</style", "<script", "</script",
		"<style>" + loginStyle + "</style>",
		`<a id="verify" target="_blank" rel="noreferrer"></a>`,
	} {
		if n := strings.Count(page, once); n != 1 {
			t.Errorf("the page has %.60q %d times, want 1", once, n)
		}
	}

	_, script, _ := strings.Cut(page, "<script>")
	for _, once := range []string{
		"fetch('login')",
		"fetch('login', {method:'POST',headers:{'X-Codex-Login':'start'}})",
		"!response.ok && response.status !== 409",
		"new URL(data.verification_url).protocol === 'https:'",
		"setInterval(update, 5000)",
		"'Could not read login status.'",
		"'Could not start login.'",
		"['persistence_pending', 'Not confirmed: the first save failed. Press Start login to save the credentials or to confirm that they are saved.']",
		"say(state, whole.get(data.login) || [",
	} {
		if n := strings.Count(script, once); n != 1 {
			t.Errorf("the script has %q %d times, want 1", once, n)
		}
	}
	if n := strings.Count(script, "fetch("); n != 2 {
		t.Errorf("the script has %d requests, want 2", n)
	}
	// One timer, and one place that sets the link: the one after the check.
	for _, once := range []string{"setInterval(", "verify.href"} {
		if n := strings.Count(script, once); n != 1 {
			t.Errorf("the script has %q %d times, want 1", once, n)
		}
	}
	for _, never := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", ".style", "setTimeout", "Storage", "document.cookie"} {
		if strings.Contains(script, never) {
			t.Errorf("the script has %q", never)
		}
	}
}

// unsafeIn gives each text that could end the style element or load a file.
func unsafeIn(css string) []string {
	var found []string
	for _, text := range []string{"</style", "<!--", "url(", "image-set(", "@import", "http"} {
		if strings.Contains(strings.ToLower(css), text) {
			found = append(found, text)
		}
	}
	return found
}

func TestLoginStyleStaysInItsElement(t *testing.T) {
	if found := unsafeIn(loginStyle); found != nil {
		t.Errorf("login.css has %q", found)
	}
	for planted, want := range map[string]string{
		"</STYLE>":                "</style",
		"<!--":                    "<!--",
		"a { b: URL(x); }":        "url(",
		`@import "x.css";`:        "@import",
		"/* HTTPS://x.y */":       "http",
		"a { b: url( 'x') }":      "url(",
		`a { b: image-set("x") }`: "image-set(",
	} {
		if found := unsafeIn(loginStyle + planted); !slices.Equal(found, []string{want}) {
			t.Errorf("planted %q: found %q, want %q", planted, found, want)
		}
	}
}

var (
	cssComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	cssRule    = regexp.MustCompile(`([^{}]+)\{([^{}]*)\}`)
	// The properties that place a box and give it no look.
	layout = regexp.MustCompile(`^(align-items|display|grid-template-columns|margin-(block|top)|min-height|overflow-wrap|(-webkit-)?user-select): `)
)

// looksIn gives each declaration that is neither layout nor one of the three
// that the page may have: its width, and the font and size of the code. It
// also gives each text that is in no plain rule, because it reads no rule
// inside another rule.
func looksIn(css string) []string {
	var found []string
	css = cssComment.ReplaceAllString(css, "")
	if rest := strings.TrimSpace(cssRule.ReplaceAllString(css, "")); rest != "" {
		found = append(found, "outside a plain rule: "+rest)
	}
	for _, rule := range cssRule.FindAllStringSubmatch(css, -1) {
		selector := strings.TrimSpace(rule[1])
		for _, declaration := range strings.Split(rule[2], ";") {
			declaration = strings.TrimSpace(declaration)
			if declaration == "" || layout.MatchString(declaration) {
				continue
			}
			switch selector + " " + declaration {
			case ".page --page: 40rem", "#code font-family: var(--font-mono)", "#code font-size: 1.5rem":
			default:
				found = append(found, declaration)
			}
		}
	}
	return found
}

func TestLoginStyleHasNoLookOfItsOwn(t *testing.T) {
	block, own, ok := strings.Cut(loginStyle, "/* kit-block:end */")
	if !ok || !strings.HasPrefix(block, "/* kit-block:begin base page hero button spec */\n") {
		t.Fatal("login.css does not start with its block of the kit")
	}
	for _, want := range []string{"--page: 40rem;", "font-size: 1.5rem;"} {
		if strings.Count(own, want) != 1 {
			t.Errorf("the rules after the block do not have %q one time", want)
		}
	}
	if found := looksIn(own); found != nil {
		t.Errorf("the rules after the block have a look of their own: %q", found)
	}
	for _, planted := range []string{
		"color: red",
		"background: #fff",
		"border-top: 1px solid black",
		"--ink: light-dark(#000, #fff)",
		"font-family: Georgia",
		"font: 1rem serif",
		"font-size: 0.8rem",
		"font-size: 1.5rem",
		"text-transform: uppercase",
		"letter-spacing: 0.08em",
	} {
		if found := looksIn(own + ".page > p { display: block; " + planted + "; }"); !slices.Equal(found, []string{planted}) {
			t.Errorf("planted %q: found %q", planted, found)
		}
	}
	// A declaration beside a nested rule is in no plain rule.
	nested := ".page { color: red; .x { display: block; } }"
	if found := looksIn(own + nested); !slices.Equal(found, []string{"outside a plain rule: .page { }"}) {
		t.Errorf("planted %q: found %q", nested, found)
	}
}
