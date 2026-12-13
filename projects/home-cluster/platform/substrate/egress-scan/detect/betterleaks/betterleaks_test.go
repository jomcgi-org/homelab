package betterleaks

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	blconfig "github.com/betterleaks/betterleaks/v2/config"
	blscan "github.com/betterleaks/betterleaks/v2/scan"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/substrate/egress-scan/detect"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/substrate/egress-scan/detect/detecttest"
)

func fakeToken() string { return "gh" + "p_" + "8Jdm9u1Qa7bWdF2p7XZ9sWy7Qnf2gXMbRFqa" }

func build(t *testing.T) detect.Detector {
	t.Helper()
	d, err := New()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestConformance(t *testing.T) {
	token := fakeToken()
	detecttest.Conformance(t, Name, func(detect.Config) (detect.Detector, error) { return New() }, detecttest.Fixture{
		Clean: []string{
			"Remember to book the dentist on Tuesday and ask Sam about the garden plan.",
			"Authorization: Bearer $TOKEN",
			"export GITHUB_TOKEN=<your-token-here>",
		},
		Secret:      "token=" + token,
		SecretValue: token,
		Markers:     []string{"betterleaks:allow", "gitleaks:allow"},
	})
}

// A marker next to a secret must not hide it. WithAllowSignatures with no
// argument turns the markers off: without it the library skips the line.
func TestAllowMarkersDoNotHideASecret(t *testing.T) {
	d := build(t)
	token := fakeToken()
	for _, marker := range []string{"betterleaks:allow", "gitleaks:allow"} {
		for _, text := range []string{
			"token=" + token + " # " + marker,
			"// " + marker + "\ntoken=" + token,
			"token=" + token + "\n# " + marker,
		} {
			found, err := d.Detect(context.Background(), detect.Input{Bytes: []byte(text)})
			if err != nil || len(found) == 0 {
				t.Errorf("marker %q hid the finding in %.30q (err %v)", marker, text, err)
			}
		}
	}
}

// The default rules and the extra rules find the fake corpus. Encoded samples
// need the decoder, so they pin MaxDecodeDepth too.
func TestCorpus(t *testing.T) {
	d := build(t)
	// What the detector is known to miss (DESIGN-detectors.md).
	gaps := map[string]bool{"gap-split-over-lines": true, "gap-gzip-base64": true}
	for _, s := range detecttest.Corpus(20261124) {
		found, err := d.Detect(context.Background(), detect.Input{Bytes: []byte(s.Text)})
		if err != nil {
			t.Fatalf("%s: %v", s.Name, err)
		}
		switch {
		case gaps[s.Name]:
			if len(found) > 0 {
				t.Errorf("%s: a known gap is now found; move it out of the gap list", s.Name)
			}
		case s.Secret && len(found) == 0:
			t.Errorf("%s: secret not found", s.Name)
		case !s.Secret && len(found) > 0:
			t.Errorf("%s: false positive %s", s.Name, found[0].RuleID)
		}
	}
}

func TestDecodingIsOnAndBounded(t *testing.T) {
	if MaxDecodeDepth != 3 {
		t.Fatalf("decode depth is %d, the design says 3", MaxDecodeDepth)
	}
	d := build(t)
	for _, s := range detecttest.Corpus(7) {
		if s.Secret && s.Encoded && s.Name != "gap-gzip-base64" {
			if found, _ := d.Detect(context.Background(), detect.Input{Bytes: []byte(s.Text)}); len(found) == 0 {
				t.Errorf("%s: an encoded secret was not decoded", s.Name)
			}
		}
	}
}

// A body at the size cap that makes every rule run cannot hold the call past
// the deadline: the host fails it (deny with failure mode deny).
func TestHeavyBodyAtTheCapNeverAllowsUnscanned(t *testing.T) {
	d := build(t)
	cfg := detect.Config{
		Name: Name, Mode: detect.ModeEnforce, FailureMode: detect.FailDeny,
		Limits: detect.Limits{MaxInputBytes: 512 << 10, Deadline: 75 * time.Millisecond},
	}
	h := detect.NewHost(d, cfg)
	text := make([]byte, 0, 512<<10)
	const line = "export API_KEY=${API_KEY} # token secret password key auth bearer credential\nsecret_name: app-token, password_hash: 5f4dcc3b5aa765d61d8327deb882cf99, key_id=a1b2c3\n"
	for len(text) < 512<<10 {
		text = append(text, line...)
	}
	start := time.Now()
	v := h.Scan(context.Background(), detect.Input{Bytes: text[:512<<10]})
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("the host held the call for %s", took)
	}
	// Either the detector finished inside the deadline (clean, or a finding in
	// the text), or the call failed and the failure denies. Never an allow
	// without a verdict.
	if v.Outcome == detect.OutcomeFailed && !v.Deny {
		t.Errorf("heavy body failed and was allowed: %s", v)
	}
}

// The library cuts a stream into chunks of about 100,000 bytes and scans each one
// alone. A secret that crosses a cut must still be found, so the adapter hands
// over the whole input as one fragment. Single-line JSON has no blank line to
// move the cut to, which is the case an attacker pads for.
func TestASecretAcrossAnInternalChunkBoundaryIsFound(t *testing.T) {
	d := build(t)
	token := fakeToken()
	for _, offset := range []int{99_990, 100_000 - len(token)/2, 124_990, 125_000 - len(token)/2, 249_990, 250_000 - len(token)/2} {
		pad := make([]byte, offset)
		for i := range pad {
			pad[i] = 'a' + byte(i%7)
		}
		text := string(pad) + " token=" + token + " " + string(pad[:1000])
		found, err := d.Detect(context.Background(), detect.Input{Bytes: []byte(text)})
		if err != nil || len(found) == 0 {
			t.Errorf("secret at offset %d was missed (err %v)", offset, err)
		}
	}
}

