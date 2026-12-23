package roadworks_test

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/fixture"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/roadworks"
)

func sample(t *testing.T) *roadworks.Snapshot {
	t.Helper()
	s, e := roadworks.Parse(fixture.RoadworksJSON)
	if e != nil {
		t.Fatal(e)
	}
	return s
}

func TestPythonContractAndWindows(t *testing.T) {
	s := sample(t)
	now := s.CollectedAt
	n := s.Match(56.7314, -5.2236, "2026-11-13", now)
	if n == nil || !strings.Contains(n.Activities[0].Timing, "amnesties") || !strings.Contains(n.Source, "OGL v3") {
		t.Fatal(n)
	}
	single := *s
	for _, a := range s.Activities {
		if a.Reference == "XQ001-NW/2026/45556-1" {
			single.Activities = []roadworks.Activity{a}
		}
	}
	if single.Match(56.7314, -5.2236, "2026-11-28", now) != nil {
		t.Fatal("date after expected end must be excluded")
	}
	if s.Match(57.17, -3.67, "2026-11-13", now) != nil {
		t.Fatal("remote activity matched")
	}
	if s.Match(56.7314, -5.2236, "2026-11-13", s.SourceModifiedAt.Add(roadworks.MaxAge)) != nil {
		t.Fatal("stale matched")
	}
	if s.Fresh(s.CollectedAt.Add(-time.Nanosecond)) {
		t.Fatal("future collection accepted")
	}
	if (*roadworks.Snapshot)(nil).Match(57, -4, "2026-11-13", now) != nil {
		t.Fatal("missing matched")
	}
}

func TestDistanceBoundaryOrderingAndCap(t *testing.T) {
	s := sample(t)
	a := s.Activities[1]
	s.Activities = []roadworks.Activity{a}
	// Haversine uses the same 6371 km sphere as documented stars.DistanceKm.
	for _, tc := range []struct {
		km   float64
		want bool
	}{{4.999, true}, {5.001, false}} {
		lat := a.Lat + tc.km/6371*180/math.Pi
		if got := s.Match(lat, a.Lon, "2026-11-13", s.CollectedAt); (got != nil) != tc.want {
			t.Fatalf("%g: %v", tc.km, got)
		}
	}
	for i := 0; i < 4; i++ {
		b := a
		b.ID = string(rune('b' + i))
		s.Activities = append(s.Activities, b)
	}
	n := s.Match(a.Lat, a.Lon, "2026-11-13", s.CollectedAt)
	if n == nil || len(n.Activities) != 3 || !n.Truncated || n.Activities[0].ID != a.ID {
		t.Fatal(n)
	}
}

func TestProviderMotorwaysNearWalkStarts(t *testing.T) {
	s := sample(t)
	for _, tc := range []struct {
		name, reference, date string
		lat, lon              float64
	}{
		{"Pollok Country Park", "XR001-SW/2026/72124", "2026-11-15", 55.830, -4.304},
		{"Linlithgow Loch", "XS001-SEU/2025/22090", "2027-01-25", 55.979, -3.602},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := s.Match(tc.lat, tc.lon, tc.date, s.CollectedAt)
			if n == nil || len(n.Activities) != 1 || n.Activities[0].Reference != tc.reference {
				t.Fatalf("missing provider motorway closure: %+v", n)
			}
		})
	}
}

func TestMotorwayNumberBoundaries(t *testing.T) {
	for _, tc := range []struct {
		road string
		want bool
	}{
		{"M8 Westbound Junction 16 To Junction 17", true},
		{"M90t Northbound", true},
		{"m90T Northbound", true},
		{"M898 Eastbound", true},
		{"M8side Road", false},
		{"M12345 Northbound", false},
		{"Road To M8", false},
	} {
		t.Run(tc.road, func(t *testing.T) {
			s := sample(t)
			s.Activities[0].Road = tc.road
			b, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := roadworks.Parse(b); (err == nil) != tc.want {
				t.Fatalf("accepted = %t, want %t: %v", err == nil, tc.want, err)
			}
		})
	}
}

func TestLondonDSTCivilDays(t *testing.T) {
	for _, tc := range []struct {
		date, start, end string
		match            bool
	}{
		{"2026-03-29", "2026-03-28T23:30:00Z", "2026-03-28T23:59:00Z", false},
		{"2026-03-29", "2026-03-29T22:59:00Z", "2026-03-29T23:00:00Z", true},
		{"2026-03-29", "2026-03-29T23:00:00Z", "2026-03-30T00:00:00Z", false},
		// The provider ends a closure at midnight on its last day.
		{"2026-06-21", "2026-06-20T08:00:00Z", "2026-06-20T23:00:00Z", true},
		{"2026-10-25", "2026-10-24T23:00:00Z", "2026-10-25T00:00:00Z", true},
		{"2026-10-25", "2026-10-25T23:59:00Z", "2026-10-26T00:00:00Z", true},
	} {
		s := sample(t)
		s.Activities = s.Activities[:1]
		a := &s.Activities[0]
		a.Start, _ = time.Parse(time.RFC3339, tc.start)
		a.End, _ = time.Parse(time.RFC3339, tc.end)
		if got := s.Match(a.Lat, a.Lon, tc.date, s.CollectedAt); (got != nil) != tc.match {
			t.Fatalf("%+v got %v", tc, got)
		}
	}
}

