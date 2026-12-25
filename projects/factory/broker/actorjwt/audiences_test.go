package actorjwt

import (
	"slices"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/internal/fakes"
)

// VerifyAudiences accepts and rejects what Verify does, and adds the audiences.
func TestVerifyAudiences(t *testing.T) {
	idp := fakes.NewIdP(t)
	c := &clock{now: time.Unix(1_800_000_000, 0)}
	key := fakes.NewECSigner(t, "k1")
	idp.Publish(key)
	v := newVerifier(t, idp, c, "factory-homelab")

	for name, tc := range map[string]struct {
		claim string
		value any
		want  []string // Nil for a token that Verify rejects.
	}{
		"one audience":     {"aud", []string{audience}, []string{audience}},
		"a text":           {"aud", audience, []string{audience}},
		"more audiences":   {"aud", []string{"first", audience, "last"}, []string{"first", audience, "last"}},
		"another audience": {"aud", []string{"first", "last"}, nil},
		"no audience":      {"aud", nil, nil},
		"a number":         {"aud", 7, nil},
		"expired":          {"exp", c.Now().Add(-time.Hour).Unix(), nil},
		"another issuer":   {"iss", "https://other.example", nil},
		"another subject":  {"sub", "actor/factory-homelab/session-2", nil},
		"another atespace": {"actor.ate.dev", map[string]string{"atespace": "other", "actorName": "session-1"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			claims := claimsAt(idp, c.Now())
			claims[tc.claim] = tc.value
			token := key.Sign(t, claims)
			want, wantErr := v.Verify(t.Context(), token)
			id, got, err := v.VerifyAudiences(t.Context(), token)
			if id != want || reason(err) != reason(wantErr) || !slices.Equal(got, tc.want) || (err == nil) != (tc.want != nil) {
				t.Errorf("VerifyAudiences = %+v, %q, %v; Verify = %+v, %v; want %q", id, got, err, want, wantErr, tc.want)
			}
		})
	}

	// The audiences of a token with another signature reach no caller.
	forged := fakes.NewECSigner(t, "k1").Sign(t, claimsAt(idp, c.Now()))
	if id, got, err := v.VerifyAudiences(t.Context(), forged); id != (Identity{}) || got != nil || reason(err) != ReasonSignature {
		t.Errorf("forged token: %+v, %q, %v", id, got, err)
	}
}
