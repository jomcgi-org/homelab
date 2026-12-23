package walks

import "time"

// AccessVersion is the timetable schema_version that this reader supports.
const AccessVersion = 2

type BusDay struct {
	Arrival   string   `json:"first_arrival"`
	Departure string   `json:"last_departure"`
	Routes    []string `json:"routes"`
}
type (
	BusStop struct {
		Distance float64           `json:"distance_m"`
		ID       string            `json:"stop_id"`
		Name     string            `json:"stop_name"`
		Days     map[string]BusDay `json:"days"`
	}
	AccessSnapshot struct {
		Version   int                `json:"schema_version"`
		Generated time.Time          `json:"generated_at"`
		Walks     map[string]BusStop `json:"walks"`
	}
)

// The writer summarizes the seven UTC service dates starting on its run date.
func (s *AccessSnapshot) Covers(date string, now time.Time) bool {
	if s == nil || s.Version != AccessVersion || s.Generated.After(now) {
		return false
	}
	start := s.Generated.UTC()
	end := start.AddDate(0, 0, 7).Format(time.DateOnly)
	return date >= start.Format(time.DateOnly) && date < end && now.UTC().Format(time.DateOnly) < end
}
