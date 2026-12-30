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
		"repeat":     func(r *Reminder) { r.Repeat, r.Timezone = "hourly", "UTC" },
		"no zone":    func(r *Reminder) { r.Repeat = "daily" },
		"local zone": func(r *Reminder) { r.Repeat, r.Timezone = "daily", "Local" },
		"bad zone":   func(r *Reminder) { r.Repeat, r.Timezone = "daily", "Mars/Base" },
		"count":      func(r *Reminder) { r.Repeat, r.Timezone, r.Remaining = "daily", "UTC", -1 },
		"no day":     func(r *Reminder) { r.Repeat, r.Timezone = "monthly", "UTC" },
		"day 32":     func(r *Reminder) { r.Repeat, r.Timezone, r.AnchorDay = "monthly", "UTC", 32 },
		"lone zone":  func(r *Reminder) { r.Timezone = "UTC" },
		"lone count": func(r *Reminder) { r.Remaining = 2 },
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

// at reads a local time, such as 2026-03-28 09:00, in a zone.
func at(t *testing.T, zone, local string) time.Time {
	t.Helper()
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	got, err := time.ParseInLocation("2006-01-02 15:04", local, loc)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func utc(t *testing.T, s string) time.Time {
	t.Helper()
	got, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestNextReminderDue(t *testing.T) {
	const london = "Europe/London"
	for name, c := range map[string]struct {
		due, repeat, zone string
		anchor            int
		now, want         string // now is due when empty.
	}{
		"daily":                  {"2026-06-10T08:00:00Z", "daily", london, 0, "", "2026-06-11T08:00:00Z"},
		"daily, clocks forward":  {"2026-03-28T09:00:00Z", "daily", london, 0, "", "2026-03-29T08:00:00Z"},
		"daily, clocks back":     {"2026-10-24T08:00:00Z", "daily", london, 0, "", "2026-10-25T09:00:00Z"},
		"weekly, clocks forward": {"2026-03-26T09:00:00Z", "weekly", london, 0, "", "2026-04-02T08:00:00Z"},
		"monthly, clocks back":   {"2026-10-05T08:00:00Z", "monthly", london, 5, "", "2026-11-05T09:00:00Z"},
		"weekdays, Friday":       {"2026-06-12T08:00:00Z", "weekdays", london, 0, "", "2026-06-15T08:00:00Z"},
		"weekdays, Monday":       {"2026-06-15T08:00:00Z", "weekdays", london, 0, "", "2026-06-16T08:00:00Z"},
		// Friday 23:00Z is Saturday in Tokyo, so Thursday 23:00Z is the local Friday.
		"weekdays, Tokyo":       {"2026-06-11T23:00:00Z", "weekdays", "Asia/Tokyo", 0, "", "2026-06-14T23:00:00Z"},
		"weekly":                {"2026-12-28T09:00:00Z", "weekly", london, 0, "", "2027-01-04T09:00:00Z"},
		"31 January":            {"2026-01-31T09:00:00Z", "monthly", london, 31, "", "2026-02-28T09:00:00Z"},
		"31 January, leap year": {"2028-01-31T09:00:00Z", "monthly", london, 31, "", "2028-02-29T09:00:00Z"},
		"28 February, day 31":   {"2026-02-28T09:00:00Z", "monthly", london, 31, "", "2026-03-31T08:00:00Z"},
		"December":              {"2026-12-31T09:00:00Z", "monthly", london, 31, "", "2027-01-31T09:00:00Z"},
		// 01:30 does not exist on 2026-03-29, and comes twice on 2026-10-25.
		"skipped hour":          {"2026-03-28T01:30:00Z", "daily", london, 0, "", "2026-03-29T01:30:00Z"},
		"repeated hour":         {"2026-10-24T00:30:00Z", "daily", london, 0, "", "2026-10-25T00:30:00Z"},
		"after a repeated hour": {"2026-10-25T00:30:00Z", "daily", london, 0, "2026-10-25T01:30:00Z", "2026-10-26T01:30:00Z"},
		// Chile skips 00:00 to 01:00 on 2026-09-06. The date stays the same.
		"skipped midnight": {"2026-09-05T04:30:00Z", "daily", "America/Santiago", 0, "", "2026-09-06T04:30:00Z"},
		"outage":           {"2026-06-01T08:00:00Z", "daily", london, 0, "2026-06-10T08:00:00Z", "2026-06-11T08:00:00Z"},
		"outage, weekly":   {"2026-06-01T08:00:00Z", "weekly", london, 0, "2026-06-16T08:00:00Z", "2026-06-22T08:00:00Z"},
		"outage, monthly":  {"2026-01-31T09:00:00Z", "monthly", london, 31, "2026-04-01T00:00:00Z", "2026-04-30T08:00:00Z"},
		"a clock behind":   {"2026-06-10T08:00:00Z", "daily", london, 0, "2026-01-01T00:00:00Z", "2026-06-11T08:00:00Z"},
	} {
		due := utc(t, c.due)
		now := due
		if c.now != "" {
			now = utc(t, c.now)
		}
		got, err := NextReminderDue(due, c.repeat, c.zone, c.anchor, now)
		if err != nil || !got.Equal(utc(t, c.want)) {
			t.Errorf("%s: %s (%v), want %s", name, got.UTC().Format(time.RFC3339), err, c.want)
		}
	}
	due := utc(t, "2026-01-31T09:00:00Z")
	for name, c := range map[string]struct {
		repeat, zone string
		anchor       int
		now          time.Time
	}{
		"no repeat":  {"", "UTC", 0, due},
		"repeat":     {"hourly", "UTC", 0, due},
		"no zone":    {"daily", "", 0, due},
		"local zone": {"daily", "Local", 0, due},
		"bad zone":   {"daily", "Mars/Base", 0, due},
		"day 0":      {"monthly", "UTC", 0, due},
		"day 32":     {"monthly", "UTC", 32, due},
		"far behind": {"daily", "UTC", 0, due.AddDate(100, 0, 0)},
	} {
		if got, err := NextReminderDue(due, c.repeat, c.zone, c.anchor, c.now); err == nil {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func repeating(text, repeat, zone string, due time.Time, remaining int) Reminder {
	r := reminder(general, joe, text, due)
	r.Repeat, r.Timezone, r.AnchorDay, r.Remaining = repeat, zone, due.Day(), remaining
	return r
}

// A claim at each due time gives the schedule in local time.
// invariant: HOME-2681-2
func TestARepeatingReminderMovesToItsNextTime(t *testing.T) {
	const london = "Europe/London"
	s, _, _ := setup(t)
	for name, c := range map[string]struct {
		repeat string
		times  []string // Local; the first is the first due time.
	}{
		"forward":      {"daily", []string{"2026-03-28 09:00", "2026-03-29 09:00", "2026-03-30 09:00"}},
		"back":         {"daily", []string{"2026-10-24 09:00", "2026-10-25 09:00", "2026-10-26 09:00"}},
		"skipped hour": {"daily", []string{"2026-03-28 01:30", "2026-03-29 02:30", "2026-03-30 01:30"}},
		"weekdays":     {"weekdays", []string{"2026-06-11 09:00", "2026-06-12 09:00", "2026-06-15 09:00"}},
		"weekly":       {"weekly", []string{"2026-10-20 09:00", "2026-10-27 09:00", "2026-11-03 09:00"}},
		"monthly":      {"monthly", []string{"2026-01-31 09:00", "2026-02-28 09:00", "2026-03-31 09:00", "2026-04-30 09:00", "2026-05-31 09:00"}},
		"leap year":    {"monthly", []string{"2028-01-31 09:00", "2028-02-29 09:00", "2028-03-31 09:00"}},
	} {
		created := create(t, s, repeating(name, c.repeat, london, at(t, london, c.times[0]), 0))
		for _, local := range c.times {
			due := at(t, london, local)
			if got, err := s.ClaimDueReminders(t.Context(), due.Add(-time.Second), 10); err != nil || len(got) != 0 {
				t.Errorf("%s: before %s: %+v, %v", name, local, got, err)
			}
			got, err := s.ClaimDueReminders(t.Context(), due, 10)
			if err != nil || len(got) != 1 || got[0].ID != created.ID || !got[0].DueAt.Equal(due) || got[0].Repeat != c.repeat || got[0].Timezone != london {
				t.Fatalf("%s: at %s: %+v, %v", name, local, got, err)
			}
		}
		if err := s.StopReminder(t.Context(), created.ID, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
}

// invariant: HOME-2681-2
func TestAnOutageGivesOnePostAndACountEndsASchedule(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	first := time.Now().UTC().Truncate(time.Second)
	create(t, s, repeating("a", "daily", "UTC", first, 3))
	claim := func(now time.Time, remaining ...int) {
		t.Helper()
		got, err := s.ClaimDueReminders(ctx, now, 10)
		if err != nil || len(got) != len(remaining) {
			t.Fatalf("claimed %+v, %v", got, err)
		}
		for i, n := range remaining {
			if got[i].Remaining != n {
				t.Errorf("%d left, want %d", got[i].Remaining, n)
			}
		}
	}
	back := first.Add(5*24*time.Hour + time.Hour)
	claim(back, 3)
	claim(back)
	active, err := s.ListReminders(ctx, guild, joe, []string{general}, 10)
	if err != nil || len(active) != 1 || !active[0].DueAt.Equal(first.Add(6*24*time.Hour)) || active[0].Remaining != 2 {
		t.Fatalf("active %+v, %v", active, err)
	}
	claim(first.Add(6*24*time.Hour), 2)
	claim(first.Add(7*24*time.Hour), 1)
	claim(first.Add(20 * 24 * time.Hour))
	var fired, canceled bool
	if err := s.DB.QueryRowContext(ctx, `SELECT fired_at IS NOT NULL, canceled_at IS NOT NULL FROM discord_reminder`).Scan(&fired, &canceled); err != nil || !fired || canceled {
		t.Errorf("fired %t, canceled %t, %v", fired, canceled, err)
	}
}

func TestARepeatingReminderDeduplicatesListsAndStops(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	due := time.Now().UTC().Truncate(time.Second)
	r := repeating("a", "monthly", "America/New_York", due, 5)
	r.AnchorDay = 31
	first := create(t, s, r)
	again, once := create(t, s, r), create(t, s, reminder(general, joe, "a", due))
	if again.ID != first.ID || again.Repeat != "monthly" || again.Timezone != "America/New_York" || again.AnchorDay != 31 || again.Remaining != 5 {
		t.Errorf("again %+v, first %+v", again, first)
	}
	if once.ID == first.ID {
		t.Error("a one-time reminder is not the repeating one")
	}
	active, err := s.ListReminders(ctx, guild, joe, []string{general}, 10)
	if err != nil || len(active) != 2 || active[0].Repeat != "monthly" || active[0].AnchorDay != 31 || active[0].Remaining != 5 || active[1].Repeat != "" {
		t.Fatalf("active %+v, %v", active, err)
	}
	if ok, err := s.CancelReminder(ctx, first.ID, guild, joe, []string{general}, due); !ok || err != nil {
		t.Fatalf("cancel %t, %v", ok, err)
	}
	stopped := create(t, s, repeating("b", "daily", "UTC", due, 0))
	for range 2 { // The second stop changes nothing.
		if err := s.StopReminder(ctx, stopped.ID, due); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ClaimDueReminders(ctx, due.Add(100*24*time.Hour), 10)
	if err != nil || len(got) != 1 || got[0].ID != once.ID {
		t.Fatalf("claimed %+v, %v", got, err)
	}
	// A stop does not change a reminder that fired.
	if err := s.StopReminder(ctx, once.ID, due); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM discord_reminder WHERE fired_at IS NOT NULL AND canceled_at IS NOT NULL`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d rows are both fired and canceled, %v", n, err)
	}
}

// A second call with another schedule is a correction, not a repeat.
func TestAReminderWithAnotherScheduleIsNotADuplicate(t *testing.T) {
	s, _, _ := setup(t)
	due := time.Now().UTC().Truncate(time.Second)
	base := repeating("a", "daily", "Europe/London", due, 5)
	first := create(t, s, base)
	seen := map[int64]string{first.ID: "first"}
	for name, change := range map[string]func(r *Reminder){
		"timezone": func(r *Reminder) { r.Timezone = "America/New_York" },
		"count":    func(r *Reminder) { r.Remaining = 3 },
		"no count": func(r *Reminder) { r.Remaining = 0 },
		"day":      func(r *Reminder) { r.AnchorDay = due.Day()%31 + 1 },
	} {
		r := base
		change(&r)
		got := create(t, s, r)
		if other, ok := seen[got.ID]; ok {
			t.Errorf("%s: got the reminder of %s", name, other)
		}
		seen[got.ID] = name
		if got.Timezone != r.Timezone || got.Remaining != r.Remaining || got.AnchorDay != r.AnchorDay {
			t.Errorf("%s: %+v", name, got)
		}
		if again := create(t, s, r); again.ID != got.ID {
			t.Errorf("%s: a repeat made reminder %d, want %d", name, again.ID, got.ID)
		}
	}
	if again := create(t, s, base); again.ID != first.ID {
		t.Errorf("a repeat made reminder %d, want %d", again.ID, first.ID)
	}
}

// A clock change that skips the last hour of a day moves a reminder of that hour
// to the next date, once. The later times keep their day.
// invariant: HOME-2681-2
func TestAClockChangeOverMidnightKeepsTheDay(t *testing.T) {
	// Each zone goes from 23:00 to 00:00 of the next day.
	const nuuk, dhaka = "America/Nuuk", "Asia/Dhaka"
	for zone, c := range map[string][2]string{
		nuuk:  {"2026-03-28 22:59", "2026-03-29 00:00"},
		dhaka: {"2009-06-19 22:59", "2009-06-20 00:00"},
	} {
		if got := at(t, zone, c[0]).Add(time.Minute).Format("2006-01-02 15:04"); got != c[1] {
			t.Fatalf("%s: a minute after %s is %s, want %s", zone, c[0], got, c[1])
		}
	}
	s, _, _ := setup(t)
	for name, c := range map[string]struct {
		zone, repeat string
		times        []string // Local; the first is the first due time.
	}{
		"weekly":  {nuuk, "weekly", []string{"2026-03-21 23:30", "2026-03-29 00:30", "2026-04-04 23:30", "2026-04-11 23:30"}},
		"daily":   {nuuk, "daily", []string{"2026-03-27 23:30", "2026-03-29 00:30", "2026-03-29 23:30", "2026-03-30 23:30"}},
		"monthly": {nuuk, "monthly", []string{"2026-02-28 23:30", "2026-03-29 00:30", "2026-04-28 23:30"}},
		// The gap is on a Friday.
		"weekdays": {dhaka, "weekdays", []string{"2009-06-18 23:30", "2009-06-20 00:30", "2009-06-22 23:30"}},
		// The time of these is after the gap, so the date is their own.
		"weekly, after the gap": {nuuk, "weekly", []string{"2026-03-22 00:30", "2026-03-29 00:30", "2026-04-05 00:30"}},
		"first is after it":     {nuuk, "daily", []string{"2026-03-29 00:30", "2026-03-30 00:30"}},
		// The clock goes back from 00:00 to 23:00 of the same day.
		"daily, clocks back": {nuuk, "daily", []string{"2026-10-23 23:30", "2026-10-24 23:30", "2026-10-25 23:30"}},
	} {
		created := create(t, s, repeating(name, c.repeat, c.zone, at(t, c.zone, c.times[0]), 0))
		for _, local := range c.times {
			due := at(t, c.zone, local)
			got, err := s.ClaimDueReminders(t.Context(), due, 10)
			if err != nil || len(got) != 1 || got[0].ID != created.ID || !got[0].DueAt.Equal(due) {
				t.Fatalf("%s: at %s: %+v, %v", name, local, got, err)
			}
		}
		if err := s.StopReminder(t.Context(), created.ID, time.Now()); err != nil {
			t.Fatal(err)
		}
	}

	// An outage over the gap also starts from the right day.
	loc := at(t, nuuk, "2026-03-29 00:30").Location()
	got, err := nextReminderDue(at(t, nuuk, "2026-03-29 00:30"), "weekly", loc, 0, 23*3600+30*60, at(t, nuuk, "2026-04-06 12:00"))
	if want := at(t, nuuk, "2026-04-11 23:30"); err != nil || !got.Equal(want) {
		t.Errorf("after an outage: %s (%v), want %s", got, err, want)
	}
}

// A row that gives no next time fires once and does not block the others.
func TestABadScheduleFiresOnce(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	due := time.Now().UTC().Truncate(time.Second)
	create(t, s, repeating("bad", "daily", "UTC", due, 0))
	create(t, s, reminder(general, joe, "good", due))
	if _, err := s.DB.ExecContext(ctx, `UPDATE discord_reminder SET timezone = 'Mars/Base' WHERE text = 'bad'`); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"bad,good", ""} {
		if got, err := s.ClaimDueReminders(ctx, due.Add(48*time.Hour), 10); err != nil || reminderTexts(got) != want {
			t.Errorf("claimed %q, %v, want %q", reminderTexts(got), err, want)
		}
	}
}

// The first table had no schedule. Its rows stay one-time reminders.
func TestTheReminderSchemaUpgradesTheFirstTable(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	now := time.Now().UTC()
	create(t, s, reminder(general, joe, "old", now))
	if _, err := s.DB.ExecContext(ctx, `ALTER TABLE discord_reminder DROP COLUMN repeat, DROP COLUMN timezone,
		DROP COLUMN anchor_day, DROP COLUMN anchor_second, DROP COLUMN remaining`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := s.DB.ExecContext(ctx, ReminderSchema); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []int{1, 0} {
		if got, err := s.ClaimDueReminders(ctx, now, 10); err != nil || len(got) != want {
			t.Errorf("claimed %+v, %v, want %d", got, err, want)
		}
	}
}
