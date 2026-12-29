package discord

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

// fakeReminders keeps reminders in memory, with the rules of archive.Store.
type fakeReminders struct {
	mu     sync.Mutex
	rows   []archive.Reminder // Active ones.
	limits []int
	claims int
	err    error
}

func (s *fakeReminders) CreateReminder(_ context.Context, r archive.Reminder, maxActive int) (archive.Reminder, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limits = append(s.limits, maxActive)
	if s.err != nil {
		return archive.Reminder{}, s.err
	}
	if len(s.rows) >= maxActive {
		return archive.Reminder{}, archive.ErrReminderLimit
	}
	r.ID = int64(len(s.limits))
	s.rows = append(s.rows, r)
	return r, nil
}

func visible(r archive.Reminder, guildID, authorID string, allowed []string) bool {
	return r.GuildID == guildID && r.AuthorID == authorID && slices.Contains(allowed, r.ChannelID)
}

func (s *fakeReminders) ListReminders(_ context.Context, guildID, authorID string, allowed []string, limit int) ([]archive.Reminder, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []archive.Reminder
	for _, r := range s.rows {
		if visible(r, guildID, authorID, allowed) && len(out) < limit {
			out = append(out, r)
		}
	}
	return out, s.err
}

func (s *fakeReminders) CancelReminder(_ context.Context, id int64, guildID, authorID string, allowed []string, _ time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.rows)
	s.rows = slices.DeleteFunc(s.rows, func(r archive.Reminder) bool { return r.ID == id && visible(r, guildID, authorID, allowed) })
	return len(s.rows) < n, s.err
}

func (s *fakeReminders) ClaimDueReminders(ctx context.Context, now time.Time, limit int) (due []archive.Reminder, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.claims++
	if err := cmp.Or(ctx.Err(), s.err); err != nil {
		return nil, err
	}
	s.rows = slices.DeleteFunc(s.rows, func(r archive.Reminder) bool {
		if r.DueAt.After(now) || len(due) >= limit {
			return false
		}
		due = append(due, r)
		return true
	})
	return due, nil
}

func remindArgs(text string, due time.Time) string {
	raw, _ := json.Marshal(map[string]string{"text": text, "due_at": due.Format(time.RFC3339)})
	return string(raw)
}

// The turn gives the server, the channel, the message and the author.
// invariant: HOME-2681-2
func TestAReminderBelongsToTheTurnThatSetsIt(t *testing.T) {
	f := newTools(t)
	due := time.Date(2026, 11, 18, 9, 0, 0, 0, time.FixedZone("", 3600))
	got := f.call(t, closedA, "remind_create", remindArgs("  feed the heron ", due))
	want := fmt.Sprintf(`{"reminder":{"id":1,"channel_id":%q,"text":"feed the heron","due_at":"2026-11-18T08:00:00Z","discord_time":"<t:%d:F>"}}`, closedA, due.Unix())
	var a, b any
	if json.Unmarshal([]byte(got), &a) != nil || json.Unmarshal([]byte(want), &b) != nil || fmt.Sprint(a) != fmt.Sprint(b) {
		t.Errorf("result %s, want %s", got, want)
	}
	r := f.reminders.rows[0]
	if !r.DueAt.Equal(due) {
		t.Errorf("due %s", r.DueAt)
	}
	r.DueAt = time.Time{}
	if r != (archive.Reminder{
		ID: 1, GuildID: placeGuildA, ChannelID: closedA, AuthorID: "u1", AuthorName: "ann", MessageID: "700000000000000001", Text: "feed the heron",
	}) {
		t.Errorf("stored %+v", r)
	}
	for _, field := range []string{"channel_id", "guild_id", "author_id", "author_name", "message_id"} {
		args := strings.TrimSuffix(remindArgs("hi", due), "}") + `,"` + field + `":"` + openA2 + `"}`
		if got := f.call(t, closedA, "remind_create", args); !strings.Contains(got, "unknown field") || len(f.reminders.rows) != 1 {
			t.Errorf("%s as an argument: %s", field, got)
		}
	}
	if strings.Contains(f.log.String(), "heron") {
		t.Errorf("the log holds the text: %s", f.log)
	}
}

