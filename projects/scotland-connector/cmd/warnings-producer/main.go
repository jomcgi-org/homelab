// Command warnings-producer emits one warnings.json document to stdout. Storage
// publication is deliberately staged outside the public connector and this job.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/warnings"
)

type fixtureDirectory string

func (dir fixtureDirectory) RoundTrip(req *http.Request) (*http.Response, error) {
	code := filepath.Base(req.URL.Path)
	f, err := os.Open(filepath.Join(string(dir), code+".xml"))
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Body: f}, nil
}

func main() {
	collect := flag.Bool("collect", false, "explicitly fetch the six public RSS feeds")
	fixtures := flag.String("fixtures", "", "read <region>.xml from a local directory")
	flag.Parse()
	if *collect == (*fixtures != "") {
		fmt.Fprintln(os.Stderr, "choose --fixtures DIR or --collect")
		os.Exit(2)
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
	body, e := json.Marshal(s)
	if e == nil && len(body) > warnings.MaxBytes {
		e = fmt.Errorf("warnings snapshot exceeds %d bytes", warnings.MaxBytes)
	}
	if e == nil {
		_, e = os.Stdout.Write(append(body, byte('\n')))
	}
	if e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
	// Partial collection is still a valid snapshot, visibly incomplete. The job
	// fails so a future publisher cannot mistake it for complete collection.
	for _, r := range s.Regions {
		if !r.Complete {
			fmt.Fprintln(os.Stderr, "incomplete region", r.Code)
			os.Exit(1)
		}
	}
}
