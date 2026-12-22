package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseServers(t *testing.T) {
	got, err := parseServers("1501965852042330302=homelab, 1512814732392927463")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 2 || got["1501965852042330302"] != "homelab" || got["1512814732392927463"] != "" {
		t.Fatalf("got = %#v", got)
	}
	if _, err := parseServers(""); err == nil {
		t.Errorf("empty HINDSIGHT_SERVERS should fail")
	}
	if _, err := parseServers("not-a-snowflake"); err == nil {
		t.Errorf("non-numeric server ID should fail")
	}
}

func TestFileValue(t *testing.T) {
	p := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(p, []byte("  secret-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	read := fileValue(p)
	v, err := read()
	if err != nil || v != "secret-1" {
		t.Fatalf("read 1: v=%q err=%v", v, err)
	}
	if err := os.WriteFile(p, []byte("secret-2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	v, err = read()
	if err != nil || v != "secret-2" {
		t.Fatalf("read 2 (rotated): v=%q err=%v", v, err)
	}
}