func TestAReminderHasBounds(t *testing.T) {
	f := newTools(t)
	now := f.b.now()
	year := 365 * 24 * time.Hour
	for name, c := range map[string]struct{ args, want string }{
		"shortest":        {remindArgs("a", now.Add(30*time.Second)), ""},
		"farthest":        {remindArgs("a", now.Add(year)), ""},
		"longest":         {remindArgs(strings.Repeat("é", 500), now.Add(time.Hour)), ""},
		"too soon":        {remindArgs("a", now.Add(29*time.Second)), "The time now is 2026-11-17T12:05:00Z"},
		"past":            {remindArgs("a", now.Add(-time.Hour)), "from 30 seconds to 365 days ahead"},
		"too far":         {remindArgs("a", now.Add(year+time.Second)), "from 30 seconds to 365 days ahead"},
		"no offset":       {`{"text":"a","due_at":"2026-11-18T09:00:00"}`, "must be RFC 3339"},
		"date only":       {`{"text":"a","due_at":"2026-11-18"}`, "must be RFC 3339"},
		"no time":         {`{"text":"a"}`, "must be RFC 3339"},
		"no text":         {remindArgs(" \n ", now.Add(time.Hour)), "text is empty"},
		"too long":        {remindArgs(strings.Repeat("é", 501), now.Add(time.Hour)), "over 500 characters"},
		"a NUL character": {remindArgs("a\x00b", now.Add(time.Hour)), "not allowed"},
		"a bell char":     {remindArgs("a\x07b", now.Add(time.Hour)), "not allowed"},
		"unsafe marker":   {remindArgs("hi\n"+unsafeMarker, now.Add(time.Hour)), "reserved marker"},
		"live marker":     {remindArgs("hi\n"+liveMarker, now.Add(time.Hour)), "reserved marker"},
		"blocked marker":  {remindArgs(ReplyBlocked, now.Add(time.Hour)), "reserved marker"},
	} {
		f.reminders.rows = nil
		got := f.call(t, openA, "remind_create", c.args)
		if c.want == "" {
			if len(f.reminders.rows) != 1 {
				t.Errorf("%s: %s", name, got)
			}
		} else if !strings.Contains(got, `{"error":`) || !strings.Contains(got, c.want) || len(f.reminders.rows) != 0 {
			t.Errorf("%s: %s, want %q", name, got, c.want)
		}
	}
}

func TestJoeHasRoomForMoreReminders(t *testing.T) {
	for uid, want := range map[string]int{"": 10, "u1": 50} {
		f := newTools(t)
		f.b.Config.Operator.UserID = uid
		f.reminders.rows = make([]archive.Reminder, want-1)
		args := remindArgs("a", f.b.now().Add(time.Hour))
		if got := f.call(t, openA, "remind_create", args); strings.Contains(got, "error") {
			t.Errorf("the last one of %d: %s", want, got)
		}
		if got := f.call(t, openA, "remind_create", args); !strings.Contains(got, fmt.Sprintf("has %d active reminders", want)) {
			t.Errorf("one over %d: %s", want, got)
		}
		if !slices.Equal(f.reminders.limits, []int{want, want}) {
			t.Errorf("limits %v, want %d", f.reminders.limits, want)
		}
	}
}

