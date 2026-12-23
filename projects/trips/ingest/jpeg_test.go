package main

import (
	"bytes"
	"encoding/binary"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestHubPhoto(t *testing.T) {
	f, err := os.Open("testdata/geotagged.jpg")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	c, err := jpegCamera(f)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(*c.GPSLatitude-50.6745) > 0.000005 || *c.GPSLongitude != -120 || c.DateTimeOriginal != "2024:06:15 14:30:00" {
		t.Fatalf("unexpected location or camera time: %+v", c)
	}
	if c.ISO == nil || *c.ISO != 393 || c.FNumber == nil || *c.FNumber != 2.5 || c.ExposureTime == nil || *c.ExposureTime != 1.0/240 || c.FocalLengthIn35mmFormat == nil || *c.FocalLengthIn35mmFormat != 24 {
		t.Fatal("missing camera optics from hub JPEG")
	}
}

func TestJPEGRaster(t *testing.T) {
	photo, err := os.ReadFile("testdata/geotagged.jpg")
	if err != nil {
		t.Fatal(err)
	}
	padded := append(append([]byte{}, photo...), make([]byte, 64)...)
	for _, ok := range [][]byte{photo, padded} {
		if format, err := decodeRaster(bytes.NewReader(ok)); err != nil || format != "jpeg" {
			t.Fatalf("complete JPEG rejected: %q, %v", format, err)
		}
	}
	scan := bytes.Index(photo, []byte{255, 0xda})
	for _, cut := range []int{len(photo) - 2, (scan + len(photo)) / 2, scan + 16} {
		if _, err := decodeRaster(bytes.NewReader(photo[:cut])); err == nil {
			t.Fatalf("JPEG truncated at %d of %d accepted", cut, len(photo))
		}
		if cut == len(photo)-2 {
			continue // Appending the end marker restores the original.
		}
		// A valid end marker after too little entropy-coded data is still rejected.
		ended := append(append([]byte{}, photo[:cut]...), 255, 0xd9)
		if _, err := decodeRaster(bytes.NewReader(ended)); err == nil {
			t.Fatalf("JPEG truncated at %d of %d with an end marker accepted", cut, len(photo))
		}
	}
}

// A frame header outside the bounds is rejected before the raster decodes. The
// exporter cannot read a side above 65,500 pixels, also of a small photo.
func TestJPEGPixelBound(t *testing.T) {
	photo, err := os.ReadFile("testdata/geotagged.jpg")
	if err != nil {
		t.Fatal(err)
	}
	sof := bytes.Index(photo, []byte{255, 0xc0})
	if sof < 0 {
		t.Fatal("fixture has no baseline frame")
	}
	for _, c := range []struct {
		height, width uint16
		bounded       bool
	}{
		{65535, 65535, false},
		{65500, 65500, false}, // The product of these does not fit 32 bits.
		{46341, 46341, false},
		{10000, 10001, false},
		{10000, 10000, true},
		{1, 1, true},
		{16, 65501, false},
		{65501, 16, false},
		{16, 65500, true},
	} {
		// SOFn: length(2) precision(1) height(2) width(2).
		sized := slices.Clone(photo)
		binary.BigEndian.PutUint16(sized[sof+5:], c.height)
		binary.BigEndian.PutUint16(sized[sof+7:], c.width)
		_, err := decodeRaster(bytes.NewReader(sized))
		if refused := err != nil && strings.Contains(err.Error(), "pixel bound"); refused == c.bounded {
			t.Errorf("frame of %dx%d: %v", c.width, c.height, err)
		}
	}
}

// The letters decide the hemisphere. Without a known letter the photo has no
// location.
func TestGPSReference(t *testing.T) {
	for _, c := range []struct {
		lat, lng string
		want     []float64
	}{
		{"N", "E", []float64{50.5, 120.25}},
		{"S", "W", []float64{-50.5, -120.25}},
		{"N", "", nil},
		{"", "W", nil},
		{"n", "w", nil},
		{"W", "N", nil},
		{"North", "West", nil},
	} {
		order := binary.BigEndian
		got, err := readTIFF(tiff(order, nil, nil, location(order, c.lat, 50.5, c.lng, 120.25)))
		if c.want == nil && err == nil {
			t.Errorf("letters %q %q: location %v %v, want none", c.lat, c.lng, *got.GPSLatitude, *got.GPSLongitude)
		}
		if c.want != nil && (err != nil || *got.GPSLatitude != c.want[0] || *got.GPSLongitude != c.want[1]) {
			t.Errorf("letters %q %q: %v, want %v", c.lat, c.lng, err, c.want)
		}
	}
}

// Whatever the bytes, the parser does not panic. An accepted photo has a
// location on Earth, and optics that the columns and public JSON can hold.
func FuzzJPEGCamera(f *testing.F) {
	photo, err := os.ReadFile("testdata/geotagged.jpg")
	if err != nil {
		f.Fatal(err)
	}
	f.Add(photo)
	add := func(exif []byte) { f.Add(withSegments(photo[:2], segment(0xe1, "Exif\x00\x00", exif))) }
	r := rand.New(rand.NewPCG(1, 2))
	whole, _ := randomEXIF(r)
	for cut := range whole {
		add(whole[:cut])
	}
	for range 1000 {
		exif, _ := randomEXIF(r)
		for range 1 + r.IntN(4) {
			exif[r.IntN(len(exif))] = byte(r.IntN(256))
		}
		add(exif)
	}
	order := binary.LittleEndian
	for _, value := range []float64{math.NaN(), math.Inf(1), -50, 1e300, 5e-324, 50} {
		double := order.AppendUint64(nil, math.Float64bits(value))
		optics := []entry{{0x829a, 12, double}, {0x829d, 12, double}, {0x8827, 4, []byte{0xff, 0xff, 0xff, 0xff}}}
		gps := location(order, "N", 50, "W", 120)
		add(tiff(order, nil, optics, gps))
		gps[1] = entry{2, 12, slices.Concat(double, double, double)}
		add(tiff(order, nil, nil, gps))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		c, err := jpegCamera(bytes.NewReader(data))
		if err != nil {
			return
		}
		if !(math.Abs(*c.GPSLatitude) <= 90 && math.Abs(*c.GPSLongitude) <= 180) {
			t.Fatalf("location %v %v", *c.GPSLatitude, *c.GPSLongitude)
		}
		for name, value := range map[string]*float64{"f-number": c.FNumber, "exposure": c.ExposureTime} {
			if value != nil && !(*value == 0 || *value > 1e-10 && *value < 1e10) {
				t.Fatalf("%s %v", name, *value)
			}
		}
		for name, value := range map[string]*int{"ISO": c.ISO, "focal length": c.FocalLengthIn35mmFormat} {
			if value != nil && (*value < 0 || *value > math.MaxInt32) {
				t.Fatalf("%s %d does not fit its column", name, *value)
			}
		}
	})
}
