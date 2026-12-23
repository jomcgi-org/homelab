package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/camping"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/joblog"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/r2"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/stars"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/warnregion"
)

type bucket struct {
	*r2.Client
	name string
}

func connect(prefix string) (bucket, error) {
	val := func(k string) string { return os.Getenv(prefix + k) }
	c, err := r2.New(val("AWS_ENDPOINT_URL"), val("AWS_REGION"), r2.Credentials{AccessKeyID: val("AWS_ACCESS_KEY_ID"), SecretAccessKey: val("AWS_SECRET_ACCESS_KEY")}, nil)
	return bucket{c, val("BUCKET")}, err
}

func (b bucket) read(ctx context.Context, key string, v any) error {
	obj, err := b.Get(ctx, b.name, key, "", 64<<20)
	if err != nil {
		return err
	}
	return json.Unmarshal(obj.Body, v)
}

func (b bucket) write(ctx context.Context, key string, v any) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return key, b.Put(ctx, b.name, key, data, "public, max-age=60")
}

// Encode one site at a time. Spooling also gives SigV4 the exact length
// and digest without retaining a second full forecast on the heap.
func dataset[T any](ctx context.Context, b bucket, name string, meta map[string]any, rows []T) (string, error) {
	file, err := os.CreateTemp("", "stars-*.json")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	hash := sha256.New()
	w := bufio.NewWriter(io.MultiWriter(file, hash))
	head, err := json.Marshal(meta)
	if err != nil {
		return "", err
	}
	w.Write(bytes.TrimSuffix(head, []byte("}")))
	if len(meta) > 0 {
		w.WriteByte(',')
	}
	w.WriteString(`"sites":[`)
	enc := json.NewEncoder(w)
	for i := range rows {
		if i > 0 {
			w.WriteByte(',')
		}
		if err := enc.Encode(rows[i]); err != nil {
			return "", err
		}
	}
	w.WriteString("]}")
	if err := w.Flush(); err != nil {
		return "", err
	}
	size, err := file.Seek(0, io.SeekCurrent)
	if err != nil {
		return "", err
	}
	if name == "connector-sites" && size > 64<<20 {
		return "", fmt.Errorf("connector snapshot exceeds 64 MiB: %d bytes", size)
	}
	digest := fmt.Sprintf("%x", hash.Sum(nil))
	key := "stars/" + name + "-" + digest + ".json"
	return key, b.PutReader(ctx, b.name, key, file, size, digest, "public, max-age=31536000, immutable")
}

// loadPlaces returns the WGS84 Open Names extract: the local file
// OS_OPEN_NAMES_FILE, or the state object that the places job writes when
// OS_OPEN_NAMES_STATE is true. A missing state object means no labels yet.
func loadPlaces(ctx context.Context, state bucket) ([]byte, error) {
	if path := os.Getenv("OS_OPEN_NAMES_FILE"); path != "" {
		return os.ReadFile(path)
	}
	if os.Getenv("OS_OPEN_NAMES_STATE") != "true" {
		return nil, nil
	}
	obj, err := state.Get(ctx, state.name, placesKey, "", 64<<20)
	if errors.Is(err, r2.ErrNotFound) {
		slog.Warn(fmt.Sprintf("no %s yet; publishing without nearby places", placesKey))
		return nil, nil
	}
	return obj.Body, err
}

// enrichPlaces joins a WGS84 Open Names extract. Limit labels to one grid
// spacing and break equidistant ties by name.
func enrichPlaces(data []byte, rows []result, meta map[string]any) error {
	if data == nil {
		return nil
	}
	var places []struct {
		Name string   `json:"name"`
		Lat  *float64 `json:"lat"`
		Lon  *float64 `json:"lon"`
	}
	if err := json.Unmarshal(data, &places); err != nil {
		return err
	}
	for _, p := range places {
		if p.Name == "" || p.Lat == nil || p.Lon == nil || *p.Lat < -90 || *p.Lat > 90 || *p.Lon < -180 || *p.Lon > 180 {
			return fmt.Errorf("invalid Open Names place %q", p.Name)
		}
	}
	for i, row := range rows {
		best := 5.0
		name := ""
		for _, p := range places {
			// 0.05 degrees of latitude is more than 5 km.
			if math.Abs(row.Lat-*p.Lat) > 0.05 {
				continue
			}
			km := stars.DistanceKm(row.Lat, row.Lon, *p.Lat, *p.Lon)
			if km < best || (km == best && (name == "" || p.Name < name)) {
				best, name = km, p.Name
			}
		}
		if name != "" {
			rows[i].NearbyPlace = name
			meta["nearby_place_source"] = "OS Open Names. Contains OS data © Crown copyright and database right. Open Government Licence v3.0 (https://www.nationalarchives.gov.uk/doc/open-government-licence/version/3/)."
		}
	}
	return nil
}

