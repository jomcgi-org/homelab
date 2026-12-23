package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A full disk is a fault of the service. A 400 would tell the client that it sent
// half a photo. The service keeps no part of the photo.
func TestFullDisk(t *testing.T) {
	s, _ := setup(t)
	photo := fixture(t, "geotagged.jpg")
	limit := func(size uint64) uint64 {
		t.Helper()
		var file syscall.Rlimit
		if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &file); err != nil {
			t.Fatal(err)
		}
		before := file.Cur
		file.Cur = size
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &file); err != nil {
			t.Fatal(err)
		}
		return before
	}
	// Above this size, a write to a file fails, as it does on a full disk.
	normal := limit(uint64(len(photo) / 2))
	status, out := upload(t, s, "trip=yukon", photo)
	limit(normal)
	if status != 500 || out["detail"] != "private storage unavailable" {
		t.Errorf("upload to a full disk: %d %v, want 500", status, out)
	}
	if files, _ := filepath.Glob(filepath.Join(s.originals, "*")); len(files) != 0 {
		t.Errorf("the full disk holds %v", files)
	}
	if status, out := upload(t, s, "trip=yukon", photo); status != 201 {
		t.Errorf("upload after the disk has room again: %d %v", status, out)
	}
	half := strings.NewReader("--b\r\nContent-Disposition: form-data; name=\"image\"; filename=\"photo\"\r\n\r\nhalf a photo")
	req := httptest.NewRequest(http.MethodPost, "/api/trips/ingest?trip=yukon", half)
	req.Header.Set("Content-Type", "multipart/form-data; boundary=b")
	rec := httptest.NewRecorder()
	if s.ingest(rec, req); rec.Code != 400 {
		t.Errorf("half a photo: %d %s, want 400", rec.Code, rec.Body)
	}
}

// PostgreSQL writes a time before year 1 with BC, which the site cannot read. Such
// a photo gets its upload time, like each photo with an unreadable camera time.
func TestCameraTimeBeforeYearOne(t *testing.T) {
	s, db := setup(t)
	for zone, stamp := range map[string]string{
		"America/Vancouver": "0000:01:01 00:00:00",
		"Asia/Tokyo":        "0001:01:01 00:00:00", // still year 0 in UTC
	} {
		if _, err := db.Exec(`UPDATE trips.trips SET timezone=$1`, zone); err != nil {
			t.Fatal(err)
		}
		photo := bytes.ReplaceAll(fixture(t, "geotagged.jpg"), []byte("2024:06:15 14:30:00"), []byte(stamp))
		before := time.Now().Add(-time.Second)
		status, out := upload(t, s, "trip=yukon", photo)
		if status != 201 {
			t.Fatalf("camera time %s: %d %v", stamp, status, out)
		}
		var taken string
		var fallback bool
		if err := db.QueryRow(`SELECT to_jsonb(taken_at), taken_at >= $2 FROM trips.points WHERE id=$1`, out["id"], before).Scan(&taken, &fallback); err != nil {
			t.Fatal(err)
		}
		if !fallback {
			t.Errorf("camera time %s in %s became %s, want the upload time", stamp, zone, taken)
		}
	}
}
