package connector

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"math/bits"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/stars"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/verdict"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/warnings"
)

// nightSite is one site of a synthetic snapshot.
type nightSite struct {
	id, zone, region string
	lat, lon         float64
	fetched          time.Time
	dark, twilight   []time.Time // clear hours
	unlisted         int         // clear hours that the capped list leaves out
}

func nightSky(t *testing.T, sites []nightSite) *stars.Dataset {
	t.Helper()
	var newest time.Time
	var out []map[string]any
	for _, s := range sites {
		if s.fetched.After(newest) {
			newest = s.fetched
		}
		hours := []stars.CompactHour{}
		for _, h := range s.dark {
			hours = append(hours, stars.CompactHour{Unix: h.Unix(), Dark: true})
		}
		for _, h := range s.twilight {
			hours = append(hours, stars.CompactHour{Unix: h.Unix()})
		}
		out = append(out, map[string]any{
			"id": s.id, "lp_zone": s.zone, "warning_region": s.region, "lat": s.lat, "lon": s.lon,
			"forecast_fetched_at": s.fetched, "clear_hours": hours,
			"clear_dark_hours": len(s.dark) + s.unlisted, "clear_twilight_hours": len(hours) + s.unlisted,
		})
	}
	body, err := json.Marshal(map[string]any{"fetched_at": newest, "sites": out})
	if err != nil {
		t.Fatal(err)
	}
	ds, err := stars.Parse(body, []byte(`{"sites":[]}`), "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	return ds
}

// grampianWarning is a screen with one warning for Grampian in the small hours
// of 21 October 2026, and none in the other regions. An empty severity is a
// feed that was not read.
func grampianWarning(now time.Time, severity string) *warningScreen {
	snap := &warnings.Snapshot{Version: 1, CreatedAt: now}
	for _, code := range warnings.Regions {
		r := warnings.Region{Code: code, Complete: true, CheckedAt: now, Items: []warnings.Item{}}
		if code == "gr" && severity == "" {
			r = warnings.Region{Code: code}
		} else if code == "gr" {
			title := severity + " warning of wind affecting Grampian"
			r.Items = []warnings.Item{{Title: title, Description: title + ": Moray valid from 0100 Wed 21 Oct to 0600 Wed 21 Oct", Link: warnings.OfficialURL + "#?date=2026-10-21&id=synthetic"}}
		}
		snap.Regions = append(snap.Regions, r)
	}
	return &warningScreen{snapshot: snap, now: now}
}

func clockHours(from time.Time, n int) []time.Time {
	var out []time.Time
	for h := 0; h < n; h++ {
		out = append(out, from.Add(time.Duration(h)*time.Hour))
	}
	return out
}

// More sites than the shortlist holds, all of them worse than one other site,
// which is behind them by clear hours or by distance.
func TestNightSearchKeepsTheBestSite(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	night := stars.NightDay(now.Add(8 * time.Hour))
	// The moon is 72% lit and sets before midnight, so an hour of the evening
	// counts 0.28 and an hour of the morning counts 1.
	evening := func(n int) []time.Time { return clockHours(time.Date(2026, 10, 20, 18, 0, 0, 0, time.UTC), n) }
	morning := func(n int) []time.Time { return clockHours(time.Date(2026, 10, 21, 1, 0, 0, 0, time.UTC), n) }
	for _, tc := range []struct {
		name        string
		crowd, best nightSite
		want        verdict.Verdict
		screen      *warningScreen
	}{
		{"go behind longer moonlit nights", nightSite{dark: evening(4)}, nightSite{dark: morning(3)}, verdict.Go, nil},
		{"marginal behind longer moonlit nights", nightSite{dark: evening(4)}, nightSite{dark: morning(2)}, verdict.Marginal, nil},
		{"best go behind longer nights", nightSite{dark: append(evening(5), morning(3)...)}, nightSite{dark: morning(5)}, verdict.Go, nil},
		{"best go behind more moonless hours", nightSite{dark: morning(4)}, nightSite{dark: append(evening(5), morning(3)...)}, verdict.Go, nil},
		{"behind a yellow warning", nightSite{region: "gr", dark: morning(3)}, nightSite{region: "he", dark: morning(3)}, verdict.Go, grampianWarning(now, "Yellow")},
		{"behind an amber warning", nightSite{region: "gr", dark: morning(3)}, nightSite{region: "he", dark: morning(3)}, verdict.Go, grampianWarning(now, "Amber")},
		{"behind an unread warning feed", nightSite{region: "gr", dark: morning(3)}, nightSite{region: "he", dark: morning(3)}, verdict.Go, grampianWarning(now, "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sites []nightSite
			for n := range nightCandidates + 10 {
				s := tc.crowd
				s.id, s.zone, s.lat, s.lon, s.fetched = fmt.Sprintf("crowd-%02d", n), "pristine", 57+float64(n)*0.0005, -3.5, now
				sites = append(sites, s)
			}
			best := tc.best
			best.id, best.zone, best.lat, best.lon, best.fetched = "best", "rural", 57.07, -3.5, now
			sites = append(sites, best)
			ds := nightSky(t, sites)

			options, note := planNights(ds, PlanQuery{Lat: 57, Lon: -3.5, RadiusKm: 30, Limit: 3}, night, now, tc.screen)
			if len(options) == 0 || options[0].SiteID != "best" || options[0].Verdict != tc.want {
				t.Errorf("plan = %+v %q, want the best site first, %s", options, note, tc.want)
			}
			if r := checkNight(ds, night, 57, -3.5, now, tc.screen); r.Verdict != tc.want || r.Night == nil || r.Night.SiteID != "best" {
				t.Errorf("check = %s %+v, want the best site, %s", r.Verdict, r.Night, tc.want)
			}
			// From a cloudy point more than 10 km away, it is an alternative.
			ds = nightSky(t, append(sites, nightSite{id: "here", zone: "rural", region: "gr", lat: 56.9, lon: -3.5, fetched: now}))
			if r := checkNight(ds, night, 56.9, -3.5, now, tc.screen); len(r.NearbyNights) == 0 || r.NearbyNights[0].SiteID != "best" {
				t.Errorf("alternatives = %+v, want the best site first", r.NearbyNights)
			}
		})
	}
}

// Each of five places is a full 2 km grid: one site and the 20 others within
// 5 km of it. All sites of a place rank before the sites of the next place. The
// searches must still reach each place.
func TestNightSearchReachesEachPlace(t *testing.T) {
	const lat, lon = 57.2, -3.6
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) // new moon
	night := stars.NightDay(now.Add(8 * time.Hour))
	hours := clockHours(time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC), 12)
	const north = 180 / (math.Pi * 6371.0088) // degrees in a kilometre
	east := north / math.Cos(lat*math.Pi/180)
	sites := []nightSite{{id: "here", lat: lat, lon: lon, fetched: now}}
	var want []string
	for place := range MaxOptions {
		sin, cos := math.Sincos(2 * math.Pi * float64(place) / MaxOptions)
		for dx := -2; dx <= 2; dx++ {
			for dy := -2; dy <= 2; dy++ {
				if dx*dx+dy*dy > 5 {
					continue // more than 5 km away
				}
				s := nightSite{
					id:  fmt.Sprintf("place%d%+d%+d", place, dx, dy),
					lat: lat + (20*cos+2*float64(dy))*north, lon: lon + (20*sin+2*float64(dx))*east,
					fetched: now, dark: hours[:len(hours)-2*place-1],
				}
				if dx == 0 && dy == 0 {
					s.dark = hours[:len(hours)-2*place]
					want = append(want, s.id)
				}
				sites = append(sites, s)
			}
		}
	}
	ds := nightSky(t, sites)
	ids := func(options []NightOption) []string {
		return siteIDs(options, func(o NightOption) string { return o.SiteID })
	}
	for limit := 1; limit <= MaxOptions; limit++ {
		if options, note := planNights(ds, PlanQuery{Lat: lat, Lon: lon, RadiusKm: 30, Limit: limit}, night, now); !slices.Equal(ids(options), want[:limit]) {
			t.Errorf("a plan of %d offers %v %q, want %v", limit, ids(options), note, want[:limit])
		}
	}
	if r := checkNight(ds, night, lat, lon, now, nil); r.Verdict != verdict.No || !slices.Equal(ids(r.NearbyNights), want[:2]) {
		t.Errorf("a check is %s and offers %v, want %v", r.Verdict, ids(r.NearbyNights), want[:2])
	}
}

