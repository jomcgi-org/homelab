package main

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/fixture"
	srwr "github.com/jomcgi/homelab/projects/scotland-connector/internal/roadworks"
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
}

// works is a row of the export that the snapshot keeps, with the columns that the job
// reads. The changes are pairs of a column and its value.
func works(changes ...string) map[string]string {
	row := map[string]string{
		"Version": "00", "ActivityReference": "XQ001-1", "PhaseNumber": "1", "Category": "Major", "TrafficManagement": "Road Closure",
		"ActivityStatus": "Planned", "StartDateTimeUTC": "2026-12-21T00:00:00Z", "EndDateTimeUTC": "2026-12-23T00:00:00Z",
		"LastUpdatedDateTimeUTC": "2026-12-20T12:00:00.123Z", "Street": "A82 Glencoe", "Latitude": "56.7", "Longitude": "-5.2",
		"UniqueStreetReferenceNumber": "84414834", "Description": "Resurfacing", "Location": "North of Inchree",
	}
	for i := 0; i < len(changes); i += 2 {
		row[changes[i]] = changes[i+1]
	}
	return row
}

func sheet(t *testing.T, columns []string, rows ...map[string]string) string {
	t.Helper()
	var out strings.Builder
	w := csv.NewWriter(&out)
	w.Write(columns)
	for _, row := range rows {
		cells := make([]string, len(columns))
		for i, column := range columns {
			cells[i] = row[column]
		}
		w.Write(cells)
	}
	if w.Flush(); w.Error() != nil {
		t.Fatal(w.Error())
	}
	return out.String()
}

var worksCollected = time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC)

// readWorks gives rows to the job and its snapshot to the connector, which must accept it.
func readWorks(t *testing.T, rows ...map[string]string) ([]srwr.Activity, error) {
	t.Helper()
	payload, err := replayRoadworks(strings.NewReader(sheet(t, slices.Sorted(maps.Keys(works())), rows...)), worksCollected.Add(-time.Hour), worksCollected)
	if err != nil {
		return nil, err
	}
	s, err := srwr.Parse(payload)
	if err != nil {
		t.Fatalf("the connector refuses the snapshot: %v\n%s", err, payload)
	}
	return s.Activities, nil
}

