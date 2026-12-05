package dispatch

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/discord/archive"
	"github.com/lib/pq"
)

// Joe's triage decisions (HOME-386, Joe's decisions of 2026-11-30).
// bosun-requests inserts a joe_decision row when Joe, in his own Discord
// turn, sets a priority, pins a rank, defers, cancels or notes an open HOME
// issue. The row's Discord IDs are only a claim: the bosun-requests login
// may insert any row. Before it writes as joesessions, this phase checks the
// row against the bridge's message archive (JoeMessages), through a login
// whose row security shows only messages Joe wrote. First, the bridge posts
// the exact proposal (archive.ProposalText: decision, issue, action, value)
// as a reply to the row's source message and adds ✅ itself; Joe's own ✅
// on it, which the bridge records, confirms the row. An unconfirmed row is
// refused after joeConfirmWait (HOME-963). Then, before the first write,
// the source message must still be Joe's, in the claimed server and
// channel, sent at most joeTurnWindow before the row and not deleted; its
// current words are the only rationale that itsaplan and triage see. A
// note is different: its proposal holds the exact note text, and the
// connector posts that confirmed text and never reads the source again.
//
// The write is the field change (priority, start date or the Canceled
// column), then a comment. Each step is recorded, so a retry after a
// partial success skips the field and posts the comment once. An issue In
// Progress, or with a running coder attempt, is refused: Joe stops the run
// first. There is no lock: triage sees the latest decision per issue and
// field (triageSnapshot), and may go against a priority or a pin only by
// naming the decision (recordTriageActions).
//
//	pending --message not archived, or no ✅ yet--> pending (checked again)
//	pending --claim fails the archive check, or no ✅ in time--> refused
//	pending --closed, In Progress or not found--> refused
//	pending --field, then comment, as joesessions--> done
//	pending --joeDecisionTries failed writes--> failed
//
// Errors back off per row (joeDecisionBackoff); only a failed write counts
// toward joeDecisionTries, so an itsaplan or archive outage fails nothing.
const (
	joeDecisionBatch = 10
	joeDecisionTries = 5
	// joeDecisionLatest bounds the decisions one triage snapshot carries.
	joeDecisionLatest = 300
	// joeRationaleBytes bounds one rationale in a triage snapshot.
	joeRationaleBytes = 300
	// joeTurnWindow is how long after Joe's message the row may be added.
	joeTurnWindow = 30 * time.Minute
	// joeArchiveWait is how long a row waits for its message to be archived.
	joeArchiveWait = 30 * time.Minute
	// joeConfirmWait is how long a row waits for Joe's ✅: the proposal
	// window, plus time for the bridge to post the proposal.
	joeConfirmWait = archive.ProposalWindow + time.Hour
	// joeWordsMax bounds Joe's words kept from one message.
	joeWordsMax = 2000
)

// joeDecisionBackoff is the wait before a row's next try after its nth
// error: 30 s, doubling, at most an hour.
func joeDecisionBackoff(n int) time.Duration {
	return min(30*time.Second<<min(max(n-1, 0), 7), time.Hour)
}

// JoeWriter writes to itsaplan as joesessions; itsaplan.Sessions implements
// it. A nil patch or an empty comment skips that part.
type JoeWriter interface {
	WriteIssue(ctx context.Context, project string, issueID int64, patch *itsaplan.IssueUpdate, comment string) error
}

// JoeMessage is one Discord message Joe wrote, as the bridge archived it.
type JoeMessage struct {
	ID, Guild, Channel, Author, Content string
	SentAt                              time.Time
	Deleted                             bool
}

// ErrNoJoeMessage is a message the archive does not show as Joe's: not
// archived yet, not Joe's, or not there.
var ErrNoJoeMessage = errors.New("dispatch: no such message by Joe in the archive")

