// invariant: FACT-5
package actorjwt

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/internal/fakes"
)

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

const audience = "factory-broker"

func claimsAt(idp *fakes.IdP, now time.Time) map[string]any {
	return fakes.ActorClaims(idp.URL, audience, "factory-homelab", "session-1", now)
}

func newVerifier(t *testing.T, idp *fakes.IdP, c *clock, allowed ...string) *Verifier {
	t.Helper()
	v, err := New(Options{Issuer: idp.URL, Audience: audience, HTTPClient: idp.Client(), Now: c.Now, MinRefetch: 30 * time.Second, AllowedAtespaces: allowed})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func reason(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Reason
	}
	if err == nil {
		return ""
	}
	return "other: " + err.Error()
}

func b64(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

func TestVerify(t *testing.T) {
	idp := fakes.NewIdP(t)
	c := &clock{now: time.Unix(1_800_000_000, 0)}
	key := fakes.NewECSigner(t, "k1")
	rs := fakes.NewRSASigner(t, "r1")
	idp.Publish(key, rs)
	v := newVerifier(t, idp, c)
	ctx := context.Background()

	id, err := v.Verify(ctx, key.Sign(t, claimsAt(idp, c.Now())))
	if err != nil {
		t.Fatalf("valid token: %v", err)
	}
	if id.Atespace != "factory-homelab" || id.ActorName != "session-1" || id.ActorUID != "uid-session-1" || id.Subject != "actor/factory-homelab/session-1" {
		t.Fatalf("identity = %+v", id)
	}
	if _, err := v.Verify(ctx, rs.Sign(t, claimsAt(idp, c.Now()))); err != nil {
		t.Fatalf("valid RS256 token: %v", err)
	}

	mutate := func(f func(map[string]any)) string {
		claims := claimsAt(idp, c.Now())
		f(claims)
		return key.Sign(t, claims)
	}
	other := fakes.NewECSigner(t, "k1") // same kid, different key
	tampered := key.Sign(t, claimsAt(idp, c.Now()))
	tampered = tampered[:len(tampered)-4] + "AAAA"
	for name, tc := range map[string]struct {
		token, want string
	}{
		"expired":         {mutate(func(m map[string]any) { m["exp"] = c.Now().Add(-time.Minute).Unix() }), ReasonExpired},
		"no exp":          {mutate(func(m map[string]any) { delete(m, "exp") }), ReasonExpired},
		"not yet valid":   {mutate(func(m map[string]any) { m["nbf"] = c.Now().Add(time.Hour).Unix() }), ReasonNotYetValid},
		"wrong issuer":    {mutate(func(m map[string]any) { m["iss"] = "https://idp.other.svc" }), ReasonIssuer},
		"wrong audience":  {mutate(func(m map[string]any) { m["aud"] = []string{"someone-else"} }), ReasonAudience},
		"string audience": {mutate(func(m map[string]any) { m["aud"] = "someone-else" }), ReasonAudience},
		"worker-for-actor": {mutate(func(m map[string]any) {
			m["sub"] = "worker-for-actor/factory-homelab/session-1"
			m["worker-for-actor.ate.dev"] = m["actor.ate.dev"]
			delete(m, "actor.ate.dev")
		}), ReasonSubject},
		"subject mismatch":  {mutate(func(m map[string]any) { m["sub"] = "actor/other/session-1" }), ReasonSubject},
		"wrong signing key": {other.Sign(t, claimsAt(idp, c.Now())), ReasonSignature},
		"tampered":          {tampered, ReasonSignature},
		"alg none":          {b64(`{"alg":"none","kid":"k1"}`) + "." + b64(`{}`) + ".", ReasonAlgorithm},
		"alg HS256":         {b64(`{"alg":"HS256","kid":"k1"}`) + "." + b64(`{"iss":"x"}`) + "." + b64("mac"), ReasonAlgorithm},
		"garbage":           {"not-a-jwt", ReasonMalformed},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := v.Verify(ctx, tc.token); reason(err) != tc.want {
				t.Fatalf("Verify() reason = %q, want %q", reason(err), tc.want)
			}
		})
	}

	if _, err := v.Verify(ctx, mutate(func(m map[string]any) { m["aud"] = audience })); err != nil {
		t.Fatalf("matching string audience: %v", err)
	}
	// An RS256 header cannot select an ES256 key.
	confused := fakes.Signer{Kid: "k1", RSA: rs.RSA}
	if _, err := v.Verify(ctx, confused.Sign(t, claimsAt(idp, c.Now()))); reason(err) != ReasonAlgorithm {
		t.Fatalf("algorithm confusion reason = %q", reason(err))
	}

	restricted := newVerifier(t, idp, c, "factory-other")
	if _, err := restricted.Verify(ctx, key.Sign(t, claimsAt(idp, c.Now()))); reason(err) != ReasonAtespace {
		t.Fatalf("disallowed atespace reason = %q", reason(err))
	}
}

