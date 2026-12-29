package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	defaultCheckpointPath  = "/proc/gvisor/checkpoint"
	defaultSpecEnvironPath = "/proc/gvisor/spec_environ"
	defaultProcRoot        = "/proc"
	defaultHealthzAddr     = ":80"
)

// DefaultStaticSeedConfigs are checked during seed boot when no explicit
// --seed-config path is provided; at least one must exist and be readable.
var DefaultStaticSeedConfigs = []string{
	"/etc/factory-v2/claude/settings.json",
	"/etc/factory-v2/codex/config.toml",
}

// VerifyStaticConfigs confirms that static CLI config files exist and are
// readable during offline seed boot. When explicitPaths is non-empty, every
// listed file must be readable; otherwise at least one default seed config
// must be readable.
func VerifyStaticConfigs(explicitPaths []string) ([]string, error) {
	if len(explicitPaths) > 0 {
		var found []string
		for _, p := range explicitPaths {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			if err := checkReadableFile(p); err != nil {
				return nil, fmt.Errorf("static seed config %q: %w", p, err)
			}
			found = append(found, p)
		}
		if len(found) == 0 {
			return nil, errors.New("no static seed config paths provided")
		}
		return found, nil
	}

	var found []string
	for _, p := range DefaultStaticSeedConfigs {
		if err := checkReadableFile(p); err == nil {
			found = append(found, p)
		}
	}
	if len(found) == 0 {
		return nil, fmt.Errorf("no readable static seed config found in %v", DefaultStaticSeedConfigs)
	}
	return found, nil
}

func checkReadableFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return errors.New("expected file, got directory")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	buf := make([]byte, 1)
	_, err = f.Read(buf)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// VerifyPreCheckpointIsolation enforces the seed boot invariants from
// projects/factory/v2-architecture.md and docs/forks.md before writing to
// /proc/gvisor/checkpoint:
//  1. /proc/self/fd holds only FDs 0..3, any explicitly allowed FDs (such as
//     the directory handle used for scanning), and Go runtime internal kernel
//     FDs (eventpoll, eventfd, signalfd, timerfd, cgroup cpu.max, /dev/null),
//     with zero open sockets or stray regular files.
//  2. /proc/net/{tcp,tcp6,udp,udp6} contain zero open sockets (AF_UNIX-only).
func VerifyPreCheckpointIsolation(procRoot string, extraAllowedFDs ...int) error {
	if procRoot == "" {
		procRoot = defaultProcRoot
	}
	if err := verifyOpenFDs(filepath.Join(procRoot, "self", "fd"), extraAllowedFDs...); err != nil {
		return err
	}
	for _, table := range []string{"tcp", "tcp6", "udp", "udp6"} {
		p := filepath.Join(procRoot, "net", table)
		if err := verifyEmptyProcNetTable(p); err != nil {
			return err
		}
	}
	return nil
}

func isAllowedRuntimeFDTarget(target string) bool {
	switch target {
	case "anon_inode:[eventpoll]",
		"anon_inode:[eventfd]",
		"anon_inode:[signalfd]",
		"anon_inode:[timerfd]",
		"/dev/null":
		return true
	}
	return strings.HasPrefix(target, "/sys/fs/cgroup/")
}

func verifyOpenFDs(fdDir string, extraAllowedFDs ...int) error {
	allowed := map[int]bool{
		0: true,
		1: true,
		2: true,
		3: true,
	}
	for _, fd := range extraAllowedFDs {
		allowed[fd] = true
	}

	dir, err := os.Open(fdDir)
	if err != nil {
		return fmt.Errorf("open %s: %w", fdDir, err)
	}
	defer dir.Close()
	// Opening fdDir allocates an FD in the live process; exclude it from the check.
	allowed[int(dir.Fd())] = true

	names, err := dir.Readdirnames(-1)
	if err != nil {
		return fmt.Errorf("read %s: %w", fdDir, err)
	}
	type badFD struct {
		fd     int
		target string
	}
	var bad []badFD
	for _, name := range names {
		fd, err := strconv.Atoi(name)
		if err != nil {
			continue
		}
		target, linkErr := os.Readlink(filepath.Join(fdDir, name))
		if linkErr == nil && strings.HasPrefix(target, "socket:[") {
			bad = append(bad, badFD{fd: fd, target: target})
			continue
		}
		if allowed[fd] {
			continue
		}
		if linkErr == nil && isAllowedRuntimeFDTarget(target) {
			continue
		}
		bad = append(bad, badFD{fd: fd, target: target})
	}
	if len(bad) > 0 {
		sort.Slice(bad, func(i, j int) bool { return bad[i].fd < bad[j].fd })
		desc := make([]string, 0, len(bad))
		for _, b := range bad {
			if b.target != "" {
				desc = append(desc, fmt.Sprintf("%d->%s", b.fd, b.target))
			} else {
				desc = append(desc, strconv.Itoa(b.fd))
			}
		}
		return fmt.Errorf("unexpected open file descriptors before checkpoint: [%s]", strings.Join(desc, ", "))
	}
	return nil
}

