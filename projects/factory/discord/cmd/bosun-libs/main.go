// Command bosun-libs uploads the pinned browser libraries that artifact
// pages load from https://artifact.jomcgi.dev/_lib/ to the bosun-libs
// Garage bucket. The bosun chart runs it as a PostSync Job; Bosun's
// artifact tools hold no key for this bucket.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/artifacts"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("bosun-libs failed", "err", err)
		os.Exit(1)
	}
}

// contentType names the type Garage serves for a library file.
func contentType(name string) string {
	switch filepath.Ext(name) {
	case ".js":
		return "text/javascript; charset=utf-8"
	case ".html":
		return "text/html; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".woff2":
		return "font/woff2"
	case ".txt":
		return "text/plain; charset=utf-8"
	}
	if t := mime.TypeByExtension(filepath.Ext(name)); t != "" {
		return t
	}
	return "application/octet-stream"
}

// versioned reports whether key is a library file (script, style or font)
// rather than a page or a license text.
func versioned(key string) bool {
	switch filepath.Ext(key) {
	case ".html", ".txt":
		return false
	}
	return true
}

func run(log *slog.Logger) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	dir := os.Getenv("LIB_DIR")
	if dir == "" {
		return fmt.Errorf("LIB_DIR is required")
	}
	s3, err := artifacts.NewS3(os.Getenv("AWS_ENDPOINT_URL"), os.Getenv("AWS_REGION"), os.Getenv("BUCKET"),
		os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY"))
	if err != nil {
		return err
	}
	stored := map[string]int64{}
	objects, more, err := s3.List(ctx, "", 1000)
	if err != nil {
		return err
	}
	// A stored file after the end of the list would look new and be written.
	if more {
		return errors.New("the bucket holds more objects than one list returns")
	}
	for _, o := range objects {
		stored[o.Key] = o.Size
	}
	shipped := map[string]bool{}
	var refused []error
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		key := filepath.ToSlash(strings.TrimPrefix(path, filepath.Clean(dir)+string(filepath.Separator)))
		shipped[key] = true
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		// Published pages load a library file by name and pin the hash of
		// each script and style, so a changed file under a stored name would
		// break them: it needs a new name. A changed file can have the
		// stored size, so compare the content. A refused file does not stop
		// the upload of the other files. Pages are small and always
		// rewritten.
		// invariant: HOME-2608-1
		if size, ok := stored[key]; ok && versioned(key) {
			same := size == int64(len(body))
			if same {
				current, err := s3.Get(ctx, key)
				if err != nil {
					return fmt.Errorf("%s: %w", key, err)
				}
				same = bytes.Equal(current, body)
			}
			if !same {
				log.Error("refused", "key", key)
				refused = append(refused, fmt.Errorf("%s: the stored file differs; publish a new version under a new name", key))
				return nil
			}
			log.Info("unchanged", "key", key)
			return nil
		}
		if err := s3.Put(ctx, key, body, contentType(key)); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		log.Info("uploaded", "key", key, "bytes", len(body))
		return nil
	})
	if err != nil {
		return errors.Join(append(refused, err)...)
	}
	// Pages published earlier still load the library versions they were
	// written with, so a library file stays after the image stops shipping
	// it. Only a page or license text the image no longer ships is deleted.
	for key := range stored {
		if !shipped[key] && !versioned(key) {
			if err := s3.Delete(ctx, key); err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			log.Info("deleted", "key", key)
		}
	}
	return errors.Join(refused...)
}
