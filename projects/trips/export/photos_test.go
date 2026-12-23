package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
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

// complete reads the public manifest as the site does. It fails when a payload
// is absent or has other bytes than its name says, when a trip shows a photo
// that the manifest lacks, when a photo holds more than a still image, or when
// the photos have other sizes than the manifest says.
func complete(t *testing.T, bucket string) {
	t.Helper()
	var manifest struct {
		Files struct {
			Index string
			Trips map[string]string
		}
		Images                    []string
		PhotoBytes, PhotoMaxBytes int
	}
	readJSON(t, filepath.Join(bucket, "latest.json"), &manifest)
	photo := regexp.MustCompile(`img_\w+\.jpg`)
	for _, key := range []string{manifest.Files.Index, manifest.Files.Trips["yukon"]} {
		data, err := os.ReadFile(filepath.Join(bucket, key))
		if err != nil || !strings.HasSuffix(key, fmt.Sprintf("-%x.json", sha256.Sum256(data))) {
			t.Fatalf("payload %s: %v", key, err)
		}
		for _, shown := range photo.FindAllString(string(data), -1) {
			if !slices.Contains(manifest.Images, shown) {
				t.Fatalf("%s shows %s, which is absent from the manifest", key, shown)
			}
		}
	}
	total, largest := 0, 0
	for _, key := range manifest.Images {
		for _, preset := range []string{"thumb", "gallery", "preview", "display", "full"} {
			data, err := os.ReadFile(filepath.Join(bucket, "trips/photos", key, preset+".webp"))
			if err != nil {
				t.Fatal(err)
			}
			kinds := chunkKinds(data)
			if len(kinds) == 0 || slices.ContainsFunc(kinds, func(kind string) bool { return !slices.Contains(still, kind) }) {
				t.Fatalf("public photo %s/%s holds chunks %q", key, preset, kinds)
			}
			total += len(data)
			largest = max(largest, len(data))
		}
	}
	if manifest.PhotoBytes != total || manifest.PhotoMaxBytes != largest {
		t.Fatalf("manifest has %d photo bytes, at most %d in one, want %d and %d", manifest.PhotoBytes, manifest.PhotoMaxBytes, total, largest)
	}
}

// A container passes only when each chunk belongs to a still image, whatever
// the chunks hold. A cut or an extra byte makes it fail.
func TestPublicPhotoHoldsOnlyAStillImage(t *testing.T) {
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
	for range 3000 {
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
		}
	}
	if accepted < 300 {
		t.Fatalf("only %d of 3000 containers passed, so the property says little", accepted)
	}
}

// Each run checks the derivatives that are public already. It replaces the ones
// that an older check let through, and leaves the good ones alone.
func TestExportReplacesPublicDerivative(t *testing.T) {
	db, bucket := setup(t)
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
}

// Whichever rclone call fails, the public manifest names only complete payloads
// and the next run finishes the publication.
func TestInterruptedPublication(t *testing.T) {
	db, bucket := setup(t)
	if err := export(context.Background(), db, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	for call := 1; ; call++ {
		// Each round changes the trip, removes one photo and spoils another.
		if _, err := db.Exec(`UPDATE trips.trips SET title=$1 WHERE slug='yukon'`, fmt.Sprint("Yukon ", call)); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(filepath.Join(bucket, "trips/photos/img_public.jpg")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bucket, "trips/photos/img_cover.jpg/full.webp"), container("VP8 ab", "EXIFgps"), 0o600); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(filepath.Join(bucket, "latest.json"))
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("FAKE_FAIL_AT", fmt.Sprint(count("rclone")+call))
		failed := export(context.Background(), db, t.TempDir())
		t.Setenv("FAKE_FAIL_AT", "")
		after, err := os.ReadFile(filepath.Join(bucket, "latest.json"))
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != string(before) {
			complete(t, bucket)
		}
		if failed == nil {
			if call <= 4 {
				t.Fatalf("the export made only %d rclone calls", call-1)
			}
			return
		}
		if err := export(context.Background(), db, t.TempDir()); err != nil {
			t.Fatalf("export after an interruption at call %d: %v", call, err)
		}
		complete(t, bucket)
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
