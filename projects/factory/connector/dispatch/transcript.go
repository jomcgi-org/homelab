package dispatch

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

const (
	maxDelta     = 12_000 // itsaplan DELTA_LIMIT
	maxIDLen     = 200
	maxBatch     = 200 // itsaplan events per batch
	maxOutput    = 10_000
	maxErrorText = 500
)

// Events renders complete history messages as AG-UI text events. Growing
// artifacts are reconciled separately through the durable transcript journal.
func Events(t *kagent.Task) []itsaplan.Event {
	var out []itsaplan.Event
	for _, m := range t.History {
		if m == nil || m.Role == "ROLE_USER" {
			continue
		}
		text := messageText(m)
		if text == "" {
			continue
		}
		id := clip(m.MessageID, maxIDLen)
		out = append(out, itsaplan.Event{Type: "TEXT_MESSAGE_START", MessageID: id, Role: "assistant"})
		out = appendContent(out, id, text)
		out = append(out, itsaplan.Event{Type: "TEXT_MESSAGE_END", MessageID: id})
	}
	return out
}

func appendContent(out []itsaplan.Event, id, text string) []itsaplan.Event {
	for len(text) > 0 {
		n := min(len(text), maxDelta)
		// Keep UTF-8 sequences whole.
		for n < len(text) && n > 0 && !utf8Start(text[n]) {
			n--
		}
		out = append(out, itsaplan.Event{Type: "TEXT_MESSAGE_CONTENT", MessageID: id, Delta: text[:n]})
		text = text[n:]
	}
	return out
}

// transcriptState freezes event boundaries across growing snapshots, lost
// acknowledgements and restarts. Artifact byte cursors advance in the same
// transaction as the events they produce, independently of delivery progress.
type transcriptState struct {
	SecretRead    bool             `json:"secretRead"`
	ArtifactText  bool             `json:"artifactText"`
	Events        []itsaplan.Event `json:"events"`
	HistoryEvents int              `json:"historyEvents"`
	Artifacts     []artifactCursor `json:"artifacts"`
}

type artifactCursor struct {
	ID     string `json:"id"`
	Bytes  int    `json:"bytes"`
	Hash   string `json:"hash"`
	Closed bool   `json:"closed"`
}

func artifactMessageID(taskID, artifactID string) string {
	// Hash the full identities; clipping long IDs can merge distinct artifacts.
	return fmt.Sprintf("artifact/%x", sha256.Sum256([]byte(taskID+"\x00"+artifactID)))
}

func textHash(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }

// Tool calls can arrive in a separate artifact from the prose of the same task.
var secretReadCommand = regexp.MustCompile(`(?i)\bkubectl\b[^;&|\n]*\bget\b[^;&|\n]*\bsecrets?\b|\bop\s+(read|item\s+get)\b|(^|[^\w.-])(env|printenv)($|[^\w.-])|\.env\b|/var/run/secrets\b`)

func readsSecrets(parts []kagent.Part) bool {
	for _, part := range parts {
		if part.Metadata[kagent.PartTypeKey] == kagent.PartToolCall {
			input, err := json.Marshal(part.Data)
			if err != nil || secretReadCommand.Match(input) {
				return true
			}
		}
	}
	return false
}

