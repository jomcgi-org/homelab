package reaper

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
	"github.com/jomcgi/homelab/projects/factory/connector/migrations"
	"google.golang.org/protobuf/encoding/protowire"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	core "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
)

func TestSuspendDeletionScope(t *testing.T) {
	now := time.Now()
	old := now.Add(-6 * time.Minute)
	// The coder pool moves from homelab-codex to factory-agents (HOME-1388).
	for _, pod := range []string{"homelab-codex-abcdef1234-abcde", "factory-agents-abcdef1234-abcde"} {
		p := placement{"factory-r-homelab", pod, "original"}
		if !suspendExpired(p, 3, old, now) || suspendExpired(p, 2, old, now) ||
			suspendExpired(p, 3, now.Add(-5*time.Minute), now) {
			t.Fatalf("incorrect suspend deadline for %s", pod)
		}
		for _, other := range []placement{
			{"factory", p.pod, p.uid},
			{p.namespace, "other", p.uid},
			{p.namespace, p.pod, ""},
			{"factory-r-homelab-review", p.pod, p.uid},
		} {
			if suspendExpired(other, 3, old, now) {
				t.Fatalf("eligible for deletion: %+v", other)
			}
		}
	}
}

// A running actor under a claim is a runbook target only when the claim is
// stale: a suspend that failed before Substrate took the actor lease.
func TestClaimedWorker(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		state uint64
		stale bool
		want  bool
	}{
		{3, false, true}, // suspending
		{3, true, true},
		{2, false, false}, // running, claim not yet past kagent's deadline
		{2, true, true},   // running, failed suspend
		{4, true, false},  // suspended
		{5, true, false},  // crashed: the healer reverts it directly
		{1, true, false},  // resuming
	} {
		ns, pod, uid, ok := ClaimedWorker(actorFixture("uid", c.state, now), c.stale)
		if ok != c.want {
			t.Fatalf("state %d stale %v: ok = %v, want %v", c.state, c.stale, ok, c.want)
		}
		if ok && (ns != "factory-r-homelab" || pod != "homelab-codex-worker" || uid != "uid") {
			t.Fatalf("placement = %s/%s/%s", ns, pod, uid)
		}
	}
}

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

// Encode the pinned Actor message, including metadata.update_time and the
// status.worker_assignment submessage. The scan reads this from PostgreSQL.
func actorFixture(uid string, state uint64, updated time.Time) []byte {
	field := func(n protowire.Number, value []byte) []byte {
		return protowire.AppendBytes(protowire.AppendTag(nil, n, protowire.BytesType), value)
	}
	number := func(n protowire.Number, value uint64) []byte {
		return protowire.AppendVarint(protowire.AppendTag(nil, n, protowire.VarintType), value)
	}
	worker := field(1, []byte("factory-r-homelab"))
	worker = append(worker, field(3, []byte("homelab-codex-worker"))...)
	worker = append(worker, field(4, []byte(uid))...)
	status := append(number(1, state), field(2, worker)...)
	metadata := append(field(3, []byte("actor-incarnation")), number(4, 19)...)
	metadata = append(metadata, field(6, number(1, uint64(updated.Unix())))...)
	return append(field(1, metadata), field(5, status)...)
}

