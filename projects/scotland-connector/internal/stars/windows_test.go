package stars

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/astro"
)

// row is a site of a snapshot, as the writer encodes it for the connector.
type row struct {
	ID       string        `json:"id"`
	Zone     string        `json:"lp_zone"`
	Lat      float64       `json:"lat"`
	Lon      float64       `json:"lon"`
	Fetched  *time.Time    `json:"forecast_fetched_at"`
	Twilight int           `json:"clear_twilight_hours"`
	Hours    []CompactHour `json:"clear_hours"`
}

func parseRows(t *testing.T, rows []row, history string) *Dataset {
	t.Helper()
	body, err := json.Marshal(map[string]any{"sites": rows})
	if err != nil {
		t.Fatal(err)
	}
	ds, err := Parse(body, []byte(history), "v")
	if err != nil {
		t.Fatal(err)
	}
	return ds
}

// randomSearch draws a snapshot and a query for it. Its first night is that of
// date. The sites share three lists of hours and nine places, so that each step
// of the ranking has ties.
func randomSearch(rng *rand.Rand) (rows []row, q WindowsQuery, date time.Time) {
	date = []time.Time{ // both clock changes, a thin moon in December and a full one in June
		time.Date(2026, 3, 27, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 10, 23, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 6, 28, 0, 0, 0, 0, time.UTC),
	}[rng.IntN(4)].AddDate(0, 0, rng.IntN(3))
	morning := time.Date(date.Year(), date.Month(), date.Day(), 9, 0, 0, 0, london)
	now := morning.Add(time.Duration(rng.IntN(23*60)) * time.Minute)

	var lists [3][]CompactHour
	for i := range lists {
		for h := range 80 {
			if rng.IntN(6) == 0 {
				lists[i] = append(lists[i], CompactHour{Unix: morning.Unix() + int64(h)*3600, Cloud: float64(rng.IntN(10)), Dark: rng.IntN(3) > 0})
			}
		}
	}
	for _, id := range rng.Perm(12) {
		hours := slices.Clone(lists[rng.IntN(3)])
		rng.Shuffle(len(hours), func(i, j int) { hours[i], hours[j] = hours[j], hours[i] })
		r := row{
			ID: fmt.Sprintf("site-%02d", id), Zone: []string{"pristine", "excellent", "rural", "other"}[rng.IntN(4)],
			Lat: 57 + float64(rng.IntN(3)-1)/10, Lon: -4 + float64(rng.IntN(3)-1)/10, Hours: hours, Twilight: len(hours),
		}
		if age := rng.IntN(60); age < 55 { // the others have no forecast
			fetched := now.Add(-time.Duration(age) * time.Hour)
			r.Fetched = &fetched
		}
		rows = append(rows, r)
	}

	q = WindowsQuery{Lat: 57, Lon: -4, RadiusKm: []float64{5, 8, 12, 15}[rng.IntN(4)], Nights: 1 + rng.IntN(3), Limit: 1 + rng.IntN(8), Now: now}
	switch rng.IntN(4) {
	case 0: // one night by its date
		date = date.AddDate(0, 0, rng.IntN(3))
		q.Night, q.Nights = int32(date.Unix()/86400), 1
	case 1:
		q.SiteID = rows[0].ID
	}
	return rows, q, date
}

