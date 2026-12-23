package main

import (
	"bytes"
	"encoding/binary"
	"net/url"
	"slices"
	"testing"
	"time"
)

// tagged is a small photo with this EXIF block.
func tagged(t *testing.T, exif []byte) []byte {
	return withSegments(fixture(t, "no_gps.jpg"), segment(0xe1, "Exif\x00\x00", exif))
}

// A location counts up to the poles and the date line, and with one coordinate of
// zero. Two zeros mean that the camera had no location. A point has five decimals.
func TestLocationLimits(t *testing.T) {
	t.Parallel()
	s, db := setup(t)
	order := binary.BigEndian
	for _, c := range []struct {
		latRef string
		lat    float64
		lngRef string
		lng    float64
		want   string // The answer 422 when empty.
	}{
		{"N", 90, "E", 180, "[90, 180]"},
		{"S", 90, "W", 180, "[-90, -180]"},
		{"N", 90.0001, "E", 10, ""},
		{"S", 90.0001, "E", 10, ""},
		{"N", 10, "E", 180.0001, ""},
		{"N", 10, "W", 180.0001, ""},
		{"N", 0, "E", 0, ""},
		{"N", 0, "E", 120.25, "[0, 120.25]"},
		{"N", 50.5, "E", 0, "[50.5, 0]"},
		{"N", 50.123456, "W", 120.654321, "[50.12346, -120.65432]"},
	} {
		status, out := upload(t, s, "trip=yukon", tagged(t, tiff(order, nil, nil, location(order, c.latRef, c.lat, c.lngRef, c.lng))))
		if c.want == "" {
			if status != 422 || out["detail"] != "image has no GPS coordinates" {
				t.Errorf("%v%s %v%s: %d %v, want 422", c.lat, c.latRef, c.lng, c.lngRef, status, out)
			}
			continue
		}
		var got string
		if err := db.QueryRow("SELECT jsonb_build_array(lat, lng) FROM trips.points WHERE id=$1", out["id"]).Scan(&got); err != nil || status != 201 || got != c.want {
			t.Errorf("%v%s %v%s: %d %v at %s (%v), want %s", c.lat, c.latRef, c.lng, c.lngRef, status, out, got, err, c.want)
		}
	}
}

// The time of a photo is its original time, else its change time, in the zone of
// the trip on that day. A time that nobody can read gives the upload time.
func TestCameraTime(t *testing.T) {
	t.Parallel()
	s, db := setup(t)
	order := binary.LittleEndian
	for _, c := range []struct{ original, change, want string }{
		{"2024:06:15 14:30:00", "2025:01:01 00:00:00", "2024-06-15T21:30:00Z"},
		{"2024:01:15 14:30:00", "", "2024-01-15T22:30:00Z"},
		{"", "2024:06:15 14:30:00", "2024-06-15T21:30:00Z"},
		{"", "", ""},
		{"0000:00:00 00:00:00", "", ""},
		{"    :  :     :  :  ", "", ""},
		{"2024:02:30 10:00:00", "", ""},
		{"2024:06:15 24:00:00", "", ""},
		{"2024:06:15", "", ""},
	} {
		text := func(tag uint16, value string) (entries []entry) {
			if value != "" {
				entries = append(entries, entry{tag, 2, []byte(value + "\x00")})
			}
			return entries
		}
		before := time.Now().Add(-time.Second)
		status, out := upload(t, s, "trip=yukon", tagged(t, tiff(order, text(0x132, c.change), text(0x9003, c.original), location(order, "N", 60, "W", 135))))
		var taken time.Time
		if err := db.QueryRow("SELECT taken_at FROM trips.points WHERE id=$1", out["id"]).Scan(&taken); err != nil || status != 201 {
			t.Fatalf("camera time %q, %q: %d %v (%v)", c.original, c.change, status, out, err)
		}
		if want, _ := time.Parse(time.RFC3339, c.want); !taken.Equal(want) && (c.want != "" || taken.Before(before)) {
			t.Errorf("camera time %q, %q became %v, want %q or the upload time", c.original, c.change, taken, c.want)
		}
	}
}