// JoeMessages reads Joe's own messages; ArchiveMessages implements it.
type JoeMessages interface {
	JoeMessage(ctx context.Context, id string) (*JoeMessage, error)
	// JoeProposal returns a decision's posted proposal and Joe's ✅, or
	// archive.ErrNoProposal.
	JoeProposal(ctx context.Context, decisionID int64) (*archive.Proposal, error)
}

// joeWriteError is a failed itsaplan write; only these count as attempts.
type joeWriteError struct{ err error }

func (w joeWriteError) Error() string { return "write as joesessions: " + w.err.Error() }
func (w joeWriteError) Unwrap() error { return w.err }

type joeDecision struct {
	ID                                         int64
	Key, Field, Value, Rationale               string
	Guild, Channel, Message, Author            string
	Old, Words                                 sql.NullString
	IssueID                                    sql.NullInt64
	NoteQuoteVerified, Confirmed, FieldWritten bool
	// Fresh: the message may still reach the archive; Live: Joe may
	// still confirm.
	Fresh, Live bool
	Retries     int
}

func (e *Engine) stepJoeDecisions(ctx context.Context) error {
	if e.JoeSessions == nil || e.JoeMessages == nil {
		return nil
	}
	now := e.cfg.Now()
	var due []joeDecision
	err := e.w.Tx(ctx, func(tx *sql.Tx) error {
		due = nil
		if _, err := tx.ExecContext(ctx, `UPDATE joe_decision SET state='failed',refusal='The itsaplan write kept failing.' WHERE state='pending' AND attempts>=$1`, joeDecisionTries); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT d.id,d.issue_key,d.field,d.new_value,d.rationale,d.guild_id,d.channel_id,d.message_id,d.author_id,
 d.old_value,d.joe_words,coalesce(d.issue_id,(SELECT issue_id FROM triage_index WHERE issue_key=d.issue_key)),
 d.note_quote_verified,d.confirmed_at IS NOT NULL,d.field_written_at IS NOT NULL,
 d.created_at>now()-$3*interval '1 second',d.created_at>now()-$4*interval '1 second',d.retries
 FROM joe_decision d WHERE d.state='pending' AND (d.next_attempt_at IS NULL OR d.next_attempt_at<=$2)
 ORDER BY d.next_attempt_at NULLS FIRST,d.id LIMIT $1`,
			joeDecisionBatch, now, int64(joeArchiveWait/time.Second), int64(joeConfirmWait/time.Second))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var d joeDecision
			if err := rows.Scan(&d.ID, &d.Key, &d.Field, &d.Value, &d.Rationale, &d.Guild, &d.Channel, &d.Message, &d.Author,
				&d.Old, &d.Words, &d.IssueID, &d.NoteQuoteVerified, &d.Confirmed, &d.FieldWritten, &d.Fresh, &d.Live, &d.Retries); err != nil {
				return err
			}
			due = append(due, d)
		}
		return rows.Err()
	})
	if err != nil || len(due) == 0 {
		return err
	}
	var project *itsaplan.Project
	var board map[string]int64
	var errs []error
	for _, d := range due {
		state, refusal, err := e.verifyJoeDecision(ctx, &d)
		if err == nil && state == "" && project == nil {
			if err = e.guard(ctx); err == nil {
				if project, err = e.its.GetProject(ctx, triageProject); err != nil {
					e.countRefusal(roleCoordinator, "joe_decision_project", err)
				}
			}
		}
		old := ""
		if err == nil && state == "" {
			state, refusal, old, err = e.applyJoeDecision(ctx, project, d, &board)
		}
		if err != nil {
			if fatal(err) {
				return err
			}
			// The decision stays pending; only a failed write counts toward
			// its attempts.
			var write joeWriteError
			counted := errors.As(err, &write)
			e.countRefusal(roleCoordinator, "joe_decision", err)
			errs = append(errs, fmt.Errorf("joe decision %d: %w", d.ID, err))
			if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `UPDATE joe_decision SET retries=retries+1,attempts=attempts+$2,next_attempt_at=$3 WHERE id=$1 AND state='pending'`,
					d.ID, map[bool]int{true: 1}[counted], now.Add(joeDecisionBackoff(d.Retries+1)))
				return err
			}); err != nil {
				return err
			}
			continue
		}
		if state == "wait" {
			if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `UPDATE joe_decision SET next_attempt_at=$2 WHERE id=$1 AND state='pending'`, d.ID, now.Add(time.Minute))
				return err
			}); err != nil {
				return err
			}
			continue
		}
		if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, `UPDATE joe_decision SET state=$2,refusal=nullif($3,''),old_value=coalesce(old_value,nullif($4,'')),
 applied_at=CASE WHEN $2='done' THEN $5::timestamptz END WHERE id=$1 AND state='pending'`, d.ID, state, refusal, old, now)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 1 && state == "done" && d.Field == "rank" {
				return applyPins(ctx, tx, nil)
			}
			return nil
		}); err != nil {
			return err
		}
		e.log.InfoContext(ctx, "joe decision", "id", d.ID, "target", d.Key, "field", d.Field, "state", state)
	}
	return errors.Join(errs...)
}

// verifyJoeDecision checks a row against the archive. First Joe's ✅ on the
// bot's proposal for exactly this decision, as a reply to the row's source
// message (checked once). Then, until the field is written, Joe's source
// message again: he wrote it in the claimed place and turn and has not
// deleted it, and its current words are the rationale. It returns "" to go
// on, "wait" while the confirmation or the message may still come, or
// "refused".
func (e *Engine) verifyJoeDecision(ctx context.Context, d *joeDecision) (string, string, error) {
	if !d.Confirmed {
		if err := e.leaseJoeLookup(ctx, d); err != nil {
			return "", "", err
		}
		p, err := e.JoeMessages.JoeProposal(ctx, d.ID)
		if errors.Is(err, archive.ErrNoProposal) || err == nil && p.ConfirmedBy == "" {
			if d.Live {
				return "wait", "", nil
			}
			return "refused", fmt.Sprintf("Joe did not confirm decision %d with ✅ within %d hours.", d.ID, int(archive.ProposalWindow/time.Hour)), nil
		}
		if err != nil {
			return "", "", err
		}
		switch {
		case p.Text != archive.ProposalText(d.ID, d.Key, d.Field, d.Value) || p.GuildID != d.Guild || p.ChannelID != d.Channel ||
			p.SourceID != d.Message:
			return "refused", "The confirmed proposal does not match this decision.", nil
		case p.PostedAt.IsZero() || p.ConfirmedAt.Before(p.PostedAt) || !p.ConfirmedAt.Before(p.PostedAt.Add(archive.ProposalWindow)):
			return "refused", "The confirmation is outside the proposal window.", nil
		case p.ConfirmedBy != d.Author:
			return "refused", "The ✅ on the proposal is not Joe's.", nil
		}
		if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE joe_decision SET confirmed_at=$2,proposal_message_id=$3 WHERE id=$1 AND state='pending'`, d.ID, p.ConfirmedAt, p.MessageID)
			return err
		}); err != nil {
			return "", "", err
		}
		d.Confirmed = true
	}
	if d.Field == "note" {
		// The text Joe confirmed is the note; source edits change nothing.
		// The source must still be Joe's turn in the claimed place.
		if !d.NoteQuoteVerified {
			if err := e.leaseJoeLookup(ctx, d); err != nil {
				return "", "", err
			}
			state, reason, words, err := e.checkJoeMessage(ctx, d)
			if state != "" || err != nil {
				return state, reason, err
			}
			if !strings.Contains(words, d.Value) {
				return "refused", "The confirmed note is not a quote from Joe’s message.", nil
			}
			if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `UPDATE joe_decision SET joe_words=new_value,note_quote_verified=true,verified_at=$2 WHERE id=$1 AND state='pending'`, d.ID, e.cfg.Now())
				return err
			}); err != nil {
				return "", "", err
			}
			d.NoteQuoteVerified = true
		}
		d.Words = sql.NullString{String: d.Value, Valid: true}
		return "", "", nil
	}
	if d.FieldWritten {
		return "", "", nil
	}
	if err := e.leaseJoeLookup(ctx, d); err != nil {
		return "", "", err
	}
	return e.verifyJoeMessage(ctx, d)
}

