package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"math"
	"math/rand/v2"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

type byteOrder interface {
	binary.ByteOrder
	binary.AppendByteOrder
}

// An entry is one EXIF value: ASCII (2), SHORT (3), LONG (4), RATIONAL (5),
// UNDEFINED (7) or DOUBLE (12).
type entry struct {
	tag, kind uint16
	data      []byte
}

var widths = map[uint16]int{2: 1, 3: 2, 4: 4, 5: 8, 7: 1, 12: 8}

// tiff builds an EXIF block with a root, an EXIF and a GPS directory.
func tiff(order byteOrder, root, exif, gps []entry) []byte {
	size := func(entries []entry) int { return 2 + 12*len(entries) + 4 }
	pointer := func(tag uint16, offset int) entry {
		return entry{tag, 4, order.AppendUint32(nil, uint32(offset))}
	}
	exifAt := 8 + size(root) + 2*12
	gpsAt := exifAt + size(exif)
	valuesAt := gpsAt + size(gps)
	root = append([]entry{pointer(0x8769, exifAt), pointer(0x8825, gpsAt)}, root...)
	block := []byte("II")
	if order.Uint16([]byte{0, 1}) == 1 {
		block = []byte("MM")
	}
	block = order.AppendUint32(order.AppendUint16(block, 42), 8)
	var values []byte
	for _, entries := range [][]entry{root, exif, gps} {
		block = order.AppendUint16(block, uint16(len(entries)))
		for _, e := range entries {
			block = order.AppendUint16(order.AppendUint16(block, e.tag), e.kind)
			block = order.AppendUint32(block, uint32(len(e.data)/widths[e.kind]))
			if len(e.data) > 4 {
				block = order.AppendUint32(block, uint32(valuesAt+len(values)))
				values = append(values, e.data...)
			} else {
				block = append(block, append(slices.Clone(e.data), make([]byte, 4-len(e.data))...)...)
			}
		}
		block = order.AppendUint32(block, 0)
	}
	return append(block, values...)
}

// location writes positive degrees as degrees, minutes and seconds.
func location(order byteOrder, latRef string, lat float64, lngRef string, lng float64) []entry {
	rationals := func(value float64) (data []byte) {
		degrees, rest := math.Modf(value)
		minutes, rest := math.Modf(rest * 60)
		for _, part := range []float64{degrees, minutes, rest * 60} {
			data = order.AppendUint32(order.AppendUint32(data, uint32(math.Round(part*1e6))), 1e6)
		}
		return data
	}
	return []entry{
		{1, 2, []byte(latRef + "\x00")},
		{2, 5, rationals(lat)},
		{3, 2, []byte(lngRef + "\x00")},
		{4, 5, rationals(lng)},
	}
}

// A shot is what the service keeps of a photo.
type shot struct {
	lat, lng, aperture float64
	exposure, iso, mm  uint32 // The exposure is 1/n seconds.
	taken              time.Time
}

// randomEXIF writes a shot, with private text in the other tags that a camera
// or an editor fills: names, notes, serial numbers and places.
func randomEXIF(r *rand.Rand) ([]byte, shot) {
	var order byteOrder = binary.LittleEndian
	if r.IntN(2) == 0 {
		order = binary.BigEndian
	}
	zone, _ := time.LoadLocation("America/Vancouver")
	s := shot{
		r.Float64() * 90, r.Float64() * 180, float64(10+r.IntN(200)) / 10,
		2 + r.Uint32N(8000), 50 + r.Uint32N(60000), 10 + r.Uint32N(600),
		time.Date(1990+r.IntN(40), time.July, 1+r.IntN(31), r.IntN(24), r.IntN(60), r.IntN(60), 0, zone),
	}
	private := func(kind uint16, tags ...uint16) (entries []entry) {
		for _, tag := range tags {
			entries = append(entries, entry{tag, kind, fmt.Appendf(nil, "private %x\x00", tag)})
		}
		return entries
	}
	rational := func(n, d uint32) []byte { return order.AppendUint32(order.AppendUint32(nil, n), d) }
	optics := append(
		private(7, 0x927c, 0x9286),
		entry{0x9003, 2, []byte(s.taken.Format("2006:01:02 15:04:05") + "\x00")},
		entry{0x829a, 5, rational(1, s.exposure)},
		entry{0x829d, 5, rational(uint32(math.Round(s.aperture*10)), 10)},
		entry{0x8827, 3, order.AppendUint16(nil, uint16(s.iso))},
		entry{0xa405, 4, order.AppendUint32(nil, s.mm)},
	)
	latRef, lngRef := "N", "E"
	lat, lng := s.lat, s.lng
	if r.IntN(2) == 0 {
		latRef, s.lat = "S", -s.lat
	}
	if r.IntN(2) == 0 {
		lngRef, s.lng = "W", -s.lng
	}
	return tiff(
		order,
		private(2, 0x10e, 0x10f, 0x110, 0x131, 0x13b, 0x8298),
		append(optics, private(2, 0xa420, 0xa430, 0xa431, 0xa435)...),
		append(location(order, latRef, lat, lngRef, lng), private(7, 0x1b, 0x1c)...),
	), s
}

