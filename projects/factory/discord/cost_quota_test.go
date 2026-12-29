package discord

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

var costStart = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

// fakeUsage is a UsageStore in memory, with one row for each attempt. While down
// is set, each call fails. While lost is set, a write arrives and its answer does
// not. A read waits for gate, when it is set.
type fakeUsage struct {
	mu         sync.Mutex
	down, lost bool
	rows       []archive.TurnUsage
	gate       chan struct{}
}

func (f *fakeUsage) RecordTurnUsage(_ context.Context, u archive.TurnUsage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return errors.New("database away")
	}
	if !slices.ContainsFunc(f.rows, func(r archive.TurnUsage) bool { return r.AttemptID == u.AttemptID }) {
		f.rows = append(f.rows, u)
	}
	if f.lost {
		return errors.New("connection lost")
	}
	return nil
}

func (f *fakeUsage) SpendSince(ctx context.Context, user string, since time.Time) ([]archive.Spend, error) {
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, errors.New("database away")
	}
	var out []archive.Spend
	for _, u := range f.rows {
		if u.At.After(since) && (user == "" || u.UserID == user) {
			out = append(out, archive.Spend{At: u.At, UserID: u.UserID, CostMicros: u.CostMicros})
		}
	}
	return out, nil
}

func (f *fakeUsage) set(down bool) {
	f.mu.Lock()
	f.down = down
	f.mu.Unlock()
}

func (f *fakeUsage) saved() []archive.TurnUsage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.rows)
}

func costLimiter(user, global int64, store UsageStore) *CostLimiter {
	c := NewCostLimiter(Config{
		UserCostLimit:   CostLimit{Micros: user, Window: 24 * time.Hour},
		GlobalCostLimit: CostLimit{Micros: global, Window: 24 * time.Hour},
	}, store, quiet)
	c.Now = func() time.Time { return costStart }
	return c
}

func cost(at time.Time, user, message string, micros int64) archive.TurnUsage {
	return archive.TurnUsage{At: at, UserID: user, GuildID: guild, MessageID: message, CostMicros: micros}
}

// invariant: HOME-2799-2
func TestAUserAtTheCostLimitWaitsUntilEnoughSpendLeavesTheWindow(t *testing.T) {
	c, ctx := costLimiter(100_000, 0, nil), context.Background()
	c.Settle(ctx, cost(costStart, "u1", "1", 2_000))
	c.Settle(ctx, cost(costStart.Add(time.Hour), "u1", "2", 90_000))
	c.Settle(ctx, cost(costStart.Add(2*time.Hour), "u1", "3", 8_000))
	now := costStart.Add(3 * time.Hour)
	ok, retry := c.Reserve(now, "4", "u1", false)
	// Without the first turn the user still has only 2,000 left.
	if want := costStart.Add(25 * time.Hour); ok || !retry.Equal(want) {
		t.Fatalf("Reserve = %t, %s; want refused until %s", ok, retry, want)
	}
	if ok, _ := c.Reserve(now, "5", "u2", false); !ok {
		t.Error("another user was refused")
	}
	if ok, _ := c.Reserve(now, "6", "u1", true); !ok {
		t.Error("the operator was refused at the user limit")
	}
	if ok, _ := c.Reserve(retry.Add(-time.Second), "7", "u1", false); ok {
		t.Error("a turn before the retry time was allowed")
	}
	if ok, _ := c.Reserve(retry, "8", "u1", false); !ok {
		t.Error("the turn at the retry time was refused")
	}
}

// invariant: HOME-2799-2
func TestTheGlobalCostLimitAlsoBindsTheOperator(t *testing.T) {
	c := costLimiter(0, 100_000, nil)
	c.Settle(context.Background(), cost(costStart, "u1", "1", 60_000))
	c.Settle(context.Background(), cost(costStart, "u2", "2", 39_000))
	for _, operator := range []bool{false, true} {
		if ok, retry := c.Reserve(costStart, "3", "u3", operator); ok || !retry.Equal(costStart.Add(24*time.Hour)) {
			t.Errorf("operator %t: Reserve = %t, %s", operator, ok, retry)
		}
	}
}

// invariant: HOME-2799-2
func TestTurnsAtTheSameTimeCannotPassTheLimitTogether(t *testing.T) {
	c := costLimiter(3*turnReserveMicros, 5*turnReserveMicros, nil)
	var wg sync.WaitGroup
	var mu sync.Mutex
	allowed := map[string]int{}
	for i := range 40 {
		wg.Go(func() {
			user := []string{"u1", "u2"}[i%2]
			if ok, retry := c.Reserve(costStart, string(rune('a'+i)), user, false); ok {
				mu.Lock()
				allowed[user]++
				mu.Unlock()
			} else if !retry.IsZero() {
				t.Errorf("retry = %s, but only the turns in flight fill the limit", retry)
			}
		})
	}
	wg.Wait()
	if n := allowed["u1"] + allowed["u2"]; n != 5 || max(allowed["u1"], allowed["u2"]) != 3 {
		t.Fatalf("allowed %v, want 5 turns and at most 3 of a user", allowed)
	}
}

