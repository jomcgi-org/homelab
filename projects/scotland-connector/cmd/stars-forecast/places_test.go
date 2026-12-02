package main

import (
	"archive/zip"
	"bytes"
	"crypto/md5"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBNGToWGS84MatchesPROJ(t *testing.T) {
	// Reference values: pyproj 3.7.2, EPSG:27700 to EPSG:4326, always_xy.
	for _, c := range []struct{ e, n, lat, lon float64 }{
		{198020, 672922, 55.90689, -5.232882},
		{216666, 771288, 56.796904, -5.003696},
		{325000, 673000, 55.944167, -3.202386},
		{446000, 1210000, 60.770351, -1.157443},
		{93000, 900000, 57.883475, -7.181565},
	} {
		lat, lon := bngToWGS84(c.e, c.n)
		if math.Abs(lat-c.lat) > 1e-5 || math.Abs(lon-c.lon) > 1e-5 {
			t.Errorf("%v,%v: got %.6f,%.6f want %.6f,%.6f", c.e, c.n, lat, lon, c.lat, c.lon)
		}
	}
}

func openNamesRow(name, kind, country string, e, n int) string {
	row := make([]string, 34)
	row[colName1], row[colType], row[colCountry] = name, kind, country
	row[colEasting], row[colNorth] = fmt.Sprint(e), fmt.Sprint(n)
	return strings.Join(row, ",") + "\n"
}

func TestOpenNamesDownload(t *testing.T) {
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	f, err := zw.Create("Data/NS00.csv")
	if err != nil {
		t.Fatal(err)
	}
	f.Write([]byte("\xef\xbb\xbf" +
		openNamesRow("Tighnabruaich", "populatedPlace", "Scotland", 198020, 672922) +
		openNamesRow("Berwick", "populatedPlace", "England", 399000, 653000) +
		openNamesRow("Loch Fyne", "hydrography", "Scotland", 200000, 690000) +
		openNamesRow(`"Kyles, The"`, "populatedPlace", "Scotland", 216666, 771288)))
	if _, err := zw.Create("Doc/readme.csv"); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", md5.Sum(archive.Bytes()))
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/listing":
			json.NewEncoder(w).Encode([]openNamesDownload{
				{Format: "GML", Area: "GB", Size: 1, MD5: strings.Repeat("0", 32), URL: srv.URL + "/gml"},
				{Format: "CSV", Area: "GB", Size: int64(archive.Len()), MD5: digest, URL: srv.URL + "/redirect"},
			})
		case "/redirect":
			http.Redirect(w, r, "/zip", http.StatusTemporaryRedirect)
		case "/zip":
			w.Write(archive.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	d, err := openNamesListing(srv.Client(), srv.URL+"/listing")
	if err != nil || d.Format != "CSV" {
		t.Fatal(d, err)
	}
	places, err := openNames(srv.Client(), d)
	if err != nil {
		t.Fatal(err)
	}
	want := []place{{"Kyles, The", 56.796904, -5.003696}, {"Tighnabruaich", 55.90689, -5.232882}}
	if len(places) != len(want) {
		t.Fatal(places)
	}
	for i := range want {
		if places[i].Name != want[i].Name || math.Abs(places[i].Lat-want[i].Lat) > 1e-5 || math.Abs(places[i].Lon-want[i].Lon) > 1e-5 {
			t.Fatal(places)
		}
	}
	changed := *d
	changed.MD5 = strings.Repeat("0", 32)
	if _, err := openNames(srv.Client(), &changed); err == nil || !strings.Contains(err.Error(), "md5") {
		t.Fatalf("a changed archive passed: %v", err)
	}
}
