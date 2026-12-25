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
	for folder, p := range map[string]Place{
		server + "/":              {Server: server, Channel: channel},
		"private/" + server + "/": {Server: server, Channel: channel, Private: true},
	} {
		audience, err := p.Audience()
		if err != nil || audience != "bosun-place:"+folder+channel {
			t.Fatalf("%+v: audience %q, %v", p, audience, err)
		}
		if got, err := FromAudiences([]string{"bosun-artifacts", audience, "other"}); err != nil || got != p {
			t.Errorf("%q: %+v, %v", audience, got, err)
		}
		if got := p.Folder(); got != folder {
			t.Errorf("%+v: folder %q", p, got)
		}
		if got := p.Prefix(); got != folder+channel+"/" {
			t.Errorf("%+v: prefix %q", p, got)
		}
	}
}

// The writer and the reader refuse the same places, private or not. So a private
// place names its server.
func TestABadPlaceHasNoAudience(t *testing.T) {
	for _, p := range []Place{
		{},
		{Server: server},
		{Channel: channel},
		{Server: "_lib", Channel: channel},
		{Server: "Private", Channel: channel},
		{Server: "private", Channel: channel},
		{Server: "private/..", Channel: channel},
		{Server: "general", Channel: channel},
		{Server: server + "/" + channel, Channel: channel},
		{Server: "12345678901234", Channel: channel},
		{Server: "1234567890123456789012", Channel: channel},
		{Server: server, Channel: "general"},
		{Server: server, Channel: channel + "/x"},
		{Server: server, Channel: channel + "\n"},
		{Server: server, Channel: " " + channel},
		{Server: server, Channel: "12345678901234"},
		{Server: server, Channel: "1234567890123456789012"},
	} {
		for _, p.Private = range []bool{false, true} {
			if audience, err := p.Audience(); audience != "" || !errors.Is(err, ErrBad) {
				t.Errorf("%+v: audience %q, %v", p, audience, err)
			}
			if got, err := FromAudiences([]string{prefix + p.Folder() + p.Channel}); got != (Place{}) || !errors.Is(err, ErrBad) {
				t.Errorf("%+v: read %+v, %v", p, got, err)
			}
		}
	}
}

// Before HOME-2678 a private place had no server.
func TestAPrivatePlaceWithNoServerIsBad(t *testing.T) {
	for _, name := range []string{
		"private/" + channel,
		"private/" + channel + "/",
		"private//" + channel,
		"private/private/" + channel,
		"private/private/" + server + "/" + channel,
		"private/" + server + "/" + channel + "/x",
		"/private/" + server + "/" + channel,
		"private",
	} {
		if got, err := FromAudiences([]string{prefix + name}); got != (Place{}) || !errors.Is(err, ErrBad) {
			t.Errorf("%q: read %+v, %v", name, got, err)
		}
	}
}

func TestATokenNamesExactlyOnePlace(t *testing.T) {
	one, other := prefix+server+"/"+channel, prefix+"private/"+server+"/"+channel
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
