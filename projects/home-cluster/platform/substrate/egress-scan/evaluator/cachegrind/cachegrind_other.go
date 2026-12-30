//go:build !amd64

package cachegrind

// Start does nothing. The evaluator runs on amd64.
func Start() {}

// Stop does nothing.
func Stop() {}
