package dispatch_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/dispatch"
	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/connector/planner"
	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

// fakeJoe stands in for itsaplan.Sessions: it applies the patch to the fake
// board and posts the comment there, so HasComment finds it.
type fakeJoe struct {
	mu       sync.Mutex
	its      *fakeItsaplan
	comments map[int64][]string
	fail     int
	// failComment fails the next comment; loseComment posts it, then fails.
	failComment, loseComment bool
}

func (f *fakeJoe) WriteIssue(ctx context.Context, project string, id int64, patch *itsaplan.IssueUpdate, comment string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if project != "HOME" {
		return fmt.Errorf("project %s", project)
	}
	if f.fail > 0 {
		f.fail--
		return errors.New("itsaplan down")
	}
	if patch != nil {
		if patch.ColumnID != nil {
			f.its.mu.Lock()
			f.its.issues[id].ColumnID = *patch.ColumnID
			f.its.mu.Unlock()
		}
		if err := f.its.UpdateIssue(ctx, id, *patch); err != nil {
			return err
		}
	}
	if comment == "" {
		return nil
	}
	if f.failComment {
		f.failComment = false
		return errors.New("comment failed")
	}
	if f.comments == nil {
		f.comments = map[int64][]string{}
	}
	f.comments[id] = append(f.comments[id], comment)
	f.its.mu.Lock()
	f.its.comments = append(f.its.comments, fakeComment{id, comment})
	f.its.mu.Unlock()
	if f.loseComment {
		f.loseComment = false
		return errors.New("lost comment response")
	}
	return nil
}

// fakeArchive stands in for the archive login that sees only Joe's
// messages.
type fakeArchive struct {
	mu   sync.Mutex
	msgs map[string]*dispatch.JoeMessage
	// props are the bridge's proposals by decision ID.
	props map[int64]*archive.Proposal
	err   error
}

func (f *fakeArchive) JoeProposal(_ context.Context, id int64) (*archive.Proposal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p := f.props[id]; p != nil {
		c := *p
		return &c, nil
	}
	return nil, archive.ErrNoProposal
}

// propose records the bridge's proposal for decision id, confirmed by Joe
// (author "3") unless by is "".
func (f *fakeArchive) propose(id int64, source, key, field, value, by string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.props == nil {
		f.props = map[int64]*archive.Proposal{}
	}
	p := &archive.Proposal{MessageID: fmt.Sprint(9000 + id), SourceID: source, DecisionID: id, GuildID: "1", ChannelID: "2", Text: archive.ProposalText(id, key, field, value), ConfirmedBy: by}
	if by != "" {
		p.PostedAt = time.Now()
		p.ConfirmedAt = p.PostedAt
	}
	f.props[id] = p
}

func (f *fakeArchive) JoeMessage(_ context.Context, id string) (*dispatch.JoeMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	if m := f.msgs[id]; m != nil {
		c := *m
		return &c, nil
	}
	return nil, dispatch.ErrNoJoeMessage
}

func (f *fakeArchive) add(m dispatch.JoeMessage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.msgs == nil {
		f.msgs = map[string]*dispatch.JoeMessage{}
	}
	f.msgs[m.ID] = &m
}

// joeDecides inserts a decision as bosun-requests does and, when ar is
// set, archives Joe's message for it (a minute before the row) and his ✅
// on the bridge's proposal. It returns the decision ID.
func (v *env) joeDecides(ar *fakeArchive, message int, key, field, value, rationale string) int64 {
	v.t.Helper()
	var created time.Time
	var id int64
	if err := v.st.DB.QueryRow(`INSERT INTO joe_decision(issue_key,field,new_value,rationale,guild_id,channel_id,message_id,author_id)
 VALUES ($1,$2,$3,$4,'1','2',$5,'3') RETURNING id,created_at`, key, field, value, rationale, fmt.Sprint(message)).Scan(&id, &created); err != nil {
		v.t.Fatal(err)
	}
	if ar != nil {
		ar.propose(id, fmt.Sprint(message), key, field, value, "3")
		ar.add(dispatch.JoeMessage{
			ID: fmt.Sprint(message), Guild: "1", Channel: "2", Author: "3",
			Content: "Bosun, " + strings.ToLower(key) + " " + field + " " + value + ": " + rationale, SentAt: created.Add(-time.Minute),
		})
	}
	return id
}

