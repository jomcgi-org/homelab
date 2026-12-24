package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Keep the wire format and subject alphabet in sync with Mesh.Meter.ChargeToken.
type chargeSubject struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type chargeLimit struct {
	Kind string `json:"unit_kind"`
	Max  uint64 `json:"max_units"`
}

type chargeClaims struct {
	Audience         string          `json:"aud"`
	Expires          int64           `json:"exp"`
	JTI              string          `json:"jti"`
	TenantID         string          `json:"tenant_id"`
	Subjects         []chargeSubject `json:"subjects"`
	SessionID        string          `json:"session_id"`
	ActorUID         string          `json:"actor_uid"`
	ActivationID     string          `json:"activation_id"`
	RequestID        string          `json:"request_id"`
	TraceID          string          `json:"trace_id"`
	AttemptID        *string         `json:"attempt_id,omitempty"`
	UsageEventID     *string         `json:"usage_event_id,omitempty"`
	HolderID         *string         `json:"holder_id,omitempty"`
	Limits           []chargeLimit   `json:"limits"`
	WorkloadAsserted bool            `json:"workload_asserted"`
}

var (
	subjectKind = regexp.MustCompile("^[a-zA-Z0-9_-]{1,256}$")
	opaqueID    = regexp.MustCompile("^[a-zA-Z0-9_.-]{1,128}$")
	ipv4Like    = regexp.MustCompile("^[0-9]{1,3}([.][0-9]{1,3}){3}$")
	errToken    = errors.New("invalid mesh charge token")
	errJWKS     = errors.New("charge keys unavailable")
	rawURL      = base64.RawURLEncoding.Strict()
)

func opaque(id string) bool {
	return opaqueID.MatchString(id) && !ipv4Like.MatchString(id)
}

func validUnit(kind string) bool {
	return kind == "customer_credits" || kind == "execution_budget" || kind == "provider_cash_exposure"
}

func (c *chargeClaims) valid() bool {
	if c.Audience != "llm-broker" || c.Expires <= time.Now().Unix() || len(c.Subjects) == 0 || len(c.Limits) == 0 {
		return false
	}
	for _, id := range []string{c.JTI, c.TenantID, c.SessionID, c.ActorUID, c.ActivationID, c.RequestID, c.TraceID} {
		if !opaque(id) {
			return false
		}
	}
	for _, id := range []*string{c.AttemptID, c.UsageEventID, c.HolderID} {
		if id != nil && !opaque(*id) {
			return false
		}
	}
	for _, s := range c.Subjects {
		if !subjectKind.MatchString(s.Kind) || !opaque(s.ID) {
			return false
		}
	}
	seen := make(map[string]bool)
	for _, l := range c.Limits {
		if !validUnit(l.Kind) || l.Max == 0 || seen[l.Kind] {
			return false
		}
		seen[l.Kind] = true
	}
	return true
}

type chargeVerifier struct {
	url  string
	file string

	mu         sync.Mutex
	keys       map[string]ed25519.PublicKey
	refreshAt  time.Time
	retryAfter time.Time
	revoked    sync.Map
}

func parseJWKS(data []byte) (map[string]ed25519.PublicKey, error) {
	var set struct {
		Keys []struct{ Kty, Crv, Kid, Alg, Use, X string }
	}
	if json.Unmarshal(data, &set) != nil {
		return nil, errJWKS
	}
	keys := make(map[string]ed25519.PublicKey)
	for _, k := range set.Keys {
		if k.Kid == "" || k.Kty != "OKP" || k.Crv != "Ed25519" ||
			(k.Use != "" && k.Use != "sig") || (k.Alg != "" && k.Alg != "EdDSA") {
			continue
		}
		pub, err := rawURL.DecodeString(k.X)
		if err != nil || len(pub) != ed25519.PublicKeySize || keys[k.Kid] != nil {
			return nil, errJWKS
		}
		keys[k.Kid] = pub
	}
	if len(keys) == 0 {
		return nil, errJWKS
	}
	return keys, nil
}

func newChargeVerifier(jwks []byte, url string) (*chargeVerifier, error) {
	v := &chargeVerifier{url: url}
	if url == "" {
		keys, err := parseJWKS(jwks)
		if err != nil {
			return nil, err
		}
		v.keys = keys
	}
	return v, nil
}

