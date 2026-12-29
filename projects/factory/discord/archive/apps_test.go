package archive

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
)

func app(n int, guildID, channel string) AppRecord {
	return AppRecord{
		RouteID: fmt.Sprintf("calm-heron-%d", n), Hostname: fmt.Sprintf("calm-heron-%d.apps.test", n),
		ActorName: fmt.Sprintf("app-%012x", n), ActorUID: fmt.Sprintf("uid-%d", n),
		GuildID: guildID, ChannelID: channel, CreatorID: joe, Title: fmt.Sprintf("app %d", n),
	}
}

func createApp(t *testing.T, s *Store, a AppRecord) AppRecord {
	t.Helper()
	got, err := s.CreateApp(t.Context(), a, 15)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func appTitles(apps []AppRecord) string {
	var out []string
	for _, a := range apps {
		out = append(out, a.Title)
	}
	return strings.Join(out, ",")
}

// invariant: HOME-2798-2
func TestAppsKeepToTheirServerAndChannels(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	want := app(1, guild, general)
	want.Private = true
	first := createApp(t, s, want)
	if first.ID == 0 || first.CreatedAt.IsZero() || first.UpdatedAt.IsZero() {
		t.Errorf("no ID or time: %+v", first)
	}
	got, err := s.GetActiveApp(ctx, guild, want.RouteID)
	if err != nil || got != first {
		t.Fatalf("got %+v (%v), want %+v", got, err, first)
	}
	want.ID, want.CreatedAt, want.UpdatedAt = got.ID, got.CreatedAt, got.UpdatedAt
	if got != want {
		t.Errorf("stored %+v, want %+v", got, want)
	}
	createApp(t, s, app(2, guild, random))
	createApp(t, s, app(3, guild, general))
	createApp(t, s, app(4, other, general))

	for name, c := range map[string]struct {
		guild    string
		channels []string
		want     string
	}{
		"one channel":    {guild, []string{general}, "app 3,app 1"},
		"both channels":  {guild, []string{general, random}, "app 3,app 2,app 1"},
		"no channel":     {guild, nil, ""},
		"other channel":  {guild, []string{thread}, ""},
		"another server": {other, []string{general, random}, "app 4"},
	} {
		got, err := s.ListActiveApps(ctx, c.guild, c.channels)
		if err != nil || appTitles(got) != c.want {
			t.Errorf("%s: %q (%v), want %q", name, appTitles(got), err, c.want)
		}
	}

	for guildID, want := range map[string]string{guild: "app 3,app 2,app 1", other: "app 4", "999": ""} {
		if got, err := s.ListAllActiveApps(ctx, guildID); err != nil || appTitles(got) != want {
			t.Errorf("all of %s: %q (%v), want %q", guildID, appTitles(got), err, want)
		}
	}

	// A change moves the app to the front. Only a title that is there replaces.
	touched, err := s.TouchApp(ctx, guild, first.RouteID, "")
	if err != nil || touched.Title != "app 1" || !touched.UpdatedAt.After(first.UpdatedAt) || !touched.CreatedAt.Equal(first.CreatedAt) {
		t.Errorf("touched %+v, %v", touched, err)
	}
	if touched, err = s.TouchApp(ctx, guild, first.RouteID, "renamed"); err != nil || touched.Title != "renamed" || !touched.Private {
		t.Errorf("renamed %+v, %v", touched, err)
	}
	if got, _ := s.ListActiveApps(ctx, guild, []string{general}); appTitles(got) != "renamed,app 3" {
		t.Errorf("after the change: %q", appTitles(got))
	}

	missing := func(name, guildID, routeID string) {
		t.Helper()
		_, get := s.GetActiveApp(ctx, guildID, routeID)
		_, touch := s.TouchApp(ctx, guildID, routeID, "x")
		for call, err := range map[string]error{"get": get, "touch": touch, "delete": s.MarkAppDeleted(ctx, guildID, routeID)} {
			if !errors.Is(err, ErrAppNotFound) || !errors.Is(err, ErrNotFound) {
				t.Errorf("%s: %s gave %v", name, call, err)
			}
		}
	}
	missing("another server", other, first.RouteID)
	missing("unknown", guild, "no-such-app")
	if err := s.MarkAppDeleted(ctx, guild, first.RouteID); err != nil {
		t.Fatal(err)
	}
	missing("deleted", guild, first.RouteID)
	if got, _ := s.ListActiveApps(ctx, guild, []string{general}); appTitles(got) != "app 3" {
		t.Errorf("after the delete: %q", appTitles(got))
	}
	if got, err := s.ListAllActiveApps(ctx, guild); err != nil || appTitles(got) != "app 3,app 2" {
		t.Errorf("all after the delete: %q, %v", appTitles(got), err)
	}
}

// invariant: HOME-2798-2
func TestTheAppLimitCountsActiveAppsOfOneServer(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		full int
	)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.CreateApp(ctx, app(i, guild, general), 3)
			mu.Lock()
			defer mu.Unlock()
			if errors.Is(err, ErrAppLimit) {
				full++
			} else if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n, err := s.CountActiveApps(ctx, guild); full != 5 || n != 3 || err != nil {
		t.Fatalf("%d of 8 refused, %d active (%v), want 5 and 3", full, n, err)
	}
	if _, err := s.CreateApp(ctx, app(20, other, general), 3); err != nil {
		t.Errorf("another server: %v", err)
	}
	active, err := s.ListActiveApps(ctx, guild, []string{general})
	if err != nil || len(active) != 3 {
		t.Fatalf("%d active, %v", len(active), err)
	}
	if err := s.MarkAppDeleted(ctx, guild, active[0].RouteID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateApp(ctx, app(21, guild, general), 3); err != nil {
		t.Errorf("after a delete: %v", err)
	}
}

func TestABadAppIsRefused(t *testing.T) {
	s, _, _ := setup(t)
	createApp(t, s, app(1, guild, general))
	for name, change := range map[string]func(a *AppRecord){
		"no server":     func(a *AppRecord) { a.GuildID = "" },
		"no channel":    func(a *AppRecord) { a.ChannelID = "general" },
		"no creator":    func(a *AppRecord) { a.CreatorID = "" },
		"no route":      func(a *AppRecord) { a.RouteID = "" },
		"no host":       func(a *AppRecord) { a.Hostname = "" },
		"no actor":      func(a *AppRecord) { a.ActorName = "" },
		"no actor UID":  func(a *AppRecord) { a.ActorUID = "" },
		"no title":      func(a *AppRecord) { a.Title = "" },
		"route in use":  func(a *AppRecord) { a.RouteID = "calm-heron-1" },
		"actor in use":  func(a *AppRecord) { a.ActorName = app(1, guild, general).ActorName },
		"other's route": func(a *AppRecord) { a.RouteID, a.GuildID = "calm-heron-1", other },
	} {
		a := app(2, guild, general)
		change(&a)
		if _, err := s.CreateApp(t.Context(), a, 15); err == nil || errors.Is(err, ErrAppLimit) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n, err := s.CountActiveApps(t.Context(), guild); n != 1 || err != nil {
		t.Errorf("%d apps, %v", n, err)
	}
}

func TestAPurgeRemovesTheAppsOfTheServer(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	createApp(t, s, app(1, guild, general))
	createApp(t, s, app(2, other, general))
	createApp(t, s, app(3, other, general))
	if err := s.MarkAppDeleted(ctx, other, "calm-heron-3"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Purge(ctx, other); err != nil {
		t.Fatal(err)
	}
	var left string
	if err := s.DB.QueryRowContext(ctx, `SELECT string_agg(title, ',') FROM bosun_app`).Scan(&left); err != nil || left != "app 1" {
		t.Errorf("after the purge: %q, %v", left, err)
	}
}

// A title comes from a member, also in a private channel.
func TestOnlyTheOwnerReadsApps(t *testing.T) {
	s, r, ro := setup(t)
	createApp(t, s, app(1, guild, general))
	var n int
	if err := ro.QueryRowContext(t.Context(), `SELECT count(*) FROM bosun_app`).Scan(&n); err == nil {
		t.Error("the reader login read the apps")
	}
	if err := r.SQLDB[guild].QueryRowContext(t.Context(), `SELECT count(*) FROM bosun_app`).Scan(&n); err == nil {
		t.Error("a history_sql login read the apps")
	}
	if err := pgtest.AsRole(t, s.DB, joeRole).QueryRowContext(t.Context(), `SELECT count(*) FROM bosun_app`).Scan(&n); err == nil {
		t.Error("the connector's login read the apps")
	}
}
