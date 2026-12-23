package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// still lists the chunks of a still image without metadata.
var still = []string{"VP8 ", "VP8L", "VP8X", "ALPH"}

// chunkKinds lists the chunks of a WebP file, or nothing when it is damaged.
func chunkKinds(data []byte) (kinds []string) {
	for rest := data[min(12, len(data)):]; len(rest) > 0; {
		if len(rest) < 8 {
			return nil
		}
		size := int(binary.LittleEndian.Uint32(rest[4:]))
		if size += 8 + size%2; size > len(rest) {
			return nil
		}
		kinds = append(kinds, string(rest[:4]))
		rest = rest[size:]
	}
	return kinds
}

// shown is the payload of one trip.
type shown struct {
	Trip   object
	Points []object
}

// complete reads the public data as projects/jomcgi-site/data/trips.mjs does,
// which refuses all trips when one rule does not hold. It fails when a payload is
// absent or has other bytes than its name says, when a trip shows a photo that
// the manifest lacks, when a photo holds more than a still image, lies on its side
// or is too large, or when the manifest counts the photos wrong. It returns the
// trips in the order of the index, and the photos.
func complete(t *testing.T, bucket string) (trips []shown, images []string) {
	t.Helper()
	var manifest struct {
		AsOf           time.Time
		RefreshSeconds int
		Files          struct {
			Index string
			Trips map[string]string
		}
		Images                                                 []string
		PhotoCount, PhotoAssetCount, PhotoBytes, PhotoMaxBytes int
		PhotoMode, PhotoBase                                   string
	}
	readJSON(t, filepath.Join(bucket, "latest.json"), &manifest)
	if time.Since(manifest.AsOf) > time.Hour || manifest.RefreshSeconds != 86400 || manifest.PhotoMode != "snapshot" || manifest.PhotoBase != "/data/trips/photos" {
		t.Fatalf("the site refuses the manifest %+v", manifest)
	}
	photo := regexp.MustCompile(`img_[\w-]+\.jpg`)
	read := func(key, name string, payload any) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(bucket, key))
		if err != nil || !regexp.MustCompile(`^trips/v/`+name+`-[a-f0-9]{64}\.json$`).MatchString(key) || !strings.HasSuffix(key, fmt.Sprintf("-%x.json", sha256.Sum256(data))) {
			t.Fatalf("payload %s: %v", key, err)
		}
		for _, shown := range photo.FindAllString(string(data), -1) {
			if !slices.Contains(manifest.Images, shown) {
				t.Fatalf("%s shows %s, which is absent from the manifest", key, shown)
			}
		}
		readJSON(t, filepath.Join(bucket, key), payload)
	}
	var index struct {
		Count int
		Trips []struct{ Slug string }
	}
	read(manifest.Files.Index, "index", &index)
	if index.Trips == nil || index.Count != len(index.Trips) || index.Count != len(manifest.Files.Trips) {
		t.Fatalf("the index has %+v, and the manifest has %d trips", index, len(manifest.Files.Trips))
	}
	for _, entry := range index.Trips {
		var trip shown
		if read(manifest.Files.Trips[entry.Slug], "trip/[A-Za-z0-9_%~-]+", &trip); trip.Trip["slug"] != entry.Slug || trip.Points == nil {
			t.Fatalf("the payload of trip %q holds %v", entry.Slug, trip)
		}
		trips = append(trips, trip)
	}
	total, largest := 0, 0
	for _, key := range manifest.Images {
		for _, name := range []string{"thumb", "gallery", "preview", "display", "full"} {
			data, err := os.ReadFile(filepath.Join(bucket, "trips/photos", key, name+".webp"))
			if err != nil {
				t.Fatal(err)
			}
			kinds := chunkKinds(data)
			if len(kinds) == 0 || slices.ContainsFunc(kinds, func(kind string) bool { return !slices.Contains(still, kind) }) {
				t.Fatalf("public photo %s/%s holds chunks %q", key, name, kinds)
			}
			i := slices.IndexFunc(presets, func(p preset) bool { return p.name == name })
			if look := "upright, at most " + presets[i].geometry; !strings.Contains(string(data), look) {
				t.Fatalf("public photo %s/%s is %q, want %s", key, name, data, look)
			}
			total += len(data)
			largest = max(largest, len(data))
		}
	}
	if manifest.PhotoCount != len(manifest.Images) || manifest.PhotoAssetCount != 5*len(manifest.Images) || manifest.PhotoBytes != total || manifest.PhotoMaxBytes != largest {
		t.Fatalf("manifest %+v, want %d photos with %d bytes, at most %d in one", manifest, len(manifest.Images), total, largest)
	}
	return trips, manifest.Images
}