func TestUnknownKidThenRotation(t *testing.T) {
	idp := fakes.NewIdP(t)
	c := &clock{now: time.Unix(1_800_000_000, 0)}
	oldKey, newKey := fakes.NewECSigner(t, "old"), fakes.NewECSigner(t, "new")
	idp.Publish(oldKey)
	v := newVerifier(t, idp, c)
	ctx := context.Background()
	if _, err := v.Verify(ctx, oldKey.Sign(t, claimsAt(idp, c.Now()))); err != nil {
		t.Fatal(err)
	}
	fetches := idp.JWKSCalls()

	// The new key signs before it is published: unknown kid, and repeated
	// misses inside MinRefetch must not refetch the key set.
	for i := 0; i < 5; i++ {
		if _, err := v.Verify(ctx, newKey.Sign(t, claimsAt(idp, c.Now()))); reason(err) != ReasonUnknownKey {
			t.Fatalf("unknown kid reason = %q", reason(err))
		}
	}
	if got := idp.JWKSCalls() - fetches; got != 0 {
		t.Fatalf("unknown kid caused %d key set fetches inside MinRefetch", got)
	}

	// Rotation publishes both keys. After the rate limit one refetch picks
	// the new key up, and the old key keeps verifying during the overlap.
	idp.Publish(oldKey, newKey)
	c.advance(31 * time.Second)
	if _, err := v.Verify(ctx, newKey.Sign(t, claimsAt(idp, c.Now()))); err != nil {
		t.Fatalf("rotated key: %v", err)
	}
	if got := idp.JWKSCalls() - fetches; got != 1 {
		t.Fatalf("rotation took %d key set fetches, want 1", got)
	}
	if _, err := v.Verify(ctx, oldKey.Sign(t, claimsAt(idp, c.Now()))); err != nil {
		t.Fatalf("old key during rotation overlap: %v", err)
	}

	// Removing the old key stops its tokens after the next refresh.
	idp.Publish(newKey)
	if err := v.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(ctx, oldKey.Sign(t, claimsAt(idp, c.Now()))); reason(err) != ReasonUnknownKey {
		t.Fatalf("removed key reason = %q", reason(err))
	}
	if _, err := v.Verify(ctx, newKey.Sign(t, claimsAt(idp, c.Now()))); err != nil {
		t.Fatalf("new key after rotation: %v", err)
	}
}

// The kubelet replaces the trust bundle in place while the process runs.
func TestKeySetFetchFollowsItsCAFile(t *testing.T) {
	idp := fakes.NewIdP(t)
	c := &clock{now: time.Unix(1_800_000_000, 0)}
	opts := Options{Issuer: idp.URL, Audience: audience, CAFile: filepath.Join(t.TempDir(), "trust-bundle.pem"), Now: c.Now}
	write := func(content []byte) {
		t.Helper()
		if err := os.WriteFile(opts.CAFile, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	other := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	issuer := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: idp.Certificate().Raw})
	empty := []byte("no certificate")

	if _, err := New(opts); err == nil {
		t.Fatal("started without the CA file")
	}
	write(empty)
	if _, err := New(opts); err == nil {
		t.Fatal("started with a CA file that holds no certificate")
	}
	write(other)
	v, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name string
		file []byte
		want string
	}{
		{"another CA", other, ReasonKeysUnavailable},
		{"the CA of the issuer", issuer, ""},
		{"another CA again", other, ReasonUnknownKey},
		{"no certificate", empty, ReasonUnknownKey},
		{"the CA of the issuer again", issuer, ""},
	} {
		write(step.file)
		signer := fakes.NewECSigner(t, step.name) // a new key needs a fetch
		idp.Publish(signer)
		c.advance(time.Minute)
		if _, err := v.Verify(t.Context(), signer.Sign(t, claimsAt(idp, c.Now()))); reason(err) != step.want {
			t.Fatalf("file with %s: %q, want %q", step.name, reason(err), step.want)
		}
	}
}

