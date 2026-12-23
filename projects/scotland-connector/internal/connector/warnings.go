package connector

import (
	"slices"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/verdict"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/warnings"
)

var sourceWarnings = Source{Name: "Met Office", Attribution: "Met Office weather warnings, © Crown copyright", License: "Met Office website terms of use (RSS)", URL: warnings.TermsURL, Use: "verbatim regional RSS warnings and conservative activity suitability screen"}

// The writers assign each walk and site its warning region from simplified
// Boundary-Line council areas (internal/warnregion).
var sourceBoundaryLine = Source{Name: "OS Boundary-Line", Attribution: "Contains OS data © Crown copyright and database right 2026", License: "Open Government Licence v3.0", URL: "https://www.ordnancesurvey.co.uk/products/boundary-line", Use: "council areas that place each walk and site in a Met Office warning region"}

type warningScreen struct {
	snapshot *warnings.Snapshot
	now      time.Time
	cache    map[warningInterval]warningResult
}

func (s *Service) warningScreen(now time.Time) *warningScreen {
	if s.WarningsData == nil {
		return nil
	}
	return &warningScreen{snapshot: s.WarningsData.Current(), now: now}
}

func firstScreen(s []*warningScreen) *warningScreen {
	if len(s) > 0 {
		return s[0]
	}
	return nil
}

// Use the whole civil walking date, or noon-to-noon night, as a conservative
// superset of every offered activity slot. Local AddDate preserves DST days.
func (s *warningScreen) apply(region string, day int32, night bool, v verdict.Verdict, why string) (verdict.Verdict, string) {
	if s == nil {
		return v, why
	}
	from, until := warningBounds(day, night)
	return s.assess(region, from, until, v, why)
}

func warningBounds(day int32, night bool) (time.Time, time.Time) {
	loc := lightLondon
	date := time.Unix(int64(day)*86400, 0).UTC()
	hour := 0
	if night {
		hour = 12
	}
	from := time.Date(date.Year(), date.Month(), date.Day(), hour, 0, 0, 0, loc)
	return from, from.AddDate(0, 0, 1)
}

func (s *warningScreen) annotate(m *Meta) {
	if s == nil {
		return
	}
	for _, result := range s.cache {
		if result.covered {
			m.Notes = append(m.Notes, warnings.CoverageNote)
			break
		}
	}
	m.Sources = append(m.Sources, sourceWarnings, sourceBoundaryLine)
	version := "unavailable"
	if s.snapshot != nil {
		version = s.snapshot.Digest
	}
	m.DataVersion += "|warnings:" + version
}

// Extend the civil-date screen for long walks whose offered starts can run past
// midnight. The same assessment is used before candidate ranking and output.
func (s *warningScreen) walk(day int32, w *walks.Walk, a walks.Assessment) (verdict.Verdict, string) {
	if s == nil {
		return a.Verdict, a.Why
	}
	from, until := warningBounds(day, false)
	if !a.StartFrom.IsZero() && !a.StartBy.IsZero() && w.DurationH > 0 {
		from = a.StartFrom
		until = a.StartBy.Add(time.Duration(w.DurationH * float64(time.Hour)))
	}
	return s.assess(w.WarningRegion, from, until, a.Verdict, a.Why)
}

// addWarnings adds to a reason what it lacks of the warning text of another slot: a
// note on the coverage, and three lines for each warning.
func addWarnings(why, text string) string {
	note, items, _ := strings.Cut(text, "\n")
	parts := []string{note}
	if items != "" {
		for item := range slices.Chunk(strings.Split(items, "\n"), 3) {
			parts = append(parts, "\n"+strings.Join(item, "\n"))
		}
	}
	for _, part := range parts {
		if !strings.Contains(why, part) {
			why += part
		}
	}
	return why
}

// Cache each region and
// interval's warning result within the request, before applying its weather
// verdict, to avoid parsing the same feed text for every nearby walk/site.
type (
	warningInterval struct {
		region      string
		from, until time.Time
	}
	warningResult struct {
		verdict verdict.Verdict
		why     string
		covered bool
	}
)

func (s *warningScreen) assess(region string, from, until time.Time, v verdict.Verdict, why string) (verdict.Verdict, string) {
	if s.cache == nil {
		s.cache = map[warningInterval]warningResult{}
	}
	key := warningInterval{region, from, until}
	r, ok := s.cache[key]
	if !ok {
		r.verdict, r.why, r.covered = warnings.Apply(s.snapshot, region, s.now, from, until, verdict.Go, "")
		s.cache[key] = r
	}
	original := v
	switch r.verdict {
	case verdict.No:
		v = verdict.No
	case verdict.Unknown:
		if v == verdict.Go || v == verdict.Marginal {
			v = verdict.Unknown
		}
	case verdict.Marginal:
		if v == verdict.Go {
			v = verdict.Marginal
		}
	}
	if r.covered && r.verdict != verdict.Unknown && original == v {
		return v, why
	}
	return v, why + r.why
}
