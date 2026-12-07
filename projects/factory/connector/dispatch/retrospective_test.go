package dispatch

import (
	"testing"
	"time"
)

func TestConsecutiveDeliveryCutoffs(t *testing.T) {
	first := time.Date(2026, 12, 5, 0, 35, 0, 0, time.UTC)
	second := first.Add(24 * time.Hour)
	for _, tc := range []struct{ claim, want time.Time }{
		{first.Add(5 * time.Second), first},
		{second.Add(-time.Nanosecond), first},
		{second, second},
		{second.Add(20 * time.Second), second},
	} {
		if got := deliveryCutoff(tc.claim); !got.Equal(tc.want) {
			t.Errorf("cutoff(%s) = %s, want %s", tc.claim, got, tc.want)
		}
	}
}
