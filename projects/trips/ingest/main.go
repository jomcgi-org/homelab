// Command ingest serves the private Trips upload route behind the authenticated gateway.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"io/fs"
	"log"
	"math"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/lib/pq"
)

type camera struct {
	GPSLatitude, GPSLongitude, FNumber, ExposureTime *float64
	ISO, FocalLengthIn35mmFormat                     *int
	DateTimeOriginal, ModifyDate                     string
}

func metadata(ctx context.Context, path string) (camera, error) {
	// Extract the binary EXIF directory. XMP or other location metadata must
	// never substitute for GPS in EXIF.
	data, err := exec.CommandContext(ctx, "exiftool", "-b", "-EXIF", path).Output()
	if err != nil {
		return camera{}, err
	}
	return readTIFF(bytes.TrimPrefix(data, []byte("Exif\x00\x00")))
}

func respond(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func reject(w http.ResponseWriter, status int, detail string) {
	respond(w, status, map[string]string{"detail": detail})
}

const maxUpload = 64 << 20

type service struct {
	db        *sql.DB
	originals string
	slots     chan struct{}
}

func missing(w http.ResponseWriter, trip, image bool) {
	var detail []map[string]any
	add := func(location, field string) {
		detail = append(detail, map[string]any{"type": "missing", "loc": []string{location, field}, "msg": "Field required", "input": nil})
	}
	if trip {
		add("query", "trip")
	}
	if image {
		add("body", "image")
	}
	respond(w, 422, map[string]any{"detail": detail})
}

func (s service) ingest(w http.ResponseWriter, r *http.Request) {
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	case <-r.Context().Done():
		return
	}
	q := r.URL.Query()
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload+(1<<20))
	parts, err := r.MultipartReader()
	if err != nil {
		missing(w, !q.Has("trip"), true)
		return
	}
	for {
		p, err := parts.NextPart()
		if err != nil {
			missing(w, !q.Has("trip"), true)
			return
		}
		if p.FormName() != "image" || p.FileName() == "" {
			continue
		}
		if !q.Has("trip") {
			missing(w, true, false)
			return
		}
		s.store(w, r, q, p)
		return
	}
}

func (s service) store(w http.ResponseWriter, r *http.Request, q url.Values, p *multipart.Part) {
	f, err := os.CreateTemp(s.originals, ".upload-*")
	if err != nil {
		reject(w, 500, "private storage unavailable")
		return
	}
	defer os.Remove(f.Name())
	defer f.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, hash), io.LimitReader(p, maxUpload+1))
	if n > maxUpload {
		reject(w, 413, "image too large")
		return
	}
	var disk *fs.PathError // The write failed. The client did nothing wrong.
	if errors.As(err, &disk) {
		reject(w, 500, "private storage unavailable")
		return
	}
	if err != nil {
		reject(w, 400, "incomplete upload")
		return
	}
	if n < 256 {
		reject(w, 422, fmt.Sprintf("image too small (%d bytes), likely corrupt or an error body", n))
		return
	}
	format, err := decodeRaster(f)
	if errors.Is(err, image.ErrFormat) {
		format, err = "webp", decodeWebP(r.Context(), f, n)
	}
	if err != nil {
		reject(w, 422, "not a valid image")
		return
	}
	var c camera
	if format == "jpeg" {
		if _, err = f.Seek(0, 0); err == nil {
			c, err = jpegCamera(f)
		}
	} else if format == "png" || format == "webp" {
		c, err = metadata(r.Context(), f.Name())
	}
	if err != nil || c.GPSLatitude == nil || c.GPSLongitude == nil {
		reject(w, 422, "image has no GPS coordinates")
		return
	}
	lat, lng := *c.GPSLatitude, *c.GPSLongitude
	if math.Abs(lat) > 90 || math.Abs(lng) > 180 || (lat == 0 && lng == 0) {
		reject(w, 422, "image has no GPS coordinates")
		return
	}
	id := hex.EncodeToString(hash.Sum(nil)[:6])
	key := "img_" + id + ".jpg"
	var zone string
	err = s.db.QueryRowContext(r.Context(), "SELECT timezone FROM trips.trips WHERE slug=$1", q.Get("trip")).Scan(&zone)
	if errors.Is(err, sql.ErrNoRows) {
		reject(w, 404, "trip not found")
		return
	}
	if err != nil {
		reject(w, 500, "trip unavailable")
		return
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		reject(w, 500, "trip timezone unavailable")
		return
	}
	stamp := c.DateTimeOriginal
	if stamp == "" {
		stamp = c.ModifyDate
	}
	// Like the hub, an unreadable camera time falls back to the upload time. So
	// does a time before year 1, which PostgreSQL writes with BC.
	// NULL keeps the stored time of the same bytes, so a replay keeps approval.
	var taken *time.Time
	if parsed, err := time.ParseInLocation("2006:01:02 15:04:05", stamp, loc); err == nil && parsed.UTC().Year() > 0 {
		taken = &parsed
	}
	tags := []string{}
	for _, tag := range strings.Split(q.Get("tags"), ",") {
		if tag = strings.TrimSpace(tag); tag != "" {
			tags = append(tags, tag)
		}
	}
	source := q.Get("source")
	if !q.Has("source") {
		source = "gopro"
	}
	var shutter *string
	var light *float64
	if c.FNumber != nil {
		*c.FNumber = math.RoundToEven(*c.FNumber*10) / 10
	}
	if c.ExposureTime != nil && *c.ExposureTime > 0 {
		exp := *c.ExposureTime
		speed := fmt.Sprintf("%.1fs", exp)
		if exp < 1 {
			speed = fmt.Sprintf("1/%.0f", 1/exp)
		}
		shutter = &speed
		if c.ISO != nil && *c.ISO > 0 && c.FNumber != nil && *c.FNumber > 0 {
			lv := math.RoundToEven(10*math.Log2((*c.FNumber)*(*c.FNumber)/exp*100/float64(*c.ISO))) / 10
			light = &lv
		}
	}
	if err = f.Sync(); err == nil {
		err = s.keep(f.Name(), key, hash.Sum(nil))
	}
	if errors.Is(err, errTaken) {
		reject(w, 409, err.Error())
		return
	}
	if err != nil {
		reject(w, 500, "private storage unavailable")
		return
	}
	if err = s.write(r.Context(), q.Get("trip"), id, math.RoundToEven(lat*1e5)/1e5, math.RoundToEven(lng*1e5)/1e5, taken, key, source, pq.Array(tags), light, c.ISO, shutter, c.FNumber, c.FocalLengthIn35mmFormat); err != nil {
		reject(w, 500, "point write failed")
		return
	}
	respond(w, 201, map[string]string{"id": id, "image": key})
}

