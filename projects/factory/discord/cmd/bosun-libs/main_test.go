package main

import (
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const bucket = "bosun-libs"

// fakeS3 keeps the bucket's objects in memory and records each write.
type fakeS3 struct {
	objects map[string]string
	writes  []string
	// getStatus, when set, answers each read of an object.
	getStatus int
	// truncated makes the list say that more objects follow.
	truncated bool
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key, isObject := strings.CutPrefix(r.URL.Path, "/"+bucket+"/")
	switch {
	case r.Method == http.MethodGet && isObject:
		if f.getStatus != 0 {
			w.WriteHeader(f.getStatus)
			return
		}
		body, ok := f.objects[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		io.WriteString(w, body)
	case r.Method == http.MethodGet && r.URL.Path == "/"+bucket:
		fmt.Fprintf(w, "<ListBucketResult><IsTruncated>%t</IsTruncated>", f.truncated)
		if f.truncated {
			io.WriteString(w, "<NextContinuationToken>next</NextContinuationToken>")
		}
		for _, k := range slices.Sorted(maps.Keys(f.objects)) {
			fmt.Fprintf(w, "<Contents><Key>%s</Key><Size>%d</Size></Contents>", k, len(f.objects[k]))
		}
		io.WriteString(w, "</ListBucketResult>")
	case r.Method == http.MethodPut && isObject:
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.objects[key] = string(body)
		f.writes = append(f.writes, "PUT "+key)
	case r.Method == http.MethodDelete && isObject:
		delete(f.objects, key)
		f.writes = append(f.writes, "DELETE "+key)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

// upload runs the command with the shipped files against a bucket that holds
// the stored objects. Each fault changes how the bucket answers.
func upload(t *testing.T, stored, shipped map[string]string, faults ...func(*fakeS3)) (*fakeS3, error) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range shipped {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s3 := &fakeS3{objects: maps.Clone(stored)}
	for _, fault := range faults {
		fault(s3)
	}
	srv := httptest.NewServer(s3)
	defer srv.Close()
	for name, value := range map[string]string{
		"LIB_DIR":               dir,
		"BUCKET":                bucket,
		"AWS_ENDPOINT_URL":      srv.URL,
		"AWS_REGION":            "garage",
		"AWS_ACCESS_KEY_ID":     "test-id",
		"AWS_SECRET_ACCESS_KEY": "test-key",
	} {
		t.Setenv(name, value)
	}
	err := run(slog.New(slog.DiscardHandler))
	return s3, err
}

// Published pages pin a library file's hash.
// invariant: HOME-2608-1
func TestAChangedLibraryFileIsRefused(t *testing.T) {
	for name, changed := range map[string]string{
		"equal size": "a{color:tan}",
		"other size": "a{color:black}",
	} {
		t.Run(name, func(t *testing.T) {
			stored := map[string]string{"house-2.css": "a{color:red}"}
			s3, err := upload(t, stored, map[string]string{"house-2.css": changed})
			if err == nil || !strings.Contains(err.Error(), "house-2.css: the stored file differs; publish a new version under a new name") {
				t.Fatalf("err = %v, want a refusal that asks for a new name", err)
			}
			if len(s3.writes) != 0 || !maps.Equal(s3.objects, stored) {
				t.Fatalf("writes = %v, objects = %v, want the stored file untouched", s3.writes, s3.objects)
			}
		})
	}
}

// A refused file leaves the files after it in name order to upload.
// invariant: HOME-2608-1
func TestARefusedFileDoesNotStopTheOtherFiles(t *testing.T) {
	stored := map[string]string{"a-1.css": "a{color:red}"}
	s3, err := upload(t, stored, map[string]string{"a-1.css": "a{color:tan}", "b-1.woff2": "font"})
	if err == nil || !strings.Contains(err.Error(), "a-1.css: the stored file differs") {
		t.Fatalf("err = %v, want a refusal of a-1.css", err)
	}
	want := map[string]string{"a-1.css": "a{color:red}", "b-1.woff2": "font"}
	if !maps.Equal(s3.objects, want) {
		t.Fatalf("objects = %v, want %v", s3.objects, want)
	}
}

// A read that fails is neither "missing" nor "equal": nothing is written.
// invariant: HOME-2608-1
func TestAFailedReadWritesNothing(t *testing.T) {
	for name, status := range map[string]int{
		"server error":        http.StatusInternalServerError,
		"gone after the list": http.StatusNotFound,
	} {
		t.Run(name, func(t *testing.T) {
			stored := map[string]string{"house-2.css": "a{color:red}"}
			shipped := map[string]string{"house-2.css": "a{color:tan}", "new-1.css": "b{}"}
			s3, err := upload(t, stored, shipped, func(f *fakeS3) { f.getStatus = status })
			if err == nil || !strings.Contains(err.Error(), "house-2.css") {
				t.Fatalf("err = %v, want the read error of house-2.css", err)
			}
			if len(s3.writes) != 0 || !maps.Equal(s3.objects, stored) {
				t.Fatalf("writes = %v, objects = %v, want the bucket untouched", s3.writes, s3.objects)
			}
		})
	}
}

// A stored file after the end of the list would look new.
// invariant: HOME-2608-1
func TestAnIncompleteListWritesNothing(t *testing.T) {
	stored := map[string]string{"house-2.css": "a{color:red}"}
	s3, err := upload(t, stored, map[string]string{"house-3.css": "new"}, func(f *fakeS3) { f.truncated = true })
	if err == nil || !strings.Contains(err.Error(), "more objects") {
		t.Fatalf("err = %v, want a stop on the incomplete list", err)
	}
	if len(s3.writes) != 0 {
		t.Fatalf("writes = %v, want none", s3.writes)
	}
}

func TestAnEqualLibraryFileIsSkipped(t *testing.T) {
	files := map[string]string{"house-2.css": "a{color:red}", "inter-1-latin.woff2": "font"}
	s3, err := upload(t, files, files)
	if err != nil {
		t.Fatal(err)
	}
	if len(s3.writes) != 0 {
		t.Fatalf("writes = %v, want none", s3.writes)
	}
}

func TestNewFilesAndPagesAreUploadedAndOldVersionsStay(t *testing.T) {
	s3, err := upload(t,
		map[string]string{
			"house-1.css":        "old version",
			"selftest/page.html": "old",
			"licenses/gone.txt":  "a license that the image no longer ships",
		},
		map[string]string{"house-2.css": "new version", "selftest/page.html": "new"},
	)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"house-1.css":        "old version",
		"house-2.css":        "new version",
		"selftest/page.html": "new",
	}
	if !maps.Equal(s3.objects, want) {
		t.Fatalf("objects = %v, want %v", s3.objects, want)
	}
}
