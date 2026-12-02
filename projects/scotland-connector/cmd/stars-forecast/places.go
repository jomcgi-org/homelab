package main

import (
	"archive/zip"
	"context"
	"crypto/md5"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/r2"
)

// placesKey is the Stars state object that holds the Open Names extract.
const placesKey = "open-names/places.json"

type place struct {
	Name string  `json:"name"`
	Lat  float64 `json:"lat"`
	Lon  float64 `json:"lon"`
}

// openNamesDownload is one entry of the OS Downloads API product listing.
type openNamesDownload struct {
	Format string `json:"format"`
	Area   string `json:"area"`
	Size   int64  `json:"size"`
	MD5    string `json:"md5"`
	URL    string `json:"url"`
}

// OS Open Names CSV columns (Doc/OS_Open_Names_Header.csv).
const (
	colName1   = 2
	colType    = 6
	colEasting = 8
	colNorth   = 9
	colCountry = 29
)

// placesSourceKey records the MD5 of the archive behind placesKey.
const placesSourceKey = "open-names/source.json"

// importPlaces writes a new extract only when the listed archive changed.
// It writes the extract before its source record, so a failed run retries.
func importPlaces(ctx context.Context, state bucket, hc *http.Client, listing string) error {
	d, err := openNamesListing(hc, listing)
	if err != nil {
		return err
	}
	var source struct {
		MD5 string `json:"md5"`
	}
	if err := state.read(ctx, placesSourceKey, &source); err != nil && !errors.Is(err, r2.ErrNotFound) {
		return err
	}
	if source.MD5 == d.MD5 {
		log.Printf("Open Names archive md5 %s is already imported", d.MD5)
		return nil
	}
	places, err := openNames(hc, d)
	if err != nil {
		return err
	}
	if _, err := state.write(ctx, placesKey, places); err != nil {
		return err
	}
	source.MD5 = d.MD5
	if _, err := state.write(ctx, placesSourceKey, source); err != nil {
		return err
	}
	log.Printf("wrote %d Scottish populated places from md5 %s to %s", len(places), d.MD5, placesKey)
	return nil
}

// openNamesListing returns the GB CSV entry of the OS Downloads listing.
func openNamesListing(hc *http.Client, listing string) (*openNamesDownload, error) {
	res, err := hc.Get(listing)
	if err != nil {
		return nil, err
	}
	var downloads []openNamesDownload
	err = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&downloads)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", listing, res.StatusCode)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", listing, err)
	}
	var d *openNamesDownload
	for i := range downloads {
		if downloads[i].Format == "CSV" && downloads[i].Area == "GB" {
			d = &downloads[i]
		}
	}
	if d == nil || !strings.HasPrefix(d.URL, "https://") || d.Size <= 0 || d.Size > 1<<30 || len(d.MD5) != 32 {
		return nil, fmt.Errorf("%s: no usable GB CSV download", listing)
	}
	return d, nil
}

// openNames downloads the listed archive, checks its size and MD5, and
// returns its Scottish populated places in WGS84.
func openNames(hc *http.Client, d *openNamesDownload) ([]place, error) {
	file, err := os.CreateTemp("", "opname-*.zip")
	if err != nil {
		return nil, err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	res, err := hc.Get(d.URL)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Open Names download: HTTP %d", res.StatusCode)
	}
	sum := md5.New()
	n, err := io.Copy(io.MultiWriter(file, sum), io.LimitReader(res.Body, d.Size+1))
	if err != nil {
		return nil, err
	}
	if got := hex.EncodeToString(sum.Sum(nil)); n != d.Size || got != d.MD5 {
		return nil, fmt.Errorf("Open Names download: %d bytes md5 %s, want %d bytes md5 %s", n, got, d.Size, d.MD5)
	}
	archive, err := zip.NewReader(file, n)
	if err != nil {
		return nil, err
	}
	return scottishPlaces(archive)
}

// scottishPlaces reads every Data/*.csv tile and keeps populated places in
// Scotland, sorted for a stable object.
func scottishPlaces(archive *zip.Reader) ([]place, error) {
	var places []place
	for _, f := range archive.File {
		if !strings.HasPrefix(f.Name, "Data/") || !strings.HasSuffix(f.Name, ".csv") {
			continue
		}
		r, err := f.Open()
		if err != nil {
			return nil, err
		}
		rows := csv.NewReader(r)
		rows.FieldsPerRecord = -1
		rows.LazyQuotes = true
		for {
			row, err := rows.Read()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				r.Close()
				return nil, fmt.Errorf("%s: %w", f.Name, err)
			}
			if len(row) <= colCountry || row[colType] != "populatedPlace" || row[colCountry] != "Scotland" {
				continue
			}
			name := strings.TrimSpace(row[colName1])
			e, errE := strconv.ParseFloat(row[colEasting], 64)
			n, errN := strconv.ParseFloat(row[colNorth], 64)
			if name == "" || errE != nil || errN != nil {
				r.Close()
				return nil, fmt.Errorf("%s: invalid populated place %q", f.Name, name)
			}
			lat, lon := bngToWGS84(e, n)
			places = append(places, place{name, math.Round(lat*1e6) / 1e6, math.Round(lon*1e6) / 1e6})
		}
		r.Close()
	}
	if len(places) == 0 {
		return nil, errors.New("Open Names archive has no Scottish populated places")
	}
	sort.Slice(places, func(i, j int) bool {
		a, b := places[i], places[j]
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if a.Lat != b.Lat {
			return a.Lat < b.Lat
		}
		return a.Lon < b.Lon
	})
	return places, nil
}

