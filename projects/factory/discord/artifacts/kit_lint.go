package artifacts

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/net/html"
)

// The kit rules read a page that links house-3, the built kit of
// projects/shared/design-system/kit. One pass reads the tokens of the page and
// builds no tree: a parser copies open elements, so a small page can make a
// tree of many GiB. The pass keeps only the open elements, maxDepth at most,
// and does constant work for each token besides reading its text and its
// attributes.
//
// A rule can block, so it must not find a fault in a good page. The rules for
// a tag and its attributes, own-style, own-script and unknown-class, need no
// open element. The rules for the content of an element are figure-claim,
// figure-source and state-word. For them the pass must know where a browser
// ends an element. It knows this while the end tags are in order, and where
// HTML makes an end tag optional (see parents). At the first tag that breaks
// this the pass is lost, and it judges no content from there on. So a wrong tag
// can hide a fault of the content, and it cannot make one.

const (
	artifactHost = "https://artifact.jomcgi.dev"
	kitCSS       = "/_lib/house-3.css"
	kitJS        = "/_lib/house-3.js"

	// asciiSpace is the white space of HTML. A no-break space is not in it.
	asciiSpace = " \t\n\f\r"

	// maxDepth is how many elements can be open at one time.
	maxDepth = 512

	// maxAttrs is how many attributes a tag can have. The tokenizer keeps its
	// table of names, and each later tag pays for the size of that table.
	maxAttrs = 256

	// The hashes of the two files, as sri_test.py of the libs pins them.
	kitCSSHash = "sha384-umrzYOoiyKdiPgJbFHcPQkTugM9nM01I1NKK64WWzHN0BJOK1d2s7BCQMzS/1Qvr"
	kitJSHash  = "sha384-ign6sJkxzQiKcr09uW8kthPmW9xdRGUw5Bu0cbzYV1mhVqfmIjbg01DXJDY/LJYx"

	// The two tags of a kit page. The render gate takes only the absolute address,
	// and a browser refuses a file with another hash.
	kitLinkTag   = `<link rel="stylesheet" href="` + artifactHost + kitCSS + `" integrity="` + kitCSSHash + `" crossorigin="anonymous" />`
	kitScriptTag = `<script defer src="` + artifactHost + kitJS + `" integrity="` + kitJSHash + `" crossorigin="anonymous"></script>`

	kitTagText = `A tag of a house file is not exact (%s). Write the two tags exactly so, in the head: ` + kitLinkTag + ` and ` + kitScriptTag + `.`

	otherLinkText = `The page has a link element that is not the house style sheet (%s). Remove it. A page has one link element: ` + kitLinkTag + `. A link that a reader follows is an <a href>.`

	kitScriptText = `The house script is not closed, or it has text in it. Close the house script with </script> and write nothing in it: ` + kitScriptTag + `.`
)

// kitWordsFile is frozen with house-3: it is the list that the build of the kit
// made for that style sheet.
//
//go:embed house-3/kit-words.json
var kitWordsFile []byte

// kitWords are the class names of the kit, and its data-state values for a state
// and for a step.
var kitWords = readKitWords(kitWordsFile)

type words struct {
	classes map[string]bool
	states  []string
	steps   []string
}

func readKitWords(file []byte) words {
	var w struct{ Classes, States, Steps []string }
	if err := json.Unmarshal(file, &w); err != nil || len(w.Classes) == 0 || len(w.States) == 0 || len(w.Steps) == 0 {
		panic(fmt.Sprintf("kit-words.json has no classes, no states or no steps (%v)", err))
	}
	return words{set(w.Classes...), w.States, w.Steps}
}

// houseTag is the exact form of a tag that names a house file.
type houseTag struct {
	attribute  string // the attribute that has the address
	path, hash string // of the file
	attributes map[string]bool
	// text matches the attribute with the exact address in the text of the tag.
	// The render gate looks for the house link with a pattern of its own (fontsOf
	// in gate/worker.mjs), and only then checks that the page loads the kit fonts.
	// That pattern accepts each link text that this one accepts.
	text *regexp.Regexp
}

