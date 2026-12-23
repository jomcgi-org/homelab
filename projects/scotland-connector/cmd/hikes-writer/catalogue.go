package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/net/html"
)

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func inside(n *html.Node, key, value string) bool {
	for p := n; p != nil; p = p.Parent {
		for _, v := range strings.Fields(attr(p, key)) {
			if v == value {
				return true
			}
		}
	}
	return false
}

func content(n *html.Node) string {
	if n.Type == html.TextNode {
		return n.Data
	}
	var s strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		s.WriteString(content(c))
	}
	return strings.TrimSpace(s.String())
}

var (
	coord     = regexp.MustCompile(`[-+]?\d+(?:\.\d+)?`)
	km        = regexp.MustCompile(`([\d.]+)\s*km`)
	metres    = regexp.MustCompile(`(\d+)\s*m`)
	duration  = regexp.MustCompile(`([\d.]+)\s*(hours?|hrs?|minutes?|mins?|days?)`)
	fractions = strings.NewReplacer("¼", ".25", "½", ".5", "¾", ".75")
)

// walkingDay is the length of "1 day" on a route page.
const walkingDay = 8

// hours reads the longest time on a route page. A route of more than one day
// has nights, so each of its days is 24 hours long and no single day holds it.
func hours(s string) float64 {
	s = strings.Split(strings.Split(strings.ToLower(s), "/")[0], " or ")[0]
	parts := strings.Split(fractions.Replace(s), "-")
	var h float64
	for _, m := range duration.FindAllStringSubmatch(parts[len(parts)-1], -1) {
		v, _ := strconv.ParseFloat(m[1], 64)
		switch m[2][0] {
		case 'd':
			if v > 1 {
				v *= 24
			} else {
				v *= walkingDay
			}
		case 'm':
			v /= 60
		}
		h += v
	}
	return h
}

func coordinate(v float64) string {
	s := strconv.FormatFloat(v, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// startID names a start point. The hub used the same ID for its walks.
func startID(w walk) string {
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte(coordinate(w.Lat)+","+coordinate(w.Lon))).String()
}

// sharedStartID names a route when its start point already names another one.
func sharedStartID(w walk) string {
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte(coordinate(w.Lat)+","+coordinate(w.Lon)+","+w.URL)).String()
}

type missingFields []string

func (fields missingFields) Error() string {
	return "incomplete walk: missing " + strings.Join(fields, ", ")
}

func summitNames(heading *html.Node) *[]string {
	block := heading.NextSibling
	for block != nil && block.Type != html.ElementNode {
		block = block.NextSibling
	}
	if block == nil || (block.Data != "div" && block.Data != "dl") {
		return nil
	}
	return summitBlockNames(block)
}

func summitBlockNames(block *html.Node) *[]string {
	names := []string{}
	none := false
scan:
	for n := range block.Descendants() {
		if n.Type == html.TextNode && strings.EqualFold(strings.TrimSpace(n.Data), "none") {
			none = true
		}
		if n.Type != html.ElementNode {
			continue
		}
		switch n.Data {
		case "h1", "h2", "h3", "h4", "h5", "h6":
			break scan
		case "a":
			if name := content(n); attr(n, "href") != "" && name != "" {
				names = append(names, name)
			}
		}
	}
	if len(names) == 0 && !none {
		return nil
	}
	return &names
}

