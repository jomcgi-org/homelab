package fakes

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// IdP fakes Substrate's ate-idp-server: the discovery document and the key
// set, over TLS, with keys that can be swapped to model rotation.
type IdP struct {
	*httptest.Server
	mu        sync.Mutex
	keys      []map[string]string
	jwksCalls int
}

func NewIdP(t *testing.T) *IdP {
	t.Helper()
	idp := &IdP{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"issuer": idp.URL, "jwks_uri": idp.URL + "/openid/v1/jwks"})
	})
	mux.HandleFunc("GET /openid/v1/jwks", func(w http.ResponseWriter, r *http.Request) {
		idp.mu.Lock()
		defer idp.mu.Unlock()
		idp.jwksCalls++
		writeJSON(w, http.StatusOK, map[string]any{"keys": idp.keys})
	})
	idp.Server = httptest.NewTLSServer(mux)
	t.Cleanup(idp.Close)
	return idp
}

// Publish replaces the key set.
func (idp *IdP) Publish(signers ...Signer) {
	keys := make([]map[string]string, 0, len(signers))
	for _, s := range signers {
		keys = append(keys, s.JWK())
	}
	idp.PublishJWKs(keys...)
}

// PublishJWKs replaces the key set with raw JWKs, so tests can publish keys
// whose fields disagree.
func (idp *IdP) PublishJWKs(keys ...map[string]string) {
	idp.mu.Lock()
	idp.keys = keys
	idp.mu.Unlock()
}

func (idp *IdP) JWKSCalls() int {
	idp.mu.Lock()
	defer idp.mu.Unlock()
	return idp.jwksCalls
}

// Signer signs actor JWTs with an RS256 (RSA), ES384 (P-384) or ES256
// (P-256) key. Alg, when set, overrides the header alg it writes.
type Signer struct {
	Kid string
	Alg string
	EC  *ecdsa.PrivateKey
	RSA *rsa.PrivateKey
}

// NewECSigner returns an ES384 (P-384) signer, the EC algorithm the
// verifier accepts.
func NewECSigner(t *testing.T, kid string) Signer {
	t.Helper()
	return newEC(t, kid, elliptic.P384())
}

// NewES256Signer returns an ES256 (P-256) signer, which the verifier rejects.
func NewES256Signer(t *testing.T, kid string) Signer {
	t.Helper()
	return newEC(t, kid, elliptic.P256())
}

// NewES384Signer returns an ES384 (P-384) signer.
func NewES384Signer(t *testing.T, kid string) Signer {
	t.Helper()
	return newEC(t, kid, elliptic.P384())
}

func newEC(t *testing.T, kid string, curve elliptic.Curve) Signer {
	t.Helper()
	k, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return Signer{Kid: kid, EC: k}
}

// NewRSASigner returns an RS256 signer with a 3072-bit key, the least the
// verifier accepts.
func NewRSASigner(t *testing.T, kid string) Signer {
	t.Helper()
	return NewRSASignerBits(t, kid, 3072)
}

// NewRSASignerBits returns an RS256 signer with a key of the given size.
func NewRSASignerBits(t *testing.T, kid string, bits int) Signer {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatal(err)
	}
	return Signer{Kid: kid, RSA: k}
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// KeyAlg is the algorithm the key itself names: RS256, ES256 or ES384.
func (s Signer) KeyAlg() string {
	switch {
	case s.RSA != nil:
		return "RS256"
	case s.EC.Curve == elliptic.P384():
		return "ES384"
	}
	return "ES256"
}

func (s Signer) JWK() map[string]string {
	if s.RSA != nil {
		return map[string]string{"kty": "RSA", "kid": s.Kid, "use": "sig", "alg": "RS256", "n": b64(s.RSA.N.Bytes()), "e": b64(big.NewInt(int64(s.RSA.E)).Bytes())}
	}
	size := (s.EC.Curve.Params().BitSize + 7) / 8
	return map[string]string{
		"kty": "EC", "kid": s.Kid, "use": "sig", "alg": s.KeyAlg(), "crv": s.EC.Curve.Params().Name,
		"x": b64(s.EC.X.FillBytes(make([]byte, size))), "y": b64(s.EC.Y.FillBytes(make([]byte, size))),
	}
}

// Sign returns a compact JWT over claims. The signature uses the key's own
// algorithm whatever the header says.
func (s Signer) Sign(t *testing.T, claims map[string]any) string {
	t.Helper()
	alg := s.Alg
	if alg == "" {
		alg = s.KeyAlg()
	}
	h, _ := json.Marshal(map[string]string{"typ": "JWT", "alg": alg, "kid": s.Kid})
	c, _ := json.Marshal(claims)
	input := b64(h) + "." + b64(c)
	var sig []byte
	if s.RSA != nil {
		digest := sha256.Sum256([]byte(input))
		var err error
		if sig, err = rsa.SignPKCS1v15(rand.Reader, s.RSA, crypto.SHA256, digest[:]); err != nil {
			t.Fatal(err)
		}
	} else {
		var digest []byte
		if s.KeyAlg() == "ES384" {
			d := sha512.Sum384([]byte(input))
			digest = d[:]
		} else {
			d := sha256.Sum256([]byte(input))
			digest = d[:]
		}
		r, ss, err := ecdsa.Sign(rand.Reader, s.EC, digest)
		if err != nil {
			t.Fatal(err)
		}
		size := (s.EC.Curve.Params().BitSize + 7) / 8
		sig = append(r.FillBytes(make([]byte, size)), ss.FillBytes(make([]byte, size))...)
	}
	return input + "." + b64(sig)
}

// ActorClaims are the claims Substrate mints for an actor, valid at now.
func ActorClaims(issuer, audience, atespace, actor string, now time.Time) map[string]any {
	return map[string]any{
		"iss": issuer, "sub": "actor/" + atespace + "/" + actor, "aud": []string{audience},
		"exp": now.Add(15 * time.Minute).Unix(), "nbf": now.Add(-5 * time.Minute).Unix(), "iat": now.Unix(), "jti": "jti-1",
		"actor.ate.dev": map[string]string{"atespace": atespace, "actorName": actor, "actorUID": "uid-" + actor},
	}
}
