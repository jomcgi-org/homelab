package connector

import (
	"math"
	"sort"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/astro"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/stars"
)

type outlookMonth struct {
	Month int      `json:"month"`
	Dark  int      `json:"dark_hours"`
	Clear int      `json:"clear_dark_hours"`
	Share *float64 `json:"clear_dark_share"`
}
type (
	moonWindow struct {
		From  string `json:"from"`
		Until string `json:"until"`
	}
	outlookDay struct {
		Date    string       `json:"date"`
		Windows []moonWindow `json:"moonless_dark_windows"`
	}
	outlookResult struct {
		Query       LightQuery     `json:"query"`
		SiteID      string         `json:"site_id,omitempty"`
		Climatology string         `json:"climatology"`
		Weather     string         `json:"weather"`
		Months      []outlookMonth `json:"months"`
		Rate        []int          `json:"rate_ranking"`
		Absolute    []int          `json:"absolute_ranking"`
		Days        []outlookDay   `json:"days,omitempty"`
	}
)

func outlookDate(key string, value *string, fallback time.Time) (time.Time, error) {
	if value == nil || strings.TrimSpace(*value) == "" {
		return fallback, nil
	}
	d, err := time.ParseInLocation(time.DateOnly, strings.TrimSpace(*value), lightLondon)
	if err != nil {
		return d, &ParamError{key, "expected YYYY-MM-DD"}
	}
	return d, nil
}

func (s *Service) Outlook(p LightParams) (*Envelope, error) {
	now := s.Now()
	lat, lon, err := coordinates(p.Lat, p.Lon)
	if err != nil {
		return nil, err
	}
	radius := float64(DefaultRadiusKm)
	if p.RadiusKm != nil {
		r := *p.RadiusKm
		if math.IsNaN(r) || r < 1 || r > MaxRadiusKm {
			return nil, &ParamError{"radius_km", "expected 1 to 100"}
		}
		radius = round(r, 1)
	}
	y, m, d := now.In(lightLondon).Date()
	from, err := outlookDate("from", p.From, time.Date(y, m, d, 0, 0, 0, 0, lightLondon))
	if err != nil {
		return nil, err
	}
	limit := from.AddDate(1, 0, 0)
	to, err := outlookDate("to", p.To, limit.AddDate(0, 0, -1))
	if err != nil {
		return nil, err
	}
	if from.Year() < 1 || from.Year() > 9999 {
		return nil, &ParamError{"from", "expected a year from 0001 through 9999"}
	}
	if to.Year() < 1 || to.Year() > 9999 {
		return nil, &ParamError{"to", "resolved end date must be within years 0001 through 9999"}
	}
	if to.Before(from) || !to.Before(limit) {
		return nil, &ParamError{"to", "inclusive range must be within one year"}
	}
	daily := to.Before(from.AddDate(0, 0, 7))
	if daily && (from.UTC().Year() < 1 || to.AddDate(0, 0, 1).UTC().Year() > 9999) {
		return nil, &ParamError{"to", "daily window endpoints must be within UTC years 0001 through 9999"}
	}
	q := LightQuery{Lat: lat, Lon: lon, RadiusKm: radius, From: from.Format(time.DateOnly), To: to.Format(time.DateOnly)}
	res := outlookResult{Query: q, Weather: "unknown", Climatology: "unknown", Months: []outlookMonth{}, Rate: []int{}, Absolute: []int{}}
	var ds *stars.Dataset
	if s.Data != nil {
		ds = s.Data.Current()
	}
	if ds != nil {
		site, _ := ds.Nearest(lat, lon, min(radius, float64(siteFarKm)))
		if site != nil {
			res.SiteID = site.ID
			if site.HasClimate {
				res.rankMonths(site, from, to)
			}
		}
	}
	if daily {
		for start := from; !start.After(to); start = start.AddDate(0, 0, 1) {
			end := start.AddDate(0, 0, 1)
			sun := newLightCurve(start, end, func(t time.Time) float64 { return astro.SunElevation(t, lat, lon) })
			moon := newLightCurve(start, end, func(t time.Time) float64 { return astro.MoonAltitude(t, lat, lon) })
			day := outlookDay{Date: start.Format(time.DateOnly), Windows: []moonWindow{}}
			for _, x := range lightIntersect(lightComplement(sun.above(-12), start, end), lightComplement(moon.above(-0.833), start, end)) {
				day.Windows = append(day.Windows, moonWindow{rfc3339(x.from), rfc3339(x.until)})
			}
			res.Days = append(res.Days, day)
		}
	}
	meta := s.meta(ds, nil, now, []Source{sourceCERRA, astronomySource("solar and lunar altitude")})
	if res.SiteID != "" {
		meta.Sources = append(meta.Sources, sourceFalchi)
	}
	return &Envelope{Data: res, Meta: meta, ETag: etag("outlook-v4", meta.DataVersion, meta.AsOf, canonical(q)), Results: len(res.Months)}, nil
}

func (res *outlookResult) rankMonths(site *stars.Site, from, to time.Time) {
	res.Climatology = "CERRA"
	included := [12]bool{}
	for month := time.Date(from.Year(), from.Month(), 1, 0, 0, 0, 0, lightLondon); !month.After(to); month = month.AddDate(0, 1, 0) {
		included[month.Month()-1] = true
	}
	for i, ok := range included {
		if !ok {
			continue
		}
		row := outlookMonth{Month: i + 1, Dark: site.ClimateDark[i], Clear: site.ClimateClear[i]}
		if row.Dark > 0 {
			share := float64(row.Clear) / float64(row.Dark)
			row.Share = &share
		}
		res.Months = append(res.Months, row)
		res.Absolute = append(res.Absolute, i+1)
		if row.Dark >= 300 {
			res.Rate = append(res.Rate, i+1)
		}
	}
	sort.SliceStable(res.Absolute, func(i, j int) bool {
		return site.ClimateClear[res.Absolute[i]-1] > site.ClimateClear[res.Absolute[j]-1]
	})
	sort.SliceStable(res.Rate, func(i, j int) bool {
		a, b := res.Rate[i]-1, res.Rate[j]-1
		return float64(site.ClimateClear[a])/float64(site.ClimateDark[a]) > float64(site.ClimateClear[b])/float64(site.ClimateDark[b])
	})
}
