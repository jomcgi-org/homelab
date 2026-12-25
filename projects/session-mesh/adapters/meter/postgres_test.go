package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// Existing ledger tests expect a snapshot without an error result.
func (s *server) reconcile() snapshot {
	got, err := s.snapshot(context.Background())
	if err != nil {
		panic(err)
	}
	return got
}

func postgresBinaries(t *testing.T, dir string) (string, string) {
	t.Helper()
	for _, name := range []string{"+postgres+postgres_test", "postgres_test", "_main/external/+postgres+postgres_test", "_main/external/postgres_test"} {
		root := filepath.Join(os.Getenv("TEST_SRCDIR"), name)
		bin, share := "usr/lib/postgresql/16/bin", "usr/share/postgresql/16"
		if _, err := os.Stat(filepath.Join(root, bin, "postgres")); err != nil {
			bin, share = "bin", "share"
			if _, err := os.Stat(filepath.Join(root, bin, "postgres")); err != nil {
				continue
			}
		}
		// Materialize runfile symlinks in a private tree. The unprivileged
		// postgres process cannot always traverse the runner's workspace.
		local := filepath.Join(dir, "pg")
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			dest := filepath.Join(local, rel)
			if d.IsDir() {
				return os.MkdirAll(dest, 0o755)
			}
			data, err := os.ReadFile(path)
			if os.IsNotExist(err) && d.Name() == "postgresql.conf.sample" {
				return nil
			}
			if err != nil {
				return err
			}
			info, err := os.Stat(path)
			if err != nil {
				return err
			}
			return os.WriteFile(dest, data, info.Mode().Perm()|0o444)
		})
		if err != nil {
			t.Fatal(err)
		}
		// The Debian image's config symlink points outside the extracted tree.
		sample := filepath.Join(local, share, "postgresql.conf.sample")
		if _, err := os.Stat(sample); os.IsNotExist(err) {
			if err := os.WriteFile(sample, []byte("timezone = 'UTC'\nlog_timezone = 'UTC'\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return filepath.Join(local, bin), filepath.Join(local, share)
	}
	path, err := exec.LookPath("initdb")
	if err != nil {
		t.Fatal("missing @postgres_test//:postgres and initdb on PATH")
	}
	return filepath.Dir(path), ""
}

func postgresDSN(t *testing.T) string {
	t.Helper()
	// Keep the private Unix socket below the system path length limit.
	t.Setenv("TMPDIR", "/tmp")
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	bin, share := postgresBinaries(t, dir)
	var cred *syscall.Credential
	if os.Geteuid() == 0 {
		nobody, err := user.Lookup("nobody")
		if err != nil {
			t.Fatal(err)
		}
		uid, err := strconv.Atoi(nobody.Uid)
		if err != nil {
			t.Fatal(err)
		}
		gid, err := strconv.Atoi(nobody.Gid)
		if err != nil {
			t.Fatal(err)
		}
		cred = &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}
		if err := os.Chmod(filepath.Dir(dir), 0o711); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(dir, uid, gid); err != nil {
			t.Fatal(err)
		}
	}
	run := func(name string, args ...string) *exec.Cmd {
		cmd := exec.Command(filepath.Join(bin, name), args...)
		cmd.Dir = dir
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: cred}
		return cmd
	}
	args := []string{"-D", "data", "-U", "meter", "--no-locale", "--encoding=UTF8", "--auth=trust", "--no-sync"}
	if share != "" {
		args = append(args, "-L", share)
	}
	if out, err := run("initdb", args...).CombinedOutput(); err != nil {
		t.Fatalf("initdb: %v\n%s", err, out)
	}
	cmd := run("postgres", "-D", "data", "-h", "", "-k", dir)
	logFile, err := os.Create(filepath.Join(dir, "postgres.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		cmd.Process.Signal(syscall.SIGINT)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			cmd.Process.Kill()
			<-done
		}
	})
	dsn := fmt.Sprintf("host=%s user=meter dbname=postgres sslmode=disable", dir)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	timeout := time.After(20 * time.Second)
	for {
		if err = db.Ping(); err == nil {
			return dsn
		}
		select {
		case <-done:
		case <-timeout:
		case <-time.After(25 * time.Millisecond):
			continue
		}
		logs, _ := os.ReadFile(logFile.Name())
		t.Fatalf("postgres startup: %v\n%s", err, logs)
	}
}