func segment(marker byte, name string, data []byte) []byte {
	head := binary.BigEndian.AppendUint16([]byte{0xff, marker}, uint16(2+len(name)+len(data)))
	return slices.Concat(head, []byte(name), data)
}

// withSegments puts segments behind the start marker of a JPEG file.
func withSegments(photo []byte, segments ...[]byte) []byte {
	return slices.Concat(photo[:2], slices.Concat(segments...), photo[2:])
}

// The point and the response hold the shot. They hold nothing else from the
// photo, whatever its EXIF, XMP, IPTC, ICC, comment or trailing bytes say. The
// private original keeps every byte.
func TestPointHoldsOnlyTheShot(t *testing.T) {
	s, db := setup(t)
	photo := fixture(t, "no_gps.jpg")
	r := rand.New(rand.NewPCG(1, 2))
	for range 40 {
		exif, want := randomEXIF(r)
		segments := [][]byte{
			segment(0xe1, "Exif\x00\x00", exif),
			segment(0xe1, "http://ns.adobe.com/xap/1.0/\x00", []byte(`<exif:GPSLatitude>1,2.3N</exif:GPSLatitude><dc:creator>private`)),
			segment(0xed, "Photoshop 3.0\x00", []byte("8BIM\x04\x04private byline")),
			segment(0xe2, "ICC_PROFILE\x00", []byte("private profile")),
			segment(0xfe, "", []byte("private comment")),
		}
		r.Shuffle(len(segments), func(i, j int) { segments[i], segments[j] = segments[j], segments[i] })
		data := append(withSegments(photo, segments...), "private trailer"...)
		status, out := upload(t, s, "trip=yukon&tags=lake&source=camera", data)
		if status != 201 {
			t.Fatalf("upload of %+v: %d %v", want, status, out)
		}
		var row []byte
		if err := db.QueryRow(`SELECT to_jsonb(p) FROM trips.points p WHERE id=$1`, out["id"]).Scan(&row); err != nil {
			t.Fatal(err)
		}
		if text := string(row) + fmt.Sprint(out); strings.Contains(text, "private") {
			t.Fatalf("the point holds private text: %s", text)
		}
		var point struct {
			Lat, Lng, Aperture float64
			Light_value        float64
			ISO                uint32
			Focal_length_35mm  uint32
			Shutter_speed      string
			Taken_at           time.Time
		}
		if err := json.Unmarshal(row, &point); err != nil {
			t.Fatal(err)
		}
		light := 2*math.Log2(want.aperture) + math.Log2(float64(want.exposure)) - math.Log2(float64(want.iso)/100)
		if math.Abs(point.Lat-want.lat) > 6e-6 || math.Abs(point.Lng-want.lng) > 6e-6 || !point.Taken_at.Equal(want.taken) ||
			point.Aperture != want.aperture || point.ISO != want.iso || point.Focal_length_35mm != want.mm ||
			point.Shutter_speed != fmt.Sprint("1/", want.exposure) || math.Abs(point.Light_value-light) > 0.051 {
			t.Fatalf("point %s, want %+v with light value %.2f", row, want, light)
		}
		if stored, err := os.ReadFile(filepath.Join(s.originals, out["image"].(string))); err != nil || !bytes.Equal(stored, data) {
			t.Fatalf("the original changed (%v)", err)
		}
	}
}

