package stars

import (
	"fmt"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/astro"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/verdict"
)

// Coverage says how much of a night the hourly forecast reaches.
type Coverage string

const (
	CoverageFull    Coverage = "full"
	CoveragePartial Coverage = "partial"
	CoverageNone    Coverage = "none"
)

// Night bounds for coverage, in UK local time: no Scottish night is dark
// before 16:00 or after 08:00.
const (
	nightStartHour = 16
	nightEndHour   = 8
)

func localHour(day int32, hour int) time.Time {
	y, m, d := time.Unix(int64(day)*86400, 0).UTC().Date()
	return time.Date(y, m, d, hour, 0, 0, 0, london)
}

func nightCoverageUntil(night int32, until time.Time) Coverage {
	switch {
	case !until.Before(localHour(night+1, nightEndHour)):
		return CoverageFull
	case !until.After(localHour(night, nightStartHour)):
		return CoverageNone
	}
	return CoveragePartial
}

// DarkScore weighs a night's clear-dark hours by the moon: a moonless hour
// counts 1 and a moonlit one 1 minus the moon's lit fraction, so a long
// clear night under a thin crescent beats one moonless hour, and a short
// moonless night beats a long one under a full moon.
func DarkScore(n *NightWindow) float64 {
	return float64(n.MoonlessDark) + float64(n.ClearDark-n.MoonlessDark)*(1-n.MoonLit)
}

// goodScore is the DarkScore of a night worth the drive: three hours of
// properly dark sky.
const goodScore = 3

// NightAssessment is a night's verdict and its reason.
type NightAssessment struct {
	Verdict  verdict.Verdict
	Why      string
	Coverage Coverage
}

// NightAssessmentOptions avoids duplicate lunar computation for callers such
// as light that already return date-specific moon events and illumination.
// The suitability rules and coverage remain identical.
type NightAssessmentOptions struct{ OmitMoonAdvice, OmitHourlyUntil bool }

func localDay(t time.Time) string { return t.In(london).Format("Mon 15:04") }

func moonPhrase(n *NightWindow) string {
	pct := int(n.MoonLit*100 + 0.5)
	switch {
	case n.MoonLit < MoonlessMaxLit:
		return "no moon to speak of"
	case n.ClearDark > 0 && n.MoonlessDark == n.ClearDark:
		return "the moon below the horizon"
	case n.MoonlessDark == 0:
		return fmt.Sprintf("under a %d%% moon", pct)
	}
	return fmt.Sprintf("the %d%% moon up for %d of them", pct, n.ClearDark-n.MoonlessDark)
}

// NightVerdict is the verdict for one site on one night, without its reason: a
// search needs it for every site in range.
func (d *Dataset) NightVerdict(site *Site, n *NightWindow, night int32) verdict.Verdict {
	coverage := nightCoverageUntil(night, site.Horizon(d.HourlyUntil))
	switch {
	case coverage != CoverageNone && DarkScore(n) >= goodScore:
		return verdict.Go
	case coverage != CoverageFull, site.cappedBefore(night):
		if neverDark(site, n, night) {
			return verdict.No // whatever the rest of the forecast says
		}
		return verdict.Unknown
	case n.ClearTwilight == 0:
		return verdict.No
	}
	return verdict.Marginal
}

// neverDark reports whether a night has no hour that the snapshot could list for
// the site.
func neverDark(site *Site, n *NightWindow, night int32) bool {
	return n.ClearTwilight == 0 && !GetsDark(night, site.Lat, site.Lon)
}

// GetsDark reports whether the snapshot can list an hour of a night: whether the
// sun is below TwilightFloor at a whole hour. The north has no such hour around
// midsummer, and an empty list then says nothing about cloud. The sun is lowest
// between 23:45 and 00:50 UTC over Scotland, so one of two hours is the darkest.
func GetsDark(night int32, lat, lon float64) bool {
	midnight := time.Unix(int64(night+1)*86400, 0)
	return SunElevation(midnight, lat, lon) < TwilightFloor || SunElevation(midnight.Add(time.Hour), lat, lon) < TwilightFloor
}

// cappedBefore reports whether the site's hour list is capped before night
// ends. The public snapshot lists a site's first clear hours only, so a night
// past the last listed hour reads as fewer than it has.
func (s *Site) cappedBefore(night int32) bool {
	return s.Truncated() && s.listedUntil().Before(localHour(night+1, nightEndHour))
}

