package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"
)

// FinishTurn records a completed turn: the work item goes to review, unless
// its merge was already observed, and its PR must reflect the attempt.
//
// A rebase-only round on a work item that waits for a person leaves the
// item blocked with its hold (HOME-1817).
func (s *Store) FinishTurn(ctx context.Context, q Querier, workID, attemptID int64) error {
	_, err := q.ExecContext(ctx, `
		UPDATE work_item SET turn_attempt_id = $2,
			state = CASE WHEN state IN ('done', 'stopped') OR (`+HeldForPerson+`) THEN state ELSE 'review' END, updated_at = now()
		WHERE id = $1`, workID, attemptID)
	return err
}

// MarkSynced records that the work item's PR reflects the attempt's turn.
func (s *Store) MarkSynced(ctx context.Context, q Querier, workID, attemptID int64) error {
	_, err := q.ExecContext(ctx, `UPDATE work_item SET synced_attempt_id = $2, updated_at = now() WHERE id = $1`,
		workID, attemptID)
	return err
}

// DeliveryWork lists work items whose PR the connector follows: in review or
// in the merge queue, merged ones with a turn it has not looked at, and
// stopped ones whose PR is open, to dequeue it and observe a merge. It also
// lists items stranded in review with a synced turn and no PR, to stop them.
// An activation follow-up is not stranded: the tracker completes it.
func (s *Store) DeliveryWork(ctx context.Context, due time.Time) ([]*WorkItem, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+workCols+` FROM work_item w
		WHERE (state IN ('review', 'merging') AND
			(turn_attempt_id IS DISTINCT FROM synced_attempt_id OR EXISTS (
				SELECT 1 FROM pull_request p WHERE p.work_item_id = w.id
				AND (p.polled_at IS NULL OR p.polled_at <= $1))))
			OR (state = 'review' AND turn_attempt_id IS NOT DISTINCT FROM synced_attempt_id
				AND NOT EXISTS (SELECT 1 FROM pull_request p WHERE p.work_item_id = w.id)
				AND NOT EXISTS (SELECT 1 FROM activation_followup f WHERE f.issue_id = w.issue_id)
				-- A queued re-delegation resumes the item; a stop would fail it.
				AND NOT EXISTS (SELECT 1 FROM run r WHERE r.issue_id = w.issue_id
					AND r.state NOT IN ('closed', 'stale')))
			OR (state = 'blocked' AND (coder_hold_at IS NOT NULL OR blocked_class='round-cap') AND coalesce(coder_hold_polled_at, coder_hold_at) <= $1)
			OR (state = 'done' AND turn_attempt_id IS DISTINCT FROM synced_attempt_id)
			OR (state = 'stopped' AND pr_create_check_at <= $1)
			OR (state = 'stopped' AND EXISTS (
				SELECT 1 FROM pull_request p WHERE p.work_item_id = w.id AND p.state = 'open'
				AND (p.polled_at IS NULL OR p.polled_at <= $1)))
		ORDER BY id`, due)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*WorkItem
	for rows.Next() {
		w, err := scanWork(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// PullRequest is the one PR of a work item.
type PullRequest struct {
	ID              int64
	WorkItemID      int64
	Number          int
	NodeID          string
	URL             string
	HeadSHA         string
	State           string // open | closed | merged | refused
	MergeQueueState string
	PolledAt        time.Time
	EnqueuedHeadSHA string
	EjectedHeadSHA  string
	MergeCommitSHA  string
	MergeGroupSHA   string
}

const prCols = `id, work_item_id, number, node_id, url, head_sha, state, coalesce(merge_queue_state, ''),
	coalesce(polled_at, 'epoch'::timestamptz), coalesce(enqueued_head_sha, ''), coalesce(ejected_head_sha, ''),
	coalesce(merge_commit_sha, ''), coalesce(merge_group_sha, '')`

func scanPR(row interface{ Scan(...any) error }) (*PullRequest, error) {
	p := &PullRequest{}
	err := row.Scan(&p.ID, &p.WorkItemID, &p.Number, &p.NodeID, &p.URL, &p.HeadSHA, &p.State, &p.MergeQueueState,
		&p.PolledAt, &p.EnqueuedHeadSHA, &p.EjectedHeadSHA, &p.MergeCommitSHA, &p.MergeGroupSHA)
	return p, err
}

// PullRequestFor returns the work item's PR, or nil. A PR a re-cut replaces
// (state 'recut') is no longer the work item's.
func (s *Store) PullRequestFor(ctx context.Context, workID int64) (*PullRequest, error) {
	p, err := scanPR(s.DB.QueryRowContext(ctx, `SELECT `+prCols+` FROM pull_request WHERE work_item_id = $1 AND state <> 'recut'`, workID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

// RecordDeliveryRead records an attempt before reading external evidence.
// Repeating the same idempotent read keeps its message ID and counts the
// attempt, including retries after a writer takeover.
func (s *Store) RecordDeliveryRead(ctx context.Context, prID, epoch int64, messageID, operation, resource string) error {
	return recordDeliveryRead(ctx, s.DB, prID, epoch, messageID, operation, resource)
}

// RecordDeliveryRead records a read on the current writer's lock connection.
func (w *Writer) RecordDeliveryRead(ctx context.Context, prID int64, messageID, operation, resource string) error {
	return w.Tx(ctx, func(tx *sql.Tx) error {
		return recordDeliveryRead(ctx, tx, prID, w.Epoch, messageID, operation, resource)
	})
}

// RecordFailedCIRead counts failed initial status reads under the writer fence.
func (w *Writer) RecordFailedCIRead(ctx context.Context, prID int64, messageID, resource string) (int, error) {
	var attempts int
	err := w.Tx(ctx, func(tx *sql.Tx) error {
		if err := recordDeliveryRead(ctx, tx, prID, w.Epoch, messageID, "ci-read-failure", resource); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT attempts FROM delivery_read WHERE message_id = $1`, messageID).Scan(&attempts)
	})
	return attempts, err
}

func recordDeliveryRead(ctx context.Context, q Querier, prID, epoch int64, messageID, operation, resource string) error {
	_, err := q.ExecContext(ctx, `
		INSERT INTO delivery_read (message_id, pull_request_id, operation, resource, writer_epoch)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (message_id) DO UPDATE SET attempts = delivery_read.attempts + 1,
			writer_epoch = EXCLUDED.writer_epoch, attempted_at = now()`, messageID, prID, operation, resource, epoch)
	return err
}

// RecordPullRequest records the work item's PR as GitHub reports it. A work
// item has one PR; recording another replaces it.
func (s *Store) RecordPullRequest(ctx context.Context, q Querier, p PullRequest) (*PullRequest, error) {
	return scanPR(q.QueryRowContext(ctx, `
		INSERT INTO pull_request (work_item_id, number, node_id, url, head_sha, state)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (work_item_id) DO UPDATE SET number = $2, node_id = $3, url = $4, head_sha = $5,
			state = $6, updated_at = now(),
            polled_wait = CASE WHEN pull_request.node_id = EXCLUDED.node_id AND pull_request.head_sha = EXCLUDED.head_sha THEN pull_request.polled_wait END,
            ci_failing = CASE WHEN pull_request.node_id = EXCLUDED.node_id AND pull_request.head_sha = EXCLUDED.head_sha THEN pull_request.ci_failing END,
            review_wait = CASE WHEN pull_request.node_id = EXCLUDED.node_id AND pull_request.head_sha = EXCLUDED.head_sha THEN pull_request.review_wait END,
            mergeable = CASE WHEN pull_request.node_id = EXCLUDED.node_id AND pull_request.head_sha = EXCLUDED.head_sha THEN pull_request.mergeable END,
            held_duration = CASE WHEN pull_request.node_id = EXCLUDED.node_id THEN pull_request.held_duration ELSE interval '0' END,
            held_since = CASE WHEN pull_request.node_id = EXCLUDED.node_id THEN pull_request.held_since END
        RETURNING `+prCols, p.WorkItemID, p.Number, p.NodeID, p.URL, p.HeadSHA, p.State))
}

// SetPolled records a poll of the PR and what it showed. Keep the latest
// synthetic commit when the queue entry disappears so its checks remain
// available after an ejection or a connector restart. An empty title keeps
// the recorded one.
func (s *Store) SetPolled(ctx context.Context, id int64, headSHA, state, queueState, mergeGroupSHA, mergeable, title string, held bool, at time.Time, reopenCount *int) error {
	return SetPolledWith(ctx, s.DB, id, headSHA, state, queueState, mergeGroupSHA, mergeable, title, held, at, reopenCount)
}

// SetPolledWith records the observation using the caller's transaction or database.
func SetPolledWith(ctx context.Context, q Querier, id int64, headSHA, state, queueState, mergeGroupSHA, mergeable, title string, held bool, at time.Time, reopenCount *int) error {
	_, err := q.ExecContext(ctx, `
		UPDATE pull_request SET head_sha = $2, state = $3, merge_queue_state = nullif($4, ''), polled_at = $5,
			polled_wait = NULL,
            ci_failing = CASE WHEN head_sha=$2 THEN ci_failing END,
            review_wait = CASE WHEN head_sha=$2 THEN review_wait END,
            mergeable = nullif($9, ''), title = coalesce(nullif($8, ''), title),
			active_reopen_count = CASE WHEN $10::integer IS NOT NULL AND EXISTS
                (SELECT 1 FROM work_item WHERE id = pull_request.work_item_id AND state <> 'stopped')
                THEN $10 ELSE active_reopen_count END,
            stopped_grace_since = CASE WHEN $3 = 'open' AND (stopped_grace_since IS NULL OR head_sha <> $2)
				AND EXISTS (SELECT 1 FROM work_item WHERE id = pull_request.work_item_id AND state = 'stopped')
				THEN $5 ELSE stopped_grace_since END,
            held_duration = held_duration + CASE WHEN NOT $7 AND held_since IS NOT NULL
                THEN greatest($5::timestamptz - held_since, interval '0') ELSE interval '0' END,
            held_since = CASE WHEN $7 THEN coalesce(held_since, $5) END,
			merge_group_sha = coalesce(nullif($6, ''), merge_group_sha),
			updated_at = now()
		WHERE id = $1`, id, headSHA, state, queueState, at, mergeGroupSHA, held, title, mergeable, reopenCount)
	return err
}

// moveLive moves a work item to state unless delivery was stopped, which
// only a new itsaplan run undoes. moved reports whether the row changed.
func (s *Store) moveLive(ctx context.Context, q Querier, workID int64, state string) (moved bool, err error) {
	res, err := q.ExecContext(ctx, `UPDATE work_item SET state = $2, updated_at = now() WHERE id = $1 AND state <> 'stopped'`,
		workID, state)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// MarkEnqueued records that the PR entered the merge queue at headSHA. The
// PR's queue entry is recorded either way, since GitHub holds it; moved is
// false when delivery stopped meanwhile and the entry must be dequeued.
// Each enqueue replaces the previous entry's synthetic commit, even when
// GitHub has not built the new one yet.
func (s *Store) MarkEnqueued(ctx context.Context, q Querier, p *PullRequest, headSHA, queueState, mergeGroupSHA string) (moved bool, err error) {
	if _, err := q.ExecContext(ctx, `
		UPDATE pull_request SET enqueued_head_sha = $2, merge_queue_state = nullif($3, ''),
			merge_group_sha = nullif($4, ''), updated_at = now()
		WHERE id = $1`, p.ID, headSHA, queueState, mergeGroupSHA); err != nil {
		return false, err
	}
	return s.moveLive(ctx, q, p.WorkItemID, WorkMerging)
}

// MarkDequeued records that the connector took the PR out of the queue.
func (s *Store) MarkDequeued(ctx context.Context, p *PullRequest) error {
	_, err := s.DB.ExecContext(ctx, `
		UPDATE pull_request SET enqueued_head_sha = NULL, merge_queue_state = 'dequeued', updated_at = now()
		WHERE id = $1`, p.ID)
	return err
}

// MarkEjected returns a work item whose PR left the merge queue unmerged to
// review. Its head is not enqueued again. Only an item still merging moves,
// so replaying an ejection cannot interrupt a revision or undo a stop.
func (s *Store) MarkEjected(ctx context.Context, q Querier, p *PullRequest) (moved bool, err error) {
	res, err := q.ExecContext(ctx, `UPDATE work_item SET state = 'review', updated_at = now()
		WHERE id = $1 AND state = 'merging'`, p.WorkItemID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	_, err = q.ExecContext(ctx, `
		UPDATE pull_request SET ejected_head_sha = enqueued_head_sha, enqueued_head_sha = NULL,
			merge_queue_state = 'ejected', updated_at = now()
		WHERE id = $1`, p.ID)
	return true, err
}

// MarkMerged records the observed merge. done is false for a stopped work
// item, which keeps its state: its issue is not moved to Done.
func (s *Store) MarkMerged(ctx context.Context, q Querier, p *PullRequest, mergeSHA string, at time.Time) (done bool, err error) {
	if err := RecordObservedMerge(ctx, q, p.ID, mergeSHA, at); err != nil {
		return false, err
	}
	return s.moveLive(ctx, q, p.WorkItemID, WorkDone)
}

func RecordObservedMerge(ctx context.Context, q Querier, id int64, mergeSHA string, at time.Time) error {
	_, err := q.ExecContext(ctx, `
		UPDATE pull_request SET state = 'merged', merge_commit_sha = nullif($2, ''), merged_at = $3,
			merge_queue_state = 'merged', updated_at = now()
		WHERE id = $1`, id, mergeSHA, at)
	return err
}

// Review event dispositions.
const (
	EventActed      = "acted"
	EventStaleHead  = "stale_head"
	EventUntrusted  = "untrusted"
	EventDuplicate  = "duplicate"
	EventNoProgress = "no_progress"
	EventRoundLimit = "round_limit"
)

// Review event kinds.
const (
	EventChangesRequested = "changes_requested"
	EventCheckFailed      = "check_failed"
	EventStatusFailed     = "status_failed"
	EventConflicting      = "conflicting"
)

// ReviewEvent is one GitHub event on an owned PR that could request changes.
type ReviewEvent struct {
	PullRequestID int64
	NodeID        string
	CommitSHA     string
	Author        string
	Kind          string
	FailureKey    string
	// Source is the reviewer login or the check or status name.
	Source          string
	Disposition     string
	LimitedByRebase bool
	RoundRunID      int64
}

// LimitedReviews identifies refused reviews for a live state check in the PR poll.
func (s *Store) LimitedReviews(ctx context.Context, prID int64, head string) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT github_node_id FROM review_event
		WHERE pull_request_id = $1 AND commit_sha = $2 AND kind = 'changes_requested'
		AND disposition = 'round_limit' ORDER BY id`, prID, head)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// invariant: HOME-109-1

// SeenEvents returns recorded node IDs, excluding retryable events on the current head.
func (s *Store) SeenEvents(ctx context.Context, nodeIDs []string, head string, retryReview, retryRebase bool) (map[string]bool, error) {
	seen := map[string]bool{}
	if len(nodeIDs) == 0 {
		return seen, nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT github_node_id FROM review_event WHERE github_node_id = ANY($1)
		AND NOT (commit_sha = $2 AND disposition = 'round_limit'
			AND CASE WHEN limited_by_rebase IS TRUE THEN $4::boolean
                WHEN limited_by_rebase IS FALSE THEN $3::boolean
                WHEN kind = 'conflicting' THEN $4::boolean
                WHEN source = 'pr-checks' AND kind IN ('check_failed', 'status_failed') THEN $3::boolean OR $4::boolean
                ELSE $3::boolean END)`,
		pq.Array(nodeIDs), head, retryReview, retryRebase)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		seen[id] = true
	}
	return seen, rows.Err()
}

// ActedOn reports whether a round already acted on an event of this kind and
// source at the commit.
func (s *Store) ActedOn(ctx context.Context, prID int64, commit, kind, source string) (bool, error) {
	var ok bool
	err := s.DB.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM review_event WHERE pull_request_id = $1 AND commit_sha = $2
			AND kind = $3 AND source = $4 AND disposition = 'acted')`, prID, commit, kind, source).Scan(&ok)
	return ok, err
}

// RecordEvent records a new event or resolves a previously round-limited event.
func (s *Store) RecordEvent(ctx context.Context, q Querier, ev ReviewEvent) (changed bool, err error) {
	res, err := q.ExecContext(ctx, `
		INSERT INTO review_event (pull_request_id, github_node_id, commit_sha, author, kind, source, disposition, round_run_id, limited_by_rebase, failure_key)
		VALUES ($1, $2, $3, $4, $5, $6, $7, nullif($8, 0), CASE WHEN $7 = 'round_limit' THEN $9::boolean END, $10)
		ON CONFLICT (github_node_id) DO UPDATE SET
			disposition = excluded.disposition, round_run_id = excluded.round_run_id, limited_by_rebase = excluded.limited_by_rebase, failure_key = excluded.failure_key
		WHERE review_event.disposition = 'round_limit' AND (excluded.disposition <> 'round_limit' OR review_event.limited_by_rebase IS DISTINCT FROM excluded.limited_by_rebase)`,
		ev.PullRequestID, ev.NodeID, ev.CommitSHA, ev.Author, ev.Kind, ev.Source, ev.Disposition, ev.RoundRunID, ev.LimitedByRebase, ev.FailureKey)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ReviewVerdict is the trusted reviewer check's result on one PR head. The
// public storyboard shows it as a review round (HOME-965).
type ReviewVerdict struct {
	PullRequestID int64
	HeadSHA       string
	Number        int
	Conclusion    string // success | failure
	Title         string
	Summary       string
	CompletedAt   time.Time
	// Rounds is the reviewer's observe-only round record of the head
	// (HOME-1519), or nil.
	Rounds json.RawMessage
}

// RecordVerdict records the reviewer's verdict on a head. A later run on the
// same head replaces it, and so does a new text of the same run; an unchanged
// verdict writes nothing. The first round record of a head stays, so a
// re-review of the head never counts its findings twice (HOME-1519).
//
// invariant: HOME-1519-3
func (s *Store) RecordVerdict(ctx context.Context, v ReviewVerdict) error {
	var rounds any
	if len(v.Rounds) > 0 {
		rounds = string(v.Rounds)
	}
	_, err := s.DB.ExecContext(ctx, `
		INSERT INTO review_verdict (pull_request_id, head_sha, number, conclusion, title, summary, completed_at, rounds)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb)
		ON CONFLICT (pull_request_id, head_sha) DO UPDATE SET number = excluded.number,
			conclusion = excluded.conclusion, title = excluded.title, summary = excluded.summary,
			completed_at = excluded.completed_at, rounds = coalesce(review_verdict.rounds, excluded.rounds)
		WHERE review_verdict.completed_at <> excluded.completed_at
			OR review_verdict.conclusion <> excluded.conclusion
			OR review_verdict.title <> excluded.title
			OR review_verdict.summary <> excluded.summary
			OR review_verdict.number <> excluded.number
			OR (review_verdict.rounds IS NULL AND excluded.rounds IS NOT NULL)`,
		v.PullRequestID, v.HeadSHA, v.Number, v.Conclusion, v.Title, v.Summary, v.CompletedAt, rounds)
	return err
}

// CIHead is the required CI result on one PR head (HOME-1519). Failed and
// Passed say what this poll saw. Tree is the head commit's git tree and
// Parent its only parent, each empty when unknown.
type CIHead struct {
	PullRequestID         int64
	HeadSHA, Tree, Parent string
	Failed, Passed        bool
	At                    time.Time
}

// RecordCIHead keeps the first failure of the required checks on a head,
// the first pass after it (or the first pass), and the head's tree. The delivery-metrics snapshot reads a
// failure followed by a pass on the same tree as a flake.
func (s *Store) RecordCIHead(ctx context.Context, c CIHead) error {
	if !c.Failed && !c.Passed && c.Tree == "" && c.Parent == "" {
		return nil
	}
	_, err := s.DB.ExecContext(ctx, `
		INSERT INTO ci_head (pull_request_id, head_sha, tree_sha, parent_sha, failed_at, passed_at)
		VALUES ($1, $2, nullif($3, ''), nullif($7, ''), CASE WHEN $4 THEN $6::timestamptz END, CASE WHEN $5 THEN $6::timestamptz END)
		ON CONFLICT (pull_request_id, head_sha) DO UPDATE SET
			tree_sha = coalesce(ci_head.tree_sha, excluded.tree_sha),
			parent_sha = coalesce(ci_head.parent_sha, excluded.parent_sha),
			failed_at = coalesce(ci_head.failed_at, excluded.failed_at),
			passed_at = CASE WHEN excluded.passed_at IS NOT NULL
				AND (ci_head.passed_at IS NULL OR ci_head.passed_at < ci_head.failed_at)
				THEN excluded.passed_at ELSE ci_head.passed_at END
		WHERE (ci_head.tree_sha IS NULL AND excluded.tree_sha IS NOT NULL)
			OR (ci_head.parent_sha IS NULL AND excluded.parent_sha IS NOT NULL)
			OR (ci_head.failed_at IS NULL AND excluded.failed_at IS NOT NULL)
			OR (excluded.passed_at IS NOT NULL
				AND (ci_head.passed_at IS NULL OR ci_head.passed_at < ci_head.failed_at))`,
		c.PullRequestID, c.HeadSHA, c.Tree, c.Failed, c.Passed, c.At, c.Parent)
	return err
}

// maxCITargets bounds the targets kept for one head.
const maxCITargets = 50

// RecordCITargets keeps the failing targets and tests that the connector
// read for a head's failure.
func (s *Store) RecordCITargets(ctx context.Context, prID int64, head string, targets []string) error {
	if len(targets) == 0 {
		return nil
	}
	if len(targets) > maxCITargets {
		targets = targets[:maxCITargets]
	}
	_, err := s.DB.ExecContext(ctx, `
		INSERT INTO ci_head (pull_request_id, head_sha, targets) VALUES ($1, $2, $3)
		ON CONFLICT (pull_request_id, head_sha) DO UPDATE SET targets = excluded.targets
		WHERE ci_head.targets <> excluded.targets`, prID, head, pq.Array(targets))
	return err
}

// ErrNotReview means the work item left review, for example because
// delivery was stopped, before a round could start.
var ErrNotReview = errors.New("store: work item is no longer in review")

// StopWork stops delivery for a work item, persists the stop on its admitted
// runs and queues the announcement in one transaction. Dispatch then cancels
// those runs even if a new admission resumes the work item first. stopped is
// false when it was already stopped or has no delivery/activation left to stop.
func (s *Store) StopWork(ctx context.Context, workID int64, reason, by string) (stopped bool, err error) {
	err = s.Tx(ctx, func(tx *sql.Tx) error {
		stopped, err = s.stopWork(ctx, tx, workID, reason, by)
		return err
	})
	return stopped, err
}

// StopWithoutPR stops a work item whose finished turn left nothing to open a
// PR from, and records the turn as synced. Without the stop the item stays
// in review with no PR, which no later step moves.
func (s *Store) StopWithoutPR(ctx context.Context, workID, attemptID int64, reason string) (stopped bool, err error) {
	err = s.Tx(ctx, func(tx *sql.Tx) error {
		if stopped, err = s.stopWork(ctx, tx, workID, reason, "connector"); err != nil {
			return err
		}
		return s.MarkSynced(ctx, tx, workID, attemptID)
	})
	return stopped, err
}

// StopRefusedPR stops delivery and retires the recorded PR from stopped-work polling.
func (s *Store) StopRefusedPR(ctx context.Context, workID, prID int64, reason string) error {
	return s.Tx(ctx, func(tx *sql.Tx) error {
		reason += ". Check the GitHub merge queue and remove this PR if it is queued"
		stopped, err := s.stopWork(ctx, tx, workID, reason, "connector")
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE pull_request SET state = 'refused', updated_at = now() WHERE id = $1 AND work_item_id = $2`, prID, workID)
		if err != nil || stopped {
			return err
		}
		// An earlier stop may already have been announced before the source check.
		var issueID, stops int64
		if err := tx.QueryRowContext(ctx, `SELECT issue_id, stops FROM work_item WHERE id = $1`, workID).Scan(&issueID, &stops); err != nil {
			return err
		}
		return s.Enqueue(ctx, tx, OutboxComment, fmt.Sprintf("comment/refused-pr/%d/%d", prID, stops), 0, "",
			map[string]any{"issueId": issueID, "body": reason + "."})
	})
}

func (s *Store) stopWork(ctx context.Context, tx *sql.Tx, workID int64, reason, by string) (bool, error) {
	var issueID int64
	var key string
	var n int
	err := tx.QueryRowContext(ctx, `
		UPDATE work_item SET state = 'stopped', coder_hold_at = NULL, coder_history_id = NULL, coder_hold_polled_at = NULL, stopped_reason = $2, stopped_by = $3, stops = stops + 1,
			updated_at = now()
		WHERE id = $1 AND state <> 'stopped' AND (state <> 'done' OR EXISTS (
			SELECT 1 FROM outbox WHERE ((kind='assessment' AND payload->>'ChildID'=work_item.issue_id::text) OR (kind = 'activation' AND (
				payload->>'workId' = work_item.id::text OR
				payload->>'followupId' = work_item.issue_id::text OR
				payload#>>'{complete,activationChild}' = work_item.issue_id::text)))
			AND delivered_at IS NULL AND (abandoned_at IS NULL OR last_error = 'unknown kind ' || kind)))
		RETURNING issue_id, issue_key, stops`, workID, reason, by).Scan(&issueID, &key, &n)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// ResolveWorkItem and MarkIssued also lock the work item, so a new
	// admission cannot erase this stop and an old run cannot send past it.
	if _, err := tx.ExecContext(ctx, `
		UPDATE run SET stopped_reason = $2, updated_at = now()
		WHERE work_item_id = $1 AND stopped_reason IS NULL
			AND state IN ('claimed', 'waiting', 'dispatched', 'stale')`, workID, reason); err != nil {
		return false, err
	}
	// Poll the PR at once, so a queued PR is dequeued without waiting.
	if _, err := tx.ExecContext(ctx, `UPDATE pull_request SET polled_at = NULL, stopped_grace_since = now() WHERE work_item_id = $1`, workID); err != nil {
		return false, err
	}
	return true, s.Enqueue(ctx, tx, OutboxComment, fmt.Sprintf("comment/stopped/%d/%d", workID, n), 0, "",
		map[string]any{"issueId": issueID, "body": fmt.Sprintf(
			"The factory stopped delivering %s: %s. Its running turn is canceled. A new run on the issue resumes delivery.", key, reason)})
}

// IssueStop is what `connector cancel` stopped.
type IssueStop struct {
	WorkItem bool  // the issue's work item was live and is now stopped
	HeldRuns int64 // delegations not linked to a work item, stopped on their runs
}

// Any reports that the cancel stopped something.
func (s IssueStop) Any() bool { return s.WorkItem || s.HeldRuns > 0 }

// StopIssue is the operator's `connector cancel <issue>`. A live work item
// stops, and its stop counter fences each later delegation that admission
// has not linked yet. With no work item, or one already stopped or done, no
// counter moves, so the stop goes on each unlinked delegation's run, which
// ResolveWorkItem checks under the run's row lock (HOME-55).
func (s *Store) StopIssue(ctx context.Context, issueKey, reason, by string) (IssueStop, error) {
	var out IssueStop
	err := s.Tx(ctx, func(tx *sql.Tx) error {
		// Lock the work item before runs, in ResolveWorkItem's order.
		lookup := func() (int64, error) {
			var id int64
			err := tx.QueryRowContext(ctx, `SELECT id FROM work_item WHERE issue_key = $1 FOR UPDATE`, issueKey).Scan(&id)
			if errors.Is(err, sql.ErrNoRows) {
				return 0, nil
			}
			return id, err
		}
		id, err := lookup()
		if err != nil {
			return err
		}
		if id != 0 {
			if out.WorkItem, err = s.stopWork(ctx, tx, id, reason, by); err != nil || out.WorkItem {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `
			UPDATE run SET stopped_reason = $2, updated_at = now()
			WHERE issue_key = $1 AND work_item_id IS NULL AND origin = 'itsaplan'
				AND stopped_reason IS NULL AND state IN ('claimed', 'waiting', 'dispatched', 'stale')`, issueKey, reason)
		if err != nil {
			return err
		}
		if out.HeldRuns, err = res.RowsAffected(); err != nil || id != 0 {
			return err
		}
		// A run that resolved while this update waited for its row lock
		// committed a new work item. Stop that too.
		if id, err = lookup(); err != nil {
			return err
		}
		if id == 0 {
			// An undelegated activation issue has no work item yet. Its parent
			// owns provisioning and observation, so stop that work as well.
			err = tx.QueryRowContext(ctx, `SELECT work_item_id FROM activation_followup
				WHERE issue_key = $1`, issueKey).Scan(&id)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if id != 0 {
				out.WorkItem, err = s.stopWork(ctx, tx, id, reason, by)
				return err
			}
			if out.HeldRuns == 0 {
				return fmt.Errorf("no work item or held run for %s", issueKey)
			}
			return nil
		}
		out.WorkItem, err = s.stopWork(ctx, tx, id, reason, by)
		return err
	})
	return out, err
}

// RouteReviewRound switches the next turn to a fresh control session in the
// same transaction that records the round and its triggering review events.
// review_rounds counts every round, CI fixes included, so the review
// threshold counts only the rounds that were not CI fixes.
func (s *Store) RouteReviewRound(ctx context.Context, q Querier, id int64, control string, ciFix bool) error {
	_, err := q.ExecContext(ctx, `UPDATE work_item SET ci_fix_rounds=ci_fix_rounds+CASE WHEN $2 THEN 1 ELSE 0 END WHERE id=$1`, id, ciFix)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `UPDATE work_item SET escalated=true,kagent_agent=$2,session_id=NULL
 WHERE id=$1 AND (review_rounds - ci_fix_rounds >= 3 OR ci_fix_rounds >= 2)`, id, control)
	return err
}

// PriorCIFailureOnTree reports whether the previous round saw this tree and a
// required CI failure has already started a round on it for this PR.
func (s *Store) PriorCIFailureOnTree(ctx context.Context, workID, prID int64, tree, head string) (bool, error) {
	var repeated bool
	err := s.DB.QueryRowContext(ctx, `
 SELECT coalesce((SELECT round_head_tree = $3 FROM run
     WHERE work_item_id=$1 AND trigger IN ('review','split','rebase','recut')
     ORDER BY created_at DESC,id ASC LIMIT 1), false)
 AND EXISTS (SELECT FROM review_event ev JOIN run r ON r.id=ev.round_run_id
     WHERE ev.pull_request_id=$2 AND r.round_head_tree=$3 AND ev.commit_sha<>$4
       AND ev.failure_key<>''
       AND ev.disposition='acted')`, workID, prID, tree, head).Scan(&repeated)
	return repeated, err
}

// DeliveredCommitKeys returns the replay filter for this PR and tree.
func (s *Store) DeliveredCommitKeys(ctx context.Context, prID int64, tree string) (map[string]bool, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT k FROM review_event ev JOIN run r ON r.id=ev.round_run_id
	CROSS JOIN LATERAL unnest(string_to_array(ev.failure_key, '/')) AS keys(k)
	WHERE ev.pull_request_id=$1 AND r.round_head_tree=$2 AND ev.disposition='acted' AND k LIKE 'commit-%'`, prID, tree)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := map[string]bool{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys[key] = true
	}
	return keys, rows.Err()
}

// StartRound records a review round: a connector run in the work item's
// session, counted against its bound. The run waits until the work item and
// its agent key's concurrency let dispatch send it.
func (s *Store) StartRound(ctx context.Context, q Querier, w *WorkItem, prompt, head, tree string) (*Run, error) {
	return s.startRound(ctx, q, w, prompt, head, tree, "review")
}

// StartRebaseRound uses the separate rebase budget, preserving review rounds.
func (s *Store) StartRebaseRound(ctx context.Context, q Querier, w *WorkItem, prompt, head, tree string) (*Run, error) {
	return s.startRound(ctx, q, w, prompt, head, tree, "rebase")
}

// StartSplitRound uses the separate split budget, preserving review rounds.
func (s *Store) StartSplitRound(ctx context.Context, q Querier, w *WorkItem, prompt, head, tree string) (*Run, error) {
	return s.startRound(ctx, q, w, prompt, head, tree, "split")
}

// startRound gives each round a fresh engineering retry budget. The budget
// bounds consecutive infrastructure failures within one turn's work, not
// the work item's life: before this, two failures in early rounds left every
// later round with no retry, and a broker 503 or a lost session then idled
// the PR until a person posted a review to start a new round (2026-12-01).
func (s *Store) startRound(ctx context.Context, q Querier, w *WorkItem, prompt, head, tree, trigger string) (*Run, error) {
	res, err := q.ExecContext(ctx, `
		UPDATE work_item SET review_rounds = review_rounds + CASE WHEN $2 = 'review' THEN 1 ELSE 0 END,
			rebase_rounds = rebase_rounds + CASE WHEN $2 = 'rebase' THEN 1 ELSE 0 END,
			split_rounds = split_rounds + CASE WHEN $2 = 'split' THEN 1 ELSE 0 END,
			engineering_retries = 0, state = 'active', updated_at = now()
		WHERE id = $1 AND state = 'review'`, w.ID, trigger)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err == nil {
			err = ErrNotReview
		}
		return nil, err
	}
	return insertRound(ctx, q, w, prompt, head, tree, trigger, false)
}

// HeldForPerson matches a blocked work item that waits for a person: a coder
// hold or the review-round cap. Credential and quota blocks clear by
// themselves and do not match.
const HeldForPerson = `(state = 'blocked' AND (coder_hold_at IS NOT NULL OR coalesce(blocked_class, '') = 'round-cap'))`

// StartHoldRebaseRound starts a rebase-only round on a work item that waits
// for a person (HOME-1817). It spends the rebase budget and keeps the item
// blocked: the hold, its class and its watermark do not change. It waits
// while a hold rebase is open or an Arbiter ruling on the hold is pending,
// so the round cannot outlast the ruling's timeout.
func (s *Store) StartHoldRebaseRound(ctx context.Context, q Querier, w *WorkItem, prompt, head, tree string) (*Run, error) {
	res, err := q.ExecContext(ctx, `
		UPDATE work_item w SET rebase_rounds = rebase_rounds + 1, engineering_retries = 0, updated_at = now()
		WHERE id = $1 AND `+HeldForPerson+`
			AND NOT EXISTS (SELECT 1 FROM run r WHERE r.work_item_id = w.id AND r.hold_rebase AND r.state NOT IN ('closed', 'stale'))
			AND NOT EXISTS (SELECT 1 FROM hold_ruling h WHERE h.work_item_id = w.id AND h.hold_at = w.coder_hold_at AND h.decided_at IS NULL)`, w.ID)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err == nil {
			err = ErrNotReview
		}
		return nil, err
	}
	return insertRound(ctx, q, w, prompt, head, tree, "rebase", true)
}

// HoldRebaseOpen reports an unfinished rebase-only round on a held work item.
func (s *Store) HoldRebaseOpen(ctx context.Context, workID int64) (bool, error) {
	var open bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM run WHERE work_item_id = $1 AND hold_rebase
		AND state NOT IN ('closed', 'stale'))`, workID).Scan(&open)
	return open, err
}

// StartIdleRetry starts the one retry of a round that closed without a new
// commit. It spends no round budget and clears the session, so the retry
// opens a new session with the issue brief. The released session is then
// one the work item no longer records, and the session sweep deletes it.
func (s *Store) StartIdleRetry(ctx context.Context, q Querier, w *WorkItem, prompt, head, tree, trigger string) (*Run, error) {
	res, err := q.ExecContext(ctx, `
		UPDATE work_item SET session_id = NULL, engineering_retries = 0, state = 'active', updated_at = now()
		WHERE id = $1 AND state = 'review'`, w.ID)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err == nil {
			err = ErrNotReview
		}
		return nil, err
	}
	return insertRound(ctx, q, w, prompt, head, tree, trigger, false)
}

func insertRound(ctx context.Context, q Querier, w *WorkItem, prompt, head, tree, trigger string, holdRebase bool) (*Run, error) {
	return scanRun(q.QueryRowContext(ctx, `
		INSERT INTO run (id, origin, agent_key, work_item_id, issue_id, issue_key, trigger, prompt, system_prompt,
			attempt, state, seen_visible, provenance_required, round_head_sha, round_head_tree, hold_rebase)
		VALUES (nextval('connector_run_id'), 'connector', $1, $2, $3, $4, $7, $5, '', 1, 'waiting', true, true, nullif($6, ''), nullif($8, ''), $9)
		RETURNING `+runCols, w.AgentKey, w.ID, w.IssueID, w.IssueKey, prompt, head, trigger, tree, holdRebase))
}

// invariant: HOME-756-3
//
// StartRecut records a re-cut at the review cap (HOME-756) in one
// transaction: the close of the capped PR at head is journaled, the PR row
// stops being the work item's, all round counters return to zero and the
// session is cleared, so the re-cut run opens a fresh session.
func (s *Store) StartRecut(ctx context.Context, q Querier, w *WorkItem, pr *PullRequest, prompt, head, tree string) (*Run, error) {
	res, err := q.ExecContext(ctx, `
		UPDATE work_item SET session_id = NULL, review_rounds = 0, idle_unused_rounds = 0, rebase_rounds = 0, split_rounds = 0,
			ci_fix_rounds = 0, engineering_retries = 0, recuts = recuts + 1, recut_pr = $2, recut_head = $3,
			recut_closed = false, state = 'active', updated_at = now()
		WHERE id = $1 AND state = 'review'`, w.ID, pr.Number, head)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err == nil {
			err = ErrNotReview
		}
		return nil, err
	}
	if _, err := q.ExecContext(ctx, `UPDATE pull_request SET state = 'recut', updated_at = now() WHERE id = $1`, pr.ID); err != nil {
		return nil, err
	}
	return scanRun(q.QueryRowContext(ctx, `
		INSERT INTO run (id, origin, agent_key, work_item_id, issue_id, issue_key, trigger, prompt, system_prompt,
			attempt, state, seen_visible, provenance_required, round_head_sha, round_head_tree)
		VALUES (nextval('connector_run_id'), 'connector', $1, $2, $3, $4, 'recut', $5, '', 1, 'waiting', true, true, nullif($6, ''), nullif($7, ''))
		RETURNING `+runCols, w.AgentKey, w.ID, w.IssueID, w.IssueKey, prompt, head, tree))
}

// JournalCapClose records that the connector closes the capped PR at head
// when the work item's re-cuts are spent; delivery stops after it.
func (s *Store) JournalCapClose(ctx context.Context, q Querier, workID int64, number int, head string) error {
	_, err := q.ExecContext(ctx, `
		UPDATE work_item SET recut_pr = $2, recut_head = $3, recut_closed = false, updated_at = now()
		WHERE id = $1 AND state = 'review'`, workID, number, head)
	return err
}

// MarkRecutClosed records the journaled PR close as done.
func (s *Store) MarkRecutClosed(ctx context.Context, workID int64) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE work_item SET recut_closed = true, updated_at = now() WHERE id = $1`, workID)
	return err
}

// Round is a work item's latest review round: its run, state and the head it
// was asked to change.
type Round struct {
	Prompt  string
	RunID   int64
	State   string
	HeadSHA string
	Trigger string
}

// LastRound returns the work item's most recent review round, or nil.
// Round run IDs count down, so the order is by creation.
func (s *Store) LastRound(ctx context.Context, workID int64) (*Round, error) {
	r := &Round{}
	err := s.DB.QueryRowContext(ctx, `
		SELECT id, state, coalesce(round_head_sha, ''), trigger, prompt FROM run
		WHERE work_item_id = $1 AND origin = 'connector' AND trigger IN ('review', 'rebase', 'split')
		ORDER BY created_at DESC, id ASC LIMIT 1`, workID).Scan(&r.RunID, &r.State, &r.HeadSHA, &r.Trigger, &r.Prompt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return r, nil
}

// LatestTurn returns the work item's latest completed attempt and its run,
// or nils.
func (s *Store) LatestTurn(ctx context.Context, workID int64) (*Attempt, *Run, error) {
	a, err := scanAttempt(s.DB.QueryRowContext(ctx, `
		SELECT `+attemptCols+` FROM delivery_attempt
		WHERE id = (SELECT turn_attempt_id FROM work_item WHERE id = $1)`, workID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	r, err := s.GetRun(ctx, a.RunID)
	return a, r, err
}
