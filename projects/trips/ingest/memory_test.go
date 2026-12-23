package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/jpeg"
	"runtime"
	"runtime/debug"
	"testing"
	"time"
)

// gate is a photo that waits at the start of its raster.
type gate struct {
	*bytes.Reader
	seeks         int
	started, open chan struct{}
}

func (g *gate) Seek(offset int64, whence int) (int64, error) {
	g.seeks++
	return g.Reader.Seek(offset, whence)
}

func (g *gate) Read(p []byte) (int, error) {
	if g.seeks == 2 {
		g.seeks++
		close(g.started)
		<-g.open
	}
	return g.Reader.Read(p)
}

// The pod has memory for one raster, so a second upload waits for the first, and
// its own decode time starts after the wait. A WebP file decodes in another
// process, which takes its turn with the others.
func TestOneRasterAtATime(t *testing.T) {
	s, _ := setup(t)
	useFakes(t)
	normal := decodeTime
	t.Cleanup(func() { decodeTime = normal })
	photo := fixture(t, "geotagged.jpg")
	order := binary.BigEndian
	webp := webpFile(4000, 3000, tiff(order, nil, nil, location(order, "N", 50.5, "W", 120.25)), "")
	const wait = 200 * time.Millisecond
	for _, c := range []struct {
		name   string
		second []byte
		time   time.Duration
	}{{"JPEG", photo, wait * 3 / 4}, {"WebP", webp, normal}} {
		first := &gate{Reader: bytes.NewReader(photo), started: make(chan struct{}), open: make(chan struct{})}
		decoded, uploaded := make(chan error, 1), make(chan int, 1)
		decodeTime = normal
		go func() {
			_, err := decodeRaster(t.Context(), first)
			decoded <- err
		}()
		<-first.started
		decodeTime = c.time
		go func() {
			status, _ := upload(t, s, "trip=yukon", c.second)
			uploaded <- status
		}()
		select {
		case status := <-uploaded:
			t.Errorf("%s: two rasters are in memory", c.name)
			uploaded <- status
		case <-time.After(wait):
		}
		close(first.open)
		if err := <-decoded; err != nil {
			t.Error(err)
		}
		if status := <-uploaded; status != 201 {
			t.Errorf("%s: the second upload got %d", c.name, status)
		}
	}
}

// The next raster starts with the memory of the last one free. ImageMagick can
// decode it, so the memory must go back to the pod.
func TestRasterIsFreed(t *testing.T) {
	var photo bytes.Buffer
	if err := jpeg.Encode(&photo, image.NewGray(image.Rect(0, 0, 6000, 6000)), nil); err != nil {
		t.Fatal(err)
	}
	held := func() uint64 {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapSys - m.HeapReleased
	}
	debug.FreeOSMemory()
	before := held()
	if _, err := decodeRaster(t.Context(), bytes.NewReader(photo.Bytes())); err != nil {
		t.Fatal(err)
	}
	if after := held(); after > before+8<<20 {
		t.Errorf("the pod keeps %d MB after a raster of 36 MB", (after-before)>>20)
	}
}
