package connector_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/connector"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/fixture"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/verdict"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
)

const noHill = "No hill that matches the filters is known for this walk."

type hillSource struct{ ds *walks.HillDataset }

func (h hillSource) Current() *walks.HillDataset { return h.ds }

func hillService(t *testing.T, explicit bool) *connector.Service {
	t.Helper()
	now := time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC)
	var hours [][]any
	for hour := 5; hour < 20; hour++ {
		hours = append(hours, []any{now.Add(time.Duration(hour) * time.Hour).Unix(), 12, 0, 10, 20, 0, 0})
	}
	row := map[string]any{"id": "ben", "name": "Ben Nevis via the mountain track", "url": "https://www.walkhighlands.co.uk/fortwilliam/ben-nevis.shtml", "lat": 56.8108, "lon": -5.076, "distance_km": 17, "ascent_m": 1350, "duration_h": 9, "hours": hours}
	if explicit {
		row["summit_names"] = []string{"Ben Nevis"}
	}
	row["forecast_fetched_at"] = now.Format(time.RFC3339)
	body, _ := json.Marshal(map[string]any{"schema_version": 2, "fetched_at": now.Format(time.RFC3339), "walks": []any{row}})
	wd, err := walks.Parse(body, "w1")
	if err != nil {
		t.Fatal(err)
	}
	svc := fixture.Service(true)
	svc.Now = func() time.Time { return now }
	svc.Walks = fixture.WalkSource{DS: wd}
	svc.Hills = hillSource{&walks.HillDataset{Version: "h1", Source: walks.HillSource{Name: "DoBIH", Version: "18.6", Attribution: "The Database of British and Irish Hills v18.6", License: walks.HillLicense, URL: walks.HillSourceURL, Modifications: "Filtered to Scotland; joined to walks."}, Hills: []walks.Hill{
		{Number: 1, Name: "Ben Nevis", Classes: []string{"Munro"}, Lat: 56.79685, Lon: -5.00351, HeightM: 1345},
		{Number: 9, Name: "Slioch", Classes: []string{"Munro"}, Lat: 57.66592, Lon: -5.34786, HeightM: 981}, // far from the walk
	}}}
	return svc
}

func TestHillFiltersRequireWalkActivity(t *testing.T) {
	for _, filter := range []connector.HillFilter{{HillClass: "Munro"}, {HillName: "Ben Nevis"}, {HillClass: "Munro", HillName: "Ben Nevis"}} {
		t.Run(fmt.Sprintf("%s/%s", filter.HillClass, filter.HillName), func(t *testing.T) {
			svc := hillService(t, true)
			pp := connector.PlanParams{Lat: f(56.82), Lon: f(-5.1), From: s("2026-06-20"), To: s("2026-06-20"), Activities: []string{"stargaze"}, WalkFilter: connector.WalkFilter{HillFilter: filter}}
			cp := connector.CheckParams{Items: []connector.CheckItem{{Activity: "stargaze", Date: "2026-06-20", Lat: f(56.82), Lon: f(-5.1)}}, HillFilter: filter}
			for name, call := range map[string]func() (*connector.Envelope, error){
				"plan":  func() (*connector.Envelope, error) { return svc.Plan(pp) },
				"check": func() (*connector.Envelope, error) { return svc.Check(cp) },
			} {
				t.Run(name, func(t *testing.T) {
					_, err := call()
					var param *connector.ParamError
					if !errors.As(err, &param) || !strings.Contains(param.Message, "walk") || errors.Is(err, connector.ErrUnavailable) {
						t.Fatalf("expected a non-retryable walk-activity parameter error, got %v", err)
					}
					want := "hill_name"
					if filter.HillClass != "" {
						want = "hill_class"
					}
					if param.Param != want {
						t.Fatalf("error parameter %q, want %q", param.Param, want)
					}
				})
			}
		})
	}
}

