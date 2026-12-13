package versioning_test

import (
	"testing"

	"go.temporal.io/sdk/worker"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/versioning"
)

func TestApplyBuildID(t *testing.T) {
	var opts worker.Options
	err := versioning.Apply(&opts, versioning.Options{
		BuildID:                 "factory-v2-sha-abc123",
		UseBuildIDForVersioning: true,
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if opts.BuildID != "factory-v2-sha-abc123" || !opts.UseBuildIDForVersioning {
		t.Fatalf("unexpected worker options: BuildID=%q UseBuildIDForVersioning=%v", opts.BuildID, opts.UseBuildIDForVersioning)
	}
}

func TestApplyFallsBackToDefaultBuildID(t *testing.T) {
	var opts worker.Options
	err := versioning.Apply(&opts, versioning.Options{
		UseBuildIDForVersioning: true,
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if opts.BuildID != versioning.DefaultBuildID {
		t.Fatalf("BuildID = %q, want %q", opts.BuildID, versioning.DefaultBuildID)
	}
}

func TestApplyRejectsEmptyBuildIDWhenVersioningEnabled(t *testing.T) {
	prev := versioning.DefaultBuildID
	versioning.DefaultBuildID = ""
	t.Cleanup(func() { versioning.DefaultBuildID = prev })

	var opts worker.Options
	if err := versioning.Apply(&opts, versioning.Options{UseBuildIDForVersioning: true}); err == nil {
		t.Fatal("expected error when both BuildID and DefaultBuildID are empty")
	}
}
