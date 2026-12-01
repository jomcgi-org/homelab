package store

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/r2"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/summits"
)

type summitGetter struct {
	etag      string
	calls     int
	body      []byte
	fail      bool
	unchanged bool
}

func (g *summitGetter) Get(_ context.Context, bucket, key, tag string, max int64) (r2.Object, error) {
	g.calls++
	if bucket != "stars" || key != "summits.json" || max != summits.MaxBytes {
		panic("wrong snapshot read")
	}
	if g.fail {
		return r2.Object{}, r2.ErrNotFound
	}
	return r2.Object{Body: g.body, ETag: g.etag, NotModified: g.unchanged}, nil
}

func TestSummitStoreDisabledAndLastGood(t *testing.T) {
	body, e := os.ReadFile("../summits/testdata/summits.json")
	if e != nil {
		t.Fatal(e)
	}
	fixture := string(body)
	live := strings.NewReplacer(`"fixture": true`, `"fixture": false`, `"kind": "summit"`, `"kind": "walk_start"`, "2026-10-20", "2020-10-20").Replace(fixture)
	get := &summitGetter{body: []byte(live), etag: "first"}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	off := NewSummits(false, "stars", "summits.json", time.Minute, get, log)
	if e = off.Refresh(context.Background()); e != nil {
		t.Fatal(e)
	}
	off.Run(context.Background())
	if get.calls != 0 || off.Current() != nil {
		t.Fatal("disabled store performed I/O")
	}
	on := NewSummits(true, "stars", "summits.json", time.Minute, get, log)
	get.unchanged = true
	if e = on.Refresh(context.Background()); e == nil {
		t.Fatal("304 without body")
	}
	get.unchanged = false
	if e = on.Refresh(context.Background()); e != nil {
		t.Fatal(e)
	}
	first := on.Current()
	get.etag = "replacement"
	for _, bad := range []string{
		strings.ReplaceAll(fixture, "2026-10-20", "2020-10-20"),
		strings.ReplaceAll(live, "2020-10-20", "2999-10-20"),
		"{",
		strings.Replace(live, "07:00:00Z", "06:00:00Z", 1),
		strings.Replace(live, "06:00:00Z", "05:00:00Z", 1),
	} {
		get.body = []byte(bad)
		if e = on.Refresh(context.Background()); e == nil || on.Current() != first || on.tag != "first" {
			t.Fatal("bad replacement accepted", e)
		}
	}
	get.fail = true
	if e = on.Refresh(context.Background()); e == nil || on.Current() != first {
		t.Fatal("outage changed data")
	}
	get.fail = false
	get.unchanged = true
	if e = on.Refresh(context.Background()); e != nil || on.Current() != first {
		t.Fatal("304 changed data", e)
	}
}
