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
	"github.com/jomcgi/homelab/projects/factory/mandoline/telemetry"
	"github.com/jomcgi/homelab/projects/factory/mandoline/wrapper"
)

// Set at link time for each image (BUILD x_defs).
var (
	role     = "unknown"
	readOnly = "true"
	binary   = "/usr/local/libexec/mandoline-bin"
	// The default wall-clock limit; MANDOLINE_WRAPPER_TIMEOUT overrides it.
	timeoutSeconds = "120"
	// The header the egress gateway binds to the actor JWT for the broker
	// origin: "authorization" for Codex actors, "x-api-key" for Claude.
	telemetryHeader = "authorization"
)

// The broker route for call counts (HOME-1461). MANDOLINE_BROKER_TELEMETRY_URL
// overrides it; an empty value turns posting off.
const brokerTelemetryURL = "http://factory-broker.factory.svc.cluster.local" + telemetry.Path // ratchet-allow: svc-url (the wrapper must use the fixed broker origin the egress gateway binds to the actor JWT)

func main() {
	buildReadOnly, err := strconv.ParseBool(readOnly)
	if err != nil {
		buildReadOnly = true
	}
	actor, ro := wrapper.ResolveRole(role, buildReadOnly, os.Getenv("FACTORY_ACTOR_ROLE"))
	telemetryPath, set := os.LookupEnv("MANDOLINE_TELEMETRY_PATH")
	if !set {
		telemetryPath = "/tmp/mandoline-telemetry.jsonl"
	}
	brokerURL, set := os.LookupEnv("MANDOLINE_BROKER_TELEMETRY_URL")
	if !set {
		brokerURL = brokerTelemetryURL
	}
	w := wrapper.Wrapper{
		Binary:          binary,
		Role:            actor,
		ReadOnly:        ro,
		Workspace:       "/data/workspace",
		CacheDir:        "/tmp/mandoline-cache-" + strconv.Itoa(os.Getuid()),
		TelemetryPath:   telemetryPath,
		TelemetryURL:    brokerURL,
		TelemetryHeader: telemetryHeader,
		Timeout: wrapper.TimeoutFromEnv(os.Getenv("MANDOLINE_WRAPPER_TIMEOUT"),
			wrapper.TimeoutFromEnv(timeoutSeconds, 120*time.Second)),
		Version: mandoline.ToolVersion,
	}
	os.Exit(w.Run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
