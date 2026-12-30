package archive

import (
	"context"
	"errors"
	"testing"
)

// invariant: HOME-2825-1
func TestFeatureRequestQuotaReplayAndScope(t *testing.T) {
	s, r, ro := setup(t)
	calls := 0
	createRemote := func(context.Context) (int64, string, error) {
		if s.DB.Stats().InUse != 0 {
			t.Fatal("database connection held during tracker call")
		}
		calls++
		return 42, "HOME-9", nil
	}
	submit := func(n int, operator bool) (FeatureRequest, error) {
		return s.CreateFeatureRequest(t.Context(), FeatureRequest{GuildID: guild, ChannelID: general, MessageID: id(n), AuthorID: sam, Title: "idea"}, operator, createRemote)
	}
	for i := range 3 {
		if _, err := submit(i, false); err != nil {
			t.Fatal(err)
		}
	}
	first, err := submit(0, false)
	if err != nil || !first.AlreadyLogged || calls != 3 || first.IssueKey != "HOME-9" {
		t.Fatal(first, calls, err)
	}
	if _, err := submit(4, false); !errors.Is(err, ErrRequestQuota) {
		t.Fatal(err)
	}
	for i := 4; i < 11; i++ {
		if _, err := submit(i, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := submit(11, true); !errors.Is(err, ErrRequestQuota) || calls != 10 {
		t.Fatal(err, calls)
	}
	if err := s.UpdateFeatureRequestState(t.Context(), first.ID, thread, "canceling"); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.OpenFeatureRequests(t.Context(), []string{guild}); err != nil || len(rows) != 9 {
		t.Fatal(rows, err)
	}
	if err := s.UpdateFeatureRequestState(t.Context(), first.ID, thread, "closed"); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.OpenFeatureRequests(t.Context(), []string{guild}); err != nil || len(rows) != 9 {
		t.Fatal(rows, err)
	}
	if rows, err := s.ListFeatureRequests(t.Context(), guild, []string{random}, 20); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	if rows, err := s.ListFeatureRequests(t.Context(), guild, []string{general}, 20); err != nil || len(rows) != 10 || rows[9].ThreadID != thread {
		t.Fatal(rows, err)
	}
	if _, err := ro.Exec("SELECT * FROM discord_feature_request"); err == nil {
		t.Error("reader can see requests")
	}
	if _, err := r.SQLDB[guild].Exec("SELECT * FROM discord_feature_request"); err == nil {
		t.Error("history_sql can see requests")
	}
	if _, err := s.Purge(t.Context(), guild); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.OpenFeatureRequests(t.Context(), []string{guild}); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}

func TestFeatureRequestConcurrentInsert(t *testing.T) {
	s, _, _ := setup(t)
	row := FeatureRequest{GuildID: guild, ChannelID: general, MessageID: id(1), AuthorID: sam, Title: "retry"}
	got, err := s.CreateFeatureRequest(t.Context(), row, false, func(ctx context.Context) (int64, string, error) {
		// A second writer saved its receipt while the tracker call was in flight.
		_, err := s.DB.ExecContext(ctx, `INSERT INTO discord_feature_request(guild_id,channel_id,message_id,author_id,title,issue_id,issue_key)
 VALUES($1,$2,$3,$4,'original',42,'HOME-9')`, guild, general, row.MessageID, sam)
		return 42, "HOME-9", err
	})
	if err != nil || !got.AlreadyLogged || got.ID == 0 || got.Title != "original" || got.IssueKey != "HOME-9" {
		t.Fatal(got, err)
	}
}

// invariant: HOME-2825-1
func TestGetFeatureRequestAndTitle(t *testing.T) {
	s, _, _ := setup(t)
	var rows []FeatureRequest
	for i, key := range []string{"HOME-9", "HOME-10"} {
		row, err := s.CreateFeatureRequest(t.Context(), FeatureRequest{GuildID: guild, ChannelID: general, MessageID: id(i), AuthorID: sam, Title: "idea"}, false, func(context.Context) (int64, string, error) {
			return int64(42 + i), key, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	get := func(guildID string, channels []string, key string) (FeatureRequest, bool) {
		t.Helper()
		row, found, err := s.GetFeatureRequest(t.Context(), guildID, channels, key)
		if err != nil {
			t.Fatal(err)
		}
		return row, found
	}
	got, found := get(guild, []string{random, general}, "HOME-9")
	if want := (FeatureRequest{ID: rows[0].ID, GuildID: guild, ChannelID: general, MessageID: id(0), AuthorID: sam, Title: "idea", IssueID: 42, IssueKey: "HOME-9", LastState: "pending"}); !found || got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for name, c := range map[string]struct {
		guild    string
		channels []string
		key      string
	}{
		"another channel": {guild, []string{random}, "HOME-9"},
		"no channel":      {guild, nil, "HOME-9"},
		"another server":  {"1", []string{general}, "HOME-9"},
		"unknown key":     {guild, []string{general}, "HOME-1"},
		"other case":      {guild, []string{general}, "home-9"},
	} {
		if got, found := get(c.guild, c.channels, c.key); found || got != (FeatureRequest{}) {
			t.Errorf("%s: %+v", name, got)
		}
	}

	if _, err := s.DB.Exec("UPDATE discord_feature_request SET updated_at=now()-interval '1 day'"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateFeatureRequestTitle(t.Context(), rows[0].ID, "better idea"); err != nil {
		t.Fatal(err)
	}
	want := got
	want.Title = "better idea"
	if got, _ := get(guild, []string{general}, "HOME-9"); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if got, _ := get(guild, []string{general}, "HOME-10"); got.Title != "idea" {
		t.Errorf("the title of another request changed: %+v", got)
	}
	var fresh int64
	if err := s.DB.QueryRow("SELECT id FROM discord_feature_request WHERE updated_at>now()-interval '1 hour'").Scan(&fresh); err != nil || fresh != rows[0].ID {
		t.Errorf("updated_at: %d, %v", fresh, err)
	}
	if err := s.UpdateFeatureRequestTitle(t.Context(), 1<<40, "nothing"); err != nil {
		t.Errorf("a missing row: %v", err)
	}
}
