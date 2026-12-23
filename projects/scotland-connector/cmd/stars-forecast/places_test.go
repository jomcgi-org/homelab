package main

import (
	"archive/zip"
	"bytes"
	"crypto/md5"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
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

// openNamesRow has the columns of Doc/OS_Open_Names_Header.csv.
func openNamesRow(name, kind, country string, e, n any) string {
	row := strings.Split("ID,NAMES_URI,NAME1,NAME1_LANG,NAME2,NAME2_LANG,TYPE,LOCAL_TYPE,GEOMETRY_X,GEOMETRY_Y,"+
		"MOST_DETAIL_VIEW_RES,LEAST_DETAIL_VIEW_RES,MBR_XMIN,MBR_YMIN,MBR_XMAX,MBR_YMAX,"+
		"POSTCODE_DISTRICT,POSTCODE_DISTRICT_URI,POPULATED_PLACE,POPULATED_PLACE_URI,POPULATED_PLACE_TYPE,"+
		"DISTRICT_BOROUGH,DISTRICT_BOROUGH_URI,DISTRICT_BOROUGH_TYPE,COUNTY_UNITARY,COUNTY_UNITARY_URI,COUNTY_UNITARY_TYPE,"+
		"REGION,REGION_URI,COUNTRY,COUNTRY_URI,RELATED_SPATIAL_OBJECT,SAME_AS_DBPEDIA,SAME_AS_GEONAMES", ",")
	for column, value := range map[string]any{"NAME1": name, "TYPE": kind, "GEOMETRY_X": e, "GEOMETRY_Y": n, "COUNTRY": country} {
		row[slices.Index(row, column)] = fmt.Sprint(value)
	}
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

// answering is a client that gets one answer to every request, or err.
func answering(status int, body string, err error) *http.Client {
	return &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		if err != nil {
			return nil, err
		}
		return reply(status, body), nil
	})}
}

func TestOpenNamesListing(t *testing.T) {
	const good = `{"format":"CSV","area":"GB","size":1073741824,"md5":"0123456789abcdef0123456789abcdef","url":"https://os.example/names.zip"}`
	changed := func(old, new string) string { return "[" + strings.Replace(good, old, new, 1) + "]" }
	const unusable = "no usable GB CSV download"
	for _, tc := range []struct {
		name   string
		client *http.Client
		want   string // the error
	}{
		{"among others", answering(200, `[{"format":"CSV","area":"NN"},`+good+`,{"format":"GML","area":"GB"}]`, nil), ""},
		{"smallest size", answering(200, changed("1073741824", "1"), nil), ""},
		{"no size", answering(200, changed("1073741824", "0"), nil), unusable},
		{"over 1 GiB", answering(200, changed("1073741824", "1073741825"), nil), unusable},
		{"short MD5", answering(200, changed("0123", "123"), nil), unusable},
		{"no TLS", answering(200, changed("https", "http"), nil), unusable},
		{"another area", answering(200, changed("GB", "NN"), nil), unusable},
		{"another format", answering(200, changed("CSV", "GML"), nil), unusable},
		{"empty", answering(200, `[]`, nil), unusable},
		{"cut short", answering(200, "["+good, nil), "unexpected EOF"},
		{"refused", answering(403, "["+good+"]", nil), "HTTP 403"},
		{"no connection", answering(0, "", errors.New("no route")), "no route"},
	} {
		d, err := openNamesListing(tc.client, "https://os.example/listing")
		if tc.want == "" && (err != nil || d.URL != "https://os.example/names.zip") || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v, %v, want the error %q", tc.name, d, err, tc.want)
		}
	}
}