func postgresServer(t *testing.T, dsn string, specs ...accountSpec) *server {
	t.Helper()
	s, err := newPostgresServer(dsn, fixture{Accounts: specs})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.store.(*postgresStore).db.Close() })
	return s
}

func TestPostgresBudgetsAndUsage(t *testing.T) {
	root := funded(1, 1000)
	root.OutstandingCap = 12
	exact, soft := funded(1, 7), funded(1, 0)
	exact.UnitKind, exact.Strategy = "execution_budget", "exact"
	soft.UnitKind, soft.Strategy = "provider_cash_exposure", "postpaid"
	s := postgresServer(t, postgresDSN(t), root, funded(2, 15), funded(3, 1000), exact, soft)
	now := time.Unix(1000, 123456789)
	s.now = func() time.Time { return now }
	q := request("nested")
	q.Subjects, q.MinUnits, q.Jti = path(3), 16, proto.String("token")
	_, err := s.Reserve(t.Context(), q)
	checkCode(t, err, codes.ResourceExhausted)
	if got := s.reconcile(); got.Balances[rootKey] != "1000" || got.Balances[childKey] != "15" || len(got.JTISpent) != 0 {
		t.Fatalf("failed admission left a debit or claim: %+v", got)
	}
	// Ten units are above the child's 10% bucket, but fit its balance.
	q.MinUnits, q.HolderId = 10, "another"
	r := mustReserve(t, s, q, 10)
	mustReserve(t, s, request("remaining"), 2)
	_, err = s.Reserve(t.Context(), request("blocked"))
	checkCode(t, err, codes.ResourceExhausted)
	other := request("exact")
	other.UnitKind, other.MinUnits = exact.UnitKind, 7
	mustReserve(t, s, other, 7)
	other.RequestId = "over"
	_, err = s.Reserve(t.Context(), other)
	checkCode(t, err, codes.ResourceExhausted)
	other.RequestId, other.UnitKind = "soft", soft.UnitKind
	mustReserve(t, s, other, 100)
	leaf := "tenant:t_01/user:u_01/session:s_01|" + credits
	if got := s.reconcile(); got.Balances[rootKey] != "988" || got.Balances[childKey] != "5" || got.Balances[leaf] != "990" ||
		got.Balances["tenant:t_01|execution_budget"] != "0" || got.Balances["tenant:t_01|provider_cash_exposure"] != "-100" {
		t.Fatalf("wrong prefix or dimension: %+v", got)
	}
	now = now.Add(time.Second)
	auth := settle(r, 2, 3, 6)
	auth.UnresolvedAttemptIds = []string{"attempt"}
	ack := mustSettle(t, s, auth)
	_, err = s.Settle(t.Context(), settle(r, 1, 0, 0))
	checkCode(t, err, codes.InvalidArgument)
	for _, bad := range []*meshv1.SettleRequest{settle(r, 3, 2, 6), settle(r, 3, 4, 5), settle(r, 3, 7, 6), settle(r, 3, 4, 11)} {
		bad.UsageEvents = []*meshv1.UsageEvent{{UsageEventId: "rejected"}}
		_, err = s.Settle(t.Context(), bad)
		checkCode(t, err, codes.InvalidArgument)
	}
	infra := func(id string, cpu uint64) *meshv1.UsageEvent {
		return &meshv1.UsageEvent{
			UsageEventId: id, ActorUid: "a", ActivationId: "x",
			Kind: &meshv1.UsageEvent_Infra{Infra: &meshv1.InfraUsage{CpuMs: cpu}},
		}
	}
	invalid := []*meshv1.UsageEvent{infra("partial", 100), {}}
	_, err = s.EmitUsage(t.Context(), &meshv1.EmitUsageRequest{UsageEvents: invalid})
	checkCode(t, err, codes.InvalidArgument)
	bad := settle(r, 3, 5, 8)
	bad.UsageEvents = invalid
	_, err = s.Settle(t.Context(), bad)
	checkCode(t, err, codes.InvalidArgument)
	for _, batch := range [][]*meshv1.UsageEvent{{infra("1", 30), infra("2", 20)}, {infra("1", 999), infra("3", 40)}, {infra("4", 10)}} {
		if _, err := s.EmitUsage(t.Context(), &meshv1.EmitUsageRequest{UsageEvents: batch}); err != nil {
			t.Fatal(err)
		}
	}
	now = ack.ExpiresAt.AsTime().Add(-time.Nanosecond)
	if got := s.reconcile(); got.ActiveReservations != 1 || got.Balances[rootKey] != "990" {
		t.Fatalf("early expiry: %+v", got)
	}
	now = now.Add(time.Nanosecond)
	got := s.reconcile()
	if got.ActiveReservations != 0 || got.Balances[rootKey] != "994" || got.Balances[childKey] != "9" || got.Balances[leaf] != "994" ||
		got.JTISpent["token"] != 3 || got.TotalDebited[rootKey] != 3 || got.UsageEventCount != 4 || got.InfraCPU["a:x"] != 40 {
		t.Fatalf("expiry or usage mismatch: %+v", got)
	}
	late := settle(r, 4, 6, 6)
	late.UsageEvents = []*meshv1.UsageEvent{{UsageEventId: "late", AttemptId: "attempt"}}
	for range 2 {
		_, err := s.Settle(t.Context(), late)
		checkCode(t, err, codes.FailedPrecondition)
	}
	if got := s.reconcile(); got.JTISpent["token"] != 6 || got.Balances[rootKey] != "994" || got.TotalDebited[leaf] != 6 || got.UsageEventCount != 5 {
		t.Fatalf("late fenced charge: %+v", got)
	}
}