func TestATurnThatEndsGivesBackItsHold(t *testing.T) {
	c := costLimiter(turnReserveMicros, 0, nil)
	refused := func(id string) bool { ok, _ := c.Reserve(costStart, id, "u1", false); return !ok }
	if refused("1") || !refused("2") {
		t.Fatal("the limit has room for one turn at a time")
	}
	c.Release("2") // It holds nothing.
	if !refused("2") {
		t.Fatal("a refused turn gave back another turn's hold")
	}
	c.Release("1")
	if refused("3") {
		t.Fatal("a released hold still counts")
	}
	c.Settle(context.Background(), cost(costStart, "u1", "3", 0)) // It failed for free.
	if refused("4") {
		t.Fatal("a turn without a cost still counts")
	}
	c.Settle(context.Background(), cost(costStart, "u1", "4", 1))
	if !refused("5") {
		t.Fatal("the cost of a turn does not count")
	}

	// A limit under the usual hold still allows a turn.
	small := costLimiter(10, 0, nil)
	if ok, _ := small.Reserve(costStart, "1", "u1", false); !ok {
		t.Error("a small limit allows no turn at all")
	}
}

func TestNoCostLimitAllowsEachTurn(t *testing.T) {
	var none *CostLimiter
	none.Release("1")
	none.Settle(context.Background(), cost(costStart, "u1", "1", 1))
	none.Run(context.Background())
	unlimited := costLimiter(0, 0, nil)
	unlimited.Settle(context.Background(), cost(costStart, "u1", "1", 1<<40))
	for _, c := range []*CostLimiter{none, unlimited} {
		if ok, _ := c.Reserve(costStart, "2", "u1", false); !ok {
			t.Error("a turn was refused")
		}
	}
}

// invariant: HOME-2799-2
func TestARestartKeepsTheSpend(t *testing.T) {
	ctx, store := context.Background(), &fakeUsage{}
	first := costLimiter(100_000, 1_000_000, store)
	first.Settle(ctx, cost(costStart.Add(-time.Hour), "u1", "1", 98_000))
	if err := first.sync(ctx); err != nil {
		t.Fatal(err)
	}
	second := costLimiter(100_000, 1_000_000, store)
	// This turn ends before the database connects. It counts once.
	second.Settle(ctx, cost(costStart, "u2", "2", 94_000))
	if err := second.sync(ctx); err != nil {
		t.Fatal(err)
	}
	if ok, retry := second.Reserve(costStart, "3", "u1", false); ok || !retry.Equal(costStart.Add(23*time.Hour)) {
		t.Errorf("Reserve = %t, %s; want the limit of the earlier process", ok, retry)
	}
	if ok, _ := second.Reserve(costStart, "4", "u2", false); !ok {
		t.Error("the turn before the connection counts twice")
	}
	if rows := store.saved(); len(rows) != 2 {
		t.Errorf("rows = %+v, want one for each turn", rows)
	}
}

// invariant: HOME-2799-2
func TestTheLimitsHoldWhileTheDatabaseIsAway(t *testing.T) {
	ctx, store := context.Background(), &fakeUsage{}
	c := costLimiter(100_000, 0, store)
	if err := c.sync(ctx); err != nil {
		t.Fatal(err)
	}
	store.set(true)
	for i, id := range []string{"1", "2"} {
		c.Settle(ctx, cost(costStart.Add(time.Duration(i)*time.Minute), "u1", id, 49_000))
		if c.sync(ctx) == nil {
			t.Fatal("the write did not fail")
		}
	}
	if ok, _ := c.Reserve(costStart.Add(time.Hour), "3", "u1", false); ok {
		t.Error("spend that is not saved does not count")
	}
	if ok, _ := c.Reserve(costStart.Add(time.Hour), "3", "u2", false); !ok {
		t.Error("a user with room was refused, but the earlier spend is known")
	}
	store.set(false)
	if err := c.sync(ctx); err != nil {
		t.Fatal(err)
	}
	rows := store.saved()
	if len(rows) != 2 || rows[0].MessageID != "1" || rows[1].MessageID != "2" {
		t.Errorf("rows = %+v, want both turns in order", rows)
	}
	if ok, _ := c.Reserve(costStart.Add(time.Hour), "4", "u1", false); ok {
		t.Error("the limit opened when the database came back")
	}
}

