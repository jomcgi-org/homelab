// Package stars holds the in-memory dark-sky dataset the connector answers
// from. It is built from two snapshots in R2, in the shapes the retired
// monolith's stars-refresh job materialized (projects/monolith/stars/materialize.py
// at tag hub-final):
//
//   - sites.json: every grid site with its upcoming clear hours (a capped list)
//     and full-horizon clear-dark and clear-twilight counts.
//   - history-map.json: every site's 12-month CERRA climatology (clear-dark
//     and dark hours per calendar month).
//
// A Dataset is immutable once built, so readers share it without locks and a
// refresh swaps in a new one.
package stars

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/astro"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/camping"
)

// Hour is one upcoming clear hour at a site. Every hour in the snapshot is
// already clear (cloud < 10%) and at least twilight-dark (sun < -10 deg);
// Dark marks the stricter nautical darkness (sun < -12 deg).
type Hour struct {
	Unix int64
	// Night is NightDay of the hour, precomputed at parse time so queries
	// bucket by integer compare rather than time zone conversion.
	Night int32
	Cloud float32
	Dark  bool
	// Moonless marks a dark hour with the moon below the horizon or less than
	// MoonlessMaxLit lit, precomputed because a query ranks every site by it.
	Moonless bool
}

// Site is one dark-sky grid point.
type Site struct {
	ForecastFetchedAt time.Time
	ID                string
	*camping.Membership
	WarningRegion string
	NearbyPlace   string
	Lat, Lon      float64
	AltitudeM     int
	LPZone        string
	// ClearDark and ClearTwilight are the snapshot's counts over the whole
	// forecast horizon. The public snapshot caps Hours, and the connector's own
	// snapshot holds them all. ClearTwilight > len(Hours) detects a truncated
	// list in either.
	ClearDark     int
	ClearTwilight int
	Hours         []Hour
	// Climatology, index 0 = January. HasClimate is false for sites absent
	// from history-map.json.
	ClimateClear [12]int
	ClimateDark  [12]int
	HasClimate   bool
	cosLat       float64
}

// Truncated reports whether the materializer capped this site's hour list.
func (s *Site) Truncated() bool { return s.ClearTwilight > len(s.Hours) }

// hourlyHorizon is how far past a fetch MET Norway's forecast is known to be
// hourly: a lower bound on its two and a half days.
const hourlyHorizon = 48 * time.Hour

// Dataset is one consistent pair of snapshots plus its spatial index.
type Dataset struct {
	Sites []Site
	// FetchedAt is the age that the writer gives the snapshot. Many sites can be
	// newer, so it sets no horizon.
	FetchedAt time.Time
	// HourlyUntil is how far the hourly forecast is known to reach: the newest
	// fetch of a site plus hourlyHorizon. MET Norway is hourly for about two
	// and a half days and 6-hourly after, and the stars job keeps the 6-hourly
	// tail, so a listed hour says nothing about the horizon: nights past it are
	// sampled too thinly to judge.
	HourlyUntil time.Time
	// Darkness is the snapshot-wide mode: astronomical, twilight or none.
	Darkness string
	// Version identifies the snapshot pair (both R2 ETags); responses fold it
	// into their ETag.
	Version string
	index   grid
}

// CompactHour encodes a clear-twilight sample in the connector snapshot.
type CompactHour struct {
	Unix  int64   `json:"t"`
	Cloud float64 `json:"c"`
	Dark  bool    `json:"d,omitempty"`
}

type sitesDoc struct {
	FetchedAt *string `json:"fetched_at"`
	Darkness  string  `json:"darkness"`
	Sites     []struct {
		ForecastFetchedAt *string `json:"forecast_fetched_at"`
		ID                string  `json:"id"`
		*camping.Membership
		WarningRegion string        `json:"warning_region"`
		NearbyPlace   string        `json:"nearby_place"`
		Lat           float64       `json:"lat"`
		Lon           float64       `json:"lon"`
		AltitudeM     float64       `json:"altitude_m"`
		LPZone        string        `json:"lp_zone"`
		ClearDark     int           `json:"clear_dark_hours"`
		ClearTwilight int           `json:"clear_twilight_hours"`
		ClearHours    []CompactHour `json:"clear_hours"`
		BestHours     []struct {
			Time  string  `json:"time"`
			Cloud float64 `json:"cloud_area_fraction"`
			Dark  bool    `json:"dark"`
		} `json:"best_hours"`
	} `json:"sites"`
}

type historyDoc struct {
	Sites []struct {
		ID    string `json:"id"`
		Clear []int  `json:"clear"`
		Dark  []int  `json:"dark"`
	} `json:"sites"`
}

