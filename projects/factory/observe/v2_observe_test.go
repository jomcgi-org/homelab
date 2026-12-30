package observe

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
	v2migrations "github.com/jomcgi/homelab/projects/factory/v2/artifacts/migrations"
)

// v2DB spins up a fresh database on the shared pgtest cluster, runs the real
// factory_v2 migrations, seeds representative v2 rows (including factory-intsec
// embargo rows), and creates a read-only non-INTSEC reader role.
func v2DB(t *testing.T) (owner, admin *sql.DB, port, dbName, readerRole string) {
	t.Helper()
	baseDSN := pgtest.NewDB(t)
	port = regexp.MustCompile(`port=(\d+)`).FindStringSubmatch(baseDSN)[1]

	adminDSN := "postgres://test@127.0.0.1:" + port + "/postgres?sslmode=disable"
	admin, err := sql.Open("postgres", adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })

	// Create a dedicated database name unique per test while testing
	// factory_v2 schema semantics.
	var suffix string
	if err := admin.QueryRow(`SELECT substr(md5(random()::text || clock_timestamp()::text), 1, 10)`).Scan(&suffix); err != nil {
		t.Fatal(err)
	}
	dbName = "v2obs_" + suffix
	readerRole = "v2_reader_" + suffix
	ownerRole := "v2_owner_" + suffix

	if _, err := admin.Exec(fmt.Sprintf(`CREATE ROLE %q LOGIN NOINHERIT`, ownerRole)); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(fmt.Sprintf(`CREATE ROLE %q LOGIN NOINHERIT`, readerRole)); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(fmt.Sprintf(`CREATE DATABASE %q OWNER %q`, dbName, ownerRole)); err != nil {
		t.Fatal(err)
	}

	ownerDSN := fmt.Sprintf("postgres://%s@127.0.0.1:%s/%s?sslmode=disable", ownerRole, port, dbName)
	owner, err = sql.Open("postgres", ownerDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { owner.Close() })

	if err := v2migrations.Apply(context.Background(), owner); err != nil {
		t.Fatalf("apply factory_v2 migrations: %v", err)
	}

	// Provision read-only non-INTSEC observer/factory reader on the five reviewed
	// factory_v2 relations (turn_grant, turn_commit, review_admission,
	// review_shadow_diff, review_candidate).
	provision := fmt.Sprintf(`
GRANT USAGE ON SCHEMA factory_v2 TO %[1]q;
GRANT SELECT ON factory_v2.turn_grant, factory_v2.turn_commit,
    factory_v2.review_admission, factory_v2.review_shadow_diff,
    factory_v2.review_candidate TO %[1]q;
CREATE POLICY turn_grant_reader ON factory_v2.turn_grant
    FOR SELECT TO %[1]q
    USING (atespace <> 'factory-intsec');
CREATE POLICY turn_commit_reader ON factory_v2.turn_commit
    FOR SELECT TO %[1]q
    USING (EXISTS (
        SELECT 1 FROM factory_v2.turn_grant g
        WHERE g.turn_id = turn_commit.turn_id AND g.atespace <> 'factory-intsec'
    ));
CREATE POLICY review_admission_reader ON factory_v2.review_admission
    FOR SELECT TO %[1]q USING (true);
CREATE POLICY review_shadow_diff_reader ON factory_v2.review_shadow_diff
    FOR SELECT TO %[1]q USING (true);
CREATE POLICY review_candidate_reader ON factory_v2.review_candidate
    FOR SELECT TO %[1]q USING (true);
`, readerRole)
	if _, err := owner.Exec(provision); err != nil {
		t.Fatalf("provision v2 reader: %v", err)
	}

	seed := `
INSERT INTO factory_v2.turn_grant (
    turn_id, workflow_id, turn_seq, atespace, pool_namespace, pool_name,
    actor_name, actor_uid, state, role, output_prefix, expires_at
) VALUES
    ('turn-home-1', 'wi/homelab/HOME/HOME-42', 1, 'factory-r-homelab', 'substrate-coder-v2', 'coder-v2',
     'actor-home-1', 'uid-home-1', 'committed', 'coder', 'v2/runs/h1/0001-turn-home-1', now() + interval '1 hour'),
    ('turn-intsec-1', 'pass/intsec/2026-12-14', 1, 'factory-intsec', 'factory-intsec', 'intsec',
     'actor-intsec-1', 'uid-intsec-1', 'committed', 'intsec', 'v2/runs/i1/0001-turn-intsec-1', now() + interval '1 hour'),
    ('turn-triage-1', 'pass/triage/2026-12-14', 1, 'factory-r-homelab-planner', 'factory-r-homelab-planner', 'planner',
     'actor-triage-1', 'uid-triage-1', 'committed', 'triage', 'v2/runs/t1/0001-turn-triage-1', now() + interval '1 hour'),
    ('turn-guide-1', 'pass/tool-guidance/2026-12-14', 1, 'tool-guidance', 'tool-guidance', 'tool-guidance',
     'actor-guide-1', 'uid-guide-1', 'active', 'tool-guidance', 'v2/runs/g1/0001-turn-guide-1', now() + interval '1 hour');

INSERT INTO factory_v2.turn_commit (turn_id, manifest_sha256, manifest_json) VALUES
    ('turn-home-1', repeat('a', 64), '{"status":"ok","issue":"HOME-42"}'),
    ('turn-intsec-1', repeat('b', 64), '{"status":"ok","finding":"EMBARGOED INTSEC-7"}'),
    ('turn-triage-1', repeat('c', 64), '{"status":"ok","schedule":"triage"}');

INSERT INTO factory_v2.review_admission (
    admission_id, pool_key, repo_key, pr_number, head_sha, kind, state, workflow_id
) VALUES
    ('adm-1', 'reviewer-v2-systrap', 'jomcgi-org/homelab', 101, 'head101', 'post_push', 'admitted', 'pr-review/jomcgi-org/homelab/101');

INSERT INTO factory_v2.review_shadow_diff (
    repo_key, pr_number, head_sha, v2_verdict, v2_round_class, v2_findings_count, parity_ok
) VALUES
    ('jomcgi-org/homelab', 101, 'head101', 'approve', 'initial', 0, true);

INSERT INTO factory_v2.review_candidate (
    basis_hash, repo_key, author_app, branch, commit_sha, tree_sha, merge_base,
    rules_digest, turn_id, findings_blob_key, findings_sha256, coverage_complete, expires_at
) VALUES
    ('basis-1', 'jomcgi-org/homelab', 'factory-author', 'factory/HOME-42', 'head101', 'tree101', 'base101',
     'rules101', 'turn-home-1', 'v2/runs/h1/findings.jsonl', repeat('d', 64), true, now() + interval '1 hour');
`
	if _, err := owner.Exec(seed); err != nil {
		t.Fatalf("seed factory_v2: %v", err)
	}
	return owner, admin, port, dbName, readerRole
}

