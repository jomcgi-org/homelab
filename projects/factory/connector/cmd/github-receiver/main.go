package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	_ "github.com/lib/pq"
	"golang.org/x/sync/semaphore"
)

const limit = 25 << 20

// budget bounds the request bytes one pod holds at once. GitHub sends a
// burst of check and status events for each CI run and does not retry a
// failed delivery, so a request waits up to wait for room instead of
// failing. Most payloads are under 100 KiB, so 64 MiB admits hundreds at
// once; more load scales the Deployment out.
const (
	budget = 64 << 20
	wait   = 5 * time.Second
)

var (
	guid = regexp.MustCompile("^[[:xdigit:]]{8}-[[:xdigit:]]{4}-[[:xdigit:]]{4}-[[:xdigit:]]{4}-[[:xdigit:]]{12}$")
	sha  = regexp.MustCompile("^[0-9a-f]{40}$")
	// GitHub names each merge group's ref after the PR it adds.
	queueRef = regexp.MustCompile("^refs/heads/gh-readonly-queue/[^ ]+/pr-([1-9][0-9]*)-[0-9a-f]{40}$")
)

type (
	ref struct {
		SHA, Ref string
		Repo     struct{ ID int64 }
	}
	// prRef is a PR in an event about something else. A status event names no
	// PR, and openPRs then fills in only the number.
	prRef struct {
		Number int64
		Head   ref
	}
	pr struct {
		Number     int64
		State      string
		Merged     bool
		Draft      bool
		Labels     []struct{ Name string }
		Head, Base ref
		Updated    time.Time `json:"updated_at"`
	}
	check struct {
		ID                       int64
		Head                     string `json:"head_sha"`
		Status, Conclusion, Name string
		App                      struct{ ID int64 }
		PullRequests             []prRef   `json:"pull_requests"`
		Updated                  time.Time `json:"updated_at"`
		Completed                time.Time `json:"completed_at"`
		Started                  time.Time `json:"started_at"`
	}
	payload struct {
		Repository struct {
			ID       int64
			FullName string `json:"full_name"`
		}
		PR     pr `json:"pull_request"`
		Review struct {
			ID        int64
			State     string
			Commit    string    `json:"commit_id"`
			Submitted time.Time `json:"submitted_at"`
			User      struct{ Login string }
		}
		Run   check `json:"check_run"`
		Suite check `json:"check_suite"`
		// StatusPRs are the open PRs of a status event. The event names a
		// commit and no PR, so notify fills them in.
		StatusPRs []prRef `json:"-"`
		// Branches are the branches of this repository that contain the commit of
		// a status event, at most ten.
		Branches []struct {
			Name   string
			Commit struct{ SHA string }
		}
		ID                  int64
		SHA, Context, State string
		// A status event has no creator field; its sender is the status creator.
		Sender struct{ Login string }
		Group  struct {
			Head    string `json:"head_sha"`
			Base    string `json:"base_ref"`
			HeadRef string `json:"head_ref"`
		} `json:"merge_group"`
		Issue struct {
			Number      int64
			PullRequest *struct{} `json:"pull_request"`
		}
		Comment struct {
			ID      int64
			User    struct{ Login string }
			Updated time.Time `json:"updated_at"`
		}
		Action, Ref, Before, After string
	}
)

type fact struct {
	key     []any
	data    map[string]any
	version int64
	before  string
}

// stored lists the event types project keeps.
var stored = map[string]bool{"pull_request": true, "pull_request_review": true, "check_run": true, "check_suite": true, "status": true, "merge_group": true, "push": true, "issue_comment": true}