func checkNight(ds *stars.Dataset, night int32, lat, lon float64, now time.Time, screen *warningScreen) CheckResultItem {
	return (&Service{}).checkNight(ds, checkPlan{item: CheckItem{Activity: ActivityStargaze, Date: dayName(night)}, day: night, lat: lat, lon: lon}, now, screen)
}

// Invariant: a plan and a check offer what an assessment of each site alone
// gives, in one order: verdict, dark score, clear-twilight hours without a dark
// one, distance and ID. The options are 5 km apart. That holds for any mix of
// moon, warnings, forecast age and capped hour lists.
func TestNightSearchAgreesWithEachSiteAlone(t *testing.T) {
	const lat, lon, planKm = 57.2, -3.6, 25
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	night := stars.NightDay(now.Add(8 * time.Hour))
	hours := clockHours(time.Date(2026, 10, 20, 18, 0, 0, 0, time.UTC), 12) // the moon sets between the two halves
	// A forecast ends 48 hours after its fetch. Two of these ages reach the
	// morning of the 21st, one ends in the night and one before it.
	ages := []time.Duration{0, 26 * time.Hour, 34 * time.Hour, 50 * time.Hour}
	type alone struct {
		NightOption
		score, km float64
		twilight  int
	}
	// offered are the IDs of the first few sites that suit.
	offered := func(ranked []alone, radius float64, limit, worst int) []string {
		var out []alone
		for _, a := range ranked {
			near := func(o alone) bool { return stars.DistanceKm(o.Lat, o.Lon, a.Lat, a.Lon) < 5 }
			if a.km <= radius && a.Verdict.Rank() <= worst && len(out) < limit && !slices.ContainsFunc(out, near) {
				out = append(out, a)
			}
		}
		return siteIDs(out, func(a alone) string { return a.SiteID })
	}
	optionIDs := func(options []NightOption) []string {
		return siteIDs(options, func(o NightOption) string { return o.SiteID })
	}
	seen := map[string]int{}
	for seed := uint64(1); seed <= 80; seed++ {
		rng := rand.New(rand.NewPCG(seed, 0))
		// Each site is in one of four groups that share weather, a warning
		// region and a forecast. The first two hold most of the sites.
		type group struct {
			region string
			age    time.Duration
			clear  [2]float64 // the chance of a clear hour in each half
			dark   float64    // the chance that a clear hour is dark
		}
		var groups [4]group
		for g := range groups {
			groups[g] = group{
				[]string{"gr", "he"}[rng.IntN(2)], ages[rng.IntN(len(ages))],
				[2]float64{rng.Float64() * rng.Float64(), rng.Float64() * rng.Float64()},
				[]float64{0, 0.85, 1}[rng.IntN(3)],
			}
		}
		centre := []float64{1, 0.2, 0}[rng.IntN(3)] // of the chances, near the point
		var sites []nightSite
		for n, id := range rng.Perm(24 * 24) { // a 2 km grid
			g := groups[min(bits.TrailingZeros32(rng.Uint32()), len(groups)-1)]
			s := nightSite{
				id: fmt.Sprintf("s%03d", id), zone: []string{"pristine", "excellent", "rural"}[rng.IntN(3)], region: g.region,
				lat: lat - 0.21 + float64(n/24)*0.018, lon: lon - 0.38 + float64(n%24)*0.0332, fetched: now.Add(-g.age),
			}
			chance := 1.0
			if stars.DistanceKm(lat, lon, s.lat, s.lon) < 12 {
				chance = centre
			}
			for i, h := range hours {
				if rng.Float64() >= chance*g.clear[2*i/len(hours)] {
					continue
				}
				if rng.Float64() < g.dark {
					s.dark = append(s.dark, h)
				} else {
					s.twilight = append(s.twilight, h)
				}
			}
			if rng.IntN(10) == 0 {
				s.unlisted = 5
			}
			sites = append(sites, s)
		}
		ds := nightSky(t, sites)
		screen := grampianWarning(now, []string{"", "Yellow", "Amber"}[rng.IntN(3)])

		var ranked []alone
		for i := range ds.Sites {
			site := &ds.Sites[i]
			w := ds.Windows(stars.WindowsQuery{SiteID: site.ID, Lat: site.Lat, Lon: site.Lon, RadiusKm: 0.01, Nights: 1, Night: night, Limit: 1, Now: now})
			a := alone{NightOption: nightOption(ds, &w[0], night, now, screen), score: stars.DarkScore(&w[0].Nights[0]), km: stars.DistanceKm(lat, lon, site.Lat, site.Lon)}
			if a.ClearDark == 0 {
				a.twilight = w[0].ClearTwilight
			}
			ranked = append(ranked, a)
		}
		slices.SortFunc(ranked, func(a, b alone) int {
			return cmp.Or(
				cmp.Compare(a.Verdict.Rank(), b.Verdict.Rank()), cmp.Compare(b.score, a.score), cmp.Compare(b.twilight, a.twilight),
				cmp.Compare(a.km, b.km), cmp.Compare(a.SiteID, b.SiteID),
			)
		})

		for _, limit := range []int{1, 3, MaxOptions} {
			options, _ := planNights(ds, PlanQuery{Lat: lat, Lon: lon, RadiusKm: planKm, Limit: limit}, night, now, screen)
			if got, want := optionIDs(options), offered(ranked, planKm, limit, verdict.Marginal.Rank()); !slices.Equal(got, want) {
				t.Fatalf("seed %d: a plan of %d offers %v, want %v", seed, limit, got, want)
			}
		}
		best := ranked[slices.IndexFunc(ranked, func(a alone) bool { return a.km <= 10 })]
		seen[string(best.Verdict)]++
		r := checkNight(ds, night, lat, lon, now, screen)
		if r.Verdict != best.Verdict || r.Night.SiteID != best.SiteID {
			t.Fatalf("seed %d: a check gives %s at %s, want %s at %s", seed, r.Verdict, r.Night.SiteID, best.Verdict, best.SiteID)
		}
		if got, want := optionIDs(r.NearbyNights), offered(ranked, 30, 2, min(best.Verdict.Rank()-1, verdict.Marginal.Rank())); !slices.Equal(got, want) {
			t.Fatalf("seed %d: a check that is %s offers %v, want %v", seed, best.Verdict, got, want)
		}
		seen["alternatives"] += min(len(r.NearbyNights), 1)
	}
	for _, kind := range []string{"go", "marginal", "unknown", "alternatives"} {
		if seen[kind] < 5 {
			t.Errorf("too few seeds of a kind: %v", seen)
		}
	}
}

