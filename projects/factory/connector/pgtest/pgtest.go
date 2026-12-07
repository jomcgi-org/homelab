// Package pgtest exposes the connector database fixture to factory consumers.
package pgtest

import (
	"testing"

	fixture "github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
)

func Main(m *testing.M) int     { return fixture.Main(m) }
func NewDB(t testing.TB) string { return fixture.NewDB(t) }