// A container passes only when each chunk belongs to a still image, whatever
// the chunks hold. A cut, an extra byte or another file type makes it fail, also
// when the size in the header is right.
func TestPublicPhotoHoldsOnlyAStillImage(t *testing.T) {
	t.Parallel()
	kinds := []string{"VP8 ", "VP8 ", "VP8L", "VP8X", "ALPH", "EXIF", "XMP ", "ICCP", "ANIM", "ANMF", "IPTC", "vp8 "}
	path := filepath.Join(t.TempDir(), "photo.webp")
	accepts := func(data []byte) bool {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		size, err := webpSize(path)
		if err == nil && size != int64(len(data)) {
			t.Fatalf("size %d of %d bytes", size, len(data))
		}
		return err == nil
	}
	r := rand.New(rand.NewPCG(1, 2))
	accepted := 0
	for range 1500 {
		var chunks []string
		image, clean := false, true
		for range r.IntN(4) {
			kind := kinds[r.IntN(len(kinds))]
			body := strings.Repeat("private ", 3)[:1+r.IntN(20)]
			if kind == "VP8X" && r.IntN(4) > 0 {
				body = "0123456789"
			}
			image = image || kind == "VP8 " || kind == "VP8L"
			clean = clean && slices.Contains(still, kind) && (kind != "VP8X" || len(body) == 10)
			chunks = append(chunks, kind+body)
		}
		data := container(chunks...)
		if got := accepts(data); got != (image && clean) {
			t.Fatalf("chunks %q accepted: %t", chunks, got)
		}
		if image && clean {
			accepted++
			if cut := r.IntN(len(data)); accepts(data[:cut]) {
				t.Fatalf("chunks %q accepted after a cut at byte %d", chunks, cut)
			}
			if accepts(append(data, "private"...)) {
				t.Fatalf("chunks %q accepted with bytes after the image", chunks)
			}
			// The same damage with the right size in the header.
			sized := func(data []byte) []byte {
				data = slices.Clone(data)
				binary.LittleEndian.PutUint32(data[4:], uint32(len(data)-8))
				return data
			}
			cut := 12 + r.IntN(len(data)-12)
			left := chunkKinds(data[:cut])
			if want := slices.Contains(left, "VP8 ") || slices.Contains(left, "VP8L"); accepts(sized(data[:cut])) != want {
				t.Fatalf("chunks %q accepted after a cut at byte %d with the right size: %t", chunks, cut, !want)
			}
			if accepts(sized(append(data, "private"...))) {
				t.Fatalf("chunks %q accepted with bytes after the image and the right size", chunks)
			}
			other := slices.Clone(data)
			if other[[]int{0, 1, 2, 3, 8, 9, 10, 11}[r.IntN(8)]]++; accepts(other) {
				t.Fatalf("a file that starts with %q accepted", other[:12])
			}
		}
	}
	for _, empty := range []string{"VP8 ", "VP8L"} {
		if accepts(container(empty)) {
			t.Errorf("a %q chunk without an image accepted", empty)
		}
	}
	if accepted < 150 {
		t.Fatalf("only %d of 1500 containers passed, so the property says little", accepted)
	}
}

