package broker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/provider"
	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/store"
)

// Replay of the grant model (specs/grant_lifecycle.tla) against real brokers,
// with a Secret and an OAuth provider that the test controls.
//
// Every storage and provider call of a broker waits until a step answers it,
// so one step is one model action and a trace is one fixed schedule. The
// version <<l, r>> of the model is the grant with refresh token "Rl.r" and
// access token "Al.r". After every step, check compares the brokers with the
// model's invariants. At the end, heal lets all calls succeed and requires
// that nothing waits any more.
//
// Each trace starts with a counterexample for the bug of that name. To replay
// a new one, translate each action that TLC prints into the step of the same
// name. "Force" is Start with force, and "LoginFails" is a failed LoginSave.

const replayGrant = "grant"

var (
	errStorage  = errors.New("storage failed")
	errProvider = errors.New("provider failed")
)

// version is <<login, rotation>>.
type version [2]int

func versionOf(token string) (v version) {
	if _, err := fmt.Sscanf(token[1:], "%d.%d", &v[0], &v[1]); err != nil {
		panic(err)
	}
	return v
}

func (v version) newer(w version) bool { return v[0] > w[0] || (v[0] == w[0] && v[1] > w[1]) }

func (v version) bundle(life time.Duration) store.TokenBundle {
	return store.TokenBundle{
		AccessToken:  fmt.Sprintf("A%d.%d", v[0], v[1]),
		RefreshToken: fmt.Sprintf("R%d.%d", v[0], v[1]),
		ExpiresAt:    time.Now().Add(life).UTC(),
	}
}

// ioCall is one call of a broker that waits for its answer.
type ioCall struct {
	op     string // "load", "save" or "refresh"
	ctx    context.Context
	grant  store.Grant // save
	token  string      // refresh
	answer chan ioAnswer
}

type ioAnswer struct {
	grant  store.Grant
	tokens provider.TokenResponse
	err    error
	crash  bool
}

// process is one broker, with its own connections to the Secret and the
// provider.
type process struct {
	testAdapter
	w       *replay
	b       *Broker
	waiting []*ioCall
	gone    bool
	rotated version // the last rotation that the provider gave to this process
}

func (p *process) do(c ioCall) ioAnswer {
	c.answer = make(chan ioAnswer, 1)
	p.w.mu.Lock()
	if p.gone {
		p.w.mu.Unlock()
		return ioAnswer{} // a write of a dead process ends its retries
	}
	p.waiting = append(p.waiting, &c)
	p.w.mu.Unlock()
	select {
	case a := <-c.answer:
		if a.crash {
			panic("provider client bug")
		}
		return a
	case <-c.ctx.Done():
		p.w.mu.Lock()
		defer p.w.mu.Unlock()
		p.waiting = slices.DeleteFunc(p.waiting, func(w *ioCall) bool { return w == &c })
		return ioAnswer{err: c.ctx.Err()}
	}
}

func (p *process) LoadGrantContext(ctx context.Context, _ string) (store.Grant, error) {
	a := p.do(ioCall{op: "load", ctx: ctx})
	return a.grant, a.err
}

func (p *process) SaveGrantIfNewerContext(ctx context.Context, g store.Grant) error {
	return p.do(ioCall{op: "save", ctx: ctx, grant: g}).err
}

func (p *process) RefreshToken(ctx context.Context, token string) (provider.TokenResponse, error) {
	a := p.do(ioCall{op: "refresh", ctx: ctx, token: token})
	return a.tokens, a.err
}

func (p *process) LoadGrant(name string) (store.Grant, error) {
	return p.LoadGrantContext(context.Background(), name)
}

func (p *process) SaveGrantIfNewer(g store.Grant) error {
	return p.SaveGrantIfNewerContext(context.Background(), g)
}

// request is one token request. It starts at most one flight.
type request struct {
	leave  context.CancelFunc // ends its client
	force  bool
	login  int  // the stored login when the request began
	reused bool // the provider refused a spent token in its flight
	left   bool // its process is gone
	done   bool
	access string
	err    error
}

func (r *request) String() string {
	switch {
	case !r.done:
		return "waits"
	case r.err != nil:
		return "fails"
	}
	return r.access
}

