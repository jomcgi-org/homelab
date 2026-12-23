package connector

import (
	"encoding/json"
	"fmt"
	"math/bits"
	"math/rand/v2"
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
// which is behind them by clear hours, light pollution or distance.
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
			for n := 0; n < 60; n++ {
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

func checkNight(ds *stars.Dataset, night int32, lat, lon float64, now time.Time, screen *warningScreen) CheckResultItem {
	return (&Service{}).checkNight(ds, checkPlan{item: CheckItem{Activity: ActivityStargaze, Date: dayName(night)}, day: night, lat: lat, lon: lon}, now, screen)
}

// The best site by the search is the best site by an assessment of each site
// alone, for any mix of moon, warnings, forecast age and capped hour lists.
func TestNightSearchAgreesWithEachSiteAlone(t *testing.T) {
	const lat, lon, planKm = 57.2, -3.6, 20
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	night := stars.NightDay(now.Add(8 * time.Hour))
	lit := stars.NightMoonLit(night)
	hours := clockHours(time.Date(2026, 10, 20, 18, 0, 0, 0, time.UTC), 12) // the moon sets between the two halves
	// A forecast ends 48 hours after its fetch. Two of these ages reach the
	// morning of the 21st, one ends in the night and one before it.
	ages := []time.Duration{0, 26 * time.Hour, 34 * time.Hour, 50 * time.Hour}
	// A result is a verdict, with the dark score for a night that can be offered.
	type result struct {
		verdict verdict.Verdict
		score   float64
	}
	resultOf := func(o NightOption) result {
		if o.Verdict != verdict.Go && o.Verdict != verdict.Marginal {
			return result{o.Verdict, 0}
		}
		return result{o.Verdict, stars.DarkScore(&stars.NightWindow{ClearDark: o.ClearDark, MoonlessDark: o.MoonlessDark, MoonLit: lit})}
	}
	seen := map[verdict.Verdict]int{}
	for seed := uint64(1); seed <= 60; seed++ {
		rng := rand.New(rand.NewPCG(seed, 0))
		// Each site is in one of four groups that share weather, a warning
		// region and a forecast. The first two hold most of the sites.
		type group struct {
			region string
			age    time.Duration
			clear  [2]float64 // the chance of a clear hour in each half
		}
		var groups [4]group
		for g := range groups {
			groups[g] = group{[]string{"gr", "he"}[rng.IntN(2)], ages[rng.IntN(len(ages))], [2]float64{rng.Float64() * rng.Float64(), rng.Float64() * rng.Float64()}}
		}
		sites := make([]nightSite, 300)
		for n := range sites {
			g := groups[min(bits.TrailingZeros32(rng.Uint32()), len(groups)-1)]
			s := nightSite{
				id: fmt.Sprintf("s%03d", n), zone: []string{"pristine", "excellent", "rural"}[rng.IntN(3)], region: g.region,
				lat: lat + (rng.Float64()-0.5)*0.3, lon: lon + (rng.Float64()-0.5)*0.6, fetched: now.Add(-g.age),
			}
			for i, h := range hours {
				if rng.Float64() >= g.clear[2*i/len(hours)] {
					continue
				}
				if rng.IntN(6) == 0 {
					s.twilight = append(s.twilight, h)
				} else {
					s.dark = append(s.dark, h)
				}
			}
			if rng.IntN(10) == 0 {
				s.unlisted = 5
			}
			sites[n] = s
		}
		ds := nightSky(t, sites)
		screen := grampianWarning(now, []string{"", "Yellow", "Amber"}[rng.IntN(3)])

		wantPlan, wantCheck := result{verdict: verdict.No}, result{verdict: verdict.No}
		for i := range ds.Sites {
			site := &ds.Sites[i]
			w := ds.Windows(stars.WindowsQuery{SiteID: site.ID, Lat: site.Lat, Lon: site.Lon, RadiusKm: 0.01, Nights: 1, Night: night, Limit: 1, Now: now})
			o, _ := nightOption(ds, &w[0], night, now, screen, stars.NightAssessmentOptions{OmitMoonAdvice: true})
			for _, want := range []struct {
				best   *result
				radius float64
			}{{&wantPlan, planKm}, {&wantCheck, siteKm}} {
				r := resultOf(o)
				if stars.DistanceKm(lat, lon, o.Lat, o.Lon) <= want.radius && (r.verdict.Rank() < want.best.verdict.Rank() || r.verdict == want.best.verdict && r.score > want.best.score) {
					*want.best = r
				}
			}
		}
		seen[wantPlan.verdict]++

		options, note := planNights(ds, PlanQuery{Lat: lat, Lon: lon, RadiusKm: planKm, Limit: 3}, night, now, screen)
		if wantPlan.verdict == verdict.Go || wantPlan.verdict == verdict.Marginal {
			if len(options) == 0 || resultOf(options[0]) != wantPlan {
				t.Fatalf("seed %d: plan offers %+v %q, want %+v", seed, options, note, wantPlan)
			}
		} else if len(options) != 0 {
			t.Fatalf("seed %d: plan offers %+v, want no option: the best is %s", seed, options, wantPlan.verdict)
		}
		if r := checkNight(ds, night, lat, lon, now, screen); r.Night == nil || resultOf(r.Night.NightOption) != wantCheck {
			t.Fatalf("seed %d: check = %s %+v, want %+v", seed, r.Verdict, r.Night, wantCheck)
		}
	}
	for _, v := range []verdict.Verdict{verdict.Go, verdict.Marginal, verdict.Unknown} {
		if seen[v] < 3 {
			t.Errorf("too few seeds have a best night of %s: %v", v, seen)
		}
	}
}

func TestMidsummerPlanDoesNotBlameCloud(t *testing.T) {
	now := time.Date(2026, 6, 21, 12, 0, 0, 0, time.UTC)
	ds := nightSky(t, []nightSite{{id: "lerwick", lat: 60.15, lon: -1.15, fetched: now}})
	options, note := planNights(ds, PlanQuery{Lat: 60.15, Lon: -1.2, RadiusKm: 30, Limit: 3}, stars.FirstNight(now), now)
	if len(options) != 0 || strings.Contains(note, "Cloudy") || !strings.Contains(note, "does not get dark") {
		t.Fatalf("plan = %+v %q", options, note)
	}
}

// The best site of an undecided night can be in a region without a warning.
// The note still gives the warning at the point.
func TestUndecidedPlanKeepsTheWarningAtThePoint(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	night := stars.NightDay(now.Add(8 * time.Hour))
	unknown := now.Add(-50 * time.Hour) // a forecast that ends before the night
	var crowd []nightSite
	for n := 0; n < 60; n++ {
		crowd = append(crowd, nightSite{id: fmt.Sprintf("crowd-%02d", n), zone: "pristine", region: "he", lat: 57.05 + float64(n)*0.0005, lon: -3.5, fetched: unknown})
	}
	point := nightSite{id: "point", zone: "rural", region: "gr", lat: 57.001, lon: -3.5, fetched: unknown}
	cloudy := nightSite{id: "cloudy", zone: "rural", region: "gr", lat: 57.001, lon: -3.5, fetched: now}
	const amber = " At site %s, 0.1 km away:\nAmber warning of wind affecting Grampian\n"
	const unread = " At site %s, 0.1 km away: Met Office warnings unknown: "
	for _, tc := range []struct {
		name, severity string
		sites          []nightSite
		first, warning string
	}{
		{"amber", "Amber", append(crowd, point), "Night weather unknown.", fmt.Sprintf(amber, "point")},
		{"unread feed", "", append(crowd, point), "Night weather unknown.", fmt.Sprintf(unread, "point")},
		{"yellow does not decide a night", "Yellow", append(crowd, point), "Night weather unknown.", ""},
		{"no unknown site but the point", "", []nightSite{point}, "Night weather unknown. ", ""},
		{"cloudy at the point", "Amber", append(crowd[:3:3], cloudy), "At site crowd-00, 5.6 km away: Night weather unknown.", fmt.Sprintf(amber, "cloudy")},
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
