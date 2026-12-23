package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"regexp"
	"sync/atomic"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/r2"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
)

var walkPayloadKey = regexp.MustCompile(`^walks-[0-9a-f]{64}\.json$`)

var hillPayloadKey = regexp.MustCompile(`^hills-[0-9a-f]{64}\.json$`)

// WalkStore keeps the walk snapshot in memory. It is optional: readiness
// depends only on the stars Store, so a missing or broken walks.json takes
// out walk answers alone, and the last good copy keeps serving.
type WalkStore struct {
	bucket, key string
	// manifest makes key a manifest that names one content-addressed
	// snapshot beside it.
	manifest     bool
	includeHills bool
	interval     time.Duration
	get          Getter
	log          *slog.Logger
	cur          atomic.Pointer[walks.Dataset]
	tag          string
	hills        *walks.HillDataset // the last good index
}

// NewWalks builds an empty walk store that reads the snapshot at key.
func NewWalks(bucket, key string, interval time.Duration, get Getter, log *slog.Logger) *WalkStore {
	return &WalkStore{bucket: bucket, key: key, interval: interval, get: get, log: log}
}

// NewWalksManifest builds an empty walk store that reads the manifest at
// manifestKey and resolves the snapshot it names under the manifest prefix.
func NewWalksManifest(bucket, manifestKey string, includeHills bool, interval time.Duration, get Getter, log *slog.Logger) *WalkStore {
	return &WalkStore{bucket: bucket, key: manifestKey, manifest: true, includeHills: includeHills, interval: interval, get: get, log: log}
}

// Current returns the live walk dataset, or nil before the first load.
func (s *WalkStore) Current() *walks.Dataset { return s.cur.Load() }

// Refresh does one conditional fetch and swaps in a new dataset if it parses.
func (s *WalkStore) Refresh(ctx context.Context) error {
	limit := int64(maxSnapshotBytes)
	if s.manifest {
		limit = maxManifestBytes
	}
	obj, err := s.get.Get(ctx, s.bucket, s.key, s.tag, limit)
	if err != nil {
		return err
	}
	if obj.NotModified && s.cur.Load() != nil {
		return nil
	}
	tag := obj.ETag
	var hillKey string
	if s.manifest {
		var manifest struct{ Walks, Hills string }
		if err := json.Unmarshal(obj.Body, &manifest); err != nil {
			return fmt.Errorf("parse walk manifest: %w", err)
		}
		if s.includeHills {
			hillKey = manifest.Hills
		}
		if hillKey != "" && !hillPayloadKey.MatchString(hillKey) {
			return fmt.Errorf("invalid hill manifest key")
		}
		if !walkPayloadKey.MatchString(manifest.Walks) {
			return fmt.Errorf("invalid walk manifest key")
		}
		obj, err = s.get.Get(ctx, s.bucket, path.Join(path.Dir(s.key), manifest.Walks), "", maxSnapshotBytes)
		if err != nil {
			return err
		}
		if fmt.Sprintf("walks-%x.json", sha256.Sum256(obj.Body)) != manifest.Walks {
			return fmt.Errorf("walk snapshot digest mismatch")
		}
	}
	ds, err := walks.Parse(obj.Body, obj.ETag)
	if err != nil {
		return err
	}
	if hillKey != "" {
		// The forecast does not wait for the hills: the walks keep the last good
		// index, and without the tag the next refresh reads both again.
		var index *walks.HillDataset
		if index, err = s.hillIndex(ctx, hillKey); err == nil {
			s.hills = index
		}
		ds = ds.WithHills(s.hills)
	}
	if err == nil {
		s.tag = tag
	}
	s.cur.Store(ds)
	s.log.Info("walk snapshot loaded", "walks", len(ds.Walks), "version", ds.Version, "fetched_at", ds.FetchedAt)
	return err
}

// hillIndex reads the hill index that a manifest names beside its walks.
func (s *WalkStore) hillIndex(ctx context.Context, key string) (*walks.HillDataset, error) {
	obj, err := s.get.Get(ctx, s.bucket, path.Join(path.Dir(s.key), key), "", maxSnapshotBytes)
	if err != nil {
		return nil, fmt.Errorf("hill index: %w", err)
	}
	if fmt.Sprintf("hills-%x.json", sha256.Sum256(obj.Body)) != key {
		return nil, fmt.Errorf("hill index: digest mismatch")
	}
	return walks.ParseHills(obj.Body, key)
}

// Run loads once, then refreshes every interval until ctx ends.
func (s *WalkStore) Run(ctx context.Context) {
	s.refreshLogged(ctx)
	t := time.NewTicker(s.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.refreshLogged(ctx)
		}
	}
}

func (s *WalkStore) refreshLogged(ctx context.Context) {
	rctx, cancel := context.WithTimeout(ctx, s.interval)
	defer cancel()
	err := s.Refresh(rctx)
	switch {
	case err == nil:
	case errors.Is(err, r2.ErrNotFound) && s.cur.Load() == nil:
		// Expected until the hikes writer first publishes a walk snapshot.
		s.log.Info("walk snapshot not published yet", "key", s.key)
	default:
		s.log.Warn("walk snapshot refresh failed; serving previous", "err", err)
	}
}
