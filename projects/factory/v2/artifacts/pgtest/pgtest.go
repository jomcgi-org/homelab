// Package pgtest runs a real PostgreSQL 16 from @postgres_test for factory_v2
// integration tests (RLS isolation, write-once blobs/commits, and FACT-12).
package pgtest

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	_ "github.com/lib/pq" // registers the postgres driver

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/migrations"
)

// Server is one running PostgreSQL instance for tests.
type Server struct {
	port int
	cmd  *exec.Cmd
	dir  string
}

var (
	dbSeq   atomic.Int64
	current *Server
	mu      sync.Mutex
)

// Main starts postgres, migrates a template database owned by factory_v2, runs
// the package's tests, and stops postgres. Call it from TestMain.
func Main(m *testing.M) int {
	srv, err := start()
	if err != nil {
		fmt.Fprintln(os.Stderr, "v2 pgtest:", err)
		return 1
	}
	defer srv.stop()
	if err := srv.createTemplate(); err != nil {
		fmt.Fprintln(os.Stderr, "v2 pgtest template:", err)
		return 1
	}
	mu.Lock()
	current = srv
	mu.Unlock()
	return m.Run()
}

// DSN returns a connection string for the named database and user.
func (s *Server) DSN(db, role string) string {
	return fmt.Sprintf("host=127.0.0.1 port=%d user=%s dbname=%s sslmode=disable", s.port, role, db)
}

func (s *Server) createTemplate() error {
	admin, err := sql.Open("postgres", s.DSN("postgres", "test"))
	if err != nil {
		return err
	}
	defer admin.Close()
	if _, err := admin.Exec("CREATE DATABASE migrated_template OWNER factory_v2"); err != nil {
		return err
	}
	db, err := sql.Open("postgres", s.DSN("migrated_template", "factory_v2"))
	if err != nil {
		return err
	}
	defer db.Close()
	return migrations.Apply(context.Background(), db)
}

// NewDB creates an isolated migrated database for one test and returns the
// owner (factory_v2) DSN.
func NewDB(t testing.TB) string {
	t.Helper()
	mu.Lock()
	srv := current
	mu.Unlock()
	if srv == nil {
		t.Fatal("pgtest: call pgtest.Main from TestMain")
	}
	name := fmt.Sprintf("v2t%d_%d", os.Getpid(), dbSeq.Add(1))
	admin, err := sql.Open("postgres", srv.DSN("postgres", "test"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	if _, err := admin.Exec("CREATE DATABASE " + name + " TEMPLATE migrated_template OWNER factory_v2"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP DATABASE " + name + " WITH (FORCE)"); err != nil {
			t.Errorf("drop test database %s: %v", name, err)
		}
	})
	return srv.DSN(name, "factory_v2")
}

// OpenAsRole opens a connection to the same database as db using role.
func OpenAsRole(t testing.TB, db *sql.DB, role string) *sql.DB {
	t.Helper()
	dsn := DSNAsRole(t, db, role)
	other, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Close() })
	return other
}

// DSNAsRole returns a DSN for the same database as db using role.
func DSNAsRole(t testing.TB, db *sql.DB, role string) string {
	t.Helper()
	var name string
	if err := db.QueryRow("SELECT current_database()").Scan(&name); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	srv := current
	mu.Unlock()
	return srv.DSN(name, role)
}

func findRoot() (bin, share, root string, err error) {
	srcdir := os.Getenv("TEST_SRCDIR")
	candidates := []string{
		filepath.Join(srcdir, "+postgres+postgres_test"),
		filepath.Join(srcdir, "postgres_test"),
		filepath.Join(srcdir, "_main", "external", "+postgres+postgres_test"),
		filepath.Join(srcdir, "_main", "external", "postgres_test"),
	}
	for _, c := range candidates {
		deb := filepath.Join(c, "usr", "lib", "postgresql", "16")
		if _, err := os.Stat(filepath.Join(deb, "bin", "postgres")); err == nil {
			return filepath.Join(deb, "bin"), filepath.Join(c, "usr", "share", "postgresql", "16"), c, nil
		}
		if _, err := os.Stat(filepath.Join(c, "bin", "postgres")); err == nil {
			return filepath.Join(c, "bin"), filepath.Join(c, "share"), c, nil
		}
	}
	return "", "", "", fmt.Errorf("postgres_test binaries not found under TEST_SRCDIR=%q", srcdir)
}