func TestPostgresConcurrentClaim(t *testing.T) {
	dsn := postgresDSN(t)
	a, b, c := funded(1, 1000), funded(2, 1000), funded(3, 1000)
	a.Strategy, b.Strategy, c.Strategy = "exact", "exact", "exact"
	servers := []*server{postgresServer(t, dsn, a, b, c), postgresServer(t, dsn, a, b, c)}
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make(chan codes.Code, 100)
	for i := range 100 {
		wg.Go(func() {
			q := request(fmt.Sprintf("q%d", i))
			q.Subjects = path(2)
			q.Jti, q.JtiCap = proto.String("race"), proto.Uint64(50)
			<-start
			r, err := servers[i%2].Reserve(t.Context(), q)
			if err == nil && r.GrantedUnits != 1 {
				t.Errorf("unexpected grant: %v", r)
			}
			results <- status.Code(err)
		})
	}
	close(start)
	wg.Wait()
	close(results)
	counts := map[codes.Code]int{}
	for code := range results {
		counts[code]++
	}
	if counts[codes.OK] != 50 || counts[codes.ResourceExhausted] != 50 {
		t.Fatalf("100 concurrent reservations: %v", counts)
	}
	q := request("conflict")
	q.Subjects = path(2)
	q.HolderId, q.Jti, q.JtiCap = "other", proto.String("race"), proto.Uint64(50)
	_, err := servers[0].Reserve(t.Context(), q)
	checkCode(t, err, codes.AlreadyExists)
	var used uint64
	if err := servers[1].store.(*postgresStore).db.QueryRow("SELECT used FROM mesh_meter_limits WHERE jti='race'").Scan(&used); err != nil {
		t.Fatal(err)
	}
	if got := servers[1].reconcile(); used != 50 || got.ActiveReservations != 50 || got.Balances[rootKey] != "950" || got.Balances[childKey] != "950" {
		t.Fatalf("token used=%d, snapshot=%+v", used, got)
	}
	admin(t, servers[0], "expire", `{"all":true}`)
	if got := servers[1].reconcile(); got.ActiveReservations != 0 || got.Balances[rootKey] != "1000" || got.Balances[childKey] != "1000" {
		t.Fatalf("shared ancestors lost grants on expiry: %+v", got)
	}

	// Different claims contend directly on the same ancestors. Each pair
	// also races to create the same request ID through different pools.
	var grants [40]*meshv1.ReserveResponse
	start = make(chan struct{})
	for i := range grants {
		wg.Go(func() {
			q := request(fmt.Sprintf("paired-%d", i/2))
			q.Subjects = path(2 + (i/2)%2)
			q.Jti = proto.String(q.RequestId)
			<-start
			var err error
			grants[i], err = servers[i%2].Reserve(t.Context(), q)
			if err != nil {
				t.Errorf("paired reserve: %v", err)
			}
		})
	}
	close(start)
	wg.Wait()
	for i := 0; i < len(grants); i += 2 {
		if grants[i] == nil || !proto.Equal(grants[i], grants[i+1]) {
			t.Fatalf("conflicting replay: %v vs %v", grants[i], grants[i+1])
		}
	}
	if got := servers[1].reconcile(); got.ActiveReservations != 20 || got.Balances[rootKey] != "980" || got.Balances[childKey] != "980" {
		t.Fatalf("concurrent replay debited twice: %+v", got)
	}
}