func TestHillPlanAndCheck(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		svc := hillService(t, explicit)
		filter := connector.HillFilter{HillClass: "Munro", HillName: "ben nevis"}
		pp := connector.PlanParams{Lat: f(56.82), Lon: f(-5.1), From: s("2026-06-20"), To: s("2026-06-20"), Activities: []string{"walk"}, WalkFilter: connector.WalkFilter{HillFilter: filter}}
		cp := connector.CheckParams{Items: []connector.CheckItem{{Activity: "walk", Date: "2026-06-20", WalkID: "ben"}}, HillFilter: filter}
		p, err := svc.Plan(pp)
		if err != nil {
			t.Fatal(err)
		}
		opts := p.Data.(connector.PlanResult).Days[0].Walks
		if len(opts) != 1 || opts[0].Verdict != verdict.Go {
			t.Fatalf("plan: %+v", p.Data)
		}
		svc.Hills.Current().Version = "h2"
		newPlan, err := svc.Plan(pp)
		if err != nil || newPlan.ETag == p.ETag {
			t.Fatal("hill replacement did not invalidate plan", err)
		}
		c, err := svc.Check(cp)
		if err != nil {
			t.Fatal(err)
		}
		checked := c.Data.(connector.CheckResult).Items[0]
		if checked.Walk == nil || checked.Verdict != verdict.Go {
			t.Fatalf("check: %+v", checked)
		}
		for _, env := range []*connector.Envelope{p, c} {
			body, _ := json.Marshal(env.Data)
			if !strings.Contains(string(body), `"hills":[{"name":"Ben Nevis","class":"Munro","height_m":1345}]`) {
				t.Fatal(string(body))
			}
			if strings.Contains(strings.Join(env.Meta.Notes, " "), "Hill matches inferred") == explicit {
				t.Fatal(env.Meta.Notes)
			}
			src := env.Meta.Sources[len(env.Meta.Sources)-1]
			if src.Name != "DoBIH" || src.Version != "18.6" || src.Modifications != walks.HillModifications || src.License != walks.HillLicense || src.URL != walks.HillSourceURL {
				t.Fatal(src)
			}
		}
		// No snapshot: filters explicitly fail, existing unfiltered answers remain.
		svc.Hills = nil
		if _, err := svc.Plan(pp); !errors.Is(err, connector.ErrHillsDisabled) {
			t.Fatal(err)
		}
		if _, err := svc.Check(cp); !errors.Is(err, connector.ErrHillsDisabled) {
			t.Fatal(err)
		}
		svc.Hills = hillSource{}
		if _, err := svc.Plan(pp); !errors.Is(err, connector.ErrHillsUnavailable) {
			t.Fatal(err)
		}
		if _, err := svc.Check(cp); !errors.Is(err, connector.ErrHillsUnavailable) {
			t.Fatal(err)
		}
		cp.HillFilter = connector.HillFilter{}
		old, err := svc.Check(cp)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(old.Data)
		if strings.Contains(string(body), `"hills"`) {
			t.Fatal(string(body))
		}
	}
}

func TestHillFiltersAndUnmatchedOmission(t *testing.T) {
	svc := hillService(t, true)
	for _, class := range walks.HillClasses {
		ds := svc.Hills.Current()
		ds.Version = class
		ds.Hills[0].Classes = []string{class}
		for _, name := range []string{"", "BEN NEVIS", "Slioch"} {
			filter := connector.HillFilter{HillClass: class, HillName: name}
			cp := connector.CheckParams{Items: []connector.CheckItem{{Activity: "walk", Date: "2026-06-20", WalkName: "Ben Nevis"}}, HillFilter: filter}
			env, err := svc.Check(cp)
			if err != nil {
				t.Fatal(err)
			}
			hit := env.Data.(connector.CheckResult).Items[0]
			if (hit.Walk == nil) != (name == "Slioch") {
				t.Fatalf("%s %s %+v", class, name, hit)
			}
			p, err := svc.Plan(connector.PlanParams{Lat: f(56.82), Lon: f(-5.1), From: s("2026-06-20"), To: s("2026-06-20"), Activities: []string{"walk"}, WalkFilter: connector.WalkFilter{HillFilter: filter}})
			if err != nil {
				t.Fatal(err)
			}
			if (len(p.Data.(connector.PlanResult).Days[0].Walks) == 0) != (name == "Slioch") {
				t.Fatal(p.Data)
			}
		}
	}
	svc.Hills.Current().Hills[0].Name = "Unrelated nearby summit"
	svc.Hills.Current().Version = "unmatched"
	env, err := svc.Check(connector.CheckParams{Items: []connector.CheckItem{{Activity: "walk", Date: "2026-06-20", WalkID: "ben"}}})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(env.Data)
	if strings.Contains(string(body), `"hills"`) || strings.Contains(strings.Join(env.Meta.Notes, " "), "Hill matches inferred") {
		t.Fatal(string(body), env.Meta.Notes)
	}
	p, err := svc.Plan(connector.PlanParams{Lat: f(56.82), Lon: f(-5.1), From: s("2026-06-20"), To: s("2026-06-20"), Activities: []string{"walk"}})
	if err != nil {
		t.Fatal(err)
	}
	body, _ = json.Marshal(p.Data)
	if strings.Contains(string(body), `"hills"`) || strings.Contains(strings.Join(p.Meta.Notes, " "), "Hill matches inferred") {
		t.Fatal(string(body), p.Meta.Notes)
	}
	for _, filter := range []connector.HillFilter{{HillClass: "Marilyn"}, {HillName: "!!!"}, {HillName: strings.Repeat("a", 101)}} {
		if _, err := svc.Check(connector.CheckParams{HillFilter: filter}); err == nil {
			t.Fatal("invalid filter accepted")
		}
	}
}

