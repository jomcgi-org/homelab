package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"
)

// payloads returns the objects that a manifest names, and its time.
func payloads(manifest []byte) (named map[string]bool, asOf time.Time, err error) {
	var m struct {
		AsOf   time.Time
		Images []string
		Files  struct {
			Index string
			Trips map[string]string
		}
	}
	err = json.Unmarshal(manifest, &m)
	named = map[string]bool{m.Files.Index: true}
	for _, key := range m.Files.Trips {
		named[key] = true
	}
	for _, key := range m.Images {
		for _, p := range presets {
			named["trips/photos/"+key+"/"+p.name+".webp"] = true
		}
	}
	return named, m.AsOf, err
}

// withdraw deletes the payloads that neither the outgoing nor the next manifest
// names, so a withdrawn approval leaves nothing public. The mirror needs a
// payload for 990 seconds after the manifest stops naming it (writer rule in
// projects/shared/helm/factory-library/README.md). A payload that is newer than
// the outgoing manifest can belong to a run that is not complete.
func withdraw(ctx context.Context, dest string, started time.Time, outgoing, next []byte) error {
	if len(outgoing) == 0 {
		return nil
	}
	readers, published, err := payloads(outgoing)
	if err != nil {
		return fmt.Errorf("read the outgoing manifest: %w", err)
	}
	// This run read the approvals before the other run published, so it can hold
	// one that is withdrawn now. A retry reads them again.
	if published.After(started) {
		return fmt.Errorf("another export published at %s, after this one started", published)
	}
	age := time.Since(published)
	if age < 30*time.Minute {
		return nil
	}
	named, _, err := payloads(next)
	if err != nil {
		return err
	}
	listing, err := garage(ctx, "lsf", dest, "--recursive", "--files-only", "--use-server-modtime", "--min-age", fmt.Sprintf("%.0fs", age.Seconds())).Output()
	if err != nil {
		return fmt.Errorf("list payloads: %w", err)
	}
	var gone []string
	for _, name := range strings.Fields(string(listing)) {
		if key := "trips/" + name; !readers[key] && !named[key] {
			gone = append(gone, name)
		}
	}
	if len(gone) == 0 {
		return nil
	}
	log.Printf("delete %d payloads that no manifest names: trips/%s", len(gone), strings.Join(gone, " trips/"))
	remove := garage(ctx, "delete", dest, "--files-from-raw", "-")
	remove.Stdin = strings.NewReader(strings.Join(gone, "\n"))
	if err = remove.Run(); err != nil {
		return fmt.Errorf("delete withdrawn payloads: %w", err)
	}
	return nil
}