// leaseJoeLookup records an archive lookup before it runs, under the
// writer's epoch: an interrupted lookup waits out a backoff, and a
// connector that lost the epoch reads nothing.
func (e *Engine) leaseJoeLookup(ctx context.Context, d *joeDecision) error {
	if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE joe_decision SET next_attempt_at=$2 WHERE id=$1 AND state='pending'`,
			d.ID, e.cfg.Now().Add(joeDecisionBackoff(d.Retries+1)))
		return err
	}); err != nil {
		return err
	}
	return e.guard(ctx)
}

// verifyJoeMessage checks that Joe wrote the row's Discord message in the
// claimed place and turn and has not deleted it, and keeps its current
// words.
func (e *Engine) verifyJoeMessage(ctx context.Context, d *joeDecision) (string, string, error) {
	state, reason, words, err := e.checkJoeMessage(ctx, d)
	if state != "" || err != nil {
		return state, reason, err
	}
	if utf8.RuneCountInString(words) > joeWordsMax {
		words = string([]rune(words)[:joeWordsMax])
	}
	if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE joe_decision SET joe_words=$2,verified_at=$3 WHERE id=$1 AND state='pending' AND field_written_at IS NULL`, d.ID, words, e.cfg.Now())
		return err
	}); err != nil {
		return "", "", err
	}
	d.Words = sql.NullString{String: words, Valid: true}
	return "", "", nil
}