// A list in an open channel does not show what its author set in a private one.
// invariant: HOME-2681-1
func TestRemindersOfAPrivateChannelStayThere(t *testing.T) {
	f := newTools(t)
	due := f.b.now().Add(time.Hour)
	add := func(id int64, guild, channel, author, text string) {
		f.reminders.rows = append(f.reminders.rows, archive.Reminder{ID: id, GuildID: guild, ChannelID: channel, AuthorID: author, Text: text, DueAt: due})
	}
	add(1, placeGuildA, openA2, "u1", "open")
	add(2, placeGuildA, closedA, "u1", "closed")
	add(3, placeGuildA, openA, "u2", "of another member")
	add(4, placeGuildB, openB, "u1", "of another server")
	for channel, want := range map[string]string{openA: "1", closedA: "1 2", missingA: ""} {
		var out struct {
			Reminders []reminderItem `json:"reminders"`
		}
		got := f.call(t, channel, "remind_list", "{}")
		if err := json.Unmarshal([]byte(got), &out); err != nil || out.Reminders == nil {
			t.Fatalf("%s: %s", channel, got)
		}
		var ids []string
		for _, r := range out.Reminders {
			ids = append(ids, fmt.Sprint(r.ID))
		}
		if strings.Join(ids, " ") != want {
			t.Errorf("list in %s: %s, want %q", channel, got, want)
		}
	}
	for _, id := range []string{"2", "3", "4", "99"} {
		if got := f.call(t, openA, "remind_cancel", `{"id":`+id+`}`); !strings.Contains(got, "no active reminder with that id") {
			t.Errorf("cancel %s: %s", id, got)
		}
	}
	for _, bad := range []string{`{}`, `{"id":0}`, `{"id":1.5}`, `{"id":-1}`, `{"id":"x"}`} {
		if got := f.call(t, openA, "remind_cancel", bad); !strings.Contains(got, `{"error":`) {
			t.Errorf("cancel %s: %s", bad, got)
		}
	}
	if len(f.reminders.rows) != 4 {
		t.Fatalf("%d reminders left, want 4", len(f.reminders.rows))
	}
	if got := f.call(t, openA, "remind_cancel", `{"id":"1"}`); got != `{"canceled":true,"id":1}` {
		t.Errorf("cancel: %s", got)
	}
	f.call(t, closedA, "remind_cancel", `{"id":2}`)
	if len(f.reminders.rows) != 2 {
		t.Errorf("left %+v", f.reminders.rows)
	}
}

func TestAnOperatorChannelTakesNoReminder(t *testing.T) {
	f := newTools(t)
	f.b.Config.Operator = Operator{Guild: placeGuildA, Channels: []string{openA}}
	f.b.parents = map[string]string{missingA: openA}
	for _, channel := range []string{openA, threadA, missingA, openA2} {
		ctx := withToolTurn(t.Context(), toolTurn{
			guildID: placeGuildA, channelID: channel, authorID: "u1", scope: RecallScope{channels: []string{channel}},
		})
		_, refused := f.b.turnTools(ctx).call(ctx, "remind_create", remindArgs("a", f.b.now().Add(time.Hour)))
		if want := channel != openA2; (refused != nil) != want {
			t.Errorf("%s: refused %v", channel, refused)
		}
	}
	if len(f.reminders.rows) != 1 {
		t.Errorf("stored %+v", f.reminders.rows)
	}
}

func dueReminder(f *toolFixture, change func(r *archive.Reminder)) {
	r := archive.Reminder{
		ID: 7, GuildID: placeGuildA, ChannelID: closedA, AuthorID: "u1", AuthorName: "a_nn", MessageID: "700000000000000001",
		Text: "@everyone <@1> feed the heron", DueAt: f.b.now(),
	}
	if change != nil {
		change(&r)
	}
	f.reminders.rows = append(f.reminders.rows, r)
}