type requestKey struct{}

type replay struct {
	t        *testing.T
	step     string
	mu       sync.Mutex
	stored   store.Grant
	top      version         // model: the newest version that was ever stored
	live     map[int]int     // model: the rotation of a login whose token works
	dead     map[int]bool    // model: logins that the provider revoked
	due      map[string]bool // refresh tokens that a broker read in a due grant
	lost     bool            // model: a crash or a lost reply took the live token
	logins   int
	approved int // the last login, unless a crash took it
	brokers  map[string]*process
	requests []*request
}

func newReplay(t *testing.T) *replay {
	w := &replay{t: t, live: map[int]int{}, dead: map[int]bool{}, due: map[string]bool{}, brokers: map[string]*process{}, logins: 1}
	w.top = version{1, 0}
	now := time.Now().UTC()
	w.stored = store.Grant{Name: replayGrant, ProviderName: "test", LoginID: "login-1", LoginGeneration: 1, LoginAt: now, LastRefresh: now, TokenBundle: w.top.bundle(240 * time.Hour)}
	for _, name := range []string{"b1", "b2"} {
		w.startProcess(name)
	}
	return w
}

func (w *replay) startProcess(name string) {
	p := &process{w: w}
	p.b = New(p, map[string]provider.Adapter{"test": p}, nil, []GrantConfig{{Name: replayGrant, ProviderName: "test"}}, slog.New(slog.DiscardHandler), nil)
	w.brokers[name] = p
}

// close ends every goroutine of the brokers, also after a failed step.
func (w *replay) close() {
	for _, p := range w.brokers {
		w.end(p)
	}
	time.Sleep(2 * time.Minute)
}

// end cuts the connections of a process. Its goroutines run on without effect.
func (w *replay) end(p *process) {
	w.mu.Lock()
	defer w.mu.Unlock()
	p.gone = true
	for _, c := range p.waiting {
		c.answer <- ioAnswer{err: errStorage}
	}
	p.waiting = nil
}

func (w *replay) fatalf(format string, args ...any) {
	w.t.Helper()
	w.t.Fatalf("%s: "+format, append([]any{w.step}, args...)...)
}

// next is the oldest waiting call of p with the given op, or nil.
func (w *replay) next(p *process, op string) *ioCall {
	synctest.Wait()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range p.waiting {
		if op == "" || c.op == op {
			return c
		}
	}
	return nil
}

func (w *replay) reply(p *process, c *ioCall, a ioAnswer) {
	w.mu.Lock()
	p.waiting = slices.DeleteFunc(p.waiting, func(w *ioCall) bool { return w == c })
	w.mu.Unlock()
	c.answer <- a
	synctest.Wait()
}

// truth answers a call as working storage and the real provider do.
func (w *replay) truth(p *process, c *ioCall) ioAnswer {
	switch c.op {
	case "load":
		w.due[w.stored.TokenBundle.RefreshToken] = time.Until(w.stored.TokenBundle.ExpiresAt) <= DefaultRefreshBeforeExpiry
		return ioAnswer{grant: w.stored}
	case "save":
		if store.CompareGrantVersion(c.grant, w.stored) <= 0 {
			return ioAnswer{err: store.ErrGrantNotNewer}
		}
		w.stored = c.grant
		v := versionOf(c.grant.TokenBundle.RefreshToken)
		if v[0] != w.top[0] {
			w.lost = false
		}
		if !v.newer(w.top) {
			w.fatalf("StoredNeverGoesBack: storage goes from %v back to %v", w.top, v)
		}
		w.top = v
		return ioAnswer{}
	}
	v := versionOf(c.token)
	r := c.ctx.Value(requestKey{}).(*request)
	if w.dead[v[0]] {
		return ioAnswer{err: provider.ErrInvalidGrant}
	}
	if v[1] != w.live[v[0]] {
		r.reused = true
		return ioAnswer{err: provider.ErrRefreshTokenReused}
	}
	if !w.due[c.token] && (!r.force || r.reused) {
		w.fatalf("NoWastedRotation: a refresh spends %s, which is not due", c.token)
	}
	v[1]++
	w.live[v[0]], p.rotated = v[1], v
	b := v.bundle(240 * time.Hour)
	return ioAnswer{tokens: provider.TokenResponse{AccessToken: b.AccessToken, RefreshToken: b.RefreshToken, ExpiresAt: b.ExpiresAt}}
}

