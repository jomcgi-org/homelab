package astro

import (
	"math"
	"time"
)

// sunAltitude is the sun's centre at rise and set: refraction (about 34')
// plus the disc's radius (about 16').
const sunAltitude = -0.833

// SunElevation is the altitude of the sun's centre in degrees seen from lat,
// lon, without atmospheric refraction.
func SunElevation(t time.Time, lat, lon float64) float64 {
	d := days(t)
	return sunCoords(d).altitude(d, lat, lon) / rad
}

// SunTimes is the sunrise before and the sunset after solar noon on the UTC
// calendar day of day at lat, lon: the times at which SunElevation is
// sunAltitude. ok is false in polar night or day, which Scotland never reaches.
func SunTimes(day time.Time, lat, lon float64) (rise, set time.Time, ok bool) {
	y, m, d := day.UTC().Date()
	noon := days(time.Date(y, m, d, 12, 0, 0, 0, time.UTC)) - lon/360
	phi := rad * lat
	// event starts at mean noon and moves to the time at which the sun has the
	// hour angle of its rise (side -1) or its set (side 1). The second step
	// allows for the sun's own motion since noon, up to a minute in Scotland. A
	// third one would change a tenth of a second.
	event := func(side float64) (at float64, ok bool) {
		at = noon
		for range 2 {
			sun := sunCoords(at)
			cosH := (math.Sin(rad*sunAltitude) - math.Sin(phi)*math.Sin(sun.dec)) / (math.Cos(phi) * math.Cos(sun.dec))
			if !(math.Abs(cosH) < 1) {
				return 0, false
			}
			at += math.Remainder(side*math.Acos(cosH)-sun.hourAngle(at, lon), 2*math.Pi) / (2 * math.Pi)
		}
		return at, true
	}
	up, okUp := event(-1)
	down, okDown := event(1)
	if !okUp || !okDown {
		return time.Time{}, time.Time{}, false
	}
	return instant(up), instant(down), true
}

// instant is the inverse of days.
func instant(d float64) time.Time {
	return time.Unix(0, int64((d*secondsPerDy+j2000)*1e9)).UTC()
}
