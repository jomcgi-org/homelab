package archive

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"
)

func tagSpend(t *testing.T, s *Store) int64 {
	t.Helper()
	var cost int64
	if err := s.DB.QueryRowContext(t.Context(), `
SELECT cost_micros FROM discord_image_tag_budget WHERE day = (now() AT TIME ZONE 'UTC')::date`).Scan(&cost); err != nil {
		t.Fatal(err)
	}
	return cost
}

func TestImageTagClaimAndPublish(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	closed := imageRow("closed.jpg")
	closed.ChannelID = random
	createImage(t, s, closed)
	i := createImage(t, s, imageRow("tabby.jpg"))
	claim := func() ImageTagClaim {
		t.Helper()
		c, err := s.ClaimImageTag(ctx, []string{general}, 1000, 100)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	c := claim()
	if c.ID != i.ID || c.GuildID != guild || c.ChannelID != general || c.ObjectKey != i.ObjectKey ||
		c.Attempt != 1 || claim().ID != 0 || tagSpend(t, s) != 100 {
		t.Fatalf("claim %+v", c)
	}
	if ok, err := s.ImageTagCurrent(ctx, c); err != nil || !ok {
		t.Fatalf("current claim = %t, %v", ok, err)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE discord_image SET caption = 'Edited' WHERE id = $1`, i.ID); err != nil {
		t.Fatal(err)
	}
	result := &ImageTags{Summary: "Sleeping cat", OCRText: "Biscuit", Tags: []string{"animals/cats/tabby", "objects/box"}}
	if saved, err := s.FinishImageTag(ctx, c, result, 21); err != nil || !saved {
		t.Fatalf("save result = %t, %v", saved, err)
	}
	// A replay must neither refund another hold nor overwrite the result.
	if saved, err := s.FinishImageTag(ctx, c, nil, 0); err != nil || saved {
		t.Fatalf("replay = %t, %v", saved, err)
	}
	got, err := s.SearchImages(ctx, ImageSearchArgs{GuildID: guild, Tag: "animals/cats", Query: "sleeping biscuit"})
	if err != nil || len(got) != 1 || got[0].Status != "tagged" || got[0].Caption != "Edited" ||
		got[0].Summary != result.Summary || got[0].OCRText != result.OCRText || !slices.Equal(got[0].Tags, result.Tags) {
		t.Fatalf("search after tagging = %+v, %v", got, err)
	}
	if claim().ID != 0 || tagSpend(t, s) != 21 {
		t.Error("repeated a completed job or settled it twice")
	}
	if turns, err := s.SpendSince(ctx, "", time.Now().Add(-time.Hour)); err != nil || len(turns) != 0 {
		t.Errorf("image spend in chat quota: %+v, %v", turns, err)
	}
}

func TestImageTagBudgetSurvivesRestartAndDeletion(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	for _, key := range []string{"a", "b", "c"} {
		createImage(t, s, imageRow(key))
	}
	claim := func(limit int64) ImageTagClaim {
		t.Helper()
		c, err := (&Store{DB: s.DB}).ClaimImageTag(ctx, []string{general}, limit, 100)
		if err != nil {
			t.Error(err)
		}
		return c
	}
	if claim(99).ID != 0 {
		t.Fatal("admitted a call larger than the entire budget")
	}
	// Two workers competing for the last hold may claim different rows.
	// Only one may start a call.
	var wg sync.WaitGroup
	var claims [2]ImageTagClaim
	for i := range claims {
		wg.Go(func() { claims[i] = claim(120) })
	}
	wg.Wait()
	if (claims[0].ID == 0) == (claims[1].ID == 0) || tagSpend(t, s) != 100 {
		t.Fatalf("concurrent claims: %+v", claims)
	}
	c := claims[0]
	if c.ID == 0 {
		c = claims[1]
	}
	if _, err := s.FinishImageTag(ctx, c, nil, 20); err != nil {
		t.Fatal(err)
	}
	if claim(119).ID != 0 {
		t.Fatal("admitted a call one micro-dollar over budget")
	}
	next := claim(120)
	if next.ID == 0 || next.Attempt != 1 || tagSpend(t, s) != 120 {
		t.Fatalf("exact fit after settlement: %+v", next)
	}
	if _, err := s.DeleteImage(ctx, guild, next.ID); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ImageTagCurrent(ctx, next); err != nil || ok {
		t.Fatalf("deleted claim is current: %t, %v", ok, err)
	}
	if saved, err := s.FinishImageTag(ctx, next, &ImageTags{Summary: "late"}, 1); err != nil || saved {
		t.Fatalf("save after delete = %t, %v", saved, err)
	}
	if _, err := s.GetImage(ctx, guild, next.ID); !errors.Is(err, ErrNotFound) || claim(120).ID != 0 {
		t.Fatal("deletion restored a row or reset the budget")
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE discord_image_tag_budget SET day = day - 1`); err != nil {
		t.Fatal(err)
	}
	if claim(120).ID == 0 || tagSpend(t, s) != 100 {
		t.Fatal("yesterday's spend blocked a new day")
	}
}

func TestImageTagOutagePreservesTheLastTryAndRefundsOnlyItsHold(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	i := createImage(t, s, imageRow("one"))
	claim := func(attempt int) ImageTagClaim {
		t.Helper()
		c, err := s.ClaimImageTag(ctx, []string{general}, 140, 100)
		if err != nil || c.ID != i.ID || c.Attempt != attempt {
			t.Fatalf("claim for try %d = %+v, %v", attempt, c, err)
		}
		return c
	}
	due := func() {
		t.Helper()
		if _, err := s.DB.ExecContext(ctx, `UPDATE discord_image SET tag_after = now() WHERE id = $1`, i.ID); err != nil {
			t.Fatal(err)
		}
	}
	for attempt := 1; attempt < maxTagAttempts; attempt++ {
		if _, err := s.FinishImageTag(ctx, claim(attempt), nil, 20); err != nil {
			t.Fatal(err)
		}
		due()
	}
	old := claim(maxTagAttempts)
	if err := s.ReleaseImageTag(ctx, old); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetImage(ctx, guild, i.ID); err != nil || got.Status != "pending" || tagSpend(t, s) != 40 {
		t.Fatalf("after outage: %+v, %v", got, err)
	}
	if c, err := s.ClaimImageTag(ctx, []string{general}, 140, 100); err != nil || c.ID != 0 {
		t.Fatalf("reclaimed during backoff: %+v, %v", c, err)
	}
	due()
	next := claim(maxTagAttempts)
	// A delayed release or result for the same try cannot settle this lease.
	if ok, err := s.ImageTagCurrent(ctx, old); err != nil || ok {
		t.Fatalf("old lease is current: %t, %v", ok, err)
	}
	if err := s.ReleaseImageTag(ctx, old); err != nil {
		t.Fatal(err)
	}
	if saved, err := s.FinishImageTag(ctx, old, nil, 0); err != nil || saved || tagSpend(t, s) != 140 {
		t.Fatalf("stale completion: %t, %v", saved, err)
	}
	tags := &ImageTags{Summary: "A cat", Tags: []string{"animals/cats"}}
	if saved, err := s.FinishImageTag(ctx, next, tags, 30); err != nil || !saved || tagSpend(t, s) != 70 {
		t.Fatalf("after recovery: %t, %v", saved, err)
	}
}

func TestImageTagRetriesAndAbandonedLeases(t *testing.T) {
	for _, lost := range []bool{false, true} {
		s, _, _ := setup(t)
		ctx := t.Context()
		i := createImage(t, s, imageRow("one"))
		claim := func() ImageTagClaim {
			t.Helper()
			c, err := s.ClaimImageTag(ctx, []string{general}, 1000, 100)
			if err != nil {
				t.Fatal(err)
			}
			return c
		}
		var old ImageTagClaim
		for attempt := 1; attempt <= 3; attempt++ {
			c := claim()
			if c.ID != i.ID || c.Attempt != attempt {
				t.Fatalf("attempt %d = %+v", attempt, c)
			}
			if old.ID != 0 {
				if _, err := s.FinishImageTag(ctx, old, &ImageTags{Summary: "late"}, 0); err != nil {
					t.Fatal(err)
				}
			}
			if !lost {
				if _, err := s.FinishImageTag(ctx, c, nil, 20); err != nil {
					t.Fatal(err)
				}
			}
			if claim().ID != 0 {
				t.Fatal("claimed again before the delay or lease ended")
			}
			if _, err := s.DB.ExecContext(ctx, `UPDATE discord_image SET tag_after = now() WHERE id = $1`, i.ID); err != nil {
				t.Fatal(err)
			}
			old = c
		}
		if claim().ID != 0 {
			t.Fatal("retried past the limit")
		}
		got, err := s.GetImage(ctx, guild, i.ID)
		if err != nil || got.Status != "failed" || got.Summary != "" {
			t.Fatalf("exhausted row: %+v, %v", got, err)
		}
		if cost := tagSpend(t, s); lost && cost != 300 || !lost && cost != 60 {
			t.Errorf("lost=%t, cost=%d", lost, cost)
		}
	}
}

// Tags of a closed channel, another server or an unfinished image never count
// and never change.
// invariant: HOME-2580-2
func TestImageTagCountsAndMergesStayInScope(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	ids := map[string]int64{}
	for _, i := range []struct {
		key, guild, channel, status string
		tags                        []string
	}{
		{"a", guild, general, "tagged", []string{"animals/cats", "food/ramen"}},
		{"b", guild, general, "tagged", []string{"animals/cats/tabby", "objects/box", "animals/cats", "animals/cat"}},
		{"c", guild, general, "tagged", []string{"animals/cat", "food/ramen", "animals/cats"}},
		{"d", guild, general, "tagged", []string{"weather/fog"}},
		{"pending", guild, general, "pending", []string{"art/unfinished", "animals/cat"}},
		{"closed", guild, random, "tagged", []string{"animals/cat", "art/closed"}},
		{"foreign", other, general, "tagged", []string{"animals/cat", "art/foreign"}},
	} {
		row := imageRow(i.key)
		row.GuildID, row.ChannelID, row.Status, row.Tags = i.guild, i.channel, i.status, i.tags
		ids[i.key] = createImage(t, s, row).ID
	}
	open := []string{general}
	counts, err := s.ImageTagCounts(ctx, guild, open, 10)
	want := []TagCount{{"animals/cats", 3}, {"animals/cat", 2}, {"food/ramen", 2}, {"animals/cats/tabby", 1}, {"objects/box", 1}, {"weather/fog", 1}}
	if err != nil || !reflect.DeepEqual(counts, want) {
		t.Fatalf("counts %v, %v, want %v", counts, err, want)
	}
	if counts, err := s.ImageTagCounts(ctx, guild, open, 2); err != nil || !reflect.DeepEqual(counts, []TagCount{{"animals/cats", 3}, {"animals/cats/tabby", 1}}) {
		t.Errorf("limited counts %v, %v", counts, err)
	}
	top, err := s.TopImageTags(ctx, guild, open, 4)
	if err != nil || !slices.Equal(top, []string{"animals/cats", "animals/cat", "food/ramen", "objects/box"}) {
		t.Errorf("top tags %q, %v", top, err)
	}

	merges := map[string]string{"animals/cats/tabby": "animals/cats", "animals/cat": "animals/cats"}
	// An empty list must return before it uses the database.
	none := &Store{}
	if counts, err := none.ImageTagCounts(ctx, guild, nil, 10); counts != nil || err != nil {
		t.Errorf("counts without channels: %v, %v", counts, err)
	}
	if top, err := none.TopImageTags(ctx, guild, nil, 10); top == nil || len(top) != 0 || err != nil {
		t.Errorf("top tags without channels: %v, %v", top, err)
	}
	if n, err := none.MergeImageTags(ctx, guild, nil, merges); n != 0 || err != nil {
		t.Errorf("merge without channels: %d, %v", n, err)
	}
	if n, err := none.MergeImageTags(ctx, guild, open, nil); n != 0 || err != nil {
		t.Errorf("merge without pairs: %d, %v", n, err)
	}

	if n, err := s.MergeImageTags(ctx, guild, open, merges); n != 2 || err != nil {
		t.Fatalf("merged %d images, %v", n, err)
	}
	if n, err := s.MergeImageTags(ctx, guild, open, merges); n != 0 || err != nil {
		t.Errorf("second merge changed %d images, %v", n, err)
	}
	for key, want := range map[string][]string{
		"a": {"animals/cats", "food/ramen"}, "b": {"animals/cats", "objects/box"}, "c": {"animals/cats", "food/ramen"},
		"d": {"weather/fog"}, "pending": {"art/unfinished", "animals/cat"}, "closed": {"animals/cat", "art/closed"}, "foreign": {"animals/cat", "art/foreign"},
	} {
		server := guild
		if key == "foreign" {
			server = other
		}
		if got, err := s.GetImage(ctx, server, ids[key]); err != nil || !slices.Equal(got.Tags, want) {
			t.Errorf("%s: got %q, %v, want %q", key, got.Tags, err, want)
		}
	}
	// The search index follows the new tags.
	search := ImageSearchArgs{GuildID: guild, AllowedChannels: open, Query: "tabby"}
	if rows, err := s.SearchImages(ctx, search); err != nil || len(rows) != 0 {
		t.Errorf("old tag still searchable: %+v, %v", rows, err)
	}
}

// mergeChecks wraps the merge methods with the limit 150 and the hold 100.
type mergeChecks struct {
	*testing.T
	s *Store
}

func (m mergeChecks) due(server string, want bool) time.Time {
	m.Helper()
	day, due, err := m.s.ImageTagMergeDue(m.Context(), server, 150, 100)
	if err != nil || due != want {
		m.Fatalf("due for %s = %t, %v, want %t", server, due, err, want)
	}
	return day
}

func (m mergeChecks) claim(server string, want bool) ImageTagMergeClaim {
	m.Helper()
	// A new store has no memory of an earlier claim.
	c, err := (&Store{DB: m.s.DB}).ClaimImageTagMerge(m.Context(), server, 150, 100)
	if err != nil || (c.GuildID != "") != want {
		m.Fatalf("claim for %s = %+v, %v, want %t", server, c, err, want)
	}
	return c
}

func (m mergeChecks) current(c ImageTagMergeClaim, want bool) {
	m.Helper()
	if ok, err := m.s.ImageTagMergeCurrent(m.Context(), c); err != nil || ok != want {
		m.Fatalf("current = %t, %v, want %t", ok, err, want)
	}
}

func (m mergeChecks) spent(want int64) {
	m.Helper()
	if got := tagSpend(m.T, m.s); got != want {
		m.Fatalf("spent %d, want %d", got, want)
	}
}

func (m mergeChecks) ok(err error) {
	m.Helper()
	if err != nil {
		m.Fatal(err)
	}
}

func (m mergeChecks) exec(query string) {
	m.Helper()
	_, err := m.s.DB.ExecContext(m.Context(), query)
	m.ok(err)
}

func TestImageTagMergeRunsOncePerDayAndServer(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	m := mergeChecks{t, s}
	c := m.claim(guild, true)
	m.current(c, true)
	m.due(guild, false)
	m.claim(guild, false)
	m.spent(100)
	// A replay must neither settle the hold again nor release the day.
	for range 2 {
		m.ok(s.FinishImageTagMerge(ctx, c, 30))
		m.ok(s.ReleaseImageTagMerge(ctx, c))
		m.spent(30)
		m.current(c, false)
		m.due(guild, false)
		m.claim(guild, false)
	}
	m.ok(s.MarkImageTagMergeDone(ctx, other, m.due(other, true)))
	m.due(other, false)
	m.claim(other, false)
	m.spent(30)
	m.exec(`UPDATE discord_image_tag_merge_run SET day = day - 1`)
	m.due(other, true)
	m.due(guild, true)
	m.claim(guild, true)
	m.spent(130)
}

func TestImageTagMergeCrashNeverPaysTwice(t *testing.T) {
	s, _, _ := setup(t)
	m := mergeChecks{t, s}
	c := m.claim(guild, true)
	// The process stops here. Its lease ends, but the day stays used.
	m.exec(`UPDATE discord_image_tag_merge_run SET lease_until = now() - interval '1 minute'`)
	m.current(c, false)
	m.due(guild, false)
	m.claim(guild, false)
	m.ok(s.MarkImageTagMergeDone(t.Context(), guild, c.day))
	var status string
	m.ok(s.DB.QueryRowContext(t.Context(), `SELECT status FROM discord_image_tag_merge_run`).Scan(&status))
	if status != "running" {
		t.Errorf("a pass without a claim changed it to %q", status)
	}
	m.spent(100)
	m.exec(`UPDATE discord_image_tag_merge_run SET day = day - 1`)
	m.exec(`UPDATE discord_image_tag_budget SET day = day - 1`)
	m.claim(guild, true)
}

func TestImageTagMergeOutageReturnsTheDayAndTheHoldOnce(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	m := mergeChecks{t, s}
	old := m.claim(guild, true)
	for range 2 {
		m.ok(s.ReleaseImageTagMerge(ctx, old))
		m.spent(0)
	}
	m.due(guild, true)
	next := m.claim(guild, true)
	// The old claim cannot settle or release the new one.
	m.ok(s.ReleaseImageTagMerge(ctx, old))
	m.ok(s.FinishImageTagMerge(ctx, old, 0))
	m.current(old, false)
	m.current(next, true)
	m.spent(100)
	m.ok(s.FinishImageTagMerge(ctx, next, 40))
	m.spent(40)
}

// The database has no test clock. To cross midnight, move the claim and its
// budget to the day before.
func TestImageTagMergeAcrossMidnightSettlesItsOwnDay(t *testing.T) {
	for _, finish := range []bool{true, false} {
		s, _, _ := setup(t)
		ctx := t.Context()
		m := mergeChecks{t, s}
		c := m.claim(guild, true)
		m.exec(`UPDATE discord_image_tag_merge_run SET day = day - 1`)
		m.exec(`UPDATE discord_image_tag_budget SET day = day - 1`)
		c.day = c.day.AddDate(0, 0, -1)
		m.current(c, false)
		m.exec(`INSERT INTO discord_image_tag_budget VALUES ((now() AT TIME ZONE 'UTC')::date, 7)`)
		want := int64(0)
		if finish {
			want = 30
			m.ok(s.FinishImageTagMerge(ctx, c, 30))
		} else {
			m.ok(s.ReleaseImageTagMerge(ctx, c))
		}
		var yesterday int64
		m.ok(s.DB.QueryRowContext(ctx, `SELECT cost_micros FROM discord_image_tag_budget WHERE day = $1::date`, c.day).Scan(&yesterday))
		if yesterday != want {
			t.Errorf("finish=%t: yesterday cost %d, want %d", finish, yesterday, want)
		}
		m.spent(7)
		m.ok(s.MarkImageTagMergeDone(ctx, guild, c.day))
		m.due(guild, true)
		next := m.claim(guild, true)
		// A late reply for yesterday cannot change the claim of today.
		m.ok(s.FinishImageTagMerge(ctx, c, 30))
		m.ok(s.MarkImageTagMergeDone(ctx, guild, c.day))
		m.current(next, true)
		m.spent(107)
	}
}

func TestImageTagBudgetIsSharedWithMerges(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	m := mergeChecks{t, s}
	createImage(t, s, imageRow("one"))
	for _, tc := range []struct{ limit, hold int64 }{{99, 100}, {100, 0}} {
		if c, err := s.ClaimImageTagMerge(ctx, guild, tc.limit, tc.hold); err != nil || c.GuildID != "" {
			t.Fatalf("claim %d of %d: %+v, %v", tc.hold, tc.limit, c, err)
		}
	}
	// Two workers compete for one server, then two servers for the last hold.
	var wg sync.WaitGroup
	var claims [3]ImageTagMergeClaim
	for i, server := range []string{guild, guild, other} {
		wg.Go(func() {
			var err error
			if claims[i], err = s.ClaimImageTagMerge(ctx, server, 150, 100); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	m.spent(100)
	var c ImageTagMergeClaim
	for _, got := range claims {
		if got.GuildID != "" {
			if c.GuildID != "" {
				t.Fatalf("two claims: %+v", claims)
			}
			c = got
		}
	}
	// A claim without room in the budget must not use up the server's day.
	for _, server := range []string{guild, other} {
		m.due(server, false)
		m.claim(server, false)
	}
	if c, err := s.ClaimImageTag(ctx, []string{general}, 150, 51); err != nil || c.ID != 0 {
		t.Fatalf("image claim over the shared limit: %+v, %v", c, err)
	}
	m.ok(s.FinishImageTagMerge(ctx, c, 30))
	rest := guild
	if c.GuildID == guild {
		rest = other
	}
	m.due(rest, true)
	if c, err := s.ClaimImageTag(ctx, []string{general}, 150, 100); err != nil || c.ID == 0 {
		t.Fatalf("image claim after settlement: %+v, %v", c, err)
	}
	m.due(rest, false)
	m.claim(rest, false)
	m.spent(130)
}

func TestPurgeRemovesTheMergeStateButNotTheBudget(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	m := mergeChecks{t, s}
	c := m.claim(guild, true)
	m.ok(s.MarkImageTagMergeDone(ctx, other, c.day))
	if _, err := s.Purge(ctx, guild); err != nil {
		t.Fatal(err)
	}
	var left string
	m.ok(s.DB.QueryRowContext(ctx, `SELECT string_agg(guild_id::text, ',') FROM discord_image_tag_merge_run`).Scan(&left))
	if left != other {
		t.Errorf("merge state after the purge: %s", left)
	}
	m.current(c, false)
	m.ok(s.ReleaseImageTagMerge(ctx, c))
	m.spent(100)
}

func TestImageTagCountsIncludesRareLegacyTagsPastLimit(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	// Insert 205 settled two-level tags (count 2 each) plus one rare legacy
	// three-segment tag (count 1) that would be cut off by a plain count limit.
	for n := 0; n < 205; n++ {
		tag := fmt.Sprintf("objects/item-%03d", n)
		for copyIdx := 0; copyIdx < 2; copyIdx++ {
			row := imageRow(fmt.Sprintf("settled-%03d-%d", n, copyIdx))
			row.Status, row.Tags = "tagged", []string{tag}
			createImage(t, s, row)
		}
	}
	legacy := imageRow("legacy-only")
	legacy.Status, legacy.Tags = "tagged", []string{"weather/storms/lightning"}
	createImage(t, s, legacy)

	counts, err := s.ImageTagCounts(ctx, guild, []string{general}, 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(counts) != 200 {
		t.Fatalf("got %d tags, want 200", len(counts))
	}
	found := false
	for _, c := range counts {
		if c.Tag == "weather/storms/lightning" && c.Count == 1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("rare legacy tag was excluded from top 200 merge batch")
	}
	top, err := s.TopImageTags(ctx, guild, []string{general}, 80)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(top, "weather/storms/lightning") {
		t.Fatalf("TopImageTags included a legacy three-segment tag")
	}
}