// The light value is the exposure value at ISO 100: 0 for one second at f/1, and
// 15 for a sunny day at f/16 and 1/125 s. Without all three values there is none.
func TestExposure(t *testing.T) {
	t.Parallel()
	s, db := setup(t)
	order := binary.BigEndian
	for _, c := range []struct {
		time, aperture [2]uint32
		iso            uint16
		want           string // The shutter speed, the aperture and the light value.
	}{
		{[2]uint32{1, 1}, [2]uint32{1, 1}, 100, `["1.0s", 1, 0]`},
		{[2]uint32{1, 125}, [2]uint32{16, 1}, 100, `["1/125", 16, 15]`},
		{[2]uint32{1, 125}, [2]uint32{16, 1}, 200, `["1/125", 16, 14]`},
		{[2]uint32{1, 2}, [2]uint32{4, 1}, 100, `["1/2", 4, 5]`},
		{[2]uint32{5, 2}, [2]uint32{178, 100}, 100, `["2.5s", 1.8, 0.4]`},
		{[2]uint32{0, 1}, [2]uint32{4, 1}, 100, `[null, 4, null]`},
		{[2]uint32{0, 0}, [2]uint32{4, 1}, 100, `[null, 4, null]`},
		{[2]uint32{1, 2}, [2]uint32{0, 0}, 100, `["1/2", null, null]`},
		{[2]uint32{1, 2}, [2]uint32{0, 1}, 100, `["1/2", null, null]`},
		{[2]uint32{1, 2}, [2]uint32{4, 1}, 0, `["1/2", 4, null]`},
	} {
		rational := func(value [2]uint32) []byte { return order.AppendUint32(order.AppendUint32(nil, value[0]), value[1]) }
		optics := []entry{{0x829a, 5, rational(c.time)}, {0x829d, 5, rational(c.aperture)}, {0x8827, 3, order.AppendUint16(nil, c.iso)}}
		status, out := upload(t, s, "trip=yukon", tagged(t, tiff(order, nil, optics, location(order, "N", 60, "W", 135))))
		var got string
		if err := db.QueryRow("SELECT jsonb_build_array(shutter_speed, nullif(aperture, 0), light_value) FROM trips.points WHERE id=$1", out["id"]).Scan(&got); err != nil || status != 201 || got != c.want {
			t.Errorf("exposure %v, aperture %v, ISO %d: %d %s (%v), want %s", c.time, c.aperture, c.iso, status, got, err, c.want)
		}
	}
	// A camera without any of the three values gives none of them.
	status, out := upload(t, s, "trip=yukon", tagged(t, tiff(order, nil, nil, location(order, "N", 60, "W", 135))))
	var empty bool
	if err := db.QueryRow("SELECT num_nonnulls(shutter_speed, aperture, light_value, iso, focal_length_35mm)=0 FROM trips.points WHERE id=$1", out["id"]).Scan(&empty); err != nil || status != 201 || !empty {
		t.Errorf("photo without exposure: %d %v, empty %t (%v)", status, out, empty, err)
	}
}

func TestTagsAndSource(t *testing.T) {
	t.Parallel()
	s, db := setup(t)
	photo := fixture(t, "geotagged.jpg")
	for _, c := range []struct{ tags, source, want string }{
		{"", "", `[[], "gopro"]`},
		{" lake ,, ridge walk,", "phone", `[["lake", "ridge walk"], "phone"]`},
	} {
		query := url.Values{"trip": {"yukon"}, "tags": {c.tags}}
		if c.source != "" {
			query.Set("source", c.source)
		}
		status, out := upload(t, s, query.Encode(), photo)
		var got string
		if err := db.QueryRow("SELECT jsonb_build_array(tags, source) FROM trips.points").Scan(&got); err != nil || status != 201 || got != c.want {
			t.Errorf("tags %q and source %q: %d %v became %s (%v), want %s", c.tags, c.source, status, out, got, err, c.want)
		}
	}
}

