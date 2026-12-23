package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A part of an upload form is a file, or a text when it has no file name.
type part struct{ name, file, data string }

func form(parts ...part) (contentType string, body []byte) {
	var out bytes.Buffer
	w := multipart.NewWriter(&out)
	for _, p := range parts {
		if p.file == "" {
			_ = w.WriteField(p.name, p.data)
		} else if file, err := w.CreateFormFile(p.name, p.file); err == nil {
			_, _ = io.WriteString(file, p.data)
		}
	}
	w.Close()
	return w.FormDataContentType(), out.Bytes()
}

// post sends a body as it is. Each answer is JSON and says so.
func post(t *testing.T, s service, query, contentType string, body io.Reader) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/trips/ingest?"+query, body)
	req.Header.Set("Content-Type", contentType)
	rec := httptest.NewRecorder()
	s.ingest(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("answer %d is no JSON: %q (%v)", rec.Code, rec.Body, rec.Header())
	}
	return rec.Code, out
}

// stored returns the number of points and the files in private storage.
func stored(t *testing.T, s service, db *sql.DB) (points int, names []string) {
	t.Helper()
	if err := db.QueryRow("SELECT count(*) FROM trips.points").Scan(&points); err != nil {
		t.Fatal(err)
	}
	paths, _ := filepath.Glob(filepath.Join(s.originals, "*"))
	for _, path := range paths {
		names = append(names, filepath.Base(path))
	}
	return points, names
}

// The answer names each missing field in the format of FastAPI, which the clients
// of the hub read. Only a file with the name "image" is the photo.
func TestForm(t *testing.T) {
	t.Parallel()
	s, _ := setup(t)
	data := string(fixture(t, "geotagged.jpg"))
	photo := part{"image", "photo.jpg", data}
	for name, c := range map[string]struct {
		query   string
		parts   []part
		missing string
	}{
		"complete":             {"trip=yukon", []part{photo}, "null"},
		"other parts first":    {"trip=yukon", []part{{"image", "", data}, {"thumbnail", "small.jpg", "x"}, photo}, "null"},
		"no trip":              {"", []part{photo}, `[["query","trip"]]`},
		"no photo":             {"trip=yukon", nil, `[["body","image"]]`},
		"no trip and no photo": {"", nil, `[["query","trip"],["body","image"]]`},
		"text for a photo":     {"trip=yukon", []part{{"image", "", data}}, `[["body","image"]]`},
		"photo with no name":   {"trip=yukon", []part{{"photo", "photo.jpg", data}}, `[["body","image"]]`},
		"no form":              {"", nil, `[["query","trip"],["body","image"]]`},
	} {
		contentType, body := form(c.parts...)
		if name == "no form" {
			contentType, body = "application/json", []byte("{}")
		}
		status, out := post(t, s, c.query, contentType, bytes.NewReader(body))
		var places []any
		if details, ok := out["detail"].([]any); ok {
			for _, detail := range details {
				places = append(places, detail.(map[string]any)["loc"])
			}
		}
		missing, _ := json.Marshal(places)
		if want := map[bool]int{true: 201, false: 422}[c.missing == "null"]; status != want || string(missing) != c.missing {
			t.Errorf("%s: %d %v, want %d and missing %s", name, status, out, want, c.missing)
		}
	}
}

