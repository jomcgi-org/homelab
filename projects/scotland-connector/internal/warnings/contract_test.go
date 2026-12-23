package warnings

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// saved returns the saved feed of Grampian, which has one warning.
func saved(t *testing.T) string {
	t.Helper()
	b, e := os.ReadFile("testdata/gr.xml")
	if e != nil {
		t.Fatal(e)
	}
	return string(b)
}

// packed returns a snapshot as the producer writes it, with one item n times.
func packed(t *testing.T, i Item, n int) (*Snapshot, []byte) {
	t.Helper()
	s := empty(stamp("2026-10-24T12:00:00Z"))
	s.Regions[2].Items = slices.Repeat([]Item{i}, n)
	b, e := json.Marshal(s)
	if e != nil {
		t.Fatal(e)
	}
	return s, b
}

func TestBrokenSnapshots(t *testing.T) {
	const region = `{"code":"os","checked_at":"2026-10-24T12:00:00Z","complete":true,"items":[]}`
	const failed = `{"code":"os","checked_at":"0001-01-01T00:00:00Z","complete":false,"items":null}`
	const end = `"items":[]}]}`
	item := synthetic("Red", "1200 Sat 24 Oct", "2100 Sat 24 Oct")
	s, body := packed(t, item, 1)
	for _, tc := range []struct{ name, old, new, want string }{
		{"no change", "", "", ""},
		{"a region that failed", region, failed, ""},
		{"a cut", end, `"items":[]}`, "unexpected EOF"},
		{"a second document", end, end + "{}", "trailing JSON"},
		{"an unknown field", `"code":"os"`, `"code":"os","failure":"HTTP 503"`, "unknown field"},
		{"another version", `"version":1`, `"version":2`, "invalid contract"},
		{"no package time", `"created_at":"2026-10-24T12:00:00Z",`, "", "invalid contract"},
		{"five regions", region + ",", "", "invalid contract"},
		{"an unknown region", `"os"`, `"xx"`, "invalid regions"},
		{"a region twice", `"os"`, `"he"`, "invalid regions"},
		{"a region without a time", `"checked_at":"2026-10-24T12:00:00Z",`, "", "invalid source clock/coverage"},
		{"a region from after the package", `"checked_at":"2026-10-24T12:00:00Z"`, `"checked_at":"2026-10-24T12:00:01Z"`, "invalid source clock/coverage"},
		{"a region without a list", `"items":[]`, `"items":null`, "invalid source clock/coverage"},
		{"a failed region with a time", region, strings.Replace(failed, "0001-01-01", "2026-10-24", 1), "failed region carries observations"},
		{"a failed region with a warning", region, strings.Replace(failed, "null", `[{"title":"","description":"","link":""}]`, 1), "failed region carries observations"},
		{"a warning without a title", `"title":"Red`, `"title":"","description":"Red`, "invalid item"},
		{"a warning without a description", `"description":"` + item.Description, `"description":"`, "invalid item"},
		{"a warning with a foreign link", `"link":"https://www.metoffice.gov.uk`, `"link":"https://example.org`, "invalid item"},
	} {
		text := strings.Replace(string(body), tc.old, tc.new, 1)
		got, e := Parse([]byte(text))
		if tc.want != "" {
			if e == nil || !strings.Contains(e.Error(), tc.want) || got != nil {
				t.Errorf("%s: error %v, want %q", tc.name, e, tc.want)
			}
			continue
		}
		if e != nil || !reflect.DeepEqual(got.Regions[1:], s.Regions[1:]) || !got.CreatedAt.Equal(s.CreatedAt) {
			t.Errorf("%s: read %+v, %v", tc.name, got, e)
		}
	}
}

