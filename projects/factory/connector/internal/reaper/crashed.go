package reaper

import (
	"fmt"

	"google.golang.org/protobuf/encoding/protowire"
)

// Substrate ActorState values (ateapi.v1).
const (
	StateRunning   = 2
	StateSuspended = 4
	StateCrashed   = 5
)

// CrashedActor reads one Substrate actor row: its atespace and whether its
// state is CRASHED. A crashed suspend leaves the actor CRASHED with no worker,
// and kagent's quiescence claim then wedges the session until RevertSession
// (HOME-1536). Any unreadable field is an error, so a caller never acts on a
// row it could not read.
func CrashedActor(proto []byte) (atespace string, crashed bool, err error) {
	space, state, err := ActorState(proto)
	return space, err == nil && state == StateCrashed, err
}

// ActorState reads one Substrate actor row: its atespace and its state. Any
// unreadable field is an error.
func ActorState(proto []byte) (atespace string, state uint64, err error) {
	meta, ok, err := strictField(proto, 1, protowire.BytesType)
	if err != nil || !ok {
		return "", 0, fmt.Errorf("%w: no readable metadata", ErrCensus)
	}
	space, ok, err := strictField(meta, 1, protowire.BytesType)
	if err != nil || !ok || len(space) == 0 {
		return "", 0, fmt.Errorf("%w: no readable atespace", ErrCensus)
	}
	status, ok, err := strictField(proto, 5, protowire.BytesType)
	if err != nil || !ok {
		return "", 0, fmt.Errorf("%w: no readable status", ErrCensus)
	}
	raw, ok, err := strictField(status, 1, protowire.VarintType)
	if err != nil || !ok {
		return "", 0, fmt.Errorf("%w: no readable state", ErrCensus)
	}
	state, n := protowire.ConsumeVarint(raw)
	if n < 0 || state < 1 || state > 7 {
		return "", 0, fmt.Errorf("%w: state outside 1 to 7", ErrCensus)
	}
	return string(space), state, nil
}
