package connector

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
)

func busSnapshot(date string, distance float64, arrival, departure string) *walks.AccessSnapshot {
	return &walks.AccessSnapshot{Walks: map[string]walks.BusStop{"walk": {
		ID: "stop", Distance: distance, Days: map[string]walks.BusDay{date: {Arrival: arrival, Departure: departure, Routes: []string{"201"}}},
	}}}
}

func gtfsClock(seconds int) string {
	return fmt.Sprintf("%02d:%02d:%02d", seconds/3600, seconds/60%60, seconds%60)
}

// Invariant: accessFor returns exactly the whole start minutes after the first
// bus and its transfer from which the walk and the second transfer end before
// the last bus. The oracle tries each minute of two days in Unix seconds. Its
// service-day starts are written out by hand: GTFS counts from twelve hours
// before noon, so they are not midnight on the two clock-change Sundays.
func TestAccessAgreesWithEachStartMinute(t *testing.T) {
	starts := []struct{ date, start string }{
		{"2026-03-28", "2026-03-28T00:00:00Z"},
		{"2026-03-29", "2026-03-28T23:00:00Z"},
		{"2026-07-01", "2026-06-30T23:00:00Z"},
		{"2026-10-24", "2026-10-23T23:00:00Z"},
		{"2026-10-25", "2026-10-25T00:00:00Z"},
		{"2026-12-10", "2026-12-10T00:00:00Z"},
	}
	// Each distance is a whole number of seconds at 4 km/h and each duration a
	// whole number of quarter hours, so both sides of a bound are exact.
	distances := []float64{0, 250, 1000, 3000, -250, -4000, 1e13, math.NaN(), math.Inf(1), math.Inf(-1)}
	r := rand.New(rand.NewPCG(20261210, 1))
	for _, day := range starts {
		date := day.date
		origin, err := time.Parse(time.RFC3339, day.start)
		if err != nil {
			t.Fatal(err)
		}
		noon := origin.Add(12 * time.Hour)
		none, some, late := 0, 0, 0
		for range 1500 {
			distance := distances[r.IntN(4)]
			if r.IntN(8) == 0 {
				distance = distances[4+r.IntN(len(distances)-4)]
			}
			arrive, depart := r.IntN(13*3600), 17*3600+r.IntN(12*3600)
			w := walks.Walk{ID: "walk", DurationH: float64(1+r.IntN(56)) / 4}
			// Half of the cases put the last bus within two minutes of the bound.
			if r.IntN(2) == 0 && distance >= 0 && distance < 1e6 {
				depart = arrive + int(distance*1.8) + int(w.DurationH*3600) + r.IntN(240)
			}
			var first, last int64
			count := 0
			if distance >= 0 && distance < 1e6 && arrive < 12*3600 && depart >= 18*3600 && depart < 28*3600 {
				for m := origin.Unix() - 3600; m < origin.Unix()+48*3600; m += 60 {
					left := m - origin.Unix() - int64(arrive) - int64(distance*0.9)
					spare := origin.Unix() + int64(depart) - m - int64(w.DurationH*3600) - int64(distance*0.9)
					if left > 0 && spare > 0 {
						if count++; count == 1 {
							first = m
						}
						last = m
					}
				}
			}
			a, from, by := accessFor(busSnapshot(date, distance, gtfsClock(arrive), gtfsClock(depart)), &w, noon)
			name := fmt.Sprintf("%s %v m %v h, %s to %s", date, distance, w.DurationH, gtfsClock(arrive), gtfsClock(depart))
			if count == 0 {
				none++
				if a != nil {
					t.Fatalf("%s: access %+v from %s by %s, want none", name, a, from, by)
				}
				continue
			}
			some++
			if depart >= 24*3600 {
				late++
			}
			if a == nil || from.Unix() != first || by.Unix() != last || count != int(by.Sub(from)/time.Minute)+1 {
				t.Fatalf("%s: access %+v from %s by %s, want %d minutes from %s by %s", name, a, from, by, count, time.Unix(first, 0).UTC(), time.Unix(last, 0).UTC())
			}
			if a.Arrive != gtfsClock(arrive) || a.Depart != gtfsClock(depart) {
				t.Fatalf("%s: access %+v does not quote the timetable", name, a)
			}
		}
		if none < 100 || some < 100 || late < 100 {
			t.Fatalf("%s: %d cases without access, %d with it and %d after midnight are too few", date, none, some, late)
		}
	}
}

func TestAccessBounds(t *testing.T) {
	const date = "2026-12-10"
	noon := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, arrival, departure string
		distance, hours          float64
		from, by                 string
	}{
		{"one feasible minute", "08:00:00", "18:02:00", 1000, 9.5, "10 08:16", "10 08:16"},
		{"no feasible minute", "08:00:00", "18:01:00", 1000, 9.5, "", ""},
		{"last bus after midnight", "07:21:00", "25:08:00", 0, 3, "10 07:22", "10 22:07"},
		{"last bus at the end of the night", "07:21:00", "27:59:59", 0, 3, "10 07:22", "11 00:59"},
		{"next morning's bus", "07:21:00", "28:00:00", 0, 3, "", ""},
		{"first bus after midnight", "24:10:00", "25:08:00", 0, 0.5, "", ""},
		{"negative transfer", "08:00:00", "18:00:00", -4000, 10, "", ""},
		{"transfer too long for a duration", "08:00:00", "18:00:00", 1e13, 1, "", ""},
		{"no last bus", "08:00:00", "", 0, 1, "", ""},
		{"no first bus", "", "19:00:00", 0, 1, "", ""},
		{"signed hour", "+8:00:00", "19:00:00", 0, 1, "", ""},
		{"minute past the hour's end", "08:00:00", "19:60:00", 0, 1, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, from, by := accessFor(busSnapshot(date, tc.distance, tc.arrival, tc.departure), &walks.Walk{ID: "walk", DurationH: tc.hours}, noon)
			if (a != nil) != (tc.from != "") {
				t.Fatalf("access = %+v from %s by %s, want %q to %q", a, from, by, tc.from, tc.by)
			}
			if a != nil && (from.UTC().Format("2 15:04") != tc.from || by.UTC().Format("2 15:04") != tc.by) {
				t.Fatalf("start %s to %s, want %s to %s", from, by, tc.from, tc.by)
			}
		})
	}
}
