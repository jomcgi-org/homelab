package main

import (
	"context"
	"errors"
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
				r = warnings.Region{Code: code}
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
	if err == nil || !strings.Contains(err.Error(), "he,dg") {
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
	if err := run(context.Background(), snapshot(), publication{client: rec, bucket: "b", key: "k"}, true); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("want the put error, got %v", err)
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
