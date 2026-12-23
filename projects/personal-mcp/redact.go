package personalmcp

import (
	"math"
	"regexp"
	"strings"
)

// Redacted replaces each secret-shaped string in tool output.
const Redacted = "[REDACTED]"

type secretPattern struct {
	re   *regexp.Regexp
	repl string
}

// privateKeyBlock matches PEM private key blocks, including truncated ones.
var privateKeyBlock = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----(?s:.*?)(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`)

// secretPatterns match known credential formats while preserving the surrounding key or scheme name.
var secretPatterns = []secretPattern{
	// JWTs (header.payload.signature, base64url).
	{regexp.MustCompile(`eyJ[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]{6,}`), Redacted},
	// Bearer tokens. basicAuth handles the other Authorization scheme.
	{regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._~+/=-]{8,}`), "${1}" + Redacted},
	// GitHub tokens.
	{regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})`), Redacted},
	// OpenAI, Anthropic and similar API keys.
	{regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}`), Redacted},
	// AWS access key IDs.
	{regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`), Redacted},
	// Google API keys and Slack tokens.
	{regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`), Redacted},
	{regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`), Redacted},
	// Home Assistant signed URL query tokens (entity_picture, camera proxy).
	{regexp.MustCompile(`(?i)([?&](?:token|access_token|authsig|api_key)=)[^&\s"']+`), "${1}" + Redacted},
	// Credentials embedded in URLs: scheme://user:password@host.
	{regexp.MustCompile(`(://[^\s:/@"']+:)[^\s@/"']+@`), "${1}" + Redacted + "@"},
}

// basicAuth matches the word basic and the token that follows it.
var basicAuth = regexp.MustCompile(`(?i)\b(basic\s+)([A-Za-z0-9._~+/=-]{8,})`)

// secretPair matches key=value or key: value pairs whose key names a secret.
// The value of an Authorization header includes the token after its scheme.
var secretPair = regexp.MustCompile(`(?i)((?:password|passwd|passphrase|passcode|psk|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|client[_-]?secret|authorization|credential|authsig)s?["']?\s*[:=]\s*["']?)((?:(?:basic|bearer)\s+)?[^\s"',;&]{4,})`)

// plainValue reports values that are not secrets (numbers, booleans, empty markers, or already redacted).
func plainValue(v string) bool {
	if strings.Trim(v, "0123456789.") == "" {
		return true
	}
	switch strings.ToLower(v) {
	case "true", "false", "null", "none", "nil", "unset", "empty", "<nil>", strings.ToLower(Redacted):
		return true
	}
	return false
}

// tokenRun matches long runs of token characters.
var tokenRun = regexp.MustCompile(`[A-Za-z0-9+/_=-]{32,}`)

// hexRun matches a hexadecimal key or token. A Zigbee address has 16 digits,
// and the longest part of a UUID has 12.
var hexRun = regexp.MustCompile(`[0-9A-Fa-f]{32}`)

// Redact replaces secret-shaped strings in s: known token formats, private keys,
// signed URL tokens, URL credentials, secret-named key/value pairs, long
// hexadecimal runs, and long high-entropy tokens.
func Redact(s string) string {
	return redactCredentials(privateKeyBlock.ReplaceAllString(s, Redacted))
}

func redactCredentials(s string) string {
	for _, p := range secretPatterns {
		s = p.re.ReplaceAllString(s, p.repl)
	}
	s = basicAuth.ReplaceAllStringFunc(s, func(m string) string {
		g := basicAuth.FindStringSubmatch(m)
		// A Basic credential is base64. Without a capital, a digit or a sign
		// after its first letter, the token is a word: "Basic thermostat".
		if !strings.ContainsAny(g[2][1:], "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+/=") {
			return m
		}
		return g[1] + Redacted
	})
	s = secretPair.ReplaceAllStringFunc(s, func(m string) string {
		g := secretPair.FindStringSubmatch(m)
		if plainValue(g[2]) {
			return m
		}
		return g[1] + Redacted
	})
	return tokenRun.ReplaceAllStringFunc(s, func(t string) string {
		if hexRun.MatchString(t) || highEntropy(t) {
			return Redacted
		}
		return t
	})
}

// highEntropy reports whether t looks like a random key: mixed case and digits,
// not hex-only, and at least 4 bits of Shannon entropy per character.
func highEntropy(t string) bool {
	upper, lower, digit, hexOnly := false, false, false, true
	for _, r := range t {
		switch {
		case r >= 'A' && r <= 'Z':
			upper = true
			if r > 'F' {
				hexOnly = false
			}
		case r >= 'a' && r <= 'z':
			lower = true
			if r > 'f' {
				hexOnly = false
			}
		case r >= '0' && r <= '9':
			digit = true
		case r == '-':
		default:
			hexOnly = false
		}
	}
	if hexOnly || !(upper && lower && digit) {
		return false
	}
	return entropy(t) >= 4.0
}

func entropy(s string) float64 {
	counts := map[rune]int{}
	n := 0
	for _, r := range s {
		counts[r]++
		n++
	}
	var h float64
	for _, c := range counts {
		p := float64(c) / float64(n)
		h -= p * math.Log2(p)
	}
	return h
}

// secretWord matches names that are secret only as a whole word: shopping and
// decode are not.
var secretWord = regexp.MustCompile(`(^|[^a-z])(code|pin|psk)([^a-z]|$)`)

// secretKey reports whether a JSON object key or an entity ID names a secret value.
func secretKey(k string) bool {
	k = strings.ToLower(k)
	for _, w := range []string{
		"password",
		"passwd",
		"passphrase",
		"passcode",
		"secret",
		"token",
		"apikey",
		"api_key",
		"api-key",
		"credential",
		"privatekey",
		"private_key",
		"authsig",
		"auth_sig",
		"webhook",
	} {
		if strings.Contains(k, w) {
			return true
		}
	}
	return secretWord.MatchString(k)
}

// RedactValue redacts every string in a decoded JSON value. It replaces the
// whole value of a secret-named key, unless that value is null or empty.
func RedactValue(v any) any {
	switch t := v.(type) {
	case string:
		return Redact(t)
	case map[string]any:
		for k, e := range t {
			if secretKey(k) && e != nil && e != "" {
				t[k] = Redacted
				continue
			}
			t[k] = RedactValue(e)
		}
		return t
	case []any:
		for i, e := range t {
			t[i] = RedactValue(e)
		}
		return t
	}
	return v
}
