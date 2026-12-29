package archive

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"strconv"
	"testing"
	"time"

	"github.com/lib/pq"
)

func TestSpendSinceReadsOneUserOrEveryUserOldestFirst(t *testing.T) {
	s, _, _ := setup(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	for i, u := range []TurnUsage{
		{At: now.Add(-time.Hour), UserID: "u1", GuildID: guild, MessageID: id(3), CostMicros: 30},
		{At: now.Add(-3 * time.Hour), UserID: "u1", GuildID: guild, MessageID: id(1), CostMicros: 10},
		{At: now.Add(-2 * time.Hour), UserID: "u2", GuildID: other, MessageID: id(2), CostMicros: 20},
		{At: now.Add(-25 * time.Hour), UserID: "u1", GuildID: guild, MessageID: id(0), CostMicros: 5},
		// The start of the window is outside it.
		{At: now.Add(-24 * time.Hour), UserID: "u2", GuildID: guild, MessageID: id(4), CostMicros: 7},
	} {
		u.AttemptID = strconv.Itoa(i)
		if err := s.RecordTurnUsage(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	for user, want := range map[string][]Spend{
		"":   {{now.Add(-3 * time.Hour), "u1", 10}, {now.Add(-2 * time.Hour), "u2", 20}, {now.Add(-time.Hour), "u1", 30}},
		"u1": {{now.Add(-3 * time.Hour), "u1", 10}, {now.Add(-time.Hour), "u1", 30}},
		"u2": {{now.Add(-2 * time.Hour), "u2", 20}},
		"u3": nil,
	} {
		got, err := s.SpendSince(ctx, user, now.Add(-24*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) {
			t.Fatalf("spend of %q = %+v, want %+v", user, got, want)
		}
		for i := range want {
			if !got[i].At.Equal(want[i].At) || got[i].UserID != want[i].UserID || got[i].CostMicros != want[i].CostMicros {
				t.Errorf("spend of %q, entry %d = %+v, want %+v", user, i, got[i], want[i])
			}
		}
	}
}

func TestTurnUsageKeepsItsFieldsAndLeavesWithRetentionAndPurge(t *testing.T) {
	s, _, _ := setup(t)
	ctx := context.Background()
	now := time.Now().UTC()
	old := TurnUsage{AttemptID: "a1", At: now.Add(-UsageRetention - time.Hour), UserID: "u1", GuildID: guild, MessageID: id(1), CostMicros: 1}
	if err := s.RecordTurnUsage(ctx, old); err != nil {
		t.Fatal(err)
	}
	want := TurnUsage{AttemptID: "a2", UserID: "u1", GuildID: guild, ChannelID: general, MessageID: id(2), Kind: UsageResearch, Model: "qwen/qwen4-35b-a3b", InputTokens: 1200, OutputTokens: 300, CostMicros: 91}
	if err := s.RecordTurnUsage(ctx, want); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTurnUsage(ctx, TurnUsage{AttemptID: "a3", UserID: "u1", GuildID: other, MessageID: id(3), CostMicros: 4}); err != nil {
		t.Fatal(err)
	}
	var got TurnUsage
	var rows int
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM discord_turn_usage`).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("rows = %d (%v), want the old one deleted", rows, err)
	}
	if err := s.DB.QueryRowContext(ctx, `SELECT attempt_id, user_id, guild_id, channel_id, message_id, kind, model, input_tokens, output_tokens, cost_micros
		FROM discord_turn_usage WHERE guild_id = $1`, guild).
		Scan(&got.AttemptID, &got.UserID, &got.GuildID, &got.ChannelID, &got.MessageID, &got.Kind, &got.Model, &got.InputTokens, &got.OutputTokens, &got.CostMicros); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("row = %+v, want %+v", got, want)
	}
	if _, err := s.Purge(ctx, guild); err != nil {
		t.Fatal(err)
	}
	left, err := s.SpendSince(ctx, "", now.Add(-time.Hour))
	if err != nil || len(left) != 1 || left[0].CostMicros != 4 {
		t.Errorf("after the purge = %+v (%v), want only the other server's row", left, err)
	}
}

// The bridge writes again when it lost the answer to a write.
func TestARepeatedAttemptIsOneRowAndAnotherAttemptIsASecond(t *testing.T) {
	s, _, _ := setup(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	first := TurnUsage{AttemptID: "a1", At: now.Add(-time.Minute), UserID: "u1", GuildID: guild, MessageID: id(1), CostMicros: 10}
	second := first
	second.AttemptID, second.At, second.CostMicros = "a2", now, 20
	for _, u := range []TurnUsage{first, first, second, first, second} {
		if err := s.RecordTurnUsage(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.SpendSince(ctx, "u1", now.Add(-time.Hour))
	if err != nil || len(got) != 2 || got[0].CostMicros != 10 || got[1].CostMicros != 20 {
		t.Errorf("spend = %+v (%v), want one entry for each attempt", got, err)
	}
}

func TestTurnUsageRefusesAnIncompleteOrNegativeRow(t *testing.T) {
	s, _, _ := setup(t)
	for name, u := range map[string]TurnUsage{
		"no attempt":      {UserID: "u1", GuildID: guild, MessageID: id(1), CostMicros: 1},
		"no user":         {AttemptID: "a", GuildID: guild, MessageID: id(1), CostMicros: 1},
		"no server":       {AttemptID: "a", UserID: "u1", MessageID: id(1), CostMicros: 1},
		"no message":      {AttemptID: "a", UserID: "u1", GuildID: guild, CostMicros: 1},
		"negative cost":   {AttemptID: "a", UserID: "u1", GuildID: guild, MessageID: id(1), CostMicros: -1},
		"negative tokens": {AttemptID: "a", UserID: "u1", GuildID: guild, MessageID: id(1), InputTokens: -1},
	} {
		if err := s.RecordTurnUsage(context.Background(), u); err == nil {
			t.Errorf("%s: the row was stored", name)
		}
	}
}

func TestATurnWithoutAKindIsATurn(t *testing.T) {
	s, _, _ := setup(t)
	if err := s.RecordTurnUsage(t.Context(), TurnUsage{AttemptID: "a", UserID: "u1", GuildID: guild, MessageID: id(1), CostMicros: 1}); err != nil {
		t.Fatal(err)
	}
	if got := usagePlaces(t, s)["a"]; got != "|turn" {
		t.Errorf("channel and kind = %q", got)
	}
}

// usagePlaces is the channel and the kind of each row, by attempt.
func usagePlaces(t *testing.T, s *Store) map[string]string {
	t.Helper()
	rows, err := s.DB.Query(`SELECT attempt_id, channel_id || '|' || kind FROM discord_turn_usage`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var attempt, place string
		if err := rows.Scan(&attempt, &place); err != nil {
			t.Fatal(err)
		}
		out[attempt] = place
	}
	return out
}

// A table from before channel_id and kind gets both, from the archived messages.
// invariant: HOME-2681-1
func TestTheMigrationGivesOldUsageItsChannelAndKind(t *testing.T) {
	s, r, ro := setup(t)
	ctx := t.Context()
	seed(t, s)
	if err := s.Delete(ctx, guild, general, []string{id(2)}); err != nil {
		t.Fatal(err)
	}
	// Dropping a column drops its index too.
	if _, err := s.DB.Exec(`ALTER TABLE discord_turn_usage DROP COLUMN channel_id, DROP COLUMN kind`); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for attempt, c := range map[string]struct{ message, want string }{
		"turn":              {id(1), general + "|turn"},
		"deleted message":   {id(2), general + "|turn"},
		"thread":            {id(30), thread + "|turn"},
		"research":          {"research:" + id(4), random + "|research"},
		"lost research":     {"research:" + id(99), "|research"},
		"odd research":      {"research:x", "|research"},
		"peer ask":          {"peer-ABCDEFGH234567", "|peer_ask"},
		"peer digits":       {"peer-" + id(1), "|peer_ask"},
		"not archived":      {id(99), "|turn"},
		"of another server": {id(6), "|turn"},
		"short":             {"1", "|turn"},
		"over a bigint":     {"9999999999999999999", "|turn"},
		"longer":            {"99999999999999999999999", "|turn"},
	} {
		want[attempt] = c.want
		if _, err := s.DB.Exec(`INSERT INTO discord_turn_usage (attempt_id, user_id, guild_id, message_id, cost_micros) VALUES ($1, 'u1', $2, $3, 1)`,
			attempt, guild, c.message); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := Migrate(ctx, s.DB, reader, sqlGroup, JoeReader{Role: joeRole, UserID: joe}); err != nil {
			t.Fatal(err)
		}
		if got := usagePlaces(t, s); !maps.Equal(got, want) {
			t.Fatalf("rows = %q, want %q", got, want)
		}
	}
	var indexes int
	if err := s.DB.QueryRow(`SELECT count(*) FROM pg_indexes WHERE indexname = 'discord_turn_usage_guild_channel_time'`).Scan(&indexes); err != nil || indexes != 1 {
		t.Errorf("%d indexes, %v", indexes, err)
	}
	// A channel that the bridge wrote stays.
	if err := s.RecordTurnUsage(ctx, TurnUsage{AttemptID: "new", UserID: "u1", GuildID: guild, ChannelID: random, MessageID: id(1), CostMicros: 1}); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, s.DB, reader, sqlGroup, JoeReader{Role: joeRole, UserID: joe}); err != nil {
		t.Fatal(err)
	}
	if got := usagePlaces(t, s)["new"]; got != random+"|turn" {
		t.Errorf("the new row = %q", got)
	}
	for name, db := range map[string]*sql.DB{"reader": ro, "history_sql": r.SQLDB[guild]} {
		_, err := db.Exec(`SELECT channel_id FROM discord_turn_usage`)
		assertPermissionDenied(t, name, err)
	}
}

func assertPermissionDenied(t *testing.T, role string, err error) {
	t.Helper()
	var pqErr *pq.Error
	if !errors.As(err, &pqErr) || pqErr.Code != "42501" {
		t.Errorf("%s: got err %v, want PostgreSQL 42501 (insufficient_privilege)", role, err)
	}
}

// The rows name people and what they spent, so only the bridge reads them.
func TestOnlyTheOwnerReadsTurnUsage(t *testing.T) {
	s, r, ro := setup(t)
	ctx := context.Background()
	if err := s.RecordTurnUsage(ctx, TurnUsage{AttemptID: "a", UserID: "u1", GuildID: guild, MessageID: id(1), CostMicros: 1}); err != nil {
		t.Fatal(err)
	}
	var n int
	assertPermissionDenied(t, "reader", ro.QueryRowContext(ctx, `SELECT count(*) FROM discord_turn_usage`).Scan(&n))
	assertPermissionDenied(t, "history_sql", r.SQLDB[guild].QueryRowContext(ctx, `SELECT count(*) FROM discord_turn_usage`).Scan(&n))
}
