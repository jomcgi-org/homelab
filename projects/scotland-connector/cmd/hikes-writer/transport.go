package main

import (
	"archive/zip"
	"cmp"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/r2"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/stars"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
)

const bodsURL = "https://data.bus-data.dft.gov.uk/timetable/download/gtfs-file/scotland/"

// A walker goes up to maxTransferKm on foot between a stop and the start of a walk,
// and takes no bus from a place nearer than minRideKm to it.
const maxTransferKm, minRideKm = 1.0, 2.0

type (
	// A trip is one bus, on the dates of its mask.
	trip struct {
		service int32
		dates   byte
	}
	// A call is one stop of a trip. A time is in seconds of the service day, or
	// negative when the feed has none.
	call struct {
		sequence      int
		stop          int32
		arrive, leave int32
		board, alight bool
	}
	// A ride is a call of a bus near a walk. The zero ride is no bus.
	ride struct {
		start                int32 // the walk can start after this, or must end before it
		clock, stop, service int32
	}
	boarding struct{ stop, leave int32 }
	// A place is a square of about 1 km that has buses to a walk or back.
	place struct{ walk, lat, lon int32 }
	// An outing has the first ride from a place to a walk, and the last one back.
	outing struct {
		from        boarding
		first, last ride
	}
	// A transfer is the way between a stop and the start of a walk, at 4 km/h.
	transfer struct{ walk, seconds int32 }
	rides    struct {
		walks  []walk
		stops  []walks.BusStop
		near   map[int32][]transfer // by stop
		places map[place]*[7]outing // by date
	}
)

// Read one record at a time. Only named tables are opened, never shapes.txt.
func table(z *zip.Reader, name string, optional bool, columns string, visit func(func(string) string) error) error {
	for _, f := range z.File {
		if f.Name != name+".txt" {
			continue
		}
		input, err := f.Open()
		if err != nil {
			return err
		}
		defer input.Close()
		r := csv.NewReader(input)
		header, err := r.Read()
		if err != nil {
			return err
		}
		idx := map[string]int{}
		for i, k := range header {
			idx[strings.TrimPrefix(k, "\uFEFF")] = i
		}
		for _, k := range strings.Fields(columns) {
			if _, ok := idx[k]; !ok {
				return fmt.Errorf("%s missing %s", name, k)
			}
		}
		r.ReuseRecord = true
		for {
			row, err := r.Read()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			if err := visit(func(k string) string {
				i, ok := idx[k]
				if !ok {
					return ""
				}
				return row[i]
			}); err != nil {
				return err
			}
		}
	}
	if optional {
		return nil
	}
	return fmt.Errorf("missing %s", name)
}

