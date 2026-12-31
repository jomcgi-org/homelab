package archive

import (
	"errors"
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