// fakeExiftool prints the EXIF chunk of a PNG or WebP file.
func fakeExiftool(args []string) int {
	data, err := os.ReadFile(args[len(args)-1])
	if i := bytes.Index(data, []byte("eXIf")); i >= 0 {
		os.Stdout.Write(data[i+4:][:binary.BigEndian.Uint32(data[i-4:])])
	} else if i := bytes.Index(data, []byte("EXIF")); i >= 0 {
		os.Stdout.Write(data[i+8:][:binary.LittleEndian.Uint32(data[i+4:])])
	}
	if err != nil {
		return 1
	}
	return 0
}

// The first frame of a WebP file tells the fake tools what is wrong with it.
const (
	cutFrame   = "cut frame"
	manyFrames = "more frames than the disk can hold"
	slowHeader = "slow header"
	slowFrame  = "slow frame"
)

// firstFrame reads an extended WebP file for a tool that asks for its first frame.
func firstFrame(name string) []byte {
	path, webp := strings.CutPrefix(name, "webp:")
	path, one := strings.CutSuffix(path, "[0]")
	data, err := os.ReadFile(path)
	if err != nil || !webp || !one || !bytes.HasPrefix(data[8:], []byte("WEBPVP8X")) {
		fmt.Fprintln(os.Stderr, errors.Join(err, errors.New("no WebP canvas")))
		os.Exit(1)
	}
	return data
}

// fakeIdentify prints the canvas size of an extended WebP file with -ping. Like
// ImageMagick 7.1.2, it does not decode the frame without -ping either.
func fakeIdentify(args []string) int {
	options, data := args[:len(args)-1], firstFrame(args[len(args)-1])
	if bytes.Contains(data, []byte(slowHeader)) {
		time.Sleep(10 * time.Second)
	}
	if len(options) == 0 {
		return 0
	}
	if !slices.Equal(options, []string{"-ping", "-format", "%w %h"}) {
		fmt.Fprintln(os.Stderr, "unknown options", options)
		return 1
	}
	side := func(at int) uint32 { return binary.LittleEndian.Uint32(append(slices.Clone(data[at:at+3]), 0)) + 1 }
	fmt.Print(side(24), " ", side(27))
	return 0
}

// fakeConvert decodes every frame of a WebP file and writes no image. Like
// ImageMagick, it takes all the disk that it needs unless it has a limit, and
// removes its pixel cache on SIGTERM.
func fakeConvert(args []string) int {
	limited := len(args) > 3 && slices.Equal(args[:3], []string{"-limit", "disk", "2GB"})
	if limited {
		args = args[3:]
	}
	if len(args) != 2 || args[1] != "null:" {
		fmt.Fprintln(os.Stderr, "unknown options", args)
		return 1
	}
	data := firstFrame(args[0])
	if bytes.Contains(data, []byte(cutFrame)) || limited && bytes.Contains(data, []byte(manyFrames)) {
		return 1
	}
	if bytes.Contains(data, []byte(slowFrame)) {
		stopped := make(chan os.Signal, 1)
		signal.Notify(stopped, syscall.SIGTERM)
		cache, err := os.CreateTemp("", "magick-*")
		if err != nil {
			return 1
		}
		defer os.Remove(cache.Name())
		select {
		case <-stopped:
			return 1
		case <-time.After(10 * time.Second):
		}
	}
	return 0
}