type counts struct {
	Dark     int `json:"clear_dark_hours"`
	Twilight int `json:"clear_twilight_hours"`
}
type window struct {
	Time  string  `json:"time"`
	Cloud float64 `json:"cloud_area_fraction"`
	Dark  bool    `json:"dark"`
}

// The connector uses clear_hours for the complete forecast.
type connectorSite struct {
	result
	Hours []stars.CompactHour `json:"clear_hours"`
}

type result struct {
	*camping.Membership
	all []stars.CompactHour
	site
	NearbyPlace string `json:"nearby_place,omitempty"`
	// WarningRegion is the Met Office warning region of the site's council
	// area. It is empty for a site outside Scotland.
	WarningRegion string `json:"warning_region,omitempty"`
	counts
	Fetched *string  `json:"forecast_fetched_at"`
	Best    []window `json:"best_hours"`
}

// newResult starts a site's row. The warning region comes from the embedded
// council table, so every refresh assigns it, whatever the forecast fetch did.
func newResult(s site) result {
	return result{site: s, Membership: camping.Lookup(s.Lat, s.Lon), WarningRegion: warnregion.Lookup(s.Lat, s.Lon), Best: []window{}}
}

// maxSites bounds the rows of the sites dataset. The site publishes the dataset
// as one static asset, and Cloudflare refuses an asset above 25 MiB.
const maxSites = 24 << 20

// fitBest drops the last hours of the longest lists until the encoded rows fit in
// limit bytes. The counts stay, so a reader sees that a list is cut.
func fitBest(rows []result, limit int) error {
	longest := 0
	for _, r := range rows {
		longest = max(longest, len(r.Best))
	}
	for hours := longest; ; hours-- {
		size := 0
		for i, r := range rows {
			rows[i].Best = r.Best[:min(hours, len(r.Best))]
			row, err := json.Marshal(rows[i])
			if err != nil {
				return err
			}
			size += len(row) + 2 // a newline and a comma
		}
		if size <= limit || hours == 0 {
			if hours < longest {
				log.Printf("sites: at most %d clear hours for each site, so that the file fits", hours)
			}
			return nil
		}
	}
}

type (
	mapSite struct {
		location
		counts
	}
	historySite struct {
		location
		Clear [12]int `json:"clear"`
		Dark  [12]int `json:"dark"`
	}
	month struct {
		ID    string `json:"site_id"`
		Month int
		Dark  int `json:"dark_hours"`
		Clear int `json:"clear_dark_hours"`
	}
)

func total(a [12]int) int {
	n := 0
	for _, v := range a {
		n += v
	}
	return n
}

func history(grid []site, months []month) []historySite {
	byID := map[string]*historySite{}
	for _, s := range grid {
		byID[s.ID] = &historySite{location: s.location}
	}
	for _, m := range months {
		s := byID[m.ID]
		if s != nil && m.Month >= 1 && m.Month <= 12 {
			s.Clear[m.Month-1] += m.Clear
			s.Dark[m.Month-1] += m.Dark
		}
	}
	out := []historySite{}
	for _, s := range grid {
		h := byID[s.ID]
		if total(h.Dark) > 0 {
			out = append(out, *h)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return total(out[i].Clear) > total(out[j].Clear) })
	return out
}

