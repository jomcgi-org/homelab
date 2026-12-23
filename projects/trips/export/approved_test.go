package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
)

// Each day, some approvals come and others go. Two days later the bucket holds
// exactly the approved rows, with the values of the database. The points of all
// trips have the same IDs, and many have the same time.
func TestBucketHoldsTheApprovedRows(t *testing.T) {
	db, bucket := setup(t)
	p := publication{t, db, bucket}
	p.exec("DELETE FROM trips.trips")
	r := rand.New(rand.NewPCG(1, 2))
	maybe := func(value any) any {
		if r.IntN(3) == 0 {
			return nil
		}
		return value
	}
	photo := func(name string) any {
		if err := os.WriteFile(filepath.Join(os.Getenv("TRIPS_ORIGINALS"), name), []byte("original"), 0o600); err != nil {
			t.Fatal(err)
		}
		return maybe(name)
	}
	slugs := []string{"4", "3" + strings.Repeat("ö", 100), `2 "über" 100%`, "1 a.b~c+d", "0"}
	covers := map[string]any{}
	points := map[string][]object{}
	for i, slug := range slugs {
		covers[slug] = photo(fmt.Sprintf("img_%d.jpg", i))
		p.exec("INSERT INTO trips.trips (slug,title,default_image) VALUES ($1,$1,$2)", slug, covers[slug])
		for id := range 6 {
			point := object{
				"id": fmt.Sprint(id), "lat": r.Float64()*180 - 90, "lng": r.Float64()*360 - 180,
				"taken_at": time.Date(2024, 6, 1+r.IntN(3), 12, 0, 0, 0, time.UTC), "tags": []string{fmt.Sprintf("tag %d-%d", i, id)},
				"image": photo(fmt.Sprintf("img_%d-%d.jpg", i, id%3)), "elevation": maybe(r.Float64() * 1000), "iso": maybe(r.IntN(1000)),
				"shutter_speed": maybe(fmt.Sprintf("1/%d", 2+id)), "aperture": maybe(r.Float64()), "focal_length_35mm": maybe(r.IntN(100)),
			}
			p.exec(
				"INSERT INTO trips.points (trip_slug,id,lat,lng,taken_at,image,tags,elevation,iso,shutter_speed,aperture,focal_length_35mm) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)",
				slug, point["id"], point["lat"], point["lng"], point["taken_at"], point["image"], pq.Array(point["tags"]),
				point["elevation"], point["iso"], point["shutter_speed"], point["aperture"], point["focal_length_35mm"],
			)
			points[slug] = append(points[slug], point)
		}
		slices.SortStableFunc(points[slug], func(a, b object) int { return a["taken_at"].(time.Time).Compare(b["taken_at"].(time.Time)) })
	}
	p.run()
	for _, chance := range []int{3, 1, 2, 0} { // of three
		p.exec("DELETE FROM trips.public_trips")
		images := map[any]bool{nil: true}
		var want []string
		for _, slug := range slugs {
			if r.IntN(3) >= chance {
				continue
			}
			p.exec("INSERT INTO trips.public_trips VALUES ($1)", slug)
			images[covers[slug]] = true
			approved := []object{}
			for _, point := range points[slug] {
				if r.IntN(3) < chance {
					p.exec("INSERT INTO trips.public_points VALUES ($1,$2)", slug, point["id"])
					images[point["image"]] = true
					approved = append(approved, point)
				}
			}
			text, err := json.Marshal([]any{slug, approved})
			if err != nil {
				t.Fatal(err)
			}
			want = append(want, string(text))
		}
		for range 2 {
			p.nextDay()
			p.run()
		}
		trips, photos := complete(t, bucket)
		var got []string
		for _, trip := range trips {
			for _, point := range trip.Points {
				taken, err := time.Parse(time.RFC3339, fmt.Sprint(point["taken_at"]))
				if err != nil {
					t.Fatal(err)
				}
				point["taken_at"] = taken.UTC()
			}
			text, err := json.Marshal([]any{trip.Trip["slug"], trip.Points})
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, string(text))
		}
		if !slices.Equal(got, want) {
			t.Errorf("public trips and points:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		for _, photo := range photos {
			if !images[photo] {
				t.Errorf("%s is public, and nobody approved it", photo)
			}
		}
		if len(photos) != len(images)-1 {
			t.Errorf("photos %v, want those of the approved rows %v", photos, images)
		}
		if held, named := objects(bucket, 0), p.named(); !slices.Equal(held, named) {
			t.Errorf("the bucket holds %v, want only what the manifest names: %v", held, named)
		}
	}
}