func page(r io.Reader, base *url.URL, level int) ([]string, walk, error) {
	doc, err := html.Parse(r)
	if err != nil {
		return nil, walk{}, err
	}
	var links []string
	var w walk
	var legacyNames []string
	hillsEnabled := os.Getenv("HIKES_HILLS_ENABLED") == "true"
	haveCoords, haveDistance, haveAscent := false, false, false
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		href := attr(n, "href")
		if level < 3 {
			if n.Data != "a" || href == "" {
				continue
			}
			switch level {
			case 0:
				if !inside(n, "id", "choosearea") || !inside(n, "class", "cell") || strings.Contains(href, ".shtml") || strings.Contains(href, ".php") {
					continue
				}
			case 1:
				if !inside(n, "id", "arealist") || !inside(n, "class", "cell") || strings.Contains(href, ".php") {
					continue
				}
			case 2:
				if !inside(n, "class", "walktable") || !inside(n, "class", "table1") || n.Parent.Data != "td" {
					continue
				}
				first := true
				for p := n.Parent.PrevSibling; p != nil; p = p.PrevSibling {
					if p.Type == html.ElementNode {
						first = false
					}
				}
				if !first {
					continue
				}
			}
			u, err := base.Parse(href)
			if err == nil && u.Host == base.Host && u.Scheme == "https" {
				links = append(links, u.String())
			}
			continue
		}
		switch n.Data {
		case "h1":
			if inside(n, "class", "wtitle") || inside(n, "class", "hero-title") || (w.Name == "" && inside(n, "id", "content")) {
				w.Name = content(n)
			}
		case "link":
			if attr(n, "rel") == "canonical" {
				w.URL = href
			}
		case "a":
			if strings.HasPrefix(href, "https://www.google.com/maps/search/") {
				m := coord.FindAllString(href, -1)
				if len(m) == 2 {
					w.Lat, _ = strconv.ParseFloat(m[0], 64)
					w.Lon, _ = strconv.ParseFloat(m[1], 64)
					// A start outside Scotland is a fault of the page.
					haveCoords = w.Lat >= 54 && w.Lat <= 61 && w.Lon >= -9 && w.Lon <= 0
				}
			}
		case "dt", "h2":
			if n.Data == "h2" && strings.EqualFold(content(n), "Summits Climbed") {
				if hillsEnabled && (inside(n, "id", "col") || inside(n, "class", "route-main-col")) {
					if names := summitNames(n); names != nil {
						w.SummitNames = names
					}
				}
				continue
			}
			if n.Data == "dt" && !inside(n, "id", "col") {
				continue
			}
			if n.Data == "h2" && !inside(n, "class", "route-main-col") {
				continue
			}
			value := n.NextSibling
			for value != nil && value.Type != html.ElementNode {
				value = value.NextSibling
			}
			if value == nil || (n.Data == "dt" && value.Data != "dd") || (n.Data == "h2" && value.Data != "div") {
				continue
			}
			label := strings.ToLower(content(n))
			if n.Data == "h2" && !inside(n.Parent, "class", label) {
				continue
			}
			if hillsEnabled && n.Data == "dt" && w.SummitNames == nil {
				switch strings.TrimSuffix(strings.TrimSuffix(label, ":"), "s") {
				case "munro", "munro top", "corbett", "graham", "donald", "summit":
					if names := summitBlockNames(value); names != nil {
						if legacyNames == nil {
							legacyNames = []string{}
						}
						legacyNames = append(legacyNames, (*names)...)
					}
				}
			}
			v := strings.ToLower(content(value))
			switch {
			case strings.Contains(label, "distance"):
				if m := km.FindStringSubmatch(fractions.Replace(v)); m != nil {
					w.Distance, err = strconv.ParseFloat(m[1], 64)
					haveDistance = err == nil
				}
			case strings.Contains(label, "ascent"):
				if m := metres.FindStringSubmatch(v); m != nil {
					w.Ascent, err = strconv.Atoi(m[1])
					haveAscent = err == nil
				}
			case strings.Contains(label, "time"):
				w.Duration = hours(v)
			}
		}
	}
	if w.SummitNames == nil && legacyNames != nil {
		w.SummitNames = &legacyNames
	}
	if level == 3 {
		var missing missingFields
		if w.Name == "" {
			missing = append(missing, "name")
		}
		if w.URL == "" {
			missing = append(missing, "URL")
		}
		if !haveCoords {
			missing = append(missing, "coordinates")
		}
		if !haveDistance {
			missing = append(missing, "distance")
		}
		if !haveAscent {
			missing = append(missing, "ascent")
		}
		if w.Duration <= 0 {
			missing = append(missing, "time")
		}
		if len(missing) > 0 {
			return nil, w, missing
		}
		w.ID = startID(w)
	}
	return links, w, nil
}

// refusalLimit is how many pages in a row the site can refuse before the crawl
// stops. A site that refuses this client does not want the other 2,000 requests.
// A rate limit can end sooner, so the crawl waits refusalWait delays after the
// first refusal, twice that after the second, and so on: five minutes in all.
const (
	refusalLimit = 5
	refusalWait  = 60
)

func refused(err error) bool {
	var status httpStatus
	return errors.As(err, &status) && (status == http.StatusForbidden || status == http.StatusTooManyRequests)
}

// crawl is the result of one pass over the site.
type crawl struct {
	// routes has one entry for each canonical URL.
	routes []walk
	// listed has the canonical URL of each route that the site lists, or the
	// address in the list when the page gave no canonical URL. It is nil when
	// an index page failed: a route that is not in the lists then means nothing.
	listed map[string]bool
}

func catalogue() (crawl, error) {
	return crawlCatalogue(fetch, pageDelay)
}