func project(kind string, p payload) (fact, bool) {
	var f fact
	switch kind {
	case "pull_request":
		r := p.PR
		if r.Number <= 0 || !sha.MatchString(r.Head.SHA) || r.Base.Ref == "" || r.Updated.IsZero() || (r.State != "closed" && r.State != "open") {
			return f, false
		}
		labels := make([]string, 0, len(r.Labels))
		for _, l := range r.Labels {
			labels = append(labels, l.Name)
		}
		sort.Strings(labels)
		// Labels and draft state gate reviews, so a change to either wakes consumers.
		f = fact{key: []any{r.Number}, data: map[string]any{"head": r.Head.SHA, "base": r.Base.Ref, "state": r.State, "merged": r.Merged, "draft": r.Draft, "labels": labels}, version: r.Updated.UnixMicro()}
		// A merge group names only the number of its PR (workItemOfPR).
		if key := workItemOfHead(p.Repository.ID, r.Head); key != "" {
			f.data["work_item"] = key
		}
	case "pull_request_review":
		r := p.Review
		if p.PR.Number <= 0 || r.ID <= 0 || !sha.MatchString(r.Commit) || r.State == "" || r.User.Login == "" || r.Submitted.IsZero() {
			return f, false
		}
		f = fact{key: []any{p.PR.Number, r.Commit, r.ID}, data: map[string]any{"state": r.State, "reviewer": r.User.Login}, version: r.Submitted.UnixMicro()}
	case "check_run", "check_suite":
		c := p.Run
		if kind == "check_suite" {
			c = p.Suite
		}
		if c.ID <= 0 || !sha.MatchString(c.Head) || c.Status == "" || c.App.ID <= 0 {
			return f, false
		}
		t := c.Updated
		if t.IsZero() {
			t = c.Completed
		}
		if t.IsZero() {
			t = c.Started
		}
		f = fact{key: []any{c.Head, c.ID}, data: map[string]any{"status": c.Status, "conclusion": c.Conclusion, "name": c.Name, "app": c.App.ID}}
		if !t.IsZero() {
			f.version = t.UnixMicro()
		}
	case "status":
		if !sha.MatchString(p.SHA) || p.Context == "" || p.Sender.Login == "" || p.State == "" || p.ID <= 0 {
			return f, false
		}
		f = fact{key: []any{p.SHA, p.Context, p.Sender.Login}, data: map[string]any{"state": p.State, "id": p.ID}, version: p.ID}
	case "merge_group":
		if !sha.MatchString(p.Group.Head) || p.Group.Base == "" || (p.Action != "checks_requested" && p.Action != "destroyed") {
			return f, false
		}
		f = fact{key: []any{p.Group.Head}, data: map[string]any{"action": p.Action, "base": p.Group.Base}}
		if m := queueRef.FindStringSubmatch(p.Group.HeadRef); m != nil {
			n, _ := strconv.ParseInt(m[1], 10, 64)
			f.data["pr"] = n
		}
		if p.Action == "destroyed" {
			f.version = 1
		}
	case "issue_comment":
		// Only PR comments: a decision comment can change a review.
		c := p.Comment
		if p.Issue.Number <= 0 || c.ID <= 0 || c.User.Login == "" || c.Updated.IsZero() || p.Action == "" {
			return f, false
		}
		f = fact{key: []any{p.Issue.Number, c.ID}, data: map[string]any{"author": c.User.Login, "deleted": p.Action == "deleted"}, version: c.Updated.UnixMicro()}
	case "push":
		if p.Ref != "refs/heads/main" || !sha.MatchString(p.After) || !sha.MatchString(p.Before) {
			return f, false
		}
		f = fact{key: []any{p.Ref}, data: map[string]any{"head": p.After}, before: p.Before}
	default:
		return f, false
	}
	return f, true
}

// source fills github_receipt.app. One repository webhook signs every
// delivery, so the delivery GUID alone keys the receipt.
const source = 0

type saveFunc func(context.Context, int64, string, int64, string, fact) error

func receiver(secret []byte, repos map[int64]bool, save saveFunc) http.HandlerFunc {
	return receiverWithBridge(secret, repos, save, nil)
}

