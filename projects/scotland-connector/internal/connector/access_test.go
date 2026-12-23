package connector

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
)

const kmPerDegree = 111.195

// north is a stop some km north of 56N 4W, where the tests put the walk and the
// point of the plan.
func north(name string, km float64) walks.BusStop {
	return walks.BusStop{Name: name, Lat: 56 + km/kmPerDegree, Lon: -4}
}

func gtfsClock(seconds int) string {
	return fmt.Sprintf("%02d:%02d:%02d", seconds/3600, seconds/60%60, seconds%60)
}

func dayOf(t *testing.T, date string) int32 {
	t.Helper()
	d, err := time.Parse(time.DateOnly, date)
	if err != nil {
		t.Fatal(err)
	}
	return int32(d.Unix() / 86400)
}

// Invariant: busWays has each link whose buses leave time for the walk, with exactly the
// whole start minutes after the first bus and its transfer from which the walk and the
// second transfer end before the last bus. The ways from near the point come first, by
// the time that they leave less the way on foot, and the others follow by distance. A
// link starts at its nearest stop whose bus has not left. The oracle tries each minute of
// two days in Unix seconds. Its service-day starts are written out by hand: GTFS counts
// from twelve hours before noon, so they are not midnight on the two clock-change Sundays.
func TestBusWaysAgreeWithEachStartMinute(t *testing.T) {
	starts := []struct{ date, start string }{
		{"2026-03-28", "2026-03-28T00:00:00Z"},
		{"2026-03-29", "2026-03-28T23:00:00Z"},
		{"2026-07-01", "2026-06-30T23:00:00Z"},
		{"2026-10-24", "2026-10-23T23:00:00Z"},
		{"2026-10-25", "2026-10-25T00:00:00Z"},
		{"2026-12-10", "2026-12-10T00:00:00Z"},
	}
	// A way that takes whole seconds would put a rounding error on a bound.
	transfers := []float64{0, 0.2503, 0.7001, 0.9999}
	// The answer has one decimal, so 2.04 km is 2.0 and near the point.
	origins := []float64{0.1, 0.8, 1.5, 2.04, 2.06, 7, 30}
	r := rand.New(rand.NewPCG(20261210, 1))
	for _, day := range starts {
		origin, err := time.Parse(time.RFC3339, day.start)
		if err != nil {
			t.Fatal(err)
		}
		none, late, both, shorter, missed := 0, 0, 0, 0, 0
		for range 2500 {
			now := origin.Add(-time.Hour)
			if r.IntN(2) == 0 {
				now = origin.Add(time.Hour + time.Duration(r.IntN(20))*time.Second)
			}
			w := walks.Walk{ID: "walk", Lat: 56, Lon: -4, DurationH: float64(1+r.IntN(56)) / 4}
			s := &walks.AccessSnapshot{Dates: []string{"2020-01-01", day.date}, Walks: map[string][]walks.BusLink{}}
			type option struct {
				from        walks.BusStop
				leave       int
				km          float64
				first, last int64
			}
			options := map[string]option{} // by service
			gone := false
			for i := range 1 + r.IntN(4) {
				to, back := transfers[r.IntN(len(transfers))], transfers[r.IntN(len(transfers))]
				arrive, depart := 3*3600+r.IntN(10*3600), 17*3600+r.IntN(12*3600)
				// Half of the cases put the last bus within two minutes of the bound.
				if r.IntN(2) == 0 {
					depart = arrive + int((to+back)*900) + int(w.DurationH*3600) + r.IntN(240)
				}
				l := walks.BusLink{
					Days: []int{1}, Services: []string{fmt.Sprint("bus ", i)},
					Arrive: gtfsClock(arrive), Stop: len(s.Stops), Depart: gtfsClock(depart), DepartStop: len(s.Stops) + 1,
				}
				if r.IntN(6) == 0 {
					l.Days = []int{0}
				}
				s.Stops = append(s.Stops, north(fmt.Sprint("in ", i), to), north(fmt.Sprint("out ", i), back))
				o, left := option{km: math.Inf(1)}, math.Inf(1) // the nearest stops, and that of a bus that has left
				for range 1 + r.IntN(3) {
					// A link with one place near the point can have others far from it.
					km := origins[r.IntN(len(origins))] + r.Float64()/1000
					stop, leave := north(fmt.Sprintf("%d from %.4f km", i, km), km), 3600+r.IntN(20)
					l.From = append(l.From, walks.Boarding{Stop: len(s.Stops), Leave: gtfsClock(leave)})
					s.Stops = append(s.Stops, stop)
					if origin.Unix()+int64(leave) < now.Unix() {
						left = min(left, km)
					} else if km < o.km {
						o.km, o.from, o.leave = km, stop, leave
					}
				}
				s.Walks["walk"] = append(s.Walks["walk"], l)
				if l.Days[0] == 0 || arrive < 4*3600 || arrive >= 12*3600 || depart < 18*3600 || depart >= 28*3600 {
					continue
				}
				for m := origin.Unix() - 3600; m < origin.Unix()+48*3600; m += 60 {
					left := float64(m-origin.Unix()-int64(arrive)) - to*900
					spare := float64(origin.Unix()+int64(depart)-m-int64(w.DurationH*3600)) - back*900
					if left > 1e-6 && spare > 1e-6 {
						if o.first == 0 {
							o.first = m
						}
						o.last = m
					}
				}
				if o.first == 0 {
					continue
				}
				gone = gone || left < o.km
				if o.leave == 0 {
					continue
				}
				options[l.Services[0]] = o
				if left < o.km {
					missed++
				}
				if depart >= 24*3600 {
					late++
				}
			}
			ways, left := busWays(s, &w, dayOf(t, day.date), now, 56, -4)
			if len(ways) != len(options) || gone && !left {
				t.Fatalf("%s: %d ways %+v, a bus has left: %t, want %+v and %t of %+v", day.date, len(ways), ways, left, options, gone, s.Walks)
			}
			if len(options) == 0 {
				none++
			}
			last, nears := option{}, 0
			spare := func(o option) float64 { return float64(o.last-o.first)/3600 - math.Round(o.km*10)/10*2/4 }
			for i, way := range ways {
				a, link := way.access(s), way.link
				o, ok := options[a.Services[0]]
				if !ok || way.earliest.Unix() != o.first || way.latest.Unix() != o.last {
					t.Fatalf("%s: a way from %s to %s, want %+v", day.date, way.earliest.UTC(), way.latest.UTC(), o)
				}
				delete(options, a.Services[0])
				if a.From != o.from.Name || a.FromLat != o.from.Lat || a.FromLon != -4 || a.FromPointKm != math.Round(o.km*10)/10 || a.Leave != gtfsClock(o.leave) ||
					a.Arrive != link.Arrive || a.Depart != link.Depart || a.Stop != s.Stops[link.Stop].Name || a.DepartStop != s.Stops[link.DepartStop].Name {
					t.Fatalf("%s: access %+v does not quote the timetable, want %+v of %+v", day.date, a, o, link)
				}
				near := o.km < 2.05
				if near {
					nears++
				}
				if near != way.near() || i > 0 && (near && (last.km > 2.05 || spare(o) > spare(last)+1e-9) || !near && last.km > 2.05 && math.Round(o.km*10) < math.Round(last.km*10)) {
					t.Fatalf("%s: way %d is %+v, after %+v", day.date, i, o, last)
				}
				if near && i > 0 && o.km < last.km-0.1 {
					shorter++
				}
				last = o
			}
			if nears > 0 && nears < len(ways) {
				both++
			}
		}
		if none < 500 || late < 250 || both < 80 || shorter < 30 || missed < 60 {
			t.Fatalf("%s: %d cases without a way, %d after midnight, %d with ways from near the point and from far, %d past a nearer stop and %d past a bus that has left are too few", day.date, none, late, both, shorter, missed)
		}
	}
}

