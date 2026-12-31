package archive

import (
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
)

// invariant: HOME-2862-1
func TestTicketThreadsKeepOneThreadPerMessage(t *testing.T) {
	s, _, _ := setup(t)
	if rows, err := s.TicketThreads(t.Context()); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	first := TicketThread{ThreadID: thread, MessageID: id(1), GuildID: guild, ChannelID: general, AuthorID: joe, Title: "the title"}
	if got, err := s.SaveTicketThread(t.Context(), first); err != nil || got != first {
		t.Fatalf("first save %+v, %v", got, err)
	}
	again := first
	again.ThreadID, again.Title = id(99), "another"
	if got, err := s.SaveTicketThread(t.Context(), again); err != nil || got != first {
		t.Fatalf("a repeat gave %+v, %v; want the first thread", got, err)
	}
	abroad := TicketThread{ThreadID: id(50), MessageID: id(2), GuildID: other, ChannelID: random, AuthorID: joe, Title: "x"}
	if _, err := s.SaveTicketThread(t.Context(), abroad); err != nil {
		t.Fatal(err)
	}
	rows, err := s.TicketThreads(t.Context())
	if err != nil || len(rows) != 2 {
		t.Fatalf("threads %+v, %v; want those of both servers", rows, err)
	}
	bad := first
	bad.MessageID = "x"
	if _, err := s.SaveTicketThread(t.Context(), bad); err == nil {
		t.Error("saved an ID that is no snowflake")
	}
	if _, err := s.Purge(t.Context(), guild); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.TicketThreads(t.Context()); err != nil || len(rows) != 1 || rows[0] != abroad {
		t.Fatalf("after a purge %+v, %v", rows, err)
	}
}

// No login but the bridge's own reads the table.
// invariant: HOME-2862-1
func TestNoReaderSeesTheTicketThreads(t *testing.T) {
	s, r, ro := setup(t)
	const query = "SELECT * FROM discord_ticket_thread"
	if _, err := s.DB.Exec(query); err != nil {
		t.Fatal(err)
	}
	if _, err := ro.Exec(query); err == nil {
		t.Error("the reader login sees the ticket threads")
	}
	for server, db := range r.SQLDB {
		if _, err := db.Exec(query); err == nil {
			t.Errorf("history_sql of %s sees the ticket threads", server)
		}
	}
	if _, err := pgtest.AsRole(t, s.DB, joeRole).Exec(query); err == nil {
		t.Error("the connector's login sees the ticket threads")
	}
}
