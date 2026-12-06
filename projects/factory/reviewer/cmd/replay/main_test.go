package main

import (
	"io"
	"strings"
	"testing"
)

func TestRequiresFullRevisions(t *testing.T) {
	err := run(t.Context(), []string{"main", "HEAD"}, strings.NewReader(""), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "BASE_SHA HEAD_SHA") {
		t.Fatalf("unexpected error: %v", err)
	}
}
