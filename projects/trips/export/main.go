// Command export publishes an approved snapshot to the scoped Garage claim.
package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	_ "github.com/lib/pq"
)

type object = map[string]any

var imageKey = regexp.MustCompile(`^img_[A-Za-z0-9_-]{1,64}\.jpg$`)

const query = `SELECT t.slug,
 jsonb_build_object('slug',slug,'title',title,'short_title',short_title,'subtitle',subtitle,'default_image',default_image),
 jsonb_build_object('slug',slug,'title',title,'short_title',short_title,'subtitle',subtitle,'tz',timezone,'default_image',default_image,'default_zoom',default_zoom,'days',days,'highlights',highlights,'stats',stats),
 coalesce((SELECT jsonb_agg(jsonb_build_object('id',p.id,'lat',p.lat,'lng',p.lng,'taken_at',p.taken_at,
 'image',p.image,'tags',p.tags,'elevation',p.elevation,
 'iso',p.iso,'shutter_speed',p.shutter_speed,
 'aperture',p.aperture,'focal_length_35mm',p.focal_length_35mm) ORDER BY p.taken_at,p.id)
 FROM trips.points p INNER JOIN trips.public_points a USING(trip_slug,id) WHERE p.trip_slug=t.slug),'[]')
 FROM trips.trips t INNER JOIN trips.public_trips a USING(slug) ORDER BY t.slug DESC`

var dayNumber = regexp.MustCompile(`^[1-9][0-9]{0,3}$`)

// keep copies the named fields of a JSON object that hold a T. A value of
// another type is an error, because it can carry text that nobody approved.
func keep[T string | float64](out object, in any, names ...string) error {
	fields, ok := in.(object)
	if !ok && in != nil {
		return fmt.Errorf("found %T, want an object", in)
	}
	for _, name := range names {
		switch value := fields[name].(type) {
		case nil:
		case T:
			out[name] = value
		default:
			return fmt.Errorf("%s holds %T, want %T", name, value, *new(T))
		}
	}
	return nil
}

// publicTrip reduces the days, highlights and stats columns to the fields that
// the site reads (Trip in projects/jomcgi-site/web/src/trips-types.ts). The
// columns accept any JSON, and trips keep notes and comments there.
func publicTrip(raw json.RawMessage) (json.RawMessage, error) {
	var trip object
	if err := json.Unmarshal(raw, &trip); err != nil {
		return nil, err
	}
	var open struct {
		Days       map[string]any
		Highlights []any
		Stats      any
	}
	if err := json.Unmarshal(raw, &open); err != nil {
		return nil, err
	}
	days, highlights, stats := object{}, []object{}, object{}
	for number, value := range open.Days {
		if !dayNumber.MatchString(number) {
			continue
		}
		day := object{}
		if err := keep[string](day, value, "label"); err != nil {
			return nil, fmt.Errorf("day %s: %w", number, err)
		}
		days[number] = day
	}
	for i, value := range open.Highlights {
		highlight := object{}
		err := keep[string](highlight, value, "id", "title", "image")
		if err == nil {
			err = keep[float64](highlight, value, "day")
		}
		if err != nil {
			return nil, fmt.Errorf("highlight %d: %w", i, err)
		}
		highlights = append(highlights, highlight)
	}
	if err := keep[float64](stats, open.Stats, "coldest_temp"); err != nil {
		return nil, fmt.Errorf("stats: %w", err)
	}
	trip["days"], trip["highlights"], trip["stats"] = days, highlights, stats
	return json.Marshal(trip)
}

func write(root, name string, data any) (string, error) {
	body, err := json.Marshal(data)
	if err != nil {
		return "", err
	}
	key := fmt.Sprintf("trips/v/%s-%x.json", name, sha256.Sum256(body))
	path := filepath.Join(root, key)
	if err = os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	return key, os.WriteFile(path, body, 0o600)
}

const immutable = "Cache-Control: public, max-age=31536000, immutable"

func garage(ctx context.Context, args ...string) *exec.Cmd {
	args = append(args, "--quiet", "--s3-no-check-bucket", "--s3-provider", "Other", "--s3-env-auth", "--s3-endpoint", os.Getenv("AWS_ENDPOINT_URL"))
	cmd := exec.CommandContext(ctx, "rclone", args...)
	cmd.Stderr = os.Stderr
	return cmd
}

type preset struct{ name, geometry, quality string }

