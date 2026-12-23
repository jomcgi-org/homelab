package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// objects lists the files under a directory that are at least this old.
func objects(root string, age time.Duration) []string {
	var names []string
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, statErr := d.Info(); statErr == nil && time.Since(info.ModTime()) >= age {
				name, _ := filepath.Rel(root, path)
				names = append(names, name)
			}
		}
		return nil
	})
	return names
}

// fakeBucket does the rclone commands that read or delete public objects.
func fakeBucket(command, root string, args []string) error {
	flag := func(name string) string { return args[slices.Index(args, name)+1] }
	switch command {
	case "cat":
		data, err := os.ReadFile(filepath.Join(root, flag("--include")))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		_, writeErr := os.Stdout.Write(data)
		return errors.Join(err, writeErr)
	case "lsf":
		age, err := time.ParseDuration(flag("--min-age"))
		for _, name := range objects(root, age) {
			fmt.Println(name)
		}
		return err
	default:
		list, err := io.ReadAll(os.Stdin)
		for _, name := range strings.Fields(string(list)) {
			err = errors.Join(err, os.Remove(filepath.Join(root, name)))
		}
		return err
	}
}

// publication runs exports against one bucket and moves its clock.
type publication struct {
	*testing.T
	db     *sql.DB
	bucket string
}

func (p publication) run() {
	p.Helper()
	if err := export(context.Background(), p.db, p.TempDir()); err != nil {
		p.Fatal(err)
	}
}

func (p publication) exec(statement string, args ...any) {
	p.Helper()
	if _, err := p.db.Exec(statement, args...); err != nil {
		p.Fatal(err)
	}
}

// named returns the manifest and every object that it names.
func (p publication) named() []string {
	p.Helper()
	var manifest struct {
		Files struct {
			Index string
			Trips map[string]string
		}
		Images []string
	}
	readJSON(p.T, filepath.Join(p.bucket, "latest.json"), &manifest)
	names := []string{"latest.json", manifest.Files.Index}
	for _, key := range manifest.Files.Trips {
		names = append(names, key)
	}
	for _, key := range manifest.Images {
		for _, preset := range []string{"thumb", "gallery", "preview", "display", "full"} {
			names = append(names, "trips/photos/"+key+"/"+preset+".webp")
		}
	}
	slices.Sort(names)
	return names
}

func (p publication) manifest() string {
	p.Helper()
	data, err := os.ReadFile(filepath.Join(p.bucket, "latest.json"))
	if err != nil {
		p.Fatal(err)
	}
	return string(data)
}

// refuses runs an export that must fail and leave the manifest alone.
func (p publication) refuses(reason string) {
	p.Helper()
	before := p.manifest()
	if err := export(context.Background(), p.db, p.TempDir()); err == nil || !strings.Contains(err.Error(), reason) {
		p.Fatalf("the export returned %v, want %q", err, reason)
	}
	if p.manifest() != before {
		p.Fatalf("an export that failed with %q published its manifest", reason)
	}
}

// holds fails unless the bucket has each of these objects.
func (p publication) holds(names []string) {
	p.Helper()
	for _, name := range names {
		if _, err := os.Stat(filepath.Join(p.bucket, name)); err != nil {
			p.Errorf("a payload left too early: %v", err)
		}
	}
}

// nextDay makes the public objects look like those of the day before.
func (p publication) nextDay() {
	p.Helper()
	p.wait(24 * time.Hour)
}

// wait makes the public objects look this much older.
func (p publication) wait(age time.Duration) {
	p.Helper()
	path := filepath.Join(p.bucket, "latest.json")
	manifest := map[string]any{}
	readJSON(p.T, path, &manifest)
	published := time.Now().Add(-age).UTC()
	manifest["asOf"] = published
	data, err := json.Marshal(manifest)
	if err != nil {
		p.Fatal(err)
	}
	if err = os.WriteFile(path, data, 0o600); err != nil {
		p.Fatal(err)
	}
	for _, name := range objects(p.bucket, 0) {
		uploaded := published.Add(-time.Minute)
		if err = os.Chtimes(filepath.Join(p.bucket, name), uploaded, uploaded); err != nil {
			p.Fatal(err)
		}
	}
}

