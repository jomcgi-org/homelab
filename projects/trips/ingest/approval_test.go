package main

import (
	"database/sql"
	"encoding/binary"
	"fmt"
	"maps"
	"testing"
	"time"
)

type point struct {
	values, elevation string
	approved          bool
}

func points(t *testing.T, db *sql.DB) map[string]point {
	t.Helper()
	rows, err := db.Query(`SELECT p.trip_slug||' '||p.id, to_jsonb(p)-'{elevation,created_at}'::text[], coalesce(p.elevation::text,'none'), a.id IS NOT NULL
FROM trips.points p LEFT JOIN trips.public_points a USING (trip_slug,id)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	all := map[string]point{}
	for rows.Next() {
		var key string
		var p point
		if err := rows.Scan(&key, &p.values, &p.elevation, &p.approved); err != nil {
			t.Fatal(err)
		}
		all[key] = p
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return all
}

// A repeat upload gives a point the values of its photo again. An approval covers
// the values that it was given for, so it ends when one of them was different.
// The approvals of other points stay, also that of the same photo in another trip.
// The elevation comes from the position, and no upload brings one.
func TestApprovalCoversEachValue(t *testing.T) {
	t.Parallel()
	s, db := setup(t)
	run := func(statement string, args ...any) {
		t.Helper()
		if _, err := db.Exec(statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	run("INSERT INTO trips.trips (slug,title) VALUES ('alps','Alps')")
	run("INSERT INTO trips.public_trips SELECT slug FROM trips.trips")
	order := binary.BigEndian
	taken := []entry{{0x9003, 2, []byte("2024:06:16 09:00:00\x00")}}
	photos := map[string][]byte{
		"photo with all values":  fixture(t, "geotagged.jpg"),
		"photo without exposure": tagged(t, tiff(order, nil, taken, location(order, "N", 60, "W", 135))),
	}
	ids := map[string]any{}
	for name, photo := range photos {
		for _, trip := range []string{"yukon", "alps"} {
			status, out := upload(t, s, "trip="+trip+"&source="+trip, photo)
			if status != 201 {
				t.Fatalf("%s: %d %v", name, status, out)
			}
			ids[name] = out["id"]
		}
	}
	other := map[string]string{
		"double precision": "coalesce(%s,0)+0.00001", "integer": "coalesce(%s,0)+1", "text": "coalesce(%s,'')||'1'",
		"ARRAY": "%s||'{lake}'::text[]", "timestamp with time zone": "%s+interval '1 second'",
	}
	rows, err := db.Query("SELECT column_name, data_type, is_nullable='YES' FROM information_schema.columns WHERE table_schema='trips' AND table_name='points' AND column_name NOT IN ('trip_slug','id')")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	changes := map[string][]string{}
	for rows.Next() {
		var column, kind string
		var nullable bool
		if err := rows.Scan(&column, &kind, &nullable); err != nil || other[kind] == "" {
			t.Fatalf("no other value for column %s of type %s (%v)", column, kind, err)
		}
		changes[column] = []string{fmt.Sprintf(other[kind], column)}
		if nullable {
			changes[column] = append(changes[column], "NULL")
		}
	}
	if len(changes) < 13 {
		t.Fatalf("the points have only the columns %v", changes)
	}
	for name, photo := range photos {
		target := fmt.Sprint("yukon ", ids[name])
		for column, values := range changes {
			for _, value := range values {
				run("UPDATE trips.points SET elevation=345")
				run("INSERT INTO trips.public_points SELECT trip_slug,id FROM trips.points ON CONFLICT DO NOTHING")
				want := points(t, db)
				run("UPDATE trips.points SET "+column+"="+value+" WHERE trip_slug='yukon' AND id=$1", ids[name])
				before, expect := points(t, db)[target], want[target]
				expect.elevation, expect.approved = before.elevation, before.values == expect.values
				if column == "lat" || column == "lng" {
					expect.elevation = "none"
				}
				want[target] = expect
				if status, out := upload(t, s, "trip=yukon&source=yukon", photo); status != 201 {
					t.Fatalf("%s again: %d %v", name, status, out)
				}
				if got := points(t, db); !maps.Equal(got, want) {
					t.Errorf("%s again, where %s was %s:\n got %v\nwant %v", name, column, value, got, want)
				}
			}
		}
	}
}

// An approval that starts before a repeat upload, and ends during it, was given
// for the old values.
func TestApprovalDuringAnUpload(t *testing.T) {
	t.Parallel()
	s, db := setup(t)
	photo := fixture(t, "geotagged.jpg")
	if status, out := upload(t, s, "trip=yukon", photo); status != 201 {
		t.Fatalf("first upload: %d %v", status, out)
	}
	if _, err := db.Exec("INSERT INTO trips.public_trips VALUES ('yukon')"); err != nil {
		t.Fatal(err)
	}
	approval, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer approval.Rollback()
	if _, err := approval.Exec("INSERT INTO trips.public_points SELECT trip_slug,id FROM trips.points"); err != nil {
		t.Fatal(err)
	}
	var status int
	done := make(chan struct{})
	go func() {
		defer close(done)
		status, _ = upload(t, s, "trip=yukon&tags=private", photo)
	}()
	for ready, end := false, time.Now().Add(10*time.Second); !ready && time.Now().Before(end); {
		select {
		case <-done:
			ready = true
		case <-time.After(10 * time.Millisecond):
			if err := db.QueryRow("SELECT count(*)>0 FROM pg_stat_activity WHERE wait_event_type='Lock' AND datname=current_database()").Scan(&ready); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := approval.Commit(); err != nil {
		t.Fatal(err)
	}
	if <-done; status != 201 {
		t.Fatalf("upload during the approval: %d", status)
	}
	for key, p := range points(t, db) {
		if p.approved {
			t.Errorf("the approval of the old values covers the new values of %s: %s", key, p.values)
		}
	}
}
