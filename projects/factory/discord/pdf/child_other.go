//go:build !linux

package pdf

import "syscall"

// bosun-pdf runs on Linux only. Elsewhere, a child has its deadline and no limit
// of its memory.
func childAttr() *syscall.SysProcAttr { return nil }

func limitMemory(uint64) error { return nil }