func TestBusWayBounds(t *testing.T) {
	const date = "2026-12-10"
	for _, tc := range []struct {
		name, arrival, departure string
		to, back, hours          float64 // km from each stop to the start, and the walk
		from, by                 string
	}{
		// 0.9 km takes 13.5 minutes.
		{"one feasible minute", "08:00:00", "18:01:00", 0.9, 0.9, 9.55, "10 08:14", "10 08:14"},
		{"no feasible minute", "08:00:00", "18:00:00", 0.9, 0.9, 9.55, "", ""},
		{"each stop has its own way", "08:00:00", "18:00:00", 0.45, 0.85, 9, "10 08:07", "10 08:47"},
		{"last bus after midnight", "07:21:00", "25:08:00", 0, 0, 3, "10 07:22", "10 22:07"},
		{"last bus at the end of the night", "07:21:00", "27:59:59", 0, 0, 3, "10 07:22", "11 00:59"},
		{"first bus at the end of the night", "04:00:00", "18:00:00", 0, 0, 3, "10 04:01", "10 14:59"},
		{"first bus in the night", "03:59:59", "18:00:00", 0, 0, 3, "", ""},
		{"next morning's bus", "07:21:00", "28:00:00", 0, 0, 3, "", ""},
		{"last morning bus", "11:59:59", "18:00:00", 0, 0, 3, "10 12:00", "10 14:59"},
		{"first bus at noon", "12:00:00", "18:00:00", 0, 0, 3, "", ""},
		{"last bus before the evening", "08:00:00", "17:59:59", 0, 0, 3, "", ""},
		{"first bus after midnight", "24:10:00", "25:08:00", 0, 0, 0.5, "", ""},
		{"no last bus", "08:00:00", "", 0, 0, 1, "", ""},
		{"no first bus", "", "19:00:00", 0, 0, 1, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &walks.AccessSnapshot{
				Dates: []string{date}, Stops: []walks.BusStop{north("home", 1), north("in", tc.to), north("out", tc.back)},
				Walks: map[string][]walks.BusLink{"walk": {{Days: []int{0}, From: []walks.Boarding{{Stop: 0, Leave: "06:00:00"}}, Services: []string{"1"}, Arrive: tc.arrival, Stop: 1, Depart: tc.departure, DepartStop: 2}}},
			}
			from, by := "", ""
			ways, _ := busWays(s, &walks.Walk{ID: "walk", Lat: 56, Lon: -4, DurationH: tc.hours}, dayOf(t, date), time.Time{}, 56, -4)
			for _, way := range ways {
				from, by = way.earliest.UTC().Format("2 15:04"), way.latest.UTC().Format("2 15:04")
			}
			if from != tc.from || by != tc.by {
				t.Fatalf("start %q to %q, want %q to %q", from, by, tc.from, tc.by)
			}
		})
	}
}
