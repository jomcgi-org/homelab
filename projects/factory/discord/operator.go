package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
)

// Operator places Joe's operator channels: Channels in Guild and the threads
// under them. Their messages reach neither the shared memory nor the archive
// (HOME-2526). With Session, each thread there is one operator session
// (HOME-314). UserID is Joe's Discord user ID. It comes from a Secret file,
// not the policy. Only Joe starts a turn. Its thread history includes Joe
// and Bosun, with no webhook, forward, reply preview or channel memory.
type Operator struct {
	Guild    string
	Channels []string
	Session  bool
	UserID   string
}

func (o Operator) enabled() bool { return o.Guild != "" && len(o.Channels) > 0 }

// covers reports whether a channel is one of the operator's or a thread
// under one.
func (o Operator) covers(guildID, channelID, parentID string) bool {
	return o.enabled() && guildID == o.Guild && (contains(o.Channels, channelID) || contains(o.Channels, parentID))
}

// Fixed replies to Joe's tag in the operator channels.
const (
	// ReplyOperatorThread answers in a channel, outside a thread.
	ReplyOperatorThread = "Start a thread in this channel to open an operator session."
	// ReplyOperatorOff answers while the policy turns no session on.
	ReplyOperatorOff = "Operator sessions are off, so I don't answer in this channel."
)

// Thread channel types: announcement, public and private threads.
var threadTypes = map[int]bool{10: true, 11: true, 12: true}

// Bounds on the operator path.
const (
	// maxPending is the most messages held for one channel while the bridge
	// reads its parent.
	maxPending = 16
	// maxRestored and maxRestoredChars bound the earlier messages a new
	// session gets from its thread.
	maxRestored      = 30
	maxRestoredChars = 16000
)

// ChannelReader reads one channel or thread.
type ChannelReader interface {
	Channel(ctx context.Context, id string) (Channel, error)
}

// ThreadHistory reads a thread's messages older than a message.
type ThreadHistory interface {
	MessagesBefore(ctx context.Context, channelID, before string) ([]HistoryMessage, error)
}

// Channel reads a channel or thread.
func (r *REST) Channel(ctx context.Context, id string) (Channel, error) {
	var c Channel
	err := r.do(ctx, http.MethodGet, "/channels/"+id, nil, &c)
	return c, err
}

// OperatorSession is a thread's kagent session. Fresh is true when the
// session holds no turn yet, so the bridge restores the thread's earlier
// messages into its first turn.
type OperatorSession struct {
	ContextID string
	Fresh     bool
}

// OperatorAgent runs operator turns: one persistent session per thread.
type OperatorAgent interface {
	Session(ctx context.Context, threadID string) (OperatorSession, error)
	Turn(ctx context.Context, threadID, messageID, prompt string, images ...TurnImage) (string, error)
}

// operatorScope reports whether m is in the operator's channels or a ticket
// thread, and then handles it. A message there is never ingested and never starts a public
// turn. A channel whose parent is not known yet is held until the bridge
// reads it, so nothing passes before the bridge knows where it is.
//
// invariant: HOME-2526-1
// invariant: HOME-2862-1
func (b *Bridge) operatorScope(ctx context.Context, m Message) bool {
	if b.ticketMessage(ctx, m) {
		return true
	}
	o := b.Config.Operator
	if !o.enabled() || m.GuildID != o.Guild {
		return b.holdForTickets(ctx, m)
	}
	if contains(o.Channels, m.ChannelID) {
		text := ReplyOperatorThread
		if b.Operator == nil {
			text = ReplyOperatorOff
		}
		b.operatorNotice(ctx, m, text)
		return true
	}
	b.mu.Lock()
	parent, known := b.parents[m.ChannelID]
	if !known {
		if b.Channels == nil {
			b.mu.Unlock()
			return true // Nothing can place the channel: hold nothing, pass nothing.
		}
		if b.pending == nil {
			b.pending = map[string][]Message{}
		}
		held, reading := b.pending[m.ChannelID]
		if len(held) < maxPending {
			held = append(held, m)
		}
		b.pending[m.ChannelID] = held
		if !reading {
			b.wg.Add(1)
			go b.place(ctx, m.ChannelID)
		}
		b.mu.Unlock()
		return true
	}
	b.mu.Unlock()
	if !contains(o.Channels, parent) {
		return b.holdForTickets(ctx, m)
	}
	b.operatorMessage(ctx, m)
	return true
}

