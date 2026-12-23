package observe

import (
	"math"
	"regexp"
	"slices"
	"strings"
)

// Redacted replaces each secret-shaped string in tool output.
const Redacted = "[REDACTED]"

// A secretPattern finds one shape of secret.
type secretPattern struct {
	// words are lower-case, and every match of re holds one of them. Text without
	// them skips re, because the patterns alone read about 1 MiB a second.
	words []string
	// re matches a secret by its own shape. If value is set, re matches the name
	// of a secret, and value matches what is behind it: a secret is in a group, and
	// other text is not.
	re, value *regexp.Regexp
}

// secretNames matches a name whose value is a secret.
const secretNames = `(?:password|passwd|passphrase|secret|token|credentials?|authorization|honeycomb-team|` +
	`(?:api|access|private|secret|signing|encryption)[_-]?key)`

// nameWords are the words of secretNames. "key" alone is in too many lines.
var nameWords = []string{
	"passw", "passphrase", "secret", "token", "credential", "authorization", "honeycomb-team",
	"_key", "-key", "apikey", "accesskey", "privatekey", "signingkey", "encryptionkey",
}

// cookieValue matches the "=" of a cookie, and its value if that is in quotes.
// RFC 6265 allows no blank, comma, semicolon or backslash in a value.
const cookieValue = `=(?:\\*"[^"\s,;\\]*\\*")?`

// privateKeyBlock also matches an unterminated PEM block through the end of the text.
var privateKeyBlock = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----(?s:.*?)(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`)

var secretPatterns = []secretPattern{
	// JWTs (header.payload.signature, base64url).
	{[]string{"eyj"}, regexp.MustCompile(`eyJ[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]{6,}`), nil},
	// Authorization schemes. "token expired" is an error text, so the other
	// schemes need the header name before them and a long value after them.
	{[]string{"bearer", "basic"}, regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+([A-Za-z0-9._~+/=-]{8,})`), nil},
	{[]string{"authorization"}, regexp.MustCompile(`(?i)\bauthorization\W{1,6}(?:token|digest|bot)\s+([^\s"',;\]\\]{16,})`), nil},
	// GitHub and GitLab tokens.
	{
		[]string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "glpat-"},
		regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{20,})`), nil,
	},
	// OpenAI, Anthropic and similar API keys.
	{[]string{"sk-"}, regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}`), nil},
	// Honeycomb ingest, configuration and management keys.
	{[]string{"ik_", "ic_", "lk_", "mk_"}, regexp.MustCompile(`\bhc[a-z](?:ik|ic|lk|mk)_[A-Za-z0-9]{20,}`), nil},
	// AWS access key IDs.
	{[]string{"akia", "asia"}, regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`), nil},
	// Google API keys and Slack tokens.
	{[]string{"aiza"}, regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`), nil},
	{[]string{"xox"}, regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`), nil},
	// PostgreSQL password verifiers (pg_authid.rolpassword): SCRAM and md5.
	// No factory_sql login may read pg_authid; this is a second guard.
	{[]string{"scram-sha-256$"}, regexp.MustCompile(`SCRAM-SHA-256\$[0-9]+:[A-Za-z0-9+/=]+\$[A-Za-z0-9+/=]+:[A-Za-z0-9+/=]+`), nil},
	{[]string{"md5"}, regexp.MustCompile(`\bmd5[0-9a-f]{32}\b`), nil},
	// SQL: PASSWORD 'value', with '' for a quote in it.
	{[]string{"password"}, regexp.MustCompile(`(?i)\bpassword\s+'((?:[^']|'')+)`), nil},
	// Credentials in a URL: scheme://user:password@host. The user can be empty.
	{[]string{"://"}, regexp.MustCompile(`://[^\s:/@"']*:([^\s/"']+)@`), nil},
	// Cookie headers, to the end of the header.
	{[]string{"cookie"}, regexp.MustCompile(`(?i)\bcookie\\*["']?\s*[:=]\s*\[?\\*["']?([A-Za-z0-9!#$%&*+.^_|~-]+` + cookieValue + `(?:` + cookieValue + `|[^"'\r\n\]=])*)`), nil},
	// Command flags: --db-password value. An error text can follow the name.
	{
		[]string{"--"},
		regexp.MustCompile(`(?i)--(?:[a-z0-9]+-)*` + secretNames + `(?:=|\s+)`),
		regexp.MustCompile(`^(?:""|(?:is|not|must|cannot|can|flag|or|and)\s|(\\*"[^"]*"|'[^']*'|[^\s"'=][^\s"']*))`),
	},
	// key=value and key: value. A value in quotes ends at the closing one. In
	// JSON inside a JSON string each quote has a backslash. A quote before a blank
	// closes a text such as "bad token:", so it starts no value.
	{
		nameWords,
		regexp.MustCompile(`(?i)` + secretNames + `s?\\*["']?\s*[:=]\s*`),
		regexp.MustCompile(`^(?:` +
			`\\*["'][),;:\]}]*\s|` +
			`\[?"((?:[^"\\]|\\.){4,})|` +
			`\[?'([^']{4,})|` +
			`\[?\\+"((?:[^"\\]|\\[^"\\]|\\\\+.){4,})|` +
			`["']?([^\s"',;&]{4,}))`),
	},
}

