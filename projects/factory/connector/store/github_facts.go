package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// RepollSoon makes a PR's delivery poll due gap after now, for a state that
// no GitHub webhook announces, such as mergeability still being computed.
func (s *Store) RepollSoon(ctx context.Context, prID int64, now time.Time, reviewPoll, gap time.Duration) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE pull_request SET polled_at = LEAST(polled_at, $2) WHERE id = $1`,
		prID, now.Add(gap-reviewPoll))
	return err
}

// GitHubFactsWoken reports one WakeFromGitHubFacts call.
type GitHubFactsWoken struct {
	Facts    int         // facts read above the checkpoint
	PRs      int         // owned PRs made due
	Merged   int         // facts of merged PRs, owned or not
	Received []time.Time // when the receiver committed each fact
	Last     int64       // the saved checkpoint
	more     bool
}

// More reports a full batch: more facts may wait above the checkpoint.
func (w GitHubFactsWoken) More() bool { return w.more }

// WakeFromGitHubFacts reads the GitHub webhook facts above the connector's
// checkpoint (HOME-1096) and makes each open owned PR they name due for its
// delivery and human-gate polls at once, but no sooner than gap after its
// last poll, so a burst of facts about one
// PR costs one poll per gap. A PR is named by number
// (PR, review, comment and merge group facts) or by head or merge group SHA
// (check and status facts). The facts only schedule polls: the poll reads
// GitHub and applies the existing gates. The checkpoint moves in the same
// transaction, so a crash replays the batch, which is idempotent.
func (s *Store) WakeFromGitHubFacts(ctx context.Context, now time.Time, reviewPoll, gap time.Duration, limit int) (GitHubFactsWoken, error) {
	var w GitHubFactsWoken
	err := s.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		w, err = WakeScopedGitHubFacts(ctx, tx, now, reviewPoll, gap, limit, nil, true, reviewPoll)
		return err
	})
	return w, err
}

func WakeScopedGitHubFacts(ctx context.Context, tx *sql.Tx, now time.Time, reviewPoll, gap time.Duration, limit int, repos map[string]int64, legacy bool, reconcile time.Duration) (GitHubFactsWoken, error) {
	bindings, err := json.Marshal(repos)
	if err != nil {
		return GitHubFactsWoken{}, err
	}
	var w GitHubFactsWoken
	var cp int64
	if err := tx.QueryRowContext(ctx, `SELECT change_version FROM github_consumer_checkpoint
		WHERE consumer = 'connector' FOR UPDATE`).Scan(&cp); err != nil {
		return w, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT change_version, received_at,
		kind = 'pull_request' AND fact @> '{"merged":true}'::jsonb FROM github_fact
		WHERE change_version > $1 ORDER BY change_version LIMIT $2`, cp, limit)
	if err != nil {
		return w, err
	}
	w.Last = cp
	for rows.Next() {
		var version int64
		var received time.Time
		var merged bool
		if err := rows.Scan(&version, &received, &merged); err != nil {
			rows.Close()
			return w, err
		}
		if merged {
			w.Merged++
		}
		w.Facts++
		w.Last = version
		w.Received = append(w.Received, received)

	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return w, err
	}
	w.more = w.Facts == limit
	if w.Last > cp {
		res, err := tx.ExecContext(ctx, `WITH timing AS (
			SELECT $5::timestamptz AS clock, $6::float8 * interval '1 second' AS review,
				$7::float8 * interval '1 second' AS reconcile, $8::float8 * interval '1 second' AS gap
		), candidates AS (
			SELECT p.id, CASE WHEN ($3::jsonb ->> w.binding_name) IS NOT NULL AND w.state <> 'merging'
				THEN reconcile ELSE review END AS cadence
			FROM pull_request p JOIN work_item w ON w.id = p.work_item_id CROSS JOIN timing
			WHERE p.state = 'open' AND EXISTS (
				SELECT 1 FROM github_fact f WHERE f.change_version > $1 AND f.change_version <= $2
				AND coalesce(f.repository = ($3::jsonb ->> w.binding_name)::bigint, $4::boolean)
				AND ((f.kind IN ('pull_request','issue_comment') AND f.object_key->>0 = p.number::text)
					OR (f.kind = 'pull_request_review' AND f.object_key->>0 = p.number::text
						AND (($3::jsonb ->> w.binding_name) IS NULL OR f.object_key->>1 = p.head_sha))
					OR (f.kind IN ('check_run','check_suite','status','merge_group')
						AND f.object_key->>0 IN (p.head_sha,p.merge_group_sha))
					OR (f.kind = 'merge_group' AND f.fact->>'pr' = p.number::text))))
			UPDATE pull_request p SET
				polled_at = CASE WHEN polled_at > clock - cadence + gap
					THEN greatest(clock - cadence, polled_at - cadence + gap) ELSE polled_at END,
				human_gate_polled_at = CASE WHEN human_gate_polled_at > clock - review + gap
					THEN greatest(clock - review, human_gate_polled_at - review + gap) ELSE human_gate_polled_at END
			FROM candidates c CROSS JOIN timing WHERE c.id = p.id AND
			(polled_at > clock - cadence + gap OR human_gate_polled_at > clock - review + gap)`,
			cp, w.Last, string(bindings), legacy, now, reviewPoll.Seconds(), reconcile.Seconds(), gap.Seconds())
		if err != nil {
			return w, err
		}
		n, _ := res.RowsAffected()
		w.PRs = int(n)
		if _, err := tx.ExecContext(ctx, `UPDATE github_consumer_checkpoint SET change_version = $1 WHERE consumer = 'connector'`, w.Last); err != nil {
			return w, err
		}
	}
	return w, nil
}
