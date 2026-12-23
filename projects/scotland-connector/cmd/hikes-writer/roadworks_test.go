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
)

func TestRoadworksReplay(t *testing.T) {
	csv, err := os.ReadFile("testdata/CurrentActivities.csv")
	if err != nil {
		t.Fatal(err)
	}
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
	if bytes.Contains(actual, []byte("PK001-S24936")) {
		t.Fatal("inverted interval included in snapshot")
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

func TestRoadworksCollect(t *testing.T) {
	csv, err := os.ReadFile("testdata/CurrentActivities.csv")
	if err != nil {
		t.Fatal(err)
	}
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
	// An export with only its header, or without a planned closure, is a fault of SRWR.
	for name, body := range map[string]string{
		"header": strings.SplitAfter(string(csv), "\n")[0],
		"done":   strings.NewReplacer(",In Progress,", ",Completed,", ",Proposed,", ",Completed,", ",Advance Planning,", ",Completed,").Replace(string(csv)),
	} {
		mux.HandleFunc("/"+name+"/", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Last-Modified", modified)
			archive := zip.NewWriter(w)
			f, err := archive.Create("CurrentActivities.csv")
			if err != nil {
				t.Error(err)
			}
			f.Write([]byte(body))
			archive.Close()
		})
		if body, err := collectRoadworks(srv.Client(), srv.URL+"/"+name+"/", collected); err == nil || !strings.Contains(err.Error(), "no planned closure") {
			t.Errorf("%s: %s, error %v", name, body, err)
		}
	}
}