// AssessNight gives the verdict for one site on one night and its reason.
// climate, when known, is quoted for nights past the forecast.
func (d *Dataset) AssessNight(site *Site, n *NightWindow, night int32, now time.Time, climate *Climate, options ...NightAssessmentOptions) (a NightAssessment) {
	until := site.Horizon(d.HourlyUntil)
	a = NightAssessment{Verdict: d.NightVerdict(site, n, night), Coverage: nightCoverageUntil(night, until)}
	defer func() {
		if len(options) > 0 && options[0].OmitMoonAdvice {
			return
		}
		if n.ClearDark == 0 {
			a.Why += " " + MoonAdvice(site.Lat, site.Lon, night, now)
		} else if n.MoonLit >= 0.8 && n.MoonlessDark < n.ClearDark {
			a.Why += " Bright moonlight limits faint objects; lunar and planetary viewing can still be worthwhile if skies clear."
		}
	}()
	if neverDark(site, n, night) {
		a.Why = "The sky does not get dark this night: the sun stays less than 10 degrees below the horizon."
		return a
	}
	if a.Coverage == CoverageNone {
		a.Why = "Beyond the hourly forecast, which reaches " + localDay(until) + "."
		if len(options) > 0 && options[0].OmitHourlyUntil {
			a.Why = "Night weather unknown."
		}
		if until.IsZero() {
			a.Why = "No successful forecast fetch is recorded for this site."
		}
		if climate != nil && climate.Dark > 0 {
			a.Why += fmt.Sprintf(" In %s about %d%% of dark hours here are clear.",
				time.Month(climate.Month), (100*climate.ClearDark+climate.Dark/2)/climate.Dark)
		}
		return a
	}
	from := ""
	if first, ok := n.ClearFrom(); ok {
		from = " from " + first.In(london).Format("15:04")
	}
	switch {
	case a.Verdict == verdict.Go:
		a.Why = fmt.Sprintf("%s%s, %s.", hours(n.ClearDark, "clear dark hour"), from, moonPhrase(n))
	case a.Coverage == CoveragePartial:
		a.Why = "The hourly forecast reaches only " + localDay(until) + "; the rest of the night is not forecast yet."
		if len(options) > 0 && options[0].OmitHourlyUntil {
			a.Why = "Weather uncertain for the rest of the night."
		}
	case site.cappedBefore(night):
		a.Why = "The data lists this site's clear hours only up to " + localDay(site.listedUntil()) + "; the rest of the night is not counted yet."
	case n.ClearTwilight == 0 && now.After(localHour(night, nightStartHour)):
		// Earlier hours have been dropped, so "all night" would overstate.
		a.Why = "No clear hour left tonight."
	case n.ClearTwilight == 0:
		a.Why = "Cloudy all night."
	case n.ClearDark == 0:
		a.Why = fmt.Sprintf("Clear for %s%s, but only twilight-dark.", hours(n.ClearTwilight, "hour"), from)
	case n.ClearDark < goodScore:
		a.Why = fmt.Sprintf("Only %s%s, %s.", hours(n.ClearDark, "clear dark hour"), from, moonPhrase(n))
	default:
		a.Why = fmt.Sprintf("%s%s, but %s.", hours(n.ClearDark, "clear dark hour"), from, moonPhrase(n))
	}
	return a
}

// ClearFrom is when the night's clear spell starts: its first clear-dark
// hour, or its first clear-twilight hour when none is dark.
func (n *NightWindow) ClearFrom() (time.Time, bool) {
	for _, h := range n.Hours {
		if h.Dark || n.ClearDark == 0 {
			return time.Unix(h.Unix, 0), true
		}
	}
	return time.Time{}, false
}

// ClearUntil is the end of the night's last clear-dark hour, or of its last
// clear-twilight hour when none is dark.
func (n *NightWindow) ClearUntil() (time.Time, bool) {
	for i := len(n.Hours) - 1; i >= 0; i-- {
		if h := n.Hours[i]; h.Dark || n.ClearDark == 0 {
			return time.Unix(h.Unix+3600, 0), true
		}
	}
	return time.Time{}, false
}

// listedUntil is the end of the site's last listed hour.
func (s *Site) listedUntil() time.Time {
	if len(s.Hours) == 0 {
		return time.Time{}
	}
	return time.Unix(s.Hours[len(s.Hours)-1].Unix+3600, 0)
}

// hours counts hours in words: "1 clear dark hour", "3 clear dark hours".
func hours(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

// MoonAdvice uses geometry independently of the forecast's clear-hour list.
// Ten-minute samples describe the remaining sunset-to-sunrise interval, even
// on twilight-only nights. Civil dates and zone labels disambiguate DST.
func MoonAdvice(lat, lon float64, night int32, now time.Time) string {
	day := time.Unix(int64(night)*86400, 0).UTC()
	_, set, ok := astro.SunTimes(day, lat, lon)
	rise, _, nextOK := astro.SunTimes(day.AddDate(0, 0, 1), lat, lon)
	lit := NightMoonLit(night)
	prefix := fmt.Sprintf("Moon illumination about %.0f%% at local midnight.", lit*100)
	if !ok || !nextOK {
		return prefix + " Nighttime horizon geometry unavailable."
	}
	from := set
	if now.After(from) {
		from = now
	}
	if !from.Before(rise) {
		return prefix + " No sunset-to-sunrise interval remains for this night."
	}
	// A plan asks at the top of the hour, so the sun can be up already.
	if rise.Sub(from) < time.Hour {
		return prefix + " Less than an hour of this night is left."
	}

	total, up := rise.Sub(from), time.Duration(0)
	for at := from; at.Before(rise); at = at.Add(10 * time.Minute) {
		end := at.Add(10 * time.Minute)
		if end.After(rise) {
			end = rise
		}
		if astro.MoonAltitude(at, lat, lon) > 0 {
			up += end.Sub(at)
		}
	}
	period := "night"
	if now.After(set) {
		period = "remaining night"
	}
	prefix += " " + moonDuration(up, total, period) + fmt.Sprintf(" (%s to %s).", from.In(london).Format("Mon 15:04 MST"), rise.In(london).Format("Mon 15:04 MST"))

	if lit >= 0.8 && up > 0 {
		prefix += " Bright moonlight limits faint objects while it is up; lunar and planetary viewing can still be worthwhile if skies clear."
	}
	return prefix
}

func moonDuration(up, total time.Duration, period string) string {
	if up == 0 {
		return "The moon is expected below the horizon for the " + period
	}
	extent := "for part of the " + period
	if up == total {
		extent = "all " + period
	} else if float64(up)/float64(total) >= 0.9 {
		extent = "almost all " + period
	}
	return fmt.Sprintf("The moon is up %s, about %.1f of %.1f h", extent, up.Hours(), total.Hours())
}