// Each run checks the derivatives that are public already. It replaces the ones
// that an older check let through, and leaves the good ones alone.
func TestExportReplacesPublicDerivative(t *testing.T) {
	db, bucket := setup(t)
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	if err := export(context.Background(), db, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	bad := map[string][]byte{
		"full":    container("VP8 ab", "EXIFgps"),
		"display": container("ICCPserial", "VP8 ab"),
		"gallery": container("VP8 ab")[:20],
		"thumb":   {},
	}
	for preset, data := range bad {
		if err := os.WriteFile(filepath.Join(bucket, "trips/photos/img_public.jpg", preset+".webp"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before := count("convert")
	if err := export(context.Background(), db, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	complete(t, bucket)
	if renders := count("convert") - before - 1; renders != len(bad) {
		t.Fatalf("second export rendered %d derivatives, want the %d refused ones", renders, len(bad))
	}
	// The log has one line for each of them, and none for a new photo.
	for preset := range bad {
		if !strings.Contains(logged.String(), "img_public.jpg/"+preset+".webp: ") {
			t.Errorf("the log does not name the refused derivative %s", preset)
		}
	}
	if lines := strings.Count(logged.String(), "\n"); lines != len(bad) {
		t.Errorf("%d lines in the log, want %d: %s", lines, len(bad), logged.String())
	}
}

// Whichever rclone call fails, the exporter returns 1 and leaves the manifest
// alone. The next run finishes the publication.
func TestInterruptedPublication(t *testing.T) {
	db, bucket := setup(t)
	p := publication{t, db, bucket}
	p.run()
	for call := 1; ; call++ {
		// Each round is a day later. It changes the trip, removes one derivative and
		// spoils another. From the second round, old payloads are there to delete.
		p.nextDay()
		title := fmt.Sprint("Yukon ", call)
		p.exec(`UPDATE trips.trips SET title=$1 WHERE slug='yukon'`, title)
		if err := os.Remove(filepath.Join(bucket, "trips/photos/img_public.jpg/thumb.webp")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bucket, "trips/photos/img_cover.jpg/full.webp"), container("VP8 ab", "EXIFgps"), 0o600); err != nil {
			t.Fatal(err)
		}
		before, start := p.manifest(), count("rclone")
		t.Setenv("FAKE_FAIL_AT", fmt.Sprint(start+call))
		code, out := process(t)
		t.Setenv("FAKE_FAIL_AT", "")
		calls, changed := count("rclone")-start-1, p.manifest() != before
		if call <= calls {
			if code != 1 || !strings.Contains(out, "Trips export failed: ") || changed {
				t.Fatalf("call %d fails: the exporter returns %d, new manifest %t: %s", call, code, changed, out)
			}
			p.run()
		} else if code != 0 || calls < 7 {
			t.Fatalf("no call fails: the exporter returns %d after %d calls, want 0 after 7 or more: %s", code, calls, out)
		}
		if trips, _ := complete(t, bucket); trips[0].Trip["title"] != title {
			t.Fatalf("the public trip is %v after the failure of call %d, want %s", trips[0].Trip, call, title)
		}
		if call > calls {
			return
		}
	}
}

// A photo that does not render stops the run. The batches before it stay
// public, so the next run renders only the rest.
func TestInterruptedExportResumes(t *testing.T) {
	db, bucket := setup(t)
	defer func(n int) { photoBatch = n }(photoBatch)
	photoBatch = 1
	original := filepath.Join(os.Getenv("TRIPS_ORIGINALS"), "img_public.jpg")
	if err := os.WriteFile(original, []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := export(context.Background(), db, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "img_public.jpg/thumb.webp") || !strings.Contains(err.Error(), "no decode delegate") {
		t.Fatalf("export of a broken original: %v, want its key and the reason", err)
	}
	if err := os.WriteFile(original, []byte("repaired"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, scratch := count("convert"), t.TempDir()
	if err := export(context.Background(), db, scratch); err != nil {
		t.Fatal(err)
	}
	complete(t, bucket)
	if renders := count("convert") - before - 1; renders != len(presets) {
		t.Fatalf("the second export rendered %d derivatives, want %d", renders, len(presets))
	}
	if left := files(filepath.Join(scratch, "photos")); len(left) != 0 {
		t.Fatalf("%v stayed in scratch after their batch", left)
	}
}

// The site accepts a snapshot of at most 10,000 files, 1 GiB and 25 MiB a file.
func TestPhotoMode(t *testing.T) {
	t.Setenv("TRIPS_PUBLIC_BASE", "https://trips-data.example/")
	for _, c := range []struct {
		photos         int
		total, largest int64
		mode, base     string
	}{
		{0, 0, 0, "snapshot", "/data/trips/photos"},
		{2000, 1 << 30, 25 << 20, "snapshot", "/data/trips/photos"},
		{2001, 1 << 30, 25 << 20, "public", "https://trips-data.example/trips/photos"},
		{2000, 1<<30 + 1, 25 << 20, "public", "https://trips-data.example/trips/photos"},
		{2000, 1 << 30, 25<<20 + 1, "public", "https://trips-data.example/trips/photos"},
	} {
		if mode, base := photoMode(c.photos, c.total, c.largest); mode != c.mode || base != c.base {
			t.Errorf("%d photos, %d bytes, largest %d: %s at %s, want %s", c.photos, c.total, c.largest, mode, base, c.mode)
		}
	}
}
