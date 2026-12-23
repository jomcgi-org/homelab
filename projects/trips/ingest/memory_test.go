package main

import (
	"bytes"
	"image"
	"image/jpeg"
	"runtime"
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
	go func() { decoded <- decodeJPEG(first) }()
	<-first.started
	go func() { decoded <- decodeJPEG(second) }()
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

// The next upload starts to decode with the memory of the last raster free.
func TestRasterIsFreed(t *testing.T) {
	var photo bytes.Buffer
	if err := jpeg.Encode(&photo, image.NewGray(image.Rect(0, 0, 3000, 3000)), nil); err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	if err := decodeJPEG(bytes.NewReader(photo.Bytes())); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if after.HeapAlloc > before.HeapAlloc+1<<20 {
		t.Errorf("%d bytes of a 9 MB raster stay in memory", after.HeapAlloc-before.HeapAlloc)
	}
}
