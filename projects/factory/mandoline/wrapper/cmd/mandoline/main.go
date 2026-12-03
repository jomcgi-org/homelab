// Command mandoline is the factory wrapper installed as
// /usr/local/bin/mandoline in the private harness images. It runs the real
// binary from /usr/local/libexec/mandoline-bin.
package main

import (
	"context"
	"os"
	"strconv"
	"time"

	"github.com/jomcgi/homelab/projects/factory/mandoline"
	"github.com/jomcgi/homelab/projects/factory/mandoline/wrapper"
)

// Set at link time for each image (BUILD x_defs).
var (
	role     = "unknown"
	readOnly = "true"
	binary   = "/usr/local/libexec/mandoline-bin"
	// The default wall-clock limit; MANDOLINE_WRAPPER_TIMEOUT overrides it.
	timeoutSeconds = "120"
)

func main() {
	buildReadOnly, err := strconv.ParseBool(readOnly)
	if err != nil {
		buildReadOnly = true
	}
	actor, ro := wrapper.ResolveRole(role, buildReadOnly, os.Getenv("FACTORY_ACTOR_ROLE"))
	telemetry, set := os.LookupEnv("MANDOLINE_TELEMETRY_PATH")
	if !set {
		telemetry = "/tmp/mandoline-telemetry.jsonl"
	}
	w := wrapper.Wrapper{
		Binary:        binary,
		Role:          actor,
		ReadOnly:      ro,
		Workspace:     "/data/workspace",
		CacheDir:      "/tmp/mandoline-cache-" + strconv.Itoa(os.Getuid()),
		TelemetryPath: telemetry,
		Timeout: wrapper.TimeoutFromEnv(os.Getenv("MANDOLINE_WRAPPER_TIMEOUT"),
			wrapper.TimeoutFromEnv(timeoutSeconds, 120*time.Second)),
		Version: mandoline.ToolVersion,
	}
	os.Exit(w.Run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