func (s *transcriptState) appendTask(t *kagent.Task) error {
	// History messages are complete and append-only. Retain the old rendering
	// for rollout compatibility with offsets acknowledged before journals existed.
	for _, message := range t.History {
		if message != nil && readsSecrets(message.Parts) {
			s.SecretRead = true
		}
	}
	for _, artifact := range t.Artifacts {
		if artifact != nil && readsSecrets(artifact.Parts) {
			s.SecretRead = true
		}
	}
	history := Events(t)
	if len(history) < s.HistoryEvents {
		return fmt.Errorf("task history shrank below the persisted transcript cursor")
	}
	s.Events = append(s.Events, history[s.HistoryEvents:]...)
	s.HistoryEvents = len(history)
	if !s.ArtifactText {
		return nil
	}
	// GetTask snapshots must retain every artifact whose text we have already
	// journaled. Missing artifacts are incomplete reads, including at completion.
	present := make(map[string]bool, len(t.Artifacts))
	for _, a := range t.Artifacts {
		if a != nil {
			present[a.ArtifactID] = true
		}
	}
	for _, cursor := range s.Artifacts {
		if !present[cursor.ID] {
			return fmt.Errorf("snapshot omitted persisted artifact %q", cursor.ID)
		}
	}
	for _, a := range t.Artifacts {
		if a == nil {
			continue
		}
		var b strings.Builder
		for _, p := range a.Parts {
			b.WriteString(p.Text)
		}
		text := b.String()
		var cursor *artifactCursor
		for i := range s.Artifacts {
			if s.Artifacts[i].ID == a.ArtifactID {
				cursor = &s.Artifacts[i]
				break
			}
		}
		if cursor == nil {
			if text == "" {
				continue
			}
			if a.ArtifactID == "" {
				return fmt.Errorf("text artifact has no stable identity")
			}
			s.Artifacts = append(s.Artifacts, artifactCursor{ID: a.ArtifactID, Hash: textHash("")})
			cursor = &s.Artifacts[len(s.Artifacts)-1]
			s.Events = append(s.Events, itsaplan.Event{
				Type: "TEXT_MESSAGE_START", MessageID: artifactMessageID(t.ID, cursor.ID), Role: "assistant",
			})
		}
		if len(text) < cursor.Bytes || textHash(text[:cursor.Bytes]) != cursor.Hash {
			return fmt.Errorf("artifact %q changed its persisted text prefix", a.ArtifactID)
		}
		if len(text) == cursor.Bytes {
			continue
		}
		if cursor.Closed {
			return fmt.Errorf("artifact %q grew after its transcript ended", a.ArtifactID)
		}
		s.Events = appendContent(s.Events, artifactMessageID(t.ID, cursor.ID), text[cursor.Bytes:])
		cursor.Bytes, cursor.Hash = len(text), textHash(text)
	}
	// GetTask does not expose artifact LastChunk. Only quiescence proves all
	// artifacts have finished; emit each END once and never between snapshots.
	if kagent.Quiescent(t.Status.State) {
		for i := range s.Artifacts {
			cursor := &s.Artifacts[i]
			if !cursor.Closed {
				s.Events = append(s.Events, itsaplan.Event{
					Type: "TEXT_MESSAGE_END", MessageID: artifactMessageID(t.ID, cursor.ID),
				})
				cursor.Closed = true
			}
		}
	}
	return nil
}