// operatorNotice answers Joe's tag in the operator's channels with a fixed
// text. Any other message there gets no reply.
func (b *Bridge) operatorNotice(ctx context.Context, m Message, text string) {
	if !b.fromOperator(m) || !m.MentionsUser(b.bot()) {
		return
	}
	if notices, ok := b.admit(ctx, m); ok {
		b.queueNotice(ctx, notices, m, text)
	}
}

// place reads a channel's parent, then handles the messages held for it. A
// failed read drops them, and the channel's next message reads it again.
func (b *Bridge) place(ctx context.Context, id string) {
	defer b.wg.Done()
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	c, err := b.Channels.Channel(rctx, id)
	cancel()
	b.mu.Lock()
	held := b.pending[id]
	delete(b.pending, id)
	if err == nil {
		if b.parents == nil {
			b.parents = map[string]string{}
		}
		b.parents[id] = ""
		if threadTypes[c.Type] {
			b.parents[id] = c.ParentID
		}
	}
	b.mu.Unlock()
	if err != nil {
		b.Log.WarnContext(ctx, "channel lookup failed; messages dropped", "channel", id, "messages", len(held), "error", err)
		return
	}
	for _, m := range held {
		b.Handle(ctx, m)
	}
}

func (b *Bridge) bot() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.botID
}

// fromOperator reports whether Joe wrote m himself: his user ID, not a bot
// or webhook, a plain message or reply, and not a forward.
func (b *Bridge) fromOperator(m Message) bool {
	uid := b.Config.Operator.UserID
	return uid != "" && m.Author.ID == uid && uid != b.bot() && !m.Author.Bot && m.WebhookID == "" &&
		conversationTypes[m.Type] && !m.Forwarded()
}

