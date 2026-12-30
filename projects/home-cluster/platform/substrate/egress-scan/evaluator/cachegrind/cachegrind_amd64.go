// Package cachegrind switches the counters of Cachegrind on and off, as
// cachegrind.h does for C. Without Valgrind, the calls do nothing.
package cachegrind

// base is VG_USERREQ_TOOL_BASE('C', 'G').
const base = 0x43470000

// Start is CACHEGRIND_START_INSTRUMENTATION.
func Start() { request(&[6]uint64{base}) }

// Stop is CACHEGRIND_STOP_INSTRUMENTATION.
func Stop() { request(&[6]uint64{base + 1}) }

//go:noescape
func request(args *[6]uint64)
