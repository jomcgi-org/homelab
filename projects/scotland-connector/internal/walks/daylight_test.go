package walks

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// Each walk keeps the whole daylight hours of its own place and day, in any
// order of the walks and of the hours. The first and the last hours are of one
// day, so that a sun kept from the walk before shows. Sunrise and sunset from
// an independent calculation, UTC:
//
//	                 21 December 2026   21 June 2027
//	Stornoway        09:11 to 15:35     03:19 to 21:34
//	Dumfries         08:37 to 15:47     03:34 to 20:57
func TestEachWalkHasItsOwnDaylight(t *testing.T) {
	var rows []string
	add := func(date string, from, until int) {
		day, _ := time.Parse(time.DateOnly, date)
		for h := from; h < until; h++ {
			rows = append(rows, fmt.Sprintf("[%d,10,0,10,20,0,20]", day.Add(time.Duration(h)*time.Hour).Unix()))
		}
	}
	add("2026-12-21", 0, 12)
	add("2027-06-21", 0, 24)
	add("2026-12-21", 12, 24)
	walk := func(id string, lat, lon float64) string {
		return fmt.Sprintf(`{"id":%q,"name":%q,"url":"https://www.walkhighlands.co.uk/%s.shtml","lat":%g,"lon":%g,"duration_h":2,"hours":[%s]}`, id, id, id, lat, lon, strings.Join(rows, ","))
	}
	north, south := walk("stornoway", 58.21, -6.39), walk("dumfries", 55.07, -3.61)
	want := map[string]map[string][2]int{
		"stornoway": {"2026-12-21": {10, 14}, "2027-06-21": {4, 20}},
		"dumfries":  {"2026-12-21": {9, 14}, "2027-06-21": {4, 19}},
	}
	for _, order := range [][]string{{north, south}, {south, north}} {
		ds := mustParse(t, `{"schema_version":2,"fetched_at":"2026-12-21T00:00:00Z","walks":[`+strings.Join(order, ",")+`]}`)
		for _, w := range ds.Walks {
			var got, exp []string
			for _, h := range w.Hours {
				got = append(got, time.Unix(h.Unix, 0).UTC().Format("2006-01-02 15"))
			}
			for date, span := range want[w.ID] {
				for h := span[0]; h <= span[1]; h++ {
					exp = append(exp, fmt.Sprintf("%s %02d", date, h))
				}
			}
			slices.Sort(exp)
			if !slices.Equal(got, exp) {
				t.Errorf("%s keeps %v, want %v", w.ID, got, exp)
			}
		}
	}
}
