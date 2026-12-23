package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The Job and its alert see only the exit code. An export that cannot start
// returns 1 and publishes nothing.
func TestExitCode(t *testing.T) {
	_, bucket := setup(t)
	for _, c := range []struct{ name, value, reason string }{
		{"BUCKET", "", "BUCKET required"},
		{"TRIPS_PUBLIC_BASE", "", "TRIPS_PUBLIC_BASE required"},
		{"AWS_ENDPOINT_URL", "", "AWS_ENDPOINT_URL required"},
		{"DATABASE_URL", "", "DATABASE_URL required"},
		{"DATABASE_URL", "host=127.0.0.1 port=1 user=nobody sslmode=disable", "connection refused"},
		{"TRIPS_ORIGINALS", "", "TRIPS_ORIGINALS required"},
		{"TMPDIR", "/dev/null", "/dev/null"},
	} {
		value := os.Getenv(c.name)
		t.Setenv(c.name, c.value)
		if code, out := process(t); code != 1 || !strings.Contains(out, "Trips export failed: ") || !strings.Contains(out, c.reason) {
			t.Errorf("export with %s=%q returns %d: %s, want 1 and %q", c.name, c.value, code, out, c.reason)
		}
		t.Setenv(c.name, value)
	}
	if public := files(bucket); len(public) != 0 {
		t.Errorf("the failed exports published %v", public)
	}
	t.Setenv("TMPDIR", t.TempDir())
	if code, out := process(t); code != 0 || out != "" {
		t.Errorf("the export returns %d: %s", code, out)
	}
	complete(t, bucket)
}

// An approved trip or point can name a file that is no photo, or hold a value that
// the site does not read. The exporter refuses it, and the manifest stays.
func TestExportRefusesOtherValues(t *testing.T) {
	db, bucket := setup(t)
	p := publication{t, db, bucket}
	p.run()
	reset := "UPDATE trips.trips SET default_image=NULL, highlights='[]'; UPDATE trips.points SET image=NULL"
	for _, key := range []string{"../secret.jpg", "img_a/../../secret.jpg", "img_.jpg", "img_a.png", "img_a.jpg\n", "IMG_a.jpg", "img_" + strings.Repeat("a", 65) + ".jpg"} {
		for _, statement := range []string{
			"UPDATE trips.trips SET default_image=$1",
			"UPDATE trips.trips SET highlights=jsonb_build_array(jsonb_build_object('image',$1::text))",
			"UPDATE trips.points SET image=$1",
		} {
			p.exec(reset)
			p.exec(statement, key)
			p.refuses("invalid approved image key")
		}
	}
	p.exec(reset)
	p.exec(`UPDATE trips.trips SET highlights='[{"title": {"note": "private"}}]'`)
	p.refuses("trip yukon: highlight 0: title")
	p.exec(reset)
	p.run()
}

// The database can fail after it has sent the first trip. An export of this one
// trip would remove the others from the site.
func TestDatabaseFailsHalfway(t *testing.T) {
	db, bucket := setup(t)
	db.SetMaxOpenConns(1) // The settings below hold for one connection.
	p := publication{t, db, bucket}
	p.exec("INSERT INTO trips.public_trips VALUES ('draft'); INSERT INTO trips.public_points VALUES ('draft','hidden')")
	p.run()
	p.exec(`ALTER TABLE trips.points RENAME TO stored;
CREATE VIEW trips.points AS SELECT trip_slug, id, lat/(CASE WHEN trip_slug='draft' THEN 0 ELSE 1 END) AS lat, lng, taken_at, image, tags, elevation, iso, shutter_speed, aperture, focal_length_35mm FROM trips.stored;
SET enable_sort=off; SET enable_hashjoin=off; SET enable_mergejoin=off`)
	rows, err := db.Query(query)
	if err != nil || !rows.Next() {
		t.Fatalf("the database fails before the first trip: %v", err)
	}
	rows.Close()
	p.refuses("division by zero")
}

// Nobody can say which payloads a damaged manifest names. So the exporter deletes
// none, and an operator must look.
func TestDamagedManifest(t *testing.T) {
	db, bucket := setup(t)
	p := publication{t, db, bucket}
	p.run()
	p.exec("DELETE FROM trips.public_points")
	p.nextDay()
	held := objects(bucket, 0)
	if err := os.WriteFile(filepath.Join(bucket, "latest.json"), []byte(p.manifest()[:40]), 0o600); err != nil {
		t.Fatal(err)
	}
	p.refuses("read the outgoing manifest")
	p.holds(held)
}

// A scratch disk that takes no more files stops the export before its manifest,
// whichever file has no room.
func TestFullScratch(t *testing.T) {
	db, bucket := setup(t)
	p := publication{t, db, bucket}
	scratch := t.TempDir()
	if err := export(t.Context(), db, scratch); err != nil {
		t.Fatal(err)
	}
	before, written := p.manifest(), files(scratch)
	if len(written) != 3 {
		t.Fatalf("the export wrote %v, want a trip, the index and the manifest", written)
	}
	for _, name := range append(written, "trips", "photos") {
		// No file can have the name of a directory, and no directory that of a file.
		full := t.TempDir()
		block := func(path string) error { return os.WriteFile(path, nil, 0o600) }
		if filepath.Ext(name) == ".json" {
			block = func(path string) error { return os.MkdirAll(path, 0o700) }
		}
		if err := block(filepath.Join(full, name)); err != nil {
			t.Fatal(err)
		}
		if err := export(t.Context(), db, full); err == nil || p.manifest() != before {
			t.Errorf("export with no room for %s: %v, new manifest %t", name, err, p.manifest() != before)
		}
	}
}