// Parse builds a Dataset from the raw sites.json and history-map.json bodies.
// It rejects structurally broken input rather than serving a partial answer.
func Parse(sitesJSON, historyJSON []byte, version string) (*Dataset, error) {
	var sd sitesDoc
	if err := json.Unmarshal(sitesJSON, &sd); err != nil {
		return nil, fmt.Errorf("stars: decode sites.json: %w", err)
	}
	var hd historyDoc
	if err := json.Unmarshal(historyJSON, &hd); err != nil {
		return nil, fmt.Errorf("stars: decode history-map.json: %w", err)
	}

	climate := make(map[string]int, len(hd.Sites))
	for i, s := range hd.Sites {
		if len(s.Clear) != 12 || len(s.Dark) != 12 {
			return nil, fmt.Errorf("stars: history site %q has %d/%d months, want 12", s.ID, len(s.Clear), len(s.Dark))
		}
		climate[s.ID] = i
	}

	ds := &Dataset{Darkness: sd.Darkness, Version: version, Sites: make([]Site, 0, len(sd.Sites))}
	if sd.FetchedAt != nil && *sd.FetchedAt != "" {
		t, err := time.Parse(time.RFC3339, *sd.FetchedAt)
		if err != nil {
			return nil, fmt.Errorf("stars: fetched_at %q: %w", *sd.FetchedAt, err)
		}
		ds.FetchedAt = t.UTC()
	}
	seen := make(map[string]struct{}, len(sd.Sites))
	moons := map[int64]astro.Moon{} // one position per hour, for every site
	for _, raw := range sd.Sites {
		if raw.ID == "" {
			return nil, fmt.Errorf("stars: site with empty id")
		}
		if _, dup := seen[raw.ID]; dup {
			return nil, fmt.Errorf("stars: duplicate site id %q", raw.ID)
		}
		seen[raw.ID] = struct{}{}
		if raw.Lat < -90 || raw.Lat > 90 || raw.Lon < -180 || raw.Lon > 180 {
			return nil, fmt.Errorf("stars: site %q has invalid coordinates", raw.ID)
		}
		site := Site{
			Membership: raw.Membership, WarningRegion: raw.WarningRegion,
			ID:            raw.ID,
			NearbyPlace:   raw.NearbyPlace,
			Lat:           raw.Lat,
			Lon:           raw.Lon,
			AltitudeM:     int(math.Round(raw.AltitudeM)),
			LPZone:        raw.LPZone,
			ClearDark:     raw.ClearDark,
			ClearTwilight: raw.ClearTwilight,
			Hours:         make([]Hour, 0, len(raw.BestHours)+len(raw.ClearHours)),
			cosLat:        math.Cos(raw.Lat * math.Pi / 180),
		}
		if raw.ForecastFetchedAt != nil && *raw.ForecastFetchedAt != "" {
			t, err := time.Parse(time.RFC3339, *raw.ForecastFetchedAt)
			if err != nil {
				return nil, fmt.Errorf("stars: site %s forecast_fetched_at: %w", raw.ID, err)
			}
			site.ForecastFetchedAt = t.UTC()
			if until := site.ForecastFetchedAt.Add(hourlyHorizon); until.After(ds.HourlyUntil) {
				ds.HourlyUntil = until
			}
		}
		for _, h := range raw.ClearHours {
			if h.Unix <= 0 {
				return nil, fmt.Errorf("stars: site %q invalid clear hour", raw.ID)
			}
			site.Hours = append(site.Hours, Hour{Unix: h.Unix, Night: NightDay(time.Unix(h.Unix, 0)), Cloud: float32(h.Cloud), Dark: h.Dark})
		}
		for _, h := range raw.BestHours {
			t, err := time.Parse(time.RFC3339, h.Time)
			if err != nil {
				return nil, fmt.Errorf("stars: site %q hour %q: %w", raw.ID, h.Time, err)
			}
			site.Hours = append(site.Hours, Hour{Unix: t.Unix(), Night: NightDay(t), Cloud: float32(h.Cloud), Dark: h.Dark})
		}
		sort.Slice(site.Hours, func(i, j int) bool { return site.Hours[i].Unix < site.Hours[j].Unix })
		// An hour that is listed twice is one clear hour. The list is then shorter
		// than its count, like a capped one.
		site.Hours = slices.CompactFunc(site.Hours, func(a, b Hour) bool { return a.Unix == b.Unix })
		for i := range site.Hours {
			h := &site.Hours[i]
			if !h.Dark {
				continue
			}
			moon, ok := moons[h.Unix]
			if !ok {
				moon = astro.MoonAt(time.Unix(h.Unix, 0))
				moons[h.Unix] = moon
			}
			h.Moonless = moon.Lit < MoonlessMaxLit || moon.Altitude(site.Lat, site.Lon) < 0
		}
		if i, ok := climate[raw.ID]; ok {
			copy(site.ClimateClear[:], hd.Sites[i].Clear)
			copy(site.ClimateDark[:], hd.Sites[i].Dark)
			site.HasClimate = true
		}
		ds.Sites = append(ds.Sites, site)
	}
	ds.index = newGrid(ds.Sites)
	return ds, nil
}

// Horizon is the earlier dataset/entity horizon. Missing metadata is unknown.
func (s *Site) Horizon(datasetUntil time.Time) time.Time {
	if s.ForecastFetchedAt.IsZero() || datasetUntil.IsZero() {
		return time.Time{}
	}
	until := s.ForecastFetchedAt.Add(hourlyHorizon)
	if datasetUntil.Before(until) {
		return datasetUntil
	}
	return until
}
