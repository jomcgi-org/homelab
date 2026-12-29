package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/discord"
)

func TestTheAppsNeedTheMeshAndTheArchive(t *testing.T) {
	const control, ingress = "http://mesh.test:4000", "http://ingress.test:8080"
	file := filepath.Join(t.TempDir(), "token")
	store := &lazyStore{}
	for name, c := range map[string]struct {
		control, ingress, token string
		store                   *lazyStore
		on, fails               bool
	}{
		"off":            {store: store},
		"on":             {control + "/", ingress, file, store, true, false},
		"no token":       {control, ingress, "", store, false, true},
		"no ingress":     {control, "", file, store, false, true},
		"no control":     {"", ingress, file, store, false, true},
		"no archive":     {control, ingress, file, nil, false, true},
		"no URL":         {"mesh.test:4000", ingress, file, store, false, true},
		"URL has a path": {control, ingress + "/x", file, store, false, true},
	} {
		t.Setenv("SESSION_MESH_CONTROL_URL", c.control)
		t.Setenv("SESSION_MESH_INGRESS_URL", c.ingress)
		t.Setenv("SESSION_MESH_TOKEN_FILE", c.token)
		b := &discord.Bridge{}
		err := wireApps(slog.New(slog.DiscardHandler), b, c.store)
		if (err != nil) != c.fails || (b.Apps != nil) != c.on {
			t.Errorf("%s: apps %v, %v", name, b.Apps, err)
		}
		if b.Apps == nil {
			continue
		}
		if m := b.Apps.Mesh; m.ControlURL != control || m.IngressURL != ingress {
			t.Errorf("%s: %+v", name, m)
		}
		// Kubernetes replaces the file before the token expires.
		for _, want := range []string{"first", "second"} {
			if err := os.WriteFile(file, []byte(want+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if got, err := b.Apps.Mesh.Token(); err != nil || got != want {
				t.Errorf("token %q, %v, want %q", got, err, want)
			}
		}
	}
}
