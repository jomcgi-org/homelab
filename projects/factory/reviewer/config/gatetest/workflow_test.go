package gatetest

import (
	"slices"
	"testing"
)

func TestLocalPaths(t *testing.T) {
	got := localPaths(t, []byte(`
jobs:
  reusable:
    uses: "./.github/workflows/shared.yml"
  reusable-root:
    uses: |
      $/.github/workflows/root-shared.yml
  checks:
    steps:
      - uses: actions/checkout@v4
      - uses: './tools/check/'
      - uses: |
          $/.github/actions/check
      - run: |
          echo 'uses: ./not-an-action'
`))
	slices.Sort(got)
	want := []string{
		".github/actions/check",
		".github/actions/check/action.yaml",
		".github/actions/check/action.yml",
		".github/actions/check/dist/index.js",
		".github/workflows/root-shared.yml",
		".github/workflows/shared.yml",
		"tools/check",
		"tools/check/action.yaml",
		"tools/check/action.yml",
		"tools/check/dist/index.js",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("local paths = %v, want %v", got, want)
	}
}