func TestPostgresRestart(t *testing.T) {
	dsn := postgresDSN(t)
	specs := []accountSpec{funded(1, 1000), funded(2, 1000)}
	s := postgresServer(t, dsn, specs...)
	q := request("durable")
	q.Subjects, q.Jti, q.JtiCap, q.RequestHash = path(2), proto.String("token"), proto.Uint64(120), []byte("hash")
	r := mustReserve(t, s, q, 100)
	partial := settle(r, 1, 10, 30)
	partial.UsageEvents = []*meshv1.UsageEvent{{
		UsageEventId: "first", ActorUid: "actor", ActivationId: "activation",
		Kind: &meshv1.UsageEvent_Infra{Infra: &meshv1.InfraUsage{CpuMs: 50}},
	}}
	mustSettle(t, s, partial)
	drain := settle(r, 2, 15, 40)
	drain.Final, drain.UnresolvedAttemptIds = true, []string{"attempt"}
	if !mustSettle(t, s, drain).Final {
		t.Fatal("drain did not finalize")
	}
	before := s.reconcile()
	if err := s.store.(*postgresStore).db.Close(); err != nil {
		t.Fatal(err)
	}
	s = postgresServer(t, dsn, specs...)
	if got := s.reconcile(); !reflect.DeepEqual(got, before) {
		t.Fatalf("restart changed snapshot: %+v => %+v", before, got)
	}
	q.TtlSeconds++
	if got := mustReserve(t, s, q, 100); !proto.Equal(got, r) {
		t.Fatalf("original response changed: %v => %v", r, got)
	}
	for _, mutate := range []func(*meshv1.ReserveRequest){
		func(q *meshv1.ReserveRequest) { q.RequestedUnits++ },
		func(q *meshv1.ReserveRequest) { q.RequestId = "new"; q.HolderId = "other" },
		func(q *meshv1.ReserveRequest) { q.RequestId = "new"; q.Subjects = path(1) },
		func(q *meshv1.ReserveRequest) { q.RequestId = "new"; q.CostBasis.PriceVersion = "v2" },
		func(q *meshv1.ReserveRequest) { q.RequestId = "new"; q.RequestHash[0]++ },
		func(q *meshv1.ReserveRequest) { q.RequestId = "new"; q.JtiCap = nil },
		func(q *meshv1.ReserveRequest) { q.RequestId = "new"; q.JtiCap = proto.Uint64(121) },
	} {
		bad := proto.CloneOf(q)
		mutate(bad)
		_, err := s.Reserve(t.Context(), bad)
		checkCode(t, err, codes.AlreadyExists)
	}
	checkAttempts := func(want string) {
		t.Helper()
		var got string
		if err := s.store.(*postgresStore).db.QueryRow("SELECT unresolved_json FROM mesh_meter_reservations WHERE reservation_id=$1", r.ReservationId).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("unresolved=%s, want %s", got, want)
		}
	}
	checkAttempts(`["attempt"]`)
	late := settle(r, 3, 35, 40)
	late.UsageEvents = []*meshv1.UsageEvent{{UsageEventId: "late", AttemptId: "attempt"}}
	if _, err := s.EmitUsage(t.Context(), &meshv1.EmitUsageRequest{UsageEvents: late.UsageEvents}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		ack := mustSettle(t, s, late)
		if !ack.Final || ack.SettleSeq != 3 || ack.AuthorizedThroughUnits != 40 {
			t.Fatalf("late ack: %v", ack)
		}
	}
	checkAttempts("[]")
	want := snapshot{
		Balances:        map[string]json.Number{rootKey: "965", childKey: "965"},
		TotalDebited:    map[string]uint64{rootKey: 35, childKey: 35},
		JTISpent:        map[string]uint64{"token": 35},
		UsageEventCount: 2, UsageEventIDs: []string{"first", "late"},
		InfraCPU: map[string]uint64{"actor:activation": 50},
	}
	if got := s.reconcile(); !reflect.DeepEqual(got, want) {
		t.Fatalf("after recovery: %+v, want %+v", got, want)
	}
	q.RequestId = "next"
	mustReserve(t, s, q, 85)
}