type decisionRow struct {
	State, Old, Refusal string
	Attempts            int
}

func (v *env) decisions() map[string]decisionRow {
	v.t.Helper()
	rows, err := v.st.DB.Query(`SELECT issue_key||':'||field,state,coalesce(old_value,''),coalesce(refusal,''),attempts FROM joe_decision`)
	if err != nil {
		v.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]decisionRow{}
	for rows.Next() {
		var k string
		var r decisionRow
		if err := rows.Scan(&k, &r.State, &r.Old, &r.Refusal, &r.Attempts); err != nil {
			v.t.Fatal(err)
		}
		out[k] = r
	}
	return out
}

// due makes every pending decision due now, past its backoff.
func (v *env) due() {
	v.t.Helper()
	if _, err := v.st.DB.Exec(`UPDATE joe_decision SET next_attempt_at=NULL`); err != nil {
		v.t.Fatal(err)
	}
}

func (v *env) decisionState(message int) (state, old string, attempts int) {
	v.t.Helper()
	if err := v.st.DB.QueryRow(`SELECT state,coalesce(old_value,''),attempts FROM joe_decision WHERE message_id=$1`, fmt.Sprint(message)).Scan(&state, &old, &attempts); err != nil {
		v.t.Fatal(err)
	}
	return state, old, attempts
}