func TestDiscoveryIssuerMismatch(t *testing.T) {
	idp := fakes.NewIdP(t)
	key := fakes.NewECSigner(t, "k")
	idp.Publish(key)
	v, err := New(Options{Issuer: idp.URL + "/", Audience: audience, HTTPClient: idp.Client()})
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Refresh(context.Background()); err == nil {
		t.Fatal("Refresh accepted a discovery document naming another issuer")
	}
	if _, err := v.Verify(context.Background(), key.Sign(t, claimsAt(idp, time.Now()))); reason(err) != ReasonKeysUnavailable {
		t.Fatalf("no keys reason = %q", reason(err))
	}
}

func TestAdminSubject(t *testing.T) {
	idp := fakes.NewIdP(t)
	key := fakes.NewRSASigner(t, "admin")
	idp.Publish(key)
	now := time.Now()
	v := newVerifier(t, idp, &clock{now: now})
	for field, bad := range map[string]any{"valid": nil, "operator": nil, "iss": "other", "aud": "other", "groups": []string{"users"}, "exp": now.Unix()} {
		claims := map[string]any{"iss": idp.URL, "aud": audience, "sub": "operator", "exp": now.Add(time.Minute).Unix(), "groups": []string{"authentik Admins"}}
		if field == "operator" {
			claims["groups"] = []string{"factory-operators"}
		} else {
			claims[field] = bad
		}
		subject, err := v.AdminSubject(context.Background(), key.Sign(t, claims))
		if (field == "valid") != (err == nil && subject == "operator") {
			t.Fatalf("%s: subject %q, err %v", field, subject, err)
		}
	}
}

// TestAlgorithms covers each accepted and rejected algorithm and key size.
// ES256 (P-256) is rejected since HOME-1426.
func TestAlgorithms(t *testing.T) {
	idp := fakes.NewIdP(t)
	c := &clock{now: time.Unix(1_800_000_000, 0)}
	rs3072 := fakes.NewRSASigner(t, "rs3072")
	rs4096 := fakes.NewRSASignerBits(t, "rs4096", 4096)
	rs2048 := fakes.NewRSASignerBits(t, "rs2048", 2048)
	es384 := fakes.NewES384Signer(t, "es384")
	es256 := fakes.NewES256Signer(t, "es256")
	k521, err := ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	es512 := fakes.Signer{Kid: "es512", Alg: "ES512", EC: k521}

	// JWKs whose alg disagrees with their key type or curve.
	relabel := func(s fakes.Signer, kid, alg string) (fakes.Signer, map[string]string) {
		s.Kid = kid
		jwk := s.JWK()
		jwk["alg"] = alg
		return s, jwk
	}
	p256AsES384, p256AsES384JWK := relabel(es256, "p256-as-es384", "ES384")
	p384AsES256, p384AsES256JWK := relabel(es384, "p384-as-es256", "ES256")
	rsaAsRS384, rsaAsRS384JWK := relabel(rs3072, "rsa-as-rs384", "RS384")
	p521JWK := es512.JWK()
	p521JWK["crv"], p521JWK["alg"] = "P-521", "ES512"

	idp.PublishJWKs(rs3072.JWK(), rs4096.JWK(), rs2048.JWK(), es384.JWK(), es256.JWK(),
		p256AsES384JWK, p384AsES256JWK, rsaAsRS384JWK, p521JWK)
	v := newVerifier(t, idp, c)
	ctx := context.Background()

	header := func(s fakes.Signer, alg string) fakes.Signer { s.Alg = alg; return s }
	for name, tc := range map[string]struct {
		signer fakes.Signer
		want   string
	}{
		"RS256 RSA-3072":            {rs3072, ""},
		"RS256 RSA-4096":            {rs4096, ""},
		"ES384 P-384":               {es384, ""},
		"ES256 P-256 rejected":      {es256, ReasonAlgorithm},
		"RS256 RSA-2048 rejected":   {rs2048, ReasonUnknownKey},
		"ES512 P-521 rejected":      {es512, ReasonAlgorithm},
		"RS384 header":              {header(rs3072, "RS384"), ReasonAlgorithm},
		"ES384 header, P-256 key":   {header(es256, "ES384"), ReasonUnknownKey},
		"ES256 header, P-384 key":   {header(es384, "ES256"), ReasonAlgorithm},
		"RS256 header, P-384 key":   {header(es384, "RS256"), ReasonAlgorithm},
		"ES384 header, RSA key":     {header(rs3072, "ES384"), ReasonAlgorithm},
		"P-256 JWK labelled ES384":  {p256AsES384, ReasonAlgorithm},
		"P-384 JWK labelled ES256":  {p384AsES256, ReasonUnknownKey},
		"RSA JWK labelled RS384":    {rsaAsRS384, ReasonUnknownKey},
		"ES384 header on P-256 JWK": {header(p256AsES384, "ES384"), ReasonUnknownKey},
		"RS256 header on RS384 JWK": {header(rsaAsRS384, "RS256"), ReasonUnknownKey},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := v.Verify(ctx, tc.signer.Sign(t, claimsAt(idp, c.Now()))); reason(err) != tc.want {
				t.Fatalf("Verify() reason = %q, want %q", reason(err), tc.want)
			}
		})
	}
}