var samples = map[string]string{
	"postgresql.conf.sample": "listen_addresses = '127.0.0.1'\nmax_connections = 100\nshared_buffers = 128MB\n" +
		"dynamic_shared_memory_type = posix\nlog_timezone = 'UTC'\ntimezone = 'UTC'\n",
	"pg_hba.conf.sample":   "local all all trust\nhost all all 127.0.0.1/32 trust\nhost all all ::1/128 trust\n",
	"pg_ident.conf.sample": "# MAPNAME SYSTEM-USERNAME PG-USERNAME\n",
}

func start() (*Server, error) {
	bin, share, root, err := findRoot()
	if err != nil {
		return nil, err
	}
	for name, content := range samples {
		p := filepath.Join(share, name)
		if _, err := os.Stat(p); os.IsNotExist(err) {
			if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
				return nil, err
			}
		}
	}
	base := os.Getenv("TEST_TMPDIR")
	dir, err := os.MkdirTemp(base, "v2pgdata")
	if err != nil {
		return nil, err
	}
	srv := &Server{dir: dir}
	started := false
	defer func() {
		if !started {
			srv.stop()
		}
	}()
	var cred *syscall.Credential
	if os.Getuid() == 0 {
		nobody, err := user.Lookup("nobody")
		if err != nil {
			return nil, err
		}
		uid, _ := strconv.Atoi(nobody.Uid)
		gid, _ := strconv.Atoi(nobody.Gid)
		cred = &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}
		if err := os.Chown(dir, uid, gid); err != nil {
			return nil, err
		}
		for p := filepath.Dir(dir); p != "/" && p != "."; p = filepath.Dir(p) {
			if fi, err := os.Stat(p); err == nil {
				_ = os.Chmod(p, fi.Mode().Perm()|0o711)
			}
		}
		if out, err := exec.Command("chmod", "-R", "a+rX", root).CombinedOutput(); err != nil {
			return nil, fmt.Errorf("chmod postgres runfiles: %v: %s", err, out)
		}
	}
	run := func(name string, args ...string) *exec.Cmd {
		cmd := exec.Command(filepath.Join(bin, name), args...)
		if cred != nil {
			cmd.SysProcAttr = &syscall.SysProcAttr{Credential: cred}
		}
		return cmd
	}
	data := filepath.Join(dir, "data")
	if cred != nil {
		if err := os.Mkdir(data, 0o700); err != nil {
			return nil, err
		}
		if err := os.Chown(data, int(cred.Uid), int(cred.Gid)); err != nil {
			return nil, err
		}
	}
	if out, err := run("initdb", "-D", data, "--no-locale", "-U", "test", "-L", share).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("initdb: %v: %s", err, out)
	}
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	logFile, err := os.Create(filepath.Join(dir, "postgres.log"))
	if err != nil {
		return nil, err
	}
	defer logFile.Close()
	cmd := run("postgres", "-D", data, "-p", strconv.Itoa(port), "-c", "unix_socket_directories=", "-c", "fsync=off")
	srv.port = port
	srv.cmd = cmd
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		db, _ := sql.Open("postgres", srv.DSN("postgres", "test"))
		err = db.Ping()
		if err == nil {
			roles := strings.Join([]string{
				"CREATE ROLE factory_v2 LOGIN NOINHERIT NOBYPASSRLS;",
				"CREATE ROLE factory_v2_artifacts LOGIN NOINHERIT NOBYPASSRLS;",
				"CREATE ROLE factory_v2_intsec LOGIN NOINHERIT NOBYPASSRLS;",
				"CREATE ROLE factory_v2_worker LOGIN NOINHERIT NOBYPASSRLS;",
				"CREATE ROLE factory_broker_accounting LOGIN NOINHERIT NOBYPASSRLS;",
			}, "\n")
			_, err = db.Exec(roles)
			db.Close()
			if err != nil {
				return nil, err
			}
			started = true
			return srv, nil
		}
		db.Close()
		if time.Now().After(deadline) {
			logs, _ := os.ReadFile(logFile.Name())
			return nil, fmt.Errorf("postgres not ready: %v\n%s", err, logs)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (s *Server) stop() {
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Signal(syscall.SIGTERM)
		done := make(chan struct{})
		go func() { _ = s.cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = s.cmd.Process.Kill()
			<-done
		}
		s.cmd = nil
	}
	if err := os.RemoveAll(s.dir); err != nil {
		fmt.Fprintln(os.Stderr, "v2 pgtest: remove data directory:", err)
	}
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}