// The snapshot has the planned closures and convoys of the A, M and trunk roads, and the
// export has other works too. A closure that the job cannot read stops the run, because a
// snapshot without it says that the road is open.
func TestRoadworksRows(t *testing.T) {
	long := strings.Repeat
	for _, tc := range []struct {
		column                string
		keeps, leaves, refuse []string
	}{
		{"Version", []string{"00"}, nil, []string{"", "01"}},
		{"TrafficManagement", []string{"Road Closure", "Convoy Working", " Road  Closure "}, []string{"", "Stop/Go Boards", "Lane Closure"}, nil},
		{"ActivityStatus", []string{"Advance Planning", "Planned", "Proposed", "Recorded", "Commenced", "In Progress"}, []string{"", "Completed", "Cancelled"}, nil},
		{"Category", []string{"", "Major", "Standard", "Road Restriction"}, []string{"Emergency", "Urgent", "Special Urgent", "Remedial Dangerous", "Plant Information Request"}, nil},
		{
			"Street",
			[]string{"A9", "a9 Perth", "A82t Achintore Road", "M90 Junction 1", "A1234 Long Road", "Old Trunk Road, Oban", "A9 " + long("x", 1997)},
			[]string{"", "B8074 Glen Orchy", "A12345 Nowhere", "AB12 Way", "A Road", "Clifton Road"},
			[]string{"A9 " + long("x", 1998), "A9 https://example.invalid/"},
		},
		{"Latitude", []string{"54.5", "61"}, nil, []string{"", "54.4999", "61.0001", "NaN", "north"}},
		{"Longitude", []string{"-9", "-0.5"}, nil, []string{"", "-9.0001", "-0.4999", "NaN", "west"}},
		{"PhaseNumber", []string{"0", "999"}, nil, []string{"", "-1", "1.5", "1000"}},
		{"UniqueStreetReferenceNumber", []string{"1"}, nil, []string{"", "-1", "x"}},
		{"ActivityReference", []string{long("x", 100)}, nil, []string{"", long("x", 101)}},
		{"Description", []string{"", long("x", 16000)}, nil, []string{long("x", 16001), "https://example.invalid/", "SIG=x"}},
		{"Location", []string{"", long("x", 2000)}, nil, []string{long("x", 2001), "https://example.invalid/", "sig=x"}},
		// The end is on 23 December, at midnight.
		{"StartDateTimeUTC", []string{"2026-12-01T09:00:00Z", "2026-12-23T00:00:00Z"}, []string{"2026-12-24T00:00:00Z"}, []string{"", "2026-12-21", "0001-01-01T00:00:00Z"}},
		{"EndDateTimeUTC", []string{"2026-12-21T00:00:00Z", "2030-10-31T00:00:00Z"}, []string{"2026-12-20T00:00:00Z"}, []string{"", "2026-12-23", "0001-01-01T00:00:00Z"}},
		{"LastUpdatedDateTimeUTC", []string{"2015-04-14T13:55:05.9Z", "2026-12-21T03:00:00Z"}, nil, []string{"", "2026-12-21T03:00:00.001Z", "0001-01-01T00:00:00Z"}},
	} {
		for i, values := range [][]string{tc.refuse, tc.leaves, tc.keeps} {
			for _, value := range values {
				row := works("ActivityReference", "XQ001-2", tc.column, value)
				got, err := readWorks(t, works(), row)
				if len(got) != i || (err != nil) != (i == 0) {
					t.Errorf("%s %.40q: %d activities, error %v, want %d", tc.column, value, len(got), err, i)
				}
				if err != nil || i < 2 {
					continue
				}
				number := func(column string) float64 {
					v, err := strconv.ParseFloat(row[column], 64)
					if err != nil {
						t.Fatal(err)
					}
					return v
				}
				at := func(column string) time.Time {
					v, err := time.Parse(time.RFC3339, row[column])
					if err != nil {
						t.Fatal(err)
					}
					return v
				}
				k := slices.IndexFunc(got, func(a srwr.Activity) bool { return a.Reference == row["ActivityReference"] })
				want := srwr.Activity{
					ID: got[k].ID, Reference: row["ActivityReference"], Phase: row["PhaseNumber"], Road: row["Street"],
					Control: strings.Join(strings.Fields(row["TrafficManagement"]), " "), Status: row["ActivityStatus"],
					Lat: number("Latitude"), Lon: number("Longitude"),
					Start: at("StartDateTimeUTC"), End: at("EndDateTimeUTC"), UpdatedAt: at("LastUpdatedDateTimeUTC"),
					Timing: row["Description"], Location: row["Location"],
				}
				if !reflect.DeepEqual(got[k], want) {
					t.Errorf("%s %.40q gives %+v, want %+v", tc.column, value, got[k], want)
				}
			}
		}
	}
	// Works of no interest can lack all the other values.
	if got, err := readWorks(t, works(), map[string]string{"Version": "00", "Street": "Clifton Road"}); err != nil || len(got) != 1 {
		t.Errorf("a row without values: %d activities, error %v", len(got), err)
	}
}

// The export can repeat a row, and the snapshot does not depend on the order. Two rows
// of one activity that differ stop the run.
func TestRoadworksOrder(t *testing.T) {
	var rows []map[string]string
	for i := range 12 {
		rows = append(rows, works("ActivityReference", fmt.Sprintf("XQ001-%d", i/3), "PhaseNumber", strconv.Itoa(i%3)))
	}
	want, err := readWorks(t, rows...)
	if err != nil || len(want) != len(rows) {
		t.Fatalf("%d activities, error %v", len(want), err)
	}
	for seed := range uint64(20) {
		rng := rand.New(rand.NewPCG(seed, 0))
		mixed := append(slices.Clone(rows), rows[rng.IntN(len(rows))])
		rng.Shuffle(len(mixed), func(i, j int) { mixed[i], mixed[j] = mixed[j], mixed[i] })
		if got, err := readWorks(t, mixed...); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("seed %d: error %v, got %+v, want %+v", seed, err, got, want)
		}
	}
	if got, err := readWorks(t, append(rows, works("PhaseNumber", "0", "ActivityStatus", "In Progress"))...); err == nil {
		t.Errorf("two rows of one activity that differ give %+v", got)
	}
}

