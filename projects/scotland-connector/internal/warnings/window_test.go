package warnings

import (
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

const (
	feedTime = "1504 Mon 02 Jan" // The form of a time in the feed.
	day      = 24 * time.Hour
)

// dated is a warning for Grampian whose link names the given date.
func dated(severity, from, to, link string) Item {
	i := synthetic(severity, from, to)
	i.Link = strings.Replace(i.Link, "2026-10-24", link, 1)
	return i
}

// londonReadings returns each instant at which a clock in London shows wall:
// none in the hour that spring skips, two in the hour that autumn repeats.
func londonReadings(wall time.Time) (at []time.Time) {
	start, end := summerTime(wall.Year())
	for _, ahead := range []time.Duration{0, time.Hour} {
		utc := wall.Add(-ahead)
		if summer := !utc.Before(start) && utc.Before(end); summer == (ahead > 0) {
			at = append(at, utc)
		}
	}
	return at
}

// summerTime uses the law and no time zone data. British clocks are one hour
// ahead from 01:00 UTC on the last Sunday of March to 01:00 UTC on the last
// Sunday of October.
func summerTime(year int) (start, end time.Time) {
	last := func(m time.Month) time.Time {
		t := time.Date(year, m, 31, 1, 0, 0, 0, time.UTC)
		return t.AddDate(0, 0, -int(t.Weekday()))
	}
	return last(time.March), last(time.October)
}

// The text of a warning has no time zone. The window holds the time that the
// text gives in UTC and in London, and at most one hour more. Derive refuses a
// text only if its end is not after its start, or if a London clock shows one of
// its times twice or never.
func TestWindowHoldsEachReading(t *testing.T) {
	r := rand.New(rand.NewPCG(2469, 1))
	minutes := func(from, to int) time.Duration { return time.Duration(from+r.IntN(to-from+1)) * time.Minute }
	for range 20_000 {
		year := 2000 + r.IntN(100)
		spring, autumn := summerTime(year)
		near := []time.Time{
			spring,
			autumn,
			time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC),
			time.Date(year, 3, 1, 0, 0, 0, 0, time.UTC),
			time.Date(year, 1, 1+r.IntN(365), 0, 0, 0, 0, time.UTC),
		}[r.IntN(5)]
		reach := []int{2 * 60, 2 * 24 * 60}[r.IntN(2)]
		start := near.Add(minutes(-reach, reach))
		end := start.Add(minutes(-60, []int{3 * 60, 6 * 24 * 60}[r.IntN(2)]))
		// The link names the day of the start, the day before it or the day after.
		link := start.Truncate(day).AddDate(0, 0, r.IntN(3)-1)

		i := dated("Red", start.Format(feedTime), end.Format(feedTime), link.Format(time.DateOnly))
		m, ok := Derive(i, "gr")
		starts, ends := londonReadings(start), londonReadings(end)
		if want := end.After(start) && len(starts) == 1 && len(ends) == 1; ok != want {
			t.Fatalf("%v: read %v, want %v", i, ok, want)
		}
		if !ok {
			continue
		}
		if m.From.After(start) || m.From.After(starts[0]) || m.Until.Before(end) || m.Until.Before(ends[0]) {
			t.Fatalf("%v: %s to %s leaves out a part of the text", i, m.From, m.Until)
		}
		if m.Until.Sub(m.From) > end.Sub(start)+time.Hour {
			t.Fatalf("%v: %s to %s is more than an hour too long", i, m.From, m.Until)
		}
	}
}