func TestPostgresAdminAndUint64(t *testing.T) {
	s := postgresServer(t, postgresDSN(t), funded(1, math.MaxUint64-1))
	admin(t, s, "account", `{"subjects":[{"kind":"tenant","id":"t_01"}],"unit_kind":"customer_credits","balance":1}`)
	q := request("large")
	q.RequestedUnits = math.MaxUint64
	r := mustReserve(t, s, q, math.MaxUint64/10)
	mustSettle(t, s, settle(r, math.MaxUint64, 1, 2))
	id := fmt.Sprintf(`{"reservation_id":%q}`, r.ReservationId)
	admin(t, s, "fence", id)
	late := settle(r, 2, 7, 7)
	late.UsageEvents = []*meshv1.UsageEvent{{UsageEventId: "late", AttemptId: "attempt"}}
	_, err := s.Settle(t.Context(), late)
	checkCode(t, err, codes.InvalidArgument)
	admin(t, s, "expire", id)
	if got := s.reconcile(); got.Balances[rootKey] != "18446744073709551613" || got.TotalDebited[rootKey] != 1 || got.ActiveReservations != 0 {
		t.Fatalf("admin or uint64 counter: %+v", got)
	}
}

func TestPostgresSettlementChecksTimeAfterLock(t *testing.T) {
	s := postgresServer(t, postgresDSN(t), funded(1, 100))
	db := s.store.(*postgresStore).db
	base := time.Unix(1000, 0)
	var expired atomic.Bool
	s.now = func() time.Time {
		if expired.Load() {
			return base.Add(31 * time.Second)
		}
		return base
	}
	r := mustReserve(t, s, request("lease"), 10)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var blocker int
	if err := tx.QueryRow("SELECT pg_backend_pid() FROM mesh_meter_reservations WHERE reservation_id=$1 FOR UPDATE", r.ReservationId).Scan(&blocker); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.Settle(t.Context(), settle(r, 1, 0, 5))
		done <- err
	}()
	// Advance the clock only once PostgreSQL confirms that Settle is blocked.
	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting bool
		if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))", blocker).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("settlement did not wait on the row lock")
		}
		time.Sleep(time.Millisecond)
	}
	expired.Store(true)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	checkCode(t, <-done, codes.FailedPrecondition)
	if got := s.reconcile(); got.ActiveReservations != 0 || got.Balances[rootKey] != "100" {
		t.Fatal(got)
	}
}