func TestK8sGetWorkerPools(t *testing.T) {
	r, api := newReader(t, map[string]string{
		"/apis/ate.dev/v1/namespaces/factory/workerpools": `{"metadata":{},"items":[
			{"metadata":{"name":"coder-v2","namespace":"factory","creationTimestamp":"2026-12-14T00:00:00Z"},
			 "spec":{"replicas":1,"workerImage":"ghcr.io/jomcgi-org/homelab/substrate-fork/ateworker-gvisor:r6"},
			 "status":{"readyReplicas":1,"availableReplicas":1}}]}`,
	})
	out, err := r.K8sGet(context.Background(), GetArgs{Kind: "workerpools", Namespace: "factory"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Count != 1 || len(out.Items) != 1 || out.Items[0]["name"] != "coder-v2" || out.Items[0]["readyReplicas"] != 1.0 {
		t.Fatalf("workerpools = %+v", out)
	}
	if len(api.paths) != 1 || !strings.HasPrefix(api.paths[0], "/apis/ate.dev/v1/namespaces/factory/workerpools") {
		t.Fatalf("api paths = %v", api.paths)
	}
	// Retired kagent kind 'agents' is rejected.
	var pe *ParamError
	if _, err := r.K8sGet(context.Background(), GetArgs{Kind: "agents", Namespace: "factory"}); !errors.As(err, &pe) || pe.Param != "kind" {
		t.Fatalf("retired agents kind: %v", err)
	}
}

func TestFactoryV2SQLReadsAndEmbargoesIntsec(t *testing.T) {
	owner, admin, port, dbName, readerRole := v2DB(t)
	readerBase := fmt.Sprintf("postgres://%s@127.0.0.1:%s/postgres?sslmode=disable", readerRole, port)
	f := &FactorySQL{
		Factory: &FactoryDB{
			BaseURL:     readerBase,
			ReadTimeout: 5 * time.Second,
			Ready:       FactoryReaderReady,
			ReadyByDatabase: map[string]string{
				dbName: FactoryV2ReaderReady,
			},
		},
		FactoryAtespaces: []string{coderAtespace},
		Databases:        []string{dbName},
	}
	t.Cleanup(f.Factory.Close)

	ctx := context.Background()

	// Schema listing returns the exact five reviewed factory_v2 relations.
	schemaRes, err := f.Schema(ctx, coderAtespace, SchemaArgs{Database: dbName})
	if err != nil {
		t.Fatalf("schema listing: %v", err)
	}
	var rels []string
	for _, tbl := range schemaRes.Tables {
		if tbl.Schema == "factory_v2" {
			rels = append(rels, tbl.Name)
		}
	}
	slices.Sort(rels)
	if !slices.Equal(rels, FactoryV2Relations) {
		t.Fatalf("factory_v2 relations = %v, want %v", rels, FactoryV2Relations)
	}

	// Querying all five reviewed factory_v2 views/tables succeeds and hides factory-intsec.
	for q, want := range map[string]string{
		`SELECT turn_id FROM factory_v2.turn_grant ORDER BY turn_id`:                       "turn-guide-1,turn-home-1,turn-triage-1",
		`SELECT turn_id FROM factory_v2.turn_commit ORDER BY turn_id`:                      "turn-home-1,turn-triage-1",
		`SELECT admission_id FROM factory_v2.review_admission`:                             "adm-1",
		`SELECT v2_verdict FROM factory_v2.review_shadow_diff`:                             "approve",
		`SELECT basis_hash FROM factory_v2.review_candidate`:                               "basis-1",
		`SELECT count(*)::text FROM factory_v2.turn_grant WHERE atespace='factory-intsec'`: "0",
	} {
		if got := strings.Join(titles(t, f, coderAtespace, dbName, q), ","); got != want {
			t.Errorf("%s = %q, want %q", q, got, want)
		}
	}

	// FactoryV2ReaderReady fails closed if BYPASSRLS, a write grant, a withheld
	// table grant, or a weakened RLS policy is introduced.
	for _, tc := range []struct {
		name  string
		setup func()
		undo  func()
	}{
		{
			name: "BYPASSRLS",
			setup: func() {
				if _, err := admin.Exec(fmt.Sprintf(`ALTER ROLE %q BYPASSRLS`, readerRole)); err != nil {
					t.Fatal(err)
				}
			},
			undo: func() {
				if _, err := admin.Exec(fmt.Sprintf(`ALTER ROLE %q NOBYPASSRLS`, readerRole)); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "write grant on turn_grant",
			setup: func() {
				if _, err := owner.Exec(fmt.Sprintf(`GRANT INSERT ON factory_v2.turn_grant TO %q`, readerRole)); err != nil {
					t.Fatal(err)
				}
			},
			undo: func() {
				if _, err := owner.Exec(fmt.Sprintf(`REVOKE INSERT ON factory_v2.turn_grant FROM %q`, readerRole)); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "withheld turn_blob grant",
			setup: func() {
				if _, err := owner.Exec(fmt.Sprintf(`GRANT SELECT ON factory_v2.turn_blob TO %q`, readerRole)); err != nil {
					t.Fatal(err)
				}
			},
			undo: func() {
				if _, err := owner.Exec(fmt.Sprintf(`REVOKE SELECT ON factory_v2.turn_blob FROM %q`, readerRole)); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "permissive bypass policy on turn_grant",
			setup: func() {
				if _, err := owner.Exec(fmt.Sprintf(`CREATE POLICY bypass_reader ON factory_v2.turn_grant FOR SELECT TO %q USING (true)`, readerRole)); err != nil {
					t.Fatal(err)
				}
			},
			undo: func() {
				if _, err := owner.Exec(`DROP POLICY bypass_reader ON factory_v2.turn_grant`); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.setup()
			defer tc.undo()
			if _, err := f.SQL(ctx, coderAtespace, SQLArgs{Database: dbName, Query: `SELECT 1`}); !errors.Is(err, ErrNotReady) {
				t.Fatalf("%s: got %v, want ErrNotReady", tc.name, err)
			}
		})
	}
}

func TestActiveGuidanceSessionUsesFactoryV2TurnGrant(t *testing.T) {
	owner, _, port, dbName, readerRole := v2DB(t)
	readerDSN := fmt.Sprintf("postgres://%s@127.0.0.1:%s/%s?sslmode=disable", readerRole, port, dbName)
	observer, err := sql.Open("postgres", readerDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { observer.Close() })

	r, api := newReader(t, map[string]string{
		"/api/v1/query": `{"status":"success","data":{"resultType":"vector","result":[]}}`,
	})
	r.DB = observer
	const body = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"metrics","arguments":{"query":"factory_mandoline_calls_total"}}}`

	h := &Handler{
		Reader:       r,
		Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
		GuidanceOnly: true,
		Verifier:     v2ActorVerifier{atespace: "tool-guidance", actor: "actor-guide-1", uid: "uid-guide-1"},
	}
	if code, _ := call(t, h, "Bearer x", body); code != http.StatusOK || len(api.paths) != 1 {
		t.Fatalf("active v2 guidance grant: code=%d paths=%v", code, api.paths)
	}
	// Wrong actor UID is denied.
	h.Verifier = v2ActorVerifier{atespace: "tool-guidance", actor: "actor-guide-1", uid: "uid-wrong"}
	if code, _ := call(t, h, "Bearer x", body); code != http.StatusForbidden {
		t.Fatalf("wrong actor uid: code=%d, want 403", code)
	}
	// Revoking the grant immediately blocks subsequent calls.
	if _, err := owner.Exec(`UPDATE factory_v2.turn_grant SET state='revoked', revoked_at=now() WHERE turn_id='turn-guide-1'`); err != nil {
		t.Fatal(err)
	}
	h.Verifier = v2ActorVerifier{atespace: "tool-guidance", actor: "actor-guide-1", uid: "uid-guide-1"}
	if code, _ := call(t, h, "Bearer x", body); code != http.StatusForbidden {
		t.Fatalf("revoked v2 guidance grant: code=%d, want 403", code)
	}
}

type v2ActorVerifier struct{ atespace, actor, uid string }

func (v v2ActorVerifier) Verify(context.Context, string) (actorjwt.Identity, error) {
	return actorjwt.Identity{
		Subject:   "actor/" + v.atespace + "/" + v.actor,
		Atespace:  v.atespace,
		ActorName: v.actor,
		ActorUID:  v.uid,
	}, nil
}

func TestTriageReadsFactoryV2Turns(t *testing.T) {
	_, _, port, dbName, readerRole := v2DB(t)
	readerDSN := fmt.Sprintf("postgres://%s@127.0.0.1:%s/%s?sslmode=disable", readerRole, port, dbName)
	observer, err := sql.Open("postgres", readerDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { observer.Close() })

	out, err := (&Reader{DB: observer}).Triage(context.Background(), TriageArgs{}, time.Now())
	if err != nil {
		t.Fatalf("Triage on factory_v2: %v", err)
	}
	if len(out.Runs) != 1 || out.Runs[0].RunID != "turn-triage-1" || out.Runs[0].ReportStatus != "committed" {
		t.Fatalf("factory_v2 triage runs = %+v", out.Runs)
	}
	if len(out.Index) != 0 || len(out.Actions) != 0 || len(out.Overrides) != 0 {
		t.Fatalf("unexpected non-empty legacy collections: %+v", out)
	}
}