// exhaustive does the search of Windows the long way: it takes each hour of
// each site, finds its night by the calendar, and sorts all of the sites.
func exhaustive(ds *Dataset, rows []row, q WindowsQuery, date time.Time) []Window {
	type candidate struct {
		Window
		zone, metres int
	}
	var found []candidate
	for _, r := range rows {
		km := FastDistanceKm(q.Lat, q.Lon, math.Cos(q.Lat*math.Pi/180), r.Lat, r.Lon, math.Cos(r.Lat*math.Pi/180))
		if km > q.RadiusKm || q.SiteID != "" && q.SiteID != r.ID {
			continue
		}
		site := &ds.Sites[slices.IndexFunc(ds.Sites, func(s Site) bool { return s.ID == r.ID })]
		w := Window{Site: site, DistanceKm: km}
		for n := range q.Nights {
			noon := func(d int) time.Time {
				return time.Date(date.Year(), date.Month(), date.Day()+n+d, 12, 0, 0, 0, london)
			}
			midnight := time.Date(date.Year(), date.Month(), date.Day()+n+1, 0, 0, 0, 0, london)
			night := NightWindow{Night: noon(0).Format(time.DateOnly), MoonLit: astro.MoonIllumination(midnight)}
			for _, h := range site.Hours {
				at := time.Unix(h.Unix, 0)
				if at.Before(noon(0)) || !at.Before(noon(1)) || at.Before(q.Now.Truncate(time.Hour)) ||
					r.Fetched == nil || at.Add(time.Hour).After(r.Fetched.Add(48*time.Hour)) {
					continue
				}
				alt := astro.MoonAltitude(at, r.Lat, r.Lon)
				night.ClearTwilight++
				if h.Dark {
					night.ClearDark++
					if alt < 0 || astro.MoonIllumination(at) < 0.1 {
						night.MoonlessDark++
					}
				}
				night.Hours = append(night.Hours, h)
				night.MoonAlt = append(night.MoonAlt, float32(alt))
			}
			w.Nights = append(w.Nights, night)
			w.ClearDark += night.ClearDark
			w.ClearTwilight += night.ClearTwilight
			w.MoonlessDark += night.MoonlessDark
			w.score += float64(night.MoonlessDark) + float64(night.ClearDark-night.MoonlessDark)*(1-night.MoonLit)
		}
		if q.Rank != nil {
			w.rank = q.Rank(site, &w.Nights[0])
		}
		if month := date.Month(); site.HasClimate {
			w.Climate = &Climate{Month: int(month), ClearDark: site.ClimateClear[month-1], Dark: site.ClimateDark[month-1]}
		}
		found = append(found, candidate{w, slices.Index([]string{"pristine", "excellent", "rural", "other"}, r.Zone), int(km * 1000)})
	}
	slices.SortFunc(found, func(a, b candidate) int {
		return cmp.Or(
			cmp.Compare(a.rank, b.rank), cmp.Compare(b.score, a.score),
			cmp.Compare(b.ClearDark, a.ClearDark), cmp.Compare(b.ClearTwilight, a.ClearTwilight),
			cmp.Compare(a.zone, b.zone), cmp.Compare(a.metres, b.metres), cmp.Compare(a.Site.ID, b.Site.ID),
		)
	})
	var out []Window
	for _, c := range found[:min(len(found), q.Limit)] {
		out = append(out, c.Window)
	}
	return out
}

func describe(windows []Window) string {
	var b strings.Builder
	for _, w := range windows {
		fmt.Fprintf(&b, "%s at %.6f km: %d dark, %d twilight, %d moonless, climate %+v\n", w.Site.ID, w.DistanceKm, w.ClearDark, w.ClearTwilight, w.MoonlessDark, w.Climate)
		for _, n := range w.Nights {
			fmt.Fprintf(&b, "  %+v\n", n)
		}
	}
	return b.String()
}

// Invariant: the search returns the best sites of all in range, with the counts
// and the moon of each night, whatever the order of the snapshot.
func TestWindowsMatchAnExhaustiveSearch(t *testing.T) {
	for seed := range uint64(400) {
		rows, q, date := randomSearch(rand.New(rand.NewPCG(seed, 0)))
		ds := parseRows(t, rows, history("site-01", "site-03", "site-05", "site-07"))
		if q.Nights == 1 && seed%2 == 0 { // a plan ranks by verdict first
			q.Rank = func(s *Site, n *NightWindow) int { return ds.NightVerdict(s, n, int32(date.Unix()/86400)).Rank() }
		}
		if got, want := describe(ds.Windows(q)), describe(exhaustive(ds, rows, q, date)); got != want {
			t.Fatalf("seed %d, %+v:\n%s\nwant\n%s", seed, q, got, want)
		}
	}
}
