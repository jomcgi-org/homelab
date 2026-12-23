package main

import (
	"fmt"
	"testing"
)

// A WebP side has at most 16383 pixels. A longer photo must shrink, because one
// failed derivative stops the export of every trip.
func TestEveryDerivativeFitsWebP(t *testing.T) {
	for _, p := range presets {
		var width, height int
		if _, err := fmt.Sscanf(p.geometry, "%dx%d>", &width, &height); err != nil || max(width, height) > 16383 {
			t.Errorf("%s: geometry %q allows a side above 16383 pixels (%v)", p.name, p.geometry, err)
		}
	}
}
