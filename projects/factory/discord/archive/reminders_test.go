package archive

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

const sam = "1501965852042339998"

func reminder(channel, author, text string, due time.Time) Reminder {
	return Reminder{GuildID: guild, ChannelID: channel, AuthorID: author, AuthorName: "joe", MessageID: id(1), Text: text, DueAt: due}
}

func create(t *testing.T, s *Store, r Reminder) Reminder {
	t.Helper()
	got, err := s.CreateReminder(t.Context(), r, 10)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func reminderTexts(rs []Reminder) string {
	var out []string
	for _, r := range rs {
		out = append(out, r.Text)
	}
	return strings.Join(out, ",")
}

// invariant: HOME-2681-1
func TestListAndCancelKeepToTheAuthorAndTheChannels(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	late := create(t, s, reminder(general, joe, "late", now.Add(3*time.Hour)))
	soon := create(t, s, reminder(general, joe, "soon", now.Add(time.Hour)))
	private := create(t, s, reminder(random, joe, "private", now.Add(2*time.Hour)))
	hers := create(t, s, reminder(general, sam, "sam's", now.Add(time.Hour)))
	elsewhere := reminder(general, joe, "elsewhere", now.Add(time.Hour))
	elsewhere.GuildID = other
	elsewhere = create(t, s, elsewhere)

	for name, c := range map[string]struct {
		channels []string
		limit    int
		want     string
	}{
		"open":        {[]string{general, thread}, 50, "soon,late"},
		"private":     {[]string{random, general}, 50, "soon,private,late"},
		"limit":       {[]string{random, general}, 2, "soon,private"},
		"no channels": {nil, 50, ""},
	} {
		got, err := s.ListReminders(ctx, guild, joe, c.channels, c.limit)
		if err != nil || reminderTexts(got) != c.want {
			t.Errorf("%s: %q (%v), want %q", name, reminderTexts(got), err, c.want)
		}
	}
	got, err := s.ListReminders(ctx, guild, joe, []string{general}, 1)
	if err != nil || len(got) != 1 {
		t.Fatalf("%+v, %v", got, err)
	}
	want := reminder(general, joe, "soon", now.Add(time.Hour))
	if r := got[0]; r.ID != soon.ID || !r.DueAt.Equal(want.DueAt) || r.CreatedAt.IsZero() || r.GuildID != guild || r.ChannelID != general ||
		r.AuthorID != joe || r.AuthorName != "joe" || r.MessageID != id(1) {
		t.Errorf("reminder %+v", r)
	}

	cancel := func(id int64, channels ...string) bool {
		t.Helper()
		ok, err := s.CancelReminder(ctx, id, guild, joe, channels, now)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if cancel(private.ID, general) || cancel(hers.ID, general) || cancel(elsewhere.ID, general) || cancel(late.ID) || cancel(0, general) {
		t.Error("a reminder outside the scope was canceled")
	}
	if !cancel(late.ID, general) || cancel(late.ID, general) {
		t.Error("a reminder cancels once")
	}
	if got, _ := s.ListReminders(ctx, guild, joe, []string{general, random}, 50); reminderTexts(got) != "soon,private" {
		t.Errorf("after the cancel: %q", reminderTexts(got))
	}
	// A canceled reminder does not fire.
	fired, err := s.ClaimDueReminders(ctx, now.Add(4*time.Hour), 50)
	if err != nil || len(fired) != 4 || strings.Contains(reminderTexts(fired), "late") {
		t.Errorf("fired %q, %v", reminderTexts(fired), err)
	}
	if cancel(soon.ID, general) {
		t.Error("a fired reminder was canceled")
	}
}

func TestTheReminderLimitCountsActiveOnesOfOneUserInOneServer(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	now := time.Now().UTC()
	// Calls at once do not pass the limit together.
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		full int
	)
	for i := range 8 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := reminder(general, joe, "a", now.Add(time.Hour))
			r.MessageID = id(i + 1)
			_, err := s.CreateReminder(ctx, r, 3)
			mu.Lock()
			defer mu.Unlock()
			if errors.Is(err, ErrReminderLimit) {
				full++
			} else if err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if full != 5 {
		t.Fatalf("%d of 8 refused, want 5", full)
	}
	elsewhere := reminder(general, joe, "a", now.Add(time.Hour))
	elsewhere.GuildID = other
	for name, r := range map[string]Reminder{"another user": reminder(general, sam, "a", now.Add(time.Hour)), "another server": elsewhere} {
		if _, err := s.CreateReminder(ctx, r, 3); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	active, err := s.ListReminders(ctx, guild, joe, []string{general}, 50)
	if err != nil || len(active) != 3 {
		t.Fatalf("%d active, %v", len(active), err)
	}
	if ok, err := s.CancelReminder(ctx, active[0].ID, guild, joe, []string{general}, now); !ok || err != nil {
		t.Fatalf("cancel: %t, %v", ok, err)
	}
	if _, err := s.CreateReminder(ctx, reminder(general, joe, "b", now.Add(time.Hour)), 3); err != nil {
		t.Errorf("after a cancel: %v", err)
	}
}

// invariant: HOME-2681-2
func TestADueReminderIsClaimedOnce(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	create(t, s, reminder(general, joe, "second", now))
	create(t, s, reminder(general, joe, "first", now.Add(-time.Hour)))
	create(t, s, reminder(general, joe, "not due", now.Add(time.Second)))
	create(t, s, reminder(general, joe, "third", now))
	got, err := s.ClaimDueReminders(ctx, now, 2)
	if err != nil || reminderTexts(got) != "first,second" {
		t.Fatalf("claimed %q, %v", reminderTexts(got), err)
	}
	if got, err = s.ClaimDueReminders(ctx, now, 2); err != nil || reminderTexts(got) != "third" {
		t.Fatalf("then %q, %v", reminderTexts(got), err)
	}
	if got, err = s.ClaimDueReminders(ctx, now, 2); err != nil || len(got) != 0 {
		t.Fatalf("and again %q, %v", reminderTexts(got), err)
	}

	// Two bridges at once share the reminders.
	for i := range 10 {
		r := reminder(general, sam, "a", now)
		r.MessageID = id(100 + i)
		create(t, s, r)
	}
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		seen = map[int64]int{}
	)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				got, err := s.ClaimDueReminders(ctx, now, 3)
				if err != nil {
					t.Error(err)
				}
				if len(got) == 0 {
					return
				}
				mu.Lock()
				for _, r := range got {
					seen[r.ID]++
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	for id, n := range seen {
		if n != 1 {
			t.Errorf("reminder %d was claimed %d times", id, n)
		}
	}
	if len(seen) != 10 {
		t.Errorf("%d claimed, want 10", len(seen))
	}
}

func TestRemindersLeaveWithRetentionAndPurge(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	now := time.Now().UTC()
	for _, text := range []string{"fired", "canceled", "active"} {
		create(t, s, reminder(general, joe, text, now.Add(-90*24*time.Hour)))
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE discord_reminder SET fired_at = $1 WHERE text = 'fired'`, now.Add(-ReminderRetention-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE discord_reminder SET canceled_at = $1 WHERE text = 'canceled'`, now.Add(-ReminderRetention-time.Hour)); err != nil {
		t.Fatal(err)
	}
	elsewhere := reminder(general, joe, "elsewhere", now)
	elsewhere.GuildID, elsewhere.MessageID = other, ""
	create(t, s, elsewhere)
	left := func() (texts string) {
		t.Helper()
		if err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(string_agg(text, ',' ORDER BY id), '') FROM discord_reminder`).Scan(&texts); err != nil {
			t.Fatal(err)
		}
		return texts
	}
	if got := left(); got != "active,elsewhere" {
		t.Errorf("after the retention: %q", got)
	}
	// ClaimDueReminders also prunes ended rows even without new creates.
	if _, err := s.DB.ExecContext(ctx, `UPDATE discord_reminder SET fired_at = $1 WHERE text = 'active'`, now.Add(-ReminderRetention-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimDueReminders(ctx, now.Add(-time.Hour), 10); err != nil {
		t.Fatal(err)
	}
	if got := left(); got != "elsewhere" {
		t.Errorf("after claim retention: %q", got)
	}
	if _, err := s.Purge(ctx, other); err != nil {
		t.Fatal(err)
	}
	if got := left(); got != "" {
		t.Errorf("after the purge: %q", got)
	}
}

func TestCreateReminderDeduplicatesRepeatsForTheSameMessage(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	due := time.Now().UTC().Truncate(time.Microsecond).Add(time.Hour)
	r := reminder(general, joe, "check oven", due)
	first := create(t, s, r)
	second := create(t, s, r)
	if second.ID != first.ID {
		t.Fatalf("duplicate created: first=%d second=%d", first.ID, second.ID)
	}
	active, err := s.ListReminders(ctx, guild, joe, []string{general}, 10)
	if err != nil || len(active) != 1 {
		t.Fatalf("active=%d err=%v", len(active), err)
	}
}

func TestAnIncompleteReminderIsRefused(t *testing.T) {
	s, _, _ := setup(t)
	for name, change := range map[string]func(r *Reminder){
		"no server":  func(r *Reminder) { r.GuildID = "" },
		"no channel": func(r *Reminder) { r.ChannelID = "general" },
		"no author":  func(r *Reminder) { r.AuthorID = "" },
		"no text":    func(r *Reminder) { r.Text = "" },
		"no time":    func(r *Reminder) { r.DueAt = time.Time{} },
	} {
		r := reminder(general, joe, "a", time.Now())
		change(&r)
		if _, err := s.CreateReminder(t.Context(), r, 10); err == nil || errors.Is(err, ErrReminderLimit) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The rows hold text of members, private channels included.
func TestOnlyTheOwnerReadsReminders(t *testing.T) {
	s, r, ro := setup(t)
	create(t, s, reminder(general, joe, "a", time.Now()))
	var n int
	if err := ro.QueryRowContext(context.Background(), `SELECT count(*) FROM discord_reminder`).Scan(&n); err == nil {
		t.Error("the reader login read the reminders")
	}
	if err := r.SQLDB[guild].QueryRowContext(context.Background(), `SELECT count(*) FROM discord_reminder`).Scan(&n); err == nil {
		t.Error("a history_sql login read the reminders")
	}
}
