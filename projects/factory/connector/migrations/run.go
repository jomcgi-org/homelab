package migrations

import (
	"context"
	"database/sql"
	"log/slog"
	"time"
)

// Run brings the database up to the schema of this program: it applies each
// missing migration, and grants the factory_sql logins their read access. The
// init container of factory-github-receiver calls it with the owner's login,
// so each start of a pod also covers a login that CloudNativePG made later.
//
// A failed grant is logged and is no error. The receiver does not need it, and
// the next start tries again.
func Run(ctx context.Context, log *slog.Logger, db *sql.DB) error {
	if err := applyWithRetry(ctx, log, 5*time.Second, func() error { return Apply(ctx, db) }); err != nil {
		return err
	}
	// A grant that waits on a catalog lock gives up.
	gctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	made, err := GrantReaders(gctx, db)
	if err != nil {
		log.Error("factory_sql reader grants failed", "err", err)
		return nil
	}
	log.Info("factory_connector is migrated", "grants", made)
	// factory-observe refuses its calls while factory_reader can read a relation
	// of another owner (HOME-1163).
	unowned, err := Unowned(gctx, db)
	if err != nil {
		log.Error("factory_sql ownership check failed", "err", err)
	} else if len(unowned) > 0 {
		log.Warn("factory_sql cannot secure relations owned by another role", "relations", unowned)
	}
	return nil
}

// applyWithRetry runs apply six times at most. A migration takes short table
// locks that a long read can refuse, and it rolls back whole, so another try
// is safe.
func applyWithRetry(ctx context.Context, log *slog.Logger, wait time.Duration, apply func() error) error {
	const tries = 6
	for try := 1; ; try++ {
		err := apply()
		if err == nil || try == tries || ctx.Err() != nil {
			return err
		}
		log.Warn("migrations failed; trying again", "try", try, "of", tries, "in", wait, "err", err)
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
		wait = min(2*wait, time.Minute)
	}
}