// invariant: HOME-2681-2
func TestADueReminderIsPostedOnceAndPingsNobody(t *testing.T) {
	f := newTools(t)
	dueReminder(f, nil)
	dueReminder(f, func(r *archive.Reminder) { r.ID, r.DueAt = 8, f.b.now().Add(time.Second) })
	// The end of the bridge's context does not lose a reminder of this pass.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 2 {
		if err := f.b.deliverReminders(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.posts.paths) != 1 || f.posts.paths[0] != "POST /channels/"+closedA+"/messages" {
		t.Fatalf("posts %q", f.posts.paths)
	}
	var post struct {
		Components []struct {
			Content string `json:"content"`
		} `json:"components"`
		AllowedMentions map[string]any `json:"allowed_mentions"`
		Reference       struct {
			MessageID string `json:"message_id"`
		} `json:"message_reference"`
	}
	if err := json.Unmarshal([]byte(f.posts.bodies[0]), &post); err != nil {
		t.Fatal(err)
	}
	if len(post.Components) != 1 || post.Components[0].Content != `⏰ Reminder for a\_nn: @everyone <@1> feed the heron` || post.Reference.MessageID != "700000000000000001" {
		t.Errorf("post %+v", post)
	}
	if fmt.Sprint(post.AllowedMentions) != "map[parse:[] replied_user:false]" {
		t.Errorf("allowed mentions %v", post.AllowedMentions)
	}
	if len(f.reminders.rows) != 1 || f.reminders.rows[0].ID != 8 || f.b.active != 0 {
		t.Errorf("left %+v, %d active", f.reminders.rows, f.b.active)
	}
	if strings.Contains(f.log.String(), "heron") {
		t.Errorf("the log holds the text: %s", f.log)
	}
}

// failingReplies refuses the first posts with these statuses.
type failingReplies struct {
	statuses []int
	refs     []string
}

func (r *failingReplies) Send(_ context.Context, _ string, reply Reply) error {
	ref := ""
	if reply.MessageReference != nil {
		ref = reply.MessageReference.MessageID
	}
	r.refs = append(r.refs, ref)
	if n := len(r.refs); n <= len(r.statuses) {
		return &HTTPError{Status: r.statuses[n-1], Body: "quotes the heron"}
	}
	return nil
}

