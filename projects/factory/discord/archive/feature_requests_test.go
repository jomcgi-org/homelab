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

// invariant: HOME-2838-1
func TestFeatureRequestEditScopeAndClosure(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	r, err := s.CreateFeatureRequest(ctx, FeatureRequest{
		GuildID: guild, ChannelID: general, MessageID: id(1), AuthorID: sam, Title: "first",
	}, false, func(context.Context) (int64, string, error) { return 42, "HOME-9", nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range []struct {
		guild    string
		channels []string
	}{{guild, nil}, {guild, []string{random}}, {other, []string{general}}} {
		if _, err := s.GetFeatureRequest(ctx, r.ID, scope.guild, scope.channels); !errors.Is(err, ErrNotFound) {
			t.Fatal(scope, err)
		}
	}
	r.Title = "revised"
	if err := s.SaveFeatureRequestEdit(ctx, r); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetFeatureRequest(ctx, r.ID, guild, []string{random, general}); err != nil || got != r {
		t.Fatal(got, err)
	}
	stale := r
	r.LastState = "closed"
	if err := s.SaveFeatureRequestEdit(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveFeatureRequestEdit(ctx, stale); !errors.Is(err, ErrNotFound) {
		t.Fatal("stale edit reopened request", err)
	}
	if err := s.UpdateFeatureRequestState(ctx, r.ID, thread, "declined"); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.OpenFeatureRequests(ctx, []string{guild}); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	if rows, err := s.ListFeatureRequests(ctx, guild, []string{general}, 20); err != nil || len(rows) != 1 || rows[0] != r {
		t.Fatal(rows, err)
	}
}
