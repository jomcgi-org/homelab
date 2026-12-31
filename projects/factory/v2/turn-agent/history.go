package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"unicode/utf8"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

// hydrateHistory accepts data, never archive paths, links or file modes. An
// existing directory (or symlink) cannot supply part of a new snapshot.
func hydrateHistory(ctx context.Context, workDir string, a *Assignment, fetcher InputFetcher) error {
	if a.Role != "coder" {
		return errors.New("trial history requires a coder turn")
	}
	var raw bytes.Buffer
	found, err := fetcher.GetInput(ctx, evaluation.HistoryInput, &raw)
	if err != nil {
		return fmt.Errorf("fetch trial history: %w", err)
	}
	if !found || raw.Len() > evaluation.MaxHistoryBytes || !utf8.Valid(raw.Bytes()) {
		return errors.New("missing, oversized or invalid trial history")
	}
	var trials []evaluation.HistoryTrial
	if err := evaluation.DecodeStrict(raw.Bytes(), &trials); err != nil {
		return fmt.Errorf("parse trial history: %w", err)
	}
	if trials == nil || len(trials) > evaluation.MaxHistoryTrials {
		return errors.New("invalid trial history length")
	}
	for i, trial := range trials {
		if trial.Trial <= 0 || (i > 0 && trial.Trial >= trials[i-1].Trial) ||
			len(trial.Diff) == 0 || len(trial.Diff) > evaluation.MaxDiffBytes ||
			!bytes.HasPrefix(trial.Outcome, []byte("{")) || !bytes.HasPrefix(trial.Trace, []byte("{")) ||
			len(trial.Trace) > evaluation.MaxTraceBytes {
			return fmt.Errorf("invalid history entry %d", i)
		}
	}
	root := filepath.Join(workDir, "history")
	if err := os.Mkdir(root, 0o700); err != nil {
		return err
	}
	for _, trial := range trials {
		dir := filepath.Join(root, "trial-"+strconv.Itoa(trial.Trial))
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
		for name, data := range map[string][]byte{
			"patch.diff": []byte(trial.Diff), "outcome.json": trial.Outcome, "trace.json": trial.Trace,
		} {
			if err := os.WriteFile(filepath.Join(dir, name), data, 0o444); err != nil {
				return err
			}
		}
		if err := os.Chmod(dir, 0o555); err != nil {
			return err
		}
	}
	if err := os.Chmod(root, 0o555); err != nil {
		return err
	}
	a.historyDir = root
	return nil
}

// removeHistory runs after the CLI and its private mount namespace exit.
func removeHistory(root string) error {
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return err
		}
		return os.Chmod(path, 0o700)
	}); err != nil {
		return err
	}
	return os.RemoveAll(root)
}

const historyCommand = "with-trial-history"

// The CLI runs as the same user as turn-agent and could undo file mode bits.
// Give only the mount helper capabilities in a private user namespace. Keep the
// actor's UID and GID so Git, the CLI and the workspace still agree on ownership.
func withHistory(cmd *exec.Cmd, dir string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	const (
		capSetPCap  = 8
		capSysAdmin = 21
	)
	cmd.Args = append([]string{self, historyCommand, dir, cmd.Path}, cmd.Args...)
	cmd.Path = self
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: os.Geteuid(), HostID: os.Geteuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getegid(), HostID: os.Getegid(), Size: 1}},
		AmbientCaps: []uintptr{capSetPCap, capSysAdmin},
	}
	return nil
}

func historyMain(dir, bin string, args []string) error {
	runtime.LockOSThread()
	if err := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		return err
	}
	if err := syscall.Mount(dir, dir, "", syscall.MS_BIND, ""); err != nil {
		return err
	}
	if err := readOnly(dir, syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC); err != nil {
		return err
	}
	if err := dropPrivileges(); err != nil {
		return err
	}
	return syscall.Exec(bin, args, os.Environ())
}