// The met.no budget for this writer. The provider allows 20 requests per second.
const (
	requestsPerSecond = 15
	maxInFlight       = 15
	// Round up, so that any 16 starts span at least one second.
	requestGap = (time.Second + requestsPerSecond - 1) / requestsPerSecond
	// hikes-refresh shares the provider limit and can start 50 minutes after
	// this job. A slow provider must not hold the job until then, so the run
	// stops fetching first and publishes what it has.
	fetchBudget = 45 * time.Minute
)

// pacer spaces request starts at least gap apart. It measures from the previous
// start, not from a ticker phase, so a stall does not release a burst of stale
// ticks.
type pacer struct {
	gap  time.Duration
	mu   sync.Mutex
	next time.Time
}

// wait returns when the next request may start, or with an error when ctx ends.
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

// pause holds back every later start for d.
func (p *pacer) pause(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if until := time.Now().Add(d); until.After(p.next) {
		p.next = until
	}
}

// refresh starts no request after ctx ends. The client's own timeout ends the
// requests that already run.
func refresh(ctx context.Context, sites []site, cache map[string]forecast, limit *pacer, client *http.Client) int {
	var wg sync.WaitGroup
	hoursBySite := make([][]hour, len(sites))
	failures := make([]error, len(sites))
	workers := make(chan struct{}, maxInFlight)
	for i, s := range sites {
		workers <- struct{}{}
		if failures[i] = limit.wait(ctx); failures[i] != nil {
			<-workers
			continue
		}
		wg.Add(1)
		go func(i int, s site) {
			defer wg.Done()
			defer func() { <-workers }()
			hoursBySite[i], failures[i] = fetch(client, s)
			var t throttled
			if errors.As(failures[i], &t) {
				limit.pause(t.pause)
			}
		}(i, s)
	}
	wg.Wait()
	now := time.Now().UTC().Truncate(time.Microsecond)
	layout := "2006-01-02T15:04:05.000000+00:00"
	if now.Nanosecond() == 0 {
		layout = "2006-01-02T15:04:05+00:00"
	}
	stamp := now.Format(layout)
	ok := 0
	var failure error
	for i, s := range sites {
		if failures[i] != nil {
			failure = failures[i]
			continue
		}
		cache[s.ID] = forecast{stamp, hoursBySite[i]}
		ok++
	}
	if failure != nil {
		slog.Warn(fmt.Sprintf("%d of %d sites keep their last forecast", len(sites)-ok, len(sites)), "err", failure)
	}
	return ok
}

// snapshotClock is the newest time that at least half of the sites reach.
// Readers take it as the age of the whole snapshot, so one fresh site among
// thousands must not set it. A snapshot without a forecast for half of the sites
// has no age, and it must not replace a good one.
func snapshotClock(fetched []string, sites int) (string, error) {
	half := (sites + 1) / 2
	if len(fetched) < half {
		return "", fmt.Errorf("only %d of %d sites have a forecast", len(fetched), sites)
	}
	slices.Sort(fetched)
	return fetched[len(fetched)-half], nil
}

type archivedHour struct {
	Site     string    `json:"site_id"`
	Valid    time.Time `json:"valid_hour"`
	Cloud    float64   `json:"cloud_area_fraction"`
	Sun      float64   `json:"sun_elevation_deg"`
	Fetched  string    `json:"forecast_fetched_at"`
	Archived time.Time `json:"archived_at"`
}

func archiveElapsed(ctx context.Context, state bucket, cache map[string]forecast, cutoff time.Time) error {
	for id, f := range cache {
		for _, h := range f.Hours {
			if !h.Time.Before(cutoff) {
				break
			}
			valid := h.Time.UTC()
			key := fmt.Sprintf("archive/%s/%s/%s.json", valid.Format("2006-01-02"), base64.RawURLEncoding.EncodeToString([]byte(id)), valid.Format("150405"))
			_, err := state.Get(ctx, state.name, key, "", 1<<20)
			if err == nil {
				continue
			}
			if !errors.Is(err, r2.ErrNotFound) {
				return err
			}
			row := archivedHour{id, valid, h.Cloud, h.Sun, f.Fetched, time.Now().UTC()}
			data, err := json.Marshal(row)
			if err != nil {
				return err
			}
			if err := state.Put(ctx, state.name, key, data, "private"); err != nil {
				return err
			}
		}
	}
	return nil
}

