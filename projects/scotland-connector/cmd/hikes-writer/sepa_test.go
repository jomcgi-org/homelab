package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/r2"
	parquet "github.com/parquet-go/parquet-go"
)

type testArchive map[string][]byte

func (a testArchive) Get(_ context.Context, _, key, _ string, _ int64) (r2.Object, error) {
	if _, ok := a[key]; ok {
		return r2.Object{}, nil
	}
	return r2.Object{}, r2.ErrNotFound
}

func (a testArchive) PutParquet(_ context.Context, _, key string, data []byte) error {
	if _, ok := a[key]; ok {
		panic("partition overwritten")
	}
	a[key] = data
	return nil
}

func TestSEPAArchive(t *testing.T) {
	fixture, err := os.ReadFile("testdata/sepa.json")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			http.Error(w, "unavailable", 503)
			return
		}
		if r.URL.Query().Get("ts_id") != gauges[0].series {
			t.Error("wrong series")
		}
		w.Write(fixture)
	}))
	defer server.Close()
	day := time.Date(2021, 10, 23, 0, 0, 0, 0, time.UTC)
	store := testArchive{}
	for range 2 {
		if err := archiveLevels(store, "test", server.Client(), server.URL, gauges[0], day); err != nil {
			t.Fatal(err)
		}
	}
	data := store["v1/date=2021-10-23/station=133171/levels.parquet"]
	rows, err := parquet.Read[level](bytes.NewReader(data), int64(len(data)))
	if err != nil || len(store) != 1 || calls != 2 || len(rows) != 2 || rows[0].Stage != 0.969 || rows[1].Timestamp != day.Add(15*time.Minute).Unix() {
		t.Fatalf("rows=%v calls=%d err=%v", rows, calls, err)
	}
}

func TestSEPAEmptyAndError(t *testing.T) {
	for _, status := range []int{200, 403} {
		calls := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; w.WriteHeader(status); w.Write([]byte("[]")) }))
		store := testArchive{}
		err := archiveLevels(store, "test", server.Client(), server.URL, gauges[0], time.Now())
		server.Close()
		if (err != nil) != (status != 200) || calls != 1 || len(store) != 0 {
			t.Fatalf("status=%d calls=%d err=%v", status, calls, err)
		}
	}
}

func TestSEPAStationFailures(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }))
	defer server.Close()
	day, err := sepaDay([]string{"2021-10-23"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	err = archiveDay(testArchive{}, "test", server.Client(), server.URL, day)
	for _, station := range gauges {
		if err == nil || !strings.Contains(err.Error(), station.number+": SEPA HTTP 403") {
			t.Fatalf("missing failure for %s: %v", station.number, err)
		}
	}
}
