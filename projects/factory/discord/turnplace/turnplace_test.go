package turnplace

import (
	"errors"
	"testing"
)

const (
	server  = "111111111111111111"
	channel = "222222222222222222"
)

func TestAPlaceSurvivesItsAudience(t *testing.T) {
	for _, p := range []Place{{server, channel}, {Private, channel}} {
		audience, err := p.Audience()
		if err != nil || audience != "bosun-place:"+p.Folder+"/"+channel {
			t.Fatalf("%+v: audience %q, %v", p, audience, err)
		}
		if got, err := FromAudiences([]string{"bosun-artifacts", audience, "other"}); err != nil || got != p {
			t.Errorf("%q: %+v, %v", audience, got, err)
		}
		if got := p.Prefix(); got != p.Folder+"/"+channel+"/" {
			t.Errorf("%+v: prefix %q", p, got)
		}
	}
}

// The writer and the reader refuse the same places.
func TestABadPlaceHasNoAudience(t *testing.T) {
	for _, p := range []Place{
		{},
		{Folder: server},
		{Channel: channel},
		{"_lib", channel},
		{"Private", channel},
		{"private/..", channel},
		{server + "/" + channel, channel},
		{server, "general"},
		{server, channel + "/x"},
		{server, channel + "\n"},
		{server, " " + channel},
		{server, "12345678901234"},
		{server, "1234567890123456789012"},
	} {
		if audience, err := p.Audience(); audience != "" || !errors.Is(err, ErrBad) {
			t.Errorf("%+v: audience %q, %v", p, audience, err)
		}
		if got, err := FromAudiences([]string{prefix + p.Folder + "/" + p.Channel}); got != (Place{}) || !errors.Is(err, ErrBad) {
			t.Errorf("%+v: read %+v, %v", p, got, err)
		}
	}
}

func TestATokenNamesExactlyOnePlace(t *testing.T) {
	one, other := prefix+server+"/"+channel, prefix+Private+"/"+channel
	for name, c := range map[string]struct {
		audiences []string
		want      error
	}{
		"no audience":          {nil, ErrNone},
		"another audience":     {[]string{"bosun-artifacts"}, ErrNone},
		"another prefix":       {[]string{"x" + one, "BOSUN-PLACE:" + server + "/" + channel}, ErrNone},
		"two places":           {[]string{one, other}, ErrMany},
		"one place two times":  {[]string{one, one}, ErrMany},
		"a good and a bad one": {[]string{one, prefix}, ErrMany},
		"an empty place":       {[]string{prefix}, ErrBad},
		"no channel":           {[]string{prefix + server}, ErrBad},
	} {
		if got, err := FromAudiences(c.audiences); got != (Place{}) || !errors.Is(err, c.want) {
			t.Errorf("%s: %+v, %v, want %v", name, got, err, c.want)
		}
	}
}