// A restart must not give a user a new budget while the database connects.
// invariant: HOME-2799-2
func TestNoLimitedTurnStartsBeforeTheEarlierSpendIsRead(t *testing.T) {
	store := &fakeUsage{gate: make(chan struct{}), rows: []archive.TurnUsage{cost(costStart.Add(-time.Hour), "spent", "0", 100_000)}}
	c := costLimiter(100_000, 1_000_000, store)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx) }()
	defer func() { cancel(); <-done }()

	for user, operator := range map[string]bool{"spent": false, "fresh": false, "joe": true} {
		if ok, retry := c.Reserve(costStart, "1", user, operator); ok || !retry.IsZero() {
			t.Errorf("%s: Reserve = %t, %s before the earlier spend is read", user, ok, retry)
		}
	}
	if len(c.held) != 0 {
		t.Errorf("a refused turn holds %+v", c.held)
	}
	if c.WaitLoaded(ctx, 10*time.Millisecond) {
		t.Error("WaitLoaded reports the spend as read")
	}

	close(store.gate)
	if !c.WaitLoaded(ctx, 5*time.Second) {
		t.Fatal("the earlier spend was not read")
	}
	if ok, retry := c.Reserve(costStart, "2", "spent", false); ok || !retry.Equal(costStart.Add(23*time.Hour)) {
		t.Errorf("the user with no budget left: Reserve = %t, %s", ok, retry)
	}
	if ok, _ := c.Reserve(costStart, "3", "fresh", false); !ok {
		t.Error("a user with a full budget was refused")
	}
}

func TestATurnWithoutALimitNeedsNoEarlierSpend(t *testing.T) {
	away := &fakeUsage{down: true}
	ctx := context.Background()
	if ok, _ := costLimiter(0, 0, away).Reserve(costStart, "1", "u1", false); !ok {
		t.Error("a turn was refused without a limit")
	}
	if ok, _ := costLimiter(100_000, 0, away).Reserve(costStart, "1", "joe", true); !ok {
		t.Error("the operator was refused, but only users have a limit")
	}
	var none *CostLimiter
	for name, c := range map[string]*CostLimiter{"nil": none, "no limit": costLimiter(0, 0, away), "no store": costLimiter(1, 1, nil)} {
		if !c.WaitLoaded(ctx, 0) {
			t.Errorf("%s: WaitLoaded waits for nothing", name)
		}
	}
}

// The database kept the turn, and the bridge did not get the answer.
func TestAWriteThatIsTriedAgainStaysOneRow(t *testing.T) {
	ctx, store := context.Background(), &fakeUsage{lost: true}
	c := costLimiter(100_000, 0, store)
	// Two paid attempts at one message.
	c.Settle(ctx, cost(costStart, "u1", "1", 10))
	c.Settle(ctx, cost(costStart, "u1", "1", 20))
	for range 2 {
		if c.sync(ctx) == nil {
			t.Fatal("the lost answer is no error")
		}
	}
	if rows := store.saved(); len(rows) != 1 || rows[0].CostMicros != 10 {
		t.Fatalf("rows = %+v, want the first attempt once", rows)
	}
	store.mu.Lock()
	store.lost = false
	store.mu.Unlock()
	if err := c.sync(ctx); err != nil {
		t.Fatal(err)
	}
	rows := store.saved()
	if len(rows) != 2 || rows[1].CostMicros != 20 || rows[0].AttemptID == "" || rows[0].AttemptID == rows[1].AttemptID {
		t.Errorf("rows = %+v, want one for each attempt", rows)
	}
}

func TestRunWarnsAndWritesWhatIsLeftAtTheEnd(t *testing.T) {
	store := &fakeUsage{down: true}
	c := costLimiter(100_000, 0, store)
	var out bytes.Buffer
	c.Log = slog.New(slog.NewTextHandler(&out, nil))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx) }()
	// Each wake-up is one attempt. The channel holds one, so the last send comes
	// after the attempt that warns.
	for range usageWarnAfter + 1 {
		c.wake <- struct{}{}
	}
	c.Settle(ctx, cost(costStart, "u1", "1", 5))
	store.set(false)
	cancel()
	<-done
	if rows := store.saved(); len(rows) != 1 || rows[0].CostMicros != 5 {
		t.Errorf("rows = %+v, want the last turn", rows)
	}
	if n := strings.Count(out.String(), "turn usage store unavailable"); n != 1 {
		t.Errorf("%d warnings, want 1:\n%s", n, out.String())
	}
}

