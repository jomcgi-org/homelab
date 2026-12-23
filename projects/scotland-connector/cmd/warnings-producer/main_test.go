package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/warnings"
)

type recorder struct {
	bucket, key, cache string
	body               []byte
	err                error
}

func (r *recorder) Put(_ context.Context, bucket, key string, body []byte, cache string) error {
	r.bucket, r.key, r.body, r.cache = bucket, key, body, cache
	return r.err
}

func snapshot(failed ...string) *warnings.Snapshot {
	at := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	s := &warnings.Snapshot{Version: 1, CreatedAt: at.Add(time.Minute)}
	for _, code := range warnings.Regions {
		r := warnings.Region{Code: code, Complete: true, CheckedAt: at, Items: []warnings.Item{}}
		for _, f := range failed {
			if f == code {
				r = warnings.Region{Code: code, Failure: "HTTP 503"}
			}
		}
		s.Regions = append(s.Regions, r)
	}
	return s
}

func TestRunPublishesCompleteSnapshot(t *testing.T) {
	rec := &recorder{}
	if err := run(context.Background(), snapshot(), publication{client: rec, bucket: "weather-warnings", key: "warnings.json"}, true); err != nil {
		t.Fatal(err)
	}
	if rec.bucket != "weather-warnings" || rec.key != "warnings.json" || rec.cache != publishCache {
		t.Fatalf("put %s/%s cache %q", rec.bucket, rec.key, rec.cache)
	}
	if _, err := warnings.Parse(rec.body); err != nil {
		t.Fatalf("published body fails the reader contract: %v", err)
	}
}

func TestRunPublishesPartialSnapshotAndFails(t *testing.T) {
	rec := &recorder{}
	err := run(context.Background(), snapshot("he", "dg"), publication{client: rec, bucket: "b", key: "k"}, true)
	if err == nil || err.Error() != "incomplete regions he: HTTP 503; dg: HTTP 503" {
		t.Fatalf("want an incomplete-region error, got %v", err)
	}
	s, perr := warnings.Parse(rec.body)
	if perr != nil {
		t.Fatalf("partial body fails the reader contract: %v", perr)
	}
	for _, r := range s.Regions {
		if (r.Code == "he" || r.Code == "dg") == r.Complete {
			t.Fatalf("region %s complete=%v", r.Code, r.Complete)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The feed can change before somebody repeats a failed run by hand, so the
// log of the run must say what each region answered.
func TestFailedRunSaysWhy(t *testing.T) {
	answer := func(status int, body string, header ...string) func() (*http.Response, error) {
		return func() (*http.Response, error) {
			h := http.Header{}
			if len(header) == 2 {
				h.Set(header[0], header[1])
			}
			return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
	}
	causes := []struct {
		code, want string
		reply      func() (*http.Response, error)
	}{
		{"os", "HTTP 503", answer(503, "busy")},
		{"he", "deadline exceeded", func() (*http.Response, error) { return nil, context.DeadlineExceeded }},
		{"gr", `"category" in "item"`, answer(200, `<rss version="2.0"><channel><item><category>wind</category></item></channel></rss>`)},
		{"st", `Age "60"`, answer(200, "", "Age", "60")},
		{"ta", "HTTP 302", answer(302, "", "Location", "https://example.invalid/")},
		{"dg", "syntax error", answer(200, `<rss version="2.0"></`+strings.Repeat("a", 1<<17)+`>`)},
	}
	at := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	s := warnings.Collect(context.Background(), roundTrip(func(r *http.Request) (*http.Response, error) {
		for _, c := range causes {
			if strings.HasSuffix(r.URL.Path, "/"+c.code) {
				return c.reply()
			}
		}
		return nil, errors.New("unknown region")
	}), func() time.Time { return at })
	rec := &recorder{}
	err := run(context.Background(), s, publication{client: rec, bucket: "b", key: "k"}, true)
	if err == nil {
		t.Fatal("a run without one good region returned no error")
	}
	if len(err.Error()) > 2000 {
		t.Errorf("a feed put %d bytes in the log", len(err.Error()))
	}
	// Each cause stands after its own region and before the next one.
	rest := err.Error()
	for _, c := range causes {
		_, after, ok := strings.Cut(rest, c.code+": ")
		reason, _, _ := strings.Cut(after, "; ")
		if !ok || !strings.Contains(reason, c.want) {
			t.Errorf("region %s: got %q, want %q in %q", c.code, reason, c.want, err)
		}
		rest = after
	}
	// A connector refuses a document with a field that it does not know, so the
	// cause stays out of it.
	var doc struct {
		Regions []map[string]any `json:"regions"`
	}
	if err := json.Unmarshal(rec.body, &doc); err != nil || len(doc.Regions) != 6 {
		t.Fatalf("%d regions, %v", len(doc.Regions), err)
	}
	for _, r := range doc.Regions {
		for _, key := range []string{"code", "checked_at", "complete", "items"} {
			delete(r, key)
		}
		if len(r) != 0 {
			t.Errorf("the public document has new region fields: %v", r)
		}
	}
}

func TestFailureLogIsOneLineWithALevel(t *testing.T) {
	const want = `level=warn msg="incomplete regions he: unexpected \x1b[2J\nlevel=info"`
	if got := logLine(errors.New("incomplete regions he: unexpected \x1b[2J\nlevel=info")); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestRunRefusesInvalidSnapshot(t *testing.T) {
	rec := &recorder{}
	s := snapshot()
	s.Regions = s.Regions[:5]
	if err := run(context.Background(), s, publication{client: rec}, true); err == nil {
		t.Fatal("want a contract error")
	}
	if rec.body != nil {
		t.Fatal("an invalid snapshot reached storage")
	}
}

func TestRunReportsPutFailure(t *testing.T) {
	rec := &recorder{err: errors.New("denied")}
	err := run(context.Background(), snapshot("he"), publication{client: rec, bucket: "b", key: "k"}, true)
	if err == nil || err.Error() != "incomplete regions he: HTTP 503\npublish b/k: denied" {
		t.Fatalf("want the cause of the region and of the write, got %v", err)
	}
}

func TestPublicationFromEnv(t *testing.T) {
	env := map[string]string{
		"BUCKET":                "weather-warnings",
		"AWS_ENDPOINT_URL":      "http://garage.example.invalid:3900",
		"AWS_REGION":            "garage",
		"AWS_ACCESS_KEY_ID":     "id",
		"AWS_SECRET_ACCESS_KEY": "secret",
	}
	pub, err := publicationFromEnv(func(k string) string { return env[k] })
	if err != nil || pub.bucket != "weather-warnings" || pub.key != "warnings.json" {
		t.Fatalf("got %+v, %v", pub, err)
	}
	delete(env, "BUCKET")
	if _, err := publicationFromEnv(func(k string) string { return env[k] }); err == nil {
		t.Fatal("want an error without BUCKET")
	}
}
