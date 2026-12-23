package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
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

// A gauge with a fault does not keep the other one out of the archive.
func TestSEPAStationsAreSeparate(t *testing.T) {
	day := time.Date(2021, 10, 23, 0, 0, 0, 0, time.UTC)
	for _, faulty := range []string{"", "133171", "9514"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, g := range gauges {
				if g.series != r.URL.Query().Get("ts_id") {
					continue
				}
				if g.number == faulty {
					w.WriteHeader(http.StatusForbidden)
				}
				fmt.Fprintf(w, `[{"ts_id":%q,"station_no":%q,"columns":"Timestamp,Value,Quality Code","data":[["2021-10-23T00:00:00Z",0.969,50]]}]`, g.series, g.number)
			}
		}))
		store := testArchive{}
		err := archiveDay(store, "sepa", server.Client(), server.URL, day)
		server.Close()
		if (err != nil) != (faulty != "") {
			t.Errorf("a fault of station %q: %v", faulty, err)
		}
		for _, g := range gauges {
			key := "v1/date=2021-10-23/station=" + g.number + "/levels.parquet"
			if (store[key] == nil) != (g.number == faulty) || err != nil && strings.Contains(err.Error(), g.number) != (g.number == faulty) {
				t.Errorf("a fault of station %q: %d bytes for %s, error %v", faulty, len(store[key]), g.number, err)
			}
		}
	}
}

// The archive keeps the quarter hours of one UTC day. A quarter hour can have no value,
// and SEPA gives the first one of the next day too.
func TestSEPALevels(t *testing.T) {
	day := time.Date(2021, 10, 23, 0, 0, 0, 0, time.UTC)
	body := func(rows string) string {
		return `[{"ts_id":"54076010","station_no":"133171","columns":"Timestamp,Value,Quality Code","data":[` + rows + `]}]`
	}
	first := level{day.Unix(), 0.969, 50}
	second := level{day.Add(15 * time.Minute).Unix(), 0.967, 50}
	last := level{day.Add(24*time.Hour - 15*time.Minute).Unix(), 1.2, 140}
	var full []string
	for i := range 97 {
		full = append(full, fmt.Sprintf(`["%s",1,50]`, day.Add(time.Duration(i)*15*time.Minute).Format(time.RFC3339)))
	}
	for _, tc := range []struct {
		name, body string
		want       []level
		err        string
	}{
		{"in another order", body(`["2021-10-23T23:45:00Z",1.2,140],["2021-10-23T00:15:00Z",0.967,50],["2021-10-23T00:00:00.000Z",0.969,50]`), []level{first, second, last}, ""},
		{"a row twice", body(`["2021-10-23T00:00:00Z",0.969,50],["2021-10-23T00:00:00Z",0.969,50]`), []level{first}, ""},
		{"another offset", body(`["2021-10-23T01:00:00+01:00",0.969,50]`), []level{first}, ""},
		{"no value", body(`["2021-10-23T00:00:00Z",0.969,50],["2021-10-23T00:15:00Z",null,-1],["2021-10-23T00:30:00Z",null,null]`), []level{first}, ""},
		{"the next midnight", body(`["2021-10-23T00:00:00Z",0.969,50],["2021-10-24T00:00:00Z",3,50]`), []level{first}, ""},
		{"no series", `[]`, nil, ""},
		{"no rows", body(""), []level{}, ""},
		{"no JSON", `<html>`, nil, "invalid character"},
		{"another series", strings.Replace(body(""), "54076010", "61557010", 1), nil, "unexpected SEPA series"},
		{"another station", strings.Replace(body(""), "133171", "9514", 1), nil, "unexpected SEPA series"},
		{"other columns", strings.Replace(body(""), "Value,Quality Code", "Quality Code,Value", 1), nil, "unexpected SEPA series"},
		{"two series", strings.Replace(body("")+body(""), "][", ",", 1), nil, "unexpected SEPA series"},
		{"too many rows", body(strings.Join(append(full, full[0]), ",")), nil, "unexpected SEPA series"},
		{"the day before", body(`["2021-10-22T23:45:00Z",1,50]`), nil, "unexpected SEPA timestamp"},
		{"the day after", body(`["2021-10-24T00:15:00Z",1,50]`), nil, "unexpected SEPA timestamp"},
		{"between two quarters", body(`["2021-10-23T00:10:00Z",1,50]`), nil, "unexpected SEPA timestamp"},
		{"no quality", body(`["2021-10-23T00:00:00Z",0.969,null]`), nil, "unexpected SEPA timestamp or quality"},
		{"two values", body(`["2021-10-23T00:00:00Z",0.969,50],["2021-10-23T00:00:00Z",0.97,50]`), nil, "conflicting"},
		{"a short row", body(`["2021-10-23T00:00:00Z",0.969]`), nil, "invalid SEPA observation"},
		{"a value as text", body(`["2021-10-23T00:00:00Z","0.969",50]`), nil, "invalid SEPA observation"},
		{"no time", body(`["today",0.969,50]`), nil, "invalid SEPA observation"},
	} {
		got, err := levels([]byte(tc.body), gauges[0], day)
		if (err != nil) != (tc.err != "") || err != nil && !strings.Contains(err.Error(), tc.err) || !slices.Equal(got, tc.want) {
			t.Errorf("%s: %+v, error %v, want %+v %s", tc.name, got, err, tc.want, tc.err)
		}
	}
	if got, err := levels([]byte(body(strings.Join(full, ","))), gauges[0], day); err != nil || len(got) != 96 {
		t.Errorf("a full day has %d levels, error %v", len(got), err)
	}
}

