package store

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"

	"github.com/lib/pq"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/wake"
)

// PostgreSQL channels of the wakes. Row-level security does not cover NOTIFY:
// each login of the database can listen on each channel. So a wake of
// factory-intsec has its own channel and no payload, and it tells nobody which
// turn changed.
const (
	wakeChannel       = "factory_v2_wake"
	intsecWakeChannel = "factory_v2_wake_intsec"

	// PostgreSQL refuses a payload of 8000 bytes, which would undo the commit.
	maxWakePayload = 7999

	listenerMinReconnect = time.Second
	listenerMaxReconnect = 30 * time.Second
	listenerPingInterval = time.Minute
)

// wakePayload returns the payload for topic. An empty payload wakes each waiter.
func wakePayload(topic string) string {
	if len(topic) > maxWakePayload {
		return ""
	}
	return topic
}

// notifyTurn tells the other replicas about a turn when tx commits.
func notifyTurn(ctx context.Context, tx *sql.Tx, turnID string) error {
	if _, err := tx.ExecContext(ctx, `
		SELECT pg_notify(
			CASE WHEN atespace = 'factory-intsec' THEN $2::text ELSE $3::text END,
			CASE WHEN atespace = 'factory-intsec' THEN '' ELSE $4::text END)
		FROM factory_v2.turn_grant
		WHERE turn_id = $1`,
		turnID, intsecWakeChannel, wakeChannel, wakePayload(wake.TurnTopic(turnID)),
	); err != nil {
		return fmt.Errorf("notify turn waiters: %w", err)
	}
	return nil
}

// notifyReviewPool tells the other replicas about a review slot when tx commits.
func notifyReviewPool(ctx context.Context, tx *sql.Tx, poolKey string) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_notify($1::text, $2::text)`,
		wakeChannel, wakePayload(wake.ReviewTopic(poolKey)),
	); err != nil {
		return fmt.Errorf("notify review waiters: %w", err)
	}
	return nil
}

// ListenWakes passes the wakes of all replicas to s.Wakes until ctx ends. It
// holds one connection of its own to dsn. While that connection is down, a wake
// of another replica is lost and its waiter runs to its time limit. A new
// connection wakes each waiter once, so that it reads its state again.
func (s *Store) ListenWakes(ctx context.Context, dsn string, intsec bool, logger *slog.Logger) {
	channel := wakeChannel
	if intsec {
		channel = intsecWakeChannel
	}
	l := pq.NewListener(dsn, listenerMinReconnect, listenerMaxReconnect, func(_ pq.ListenerEventType, err error) {
		if err != nil && ctx.Err() == nil {
			logger.Warn("wake listener has no connection", "err", err)
		}
	})
	defer l.Close() //nolint:errcheck

	// Listen returns only when a connection listens on the channel.
	go func() {
		if err := l.Listen(channel); err != nil {
			if ctx.Err() == nil {
				logger.Error("wake listener cannot listen", "channel", channel, "err", err)
			}
			return
		}
		s.Wakes.PublishAll()
	}()

	ping := time.NewTicker(listenerPingInterval)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case n, ok := <-l.NotificationChannel():
			switch {
			case !ok:
				return
			case n == nil || n.Extra == "":
				s.Wakes.PublishAll()
			default:
				s.Wakes.Publish(n.Extra)
			}
		case <-ping.C:
			// A ping finds a connection that died without a word, and the
			// listener then opens a new one.
			go l.Ping() //nolint:errcheck
		}
	}
}