// costAgent is an agent whose turns cost micros, also when they fail.
type costAgent struct {
	fakeAgent
	micros int64
}

func (a *costAgent) Turn(ctx context.Context, id, prompt string) (string, error) {
	r := ctx.Value(turnRecordKey{}).(*turnRecord)
	r.model, r.inputTokens, r.outputTokens, r.costMicros = "m", 11, 7, a.micros
	return a.fakeAgent.Turn(ctx, id, prompt)
}

func TestABridgeTurnSettlesItsCostAlsoWhenItFails(t *testing.T) {
	for name, fail := range map[string]error{"answered": nil, "failed": errors.New("no")} {
		t.Run(name, func(t *testing.T) {
			b, _, _ := newBridge(&fakeAgent{})
			b.Agent = &costAgent{fakeAgent: fakeAgent{answer: "ok", err: fail}, micros: 42}
			store := &fakeUsage{}
			b.Costs = NewCostLimiter(Config{UserCostLimit: CostLimit{100_000, 24 * time.Hour}}, store, quiet)
			b.Costs.Now = b.Now
			if err := b.Costs.sync(context.Background()); err != nil {
				t.Fatal(err)
			}
			if ok, _ := b.Costs.Reserve(b.now(), "1", "u1", false); !ok {
				t.Fatal("no room for the turn")
			}
			b.Turn(context.Background(), tagged("1", "hi"))
			if len(b.Costs.held) != 0 {
				t.Errorf("held = %+v after the turn", b.Costs.held)
			}
			if err := b.Costs.sync(context.Background()); err != nil {
				t.Fatal(err)
			}
			want := archive.TurnUsage{At: b.now(), UserID: "u1", GuildID: guild, ChannelID: channel, MessageID: "1", Kind: "turn", Model: "m", InputTokens: 11, OutputTokens: 7, CostMicros: 42}
			rows := store.saved()
			if len(rows) == 1 {
				want.AttemptID = rows[0].AttemptID
			}
			if len(rows) != 1 || rows[0] != want || want.AttemptID == "" {
				t.Errorf("rows = %+v, want %+v", rows, want)
			}
		})
	}
}

// A turn over the cost limit gets the limit reply and takes no place in the
// other limits. A turn that those refuse gives back its hold.
func TestAQueuedTurnNeedsRoomInEveryLimit(t *testing.T) {
	agent := &fakeAgent{answer: "ok"}
	b, _, rep := newBridge(agent) // Two turns an hour for a user.
	b.Costs = NewCostLimiter(Config{UserCostLimit: CostLimit{100_000, 24 * time.Hour}}, nil, quiet)
	b.Costs.Settle(context.Background(), cost(b.now(), "u1", "0", 99_000))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.Handle(ctx, tagged("1", "hi"))
	b.mu.Lock()
	turns := len(b.turns["user:u1"])
	b.mu.Unlock()
	if turns != 0 {
		t.Errorf("a turn over the cost limit counts as %d turns", turns)
	}

	b.Costs.mu.Lock()
	b.Costs.spent = nil
	b.Costs.mu.Unlock()
	for _, id := range []string{"2", "3", "4"} {
		b.Handle(ctx, tagged(id, "hi"))
	}
	waitTurns(agent, 2)
	b.Drain(5 * time.Second)
	cancel()
	b.Wait()
	if len(agent.prompts) != 2 {
		t.Errorf("%d turns, want 2", len(agent.prompts))
	}
	limited := 0
	for _, r := range rep.sent {
		if limitReply(replyText(r)) {
			limited++
		}
	}
	if limited != 2 {
		t.Errorf("%d limit replies, want one for the cost and one for the count", limited)
	}
	if len(b.Costs.held) != 0 {
		t.Errorf("held = %+v with no turn left", b.Costs.held)
	}
}

