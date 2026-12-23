package store

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
)

// AccessStore is optional and never participates in readiness. Nil until a
// fully validated snapshot loads; errors and 304s preserve the working copy.
type AccessStore struct {
	bucket, key, tag string
	interval         time.Duration
	get              Getter
	log              *slog.Logger
	cur              atomic.Pointer[walks.AccessSnapshot]
}

func NewAccess(bucket, key string, interval time.Duration, get Getter, log *slog.Logger) *AccessStore {
	return &AccessStore{bucket: bucket, key: key, interval: interval, get: get, log: log}
}
func (s *AccessStore) Current() *walks.AccessSnapshot { return s.cur.Load() }
func (s *AccessStore) Refresh(ctx context.Context) error {
	obj, err := s.get.Get(ctx, s.bucket, s.key, s.tag, maxSnapshotBytes)
	if err != nil {
		return err
	}
	if obj.NotModified && s.Current() != nil {
		return nil
	}
	var ds walks.AccessSnapshot
	if err := json.Unmarshal(obj.Body, &ds); err != nil {
		return err
	}
	// A version that this binary cannot read must not replace one that it can.
	if ds.Version != walks.AccessVersion {
		return fmt.Errorf("access schema_version %d, want %d", ds.Version, walks.AccessVersion)
	}
	if ds.Generated.IsZero() || ds.Generated.After(time.Now()) || ds.Walks == nil {
		return fmt.Errorf("invalid access snapshot")
	}
	if prev := s.Current(); prev != nil && ds.Generated.Before(prev.Generated) {
		return fmt.Errorf("regressive access snapshot")
	}
	s.tag = obj.ETag
	s.cur.Store(&ds)
	return nil
}

func (s *AccessStore) Run(ctx context.Context) {
	refresh := func() {
		rctx, cancel := context.WithTimeout(ctx, s.interval)
		defer cancel()
		if err := s.Refresh(rctx); err != nil {
			s.log.Warn("access snapshot unavailable; keeping previous", "err", err)
		}
	}
	refresh()
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			refresh()
		}
	}
}
