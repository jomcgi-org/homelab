package artifacts

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/net/html"
)

// The kit rules read a page that links house-3, the built kit of
// projects/shared/design-system/kit. They parse the page, because a rule that
// blocks must not be wrong about a good page.

const (
	artifactHost = "https://artifact.jomcgi.dev"
	kitCSS       = "/_lib/house-3.css"
	kitJS        = "/_lib/house-3.js"
)

// kitWordsFile comes from the build of the kit, so nobody keeps this list by
// hand. BUILD copies it into this package.
//
//go:embed kit-words.json
var kitWordsFile []byte

// kitWords are the class names and the data-state values of the kit.
var kitWords = readKitWords(kitWordsFile)

type words struct {
	classes map[string]bool
	states  []string
}

func readKitWords(file []byte) words {
	var w struct{ Classes, States []string }
	if err := json.Unmarshal(file, &w); err != nil || len(w.Classes) == 0 || len(w.States) == 0 {
		panic(fmt.Sprintf("kit-words.json has no classes or no states (%v)", err))
	}
	classes := map[string]bool{}
	for _, class := range w.Classes {
		classes[class] = true
	}
	return words{classes, w.States}
}

// kitPage returns the parsed page if it links the kit, else nil. The parser
// refuses a page with more than 512 elements inside each other.
func kitPage(page string) (*html.Node, error) {
	if !strings.Contains(page, kitCSS) {
		return nil, nil
	}
	// A reader without script sees the content of a noscript element.
	doc, err := html.ParseWithOptions(strings.NewReader(page), html.ParseOptionEnableScripting(false))
	if err != nil {
		return nil, err
	}
	for n := range doc.Descendants() {
		if n.Type == html.ElementNode && n.Data == "link" && isHouseFile(n, "href", kitCSS) {
			return doc, nil
		}
	}
	return nil, nil
}

// kitFaults returns the faults of a page that links the kit.
func kitFaults(doc *html.Node) []fault {
	var styles, scripts, classes, claims, sources, states named
	linked, figures := false, 0
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		switch {
		case n.Data == "style":
			styles.add("a style element")
		case n.Data == "link" && isStylesheet(n):
			if isHouseFile(n, "href", kitCSS) {
				linked = true
			} else {
				styles.add("the stylesheet " + quote(attr(n, "href")))
			}
		case n.Data == "script" && !isHouseFile(n, "src", kitJS):
			if src := attr(n, "src"); src != "" {
				scripts.add("the script " + quote(src))
			} else {
				scripts.add("a script element")
			}
		}
		for _, a := range n.Attr {
			if a.Key == "style" {
				styles.add("a style attribute on " + clip(n.Data))
			}
			if strings.HasPrefix(a.Key, "on") {
				scripts.add(clip(a.Key) + " on " + clip(n.Data))
			}
		}
		for _, class := range strings.Fields(attr(n, "class")) {
			if !kitWords.classes[class] {
				classes.add(clip(class))
			}
		}
		if isFigure(n) {
			figures++
			name := fmt.Sprintf("figure %d", figures)
			if !hasAttr(n, "data-load") && !holds(n, wordsIn("claim")) {
				claims.add(name)
			}
			// A flow has a key and no source line: it shows no measured data.
			if !holds(n, wordsIn("source")) && !holds(n, func(c *html.Node) bool { return hasClass(c, "flow") }) {
				sources.add(name)
			}
		}
		if hasAttr(n, "data-state") {
			state := attr(n, "data-state")
			if !slices.Contains(kitWords.states, state) {
				states.add(quote(state) + " is not a state")
			} else if !hasStateWord(n) {
				states.add(quote(state) + " has no word")
			}
		}
	}

	var faults []fault
	if !linked {
		faults = append(faults, fault{"house-link", noHouseLink})
	}
	add := func(rule string, found named, format string) {
		if len(found) > 0 {
			faults = append(faults, fault{rule, fmt.Sprintf(format, strings.Join(found, ", "))})
		}
	}
	add("own-style", styles, "The page has its own style (%s). Remove it: the kit styles each piece, and the only stylesheet is "+kitCSS+".")
	add("own-script", scripts, "The page has its own script (%s). Remove it and use a piece of the kit: tabs, a segmented control, rows or a table that sorts. A page that needs its own program is not an artifact page.")
	add("unknown-class", classes, "The kit does not have these classes: %s. Use the classes of its pieces, or remove the class.")
	add("figure-claim", claims, `A figure has no claim (%s). Put the finding, with its numbers, in <figcaption class="claim">. If the figure has no data, set data-load="empty" or data-load="failed" on it.`)
	add("figure-source", sources, `A figure has no source line (%s). Put the source, the metric, the units and the dates in <p class="source">, the last part of the figure.`)
	add("state-word", states, `A state is a mark of the kit and its word, such as <span class="state" data-state="failed">Failed</span> (%s). Write the word, and use one of these values: `+strings.Join(kitWords.states, ", ")+".")
	return faults
}

// hasStateWord reports whether an element with a data-state has the word of
// its mark. A step has the word in its .step-state. Only a .state and a step
// have a mark.
func hasStateWord(n *html.Node) bool {
	if hasClass(n, "state") {
		return hasWords(n)
	}
	if n.Data == "li" && n.Parent != nil && hasClass(n.Parent, "steps") {
		return holds(n, wordsIn("step-state"))
	}
	return true
}

func isFigure(n *html.Node) bool { return n.Data == "figure" && hasClass(n, "figure") }

func isStylesheet(link *html.Node) bool {
	return slices.Contains(strings.Fields(strings.ToLower(attr(link, "rel"))), "stylesheet")
}

// isHouseFile reports whether the attribute is the URL of a house file, with
// or without the host of the artifacts. A query or a fragment changes no file.
func isHouseFile(n *html.Node, key, path string) bool {
	url := strings.TrimPrefix(strings.TrimSpace(attr(n, key)), artifactHost)
	if end := strings.IndexAny(url, "?#"); end >= 0 {
		url = url[:end]
	}
	return url == path
}

// holds reports whether an element inside n passes the test. A figure inside n
// has parts of its own, so it does not count.
func holds(n *html.Node, test func(*html.Node) bool) bool {
	for c := range n.ChildNodes() {
		if c.Type == html.ElementNode && !isFigure(c) && (test(c) || holds(c, test)) {
			return true
		}
	}
	return false
}

func wordsIn(class string) func(*html.Node) bool {
	return func(n *html.Node) bool { return hasClass(n, class) && hasWords(n) }
}

// hasWords reports whether the text of n has a letter or a digit.
func hasWords(n *html.Node) bool {
	for c := range n.Descendants() {
		if c.Type == html.TextNode && strings.ContainsFunc(c.Data, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
			return true
		}
	}
	return false
}

func hasClass(n *html.Node, class string) bool {
	return slices.Contains(strings.Fields(attr(n, "class")), class)
}

func hasAttr(n *html.Node, key string) bool {
	return slices.ContainsFunc(n.Attr, func(a html.Attribute) bool { return a.Key == key })
}

// attr returns the first value of the attribute, as a browser does.
func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// named holds up to maxNamed distinct items, in the order of the page.
type named []string

func (n *named) add(item string) {
	if len(*n) < maxNamed && !slices.Contains(*n, item) {
		*n = append(*n, item)
	}
}

// clip keeps a name from the page short in the answer.
func clip(s string) string {
	if r := []rune(s); len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return s
}

func quote(s string) string { return fmt.Sprintf("%q", clip(s)) }
