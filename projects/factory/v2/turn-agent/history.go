package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

// hydrateHistory accepts only the named grant input. No archive paths, links,
// modes or executable bits come from the trial.
func hydrateHistory(ctx context.Context, workDir string, a *Assignment, fetcher InputFetcher) error {
	var buf bytes.Buffer
	found, err := fetcher.GetInput(ctx, evaluation.HistoryInput, &limitedWriter{w: &buf, limit: evaluation.MaxHistoryBytes + 1})
	if err != nil {
		return fmt.Errorf("fetch history: %w", err)
	}
	if !found || buf.Len() > evaluation.MaxHistoryBytes {
		return errors.New("history input is missing or too large")
	}
	var trials []evaluation.HistoryTrial
	if err := evaluation.DecodeStrict(buf.Bytes(), &trials); err != nil {
		return fmt.Errorf("decode history: %w", err)
	}
	if err := evaluation.ValidateHistory(trials); err != nil {
		return err
	}
	root := filepath.Join(workDir, "history")
	if err := os.Mkdir(root, 0o700); err != nil {
		return err // Never write through a pre-existing path.
	}
	complete := false
	defer func() {
		if !complete {
			_ = removeHistory(root)
		}
	}()
	for _, trial := range trials {
		dir := filepath.Join(root, fmt.Sprintf("trial-%d", trial.Trial))
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
		for name, data := range map[string][]byte{"change.diff": trial.Diff, "trace.txt": trial.Trace, "outcome.json": trial.Outcome} {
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
	complete = true
	a.historyDir = root
	return nil
}

// The CLI and its children have exited. Restore directory write permission
// for the resident's cleanup without following symlinks.
func removeHistory(root string) error {
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			return os.Chmod(path, 0o700)
		}
		return err
	})
	if err != nil {
		return err
	}
	return os.RemoveAll(root)
}

const historySubcommand = "with-history"

// The explorer and turn-agent share a uid. File modes alone would let the
// explorer chmod its copy. Give only the CLI a private read-only bind mount.
func protectHistory(cmd *exec.Cmd, dir string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd.Args = append([]string{self, historySubcommand, dir, cmd.Path}, cmd.Args...)
	cmd.Path = self
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{HostID: os.Geteuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{HostID: os.Getegid(), Size: 1}},
	}
	return nil
}

// As in the replay sandbox, uid 0 in the new namespace loses all capabilities
// before exec. A failed mount never starts the explorer.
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
	if err := os.Setenv("IS_SANDBOX", "1"); err != nil {
		return err
	}
	return syscall.Exec(bin, args, os.Environ())
}