// checkJoeMessage reads the row's Discord message from Joe's archive and
// returns its text, or the state and reason when it is not Joe's turn in
// the claimed place: missing, moved, deleted or outside the window.
func (e *Engine) checkJoeMessage(ctx context.Context, d *joeDecision) (string, string, string, error) {
	m, err := e.JoeMessages.JoeMessage(ctx, d.Message)
	if errors.Is(err, ErrNoJoeMessage) {
		if d.Fresh {
			return "wait", "", "", nil
		}
		return "refused", "Discord message " + d.Message + " is not one Joe wrote, so the decision is not his.", "", nil
	}
	if err != nil {
		return "", "", "", err
	}
	var created time.Time
	if err := e.st.DB.QueryRowContext(ctx, `SELECT created_at FROM joe_decision WHERE id=$1`, d.ID).Scan(&created); err != nil {
		return "", "", "", err
	}
	switch {
	case m.ID != d.Message || m.Author != d.Author || m.Guild != d.Guild || m.Channel != d.Channel:
		return "refused", "Discord message " + d.Message + " is not Joe's message in the claimed server and channel.", "", nil
	case m.Deleted:
		return "refused", "Joe deleted Discord message " + d.Message + ".", "", nil
	case m.SentAt.After(created.Add(time.Minute)) || created.Sub(m.SentAt) > joeTurnWindow:
		return "refused", "Discord message " + d.Message + " is not the turn that made this decision.", "", nil
	}
	return "", "", m.Content, nil
}