func TestAReminderOfADeletedMessageIsPostedWithoutIt(t *testing.T) {
	const id = "700000000000000001"
	for name, c := range map[string]struct {
		message  string
		statuses []int
		refs     []string
		posted   bool
	}{
		"bad request":         {id, []int{http.StatusBadRequest}, []string{id, ""}, true},
		"not found":           {id, []int{http.StatusNotFound}, []string{id, ""}, true},
		"channel is gone too": {id, []int{404, 404}, []string{id, ""}, false},
		"no permission":       {id, []int{http.StatusForbidden}, []string{id}, false},
		"Discord is down":     {id, []int{http.StatusBadGateway}, []string{id}, false},
		"no message":          {"", []int{http.StatusNotFound}, []string{""}, false},
	} {
		f, rep := newTools(t), &failingReplies{statuses: c.statuses}
		f.b.Replies = rep
		dueReminder(f, func(r *archive.Reminder) { r.MessageID = c.message })
		if err := f.b.deliverReminders(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(rep.refs, c.refs) {
			t.Errorf("%s: posts that answer %q, want %q", name, rep.refs, c.refs)
		}
		if out := f.log.String(); strings.Contains(out, "heron") || strings.Contains(out, "reminder posted") != c.posted || strings.Contains(out, "reminder not posted") == c.posted {
			t.Errorf("%s: log %s", name, out)
		}
	}
}

// The policy can change while a reminder waits.
// invariant: HOME-2681-2
func TestAReminderFollowsThePolicyOfToday(t *testing.T) {
	for reason, change := range map[string]func(f *toolFixture){
		"server_not_allowed":  func(f *toolFixture) { delete(f.b.Config.Guilds, placeGuildA) },
		"channel_not_allowed": func(f *toolFixture) { f.b.Config.Guilds[placeGuildA] = Guild{Channels: []string{openA}} },
		"operator_channel": func(f *toolFixture) {
			f.b.Config.Operator = Operator{Guild: placeGuildA, Channels: []string{closedA}}
		},
	} {
		f := newTools(t)
		change(f)
		dueReminder(f, nil)
		dueReminder(f, func(r *archive.Reminder) { r.GuildID, r.ChannelID = placeGuildB, openB })
		if err := f.b.deliverReminders(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(f.posts.paths, []string{"POST /channels/" + openB + "/messages"}) {
			t.Errorf("%s: posts %q", reason, f.posts.paths)
		}
		if out := f.log.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, "reason="+reason) {
			t.Errorf("%s: log %s", reason, out)
		}
	}
}

func TestADrainingBridgeClaimsNoReminder(t *testing.T) {
	f := newTools(t)
	dueReminder(f, nil)
	f.b.draining = true
	if err := f.b.deliverReminders(t.Context()); err != nil || f.reminders.claims != 0 {
		t.Errorf("%d claims, %v", f.reminders.claims, err)
	}
}

type fakeChannelReader struct {
	ch  map[string]Channel
	err error
}

func (r fakeChannelReader) Channel(_ context.Context, id string) (Channel, error) {
	if r.err != nil {
		return Channel{}, r.err
	}
	c, ok := r.ch[id]
	if !ok {
		return Channel{}, errors.New("unknown channel")
	}
	return c, nil
}

// Cold-cache delivery in the operator's server must resolve unknown threads
// through Discord REST and fail closed if the parent cannot be verified.
// invariant: HOME-2681-2
func TestAnUncachedChannelInTheOperatorServerIsCheckedBeforeDelivery(t *testing.T) {
	const opThread = "300000000000000091"
	const okThread = "300000000000000092"
	for name, c := range map[string]struct {
		channel string
		reader  ChannelReader
		posted  bool
	}{
		"operator thread resolved": {
			channel: opThread,
			reader:  fakeChannelReader{ch: map[string]Channel{opThread: {ID: opThread, Type: 11, ParentID: openA}}},
			posted:  false,
		},
		"non-operator thread resolved": {
			channel: okThread,
			reader:  fakeChannelReader{ch: map[string]Channel{okThread: {ID: okThread, Type: 11, ParentID: openA2}}},
			posted:  true,
		},
		"lookup error fails closed": {
			channel: okThread,
			reader:  fakeChannelReader{err: errors.New("discord down")},
			posted:  false,
		},
		"no reader fails closed": {
			channel: okThread,
			reader:  nil,
			posted:  false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTools(t)
			f.b.Config.Operator = Operator{Guild: placeGuildA, Channels: []string{openA}}
			f.b.Channels = c.reader
			dueReminder(f, func(r *archive.Reminder) { r.ChannelID = c.channel })
			if err := f.b.deliverReminders(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := len(f.posts.paths) == 1; got != c.posted {
				t.Errorf("posted %t, want %t (posts=%q log=%s)", got, c.posted, f.posts.paths, f.log)
			}
		})
	}
}

func TestRunRemindersGoesOnAfterAFailedClaim(t *testing.T) {
	f := newTools(t)
	posted := make(chan struct{})
	f.b.Replies = postSignal{posted}
	dueReminder(f, nil)
	f.reminders.err = errors.New("not ready")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.b.RunReminders(ctx, time.Millisecond)
	}()
	claims := func() int {
		f.reminders.mu.Lock()
		defer f.reminders.mu.Unlock()
		return f.reminders.claims
	}
	for claims() < 3 {
		time.Sleep(time.Millisecond)
	}
	f.reminders.mu.Lock()
	f.reminders.err = nil
	f.reminders.mu.Unlock()
	<-posted
	cancel()
	<-done
	if n := strings.Count(f.log.String(), "due reminders not read"); n != 1 {
		t.Errorf("%d lines for one outage", n)
	}
	(&Bridge{}).RunReminders(t.Context(), time.Millisecond) // Without a store it returns.
}

type postSignal struct{ posted chan struct{} }

func (p postSignal) Send(context.Context, string, Reply) error {
	close(p.posted)
	return nil
}
