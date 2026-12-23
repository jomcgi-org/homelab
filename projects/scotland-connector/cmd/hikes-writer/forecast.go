package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/camping"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/astro"
)

type walk struct {
	*camping.Membership
	SummitNames *[]string     `json:"summit_names,omitempty"`
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	URL         string        `json:"url"`
	Lat         float64       `json:"lat"`
	Lon         float64       `json:"lon"`
	Distance    float64       `json:"distance_km"`
	Ascent      int           `json:"ascent_m"`
	Duration    float64       `json:"duration_h"`
	Fetched     *time.Time    `json:"forecast_fetched_at"`
	Hours       [][7]*float64 `json:"hours"`
	// WarningRegion is the Met Office warning region of the start's council
	// area. encode sets it on every write.
	WarningRegion string `json:"warning_region,omitempty"`
}

type step struct {
	Time time.Time
	Data struct {
		Instant struct {
			Details struct {
				Temp  *float64 `json:"air_temperature"`
				Wind  *float64 `json:"wind_speed"`
				Cloud *float64 `json:"cloud_area_fraction"`
				Low   *float64 `json:"cloud_area_fraction_low"`
				Fog   *float64 `json:"fog_area_fraction"`
			}
		}
		Next *struct {
			Details struct {
				Rain *float64 `json:"precipitation_amount"`
			}
		} `json:"next_1_hours"`
	}
}

func rounded(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := math.RoundToEven(*p)
	return &v
}

// forecast replaces the daylight hours of w. A response without a usable hour
// says nothing, and the readers take an absent daylight hour for a bad one. Both
// are errors, so the last forecast stays.
func forecast(r io.Reader, w *walk, now time.Time) error {
	var data struct{ Properties struct{ Timeseries []step } }
	if err := json.NewDecoder(r).Decode(&data); err != nil {
		return err
	}
	if len(data.Properties.Timeseries) == 0 {
		return fmt.Errorf("missing timeseries")
	}
	usable := false
	hours := make([][7]*float64, 0, 48)
	for _, s := range data.Properties.Timeseries {
		if s.Time.IsZero() {
			return fmt.Errorf("missing timestamp")
		}
		if s.Data.Next == nil || s.Time.Before(now) || s.Time.After(now.AddDate(0, 0, 7)) {
			continue
		}
		// An hour without one of these values is not a mild, calm or dry one.
		d, amount := s.Data.Instant.Details, s.Data.Next.Details.Rain
		complete := d.Temp != nil && d.Wind != nil && amount != nil
		usable = usable || complete
		rise, set, ok := astro.SunTimes(s.Time, w.Lat, w.Lon)
		if !ok || s.Time.Before(rise) || s.Time.Add(time.Hour).After(set) {
			continue
		}
		if !complete {
			return fmt.Errorf("the hour %s lacks a temperature, a rain amount or a wind speed", s.Time.Format(time.RFC3339))
		}
		ts := float64(s.Time.Unix())
		temp := math.RoundToEven(*d.Temp*10) / 10
		wind := math.RoundToEven(*d.Wind*360) / 100
		rain := math.RoundToEven(math.Max(0, *amount)*10) / 10
		cloud := 50.
		if d.Cloud != nil {
			cloud = math.RoundToEven(*d.Cloud)
		}
		hours = append(hours, [7]*float64{&ts, &temp, &rain, &wind, &cloud, rounded(d.Fog), rounded(d.Low)})
	}
	if !usable {
		return errors.New("no usable hour in the timeseries")
	}
	w.Hours = hours
	w.Fetched = &now
	return nil
}

// fetchBudget ends the requests in time to publish. The Job ends after ten
// minutes, because a Stars refresh can start then and shares the met.no limit.
const fetchBudget = 8 * time.Minute

// throttled is a refusal that asks for a pause. It unwraps to its status, so
// the catalogue still counts a 429 as a refusal.
type throttled struct {
	httpStatus
	pause time.Duration
}

func (t throttled) Unwrap() error { return t.httpStatus }

// retryAfter reads both forms of the header: seconds, or a date.
func retryAfter(header string) time.Duration {
	if seconds, err := strconv.ParseUint(header, 10, 32); err == nil {
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(header); err == nil {
		return time.Until(at)
	}
	return 30 * time.Second
}

// pacer spaces request starts at least gap apart.
type pacer struct {
	gap  time.Duration
	mu   sync.Mutex
	next time.Time
}

// wait returns when the next request can start, or an error when ctx ends.
func (p *pacer) wait(ctx context.Context) error {
	for {
		p.mu.Lock()
		delay := time.Until(p.next)
		if delay <= 0 {
			p.next = time.Now().Add(p.gap)
		}
		p.mu.Unlock()
		if delay <= 0 {
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}

// pause lets no request start for d.
func (p *pacer) pause(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if until := time.Now().Add(d); until.After(p.next) {
		p.next = until
	}
}

// refresh replaces the forecast of each walk that met.no answers for within
// fetchBudget, and returns their number. It asks a second time for the walks that
// failed, so a fault of a minute does not cost the run.
func refresh(ctx context.Context, walks []walk, now time.Time) int {
	ctx, stop := context.WithTimeout(ctx, fetchBudget)
	defer stop()
	limit := &pacer{gap: 60 * time.Millisecond}
	// A run that stops early must not leave out the same walks each time.
	missing := rand.Perm(len(walks))
	var fault error
	for range 2 {
		var first error
		missing, first = ask(ctx, limit, walks, missing, now)
		// The second pass repairs most faults, so its own is the cause of what is
		// still missing. A pass that the budget ended says only that.
		if fault == nil || first != nil && ctx.Err() == nil {
			fault = first
		}
	}
	n := len(walks) - len(missing)
	summary := fmt.Sprintf("fetched forecasts for %d/%d walks", n, len(walks))
	if len(missing) == 0 {
		slog.Info(summary)
	} else {
		slog.Warn(summary, "err", fault)
	}
	return n
}

// ask requests the forecast of each walk in order. It returns those that failed,
// and the first fault.
func ask(ctx context.Context, limit *pacer, walks []walk, order []int, now time.Time) (failed []int, fault error) {
	jobs := make(chan int)
	var mu sync.Mutex
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			for i := range jobs {
				w := &walks[i]
				err := limit.wait(ctx)
				if err == nil {
					u := fmt.Sprintf("https://api.met.no/weatherapi/locationforecast/2.0/complete?lat=%.4f&lon=%.4f", w.Lat, w.Lon)
					if err = fetch(u, func(r io.Reader) error { return forecast(r, w, now) }); err == nil {
						continue
					}
					log.Printf("walk %s: %v", w.ID, err)
					var t throttled
					if errors.As(err, &t) {
						limit.pause(t.pause)
					}
				}
				mu.Lock()
				if failed = append(failed, i); fault == nil {
					fault = err
				}
				mu.Unlock()
			}
		})
	}
	for _, i := range order {
		jobs <- i
	}
	close(jobs)
	workers.Wait()
	return failed, fault
}
