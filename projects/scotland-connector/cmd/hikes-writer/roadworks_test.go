package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/fixture"
	srwr "github.com/jomcgi/homelab/projects/scotland-connector/internal/roadworks"
)

// The connector's fixture has the snapshot of consumerCSV. It does not have the closure
// of one day in the export, which TestOneDayClosures reads.
const oneDayClosure = "PK001-S24936"

func consumerCSV(t *testing.T) []byte {
	t.Helper()
	csv, err := os.ReadFile("testdata/CurrentActivities.csv")
	if err != nil {
		t.Fatal(err)
	}
	before, row, _ := bytes.Cut(csv, []byte("00,4123606,"+oneDayClosure))
	_, after, _ := bytes.Cut(row, []byte("\n"))
	return append(bytes.Clone(before), after...)
}

func TestRoadworksReplay(t *testing.T) {
	csv := consumerCSV(t)
	modified := time.Date(2026, 11, 13, 1, 8, 5, 0, time.UTC)
	collected := time.Date(2026, 11, 13, 3, 0, 0, 0, time.UTC)
	actual, err := replayRoadworks(bytes.NewReader(csv), modified, collected)
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	if json.Unmarshal(actual, &got) != nil || json.Unmarshal(fixture.RoadworksJSON, &want) != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("snapshot differs from consumer fixture: %s", actual)
	}
	future := strings.Replace(string(csv), "2026-10-07T15:19:40.668Z", "2026-11-13T03:00:01Z", 1)
	if output, err := replayRoadworks(strings.NewReader(future), modified, collected); err == nil || output != nil {
		t.Fatal("accepted activity updated after collection")
	}
	unsafe := strings.ReplaceAll(string(csv), "Pole Replacement", "https://example.invalid/download?"+"sig="+"test")
	if output, err := replayRoadworks(strings.NewReader(unsafe), modified, collected); err == nil || output != nil || strings.Contains(err.Error(), "sig=") {
		t.Fatal("unsafe source text escaped validation")
	}
}

// SRWR ends a closure at midnight on its last day. A closure of one day that starts in
// the morning thus ends before it starts, and a walker must see it on that day only.
func TestOneDayClosures(t *testing.T) {
	csv, err := os.ReadFile("testdata/CurrentActivities.csv")
	if err != nil {
		t.Fatal(err)
	}
	modified := time.Date(2026, 11, 13, 1, 8, 5, 0, time.UTC)
	for _, tc := range []struct{ start, end, day string }{
		{"2026-11-24T09:00:00Z", "2026-11-24T00:00:00Z", "2026-11-24"}, // as in the export
		{"2027-06-21T08:00:00Z", "2027-06-20T23:00:00Z", "2027-06-21"}, // midnight in summer time
		{"2027-06-20T23:00:00Z", "2027-06-20T23:00:00Z", "2027-06-21"},
		{"2027-06-21T08:00:00Z", "2027-06-20T22:59:59Z", ""},
		{"2026-11-24T00:00:00Z", "2026-11-23T23:59:59Z", ""},
	} {
		export := strings.NewReplacer("2026-11-24T09:00:00Z", tc.start, "2026-11-24T00:00:00Z", tc.end).Replace(string(csv))
		payload, err := replayRoadworks(strings.NewReader(export), modified, modified)
		if err != nil {
			t.Fatal(err)
		}
		s, err := srwr.Parse(payload)
		if err != nil {
			t.Fatalf("the connector refuses the snapshot with %+v: %v", tc, err)
		}
		var days []string
		for _, day := range []string{"2026-11-23", "2026-11-24", "2026-11-25", "2027-06-20", "2027-06-21", "2027-06-22"} {
			if note := s.Match(56.22, -3.62, day, modified); note != nil && note.Activities[0].Reference == oneDayClosure {
				days = append(days, day)
			}
		}
		if got := strings.Join(days, " "); got != tc.day {
			t.Errorf("a closure from %s to %s shows on %q, want %q", tc.start, tc.end, got, tc.day)
		}
	}
}

func TestRoadworksCollect(t *testing.T) {
	csv := consumerCSV(t)
	var archive bytes.Buffer
	w := zip.NewWriter(&archive)
	for _, name := range []string{"CompletedActivities.csv", "CurrentActivities.csv"} {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		f.Write(csv)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	modified := "Fri, 13 Nov 2026 01:08:05 GMT"
	mux := http.NewServeMux()
	mux.HandleFunc("/daily/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/blob/export.zip?sig=x", http.StatusFound)
	})
	mux.HandleFunc("/blob/export.zip", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Last-Modified", modified)
		w.Write(archive.Bytes())
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	collected := time.Date(2026, 11, 13, 3, 0, 0, 0, time.UTC)
	actual, err := collectRoadworks(srv.Client(), srv.URL+"/daily/", collected)
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	if json.Unmarshal(actual, &got) != nil || json.Unmarshal(fixture.RoadworksJSON, &want) != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("snapshot differs from consumer fixture: %s", actual)
	}
	// An export older than 36 hours fails before publication.
	if _, err := collectRoadworks(srv.Client(), srv.URL+"/daily/", collected.Add(36*time.Hour)); err == nil {
		t.Fatal("accepted a stale export")
	}
	mux.HandleFunc("/empty/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Last-Modified", modified)
		zip.NewWriter(w).Close()
	})
	if _, err := collectRoadworks(srv.Client(), srv.URL+"/empty/", collected); err == nil || !strings.Contains(err.Error(), "no CurrentActivities.csv") {
		t.Fatalf("accepted an export without activities: %v", err)
	}
}
