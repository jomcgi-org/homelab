package walks

import (
	"slices"
	"strconv"
	"strings"
	"time"
)

// AccessVersion is the timetable schema_version that the writer publishes and the
// connector reads.
const AccessVersion = 3

type (
	// BusStop is a stop of the timetable. The links name it by its index.
	BusStop struct {
		Name string  `json:"name"`
		Lat  float64 `json:"lat"`
		Lon  float64 `json:"lon"`
	}
	// Boarding is where and when a walker takes the first bus of a link.
	Boarding struct {
		Stop  int    `json:"stop"`
		Leave string `json:"leave"`
	}
	// BusLink is a way to a walk and back without a change: the first bus to the walk
	// in the Morning and the last one back in the Evening. From has one stop for each
	// place of about 1 km that has both. A time is a GTFS time, so an hour of 24 or more
	// is after midnight.
	BusLink struct {
		Days       []int      `json:"days"` // indexes of the dates
		From       []Boarding `json:"from"`
		Services   []string   `json:"services"` // of the first bus, and of the last one if it is another
		Arrive     string     `json:"arrive"`
		Stop       int        `json:"stop"`
		Depart     string     `json:"depart"`
		DepartStop int        `json:"depart_stop"`
	}
	// AccessSnapshot has the links of each walk on the dates that the writer read.
	AccessSnapshot struct {
		Version   int                  `json:"schema_version"`
		Source    string               `json:"source"`
		Generated time.Time            `json:"generated_at"`
		Dates     []string             `json:"dates"`
		Stops     []BusStop            `json:"stops"`
		Walks     map[string][]BusLink `json:"walks"`
	}
)

// Covers reports whether the writer read the timetable of a date.
func (s *AccessSnapshot) Covers(date string, now time.Time) bool {
	return s != nil && s.Version == AccessVersion && !s.Generated.After(now) && slices.Contains(s.Dates, date)
}

// Valid reports whether each link has an origin and a service, and names only dates,
// stops and times that exist.
func (s *AccessSnapshot) Valid() bool {
	date := func(i int) bool { return i >= 0 && i < len(s.Dates) }
	call := func(stop int, clock string) bool {
		_, ok := BusClock(clock)
		return ok && stop >= 0 && stop < len(s.Stops)
	}
	for _, links := range s.Walks {
		for _, l := range links {
			if len(l.From) == 0 || len(l.Services) == 0 || !call(l.Stop, l.Arrive) || !call(l.DepartStop, l.Depart) ||
				slices.ContainsFunc(l.Days, func(i int) bool { return !date(i) }) ||
				slices.ContainsFunc(l.From, func(b Boarding) bool { return !call(b.Stop, b.Leave) }) {
				return false
			}
		}
	}
	return true
}

// Morning reports whether a bus arrives early enough for a day out, in UK local time
// (HOME-1331). A bus before 04:00 is one of the night.
func Morning(clock time.Duration) bool { return clock >= 4*time.Hour && clock < 12*time.Hour }

// Evening reports whether a bus leaves late enough for a day out. One at 28:00, which is
// 04:00 on the next date, is that morning's and no way home.
func Evening(clock time.Duration) bool { return clock >= 18*time.Hour && clock < 28*time.Hour }

// BusClock reads a GTFS time as the time since its service day started. The hour
// passes 24 for a bus after midnight: 24:07:00 is 00:07 on the next date.
func BusClock(clock string) (time.Duration, bool) {
	hour, rest, _ := strings.Cut(clock, ":")
	h, err := strconv.ParseUint(hour, 10, 8)
	past, err2 := time.Parse("04:05", rest)
	if err != nil || err2 != nil {
		return 0, false
	}
	return time.Duration(h)*time.Hour + time.Duration(past.Minute())*time.Minute + time.Duration(past.Second())*time.Second, true
}
