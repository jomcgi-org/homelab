package stars

import (
	"math"
	"sort"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/astro"
	_ "time/tzdata" // the image ships no zoneinfo; nights are Scottish local dates
)

var london = mustLoad("Europe/London")

func mustLoad(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

// NightDay numbers the night an instant belongs to by the local calendar date
// of its evening, as days since 1970-01-01: 01:00 on the 20th is part of the
// night of the 19th. Local noon is the boundary.
func NightDay(t time.Time) int32 { return nightFrom(t, 12) }

// nightFrom is t's London date, or the date before it while the London clock
// is short of hour. It reads the clock: the time since midnight is an hour out
// on a day when the clocks change.
func nightFrom(t time.Time, hour int) int32 {
	local := t.In(london)
	y, m, d := local.Date()
	day := int32(time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() / 86400)
	if local.Hour() < hour {
		return day - 1
	}
	return day
}

// NightName formats a NightDay as its evening's date, YYYY-MM-DD.
func NightName(day int32) string {
	return time.Unix(int64(day)*86400, 0).UTC().Format(time.DateOnly)
}

// WindowsQuery asks for the best sites near a point over the next few nights.
type WindowsQuery struct {
	// SiteID restricts follow-up assessments to the originally selected site.
	SiteID   string
	Lat, Lon float64
	RadiusKm float64
	Nights   int
	Limit    int
	// Night, when set, is the one night asked about (a NightDay); Nights is
	// then 1. Zero means the nights from tonight.
	Night int32
	// Now is the query clock. Hours before the top of its hour are dropped,
	// matching the retired monolith's read-time filter.
	Now time.Time
	// Rank, when set, ranks a site for the one night, lowest first, ahead of its
	// dark score. The caller ranks by verdict, so that a site it cannot offer
	// never takes the place of one that it can.
	Rank func(*Site, *NightWindow) int
}

// Nearest returns the nearest site inside the requested reach. ID breaks exact
// distance ties, independently of snapshot ordering or clear-hour ranking.
func (d *Dataset) Nearest(lat, lon, radiusKm float64) (*Site, float64) {
	var best *Site
	distance := 0.0
	d.visit(lat, lon, radiusKm, func(s *Site, km float64) {
		if best == nil || km < distance || km == distance && s.ID < best.ID {
			best, distance = s, km
		}
	})
	return best, distance
}

// MoonlessMaxLit is the lit fraction below which the moon does not count:
// a thin crescent barely brightens the sky.
const MoonlessMaxLit = 0.1

// NightWindow is one night's clear hours at a site.
type NightWindow struct {
	Night         string
	ClearDark     int
	ClearTwilight int
	// MoonlessDark counts clear-dark hours with the moon below the horizon
	// or less than MoonlessMaxLit lit.
	MoonlessDark int
	// MoonLit is the moon's lit fraction at local midnight of the night.
	MoonLit float64
	Hours   []Hour
	// MoonAlt is the moon's altitude in degrees at each of Hours.
	MoonAlt []float32
}

// Climate is a site's climatology for one calendar month.
type Climate struct {
	Month     int
	ClearDark int
	Dark      int
}

// Window is one ranked site.
type Window struct {
	Site          *Site
	DistanceKm    float64
	ClearDark     int
	ClearTwilight int
	Nights        []NightWindow
	MoonlessDark  int
	Climate       *Climate
	rank          int
	score         float64 // DarkScore, summed over the nights
}

// lpRank orders light-pollution zones darkest first.
func lpRank(zone string) int {
	switch zone {
	case "pristine":
		return 0
	case "excellent":
		return 1
	case "rural":
		return 2
	default:
		return 3
	}
}

// morningCutover is the London hour at which the previous night stops being
// "tonight" for a query. No Scottish site has a twilight-dark hour (sun
// below -10 deg) after about 08:10 local, even at midwinter in Shetland, so
// from 09:00 the night still in progress has nothing left to offer and the
// coming evening is the first night asked about.
const morningCutover = 9

// FirstNight is the first night a query starting at now covers: the night in
// progress until the morning cutover, then the coming evening's.
func FirstNight(now time.Time) int32 { return nightFrom(now, morningCutover) }

// NightMoonLit is the moon's lit fraction at local midnight of night (a
// NightDay): the middle of the evening it is named for.
func NightMoonLit(night int32) float64 {
	y, m, d := time.Unix(int64(night+1)*86400, 0).UTC().Date()
	return astro.MoonAt(time.Date(y, m, d, 0, 0, 0, 0, london)).Lit
}

// First is the query's first night.
func (q WindowsQuery) First() int32 {
	if q.Night != 0 {
		return q.Night
	}
	return FirstNight(q.Now)
}

// NightNames lists the nights a query covers, starting with tonight.
func (q WindowsQuery) NightNames() []string {
	first := q.First()
	names := make([]string, q.Nights)
	for i := range names {
		names[i] = NightName(first + int32(i))
	}
	return names
}

// better is the ranking order: the caller's rank, then the dark score, then
// more clear-dark hours, then more clear-twilight hours (the midsummer
// fallback), then a darker light-pollution zone, then nearer, then id so the
// order is total and stable.
func better(a, b *Window) bool {
	if a.rank != b.rank {
		return a.rank < b.rank
	}
	if a.score != b.score {
		return a.score > b.score
	}
	if a.ClearDark != b.ClearDark {
		return a.ClearDark > b.ClearDark
	}
	if a.ClearTwilight != b.ClearTwilight {
		return a.ClearTwilight > b.ClearTwilight
	}
	if ra, rb := lpRank(a.Site.LPZone), lpRank(b.Site.LPZone); ra != rb {
		return ra < rb
	}
	if math.Abs(a.DistanceKm-b.DistanceKm) > 1e-9 {
		return a.DistanceKm < b.DistanceKm
	}
	return a.Site.ID < b.Site.ID
}

// Windows returns the best q.Limit sites within the radius over the requested
// nights, in the order defined by better.
func (d *Dataset) Windows(q WindowsQuery) []Window {
	names := q.NightNames()
	first := q.First()
	last := first + int32(q.Nights)
	cutoff := q.Now.UTC().Truncate(time.Hour).Unix()
	month := int(time.Unix(int64(first)*86400, 0).UTC().Month())

	// The moon's phase is the same for every site; its altitude is not.
	moonLit := make([]float64, len(names))
	for j := range moonLit {
		moonLit[j] = NightMoonLit(first + int32(j))
	}

	// Bounded top-k selection: the limit is at most a handful, so keeping a
	// sorted window of k beats sorting every candidate in a wide radius.
	top := make([]Window, 0, q.Limit+1)
	var counts NightWindow
	d.visit(q.Lat, q.Lon, q.RadiusKm, func(site *Site, dist float64) {
		if q.SiteID != "" && q.SiteID != site.ID {
			return
		}
		until := site.Horizon(d.HourlyUntil)
		w := Window{Site: site, DistanceKm: dist}
		hours := site.Hours
		for i := sort.Search(len(hours), func(i int) bool { return hours[i].Unix >= cutoff }); i < len(hours); i++ {
			h := hours[i]
			if time.Unix(h.Unix+3600, 0).After(until) {
				break
			}
			if h.Night >= last {
				break // hours are time-ordered, so every later hour is too
			}
			if h.Night < first {
				continue
			}
			w.ClearTwilight++
			if h.Dark {
				w.ClearDark++
			}
			if h.Moonless {
				w.MoonlessDark++
			} else if h.Dark {
				w.score += 1 - moonLit[h.Night-first]
			}
		}
		w.score += float64(w.MoonlessDark)
		if q.Rank != nil {
			counts = NightWindow{ClearDark: w.ClearDark, ClearTwilight: w.ClearTwilight, MoonlessDark: w.MoonlessDark, MoonLit: moonLit[0]}
			w.rank = q.Rank(site, &counts)
		}
		if len(top) == q.Limit && !better(&w, &top[len(top)-1]) {
			return
		}
		pos := sort.Search(len(top), func(i int) bool { return better(&w, &top[i]) })
		top = append(top, Window{})
		copy(top[pos+1:], top[pos:])
		top[pos] = w
		if len(top) > q.Limit {
			top = top[:q.Limit]
		}
	})
	windows := top

	// Only the returned few pay for the per-night breakdown, and they share
	// one moon position per hour.
	moons := map[int64]astro.Moon{}
	for i := range windows {
		w := &windows[i]
		w.Nights = make([]NightWindow, len(names))
		for j, n := range names {
			w.Nights[j].Night = n
			w.Nights[j].MoonLit = moonLit[j]
		}
		for _, h := range w.Site.Hours {
			if time.Unix(h.Unix+3600, 0).After(w.Site.Horizon(d.HourlyUntil)) {
				break
			}
			if h.Unix < cutoff || h.Night < first || h.Night >= last {
				continue
			}
			nw := &w.Nights[h.Night-first]
			nw.ClearTwilight++
			moon, ok := moons[h.Unix]
			if !ok {
				moon = astro.MoonAt(time.Unix(h.Unix, 0))
				moons[h.Unix] = moon
			}
			alt := moon.Altitude(w.Site.Lat, w.Site.Lon)
			if h.Dark {
				nw.ClearDark++
				if h.Moonless {
					nw.MoonlessDark++
				}
			}
			nw.Hours = append(nw.Hours, h)
			nw.MoonAlt = append(nw.MoonAlt, float32(alt))
		}
		if w.Site.HasClimate {
			w.Climate = &Climate{Month: month, ClearDark: w.Site.ClimateClear[month-1], Dark: w.Site.ClimateDark[month-1]}
		}
	}
	return windows
}
