package walks

import (
	"testing"
	"time"
)

func TestBusClock(t *testing.T) {
	for clock, want := range map[string]time.Duration{
		"00:00:00":  0,
		"9:15:00":   9*time.Hour + 15*time.Minute,
		"07:47:42":  7*time.Hour + 47*time.Minute + 42*time.Second,
		"24:07:00":  24*time.Hour + 7*time.Minute,
		"47:59:59":  48*time.Hour - time.Second,
		"":          -1,
		"08:00":     -1,
		"+8:00:00":  -1,
		"-1:00:00":  -1,
		"19:60:00":  -1,
		"19:00:60":  -1,
		"256:00:00": -1,
	} {
		if got, ok := BusClock(clock); ok != (want >= 0) || ok && got != want {
			t.Errorf("BusClock(%q) = %s, %v, want %s", clock, got, ok, want)
		}
	}
}
