package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/r2"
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

func TestTransportFeed(t *testing.T) {
	tables := map[string]string{
		"stops":          "stop_id,stop_name,stop_lat,stop_lon\nblocked,Blocked,56,-4\nfar,Far,56.005,-4\nnear,Near,56.001,-4\n",
		"routes":         "route_id,route_type,route_short_name\nr,3,42\nx,3,99\n",
		"trips":          "trip_id,route_id,service_id\nt,r,s\nu,x,s\n",
		"calendar":       "service_id,start_date,end_date,monday,tuesday,wednesday,thursday,friday,saturday,sunday\ns,20261101,20261231,0,1,0,0,0,0,1\n",
		"calendar_dates": "service_id,date,exception_type\ns,20261115,2\ns,20261114,1\n",
		"stop_times":     "trip_id,stop_id,arrival_time,departure_time,pickup_type,drop_off_type\nu,blocked,05:00:00,05:01:00,1,1\nu,near,04:00:00,23:00:00,1,1\nt,near,06:00:00,06:01:00,0,1\nt,near,21:00:00,21:01:00,1,0\nt,near,9:00:00,09:01:00,,\nt,near,17:00:00,17:01:00,,\nt,far,10:00:00,10:01:00,,\n",
	}
	z := feed(t, tables)
	result, err := transportSummary(z, []walk{{ID: "a", Lat: 56, Lon: -4}, {ID: "b", Lat: 57, Lon: -4}}, time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	s := result["a"]
	if len(result) != 1 || s.ID != "near" {
		t.Fatalf("unexpected stops %+v", result)
	}
	if len(s.Days) != 2 || s.Days["2026-11-15"] != nil {
		t.Fatalf("unexpected days %+v", s.Days)
	}
	for _, kind := range []string{"2026-11-10", "2026-11-14"} {
		d := s.Days[kind]
		if d == nil || d.First != "09:00:00" || d.Last != "17:01:00" || len(d.Routes) != 1 || d.Routes[0] != "42" {
			t.Fatalf("%s: %+v", kind, d)
		}
	}
}

// Random timetables against a direct reading of GTFS: for each date and each
// stop, take every call from 04:00 to 03:59 the next morning of every bus that
// runs.
func TestTransportSchedules(t *testing.T) {
	pick := func(rng *rand.Rand, values ...string) string { return values[rng.IntN(len(values))] }
	for seed := range uint64(300) {
		rng := rand.New(rand.NewPCG(seed, 0))
		start := time.Date(2026, 12, 21, 4, 15, 0, 0, time.UTC)
		day := func(i int) time.Time { return start.AddDate(0, 0, i) }
		gtfs := func(i int) string { return day(i).Format("20060102") }
		type service struct {
			from, to   int
			week       [7]string // from Sunday
			exceptions map[int]string
		}
		tables := map[string]string{
			"stops":          "stop_id,stop_name,stop_lat,stop_lon\n",
			"routes":         "route_id,route_type,route_short_name\nbus,3,42\nother,3,7\ntrain,2,Rail\n",
			"trips":          "trip_id,route_id,service_id\n",
			"calendar":       "service_id,start_date,end_date,sunday,monday,tuesday,wednesday,thursday,friday,saturday\n",
			"calendar_dates": "service_id,date,exception_type\n",
			"stop_times":     "trip_id,stop_id,arrival_time,departure_time,pickup_type,drop_off_type\n",
		}
		services := make([]service, 3)
		for i := range services {
			s := service{from: rng.IntN(12) - 4, exceptions: map[int]string{}}
			s.to = s.from + rng.IntN(10)
			for d := range s.week {
				s.week[d] = pick(rng, "0", "1")
			}
			tables["calendar"] += fmt.Sprintf("s%d,%s,%s,%s\n", i, gtfs(s.from), gtfs(s.to), strings.Join(s.week[:], ","))
			for d := -1; d < 9; d++ {
				if rng.IntN(5) == 0 {
					s.exceptions[d] = pick(rng, "1", "2")
					tables["calendar_dates"] += fmt.Sprintf("s%d,%s,%s\n", i, gtfs(d), s.exceptions[d])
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
		// Three stops within 1 km of the walk, nearest first, and one beyond it.
		stops := []string{"a", "b", "c", "far"}
		for i, lat := range []string{"56.001", "56.002", "56.003", "56.0095"} {
			tables["stops"] += stops[i] + ",Stop," + lat + ",-4\n"
		}
		type call struct {
			stop, route           string
			arrive, leave         time.Duration
			service               int
			canBoard, canAlight   bool
			arriveText, leaveText string
		}
		var calls []call
		for i := range 6 {
			c := call{route: pick(rng, "bus", "other", "train"), service: rng.IntN(len(services))}
			tables["trips"] += fmt.Sprintf("t%d,%s,s%d\n", i, c.route, c.service)
			for range 3 {
				c.stop = pick(rng, stops...)
				c.arrive = time.Duration(rng.IntN(31*60)) * time.Minute
				c.leave = c.arrive + time.Duration(rng.IntN(3))*time.Minute
				pickup, dropOff := pick(rng, "", "0", "1"), pick(rng, "", "0", "1")
				c.canBoard, c.canAlight = pickup != "1", dropOff != "1"
				clock := func(d time.Duration) string {
					return fmt.Sprintf(pick(rng, "%d", "%02d")+":%02d:00", int(d.Hours()), int(d.Minutes())%60)
				}
				tables["stop_times"] += fmt.Sprintf("t%d,%s,%s,%s,%s,%s\n", i, c.stop, clock(c.arrive), clock(c.leave), pickup, dropOff)
				calls = append(calls, c)
			}
		}
		var want *busStop
		for _, stop := range stops[:3] {
			days := map[string]*busDay{}
			for d := range 7 {
				var arrivals, departures, routes []string
				for _, c := range calls {
					if c.stop != stop || c.route == "train" || !runs(services[c.service], d) || !c.canBoard && !c.canAlight || c.leave < 4*time.Hour || c.leave >= 28*time.Hour {
						continue
					}
					clock := func(d time.Duration) string {
						return fmt.Sprintf("%02d:%02d:00", int(d.Hours()), int(d.Minutes())%60)
					}
					if c.canAlight {
						arrivals = append(arrivals, clock(c.arrive))
					}
					if c.canBoard {
						departures = append(departures, clock(c.leave))
					}
					routes = append(routes, map[string]string{"bus": "42", "other": "7"}[c.route])
				}
				if len(routes) == 0 {
					continue
				}
				slices.Sort(arrivals)
				slices.Sort(departures)
				slices.Sort(routes)
				today := &busDay{Routes: slices.Compact(routes)}
				if len(arrivals) > 0 {
					today.First = arrivals[0]
				}
				if len(departures) > 0 {
					today.Last = departures[len(departures)-1]
				}
				days[day(d).Format(time.DateOnly)] = today
			}
			if len(days) > 0 {
				want = &busStop{ID: stop, Days: days}
				break
			}
		}
		got, err := transportSummary(feed(t, tables), []walk{{ID: "walk", Lat: 56, Lon: -4}}, start)
		if err != nil {
			t.Fatal(err)
		}
		if want == nil {
			if len(got) != 0 {
				t.Fatalf("seed %d: got %+v without a bus", seed, got)
			}
			continue
		}
		text := func(v any) string { b, _ := json.Marshal(v); return string(b) }
		if s := got["walk"]; s.ID != want.ID || !reflect.DeepEqual(s.Days, want.Days) {
			t.Fatalf("seed %d: stop %s %s\nwant stop %s %s", seed, s.ID, text(s.Days), want.ID, text(want.Days))
		}
	}
}

// A walker uses the calls that leave from 04:00:00 to 27:59:59.
func TestTransportHours(t *testing.T) {
	for calls, want := range map[string]busDay{
		"00:50-00:50 10:40-10:40 18:30-18:30": {First: "10:40:00", Last: "18:30:00"},
		"03:59-03:59 04:00-04:00 9:15-9:15":   {First: "04:00:00", Last: "09:15:00"},
		"03:59-04:01 12:00-12:00":             {First: "03:59:00", Last: "12:00:00"},
		"07:21-07:21 24:00-24:00":             {First: "07:21:00", Last: "24:00:00"},
		"07:21-07:21 27:59-27:59 28:00-28:00": {First: "07:21:00", Last: "27:59:00"},
	} {
		times := "trip_id,stop_id,arrival_time,departure_time\n"
		for _, call := range strings.Fields(calls) {
			arrive, leave, _ := strings.Cut(call, "-")
			times += "t,s," + arrive + ":00," + leave + ":00\n"
		}
		got, err := transportSummary(feed(t, map[string]string{
			"stops":      "stop_id,stop_name,stop_lat,stop_lon\ns,Stop,56.001,-4\n",
			"routes":     "route_id,route_type,route_short_name\nr,3,42\n",
			"trips":      "trip_id,route_id,service_id\nt,r,s\n",
			"calendar":   "service_id,start_date,end_date,monday,tuesday,wednesday,thursday,friday,saturday,sunday\ns,20260101,20991231,1,1,1,1,1,1,1\n",
			"stop_times": times,
		}), []walk{{ID: "walk", Lat: 56, Lon: -4}}, time.Date(2026, 12, 21, 4, 15, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if day := got["walk"].Days["2026-12-21"]; day == nil || day.First != want.First || day.Last != want.Last {
			t.Errorf("%s: %+v, want %+v", calls, day, want)
		}
	}
}

// A feed without service for any walk says that BODS has a fault. The connector
// would replace the last timetable with it, and answer that no bus runs.
func TestEmptyTransportFeedKeepsTheLast(t *testing.T) {
	tables := map[string]string{
		"stops":      "stop_id,stop_name,stop_lat,stop_lon\nnear,Near,56.001,-4\n",
		"routes":     "route_id,route_type,route_short_name\nr,3,42\n",
		"trips":      "trip_id,route_id,service_id\nt,r,s\n",
		"calendar":   "service_id,start_date,end_date,monday,tuesday,wednesday,thursday,friday,saturday,sunday\ns,20260101,20991231,1,1,1,1,1,1,1\n",
		"stop_times": "trip_id,stop_id,arrival_time,departure_time\nt,near,09:00:00,19:00:00\n",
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
	if !strings.Contains(last, `"last_departure":"19:00:00"`) {
		t.Fatal(last)
	}
	for name, table := range map[string]string{
		"expired calendar": strings.Replace(tables["calendar"], "20991231", "20260102", 1),
		"no calendar rows": strings.SplitAfter(tables["calendar"], "\n")[0],
	} {
		body = archive(t, map[string]string{"stops": tables["stops"], "routes": tables["routes"], "trips": tables["trips"], "stop_times": tables["stop_times"], "calendar": table})
		if err := publishTransport(t.Context(), c, "hikes"); err == nil || string(objects["/hikes/public-transport.json"]) != last {
			t.Errorf("%s: error %v, published %s", name, err, objects["/hikes/public-transport.json"])
		}
	}
}

// answer is a transport without a socket.
type answer func(*http.Request) *http.Response

func (f answer) RoundTrip(r *http.Request) (*http.Response, error) { return f(r), nil }