func receiverWithBridge(secret []byte, repos map[int64]bool, save saveFunc, bridge *temporalBridge) http.HandlerFunc {
	// Bound aggregate memory as well as the bytes read from each request.
	held := semaphore.NewWeighted(budget)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/webhooks/github" || r.Method != "POST" {
			w.WriteHeader(404)
			return
		}
		if r.ContentLength > limit {
			w.WriteHeader(413)
			return
		}
		size := r.ContentLength
		if size <= 0 {
			size = limit
		}
		admit, cancel := context.WithTimeout(r.Context(), wait)
		err := held.Acquire(admit, size)
		cancel()
		if err != nil {
			w.WriteHeader(503)
			return
		}
		defer held.Release(size)
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
		if err != nil {
			var size *http.MaxBytesError
			if errors.As(err, &size) {
				w.WriteHeader(413)
			} else {
				w.WriteHeader(400)
			}
			return
		}
		sig, prefix := strings.CutPrefix(r.Header.Get("X-Hub-Signature-256"), "sha256=")
		digest, err := hex.DecodeString(sig)
		mac := hmac.New(sha256.New, secret)
		mac.Write(body)
		if !prefix || err != nil || !hmac.Equal(mac.Sum(nil), digest) {
			w.WriteHeader(401)
			return
		}
		kind, id := r.Header.Get("X-GitHub-Event"), r.Header.Get("X-GitHub-Delivery")
		var p payload
		if !guid.MatchString(id) || json.Unmarshal(body, &p) != nil || !repos[p.Repository.ID] {
			w.WriteHeader(400)
			return
		}
		// The webhook sends every event type. Accept the ones no consumer reads,
		// such as ping, without storing them, so GitHub does not mark them failed.
		if !stored[kind] || kind == "push" && p.Ref != "" && p.Ref != "refs/heads/main" || kind == "issue_comment" && p.Issue.PullRequest == nil {
			w.WriteHeader(204)
			return
		}
		f, ok := project(kind, p)
		if !ok {
			w.WriteHeader(400)
			return
		}
		// A save that GitHub stops waiting for still commits: GitHub does
		// not retry, and the receipt makes a redelivery a no-op.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		defer cancel()
		err = save(ctx, source, id, p.Repository.ID, kind, f)
		// A review reads GitHub again, so an event that was not stored still wakes it.
		bridge.notify(ctx, kind, id, p)
		if err != nil {
			log.Printf("delivery not stored: event=%s delivery=%s: %v", kind, id, err)
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(204)
	}
}

func store(db *sql.DB) saveFunc {
	return func(ctx context.Context, src int64, id string, repo int64, kind string, f fact) error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		res, err := tx.ExecContext(ctx, "INSERT INTO github_receipt VALUES ($1,$2) ON CONFLICT DO NOTHING", src, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return tx.Commit()
		}
		// Serialize version allocation through commit so a checkpoint never skips a late commit.
		if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(1094,1)"); err != nil {
			return err
		}
		key, _ := json.Marshal(f.key)
		data, _ := json.Marshal(f.data)
		// A newer observation of identical state advances only the stale-event fence.
		_, err = tx.ExecContext(ctx, `
            UPDATE github_fact SET source_version = $4
            WHERE repository = $1 AND kind = $2 AND object_key = $3
              AND source_version < $4 AND fact = $5`, repo, kind, string(key), f.version, string(data))
		if err != nil {
			return err
		}
		res, err = tx.ExecContext(ctx, `
            INSERT INTO github_fact AS old
                (repository, kind, object_key, source_version, fact, refresh, change_version)
            VALUES ($1, $2, $3, $4, $5, $2 = 'push', nextval('github_change'))
            ON CONFLICT (repository, kind, object_key) DO UPDATE SET
                fact = CASE WHEN excluded.source_version > old.source_version
                              OR ($2 = 'push' AND old.fact->>'head' = $6)
                            THEN excluded.fact ELSE old.fact END,
                source_version = greatest(old.source_version, excluded.source_version),
                refresh = old.refresh OR (excluded.source_version = old.source_version
                              AND ($2 <> 'push' OR old.fact->>'head' <> $6)),
                change_version = excluded.change_version,
                received_at = now()
            WHERE excluded.source_version > old.source_version OR
                (excluded.source_version = old.source_version AND excluded.fact <> old.fact AND
                 (NOT old.refresh OR ($2 = 'push' AND old.fact->>'head' = $6)))`,
			repo, kind, string(key), f.version, string(data), f.before)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		if err != nil {
			return err
		}
		if n > 0 {
			if _, err = tx.ExecContext(ctx, "SELECT pg_notify('github_state','')"); err != nil {
				return err
			}
		}
		return tx.Commit()
	}
}