// One hill must have the class and the name. This walk climbs two.
func TestHillClassAndNameAreOfOneHill(t *testing.T) {
	svc := hillService(t, true)
	ds := svc.Hills.Current()
	ds.Hills = append(ds.Hills, walks.Hill{Number: 2, Name: "Meall an t-Suidhe", Classes: []string{"Corbett"}, Lat: 56.8067, Lon: -5.0383, HeightM: 711})
	svc.Walks.Current().Walks[0].SummitNames = []string{"Meall an t-Suidhe", "Ben Nevis"}
	for class, name := range map[string]string{"Munro": "Ben Nevis", "Corbett": "Meall an t-Suidhe"} {
		for _, asked := range []string{"Munro", "Corbett"} {
			env, err := svc.Check(connector.CheckParams{HillFilter: connector.HillFilter{HillClass: asked, HillName: name}, Items: []connector.CheckItem{{Activity: "walk", Date: "2026-06-20", WalkID: "ben"}}})
			if err != nil {
				t.Fatal(err)
			}
			if item := env.Data.(connector.CheckResult).Items[0]; (item.Walk != nil) != (asked == class) || item.Walk != nil && len(item.Walk.Hills) != 2 {
				t.Errorf("%s as a %s: %+v", name, asked, item)
			}
		}
	}
}

// A name needs no class, and it does not mean a hill with a longer name.
func TestHillNameAlone(t *testing.T) {
	for climbed, want := range map[string]int{"Ben Nevis": 1, "Ben Nevis North": 0} {
		svc := hillService(t, true)
		ds := svc.Hills.Current()
		ds.Hills = append(ds.Hills, walks.Hill{Number: 2, Name: "Ben Nevis North", Classes: []string{"Munro"}, Lat: 56.80, Lon: -5.00, HeightM: 1200})
		svc.Walks.Current().Walks[0].SummitNames = []string{climbed}
		env, err := svc.Plan(connector.PlanParams{Lat: f(56.82), Lon: f(-5.1), From: s("2026-06-20"), To: s("2026-06-20"), Activities: []string{"walk"}, WalkFilter: connector.WalkFilter{HillFilter: connector.HillFilter{HillName: "Ben Nevis"}}})
		if err != nil {
			t.Fatal(err)
		}
		if got := len(env.Data.(connector.PlanResult).Days[0].Walks); got != want {
			t.Errorf("a walk to %s: %d walks to Ben Nevis, want %d", climbed, got, want)
		}
	}
}

func TestHillNameAliasesInPlanAndCheck(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		for _, name := range []string{"Ben Nevis", "Beinn Nibheis", "Ben Nevis [Beinn Nibheis]", "BEINN NIBHEIS", "Beinn Nibeis", "Bennevis", "The Ben Nevis", "Slioch"} {
			t.Run(fmt.Sprintf("%t/%s", explicit, name), func(t *testing.T) {
				svc := hillService(t, explicit)
				svc.Hills.Current().Hills[0].Name = "Ben Nevis [Beinn Nibheis]"
				filter := connector.HillFilter{HillClass: "Munro", HillName: name}
				pp := connector.PlanParams{Lat: f(56.82), Lon: f(-5.1), From: s("2026-06-20"), To: s("2026-06-20"), Activities: []string{"walk"}, WalkFilter: connector.WalkFilter{HillFilter: filter}}
				cp := connector.CheckParams{Items: []connector.CheckItem{{Activity: "walk", Date: "2026-06-20", WalkID: "ben"}}, HillFilter: filter}
				want := name != "Slioch"
				p, err := svc.Plan(pp)
				if err != nil {
					t.Fatal(err)
				}
				opts := p.Data.(connector.PlanResult).Days[0].Walks
				if (len(opts) == 1) != want {
					t.Fatalf("plan: %+v", p.Data)
				}
				c, err := svc.Check(cp)
				if err != nil {
					t.Fatal(err)
				}
				item := c.Data.(connector.CheckResult).Items[0]
				if (item.Walk != nil) != want {
					t.Fatalf("check: %+v", item)
				}
				if !want && item.Error != noHill {
					t.Fatal(item.Error)
				}
			})
		}
	}
}

