package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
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
		hours = append(hours, hour{t, cloud, math.RoundToEven(sun*10) / 10})
	}
	sort.Slice(hours, func(i, j int) bool { return hours[i].Time.Before(hours[j].Time) })
	return hours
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
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("met.no: %s", resp.Status)
	}
	var data struct{ Properties struct{ Timeseries []entry } }
	if err = json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return nil, err
	}
	if data.Properties.Timeseries == nil {
		return nil, fmt.Errorf("missing timeseries")
	}
	return score(s, data.Properties.Timeseries), nil
}