// A withdrawn approval leaves no payload public. The payloads of the outgoing
// manifest stay for one more run, because readers can still hold it.
func TestWithdrawnApprovalLeavesTheBucket(t *testing.T) {
	db, bucket := setup(t)
	p := publication{t, db, bucket}
	p.run()
	outgoing := p.named()
	p.exec(`DELETE FROM trips.public_points`)
	p.nextDay()
	p.run()
	p.run() // The manifest is seconds old, so the mirror can still need the payloads.
	p.holds(outgoing)
	p.nextDay()
	unfinished := "trips/photos/img_next.jpg/thumb.webp"
	if err := copyFile(filepath.Join(bucket, "latest.json"), filepath.Join(bucket, unfinished)); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	before := objects(bucket, 0)
	p.run()
	want := append(p.named(), unfinished)
	slices.Sort(want)
	got := objects(bucket, 0)
	for _, name := range before {
		if !slices.Contains(got, name) && !strings.Contains(logged.String(), " "+name) {
			t.Errorf("the log does not name the deleted %s: %s", name, logged.String())
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the bucket holds %v, want only the manifest, its payloads and the upload of an unfinished run %v", got, want)
	}
	for _, name := range got {
		data, err := os.ReadFile(filepath.Join(bucket, name))
		if err != nil || strings.Contains(string(data), "60.7") || strings.Contains(string(data), "img_public") {
			t.Errorf("%s still holds the withdrawn point (%v)", name, err)
		}
	}
}

// Whatever the order of approvals, withdrawals and days, a reader of the
// outgoing or the current manifest finds each payload. Two days without a
// change leave only the payloads of the manifest.
func TestReadersKeepTheirPayloads(t *testing.T) {
	db, bucket := setup(t)
	p := publication{t, db, bucket}
	p.run()
	r := rand.New(rand.NewPCG(1, 2))
	for range 12 {
		change := `INSERT INTO trips.public_points VALUES ('yukon',$1) ON CONFLICT DO NOTHING`
		if r.IntN(2) == 0 {
			change = `DELETE FROM trips.public_points WHERE id=$1`
		}
		p.exec(change, []string{"public", "private"}[r.IntN(2)])
		if r.IntN(3) > 0 {
			p.nextDay()
		}
		outgoing := p.named()
		p.run()
		p.holds(append(outgoing, p.named()...))
	}
	for range 2 {
		p.nextDay()
		p.run()
	}
	if got, want := objects(bucket, 0), p.named(); !slices.Equal(got, want) {
		t.Fatalf("the bucket holds %v, want %v", got, want)
	}
	// With nothing to delete, the exporter sends no request, which fails here.
	t.Setenv("FAKE_FAIL_COMMAND", "delete")
	p.nextDay()
	p.run()
}

// A run that cannot finish the deletion must fail, and its retry must delete the
// payloads. The mirror can need them until 990 seconds after the change.
func TestFailedDeletionIsTriedAgain(t *testing.T) {
	db, bucket := setup(t)
	p := publication{t, db, bucket}
	p.run()
	withdrawn := "trips/photos/img_public.jpg/full.webp"
	p.exec(`DELETE FROM trips.public_points`)
	p.nextDay()
	p.run()
	p.wait(17 * time.Minute)
	p.run()
	p.holds([]string{withdrawn})
	p.nextDay()
	t.Setenv("FAKE_FAIL_COMMAND", "lsf")
	p.refuses("list payloads")
	t.Setenv("FAKE_FAIL_COMMAND", "delete")
	p.refuses("delete withdrawn payloads")
	t.Setenv("FAKE_FAIL_COMMAND", "")
	p.run()
	if _, err := os.Stat(filepath.Join(bucket, withdrawn)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the withdrawn photo is still public: %v", err)
	}
}

// Another export can publish while this one runs. This one then holds approvals
// that can be withdrawn by now, so it must not replace the newer manifest.
func TestOlderExportStops(t *testing.T) {
	db, bucket := setup(t)
	t.Setenv("FAKE_OTHER_EXPORT", "1")
	err := export(t.Context(), db, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "another export published") {
		t.Fatalf("the export returned %v", err)
	}
	var manifest struct{ Other bool }
	readJSON(t, filepath.Join(bucket, "latest.json"), &manifest)
	if !manifest.Other {
		t.Fatal("the older export replaced the newer manifest")
	}
}