var presets = []preset{
	{"thumb", "300x300>", "78"},
	{"gallery", "600x600>", "80"},
	{"preview", "1200x1200>", "82"},
	{"display", "1920x1080>", "82"},
	{"full", "16383x16383>", "90"}, // The largest WebP.
}

// Check the RIFF container before allowing any bytes onto the mirror. Only the
// chunks of a still image pass, so no profile, text or unknown chunk does.
func webpSize(path string) (int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	st, err := file.Stat()
	if err != nil {
		return 0, err
	}
	var header [12]byte
	if _, err := io.ReadFull(file, header[:]); err != nil {
		return 0, err
	}
	if string(header[:4]) != "RIFF" || string(header[8:]) != "WEBP" || int64(binary.LittleEndian.Uint32(header[4:]))+8 != st.Size() {
		return 0, fmt.Errorf("invalid WebP container")
	}
	frame := false
	for remaining := st.Size() - 12; remaining > 0; {
		var chunk [8]byte
		if _, err := io.ReadFull(file, chunk[:]); err != nil {
			return 0, err
		}
		size := int64(binary.LittleEndian.Uint32(chunk[4:]))
		switch kind := string(chunk[:4]); {
		case kind == "VP8 ", kind == "VP8L":
			frame = size > 0
		case kind == "ALPH", kind == "VP8X" && size == 10:
		default:
			return 0, fmt.Errorf("photo retained metadata: %q chunk of %d bytes", kind, size)
		}
		padded := size + size%2
		remaining -= 8 + padded
		if remaining < 0 {
			return 0, fmt.Errorf("truncated WebP chunk")
		}
		if _, err = file.Seek(padded, io.SeekCurrent); err != nil {
			return 0, err
		}
	}
	if !frame {
		return 0, fmt.Errorf("missing WebP frame")
	}
	return st.Size(), nil
}

func render(ctx context.Context, root, key string, p preset) (int64, error) {
	dir := filepath.Join(root, key)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, err
	}
	path := filepath.Join(dir, p.name+".webp")
	args := []string{filepath.Join(os.Getenv("TRIPS_ORIGINALS"), key) + "[0]", "-auto-orient", "-strip"}
	if p.geometry != "" {
		args = append(args, "-resize", p.geometry)
	}
	args = append(args, "-quality", p.quality, path)
	if out, err := exec.CommandContext(ctx, "convert", args...).CombinedOutput(); err != nil {
		return 0, fmt.Errorf("%w: %s", err, out)
	}
	return webpSize(path)
}

func derivative(key string, p preset) string { return key + "/" + p.name + ".webp" }

// photoBatch bounds the scratch space and the work that an interruption loses.
var photoBatch = 100

// publishPhotos makes the derivatives of these photos public. It reads back and
// checks the ones that the bucket holds, because an older check can have let
// one through. It renders the ones that are missing or refused.
func publishPhotos(ctx context.Context, scratch, dest string, keys []string) (total, largest int64, err error) {
	defer os.RemoveAll(scratch)
	public, fresh := filepath.Join(scratch, "public"), filepath.Join(scratch, "fresh")
	if err = os.MkdirAll(fresh, 0o700); err != nil {
		return 0, 0, err
	}
	var names []string
	for _, key := range keys {
		for _, p := range presets {
			names = append(names, derivative(key, p))
		}
	}
	read := garage(ctx, "copy", dest, public, "--files-from-raw", "-")
	read.Stdin = strings.NewReader(strings.Join(names, "\n"))
	if err = read.Run(); err != nil {
		return 0, 0, fmt.Errorf("read public derivatives: %w", err)
	}
	for _, key := range keys {
		for _, p := range presets {
			name := derivative(key, p)
			size, err := webpSize(filepath.Join(public, name))
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					log.Printf("replace public derivative %s: %v", name, err)
				}
				if size, err = render(ctx, fresh, key, p); err != nil {
					return 0, 0, fmt.Errorf("render %s: %w", name, err)
				}
			}
			total += size
			largest = max(largest, size)
		}
	}
	if err = garage(ctx, "copy", fresh, dest, "--checksum", "--header-upload", immutable).Run(); err != nil {
		return 0, 0, fmt.Errorf("publish derivatives: %w", err)
	}
	return total, largest, nil
}

