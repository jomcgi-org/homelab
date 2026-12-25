// Package turnplace holds the place of a Bosun turn as one audience of the
// turn's actor JWT. The bridge writes the audience and the artifact service
// reads it. The gateway signs the token, so the model cannot name a place.
package turnplace

import (
	"errors"
	"regexp"
	"strings"
)

// Private is the folder that only Joe can open.
const Private = "private"

// prefix starts each place audience: bosun-place:<folder>/<channel>.
const prefix = "bosun-place:"

// Place is where the files of a turn go. Folder is the ID of a Discord server,
// or Private. Channel is the ID of the turn's channel or thread.
type Place struct{ Folder, Channel string }

var snowflake = regexp.MustCompile(`^[0-9]{15,21}$`)

// The reasons to refuse the audiences of a token. Each is a fixed word for a
// log, with no part of the token.
var (
	ErrNone = errors.New("no_place")
	ErrMany = errors.New("many_places")
	ErrBad  = errors.New("bad_place")
)

func (p Place) valid() bool {
	return (p.Folder == Private || snowflake.MatchString(p.Folder)) && snowflake.MatchString(p.Channel)
}

// Audience is the audience that names p. A place with a bad folder or channel
// has none.
func (p Place) Audience() (string, error) {
	if !p.valid() {
		return "", ErrBad
	}
	return prefix + p.Folder + "/" + p.Channel, nil
}

// Prefix starts the key of each file in p.
func (p Place) Prefix() string { return p.Folder + "/" + p.Channel + "/" }

// FromAudiences returns the place that the audiences of one token name. A token
// must name exactly one place.
// invariant: HOME-2675-1
func FromAudiences(audiences []string) (Place, error) {
	var names []string
	for _, a := range audiences {
		if name, ok := strings.CutPrefix(a, prefix); ok {
			names = append(names, name)
		}
	}
	switch len(names) {
	case 0:
		return Place{}, ErrNone
	case 1:
	default:
		return Place{}, ErrMany
	}
	folder, channel, _ := strings.Cut(names[0], "/")
	p := Place{Folder: folder, Channel: channel}
	if !p.valid() {
		return Place{}, ErrBad
	}
	return p, nil
}