// useFakes puts the fake tools first on PATH.
func useFakes(t *testing.T) {
	t.Helper()
	tools := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"exiftool", "identify", "convert"} {
		if err := os.Symlink(self, filepath.Join(tools, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", tools+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func webpFile(width, height uint32, exif []byte, frame string) []byte {
	canvas := append([]byte{8, 0, 0, 0}, binary.LittleEndian.AppendUint32(nil, width-1)[:3]...)
	canvas = append(canvas, binary.LittleEndian.AppendUint32(nil, height-1)[:3]...)
	body := []byte("WEBP")
	for _, chunk := range []struct {
		kind string
		data []byte
	}{{"VP8X", canvas}, {"VP8 ", append([]byte(frame), make([]byte, 200)...)}, {"EXIF", exif}} {
		body = binary.LittleEndian.AppendUint32(append(body, chunk.kind...), uint32(len(chunk.data)))
		body = append(body, chunk.data...)
	}
	return slices.Concat([]byte("RIFF"), binary.LittleEndian.AppendUint32(nil, uint32(len(body))), body)
}

func pngChunk(kind string, data []byte) []byte {
	body := slices.Concat([]byte(kind), data)
	return binary.BigEndian.AppendUint32(slices.Concat(binary.BigEndian.AppendUint32(nil, uint32(len(data))), body), crc32.ChecksumIEEE(body))
}

// PNG and WebP uploads follow the rules of JPEG uploads: a complete file, a
// location in EXIF, and a raster that the exporter can render.
func TestPNGAndWebP(t *testing.T) {
	s, db := setup(t)
	useFakes(t)
	exif := tiff(binary.BigEndian, nil, nil, location(binary.BigEndian, "N", 50.5, "W", 120.25))
	var raster bytes.Buffer
	if err := png.Encode(&raster, image.NewRGBA(image.Rect(0, 0, 200, 200))); err != nil {
		t.Fatal(err)
	}
	// The header is the first 33 bytes: the signature and the IHDR chunk.
	pngFile := func(width, height uint32, chunks ...[]byte) []byte {
		size := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, width), height)
		header := pngChunk("IHDR", append(size, raster.Bytes()[24:29]...))
		return slices.Concat(raster.Bytes()[:8], header, slices.Concat(chunks...), raster.Bytes()[33:])
	}
	located, bare := pngFile(200, 200, pngChunk("eXIf", exif)), pngFile(200, 200)
	damaged := bytes.Replace(located, []byte("IDAT"), []byte("IDAt"), 1)
	webp := webpFile(4000, 3000, exif, "")
	var large bytes.Buffer
	if err := png.Encode(&large, image.NewPaletted(image.Rect(0, 0, 10000, 10000), color.Palette{color.Black, color.White})); err != nil {
		t.Fatal(err)
	}
	largest := slices.Concat(large.Bytes()[:33], pngChunk("eXIf", exif), large.Bytes()[33:])
	for _, c := range []struct {
		name   string
		data   []byte
		status int
	}{
		{"PNG", located, 201},
		{"PNG without EXIF", bare, 422},
		{"PNG with a bad checksum", damaged, 422},
		{"PNG without its end", located[:len(located)-12], 422},
		{"PNG of 100 megapixels", largest, 201},
		{"PNG with too few pixels", pngFile(200, 201, pngChunk("eXIf", exif)), 422},
		{"PNG above the pixel bound", pngFile(10000, 10001, pngChunk("eXIf", exif)), 422},
		{"PNG with an overflow", pngFile(1<<31-1, 1<<31-1, pngChunk("eXIf", exif)), 422},
		{"WebP", webp, 201},
		{"WebP without EXIF", webpFile(4000, 3000, nil, ""), 422},
		{"WebP with a cut frame", webpFile(4000, 3000, exif, cutFrame), 422},
		{"WebP with too many frames for the disk", webpFile(4000, 3000, exif, manyFrames), 422},
		{"WebP shorter than its header says", webp[:len(webp)-1], 422},
		{"WebP above the pixel bound", webpFile(10000, 10001, exif, ""), 422},
		{"WebP without a canvas", bytes.Replace(webp, []byte("VP8X"), []byte("VP8Y"), 1), 422},
	} {
		if _, err := db.Exec(`DELETE FROM trips.points`); err != nil {
			t.Fatal(err)
		}
		if status, out := upload(t, s, "trip=yukon", c.data); status != c.status {
			t.Errorf("%s: %d %v, want %d", c.name, status, out, c.status)
			continue
		}
		var points int
		if err := db.QueryRow(`SELECT count(*) FROM trips.points WHERE lat=50.5 AND lng=-120.25`).Scan(&points); err != nil || (points == 1) != (c.status == 201) {
			t.Errorf("%s: %d points (%v)", c.name, points, err)
		}
	}
}
