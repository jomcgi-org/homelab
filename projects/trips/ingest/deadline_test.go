package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// emptyScans is a progressive JPEG of 1.4 MB that decodes for about 10 seconds.
// Each of its scans has 12 bytes and visits 4096 blocks, but changes none.
func emptyScans() []byte {
	// The only Huffman code is a run of 1<<12 or more blocks without coefficients.
	codes := append([]byte{0x10, 1}, append(make([]byte, 15), 0xc0)...)
	scan := append(segment(0xda, "", []byte{1, 1, 0, 1, 63, 0}), 0, 7)
	return slices.Concat(
		[]byte{0xff, 0xd8},
		segment(0xdb, "", append([]byte{0}, bytes.Repeat([]byte{1}, 64)...)),
		segment(0xc2, "", []byte{8, 2, 0, 2, 0, 1, 1, 0x11, 0}), // 512x512, one component
		segment(0xc4, "", codes),
		bytes.Repeat(scan, 120_000),
		[]byte{0xff, 0xd9},
	)
}

// A slow photo gives up its turn when its request ends or its time is over. The
// next upload then succeeds, and the pod holds no pixel cache of the slow photo.
func TestDecodeEnds(t *testing.T) {
	s, _ := setup(t)
	useFakes(t)
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	normal := decodeTime
	t.Cleanup(func() { decodeTime = normal })
	order := binary.BigEndian
	exif := tiff(order, nil, nil, location(order, "N", 50.5, "W", 120.25))
	for _, c := range []struct {
		name   string
		photo  []byte
		closed bool // The client closes its request.
	}{
		{"JPEG of a closed request", emptyScans(), true},
		{"JPEG", emptyScans(), false},
		{"WebP of a closed request", webpFile(4000, 3000, exif, slowFrame), true},
		{"WebP", webpFile(4000, 3000, exif, slowFrame), false},
		{"WebP with a slow header", webpFile(4000, 3000, exif, slowHeader), false},
	} {
		const limit = 100 * time.Millisecond
		ctx, end := context.WithCancel(t.Context())
		if decodeTime = limit; c.closed {
			decodeTime = normal
			time.AfterFunc(limit, end)
		}
		began, slow := time.Now(), make(chan int, 1)
		go func() {
			status, _ := uploadUntil(ctx, t, s, "trip=yukon", c.photo)
			slow <- status
		}()
		time.Sleep(limit / 4) // The slow photo takes the first turn.
		if status, out := upload(t, s, "trip=yukon", fixture(t, "geotagged.jpg")); status != 201 {
			t.Errorf("%s: the next upload got %d %v", c.name, status, out)
		}
		if status := <-slow; !c.closed && status != 503 {
			t.Errorf("%s: %d after the decode time, want 503", c.name, status)
		}
		if took := time.Since(began); took > 5*time.Second {
			t.Fatalf("%s: the next upload waited for %v", c.name, took)
		}
		if caches, _ := filepath.Glob(filepath.Join(scratch, "*")); len(caches) != 0 {
			t.Errorf("%s: %v stay on disk", c.name, caches)
		}
		end()
	}
}