func newHouseTag(attribute, path, hash string, attributes ...string) houseTag {
	const space = "[" + asciiSpace + "]*"
	return houseTag{attribute, path, hash, set(attributes...),
		regexp.MustCompile("(?i:" + attribute + ")" + space + "=" + space + `["']?` + regexp.QuoteMeta(artifactHost+path))}
}

func set(names ...string) map[string]bool {
	out := map[string]bool{}
	for _, name := range names {
		out[name] = true
	}
	return out
}

var (
	// voidTags have no content and no end tag.
	voidTags = set("area", "base", "basefont", "bgsound", "br", "col", "embed", "frame", "hr", "img", "input",
		"keygen", "link", "meta", "param", "source", "track", "wbr")

	// programTags run a program, load another page or a medium, or change what the
	// page loads. A browser and the lint can read noscript, frameset, noembed,
	// noframes, plaintext and xmp, or what follows them, in different ways. No kit
	// page needs one of these elements.
	programTags = set("applet", "audio", "base", "embed", "fencedframe", "frame", "frameset", "iframe", "model",
		"noembed", "noframes", "noscript", "object", "plaintext", "portal", "video", "xmp")

	// metaNames are the names of a meta that change what a browser sends or asks for.
	metaNames = set("apple-itunes-app", "referrer")

	// lookTags and lookAttrs set a look with no stylesheet.
	lookTags = set("basefont", "big", "blink", "center", "font", "marquee", "math", "strike", "style", "svg", "tt")

	lookAttrs = set("align", "background", "bgcolor", "border", "cellpadding", "cellspacing", "color", "face",
		"hspace", "nowrap", "style", "valign", "vspace")

	// sizeTags take the old width and height attributes.
	sizeTags = set("col", "colgroup", "hr", "pre", "table", "td", "th", "tr")

	urlAttrs = set("action", "formaction", "href", "xlink:href")

	// houseTags are the tags that can name a house file.
	houseTags = map[string]houseTag{
		"link":   newHouseTag("href", kitCSS, kitCSSHash, "crossorigin", "href", "integrity", "rel"),
		"script": newHouseTag("src", kitJS, kitJSHash, "crossorigin", "defer", "integrity", "src"),
	}

	// noData are the data-load values of a figure that has no data.
	noData = set("empty", "failed", "loading")

	// parents are the elements whose end also ends an open child with this name.
	// An element of another name, or with another parent, needs its own end tag.
	parents = map[string]map[string]bool{
		"dd":       set("dl", "div"),
		"dt":       set("dl", "div"),
		"li":       set("menu", "ol", "ul"),
		"option":   set("select"),
		"colgroup": set("table"),
		"tbody":    set("table"),
		"thead":    set("table"),
		"tfoot":    set("table"),
		"tr":       set("table", "tbody", "tfoot", "thead"),
		"td":       set("table", "tbody", "tfoot", "thead", "tr"),
		"th":       set("table", "tbody", "tfoot", "thead", "tr"),
		"p": set("address", "article", "aside", "blockquote", "dd", "details", "dialog", "div", "dt", "fieldset",
			"figcaption", "figure", "footer", "form", "header", "hgroup", "li", "main", "nav", "section", "td", "th"),
	}

	// The start tag of a pBlock ends an open p.
	pBlocks = set("address", "article", "aside", "blockquote", "center", "dd", "details", "dialog", "dir", "div",
		"dl", "dt", "fieldset", "figcaption", "figure", "footer", "form", "h1", "h2", "h3", "h4", "h5", "h6",
		"header", "hgroup", "hr", "li", "listing", "main", "menu", "nav", "ol", "p", "plaintext", "pre", "search",
		"section", "summary", "table", "ul", "xmp")

	headings = set("h1", "h2", "h3", "h4", "h5", "h6")

	// tableParts are the parts of a table, each with the elements that can hold
	// it. The start tag of a part ends each element inside the nearest of them.
	tableParts = map[string][]string{
		"caption":  {"table"},
		"col":      {"colgroup", "table"},
		"colgroup": {"table"},
		"tbody":    {"table"},
		"tfoot":    {"table"},
		"thead":    {"table"},
		"tr":       {"tbody", "thead", "tfoot", "table"},
		"td":       {"tr", "tbody", "thead", "tfoot", "table"},
		"th":       {"tr", "tbody", "thead", "tfoot", "table"},
	}

	// onlyParts hold only parts of a table.
	onlyParts = set("colgroup", "table", "tbody", "tfoot", "thead", "tr")

	// strays are start tags with rules of their own that no kit page needs.
	strays = set("frameset", "math", "optgroup", "rb", "rp", "rt", "rtc", "svg")
)

