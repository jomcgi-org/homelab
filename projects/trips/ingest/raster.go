package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"os/exec"
	"runtime/debug"
	"sync"
)

// One photo that the exporter cannot render stops the export of every trip, so
// an upload must decode in full within these bounds. A baseline JPEG with 4:2:0
// chroma needs 1.5 bytes per pixel to decode. A progressive one needs up to 24,
// for four full components, so one raster takes at most 2.4 GB.
const (
	maxPixels = 100_000_000
	maxSide   = 65_500 // the longest that libjpeg reads
)

// Uploads take turns to decode, because the pod has memory for one raster.
var raster sync.Mutex

func bounded(width, height int) error {
	if min(width, height) <= 0 || max(width, height) > maxSide || int64(width)*int64(height) > maxPixels {
		return fmt.Errorf("raster of %dx%d outside the pixel bound", width, height)
	}
	return nil
}

// decodeRaster decodes a JPEG or PNG file and returns its format. A truncated
// scan, even one followed by an end marker, fails to decode. Bytes after the end
// marker are allowed, as cameras append data.
func decodeRaster(f io.ReadSeeker) (string, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	config, format, err := image.DecodeConfig(f)
	if err != nil {
		return "", err
	}
	if err := bounded(config.Width, config.Height); err != nil {
		return "", err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	raster.Lock()
	defer raster.Unlock()
	_, _, err = image.Decode(f)
	debug.FreeOSMemory() // The next raster can be in another process.
	return format, err
}

// decodeWebP decodes a WebP file of n bytes with the tool of the exporter,
// because the Go library cannot.
func decodeWebP(ctx context.Context, f *os.File, n int64) error {
	var header [12]byte
	if _, err := f.ReadAt(header[:], 0); err != nil {
		return err
	}
	if string(header[:4]) != "RIFF" || string(header[8:]) != "WEBP" || int64(binary.LittleEndian.Uint32(header[4:]))+8 > n {
		return errors.New("not a complete WebP file")
	}
	first := "webp:" + f.Name() + "[0]"
	size, err := exec.CommandContext(ctx, "identify", "-ping", "-format", "%w %h", first).Output()
	if err != nil {
		return err
	}
	var width, height int
	if _, err := fmt.Sscan(string(size), &width, &height); err != nil {
		return err
	}
	if err := bounded(width, height); err != nil {
		return err
	}
	raster.Lock()
	defer raster.Unlock()
	// Without -ping, identify decodes the pixels.
	return exec.CommandContext(ctx, "identify", first).Run()
}
