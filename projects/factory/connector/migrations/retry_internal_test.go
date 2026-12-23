package migrations

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"
)

func TestApplyWithRetry(t *testing.T) {
	busy := errors.New("lock timeout")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, tc := range []struct {
		name            string
		failures, calls int
		want            error
	}{
		{"a busy minute", 2, 3, nil},
		{"a broken migration", 100, 6, busy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			err := applyWithRetry(context.Background(), log, time.Microsecond, func() error {
				if calls++; calls <= tc.failures {
					return busy
				}
				return nil
			})
			if calls != tc.calls || !errors.Is(err, tc.want) {
				t.Fatalf("%d calls, %v", calls, err)
			}
		})
	}
}
