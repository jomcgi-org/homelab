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
	"syscall"
	"time"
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
var (
	raster     sync.Mutex
	decodeTime = time.Minute
)

// turn waits for the turn of an upload and starts its time. The turn ends with
// the request or after decodeTime. Without this limit, a JPEG of 64 MiB full of
// empty scans decodes for hours while all other uploads wait.
func turn(ctx context.Context) (context.Context, func()) {
	raster.Lock()
	ctx, cancel := context.WithTimeout(ctx, decodeTime)
	return ctx, func() {
		cancel()
		raster.Unlock()
	}
}

func bounded(width, height int) error {
	if min(width, height) <= 0 || max(width, height) > maxSide || int64(width)*int64(height) > maxPixels {
		return fmt.Errorf("raster of %dx%d outside the pixel bound", width, height)
	}
	return nil
}

// decodeRaster decodes a JPEG or PNG file and returns its format. A truncated
// scan, even one followed by an end marker, fails to decode. Bytes after the end
// marker are allowed, as cameras append data.
func decodeRaster(ctx context.Context, f io.ReadSeeker) (string, error) {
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
	ctx, end := turn(ctx)
	defer end()
	_, _, err = image.Decode(untilDone{ctx, f})
	debug.FreeOSMemory() // The next raster can be in another process.
	return format, err
}

// untilDone fails the first read after its context ends, which stops a decoder.
type untilDone struct {
	ctx context.Context
	io.Reader
}

func (r untilDone) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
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
	ctx, end := turn(ctx)
	defer end()
	first := "webp:" + f.Name() + "[0]"
	size, err := exec.CommandContext(ctx, "identify", "-ping", "-format", "%w %h", first).Output()
	if err != nil {
		return errors.Join(err, ctx.Err())
	}
	var width, height int
	if _, err := fmt.Sscan(string(size), &width, &height); err != nil {
		return err
	}
	if err := bounded(width, height); err != nil {
		return err
	}
	// The exporter runs convert. Without -ping, identify still reads only the
	// header. convert decodes every frame of an animation, and /tmp holds 2 GiB.
	decode := exec.CommandContext(ctx, "convert", "-limit", "disk", "2GB", first, "null:")
	// SIGTERM lets it remove its pixel cache from /tmp. SIGKILL would not.
	decode.Cancel = func() error { return decode.Process.Signal(syscall.SIGTERM) }
	decode.WaitDelay = 5 * time.Second
	return errors.Join(decode.Run(), ctx.Err())
}