func siteIDs[T any](options []T, id func(T) string) []string {
	var out []string
	for _, o := range options {
		out = append(out, id(o))
	}
	return out
}

// The nights of Lerwick do not get dark in June. A plan and a check say so for
// each day, also after the end of the forecast.
func TestMidsummerNightsDoNotWaitForTheForecast(t *testing.T) {
	const why = "The sky does not get dark this night: the sun stays less than 10 degrees below the horizon. Moon illumination"
	now := time.Date(2026, 6, 21, 12, 0, 0, 0, time.UTC)
	ds := nightSky(t, []nightSite{{id: "lerwick", lat: 60.15, lon: -1.15, fetched: now}})
	for ahead := range int32(13) {
		night := stars.FirstNight(now) + ahead
		options, note := planNights(ds, PlanQuery{Lat: 60.15, Lon: -1.2, RadiusKm: 30, Limit: 3}, night, now)
		if len(options) != 0 || !strings.HasPrefix(note, why) {
			t.Errorf("%s: plan = %+v %q", dayName(night), options, note)
		}
		if r := checkNight(ds, night, 60.15, -1.2, now, nil); r.Verdict != verdict.No || !strings.HasPrefix(r.Why, why) {
			t.Errorf("%s: check = %s %q", dayName(night), r.Verdict, r.Why)
		}
	}
}