var errTaken = errors.New("another photo has this key")

// keep gives a complete upload its name. The name holds only 48 bits of the
// digest, so it can belong to another photo, which the upload must not replace.
// A stored file that cannot be read, or whose bytes do not match its own name, is
// damaged, and the upload replaces it. The directory sync makes the name survive
// a power loss, because the caller can delete its copy after a 201.
func (s service) keep(upload, key string, digest []byte) error {
	path := filepath.Join(s.originals, key)
	err := os.Link(upload, path)
	if errors.Is(err, fs.ErrExist) {
		held, damage := fileDigest(path)
		if damage == nil && !bytes.Equal(held[:6], digest[:6]) {
			damage = errors.New("its bytes do not match its name")
		}
		switch {
		case damage != nil:
			log.Printf("replace damaged original %s: %v", key, damage)
			err = os.Rename(upload, path)
		case !bytes.Equal(held, digest):
			err = errTaken
		default:
			err = nil
		}
	}
	if err != nil {
		return err
	}
	dir, err := os.Open(s.originals)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func fileDigest(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	hash := sha256.New()
	_, err = io.Copy(hash, f)
	return hash.Sum(nil), err
}

// An approval covers the published values it was given for. A replay that
// changes any of them revokes the approval in the same transaction. The row
// lock makes a concurrent approval wait for the new values. Two uploads of a
// new point find no row to lock, so the point key lock orders them first: the
// second then reads the committed row and any approval given after it.
func (s service) write(ctx context.Context, args ...any) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, statement := range []string{lockPoint, "SELECT 1 FROM trips.points WHERE trip_slug=$1 AND id=$2 FOR UPDATE"} {
		if _, err = tx.ExecContext(ctx, statement, args[:2]...); err != nil {
			return err
		}
	}
	for _, statement := range []string{revoke, upsert} {
		if _, err = tx.ExecContext(ctx, statement, args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

const lockPoint = "SELECT pg_advisory_xact_lock(hashtextextended($1::text || '/' || $2::text, 0))"

// Elevation depends only on the position. The upsert keeps it when the
// position is unchanged and clears it only when lat or lng change, which
// revokes the approval here. A NULL $5 means the upload has no camera time:
// keep the stored time, or use the upload time for a new point.
const revoke = `DELETE FROM trips.public_points a USING trips.points p
WHERE a.trip_slug=$1 AND a.id=$2 AND p.trip_slug=a.trip_slug AND p.id=a.id
AND (p.lat,p.lng,p.taken_at,p.image,p.source,p.tags,p.light_value,p.iso,p.shutter_speed,p.aperture,p.focal_length_35mm)
IS DISTINCT FROM ($3::float8,$4::float8,coalesce($5::timestamptz,p.taken_at),$6::text,$7::text,$8::text[],$9::float8,$10::int,$11::text,$12::float8,$13::int)`

const upsert = `INSERT INTO trips.points
(trip_slug,id,lat,lng,taken_at,image,source,tags,light_value,iso,shutter_speed,aperture,focal_length_35mm)
VALUES ($1,$2,$3,$4,coalesce($5::timestamptz,now()),$6,$7,$8,$9,$10,$11,$12,$13)
ON CONFLICT (trip_slug,id) DO UPDATE SET
lat=excluded.lat,lng=excluded.lng,taken_at=coalesce($5::timestamptz,points.taken_at),image=excluded.image,
source=excluded.source,tags=excluded.tags,
elevation=CASE WHEN (points.lat,points.lng) IS NOT DISTINCT FROM (excluded.lat,excluded.lng) THEN points.elevation END,
light_value=excluded.light_value,iso=excluded.iso,
shutter_speed=excluded.shutter_speed,aperture=excluded.aperture,focal_length_35mm=excluded.focal_length_35mm`

func main() {
	if _, err := exec.LookPath("exiftool"); err != nil {
		log.Fatal(err)
	}
	originals := os.Getenv("TRIPS_ORIGINALS")
	if !filepath.IsAbs(originals) {
		log.Fatal("TRIPS_ORIGINALS requires a private absolute directory")
	}
	db, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal("database configuration failed")
	}
	defer db.Close()
	s := service{db, originals, make(chan struct{}, 4)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte("Trips upload session ready.\n"))
	})
	mux.HandleFunc("POST /api/trips/ingest", s.ingest)
	server := http.Server{Addr: ":8080", Handler: mux, ReadTimeout: 2 * time.Minute, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(server.ListenAndServe())
}
