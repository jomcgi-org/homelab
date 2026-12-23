package main

import (
	"bytes"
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

// The pod has memory for one raster, so a second upload waits for the first.
func TestOneRasterAtATime(t *testing.T) {
	photo := fixture(t, "geotagged.jpg")
	first := &gate{Reader: bytes.NewReader(photo), started: make(chan struct{}), open: make(chan struct{})}
	second := &gate{Reader: bytes.NewReader(photo), started: make(chan struct{}), open: make(chan struct{})}
	close(second.open)
	decoded := make(chan error, 2)
	decode := func(photo *gate) {
		_, err := decodeRaster(photo)
		decoded <- err
	}
	go decode(first)
	<-first.started
	go decode(second)
	select {
	case <-second.started:
		t.Error("two rasters are in memory")
	case <-time.After(200 * time.Millisecond):
	}
	close(first.open)
	for range 2 {
		if err := <-decoded; err != nil {
			t.Error(err)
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
	if _, err := decodeRaster(bytes.NewReader(photo.Bytes())); err != nil {
		t.Fatal(err)
	}
	if after := held(); after > before+8<<20 {
		t.Errorf("the pod keeps %d MB after a raster of 36 MB", (after-before)>>20)
	}
}