// TestJoeDecisionsWriteAsJoeSessions covers Joe's write tools (HOME-386):
// each decision on a Backlog or Todo issue is written as joesessions with
// a comment holding the old and new value, Joe's words from the checked
// message and Bosun's labelled summary; In Progress, closed and unknown
// issues are refused; a rank pin moves the index.
func TestJoeDecisionsWriteAsJoeSessions(t *testing.T) {
	v := newEnv(t)
	joe := &fakeJoe{its: v.its}
	archive := &fakeArchive{}
	v.e.JoeSessions, v.e.JoeMessages = joe, archive
	v.its.issues[1] = &itsaplan.Issue{ID: 1, Identifier: "HOME-1", ColumnID: 1, Priority: priority("low")}
	v.its.issues[2] = &itsaplan.Issue{ID: 2, Identifier: "HOME-2", ColumnID: 2, Priority: priority("low")}
	v.its.issues[3] = &itsaplan.Issue{ID: 3, Identifier: "HOME-3", ColumnID: 1}
	v.its.issues[4] = &itsaplan.Issue{ID: 4, Identifier: "HOME-4", ColumnID: 3}
	v.its.issues[5] = &itsaplan.Issue{ID: 5, Identifier: "HOME-5", ColumnID: 1}
	v.its.issues[6] = &itsaplan.Issue{ID: 6, Identifier: "HOME-6", ColumnID: 5}
	if _, err := v.st.DB.Exec(`INSERT INTO triage_index(issue_key,issue_id,title,status,description_sha256,rank)
 VALUES ('HOME-1',1,'One','Todo','h',1),('HOME-3',3,'Three','Todo','h',2),('HOME-5',5,'Five','Todo','h',3)`); err != nil {
		t.Fatal(err)
	}
	v.joeDecides(archive, 1, "HOME-1", "priority", "high", "Unblocks the release.\n@everyone")
	v.joeDecides(archive, 2, "HOME-2", "priority", "high", "Too late.")
	v.joeDecides(archive, 3, "HOME-4", "note", "Closed already.", "Context.")
	v.joeDecides(archive, 4, "HOME-3", "defer", "2026-12-01", "After the RAM upgrade.")
	v.joeDecides(archive, 5, "HOME-6", "cancel", "canceled", "Superseded by HOME-5.")
	v.joeDecides(archive, 6, "HOME-5", "rank", "top", "Joe wants it next.")
	v.joeDecides(archive, 7, "HOME-99", "priority", "low", "No such issue.")
	v.joeDecides(archive, 8, "HOME-3", "note", "Pairs with HOME-5.", "Keep them together.")
	// Only the exact excerpt from Joe’s message reaches the tracker.
	archive.mu.Lock()
	archive.msgs["8"].Content = "Please note: Pairs with HOME-5."
	archive.mu.Unlock()
	v.tick(v.e)

	got := v.decisions()
	want := map[string]decisionRow{
		"HOME-1:priority":  {State: "done", Old: "low"},
		"HOME-2:priority":  {State: "refused", Refusal: "HOME-2 is In Progress: stop the run first."},
		"HOME-4:note":      {State: "refused", Refusal: "HOME-4 is closed."},
		"HOME-3:defer":     {State: "done", Old: "none"},
		"HOME-6:cancel":    {State: "done", Old: "Backlog"},
		"HOME-5:rank":      {State: "done", Old: "3"},
		"HOME-99:priority": {State: "refused", Refusal: "HOME-99 is not an open HOME issue."},
		"HOME-3:note":      {State: "done"},
	}
	for k, w := range want {
		if got[k] != w {
			t.Fatalf("%s = %+v, want %+v (all %v)", k, got[k], w, got)
		}
	}
	if *v.its.issues[1].Priority != "high" || *v.its.issues[2].Priority != "low" || v.its.issues[3].StartDate != "2026-12-01" || v.its.issues[6].ColumnID != 4 {
		t.Fatalf("board: %v %v %q %d", *v.its.issues[1].Priority, *v.its.issues[2].Priority, v.its.issues[3].StartDate, v.its.issues[6].ColumnID)
	}
	c := joe.comments[1]
	if len(c) != 1 || c[0] != "Joe's decision (priority): low → high.\n\n"+
		"Joe's words, from Discord message 1 (the connector checked that Joe wrote it):\n\n> Bosun, home-1 priority high: Unblocks the release.\n> @everyone\n\n"+
		"Applied by the factory connector for joe_decision 1 (HOME-386)." {
		t.Fatalf("comment = %q", c)
	}
	if c := joe.comments[3]; len(c) != 2 || c[1] != "Joe's decision (note).\n\n"+
		"The note Joe confirmed with ✅ on the proposal that replies to Discord message 8:\n\n> Pairs with HOME-5.\n\n"+
		"Applied by the factory connector for joe_decision 8 (HOME-386)." {
		t.Fatalf("comments = %q", c)
	}
	if len(joe.comments[2]) != 0 || len(joe.comments[4]) != 0 {
		t.Fatal("a refused decision wrote a comment")
	}
	ranks := map[string]int{}
	rows, err := v.st.DB.Query(`SELECT issue_key,rank FROM triage_index`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var k string
		var r int
		if err := rows.Scan(&k, &r); err != nil {
			t.Fatal(err)
		}
		ranks[k] = r
	}
	rows.Close()
	if ranks["HOME-5"] != 1 || ranks["HOME-1"] != 2 || ranks["HOME-3"] != 3 {
		t.Fatalf("ranks = %v", ranks)
	}

	// A failed write backs off, counts one attempt and keeps the value
	// read first; a write that keeps failing ends as failed.
	joe.fail = 1
	v.joeDecides(archive, 9, "HOME-1", "priority", "medium", "Less urgent now.")
	v.tick(v.e)
	if state, old, n := v.decisionState(9); state != "pending" || old != "high" || n != 1 {
		t.Fatalf("first try: %s %s %d", state, old, n)
	}
	v.tick(v.e)
	if state, _, _ := v.decisionState(9); state != "pending" {
		t.Fatal("retried before its backoff")
	}
	v.due()
	v.tick(v.e)
	if state, old, _ := v.decisionState(9); state != "done" || old != "high" {
		t.Fatalf("retry: %s %s", state, old)
	}
	if *v.its.issues[1].Priority != "medium" {
		t.Fatal("the retry did not write")
	}
	joe.fail = 100
	v.joeDecides(archive, 10, "HOME-5", "priority", "low", "Never lands.")
	for range 7 {
		v.due()
		v.tick(v.e)
	}
	if state, _, _ := v.decisionState(10); state != "failed" {
		t.Fatalf("bounded retries: %s", state)
	}
	joe.fail = 0

	// An itsaplan outage counts no attempt: reads fail before any write.
	v.its.mu.Lock()
	v.its.issues[3].Priority = priority("low")
	v.its.mu.Unlock()
	v.joeDecides(archive, 11, "HOME-3", "priority", "high", "Outage.")
	v.its.mu.Lock()
	v.its.issueErr = errors.New("itsaplan down")
	v.its.mu.Unlock()
	for range 7 {
		v.due()
		v.tick(v.e)
	}
	if state, _, n := v.decisionState(11); state != "pending" || n != 0 {
		t.Fatalf("outage: %s %d", state, n)
	}
	v.its.mu.Lock()
	v.its.issueErr = nil
	v.its.mu.Unlock()
	v.due()
	v.tick(v.e)
	if state, _, _ := v.decisionState(11); state != "done" {
		t.Fatalf("after the outage: %s", state)
	}
}

