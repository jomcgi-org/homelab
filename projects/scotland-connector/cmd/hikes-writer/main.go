package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/camping"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/r2"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/warnregion"
)

type snapshot struct {
	Version   int        `json:"schema_version"`
	Generated time.Time  `json:"generated_at"`
	Fetched   *time.Time `json:"fetched_at"`
	Walks     []walk     `json:"walks"`
}
type manifest struct {
	Hills string `json:"hills,omitempty"`
	Walks string `json:"walks"`
}

var (
	client    = &http.Client{Timeout: 30 * time.Second}
	lockPath  = "/var/lock/hikes"
	pageDelay = 500 * time.Millisecond
)

// httpStatus is an answer other than 200.
type httpStatus int

func (status httpStatus) Error() string { return fmt.Sprintf("HTTP %d", int(status)) }

func fetch(url string, consume func(io.Reader) error) error {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "jomcgi.dev Hikes (https://github.com/jomcgi-org/homelab)")
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return httpStatus(res.StatusCode)
	}
	return consume(io.LimitReader(res.Body, 16<<20))
}

// seedPath matches the site's content-named copy of the walk snapshot. The
// site names it by the first 12 hex digits of its SHA-256.
var seedPath = regexp.MustCompile(`^/data/hikes/v/walks-([0-9a-f]{12})\.json$`)