func TestBrokenFeeds(t *testing.T) {
	feed := saved(t)
	for _, tc := range []struct{ name, old, new, want string }{
		{"no change", "", "", ""},
		{"two warnings, one before the channel fields", "<channel>", "<channel><item><title>a</title><description>b</description><link>" + OfficialURL + "</link></item>", ""},
		{"no body", feed, "", "EOF"},
		{"a web page", feed, "<html></html>", `unexpected XML element "html" in ""`},
		{"a cut", "</channel>", "", "element <channel> closed by </rss>"},
		{"a second feed", "</rss>", "</rss><rss/>", "multiple roots"},
		{"a document type", "<rss", "<!DOCTYPE rss><rss", "XML directive"},
		{"a style sheet", "<rss", `<?xml-stylesheet href="x.xsl"?><rss`, "XML instruction"},
		{"too many tokens", "</rss>", "</rss>" + strings.Repeat("<!---->", 20_000), "too many XML tokens"},

		{"text before the feed", "<rss", "x<rss", "unexpected XML text"},
		{"text after the feed", "</rss>", "</rss>x", "unexpected XML text"},
		{"text in rss", "<channel>", "x<channel>", "unexpected XML text"},
		{"text in the channel", "<language>", "x<language>", "unexpected XML text"},
		{"text in a warning", "<item>", "<item>x", "unexpected XML text"},

		{"an unknown channel field", "<item>", "<ttl>5</ttl><item>", `unexpected XML element "ttl" in "channel"`},
		{"an unknown warning field", "<item>", "<item><category>wind</category>", `unexpected XML element "category" in "item"`},
		{"a tag in a title", "Yellow warning", "<b>Yellow</b> warning", `unexpected XML element "b" in "title"`},
		{"a title of another namespace", "<item>", "<item><dc:title>Red</dc:title>", `on "title"`},
		{"a creator of another namespace", "http://purl.org/dc/elements/1.1/", "http://example.org/", `on "creator"`},
		{"a channel field twice", "<language>", "<title>Met Office warnings for Fife</title><language>", "duplicate channel field"},
		{"a warning field twice", "<item>", "<item><title>Red warning</title>", "duplicate item field"},

		{"another RSS version", `version="2.0"`, `version="0.91"`, "not one RSS 2 channel"},
		{"no channel", feed, `<rss version="2.0"/>`, "not one RSS 2 channel"},
		{"two channels", "</channel>", "</channel><channel/>", "not one RSS 2 channel"},
		{"another region", "warnings for Grampian", "warnings for Fife", "unexpected channel"},
		{"another channel link", "uk-warnings</link>", "</link>", "unexpected channel"},
		{"another channel description", "severe and extreme", "space", "unexpected channel"},
		{"no issue date", "Tue, 10 Nov 2026 10:00:51 GMT", "", "channel issue date"},
		{"a warning without a title", "<title>Yellow warning of wind affecting Grampian</title>", "", "invalid item"},
		{"a warning with a foreign link", "https://www.metoffice.gov.uk/weather/warnings-and-advice/uk-warnings#", "https://example.org/#", "invalid item"},
	} {
		text := strings.Replace(feed, tc.old, tc.new, 1)
		items, e := ParseFeed([]byte(text), "gr")
		if tc.want == "" && (e != nil || len(items) != strings.Count(text, "<item>")) || tc.want != "" && (e == nil || !strings.Contains(e.Error(), tc.want)) {
			t.Errorf("%s: %d items, error %v, want %q", tc.name, len(items), e, tc.want)
		}
	}
}

// Each limit admits its last value and refuses the next one.
func TestLimits(t *testing.T) {
	item := synthetic("Red", "1200 Sat 24 Oct", "2100 Sat 24 Oct")
	parse := func(i Item, n int) error {
		_, body := packed(t, i, n)
		_, e := Parse(body)
		return e
	}
	for _, tc := range []struct {
		name  string
		limit int
		read  func(n int) error
		want  string
	}{
		{"bytes of a snapshot", MaxBytes, func(n int) error {
			_, body := packed(t, item, 1)
			_, e := Parse(append(body, bytes.Repeat([]byte("\n"), n-len(body))...))
			return e
		}, "oversized snapshot"},
		{"warnings of a region", MaxItems, func(n int) error { return parse(item, n) }, "invalid regions"},
		{"bytes of a title", 2048, func(n int) error {
			return parse(Item{strings.Repeat("x", n), item.Description, item.Link}, 1)
		}, "invalid item"},
		{"bytes of a description", 16384, func(n int) error {
			return parse(Item{item.Title, strings.Repeat("x", n), item.Link}, 1)
		}, "invalid item"},
		{"bytes of a link", 4096, func(n int) error {
			return parse(Item{item.Title, item.Description, item.Link + strings.Repeat("x", n-len(item.Link))}, 1)
		}, "invalid item"},
		{"bytes of a feed", MaxFeedBytes, func(n int) error {
			feed := saved(t)
			_, e := ParseFeed([]byte(feed+strings.Repeat("\n", n-len(feed))), "gr")
			return e
		}, "feed bound"},
		{"warnings of a feed", MaxItems, func(n int) error {
			_, rest, _ := strings.Cut(saved(t), "<item>")
			one, _, _ := strings.Cut(rest, "</item>")
			one = "<item>" + one + "</item>"
			_, e := ParseFeed([]byte(strings.Replace(saved(t), one, strings.Repeat(one, n), 1)), "gr")
			return e
		}, "unexpected channel"},
	} {
		if e := tc.read(tc.limit); e != nil {
			t.Errorf("%s: %d refused: %v", tc.name, tc.limit, e)
		}
		if e := tc.read(tc.limit + 1); e == nil || !strings.Contains(e.Error(), tc.want) {
			t.Errorf("%s: %d gave error %v, want %q", tc.name, tc.limit+1, e, tc.want)
		}
	}
}

// A run of the producer has 75 seconds. A feed that never answers must leave time
// for the others.
func TestHungFeeds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
		defer cancel()
		s := Collect(ctx, transport(func(r *http.Request) (*http.Response, error) {
			if !strings.HasSuffix(r.URL.Path, "/dg") {
				<-r.Context().Done()
			}
			if e := r.Context().Err(); e != nil {
				return nil, e
			}
			b, e := os.ReadFile("testdata/dg.xml")
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(b))}, e
		}), time.Now)
		for _, r := range s.Regions {
			if r.Complete != (r.Code == "dg") {
				t.Errorf("region %s: complete %v, failure %q", r.Code, r.Complete, r.Failure)
			}
		}
	})
}