func TestInvalidContractAndEmpty(t *testing.T) {
	for _, change := range []func(*roadworks.Snapshot){
		func(s *roadworks.Snapshot) { s.SchemaVersion = 2 },
		func(s *roadworks.Snapshot) { s.Activities = nil },
		func(s *roadworks.Snapshot) { s.Activities[0].Control = "Portable Traffic Lights (TTLS)" },
		func(s *roadworks.Snapshot) { s.Activities[0].Lat = 0 },
		func(s *roadworks.Snapshot) { s.Activities[0].End = s.Activities[0].Start.AddDate(0, 0, -1) },
		func(s *roadworks.Snapshot) { s.Activities = append(s.Activities, s.Activities[0]) },
	} {
		s := sample(t)
		change(s)
		b, _ := json.Marshal(s)
		if _, e := roadworks.Parse(b); e == nil {
			t.Fatal("bad contract accepted", string(b))
		}
	}
	s := sample(t)
	s.Activities = []roadworks.Activity{}
	b, _ := json.Marshal(s)
	empty, e := roadworks.Parse(b)
	if e != nil || !empty.Fresh(s.CollectedAt) {
		t.Fatal(e)
	}
	if _, e := roadworks.Parse(append(b, []byte(" {}")...)); e == nil {
		t.Fatal("trailing JSON")
	}
}

func TestSingleDayProviderWindow(t *testing.T) {
	s := sample(t)
	for _, a := range s.Activities {
		if a.Reference == "BT067-1463228" {
			one := *s
			one.Activities = []roadworks.Activity{a}
			date := a.Start.In(time.FixedZone("UTC", 0)).Format("2006-01-02")
			if one.Match(a.Lat, a.Lon, date, s.CollectedAt) == nil {
				t.Fatal("single-day expected window omitted", a)
			}
		}
	}
}

