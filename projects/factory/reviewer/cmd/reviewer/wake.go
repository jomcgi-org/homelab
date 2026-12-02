package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/url"
	"time"

	"github.com/lib/pq"

	"github.com/jomcgi/homelab/projects/factory/reviewer/review"
)

func runGitHubState(ctx context.Context, dsn string, eng *review.Engine, log *slog.Logger) error {
	// The provisioned login URL defaults to the reviewer-owned database.
	// The receiver commits facts and emits notifications in factory_connector.
	endpoint, err := url.Parse(dsn)
	if err != nil || endpoint.Host == "" {
		return errors.New("invalid reviewer database URL")
	}
	endpoint.Path = "/factory_connector"
	dsn = endpoint.String()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return errors.New("open reviewer database")
	}
	defer db.Close()
	listener := pq.NewListener(dsn, time.Second, time.Minute, nil)
	defer listener.Close()
	// Listen can block while Postgres is down. Keep reconciling GitHub during
	// that interval and scan once registration succeeds to close the startup gap.
	ready := make(chan struct{}, 1)
	go func() {
		if listener.Listen("github_state") == nil {
			ready <- struct{}{}
		}
	}()
	pending := func(ctx context.Context) (int64, error) {
		var version int64
		err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(change_version), 0) FROM github_fact
			WHERE change_version > (SELECT change_version FROM reviewer_github_checkpoint)`).Scan(&version)
		return version, err
	}
	save := func(ctx context.Context, version int64) error {
		_, err := db.ExecContext(ctx, `UPDATE reviewer_github_checkpoint SET change_version = GREATEST(change_version, $1)`, version)
		return err
	}
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	return consume(ctx, ready, listener.Notify, t.C, pending, save, func() bool {
		eng.Tick(ctx)
		return eng.QueueSnapshot().Complete
	}, log)
}

func consume(ctx context.Context, ready <-chan struct{}, wake <-chan *pq.Notification, reconcile <-chan time.Time,
	pending func(context.Context) (int64, error), save func(context.Context, int64) error, tick func() bool, log *slog.Logger,
) error {
	force := true
	for ctx.Err() == nil {
		queryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		version, err := pending(queryCtx)
		cancel()
		if err != nil {
			log.Warn("cannot read reviewer GitHub checkpoint")
		}
		if force || version > 0 {
			// Facts are wakeups only. The normal tick checks current heads,
			// shared-head holds and existing reviews together across all PRs.
			if tick() && version > 0 && ctx.Err() == nil {
				saveCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				if save(saveCtx, version) != nil {
					log.Warn("cannot save reviewer GitHub checkpoint")
				}
				cancel()
			}
		}
		force = false
		select {
		case <-ctx.Done():
		case <-ready:
		case <-wake:
		case <-reconcile:
			force = true
		}
	}
	return ctx.Err()
}