// allow answers the next call of this kind with the truth.
func (w *replay) allow(p *process, op string) {
	w.t.Helper()
	c := w.next(p, op)
	if c == nil {
		w.fatalf("no %s waits", op)
	}
	w.reply(p, c, w.truth(p, c))
}

// outage fails every storage call of the flight until the flight ends.
func (w *replay) outage(p *process) {
	for w.flying(p) {
		if c := w.next(p, ""); c != nil {
			w.reply(p, c, ioAnswer{err: errStorage})
		} else {
			time.Sleep(time.Second)
		}
	}
}

func (w *replay) refuse(p *process, op string, a ioAnswer) {
	w.t.Helper()
	c := w.next(p, op)
	if c == nil {
		w.fatalf("no %s waits", op)
	}
	w.reply(p, c, a)
}

// request starts a token request. An ordinary request found the grant due,
// perhaps before the last flight, so its own read always gets a due copy.
func (w *replay) request(p *process, force bool) {
	r := &request{force: force, login: versionOf(w.stored.TokenBundle.RefreshToken)[0]}
	w.requests = append(w.requests, r)
	ctx, leave := context.WithCancel(context.WithValue(context.Background(), requestKey{}, r))
	r.leave = leave
	go func() {
		get := p.b.GetAccessToken
		if force {
			get = p.b.RefreshAccessToken
		}
		access, _, err := get(replayGrant, ctx)
		w.mu.Lock()
		defer w.mu.Unlock()
		r.done, r.access, r.err = true, access, err
		if err == nil && !r.left && versionOf(access)[0] < r.login {
			w.t.Errorf("NoTokenOfReplacedLogin: a request got %s of the login before login %d", access, r.login)
		}
	}()
	synctest.Wait()
	if force {
		return
	}
	for _, c := range p.waiting {
		if c.op == "load" && c.ctx.Value(requestKey{}) == r {
			copy := w.stored
			copy.TokenBundle.ExpiresAt = time.Now()
			w.reply(p, c, ioAnswer{grant: copy})
			return
		}
	}
	w.fatalf("the request does not read the grant")
}

// approve starts a device login, one at a time (assumption A3).
func (w *replay) approve(p *process) {
	w.logins++
	w.approved = w.logins
	g := store.Grant{Name: replayGrant, ProviderName: "test", TokenBundle: version{w.logins, 0}.bundle(240 * time.Hour)}
	go func() { _ = p.b.SaveGrant(g) }()
	synctest.Wait()
}

func (p *process) loginPending() bool {
	s := p.b.grants[replayGrant]
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pendingLogin != nil
}

func (w *replay) crash(name string) {
	p := w.brokers[name]
	live := version{w.top[0], w.live[w.top[0]]}
	w.lost = w.lost || (live != w.top && w.holds(p, live))
	if p.loginPending() {
		w.approved = 0
	}
	for _, r := range w.requests {
		r.left = true
	}
	w.end(p)
	w.startProcess(name)
}

// age makes the stored grant due. The clock stands still, so this also ends
// the pause between two ordinary rotations.
func (w *replay) age() {
	w.stored.TokenBundle.ExpiresAt = time.Now().Add(2 * time.Minute).UTC()
	for _, p := range w.brokers {
		s := p.b.grants[replayGrant]
		s.mu.Lock()
		s.notBefore = time.Time{}
		s.mu.Unlock()
	}
}

