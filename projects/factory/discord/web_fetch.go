package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jomcgi/homelab/projects/factory/discord/fetch"
)

// web_fetch lets a turn read one web page that a person or a search named:
//
//	model -> web_fetch(url, focus) -> the URL is in the turn's list? -> bosun-fetch
//	  -> visible text -> InspectExternal (external_inspect.go) -> summary -> model
//
// The list holds the URLs of the tagging message, of the message it replies to,
// and of the sources of the turn's own searches. So the model cannot make a URL
// that carries private text to a site.

const (
	// maxTurnFetches bounds the pages of one turn.
	maxTurnFetches = 2
	// webFetchTimeout bounds one call of the tool: the page and its inspection.
	webFetchTimeout = 45 * time.Second
	// webFetchHTTPTimeout bounds the page. bosun-fetch ends its fetch before that.
	webFetchHTTPTimeout = 20 * time.Second
	// maxWebFetchResponse has room for 32 KiB of text in which JSON escapes each byte.
	maxWebFetchResponse = 128 << 10
	// maxMessageURLs bounds the URLs of one message, and maxTurnURLs those of a turn.
	maxMessageURLs = 20
	maxTurnURLs    = 100
)

// WebFetcher reads the text of a public web page (WebFetchClient).
type WebFetcher interface {
	FetchPage(ctx context.Context, url string) (fetch.Page, error)
}

// webFetchTransport uses no proxy, so a URL of a message goes to bosun-fetch only.
var webFetchTransport http.RoundTripper = func() http.RoundTripper {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	return t
}()

// WebFetchClient calls POST /fetch of bosun-fetch (projects/factory/discord/fetch).
type WebFetchClient struct {
	// BaseURL is the address of bosun-fetch, without /fetch.
	BaseURL string
}

// FetchPage asks bosun-fetch for one page. A page that was not read is a
// *fetch.Error. The other errors are fixed texts, because those of net/http hold
// the address. It follows no redirect.
// invariant: HOME-2799-6
func (c *WebFetchClient) FetchPage(ctx context.Context, url string) (fetch.Page, error) {
	body, err := json.Marshal(fetch.Request{URL: url})
	if err != nil {
		return fetch.Page{}, errors.New("web_fetch: request not encoded")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.BaseURL, "/")+"/fetch", bytes.NewReader(body))
	if err != nil {
		return fetch.Page{}, errors.New("web_fetch: request not made")
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{
		Transport:     webFetchTransport,
		Timeout:       webFetchHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return fetch.Page{}, errors.New("web_fetch: no response from the fetcher")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxWebFetchResponse+1))
	if err != nil {
		return fetch.Page{}, errors.New("web_fetch: response not readable")
	}
	if len(data) > maxWebFetchResponse {
		return fetch.Page{}, errors.New("web_fetch: response too long")
	}
	switch resp.StatusCode {
	case http.StatusOK:
		var page fetch.Page
		if json.Unmarshal(data, &page) != nil || page.Text == "" {
			return fetch.Page{}, errors.New("web_fetch: response is no page")
		}
		return page, nil
	case http.StatusTooManyRequests:
		return fetch.Page{}, &fetch.Error{Reason: fetch.ReasonBusy}
	case http.StatusUnprocessableEntity:
		var refused struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &refused)
		if _, known := webFetchErrors[refused.Error]; known {
			return fetch.Page{}, &fetch.Error{Reason: refused.Error}
		}
	}
	return fetch.Page{}, fmt.Errorf("web_fetch: HTTP %d", resp.StatusCode)
}

// webFetchErrors say to the model why a page was not read.
var webFetchErrors = map[string]string{
	fetch.ReasonBadURL:      "That is not the address of a public web page.",
	fetch.ReasonBlocked:     "That address is not public, so it was not opened.",
	fetch.ReasonRedirect:    "The page redirects to an address that is not allowed.",
	fetch.ReasonUnreachable: "The site did not answer.",
	fetch.ReasonTimeout:     "The page took too long.",
	fetch.ReasonStatus:      "The site did not give the page: it answered with an error.",
	fetch.ReasonUnsupported: "The page is no text: files such as PDFs, images and downloads are not supported.",
	fetch.ReasonUnreadable:  "The page could not be read.",
	fetch.ReasonNoText:      "The page has no readable text. It may need a browser or a sign-in.",
	fetch.ReasonBusy:        "The page reader is busy; try again shortly.",
}

// urlAllowlist holds the URLs that web_fetch may open in one turn. A nil list takes
// none and has none.
type urlAllowlist struct {
	mu   sync.Mutex
	urls map[string]bool
}

func newURLAllowlist(urls []string) *urlAllowlist {
	l := &urlAllowlist{urls: map[string]bool{}}
	for _, u := range urls {
		l.add(u)
	}
	return l
}

func (l *urlAllowlist) add(raw string) {
	u, err := normalURL(raw)
	if l == nil || err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.urls) < maxTurnURLs {
		l.urls[u] = true
	}
}

// has reports whether the list has exactly this normal URL.
func (l *urlAllowlist) has(normal string) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.urls[normal]
}

// normalURL is the form in which URLs are compared and opened: a public URL with
// its scheme and host in lowercase and without a fragment. Path and query stay.
func normalURL(raw string) (string, error) {
	u, err := fetch.ValidatePublicURL(raw)
	if err != nil {
		return "", err
	}
	u.Fragment, u.RawFragment = "", ""
	return u.String(), nil
}