// plainValue reports whether a value beside a secret's name is no secret: true,
// null, or a count. A password can be digits only.
func plainValue(name, v string) bool {
	if strings.Trim(v, "0123456789.") == "" {
		return !strings.Contains(strings.ToLower(name), "pass")
	}
	switch strings.ToLower(v) {
	case "true", "false", "null", "none", "nil", "unset", "empty", "<nil>":
		return true
	}
	return false
}

// tokenRun is a run of characters a key or token is made of.
var tokenRun = regexp.MustCompile(`[A-Za-z0-9+/_=-]{32,}`)

// Redact replaces secret-shaped strings in s: known token formats, private
// keys, credentials in URLs, values beside a secret's name and long
// high-entropy tokens. Hex strings (digests, commit SHAs, trace IDs) and
// UUIDs stay: they are not secrets and a rollout answer needs them.
func Redact(s string) string {
	return redactCredentials(privateKeyBlock.ReplaceAllString(s, Redacted))
}

// redactCredentials keeps the text that names a secret, never its value. Every
// pattern reads s, and not what another pattern left of it, where the name of a
// secret can be gone. A value can hold the next name.
func redactCredentials(s string) string {
	// (?i) also matches the long s.
	lower := strings.ReplaceAll(strings.ToLower(s), "ſ", "s")
	var secrets [][2]int
	for _, p := range secretPatterns {
		if !slices.ContainsFunc(p.words, func(w string) bool { return strings.Contains(lower, w) }) {
			continue
		}
		end := 0
		for _, m := range p.re.FindAllStringSubmatchIndex(s, -1) {
			if p.value == nil {
				secrets = append(secrets, submatch(m, 0))
				continue
			}
			if m[1] < end { // inside the value of the last name
				continue
			}
			v := p.value.FindStringSubmatchIndex(s[m[1]:])
			if v == nil || slices.Max(v[2:]) < 0 {
				continue
			}
			secret := submatch(v, m[1])
			value := s[secret[0]:secret[1]]
			// The last \ or [ can belong to the quote behind the next name.
			end = secret[0] + len(strings.TrimRight(value, `\[`))
			if !plainValue(s[m[0]:m[1]], value) {
				secrets = append(secrets, secret)
			}
		}
	}
	slices.SortFunc(secrets, func(a, b [2]int) int { return a[0] - b[0] })
	var out strings.Builder
	end := 0
	for _, v := range secrets {
		if v[0] >= end {
			out.WriteString(s[end:v[0]] + Redacted)
		}
		end = max(end, v[1])
	}
	out.WriteString(s[end:])
	return tokenRun.ReplaceAllStringFunc(out.String(), func(t string) string {
		if highEntropy(t) {
			return Redacted
		}
		return t
	})
}

// submatch returns the group that matched, or the whole match if there is none.
// m starts at offset in the text.
func submatch(m []int, offset int) [2]int {
	from, to := m[0], m[1]
	for g := 2; g < len(m); g += 2 {
		if m[g] >= 0 {
			from, to = m[g], m[g+1]
		}
	}
	return [2]int{offset + from, offset + to}
}

// highEntropy reports whether t looks like a random key: mixed case and
// digits, not hex, and at least 4 bits of entropy per character.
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

var secretName = regexp.MustCompile(`(?i)` + secretNames)

// secretKey reports whether a JSON object key names a secret value.
func secretKey(k string) bool { return secretName.MatchString(k) }

// RedactValue redacts every string in a decoded JSON value, and the whole
// string value of a key that names a secret.
func RedactValue(v any) any {
	switch t := v.(type) {
	case string:
		return Redact(t)
	case map[string]any:
		for k, e := range t {
			if s, ok := e.(string); ok && secretKey(k) && s != "" {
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