// steps maps the actions of the model to the harness.
var steps = map[string]func(w *replay, p *process){
	"Start":      func(w *replay, p *process) { w.request(p, false) },
	"Force":      func(w *replay, p *process) { w.request(p, true) },
	"Load":       func(w *replay, p *process) { w.allow(p, "load") },
	"Reread":     func(w *replay, p *process) { w.allow(p, "load") },
	"Judge":      func(w *replay, p *process) { w.allow(p, "load") },
	"ReadFails":  func(w *replay, p *process) { w.refuse(p, "load", ioAnswer{err: errStorage}) },
	"Rotate":     func(w *replay, p *process) { w.allow(p, "refresh") },
	"Refuse":     func(w *replay, p *process) { w.allow(p, "refresh") },
	"CallFails":  func(w *replay, p *process) { w.refuse(p, "refresh", ioAnswer{err: errProvider}) },
	"CallPanics": func(w *replay, p *process) { w.refuse(p, "refresh", ioAnswer{crash: true}) },
	"RotateLost": func(w *replay, p *process) {
		if a := w.truth(p, w.next(p, "refresh")); a.err == nil {
			w.lost = w.lost || p.rotated[0] == w.top[0]
			p.rotated = version{}
		}
		w.refuse(p, "refresh", ioAnswer{err: errProvider})
	},
	"Saved":      func(w *replay, p *process) { w.allow(p, "save") },
	"WriteFails": func(w *replay, p *process) { w.refuse(p, "save", ioAnswer{err: errStorage}) },
	"ReplyLost": func(w *replay, p *process) {
		w.truth(p, w.next(p, "save"))
		w.refuse(p, "save", ioAnswer{err: errStorage})
	},
	"SaveFails": func(w *replay, p *process) { w.outage(p) },
	"RetryWrite": func(w *replay, p *process) {
		time.Sleep(writeInterval)
		w.allow(p, "save")
	},
	"Recheck": func(w *replay, p *process) {
		go p.b.NeedsLogin(replayGrant)
		w.allow(p, "load")
	},
	"Approve": func(w *replay, p *process) { w.approve(p) },
	"LoginSave": func(w *replay, p *process) {
		w.allow(p, "load")
		w.allow(p, "save")
	},
	"LoginFails": func(w *replay, p *process) { w.outage(p) },
	"Crash": func(w *replay, p *process) {
		for name, q := range w.brokers {
			if p == q {
				w.crash(name)
			}
		}
	},
	"Age":    func(w *replay, _ *process) { w.age() },
	"Revoke": func(w *replay, _ *process) { w.dead[w.top[0]] = true },
	"Wait":   func(*replay, *process) { time.Sleep(time.Second) },
}

// run plays a trace such as "Age; Force b1; Load b1".
func (w *replay) run(trace string) {
	w.t.Helper()
	for i, step := range strings.Split(trace, "; ") {
		w.step = fmt.Sprintf("step %d (%s)", i+1, step)
		action, broker, _ := strings.Cut(step, " ")
		steps[action](w, w.brokers[broker])
		w.check()
	}
}

func (w *replay) flying(p *process) bool {
	synctest.Wait()
	s := p.b.grants[replayGrant]
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.flight != nil
}

// holds reports whether p has a copy of version v, in its flight or unsaved.
func (w *replay) holds(p *process, v version) bool {
	flying := w.flying(p)
	s := p.b.grants[replayGrant]
	s.mu.Lock()
	defer s.mu.Unlock()
	return (flying && p.rotated == v) || (s.unsaved != nil && versionOf(s.unsaved.TokenBundle.RefreshToken) == v)
}

func (w *replay) check() {
	w.t.Helper()
	synctest.Wait()
	stored := versionOf(w.stored.TokenBundle.RefreshToken)
	live := version{stored[0], w.live[stored[0]]}
	kept := w.lost || w.dead[stored[0]] || live == stored
	for name, p := range w.brokers {
		if c := w.next(p, "refresh"); c != nil && versionOf(c.token).newer(stored) {
			w.fatalf("SpendsOnlyStoredTokens: %s presents %s and storage holds %v", name, c.token, stored)
		}
		kept = kept || w.holds(p, live)
	}
	if !kept {
		w.fatalf("LiveTokenIsKept: no copy of %v is left and storage holds %v", live, stored)
	}
}

// heal answers every call with the truth until the brokers are quiet.
func (w *replay) heal() {
	w.t.Helper()
	for quiet := 0; quiet < 12; quiet++ {
		for _, p := range w.brokers {
			for c := w.next(p, ""); c != nil; c = w.next(p, "") {
				w.reply(p, c, w.truth(p, c))
				w.check()
				quiet = 0
			}
		}
		time.Sleep(10 * time.Second)
	}
}