// Wherever a request stops, the service does not confirm the photo and keeps no
// part of it. Only the boundary behind the photo says that the photo is complete.
func TestCutRequest(t *testing.T) {
	t.Parallel()
	s, db := setup(t)
	photo := fixture(t, "geotagged.jpg")
	contentType, body := form(part{"image", "photo.jpg", string(photo)})
	_, boundary, _ := strings.Cut(contentType, "boundary=")
	begin := bytes.Index(body, photo)
	end := begin + len(photo) + len("\r\n--"+boundary)
	for cut := range end {
		want := 400
		if cut < begin {
			want = 422
		}
		if status, out := post(t, s, "trip=yukon", contentType, bytes.NewReader(body[:cut])); status != want {
			t.Fatalf("request that stops at byte %d of %d: %d %v, want %d", cut, len(body), status, out, want)
		}
	}
	if points, names := stored(t, s, db); points != 0 || len(names) != 0 {
		t.Errorf("the cut requests left %d points and %v", points, names)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// The largest photo passes with the form around it. One more byte is too much.
func TestLargestPhoto(t *testing.T) {
	t.Parallel()
	s, db := setup(t)
	photo := fixture(t, "geotagged.jpg")
	contentType, body := form(part{"image", "photo.jpg", string(photo)})
	end := bytes.Index(body, photo) + len(photo)
	send := func(size int) (int, map[string]any) {
		padding := io.LimitReader(zeros{}, int64(size-len(photo)))
		return post(t, s, "trip=yukon", contentType, io.MultiReader(bytes.NewReader(body[:end]), padding, bytes.NewReader(body[end:])))
	}
	if status, out := send(maxUpload + 1); status != 413 {
		t.Errorf("photo of one byte too much: %d %v, want 413", status, out)
	}
	if points, names := stored(t, s, db); points != 0 || len(names) != 0 {
		t.Errorf("the photo that is too large left %d points and %v", points, names)
	}
	status, out := send(maxUpload)
	if status != 201 {
		t.Fatalf("largest photo: %d %v, want 201", status, out)
	}
	if info, err := os.Stat(filepath.Join(s.originals, out["image"].(string))); err != nil || info.Size() != maxUpload {
		t.Errorf("original of the largest photo: %v (%v)", info, err)
	}
}

// 255 bytes are too few for a photo. The answer then gives the size, because the
// file is probably an error text.
func TestSmallestPhoto(t *testing.T) {
	t.Parallel()
	s, _ := setup(t)
	for size, want := range map[int]string{
		0:   "image too small (0 bytes), likely corrupt or an error body",
		255: "image too small (255 bytes), likely corrupt or an error body",
		256: "not a valid image",
	} {
		if status, out := upload(t, s, "trip=yukon", make([]byte, size)); status != 422 || out["detail"] != want {
			t.Errorf("%d bytes: %d %v, want 422 %s", size, status, out, want)
		}
	}
}

// When the storage or the database fails, the client gets a 500 and keeps its
// photo. After the repair, the same upload gives one point and one original.
func TestUploadAfterAFault(t *testing.T) {
	t.Parallel()
	s, db := setup(t)
	photo := fixture(t, "geotagged.jpg")
	digest := sha256.Sum256(photo)
	original := fmt.Sprintf("img_%x.jpg", digest[:6])
	run := func(statement string) func() error {
		return func() error { _, err := db.Exec(statement); return err }
	}
	for _, c := range []struct {
		name, detail string
		fail, repair func() error
	}{
		{
			"no directory", "private storage unavailable",
			func() error { return os.Rename(s.originals, s.originals+".away") },
			func() error { return os.Rename(s.originals+".away", s.originals) },
		},
		{
			"name in use by a directory", "private storage unavailable",
			func() error { return os.Mkdir(filepath.Join(s.originals, original), 0o700) },
			func() error { return os.Remove(filepath.Join(s.originals, original)) },
		},
		{
			"no trips", "trip unavailable",
			run("ALTER TABLE trips.trips RENAME TO away"), run("ALTER TABLE trips.away RENAME TO trips"),
		},
		{
			"unknown zone", "trip timezone unavailable",
			run("UPDATE trips.trips SET timezone='Yukon/Nowhere'"), run("UPDATE trips.trips SET timezone='America/Vancouver'"),
		},
		{
			"no room for a point", "point write failed",
			run("ALTER TABLE trips.points ADD CONSTRAINT room CHECK (false) NOT VALID"), run("ALTER TABLE trips.points DROP CONSTRAINT room"),
		},
	} {
		if err := c.fail(); err != nil {
			t.Fatal(err)
		}
		if status, out := upload(t, s, "trip=yukon", photo); status != 500 || out["detail"] != c.detail {
			t.Errorf("%s: %d %v, want 500 %s", c.name, status, out, c.detail)
		}
		if err := c.repair(); err != nil {
			t.Fatal(err)
		}
		if points, _ := stored(t, s, db); points != 0 {
			t.Errorf("%s: %d points after a 500", c.name, points)
		}
		status, out := upload(t, s, "trip=yukon", photo)
		points, names := stored(t, s, db)
		if status != 201 || out["image"] != original || points != 1 || len(names) != 1 || names[0] != original {
			t.Errorf("%s: upload after the repair: %d %v with %d points and %v", c.name, status, out, points, names)
		}
		if err := run("DELETE FROM trips.points")(); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(s.originals, original)); err != nil {
			t.Fatal(err)
		}
	}
}

// A request that waits for a slot leaves the queue when its client goes.
func TestClosedRequestLeavesTheQueue(t *testing.T) {
	s := service{slots: make(chan struct{})} // No slot is ever free.
	ctx, leave := context.WithCancel(t.Context())
	leave()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.ingest(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/trips/ingest", nil))
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Error("the closed request still waits")
	}
}

// Without its tool or its volume, the service does not start. It would refuse good
// photos, or keep originals in a place that the pod loses.
func TestStart(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	empty, tools := t.TempDir(), t.TempDir()
	for _, name := range []string{"exiftool", "ingest"} {
		if err := os.Symlink(self, filepath.Join(tools, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ path, originals, reason string }{
		{empty, t.TempDir(), "exiftool"},
		{tools, "", "TRIPS_ORIGINALS"},
		{tools, "originals", "TRIPS_ORIGINALS"},
	} {
		ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
		cmd := exec.CommandContext(ctx, filepath.Join(tools, "ingest"))
		cmd.Env = []string{"PATH=" + c.path, "TRIPS_ORIGINALS=" + c.originals}
		out, err := cmd.CombinedOutput()
		stop()
		if err == nil || cmd.ProcessState.ExitCode() != 1 || !strings.Contains(string(out), c.reason) {
			t.Errorf("start with PATH %q and originals %q: %v %s, want an error about %s", c.path, c.originals, err, out, c.reason)
		}
	}
}
