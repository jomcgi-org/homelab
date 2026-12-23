package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
)

// The test binary stands in for rclone and convert. The exporter finds them
// on PATH as symlinks to this binary, so the test needs no host tools.
func TestMain(m *testing.M) {
	switch filepath.Base(os.Args[0]) {
	case "export":
		main()
		os.Exit(0)
	case "rclone":
		os.Exit(fakeRclone(os.Args[1:]))
	case "convert":
		os.Exit(fakeConvert(os.Args[1:]))
	}
	os.Exit(pgtest.Main(m))
}

// bucketPath maps ":s3:<bucket>/<key>" to the local bucket directory.
func bucketPath(path string) string {
	if key, ok := strings.CutPrefix(path, ":s3:"+os.Getenv("BUCKET")); ok {
		return filepath.Join(os.Getenv("FAKE_BUCKET_DIR"), key)
	}
	return path
}

// count adds one call of a tool and returns the total.
func count(tool string) int {
	path := filepath.Join(os.Getenv("FAKE_STATE_DIR"), tool)
	data, _ := os.ReadFile(path)
	if err := os.WriteFile(path, append(data, '.'), 0o600); err != nil {
		panic(err)
	}
	return len(data) + 1
}

// files lists every file under a directory. An absent directory is an empty prefix.
func files(root string) []string {
	var names []string
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			name, _ := filepath.Rel(root, path)
			names = append(names, name)
		}
		return nil
	})
	return names
}