// settle proves that nothing waits for ever once storage and the provider
// work, and that a device login always recovers the grant.
func (w *replay) settle() {
	w.t.Helper()
	w.step = "after the trace"
	w.heal()
	for i, r := range w.requests {
		if !r.done {
			w.fatalf("FlightEnds: request %d still waits", i+1)
		}
	}
	stored := versionOf(w.stored.TokenBundle.RefreshToken)
	if w.approved > stored[0] {
		w.fatalf("LoginEnds: storage holds %v without the approved login %d", stored, w.approved)
	}
	if usable := !w.lost && !w.dead[stored[0]]; usable {
		if live := w.live[stored[0]]; live != stored[1] {
			w.fatalf("RotationIsWritten: storage holds %v and the live rotation is %d", stored, live)
		}
		w.recovers("RefusalEnds")
	}
	w.step = "after a new login"
	w.approve(w.brokers["b1"])
	w.heal()
	w.recovers("RefusalEnds")
}

// recovers requires that every broker serves the stored grant again.
func (w *replay) recovers(invariant string) {
	w.t.Helper()
	for _, name := range []string{"b1", "b2"} {
		b := w.brokers[name].b
		var needsLogin, blocked bool
		var access string
		var err error
		done := make(chan struct{})
		go func() {
			defer close(done)
			needsLogin, blocked = b.grantStatus(replayGrant)
			ctx := context.WithValue(context.Background(), requestKey{}, &request{force: true})
			access, _, err = b.RefreshAccessToken(replayGrant, ctx)
		}()
		w.heal()
		select {
		case <-done:
		default:
			w.fatalf("%s: a refresh on %s waits on working storage", invariant, name)
		}
		if needsLogin || blocked || err != nil || access != w.stored.TokenBundle.AccessToken {
			w.fatalf("%s: %s has needsLogin=%t blocked=%t and refreshes to %q, %v, want %q",
				invariant, name, needsLogin, blocked, access, err, w.stored.TokenBundle.AccessToken)
		}
	}
}

// TestGrantLifecycleReplay checks what each request of a trace gets, and that
// the brokers recover afterwards.
func TestGrantLifecycleReplay(t *testing.T) {
	for _, tc := range []struct{ name, trace, want string }{
		// The counterexample for each bug of the model.
		{"rotate_unsaved", "Force b1; Load b1; Rotate b1; SaveFails b1; Start b1; Load b1; Saved b1", "[fails A1.1]"},
		{"drop_unsaved", "Force b1; Load b1; Rotate b1; SaveFails b1", "[fails]"},
		{"no_writer", "Force b1; Load b1; Rotate b1; SaveFails b1; RetryWrite b1", "[fails]"},
		{"blind_write", "Force b1; Load b1; Rotate b1; SaveFails b1; Approve b1; LoginSave b1; RetryWrite b1", "[fails]"},
		{"late_reader", "Start b1; Load b1", "[A1.0]"},
		{"rotate_winner", "Force b1; Load b1; Rotate b1; Force b2; Load b2; Saved b1; Refuse b2; Reread b2", "[A1.1 A1.1]"},
		{"latched_login", "Force b1; Load b1; Revoke; Refuse b1; Judge b1; Approve b2; LoginSave b2; Recheck b1", "[fails]"},
		{"login_not_retried", "Approve b1; LoginFails b1", "[]"},
		{"wedged_flight", "Force b1; Load b1; CallPanics b1; Force b1; Load b1; Rotate b1; Saved b1", "[fails A1.1]"},
		{"remembered_token", "Force b1; Load b1; Rotate b1; Saved b1; Approve b2; LoginSave b2; Start b1; Load b1", "[A1.1 A2.0]"},
		// The witness: a login replaces a rotation that its broker still writes.
		{"witness", "Force b1; Load b1; Rotate b1; SaveFails b1; Approve b1; LoginSave b1; Force b1; Load b1; Rotate b1; Saved b1; RetryWrite b1", "[fails A2.1]"},

		{
			"a request joins the refresh of another, also when a login waits",
			"Force b1; Load b1; Start b1; Approve b1; Rotate b1; Saved b1", "[A1.1 A1.1]",
		},
		{
			"a forced request rotates after a flight that found nothing due",
			"Start b1; Force b1; Load b1; Load b1; Rotate b1; Saved b1", "[A1.0 A1.1]",
		},
		{
			"an unsaved rotation answers a forced request",
			"Force b1; Load b1; Rotate b1; SaveFails b1; Force b1; Load b1; Saved b1", "[fails A1.1]",
		},
		{
			"an unsaved rotation that storage refuses again is not served",
			"Force b1; Load b1; Rotate b1; SaveFails b1; Force b1; Load b1; SaveFails b1", "[fails fails]",
		},
		{
			"the loser of a race rotates the winner's grant when that is due",
			"Force b1; Load b1; Rotate b1; Force b2; Load b2; Saved b1; Age; Refuse b2; Reread b2; Rotate b2; Saved b2", "[A1.1 A1.2]",
		},
		{
			"a refused login gives way to a new one, also when that is due",
			"Force b1; Load b1; Revoke; Approve b2; LoginSave b2; Age; Refuse b1; Judge b1", "[A2.0]",
		},
		{
			"a refused login gives way to a new one that another broker rotated",
			"Force b1; Load b1; Force b2; Load b2; Rotate b2; Refuse b1; Reread b1; Saved b2; Revoke; Approve b2; LoginSave b2; Refuse b1; Judge b1", "[A2.0 A1.1]",
		},
		{
			"a login whose write lost its reply is served",
			"Approve b1; Load b1; ReplyLost b1; Force b1; Wait; Saved b1; Load b1", "[A2.0]",
		},
		{
			"a rotation whose reply is lost blocks the grant until a login",
			"Force b1; Load b1; RotateLost b1; Force b1; Load b1; Refuse b1; Reread b1; Refuse b1; Force b1; Load b1", "[fails fails fails]",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newReplay(t)
				defer w.close()
				w.run(tc.trace)
				if got := fmt.Sprint(w.requests); got != tc.want {
					t.Errorf("the requests get %s, want %s", got, tc.want)
				}
				w.settle()
			})
		})
	}
}

