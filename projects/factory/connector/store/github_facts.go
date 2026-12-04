package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/lib/pq"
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
	due := now.Add(-reviewPoll) // a poll time at or before due is due
	var w GitHubFactsWoken
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return w, err
	}
	defer tx.Rollback()
	var cp int64
	if err := tx.QueryRowContext(ctx, `SELECT change_version FROM github_consumer_checkpoint
		WHERE consumer = 'connector' FOR UPDATE`).Scan(&cp); err != nil {
		return w, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT kind, object_key, fact, change_version, received_at FROM github_fact
		WHERE change_version > $1 ORDER BY change_version LIMIT $2`, cp, limit)
	if err != nil {
		return w, err
	}
	var numbers []int64
	var shas []string
	w.Last = cp
	for rows.Next() {
		var kind string
		var key, data []byte
		var version int64
		var received time.Time
		if err := rows.Scan(&kind, &key, &data, &version, &received); err != nil {
			rows.Close()
			return w, err
		}
		w.Facts++
		w.Last = version
		w.Received = append(w.Received, received)
		var k []any
		var d map[string]any
		_ = json.Unmarshal(key, &k)
		_ = json.Unmarshal(data, &d)
		if len(k) == 0 {
			continue
		}
		switch kind {
		case "pull_request", "pull_request_review", "issue_comment":
			if n, ok := k[0].(float64); ok && n > 0 {
				numbers = append(numbers, int64(n))
			}
			if kind == "pull_request" && d["merged"] == true {
				w.Merged++
			}
		case "check_run", "check_suite", "status":
			if sha, ok := k[0].(string); ok {
				shas = append(shas, sha)
			}
		case "merge_group":
			if sha, ok := k[0].(string); ok {
				shas = append(shas, sha)
			}
			if n, ok := d["pr"].(float64); ok && n > 0 {
				numbers = append(numbers, int64(n))
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return w, err
	}
	w.more = w.Facts == limit
	if len(numbers)+len(shas) > 0 {
		// A time after $4 (due + gap) is a poll not yet moved: move it to
		// gap after that poll. A moved time is at or before $4, so a second
		// fact does not move it again.
		res, err := tx.ExecContext(ctx, `UPDATE pull_request SET
				polled_at = CASE WHEN polled_at > $4 THEN GREATEST($3, polled_at - $5 * interval '1 microsecond') ELSE polled_at END,
				human_gate_polled_at = CASE WHEN human_gate_polled_at > $4
					THEN GREATEST($3, human_gate_polled_at - $5 * interval '1 microsecond') ELSE human_gate_polled_at END
			WHERE state = 'open' AND (number = ANY($1) OR head_sha = ANY($2) OR merge_group_sha = ANY($2))
				AND (polled_at > $4 OR human_gate_polled_at > $4)`,
			pq.Array(numbers), pq.Array(shas), due, due.Add(gap), (reviewPoll - gap).Microseconds())
		if err != nil {
			return w, err
		}
		n, _ := res.RowsAffected()
		w.PRs = int(n)
	}
	if w.Last > cp {
		if _, err := tx.ExecContext(ctx, `UPDATE github_consumer_checkpoint SET change_version = $1 WHERE consumer = 'connector'`, w.Last); err != nil {
			return w, err
		}
	}
	return w, tx.Commit()
}