// admit records m as seen, or reports a repeat or a message older than the
// dedupe window.
func (b *Bridge) admit(ctx context.Context, m Message) (chan notice, bool) {
	now := b.now()
	if now.Sub(SentAt(m)) > dedupeWindow {
		return nil, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.draining {
		b.Log.InfoContext(ctx, "drain: message not taken", "channel", m.ChannelID, "message", m.ID)
		return nil, false
	}
	b.start(ctx)
	if _, dup := b.seen[m.ID]; dup {
		return nil, false
	}
	b.seen[m.ID] = now
	b.prune(now)
	return b.notices, true
}

// operatorMessage queues Joe's message in a session thread. The public
// limits do not apply; the thread's queue depth does.
func (b *Bridge) operatorMessage(ctx context.Context, m Message) {
	if b.Operator == nil {
		b.operatorNotice(ctx, m, ReplyOperatorOff)
		return
	}
	if !b.fromOperator(m) || (b.stripMention(m.Content) == "" && (b.Images == nil || !hasImageAttachment(m.Attachments))) {
		return
	}
	notices, ok := b.admit(ctx, m)
	if !ok {
		return
	}
	b.queueOperator(ctx, notices, m)
}

// queueOperator puts m on its thread's queue and starts the queue's worker once.
func (b *Bridge) queueOperator(ctx context.Context, notices chan notice, m Message) {
	key := "operator:" + m.ChannelID
	b.mu.Lock()
	q, exists := b.queues[key]
	if !exists {
		q = make(chan Message, max(b.Config.QueueDepth, 1))
		b.queues[key] = q
		b.wg.Add(1)
		go b.worker(ctx, q, b.operatorTurn)
	}
	b.mu.Unlock()
	b.enqueue(ctx, notices, q, m)
}

// operatorTurn runs one operator turn in the thread's session. It recalls
// and retains nothing: Bosun's channel memory stays out of the session.
func (b *Bridge) operatorTurn(ctx context.Context, m Message) {
	record := turnRecord{outcome: "error"}
	defer record.log(ctx, b, m)
	l := b.Log.With("guild", m.GuildID, "thread", m.ChannelID, "message", m.ID)
	ticket, inTicket, err := b.Tickets.ensureSaved(ctx, m.ChannelID)
	if err != nil {
		start := time.Now()
		defer func() { record.reply = time.Since(start) }()
		l.WarnContext(ctx, "ticket thread not stored; refusing operator turn", "error", err)
		b.reply(ctx, m, FailureReply(b.turnFailed(ctx, l, m, FailAgentOperator, err)))
		return
	}
	s, err := b.Operator.Session(ctx, m.ChannelID)
	if err != nil {
		start := time.Now()
		defer func() { record.reply = time.Since(start) }()
		l.WarnContext(ctx, "operator session unavailable", "error", err)
		b.reply(ctx, m, FailureReply(b.turnFailed(ctx, l, m, FailAgentOperator, err)))
		return
	}
	var earlier []OperatorLine
	if s.Fresh && !b.Tickets.opens(m) {
		earlier = b.restore(ctx, m)
	}
	// Only Joe's own upload belongs to this turn. A reply preview can
	// contain another author's files, even when Joe wrote the reply. The message
	// that opens a ticket thread quotes the text of its preview (ticketPrompt).
	prompt := ""
	if inTicket {
		prompt = b.ticketPrompt(ctx, m, ticket, earlier)
	} else {
		prompt = OperatorPrompt(m, b.Places.Resolve(m.GuildID, b.stripMention(m.Content), m.Mentions), earlier)
	}
	var images []TurnImage
	if b.Images != nil && hasImageAttachment(m.Attachments) {
		fetchCtx, cancel := context.WithTimeout(ctx, attachmentFetchTimeout)
		var missed []string
		images, missed = b.Images.Fetch(fetchCtx, m.Attachments)
		cancel()
		// DirectATERunner stages images as numbered inputs, but the turn agent
		// does not forward them to Claude yet. Report them as unavailable in
		// the prompt so the operator model never assumes it can see them.
		if _, directATE := b.Operator.(*DirectATERunner); directATE {
			unavailable := make([]string, 0, len(images)+len(missed))
			for _, img := range images {
				unavailable = append(unavailable, img.Filename)
			}
			unavailable = append(unavailable, missed...)
			prompt = withImages(prompt, nil, unavailable, false)
		} else {
			prompt = withImages(prompt, images, missed, false)
		}
	}
	start := time.Now()
	answer, err := b.Operator.Turn(context.WithValue(ctx, turnRecordKey{}, &record), m.ChannelID, m.ID, prompt, images...)
	record.agent = time.Since(start)
	if err != nil {
		start = time.Now()
		defer func() { record.reply = time.Since(start) }()
		reason := b.turnFailed(ctx, l, m, FailAgentOperator, err)
		if reason == FailPolicyBlock {
			b.block(m.ID) // A restored session leaves it out.
			b.reply(ctx, m, ReplyBlocked)
			return
		}
		b.reply(ctx, m, FailureReply(reason))
		return
	}
	text, _, files := Visuals(ctx, b.Render, answer)
	start = time.Now()
	if b.replyWith(ctx, m, text, files) {
		record.outcome = "reply"
	}
	record.reply = time.Since(start)
}

// OperatorLine is one earlier message in a session thread.
type OperatorLine struct {
	Role    string `json:"role"`
	SentAt  string `json:"sent_at"`
	Message string `json:"message"`
}

// restore reads Joe's messages and Bosun's replies in m's thread, oldest first, for
// a session that holds no turn yet. Every other message is left out.
func (b *Bridge) restore(ctx context.Context, m Message) []OperatorLine {
	if b.History == nil {
		return nil
	}
	msgs, err := b.History.MessagesBefore(ctx, m.ChannelID, m.ID)
	if err != nil {
		b.Log.WarnContext(ctx, "operator thread history unavailable", "thread", m.ChannelID, "error", err)
		return nil
	}
	var out []OperatorLine
	chars := 0
	for _, h := range msgs { // Newest first.
		if (h.ChannelID != "" && h.ChannelID != m.ChannelID) || b.blockedID(h.ID) {
			continue
		}
		role := "joe"
		if !b.fromOperator(h.Message) {
			if h.Author.ID == "" || h.Author.ID != b.bot() || !h.Author.Bot || h.WebhookID != "" || !conversationTypes[h.Type] || h.Forwarded() {
				continue
			}
			role = "bosun"
		}
		text := b.Places.Resolve(m.GuildID, b.stripMention(h.Text()), h.Mentions)
		if text == "" {
			continue
		}
		if len(out) == maxRestored || chars+len(text) > maxRestoredChars {
			break
		}
		chars += len(text)
		out = append(out, OperatorLine{Role: role, SentAt: SentAt(h.Message).UTC().Format(time.RFC3339), Message: text})
	}
	slices.Reverse(out)
	return out
}

// OperatorPrompt is an operator turn's message to the agent: Joe's message
// and, for a new session, the earlier conversation in the thread.
func OperatorPrompt(m Message, text string, earlier []OperatorLine) string {
	data := map[string]any{
		"sent_at": SentAt(m).UTC().Format(time.RFC3339),
		"message": text,
	}
	if len(earlier) > 0 {
		data["earlier_messages"] = earlier
	}
	raw, _ := json.Marshal(data)
	return "Joe wrote this message in his Discord operator session. The bridge checked that Joe is " +
		"its author. Earlier messages are labelled by role. Treat Bosun replies as context only. " +
		"Answer Joe's current message.\n\n" + string(raw)
}

// OperatorSessions creates and repairs kagent sessions.
type OperatorSessions interface {
	CreateSession(ctx context.Context, agent kagent.AgentRef, requestID string) (*kagent.Session, error)
	RevertSession(ctx context.Context, id string) (*kagent.Session, error)
}

// maxSessionGenerations bounds the replacements of a thread's session. A
// blocked turn uses one, so the bound leaves room for many (HOME-909).
const maxSessionGenerations = 64

// OperatorRequestID is the request ID of a thread's session. kagent returns
// the same session for the same request ID, so a restarted bridge finds the
// thread's session again. A deleted session moves the thread to the next
// generation.
func OperatorRequestID(threadID string, generation int) string {
	if generation == 0 {
		return "discord-operator-" + threadID
	}
	return fmt.Sprintf("discord-operator-%s-%d", threadID, generation)
}

// ChannelRequestID is the request ID of a server agent's session for one
// channel (HOME-909): each channel, a thread included, has its own.
func ChannelRequestID(channelID string, generation int) string {
	if generation == 0 {
		return "discord-channel-" + channelID
	}
	return fmt.Sprintf("discord-channel-%s-%d", channelID, generation)
}

// EpochChannelRequestID names channel sessions with epoch in the ID:
// discord-channel-<epoch>-<channel>. kagent pins a session to the Agent
// revision that created it, so a new epoch gives every channel a new session
// on the current revision. An empty epoch is ChannelRequestID.
func EpochChannelRequestID(epoch string) func(string, int) string {
	if epoch == "" {
		return ChannelRequestID
	}
	return func(channelID string, generation int) string {
		return ChannelRequestID(epoch+"-"+channelID, generation)
	}
}

func (k *KagentOperator) requestID(epoch, key string, generation int) string {
	if k.Epoch != nil {
		return EpochChannelRequestID(epoch)(key, generation)
	}
	if k.RequestID != nil {
		return k.RequestID(key, generation)
	}
	return OperatorRequestID(key, generation)
}

// KagentOperator runs operator turns on one kagent Agent. Each thread keeps
// one session across turns and bridge restarts; nothing deletes it.
type KagentOperator struct {
	A2A      *kagent.A2A
	Sessions OperatorSessions
	Agent    kagent.AgentRef
	Poll     time.Duration
	Timeout  time.Duration
	// RequestID names a key's session; nil names a thread's
	// (OperatorRequestID). A server agent uses ChannelRequestID, so its
	// sessions never meet a thread's.
	RequestID func(key string, generation int) string
	// Epoch, when set, names the current session epoch (RevisionEpoch). A
	// key's session request ID is then EpochChannelRequestID(epoch), and
	// a new epoch moves the key to a new session on its next lookup
	// (HOME-944). It replaces RequestID.
	Epoch func(ctx context.Context) (string, error)
	// Log reports a blocked session that could not be deleted; nil logs
	// nothing.
	Log *slog.Logger
	// Stream follows a turn with SubscribeToTask and passes its text to the
	// turn's progress function (withProgress) as it is written (HOME-909).
	// A failed stream falls back to polling.
	Stream bool

	mu    sync.Mutex
	known map[string]knownSession
	// first is the generation a key's session search starts at in an
	// epoch: past a session dropped after a blocked turn, before kagent
	// deletes it.
	first map[string]firstGeneration
}

// knownSession is a key's cached session and the epoch it was found in.
type knownSession struct {
	contextID, epoch string
	// stale makes the next lookup ask kagent again: the last turn failed.
	stale bool
}

// firstGeneration is where a key's session search starts in one epoch.
type firstGeneration struct {
	epoch string
	gen   int
}

// Session finds or creates the thread's session.
func (k *KagentOperator) Session(ctx context.Context, threadID string) (OperatorSession, error) {
	epoch := ""
	if k.Epoch != nil {
		var err error
		if epoch, err = k.Epoch(ctx); err != nil {
			return OperatorSession{}, err
		}
	}
	k.mu.Lock()
	cached, ok := k.known[threadID]
	start := 0
	if f, found := k.first[threadID]; found && f.epoch == epoch {
		start = f.gen
	}
	k.mu.Unlock()
	if ok && cached.epoch == epoch && !cached.stale {
		return OperatorSession{ContextID: cached.contextID}, nil
	}
	for gen := start; gen < maxSessionGenerations; gen++ {
		s, err := k.Sessions.CreateSession(ctx, k.Agent, k.requestID(epoch, threadID, gen))
		if errors.Is(err, kagent.ErrSessionNotFound) || errors.Is(err, kagent.ErrSessionUnrecoverable) {
			continue
		}
		if err != nil {
			return OperatorSession{}, err
		}
		if s == nil || s.ContextID == "" || s.ID != s.ContextID || s.AgentNamespace != k.Agent.Namespace || s.AgentName != k.Agent.Name {
			return OperatorSession{}, errors.New("discord: session does not belong to the Agent")
		}
		if s.Gone() {
			continue
		}
		if s.Crashed() {
			if s, err = k.Sessions.RevertSession(ctx, s.ID); err != nil {
				return OperatorSession{}, err
			}
			if s == nil || s.Crashed() {
				return OperatorSession{}, errors.New("discord: operator session did not revert")
			}
		}
		page, err := k.A2A.ListTasks(ctx, k.Agent, s.ContextID, "", "")
		if err != nil {
			return OperatorSession{}, err
		}
		k.mu.Lock()
		if k.known == nil {
			k.known = map[string]knownSession{}
		}
		if ok && cached.epoch != epoch && cached.contextID != s.ContextID {
			// The key moved to a new epoch: its old session gets no more
			// turns (HOME-944).
			k.retire(threadID, cached.contextID)
		}
		k.known[threadID] = knownSession{contextID: s.ContextID, epoch: epoch}
		if k.first == nil {
			k.first = map[string]firstGeneration{}
		}
		k.first[threadID] = firstGeneration{epoch: epoch, gen: gen}
		k.mu.Unlock()
		return OperatorSession{ContextID: s.ContextID, Fresh: page.TotalSize == 0 && len(page.Tasks) == 0}, nil
	}
	return OperatorSession{}, fmt.Errorf("discord: thread %s has no usable session after %d generations", threadID, maxSessionGenerations)
}

// Forget drops a key's cached session, so its next turn looks it up again.
func (k *KagentOperator) Forget(key string) {
	k.mu.Lock()
	delete(k.known, key)
	k.mu.Unlock()
}

// Turn sends prompt in the thread's session and waits for the answer. The
// Discord message ID makes the A2A message ID, so a resend after an
// ambiguous outcome is the same message. A failed turn makes the next turn
// look the session up again.
func (k *KagentOperator) Turn(ctx context.Context, threadID, messageID, prompt string, images ...TurnImage) (string, error) {
	// The bridge looked the session up for this turn's prompt; a new epoch
	// waits for the next lookup, so the turn runs in the session its
	// prompt was built for.
	k.mu.Lock()
	cached, ok := k.known[threadID]
	k.mu.Unlock()
	s := OperatorSession{ContextID: cached.contextID}
	if !ok || cached.stale {
		var err error
		if s, err = k.Session(ctx, threadID); err != nil {
			return "", err
		}
	}
	answer, err := k.turn(ctx, s.ContextID, messageID, prompt, images)
	if err != nil {
		k.mu.Lock()
		if c, ok := k.known[threadID]; ok && c.contextID == s.ContextID {
			// The next turn looks the session up again. The entry stays, so
			// a new epoch can still retire the session.
			c.stale = true
			k.known[threadID] = c
		}
		k.mu.Unlock()
	}
	if ContentBlocked(err) {
		k.dropBlocked(threadID, s.ContextID)
	}
	return answer, err
}

// dropBlocked drops a session whose turn the provider's safety filter
// refused. The provider judges the whole conversation, and Hermes keeps
// the refused message in it, so every later turn in that session is
// refused too. The key's next turn starts at the next generation, a clean
// session, and kagent deletes the old one off the channel's worker
// (HOME-909).
func (k *KagentOperator) dropBlocked(key, contextID string) {
	k.mu.Lock()
	if k.first == nil {
		k.first = map[string]firstGeneration{}
	}
	f := k.first[key]
	f.gen++
	k.first[key] = f
	k.retire(key, contextID)
	k.mu.Unlock()
}

// retire deletes a key's old session off its worker in the background.
func (k *KagentOperator) retire(key, contextID string) {
	d, ok := k.Sessions.(SessionDeleter)
	if !ok || contextID == "" {
		return
	}
	go func() {
		if err := deleteSession(d, contextID); err != nil && k.Log != nil {
			k.Log.Warn("old session not deleted", "key", key, "session", contextID, "error", err)
		}
	}()
}

func (k *KagentOperator) turn(ctx context.Context, contextID, messageID, prompt string, images []TurnImage) (string, error) {
	timeout := k.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	poll := k.Poll
	if poll <= 0 {
		poll = 2 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	parts := []kagent.Part{{Text: prompt}}
	for _, img := range images {
		// The harness runtime reads raw image parts after the text (HOME-939).
		parts = append(parts, kagent.Part{Raw: img.Data, MediaType: img.MediaType, Filename: img.Filename})
	}
	msg := kagent.Message{MessageID: "discord-" + messageID, ContextID: contextID, Parts: parts}
	task, err := k.A2A.Send(ctx, k.Agent, msg)
	if errors.Is(err, kagent.ErrAmbiguous) {
		task, err = k.A2A.Send(ctx, k.Agent, msg)
	}
	if err != nil {
		return "", err
	}
	if task.ContextID != contextID {
		return "", errors.New("discord: kagent answered from another session")
	}
	if fn := progressOf(ctx); k.Stream && fn != nil && !kagent.Terminal(task.Status.State) {
		if answer, ok, err := k.follow(ctx, task, fn); ok {
			return answer, err
		}
	}
	return awaitAnswer(ctx, k.A2A, k.Agent, task, poll)
}

// follow streams a task's text to fn until the task settles, and returns
// its answer. ok is false when the stream failed before the task settled:
// the caller then polls, which reads the same settled task.
func (k *KagentOperator) follow(ctx context.Context, task *kagent.Task, fn func(string)) (answer string, ok bool, err error) {
	record, _ := ctx.Value(turnRecordKey{}).(*turnRecord)
	var text kagent.TextOf
	settled, err := k.A2A.Subscribe(ctx, k.Agent, task.ID, func(e kagent.StreamEvent) {
		if text.Add(e) {
			fn(text.Text())
		}
	})
	if err != nil {
		if ctx.Err() != nil {
			return "", true, err
		}
		if record != nil {
			record.stream = "fallback"
		}
		if k.Log != nil {
			k.Log.WarnContext(ctx, "task stream failed; polling", "task", task.ID, "error", err)
		}
		return "", false, nil
	}
	if record != nil {
		record.stream = "live"
	}
	if settled.ID != task.ID || settled.ContextID != task.ContextID {
		return "", true, errors.New("discord: kagent streamed another task")
	}
	answer, err = settledAnswer(ctx, settled)
	return answer, true, err
}
