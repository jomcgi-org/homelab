package review

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/gob"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
)

// A saved ETag cache restored into a new process makes its first read of a
// path conditional: an unchanged PR answers 304 and costs no quota.
func TestETagSnapshotRestoresConditionalReads(t *testing.T) {
	const pr = `{"number":7,"state":"open","head":{"sha":"a"},"user":{"login":"joe"}}`
	var conditional int
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `W/"v1"` {
			conditional++
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `W/"v1"`)
		_, _ = w.Write([]byte(pr))
	}))
	defer gh.Close()
	ctx := context.Background()
	store := newMemObjects(time.Now)
	snap := &ETagSnapshot{store: store, now: time.Now}

	before := &github.ETagCache{}
	c := &github.Client{BaseURL: gh.URL, Tokens: reviewerTokens{}, ETags: before}
	if _, err := c.GetPullRequest(ctx, "example-org/homelab", 7); err != nil {
		t.Fatal(err)
	}
	if kept, err := snap.Save(ctx, before.Entries()); err != nil || kept != 1 {
		t.Fatalf("saved %d, %v", kept, err)
	}
	if _, ok := store.objects[etagSnapshotKey]; !ok {
		t.Fatalf("snapshot not under %s, which Prune keeps", etagSnapshotKey)
	}

	entries, err := snap.Load(ctx)
	if err != nil || !reflect.DeepEqual(entries, before.Entries()) {
		t.Fatalf("loaded %v, %v", entries, err)
	}
	after := &github.ETagCache{}
	if n := after.Restore(entries); n != 1 {
		t.Fatalf("restored %d", n)
	}
	var kinds []string
	c = &github.Client{
		BaseURL: gh.URL, Tokens: reviewerTokens{}, ETags: after,
		ObserveRequest: func(o github.RequestObservation) { kinds = append(kinds, o.Kind) },
	}
	got, err := c.GetPullRequest(ctx, "example-org/homelab", 7)
	if err != nil || got.HeadSHA != "a" {
		t.Fatalf("PR %+v, %v", got, err)
	}
	if conditional != 1 || !reflect.DeepEqual(kinds, []string{"not_modified"}) {
		t.Fatalf("first read after restore: %d conditional, kinds %v", conditional, kinds)
	}
}

// A snapshot over the limit keeps the most recently used entries; an
// unknown version or a missing snapshot restores nothing.
func TestETagSnapshotBoundsAndVersions(t *testing.T) {
	ctx := context.Background()
	store := newMemObjects(time.Now)
	snap := &ETagSnapshot{store: store, now: time.Now}
	if entries, err := snap.Load(ctx); err != nil || entries != nil {
		t.Fatalf("missing snapshot: %v, %v", entries, err)
	}

	// Random bodies do not compress: 16 of 1/8 the compressed limit each
	// cannot fit.
	var big []github.ETagEntry
	for i := range 16 {
		body := make([]byte, etagSnapshotLimit/8)
		_, _ = rand.Read(body)
		big = append(big, github.ETagEntry{Path: fmt.Sprintf("/p/%d", i), ETag: "e", Body: body})
	}
	kept, err := snap.Save(ctx, big)
	if err != nil || kept == 0 || kept >= len(big) {
		t.Fatalf("kept %d of %d, %v", kept, len(big), err)
	}
	entries, err := snap.Load(ctx)
	if err != nil || len(entries) != kept || entries[len(entries)-1].Path != "/p/15" {
		t.Fatalf("loaded %d, %v: the most recently used entries must stay", len(entries), err)
	}
	// One entry too large alone is dropped, and the good snapshot stays.
	huge := make([]byte, etagSnapshotBytes+1024)
	if kept, err := snap.Save(ctx, []github.ETagEntry{{Path: "/h", ETag: "e", Body: huge}}); err != nil || kept != 0 {
		t.Fatalf("huge entry kept %d, %v", kept, err)
	}
	if entries, err := snap.Load(ctx); err != nil || len(entries) != kept {
		t.Fatalf("an empty save replaced the snapshot: %d entries, %v", len(entries), err)
	}
	// Bodies that compress well are bounded before compression too, so a
	// restore cannot decode more than etagSnapshotBytes.
	var plain []github.ETagEntry
	for i := range 8 {
		plain = append(plain, github.ETagEntry{Path: fmt.Sprintf("/z/%d", i), ETag: "e", Body: make([]byte, etagSnapshotBytes/4)})
	}
	if kept, err := snap.Save(ctx, plain); err != nil || kept != 3 {
		t.Fatalf("kept %d of 8 quarter-limit bodies, %v; want the newest 3", kept, err)
	}
	if entries, err := snap.Load(ctx); err != nil || len(entries) != 3 || entries[2].Path != "/z/7" {
		t.Fatalf("loaded %d, %v", len(entries), err)
	}

	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_ = gob.NewEncoder(zw).Encode(etagSnapshot{Version: etagSnapshotVersion + 1, Entries: big[:1]})
	_ = zw.Close()
	if err := store.Put(ctx, etagSnapshotKey, buf.Bytes(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if entries, err := snap.Load(ctx); err != nil || entries != nil {
		t.Fatalf("other version: %v, %v", entries, err)
	}
	if err := store.Put(ctx, etagSnapshotKey, []byte("not gzip"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := snap.Load(ctx); err == nil {
		t.Fatal("a corrupt snapshot loaded")
	}
}
