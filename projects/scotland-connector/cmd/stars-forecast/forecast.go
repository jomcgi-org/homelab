package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/stars"
)

type location struct {
	ID   string  `json:"id"`
	Name *string `json:"name"`
	Lat  float64 `json:"lat"`
	Lon  float64 `json:"lon"`
}
type site struct {
	location
	Altitude int    `json:"altitude_m"`
	Zone     string `json:"lp_zone"`
}
type hour struct {
	Time  time.Time
	Cloud float64
	Sun   float64
}
type forecast struct {
	Fetched string
	Hours   []hour
}

type entry struct {
	Time string
	Data struct {
		Instant struct {
			Details struct {
				Cloud *float64 `json:"cloud_area_fraction"`
			}
		}
	}
}

func score(s site, series []entry) []hour {
	var hours []hour
	for _, e := range series {
		t, err := time.Parse(time.RFC3339, e.Time)
		if err != nil {
			continue
		}
		sun := stars.SunElevation(t, s.Lat, s.Lon)
		if sun >= stars.TwilightFloor {
			continue
		}
		cloud := 100.
		if e.Data.Instant.Details.Cloud != nil {
			cloud = *e.Data.Instant.Details.Cloud
		}
		hours = append(hours, hour{t, cloud, sun})
	}
	sort.SliceStable(hours, func(i, j int) bool { return hours[i].Time.Before(hours[j].Time) })
	// A step that the response holds twice is one hour.
	return slices.CompactFunc(hours, func(a, b hour) bool { return a.Time.Equal(b.Time) })
}

// throttled is a refusal that asks the client to stop for a while.
type throttled struct {
	status string
	pause  time.Duration
}

func (t throttled) Error() string { return "met.no: " + t.status }

// retryAfter reads the pause that a refusal asks for. It is at least 30 seconds,
// because a refusal that names no pause, or one that is over, must also stop the
// requests.
func retryAfter(header string) time.Duration {
	var pause time.Duration
	if seconds, err := strconv.ParseUint(header, 10, 32); err == nil {
		pause = time.Duration(seconds) * time.Second
	} else if at, err := http.ParseTime(header); err == nil {
		pause = time.Until(at)
	}
	return max(pause, 30*time.Second)
}

func fetch(client *http.Client, s site) ([]hour, error) {
	q := url.Values{"lat": {strconv.FormatFloat(s.Lat, 'f', -1, 64)}, "lon": {strconv.FormatFloat(s.Lon, 'f', -1, 64)}, "altitude": {strconv.Itoa(s.Altitude)}}
	req, err := http.NewRequest("GET", "https://api.met.no/weatherapi/locationforecast/2.0/complete?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "jomcgi-homelab-stars/1.0 https://jomcgi.dev")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	after := resp.Header.Get("Retry-After")
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable && after != "" {
		return nil, throttled{resp.Status, retryAfter(after)}
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("met.no: %s", resp.Status)
	}
	var data struct{ Properties struct{ Timeseries []entry } }
	if err = json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return nil, err
	}
	// Without a step for this hour or later the response says nothing, so the
	// last forecast stays. score drops daylight, so its result cannot tell.
	now := time.Now().Truncate(time.Hour)
	if !slices.ContainsFunc(data.Properties.Timeseries, func(e entry) bool {
		t, err := time.Parse(time.RFC3339, e.Time)
		return err == nil && !t.Before(now) && e.Data.Instant.Details.Cloud != nil
	}) {
		return nil, errors.New("met.no: no usable step in the timeseries")
	}
	return score(s, data.Properties.Timeseries), nil
}