// applyJoeDecision reads the issue again and writes one decision: the field
// once, then the comment unless the issue already has it. It returns the
// final state, the refusal shown to Joe and the old value.
func (e *Engine) applyJoeDecision(ctx context.Context, project *itsaplan.Project, d joeDecision, board *map[string]int64) (string, string, string, error) {
	id := d.IssueID.Int64
	if !d.IssueID.Valid {
		// An issue created since the last triage snapshot is not indexed.
		if *board == nil {
			if err := e.guard(ctx); err != nil {
				return "", "", "", err
			}
			issues, err := e.its.ProjectIssues(ctx, triageProject)
			if err != nil {
				return "", "", "", err
			}
			*board = map[string]int64{}
			for _, i := range issues {
				(*board)[i.Identifier] = i.ID
			}
		}
		if id = (*board)[d.Key]; id == 0 {
			return "refused", d.Key + " is not an open HOME issue.", "", nil
		}
	}
	old := d.Old.String
	if !d.FieldWritten {
		var patch *itsaplan.IssueUpdate
		var refusal string
		var err error
		old, patch, refusal, err = e.joeDecisionPatch(ctx, project, d, id)
		if err != nil || refusal != "" {
			return map[bool]string{true: "refused"}[refusal != ""], refusal, "", err
		}
		// Keep the old value and the issue before the first write, so a
		// retry reports the value Joe changed, even after the issue closes.
		if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE joe_decision SET old_value=coalesce(old_value,nullif($2,'')),issue_id=$3 WHERE id=$1`, d.ID, old, id)
			return err
		}); err != nil {
			return "", "", "", err
		}
		if d.Old.Valid {
			old = d.Old.String
		}
		if patch != nil {
			if err := e.guard(ctx); err != nil {
				return "", "", "", err
			}
			if err := e.JoeSessions.WriteIssue(ctx, triageProject, id, patch, ""); err != nil {
				return "", "", "", joeWriteError{err}
			}
		}
		if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE joe_decision SET field_written_at=$2 WHERE id=$1`, d.ID, e.cfg.Now())
			return err
		}); err != nil {
			return "", "", "", err
		}
	}
	// A comment posted before a lost response is not posted again.
	body := joeDecisionComment(d, old)
	posted, err := e.its.HasComment(ctx, id, body, func(int) error { return e.guard(ctx) })
	if err != nil {
		return "", "", "", err
	}
	if !posted {
		if err := e.guard(ctx); err != nil {
			return "", "", "", err
		}
		if err := e.JoeSessions.WriteIssue(ctx, triageProject, id, nil, body); err != nil {
			return "", "", "", joeWriteError{err}
		}
	}
	return "done", "", old, nil
}