const shards = 64

func shardKey(i int) string { return fmt.Sprintf("forecast/%02d.json", i) }
func run(ctx context.Context, mode string) error {
	state, err := connect("STATE_")
	if err != nil {
		return err
	}
	if mode == "grid" || mode == "climatology" || mode == "inputs" {
		source, err := connect("SOURCE_")
		if err != nil {
			return err
		}
		// The inputs sync hook imports both before the refresh CronJob syncs.
		names := []string{mode}
		if mode == "inputs" {
			names = []string{"grid", "climatology"}
		}
		for _, name := range names {
			key := name + ".json"
			var rows []json.RawMessage
			if err := source.read(ctx, key, &rows); err != nil {
				return err
			}
			if len(rows) == 0 {
				return fmt.Errorf("empty %s input", name)
			}
			if _, err = state.write(ctx, key, rows); err != nil {
				return err
			}
			log.Printf("imported %d %s rows", len(rows), name)
		}
		return nil
	}

	if mode == "places" {
		return importPlaces(ctx, state, &http.Client{Timeout: 15 * time.Minute}, os.Getenv("OS_OPEN_NAMES_LISTING"))
	}
	if mode != "refresh" {
		return fmt.Errorf("unknown mode %q", mode)
	}
	public, err := connect("PUBLIC_")
	if err != nil {
		return err
	}
	var grid []site
	var months []month
	if err = state.read(ctx, "grid.json", &grid); err != nil {
		return err
	}
	if err = state.read(ctx, "climatology.json", &months); err != nil {
		return err
	}
	if len(grid) == 0 || len(months) == 0 {
		return fmt.Errorf("empty Stars inputs")
	}
	groups := [shards][]site{}
	positions := map[string]int{}
	for i, s := range grid {
		if _, ok := positions[s.ID]; s.ID == "" || ok {
			return fmt.Errorf("missing or duplicate grid id")
		}
		positions[s.ID] = i
		if s.Zone == "" {
			s.Zone = "unknown"
		}
		j := sha256.Sum256([]byte(s.ID))[0] % shards
		groups[j] = append(groups[j], s)
	}
	now := time.Now().UTC()
	cutoff := now.Truncate(time.Hour)
	client := &http.Client{Timeout: 30 * time.Second}
	limit := &pacer{gap: requestGap}
	fetching, stop := context.WithTimeout(ctx, fetchBudget)
	defer stop()
	publishConnector := os.Getenv("STARS_PUBLISH_CONNECTOR_SITES") == "true"
	sites := make([]result, len(grid))
	darkness := "none"
	var fetched []string
	successes := 0
	archive := os.Getenv("STARS_ARCHIVE_ELAPSED") == "true"
	// A run that stops early must not leave out the same shards each time.
	for _, j := range rand.Perm(shards) {
		group := groups[j]
		if len(group) == 0 && !archive {
			continue
		}
		key := shardKey(j)
		cache := map[string]forecast{}
		if err = state.read(ctx, key, &cache); err != nil && !errors.Is(err, r2.ErrNotFound) {
			return err
		}
		if archive {
			if err := archiveElapsed(ctx, state, cache, cutoff); err != nil {
				return err
			}
		}
		if len(group) == 0 {
			continue
		}
		for id := range cache {
			if _, ok := positions[id]; !ok {
				delete(cache, id)
			}
		}
		n := refresh(fetching, group, cache, limit, client)
		successes += n
		if archive && n > 0 {
			for _, f := range cache {
				if len(f.Hours) == 0 || !f.Hours[0].Time.Before(cutoff) {
					continue
				}
				// Preserve newly fetched elapsed rows through an archive failure.
				if _, err := state.write(ctx, key, cache); err != nil {
					return err
				}
				if err := archiveElapsed(ctx, state, cache, cutoff); err != nil {
					return err
				}
				break
			}
		}
		changed := n > 0
		for id, f := range cache {
			i := sort.Search(len(f.Hours), func(i int) bool { return !f.Hours[i].Time.Before(cutoff) })
			if i > 0 {
				changed = true
				f.Hours = f.Hours[i:]
				cache[id] = f
			}
		}
		if changed {
			if _, err = state.write(ctx, key, cache); err != nil {
				return err
			}
		}
		for _, s := range group {
			f := cache[s.ID]
			r := newResult(s)
			if f.Fetched != "" {
				r.Fetched = &f.Fetched
				fetched = append(fetched, f.Fetched)
			}
			for _, h := range f.Hours {
				if h.Time.Before(cutoff) || h.Sun >= stars.TwilightFloor {
					continue
				}
				dark := h.Sun < -12
				if dark {
					darkness = "astronomical"
				} else if darkness == "none" {
					darkness = "twilight"
				}
				if h.Cloud >= 10 {
					continue
				}
				r.Twilight++
				if dark {
					r.Dark++
				}
				if publishConnector {
					r.all = append(r.all, stars.CompactHour{Unix: h.Time.Unix(), Cloud: h.Cloud, Dark: dark})
				}
				if len(r.Best) < 25 {
					r.Best = append(r.Best, window{h.Time.UTC().Format("2006-01-02T15:04:05+00:00"), h.Cloud, dark})
				}
			}
			sites[positions[s.ID]] = r
		}
	}
	level := slog.LevelInfo
	if successes < len(grid) {
		level = slog.LevelWarn
	}
	slog.Log(ctx, level, fmt.Sprintf("fetched forecasts for %d/%d sites", successes, len(grid)))
	if successes == 0 {
		return fmt.Errorf("no successful forecasts")
	}
	clock, err := snapshotClock(fetched, len(grid))
	if err != nil {
		return err
	}
	sort.SliceStable(sites, func(i, j int) bool {
		a, b := sites[i], sites[j]
		if a.Dark != b.Dark {
			return a.Dark > b.Dark
		}
		return a.Twilight > b.Twilight
	})
	maps := make([]mapSite, len(sites))
	for i, s := range sites {
		maps[i] = mapSite{s.location, s.counts}
	}
	files := map[string]string{}
	payload := map[string]any{"total_sites": len(sites), "count": len(sites), "darkness": darkness, "fetched_at": clock, "warning_region_source": warnregion.Source()}
	unassigned := 0
	for _, s := range sites {
		if s.WarningRegion == "" {
			unassigned++
		}
	}
	log.Printf("warning regions: %d/%d sites assigned", len(sites)-unassigned, len(sites))
	placeData, err := loadPlaces(ctx, state)
	if err != nil {
		return err
	}
	if err := enrichPlaces(placeData, sites, payload); err != nil {
		return err
	}
	if err := fitBest(sites, maxSites); err != nil {
		return err
	}
	files["sites"], err = dataset(ctx, public, "sites", payload, sites)
	if err != nil {
		return err
	}
	if publishConnector {
		full := make([]connectorSite, len(sites))
		for i, row := range sites {
			row.Best = nil
			full[i] = connectorSite{row, row.all}
		}
		files["connectorSites"], err = dataset(ctx, public, "connector-sites", payload, full)
		if err != nil {
			return err
		}
	}
	delete(payload, "total_sites")
	delete(payload, "nearby_place_source")
	delete(payload, "warning_region_source")

	files["map"], err = dataset(ctx, public, "map", payload, maps)
	if err != nil {
		return err
	}
	files["historyMap"], err = dataset(ctx, public, "history-map", map[string]any{}, history(grid, months))
	if err != nil {
		return err
	}
	index, err := json.Marshal(map[string]any{"files": files})
	if err != nil {
		return err
	}
	if err := public.PublishLatest(ctx, public.name, state.Client, state.name, index); err != nil {
		return err
	}
	// The readers have the snapshot. The failed Job tells the operator that most
	// of it is old.
	if 2*successes < len(grid) {
		return fmt.Errorf("published, but only %d of %d sites have a new forecast", successes, len(grid))
	}
	return nil
}

func command(args []string) error {
	if len(args) != 1 {
		return errors.New("expected grid, climatology, inputs, places, or refresh")
	}
	return run(context.Background(), args[0])
}

func main() { joblog.Main("stars-forecast", command) }
