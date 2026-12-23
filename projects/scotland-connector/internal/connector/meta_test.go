package connector

import (
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/stars"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
)

// An answer that uses a snapshot without an age has no age.
func TestMetaDoesNotOverstateFreshness(t *testing.T) {
	now := time.Date(2026, 12, 23, 11, 0, 0, 0, time.UTC)
	old := now.Add(-30 * time.Hour)
	for name, tc := range map[string]struct {
		sky, walks time.Time
		want       string
	}{
		"both":     {now, old, "2026-12-22T05:00:00Z"},
		"reverse":  {old, now, "2026-12-22T05:00:00Z"},
		"no walks": {now, time.Time{}, ""},
		"no sky":   {time.Time{}, now, ""},
	} {
		got := (&Service{}).meta(&stars.Dataset{FetchedAt: tc.sky}, &walks.Dataset{FetchedAt: tc.walks}, now, nil).ForecastFetchedAt
		if (got == nil) != (tc.want == "") || got != nil && *got != tc.want {
			t.Errorf("%s: %v, want %q", name, got, tc.want)
		}
	}
}