// An empty answer to a misspelled name would say that no walk goes there.
func TestUnknownHillNameIsRefused(t *testing.T) {
	svc := hillService(t, true)
	for _, name := range []string{"Nevis", "Blaven", "Ben Nevis North"} {
		filter := connector.HillFilter{HillClass: "Munro", HillName: name}
		_, plan := svc.Plan(connector.PlanParams{Lat: f(56.82), Lon: f(-5.1), Activities: []string{"walk"}, WalkFilter: connector.WalkFilter{HillFilter: filter}})
		_, check := svc.Check(connector.CheckParams{Items: []connector.CheckItem{{Activity: "walk", Date: "2026-06-20", WalkID: "ben"}}, HillFilter: filter})
		for tool, err := range map[string]error{"plan": plan, "check": check} {
			var param *connector.ParamError
			if !errors.As(err, &param) || param.Param != "hill_name" || !strings.Contains(param.Message, "Database of British and Irish Hills") {
				t.Errorf("%s with %q: %v", tool, name, err)
			}
		}
	}
}

// Walks without a summit list are matched by their names. A filter that finds
// nothing must say so, because a walk can climb a hill without naming it. An
// answer without a filter and without a hill has nothing to qualify.
func TestInferredHillsAreQualified(t *testing.T) {
	for _, tc := range []struct {
		filter       connector.HillFilter
		hill         string
		note, credit bool
	}{
		{connector.HillFilter{}, "Ben Nevis", true, true},
		{connector.HillFilter{HillClass: "Munro"}, "Ben Nevis", true, true},
		{connector.HillFilter{HillClass: "Corbett"}, "Ben Nevis", true, false},
		{connector.HillFilter{HillName: "Slioch"}, "Ben Nevis", true, false},
		{connector.HillFilter{}, "Carn Mor Dearg", false, false},
	} {
		svc := hillService(t, false)
		svc.Hills.Current().Hills[0].Name = tc.hill
		p, err := svc.Plan(connector.PlanParams{Lat: f(56.82), Lon: f(-5.1), From: s("2026-06-20"), To: s("2026-06-20"), Activities: []string{"walk"}, WalkFilter: connector.WalkFilter{HillFilter: tc.filter}})
		if err != nil {
			t.Fatal(err)
		}
		c, err := svc.Check(connector.CheckParams{Items: []connector.CheckItem{{Activity: "walk", Date: "2026-06-20", WalkID: "ben"}}, HillFilter: tc.filter})
		if err != nil {
			t.Fatal(err)
		}
		for name, env := range map[string]*connector.Envelope{"plan": p, "check": c} {
			credit := slices.ContainsFunc(env.Meta.Sources, func(s connector.Source) bool { return s.Name == "DoBIH" })
			if note := strings.Count(strings.Join(env.Meta.Notes, " "), "Hill matches inferred"); (note == 1) != tc.note || note > 1 || credit != tc.credit {
				t.Errorf("%s, filter %+v, hill %s: %d notes, credit %v", name, tc.filter, tc.hill, note, credit)
			}
		}
	}
}

func TestHillFilteredWalkErrors(t *testing.T) {
	svc := hillService(t, true)
	for _, tc := range []struct{ id, name, want string }{
		{"ben", "", noHill},
		{"absent", "", "No walk has walk_id absent."},
		{"", "Loch Morlich", `No Walkhighlands walk name matches "Loch Morlich". Use plan to see the walks near a place.`},
		{"", "Ben Nevis", noHill},
	} {
		env, err := svc.Check(connector.CheckParams{HillFilter: connector.HillFilter{HillClass: "Corbett"}, Items: []connector.CheckItem{{Activity: "walk", Date: "2026-06-20", WalkID: tc.id, WalkName: tc.name}}})
		if err != nil {
			t.Fatal(err)
		}
		if got := env.Data.(connector.CheckResult).Items[0].Error; got != tc.want {
			t.Fatalf("got %q, want %q", got, tc.want)
		}
	}
}

