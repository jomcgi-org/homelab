package main

import (
	"archive/zip"
	"bytes"
	"io"
	"testing"
	"time"
)

func TestTransportFeed(t *testing.T) {
	tables := map[string]string{
		"stops":          "stop_id,stop_name,stop_lat,stop_lon\nblocked,Blocked,56,-4\nfar,Far,56.005,-4\nnear,Near,56.001,-4\n",
		"routes":         "route_id,route_type,route_short_name\nr,3,42\nx,3,99\n",
		"trips":          "trip_id,route_id,service_id\nt,r,s\nu,x,s\n",
		"calendar":       "service_id,start_date,end_date,monday,tuesday,wednesday,thursday,friday,saturday,sunday\ns,20261101,20261231,0,1,0,0,0,0,1\n",
		"calendar_dates": "service_id,date,exception_type\ns,20261115,2\ns,20261114,1\n",
		"stop_times":     "trip_id,stop_id,arrival_time,departure_time,pickup_type,drop_off_type\nu,blocked,05:00:00,05:01:00,1,1\nu,near,04:00:00,23:00:00,1,1\nt,near,06:00:00,06:01:00,0,1\nt,near,21:00:00,21:01:00,1,0\nt,near,9:00:00,09:01:00,,\nt,near,17:00:00,17:01:00,,\nt,far,10:00:00,10:01:00,,\n",
	}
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
	z, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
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