// open is an open element, with the facts that a rule needs. An index is the
// place of another open element, or -1.
type open struct {
	name    string
	same    int // the nearest open element outside it with the same name
	figure  int // the nearest figure outside it
	step    int // the nearest step outside it
	drawing bool
	kitJS   bool // the house script

	words                        bool // its text has a letter or a digit
	steps, claim, source, stepWd bool // it has this class

	state string // the data-state of a .state, which needs a word

	stepState string // the data-state of a step, which needs a .step-state
	stepNamed bool

	number                      int  // the place of a figure in the page
	hasData                     bool // a figure with data needs a claim
	hasClaim, hasSource, isFlow bool
}

// kitPass reads the tokens of one page.
type kitPass struct {
	open []open
	last map[string]int // the nearest open element with each name
	// lost is set at the first tag where a browser can have other elements open.
	lost    bool
	figures int
	tooDeep bool
	tooWide bool
	// scriptText says that the house script has text or no end tag. The page after
	// its start tag is then probably script text too.
	scriptText bool
	// After a select or a template, a browser and the lint can read some elements
	// in different ways. A page has none of them there.
	hadSelect, hadTemplate bool

	kit                                                                      bool
	inexact, links, styles, scripts, classes, claims, sources, states, steps named
}

// lintKit returns the faults of the kit rules, and whether the page links the
// kit. Without that link the page has no kit fault, but for a tag with too many
// attributes, which ends the pass.
func lintKit(page string) ([]fault, bool) {
	k := kitPass{last: map[string]int{}}
	z := html.NewTokenizer(strings.NewReader(page))
	for {
		switch tt := z.Next(); tt {
		case html.ErrorToken:
			if !k.kit {
				return nil, false
			}
			if n := len(k.open); n > 0 && k.open[n-1].kitJS {
				k.scriptText = true // The page ends before the end tag of the script.
			}
			for len(k.open) > 0 && !k.tooDeep {
				k.pop()
			}
			return k.faults(), true
		case html.TextToken:
			if n := len(k.open); n > 0 && !k.tooDeep && !k.open[n-1].words {
				text := z.Text()
				k.open[n-1].words = bytes.ContainsFunc(text, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
				if k.open[n-1].kitJS && len(bytes.TrimSpace(text)) > 0 {
					k.kit, k.scriptText = true, true // Its text can hold the link.
				}
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			if k.start(z, tt == html.SelfClosingTagToken); k.tooWide {
				return []fault{{"house-link", fmt.Sprintf("The lint cannot read the page: a tag has more than %d attributes. Remove the attributes that the page does not need.", maxAttrs)}}, true
			}
		case html.EndTagToken:
			if name, _ := z.TagName(); !k.tooDeep {
				k.end(string(name))
			}
		}
	}
}

func (k *kitPass) start(z *html.Tokenizer, selfClosing bool) {
	tag, more := z.TagName()
	name := string(tag)
	e := open{name: name, figure: -1, step: -1, hasData: true}
	var rel, href, src, state, integrity, crossorigin string
	house, canBeHouse := houseTags[name]
	var raw []byte // the text of a link or a script tag, before the tokenizer changes it
	if canBeHouse {
		raw = bytes.Clone(z.Raw())
	}
	var extra named // the attributes that the house tag with this name does not have
	var hasState, isState, flow bool
	for n := 0; more; n++ {
		if n == maxAttrs {
			k.tooWide = true
			return
		}
		var key, val []byte
		key, val, more = z.TagAttr()
		switch string(key) {
		case "class":
			for class := range bytes.FieldsSeq(val) {
				if !kitWords.classes[string(class)] && len(k.classes) < maxNamed {
					k.classes.add(clip(string(class)))
				}
				switch string(class) {
				case "claim":
					e.claim = true
				case "flow":
					flow = true
				case "source":
					e.source = true
				case "state":
					isState = true
				case "step-state":
					e.stepWd = true
				case "steps":
					e.steps = true
				}
			}
		case "crossorigin":
			crossorigin = string(val)
		case "data-load":
			e.hasData = !noData[string(val)]
		case "data-state":
			state, hasState = string(val), true
		case "href":
			href = string(val)
		case "http-equiv":
			if name == "meta" {
				k.scripts.add("http-equiv on <meta>")
			}
		case "integrity":
			integrity = string(val)
		case "name":
			if value := strings.ToLower(strings.TrimSpace(string(val))); name == "meta" && metaNames[value] {
				k.scripts.add("the name ", value, " on <meta>")
			}
		case "rel":
			rel = strings.ToLower(string(val))
		case "src":
			src = string(val)
		}
		if canBeHouse && !house.attributes[string(key)] {
			extra.add(clip(string(key)))
		}
		if lookAttrs[string(key)] || sizeTags[name] && (string(key) == "width" || string(key) == "height") {
			k.styles.add(string(key), " on ", tagName(name))
		}
		if isProgramAttr(key) && len(k.scripts) < maxNamed {
			k.scripts.add(clip(string(key)), " on ", tagName(name))
		}
		if urlAttrs[string(key)] && isProgram(val) {
			k.scripts.add("a javascript: address in ", string(key), " on ", tagName(name))
		}
	}

	switch {
	case name == "link" && isHouseFile(href, kitCSS):
		k.kit = true
		k.checkHouseTag(name, href, integrity, crossorigin, raw, extra)
		k.checkHouseLink(tokens(rel))
	case name == "link" && slices.Contains(tokens(rel), "stylesheet"):
		k.styles.add("the stylesheet ", quote(href))
	case name == "link":
		k.links.add("rel ", quote(rel))
	case name == "script" && src != "" && !isHouseFile(src, kitJS):
		k.scripts.add("the script ", quote(src))
	case name == "script" && src != "":
		e.kitJS = true
		k.checkHouseTag(name, src, integrity, crossorigin, raw, extra)
	case name == "script", programTags[name]:
		k.scripts.add(tagName(name))
	}
	if lookTags[name] {
		k.styles.add(tagName(name))
	}

	// Browsers do not agree on these elements after a select, so each is a fault,
	// and the lint also reads the content, to name each fault in it.
	switch name {
	case "select":
		k.hadSelect = true
	case "template":
		k.hadTemplate = true
	case "col":
		if k.hadTemplate {
			k.scripts.add("<col> after a <template>")
		}
	case "noembed", "noframes", "plaintext", "title", "xmp":
		if k.hadSelect {
			k.scripts.add(tagName(name), " after a <select>")
			z.NextIsNotRawText()
		}
	}

	if k.tooDeep {
		return // Only a link of the kit still counts.
	}
	if name == "html" || name == "head" || name == "body" || name == "form" && k.isOpen("form") {
		return // A page has one of each, and a browser drops the next one.
	}
	if tableParts[name] != nil && !k.isOpen("table") {
		k.lost = k.lost || k.isOpen("template") // Only there a browser keeps it.
		return
	}
	k.endBefore(name)
	top := len(k.open) - 1
	if voidTags[name] || selfClosing && (name == "svg" || name == "math" || top >= 0 && k.open[top].drawing) {
		return
	}
	if len(k.open) == maxDepth {
		k.tooDeep = true
		return
	}

	at := len(k.open)
	e.same = k.place(name)
	e.drawing = name == "svg" || name == "math"
	isStep := false
	if top >= 0 {
		outer := &k.open[top]
		e.figure, e.step = outer.figure, outer.step
		if outer.number > 0 {
			e.figure = top
		}
		if outer.stepState != "" {
			e.step = top
		}
		e.drawing = e.drawing || outer.drawing
		isStep = !k.lost && name == "li" && outer.steps && (outer.name == "ol" || outer.name == "ul")
	}
	// Nothing in a template shows, so its content is not judged.
	if !k.isOpen("template") {
		// On each other element a data-state is free, such as the key of a filter.
		if hasState && (isState || isStep) {
			if isState && slices.Contains(kitWords.states, state) {
				e.state = state
			} else if isState {
				k.states.add(quote(state), " is not a state")
			}
			if isStep && slices.Contains(kitWords.steps, state) {
				e.stepState = state
			} else if isStep {
				k.steps.add(quote(state), " is not a step")
			}
		}
		if name == "figure" {
			k.figures++
			e.number = k.figures
		}
	}
	if flow && e.figure >= 0 {
		k.open[e.figure].isFlow = true
	}
	k.open = append(k.open, e)
	k.last[name] = at
}

// place returns the place of the nearest open element with one of the names, or -1.
func (k *kitPass) place(names ...string) int {
	nearest := -1
	for _, name := range names {
		if at, ok := k.last[name]; ok {
			nearest = max(nearest, at)
		}
	}
	return nearest
}

func (k *kitPass) isOpen(name string) bool { return k.place(name) >= 0 }

func (k *kitPass) topName() string {
	if n := len(k.open); n > 0 {
		return k.open[n-1].name
	}
	return ""
}

// endBefore ends the elements that the start tag ends in a browser.
func (k *kitPass) endBefore(name string) {
	switch {
	case (name == "a" || name == "button" || name == "nobr") && k.isOpen(name), // It ends the outer one.
		headings[name] && headings[k.topName()], // It ends the outer one.
		name == "table" && k.isOpen("p"),        // It ends the p only in a page with a doctype.
		name != "option" && k.isOpen("select"),  // Not the same in each browser.
		strays[name]:
		k.lost = true
	}

	if at := k.place("p"); at >= 0 && pBlocks[name] {
		k.closeTo(at)
	}
	switch name {
	case "li":
		if at := k.place("li"); at > k.place("menu", "ol", "ul") {
			k.closeTo(at)
		}
	case "dd", "dt":
		if at := k.place("dd", "dt"); at > k.place("dl") {
			k.closeTo(at)
		}
	case "option":
		if at := k.place("option"); at >= 0 {
			k.closeTo(at)
		}
	}
	if holders := tableParts[name]; holders != nil {
		k.closeTo(k.place(holders...) + 1)
	} else if onlyParts[k.topName()] {
		k.lost = true // A browser puts the element before the table.
	}
}

// end closes the nearest open element with the name, and each one inside it.
func (k *kitPass) end(name string) {
	if at := k.place(name); at >= 0 {
		k.closeTo(at)
	} else if tableParts[name] != nil || headings[name] {
		// It can end a tr or a tbody that has no tag, or a heading of another level.
		k.lost = true
	}
}

// closeTo ends the open elements from this place on. Each one inside the first
// must be an element that needs no end tag there.
func (k *kitPass) closeTo(at int) {
	for i := at + 1; i < len(k.open); i++ {
		if !parents[k.open[i].name][k.open[i-1].name] {
			k.lost = true
		}
	}
	for len(k.open) > at {
		k.pop()
	}
}

// pop ends the last open element, gives its facts to the elements outside it,
// and judges it.
func (k *kitPass) pop() {
	at := len(k.open) - 1
	e := k.open[at]
	k.open = k.open[:at]
	if e.same >= 0 {
		k.last[e.name] = e.same
	} else {
		delete(k.last, e.name)
	}
	if e.words {
		if at > 0 {
			k.open[at-1].words = true
		}
		if e.figure >= 0 {
			figure := &k.open[e.figure]
			figure.hasClaim = figure.hasClaim || e.claim
			figure.hasSource = figure.hasSource || e.source
		}
		if e.step >= 0 && e.stepWd {
			k.open[e.step].stepNamed = true
		}
	}
	if k.lost {
		return
	}
	if e.state != "" && !e.words {
		k.states.add(quote(e.state), " has no word")
	}
	if e.stepState != "" && !e.stepNamed {
		k.steps.add(quote(e.stepState), " has no word")
	}
	if e.number > 0 && e.hasData && !e.hasClaim {
		k.claims.add(fmt.Sprintf("figure %d", e.number))
	}
	// A flow has a key and no source line: it shows no measured data.
	if e.number > 0 && !e.hasSource && !e.isFlow {
		k.sources.add(fmt.Sprintf("figure %d", e.number))
	}
}

func (k *kitPass) faults() []fault {
	if k.tooDeep {
		return []fault{{"house-link", fmt.Sprintf("The lint cannot read the page: it has more than %d elements inside each other. Write the end tag of each element.", maxDepth)}}
	}
	var faults []fault
	if k.scriptText {
		faults = append(faults, fault{"own-script", kitScriptText})
	}
	add := func(rule string, found named, format string) {
		if len(found) > 0 {
			faults = append(faults, fault{rule, fmt.Sprintf(format, strings.Join(found, ", "))})
		}
	}
	add("house-link", k.inexact, kitTagText)
	add("house-link", k.links, otherLinkText)
	add("own-style", k.styles, "The page has its own style (%s). Remove it: the kit styles each piece, and the only stylesheet is "+artifactHost+kitCSS+". A cell with a number has the class num. The kit also makes each drawing: put the data in a table with data-chart, or write a list with the class flow.")
	add("own-script", k.scripts, "The page has its own script, or an element or an attribute that no kit page uses (%s). Remove it and use a piece of the kit: tabs, a segmented control, rows or a table that sorts. A page that needs its own program is not an artifact page.")
	add("unknown-class", k.classes, "The kit does not have these classes: %s. Use the classes of its pieces, or remove the class.")
	add("figure-claim", k.claims, `A figure has no claim (%s). Put the finding, with its numbers, in <figcaption class="claim">. If the figure has no data, set data-load="empty" or data-load="failed" on it.`)
	add("figure-source", k.sources, `A figure has no source line (%s). Put the source, the metric, the units and the dates in <p class="source">, the last part of the figure.`)
	add("state-word", k.states, `A state is a mark of the kit and its word, such as <span class="state" data-state="failed">Failed</span> (%s). Write the word, and use one of these values: `+strings.Join(kitWords.states, ", ")+".")
	add("state-word", k.steps, `A step has a mark of the kit and its word, such as <li data-state="done"><h3>Build</h3><span class="step-state">Done</span></li> (%s). Write the word in <span class="step-state">, and use one of these values: `+strings.Join(kitWords.steps, ", ")+".")
	return faults
}

// checkHouseTag finds what is wrong with a tag that names a house file. The
// tokenizer decodes an address and drops an attribute that comes a second time,
// so the checks for these two read the text of the tag. The count of an
// attribute also finds its name inside another word.
func (k *kitPass) checkHouseTag(name, address, integrity, crossorigin string, raw []byte, extra named) {
	house := houseTags[name]
	add := func(parts ...string) { k.inexact.add(tagName(name) + strings.Join(parts, "")) }
	if !strings.HasPrefix(strings.Trim(address, asciiSpace), artifactHost) {
		add(" has no host in its address")
	} else if address != artifactHost+house.path || !house.text.Match(raw) {
		add(" does not have the exact address")
	}
	if bytes.IndexByte(raw, '&') >= 0 {
		add(" has a & in its text: write each value as plain text, with no character reference")
	}
	if integrity != house.hash {
		add(" does not have the integrity hash of its file")
	}
	if crossorigin != "anonymous" {
		add(` does not have crossorigin="anonymous"`)
	}
	raw = bytes.ToLower(raw)
	for _, attribute := range []string{house.attribute, "integrity", "crossorigin"} {
		if bytes.Count(raw, []byte(attribute)) > 1 {
			add(" has ", attribute, " more than one time")
		}
	}
	// A house tag is outside each template. When the pass is lost after the start
	// of a template, it does not know where that template ends.
	if k.isOpen("template") {
		add(" is inside a <template>")
	} else if k.hadTemplate && k.lost {
		add(" is after a <template>, and the lint cannot follow the order of the tags before it: move it into the head, before each <template>")
	}
	for _, attribute := range extra {
		add(" has the attribute ", attribute)
	}
}

// checkHouseLink finds what else can stop a browser from applying the style sheet.
func (k *kitPass) checkHouseLink(rel []string) {
	if !slices.Equal(rel, []string{"stylesheet"}) {
		k.inexact.add(`<link> does not have rel="stylesheet"`)
	}
	if k.hadSelect {
		k.inexact.add("<link> is after a <select>")
	}
}

// tokens splits a value at the white space of HTML, as a browser does.
func tokens(value string) []string {
	return strings.FieldsFunc(value, func(r rune) bool { return strings.ContainsRune(asciiSpace, r) })
}

// isHouseFile reports whether the address names a house file, so that its tag
// gets the rules of a house tag. The address need not be exact: it can have no
// host, a query, a fragment, or white space around it.
func isHouseFile(address, path string) bool {
	address = strings.TrimPrefix(strings.Trim(address, asciiSpace), artifactHost)
	if end := strings.IndexAny(address, "?#"); end >= 0 {
		address = address[:end]
	}
	return address == path
}

// isProgramAttr reports whether an attribute runs a program, changes what a
// browser sends, or makes a shadow root.
func isProgramAttr(key []byte) bool {
	return bytes.HasPrefix(key, []byte("on")) || bytes.HasPrefix(key, []byte("attribution")) ||
		bytes.HasPrefix(key, []byte("shadowroot")) || string(key) == "referrerpolicy"
}

// isProgram reports whether a browser runs the address as a program. It drops
// spaces and control characters before the address, and tabs and line breaks in
// each place.
func isProgram(address []byte) bool {
	rest := "javascript:"
	for _, c := range address {
		if c == '\t' || c == '\n' || c == '\r' || c <= ' ' && len(rest) == len("javascript:") {
			continue
		}
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != rest[0] {
			return false
		}
		if rest = rest[1:]; rest == "" {
			return true
		}
	}
	return false
}

// named holds up to maxNamed distinct items.
type named []string

func (n *named) add(parts ...string) {
	if len(*n) == maxNamed {
		return
	}
	if item := strings.Join(parts, ""); !slices.Contains(*n, item) {
		*n = append(*n, item)
	}
}

// clip keeps a name from the page short in the answer.
func clip(s string) string { return clipTo(s, 60) }

// clipTo cuts s after most characters.
func clipTo(s string, most int) string {
	count := 0
	for i := range s {
		if count == most {
			return s[:i] + "…"
		}
		count++
	}
	return s
}

func quote(s string) string { return fmt.Sprintf("%q", clip(s)) }

func tagName(name string) string { return "<" + clip(name) + ">" }