func crawlCatalogue(fetchPage func(string, func(io.Reader) error) error, delay time.Duration) (crawl, error) {
	byURL := map[string]walk{}
	listed := map[string]bool{}
	complete := true
	urls := []string{"https://www.walkhighlands.co.uk/"}
	count, skipped, refusals := 0, 0, 0
	missing := map[string]int{}
	var fault error
	for level := 0; level <= 3; level++ {
		seen := map[string]bool{}
		var next []string
		for _, address := range urls {
			if seen[address] {
				continue
			}
			seen[address] = true
			base, err := url.Parse(address)
			if err != nil {
				return crawl{}, err
			}
			canonical := address
			err = fetchPage(address, func(r io.Reader) error {
				links, w, err := page(r, base, level)
				if w.URL != "" {
					canonical = w.URL
				}
				if err != nil {
					return err
				}
				if level < 3 && len(links) == 0 {
					return fmt.Errorf("no links")
				}
				next = append(next, links...)
				if level == 3 {
					byURL[w.URL] = w
					count++
				}
				return nil
			})
			if level == 3 {
				listed[canonical] = true
			}
			if err != nil {
				if fault == nil {
					fault = fmt.Errorf("%s: %w", address, err)
				}
				if level == 3 {
					skipped++
					if fields, ok := err.(missingFields); ok {
						for _, field := range fields {
							missing[field]++
						}
					}
				} else {
					complete = false
				}
				log.Printf("catalogue %s: %v", address, err)
			}
			if !refused(err) {
				refusals = 0
			} else if refusals++; refusals == refusalLimit {
				return crawl{}, fmt.Errorf("the site refused %d pages in a row: %w", refusals, err)
			}
			time.Sleep(delay * time.Duration(1+refusalWait*refusals))
		}
		urls = next
	}
	summary := fmt.Sprintf("catalogue summary: pages=%d skipped=%d name=%d URL=%d coordinates=%d distance=%d ascent=%d time=%d", count+skipped, skipped, missing["name"], missing["URL"], missing["coordinates"], missing["distance"], missing["ascent"], missing["time"])
	// A failed index page hides its routes, and they do not count as skipped.
	if fault == nil {
		slog.Info(summary)
	} else {
		slog.Warn(summary, "err", fault)
	}
	if skipped > count {
		return crawl{}, fmt.Errorf("skipped more than half of route pages (%d of %d)", skipped, count+skipped)
	}
	if count == 0 {
		return crawl{}, fmt.Errorf("no publishable routes fetched")
	}
	if !complete {
		listed = nil
	}
	return crawl{routes: slices.Collect(maps.Values(byURL)), listed: listed}, nil
}

type startPoint struct{ lat, lon float64 }

func start(w walk) startPoint { return startPoint{w.Lat, w.Lon} }

// merge applies a crawl to the snapshot. A route's URL identifies it, and its
// ID names its start point. Thus a route that moved gets a new ID, and its old
// position goes away. When two routes start at one car park, one keeps the ID
// of the point and the other gets an ID that also names its URL.
//
// A forecast belongs to a start point, so a known point keeps its forecast. A
// walk that the crawl did not read stays unchanged, with one exception: when the
// site no longer lists it and a crawled route has its start point, the page
// probably has a new address, and the old one goes away.
func merge(data *snapshot, c crawl) {
	updates := slices.SortedFunc(slices.Values(c.routes), func(a, b walk) int { return strings.Compare(a.URL, b.URL) })
	crawled, starts := map[string]bool{}, map[startPoint]bool{}
	for _, w := range updates {
		crawled[w.URL], starts[start(w)] = true, true
	}

	known := map[string][]walk{}
	forecasts := map[startPoint]walk{}
	taken := map[string]bool{}
	var kept []walk
	duplicates, unlisted, renamed := 0, 0, 0
	for _, w := range data.Walks {
		last, seen := forecasts[start(w)]
		if !seen || w.Fetched != nil && (last.Fetched == nil || w.Fetched.After(*last.Fetched)) {
			forecasts[start(w)] = w
		}
		if crawled[w.URL] {
			if len(known[w.URL]) > 0 {
				duplicates++
			}
			known[w.URL] = append(known[w.URL], w)
			continue
		}
		if c.listed != nil && !c.listed[w.URL] {
			unlisted++
			if starts[start(w)] {
				renamed++
				continue
			}
		}
		kept, taken[w.ID] = append(kept, w), true
	}

	// The routes that did not move keep their IDs. The other routes then take
	// what is free.
	added, moved := 0, 0
	var unnamed []*walk
	for i := range updates {
		w := &updates[i]
		old := known[w.URL]
		same := slices.IndexFunc(old, func(o walk) bool { return start(o) == start(*w) })
		switch {
		case same >= 0:
			w.ID = old[same].ID
			taken[w.ID] = true
		case len(old) > 0:
			moved++
			unnamed = append(unnamed, w)
		default:
			added++
			unnamed = append(unnamed, w)
		}
		for _, o := range old {
			if w.SummitNames == nil {
				w.SummitNames = o.SummitNames
			}
		}
		last := forecasts[start(*w)]
		w.Fetched, w.Hours = last.Fetched, slices.Clone(last.Hours)
	}
	for _, w := range unnamed {
		if taken[w.ID] {
			w.ID = sharedStartID(*w)
		}
		taken[w.ID] = true
	}

	data.Walks = append(kept, updates...)
	withSummits := 0
	for _, w := range data.Walks {
		if w.SummitNames != nil && len(*w.SummitNames) > 0 {
			withSummits++
		}
	}
	log.Printf("catalogue: %d routes, %d updated, %d added, %d moved, %d old positions removed, %d walks, %d with summit names", len(updates), len(updates)-added, added, moved, moved+duplicates, len(data.Walks), withSummits)
	if c.listed != nil {
		log.Printf("catalogue: the site no longer lists %d walks; removed %d whose start point a listed route has", unlisted, renamed)
	}
}
