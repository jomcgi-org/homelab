package dispatch

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

// ArchiveMessages reads Joe's own Discord messages from the bridge's
// message archive (HOME-909) with the connector's archive login,
// factory_connector_archive. The bridge's row security shows that login
// only rows whose author is Joe's Discord user ID and not a bot
// (discord/archive.Migrate), so a row it reads is a message Joe wrote. The
// connector never holds Joe's ID. URLFile is the mounted connection string,
// which factory-db-setup fills; until then every read fails and decisions
// wait.
type ArchiveMessages struct {
	URLFile string

	mu sync.Mutex
	db *sql.DB
}

func (a *ArchiveMessages) open() (*sql.DB, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.db != nil {
		return a.db, nil
	}
	b, err := os.ReadFile(a.URLFile)
	if err != nil {
		return nil, err
	}
	dsn := strings.TrimSpace(string(b))
	if dsn == "" {
		return nil, errors.New("dispatch: the archive URL file is empty")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetConnMaxIdleTime(5 * time.Minute)
	a.db = db
	return db, nil
}

// JoeMessage returns message id if the archive shows it as Joe's.
func (a *ArchiveMessages) JoeMessage(ctx context.Context, id string) (*JoeMessage, error) {
	if !snowflake(id) {
		return nil, ErrNoJoeMessage
	}
	db, err := a.open()
	if err != nil {
		return nil, err
	}
	return readJoeMessage(ctx, db, id)
}

// JoeProposal returns a decision's proposal and Joe's ✅ (HOME-963).
func (a *ArchiveMessages) JoeProposal(ctx context.Context, decisionID int64) (*archive.Proposal, error) {
	db, err := a.open()
	if err != nil {
		return nil, err
	}
	return archive.ProposalFor(ctx, db, decisionID)
}

func readJoeMessage(ctx context.Context, db *sql.DB, id string) (*JoeMessage, error) {
	var m JoeMessage
	err := db.QueryRowContext(ctx, `SELECT id::text,guild_id::text,channel_id::text,coalesce(author_id::text,''),content,sent_at,deleted
 FROM discord_message WHERE id=$1::bigint`, id).Scan(&m.ID, &m.Guild, &m.Channel, &m.Author, &m.Content, &m.SentAt, &m.Deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoJoeMessage
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// snowflake reports whether s is a Discord ID that fits a bigint.
func snowflake(s string) bool {
	if s == "" || strings.Trim(s, "0123456789") != "" {
		return false
	}
	_, err := strconv.ParseInt(s, 10, 64)
	return err == nil
}