// TestParseKey checks which JWKs the key set keeps, and the algorithm each
// key may verify.
func TestParseKey(t *testing.T) {
	rsaJWK := func(bits int, alg string) jsonKey {
		s := fakes.NewRSASignerBits(t, "r", bits)
		j := s.JWK()
		return jsonKey{Kty: "RSA", Kid: "r", Alg: alg, N: j["n"], E: j["e"]}
	}
	ecJWK := func(s fakes.Signer, crv, alg string) jsonKey {
		j := s.JWK()
		return jsonKey{Kty: "EC", Kid: "e", Crv: crv, Alg: alg, X: j["x"], Y: j["y"]}
	}
	p256, p384 := fakes.NewES256Signer(t, "e"), fakes.NewES384Signer(t, "e")
	rsa3072 := rsaJWK(3072, "RS256")
	for name, tc := range map[string]struct {
		key  jsonKey
		want string // accepted alg, or "" when rejected
	}{
		"RSA-3072 RS256":        {rsa3072, "RS256"},
		"RSA-3072 no alg":       {rsaJWK(3072, ""), "RS256"},
		"RSA-2048":              {rsaJWK(2048, "RS256"), ""},
		"RSA RS384":             {rsaJWK(3072, "RS384"), ""},
		"RSA with crv":          {func() jsonKey { k := rsa3072; k.Crv = "P-384"; return k }(), ""},
		"P-384 ES384":           {ecJWK(p384, "P-384", "ES384"), "ES384"},
		"P-384 no alg":          {ecJWK(p384, "P-384", ""), "ES384"},
		"P-384 labelled ES256":  {ecJWK(p384, "P-384", "ES256"), ""},
		"P-256 ES256":           {ecJWK(p256, "P-256", "ES256"), ""},
		"P-256 labelled ES384":  {ecJWK(p256, "P-256", "ES384"), ""},
		"P-256 coords as P-384": {ecJWK(p256, "P-384", "ES384"), ""},
		"P-521":                 {jsonKey{Kty: "EC", Kid: "e", Crv: "P-521", Alg: "ES512"}, ""},
		"RSA kty with EC alg":   {func() jsonKey { k := rsa3072; k.Alg = "ES384"; return k }(), ""},
		"oct":                   {jsonKey{Kty: "oct", Kid: "o", Alg: "HS256"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := tc.key.parse()
			if tc.want == "" {
				if err == nil {
					t.Fatalf("parse() accepted %s key", got.alg)
				}
				return
			}
			if err != nil || got.alg != tc.want {
				t.Fatalf("parse() = %q, %v; want %q", got.alg, err, tc.want)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestVerifyBoundaries(t *testing.T) {
	const issuer = "https://issuer.example"
	c := &clock{now: time.Unix(1_800_000_000, 0)}
	old := fakes.NewES384Signer(t, "old")
	next := fakes.NewES384Signer(t, "next")
	published := old
	fetches := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var body any
		switch r.URL.String() {
		case issuer + "/.well-known/openid-configuration":
			body = map[string]string{"issuer": issuer, "jwks_uri": issuer + "/keys"}
		case issuer + "/keys":
			fetches++
			body = map[string]any{"keys": []map[string]string{published.JWK()}}
		default:
			t.Fatalf("unexpected request %s", r.URL)
		}
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})}
	v, err := New(Options{Issuer: issuer, Audience: audience, HTTPClient: client, Now: c.Now, AllowedAtespaces: []string{"team"}, MinRefetch: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	verify := func(t *testing.T, token, want string) {
		t.Helper()
		id, err := v.Verify(context.Background(), token)
		if reason(err) != want || (want != "" && id != (Identity{})) || (want == "" && id.Subject != "actor/team/session") {
			t.Fatalf("Verify returned %+v, %v; want reason %q", id, err, want)
		}
	}
	now := c.Now()
	for _, tc := range []struct {
		name, space, field string
		value              any
		want               string
	}{
		{"expiry at skew", "team", "exp", now.Unix() - 30, ReasonExpired},
		{"expiry inside skew", "team", "exp", now.Unix() - 29, ""},
		{"not before at skew", "team", "nbf", now.Unix() + 30, ""},
		{"not before beyond skew", "team", "nbf", now.Unix() + 31, ReasonNotYetValid},
		{"audience prefix", "team", "aud", []string{audience + "-other"}, ReasonAudience},
		{"second audience matches", "team", "aud", []string{"other", audience}, ""},
		{"atespace prefix", "team-other", "aud", audience, ReasonAtespace},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claims := fakes.ActorClaims(issuer, audience, tc.space, "session", now)
			claims[tc.field] = tc.value
			verify(t, old.Sign(t, claims), tc.want)
		})
	}
	verify(t, b64("{")+".e30.AA", ReasonMalformed)
	verify(t, b64(`{"alg":"ES384","kid":"old"}`)+".e30.%", ReasonMalformed)

	claims := fakes.ActorClaims(issuer, audience, "team", "session", now)
	published = next
	token := next.Sign(t, claims)
	c.advance(time.Minute - time.Nanosecond)
	verify(t, token, ReasonUnknownKey)
	if fetches != 1 {
		t.Fatalf("before refetch boundary: %d JWKS requests, want 1", fetches)
	}
	c.advance(time.Nanosecond)
	verify(t, token, "")
	verify(t, old.Sign(t, claims), ReasonUnknownKey)
	if fetches != 2 {
		t.Fatalf("after rotation: %d JWKS requests, want 2", fetches)
	}
}

func TestRequireActorUID(t *testing.T) {
	idp := fakes.NewIdP(t)
	c := &clock{now: time.Unix(1_800_000_000, 0)}
	key := fakes.NewECSigner(t, "k1")
	idp.Publish(key)
	ctx := context.Background()

	strict, err := New(Options{
		Issuer:          idp.URL,
		Audience:        audience,
		HTTPClient:      idp.Client(),
		Now:             c.Now,
		RequireActorUID: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	legacy := newVerifier(t, idp, c)

	withUID := func(uid *string) string {
		claims := claimsAt(idp, c.Now())
		actor := claims["actor.ate.dev"].(map[string]string)
		if uid == nil {
			delete(actor, "actorUID")
		} else {
			actor["actorUID"] = *uid
		}
		return key.Sign(t, claims)
	}

	empty := ""
	nonEmpty := "uid-fork-child-1"
	missingToken := withUID(nil)
	emptyToken := withUID(&empty)
	validToken := withUID(&nonEmpty)

	// Legacy default (RequireActorUID: false) accepts missing or empty actorUID.
	for name, tok := range map[string]string{"missing": missingToken, "empty": emptyToken} {
		id, err := legacy.Verify(ctx, tok)
		if err != nil {
			t.Fatalf("legacy Verify(%s): %v", name, err)
		}
		if id.ActorUID != "" {
			t.Fatalf("legacy Verify(%s) ActorUID = %q, want empty", name, id.ActorUID)
		}
	}

	// Strict mode (RequireActorUID: true) rejects missing or empty actorUID with ReasonActorUID.
	for name, tok := range map[string]string{"missing": missingToken, "empty": emptyToken} {
		id, err := strict.Verify(ctx, tok)
		if reason(err) != ReasonActorUID || id != (Identity{}) {
			t.Fatalf("strict Verify(%s) = (%+v, %v), want reason %q", name, id, err, ReasonActorUID)
		}
	}

	// Non-empty actorUID succeeds in strict mode and preserves the UID.
	id, err := strict.Verify(ctx, validToken)
	if err != nil {
		t.Fatalf("strict Verify(valid): %v", err)
	}
	if id.ActorUID != nonEmpty || id.Atespace != "factory-homelab" || id.ActorName != "session-1" {
		t.Fatalf("strict Verify(valid) identity = %+v", id)
	}
}
