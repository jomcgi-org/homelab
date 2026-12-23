package connector_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/connector"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/fixture"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/stars"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
)

// Two answers to one question that share an ETag are equal, at any minute and
// in each state of the snapshots. Only generated_at may differ. The first
// nanosecond of an hour is an exception, because a walk can still start then.
func TestEqualETagsNameEqualAnswers(t *testing.T) {
	sky := func(version, fetched, hours string) *stars.Dataset {
		ds, err := stars.Parse([]byte(`{"fetched_at":"`+fetched+`","sites":[{"forecast_fetched_at":"`+fetched+`","id":"a","lat":57.2,"lon":-3.8,"clear_hours":[`+hours+`]}]}`), []byte(fixture.History), version)
		if err != nil {
			t.Fatal(err)
		}
		return ds
	}
	cloudy := sky("cloudy", "2026-10-19T14:05:00Z", "")
	// The hourly forecast of this one ends at 21:35 on the evening asked about.
	ending := sky("ending", "2026-10-17T21:35:00Z", `{"t":1792440000,"c":1,"d":true}`)
	noSky, noWalks := (*stars.Dataset)(nil), (*walks.Dataset)(nil)
	hills := hillSource{&walks.HillDataset{Version: "h1"}}

	type snapshots struct {
		sky   *stars.Dataset
		walks *walks.Dataset
		hills bool
	}
	states := []snapshots{
		{fixture.Dataset(), fixture.WalkDataset(), false},
		{fixture.Dataset(), fixture.WalkDataset(), true},
		{fixture.Dataset(), noWalks, false},
		{cloudy, fixture.WalkDataset(), false},
		{ending, fixture.WalkDataset(), false},
		{noSky, fixture.WalkDataset(), false},
	}
	plan := func(activities ...string) func(*connector.Service) (*connector.Envelope, error) {
		return func(svc *connector.Service) (*connector.Envelope, error) {
			return svc.Plan(connector.PlanParams{Lat: f(57.19), Lon: f(-3.83), Activities: activities})
		}
	}
	light := connector.LightParams{Lat: f(57.19), Lon: f(-3.83)}
	week := connector.LightParams{Lat: f(57.19), Lon: f(-3.83), From: s("2026-10-19"), To: s("2026-10-25")}
	for name, ask := range map[string]func(*connector.Service) (*connector.Envelope, error){
		"plan": plan(), "plan walk": plan("walk"), "plan stargaze": plan("stargaze"),
		"light":        func(svc *connector.Service) (*connector.Envelope, error) { return svc.Light(light) },
		"outlook":      func(svc *connector.Service) (*connector.Envelope, error) { return svc.Outlook(light) },
		"outlook week": func(svc *connector.Service) (*connector.Envelope, error) { return svc.Outlook(week) },
	} {
		t.Run(name, func(t *testing.T) {
			answers := map[string]string{}
			asked := map[string]time.Time{}
			for _, state := range states {
				// From the afternoon until the next morning, at least twice an hour.
				for now := fixture.Now; now.Before(fixture.Now.Add(20 * time.Hour)); now = now.Add(29*time.Minute + 7*time.Second) {
					svc := fixture.Service(false)
					svc.Data, svc.Walks, svc.Now = fixture.Source{DS: state.sky}, fixture.WalkSource{DS: state.walks}, func() time.Time { return now }
					if state.hills {
						svc.Hills = hills
					}
					env, err := ask(svc)
					if err != nil {
						continue // no dataset, so no answer and no validator
					}
					if env.NoStore || env.ETag == "" {
						t.Fatalf("no validator at %s", now)
					}
					env.Meta.GeneratedAt = ""
					body, err := json.Marshal(env)
					if err != nil {
						t.Fatal(err)
					}
					if other, ok := answers[env.ETag]; ok && other != string(body) {
						t.Fatalf("one ETag at %s and %s:\n%s", asked[env.ETag], now, firstDifference(other, string(body)))
					}
					answers[env.ETag], asked[env.ETag] = string(body), now
				}
			}
			if len(answers) < 20 {
				t.Fatalf("only %d answers", len(answers))
			}
		})
	}
}

// A plan reads the top of the hour, also after midnight UTC and at sunrise: it
// offers no hour that is over, and calls no finished night a remaining one.
func TestPlanOfANightUnderWay(t *testing.T) {
	last := ""
	for now := fixture.Now; now.Before(fixture.Now.Add(18 * time.Hour)); now = now.Add(10 * time.Minute) {
		svc := fixture.Service(true)
		svc.Now = func() time.Time { return now }
		env, err := svc.Plan(connector.PlanParams{Lat: f(57.19), Lon: f(-3.83), Activities: []string{"stargaze"}})
		if err != nil {
			t.Fatal(err)
		}
		day := env.Data.(connector.PlanResult).Days[0]
		if day.Date != "2026-10-19" {
			break // from 09:00 the plan starts with the next night
		}
		for _, o := range day.Stargazing {
			if until, err := time.Parse(time.RFC3339, *o.ClearUntil); err != nil || !until.After(now) {
				t.Fatalf("at %s: offered a night that is clear until %s", now, *o.ClearUntil)
			}
		}
		// The sun rises in the last minute before 08:00 BST.
		if over := !now.Before(time.Date(2026, 10, 20, 7, 0, 0, 0, time.UTC)); over && strings.Contains(day.StarNote, "remaining night") {
			t.Fatalf("at %s: %q", now, day.StarNote)
		}
		last = day.StarNote
	}
	if !strings.Contains(last, "Less than an hour of this night is left.") && !strings.Contains(last, "No sunset-to-sunrise interval remains") {
		t.Fatalf("at the end of the night: %q", last)
	}
}

// firstDifference is the text around the first byte in which a and b differ.
func firstDifference(a, b string) string {
	i := 0
	for i < min(len(a), len(b)) && a[i] == b[i] {
		i++
	}
	near := func(s string) string { return strings.ToValidUTF8(s[max(0, i-80):min(len(s), i+80)], "") }
	return near(a) + "\n" + near(b)
}
