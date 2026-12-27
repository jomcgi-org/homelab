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
  checks:
    steps:
      - uses: actions/checkout@v4
      - uses: './tools/check/'
      - run: |
          echo 'uses: ./not-an-action'
`))
	slices.Sort(got)
	want := []string{".github/workflows/shared.yml", "tools/check", "tools/check/action.yaml", "tools/check/action.yml", "tools/check/dist/index.js"}
	if !slices.Equal(got, want) {
		t.Fatalf("local paths = %v, want %v", got, want)
	}
}
