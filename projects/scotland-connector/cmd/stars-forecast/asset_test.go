package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/stars"
)

// The site publishes the sites dataset as one static asset, and Cloudflare
// refuses an asset above 25 MiB. A long clear spell over the production grid
// must stay under that, and must still list the whole next night.
func TestSitesFitOneAsset(t *testing.T) {
	for _, name := range []string{"STATE", "PUBLIC"} {
		t.Setenv(name+"_AWS_ENDPOINT_URL", "https://store.example")
		t.Setenv(name+"_AWS_ACCESS_KEY_ID", "fixture")
		t.Setenv(name+"_AWS_SECRET_ACCESS_KEY", "fixture")
		t.Setenv(name+"_BUCKET", strings.ToLower(name))
	}
	objects := map[string][]byte{"/state/climatology.json": []byte(`[{"site_id":"a"}]`)}
	previous := http.DefaultTransport
	defer func() { http.DefaultTransport = previous }()
	synctest.Test(t, func(t *testing.T) {
		grid := make([]site, 14234)
		for i := range grid {
			lat := 54.65 + float64(i)*(60.83-54.65)/float64(len(grid))
			grid[i] = site{location: location{ID: fmt.Sprintf("scotland-%05d", i), Lat: math.Round(lat*1e4) / 1e4, Lon: -4.0123}, Altitude: 1000, Zone: "excellent"}
		}
		objects["/state/grid.json"], _ = json.Marshal(grid)
		midnight := time.Now().UTC()
		var series []string
		for h := range 60 {
			series = append(series, fmt.Sprintf(`{"time":%q,"data":{"instant":{"details":{"cloud_area_fraction":9.9}}}}`, midnight.Add(time.Duration(h)*time.Hour).Format(time.RFC3339)))
		}
		forecast := `{"properties":{"timeseries":[` + strings.Join(series, ",") + `]}}`
		time.Sleep(12 * time.Hour)
		http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			switch {
			case r.URL.Host == "api.met.no":
				_, _ = io.WriteString(w, forecast)
			case r.Method == http.MethodPut:
				body, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				objects[r.URL.Path] = body
			case r.URL.Query().Get("list-type") == "2":
				_, _ = io.WriteString(w, "<ListBucketResult/>")
			case objects[r.URL.Path] == nil:
				w.WriteHeader(http.StatusNotFound)
			default:
				w.Header().Set("ETag", `"fixture"`)
				_, _ = w.Write(objects[r.URL.Path])
			}
			return w.Result(), nil
		})
		if err := run(t.Context(), "refresh"); err != nil {
			t.Fatal(err)
		}
		var manifest struct{ Files map[string]string }
		if err := json.Unmarshal(objects["/public/latest.json"], &manifest); err != nil {
			t.Fatal(err)
		}
		body := objects["/public/"+manifest.Files["sites"]]
		if len(body) > 25<<20 {
			t.Fatalf("the sites dataset has %d bytes", len(body))
		}
		var published struct{ Sites []result }
		if err := json.Unmarshal(body, &published); err != nil {
			t.Fatal(err)
		}
		for _, s := range published.Sites {
			// The run starts at midday, so the next night ends within 24 hours.
			night := 0
			for h := 12; h < 36; h++ {
				if stars.SunElevation(midnight.Add(time.Duration(h)*time.Hour), s.Lat, s.Lon) < stars.TwilightFloor {
					night++
				}
			}
			if len(s.Best) < night || s.Twilight <= len(s.Best) {
				t.Fatalf("%s lists %d of %d hours, and the next night has %d", s.ID, len(s.Best), s.Twilight, night)
			}
		}
	})
}

// A cut keeps the first hours of each list, treats every site alike, and is the
// smallest cut that fits.
func TestFitBest(t *testing.T) {
	size := func(rows []result, hours int) int {
		n := 0
		for _, r := range rows {
			r.Best = r.Best[:min(hours, len(r.Best))]
			body, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			n += len(body) + 2
		}
		return n
	}
	cut := 0
	for seed := range uint64(500) {
		rng := rand.New(rand.NewPCG(seed, 0))
		rows := make([]result, 1+rng.IntN(8))
		for i := range rows {
			rows[i].Best = []window{}
			for range rng.IntN(26) {
				rows[i].Best = append(rows[i].Best, window{fmt.Sprint(rng.Uint32()), float64(rng.IntN(100)) / 10, rng.IntN(2) == 0})
			}
			rows[i].Twilight = len(rows[i].Best)
		}
		before := slices.Clone(rows)
		// From no hours at all to more room than the lists need.
		limit := size(rows, 0) + rng.IntN(size(rows, 25)-size(rows, 0)+100)
		if err := fitBest(rows, limit); err != nil {
			t.Fatal(err)
		}
		hours := 25
		for size(before, hours) > limit {
			hours--
		}
		if hours < 25 {
			cut++
		}
		for i, r := range rows {
			if want := before[i].Best[:min(hours, len(before[i].Best))]; !slices.Equal(r.Best, want) || r.Twilight != before[i].Twilight {
				t.Fatalf("seed %d: site %d lists %d hours, want %d", seed, i, len(r.Best), len(want))
			}
		}
	}
	if cut < 100 {
		t.Fatalf("only %d seeds needed a cut", cut)
	}
}