// TestParseLimits puts one field of a valid document on each limit and one step
// past it.
func TestParseLimits(t *testing.T) {
	text := func(n int) string { return strings.Repeat("x", n) }
	at := func(v string) time.Time {
		t.Helper()
		parsed, err := time.Parse(time.RFC3339, v)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	for _, tc := range []struct {
		name   string
		want   bool
		change func(*roadworks.Snapshot, *roadworks.Activity)
	}{
		{"unchanged", true, func(*roadworks.Snapshot, *roadworks.Activity) {}},
		{"another source", false, func(s *roadworks.Snapshot, _ *roadworks.Activity) { s.SourceURL += "x" }},
		{"no source time", false, func(s *roadworks.Snapshot, _ *roadworks.Activity) { s.SourceModifiedAt = time.Time{} }},
		{"collected at the source time", true, func(s *roadworks.Snapshot, a *roadworks.Activity) {
			s.SourceModifiedAt, a.UpdatedAt = s.CollectedAt, s.CollectedAt
		}},
		{"collected before the source time", false, func(s *roadworks.Snapshot, _ *roadworks.Activity) {
			s.SourceModifiedAt = s.CollectedAt.Add(time.Second)
		}},
		{"source almost too old", true, func(s *roadworks.Snapshot, _ *roadworks.Activity) {
			s.SourceModifiedAt = s.CollectedAt.Add(time.Second - roadworks.MaxAge)
		}},
		{"source too old", false, func(s *roadworks.Snapshot, _ *roadworks.Activity) {
			s.SourceModifiedAt = s.CollectedAt.Add(-roadworks.MaxAge)
		}},
		{"no id", false, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.ID = "" }},
		{"longest id", true, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.ID = text(250) }},
		{"id too long", false, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.ID = text(251) }},
		{"no reference", false, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Reference = "" }},
		{"longest reference", true, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Reference = text(100) }},
		{"reference too long", false, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Reference = text(101) }},
		{"no phase", false, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Phase = "" }},
		{"longest phase", true, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Phase = "123" }},
		{"phase too long", false, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Phase = "1234" }},
		{"minor road", false, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Road = "B8004 Kilmonivaig" }},
		{"road of four digits", true, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Road = "A8011 Condorrat" }},
		{"named trunk road", true, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Road = "Inverness Trunk Road" }},
		{"longest road", true, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Road = "A82 " + text(1996) }},
		{"road too long", false, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Road = "A82 " + text(1997) }},
		{"longest timing", true, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Timing = text(16000) }},
		{"timing too long", false, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Timing = text(16001) }},
		{"longest location", true, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Location = text(2000) }},
		{"location too long", false, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Location = text(2001) }},
		{"convoy", true, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Control = "Convoy Working" }},
		{"closure", true, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Control = "Road Closure" }},
		{"planned works", true, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Status = "Planned" }},
		{"recorded works", true, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Status = "Recorded" }},
		{"works that began", true, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Status = "Commenced" }},
		{"works under way", true, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Status = "In Progress" }},
		{"finished works", false, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Status = "Completed" }},
		{"south and west limits", true, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Lat, a.Lon = 54.5, -9 }},
		{"north and east limits", true, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Lat, a.Lon = 61, -0.5 }},
		{"too far south", false, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Lat = 54.49 }},
		{"too far north", false, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Lat = 61.01 }},
		{"too far west", false, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Lon = -9.01 }},
		{"too far east", false, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Lon = -0.49 }},
		{"no start", false, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.Start = time.Time{} }},
		{"no end", false, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.End = time.Time{} }},
		{"one day in London", true, func(_ *roadworks.Snapshot, a *roadworks.Activity) {
			a.Start, a.End = at("2027-06-10T22:30:00Z"), at("2027-06-10T01:00:00Z")
		}},
		{"end a day before the start in London", false, func(_ *roadworks.Snapshot, a *roadworks.Activity) {
			a.Start, a.End = at("2027-06-10T23:30:00Z"), at("2027-06-10T01:00:00Z")
		}},
		{"never updated", false, func(_ *roadworks.Snapshot, a *roadworks.Activity) { a.UpdatedAt = time.Time{} }},
		{"updated at collection", true, func(s *roadworks.Snapshot, a *roadworks.Activity) { a.UpdatedAt = s.CollectedAt }},
		{"updated after collection", false, func(s *roadworks.Snapshot, a *roadworks.Activity) {
			a.UpdatedAt = s.CollectedAt.Add(time.Second)
		}},
		{"5000 activities", true, func(s *roadworks.Snapshot, a *roadworks.Activity) { s.Activities = copies(*a, 5000) }},
		{"5001 activities", false, func(s *roadworks.Snapshot, a *roadworks.Activity) { s.Activities = copies(*a, 5001) }},
		{"activities out of order", false, func(s *roadworks.Snapshot, a *roadworks.Activity) {
			s.Activities = copies(*a, 2)
			s.Activities[0], s.Activities[1] = s.Activities[1], s.Activities[0]
		}},
	} {
		s := sample(t)
		s.Activities = s.Activities[:1]
		tc.change(s, &s.Activities[0])
		body, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := roadworks.Parse(body); (err == nil) != tc.want {
			t.Errorf("%s: accepted = %t, want %t: %v", tc.name, err == nil, tc.want, err)
		}
	}
}

func copies(a roadworks.Activity, n int) []roadworks.Activity {
	out := make([]roadworks.Activity, n)
	for i := range out {
		out[i] = a
		out[i].ID = fmt.Sprintf("%05d", i+1)
	}
	return out
}

func TestParseDocument(t *testing.T) {
	good := string(fixture.RoadworksJSON)
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"largest document", good + strings.Repeat(" ", roadworks.MaxBytes-len(good)), true},
		{"document too large", good + strings.Repeat(" ", roadworks.MaxBytes-len(good)+1), false},
		{"empty document", "", false},
		{"not JSON", "<html>", false},
		{"unknown field", strings.Replace(good, "{", `{"extra":1,`, 1), false},
	} {
		if _, err := roadworks.Parse([]byte(tc.body)); (err == nil) != tc.want {
			t.Errorf("%s: accepted = %t, want %t: %v", tc.name, err == nil, tc.want, err)
		}
	}
}

func TestThreeActivitiesAreNotTruncated(t *testing.T) {
	s := sample(t)
	a := s.Activities[1]
	s.Activities = copies(a, 3)
	n := s.Match(a.Lat, a.Lon, "2026-11-13", s.CollectedAt)
	if n == nil || len(n.Activities) != 3 || n.Truncated {
		t.Fatalf("%+v", n)
	}
}

// TestValidatorFollowsTheAnswer: an answer with the note must not keep its
// entity tag after the note has expired.
func TestValidatorFollowsTheAnswer(t *testing.T) {
	s := sample(t)
	expiry := s.SourceModifiedAt.Add(roadworks.MaxAge)
	fresh, last, stale := s.Validator(s.CollectedAt), s.Validator(expiry.Add(-time.Second)), s.Validator(expiry)
	missing := (*roadworks.Snapshot)(nil).Validator(s.CollectedAt)
	if fresh != last || fresh == stale || missing == fresh || missing == stale {
		t.Fatalf("fresh %q, last second %q, stale %q, missing %q", fresh, last, stale, missing)
	}
	other := *s
	other.Version = "another"
	if other.Validator(s.CollectedAt) == fresh {
		t.Fatal("two documents have one validator")
	}
}