// A message that finds the queue full gets the busy reply and uses up nothing.
func TestABusyChannelUsesUpNoLimit(t *testing.T) {
	const depth = 3
	agent := &gatedAgent{fakeAgent: fakeAgent{answer: "ok"}, started: make(chan struct{}, 8), release: make(chan struct{})}
	b, _, rep := newBridge(&agent.fakeAgent)
	b.Agent = agent
	b.Config.QueueDepth = depth
	limit := Limit{Count: 100, Window: time.Hour}
	b.Config.UserLimit, b.Config.GuildLimit, b.Config.GlobalLimit = limit, limit, limit
	b.Costs = NewCostLimiter(Config{UserCostLimit: CostLimit{1_000_000, 24 * time.Hour}, GlobalCostLimit: CostLimit{1_000_000, 24 * time.Hour}}, nil, quiet)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	used := func() (counts [3]int, held int) {
		b.mu.Lock()
		for i, key := range []string{"user:u1", "guild:" + guild, "global"} {
			counts[i] = len(b.turns[key])
		}
		b.mu.Unlock()
		b.Costs.mu.Lock()
		defer b.Costs.mu.Unlock()
		return counts, len(b.Costs.held)
	}
	check := func(when string) {
		t.Helper()
		const n = depth + 1
		if counts, held := used(); counts != [3]int{n, n, n} || held != n {
			t.Errorf("%s: counts %v, holds %d; want %d of each", when, counts, held, n)
		}
	}

	b.Handle(ctx, tagged("1", "hi"))
	<-agent.started // The worker has the first turn, so the queue is empty.
	for _, id := range []string{"2", "3", "4"} {
		b.Handle(ctx, tagged(id, "hi"))
	}
	check("one turn runs and the queue is full")
	b.Handle(ctx, tagged("5", "hi"))
	waitFor(t, func() bool {
		rep.mu.Lock()
		defer rep.mu.Unlock()
		return len(rep.sent) == 1
	})
	rep.mu.Lock()
	busy := replyText(rep.sent[0])
	rep.mu.Unlock()
	if busy != ReplyBusy {
		t.Errorf("reply = %q, want %q", busy, ReplyBusy)
	}
	check("after the busy reply")
	// Joe's replays use up nothing either.
	if b.reserveTurn(ctx, tagged("6", "hi")) {
		t.Error("a replay was queued on a full queue")
	}
	check("after a replay")

	close(agent.release)
	if !b.Drain(5 * time.Second) {
		t.Fatal("the turns did not end")
	}
	cancel()
	b.Wait()
	if len(agent.prompts) != depth+1 {
		t.Errorf("%d turns, want %d", len(agent.prompts), depth+1)
	}
	if _, held := used(); held != 0 {
		t.Errorf("%d holds with no turn left", held)
	}
}

// Messages for one channel arrive at the same time. Each one runs, or it uses up
// nothing.
func TestConcurrentMessagesUseUpOnlyTheTurnsThatRun(t *testing.T) {
	agent := &gatedAgent{fakeAgent: fakeAgent{answer: "ok"}, started: make(chan struct{}, 64), release: make(chan struct{})}
	b, _, _ := newBridge(&agent.fakeAgent)
	b.Agent = agent
	b.Config.QueueDepth = 2
	b.Config.UserLimit = Limit{Count: 100, Window: time.Hour}
	b.Costs = NewCostLimiter(Config{UserCostLimit: CostLimit{1_000_000, 24 * time.Hour}}, nil, quiet)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.start(ctx)
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			m := tagged(strconv.Itoa(i), "hi")
			if i%2 == 0 {
				b.reserveTurn(ctx, m)
			} else {
				b.queueTurn(ctx, b.notices, m, false)
			}
		})
	}
	wg.Wait()
	b.Costs.mu.Lock()
	held := len(b.Costs.held)
	b.Costs.mu.Unlock()
	close(agent.release)
	b.Drain(5 * time.Second)
	cancel()
	b.Wait()
	if len(agent.prompts) != held || held < 2 {
		t.Errorf("%d turns ran and %d held the limit", len(agent.prompts), held)
	}
}

// Joe's 🥊 and 🔄 replays enter through reserveTurn.
func TestAReplayedTurnNeedsRoomInTheGlobalCostLimit(t *testing.T) {
	b, _, _ := newBridge(&fakeAgent{answer: "ok"})
	b.Config.QueueDepth = 1
	b.Config.GlobalLimit = Limit{Count: 1, Window: time.Hour}
	b.Costs = NewCostLimiter(Config{GlobalCostLimit: CostLimit{100_000, 24 * time.Hour}}, nil, quiet)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b.start(ctx)
	b.Costs.Settle(ctx, cost(b.now(), "u9", "0", 99_000))
	if b.reserveTurn(ctx, tagged("1", "hi")) || len(b.turns["global"]) != 0 {
		t.Error("a replay over the cost limit was queued or counted")
	}
	b.Costs.spent = nil
	b.turns["global"] = []time.Time{b.now()}
	if b.reserveTurn(ctx, tagged("2", "hi")) || len(b.Costs.held) != 0 {
		t.Errorf("a replay over the turn limit was queued, or holds %+v", b.Costs.held)
	}
	b.turns["global"] = nil
	if !b.reserveTurn(ctx, tagged("3", "hi")) || len(b.turns["global"]) != 1 {
		t.Error("a replay with room was refused")
	}
	b.Wait()
}