// TestJoeDecisionsResumeAfterPartialWrite: a cancel whose comment failed
// posts the comment on retry, not a refusal for the now-closed issue; a
// comment whose response was lost is not posted twice.
func TestJoeDecisionsResumeAfterPartialWrite(t *testing.T) {
	v := newEnv(t)
	joe := &fakeJoe{its: v.its}
	archive := &fakeArchive{}
	v.e.JoeSessions, v.e.JoeMessages = joe, archive
	v.its.issues[1] = &itsaplan.Issue{ID: 1, Identifier: "HOME-1", ColumnID: 5}
	v.its.issues[2] = &itsaplan.Issue{ID: 2, Identifier: "HOME-2", ColumnID: 1, Priority: priority("low")}
	if _, err := v.st.DB.Exec(`INSERT INTO triage_index(issue_key,issue_id,title,status,description_sha256)
 VALUES ('HOME-1',1,'One','Todo','h'),('HOME-2',2,'Two','Todo','h')`); err != nil {
		t.Fatal(err)
	}
	joe.failComment = true
	v.joeDecides(archive, 1, "HOME-1", "cancel", "canceled", "Obsolete.")
	v.tick(v.e)
	if state, old, n := v.decisionState(1); state != "pending" || old != "Backlog" || n != 1 || v.its.issues[1].ColumnID != 4 {
		t.Fatalf("partial cancel: %s %s %d column %d", state, old, n, v.its.issues[1].ColumnID)
	}
	// The record of the field write is lost too: the retry still posts.
	if _, err := v.st.DB.Exec(`UPDATE joe_decision SET field_written_at=NULL`); err != nil {
		t.Fatal(err)
	}
	v.due()
	v.tick(v.e)
	if state, _, _ := v.decisionState(1); state != "done" || len(joe.comments[1]) != 1 ||
		!strings.HasPrefix(joe.comments[1][0], "Joe's decision (cancel): Backlog → Canceled.") {
		t.Fatalf("cancel retry: %s %q", state, joe.comments[1])
	}

	joe.loseComment = true
	v.joeDecides(archive, 2, "HOME-2", "priority", "high", "Now.")
	v.tick(v.e)
	v.due()
	v.tick(v.e)
	if state, _, _ := v.decisionState(2); state != "done" || len(joe.comments[2]) != 1 {
		t.Fatalf("lost comment: %s %d comments", state, len(joe.comments[2]))
	}
}