// explore plays random steps. Every byte of schedule picks one step.
func explore(t *testing.T, schedule []byte) {
	defer func() {
		if t.Failed() {
			t.Logf("schedule %x", schedule)
		}
	}()
	synctest.Test(t, func(t *testing.T) {
		w := newReplay(t)
		defer w.close()
		for i, pick := range schedule {
			name := []string{"b1", "b2"}[pick&1]
			p := w.brokers[name]
			var enabled []string
			if c := w.next(p, ""); c != nil {
				enabled = map[string][]string{
					"load":    {"Load", "Load", "ReadFails"},
					"refresh": {"Rotate", "Rotate", "CallFails", "CallPanics", "RotateLost"},
					"save":    {"Saved", "Saved", "SaveFails", "WriteFails", "ReplyLost"},
				}[c.op]
			}
			enabled = append(enabled, "Start", "Force", "Status", "Wait", "Age", "Leave")
			if w.logins < 4 && !w.brokers["b1"].loginPending() && !w.brokers["b2"].loginPending() {
				enabled = append(enabled, "Approve")
			}
			if pick >= 240 { // rare, because they end what the steps before them reached
				enabled = []string{"Crash"}
				if w.logins > 1 {
					enabled = append(enabled, "Revoke")
				}
			}
			step := enabled[int(pick>>1)%len(enabled)]
			w.step = fmt.Sprintf("step %d (%s %s)", i+1, step, name)
			switch step {
			case "Status":
				go p.b.grantStatus(replayGrant)
			case "Leave":
				for _, r := range w.requests {
					r.leave()
				}
			case "Wait":
				time.Sleep(time.Duration(1+int(pick)) * 200 * time.Millisecond)
			default:
				steps[step](w, p)
			}
			w.check()
		}
		w.settle()
	})
}

func TestGrantLifecycleRandomSchedules(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 1374))
	for range 2000 {
		schedule := make([]byte, random.IntN(100))
		for i := range schedule {
			schedule[i] = byte(random.Uint32())
		}
		explore(t, schedule)
	}
}

func FuzzGrantLifecycle(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3})
	f.Fuzz(func(t *testing.T, schedule []byte) {
		if len(schedule) <= 100 {
			explore(t, schedule)
		}
	})
}