// openNamesZip packs an archive, and returns it with its entry in the listing.
func openNamesZip(t *testing.T, files map[string]string) (string, *openNamesDownload) {
	t.Helper()
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	for name, body := range files {
		f, err := zw.CreateHeader(&zip.FileHeader{Name: name}) // without compression
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprint(f, body)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return archive.String(), listed(archive.String())
}

func listed(archive string) *openNamesDownload {
	return &openNamesDownload{Format: "CSV", Area: "GB", Size: int64(len(archive)), MD5: fmt.Sprintf("%x", md5.Sum([]byte(archive))), URL: "https://os.example/names.zip"}
}

func TestOpenNamesArchive(t *testing.T) {
	oban := openNamesRow("Oban", "populatedPlace", "Scotland", 186000, 730000)
	columns := strings.Split(strings.TrimSpace(oban), ",")
	for name, tc := range map[string]struct {
		files map[string]string
		want  string // the names, or the error
	}{
		"tiles only":               {map[string]string{"Data/NM82.csv": oban, "Data/readme.txt": oban, "Doc/OS_Open_Names_Header.csv": oban}, "[Oban]"},
		"two tiles":                {map[string]string{"Data/NM82.csv": oban, "Data/NH66.csv": openNamesRow("Alness", "populatedPlace", "Scotland", 265000, 869000)}, "[Alness Oban]"},
		"row without a country":    {map[string]string{"Data/NM82.csv": strings.Join(columns[:29], ",") + "\n" + oban}, "[Oban]"},
		"row up to the country":    {map[string]string{"Data/NM82.csv": strings.Join(columns[:30], ",")}, "[Oban]"},
		"bare quote":               {map[string]string{"Data/NM82.csv": openNamesRow(`The "Hill`, "populatedPlace", "Scotland", 186000, 730000)}, `[The "Hill]`},
		"no Scottish place":        {map[string]string{"Data/NT95.csv": openNamesRow("Berwick", "populatedPlace", "England", 399000, 653000)}, "no Scottish populated places"},
		"place without a name":     {map[string]string{"Data/NM82.csv": openNamesRow(" ", "populatedPlace", "Scotland", 186000, 730000)}, "Data/NM82.csv: invalid populated place"},
		"easting without a digit":  {map[string]string{"Data/NM82.csv": openNamesRow("Oban", "populatedPlace", "Scotland", "east", 730000)}, `invalid populated place "Oban"`},
		"northing without a digit": {map[string]string{"Data/NM82.csv": openNamesRow("Oban", "populatedPlace", "Scotland", 186000, "north")}, `invalid populated place "Oban"`},
	} {
		archive, d := openNamesZip(t, tc.files)
		places, err := openNames(answering(200, archive, nil), d)
		names := []string{}
		for _, p := range places {
			names = append(names, p.Name)
		}
		if got := fmt.Sprint(names, err); !strings.Contains(got, tc.want) || (err == nil) != strings.HasPrefix(tc.want, "[") {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}

	archive, d := openNamesZip(t, map[string]string{"Data/NM82.csv": oban})
	damaged := strings.Replace(archive, "Oban", "Eban", 1)
	for name, tc := range map[string]struct {
		client *http.Client
		d      *openNamesDownload
		want   string
	}{
		"refused":       {answering(403, archive, nil), d, "HTTP 403"},
		"no connection": {answering(0, "", errors.New("no route")), d, "no route"},
		"cut short":     {answering(200, archive[1:], nil), d, "bytes md5"},
		"too long":      {answering(200, archive+"more", nil), d, "bytes md5"},
		"no archive":    {answering(200, "sorry", nil), listed("sorry"), "not a valid zip file"},
		"damaged tile":  {answering(200, damaged, nil), listed(damaged), "checksum error"},
	} {
		if places, err := openNames(tc.client, tc.d); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, %v, want the error %q", name, places, err, tc.want)
		}
	}
}

// The same places give the same object, whatever the order of the rows. Three have
// one name, and two of those have one latitude.
func TestOpenNamesOrder(t *testing.T) {
	var rows []string
	for _, p := range []struct {
		name string
		e, n int
	}{{"Newton", 399990, 800000}, {"Newton", 400010, 800000}, {"Newton", 400000, 700000}, {"Oban", 186000, 730000}, {"Alness", 265000, 869000}} {
		rows = append(rows, openNamesRow(p.name, "populatedPlace", "Scotland", p.e, p.n))
	}
	var first []place
	rng := rand.New(rand.NewPCG(1, 0))
	for range 20 {
		archive, d := openNamesZip(t, map[string]string{"Data/NN00.csv": strings.Join(rows, "")})
		places, err := openNames(answering(200, archive, nil), d)
		if err != nil {
			t.Fatal(err)
		}
		if first == nil {
			first = places
		}
		if !slices.Equal(places, first) || places[0].Name != "Alness" {
			t.Fatalf("%v, and another order gave %v", places, first)
		}
		rng.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
	}
}

// A site takes the name of the nearest place within 5 km. Of two that are as near, it
// takes the first by name.
func TestNearbyPlaceLimits(t *testing.T) {
	near := func(name string, km float64) string {
		// The site is on the equator, where this longitude is 5 km to the last digit.
		return fmt.Sprintf(`{"name":%q,"lat":0,"lon":%v}`, name, km/5*(5.0/6371.0088*180/math.Pi))
	}
	for name, tc := range map[string]struct{ places, want string }{
		"no place":      {"", ""},
		"at 5 km":       {near("Edge", 5), "Edge"},
		"past 5 km":     {near("Far", 5.01), ""},
		"nearest first": {near("Near", 1) + "," + near("Far", 2), "Near"},
		"nearest last":  {near("Far", 2) + "," + near("Near", 1), "Near"},
		"tie":           {near("Alpha", 1) + "," + near("Beta", 1), "Alpha"},
		"reversed tie":  {near("Beta", 1) + "," + near("Alpha", 1), "Alpha"},
		"the poles":     {`{"name":"North","lat":90,"lon":180},{"name":"South","lat":-90,"lon":-180}`, ""},
	} {
		rows, meta := make([]result, 1), map[string]any{}
		if err := enrichPlaces([]byte("["+tc.places+"]"), rows, meta); err != nil || rows[0].NearbyPlace != tc.want || (len(meta) > 0) != (tc.want != "") {
			t.Errorf("%s: %q with %v, want %q: %v", name, rows[0].NearbyPlace, meta, tc.want, err)
		}
	}
	for _, broken := range []string{
		`{"lat":0,"lon":0}`, `{"name":"X","lon":0}`, `{"name":"X","lat":0}`,
		`{"name":"X","lat":90.1,"lon":0}`, `{"name":"X","lat":-90.1,"lon":0}`, `{"name":"X","lat":0,"lon":180.1}`, `{"name":"X","lat":0,"lon":-180.1}`,
		`{"name":5}`, `{"name":"X","lat":0,"lon":0},`,
	} {
		if err := enrichPlaces([]byte("["+broken+"]"), make([]result, 1), map[string]any{}); err == nil {
			t.Errorf("accepted the place %s", broken)
		}
	}
}

// The labels are optional. A refresh publishes without them while they are off, and
// until the places job has run. The licence needs the attribution beside them.
func TestLabelsAreOptional(t *testing.T) {
	const hill = `[{"name":"Hill","lat":56,"lon":-4}]`
	file := filepath.Join(t.TempDir(), "places.json")
	if err := os.WriteFile(file, []byte(hill), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ file, state, object, want string }{
		"off":             {"", "", hill, ""},
		"no import yet":   {"", "true", "", ""},
		"imported places": {"", "true", hill, "Hill"},
		"local file":      {file, "", "", "Hill"},
	} {
		t.Setenv("OS_OPEN_NAMES_FILE", tc.file)
		t.Setenv("OS_OPEN_NAMES_STATE", tc.state)
		simulate(t, 1, func(t *testing.T, w *world) {
			if tc.object != "" {
				w.objects["/state/"+placesKey] = []byte(tc.object)
			}
			if err := run(t.Context(), "refresh"); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			p := w.generation(t)["sites"]
			if got := p.Sites[0].NearbyPlace; got != tc.want || strings.Contains(p.PlaceSource, "Contains OS data") != (got != "") {
				t.Errorf("%s: the site has the label %q from %q, want %q", name, got, p.PlaceSource, tc.want)
			}
		})
	}
}
