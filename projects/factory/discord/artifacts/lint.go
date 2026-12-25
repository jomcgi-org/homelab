package artifacts

import (
	"encoding/json"
	"fmt"
	"iter"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// The lint finds the faults of an HTML page that leaves the house design
// system, so the model can fix the page and put it again. LintMode says what a
// fault does. The rules here use string and regular expression checks only, so
// they can miss a case or find a fault in an acceptable one. A page of house-3
// gets the rules of kit_lint.go, and of these the old-house and emoji rules.

// LintMode says what put does with an HTML page that has a fault. The zero
// value is LintWarn.
type LintMode string

const (
	LintWarn  LintMode = "warn"  // store the page and return the texts
	LintBlock LintMode = "block" // refuse the page and store nothing
)

// ParseLintMode reads the LINT_MODE setting. No value is LintWarn.
func ParseLintMode(value string) (LintMode, error) {
	switch mode := LintMode(value); mode {
	case "":
		return LintWarn, nil
	case LintWarn, LintBlock:
		return mode, nil
	}
	return "", fmt.Errorf("LINT_MODE is %q; it must be warn or block", value)
}

// fault is one broken rule of a page: the name of the rule, and a text that
// says what the lint found and how to fix it.
type fault struct{ rule, text string }

// lintError refuses a page in LintBlock. Its message goes back to the model.
type lintError []fault

func (e lintError) Error() string {
	lines := []string{"The page was not stored."}
	for _, f := range e {
		lines = append(lines, f.rule+": "+f.text)
	}
	return strings.Join(append(lines, "Fix the page and put it again."), "\n")
}

// texts are the warnings of LintWarn.
func (e lintError) texts() []string {
	var texts []string
	for _, f := range e {
		texts = append(texts, f.text)
	}
	return texts
}

func (e lintError) rules() []string {
	var names []string
	for _, f := range e {
		names = append(names, f.rule)
	}
	return names
}

// matches gives the matches of re one at a time. A page can have a million, so
// a rule never keeps them all. After each match the search starts again on the
// rest of the text, so no expression here can depend on the text before it.
func matches(re *regexp.Regexp, text string) iter.Seq[[]string] {
	return func(yield func([]string) bool) {
		for {
			at := re.FindStringSubmatchIndex(text)
			if at == nil {
				return
			}
			m := make([]string, len(at)/2)
			for i := range m {
				if at[2*i] >= 0 {
					m[i] = text[at[2*i]:at[2*i+1]]
				}
			}
			if !yield(m) {
				return
			}
			text = text[at[1]:]
		}
	}
}

// houseLink matches a <link> to any house-N stylesheet under /_lib/.
var houseLink = regexp.MustCompile(`(?is)<link\b[^>]*\bhref\s*=\s*["']?/_lib/house-[0-9]+\.css(?:["'\s>?#]|/>)`)

// houseRef matches a /_lib/house-N.css or house-N.js reference and captures N.
var houseRef = regexp.MustCompile(`/_lib/house-([0-9]+)\.(?:css|js)\b`)

// newestHouse is the house version the template tool's page links. A test
// checks that it is the newest house-N in projects/factory/discord/libs.
var newestHouse = houseVersion(pageTemplate)

// houseVersion returns the highest house-N version a page references, or 0.
func houseVersion(page string) int {
	newest := 0
	for _, m := range houseRef.FindAllStringSubmatch(page, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil && n > newest {
			newest = n
		}
	}
	return newest
}

// rootRule matches the body of each CSS rule whose selector names :root.
var rootRule = regexp.MustCompile(`(?s):root\b[^{}]*\{([^{}]*)\}`)

// customProp matches one custom property declaration in a rule body.
var customProp = regexp.MustCompile(`(--[A-Za-z0-9_-]+)\s*:\s*([^;]*)`)

// paletteName matches a custom property name for a background, text or
// accent colour, such as --bg, --text, --accent or --card-background.
var paletteName = regexp.MustCompile(`(?i)^--(?:[a-z0-9_-]*-)?(?:bg|background|text|fg|foreground|accent|primary|secondary|surface|ink|paper|muted|border|colou?r)(?:-[a-z0-9_-]*)?$`)

// colourValue matches a value that is a colour literal.
var colourValue = regexp.MustCompile(`(?i)^\s*(?:#[0-9a-f]{3,8}\b|(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color|color-mix|light-dark)\s*\()`)

// sizeSuffix marks a palette-like name that holds a size, not a colour.
var sizeSuffix = regexp.MustCompile(`(?i)-(?:size|width|weight|height|radius|gap|font|family|line|leading|spacing)$`)

const (
	// maxNamed is how many offending items a fault names.
	maxNamed = 5

	// maxAnswer is the most bytes that the texts of one answer have.
	maxAnswer = 16 << 10
)

const (
	noHouseLink = `The page does not link the house stylesheet. Keep the <link rel="stylesheet" href="/_lib/house-N.css"> tag from the template tool's page.`

	emojiText    = "The page contains emoji (%s). Use Lucide icons (<i data-lucide=\"name\"></i>) or words."
	emojiTextKit = "The page contains emoji (%s). Use a word or a state mark."
)

// linting lets one page into the lint at a time, because one tag of MaxBytes
// can need much of the memory of the pod.
var linting sync.Mutex

// lint returns the faults of one HTML page, and whether it is a kit page. A
// panic in the lint is a fault too, so put always has an answer.
func lint(page string) (faults []fault, kit bool) {
	linting.Lock()
	defer linting.Unlock()
	faults = bound(guard(func() (found []fault) {
		found, kit = findFaults(page)
		return found
	}))
	return faults, kit
}

// bound keeps the texts of one answer under maxAnswer, also when a rule puts too
// much of the page in its text.
func bound(faults []fault) []fault {
	const line = "%d more faults are not shown. Fix these first."
	size := len(line) + 20
	for i, f := range faults {
		if size += len(f.text); size > maxAnswer {
			return append(faults[:i:i], fault{"more-faults", fmt.Sprintf(line, len(faults)-i)})
		}
	}
	return faults
}

func guard(find func() []fault) (faults []fault) {
	defer func() {
		if recover() != nil {
			faults = []fault{{"house-link", "The lint cannot read the page. Start again from the template tool's page."}}
		}
	}()
	return find()
}

func findFaults(page string) ([]fault, bool) {
	faults, kit := lintKit(page)
	emojiFix := emojiTextKit
	if !kit {
		emojiFix = emojiText
		if !houseLink.MatchString(page) {
			faults = append(faults, fault{"house-link", noHouseLink})
		}
	}
	if old := staleHouse(page); len(old) > 0 {
		faults = append(faults, fault{"old-house", fmt.Sprintf("The page links an old house version (%s); the newest is house-%d. Call the template tool and copy its link and script tags exactly.", strings.Join(old, ", "), newestHouse)})
	}
	if found := emoji(page); len(found) > 0 {
		faults = append(faults, fault{"emoji", fmt.Sprintf(emojiFix, strings.Join(found, " "))})
	}
	if kit {
		// The kit rules leave no place for a colour, and these two rules also
		// find a colour that a page shows as code.
		return faults, true
	}
	if names := rootPalette(page); len(names) > 0 {
		faults = append(faults, fault{"own-palette", fmt.Sprintf("A :root rule sets its own colour variables (%s). Remove them and use the house palette, such as var(--bg), var(--text) and var(--accent).", strings.Join(names, ", "))})
	}
	if found := colourLiterals(page); len(found) > 0 {
		faults = append(faults, fault{"own-colour", fmt.Sprintf("The page sets its own colours (%s). Remove them: the house files colour the page, diagrams and charts. In CSS use a house token with no fallback, such as var(--muted); in a chart set no color, and mark one bar with opacity.", strings.Join(found, ", "))})
	}
	return faults, false
}

// staleHouse returns up to maxNamed distinct house files older than newestHouse
// that the page references.
func staleHouse(page string) []string {
	var old named
	for m := range matches(houseRef, page) {
		n, err := strconv.Atoi(m[1])
		if err != nil || n >= newestHouse {
			continue
		}
		if old.add(clip(strings.TrimPrefix(m[0], "/_lib/"))); len(old) == maxNamed {
			break
		}
	}
	return old
}

// emoji returns up to maxNamed distinct emoji in the page.
func emoji(page string) []string {
	var found []string
	seen := map[rune]bool{}
	for _, r := range page {
		if !isEmoji(r) || seen[r] {
			continue
		}
		seen[r] = true
		found = append(found, string(r))
		if len(found) == maxNamed {
			break
		}
	}
	return found
}

// isEmoji reports whether r is in a block of emoji or pictographs.
func isEmoji(r rune) bool {
	switch {
	case r >= 0x1F000 && r <= 0x1FAFF: // pictographs, emoticons, flags, symbols
		return true
	case r >= 0x2600 && r <= 0x27BF: // miscellaneous symbols and dingbats
		return true
	case r == 0x2B50 || r == 0x2B55 || (r >= 0x2B05 && r <= 0x2B07) || r == 0x2B1B || r == 0x2B1C: // stars, circles, arrows
		return true
	case r == 0x231A || r == 0x231B || r == 0x23F0 || r == 0x23F3 || (r >= 0x23E9 && r <= 0x23EC): // watch, hourglass, media
		return true
	}
	return false
}

// rootPalette returns up to maxNamed colour variables that :root rules set.
func rootPalette(page string) []string {
	var names named
	for rule := range matches(rootRule, page) {
		for decl := range matches(customProp, rule[1]) {
			name, value := decl[1], decl[2]
			palette := paletteName.MatchString(name) && !sizeSuffix.MatchString(name)
			if !palette && !colourValue.MatchString(value) {
				continue
			}
			if names.add(clip(name)); len(names) == maxNamed {
				return names
			}
		}
	}
	return names
}

// The colour check reads the places a page sets colours: style blocks, style
// attributes, SVG paint attributes, Mermaid style lines and JSON chart specs.
// It reads the page only; the house files under /_lib/ never pass through it.
var (
	styleBlock  = regexp.MustCompile(`(?is)<style\b[^>]*>(.*?)</style>`)
	jsonScript  = regexp.MustCompile(`(?is)<script\b[^>]*\btype\s*=\s*["']?application/json\b[^>]*>(.*?)</script>`)
	mermaidPre  = regexp.MustCompile(`(?is)<pre\b[^>]*\bclass\s*=\s*["'][^"']*\bmermaid\b[^>]*>(.*?)</pre>`)
	mermaidLine = regexp.MustCompile(`(?im)^\s*(?:style|classDef|linkStyle)\b.*$`)
	// colourAttr matches a style attribute or an SVG or HTML paint attribute.
	colourAttr = regexp.MustCompile(`(?is)\s(style|fill|stroke|stop-color|flood-color|lighting-color|color|bgcolor)\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	declName   = regexp.MustCompile(`[A-Za-z-][A-Za-z0-9_-]*\s*:`)
	cssURL     = regexp.MustCompile(`(?i)url\([^)]*\)`)
	// colourLiteral matches a hex colour or the start of an rgb()-style
	// colour function.
	colourLiteral = regexp.MustCompile(`(?i)#(?:[0-9a-f]{8}|[0-9a-f]{6}|[0-9a-f]{3,4})\b|\b(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color)\(`)
	// wholeColour matches a value that is one colour literal.
	wholeColour = regexp.MustCompile(`(?i)^\s*(?:#(?:[0-9a-f]{8}|[0-9a-f]{6}|[0-9a-f]{3,4})|(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color)\(.*\))\s*$`)
)

// cssRules gives the selector and the body of each CSS rule that holds no other
// rule. A small page can have a million, so it copies nothing.
func cssRules(css string) iter.Seq2[string, string] {
	return func(yield func(string, string) bool) {
		selector, isOpen := "", false
		for {
			at := strings.IndexAny(css, "{}")
			if at < 0 {
				return
			}
			text, brace := css[:at], css[at]
			css = css[at+1:]
			if brace == '}' && isOpen && !yield(selector, text) {
				return
			}
			selector, isOpen = text, brace == '{'
		}
	}
}

// cssValues gives the name and the value of each declaration.
func cssValues(body string) iter.Seq2[string, string] {
	return func(yield func(string, string) bool) {
		for decl := range strings.SplitSeq(body, ";") {
			// Only a value with one of these can have a colour literal.
			if !strings.ContainsAny(decl, "#(") {
				continue
			}
			if at := declName.FindStringIndex(decl); at != nil && !yield(decl[at[0]:at[1]], decl[at[1]:]) {
				return
			}
		}
	}
}

// colourLiterals returns up to maxNamed distinct colour literals the page
// sets, in a stable order.
func colourLiterals(page string) []string {
	var found []string
	seen := map[string]bool{}
	add := func(lit string) {
		lit = strings.TrimSpace(lit)
		if strings.HasSuffix(lit, "(") {
			lit += "…)"
		}
		lit = clip(lit)
		key := strings.ToLower(lit)
		if seen[key] || len(found) == maxNamed {
			return
		}
		seen[key] = true
		found = append(found, lit)
	}
	// The search for a tag is much faster than the expression, and most pages
	// do not have each tag.
	lower := strings.ToLower(page)
	blocks := func(re *regexp.Regexp, tag string) iter.Seq[[]string] {
		if !strings.Contains(lower, tag) {
			return func(func([]string) bool) {}
		}
		return matches(re, page)
	}
	scan := func(text string) {
		for lit := range matches(colourLiteral, cssURL.ReplaceAllString(text, "")) {
			if add(lit[0]); len(found) == maxNamed {
				return
			}
		}
	}
	for block := range blocks(styleBlock, "<style") {
		for selector, body := range cssRules(block[1]) {
			root := strings.Contains(selector, ":root")
			for name, value := range cssValues(body) {
				// The private palette warning already names :root variables.
				if root && strings.HasPrefix(name, "--") {
					continue
				}
				if scan(value); len(found) == maxNamed {
					return found
				}
			}
		}
	}
	for attr := range matches(colourAttr, page) {
		if len(found) == maxNamed {
			return found
		}
		value := attr[2] + attr[3]
		if !strings.EqualFold(attr[1], "style") {
			if wholeColour.MatchString(value) {
				add(value)
			}
			continue
		}
		for _, v := range cssValues(value) {
			scan(v)
		}
	}
	for pre := range blocks(mermaidPre, "<pre") {
		for line := range matches(mermaidLine, pre[1]) {
			if scan(line[0]); len(found) == maxNamed {
				return found
			}
		}
	}
	for script := range blocks(jsonScript, "<script") {
		var spec any
		if json.Unmarshal([]byte(script[1]), &spec) == nil {
			specColours(spec, add)
		}
	}
	return found
}

// colourKeys are the chart spec keys whose strings set a colour. Other
// strings, such as a sort order or a filter value of "#8805", are labels.
var colourKeys = map[string]bool{
	"color": true, "fill": true, "stroke": true, "background": true,
	"range": true, "scheme": true, "colors": true,
}

// specColours calls add for each colour literal under a colour key in a
// chart spec. It skips inline data, where a value such as "#123" is a label.
func specColours(v any, add func(string)) {
	walkSpec(v, false, add)
}

func walkSpec(v any, inColour bool, add func(string)) {
	switch v := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			if k != "data" && k != "datasets" && k != "values" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			walkSpec(v[k], inColour || colourKeys[k], add)
		}
	case []any:
		for _, child := range v {
			walkSpec(child, inColour, add)
		}
	case string:
		if inColour && wholeColour.MatchString(v) {
			add(v)
		}
	}
}
