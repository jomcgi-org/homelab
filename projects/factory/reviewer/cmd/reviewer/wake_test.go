package main

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/lib/pq"
)

func TestCheckpointWakeReplayAndReconcile(t *testing.T) {
	var latest, checkpoint int64
	run := func(t *testing.T, steps []string, wantScans int) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		wake := make(chan *pq.Notification, 1)
		timer := make(chan time.Time, 1)
		passes, scans := 0, 0
		_ = consume(ctx, nil, wake, timer, func(context.Context) (int64, error) {
			version := latest
			if version <= checkpoint {
				version = 0
			}
			if passes == len(steps) {
				cancel()
			} else {
				switch steps[passes] {
				case "fact":
					latest++
					wake <- nil
				case "duplicate":
					wake <- nil
				case "missed":
					timer <- time.Now()
				}
			}
			passes++
			return version, nil
		}, func(_ context.Context, version int64) error {
			checkpoint = version
			return nil
		}, func() bool { scans++; return true }, slog.Default())
		if scans != wantScans || checkpoint != latest {
			t.Fatalf("scans=%d want=%d checkpoint=%d latest=%d", scans, wantScans, checkpoint, latest)
		}
	}
	run(t, []string{"fact", "duplicate", "missed"}, 3)
	latest++ // A committed change while the reviewer was stopped.
	run(t, []string{"duplicate"}, 1)
}
