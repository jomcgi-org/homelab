// Command warnings-producer emits one warnings.json document to stdout. With
// --publish it also writes the validated document to an S3 bucket (the
// factory's Garage bucket that factory-public mirrors to R2). The public
// connector never writes it.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/r2"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/warnings"
)

// publishCache is the Cache-Control of the stored object. The factory-public
// mirror sets its own short cache on the R2 copy.
const publishCache = "no-cache"

type fixtureDirectory string

func (dir fixtureDirectory) RoundTrip(req *http.Request) (*http.Response, error) {
	code := filepath.Base(req.URL.Path)
	f, err := os.Open(filepath.Join(string(dir), code+".xml"))
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Body: f}, nil
}

// putter is the one storage call publish needs.
type putter interface {
	Put(ctx context.Context, bucket, key string, body []byte, cache string) error
}

// publication is where --publish writes, read from the environment of the
// Garage key Secret.
type publication struct {
	client putter
	bucket string
	key    string
}

func publicationFromEnv(getenv func(string) string) (publication, error) {
	get := func(k string) string { return strings.TrimSpace(getenv(k)) }
	bucket, key := get("BUCKET"), get("WARNINGS_KEY")
	if key == "" {
		key = "warnings.json"
	}
	if bucket == "" || get("AWS_ENDPOINT_URL") == "" {
		return publication{}, errors.New("--publish needs BUCKET and AWS_ENDPOINT_URL")
	}
	client, err := r2.New(get("AWS_ENDPOINT_URL"), get("AWS_REGION"), r2.Credentials{
		AccessKeyID:     get("AWS_ACCESS_KEY_ID"),
		SecretAccessKey: get("AWS_SECRET_ACCESS_KEY"),
	}, &http.Client{Timeout: 10 * time.Second})
	if err != nil {
		return publication{}, err
	}
	return publication{client: client, bucket: bucket, key: key}, nil
}

// encode returns the snapshot bytes after the reader's own contract check, so
// the producer never stores a document the connector would refuse.
func encode(s *warnings.Snapshot) ([]byte, error) {
	body, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	if len(body) > warnings.MaxBytes {
		return nil, fmt.Errorf("warnings snapshot exceeds %d bytes", warnings.MaxBytes)
	}
	if _, err := warnings.Parse(body); err != nil {
		return nil, fmt.Errorf("snapshot fails the reader contract: %w", err)
	}
	return body, nil
}

// incomplete names the regions that a run did not observe, each with its cause.
func incomplete(s *warnings.Snapshot) []string {
	var out []string
	for _, r := range s.Regions {
		if !r.Complete {
			out = append(out, r.Code+": "+r.Failure)
		}
	}
	return out
}

// logLine is one line of the failure log. The cluster's log agent drops a line
// without a level. The quotes keep control characters of a feed out of the log.
func logLine(err error) string { return fmt.Sprintf("level=warn msg=%q", err.Error()) }

func main() {
	collect := flag.Bool("collect", false, "explicitly fetch the six public RSS feeds")
	fixtures := flag.String("fixtures", "", "read <region>.xml from a local directory")
	publish := flag.Bool("publish", false, "also write the snapshot to BUCKET/WARNINGS_KEY (needs --collect)")
	flag.Parse()
	if *collect == (*fixtures != "") {
		fmt.Fprintln(os.Stderr, "choose --fixtures DIR or --collect")
		os.Exit(2)
	}
	if *publish && !*collect {
		fmt.Fprintln(os.Stderr, "--publish needs --collect")
		os.Exit(2)
	}
	var pub publication
	if *publish {
		var err error
		if pub, err = publicationFromEnv(os.Getenv); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
	defer cancel()
	var transport http.RoundTripper
	now := time.Now
	if *fixtures != "" {
		transport = fixtureDirectory(*fixtures)
		clock := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
		now = func() time.Time { clock = clock.Add(time.Second); return clock }
	}
	s := warnings.Collect(ctx, transport, now)
	if err := run(ctx, s, pub, *publish); err != nil {
		fmt.Fprintln(os.Stderr, logLine(err))
		os.Exit(1)
	}
}

// run writes the snapshot to stdout and, when asked, to storage. A partial
// collection is still a valid snapshot: its failed regions carry no source
// clock, so the reader reports them as unknown, and the other regions stay
// fresh. The run still fails, so a partial run never looks like a complete one.
func run(ctx context.Context, s *warnings.Snapshot, pub publication, publish bool) error {
	body, err := encode(s)
	if err != nil {
		return err
	}
	if _, err := os.Stdout.Write(append(body, '\n')); err != nil {
		return err
	}
	// A failed write must not hide why a region failed.
	var failed []error
	if missing := incomplete(s); len(missing) > 0 {
		failed = append(failed, fmt.Errorf("incomplete regions %s", strings.Join(missing, "; ")))
	}
	if publish {
		if err := pub.client.Put(ctx, pub.bucket, pub.key, body, publishCache); err != nil {
			failed = append(failed, fmt.Errorf("publish %s/%s: %w", pub.bucket, pub.key, err))
		} else {
			fmt.Fprintf(os.Stderr, "published %s/%s (%d bytes)\n", pub.bucket, pub.key, len(body))
		}
	}
	return errors.Join(failed...)
}
