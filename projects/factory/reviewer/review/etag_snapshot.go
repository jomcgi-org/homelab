package review

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
)

// etagSnapshotKey holds the reviewer's GitHub ETag cache in the goal audit
// bucket. Prune keeps every key under state/.
const etagSnapshotKey = "state/github-etags.gob.gz"

// etagSnapshotVersion changes when the stored format changes; a snapshot of
// another version is ignored.
const etagSnapshotVersion = 1

// etagSnapshotLimit leaves room under maxObject for the compressed snapshot.
const etagSnapshotLimit = maxObject * 3 / 4

type etagSnapshot struct {
	Version int
	Entries []github.ETagEntry
}

// ETagSnapshot keeps the reviewer's GitHub ETag cache across restarts
// (HOME-1411). On 2026-12-03 a restart read about 700 GitHub paths cold,
// each at one REST point. With the cache restored, each first read is
// conditional, and an unchanged resource answers 304 at no cost.
type ETagSnapshot struct {
	store objectStore
	now   func() time.Time
}

// OpenBucketETagSnapshot uses the goal audit bucket whose key is mounted at dir.
func OpenBucketETagSnapshot(dir string) *ETagSnapshot {
	return &ETagSnapshot{store: newS3Client(S3Credentials(dir)), now: time.Now}
}

// Load reads the stored entries. A missing snapshot or one of another
// version gives none.
func (s *ETagSnapshot) Load(ctx context.Context) ([]github.ETagEntry, error) {
	data, err := s.store.Get(ctx, etagSnapshotKey)
	if errors.Is(err, errObjectNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("etag snapshot: %w", err)
	}
	var snap etagSnapshot
	if err := gob.NewDecoder(io.LimitReader(zr, 8*maxObject)).Decode(&snap); err != nil {
		return nil, fmt.Errorf("etag snapshot: %w", err)
	}
	if snap.Version != etagSnapshotVersion {
		return nil, nil
	}
	return snap.Entries, nil
}

// Save stores entries, least recently used first. When the compressed
// snapshot is too large, it drops the older half until it fits, and
// reports how many entries it kept.
func (s *ETagSnapshot) Save(ctx context.Context, entries []github.ETagEntry) (int, error) {
	for {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		if err := gob.NewEncoder(zw).Encode(etagSnapshot{Version: etagSnapshotVersion, Entries: entries}); err != nil {
			return 0, err
		}
		if err := zw.Close(); err != nil {
			return 0, err
		}
		if buf.Len() > etagSnapshotLimit && len(entries) > 0 {
			entries = entries[(len(entries)+1)/2:] // An entry too large alone is dropped too.
			continue
		}
		return len(entries), s.store.Put(ctx, etagSnapshotKey, buf.Bytes(), s.now())
	}
}