// serviceMasks has the dates of each service, as one bit for each of dates.
func serviceMasks(z *zip.Reader, dates [7]time.Time) (map[string]byte, error) {
	services := map[string]byte{}
	err := table(z, "calendar", true, "service_id start_date end_date monday tuesday wednesday thursday friday saturday sunday", func(v func(string) string) error {
		for i, d := range dates {
			date, weekday := d.Format("20060102"), strings.ToLower(d.Weekday().String())
			if date >= v("start_date") && date <= v("end_date") && v(weekday) == "1" {
				services[v("service_id")] |= 1 << i
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	hasWeekly := slices.ContainsFunc(z.File, func(f *zip.File) bool { return f.Name == "calendar.txt" })
	err = table(z, "calendar_dates", hasWeekly, "service_id date exception_type", func(v func(string) string) error {
		for i, d := range dates {
			if d.Format("20060102") == v("date") {
				if v("exception_type") == "1" {
					services[v("service_id")] |= 1 << i
				} else {
					services[v("service_id")] &^= 1 << i
				}
			}
		}
		return nil
	})
	return services, err
}

// transportSummary finds, for each walk and each of the seven dates from now, the
// places from which a bus goes there and one comes back without a change.
func transportSummary(z *zip.Reader, all []walk, now time.Time) (*walks.AccessSnapshot, error) {
	var dates [7]time.Time
	for i := range dates {
		dates[i] = now.AddDate(0, 0, i)
	}
	services, err := serviceMasks(z, dates)
	if err != nil {
		return nil, err
	}
	var names []string
	routes := map[string]int32{}
	err = table(z, "routes", false, "route_id route_type", func(v func(string) string) error {
		// Type 3 is a bus and 200 is a coach.
		if kind := v("route_type"); kind == "3" || kind == "200" {
			routes[v("route_id")] = int32(len(names))
			names = append(names, cmp.Or(v("route_short_name"), v("route_long_name")))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	trips := map[string]trip{}
	err = table(z, "trips", false, "trip_id route_id service_id", func(v func(string) string) error {
		service, ok := routes[v("route_id")]
		if dates := services[v("service_id")]; ok && dates != 0 {
			trips[strings.Clone(v("trip_id"))] = trip{service, dates}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	r := rides{walks: all, near: map[int32][]transfer{}, places: map[place]*[7]outing{}}
	stops := map[string]int32{}
	err = table(z, "stops", false, "stop_id stop_name stop_lat stop_lon", func(v func(string) string) error {
		lat, e := strconv.ParseFloat(v("stop_lat"), 64)
		lon, e2 := strconv.ParseFloat(v("stop_lon"), 64)
		if e != nil || e2 != nil {
			return nil
		}
		stop := int32(len(r.stops))
		stops[v("stop_id")] = stop
		r.stops = append(r.stops, walks.BusStop{Name: v("stop_name"), Lat: lat, Lon: lon})
		for i, w := range all {
			// A degree of latitude is 111 km.
			if math.Abs(lat-w.Lat)*111 > maxTransferKm {
				continue
			}
			if km := stars.DistanceKm(lat, lon, w.Lat, w.Lon); km <= maxTransferKm {
				r.near[stop] = append(r.near[stop], transfer{int32(i), int32(km * 900)})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// The rows of a trip come together in the feed of BODS. A trip in two parts would
	// lose the rides from one part to the other, and gain none.
	var id string
	var bus trip
	var calls []call
	err = table(z, "stop_times", false, "trip_id stop_id stop_sequence arrival_time departure_time", func(v func(string) string) error {
		if next := v("trip_id"); next != id {
			r.add(bus, calls)
			id, bus, calls = strings.Clone(next), trips[next], calls[:0]
		}
		stop, known := stops[v("stop_id")]
		sequence, err := strconv.Atoi(v("stop_sequence"))
		if bus.dates != 0 && known && err == nil {
			calls = append(calls, call{sequence, stop, gtfsTime(v("arrival_time")), gtfsTime(v("departure_time")), v("pickup_type") != "1", v("drop_off_type") != "1"})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	r.add(bus, calls)
	out := r.links(names)
	out.Version, out.Source, out.Generated = walks.AccessVersion, "BODS Scotland (OGL)", now
	for _, d := range dates {
		out.Dates = append(out.Dates, d.Format(time.DateOnly))
	}
	return out, nil
}

// gtfsTime reads HH:MM:SS as seconds. The result is negative without a time.
func gtfsTime(text string) int32 {
	d, ok := walks.BusClock(text)
	if !ok {
		return -1
	}
	return int32(d / time.Second)
}

// add takes the rides of one bus: to each walk from the calls before it, and back
// from the walk to the calls after it.
func (r *rides) add(bus trip, calls []call) {
	slices.SortStableFunc(calls, func(a, b call) int { return a.sequence - b.sequence })
	clock := func(seconds int32) time.Duration { return time.Duration(seconds) * time.Second }
	for i, c := range calls {
		there, home := c.alight && walks.Morning(clock(c.arrive)), c.board && walks.Evening(clock(c.leave))
		for _, near := range r.near[c.stop] {
			for j, o := range calls {
				switch {
				case j < i && there && o.board && o.leave >= 0:
					r.keep(near.walk, bus.dates, o, ride{c.arrive + near.seconds, c.arrive, c.stop, bus.service}, false)
				case j > i && home && o.alight:
					r.keep(near.walk, bus.dates, o, ride{c.leave - near.seconds, c.leave, c.stop, bus.service}, true)
				}
			}
		}
	}
}

// keep notes a ride between a walk and the place of a call, if it gives the walker
// more time than the known one. The stop for the way back can be across the road and
// over the border of a square, so it counts up to a quarter of a square outside.
func (r *rides) keep(walk int32, dates byte, at call, new ride, back bool) {
	s, w := r.stops[at.stop], r.walks[walk]
	if stars.DistanceKm(s.Lat, s.Lon, w.Lat, w.Lon) < minRideKm {
		return
	}
	y, x, edge := s.Lat*100, s.Lon*60, 0.0
	if back {
		edge = 0.25
	}
	for lat := math.Floor(y - edge); lat <= y+edge; lat++ {
		for lon := math.Floor(x - edge); lon <= x+edge; lon++ {
			p := place{walk, int32(lat), int32(lon)}
			known := r.places[p]
			if known == nil {
				known = &[7]outing{}
				r.places[p] = known
			}
			for i := range known {
				o := &known[i]
				switch {
				case dates>>i&1 == 0:
				case back && (o.last == ride{} || new.start > o.last.start):
					o.last = new
				case !back && (o.first == ride{} || new.start < o.first.start):
					o.from, o.first = boarding{at.stop, at.leave}, new
				}
			}
		}
	}
}

// links has the outings of each walk that leave time for one, and their stops.
// Dates and places with the same two buses share a link.
func (r *rides) links(services []string) *walks.AccessSnapshot {
	type link struct {
		walk        int32
		dates       byte
		first, last ride
	}
	from := map[link][]boarding{}
	for p, known := range r.places {
		dates := map[outing]byte{}
		for i, o := range known {
			if (o.first != ride{}) && o.first.start < o.last.start {
				dates[o] |= 1 << i
			}
		}
		for o, on := range dates {
			l := link{p.walk, on, o.first, o.last}
			from[l] = append(from[l], o.from)
		}
	}
	byTime := func(a, b ride) int {
		return cmp.Or(cmp.Compare(a.clock, b.clock), cmp.Compare(a.stop, b.stop), cmp.Compare(a.service, b.service))
	}
	out := &walks.AccessSnapshot{Walks: map[string][]walks.BusLink{}}
	index := map[int32]int{}
	stop := func(id int32) int {
		i, ok := index[id]
		if !ok {
			i = len(out.Stops)
			index[id] = i
			out.Stops = append(out.Stops, r.stops[id])
		}
		return i
	}
	clock := func(t int32) string { return fmt.Sprintf("%02d:%02d:%02d", t/3600, t/60%60, t%60) }
	for _, l := range slices.SortedFunc(maps.Keys(from), func(a, b link) int {
		return cmp.Or(cmp.Compare(a.walk, b.walk), cmp.Compare(a.dates, b.dates), byTime(a.first, b.first), byTime(a.last, b.last))
	}) {
		link := walks.BusLink{
			Services: slices.Compact([]string{services[l.first.service], services[l.last.service]}),
			Arrive:   clock(l.first.clock), Stop: stop(l.first.stop),
			Depart: clock(l.last.clock), DepartStop: stop(l.last.stop),
		}
		for i := range 7 {
			if l.dates>>i&1 == 1 {
				link.Days = append(link.Days, i)
			}
		}
		slices.SortFunc(from[l], func(a, b boarding) int { return cmp.Compare(a.stop, b.stop) })
		for _, b := range from[l] {
			link.From = append(link.From, walks.Boarding{Stop: stop(b.stop), Leave: clock(b.leave)})
		}
		id := r.walks[l.walk].ID
		out.Walks[id] = append(out.Walks[id], link)
	}
	return out
}

func publishTransport(ctx context.Context, c *r2.Client, bucket string) error {
	all, err := readWalks(ctx, c, bucket)
	if err != nil {
		return err
	}
	hc := http.Client{Timeout: 15 * time.Minute}
	res, err := hc.Get(bodsURL)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("BODS HTTP %d", res.StatusCode)
	}
	f, err := os.CreateTemp("", "bods-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	const limit = 1 << 30
	n, err := io.Copy(f, io.LimitReader(res.Body, limit+1))
	if err != nil {
		return err
	}
	if n > limit {
		return fmt.Errorf("BODS archive exceeds %d bytes", limit)
	}
	z, err := zip.NewReader(f, n)
	if err != nil {
		return err
	}
	summary, err := transportSummary(z, all, time.Now().UTC())
	if err != nil {
		return err
	}
	if len(summary.Walks) == 0 {
		return errors.New("BODS has no bus to any walk and back, so the last timetable stays")
	}
	body, err := json.Marshal(summary)
	if err != nil {
		return err
	}
	return c.Put(ctx, bucket, "public-transport.json", body, "public, max-age=60")
}