// bngToWGS84 converts British National Grid metres to WGS84 degrees: the
// inverse Transverse Mercator on the Airy 1830 ellipsoid, then the OSGB36
// to WGS84 Helmert transform (OS "A guide to coordinate systems in Great
// Britain"). It agrees with PROJ's EPSG:27700 to EPSG:4326 default to well
// under a metre; the Helmert step itself is good to about 5 m.
func bngToWGS84(e, n float64) (lat, lon float64) {
	const (
		a, b   = 6377563.396, 6356256.909
		f0     = 0.9996012717
		n0, e0 = -100000.0, 400000.0
	)
	lat0, lon0 := 49*math.Pi/180, -2*math.Pi/180
	e2 := 1 - b*b/(a*a)
	nn := (a - b) / (a + b)
	phi, m := lat0, 0.0
	for range 100 {
		phi += (n - n0 - m) / (a * f0)
		d, s := phi-lat0, phi+lat0
		m = b * f0 * ((1+nn+5.0/4*nn*nn+5.0/4*nn*nn*nn)*d -
			(3*nn+3*nn*nn+21.0/8*nn*nn*nn)*math.Sin(d)*math.Cos(s) +
			(15.0/8*nn*nn+15.0/8*nn*nn*nn)*math.Sin(2*d)*math.Cos(2*s) -
			35.0/24*nn*nn*nn*math.Sin(3*d)*math.Cos(3*s))
		if math.Abs(n-n0-m) < 1e-5 {
			break
		}
	}
	sin, cos, tan := math.Sin(phi), math.Cos(phi), math.Tan(phi)
	nu := a * f0 / math.Sqrt(1-e2*sin*sin)
	rho := a * f0 * (1 - e2) / math.Pow(1-e2*sin*sin, 1.5)
	eta2 := nu/rho - 1
	t2, t4 := tan*tan, tan*tan*tan*tan
	vii := tan / (2 * rho * nu)
	viii := tan / (24 * rho * math.Pow(nu, 3)) * (5 + 3*t2 + eta2 - 9*t2*eta2)
	ix := tan / (720 * rho * math.Pow(nu, 5)) * (61 + 90*t2 + 45*t4)
	x := 1 / (cos * nu)
	xi := 1 / (cos * 6 * math.Pow(nu, 3)) * (nu/rho + 2*t2)
	xii := 1 / (cos * 120 * math.Pow(nu, 5)) * (5 + 28*t2 + 24*t4)
	xiia := 1 / (cos * 5040 * math.Pow(nu, 7)) * (61 + 662*t2 + 1320*t4 + 720*t4*t2)
	de := e - e0
	phi1 := phi - vii*de*de + viii*math.Pow(de, 4) - ix*math.Pow(de, 6)
	lam1 := lon0 + x*de - xi*math.Pow(de, 3) + xii*math.Pow(de, 5) - xiia*math.Pow(de, 7)

	// OSGB36 geodetic to cartesian on Airy 1830.
	sin, cos = math.Sin(phi1), math.Cos(phi1)
	nu = a / math.Sqrt(1-e2*sin*sin)
	cx, cy, cz := nu*cos*math.Cos(lam1), nu*cos*math.Sin(lam1), (1-e2)*nu*sin

	// Helmert OSGB36 to WGS84.
	const tx, ty, tz, sc = 446.448, -125.157, 542.060, -20.4894e-6
	arc := math.Pi / (180 * 3600)
	rx, ry, rz := 0.1502*arc, 0.2470*arc, 0.8421*arc
	wx := tx + (1+sc)*cx - rz*cy + ry*cz
	wy := ty + rz*cx + (1+sc)*cy - rx*cz
	wz := tz - ry*cx + rx*cy + (1+sc)*cz

	// Cartesian to geodetic on WGS84.
	const wa, wb = 6378137.0, 6356752.314245
	we2 := 1 - wb*wb/(wa*wa)
	p := math.Hypot(wx, wy)
	phi = math.Atan2(wz, p*(1-we2))
	for range 10 {
		s := math.Sin(phi)
		phi = math.Atan2(wz+we2*wa/math.Sqrt(1-we2*s*s)*s, p)
	}
	return phi * 180 / math.Pi, math.Atan2(wy, wx) * 180 / math.Pi
}