// The name decides which walk is checked. The filter only chooses between
// walks that the name finds equally well. Rows are from the live catalogue.
func TestHillFilterDoesNotCheckAnotherWalk(t *testing.T) {
	now := time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC)
	row := func(id, name string, lat, lon, km float64, ascent int) map[string]any {
		return map[string]any{"id": id, "name": name, "url": "https://www.walkhighlands.co.uk/" + id + ".shtml", "lat": lat, "lon": lon, "distance_km": km, "ascent_m": ascent, "duration_h": 6, "hours": []any{}, "forecast_fetched_at": now.Format(time.RFC3339)}
	}
	body, _ := json.Marshal(map[string]any{"schema_version": 2, "fetched_at": now.Format(time.RFC3339), "walks": []any{
		row("cow", "Cow Hill circuit", 56.8198, -5.1079, 11, 455),
		row("browncow", "Brown Cow Hill circuit", 57.1653, -3.2347, 18, 575),
		row("benaan", "Ben A'an", 56.2327, -4.4065, 3.7, 340),
		row("benmore", "Ben More and Stob Binnein", 56.4028, -4.5612, 12, 1335),
		row("corries", "The Grey Corries", 56.8727, -4.8682, 21.5, 1544),
		row("stobban", "Stob Ban (Grey Corries)", 56.8683, -4.8637, 18, 852),
		row("torridon", "Beinn Dearg", 57.5589, -5.56391, 14, 1014),
		row("atholl", "Beinn Dearg, near Blair Atholl", 56.7745, -3.84344, 29, 990),
		row("dearc", "Loch Dearc", 57.2, -4.1, 5, 90),
	}})
	wd, err := walks.Parse(body, "w1")
	if err != nil {
		t.Fatal(err)
	}
	svc := fixture.Service(true)
	svc.Now = func() time.Time { return now }
	svc.Walks = fixture.WalkSource{DS: wd}
	svc.Hills = hillSource{&walks.HillDataset{Version: "h1", Hills: []walks.Hill{
		{Number: 597, Name: "Brown Cow Hill", Classes: []string{"Corbett"}, Lat: 57.124384, Lon: -3.288211, HeightM: 828.8},
		{Number: 26, Name: "Ben More", Classes: []string{"Munro"}, Lat: 56.385952, Lon: -4.540087, HeightM: 1173.9},
		{Number: 314, Name: "Stob Ban", Classes: []string{"Munro"}, Lat: 56.810656, Lon: -4.840877, HeightM: 977},
		{Number: 970, Name: "Beinn Dearg", Classes: []string{"Corbett"}, Lat: 57.588186, Lon: -5.522872, HeightM: 913.7},
		{Number: 406, Name: "Beinn Dearg", Classes: []string{"Munro"}, Lat: 56.877346, Lon: -3.883719, HeightM: 1008.7},
	}}}
	for _, tc := range []struct{ name, class, want string }{
		{"Cow Hill", "", "Cow Hill circuit"},
		{"Cow Hill", "Corbett", noHill}, // not "Brown Cow Hill circuit", 120 km away
		{"Brown Cow Hill", "Corbett", "Brown Cow Hill circuit"},
		{"Ben A'an", "Munro", noHill},         // not "Ben More and Stob Binnein"
		{"The Grey Corries", "Munro", noHill}, // not "Stob Ban (Grey Corries)"
		{"Beinn Dearg", "Munro", "Beinn Dearg, near Blair Atholl"},
		{"Beinn Dearg", "Corbett", "Beinn Dearg"},
		// A walk has "Dearc", so it is no misspelling, also with a filter.
		{"Beinn Dearc", "Munro", `No Walkhighlands walk name matches "Beinn Dearc". Did you mean: Beinn Dearg, Beinn Dearg, near Blair Atholl, Loch Dearc?`},
	} {
		env, err := svc.Check(connector.CheckParams{HillFilter: connector.HillFilter{HillClass: tc.class}, Items: []connector.CheckItem{{Activity: "walk", Date: "2026-06-20", WalkName: tc.name}}})
		if err != nil {
			t.Fatal(err)
		}
		item := env.Data.(connector.CheckResult).Items[0]
		got := item.Error
		if item.Walk != nil {
			got = item.Walk.Name
		}
		if got != tc.want {
			t.Errorf("%s, %q: %q, want %q", tc.name, tc.class, got, tc.want)
		}
	}
}
