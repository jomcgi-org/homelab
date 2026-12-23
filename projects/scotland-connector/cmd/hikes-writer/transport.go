package main

import (
	"archive/zip"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/r2"
)

const bodsURL = "https://data.bus-data.dft.gov.uk/timetable/download/gtfs-file/scotland/"

type busDay struct {
	First  string   `json:"first_arrival"`
	Last   string   `json:"last_departure"`
	Routes []string `json:"routes"`
}
type busStop struct {
	ID       string             `json:"stop_id"`
	Name     string             `json:"stop_name"`
	Distance float64            `json:"distance_m"`
	Days     map[string]*busDay `json:"days"`
}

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

func stopDistance(a, b, c, d float64) float64 {
	const rad = math.Pi / 180
	h := math.Pow(math.Sin((a-c)*rad/2), 2) + math.Cos(a*rad)*math.Cos(c*rad)*math.Pow(math.Sin((b-d)*rad/2), 2)
	return 12742000 * math.Asin(math.Sqrt(h))
}

func transportSummary(z *zip.Reader, walks []walk, start time.Time) (map[string]busStop, error) {
	dates := [7]string{}
	serviceDates := [7]string{}
	week := [7]string{}
	for i := range dates {
		day := start.AddDate(0, 0, i)
		dates[i] = day.Format("20060102")
		week[i] = strings.ToLower(day.Weekday().String())
		serviceDates[i] = day.Format(time.DateOnly)
	}
	services := map[string]byte{}
	err := table(z, "calendar", true, "service_id start_date end_date monday tuesday wednesday thursday friday saturday sunday", func(v func(string) string) error {
		for i, date := range dates {
			if date >= v("start_date") && date <= v("end_date") && v(week[i]) == "1" {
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
		for i, date := range dates {
			if date == v("date") {
				if v("exception_type") == "1" {
					services[v("service_id")] |= 1 << i
				} else {
					services[v("service_id")] &^= 1 << i
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	candidates := map[string][]busStop{}
	err = table(z, "stops", false, "stop_id stop_name stop_lat stop_lon", func(v func(string) string) error {
		lat, e := strconv.ParseFloat(v("stop_lat"), 64)
		lon, e2 := strconv.ParseFloat(v("stop_lon"), 64)
		if e != nil || e2 != nil {
			return nil
		}
		for _, w := range walks {
			if math.Abs(lat-w.Lat) > .01 {
				continue
			}
			dist := stopDistance(lat, lon, w.Lat, w.Lon)
			if dist <= 1000 {
				candidates[w.ID] = append(candidates[w.ID], busStop{ID: v("stop_id"), Name: v("stop_name"), Distance: dist})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	stops := map[string]map[string]*busDay{}
	for _, ss := range candidates {
		for _, s := range ss {
			stops[s.ID] = map[string]*busDay{}
		}
	}
	routes := map[string]string{}
	err = table(z, "routes", false, "route_id route_type", func(v func(string) string) error {
		if v("route_type") == "3" {
			name := v("route_short_name")
			if name == "" {
				name = v("route_long_name")
			}
			routes[v("route_id")] = name
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	type trip struct {
		name string
		mask byte
	}
	trips := map[string]trip{}
	err = table(z, "trips", false, "trip_id route_id service_id", func(v func(string) string) error {
		name, ok := routes[v("route_id")]
		mask := services[v("service_id")]
		if ok && mask != 0 {
			trips[v("trip_id")] = trip{name, mask}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = table(z, "stop_times", false, "stop_id trip_id arrival_time departure_time", func(v func(string) string) error {
		days := stops[v("stop_id")]
		canBoard := v("pickup_type") != "1"
		canAlight := v("drop_off_type") != "1"
		first, last := v("arrival_time"), v("departure_time")
		if len(first) == 7 {
			first = "0" + first
		}
		if len(last) == 7 {
			last = "0" + last
		}
		// A bus before 04:00 brings nobody to a walk of this date. GTFS counts on
		// past 24:00:00, so a bus home before 04:00 the next morning is below 28.
		night := last != "" && (last < "04" || last >= "28")
		if days == nil || night || (!canBoard && !canAlight) {
			return nil
		}
		t := trips[v("trip_id")]
		for i, date := range serviceDates {
			if t.mask&(1<<i) == 0 {
				continue
			}
			day := days[date]
			if day == nil {
				day = &busDay{}
				days[date] = day
			}
			if canAlight && first != "" && (day.First == "" || first < day.First) {
				day.First = first
			}
			if canBoard && last > day.Last {
				day.Last = last
			}
			if !slices.Contains(day.Routes, t.name) {
				day.Routes = append(day.Routes, t.name)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	result := map[string]busStop{}
	for id, ss := range candidates {
		for _, s := range ss {
			prev, ok := result[id]
			if len(stops[s.ID]) == 0 || ok && (prev.Distance < s.Distance || prev.Distance == s.Distance && prev.ID <= s.ID) {
				continue
			}
			s.Days = stops[s.ID]
			for _, d := range s.Days {
				slices.Sort(d.Routes)
			}
			result[id] = s
		}
	}
	return result, nil
}

func publishTransport(ctx context.Context, c *r2.Client, bucket string) error {
	walks, err := readWalks(ctx, c, bucket)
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
	now := time.Now().UTC()
	summary, err := transportSummary(z, walks, now)
	if err != nil {
		return err
	}
	if len(summary) == 0 {
		return errors.New("BODS has no bus at any walk, so the last timetable stays")
	}
	body, err := json.Marshal(map[string]any{"schema_version": 2, "walks": summary, "source": "BODS Scotland (OGL)", "generated_at": now})
	if err != nil {
		return err
	}
	return c.Put(ctx, bucket, "public-transport.json", body, "public, max-age=60")
}