// The EXIF block of a photo is the Exif segment in front of its scan. A second
// photo in the same file, or another segment with the same text, does not count.
func TestEXIFSegment(t *testing.T) {
	photo := fixture(t, "no_gps.jpg")
	order := binary.BigEndian
	exif := tiff(order, nil, nil, location(order, "N", 50.5, "W", 120.25))
	block := segment(0xe1, "Exif\x00\x00", exif)
	scan := bytes.Index(photo, []byte{0xff, 0xda})
	data := scan + 2 + int(order.Uint16(photo[scan+2:]))
	for name, c := range map[string]struct {
		data []byte
		ok   bool
	}{
		"first":                       {withSegments(photo, block), true},
		"behind an empty segment":     {withSegments(photo, segment(0xfe, "", nil), block), true},
		"behind fill bytes":           {withSegments(photo, []byte{0xff, 0xff}, block), true},
		"behind another APP1 segment": {withSegments(photo, segment(0xe1, "Exif", nil), block), true},
		"in front of the scan":        {slices.Concat(photo[:scan], block, photo[scan:]), true},
		"in the scan":                 {slices.Concat(photo[:data], block, photo[data:]), false},
		"behind the end":              {slices.Concat(photo, block), false},
		"in the next photo":           {slices.Concat(photo, withSegments(photo, block)), false},
		"in a comment":                {withSegments(photo, segment(0xfe, "Exif\x00\x00", exif)), false},
		"with no length":              {withSegments(photo, []byte{0xff, 0xe1, 0, 0}, block), false},
		"with half a length":          {withSegments(photo, []byte{0xff, 0xe1, 0, 1}, block), false},
	} {
		camera, err := jpegCamera(bytes.NewReader(c.data))
		if ok := err == nil && *camera.GPSLatitude == 50.5 && *camera.GPSLongitude == -120.25; ok != c.ok {
			t.Errorf("EXIF %s: %+v (%v), want a location: %t", name, camera, err, c.ok)
		}
	}
}

// A location needs all of its six numbers. Cameras write 0/0 for a number that
// they do not know.
func TestLocationNeedsEachNumber(t *testing.T) {
	order := binary.LittleEndian
	whole := func() []entry { return location(order, "N", 50.5, "W", 120.25) }
	for _, coordinate := range []int{1, 3} {
		for number := range 3 {
			gps := whole()
			clear(gps[coordinate].data[number*8:][:8])
			if camera, err := readTIFF(tiff(order, nil, nil, gps)); err == nil {
				t.Errorf("coordinate %d with 0/0 at %d gives %v %v", coordinate, number, *camera.GPSLatitude, *camera.GPSLongitude)
			}
		}
		for name, damaged := range map[string]entry{
			"text":        {whole()[coordinate].tag, 2, whole()[coordinate].data},
			"two numbers": {whole()[coordinate].tag, 5, whole()[coordinate].data[:16]},
		} {
			gps := whole()
			gps[coordinate] = damaged
			if camera, err := readTIFF(tiff(order, nil, nil, gps)); err == nil {
				t.Errorf("coordinate %d as %s gives %v %v", coordinate, name, *camera.GPSLatitude, *camera.GPSLongitude)
			}
		}
	}
}

// A camera can write a directory in front of its values or behind them, and more
// than one ISO value.
func TestTIFFOrder(t *testing.T) {
	for _, order := range []byteOrder{binary.LittleEndian, binary.BigEndian} {
		altitude := entry{6, 5, order.AppendUint32(order.AppendUint32(nil, 700), 1)}
		iso := entry{0x8827, 3, order.AppendUint16(order.AppendUint16(nil, 400), 800)}
		block := tiff(order, nil, []entry{iso}, append(location(order, "S", 50.5, "E", 120.25), altitude))
		// The second entry of the root points to the GPS directory of five entries.
		// Move this directory to the end of the block.
		const pointer, size = 8 + 2 + 12 + 8, 2 + 5*12 + 4
		start := order.Uint32(block[pointer:])
		moved := append(slices.Clone(block), block[start:start+size]...)
		order.PutUint32(moved[pointer:], uint32(len(block)))
		clear(moved[start : start+size])
		for name, data := range map[string][]byte{"in front of": block, "behind": moved} {
			camera, err := readTIFF(data)
			if err != nil || *camera.GPSLatitude != -50.5 || *camera.GPSLongitude != 120.25 || camera.ISO == nil || *camera.ISO != 400 {
				t.Errorf("GPS directory %s its values: %+v (%v)", name, camera, err)
			}
		}
	}
}