// TestJoeDecisionsNeedJoesMessage: a row is applied only when the archive
// shows its message as Joe's, in the claimed place and time, and Joe's own
// ✅ on the bridge's proposal for exactly this decision (HOME-963). Anything
// else waits or is refused, and nothing is written.
func TestJoeDecisionsNeedJoesMessage(t *testing.T) {
	v := newEnv(t)
	joe := &fakeJoe{its: v.its}
	archive := &fakeArchive{}
	v.e.JoeSessions, v.e.JoeMessages = joe, archive
	for i := int64(1); i <= 14; i++ {
		v.its.issues[i] = &itsaplan.Issue{ID: i, Identifier: fmt.Sprintf("HOME-%d", i), ColumnID: 1, Priority: priority("low")}
		if _, err := v.st.DB.Exec(`INSERT INTO triage_index(issue_key,issue_id,title,status,description_sha256) VALUES ($1,$2,'t','Todo','h')`, fmt.Sprintf("HOME-%d", i), i); err != nil {
			t.Fatal(err)
		}
	}
	// 1: not in the archive (not Joe's), and older than the archive wait.
	d1 := v.joeDecides(nil, 1, "HOME-1", "priority", "high", "Forged.")
	archive.propose(d1, "1", "HOME-1", "priority", "high", "3")
	if _, err := v.st.DB.Exec(`UPDATE joe_decision SET created_at=created_at-interval '1 hour' WHERE message_id='1'`); err != nil {
		t.Fatal(err)
	}
	// 2: Joe's message in another channel.
	v.joeDecides(archive, 2, "HOME-2", "priority", "high", "Moved.")
	archive.msgs["2"].Channel = "9"
	// 3: Joe's message, but an hour before the row.
	v.joeDecides(archive, 3, "HOME-3", "priority", "high", "Old.")
	archive.msgs["3"].SentAt = archive.msgs["3"].SentAt.Add(-time.Hour)
	// 4: Joe confirmed a proposal with another value.
	d4 := v.joeDecides(archive, 4, "HOME-4", "priority", "high", "Other.")
	archive.propose(d4, "4", "HOME-4", "priority", "urgent", "3")
	// 5: not archived yet and fresh: it waits.
	v.joeDecides(nil, 5, "HOME-5", "priority", "high", "Soon.")
	// 6: Joe deleted it.
	v.joeDecides(archive, 6, "HOME-6", "priority", "high", "Gone.")
	archive.msgs["6"].Deleted = true
	// 7: no ✅ in time.
	d7 := v.joeDecides(archive, 7, "HOME-7", "cancel", "canceled", "Done?")
	archive.propose(d7, "7", "HOME-7", "cancel", "canceled", "")
	if _, err := v.st.DB.Exec(`UPDATE joe_decision SET created_at=created_at-interval '26 hours' WHERE id=$1`, d7); err != nil {
		t.Fatal(err)
	}
	archive.msgs["7"].SentAt = archive.msgs["7"].SentAt.Add(-26 * time.Hour)
	// 8: the ✅ is someone else's.
	d8 := v.joeDecides(archive, 8, "HOME-8", "priority", "high", "Not Joe.")
	archive.propose(d8, "8", "HOME-8", "priority", "high", "9")
	// 9: proposal posted, no ✅ yet: it waits.
	d9 := v.joeDecides(archive, 9, "HOME-9", "priority", "high", "Later.")
	archive.propose(d9, "9", "HOME-9", "priority", "high", "")
	// 10-12: Joe confirmed a note, but its source is not his turn: not in
	// the archive, another author, or an hour before the row.
	d10 := v.joeDecides(nil, 10, "HOME-10", "note", "Forged note.", "x")
	archive.propose(d10, "10", "HOME-10", "note", "Forged note.", "3")
	if _, err := v.st.DB.Exec(`UPDATE joe_decision SET created_at=created_at-interval '1 hour' WHERE id=$1`, d10); err != nil {
		t.Fatal(err)
	}
	v.joeDecides(archive, 11, "HOME-11", "note", "Someone else.", "x")
	archive.msgs["11"].Author = "9"
	v.joeDecides(archive, 12, "HOME-12", "note", "Old note.", "x")
	archive.msgs["12"].SentAt = archive.msgs["12"].SentAt.Add(-time.Hour)
	d13 := v.joeDecides(archive, 13, "HOME-13", "priority", "high", "Later.")
	archive.props[d13].ConfirmedAt = archive.props[d13].PostedAt.Add(24 * time.Hour)
	v.joeDecides(archive, 14, "HOME-14", "note", "Generated text.", "My actual words.")
	archive.msgs["14"].Content = "My actual words."
	// Simulate a note verified by the old connector before its comment succeeded.
	if _, err := v.st.DB.Exec(`UPDATE joe_decision SET verified_at=now(),joe_words=new_value WHERE message_id='14'`); err != nil {
		t.Fatal(err)
	}
	v.tick(v.e)
	v.due()
	v.tick(v.e)
	got := v.decisions()
	for k, w := range map[string]string{
		"HOME-1:priority":  "Discord message 1 is not one Joe wrote, so the decision is not his.",
		"HOME-2:priority":  "Discord message 2 is not Joe's message in the claimed server and channel.",
		"HOME-3:priority":  "Discord message 3 is not the turn that made this decision.",
		"HOME-4:priority":  "The confirmed proposal does not match this decision.",
		"HOME-8:priority":  "The ✅ on the proposal is not Joe's.",
		"HOME-6:priority":  "Joe deleted Discord message 6.",
		"HOME-7:cancel":    fmt.Sprintf("Joe did not confirm decision %d with ✅ within 24 hours.", d7),
		"HOME-13:priority": "The confirmation is outside the proposal window.",
		"HOME-14:note":     "The confirmed note is not a quote from Joe’s message.",
		"HOME-10:note":     "Discord message 10 is not one Joe wrote, so the decision is not his.",
		"HOME-11:note":     "Discord message 11 is not Joe's message in the claimed server and channel.",
		"HOME-12:note":     "Discord message 12 is not the turn that made this decision.",
	} {
		if got[k].State != "refused" || got[k].Refusal != w {
			t.Fatalf("%s = %+v, want refused %q", k, got[k], w)
		}
	}
	if got["HOME-5:priority"].State != "pending" || got["HOME-9:priority"].State != "pending" {
		t.Fatalf("HOME-5 = %+v, HOME-9 = %+v", got["HOME-5:priority"], got["HOME-9:priority"])
	}
	if len(joe.comments) != 0 {
		t.Fatalf("wrote %v", joe.comments)
	}
	for i := int64(1); i <= 14; i++ {
		if *v.its.issues[i].Priority != "low" || v.its.issues[i].ColumnID != 1 {
			t.Fatalf("HOME-%d changed", i)
		}
	}
	// Archived later, it applies with Joe's words.
	var created time.Time
	if err := v.st.DB.QueryRow(`SELECT created_at FROM joe_decision WHERE message_id='5'`).Scan(&created); err != nil {
		t.Fatal(err)
	}
	archive.add(dispatch.JoeMessage{ID: "5", Guild: "1", Channel: "2", Author: "3", Content: "HOME-5 to high please", SentAt: created})
	var d5 int64
	if err := v.st.DB.QueryRow(`SELECT id FROM joe_decision WHERE message_id='5'`).Scan(&d5); err != nil {
		t.Fatal(err)
	}
	archive.propose(d5, "5", "HOME-5", "priority", "high", "3")
	v.due()
	v.tick(v.e)
	var words string
	if err := v.st.DB.QueryRow(`SELECT state||':'||joe_words FROM joe_decision WHERE message_id='5'`).Scan(&words); err != nil || words != "done:HOME-5 to high please" {
		t.Fatalf("HOME-5 = %q %v", words, err)
	}
}

