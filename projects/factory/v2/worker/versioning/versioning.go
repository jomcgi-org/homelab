// Package versioning configures Temporal Worker Versioning BuildIDs.
package versioning

import (
	"errors"
	"strings"

	"go.temporal.io/sdk/worker"
)

// DefaultBuildID may be overridden at link time via Bazel x_defs.
var DefaultBuildID = "dev"

// Options controls Worker Versioning BuildID configuration.
type Options struct {
	BuildID                 string
	UseBuildIDForVersioning bool
}

// EffectiveBuildID returns the explicit BuildID or falls back to DefaultBuildID.
func (o Options) EffectiveBuildID() string {
	if id := strings.TrimSpace(o.BuildID); id != "" {
		return id
	}
	return strings.TrimSpace(DefaultBuildID)
}

// Apply writes BuildID and UseBuildIDForVersioning onto Temporal worker.Options.
// When UseBuildIDForVersioning is enabled, a non-empty BuildID is strictly required.
func Apply(workerOpts *worker.Options, opts Options) error {
	if workerOpts == nil {
		return errors.New("versioning: worker options must not be nil")
	}
	buildID := opts.EffectiveBuildID()
	if opts.UseBuildIDForVersioning && buildID == "" {
		return errors.New("versioning: non-empty build ID is required when UseBuildIDForVersioning is enabled")
	}
	workerOpts.BuildID = buildID
	workerOpts.UseBuildIDForVersioning = opts.UseBuildIDForVersioning
	return nil
}
