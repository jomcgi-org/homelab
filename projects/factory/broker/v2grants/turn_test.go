package v2grants

import (
	"context"
	"database/sql"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/pgtest"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/store"
)

// turn is an active grant with the limits of a deployed one, which is one call
// at a time, and a broker that reaches Postgres over a wire.
type turn struct {
	owner         *sql.DB
	wire          *wire
	grants        *Store
	codex, claude http.Handler
	token         string
	atProvider    func() // runs while a call is at the provider
	providerCalls atomic.Int32
}

func newTurn(t *testing.T) *turn {
	t.Helper()
	const actor, uid = "coder-1", "uid-1"
	owner, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { owner.Close() })
	artifacts := &store.Store{DB: pgtest.OpenAsRole(t, owner, "factory_v2_artifacts")}
	if _, _, err := artifacts.ReserveGrant(t.Context(), store.ReserveGrantParams{
		TurnID: "turn-1", WorkflowID: "wi/homelab/HOME/1", TurnSeq: 1,
		Atespace: "factory-r-homelab", PoolNamespace: "factory-r-homelab", PoolName: "coder-v2",
		ActorName: actor, Role: "coder", ModelAllowlist: []string{"claude-sonnet-4-5", "gpt-5-codex"},
		OutputPrefix: "turns/1", MaxConcurrency: 1, ExpiresAt: time.Now().UTC().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := artifacts.ActivateGrant(t.Context(), "turn-1", uid); err != nil {
		t.Fatal(err)
	}

	n := &turn{owner: owner, wire: newWire(t, pgtest.DSNAsRole(t, owner, "factory_broker_accounting"))}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n.providerCalls.Add(1)
		if n.atProvider != nil {
			n.atProvider()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"1","usage":{"input_tokens":1000,"output_tokens":100}}`)
	}))
	t.Cleanup(provider.Close)
	db, err := open(n.wire.dsn, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	codex, claude, _, idp, signer := newV2RelayFixture(t, db, provider.URL, 50_000)
	n.codex, n.claude, n.grants = codex, claude, claude.V2Grants.(*Store)
	n.token = signActor(t, idp, signer, "factory-r-homelab", actor, uid)
	return n
}

// request is one model call of the turn.
func (n *turn) request(provider string) *http.Request {
	path, model := "/anthropic/v1/messages", "claude-sonnet-4-5"
	if provider == "codex" {
		path, model = "/v1/responses", "gpt-5-codex"
	}
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"`+model+`"}`))
	req.Header.Set("Authorization", "Bearer "+n.token)
	req.Header.Set("User-Agent", "claude-cli/2.1.329")
	req.Header.Set("X-App", "cli")
	return req
}

func (n *turn) call(provider string) *httptest.ResponseRecorder {
	relay := n.claude
	if provider == "codex" {
		relay = n.codex
	}
	rec := httptest.NewRecorder()
	relay.ServeHTTP(rec, n.request(provider))
	return rec
}

const (
	// reservations makes every statement wait that reads a reservation.
	reservations = `LOCK TABLE factory_v2.turn_reservation IN ACCESS EXCLUSIVE MODE`
	// grantRow makes every statement wait that changes the grant.
	grantRow = `SELECT FROM factory_v2.turn_grant FOR UPDATE`
)

// lock holds a lock of Postgres until unlock.
func (n *turn) lock(t *testing.T, statement string) (unlock func()) {
	t.Helper()
	tx, err := n.owner.Begin()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	if _, err := tx.Exec(statement); err != nil {
		t.Fatal(err)
	}
	return func() { _ = tx.Rollback() }
}

// wire is a TCP link to Postgres that a test can break. A broken link stays
// open and tells neither end what it lost.
type wire struct {
	dsn   string
	loses atomic.Int32
}

const (
	nothing int32 = iota
	results       // Postgres runs a statement, and its result is lost
	everything
)

func newWire(t *testing.T, dsn string) *wire {
	t.Helper()
	_, port, _ := strings.Cut(dsn, "port=")
	port, _, _ = strings.Cut(port, " ")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	w := &wire{dsn: strings.Replace(dsn, "port="+port, "port="+strconv.Itoa(listener.Addr().(*net.TCPAddr).Port), 1)}
	open, end := context.WithCancel(context.Background())
	t.Cleanup(end)
	context.AfterFunc(open, func() { listener.Close() })
	go func() {
		for {
			broker, err := listener.Accept()
			if err != nil {
				return
			}
			postgres, err := net.Dial("tcp", "127.0.0.1:"+port)
			if err != nil {
				broker.Close()
				continue
			}
			context.AfterFunc(open, func() { broker.Close(); postgres.Close() })
			go w.carry(postgres, broker, func([]byte) bool { return false })
			// A result starts with BindComplete.
			go w.carry(broker, postgres, func(p []byte) bool { return w.loses.Load() == results && p[0] == '2' })
		}
	}()
	return w
}

func (w *wire) carry(to, from net.Conn, lost func([]byte) bool) {
	p := make([]byte, 32<<10)
	for {
		n, err := from.Read(p)
		broken := w.loses.Load() == everything
		if n > 0 && !broken && !lost(p[:n]) {
			_, _ = to.Write(p[:n])
		}
		if err != nil {
			if !broken {
				to.Close()
			}
			return
		}
	}
}