type nightSource struct{ ds *stars.Dataset }

func (s nightSource) Current() *stars.Dataset { return s.ds }

// A plan, a check and the light answer agree on a night that never gets dark,
// however old the forecast of the site is.
func TestMidsummerNightsNeedNoForecast(t *testing.T) {
	const why = "The sky does not get dark this night: the sun stays less than 10 degrees below the horizon."
	now := time.Date(2026, 6, 21, 12, 0, 0, 0, time.UTC)
	lat, lon, date := 60.15, -1.2, "2026-06-23"
	for _, fetched := range []time.Time{now, now.Add(-49 * time.Hour), now.Add(10 * time.Minute), {}} {
		ds := nightSky(t, []nightSite{{id: "lerwick", lat: 60.15, lon: -1.15, fetched: fetched}, {id: "far", lat: 55, lon: -4, fetched: now}})
		if fetched.IsZero() {
			ds.Sites[0].ForecastFetchedAt = time.Time{}
		}
		svc := &Service{Data: nightSource{ds}, Now: func() time.Time { return now }}
		if r := checkNight(ds, stars.FirstNight(now)+2, lat, lon, now, nil); r.Verdict != verdict.No || !strings.HasPrefix(r.Why, why) {
			t.Errorf("fetched %s: check = %s %q", fetched, r.Verdict, r.Why)
		}
		env, err := svc.Light(LightParams{Lat: &lat, Lon: &lon, From: &date, To: &date})
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range env.Data.(LightResult).Nights {
			if n.Verdict != verdict.No || n.Why != why {
				t.Errorf("fetched %s: light on %s = %s %q", fetched, n.Night, n.Verdict, n.Why)
			}
		}
	}
}

