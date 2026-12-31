package archive

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// TicketThreadSchema maps an operator ticket thread to Joe's message that opened it
// (HOME-2862). The bridge keeps these threads out of the archive and the memory, so
// no reader gets a grant on the table. The text of the message is not kept here.
// invariant: HOME-2862-1
const TicketThreadSchema = `
CREATE TABLE IF NOT EXISTS discord_ticket_thread (
 thread_id bigint PRIMARY KEY, message_id bigint NOT NULL UNIQUE,
 guild_id bigint NOT NULL, channel_id bigint NOT NULL, author_id bigint NOT NULL,
 title text NOT NULL, created_at timestamptz NOT NULL DEFAULT now()
);
`

// TicketThread is one operator ticket thread. IDs are Discord snowflakes as decimal
// text. ChannelID holds the message that opened the thread; it is not always the
// thread's parent, because that message can be in another thread.
type TicketThread struct {
	ThreadID, MessageID          string
	GuildID, ChannelID, AuthorID string
	Title                        string
}

const ticketThreadColumns = "thread_id,message_id,guild_id,channel_id,author_id,title"

func (t *TicketThread) scan(row interface{ Scan(...any) error }) error {
	return row.Scan(&t.ThreadID, &t.MessageID, &t.GuildID, &t.ChannelID, &t.AuthorID, &t.Title)
}

// SaveTicketThread stores the thread of a message and returns the stored row. A
// message keeps its first thread, so the row can name another thread than t.
func (s *Store) SaveTicketThread(ctx context.Context, t TicketThread) (TicketThread, error) {
	for _, id := range []string{t.ThreadID, t.MessageID, t.GuildID, t.ChannelID, t.AuthorID} {
		if !snowflake(id) {
			return TicketThread{}, fmt.Errorf("archive: ticket thread: %q is not a snowflake", id)
		}
	}
	var got TicketThread
	err := got.scan(s.DB.QueryRowContext(ctx, `INSERT INTO discord_ticket_thread(`+ticketThreadColumns+`)
 VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT (message_id) DO NOTHING RETURNING `+ticketThreadColumns,
		t.ThreadID, t.MessageID, t.GuildID, t.ChannelID, t.AuthorID, t.Title))
	if errors.Is(err, sql.ErrNoRows) {
		err = got.scan(s.DB.QueryRowContext(ctx, `SELECT `+ticketThreadColumns+` FROM discord_ticket_thread WHERE message_id=$1`, t.MessageID))
	}
	return got, err
}

// TicketThreads lists the ticket threads of all servers.
func (s *Store) TicketThreads(ctx context.Context) ([]TicketThread, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+ticketThreadColumns+` FROM discord_ticket_thread ORDER BY thread_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TicketThread
	for rows.Next() {
		var t TicketThread
		if err := t.scan(rows); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
