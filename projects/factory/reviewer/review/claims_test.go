package review

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/connector/pgtest"
)

func TestClaimSurvivesContentionAndEndsWithBackend(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	session := func() *sql.Conn {
		c, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	const ttl = 2 * time.Second
	owner, err := NewReplicaClaims(ctx, session(), cancel, ttl)
	if err != nil {
		t.Fatal(err)
	}
	peer, err := NewReplicaClaims(ctx, session(), cancel, ttl)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := owner.try(ctx, "org/repo", 7, "abc"); !ok {
		t.Fatal("owner failed to claim")
	}
	for _, tc := range []struct {
		number int
		head   string
	}{{7, "abc"}, {7, "def"}, {8, "abc"}} {
		if _, ok := peer.try(ctx, "org/repo", tc.number, tc.head); ok {
			t.Fatal("overlapping claim")
		}
	}
	// Start a bounded write immediately before the owner loses its
	// backend. Its peer must defer until that write's deadline has passed.
	writeCtx, endWrite := context.WithTimeout(ctx, ttl/2)
	defer endWrite()
	if err := owner.Renew(writeCtx); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err := owner.conn.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	var ended bool
	if err := peer.conn.QueryRowContext(ctx, "SELECT pg_terminate_backend($1, 5000)", pid).Scan(&ended); err != nil || !ended {
		t.Fatalf("terminate backend: %v, %v", ended, err)
	}
	if release, ok := peer.try(ctx, "org/repo", 7, "abc"); ok {
		release()
		t.Fatal("peer took over during the old write window")
	}
	start := time.Now()
	for {
		if release, ok := peer.try(ctx, "org/repo", 7, "abc"); ok {
			if writeCtx.Err() == nil {
				t.Fatal("takeover overlapped an admitted write")
			}
			release()
			break
		}
		if time.Since(start) > 2*ttl {
			t.Fatal("peer did not take over within one reconcile interval")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestExpiredClaimFencesStillConnectedOwner(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	replica := func() *ReplicaClaims {
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		p, err := NewReplicaClaims(ctx, conn, func() {}, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	owner, peer := replica(), replica()
	if _, ok := owner.try(ctx, "org/repo", 7, "abc"); !ok {
		t.Fatal("first claim refused")
	}
	// Advance database time for these rows without disconnecting the owner.
	if _, err := db.ExecContext(ctx, "UPDATE reviewer_claim SET expires_at=clock_timestamp() WHERE owner=$1", owner.owner); err != nil {
		t.Fatal(err)
	}
	release, ok := peer.try(ctx, "org/repo", 7, "abc")
	if !ok {
		t.Fatal("stalled session blocked takeover")
	}
	defer release()
	if err := owner.Renew(ctx); err == nil {
		t.Fatal("expired owner could still send work")
	}
}

type timedOutCreate struct {
	GitHub
	calls   int
	pending github.CheckRunWrite
}

func (g *timedOutCreate) CreateCheckRun(ctx context.Context, _ string, w github.CheckRunWrite) (*github.CheckRun, error) {
	g.calls++
	g.pending = w
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestTimedOutCheckCreateRetainsLeaseOnFinalRelease(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	replica := func() *ReplicaClaims {
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		p, err := NewReplicaClaims(ctx, conn, cancel, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	owner, peer := replica(), replica()
	h := newPR7Harness(t)
	e := h.engine()
	e.UseClaims(ctx, owner)
	e.ClaimWriteTimeout = 30 * time.Millisecond
	gh := &timedOutCreate{GitHub: e.gh}
	e.gh = gh
	e.TickFocus(ctx, Focus{PRs: map[int]bool{7: true}})
	e.Wait()
	if gh.calls != 1 || len(owner.refs) != 0 {
		t.Fatalf("creates=%d remaining refs=%v", gh.calls, owner.refs)
	}
	for _, p := range []*ReplicaClaims{owner, peer} {
		for _, tc := range []struct {
			pr   int
			head string
		}{{7, "new"}, {8, shaA}} {
			if release, ok := p.try(ctx, testRepo, tc.pr, tc.head); ok {
				release()
				t.Fatal("ambiguous create released its PR or head early")
			}
		}
	}
	release, ok := peer.try(ctx, testRepo, 8, "other")
	if !ok {
		t.Fatal("unrelated PR blocked")
	}
	release()
	// The handover deadline survives even though both sessions stayed healthy.
	if _, err := db.ExecContext(ctx, "UPDATE reviewer_claim SET expires_at=clock_timestamp() WHERE owner='draining'"); err != nil {
		t.Fatal(err)
	}
	next := h.engine()
	next.UseClaims(ctx, peer)
	if release, ok := next.ClaimPR(ctx, testRepo, 7, shaA); ok {
		release()
		t.Fatal("lease expiry alone admitted a second writer")
	}
	completed, err := gh.GitHub.CreateCheckRun(ctx, testRepo, gh.pending)
	if err != nil {
		t.Fatal(err)
	}
	release, ok = next.ClaimPR(ctx, testRepo, 7, shaA)
	if !ok {
		t.Fatal("peer did not confirm the delayed GitHub write")
	}
	defer release()
	current, err := next.reviewCheck(ctx, &next.cfg.Bindings[0], shaA)
	if err != nil || current == nil || current.ID != completed.ID || h.gh.checkCount() != 1 {
		t.Fatalf("recovered check %+v, err %v", current, err)
	}
}

func TestDefinitiveKagentRefusalAllowsClaimedCheckWrite(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	claims, err := NewReplicaClaims(ctx, conn, cancel, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	h := newPR7Harness(t)
	e := h.engine()
	e.UseClaims(ctx, claims)
	release, ok := e.ClaimPR(ctx, testRepo, 7, shaA)
	if !ok {
		t.Fatal("claim refused")
	}
	defer release()
	write := withClaim(ctx, testRepo, 7, shaA)
	for _, cause := range []error{kagent.ErrNotAccepted, kagent.ErrRejected, kagent.ErrTaskNotFound} {
		h.k.sendErr = []error{fmt.Errorf("send refused: %w", cause)}
		if _, err := e.sendTask(write, e.cfg.Bindings[0].Agent, kagent.Message{}); !errors.Is(err, cause) {
			t.Fatalf("send = %v, want %v", err, cause)
		}
		if _, err := e.createCheckRun(write, testRepo, github.CheckRunWrite{HeadSHA: shaA, Name: e.cfg.CheckName, Status: "in_progress", Output: &github.CheckRunOutput{Title: "Review", Summary: "Retry pending"}}); err != nil {
			t.Fatal(err)
		}
	}
}
