package connector

import (
	"reflect"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/stars"
)

func TestOutlookMonthRankings(t *testing.T) {
	site := stars.Site{}
	site.ClimateDark[0], site.ClimateClear[0] = 300, 120
	site.ClimateDark[5], site.ClimateClear[5] = 200, 180
	var result outlookResult
	from := time.Date(2028, 1, 1, 0, 0, 0, 0, lightLondon)
	result.rankMonths(&site, from, from.AddDate(0, 6, -1))
	if len(result.Rate) != 1 || result.Rate[0] != 1 || result.Absolute[0] != 6 || *result.Months[5].Share != 0.9 {
		t.Fatal(result)
	}
}

func TestOutlookWithoutSnapshot(t *testing.T) {
	svc := Service{Now: time.Now}
	lat, lon := 57., -4.
	from, to := "2028-01-01", "2029-01-01"
	p := LightParams{Lat: &lat, Lon: &lon, From: &from, To: &to}
	if _, err := svc.Outlook(p); err == nil {
		t.Fatal("accepted more than a year")
	}
	to = "2028-01-07"
	env, err := svc.Outlook(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range env.Meta.Sources {
		if source.Attribution == "" || source.License == "" {
			t.Errorf("incomplete credit for %q: attribution=%q license=%q", source.Name, source.Attribution, source.License)
		}
	}
	got := env.Data.(outlookResult)
	if got.Climatology != "unknown" || got.Weather != "unknown" || len(got.Days) != 7 || len(got.Months) != 0 {
		t.Fatal(got)
	}
}

func TestOutlookCalendarBounds(t *testing.T) {
	svc := Service{Now: time.Now}
	lat, lon := 57.0, -4.0
	for _, tc := range []struct {
		from, to string
		valid    bool
	}{
		{"9999-12-01", "", false},
		{"9999-12-31", "9999-12-31", false},
		{"9999-12-30", "9999-12-30", true},
		{"9999-01-01", "", true},
		{"0000-01-01", "", false},
		{"2028-01-01", " ", true},
		{" 2028-01-01", "2028-01-07 ", true},
		{"tomorrow", "", false},
	} {
		_, err := svc.Outlook(LightParams{Lat: &lat, Lon: &lon, From: &tc.from, To: &tc.to})
		if (err == nil) != tc.valid {
			t.Errorf("from %s to %q: %v", tc.from, tc.to, err)
		}
	}
	// A blank date is an absent one, as in plan and light.
	blank := ""
	want, _ := svc.Outlook(LightParams{Lat: &lat, Lon: &lon})
	got, err := svc.Outlook(LightParams{Lat: &lat, Lon: &lon, From: &blank, To: &blank})
	if err != nil || !reflect.DeepEqual(got.Data, want.Data) {
		t.Errorf("blank dates: %v", err)
	}
}