// The columns can come in another order, with others between them. Without one of
// them, or with two of one name, the rows have no clear meaning.
func TestRoadworksHeader(t *testing.T) {
	columns := slices.Sorted(maps.Keys(works()))
	replay := func(columns []string) error {
		_, err := replayRoadworks(strings.NewReader("\ufeff"+sheet(t, columns, works())), worksCollected, worksCollected)
		return err
	}
	reversed := append([]string{"Town"}, columns...)
	slices.Reverse(reversed)
	for _, header := range [][]string{columns, reversed} {
		if err := replay(header); err != nil {
			t.Errorf("%q: %v", header, err)
		}
	}
	for _, end := range []string{"00,XQ001-2\n", "00,\"XQ001-2"} {
		if _, err := replayRoadworks(strings.NewReader(sheet(t, columns, works())+end), worksCollected, worksCollected); err == nil {
			t.Errorf("accepted an export that ends in %q", end)
		}
	}
	for i, column := range columns {
		if err := replay(slices.Delete(slices.Clone(columns), i, i+1)); err == nil || !strings.Contains(err.Error(), "missing SRWR column") {
			t.Errorf("without %s: %v", column, err)
		}
		if err := replay(append(slices.Clone(columns), column)); err == nil {
			t.Errorf("accepted two columns %s", column)
		}
	}
}

// The connector shows road notes for 36 hours after the time of the export.
func TestRoadworksClocks(t *testing.T) {
	for age, want := range map[time.Duration]bool{-time.Second: false, 0: true, 36*time.Hour - time.Second: true, 36 * time.Hour: false} {
		_, err := replayRoadworks(strings.NewReader(sheet(t, slices.Sorted(maps.Keys(works())), works())), worksCollected.Add(-age), worksCollected)
		if (err == nil) != want {
			t.Errorf("an export that is %s old: %v", age, err)
		}
	}
	if _, err := replayRoadworks(strings.NewReader(""), time.Time{}, worksCollected); err == nil {
		t.Error("accepted an export without a time")
	}
}

// An export that is too large for the job or for the connector stops the run. A part
// of it would hide the closures of the other part.
func TestRoadworksLimits(t *testing.T) {
	many := func(n int, description string) []map[string]string {
		rows := make([]map[string]string, n)
		for i := range rows {
			rows[i] = works("ActivityReference", strconv.Itoa(i), "Description", description)
		}
		return rows
	}
	if got, err := readWorks(t, many(5000, "")...); err != nil || len(got) != 5000 {
		t.Errorf("%d activities, error %v", len(got), err)
	}
	if got, err := readWorks(t, many(5001, "")...); err == nil {
		t.Errorf("accepted %d activities", len(got))
	}
	if got, err := readWorks(t, many(300, strings.Repeat("x", 16000))...); err == nil {
		t.Errorf("accepted %d activities of 16 kB", len(got))
	}
	columns := append(slices.Sorted(maps.Keys(works())), "GeometryFull")
	head := sheet(t, columns, works())
	shape := strings.TrimPrefix(sheet(t, columns, map[string]string{"Version": "00", "GeometryFull": strings.Repeat("0", 1<<20)}), sheet(t, columns))
	shapes := make([]io.Reader, 65)
	for i := range shapes {
		shapes[i] = strings.NewReader(shape)
	}
	if _, err := replayRoadworks(io.MultiReader(append([]io.Reader{strings.NewReader(head)}, shapes...)...), worksCollected, worksCollected); err == nil || err.Error() != "SRWR input too large" {
		t.Errorf("an export of 65 MiB: %v", err)
	}
}
