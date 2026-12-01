package connector

import (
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
	got := env.Data.(outlookResult)
	if got.Climatology != "unknown" || got.Weather != "unknown" || len(got.Days) != 7 || len(got.Months) != 0 {
		t.Fatal(got)
	}
}
