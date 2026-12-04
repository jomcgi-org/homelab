package reaper

import (
	"errors"
	"testing"
)

func TestCrashedActorReadsAtespaceAndState(t *testing.T) {
	row := func(space string, state uint64) []byte {
		meta := pbBytes(1, []byte(space))
		return append(pbBytes(1, meta), pbBytes(5, pbVarint(1, state))...)
	}
	for _, c := range []struct {
		state   uint64
		crashed bool
	}{{5, true}, {3, false}, {4, false}, {2, false}} {
		space, crashed, err := CrashedActor(row("factory-r-homelab-review", c.state))
		if err != nil || space != "factory-r-homelab-review" || crashed != c.crashed {
			t.Errorf("state %d: %q, %v, %v; want crashed=%v", c.state, space, crashed, err, c.crashed)
		}
	}
	for name, bad := range map[string][]byte{
		"no metadata": pbBytes(5, pbVarint(1, 5)),
		"no status":   pbBytes(1, pbBytes(1, []byte("x"))),
		"bad state":   row("x", 9),
	} {
		if _, _, err := CrashedActor(bad); !errors.Is(err, ErrCensus) {
			t.Errorf("%s: err = %v, want ErrCensus", name, err)
		}
	}
}