func verifyEmptyProcNetTable(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read %s: %w", path, err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) <= 1 {
		return nil
	}
	var nonEmpty []string
	for _, line := range lines[1:] {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			nonEmpty = append(nonEmpty, trimmed)
		}
	}
	if len(nonEmpty) > 0 {
		return fmt.Errorf("unexpected open socket(s) in %s before checkpoint: %d active", path, len(nonEmpty))
	}
	return nil
}

// CheckpointAndWait opens /proc/gvisor/checkpoint, writes "1", and blocks
// reading until "restore\n" arrives in the forked child.
func CheckpointAndWait(checkpointPath string) error {
	if checkpointPath == "" {
		checkpointPath = defaultCheckpointPath
	}
	f, err := os.OpenFile(checkpointPath, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("open %s: %w", checkpointPath, err)
	}
	defer f.Close()
	return checkpointRW(f, checkpointPath)
}

func checkpointRW(rw io.ReadWriter, label string) error {
	if _, err := rw.Write([]byte("1")); err != nil {
		return fmt.Errorf("write checkpoint trigger to %s: %w", label, err)
	}

	const want = "restore\n"
	buf := make([]byte, 64)
	var got bytes.Buffer
	for got.Len() < len(want) {
		n, err := rw.Read(buf)
		if n > 0 {
			got.Write(buf[:n])
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return fmt.Errorf("read checkpoint restore from %s: %w", label, err)
		}
		if bytes.Contains(got.Bytes(), []byte("\n")) {
			break
		}
	}
	if got.String() != want {
		return fmt.Errorf("unexpected checkpoint result %q (want %q)", got.String(), want)
	}
	return nil
}

// ParseSpecEnviron parses NUL-separated NAME=VALUE entries from
// /proc/gvisor/spec_environ.
func ParseSpecEnviron(data []byte) map[string]string {
	out := make(map[string]string)
	for _, entry := range bytes.Split(data, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		idx := bytes.IndexByte(entry, '=')
		if idx <= 0 {
			continue
		}
		key := string(entry[:idx])
		val := string(entry[idx+1:])
		out[key] = val
	}
	return out
}

// LoadSpecEnviron reads /proc/gvisor/spec_environ (if present) and returns its
// parsed environment map. Missing spec_environ returns an empty map and nil error.
func LoadSpecEnviron(path string) (map[string]string, error) {
	if path == "" {
		path = defaultSpecEnvironPath
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]string{}, nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return ParseSpecEnviron(data), nil
}

// ApplySpecEnviron applies parsed spec_environ values to the current process
// environment so downstream code and child CLIs see forkd-supplied variables.
func ApplySpecEnviron(env map[string]string) error {
	for k, v := range env {
		if err := os.Setenv(k, v); err != nil {
			return fmt.Errorf("setenv %s: %w", k, err)
		}
	}
	return nil
}

// healthzProbes counts the answers of /healthz. Substrate probes it again after
// each resume, so a new probe after a park is a sign of a wake.
var healthzProbes atomic.Int64

// StartHealthzServer starts an HTTP listener serving GET /healthz -> 200 OK
// for Substrate's wakeupProbe.
func StartHealthzServer(addr string) (*http.Server, net.Listener, error) {
	if addr == "" {
		addr = defaultHealthzAddr
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("listen healthz on %s: %w", addr, err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		healthzProbes.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{}"))
	})
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = srv.Serve(ln)
	}()
	return srv, ln, nil
}

// ShutdownHealthz gracefully stops the /healthz HTTP server.
func ShutdownHealthz(srv *http.Server) {
	if srv == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}