// The job asks a second time only when SEPA has a short fault, and writes nothing when
// the day or the archive is not clear.
func TestSEPARequests(t *testing.T) {
	day := time.Date(2021, 10, 23, 0, 0, 0, 0, time.UTC)
	const row = `[{"ts_id":"54076010","station_no":"133171","columns":"Timestamp,Value,Quality Code","data":[["2021-10-23T00:00:00Z",0.969,50]]}]`
	for _, tc := range []struct {
		name       string
		statuses   []int
		retryAfter string
		body       string
		asked      int
		want       string
	}{
		{"one fault", []int{502, 200}, "", row, 2, ""},
		{"two faults", []int{500, 502, 200}, "", row, 2, "SEPA HTTP 502"},
		{"a pause", []int{503, 200}, "60", row, 1, "SEPA HTTP 503"},
		{"a refusal", []int{429, 200}, "", row, 1, "SEPA HTTP 429"},
		{"a large answer", []int{200}, "", row + strings.Repeat(" ", 1<<20), 1, "exceeds 1 MiB"},
	} {
		asked := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			if q.Get("ts_id") != "54076010" || q.Get("from") != "2021-10-23T00:00:00Z" || q.Get("to") != "2021-10-24T00:00:00Z" || q.Get("timezone") != "UTC" {
				t.Errorf("asked for %s", r.URL)
			}
			if tc.retryAfter != "" {
				w.Header().Set("Retry-After", tc.retryAfter)
			}
			w.WriteHeader(tc.statuses[asked])
			io.WriteString(w, tc.body)
			asked++
		}))
		store := testArchive{}
		err := archiveLevels(store, "sepa", server.Client(), server.URL, gauges[0], day)
		server.Close()
		if (err != nil) != (tc.want != "") || err != nil && !strings.Contains(err.Error(), tc.want) || asked != tc.asked || (len(store) == 1) != (err == nil) {
			t.Errorf("%s: error %v, want %q, after %d requests, %d objects", tc.name, err, tc.want, asked, len(store))
		}
	}
}

// The job archives a day that is over. The clock of the host can be in summer time.
func TestSEPADay(t *testing.T) {
	now := time.Date(2026, 6, 21, 0, 30, 0, 0, time.FixedZone("BST", 3600))
	for args, want := range map[string]string{
		"": "2026-06-19", "2026-06-19": "2026-06-19", "2021-10-23": "2021-10-23",
		"2026-06-20": "", "2026-06-21": "", "yesterday": "", "2026-06-18 2026-06-19": "",
	} {
		got, err := sepaDay(strings.Fields(args), now)
		if (err == nil) != (want != "") || err == nil && got.Format(time.DateTime) != want+" 00:00:00" {
			t.Errorf("%q gives %v, error %v, want %q", args, got, err, want)
		}
	}
	if err := command([]string{"sepa", "yesterday"}); err == nil || !strings.Contains(err.Error(), "usage: sepa") {
		t.Errorf("the command does not check the day: %v", err)
	}
}