// joeDecisionPatch reads the issue and returns the old value and the patch
// (nil when the issue already has the value), or a refusal.
func (e *Engine) joeDecisionPatch(ctx context.Context, project *itsaplan.Project, d joeDecision, id int64) (string, *itsaplan.IssueUpdate, string, error) {
	if err := e.guard(ctx); err != nil {
		return "", nil, "", err
	}
	is, err := e.its.GetIssue(ctx, id)
	if errors.Is(err, itsaplan.ErrNotFound) {
		return "", nil, d.Key + " is not an open HOME issue.", nil
	}
	if err != nil {
		return "", nil, "", err
	}
	var column itsaplan.Column
	var canceled int64
	for _, c := range project.Columns {
		if c.ID == is.ColumnID {
			column = c
		}
		if c.StateType == "canceled" && canceled == 0 {
			canceled = c.ID
		}
	}
	// A cancel whose field write landed before the record of it was lost
	// finds the issue Canceled: only its comment is left to post.
	if d.Field == "cancel" && d.Old.Valid && column.StateType == "canceled" && is.Identifier == d.Key {
		return d.Old.String, nil, "", nil
	}
	switch {
	case is.Identifier != d.Key:
		return "", nil, d.Key + " is not an open HOME issue.", nil
	case is.ArchivedAt != nil || (column.StateType != "backlog" && column.StateType != "unstarted" && column.StateType != "started"):
		return "", nil, d.Key + " is closed.", nil
	case column.StateType == "started":
		return "", nil, d.Key + " is In Progress: stop the run first.", nil
	}
	var running bool
	if err := e.st.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM run WHERE issue_id=$1 AND state IN ('dispatched','finishing'))`, id).Scan(&running); err != nil {
		return "", nil, "", err
	}
	if running {
		return "", nil, d.Key + " has a running coder run: stop the run first.", nil
	}
	var old string
	var patch *itsaplan.IssueUpdate
	switch d.Field {
	case "priority":
		old = "none"
		if is.Priority != nil && *is.Priority != "" {
			old = *is.Priority
		}
		if old != d.Value {
			v := d.Value
			patch = &itsaplan.IssueUpdate{Priority: &v}
		}
	case "defer":
		old = "none"
		if is.StartDate != "" {
			old = is.StartDate
		}
		if is.StartDate != d.Value {
			v := d.Value
			patch = &itsaplan.IssueUpdate{StartDate: &v}
		}
	case "cancel":
		if canceled == 0 {
			return "", nil, "HOME has no Canceled column.", nil
		}
		old = column.Name
		patch = &itsaplan.IssueUpdate{ColumnID: &canceled}
	case "rank":
		old = "unranked"
		var rank sql.NullInt64
		err := e.st.DB.QueryRowContext(ctx, `SELECT rank FROM triage_index WHERE issue_key=$1`, d.Key).Scan(&rank)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", nil, "", err
		}
		if rank.Valid {
			old = strconv.FormatInt(rank.Int64, 10)
		}
	}
	return old, patch, "", nil
}

// joeDecisionComment is the decision comment. Its heading is fixed text.
// Joe's words are quoted from the Discord message the connector checked.
// No model text reaches it: Bosun's summary and note stay in joe_decision.
// Every quoted line has no control or format characters. The text depends only on the
// stored row, so a retry finds a comment already posted.
func joeDecisionComment(d joeDecision, old string) string {
	quote := func(s string) string {
		var lines []string
		for _, l := range strings.Split(s, "\n") {
			l = strings.Map(func(r rune) rune {
				if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
					return ' '
				}
				return r
			}, l)
			lines = append(lines, "> "+strings.TrimSpace(l))
		}
		return strings.Join(lines, "\n")
	}
	var b strings.Builder
	switch d.Field {
	case "note":
		b.WriteString("Joe's decision (note).")
	case "cancel":
		fmt.Fprintf(&b, "Joe's decision (cancel): %s → Canceled.", old)
	default:
		fmt.Fprintf(&b, "Joe's decision (%s): %s → %s.", d.Field, old, d.Value)
	}
	if d.Field == "note" {
		fmt.Fprintf(&b, "\n\nThe note Joe confirmed with ✅ on the proposal that replies to Discord message %s:\n\n%s", d.Message, quote(d.Words.String))
	} else {
		fmt.Fprintf(&b, "\n\nJoe's words, from Discord message %s (the connector checked that Joe wrote it):\n\n%s", d.Message, quote(d.Words.String))
	}
	fmt.Fprintf(&b, "\n\nApplied by the factory connector for joe_decision %d (HOME-386).", d.ID)
	return b.String()
}

// joeDecisionRow is Joe's latest done decision on one open issue and field,
// as a triage snapshot carries it. Rationale is Joe's words from the
// Discord message the connector checked, not Bosun's summary.
type joeDecisionRow struct {
	ID        int64  `json:"id"`
	Key       string `json:"key"`
	Field     string `json:"field"`
	Value     string `json:"value"`
	Rationale string `json:"rationale"`
	AgeHours  int    `json:"ageHours"`
}

// latestJoeDecisions reads Joe's latest done decision per open issue and
// field, newest first. Cancel closes the issue, so it never shows.
func (e *Engine) latestJoeDecisions(ctx context.Context) ([]joeDecisionRow, error) {
	rows, err := e.st.DB.QueryContext(ctx, `SELECT id,issue_key,field,new_value,coalesce(joe_words,''),applied_at FROM (
 SELECT DISTINCT ON (d.issue_key,d.field) d.* FROM joe_decision d JOIN triage_index i ON i.issue_key=d.issue_key AND i.status NOT IN ('Canceled','Archived Backlog')
 WHERE d.state='done' AND d.field<>'cancel' ORDER BY d.issue_key,d.field,d.id DESC) l ORDER BY id DESC LIMIT $1`, joeDecisionLatest)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	now := e.cfg.Now()
	out := []joeDecisionRow{}
	for rows.Next() {
		var r joeDecisionRow
		var at time.Time
		if err := rows.Scan(&r.ID, &r.Key, &r.Field, &r.Value, &r.Rationale, &at); err != nil {
			return nil, err
		}
		// A note's words are the note text Joe confirmed.
		r.Rationale = clip(r.Rationale, joeRationaleBytes)
		if r.Field == "note" {
			r.Value = r.Rationale
		}
		r.AgeHours = max(int(now.Sub(at)/time.Hour), 0)
		out = append(out, r)
	}
	return out, rows.Err()
}

type rankPin struct {
	ID         int64
	Key, Value string
}

// applyPins places each open issue Joe pinned at its pin: "top", "bottom"
// or a 1-based position. A pin whose ID is in skip was overridden by the
// ranking just stored, with an answer to Joe's rationale.
func applyPins(ctx context.Context, tx *sql.Tx, skip map[int64]bool) error {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT ON (d.issue_key) d.id,d.issue_key,d.new_value FROM joe_decision d
 JOIN triage_index i ON i.issue_key=d.issue_key AND i.status NOT IN ('Canceled','Archived Backlog') WHERE d.state='done' AND d.field='rank' ORDER BY d.issue_key,d.id DESC`)
	if err != nil {
		return err
	}
	var pins []rankPin
	for rows.Next() {
		var p rankPin
		if err := rows.Scan(&p.ID, &p.Key, &p.Value); err != nil {
			rows.Close()
			return err
		}
		if !skip[p.ID] {
			pins = append(pins, p)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(pins) == 0 {
		return err
	}
	rows, err = tx.QueryContext(ctx, `SELECT issue_key FROM triage_index WHERE rank IS NOT NULL ORDER BY rank,issue_id`)
	if err != nil {
		return err
	}
	var order []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			rows.Close()
			return err
		}
		order = append(order, k)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE triage_index SET rank=NULL`); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE triage_index SET rank=o.n FROM unnest($1::text[]) WITH ORDINALITY o(k,n) WHERE issue_key=o.k`, pq.Array(pinOrder(order, pins)))
	return err
}