// prepareEvents persists new events before the first HTTP call, including the
// task's base offset even if the first batch's acknowledgement is lost.
func (e *Engine) prepareEvents(ctx context.Context, r *store.Run, t *kagent.Task, base int) ([]itsaplan.Event, int, error) {
	var state transcriptState
	err := e.w.Tx(ctx, func(tx *sql.Tx) error {
		var attempt int
		if err := tx.QueryRowContext(ctx, `SELECT attempt FROM run WHERE id = $1 FOR UPDATE`, r.ID).Scan(&attempt); err != nil {
			return err
		}
		if attempt != r.Attempt {
			return fmt.Errorf("run attempt changed before recording transcript")
		}
		journal, err := e.st.GetTranscript(ctx, tx, r.ID, r.Attempt, t.ID)
		if err != nil {
			return err
		}
		fresh := journal == nil
		if fresh {
			journal = &store.Transcript{Base: base}
		} else if err := json.Unmarshal(journal.State, &state); err != nil {
			return fmt.Errorf("decode transcript: %w", err)
		}
		base = journal.Base
		// Admission is sticky per task. A rollback to a release with admission
		// off must reconcile existing artifact journals, including
		// unacknowledged events, even though it admits no artifact text on
		// other tasks.
		admitted := state.ArtifactText
		state.ArtifactText = admitted || e.cfg.ArtifactTranscripts || len(state.Artifacts) > 0
		previous := len(state.Events)
		previousSecretRead := state.SecretRead
		if err := state.appendTask(t); err != nil {
			return err
		}
		if !fresh && len(state.Events) == previous && admitted == state.ArtifactText && previousSecretRead == state.SecretRead {
			return nil
		}
		journal.State, err = json.Marshal(state)
		if err != nil {
			return err
		}
		return e.st.SaveTranscript(ctx, tx, r.ID, r.Attempt, t.ID, journal)
	})
	return state.Events, base, err
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

// itsaplanText replaces NUL with the Unicode replacement character. itsaplan's
// trace events and our result outbox use JSONB, which cannot represent U+0000.
// Apply this at delivery, after chunking, so legacy history offsets stay exact.
// Replacing one code point with one code point preserves itsaplan's DELTA_LIMIT
// (UTF-16 units), although the UTF-8 byte count can grow. Journals keep raw text.
func itsaplanText(text string) string { return strings.ReplaceAll(text, "\x00", "\uFFFD") }

func messageText(m *kagent.Message) string {
	var b strings.Builder
	for _, p := range m.Parts {
		if p.Text == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(p.Text)
	}
	return b.String()
}

// Output is the turn's final answer: the status message, else the last agent
// message, else the last text run of the artifacts.
func Output(t *kagent.Task) string {
	return clip(itsaplanText(taskAnswer(t)), maxOutput)
}

// thoughtKey marks a text part that summarizes the model's reasoning
// (kagent go/api/a2a/metadata.go, ThoughtMetadataKey).
const thoughtKey = "kagent.dev/a2a/thought"

// artifactText is the text of an artifact that holds no tool activity: its
// text parts, less thought parts, are the deltas of one run of model text.
func artifactText(a *kagent.Artifact) string {
	if a == nil {
		return ""
	}
	var b strings.Builder
	for _, p := range a.Parts {
		switch kind, _ := p.Metadata[kagent.PartTypeKey].(string); kind {
		case kagent.PartToolCall, kagent.PartToolResponse:
			return ""
		}
		if thought, _ := p.Metadata[thoughtKey].(bool); thought {
			continue
		}
		b.WriteString(p.Text)
	}
	return b.String()
}

// taskAnswer is the turn's final message: the status message, else the last
// agent message, else the last non-empty text artifact without tool activity.
// kagent's Codex and Claude harnesses keep multi-step text in separate
// artifacts between tool calls, so concatenating all artifacts mixes
// intermediate narration into structured answers.
func taskAnswer(t *kagent.Task) string {
	if t.Status.Message != nil {
		if s := messageText(t.Status.Message); s != "" {
			return s
		}
	}
	for i := len(t.History) - 1; i >= 0; i-- {
		if m := t.History[i]; m != nil && m.Role != "ROLE_USER" {
			if s := messageText(m); s != "" {
				return s
			}
		}
	}
	for i := len(t.Artifacts) - 1; i >= 0; i-- {
		if s := artifactText(t.Artifacts[i]); strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// StatusText is the task's status message text, for error classification.
func StatusText(t *kagent.Task) string {
	if t.Status.Message == nil {
		return ""
	}
	return messageText(t.Status.Message)
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8Start(s[n]) {
		n--
	}
	return s[:n]
}

// replayStoryboardTask classifies one previously published journal per tick.
// Rotate failed reads behind the remaining tasks and leave their prose withheld.
func (e *Engine) replayStoryboardTask(ctx context.Context) error {
	var run int64
	var attempt int
	var id string
	var ref kagent.AgentRef
	err := e.w.Tx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `UPDATE storyboard_transcript_replay SET tried_at = now()
 WHERE (run_id, attempt, task_id) = (SELECT run_id, attempt, task_id
 FROM storyboard_transcript_replay WHERE tried_at < now() - interval '1 minute'
 ORDER BY tried_at, run_id, attempt, task_id LIMIT 1)
 RETURNING run_id, attempt, task_id, kagent_namespace, kagent_agent`).Scan(&run, &attempt, &id, &ref.Namespace, &ref.Name)
	})
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	task, err := e.tasks.GetTask(ctx, ref, id)
	unavailable := errors.Is(err, kagent.ErrTaskNotFound) || errors.Is(err, kagent.ErrResponseTooLarge)
	if err != nil && !unavailable {
		return err
	}
	if !unavailable && (task == nil || task.ID != id || task.Status.State != kagent.StateCompleted) {
		return fmt.Errorf("incomplete storyboard replay task")
	}
	return e.w.Tx(ctx, func(tx *sql.Tx) error {
		journal, err := e.st.GetTranscript(ctx, tx, run, attempt, id)
		if err != nil {
			return err
		}
		if journal != nil {
			var state transcriptState
			if err = json.Unmarshal(journal.State, &state); err != nil {
				return err
			}
			// Reconcile against the recorded event and artifact cursors before
			// accepting a clean result. Keep the original journal and offsets.
			if unavailable || state.appendTask(task) != nil {
				state.SecretRead = true
			}
			var fields map[string]json.RawMessage
			if err = json.Unmarshal(journal.State, &fields); err != nil {
				return err
			}
			fields["secretRead"] = json.RawMessage(strconv.FormatBool(state.SecretRead))
			journal.State, err = json.Marshal(fields)
			if err != nil {
				return err
			}
			if err = e.st.SaveTranscript(ctx, tx, run, attempt, id, journal); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM storyboard_transcript_replay WHERE run_id=$1 AND attempt=$2 AND task_id=$3`, run, attempt, id)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `CALL public.install_storyboard_secret_filter()`)
		return err
	})
}
