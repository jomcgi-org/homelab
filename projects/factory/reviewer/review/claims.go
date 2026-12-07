package review

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
)

// Transaction-scoped advisory locks arbitrate acquisition. The durable deadline
// protects operations already dispatched when PostgreSQL drops a backend.
// Release removes the deadline only after the last local user finishes.
type ReplicaClaims struct {
	conn      *sql.Conn
	cancel    context.CancelFunc
	owner     string
	ttl       time.Duration
	mu        sync.Mutex
	refs      map[string]int
	ambiguous map[string]bool
}

func NewReplicaClaims(ctx context.Context, conn *sql.Conn, cancel context.CancelFunc, ttl time.Duration) (*ReplicaClaims, error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Serialize concurrent cold starts before creating the table in the
	// reviewer-owned database.
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(1868)`); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS reviewer_claim (key text PRIMARY KEY, owner text NOT NULL, expires_at timestamptz NOT NULL)`); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS reviewer_check_intent (
 token text PRIMARY KEY, repo text NOT NULL, pr bigint NOT NULL, head text NOT NULL,
 target text NOT NULL, run_id bigint NOT NULL, UNIQUE(repo,pr), UNIQUE(repo,head))`); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM reviewer_claim WHERE expires_at <= clock_timestamp()`); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	var id [16]byte
	rand.Read(id[:])
	return &ReplicaClaims{conn: conn, cancel: cancel, owner: fmt.Sprintf("%x", id), ttl: ttl, refs: map[string]int{}, ambiguous: map[string]bool{}}, nil
}

func claimKeys(repo string, number int, head string) []string {
	prefix := "reviewer/" + strings.ToLower(repo)
	return []string{fmt.Sprintf("%s/pr/%d", prefix, number), prefix + "/head/" + head}
}

func (p *ReplicaClaims) retainAmbiguous(id ActiveReview) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, key := range claimKeys(id.Repository, id.PullRequest, id.Head) {
		if p.refs[key] > 0 {
			p.ambiguous[key] = true
		}
	}
}

func (p *ReplicaClaims) Renew(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if id, ok := writeClaim(ctx); ok {
		for _, key := range claimKeys(id.Repository, id.PullRequest, id.Head) {
			if p.refs[key] == 0 {
				return errors.New("reviewer write claim released")
			}
			if p.ambiguous[key] {
				return errors.New("prior reviewer write outcome unknown")
			}
		}
	}
	res, err := p.conn.ExecContext(ctx, `UPDATE reviewer_claim SET expires_at=clock_timestamp()+$2*interval '1 millisecond' WHERE owner=$1 AND expires_at>clock_timestamp()`, p.owner, p.ttl.Milliseconds())
	if err == nil {
		var n int64
		n, err = res.RowsAffected()
		if err == nil && n != int64(len(p.refs)) {
			err = errors.New("reviewer claim expired")
		}
	}
	if err != nil && ctx.Err() == nil {
		p.cancel()
	}
	return err
}

func (p *ReplicaClaims) drop(ctx context.Context, keys []string) {
	for _, key := range keys {
		p.refs[key]--
		if p.refs[key] == 0 {
			delete(p.refs, key)
			statement := `DELETE FROM reviewer_claim WHERE key=$1 AND owner=$2`
			if p.ambiguous[key] {
				// Detach the row from this owner's heartbeat. Neither this replica
				// nor a peer may reacquire it until its existing deadline expires.
				statement = `UPDATE reviewer_claim SET owner='draining' WHERE key=$1 AND owner=$2`
				delete(p.ambiguous, key)
			}
			if _, err := p.conn.ExecContext(ctx, statement, key, p.owner); err != nil {
				p.cancel()
				return
			}
		}
	}
}

func (p *ReplicaClaims) acquireKey(ctx context.Context, key string) (sql.Result, error) {
	if p.refs[key] > 0 {
		// A paused worker cannot regain a key that expired and was released
		// or claimed by a peer while it was suspended.
		return p.conn.ExecContext(ctx, `UPDATE reviewer_claim SET expires_at=clock_timestamp()+$3*interval '1 millisecond'
 WHERE key=$1 AND owner=$2 AND expires_at>clock_timestamp()`, key, p.owner, p.ttl.Milliseconds())
	}
	// The statement releases its advisory lock at commit, so even a
	// silent dead connection cannot keep the claim past expires_at.
	return p.conn.ExecContext(ctx, `INSERT INTO reviewer_claim AS c (key,owner,expires_at)
            SELECT $1::text,$2::text,clock_timestamp()+$3*interval '1 millisecond'
            WHERE pg_try_advisory_xact_lock(hashtextextended($1,0))
            ON CONFLICT (key) DO UPDATE SET owner=excluded.owner,expires_at=excluded.expires_at
            WHERE (c.owner=$2 AND c.expires_at>clock_timestamp()) OR (c.owner<>$2 AND c.expires_at<=clock_timestamp())`, key, p.owner, p.ttl.Milliseconds())
}