// pinOrder moves each pinned key out of order, then inserts the position
// pins in ascending position, the top pins oldest first (so the newest ends
// first) and the bottom pins oldest first (so the newest ends last).
func pinOrder(order []string, pins []rankPin) []string {
	var top, at, bottom []rankPin
	for _, p := range pins {
		switch p.Value {
		case "top":
			top = append(top, p)
		case "bottom":
			bottom = append(bottom, p)
		default:
			if n, err := strconv.Atoi(p.Value); err == nil && n >= 1 {
				at = append(at, p)
			}
		}
	}
	pinned := map[string]bool{}
	for _, list := range [][]rankPin{top, at, bottom} {
		for _, p := range list {
			pinned[p.Key] = true
		}
	}
	out := slices.DeleteFunc(slices.Clone(order), func(k string) bool { return pinned[k] })
	byID := func(a, b rankPin) int { return cmp.Compare(a.ID, b.ID) }
	slices.SortFunc(top, byID)
	slices.SortFunc(bottom, byID)
	slices.SortFunc(at, func(a, b rankPin) int {
		na, _ := strconv.Atoi(a.Value)
		nb, _ := strconv.Atoi(b.Value)
		if na != nb {
			return cmp.Compare(na, nb)
		}
		return byID(a, b)
	})
	for _, p := range at {
		n, _ := strconv.Atoi(p.Value)
		out = slices.Insert(out, min(n-1, len(out)), p.Key)
	}
	for _, p := range top {
		out = slices.Insert(out, 0, p.Key)
	}
	for _, p := range bottom {
		out = append(out, p.Key)
	}
	return out
}