// TestTriageOverridesNeedJoesDecision covers no lock with evidence: the
// snapshot carries Joe's latest decisions; a priority or pin against one
// applies only when the action names it; overrides are audited, scored
// against Joe's later decisions and listed in the digest.
func TestTriageOverridesNeedJoesDecision(t *testing.T) {
	v := plannerRuntimeEnv(t)
	v.e.Release()
	v.cfg.PlannerSchedules[0].ApplyActions = []string{"set_priority"}
	v.cfg.PlannerSchedules[0].Actions = []string{"set_priority", "rank"}
	v.e = v.engine("triage-overrides")
	var sent []dispatch.TriageDigest
	v.e.NotifyTriageDigest = func(_ context.Context, d dispatch.TriageDigest) error {
		sent = append(sent, d)
		return nil
	}
	for i := int64(1); i <= 4; i++ {
		v.its.issues[i] = &itsaplan.Issue{ID: i, Identifier: fmt.Sprintf("HOME-%d", i), Title: "T", ColumnID: 1, Priority: priority("low")}
	}
	done := func(message int, key, field, value string) int64 {
		var id int64
		if err := v.st.DB.QueryRow(`INSERT INTO joe_decision(issue_key,field,new_value,rationale,guild_id,channel_id,message_id,author_id,joe_words,verified_at,confirmed_at,state,applied_at)
 VALUES ($1,$2,$3,'Bosun summary.','1','2',$4,'3','Joe said so.',now(),now(),'done',now()) RETURNING id`, key, field, value, fmt.Sprint(message)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	low := done(1, "HOME-1", "priority", "low")
	top := done(2, "HOME-2", "rank", "top")
	bottom := done(3, "HOME-3", "rank", "bottom")
	v.cron(910, planner.RunPromptPrefix+"smoke")
	v.tick(v.e)
	prompt := v.kg.Sends()[0].msg.Parts[0].Text
	if !strings.Contains(prompt, fmt.Sprintf(`"JoeDecisions":[{"id":%d,"key":"HOME-3","field":"rank","value":"bottom","rationale":"Joe said so."`, bottom)) {
		t.Fatalf("Joe's decisions missing from prompt: %s", prompt)
	}
	actions := []string{
		`{"op":"set_priority","target":"HOME-1","args":{"priority":"high"},"reason":"no answer"}`,
		fmt.Sprintf(`{"op":"set_priority","target":"HOME-1","args":{"priority":"high","overrides":%d},"reason":"Joe kept it low for cost; it now blocks the release."}`, low),
		fmt.Sprintf(`{"op":"set_priority","target":"HOME-4","args":{"priority":"high","overrides":%d},"reason":"names a decision on another issue"}`, low),
		fmt.Sprintf(`{"op":"rank","target":"HOME","args":{"order":["HOME-3","HOME-1","HOME-2"],"overrides":[{"decision":%d,"answer":"HOME-3 now gates the rest."}]},"reason":"order"}`, bottom),
	}
	v.endPlannerTask(kagent.StateCompleted, `{"actions":[`+strings.Join(actions, ",")+`],"proposals":[],"cards":[]}`)
	for range 3 {
		v.tick(v.e)
	}
	type audit struct {
		Op, Target, Result string
		Overrides          *int64
	}
	var got []audit
	rows, err := v.st.DB.Query(`SELECT op,target,result,overrides FROM triage_action ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var a audit
		if err := rows.Scan(&a.Op, &a.Target, &a.Result, &a.Overrides); err != nil {
			t.Fatal(err)
		}
		got = append(got, a)
	}
	rows.Close()
	b, _ := json.Marshal(got)
	want := fmt.Sprintf(`[{"Op":"set_priority","Target":"HOME-1","Result":"refused","Overrides":null},`+
		`{"Op":"set_priority","Target":"HOME-1","Result":"done","Overrides":%d},`+
		`{"Op":"set_priority","Target":"HOME-4","Result":"done","Overrides":null},`+
		`{"Op":"rank","Target":"HOME-3","Result":"done","Overrides":%d},`+
		`{"Op":"rank","Target":"HOME","Result":"done","Overrides":null}]`, low, bottom)
	if string(b) != want {
		t.Fatalf("audit = %s\nwant    %s", b, want)
	}
	if *v.its.issues[1].Priority != "high" {
		t.Fatal("the answered override did not apply")
	}
	// HOME-2's pin holds; HOME-3's is overridden and keeps its place.
	var order []string
	rows, err = v.st.DB.Query(`SELECT issue_key FROM triage_index WHERE rank IS NOT NULL ORDER BY rank`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatal(err)
		}
		order = append(order, k)
	}
	rows.Close()
	if strings.Join(order, ",") != "HOME-2,HOME-3,HOME-1" {
		t.Fatalf("order = %v (pin %d)", order, top)
	}

	// Joe sets HOME-1 back to low: that override is reverted; the pin's
	// stands.
	done(4, "HOME-1", "priority", "low")
	a, err := dispatch.TriageAgreementSince(v.ctx, v.st.DB, v.clk.Now().Add(-7*24*time.Hour))
	if err != nil || a != (dispatch.TriageAgreement{Overrides: 2, Kept: 1, Reverted: 1}) || a.KeptPercent() != 50 || a.RevertedPercent() != 50 {
		t.Fatalf("agreement = %+v %v", a, err)
	}
	sent = nil
	v.clk.Advance(24 * time.Hour)
	for range 3 {
		v.tick(v.e)
	}
	var day *dispatch.TriageDigest
	for i := range sent {
		if sent[i].Day == "2026-11-14" {
			day = &sent[i]
		}
	}
	if day == nil || len(day.Overrides) != 2 || day.Overrides[0] != (dispatch.TriageOverride{
		Issue: "HOME-1", Field: "priority", Joe: "low", Triage: "high", Answer: "Joe kept it low for cost; it now blocks the release.", Outcome: "reverted",
	}) || day.Overrides[1].Triage != "unpinned" || day.Agreement.Overrides != 2 {
		t.Fatalf("digest = %+v", sent)
	}
	msgs := strings.Join(day.DiscordMessages(), "\n")
	if !strings.Contains(msgs, "\nOverrides of Joe's decisions: 2 today; 7 days: 2, 50% kept, 50% reverted\n- HOME-1 priority: Joe low, triage high, reverted\n- HOME-3 rank: Joe bottom, triage unpinned, standing\n") {
		t.Fatalf("discord = %q", msgs)
	}
}

// TestArchiveMessagesReadsJoesMessage reads one archived message by ID; a
// missing row or a bad ID is ErrNoJoeMessage. Row security (Joe's messages
// only) is the bridge's, tested in discord/archive.
func TestArchiveMessagesReadsJoesMessage(t *testing.T) {
	dsn := pgtest.NewDB(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE discord_message (id bigint PRIMARY KEY, guild_id bigint NOT NULL, channel_id bigint NOT NULL,
 author_id bigint, content text NOT NULL DEFAULT '', sent_at timestamptz NOT NULL, deleted boolean NOT NULL DEFAULT false);
 INSERT INTO discord_message VALUES (1501965852042339001,11,22,33,'HOME-7 to high','2026-11-30T12:00:00Z',false)`); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "database-url")
	a := &dispatch.ArchiveMessages{URLFile: file}
	if _, err := a.JoeMessage(context.Background(), "1501965852042339001"); err == nil || errors.Is(err, dispatch.ErrNoJoeMessage) {
		t.Fatalf("no URL file: %v", err)
	}
	if err := os.WriteFile(file, []byte(dsn+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := a.JoeMessage(context.Background(), "1501965852042339001")
	if err != nil || m.ID != "1501965852042339001" || m.Guild != "11" || m.Channel != "22" || m.Author != "33" ||
		m.Content != "HOME-7 to high" || m.Deleted || !m.SentAt.Equal(time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("message = %+v %v", m, err)
	}
	for _, id := range []string{"1501965852042339002", "99999999999999999999", "1; DROP", ""} {
		if _, err := a.JoeMessage(context.Background(), id); !errors.Is(err, dispatch.ErrNoJoeMessage) {
			t.Fatalf("%q: %v", id, err)
		}
	}
}
