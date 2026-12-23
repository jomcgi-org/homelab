package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/r2"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/stars"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
)

// feed packs GTFS tables into an archive.
func feed(t *testing.T, tables map[string]string) *zip.Reader {
	t.Helper()
	data := archive(t, tables)
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	return z
}

func archive(t *testing.T, tables map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for name, body := range tables {
		f, err := writer.Create(name + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(f, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

const everyDay = "service_id,start_date,end_date,monday,tuesday,wednesday,thursday,friday,saturday,sunday\ns,20260101,20991231,1,1,1,1,1,1,1\n"

// Two buses run on a Tuesday and an added Saturday, and not on a removed Sunday. The
// one that nobody can board or leave where it matters, the train, and the bus that
// only goes away from home give nothing.
func TestTransportFeed(t *testing.T) {
	start := time.Date(2026, 11, 9, 4, 15, 0, 0, time.UTC)
	got, err := transportSummary(feed(t, map[string]string{
		"stops":          "stop_id,stop_name,stop_lat,stop_lon\nnowhere,Nowhere,,\ntown,Town,56.1,-4\nnear,Near,56.001,-4\nbeyond,Beyond,56.02,-4\n",
		"routes":         "route_id,route_type,route_short_name,route_long_name\nr,3,42,Long\nc,200,,Coach\nx,2,99,\n",
		"trips":          "trip_id,route_id,service_id\nout,r,s\nhome,c,s\ntrain,x,s\nset down only,r,s\naway,r,s\n",
		"calendar":       "service_id,start_date,end_date,monday,tuesday,wednesday,thursday,friday,saturday,sunday\ns,20261101,20261231,0,1,0,0,0,0,1\n",
		"calendar_dates": "service_id,date,exception_type\ns,20261115,2\ns,20261114,1\n",
		"stop_times": "trip_id,stop_sequence,stop_id,arrival_time,departure_time,pickup_type,drop_off_type\n" +
			"out,2,near,9:00:00,09:01:00,,\nout,1,town,08:29:00,08:30:00,,\nout,3,beyond,09:10:00,09:10:00,,\nout,4,nowhere,09:20:00,09:20:00,,\n" +
			"home,1,near,18:00:00,18:01:00,0,1\nhome,2,town,18:30:00,18:31:00,1,0\n" +
			"train,1,town,06:00:00,06:00:00,,\ntrain,2,near,06:30:00,06:30:00,,\n" +
			"set down only,1,town,07:00:00,07:00:00,1,0\nset down only,2,near,07:30:00,07:30:00,0,0\nset down only,3,town,08:00:00,08:00:00,0,1\n" +
			"away,1,near,22:00:00,22:00:00,,\naway,2,beyond,22:10:00,22:10:00,,\n",
	}), []walk{{ID: "a", Lat: 56, Lon: -4}, {ID: "b", Lat: 57, Lon: -4}}, start)
	if err != nil {
		t.Fatal(err)
	}
	want := &walks.AccessSnapshot{
		Version: 3, Source: "BODS Scotland (OGL)", Generated: start,
		Dates: []string{"2026-11-09", "2026-11-10", "2026-11-11", "2026-11-12", "2026-11-13", "2026-11-14", "2026-11-15"},
		Stops: []walks.BusStop{{Name: "Near", Lat: 56.001, Lon: -4}, {Name: "Town", Lat: 56.1, Lon: -4}},
		Walks: map[string][]walks.BusLink{"a": {{
			Days: []int{1, 5}, From: []walks.Boarding{{Stop: 1, Leave: "08:30:00"}}, Services: []string{"42", "Coach"},
			Arrive: "09:00:00", Stop: 0, Depart: "18:01:00", DepartStop: 0,
		}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

// Random timetables against a direct reading of GTFS: for each date, each walk and
// each place, take every ride of every bus that runs, and compare the first one
// there in the morning and the last one back in the evening. The way back can end up
// to a quarter of a square outside the place.
func TestTransportSchedules(t *testing.T) {
	pick := func(rng *rand.Rand, values ...string) string { return values[rng.IntN(len(values))] }
	start := time.Date(2026, 12, 21, 4, 15, 0, 0, time.UTC)
	day := func(i int) time.Time { return start.AddDate(0, 0, i) }
	gtfs := func(i int) string { return day(i).Format("20060102") }
	all := []walk{{ID: "south", Lat: 56, Lon: -4}, {ID: "north", Lat: 56.005, Lon: -4}}
	// Each stop is some km north of the south walk, and the north one is at 0.56. A
	// transfer is at most 1 km and a ride goes to at least 2 km from the start.
	var stops []walks.BusStop
	for _, km := range []float64{-0.5, 0.2, 0.6, 0.99, 1.01, 1.5, 1.9, 2.1, 2.6, 10, 10.3, 11, 40} {
		stops = append(stops, walks.BusStop{Name: fmt.Sprint(km), Lat: 56 + km/111.195, Lon: -4})
	}
	// Only the last two are in one square.
	for _, lon := range []float64{-3.99, -3.98, -3.97} {
		stops = append(stops, walks.BusStop{Name: fmt.Sprint(lon), Lat: 56.1, Lon: lon})
	}
	outings, without, across := 0, 0, 0
	for seed := range uint64(400) {
		rng := rand.New(rand.NewPCG(seed, 0))
		type service struct {
			from, to   int
			week       [7]string // from Sunday
			exceptions map[int]string
		}
		tables := map[string]string{
			"stops":          "stop_id,stop_name,stop_lat,stop_lon\n",
			"routes":         "route_id,route_type,route_short_name\nbus,3,42\nother,200,7\ntrain,2,Rail\n",
			"trips":          "trip_id,route_id,service_id\n",
			"calendar":       "service_id,start_date,end_date,sunday,monday,tuesday,wednesday,thursday,friday,saturday\n",
			"calendar_dates": "service_id,date,exception_type\n",
			"stop_times":     "trip_id,stop_id,stop_sequence,arrival_time,departure_time,pickup_type,drop_off_type\n",
		}
		for i, s := range stops {
			tables["stops"] += fmt.Sprintf("s%d,%s,%v,%v\n", i, s.Name, s.Lat, s.Lon)
		}
		services := make([]service, 3)
		for i := range services {
			s := service{from: rng.IntN(12) - 4, exceptions: map[int]string{}}
			s.to = s.from + rng.IntN(10)
			for d := range s.week {
				s.week[d] = pick(rng, "0", "1", "1")
			}
			tables["calendar"] += fmt.Sprintf("v%d,%s,%s,%s\n", i, gtfs(s.from), gtfs(s.to), strings.Join(s.week[:], ","))
			for d := -1; d < 9; d++ {
				if rng.IntN(5) == 0 {
					s.exceptions[d] = pick(rng, "1", "2")
					tables["calendar_dates"] += fmt.Sprintf("v%d,%s,%s\n", i, gtfs(d), s.exceptions[d])
				}
			}
			services[i] = s
		}
		runs := func(s service, d int) bool {
			switch s.exceptions[d] {
			case "1":
				return true
			case "2":
				return false
			}
			return s.from <= d && d <= s.to && s.week[day(d).Weekday()] == "1"
		}
		type stopCall struct {
			stop                  int
			arrive, leave         int // seconds, or -1
			canBoard, canAlight   bool
			arriveText, leaveText string
		}
		type oneWay struct {
			start         int
			clock, stop   string // at the walk
			route, boards string // boards is the origin and its time on the way there
		}
		type square struct {
			walk, date       string
			latIndex, lonIdx int
		}
		type home struct {
			oneWay
			walk, date string
			stop       walks.BusStop
		}
		there, back := map[square][]oneWay{}, []home{}
		clock := func(seconds int) string {
			return fmt.Sprintf("%02d:%02d:%02d", seconds/3600, seconds/60%60, seconds%60)
		}
		for i := range 24 {
			route, serviceID := pick(rng, "bus", "bus", "other", "train"), rng.IntN(len(services))
			tables["trips"] += fmt.Sprintf("t%d,%s,v%d\n", i, route, serviceID)
			var calls []stopCall
			// Half of the buses run in the morning, and the others from the afternoon on.
			at := rng.IntN(12 * 3600)
			if i%2 == 0 {
				at = 16*3600 + rng.IntN(12*3600)
			}
			for range 2 + rng.IntN(5) {
				c := stopCall{stop: rng.IntN(len(stops)), arrive: at, leave: at + rng.IntN(3)*20}
				at += rng.IntN(3000)
				c.arriveText, c.leaveText = clock(c.arrive), strings.TrimPrefix(clock(c.leave), "0")
				if rng.IntN(12) == 0 {
					c.arrive, c.arriveText = -1, ""
				}
				if rng.IntN(12) == 0 {
					c.leave, c.leaveText = -1, ""
				}
				calls = append(calls, c)
			}
			// The rows of a trip are in any order, and the sequence can have gaps.
			rows := make([]string, len(calls))
			for j := range calls {
				c := &calls[j]
				pickup, dropOff := pick(rng, "", "0", "0", "1"), pick(rng, "", "0", "0", "1")
				c.canBoard, c.canAlight = pickup != "1", dropOff != "1"
				rows[j] = fmt.Sprintf("t%d,s%d,%d,%s,%s,%s,%s\n", i, c.stop, 3*j+9, c.arriveText, c.leaveText, pickup, dropOff)
			}
			rng.Shuffle(len(rows), func(a, b int) { rows[a], rows[b] = rows[b], rows[a] })
			tables["stop_times"] += strings.Join(rows, "")
			if route == "train" {
				continue
			}
			name := map[string]string{"bus": "42", "other": "7"}[route]
			for _, w := range all {
				km := func(stop int) float64 { return stars.DistanceKm(stops[stop].Lat, stops[stop].Lon, w.Lat, w.Lon) }
				for j, near := range calls {
					for k, far := range calls {
						if km(near.stop) > 1 || km(far.stop) < 2 {
							continue
						}
						way, at := int(km(near.stop)*900), stops[far.stop]
						for d := range 7 {
							if !runs(services[serviceID], d) {
								continue
							}
							p := square{w.ID, day(d).Format(time.DateOnly), int(math.Floor(at.Lat * 100)), int(math.Floor(at.Lon * 60))}
							if k < j && far.canBoard && far.leave >= 0 && near.canAlight && near.arrive >= 4*3600 && near.arrive < 12*3600 {
								there[p] = append(there[p], oneWay{near.arrive + way, clock(near.arrive), stops[near.stop].Name, name, at.Name + " " + clock(far.leave)})
							}
							if k > j && near.canBoard && far.canAlight && near.leave >= 18*3600 && near.leave < 28*3600 {
								back = append(back, home{oneWay{near.leave - way, clock(near.leave), stops[near.stop].Name, name, ""}, p.walk, p.date, at})
							}
						}
					}
				}
			}
		}
		got, err := transportSummary(feed(t, tables), all, start)
		if err != nil {
			t.Fatal(err)
		}
		if !got.Valid() {
			t.Fatalf("seed %d: a link names an unknown date or stop", seed)
		}
		type outing struct{ first, last oneWay }
		found := map[square]outing{}
		for id, links := range got.Walks {
			for _, l := range links {
				if len(l.Services) == 2 && l.Services[0] == l.Services[1] {
					t.Fatalf("seed %d: %v names a service twice", seed, l.Services)
				}
				for _, d := range l.Days {
					for _, b := range l.From {
						s := got.Stops[b.Stop]
						p := square{id, got.Dates[d], int(math.Floor(s.Lat * 100)), int(math.Floor(s.Lon * 60))}
						if _, twice := found[p]; twice {
							t.Fatalf("seed %d: %+v has two links", seed, p)
						}
						found[p] = outing{
							oneWay{0, l.Arrive, got.Stops[l.Stop].Name, l.Services[0], s.Name + " " + b.Leave},
							oneWay{0, l.Depart, got.Stops[l.DepartStop].Name, l.Services[len(l.Services)-1], ""},
						}
					}
				}
			}
		}
		// Of two rides that leave the same time, either is right.
		best := func(rides []oneWay, sign int) (int, []oneWay) {
			most := slices.MaxFunc(rides, func(a, b oneWay) int { return sign * (a.start - b.start) }).start
			var equal []oneWay
			for _, r := range rides {
				if r.start == most {
					r.start = 0
					equal = append(equal, r)
				}
			}
			return most, equal
		}
		for p := range there {
			var home []oneWay
			for _, b := range back {
				outside := func(at float64, square int) float64 { return max(float64(square)-at, at-float64(square+1), 0) }
				if y, x := outside(b.stop.Lat*100, p.latIndex), outside(b.stop.Lon*60, p.lonIdx); b.walk == p.walk && b.date == p.date && y <= 0.25 && x <= 0.25 {
					home = append(home, b.oneWay)
					if y+x > 0 {
						across++
					}
				}
			}
			if len(home) == 0 {
				without++
				continue
			}
			from, firsts := best(there[p], -1)
			until, lasts := best(home, 1)
			o, ok := found[p]
			if delete(found, p); ok != (from < until) {
				t.Fatalf("seed %d: %+v has a link: %v, and leaves the time from %d to %d", seed, p, ok, from, until)
			}
			if !ok {
				without++
				continue
			}
			if outings++; !slices.Contains(firsts, o.first) || !slices.Contains(lasts, o.last) {
				t.Fatalf("seed %d: %+v has %+v, want one of %+v and one of %+v", seed, p, o, firsts, lasts)
			}
		}
		if len(found) > 0 {
			t.Fatalf("seed %d: links without a bus there and one back: %+v", seed, found)
		}
	}
	if outings < 1000 || without < 1000 || across < 500 {
		t.Errorf("%d outings, %d places without one and %d buses back across a border are too few", outings, without, across)
	}
}

// oneWalk is the timetable of a walk at 56N 4W on 2026-12-21, a Monday, and the six dates
// after it. A trip is "service, stop time, stop time". Each link is its dates, the first
// stop with its time, the first bus, and the last one.
func oneWalk(t *testing.T, tables map[string]string, trips ...string) string {
	t.Helper()
	tables = maps.Clone(tables)
	tables["routes"] = "route_id,route_type,route_short_name\nr,3,42\n"
	tables["trips"] = "trip_id,route_id,service_id\n"
	tables["stop_times"] = "trip_id,stop_sequence,stop_id,arrival_time,departure_time\n"
	for i, text := range trips {
		for j, c := range strings.Split(text, ", ") {
			if j == 0 {
				tables["trips"] += fmt.Sprintf("%d,r,%s\n", i, c)
				continue
			}
			stop, clock, _ := strings.Cut(c, " ")
			tables["stop_times"] += fmt.Sprintf("%d,%d,%s,%s,%s\n", i, j, stop, clock, clock)
		}
	}
	s, err := transportSummary(feed(t, tables), []walk{{ID: "walk", Lat: 56, Lon: -4}}, time.Date(2026, 12, 21, 4, 15, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range s.Walks["walk"] {
		for _, b := range l.From {
			out = append(out, fmt.Sprintf("%v %s %s, %s %s, %s %s", l.Days, s.Stops[b.Stop].Name, b.Leave, s.Stops[l.Stop].Name, l.Arrive, s.Stops[l.DepartStop].Name, l.Depart))
		}
	}
	return strings.Join(out, "; ")
}

// A walker arrives from 04:00:00 to 11:59:59 and leaves from 18:00:00 to 27:59:59.
func TestTransportHours(t *testing.T) {
	tables := map[string]string{"calendar": everyDay, "stops": "stop_id,stop_name,stop_lat,stop_lon\nwalk,Walk,56,-4\nroad,Road,56.0081,-4\ntown,Town,56.1,-4\n"}
	for buses, want := range map[string]string{
		"03:59:59 10:40:00 18:30:00": "10:40:00 18:30:00",
		"04:00:00 18:00:00 17:59:59": "04:00:00 18:00:00",
		"11:59:59 18:30:00 18:30:01": "11:59:59 18:30:01",
		"07:21:00 24:07:00 27:59:59": "07:21:00 27:59:59",
		"07:21:00 27:00:00 28:00:00": "07:21:00 27:00:00",
		"12:00:00 19:00:00":          "",
		"07:21:00 17:59:59 28:00:00": "",
		"03:59:59 19:00:00":          "",
	} {
		// Each time is a bus from the town that turns round at the walk.
		var trips []string
		for _, clock := range strings.Fields(buses) {
			trips = append(trips, "s, town 01:00:00, walk "+clock+", town 29:00:00")
		}
		if want != "" {
			first, last, _ := strings.Cut(want, " ")
			want = "[0 1 2 3 4 5 6] Town 01:00:00, Walk " + first + ", Walk " + last
		}
		if got := oneWalk(t, tables, trips...); got != want {
			t.Errorf("buses at %s give %q, want %q", buses, got, want)
		}
	}
	// The road is 14 minutes on foot from the start. A bus there at 18:05 is one for the
	// evening, although the bus at 17:55 would leave the walker more time.
	want := "[0 1 2 3 4 5 6] Town 08:00:00, Walk 08:30:00, Road 18:05:00"
	if got := oneWalk(t, tables, "s, town 08:00:00, walk 08:30:00", "s, walk 17:55:00, town 18:30:00", "s, road 18:05:00, town 18:30:00"); got != want {
		t.Errorf("an evening bus from the road: %q, want %q", got, want)
	}
}

// The stops of a village for the two directions can be in two squares.
func TestTransportAcrossABorder(t *testing.T) {
	for name, tc := range map[string]struct {
		out, home string // latitude and longitude
		want      bool
	}{
		"one square":                 {"56.1055,-4.005", "56.1051,-4.005", true},
		"south across a parallel":    {"56.1001,-4.005", "56.0999,-4.005", true},
		"north across a parallel":    {"56.0999,-4.005", "56.1001,-4.005", true},
		"east across a meridian":     {"56.105,-4.0001", "56.105,-3.9999", true},
		"west across a meridian":     {"56.105,-3.9999", "56.105,-4.0001", true},
		"across both":                {"56.1001,-4.0001", "56.0999,-3.9999", true},
		"270 m past the border":      {"56.1001,-4.005", "56.0976,-4.005", true},
		"290 m past the border":      {"56.1001,-4.005", "56.0974,-4.005", false},
		"290 m past the next border": {"56.1001,-4.005", "56.1126,-4.005", false},
	} {
		stops := "stop_id,stop_name,stop_lat,stop_lon\nwalk,Walk,56,-4\nout,South," + tc.out + "\nhome,North," + tc.home + "\n"
		want := ""
		if tc.want {
			want = "[0 1 2 3 4 5 6] South 08:00:00, Walk 08:30:00, Walk 19:00:00"
		}
		if got := oneWalk(t, map[string]string{"calendar": everyDay, "stops": stops}, "s, out 08:00:00, walk 08:30:00", "s, walk 19:00:00, home 19:30:00"); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

func TestTransportDates(t *testing.T) {
	const bom, days = "\uFEFF", "service_id,start_date,end_date,monday,tuesday,wednesday,thursday,friday,saturday,sunday\n"
	stops := "stop_id,stop_name,stop_lat,stop_lon\nwalk,Walk,56,-4\nstation,Station,56.105,-4.005\nstreet,Street,56.106,-4.005\n"
	home := "both, walk 19:00:00, station 19:30:00"
	// The first bus arrives at one time on both dates, and starts at another stop.
	got := oneWalk(t, map[string]string{
		"stops": stops, "calendar": days + "mon,20260101,20991231,1,0,0,0,0,0,0\ntue,20260101,20991231,0,1,0,0,0,0,0\nboth,20260101,20991231,1,1,0,0,0,0,0\n",
	}, "mon, station 08:00:00, walk 08:30:00", "tue, street 08:10:00, walk 08:30:00", home)
	if want := "[0] Station 08:00:00, Walk 08:30:00, Walk 19:00:00; [1] Street 08:10:00, Walk 08:30:00, Walk 19:00:00"; got != want {
		t.Errorf("one bus from two stops: %q, want %q", got, want)
	}
	// A feed can have all its dates in calendar_dates, and a byte order mark.
	got = oneWalk(t, map[string]string{"stops": bom + stops, "calendar_dates": bom + "service_id,date,exception_type\nboth,20261223,1\n"}, "both, station 08:00:00, walk 08:30:00", home)
	if want := "[2] Station 08:00:00, Walk 08:30:00, Walk 19:00:00"; got != want {
		t.Errorf("only calendar_dates: %q, want %q", got, want)
	}
}

// A feed without a bus to any walk and back says that BODS has a fault. The
// connector would replace the last timetable with it, and answer that no bus runs.
func TestEmptyTransportFeedKeepsTheLast(t *testing.T) {
	tables := map[string]string{
		"stops":      "stop_id,stop_name,stop_lat,stop_lon\nnear,Near,56.001,-4\ntown,Town,56.1,-4\n",
		"routes":     "route_id,route_type,route_short_name\nr,3,42\n",
		"trips":      "trip_id,route_id,service_id\nout,r,s\nhome,r,s\n",
		"calendar":   everyDay,
		"stop_times": "trip_id,stop_id,stop_sequence,arrival_time,departure_time\nout,town,1,08:30:00,08:30:00\nout,near,2,09:00:00,09:00:00\nhome,near,1,19:00:00,19:00:00\nhome,town,2,19:30:00,19:30:00\n",
	}
	payload := []byte(`{"schema_version":2,"walks":[{"id":"walk","lat":56,"lon":-4}]}`)
	key := fmt.Sprintf("walks-%x.json", sha256.Sum256(payload))
	objects := map[string][]byte{"/hikes/latest.json": fmt.Appendf(nil, `{"walks":%q}`, key), "/hikes/" + key: payload}
	var body []byte
	previous := http.DefaultTransport
	defer func() { http.DefaultTransport = previous }()
	http.DefaultTransport = answer(func(r *http.Request) *http.Response {
		w := httptest.NewRecorder()
		w.Header().Set("ETag", `"fixture"`)
		switch {
		case r.URL.String() == bodsURL:
			_, _ = w.Write(body)
		case r.Method == http.MethodPut:
			objects[r.URL.Path], _ = io.ReadAll(r.Body)
		default:
			_, _ = w.Write(objects[r.URL.Path])
		}
		return w.Result()
	})
	c, err := r2.New("https://store.example", "", r2.Credentials{AccessKeyID: "fixture", SecretAccessKey: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	body = archive(t, tables)
	if err := publishTransport(t.Context(), c, "hikes"); err != nil {
		t.Fatal(err)
	}
	last := string(objects["/hikes/public-transport.json"])
	var published walks.AccessSnapshot
	if err := json.Unmarshal([]byte(last), &published); err != nil {
		t.Fatal(err)
	}
	if now := time.Now(); !published.Covers(now.UTC().Format(time.DateOnly), now) || len(published.Walks["walk"]) != 1 || published.Walks["walk"][0].Depart != "19:00:00" {
		t.Fatal(last)
	}
	for name, fault := range map[string]map[string]string{
		"expired calendar": {"calendar": strings.Replace(tables["calendar"], "20991231", "20260102", 1)},
		"no calendar rows": {"calendar": strings.SplitAfter(tables["calendar"], "\n")[0]},
		"no bus back":      {"stop_times": strings.Split(tables["stop_times"], "home,")[0]},
	} {
		broken := maps.Clone(tables)
		maps.Copy(broken, fault)
		body = archive(t, broken)
		if err := publishTransport(t.Context(), c, "hikes"); err == nil || string(objects["/hikes/public-transport.json"]) != last {
			t.Errorf("%s: error %v, published %s", name, err, objects["/hikes/public-transport.json"])
		}
	}
}

// answer is a transport without a socket.
type answer func(*http.Request) *http.Response

func (f answer) RoundTrip(r *http.Request) (*http.Response, error) { return f(r), nil }
