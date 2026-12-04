package main

import (
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"regexp"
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

func hours(s string) float64 {
	s = strings.Split(strings.Split(strings.ToLower(s), "/")[0], " or ")[0]
	parts := strings.Split(fractions.Replace(s), "-")
	var h float64
	for _, m := range duration.FindAllStringSubmatch(parts[len(parts)-1], -1) {
		v, _ := strconv.ParseFloat(m[1], 64)
		switch m[2][0] {
		case 'd':
			v *= 24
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
					haveCoords = true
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
				if m := km.FindStringSubmatch(v); m != nil {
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
		w.ID = uuid.NewSHA1(uuid.NameSpaceURL, []byte(coordinate(w.Lat)+","+coordinate(w.Lon))).String()
	}
	return links, w, nil
}

func catalogue() ([]walk, error) {
	return crawlCatalogue(fetch, 500*time.Millisecond)
}

func crawlCatalogue(fetchPage func(string, func(io.Reader) error) error, delay time.Duration) ([]walk, error) {
	byID := map[string]walk{}
	urls := []string{"https://www.walkhighlands.co.uk/"}
	count, skipped := 0, 0
	missing := map[string]int{}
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
				return nil, err
			}
			err = fetchPage(address, func(r io.Reader) error {
				links, w, err := page(r, base, level)
				if err != nil {
					return err
				}
				next = append(next, links...)
				if level == 3 {
					byID[w.ID] = w
					count++
				}
				return nil
			})
			if err != nil {
				if level == 3 {
					skipped++
					if fields, ok := err.(missingFields); ok {
						for _, field := range fields {
							missing[field]++
						}
					}
				}
				log.Printf("catalogue %s: %v", address, err)
			}
			time.Sleep(delay)
		}
		urls = next
	}
	log.Printf("catalogue summary: pages=%d skipped=%d name=%d URL=%d coordinates=%d distance=%d ascent=%d time=%d", count+skipped, skipped, missing["name"], missing["URL"], missing["coordinates"], missing["distance"], missing["ascent"], missing["time"])
	if skipped > count {
		return nil, fmt.Errorf("skipped more than half of route pages (%d of %d)", skipped, count+skipped)
	}
	if count == 0 {
		return nil, fmt.Errorf("no publishable routes fetched")
	}
	result := make([]walk, 0, len(byID))
	for _, w := range byID {
		result = append(result, w)
	}
	return result, nil
}
