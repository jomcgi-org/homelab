package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/r2"
)

type pollLine struct {
	Time            time.Time
	Level, Msg, Err string
	Since           time.Time `json:"failing_since"`
}

func pollLines(t *testing.T, log *bytes.Buffer) []pollLine {
	t.Helper()
	var lines []pollLine
	for dec := json.NewDecoder(log); dec.More(); {
		var line pollLine
		if err := dec.Decode(&line); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
	}
	return lines
}

// polled gives each try its answer, one a minute, and returns the log lines
// with minutes for times. After the last try the connector stops.
func polled(t *testing.T, tries []error) (lines []string) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		start, next := time.Now(), 0
		var log bytes.Buffer
		ctx, stop := context.WithCancel(t.Context())
		poll(ctx, slog.New(slog.NewJSONHandler(&log, nil)), "x", time.Minute, func(ctx context.Context) error {
			if deadline, _ := ctx.Deadline(); !deadline.Equal(time.Now().Add(time.Minute)) {
				t.Fatalf("a refresh can run until %s, want one interval", deadline)
			}
			if next == len(tries) { // The connector stops during a refresh.
				stop()
				if ctx.Err() == nil {
					t.Fatal("a refresh runs on after the connector stops")
				}
				return ctx.Err()
			}
			next++
			return tries[next-1]
		})
		minute := func(at time.Time) int { return int(at.Sub(start) / time.Minute) }
		for _, line := range pollLines(t, &log) {
			lines = append(lines, fmt.Sprintf("%d: %s %s, since %d: %s", minute(line.Time), line.Level, line.Msg, minute(line.Since), line.Err))
		}
	})
	return lines
}

// Whatever the outages are, each gets a line at its start, one for each further
// hour and one at its end. A line names the cause of that moment.
func TestEachOutageGetsFewLines(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	either := func(a, b int) int { return []int{a, b}[r.IntN(2)] }
	var tries []error
	var want []string
	for outage := range 60 {
		tries = append(tries, make([]error, either(0, r.IntN(90)))...)
		since, logged := len(tries), 0
		for run := range 1 + r.IntN(4) {
			if run > 0 { // Too few good refreshes to end the outage.
				tries = append(tries, make([]error, 1+r.IntN(4))...)
			}
			cause := fmt.Errorf("cause %d of outage %d", run, outage)
			for range either(1, 1+r.IntN(200)) {
				if now := len(tries); now == since || now-logged >= 60 {
					logged = now
					want = append(want, fmt.Sprintf("%d: WARN x snapshot refresh failed, since %d: %v", now, since, cause))
				}
				tries = append(tries, cause)
			}
		}
		tries = append(tries, make([]error, 5)...)
		want = append(want, fmt.Sprintf("%d: WARN x snapshot refresh works again, since %d: ", len(tries)-1, since))
	}
	got := polled(t, tries)
	for i := range min(len(got), len(want)) {
		if got[i] != want[i] {
			t.Fatalf("line %d is %q, want %q", i, got[i], want[i])
		}
	}
	if len(got) != len(want) {
		t.Fatalf("the log has %d lines, want %d", len(got), len(want))
	}
}

// Nothing publishes the snapshot for ten minutes. Then its first copy arrives,
// and the store refuses it.
func TestARefusedFirstCopyIsLoggedAtOnce(t *testing.T) {
	absent := fmt.Errorf("%w: b/k", r2.ErrNotFound)
	tries := slices.Concat(slices.Repeat([]error{absent}, 10), slices.Repeat([]error{errors.New("bad schema"), absent}, 20))
	want := []string{
		"0: WARN x snapshot refresh failed, since 0: r2: object not found: b/k",
		"10: WARN x snapshot refresh failed, since 0: bad schema",
	}
	if got := polled(t, tries); !slices.Equal(got, want) {
		t.Fatalf("lines: %q, want %q", got, want)
	}
}

type absent struct{}

func (absent) Get(context.Context, string, string, string, int64) (r2.Object, error) {
	return r2.Object{}, r2.ErrNotFound
}

// A snapshot that nothing publishes stays visible and does not fill the log.
// The runbook of ScotlandForecastStale looks for "walk snapshot" and "stars
// snapshot".
func TestEveryStoreLogsAnAbsentSnapshotOnceAnHour(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		log := slog.New(slog.NewJSONHandler(&out, nil))
		ctx, stop := context.WithCancel(t.Context())
		for _, store := range []interface{ Run(context.Context) }{
			New(Config{ManifestKey: "stars/latest.json", Interval: time.Minute}, absent{}, log),
			NewWalks("", "", time.Minute, absent{}, log),
			NewHills("", "", time.Minute, absent{}, log),
			NewAccess("", "", time.Minute, absent{}, log),
			NewSummits(true, "", "", time.Minute, absent{}, log),
			NewWarnings("", "", time.Minute, absent{}, log),
			NewRoadworks("", "", time.Minute, absent{}, log),
			NewAurora("", "", time.Minute, absent{}, log),
		} {
			go store.Run(ctx)
		}
		time.Sleep(150 * time.Minute)
		stop()
		synctest.Wait()
		got := map[string]int{}
		for _, line := range pollLines(t, &out) {
			got[line.Msg]++
		}
		want := map[string]int{}
		for _, name := range []string{"stars", "walk", "hill", "public transport", "UKV", "weather warning", "roadworks", "aurora"} {
			want[name+" snapshot refresh failed"] = 3
		}
		if !maps.Equal(got, want) {
			t.Fatalf("lines in 150 minutes: %v, want %v", got, want)
		}
	})
}