func newChargeVerifierFile(path string) (*chargeVerifier, error) {
	v := &chargeVerifier{file: path}
	keys, err := v.readFile()
	if err != nil {
		return nil, err
	}
	v.keys = keys
	v.refreshAt = time.Now().Add(5 * time.Minute)
	return v, nil
}

func (v *chargeVerifier) readFile() (map[string]ed25519.PublicKey, error) {
	f, err := os.Open(v.file)
	if err != nil {
		return nil, errJWKS
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil || len(data) > 1<<20 {
		return nil, errJWKS
	}
	return parseJWKS(data)
}

func (v *chargeVerifier) fetch(ctx context.Context) (map[string]ed25519.PublicKey, error) {
	if v.file != "" {
		return v.readFile()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.url, nil)
	if err != nil {
		return nil, errJWKS
	}
	client := http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errJWKS
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errJWKS
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20+1))
	if err != nil || len(data) > 1<<20 {
		return nil, errJWKS
	}
	return parseJWKS(data)
}

// Serialize rotations. A miss after a refresh limits further unknown-kid
// fetches. Known keys also age out so a retired key cannot sign indefinitely.
func (v *chargeVerifier) key(ctx context.Context, kid string) (ed25519.PublicKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := time.Now()
	if (v.url != "" || v.file != "") && (!now.Before(v.refreshAt) || v.keys[kid] == nil) {
		if now.Before(v.retryAfter) {
			if !now.Before(v.refreshAt) {
				return nil, errJWKS
			}
			return nil, errToken
		}
		keys, err := v.fetch(ctx)
		if err != nil {
			v.retryAfter = now.Add(time.Second)
			return nil, err
		}
		v.keys, v.refreshAt = keys, now.Add(5*time.Minute)
		if keys[kid] == nil {
			v.retryAfter = now.Add(time.Second)
		}
	}
	if v.keys[kid] == nil {
		return nil, errToken
	}
	return v.keys[kid], nil
}

// Retain local revocations only through the signed token expiry.
func (v *chargeVerifier) Invalidate(jti string, expires int64) {
	v.revoked.Store(jti, expires)
}

func (v *chargeVerifier) prune(now time.Time) {
	v.revoked.Range(func(key, value any) bool {
		if value.(int64) <= now.Unix() {
			v.revoked.CompareAndDelete(key, value)
		}
		return true
	})
}

func (v *chargeVerifier) invalidated(jti string) bool {
	_, revoked := v.revoked.Load(jti)
	return revoked
}

func (v *chargeVerifier) Verify(ctx context.Context, token string) (*chargeClaims, error) {
	if len(token) > 16<<10 || strings.ContainsAny(token, "\r\n") || strings.Count(token, ".") != 2 {
		return nil, errToken
	}
	protected, rest, _ := strings.Cut(token, ".")
	payload, signature, _ := strings.Cut(rest, ".")
	var header struct {
		Alg, Typ, Kid string
		Crit          []string
	}
	h, err := rawURL.DecodeString(protected)
	if err != nil || !utf8.Valid(h) || json.Unmarshal(h, &header) != nil ||
		header.Alg != "EdDSA" || header.Typ != "mesh-charge+jwt" || header.Kid == "" || len(header.Crit) != 0 {
		return nil, errToken
	}
	sig, err := rawURL.DecodeString(signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return nil, errToken
	}
	key, err := v.key(ctx, header.Kid)
	if err != nil {
		return nil, err
	}
	if !ed25519.Verify(key, []byte(protected+"."+payload), sig) {
		return nil, errToken
	}
	body, err := rawURL.DecodeString(payload)
	var c chargeClaims
	// Omission defaults to false. Explicit null is not a boolean in the
	// Elixir validator, although encoding/json would accept it into a bool.
	wire := struct {
		*chargeClaims
		Asserted *bool `json:"workload_asserted"`
	}{&c, &c.WorkloadAsserted}
	if err != nil || !utf8.Valid(body) || json.Unmarshal(body, &wire) != nil || wire.Asserted == nil || !c.valid() {
		return nil, errToken
	}
	// A process-local invalidation list cannot revoke shared workload
	// assertions across replicas. No authenticated backend is configured.
	if c.WorkloadAsserted || v.invalidated(c.JTI) {
		return nil, errToken
	}
	return &c, nil
}