func TestScanDeletesOnlyCurrentSuspendingRevision(t *testing.T) {
	for _, scenario := range []string{"stalled", "stranded", "fresh", "reassigned", "lost lease"} {
		changed := scenario == "reassigned"
		updated := time.Now().Add(-6 * time.Minute)
		if scenario == "fresh" {
			updated = time.Now()
		}
		db, err := sql.Open("postgres", pgtest.NewDB(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		_, err = db.Exec(`CREATE TABLE revisions (id int PRIMARY KEY, proto bytea);
			CREATE SEQUENCE reads;
			CREATE FUNCTION public.scoped_reaper_actors() RETURNS TABLE(atespace text, name text, proto bytea)
			LANGUAGE sql VOLATILE AS $$SELECT 'ns'::text,'session-held'::text,r.proto FROM revisions r
			WHERE r.id=(SELECT least(nextval('reads'),2))$$`)
		if err != nil {
			t.Fatal(err)
		}
		first := actorFixture("original", 3, updated)
		second := first
		if changed {
			second = actorFixture("replacement", 3, updated)
		}
		if _, err = db.Exec(`INSERT INTO revisions VALUES (1,$1),(2,$2)`, first, second); err != nil {
			t.Fatal(err)
		}
		requests := make(chan bool, 2)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var opts metav1.DeleteOptions
			err := json.NewDecoder(r.Body).Decode(&opts)
			requests <- r.Method == "DELETE" && r.URL.Path == "/api/v1/namespaces/factory-r-homelab/pods/homelab-codex-worker" && err == nil && opts.Preconditions != nil && opts.Preconditions.UID != nil && *opts.Preconditions.UID == "original"
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Success"}`))
		}))
		t.Cleanup(server.Close)
		client, err := core.NewForConfig(&rest.Config{Host: server.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
		if err != nil {
			t.Fatal(err)
		}
		lease, err := TryLease(context.Background(), db)
		if err != nil || lease == nil {
			t.Fatalf("lease=%v err=%v", lease, err)
		}
		t.Cleanup(func() { lease.Close() })
		if other, err := TryLease(context.Background(), db); err != nil || other != nil {
			t.Fatalf("a second reaper took the held lease: %v %v", other, err)
		}
		if scenario == "lost lease" {
			// Another reaper took over: this one's epoch is stale.
			if _, err := db.Exec(`UPDATE reaper_writer SET epoch = epoch + 1`); err != nil {
				t.Fatal(err)
			}
			if err := Scan(context.Background(), db, db, client, lease); !errors.Is(err, ErrNotLeader) || len(requests) != 0 {
				t.Fatalf("stale lease deleted or kept going: err=%v requests=%d", err, len(requests))
			}
			continue
		}
		if scenario == "stranded" {
			// A scan deadline left this epoch's row unfinished after the call.
			if _, err := db.Exec(`INSERT INTO worker_deletion
				(operation_id, writer_epoch, namespace, pod, uid, actor_version, attempted_at)
				VALUES ('factory-r-homelab/homelab-codex-worker/original/19', $1,
				'factory-r-homelab', 'homelab-codex-worker', 'original', 19, now() - interval '3 minutes')`, lease.Epoch); err != nil {
				t.Fatal(err)
			}
		}
		if err := Scan(context.Background(), db, db, client, lease); err != nil {
			t.Fatal(err)
		}
		if scenario == "stranded" {
			var outcome string
			if len(requests) != 1 || !<-requests {
				t.Fatal("a stranded journal row suppressed the retry")
			}
			if err := db.QueryRow(`SELECT outcome FROM worker_deletion`).Scan(&outcome); err != nil || outcome != "deleted" {
				t.Fatalf("journal outcome=%q err=%v", outcome, err)
			}
			continue
		}
		if scenario != "stalled" && len(requests) != 0 {
			t.Fatal("deleted after assignment changed")
		}
		if scenario == "stalled" && (len(requests) != 1 || !<-requests) {
			t.Fatal("expected one UID-preconditioned DELETE")
		}
		if scenario == "stalled" {
			var outcome string
			if err := db.QueryRow(`SELECT outcome FROM worker_deletion WHERE operation_id = 'factory-r-homelab/homelab-codex-worker/original/19' AND writer_epoch = $1`, lease.Epoch).Scan(&outcome); err != nil || outcome != "deleted" {
				t.Fatalf("journal outcome=%q err=%v", outcome, err)
			}
			// The journaled operation never repeats.
			if err := Scan(context.Background(), db, db, client, lease); err != nil || len(requests) != 0 {
				t.Fatalf("repeated the journaled DELETE: err=%v requests=%d", err, len(requests))
			}
		}
	}
}

// A busy turn keeps its original UID until the API reports it gone. Recheck
// the actor after the 404: a new assignment invalidates that observation.
func TestScanWorkerDisappearance(t *testing.T) {
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE actor_fixture(space text, proto bytea);
	CREATE FUNCTION public.scoped_reaper_actors() RETURNS TABLE(atespace text, name text, proto bytea)
	LANGUAGE sql AS $$ SELECT space, 'session-held'::text, proto FROM actor_fixture ORDER BY space $$;
	INSERT INTO run(id,agent_key,trigger,prompt,system_prompt,attempt,state) VALUES(1,'coder','issue','','',1,'dispatched');
	INSERT INTO delivery_attempt(run_id,seq,run_attempt,work_item_epoch,decision_id,kind,message_id,kagent_namespace,kagent_agent,context_id,state,writer_epoch)
	VALUES(1,1,1,1,'decision','initial','msg','ns','coder','held','accepted',1)`)
	if err != nil {
		t.Fatal(err)
	}
	// Recreate a pre-upgrade observation supplied by the same-name foreign
	// actor. With no current local placement, its pod loss cannot be used.
	_, err = db.Exec(`DROP TABLE scoped_worker_fence;
		INSERT INTO worker_fence(attempt_id,session_id,namespace,pod,uid)
		SELECT id,context_id,'factory-r-homelab','homelab-codex-worker','foreign-worker' FROM delivery_attempt;
		DELETE FROM schema_migrations WHERE version='20261124030000_reaper_atespace'`)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrations.Apply(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	journal := pgtest.AsRole(t, db, "factory_reaper")
	// A rolled-back reaper can finish its original observation, and its
	// connector can read it without publishing it to the scoped reaper.
	var uid string
	err = journal.QueryRow(`UPDATE worker_fence SET gone_at=now(),actor_uid='foreign',actor_version=1
		WHERE session_id='held' RETURNING uid`).Scan(&uid)
	if err != nil || uid != "foreign-worker" {
		t.Fatalf("legacy reaper update: uid=%q err=%v", uid, err)
	}
	var legacyGone, scoped bool
	err = db.QueryRow(`SELECT EXISTS (SELECT FROM worker_fence WHERE session_id='held' AND gone_at IS NOT NULL),
		EXISTS (SELECT FROM scoped_worker_fence)`).Scan(&legacyGone, &scoped)
	if err != nil || !legacyGone || scoped {
		t.Fatalf("rollback evidence: legacyGone=%t scoped=%t err=%v", legacyGone, scoped, err)
	}
	running := func(uid string) []byte { return actorFixture(uid, 2, time.Now()) }
	if _, err = db.Exec("INSERT INTO actor_fixture VALUES('foreign',$1),('ns',$2),('other',$3)", running("original"), running("original"), running("foreign-worker")); err != nil {
		t.Fatal(err)
	}
	for _, replacement := range []bool{true, false} {
		if _, err = db.Exec("UPDATE actor_fixture SET proto=$1 WHERE space='ns'", running("original")); err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" {
				t.Errorf("unexpected method %s", r.Method)
			}
			if replacement {
				if _, err := db.Exec("UPDATE actor_fixture SET proto=$1 WHERE space='ns'", running("replacement")); err != nil {
					t.Error(err)
				}
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
		}))
		client, err := core.NewForConfig(&rest.Config{Host: server.URL})
		if err != nil {
			t.Fatal(err)
		}
		lease, err := TryLease(context.Background(), db)
		if err != nil || lease == nil {
			t.Fatalf("lease=%v err=%v", lease, err)
		}
		err = Scan(context.Background(), db, journal, client, lease)
		lease.Close()
		server.Close()
		if err != nil {
			t.Fatal(err)
		}
		var gone bool
		if err = db.QueryRow("SELECT gone_at IS NOT NULL AND actor_uid='actor-incarnation' AND actor_version=19 FROM scoped_worker_fence WHERE session_id='held' AND uid='original'").Scan(&gone); err != nil || gone == replacement {
			t.Fatalf("replacement=%t gone=%t err=%v", replacement, gone, err)
		}
	}
}