// A plan without options gives the reason of its best site. Clear sites that a
// warning rules out are not cloudy, and neither is a night past the forecast.
func TestEmptyPlanDoesNotBlameCloud(t *testing.T) {
	october, may := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC), time.Date(2027, 5, 18, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		now    time.Time
		ahead  int32
		lat    float64
		site   nightSite
		screen *warningScreen
		want   string
	}{
		{"an amber warning", october, 0, 57, nightSite{id: "clear", region: "gr", lat: 57.01, lon: -1.63, fetched: october, dark: clockHours(time.Date(2026, 10, 21, 1, 0, 0, 0, time.UTC), 4)}, grampianWarning(october, "Amber"), "Amber warning of wind affecting Grampian"},
		// The point is just south of the edge of the dark, and the site north of it.
		{"a light night north of the point", may, 4, 59.45, nightSite{id: "fair-isle", lat: 59.53, lon: -1.63, fetched: may}, nil, "The sky does not get dark this night"},
	} {
		options, note := planNights(nightSky(t, []nightSite{tc.site}), PlanQuery{Lat: tc.lat, Lon: -1.63, RadiusKm: 30, Limit: 3}, stars.FirstNight(tc.now)+tc.ahead, tc.now, tc.screen)
		if len(options) != 0 || strings.Contains(note, "Cloudy") || !strings.Contains(note, tc.want) {
			t.Errorf("%s: plan = %+v %q, want %q", tc.name, options, note, tc.want)
		}
	}
}

// The best site of an undecided night can be in a region without a warning.
// The note still gives the warning at the point.
func TestUndecidedPlanKeepsTheWarningAtThePoint(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	night := stars.NightDay(now.Add(8 * time.Hour))
	early := now.Add(-38 * time.Hour) // a forecast that ends at 22:00
	var crowd []nightSite
	for n := range nightCandidates + 10 {
		crowd = append(crowd, nightSite{id: fmt.Sprintf("crowd-%02d", n), region: "he", lat: 57.05 + float64(n)*0.0005, lon: -3.5, fetched: early, dark: []time.Time{now.Add(8 * time.Hour)}})
	}
	point := nightSite{id: "point", region: "gr", lat: 57.001, lon: -3.5, fetched: early}
	cloudy := nightSite{id: "cloudy", region: "gr", lat: 57.001, lon: -3.5, fetched: now}
	const words = "Weather uncertain for the rest of the night."
	const amber = " At site %s, 0.1 km away:\nAmber warning of wind affecting Grampian\n"
	const unread = " At site %s, 0.1 km away: Met Office warnings unknown: "
	for _, tc := range []struct {
		name, severity string
		sites          []nightSite
		first, warning string
	}{
		{"amber past the shortlist", "Amber", append(crowd, point), words, fmt.Sprintf(amber, "point")},
		{"amber", "Amber", append(crowd[:3:3], point), "At site crowd-00, 5.6 km away: " + words, fmt.Sprintf(amber, "point")},
		{"unread feed", "", append(crowd, point), words, fmt.Sprintf(unread, "point")},
		{"yellow does not decide a night", "Yellow", append(crowd, point), words, ""},
		{"no unknown site but the point", "", []nightSite{point}, words + " ", ""},
		{"cloudy at the point", "Amber", append(crowd[:3:3], cloudy), "At site crowd-00, 5.6 km away: " + words, fmt.Sprintf(amber, "cloudy")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options, note := planNights(nightSky(t, tc.sites), PlanQuery{Lat: 57, Lon: -3.5, RadiusKm: 30, Limit: 3}, night, now, grampianWarning(now, tc.severity))
			if len(options) != 0 || !strings.HasPrefix(note, tc.first) || !strings.Contains(note, tc.warning) {
				t.Errorf("plan = %+v %q, want %q and %q", options, note, tc.first, tc.warning)
			}
			if tc.warning == "" && strings.Contains(note, "At site") || strings.Count(note, "Met Office warnings unknown") > 1 {
				t.Errorf("note = %q", note)
			}
		})
	}
}
