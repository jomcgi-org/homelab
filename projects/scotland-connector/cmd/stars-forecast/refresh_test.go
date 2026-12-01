package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// providerLimit is the met.no budget in ARCHITECTURE.md: at most 15 request
// starts in any one-second window and at most 15 requests in flight.
const providerLimit = 15

// provider is a fake met.no. It records the start time of each request and
// counts the requests in flight. It holds each request open for hold, or
// until the test sends on release.
type provider struct {
	hold    time.Duration
	release chan struct{}

	mu       sync.Mutex
	starts   []time.Time
	inFlight int
	peak     int
}

func (p *provider) RoundTrip(*http.Request) (*http.Response, error) {
	p.mu.Lock()
	p.starts = append(p.starts, time.Now())
	p.inFlight++
	p.peak = max(p.peak, p.inFlight)
	p.mu.Unlock()
	if p.release != nil {
		<-p.release
	} else {
		time.Sleep(p.hold)
	}
	p.mu.Lock()
	p.inFlight--
	p.mu.Unlock()
	body := io.NopCloser(strings.NewReader(`{"properties":{"timeseries":[]}}`))
	return &http.Response{StatusCode: 200, Body: body, Header: http.Header{}}, nil
}

func (p *provider) inFlightNow() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inFlight
}

func gridSites(n int) []site {
	sites := make([]site, n)
	for i := range sites {
		sites[i].ID = strconv.Itoa(i)
	}
	return sites
}

// TestRefreshRequestRate runs two shards through one pacer, as run does, on
// the synctest virtual clock. Requests finish quickly, so the rate limit and
// not the in-flight cap holds refresh back. The pause between shards is a
// stall, after which a ticker would release a stale tick early.
func TestRefreshRequestRate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &provider{hold: 100 * time.Millisecond}
		client := &http.Client{Transport: p}
		wait := pace()
		for range 2 {
			if n := refresh(gridSites(40), map[string]forecast{}, wait, client); n != 40 {
				t.Fatalf("refresh fetched %d of 40 sites", n)
			}
			time.Sleep(300 * time.Millisecond)
		}
		starts := p.starts
		slices.SortFunc(starts, time.Time.Compare)
		if len(starts) != 80 {
			t.Fatalf("provider saw %d requests, want 80", len(starts))
		}
		// A half-open one-second window holds at most providerLimit starts
		// only if each providerLimit+1 consecutive starts span one second.
		for i := providerLimit; i < len(starts); i++ {
			if d := starts[i].Sub(starts[i-providerLimit]); d < time.Second {
				t.Fatalf("requests %d to %d started within %v", i-providerLimit, i, d)
			}
		}
		// Refresh uses the full budget: the first 15 starts fit in one second.
		if d := starts[providerLimit-1].Sub(starts[0]); d >= time.Second {
			t.Fatalf("the first %d requests took %v to start", providerLimit, d)
		}
	})
}

// TestRefreshInFlightCap holds every request open and releases them one at a
// time. synctest.Wait returns only when refresh and the provider are blocked,
// so each check sees every request that refresh can start.
func TestRefreshInFlightCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const sites = 40
		p := &provider{release: make(chan struct{})}
		done := make(chan int)
		go func() {
			// No pacing, so only the in-flight cap holds refresh back.
			done <- refresh(gridSites(sites), map[string]forecast{}, func() {}, &http.Client{Transport: p})
		}()
		for finished := range sites {
			synctest.Wait()
			if got, want := p.inFlightNow(), min(providerLimit, sites-finished); got != want {
				close(p.release) // Let refresh finish, so that the bubble can exit.
				<-done
				t.Fatalf("%d requests in flight after %d finished, want %d", got, finished, want)
			}
			p.release <- struct{}{}
		}
		if n := <-done; n != sites {
			t.Fatalf("refresh fetched %d of %d sites", n, sites)
		}
		if p.peak != providerLimit {
			t.Fatalf("peak of %d requests in flight, want %d", p.peak, providerLimit)
		}
	})
}

func TestOpenNamesMaterialization(t *testing.T) {
	rows := []result{
		{site: site{location: location{ID: "covered", Lat: 57, Lon: -4}}},
		{site: site{location: location{ID: "outside", Lat: 58, Lon: -4}}},
	}
	meta := map[string]any{}
	snapshot := func() []byte {
		b, err := json.Marshal([]any{meta, rows})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	before := snapshot()
	if err := enrichPlaces("", rows, meta); err != nil || !bytes.Equal(before, snapshot()) || bytes.Contains(before, []byte("nearby_place")) {
		t.Fatal("disabled enrichment changed snapshot", err)
	}
	path := filepath.Join(t.TempDir(), "places.json")
	if err := os.WriteFile(path, []byte(`[{"name":"Valley","lat":57.02,"lon":-4},{"name":"Hill","lat":57,"lon":-4.01}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := enrichPlaces(path, rows, meta); err != nil {
		t.Fatal(err)
	}
	if rows[0].NearbyPlace != "Hill" || rows[1].NearbyPlace != "" || !strings.Contains(meta["nearby_place_source"].(string), "Open Government Licence") {
		t.Fatal(rows, meta)
	}
	rows[0].NearbyPlace = ""
	delete(meta, "nearby_place_source")
	if !bytes.Equal(before, snapshot()) {
		t.Fatal("join changed other snapshot fields")
	}
}