// photoMode has the limits of validateExport in
// projects/jomcgi-site/data/trips.mjs, which rejects a manifest that disagrees.
func photoMode(photos int, total, largest int64) (mode, base string) {
	if photos*len(presets) > 10000 || total > 1<<30 || largest > 25<<20 {
		return "public", strings.TrimRight(os.Getenv("TRIPS_PUBLIC_BASE"), "/") + "/trips/photos"
	}
	return "snapshot", "/data/trips/photos"
}

func export(ctx context.Context, db *sql.DB, root string) error {
	started := time.Now()
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	index := []json.RawMessage{}
	files := map[string]string{}
	photos := map[string]bool{}
	for rows.Next() {
		var slug string
		var entry, trip, points json.RawMessage
		if err := rows.Scan(&slug, &entry, &trip, &points); err != nil {
			return err
		}
		if trip, err = publicTrip(trip); err != nil {
			return fmt.Errorf("trip %s: %w", slug, err)
		}
		var meta struct {
			DefaultImage string `json:"default_image"`
			Highlights   []struct{ Image string }
		}
		var list []struct{ Image string }
		if err = json.Unmarshal(trip, &meta); err != nil {
			return err
		}
		if err = json.Unmarshal(points, &list); err != nil {
			return err
		}
		for _, p := range list {
			photos[p.Image] = true
		}
		photos[meta.DefaultImage] = true
		for _, h := range meta.Highlights {
			photos[h.Image] = true
		}
		name := strings.NewReplacer(".", "%2E", "~", "%7E", "+", "%20").Replace(url.QueryEscape(slug))
		if len(name) > 200 {
			name = fmt.Sprintf("~%x", sha256.Sum256([]byte(slug)))
		}
		files[slug], err = write(root, "trip/"+name, object{"trip": trip, "points": points})
		if err != nil {
			return err
		}
		index = append(index, entry)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	indexKey, err := write(root, "index", object{"count": len(index), "trips": index})
	if err != nil {
		return err
	}
	delete(photos, "")
	images := []string{}
	for key := range photos {
		if !imageKey.MatchString(key) {
			return fmt.Errorf("invalid approved image key")
		}
		images = append(images, key)
	}
	slices.Sort(images)
	dest := ":s3:" + os.Getenv("BUCKET")
	var total, largest int64
	for batch := range slices.Chunk(images, photoBatch) {
		size, most, err := publishPhotos(ctx, filepath.Join(root, "photos"), dest+"/trips/photos", batch)
		if err != nil {
			return err
		}
		total += size
		largest = max(largest, most)
	}
	mode, base := photoMode(len(images), total, largest)
	manifest := object{
		"files":  object{"trips": files, "index": indexKey},
		"images": images, "asOf": time.Now().UTC(), "refreshSeconds": 86400,
		"photoCount": len(images), "photoAssetCount": len(images) * len(presets),
		"photoBytes": total, "photoMaxBytes": largest, "photoMode": mode, "photoBase": base,
	}
	body, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	if err = garage(ctx, "copy", filepath.Join(root, "trips"), dest+"/trips", "--immutable", "--checksum", "--header-upload", immutable).Run(); err != nil {
		return err
	}
	path := filepath.Join(root, "latest.json")
	if err = os.WriteFile(path, body, 0o600); err != nil {
		return err
	}
	// An empty answer means that no manifest is public yet.
	outgoing, err := garage(ctx, "cat", dest, "--max-depth", "1", "--include", "/latest.json").Output()
	if err != nil {
		return fmt.Errorf("read the outgoing manifest: %w", err)
	}
	// The deletion comes first. A run that fails here leaves the outgoing
	// manifest, so the retry of the Job tries the deletion again.
	if err = withdraw(ctx, dest+"/trips", started, outgoing, body); err != nil {
		return err
	}
	return garage(ctx, "copyto", path, dest+"/latest.json", "--ignore-times", "--header-upload", "Cache-Control: public, max-age=60").Run()
}

func run() error {
	for _, key := range []string{"BUCKET", "TRIPS_PUBLIC_BASE", "AWS_ENDPOINT_URL", "DATABASE_URL", "TRIPS_ORIGINALS"} {
		if os.Getenv(key) == "" {
			return fmt.Errorf("%s required", key)
		}
	}
	db, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	defer db.Close()
	root, err := os.MkdirTemp("", "trips-export-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	return export(context.Background(), db, root)
}

func main() {
	if err := run(); err != nil {
		log.Fatal("Trips export failed: ", err)
	}
}