func TestBearerFilterExcludesOnlyKagentPlaceholder(t *testing.T) {
	cfg, err := blconfig.ParseTOMLString(extraRules, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range cfg.Rules {
		if rule.ID != "egress-authorization-bearer" {
			continue
		}
		// Feed both credentials to the embedded filter. The production bearer
		// regex would discard the Basic header before its filter could run.
		rule.Regex = `Authorization: (?:Bearer|Basic) ([a-z-]+)`
		scanner, err := blscan.New(&blconfig.Config{Rules: []blconfig.Rule{rule}})
		if err != nil {
			t.Fatal(err)
		}
		for header, want := range map[string]int{
			"Authorization: Bearer kagent-credential-injected": 0,
			"Authorization: Basic factory-placeholder":         1,
		} {
			if got := len(scanner.ScanString(header)); got != want {
				t.Errorf("%s: got %d findings, want %d", header, got, want)
			}
		}
		return
	}
	t.Fatal("missing bearer rule")
}

// The two Authorization rules report for now: a finding is counted and does not
// deny. A block finding next to them still denies.
func TestAuthorizationRulesReportAndOthersBlock(t *testing.T) {
	d := build(t)
	h := detect.NewHost(d, detect.Config{
		Name: Name, Mode: detect.ModeEnforce, FailureMode: detect.FailDeny,
		Limits: detect.Limits{MaxInputBytes: 512 << 10, Deadline: 5 * time.Second},
	})
	const placeholder = "Authorization: Bearer kagent-credential-injected"
	if v := h.Scan(context.Background(), detect.Input{Bytes: []byte(placeholder)}); v.Deny || len(v.Findings) != 0 {
		t.Errorf("kagent placeholder: want no finding or denial, got %s", v)
	}
	for _, header := range []string{placeholder + "X", "Authorization: Basic factory-placeholder\n" + placeholder + "X"} {
		v := h.Scan(context.Background(), detect.Input{Bytes: []byte(header)})
		if len(v.Findings) != 1 || v.Findings[0].RuleID != "egress-authorization-bearer" {
			t.Errorf("extended token: want one bearer finding, got %s", v)
		}
	}
	byName := map[string]detecttest.Sample{}
	for _, s := range detecttest.Corpus(20261124) {
		byName[s.Name] = s
	}
	for _, name := range []string{"bearer-40", "basic-auth"} {
		v := h.Scan(context.Background(), detect.Input{Bytes: []byte(byName[name].Text)})
		if v.Deny || len(v.Findings) == 0 || v.Findings[0].Class != detect.ClassReport {
			t.Errorf("%s: want a report finding and no deny, got %s", name, v)
		}
	}
	for _, name := range []string{"database-url", "plain-github", "jwt"} {
		if v := h.Scan(context.Background(), detect.Input{Bytes: []byte(byName[name].Text)}); !v.Deny {
			t.Errorf("%s: want a deny, got %s", name, v)
		}
	}
	both := byName["bearer-40"].Text + "\n" + byName["plain-github"].Text
	if v := h.Scan(context.Background(), detect.Input{Bytes: []byte(both)}); !v.Deny {
		t.Errorf("a block finding next to a report finding must deny: %s", v)
	}
	both = byName["plain-github"].Text + "\n" + byName["bearer-40"].Text
	if v := h.Scan(context.Background(), detect.Input{Bytes: []byte(both)}); !v.Deny {
		t.Errorf("a block finding after a report finding must deny: %s", v)
	}
}

func TestBinaryInput(t *testing.T) {
	d := build(t)
	padding := bytes.Repeat([]byte{0, 0xff}, 128<<10)
	for _, tc := range []struct {
		name      string
		body      []byte
		wantBlock bool
	}{
		{"nil", nil, false},
		{"empty", []byte{}, false},
		{"binary padding", padding, false},
		{"token after binary padding", append(bytes.Clone(padding), []byte("\ntoken="+fakeToken())...), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			found, err := d.Detect(context.Background(), detect.Input{Bytes: tc.body})
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantBlock {
				if len(found) != 1 || found[0].Class != detect.ClassBlock {
					t.Fatalf("want a blocking finding, got %v", found)
				}
			} else if len(found) != 0 {
				t.Fatalf("want clean input, got %v", found)
			}
		})
	}
}

func TestBearerEntropyAndLengthBoundaries(t *testing.T) {
	d := build(t)
	const alphabet = "abcdefghijklmnopqrst"
	for _, tc := range []struct {
		name       string
		value      string
		wantReport bool
	}{
		{"one byte short", alphabet[:19], false},
		{"minimum length", alphabet, true},
		{"entropy exactly three", strings.Repeat("abcdefgh", 3), false},
		{"entropy above three", strings.Repeat("abcdefgh", 3) + "i", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			found, err := d.Detect(context.Background(), detect.Input{Bytes: []byte("Authorization: Bearer " + tc.value)})
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantReport {
				if len(found) != 1 || found[0].RuleID != "egress-authorization-bearer" || found[0].Class != detect.ClassReport {
					t.Fatalf("want one bearer report, got %v", found)
				}
			} else if len(found) != 0 {
				t.Fatalf("want no finding, got %v", found)
			}
		})
	}
}
