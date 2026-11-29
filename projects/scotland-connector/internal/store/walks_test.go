package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/r2"
)

const walksV1 = `{"schema_version":1,"fetched_at":"2026-10-20T12:20:00+00:00","walks":[{"id":"a","name":"A","url":"https://www.walkhighlands.co.uk/a.shtml","lat":57,"lon":-4,"distance_km":5,"ascent_m":200,"duration_h":2,"hours":[]}]}`

func TestWalkStoreKeepsLastGoodSnapshot(t *testing.T) {
	f := &fakeR2{calls: map[string]int{}, objects: map[string]r2.Object{
		"walks.json": {Body: []byte(walksV1), ETag: `"w1"`},
	}}
	s := NewWalks("stars", "walks.json", time.Minute, f, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx := context.Background()
	if s.Current() != nil {
		t.Fatal("loaded before refresh")
	}
	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	first := s.Current()
	if first == nil || len(first.Walks) != 1 || first.Version != `"w1"` {
		t.Fatalf("first = %+v", first)
	}
	// Unchanged: a 304 keeps the same dataset.
	if err := s.Refresh(ctx); err != nil || s.Current() != first {
		t.Fatalf("304 refresh err=%v swapped=%v", err, s.Current() != first)
	}
	// A broken upload is refused and the previous copy keeps serving.
	f.objects["walks.json"] = r2.Object{Body: []byte(`{"schema_version":1,"walks":[]}`), ETag: `"w2"`}
	if err := s.Refresh(ctx); err == nil || s.Current() != first {
		t.Fatalf("bad upload err=%v swapped=%v", err, s.Current() != first)
	}
	// An R2 outage keeps it too.
	f.objects["walks.json"] = r2.Object{Body: []byte(strings.Replace(walksV1, `"id":"a"`, `"id":"a","forecast_fetched_at":"invalid"`, 1)), ETag: `"w3"`}
	if err := s.Refresh(ctx); err == nil || s.Current() != first {
		t.Fatalf("bad entity timestamp err=%v swapped=%v", err, s.Current() != first)
	}
	f.fail = fmt.Errorf("%w: stars/walks.json", r2.ErrNotFound)
	if err := s.Refresh(ctx); !errors.Is(err, r2.ErrNotFound) || s.Current() != first {
		t.Fatalf("outage err=%v", err)
	}
}

func TestWalkManifestResolvesPayloadUnderItsPrefix(t *testing.T) {
	name := fmt.Sprintf("walks-%x.json", sha256.Sum256([]byte(walksV1)))
	f := &fakeR2{calls: map[string]int{}, tags: map[string]string{}, buckets: map[string]string{}, objects: map[string]r2.Object{
		"hikes/latest.json": {Body: []byte(fmt.Sprintf(`{"walks":%q}`, name)), ETag: "m1"},
		"hikes/" + name:     {Body: []byte(walksV1), ETag: "w1"},
		// A hub object at the bucket root must never be read in manifest mode.
		name: {Body: []byte(`{"schema_version":1,"walks":[]}`), ETag: "root"},
	}}
	s := NewWalksManifest("factory-public", "hikes/latest.json", time.Minute, f, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx := context.Background()
	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	first := s.Current()
	if first == nil || len(first.Walks) != 1 || first.Version != "w1" {
		t.Fatalf("first = %+v", first)
	}
	if f.calls[name] != 0 || f.buckets["hikes/"+name] != "factory-public" || f.buckets["hikes/latest.json"] != "factory-public" {
		t.Fatalf("calls = %v buckets = %v", f.calls, f.buckets)
	}
	// An unchanged manifest is one conditional GET and no payload read.
	if err := s.Refresh(ctx); err != nil || s.Current() != first {
		t.Fatalf("304 refresh err=%v swapped=%v", err, s.Current() != first)
	}
	if f.tags["hikes/latest.json"] != "m1" || f.calls["hikes/"+name] != 1 {
		t.Fatalf("tags = %v calls = %v", f.tags, f.calls)
	}
	// A manifest that names a missing generation keeps the current one.
	next := fmt.Sprintf("walks-%064d.json", 0)
	f.objects["hikes/latest.json"] = r2.Object{Body: []byte(fmt.Sprintf(`{"walks":%q}`, next)), ETag: "m2"}
	if err := s.Refresh(ctx); !errors.Is(err, r2.ErrNotFound) || s.Current() != first || s.tag != "m1" {
		t.Fatalf("incomplete generation err=%v swapped=%v tag=%s", err, s.Current() != first, s.tag)
	}
	// A payload that does not match its digest is refused.
	f.objects["hikes/"+next] = r2.Object{Body: []byte(walksV1), ETag: "w2"}
	if err := s.Refresh(ctx); err == nil || !strings.Contains(err.Error(), "digest mismatch") || s.Current() != first {
		t.Fatalf("digest mismatch err=%v swapped=%v", err, s.Current() != first)
	}
	// A key that leaves the prefix is refused before any read.
	for _, bad := range []string{"../" + name, "hikes/" + name, "stars/" + name, ""} {
		f.objects["hikes/latest.json"] = r2.Object{Body: []byte(fmt.Sprintf(`{"walks":%q}`, bad)), ETag: "m3" + bad}
		if err := s.Refresh(ctx); err == nil || !strings.Contains(err.Error(), "invalid walk manifest key") || s.Current() != first {
			t.Fatalf("key %q err=%v", bad, err)
		}
	}
}