func TestPostgresLegacyClaimMigration(t *testing.T) {
	dsn := postgresDSN(t)
	s := postgresServer(t, dsn, funded(1, 1000))
	q := request("old")
	q.Jti, q.JtiCap = proto.String("legacy"), proto.Uint64(12)
	r := mustReserve(t, s, q, 12)
	mustSettle(t, s, settle(r, 1, 3, 4))
	db := s.store.(*postgresStore).db
	// Recreate the original single-counter schema around a real request.
	if _, err := db.Exec(`ALTER TABLE mesh_meter_jti_claims
		DROP COLUMN subject_path, DROP COLUMN basis_hash,
		ADD COLUMN has_cap BOOLEAN NOT NULL DEFAULT true,
		ADD COLUMN jti_cap NUMERIC(20,0) NOT NULL DEFAULT 12,
		ADD COLUMN used NUMERIC(20,0) NOT NULL DEFAULT 12,
		ADD COLUMN spent NUMERIC(20,0) NOT NULL DEFAULT 3;
		DROP TABLE mesh_meter_limits;`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s = postgresServer(t, dsn)
	if got := s.reconcile(); got.JTISpent["legacy"] != 3 || got.Balances[rootKey] != "988" {
		t.Fatal(got)
	}
	q.RequestId = "new"
	_, err := s.Reserve(t.Context(), q)
	checkCode(t, err, codes.ResourceExhausted)
	q.CostBasis.Model = "another-model"
	_, err = s.Reserve(t.Context(), q)
	checkCode(t, err, codes.AlreadyExists)
}

func TestPostgresCommittedFinalReplay(t *testing.T) {
	dsn := postgresDSN(t)
	s := postgresServer(t, dsn, funded(1, 100))
	checkFinalReplay(t, s, func() *server { return postgresServer(t, dsn) })
}

// A snapshot runs its own full sweep. Inspect the stored rows directly.
func assertExpired(t *testing.T, db *sql.DB, id string, want bool) {
	t.Helper()
	var final, expired bool
	if err := db.QueryRow("SELECT final,expired FROM mesh_meter_reservations WHERE request_id=$1", id).Scan(&final, &expired); err != nil {
		t.Fatal(err)
	}
	if final != want || expired != want {
		t.Fatalf("%s: final=%t, expired=%t, want both %t", id, final, expired, want)
	}
}

func TestPostgresReserveScopesExpiry(t *testing.T) {
	root, other, budget := funded(1, 1), funded(1, 100), funded(1, 100)
	other.Subjects[0].Id = "t_02"
	budget.UnitKind = "execution_budget"
	s := postgresServer(t, postgresDSN(t), root, funded(2, 10), other, budget)
	db := s.store.(*postgresStore).db
	now := time.Unix(1000, 123456789)
	s.now = func() time.Time { return now }
	child := request("child")
	child.Subjects = path(2)
	r := mustReserve(t, s, child, 1)
	for _, id := range []string{"locked", "unrelated"} {
		q := request(id)
		q.Subjects, q.MinUnits = other.Subjects, 10
		mustReserve(t, s, q, 10)
	}
	q := request("budget")
	q.UnitKind, q.Jti = budget.UnitKind, proto.String("shared")
	mustReserve(t, s, q, 10)

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec("SELECT 1 FROM mesh_meter_reservations WHERE request_id='locked' FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	now = r.ExpiresAt.AsTime()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	// The child's hold consumes all of the shared parent's balance.
	if _, err := s.Reserve(ctx, request("parent")); err != nil {
		t.Fatal(err)
	}
	assertExpired(t, db, "child", true)
	assertExpired(t, db, "locked", false)
	assertExpired(t, db, "unrelated", false)
	assertExpired(t, db, "budget", false)

	// A JTI spans unit kinds. Its expired hold must commit even if the
	// parent has no credits left for the new request.
	next := request("cross-unit")
	next.Jti = q.Jti
	_, err = s.Reserve(ctx, next)
	checkCode(t, err, codes.ResourceExhausted)
	assertExpired(t, db, "budget", true)
	assertExpired(t, db, "parent", false)
	assertExpired(t, db, "unrelated", false)
}

func TestPostgresSweepBatchSkipsLocked(t *testing.T) {
	s := postgresServer(t, postgresDSN(t), funded(1, 1000))
	p := s.store.(*postgresStore)
	base := time.Now().Add(-time.Hour)
	s.now = func() time.Time { return base }
	for _, id := range []string{"a", "b", "c"} {
		q := request(id)
		q.Jti, q.MinUnits = proto.String("token"), 100
		mustReserve(t, s, q, 100)
	}
	live := request("live")
	live.TtlSeconds, live.MinUnits = 7200, 100
	mustReserve(t, s, live, 100)

	tx, err := p.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var locked string
	if err := tx.QueryRow("SELECT request_id FROM mesh_meter_reservations WHERE request_id <> 'live' ORDER BY reservation_id LIMIT 1 FOR UPDATE").Scan(&locked); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := p.sweepBatch(ctx, time.Now(), 1); err != nil {
		t.Fatal(err)
	}
	assertExpired(t, p.db, locked, false)
	count := func() int {
		t.Helper()
		var n int
		if err := p.db.QueryRowContext(ctx, "SELECT count(*) FROM mesh_meter_reservations WHERE expired").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(); n != 1 {
		t.Fatalf("batch expired %d rows, want 1", n)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.runSweeper(ctx, 10*time.Millisecond)
	}()
	defer func() { cancel(); <-done }()
	waitFor := func(want int) {
		t.Helper()
		for count() != want {
			select {
			case <-ctx.Done():
				t.Fatalf("waiting for %d expired rows: %v", want, ctx.Err())
			case <-time.After(time.Millisecond):
			}
		}
	}
	waitFor(2)
	assertExpired(t, p.db, locked, false)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	waitFor(3)
	assertExpired(t, p.db, "live", false)
	if got := s.reconcile(); got.Balances[rootKey] != "900" || got.ActiveReservations != 1 {
		t.Fatalf("unexpected balances after sweep: %+v", got)
	}
}
