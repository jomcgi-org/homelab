package store

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/pgtest"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/wake"
)

func activeTurn(t *testing.T, st *Store, turnID, atespace string) {
	t.Helper()
	if _, _, err := st.ReserveGrant(t.Context(), ReserveGrantParams{
		TurnID: turnID, WorkflowID: "wf", TurnSeq: 1, Atespace: atespace, PoolNamespace: atespace, PoolName: "p",
		ActorName: turnID + "-g1", Generation: 1, Role: "coder", OutputPrefix: "turns/" + turnID, MaxConcurrency: 1,
		ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ActivateGrantWithActor(t.Context(), turnID, "uid-"+turnID, turnID+"-g1"); err != nil {
		t.Fatal(err)
	}
}

func noUpload(context.Context) error { return nil }

// Row-level security does not cover NOTIFY, so the test listens as the login
// with the fewest rights.
func TestNotificationsNameNoIntsecTurn(t *testing.T) {
	owner := openTestDB(t)
	std := &Store{DB: pgtest.OpenAsRole(t, owner, "factory_v2_artifacts")}
	intsec := &Store{DB: pgtest.OpenAsRole(t, owner, "factory_v2_intsec")}

	l := pq.NewListener(pgtest.DSNAsRole(t, owner, "factory_v2_worker"), time.Second, time.Second, nil)
	defer l.Close()
	for _, channel := range []string{wakeChannel, intsecWakeChannel} {
		if err := l.Listen(channel); err != nil {
			t.Fatal(err)
		}
	}
	// next returns the notifications up to a mark that comes after them.
	next := func() (got []string) {
		t.Helper()
		if _, err := owner.Exec(`SELECT pg_notify('` + wakeChannel + `', 'mark')`); err != nil {
			t.Fatal(err)
		}
		for {
			select {
			case n := <-l.NotificationChannel():
				if n.Extra == "mark" {
					return got
				}
				got = append(got, n.Channel+" "+n.Extra)
			case <-time.After(10 * time.Second):
				t.Fatal("no notification")
			}
		}
	}

	activeTurn(t, std, "turn-1", "factory-r-homelab")
	activeTurn(t, intsec, "turn-secret", "factory-intsec")
	if got := next(); len(got) != 0 {
		t.Fatalf("a new grant sends %q", got)
	}
	for _, name := range []string{"result.json", "wakes/0001/request-0001", "wakes/0001/manifest.json"} {
		for turn, st := range map[string]*Store{"turn-1": std, "turn-secret": intsec} {
			// The same blob again changes nothing and sends nothing.
			for range 2 {
				if _, _, err := st.PutBlob(t.Context(), turn, name, turn+name, strings.Repeat("a", 64), 1, noUpload); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	want := []string{wakeChannel + " turn:turn-1", intsecWakeChannel + " "}
	check := func(what string) {
		t.Helper()
		got := next()
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("%s sends %q, want %q", what, got, want)
		}
	}
	check("a wake manifest")
	for turn, st := range map[string]*Store{"turn-1": std, "turn-secret": intsec} {
		for range 2 {
			if _, _, err := st.CommitTurn(t.Context(), turn, strings.Repeat("b", 64), []byte(`{}`), nil, noUpload); err != nil {
				t.Fatal(err)
			}
		}
	}
	check("a commit")
	for turn, st := range map[string]*Store{"turn-1": std, "turn-secret": intsec} {
		for range 2 {
			if _, err := st.RevokeGrant(t.Context(), turn); err != nil {
				t.Fatal(err)
			}
		}
	}
	check("a revoke")

	slot := AcquireReviewSlotParams{
		AdmissionID: "adm", PoolKey: "pool", RepoKey: "o/r", PRNumber: 1, HeadSHA: "h", Kind: ReviewKindPostPush, WorkflowID: "w",
	}
	if _, admitted, err := std.AcquireReviewSlot(t.Context(), slot); err != nil || !admitted {
		t.Fatalf("admitted = %t, %v", admitted, err)
	}
	for range 2 {
		if err := std.ReleaseReviewSlot(t.Context(), "adm"); err != nil {
			t.Fatal(err)
		}
	}
	want = []string{wakeChannel + " review:pool"}
	check("a release")
}

func TestALongTopicWakesEachWaiter(t *testing.T) {
	if got := wakePayload(strings.Repeat("a", 7999)); len(got) != 7999 {
		t.Errorf("a payload of 7999 bytes becomes %d bytes", len(got))
	}
	owner := openTestDB(t)
	st := &Store{DB: pgtest.OpenAsRole(t, owner, "factory_v2_artifacts")}
	tx, err := st.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback() //nolint:errcheck
	if err := notifyReviewPool(t.Context(), tx, strings.Repeat("a", 9000)); err != nil {
		t.Fatalf("a long pool key undoes the release: %v", err)
	}
}

// A listener that loses its connection opens a new one, and then wakes each
// waiter: a wake can be lost in between.
func TestListenWakesComesBackAfterALostConnection(t *testing.T) {
	owner := openTestDB(t)
	dsn := pgtest.DSNAsRole(t, owner, "factory_v2_artifacts")
	listening := &Store{DB: pgtest.OpenAsRole(t, owner, "factory_v2_artifacts")}
	writer := &Store{DB: pgtest.OpenAsRole(t, owner, "factory_v2_artifacts")}
	activeTurn(t, writer, "turn-1", "factory-r-homelab")

	woken, stop := listening.Wakes.Subscribe(wake.TurnTopic("turn-1"))
	defer stop()
	wait := func(what string) {
		t.Helper()
		select {
		case <-woken:
		case <-time.After(20 * time.Second):
			t.Fatalf("no wake %s", what)
		}
	}
	ctx, end := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		listening.ListenWakes(ctx, dsn, false, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	wait("when the listener starts")

	// A login can end its own connections.
	if err := kill(t.Context(), writer.DB); err != nil {
		t.Fatal(err)
	}
	wait("after the new connection")
	if _, _, err := writer.CommitTurn(t.Context(), "turn-1", strings.Repeat("b", 64), []byte(`{}`), nil, noUpload); err != nil {
		t.Fatal(err)
	}
	wait("for a commit of another replica")
	end()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the listener does not stop")
	}
}

func kill(ctx context.Context, db *sql.DB) error {
	var n int
	err := db.QueryRowContext(ctx, `
		SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity
		WHERE datname = current_database() AND usename = current_user AND query LIKE 'LISTEN%'`).Scan(&n)
	if err == nil && n != 1 {
		err = sql.ErrNoRows
	}
	return err
}
