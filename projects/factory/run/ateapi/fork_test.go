package ateapi

import (
	"testing"

	"google.golang.org/protobuf/proto"
)

func TestEffectiveFork(t *testing.T) {
	// Each embedded ActorFork encodes role in field 1. Put the legacy
	// field last in the mixed case to catch last-value-wins decoding.
	for _, tc := range []struct {
		name string
		wire []byte
	}{
		{"v1.1.0 field 1000", []byte{0xc2, 0x3e, 2, 0x08, 1}},
		{"v1.0.1 field 8", []byte{0x42, 2, 0x08, 1}},
		{"field 1000 wins", []byte{0xc2, 0x3e, 2, 0x08, 1, 0x42, 2, 0x08, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var status ActorStatus
			if err := proto.Unmarshal(tc.wire, &status); err != nil {
				t.Fatal(err)
			}
			if got := status.EffectiveFork().GetRole(); got != ForkRole_FORK_ROLE_SEED {
				t.Errorf("fork role = %v, want seed", got)
			}
		})
	}
}

func TestEffectiveForkNil(t *testing.T) {
	if got := (*ActorStatus)(nil).EffectiveFork(); got != nil {
		t.Errorf("nil status returned %v, want nil", got)
	}
}
