package main

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const srwrSource = "https://downloads.srwr.scot/disruptions-export/daily/"

var (
	majorRoad  = regexp.MustCompile("(?i)^[AM][0-9]{1,4}t?\\b|\\btrunk road\\b")
	invalidRow = errors.New("invalid SRWR activity")
)

func replayRoadworks(src io.Reader, modified, collected time.Time) ([]byte, error) {
	if modified.IsZero() || modified.After(collected) || collected.Sub(modified) >= 36*time.Hour {
		return nil, errors.New("invalid source clocks")
	}
	limited := &io.LimitedReader{R: src, N: (64 << 20) + 1}
	reader := csv.NewReader(limited)
	headers, err := reader.Read()
	if err != nil {
		return nil, invalidRow
	}
	headers[0] = strings.TrimPrefix(headers[0], "\ufeff")
	fields := strings.Fields("Version ActivityReference PhaseNumber Category TrafficManagement ActivityStatus StartDateTimeUTC EndDateTimeUTC LastUpdatedDateTimeUTC Street Latitude Longitude UniqueStreetReferenceNumber Description Location")
	for _, key := range fields {
		if !slices.Contains(headers, key) {
			return nil, errors.New("missing SRWR column")
		}
	}
	indices := map[string]int{}
	for i, h := range headers {
		if _, ok := indices[h]; ok {
			return nil, invalidRow
		}
		indices[h] = i
	}
	records := map[string]json.RawMessage{}
	size := 0
	for n := 0; ; n++ {
		row, err := reader.Read()
		if limited.N == 0 {
			return nil, errors.New("SRWR input too large")
		}
		if err == io.EOF {
			break
		}
		if err != nil || n >= 100000 {
			return nil, invalidRow
		}
		get := func(k string) string { return strings.Join(strings.Fields(row[indices[k]]), " ") }
		if get("Version") != "00" {
			return nil, invalidRow
		}
		control, status, street := get("TrafficManagement"), get("ActivityStatus"), get("Street")
		planned := slices.Contains([]string{"Advance Planning", "Planned", "Proposed", "Recorded", "Commenced", "In Progress"}, status)
		excluded := slices.Contains([]string{"Emergency", "Urgent", "Special Urgent", "Remedial Dangerous", "Plant Information Request"}, get("Category"))
		if !planned || excluded || !majorRoad.MatchString(street) || (control != "Road Closure" && control != "Convoy Working") {
			continue
		}
		lat, e1 := strconv.ParseFloat(get("Latitude"), 64)
		lon, e2 := strconv.ParseFloat(get("Longitude"), 64)
		if e1 != nil || e2 != nil || math.IsNaN(lat) || math.IsNaN(lon) || lat < 54.5 || lat > 61 || lon < -9 || lon > -0.5 {
			return nil, invalidRow
		}
		ref, phase, usrn := get("ActivityReference"), get("PhaseNumber"), get("UniqueStreetReferenceNumber")
		if _, err := strconv.ParseUint(phase, 10, 64); err != nil {
			return nil, invalidRow
		}
		if _, err := strconv.ParseUint(usrn, 10, 64); err != nil || ref == "" {
			return nil, invalidRow
		}
		id := strings.Join([]string{ref, phase, usrn, strconv.FormatFloat(lat, 'f', -1, 64), strconv.FormatFloat(lon, 'f', -1, 64)}, ":")
		activity := map[string]any{"id": id, "reference": ref, "phase": phase, "road": street, "control": control, "status": status, "lat": lat, "lon": lon, "timing": get("Description"), "location": get("Location")}
		start, startErr := time.Parse(time.RFC3339Nano, get("StartDateTimeUTC"))
		end, endErr := time.Parse(time.RFC3339Nano, get("EndDateTimeUTC"))
		updated, updateErr := time.Parse(time.RFC3339Nano, get("LastUpdatedDateTimeUTC"))
		if startErr != nil || endErr != nil || updateErr != nil || start.IsZero() || end.IsZero() || updated.IsZero() || updated.After(collected) {
			return nil, invalidRow
		}
		if end.Before(start) {
			continue
		}
		if len(id) > 250 || len(ref) > 100 || len(phase) > 3 || len(street) > 2000 || len(get("Description")) > 16000 || len(get("Location")) > 2000 {
			return nil, invalidRow
		}
		for field, t := range map[string]time.Time{"start": start, "end": end, "updated_at": updated} {
			layout := time.RFC3339
			if t.Nanosecond() != 0 {
				layout = "2006-01-02T15:04:05.000000Z07:00"
			}
			activity[field] = t.UTC().Format(layout)
		}
		for _, v := range activity {
			if s, ok := v.(string); ok && (strings.Contains(s, "://") || strings.Contains(strings.ToLower(s), "sig=")) {
				return nil, invalidRow
			}
		}
		raw, err := json.Marshal(activity)
		if err != nil {
			return nil, invalidRow
		}
		if prior, ok := records[id]; ok {
			if string(prior) != string(raw) {
				return nil, invalidRow
			}
			continue
		}
		records[id] = raw
		size += len(raw)
		if len(records) > 5000 || size > 4<<20 {
			return nil, errors.New("SRWR snapshot exceeds limit")
		}
	}
	ids := make([]string, 0, len(records))
	for id := range records {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	activities := make([]json.RawMessage, 0, len(ids))
	for _, id := range ids {
		activities = append(activities, records[id])
	}
	payload, err := json.Marshal(map[string]any{"schema_version": 1, "source_url": srwrSource, "source_modified_at": modified.UTC(), "collected_at": collected.UTC(), "activities": activities})
	if len(payload) > 4<<20 {
		return nil, errors.New("SRWR snapshot exceeds limit")
	}
	return payload, err
}

// roadworks stages one offline replay in the pod's scratch volume.
func roadworks() error {
	modified, e1 := time.Parse(time.RFC3339, os.Getenv("SRWR_SOURCE_MODIFIED_AT"))
	collected, e2 := time.Parse(time.RFC3339, os.Getenv("SRWR_COLLECTED_AT"))
	if e1 != nil || e2 != nil {
		return errors.New("SRWR replay requires source and collection clocks")
	}
	f, err := os.Open("/input/CurrentActivities.csv")
	if err != nil {
		return err
	}
	defer f.Close()
	payload, err := replayRoadworks(f, modified, collected)
	if err != nil {
		return err
	}
	return os.WriteFile("/tmp/roadworks.json", payload, 0o600)
}