func TestWindowEdges(t *testing.T) {
	for _, tc := range []struct{ name, link, from, to, want string }{
		{"New Year, link in the old year", "2026-12-31", "2100 Thu 31 Dec", "0600 Fri 01 Jan", "2026-12-31T21:00Z 2027-01-01T06:00Z"},
		{"New Year, link in the new year", "2027-01-01", "2100 Thu 31 Dec", "0600 Fri 01 Jan", "2026-12-31T21:00Z 2027-01-01T06:00Z"},
		{"29 February", "2028-02-29", "0600 Tue 29 Feb", "1800 Tue 29 Feb", "2028-02-29T06:00Z 2028-02-29T18:00Z"},
		{"29 February of a common year", "2027-02-28", "0600 Mon 29 Feb", "1800 Mon 29 Feb", ""},
		{"the weekday of another year", "2026-11-14", "1200 Sun 14 Nov", "1800 Sun 14 Nov", ""},

		{"ends before the hour that spring skips", "2026-03-28", "2200 Sat 28 Mar", "0059 Sun 29 Mar", "2026-03-28T22:00Z 2026-03-29T00:59Z"},
		{"ends in the hour that spring skips", "2026-03-28", "2200 Sat 28 Mar", "0100 Sun 29 Mar", ""},
		{"starts in the hour that spring skips", "2026-03-29", "0159 Sun 29 Mar", "0900 Sun 29 Mar", ""},
		{"starts after the hour that spring skips", "2026-03-29", "0200 Sun 29 Mar", "0900 Sun 29 Mar", "2026-03-29T01:00Z 2026-03-29T09:00Z"},
		{"ends before the hour that autumn repeats", "2026-10-24", "2200 Sat 24 Oct", "0059 Sun 25 Oct", "2026-10-24T21:00Z 2026-10-25T00:59Z"},
		{"ends in the hour that autumn repeats", "2026-10-24", "2200 Sat 24 Oct", "0100 Sun 25 Oct", ""},
		{"starts in the hour that autumn repeats", "2026-10-25", "0159 Sun 25 Oct", "0900 Sun 25 Oct", ""},
		{"starts after the hour that autumn repeats", "2026-10-25", "0200 Sun 25 Oct", "0900 Sun 25 Oct", "2026-10-25T02:00Z 2026-10-25T09:00Z"},

		// The link date gives the text its year, so it must be near the window.
		{"starts one day before the link date", "2026-11-14", "0000 Fri 13 Nov", "1200 Sat 14 Nov", "2026-11-13T00:00Z 2026-11-14T12:00Z"},
		{"starts a minute earlier", "2026-11-14", "2359 Thu 12 Nov", "1200 Sat 14 Nov", ""},
		{"ends eight days after the link date", "2026-11-14", "1200 Sat 14 Nov", "0000 Sun 22 Nov", "2026-11-14T12:00Z 2026-11-22T00:00Z"},
		{"ends a minute later", "2026-11-14", "1200 Sat 14 Nov", "0001 Sun 22 Nov", ""},
		{"lasts eight days", "2026-11-14", "0000 Fri 13 Nov", "0000 Sat 21 Nov", "2026-11-13T00:00Z 2026-11-21T00:00Z"},
		{"lasts a minute more", "2026-11-14", "0000 Fri 13 Nov", "0001 Sat 21 Nov", ""},
		{"lasts no time", "2026-11-14", "1200 Sat 14 Nov", "1200 Sat 14 Nov", ""},
		{"ends before it starts", "2026-11-14", "1200 Sat 14 Nov", "1159 Sat 14 Nov", ""},
	} {
		got := ""
		if m, ok := Derive(dated("Red", tc.from, tc.to, tc.link), "gr"); ok {
			got = m.From.Format("2006-01-02T15:04Z07:00") + " " + m.Until.Format("2006-01-02T15:04Z07:00")
		}
		if got != tc.want {
			t.Errorf("%s: window %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Derive must refuse each of these edits, because the answer is then unknown. If
// it accepted one, the empty window of the item would hide the warning.
func TestUnreadableWarnings(t *testing.T) {
	item := synthetic("Amber", "1200 Sat 24 Oct", "2100 Sat 24 Oct")
	if _, ok := Derive(item, "gr"); !ok {
		t.Fatal("cannot read the warning before its edits")
	}
	for _, tc := range []struct{ old, new string }{
		{"Amber", "Violet"},
		// The next two leave the title as it is.
		{"Amber warning of wind affecting Grampian:", "Red warning of wind affecting Grampian:"},
		{"wind affecting Grampian:", "snow affecting Grampian:"},
		{" warning of ", " alert of "},
		{" affecting ", " in "},
		{"Grampian", "Strathclyde"},
		{": Moray", ""},
		{"Moray", ""},
		{" valid from ", " from "},
		{" to ", " until "},
		{"1200 Sat 24 Oct", "noon"},
		{"2100 Sat 24 Oct", "late"},
		{"2100 Sat 24 Oct", "2100 Sat 24 Oct, updated"},
		{"date=", "day="},
		{"date=2026-10-24", "date=24-10-2026"},
		{"&id=", "&id=%25zz"},
		{"https:", "http:"},
		{"www.metoffice.gov.uk", "www.metoffice.gov.uk.example.org"},
		{"www.metoffice.gov.uk", "www-metoffice.gov.uk"},
		{"www.metoffice.gov.uk", "somebody@www.metoffice.gov.uk"},
		{"/uk-warnings", "/uk-warnings/other"},
		{"/uk-warnings", "/uk-warnings%zz"},
	} {
		edit := strings.NewReplacer(tc.old, tc.new).Replace
		i := Item{edit(item.Title), edit(item.Description), edit(item.Link)}
		if m, ok := Derive(i, "gr"); ok || i == item {
			t.Errorf("%q for %q: read %+v from %v", tc.new, tc.old, m, i)
		}
	}
}
