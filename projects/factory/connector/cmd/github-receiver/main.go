package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	_ "github.com/lib/pq"
)

const limit = 25 << 20

var (
	guid = regexp.MustCompile("^[[:xdigit:]]{8}-[[:xdigit:]]{4}-[[:xdigit:]]{4}-[[:xdigit:]]{4}-[[:xdigit:]]{12}$")
	sha  = regexp.MustCompile("^[0-9a-f]{40}$")
)

type (
	app struct {
		id, installation int64
		secret           []byte
	}
	ref struct{ SHA, Ref string }
	pr  struct {
		Number     int64
		State      string
		Merged     bool
		Head, Base ref
		Updated    time.Time `json:"updated_at"`
	}
	check struct {
		ID                       int64
		Head                     string `json:"head_sha"`
		Status, Conclusion, Name string
		App                      struct{ ID int64 }
		Updated                  time.Time `json:"updated_at"`
		Completed                time.Time `json:"completed_at"`
		Started                  time.Time `json:"started_at"`
	}
	payload struct {
		Repository   struct{ ID int64 }
		Installation struct{ ID int64 }
		PR           pr `json:"pull_request"`
		Review       struct {
			ID        int64
			State     string
			Commit    string    `json:"commit_id"`
			Submitted time.Time `json:"submitted_at"`
			User      struct{ Login string }
		}
		Run                 check `json:"check_run"`
		Suite               check `json:"check_suite"`
		ID                  int64
		SHA, Context, State string
		Creator             struct{ Login string }
		Group               struct {
			Head string `json:"head_sha"`
			Base string `json:"base_ref"`
		} `json:"merge_group"`
		Action, Ref, Before, After string
	}
)

type fact struct {
	key     []any
	data    map[string]any
	version int64
	before  string
}

func project(kind string, p payload) (fact, bool) {
	var f fact
	switch kind {
	case "pull_request":
		r := p.PR
		if r.Number <= 0 || !sha.MatchString(r.Head.SHA) || r.Base.Ref == "" || r.Updated.IsZero() || (r.State != "closed" && r.State != "open") {
			return f, false
		}
		f = fact{key: []any{r.Number}, data: map[string]any{"head": r.Head.SHA, "base": r.Base.Ref, "state": r.State, "merged": r.Merged}, version: r.Updated.UnixMicro()}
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
		if !sha.MatchString(p.SHA) || p.Context == "" || p.Creator.Login == "" || p.State == "" || p.ID <= 0 {
			return f, false
		}
		f = fact{key: []any{p.SHA, p.Context, p.Creator.Login}, data: map[string]any{"state": p.State, "id": p.ID}, version: p.ID}
	case "merge_group":
		if !sha.MatchString(p.Group.Head) || p.Group.Base == "" || (p.Action != "checks_requested" && p.Action != "destroyed") {
			return f, false
		}
		f = fact{key: []any{p.Group.Head}, data: map[string]any{"action": p.Action, "base": p.Group.Base}}
		if p.Action == "destroyed" {
			f.version = 1
		}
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

type saveFunc func(context.Context, int64, string, int64, string, fact) error

func receiver(apps []app, repos map[int64]bool, save saveFunc) http.HandlerFunc {
	// Bound aggregate memory as well as the bytes read from each request.
	slots := make(chan struct{}, 3)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/webhooks/github" || r.Method != "POST" {
			w.WriteHeader(404)
			return
		}
		if r.ContentLength > limit {
			w.WriteHeader(413)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			w.WriteHeader(503)
			return
		}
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
		var matched app
		if prefix && err == nil {
			for _, a := range apps {
				mac := hmac.New(sha256.New, a.secret)
				mac.Write(body)
				if hmac.Equal(mac.Sum(nil), digest) {
					matched = a
				}
			}
		}
		if matched.id == 0 {
			w.WriteHeader(401)
			return
		}
		kind, id := r.Header.Get("X-GitHub-Event"), r.Header.Get("X-GitHub-Delivery")
		var p payload
		if !guid.MatchString(id) || json.Unmarshal(body, &p) != nil || !repos[p.Repository.ID] || p.Installation.ID != matched.installation {
			w.WriteHeader(400)
			return
		}
		if kind == "push" && p.Ref != "" && p.Ref != "refs/heads/main" {
			w.WriteHeader(204)
			return
		}
		f, ok := project(kind, p)
		if !ok {
			w.WriteHeader(400)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		if save(ctx, matched.id, id, p.Repository.ID, kind, f) != nil {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(204)
	}
}

func store(db *sql.DB) saveFunc {
	return func(ctx context.Context, appID int64, id string, repo int64, kind string, f fact) error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		res, err := tx.ExecContext(ctx, "INSERT INTO github_receipt VALUES ($1,$2) ON CONFLICT DO NOTHING", appID, id)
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
                change_version = excluded.change_version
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

func main() {
	var apps []app
	for _, dir := range []string{"/etc/factory-github-app", "/etc/factory-review-github-app"} {
		apps = append(apps, app{positive(string(mounted(dir, "app-id"))), positive(string(mounted(dir, "installation-id"))), mounted(dir, "webhook-secret")})
	}
	if hmac.Equal(apps[0].secret, apps[1].secret) || apps[0].id == apps[1].id {
		log.Fatal("distinct App credentials required")
	}
	repos := map[int64]bool{}
	for _, id := range strings.Split(os.Getenv("REPOSITORY_IDS"), ",") {
		repos[positive(id)] = true
	}
	db, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal("database configuration failed")
	}
	db.SetMaxOpenConns(4)
	server := http.Server{Addr: ":8080", Handler: receiver(apps, repos, store(db)), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 45 * time.Second}
	log.Fatal(server.ListenAndServe())
}