// turnURLs are the URLs that people gave a turn: in its message and in the one
// that it replies to.
func turnURLs(m Message) []string {
	urls := messageURLs(m.Content)
	if r := m.Referenced; m.Type == 19 && r != nil {
		urls = append(urls, messageURLs(r.Content)...)
	}
	return urls
}

// messageURLs finds the URLs of a Discord message. <https://...> holds one as it
// is. Another one ends before whitespace, a quote, a bracket that it does not open,
// and the punctuation of the sentence.
func messageURLs(text string) []string {
	var urls []string
	for at := 0; at < len(text) && len(urls) < maxMessageURLs; {
		start := indexURL(text[at:])
		if start < 0 {
			break
		}
		start += at
		rest := text[start:]
		size := strings.IndexFunc(rest, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune("<>\"`|", r)
		})
		if size < 0 {
			size = len(rest)
		}
		link := rest[:size]
		if inAngles := start > 0 && text[start-1] == '<' && strings.HasPrefix(rest[size:], ">"); !inAngles {
			link = strings.TrimRight(balanced(link), ".,;:!?'*~")
		}
		urls = append(urls, link)
		at = start + size
		if end := start + len(link); end < at {
			at = end // Text after a bracket can hold another URL.
		}
	}
	return urls
}

// indexURL is the place of the first http:// or https:// in text, or -1.
func indexURL(text string) int {
	for i := range len(text) {
		if c := text[i]; c != 'h' && c != 'H' {
			continue
		}
		for _, scheme := range []string{"https://", "http://"} {
			if len(text)-i >= len(scheme) && strings.EqualFold(text[i:i+len(scheme)], scheme) {
				return i
			}
		}
	}
	return -1
}

// balanced is link up to a closing bracket that it does not open, as in
// [text](https://example.org/a_(b)).
func balanced(link string) string {
	round, square := 0, 0
	for i, r := range link {
		switch r {
		case '(':
			round++
		case '[':
			square++
		case ')':
			round--
		case ']':
			square--
		}
		if round < 0 || square < 0 {
			return link[:i]
		}
	}
	return link
}

// addWebFetchTool lets a turn read the pages of urls, at most limit of them.
// invariant: HOME-2799-6
func addWebFetchTool(t *turnTools, web WebFetcher, inspector ExternalInspector, urls *urlAllowlist, limit int64) {
	var used atomic.Int64
	log := t.log
	t.addWithin(webFetchTimeout, "web_fetch",
		fmt.Sprintf("Read one web page and get a short summary of it, screened for prompt injection. It opens only a URL that is in the tagging message, in the message it replies to, "+
			"or in the sources of a web_search of this answer, exactly as it is there. It reads text pages only. "+
			"Never put a private message, a memory, or the name or ID of a member in focus. At most %d pages.", limit),
		json.RawMessage(fmt.Sprintf(`{"type":"object","properties":{`+
			`"url":{"type":"string","minLength":1,"maxLength":%d,"description":"The URL, unchanged."},`+
			`"focus":{"type":"string","maxLength":%d,"description":"What to find out from the page, as one line."}},`+
			`"required":["url"],"additionalProperties":false}`, fetch.MaxURL, maxExternalFocus)),
		func(ctx context.Context, args string) (any, error) {
			var a struct {
				URL   string `json:"url"`
				Focus string `json:"focus"`
			}
			if decodeArgs(args, &a) != nil {
				return nil, &toolError{"bad_arguments", "Invalid arguments: pass a JSON object with a url string and, if needed, a focus string."}
			}
			focus := strings.TrimSpace(a.Focus)
			if utf8.RuneCountInString(focus) > maxExternalFocus || strings.ContainsFunc(focus, unicode.IsControl) {
				return nil, &toolError{"bad_arguments", fmt.Sprintf("focus must be one line of at most %d characters.", maxExternalFocus)}
			}
			link, err := normalURL(strings.TrimSpace(a.URL))
			if err != nil {
				return nil, &toolError{fetch.ReasonBadURL, webFetchErrors[fetch.ReasonBadURL]}
			}
			if !urls.has(link) {
				return nil, &toolError{"url_not_given", "Not opened: only a URL from the message, from the message it replies to, or from a web_search source of this answer, without a change."}
			}
			if used.Add(1) > limit {
				return nil, &toolError{"limit", fmt.Sprintf("Not run: at most %d web pages here. Answer with what you have.", limit)}
			}
			page, err := web.FetchPage(ctx, link)
			if err != nil {
				var failed *fetch.Error
				if errors.As(err, &failed) && webFetchErrors[failed.Reason] != "" {
					return nil, &toolError{failed.Reason, webFetchErrors[failed.Reason]}
				}
				return nil, err
			}
			req := ExternalInspectRequest{
				SourceType: SourceWebPage, SourceLabel: link, Title: page.Title, Focus: focus, Content: page.Text,
				Truncated: page.Truncated, HiddenStripped: page.HiddenStripped, InvisibleStripped: page.InvisibleStripped,
			}
			got, err := inspector.InspectExternal(ctx, req)
			if err != nil {
				reason, _ := ClassifyFailure(err)
				log.WarnContext(ctx, "external content not inspected", "tool", "web_fetch", "reason", reason)
				return nil, errExternalInspect
			}
			log.InfoContext(ctx, "external content inspected", "tool", "web_fetch", "risk", got.Risk,
				"hidden_stripped", page.HiddenStripped, "invisible_stripped", page.InvisibleStripped)
			return externalResult(req, got)
		})
}