// Call number FAKE_FAIL_AT copies at most one file of a directory and then fails,
// as rclone does when a node or the bucket goes away. Each FAKE_FAIL_COMMAND call
// fails. With FAKE_OTHER_EXPORT, another export publishes during the first copy.
func fakeRclone(args []string) int {
	failing := strconv.Itoa(count("rclone")) == os.Getenv("FAKE_FAIL_AT") || args[0] == os.Getenv("FAKE_FAIL_COMMAND")
	var err error
	switch args[0] {
	case "copy":
		src, dest := bucketPath(args[1]), bucketPath(args[2])
		names := files(src)
		if slices.Contains(args, "--files-from-raw") {
			list, _ := io.ReadAll(os.Stdin)
			wanted := strings.Split(string(list), "\n")
			names = slices.DeleteFunc(names, func(name string) bool { return !slices.Contains(wanted, name) })
		}
		if failing && len(names) > 1 {
			names = names[:1]
		}
		for _, name := range names {
			from, to := filepath.Join(src, name), filepath.Join(dest, name)
			if slices.Contains(args, "--immutable") {
				data, _ := os.ReadFile(from)
				if held, readErr := os.ReadFile(to); readErr == nil && !bytes.Equal(held, data) {
					err = errors.Join(err, fmt.Errorf("immutable file modified: %s", name))
					continue
				}
			}
			err = errors.Join(err, copyFile(from, to))
		}
		if os.Getenv("FAKE_OTHER_EXPORT") != "" && count("other") == 1 {
			other := fmt.Appendf(nil, `{"asOf":%q,"other":true}`, time.Now().Format(time.RFC3339Nano))
			err = errors.Join(err, os.WriteFile(filepath.Join(os.Getenv("FAKE_BUCKET_DIR"), "latest.json"), other, 0o600))
		}
	case "copyto":
		if !failing {
			err = copyFile(args[1], bucketPath(args[2]))
		}
	case "cat", "lsf", "delete":
		if !failing {
			err = fakeBucket(args[0], bucketPath(args[1]), args[2:])
		}
	default:
		err = fmt.Errorf("unexpected rclone command %q", args[0])
	}
	if failing {
		err = errors.Join(err, errors.New("interrupted"))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func copyFile(src, dest string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	// rclone leaves an object with the same bytes alone, so its time stays.
	if held, readErr := os.ReadFile(dest); readErr == nil && string(held) == string(data) {
		return nil
	}
	if err = os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	return os.WriteFile(dest, data, 0o600)
}

// container builds a WebP file from chunks: a four-letter kind, then the data.
func container(chunks ...string) []byte {
	body := []byte("RIFF\x00\x00\x00\x00WEBP")
	for _, chunk := range chunks {
		body = append(body, chunk[:4]...)
		body = binary.LittleEndian.AppendUint32(body, uint32(len(chunk)-4))
		body = append(body, chunk[4:]...)
		if len(chunk)%2 == 1 {
			body = append(body, 0)
		}
	}
	binary.LittleEndian.PutUint32(body[4:], uint32(len(body)-8))
	return body
}

// fakeConvert writes a WebP container. A longer original gives a longer frame, and
// the frame says how the photo looks. As in ImageMagick, a photo without
// -auto-orient can lie on its side, and without -strip it keeps its EXIF data.
// FAKE_WEBP_CHUNK adds a chunk, which the exporter must refuse to publish. An
// original that holds "broken" does not render.
func fakeConvert(args []string) int {
	count("convert")
	original, err := os.ReadFile(strings.TrimSuffix(args[0], "[0]"))
	if err == nil && bytes.Contains(original, []byte("broken")) {
		err = errors.New("no decode delegate")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	look := "whole size"
	if i := slices.Index(args, "-resize"); i > 0 {
		look = "at most " + args[i+1]
	}
	if slices.Contains(args, "-auto-orient") {
		look = "upright, " + look
	}
	chunks := []string{"VP8 " + look + strings.Repeat(".", len(original))}
	if !slices.Contains(args, "-strip") {
		chunks = append(chunks, "EXIFgps")
	}
	if extra := os.Getenv("FAKE_WEBP_CHUNK"); extra != "" {
		chunks = append(chunks, extra)
	}
	if err := os.WriteFile(args[len(args)-1], container(chunks...), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func setup(t *testing.T) (*sql.DB, string) {
	t.Helper()
	source := pgtest.NewDB(t)
	db, err := sql.Open("postgres", source)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, path := range []string{"../hub_schema.sql", "../approvals.sql"} {
		schema, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(string(schema)); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	tools := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"export", "rclone", "convert"} {
		if err := os.Symlink(self, filepath.Join(tools, name)); err != nil {
			t.Fatal(err)
		}
	}
	originals, bucket := t.TempDir(), t.TempDir()
	t.Setenv("PATH", tools+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DATABASE_URL", source)
	t.Setenv("BUCKET", "trips-public")
	t.Setenv("FAKE_BUCKET_DIR", bucket)
	t.Setenv("FAKE_STATE_DIR", t.TempDir())
	t.Setenv("TRIPS_ORIGINALS", originals)
	t.Setenv("TRIPS_PUBLIC_BASE", "https://trips-data.example")
	t.Setenv("AWS_ENDPOINT_URL", "http://garage.invalid")
	for _, key := range []string{"img_cover.jpg", "img_public.jpg", "img_private.jpg", "img_hidden.jpg"} {
		if err := os.WriteFile(filepath.Join(originals, key), []byte("private original"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err = db.Exec(`
INSERT INTO trips.trips (slug,title,default_image) VALUES
 ('yukon','Yukon','img_cover.jpg'), ('draft','Draft','img_hidden.jpg');
INSERT INTO trips.points (trip_slug,id,lat,lng,taken_at,image,tags,elevation,iso) VALUES
 ('yukon','public',60.7,-135.0,'2024-06-15T21:30:00Z','img_public.jpg','{lake}',650,100),
 ('yukon','private',60.8,-135.1,'2024-06-15T22:30:00Z','img_private.jpg','{home}',700,200),
 ('draft','hidden',61.0,-136.0,'2024-06-16T21:30:00Z','img_hidden.jpg','{}',NULL,NULL);
INSERT INTO trips.public_trips VALUES ('yukon');
INSERT INTO trips.public_points VALUES ('yukon','public');`)
	if err != nil {
		t.Fatal(err)
	}
	return db, bucket
}

// process runs the exporter as its Job does. It returns the exit code and the log.
func process(t *testing.T) (int, string) {
	t.Helper()
	cmd := exec.Command("export")
	out, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), string(out)
}

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

// The export publishes only approved trips and points, their WebP variants and
// the published fields. Unapproved points and trips leave no trace.
func TestExportPublishesApprovedOnly(t *testing.T) {
	db, bucket := setup(t)
	if err := export(context.Background(), db, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	var objects []string
	err := filepath.WalkDir(bucket, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(bucket, path)
			objects = append(objects, rel)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(objects)
	var webp []string
	for _, o := range objects {
		switch {
		case strings.HasPrefix(o, "trips/photos/"):
			if !strings.HasSuffix(o, ".webp") {
				t.Errorf("non-WebP photo object %s", o)
			}
			webp = append(webp, o)
		case o == "latest.json", strings.HasPrefix(o, "trips/v/") && strings.HasSuffix(o, ".json"):
		default:
			t.Errorf("unexpected object %s", o)
		}
		for _, private := range []string{"img_private", "img_hidden", "draft", "private original"} {
			if strings.Contains(o, private) {
				t.Errorf("object %s names unapproved data", o)
			}
		}
	}
	if len(webp) != 2*len(presets) {
		t.Fatalf("published WebP variants %v, want 5 each for the cover and the approved point", webp)
	}

	var manifest struct {
		Files struct {
			Trips map[string]string
			Index string
		}
		Images    []string
		PhotoMode string
	}
	readJSON(t, filepath.Join(bucket, "latest.json"), &manifest)
	if strings.Join(manifest.Images, ",") != "img_cover.jpg,img_public.jpg" || manifest.PhotoMode != "snapshot" {
		t.Fatalf("manifest images %v mode %s", manifest.Images, manifest.PhotoMode)
	}
	if len(manifest.Files.Trips) != 1 || manifest.Files.Trips["yukon"] == "" {
		t.Fatalf("manifest trips %v, want only yukon", manifest.Files.Trips)
	}
	var index struct {
		Count int
		Trips []map[string]any
	}
	readJSON(t, filepath.Join(bucket, manifest.Files.Index), &index)
	if index.Count != 1 || index.Trips[0]["slug"] != "yukon" {
		t.Fatalf("index %+v", index)
	}
	var trip struct {
		Trip   map[string]any
		Points []map[string]any
	}
	readJSON(t, filepath.Join(bucket, manifest.Files.Trips["yukon"]), &trip)
	if len(trip.Points) != 1 || trip.Points[0]["id"] != "public" || trip.Points[0]["elevation"] != 650.0 {
		t.Fatalf("published points %v, want only the approved point", trip.Points)
	}
	var fields []string
	for k := range trip.Points[0] {
		fields = append(fields, k)
	}
	sort.Strings(fields)
	want := "aperture,elevation,focal_length_35mm,id,image,iso,lat,lng,shutter_speed,tags,taken_at"
	if strings.Join(fields, ",") != want {
		t.Fatalf("published point fields %v, want %s", fields, want)
	}
}

// A derivative that keeps metadata stops the export before anything is published.
func TestExportRefusesRetainedMetadata(t *testing.T) {
	db, bucket := setup(t)
	for _, chunk := range []string{"EXIFgps", "XMP <x:xmpmeta/>", "ICCPcamera", "note home"} {
		t.Setenv("FAKE_WEBP_CHUNK", chunk)
		if err := export(context.Background(), db, t.TempDir()); err == nil || !strings.Contains(err.Error(), "retained metadata") {
			t.Fatalf("export with a derivative that holds %q: %v", chunk, err)
		}
		if objects := files(bucket); len(objects) != 0 {
			t.Fatalf("export published %v after refusing %q", objects, chunk)
		}
	}
}
