package pdf

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// childAttr kills a child when this process ends.
func childAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL} }

// limitMemory lets this process map at most extra bytes more than it has now. The
// Go runtime reserves much address space at its start, so a fixed limit would
// depend on the Go version. An allocation over the limit ends the process.
//
// GOMEMLIMIT is no such limit: it only makes the garbage collector work harder.
// Without this one, a decompression bomb reaches the memory limit of the pod, and
// the kernel can then end the server instead of the child.
// invariant: HOME-2799-7
func limitMemory(extra uint64) error {
	statm, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return err
	}
	var pages uint64
	if _, err := fmt.Sscan(string(statm), &pages); err != nil || pages == 0 {
		return errors.New("pdf: size of the process not known")
	}
	limit := pages*uint64(os.Getpagesize()) + extra
	return syscall.Setrlimit(syscall.RLIMIT_AS, &syscall.Rlimit{Cur: limit, Max: limit})
}