// openPRs finds the open PRs whose newest stored event has a commit as head. A
// PR whose event was lost is not found, and waits for the reconcile pass.
func openPRs(db *sql.DB) findPRs {
	return func(ctx context.Context, repo int64, head string) ([]prRef, error) {
		rows, err := db.QueryContext(ctx, `
            SELECT (object_key->>0)::bigint FROM github_fact
            WHERE repository = $1 AND kind = 'pull_request'
              AND fact->>'head' = $2 AND fact->>'state' = 'open'
            ORDER BY 1`, repo, head)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var prs []prRef
		for rows.Next() {
			var found prRef
			if err := rows.Scan(&found.Number); err != nil {
				return nil, err
			}
			prs = append(prs, found)
		}
		return prs, rows.Err()
	}
}

// workItemOfPR finds the issue key of a PR in its newest stored event. It is
// empty for a PR that is not on the branch of a work item.
func workItemOfPR(db *sql.DB) findWorkItem {
	return func(ctx context.Context, repo, number int64) (string, error) {
		var key string
		err := db.QueryRowContext(ctx, `
            SELECT coalesce(fact->>'work_item', '') FROM github_fact
            WHERE repository = $1 AND kind = 'pull_request' AND object_key = jsonb_build_array($2::bigint)`,
			repo, number).Scan(&key)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return key, err
	}
}

func positive(s string) int64 {
	v, e := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if e != nil || v <= 0 {
		log.Fatal("invalid receiver identifier")
	}
	return v
}

func mounted(dir, key string) []byte {
	v, e := os.ReadFile(dir + "/" + key)
	if e != nil || len(v) == 0 {
		log.Fatal("missing receiver configuration")
	}
	return v
}

func newServer(handler http.Handler) *http.Server {
	return &http.Server{Addr: ":8080", Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 45 * time.Second}
}

// With signalDrain these stay under the terminationGracePeriodSeconds of the chart.
const (
	stopLinger = 5 * time.Second  // the edge proxy still sends deliveries to a stopping pod
	stopFinish = 15 * time.Second // for the deliveries in flight
)

// serve answers until SIGTERM. It then takes deliveries for stopLinger more,
// finishes the ones in flight and waits for their signals, because GitHub does not
// resend a delivery.
func serve(server *http.Server, l net.Listener, bridge *temporalBridge) error {
	stopping, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop() // last, because a second SIGTERM must not end the wait for the signals
	defer bridge.Close()
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(l) }()
	select {
	case err := <-failed:
		return err
	case <-stopping.Done():
	}
	time.Sleep(stopLinger)
	ctx, cancel := context.WithTimeout(context.Background(), stopFinish)
	defer cancel()
	return server.Shutdown(ctx)
}

func main() {
	migrateOnly := flag.Bool("migrate", false, "apply the missing migrations of factory_connector, then exit")
	flag.Parse()
	if *migrateOnly {
		if err := migrate(os.Getenv("DATABASE_URL")); err != nil {
			log.Fatalf("factory_connector is not migrated: %v", err)
		}
		return
	}
	secret := mounted("/etc/factory-github-webhook", "webhook-secret")
	repos := map[int64]bool{}
	for _, id := range strings.Split(os.Getenv("REPOSITORY_IDS"), ",") {
		repos[positive(id)] = true
	}
	db, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal("database configuration failed")
	}
	// Saves serialize on one advisory lock, so a few connections serve a
	// burst. The factory_webhook role allows 18: 3 for each of up to 6 pods.
	db.SetMaxOpenConns(3)
	// A stopping pod waits for minutes, and must leave its share to the new one.
	db.SetConnMaxIdleTime(10 * time.Second)
	bridge, err := newTemporalBridgeFromEnv(openPRs(db))
	if err != nil {
		log.Fatalf("temporal bridge configuration failed: %v", err)
	}
	if bridge != nil {
		bridge.workItem = workItemOfPR(db)
	}
	server := newServer(receiverWithBridge(secret, repos, store(db), bridge))
	l, err := net.Listen("tcp", server.Addr)
	if err != nil {
		log.Fatal(err)
	}
	if err := serve(server, l, bridge); err != nil {
		log.Fatal(err)
	}
}
