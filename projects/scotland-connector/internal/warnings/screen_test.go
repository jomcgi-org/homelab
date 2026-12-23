package warnings

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/verdict"
)

// Each random snapshot comes from facts that the test knows. For each verdict
// before it, the screen must keep these rules:
//   - It never makes a verdict better.
//   - If it cannot see each warning for the activity, no go or marginal stays.
//   - A red or amber warning during the activity gives no. A yellow one makes a
//     go marginal, and leaves a marginal walk as it is.
//   - Without such a cause, the answer does not change.
//   - The answer has the words of those warnings. It has no words of a warning
//     that is for another region or not during the activity.
//
// No rule says if a warning that nobody can read shows its words or gives no.
func TestScreenRules(t *testing.T) {
	r := rand.New(rand.NewPCG(2469, 2))
	hours := func(from, to int) time.Duration { return time.Duration(from+r.IntN(to-from+1)) * time.Hour }
	for range 5_000 {
		// In winter, the text of a warning is its time in UTC and in London.
		now := time.Date(2026+r.IntN(4), 12, 31, 0, 0, 0, 0, time.UTC).Add(hours(-200, 200))
		from := now.Add(hours(-24, 96))
		until := from.Add(hours(0, 48))
		region, s := "gr", empty(now)
		gr, other := &s.Regions[2], &s.Regions[1]
		covered := until.After(from) // The screen can see each warning for the activity.
		usable := true               // The feed of the region counts.

		during := map[string]bool{} // The words of each warning, and if it is during the activity.
		severe, yellow := false, false
		for n := range r.IntN(4) {
			start := from.Add(hours(-72, 72))
			end := start.Add(hours(1, 72))
			severity := []string{"Yellow", "Amber", "Red"}[r.IntN(3)]
			i := dated(severity, start.Format(feedTime), end.Format(feedTime), start.Format(time.DateOnly))
			i.Link += fmt.Sprint("&n=", n)
			hit := end.After(now) && end.After(from) && start.Before(until)
			switch r.IntN(6) {
			case 0: // Nobody can read its time.
				i.Description = strings.Replace(i.Description, " valid from ", " from ", 1)
				gr.Items, covered = append(gr.Items, i), false
				continue
			case 1:
				other.Items, hit = append(other.Items, i), false
			default:
				gr.Items = append(gr.Items, i)
			}
			during[i.Title+"\n"+i.Description+"\n"+i.Link] = hit
			severe = severe || hit && severity != "Yellow"
			yellow = yellow || hit && severity == "Yellow"
		}

		switch r.IntN(24) {
		case 0:
			s, covered, usable = nil, false, false
		case 1: // A walk outside the six regions.
			region, covered, usable = "", false, false
		case 2:
			gr.Complete, covered, usable = false, false, false
		case 3:
			gr.CheckedAt, covered, usable = now.Add(1), false, false
		case 4:
			gr.CheckedAt, covered, usable = now.Add(-5*time.Minute-1), false, false
		case 5:
			s.CreatedAt, covered = now.Add(1), false
		case 6:
			s.Regions[0].Code, covered = "gr", false
		case 7:
			s.Regions[0].Code, covered = "xx", false
		case 8:
			s.Regions, covered = s.Regions[:5], false
		// These three say nothing against the feed of the region.
		case 9:
			gr.CheckedAt = now.Add(-5 * time.Minute)
		case 10:
			other.Complete = false
		case 11:
			other.CheckedAt = now.Add(-day)
		}
		severe, yellow = severe && usable, yellow && usable

		for _, before := range verdict.All {
			v, why, ok := Apply(s, region, now, from, until, before, "weather")
			broken := ""
			switch {
			case ok != covered:
				broken = "wrong coverage"
			case v.Rank() < before.Rank():
				broken = "a better verdict"
			case !covered && v.Rank() < verdict.Unknown.Rank():
				broken = "a good verdict without coverage"
			case !covered != strings.Contains(why, "Met Office warnings unknown"):
				broken = "wrong words about the coverage"
			case severe && v != verdict.No:
				broken = "a severe warning without a no"
			case yellow && v == verdict.Go:
				broken = "a yellow warning with a go"
			case covered && !severe && !yellow && (v != before || why != "weather"):
				broken = "a change without a warning"
			case covered && !severe && v == verdict.No && v != before:
				broken = "a no without a severe warning"
			case covered && v == verdict.Unknown && v != before:
				broken = "an unknown with coverage"
			}
			for words, hit := range during {
				if strings.Contains(why, "\n"+words) != (hit && usable) {
					broken = "wrong words of a warning"
				}
			}
			if broken != "" {
				t.Fatalf("%s: %s became %s (covered %v) %q\nnow %s, activity %s to %s in region %q, %+v", broken, before, v, ok, why, now, from, until, region, s)
			}
		}
	}
}

// The answer has the words of the warnings in full or not at all. Without them
// the warnings still count, and the answer names the official page.
func TestTextLimit(t *testing.T) {
	now := stamp("2026-10-24T12:00:00Z")
	for _, severity := range []string{"Yellow", "Amber"} {
		for _, over := range []int{0, 1} {
			s := empty(now)
			var words string
			for n := range 4 {
				i := synthetic(severity, "1200 Sat 24 Oct", "2100 Sat 24 Oct")
				i.Link += fmt.Sprint("&n=", n)
				rest := MaxExplanationBytes/4 - len("\n"+i.Title+"\n"+i.Description+"\n"+i.Link)
				if n == 0 {
					rest += over
				}
				i.Description = strings.Replace(i.Description, "Moray", "Moray"+strings.Repeat("y", rest), 1)
				s.Regions[2].Items = append(s.Regions[2].Items, i)
				words += "\n" + i.Title + "\n" + i.Description + "\n" + i.Link
			}
			for _, before := range verdict.All {
				v, why, ok := Apply(s, "gr", now, now, now.Add(time.Hour), before, "weather")
				want := before
				switch {
				case severity == "Amber":
					want = verdict.No
				case over > 0 && before != verdict.No:
					want = verdict.Unknown
				case before == verdict.Go:
					want = verdict.Marginal
				}
				whole := why == "weather"+words
				pointer := strings.Contains(why, OfficialURL+".") && !strings.Contains(why, "warning of")
				if v != want || !ok || whole != (over == 0) || pointer != (over > 0) {
					t.Errorf("%s, %d bytes over: %s became %s, want %s; covered %v, whole words %v, only a pointer %v", severity, over, before, v, want, ok, whole, pointer)
				}
			}
		}
	}
}
