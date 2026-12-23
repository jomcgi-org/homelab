package stars

import (
	"math"
	"time"
)

// TwilightFloor is the sun elevation below which the writer lists an hour.
const TwilightFloor = -10

// SunElevation is the sun elevation that the writer reads for an hour: the NOAA
// solar position as Astral computes it, with refraction.
func SunElevation(t time.Time, lat, lon float64) float64 {
	const rad = math.Pi / 180
	c := (float64(t.Unix())/86400 + 2440587.5 - 2451545) / 36525
	l := math.Mod(280.46646+c*(36000.76983+c*.0003032), 360) * rad
	m := (357.52911 + c*(35999.05029-.0001537*c)) * rad
	ecc := .016708634 - c*(.000042037+.0000001267*c)
	centre := math.Sin(m)*(1.914602-c*(.004817+.000014*c)) + math.Sin(2*m)*(.019993-.000101*c) + math.Sin(3*m)*.000289
	omega := (125.04 - 1934.136*c) * rad
	lambda := l + (centre-.00569-.00478*math.Sin(omega))*rad
	ob := (23 + (26+(21.448-c*(46.815+c*(.00059-.001813*c)))/60)/60 + .00256*math.Cos(omega)) * rad
	dec := math.Asin(math.Sin(ob) * math.Sin(lambda))
	y := math.Pow(math.Tan(ob/2), 2)
	eq := 4 / rad * (y*math.Sin(2*l) - 2*ecc*math.Sin(m) + 4*ecc*y*math.Sin(m)*math.Cos(2*l) - .5*y*y*math.Sin(4*l) - 1.25*ecc*ecc*math.Sin(2*m))
	t = t.UTC()
	angle := (float64(t.Hour()*60+t.Minute()) + float64(t.Second())/60 + eq + 4*lon - 720) * rad / 4
	alt := math.Asin(math.Sin(lat*rad)*math.Sin(dec)+math.Cos(lat*rad)*math.Cos(dec)*math.Cos(angle)) / rad
	if alt < -0.575 {
		alt -= 20.772 / math.Tan(alt*rad) / 3600
	}
	return alt
}