// download reads one public HTTPS object of at most limit bytes.
func download(hc *http.Client, address string, limit int64) ([]byte, error) {
	req, err := http.NewRequest("GET", address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "jomcgi.dev Hikes (https://github.com/jomcgi-org/homelab)")
	res, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("%s: HTTP %d", address, res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err == nil && int64(len(body)) > limit {
		err = fmt.Errorf("%s: more than %d bytes", address, limit)
	}
	return body, err
}

// seed reads the last public generation from the copy that the jomcgi.dev site
// publishes. The site copies the bytes unchanged, so the hook needs no R2
// credential.
func seed(hc *http.Client, manifestURL string) (snapshot, error) {
	var data snapshot
	base, err := url.Parse(manifestURL)
	if err != nil {
		return data, err
	}
	if base.Scheme != "https" {
		return data, fmt.Errorf("seed %s: need an https URL", manifestURL)
	}
	body, err := download(hc, manifestURL, 64<<10)
	if err != nil {
		return data, err
	}
	var index struct {
		Files struct {
			Walks string `json:"walks"`
		} `json:"files"`
		Sources struct {
			Walks json.RawMessage `json:"walks"`
		} `json:"sources"`
	}
	if err = json.Unmarshal(body, &index); err != nil {
		return data, fmt.Errorf("seed %s: %w", manifestURL, err)
	}
	// A same-origin path only, so the walks file comes from the same site.
	name := seedPath.FindStringSubmatch(index.Files.Walks)
	if name == nil {
		return data, fmt.Errorf("seed %s: unexpected walks path %q", manifestURL, index.Files.Walks)
	}
	walksURL := base.ResolveReference(&url.URL{Path: index.Files.Walks}).String()
	payload, err := download(hc, walksURL, 128<<20)
	if err != nil {
		return data, err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(payload))
	if digest[:12] != name[1] {
		return data, fmt.Errorf("seed %s: digest mismatch, sha256 %s", walksURL, digest)
	}
	if err = json.Unmarshal(payload, &data); err != nil {
		return data, fmt.Errorf("seed %s: %w", walksURL, err)
	}
	if data.Version != 2 || len(data.Walks) == 0 {
		return data, fmt.Errorf("seed %s: need schema version 2 with walks, got version %d with %d walks", walksURL, data.Version, len(data.Walks))
	}
	log.Printf("seed %s: sha256 %s, %d walks, source %s", walksURL, digest, len(data.Walks), index.Sources.Walks)
	return data, nil
}

func run(mode string) error {
	ctx := context.Background()
	c, err := r2.New(os.Getenv("AWS_ENDPOINT_URL"), os.Getenv("AWS_REGION"), r2.Credentials{AccessKeyID: os.Getenv("AWS_ACCESS_KEY_ID"), SecretAccessKey: os.Getenv("AWS_SECRET_ACCESS_KEY")}, nil)
	if err != nil {
		return err
	}
	bucket := os.Getenv("BUCKET")
	if mode == "transport" {
		return publishTransport(ctx, c, bucket)
	}
	if mode == "bootstrap" {
		// Argo CD runs this hook on every sync. After the first generation
		// it stops here, without the lock, so a sync never waits on a writer.
		// With hills on, a generation without a hill index gets the index
		// without a wait for the monthly schedule.
		obj, err := c.Get(ctx, bucket, "latest.json", "", 4096)
		if err == nil {
			var m manifest
			if err := json.Unmarshal(obj.Body, &m); err != nil {
				return err
			}
			if m.Hills != "" || os.Getenv("HIKES_HILLS_ENABLED") != "true" {
				log.Print("bootstrap: a generation exists")
				return nil
			}
			log.Print("bootstrap: the generation has no hill index")
		} else if !errors.Is(err, r2.ErrNotFound) {
			return err
		}
	}
	// All writer pods mount the same local-path directory. Linux releases its
	// advisory lock when the process exits, including on pod termination.
	lock, err := os.Open(lockPath)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	var data snapshot
	var m manifest
	obj, err := c.Get(ctx, bucket, "latest.json", "", 4096)
	if err == nil {
		if err = json.Unmarshal(obj.Body, &m); err != nil {
			return err
		}
		payload, err := c.Get(ctx, bucket, m.Walks, "", 128<<20)
		if err != nil {
			return err
		}
		if m.Walks != fmt.Sprintf("walks-%x.json", sha256.Sum256(payload.Body)) {
			return fmt.Errorf("snapshot digest mismatch")
		}
		if err = json.Unmarshal(payload.Body, &data); err != nil {
			return err
		}
		if data.Version != 2 {
			return fmt.Errorf("unsupported version %d", data.Version)
		}
	} else if !errors.Is(err, r2.ErrNotFound) {
		return err
	} else if mode == "bootstrap" {
		// The seed has all the walks and their last forecasts, so a lost
		// bucket comes back without a crawl. The site can refuse one, and a
		// sync must not send it 2,000 requests.
		if data, err = seed(client, os.Getenv("SEED_URL")); err != nil {
			return err
		}
	} else if mode != "catalogue" {
		return err
	}
	// The scrape is the longest step, so it starts only after the state read.
	if mode == "catalogue" {
		routes, err := catalogue()
		if err != nil {
			return err
		}
		merge(&data, routes)
	}
	now := time.Now().UTC()
	switch mode {
	case "catalogue", "bootstrap":
		previous := m.Hills
		m.Hills = ""
		if os.Getenv("HIKES_HILLS_ENABLED") == "true" {
			key, err := publishHills(ctx, c, bucket)
			switch {
			case err == nil:
				m.Hills = key
			case previous != "" || mode == "bootstrap":
				// A failed download keeps the last index, so a new DoBIH
				// release cannot stop the walks. A bootstrap has no last
				// index, and the next sync tries again. The log agent keeps
				// the line for its level, because a hook that succeeds takes
				// its own log away.
				log.Printf("level=warn msg=%q", fmt.Sprintf("hills: %v; keeping %q", err, previous))
				m.Hills = previous
			default:
				return err
			}
		}
	case "refresh":
		restoreLost(&data)
		var successes atomic.Int64
		jobs := make(chan *walk)
		var workers sync.WaitGroup
		pace := time.NewTicker(60 * time.Millisecond)
		defer pace.Stop()
		for range 8 {
			workers.Go(func() {
				for w := range jobs {
					<-pace.C
					u := fmt.Sprintf("https://api.met.no/weatherapi/locationforecast/2.0/complete?lat=%.4f&lon=%.4f", w.Lat, w.Lon)
					if err := fetch(u, func(r io.Reader) error { return forecast(r, w, now) }); err != nil {
						log.Printf("walk %s: %v", w.ID, err)
					} else {
						successes.Add(1)
					}
				}
			})
		}
		for i := range data.Walks {
			jobs <- &data.Walks[i]
		}
		close(jobs)
		workers.Wait()
		if successes.Load() == 0 {
			return fmt.Errorf("no successful forecasts")
		}
		data.Fetched = &now
	case "prune":
	default:
		return fmt.Errorf("unknown mode %q", mode)
	}
	file, err := os.CreateTemp("", "walks-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	hash := sha256.New()
	if err = encode(io.MultiWriter(file, hash), data, now); err != nil {
		return err
	}
	size, err := file.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	digest := fmt.Sprintf("%x", hash.Sum(nil))
	key := "walks-" + digest + ".json"
	if err = c.PutReader(ctx, bucket, key, file, size, digest, "public, max-age=31536000, immutable"); err != nil {
		return err
	}
	m.Walks = key
	index, _ := json.Marshal(m)
	ledger, err := r2.New(os.Getenv("AWS_ENDPOINT_URL"), os.Getenv("AWS_REGION"), r2.Credentials{AccessKeyID: os.Getenv("STATE_AWS_ACCESS_KEY_ID"), SecretAccessKey: os.Getenv("STATE_AWS_SECRET_ACCESS_KEY")}, nil)
	if err != nil {
		return err
	}
	return c.PublishLatest(ctx, bucket, ledger, os.Getenv("STATE_BUCKET"), index)
}

// publishHills downloads DoBIH, writes the content-named hill index and
// returns its key.
func publishHills(ctx context.Context, c *r2.Client, bucket string) (string, error) {
	version := os.Getenv("HIKES_DOBIH_VERSION")
	csv, err := dobihCSV(client, os.Getenv("HIKES_DOBIH_URL"), os.Getenv("HIKES_DOBIH_SHA256"), version)
	if err != nil {
		return "", err
	}
	body, err := hillIndex(bytes.NewReader(csv), version)
	if err != nil {
		return "", err
	}
	key := fmt.Sprintf("hills-%x.json", sha256.Sum256(body))
	return key, c.Put(ctx, bucket, key, body, "public, max-age=31536000, immutable")
}

func encode(out io.Writer, data snapshot, now time.Time) error {
	sort.Slice(data.Walks, func(i, j int) bool { return data.Walks[i].ID < data.Walks[j].ID })
	buf := bufio.NewWriter(out)
	source, err := json.Marshal(warnregion.Source())
	if err != nil {
		return err
	}
	fmt.Fprintf(buf, `{"schema_version":2,"generated_at":%q,"warning_region_source":%s,"fetched_at":`, now.Format(time.RFC3339Nano), source)
	enc := json.NewEncoder(buf)
	if err := enc.Encode(data.Fetched); err != nil {
		return err
	}
	buf.WriteString(`,"walks":[`)
	for i, w := range data.Walks {
		cutoff := float64(now.Truncate(time.Hour).Unix())
		keep := w.Hours[:0]
		for _, h := range w.Hours {
			if h[0] != nil && *h[0] >= cutoff {
				keep = append(keep, h)
			}
		}
		if keep == nil {
			keep = make([][7]*float64, 0)
		}
		w.Hours = keep
		// Every write derives the region from the start point, so a seeded
		// or merged walk never keeps a stale one.
		w.Membership = camping.Lookup(w.Lat, w.Lon)
		w.WarningRegion = warnregion.Lookup(w.Lat, w.Lon)
		if i > 0 {
			buf.WriteByte(',')
		}
		if err := enc.Encode(w); err != nil {
			return err
		}
	}
	buf.WriteString("]}")
	return buf.Flush()
}

func main() {
	if len(os.Args) >= 2 && os.Args[1] == "sepa" {
		if err := sepa(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "roadworks" {
		if err := roadworks(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "ukv" {
		if err := ukv(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) != 2 {
		log.Fatal("expected bootstrap, catalogue, refresh, prune, roadworks, sepa, transport or ukv")
	}
	if err := run(os.Args[1]); err != nil {
		log.Fatal(err)
	}
}