func (p *ReplicaClaims) try(ctx context.Context, repo string, number int, head string) (func(), bool) {
	sessionCtx := ctx
	ctx, done := context.WithTimeout(ctx, min(p.ttl/4, 5*time.Second))
	defer done()
	p.mu.Lock()
	defer p.mu.Unlock()
	var held []string
	for _, key := range claimKeys(repo, number, head) {
		if p.ambiguous[key] {
			p.drop(ctx, held)
			return nil, false
		}
		res, err := p.acquireKey(ctx, key)
		if err != nil {
			p.cancel()
			return nil, false
		}
		n, err := res.RowsAffected()
		if err != nil {
			p.cancel()
			return nil, false
		}
		if n == 0 {
			if p.refs[key] > 0 {
				p.cancel()
			}
			p.drop(ctx, held)
			return nil, false
		}
		held = append(held, key)
		p.refs[key]++
	}
	return func() {
		// On shutdown the last RPC may have been cancelled in flight. Leave
		// its handover deadline in place even if the database is reachable.
		if sessionCtx.Err() != nil {
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		release, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer done()
		p.drop(release, held)
	}, true
}

var checkReceiptRE = regexp.MustCompile(`\n\n<!-- factory-check-write:[0-9a-f]{32} -->`)

func checkReceipt(token string) string { return "\n\n<!-- factory-check-write:" + token + " -->" }

// Commit intent before sending. The receipt survives both process failure
// and expiry of the ownership lease.
func (p *ReplicaClaims) prepareCheck(ctx context.Context, runID int64, w *github.CheckRunWrite) (string, error) {
	id, ok := writeClaim(ctx)
	if !ok || w.Output == nil {
		return "", errors.New("reviewer check write missing claim or output")
	}
	var random [16]byte
	rand.Read(random[:])
	token := fmt.Sprintf("%x", random)
	target := w.HeadSHA
	if target == "" {
		target = id.Head
	}
	keys := claimKeys(id.Repository, id.PullRequest, id.Head)
	// Lock the lease rows until the intent commits. A takeover must either
	// see this intent or fence this owner before it can insert one.
	res, err := p.conn.ExecContext(ctx, `INSERT INTO reviewer_check_intent(token,repo,pr,head,target,run_id)
 SELECT $1,lower($2),$3,$4,$5,$6 WHERE
 (SELECT count(*) FROM (SELECT key FROM reviewer_claim
 WHERE key IN ($7,$8) AND owner=$9 AND expires_at>clock_timestamp() ORDER BY key FOR UPDATE) AS owned)=2
 ON CONFLICT DO NOTHING`, token, id.Repository, id.PullRequest, id.Head, target, runID, keys[0], keys[1], p.owner)
	if err != nil {
		return "", err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", err
	}
	if n != 1 {
		return "", errors.New("check write has no exclusive confirmed predecessor")
	}
	output := *w.Output
	output.Summary = checkReceiptRE.ReplaceAllString(output.Summary, "") + checkReceipt(token)
	w.Output = &output
	return token, nil
}

func (p *ReplicaClaims) finishCheck(ctx context.Context, token string) error {
	_, err := p.conn.ExecContext(ctx, `DELETE FROM reviewer_check_intent WHERE token=$1`, token)
	return err
}

type pendingCheckIntent struct {
	token, target string
	runID         int64
}

func (e *Engine) confirmChecks(ctx context.Context, id ActiveReview) bool {
	p := e.replicaClaims
	rows, err := p.conn.QueryContext(ctx, `SELECT token,target,run_id FROM reviewer_check_intent WHERE repo=lower($1) AND (pr=$2 OR head=$3)`, id.Repository, id.PullRequest, id.Head)
	if err != nil {
		return false
	}
	defer rows.Close()
	var pending []pendingCheckIntent
	for rows.Next() {
		var item pendingCheckIntent
		if err := rows.Scan(&item.token, &item.target, &item.runID); err != nil {
			return false
		}
		pending = append(pending, item)
	}
	if rows.Err() != nil {
		return false
	}
	for _, item := range pending {
		runs, err := e.gh.ListCheckRuns(ctx, id.Repository, item.target, github.CheckRunFilter{Name: e.cfg.CheckName, AppID: e.cfg.AppID, All: true})
		if err != nil {
			return false
		}
		confirmed := false
		for _, r := range runs {
			if r.AppID == e.cfg.AppID && r.Name == e.cfg.CheckName && r.HeadSHA == item.target && (item.runID == 0 || r.ID == item.runID) && strings.HasSuffix(r.Summary, checkReceipt(item.token)) {
				confirmed = true
				break
			}
		}
		if !confirmed {
			e.log.DebugContext(ctx, "waiting for GitHub to confirm prior check write", "repo", id.Repository, "pr", id.PullRequest, "head", item.target, "check_id", item.runID)
			return false
		}
		if p.finishCheck(ctx, item.token) != nil {
			return false
		}
	}
	return true
}

// UseClaims installs the same ownership checks for poll, worker and queued writes.
func (e *Engine) UseClaims(ctx context.Context, p *ReplicaClaims) {
	e.replicaClaims = p
	e.ClaimSession = ctx
	e.ClaimWriteTimeout = p.ttl / 2
	e.VerifyClaimSession = p.Renew
	e.retainAmbiguousClaim = p.retainAmbiguous
	e.ClaimPR = func(_ context.Context, repo string, number int, head string) (func(), bool) {
		release, ok := p.try(ctx, repo, number, head)
		if !ok {
			return nil, false
		}
		if !e.confirmChecks(ctx, ActiveReview{Repository: repo, PullRequest: number, Head: head}) {
			release()
			return nil, false
		}
		return release, true
	}
}
