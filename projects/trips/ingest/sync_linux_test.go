package main

import (
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

// breakDisk makes fsync fail with EIO for each file descriptor above this one, as
// a disk with a defect does. Only the thread of this goroutine has the filter, and
// the thread ends with the goroutine.
func breakDisk(above uintptr) error {
	runtime.LockOSThread()
	const (
		noNewPrivileges, seccomp, withFilter = 38, 22, 2 // prctl(2)
		allow, fail                          = 0x7fff0000, 0x50000 | uint32(syscall.EIO)
	)
	load, equal, greater := uint16(syscall.BPF_LD|syscall.BPF_W|syscall.BPF_ABS), uint16(syscall.BPF_JMP|syscall.BPF_JEQ), uint16(syscall.BPF_JMP|syscall.BPF_JGT)
	filter := []syscall.SockFilter{
		{Code: load, K: 0}, // the number of the system call
		{Code: equal, K: syscall.SYS_FSYNC, Jf: 3},
		{Code: load, K: 16}, // its first argument
		{Code: greater, K: uint32(above), Jf: 1},
		{Code: syscall.BPF_RET, K: fail},
		{Code: syscall.BPF_RET, K: allow},
	}
	program := syscall.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	if _, _, err := syscall.RawSyscall6(syscall.SYS_PRCTL, noNewPrivileges, 1, 0, 0, 0, 0); err != 0 {
		return err
	}
	if _, _, err := syscall.RawSyscall(syscall.SYS_PRCTL, seccomp, withFilter, uintptr(unsafe.Pointer(&program))); err != 0 {
		return err
	}
	return nil
}

// The client can delete its photo after a 201. So the service answers 500 until
// the disk has confirmed the bytes of the original, and then its name. The second
// upload finds the name that the first one left.
func TestDiskConfirmsTheOriginal(t *testing.T) {
	photo := fixture(t, "geotagged.jpg")
	for _, broken := range []string{"bytes", "name"} {
		s, db := setup(t)
		done := make(chan error, 1)
		go func() {
			defer close(done)
			next, err := os.Open(os.DevNull)
			if err != nil {
				done <- err
				return
			}
			above := next.Fd() // The upload gets this descriptor, and the directory a higher one.
			next.Close()
			if broken == "bytes" {
				above = 0
			}
			if err := breakDisk(above); err != nil {
				done <- err
				return
			}
			for try := range 2 {
				if status, out := upload(t, s, "trip=yukon", photo); status != 500 || out["detail"] != "private storage unavailable" {
					t.Errorf("the disk did not confirm the %s of the original: upload %d gives %d %v, want 500", broken, try+1, status, out)
				}
			}
		}()
		if err := <-done; err != nil {
			t.Fatal("no filter for the system calls of a thread: ", err)
		}
		points, names := stored(t, s, db)
		if points != 0 || broken == "bytes" && len(names) != 0 || strings.Contains(strings.Join(names, " "), "upload") {
			t.Errorf("the disk did not confirm the %s of the original: %d points and %v", broken, points, names)
		}
		if status, out := upload(t, s, "trip=yukon", photo); status != 201 {
			t.Errorf("upload after the repair of the disk: %d %v", status, out)
		}
	}
}
