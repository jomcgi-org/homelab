package archive

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A failure row keeps the reason; a gloves-off row keeps only its server,
// reason and time, whatever the bridge passes.
func TestRecordFailureKeepsNothingOfAGlovesOffTurn(t *testing.T) {
	s, r, _ := setup(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	for _, f := range []Failure{
		{At: now.Add(-2 * time.Minute), GuildID: guild, ChannelID: general, MessageID: id(1), Agent: "normal", Reason: "scan_limit", Detail: "task failed: Hermes turn failed: scan_limit"},
		{At: now.Add(-time.Minute), GuildID: guild, ChannelID: general, MessageID: id(2), Agent: "gloves", Reason: "unknown", Detail: "task failed: Hermes turn failed"},
		{At: now, GuildID: other, ChannelID: random, MessageID: id(3), Agent: "normal", Reason: "timeout"},
	} {
		if err := s.RecordFailure(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	got, err := r.Failures(ctx, FailuresArgs{Server: guild})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Failures) != 2 {
		t.Fatalf("failures = %+v, want this server's 2", got.Failures)
	}
	gl, normal := got.Failures[0], got.Failures[1]
	if gl.Agent != "gloves" || gl.Reason != "unknown" || gl.ChannelID != "" || gl.MessageID != "" || gl.Detail != "" || gl.Link != "" {
		t.Errorf("gloves-off row = %+v, want only time and reason", gl)
	}
	if normal.Reason != "scan_limit" || normal.Link != "https://discord.com/channels/"+guild+"/"+general+"/"+id(1) || !strings.Contains(normal.Detail, "scan_limit") {
		t.Errorf("normal row = %+v", normal)
	}
	// The table refuses a gloves-off row with a channel, whoever writes it.
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO discord_turn_failure (at, guild_id, channel_id, agent, reason)
		VALUES (now(), $1::bigint, $2::bigint, 'gloves', 'unknown')`, guild, general); err == nil {
		t.Error("a gloves-off row with a channel was stored")
	}
	if err := s.RecordFailure(ctx, Failure{GuildID: guild, Agent: "normal", Reason: "Not A Code"}); err == nil {
		t.Error("a free-text reason was stored")
	}
	if err := s.RecordFailure(ctx, Failure{GuildID: "x", Agent: "normal", Reason: "unknown"}); err == nil {
		t.Error("a bad server ID was stored")
	}
}

func TestFailuresWindowLimitAndRetention(t *testing.T) {
	s, r, _ := setup(t)
	ctx := context.Background()
	now := time.Now().UTC()
	old := Failure{At: now.Add(-FailureRetention - time.Hour), GuildID: guild, ChannelID: general, MessageID: id(1), Agent: "normal", Reason: "rate_limit"}
	if err := s.RecordFailure(ctx, old); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		f := Failure{At: now.Add(-time.Duration(i) * 24 * time.Hour * 4), GuildID: guild, ChannelID: general, MessageID: id(10 + i), Agent: "normal", Reason: "unknown"}
		if err := s.RecordFailure(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM discord_turn_failure`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("rows = %d (%v), want the old one deleted", n, err)
	}
	got, err := r.Failures(ctx, FailuresArgs{Server: guild})
	if err != nil || len(got.Failures) != 2 {
		t.Fatalf("last 7 days = %+v (%v), want 2", got.Failures, err)
	}
	got, err = r.Failures(ctx, FailuresArgs{Server: guild, Since: now.Add(-30 * 24 * time.Hour).Format(time.DateOnly), Limit: 1})
	if err != nil || len(got.Failures) != 1 || !got.Truncated || got.Failures[0].MessageID != id(10) {
		t.Fatalf("limit 1 = %+v (%v)", got, err)
	}
	if _, err := r.Failures(ctx, FailuresArgs{Server: "999999999999999999"}); err == nil {
		t.Error("a server off the allowlist was read")
	}
	if _, err := r.Failures(ctx, FailuresArgs{Server: guild, Limit: MaxFailures + 1}); err == nil {
		t.Error("limit past the cap was taken")
	}
}

// The history_sql logins get no grant on the failure table; the reader
// login reads it.
func TestFailureTableGrants(t *testing.T) {
	s, r, ro := setup(t)
	ctx := context.Background()
	if err := s.RecordFailure(ctx, Failure{GuildID: guild, Agent: "normal", Reason: "unknown"}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := ro.QueryRowContext(ctx, `SELECT count(*) FROM discord_turn_failure`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("reader count = %d (%v)", n, err)
	}
	if err := r.SQLDB[guild].QueryRowContext(ctx, `SELECT count(*) FROM discord_turn_failure`).Scan(&n); err == nil {
		t.Error("a history_sql login read the failure table")
	}
	if _, err := ro.ExecContext(ctx, `DELETE FROM discord_turn_failure`); err == nil {
		t.Error("the reader deleted failure rows")
	}
	if _, err := s.Purge(ctx, guild); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM discord_turn_failure`).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows after purge = %d (%v)", n, err)
	}
}

func TestTurnFailuresTool(t *testing.T) {
	s, r, _ := setup(t)
	if err := s.RecordFailure(context.Background(), Failure{GuildID: guild, ChannelID: general, MessageID: id(1), Agent: "normal", Reason: "credential_block"}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&Handler{Reader: r, Verifier: fakeVerifier{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	t.Cleanup(srv.Close)
	_, out := rpc(t, srv, "good", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"turn_failures","arguments":{"server":"`+guild+`"}}}`)
	res := out["result"].(map[string]any)
	fs := res["structuredContent"].(map[string]any)["failures"].([]any)
	if res["isError"] != false || len(fs) != 1 || fs[0].(map[string]any)["reason"] != "credential_block" {
		t.Fatalf("turn_failures = %v", res)
	}
	_, out = rpc(t, srv, "good", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"turn_failures","arguments":{"server":"`+guild+`","query":"x"}}}`)
	if out["result"].(map[string]any)["isError"] != true {
		t.Errorf("an unknown argument was taken: %v", out)
	}
}
