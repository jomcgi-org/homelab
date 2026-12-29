package discord

import (
	"context"
	"crypto/rand"
	"log/slog"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

// Cost limits (HOME-2799). Any member of an allowlisted server can start a
// turn, so the bridge bounds what one user and what everybody together spends
// in a sliding window.
//
//	queueTurn -> Reserve -> refused: the limit reply, and no turn is counted
//	                     -> held: Bridge.Turn -> Settle(cost) -> spent
//	Run: history <- discord_turn_usage (once), then spent -> discord_turn_usage
//
// Reserve runs on the gateway's reader, so it reads memory only and never waits
// for the database. That memory is complete: one bridge runs at a time, it
// reads the earlier turns of the window when the database connects, and it adds
// each turn of its own. Until it has read the earlier turns, Reserve refuses
// each turn that has a limit, because it cannot know what is left. When the
// database goes away later, the limits hold for what this process knows, and Run
// writes the turns when it is back.

// CostLimit allows turns that cost up to Micros, in millionths of a US dollar,
// per Window. The zero CostLimit limits nothing.
type CostLimit struct {
	Micros int64
	Window time.Duration
}

const (
	// turnReserveMicros is what a turn holds of each limit while it waits and
	// runs, so turns at the same time cannot pass a limit together. One call of
	// the deployed model costs less. A turn that asks a peer or searches the web,
	// and a research run, can cost more, and Settle counts the real cost.
	turnReserveMicros = 5000
	// maxUnsaved bounds the turns that wait for the database.
	maxUnsaved = 1000
	// usageSyncEvery is how often Run tries work that failed, and
	// usageSyncTimeout bounds one attempt.
	usageSyncEvery   = 2 * time.Second
	usageSyncTimeout = 5 * time.Second
	// usageWarnAfter failed attempts in a row give a warning, and so does each
	// usageWarnEvery after that. The database connects after the bridge starts,
	// so the first attempts can fail.
	usageWarnAfter = 5
	usageWarnEvery = 30
)

// UsageStore keeps each paid turn across restarts (archive.Store).
type UsageStore interface {
	RecordTurnUsage(ctx context.Context, u archive.TurnUsage) error
	SpendSince(ctx context.Context, userID string, since time.Time) ([]archive.Spend, error)
}

// CostLimiter bounds the cost of turns. A nil CostLimiter allows every turn.
type CostLimiter struct {
	User, Global CostLimit
	// Store is set before Run; nil keeps the turns in memory only.
	Store UsageStore
	Log   *slog.Logger
	Now   func() time.Time

	mu sync.Mutex
	// spent has the turns of the longer window, oldest first.
	spent []archive.Spend
	// held has one entry for each turn that waits or runs.
	held []heldTurn
	// unsaved has the turns that the store does not have yet. The store gets
	// none before loaded, so the history that it returns has no turn of this
	// process.
	unsaved []archive.TurnUsage
	// loaded closes when the store's history is in spent.
	loaded chan struct{}
	wake   chan struct{}
}

type heldTurn struct{ messageID, userID string }

// NewCostLimiter returns the limiter of a policy.
func NewCostLimiter(c Config, store UsageStore, log *slog.Logger) *CostLimiter {
	return &CostLimiter{
		User: c.UserCostLimit, Global: c.GlobalCostLimit, Store: store, Log: log,
		loaded: make(chan struct{}), wake: make(chan struct{}, 1),
	}
}

func (c *CostLimiter) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Reserve holds a part of the limits for a turn, or reports that a limit is
// reached and when a turn is next allowed: the zero time when only the turns in
// flight fill the limit, or when the earlier turns are not read yet. The
// operator's turns skip the user limit, as in Bridge.take. Each Reserve that
// succeeds needs a Settle or a Release.
// invariant: HOME-2799-2
func (c *CostLimiter) Reserve(now time.Time, messageID, userID string, operator bool) (ok bool, retry time.Time) {
	if c == nil {
		return true, time.Time{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if (c.Global.Micros > 0 || (!operator && c.User.Micros > 0)) && !c.ready() {
		return false, time.Time{}
	}
	c.prune(now)
	ok, retry = c.fits(now, c.Global, "")
	if !operator {
		userOK, userRetry := c.fits(now, c.User, userID)
		ok = ok && userOK
		if userRetry.After(retry) {
			retry = userRetry
		}
	}
	if ok {
		c.held = append(c.held, heldTurn{messageID, userID})
	}
	return ok, retry
}

// ready reports whether the limiter knows the spend of earlier processes.
func (c *CostLimiter) ready() bool {
	if c.Store == nil {
		return true
	}
	select {
	case <-c.loaded:
		return true
	default:
		return false
	}
}

// WaitLoaded waits until Run has read the earlier turns, for limit at most, and
// reports whether each turn can be checked. It does not wait when nothing needs
// the earlier turns.
func (c *CostLimiter) WaitLoaded(ctx context.Context, limit time.Duration) bool {
	if c == nil || (c.User.Micros <= 0 && c.Global.Micros <= 0) || c.ready() {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	select {
	case <-c.loaded:
		return true
	case <-ctx.Done():
		return false
	}
}

// fits reports whether one more turn stays inside limit, which counts the turns
// of userID, or every turn when it is empty. Otherwise it returns when enough of
// the oldest spend leaves the window. c.mu is held.
func (c *CostLimiter) fits(now time.Time, limit CostLimit, userID string) (bool, time.Time) {
	if limit.Micros <= 0 {
		return true, time.Time{}
	}
	reserve := min(turnReserveMicros, limit.Micros)
	used := reserve
	for _, h := range c.held {
		if userID == "" || h.userID == userID {
			used += reserve
		}
	}
	var recent []archive.Spend
	for _, s := range c.spent {
		if (userID == "" || s.UserID == userID) && now.Sub(s.At) < limit.Window {
			recent = append(recent, s)
			used += s.CostMicros
		}
	}
	if used <= limit.Micros {
		return true, time.Time{}
	}
	for _, s := range recent {
		if used -= s.CostMicros; used <= limit.Micros {
			return false, s.At.Add(limit.Window)
		}
	}
	return false, time.Time{}
}

// Release gives back what Reserve held for a turn that does not run.
func (c *CostLimiter) Release(messageID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.release(messageID)
}

// release drops one hold of messageID; a turn without one changes nothing.
// c.mu is held.
func (c *CostLimiter) release(messageID string) {
	for i, h := range c.held {
		if h.messageID == messageID {
			c.held = append(c.held[:i:i], c.held[i+1:]...)
			return
		}
	}
}

// Settle ends a turn: it gives back the hold and counts what the turn cost, also
// when it failed.
func (c *CostLimiter) Settle(ctx context.Context, u archive.TurnUsage) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.release(u.MessageID)
	if u.CostMicros <= 0 {
		return
	}
	// One ID for each paid attempt: a write that is tried again stays one row, and
	// two attempts at one message stay two.
	u.AttemptID = rand.Text()
	c.spent = append(c.spent, archive.Spend{At: u.At, UserID: u.UserID, CostMicros: u.CostMicros})
	if c.Store == nil {
		return
	}
	if len(c.unsaved) >= maxUnsaved {
		c.Log.WarnContext(ctx, "turn usage not kept: too many turns wait for the database", "message", u.MessageID)
		return
	}
	c.unsaved = append(c.unsaved, u)
	select {
	case c.wake <- struct{}{}:
	default: // Run has a wake-up already.
	}
}

// window is the longer window of the limits.
func (c *CostLimiter) window() time.Duration { return max(c.User.Window, c.Global.Window) }

// prune drops the turns that no limit counts any more. c.mu is held.
func (c *CostLimiter) prune(now time.Time) {
	n := 0
	for n < len(c.spent) && now.Sub(c.spent[n].At) >= c.window() {
		n++
	}
	c.spent = c.spent[n:]
}

// Run reads the earlier turns from the store and writes the new ones, until ctx
// ends. It then writes what is left. Without a store it returns at once.
func (c *CostLimiter) Run(ctx context.Context) {
	if c == nil || c.Store == nil {
		return
	}
	tick := time.NewTicker(usageSyncEvery)
	defer tick.Stop()
	for failed := 0; ; {
		if err := c.sync(ctx); err == nil {
			if failed >= usageWarnAfter {
				c.Log.InfoContext(ctx, "turn usage store is back")
			}
			failed = 0
		} else if ctx.Err() == nil {
			if failed++; failed%usageWarnEvery == usageWarnAfter {
				c.Log.WarnContext(ctx, "turn usage store unavailable", "refuses_limited_turns", !c.ready(), "error", err)
			}
		}
		select {
		case <-ctx.Done():
			if n := c.waiting(); n > 0 {
				if err := c.sync(context.WithoutCancel(ctx)); err != nil {
					c.Log.WarnContext(ctx, "turn usage lost at shutdown", "turns", n, "error", err)
				}
			}
			return
		case <-c.wake:
		case <-tick.C:
		}
	}
}

// waiting is the number of turns that the store does not have yet.
func (c *CostLimiter) waiting() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.unsaved)
}

// sync reads the store's history once, then writes each waiting turn. Only Run
// calls it, so the first waiting turn stays first while it is written.
func (c *CostLimiter) sync(ctx context.Context) error {
	if !c.ready() {
		if err := c.load(ctx); err != nil {
			return err
		}
	}
	for {
		c.mu.Lock()
		if len(c.unsaved) == 0 {
			c.mu.Unlock()
			return nil
		}
		next := c.unsaved[0]
		c.mu.Unlock()
		wctx, cancel := context.WithTimeout(ctx, usageSyncTimeout)
		err := c.Store.RecordTurnUsage(wctx, next)
		cancel()
		if err != nil {
			return err
		}
		c.mu.Lock()
		c.unsaved = c.unsaved[1:]
		c.mu.Unlock()
	}
}

func (c *CostLimiter) load(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, usageSyncTimeout)
	defer cancel()
	earlier, err := c.Store.SpendSince(ctx, "", c.now().Add(-c.window()))
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.spent = append(earlier, c.spent...)
	close(c.loaded)
	c.Log.InfoContext(ctx, "turn usage read", "turns", len(earlier))
	return nil
}
