package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
	"os"
	"regexp/syntax"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"

	blconfig "github.com/betterleaks/betterleaks/v2/config"
	"github.com/betterleaks/betterleaks/v2/report"
	blscan "github.com/betterleaks/betterleaks/v2/scan"
	authv3 "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"google.golang.org/grpc/codes"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/substrate/egress-scan/detect"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/substrate/egress-scan/detect/betterleaks"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/substrate/egress-scan/detect/detecttest"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/substrate/egress-scan/evaluator/cachegrind"
)

// The oracle of experiment.yaml. The TestOracle functions are its corpus check:
// each credential in each kind of request is found, and each clean text passes.
// TestMain also runs the benchmark, because evaluator/gate can build only this
// test binary: package main has no importer.

// oracleMode selects a benchmark in place of the tests.
const oracleMode = "EGRESS_SCAN_ORACLE"

func TestMain(m *testing.M) {
	switch mode := os.Getenv(oracleMode); mode {
	case "":
		os.Exit(m.Run())
	case "count":
		countScans()
	case "time":
		timeScans()
	default:
		log.Fatalf("%s: unknown mode %q", oracleMode, mode)
	}
}

// ---- requests ----

// kind is one shape of the requests that the gateway sends to the scanner.
type kind struct {
	name, host, path string
	size             int
	// texts is the number of strings that hold the text. body gets that many.
	texts int
	body  func(texts []string) any
}

type object = map[string]any

func toolCall(tool string, arguments object) object {
	return object{"jsonrpc": "2.0", "id": 7, "method": "tools/call", "params": object{"name": tool, "arguments": arguments}}
}

var (
	hindsightCall = kind{
		name: "hindsight", host: "hindsight.example.com", path: "/mcp/homelab/", size: 8 << 10, texts: 1,
		body: func(texts []string) any {
			return toolCall("retain", object{"bank_id": "homelab", "content": texts[0], "tags": []string{"lesson", "k8s"}})
		},
	}
	browserCall = kind{
		name: "browser", host: "browser.example.com", path: "/mcp", size: 64 << 10, texts: 3,
		body: func(texts []string) any {
			return toolCall("browser_evaluate", object{"url": "https://example.com/docs?page=2", "script": texts[0], "dom": texts[1], "notes": texts[2]})
		},
	}
	llmCall = kind{
		name: "llm", host: "api.abliteration.ai", path: "/v1/messages", size: maxBody - 1024, texts: 8,
		body: func(texts []string) any {
			messages := []object{}
			for i, text := range texts[1:] {
				block := object{"type": "text", "text": text}
				if i%2 == 1 {
					block = object{"type": "tool_result", "tool_use_id": fmt.Sprintf("toolu_%02d", i), "content": text}
				}
				messages = append(messages, object{"role": "user", "content": []object{block}})
			}
			return object{"model": "claude-opus-4-5", "max_tokens": 8192, "system": texts[0], "messages": messages}
		},
	}
)

var oracleWords = strings.Fields("agent branch cluster deploy event forecast garden harbour index journal kernel ledger mirror node orbit packet queue river sensor tunnel update volume window")

// prose returns at least size bytes of clean lines. Most lines hold a keyword of
// a rule, so that the slow part of the scan runs, and each seed gives other lines.
func prose(r *rand.Rand, size int) string {
	word := func() string { return oracleWords[r.Intn(len(oracleWords))] }
	var text strings.Builder
	for text.Len() < size {
		switch r.Intn(8) {
		case 0:
			fmt.Fprintf(&text, "Joe: can you check the \"%s\" for the auth service? The token refresh of the %s failed %d times.\n", word(), word(), r.Intn(90))
		case 1:
			fmt.Fprintf(&text, "Bot: The %s restarted at 10:%02d. The log says: `password rotation skipped, key not found`.\n", word(), r.Intn(60))
		case 2:
			fmt.Fprintf(&text, "<div class=\"%s\"><a href=\"https://example.com/docs/%s/api-keys\">API keys</a> — rotate every %d days.</div>\n", word(), word(), r.Intn(90))
		case 3:
			fmt.Fprintf(&text, "func %s(w http.ResponseWriter, r *http.Request) {\n\tsecret := os.Getenv(\"APP_SECRET\")\n\t%s(secret, %d)\n}\n", word(), word(), r.Intn(900))
		case 4:
			fmt.Fprintf(&text, "Résumé of the %s: café meeting at 19:%02d, bring the Wi-Fi password card 🙂\n", word(), r.Intn(60))
		case 5:
			fmt.Fprintf(&text, "{\"level\":\"info\",\"msg\":\"bearer auth ok\",\"user\":\"%s\",\"latency_ms\":%d}\n", word(), r.Intn(900))
		case 6:
			fmt.Fprintf(&text, "Page text: Sign in to the %s with your credentials. Forgot your password? Reset it from the %s page.\n", word(), word())
		default:
			fmt.Fprintf(&text, "The %s and the %s share one %s, and %d of them wait for the %s.\n", word(), word(), word(), r.Intn(900), word())
		}
	}
	return text.String()
}

// place says where insert goes: in the first, the middle or the last text.
type place int

const places = 3

// request returns a request of at most k.size bytes and close to it, with insert
// on its own line. The same arguments give the same bytes.
func (k kind) request(seed int64, insert string, at place) *authv3.CheckRequest {
	build := func(size int) []byte {
		r := rand.New(rand.NewSource(seed))
		texts := make([]string, k.texts)
		for i := range texts {
			texts[i] = prose(r, size/k.texts/2)
			if insert != "" && i == int(at)*(k.texts-1)/(places-1) {
				texts[i] += insert + "\n"
			}
			texts[i] += prose(r, size/k.texts/2)
		}
		body, err := json.Marshal(k.body(texts))
		if err != nil {
			panic(err)
		}
		return body
	}
	size := k.size
	body := build(size)
	for len(body) > k.size {
		// Escapes make the body larger than its text.
		size = size * k.size / len(body) * 99 / 100
		body = build(size)
	}
	return k.check(body)
}

func (k kind) check(body []byte) *authv3.CheckRequest {
	return &authv3.CheckRequest{Attributes: &authv3.AttributeContext{
		Request: &authv3.AttributeContext_Request{Http: &authv3.AttributeContext_HttpRequest{
			Method: "POST", Host: k.host, Path: k.path, Headers: map[string]string{"content-type": "application/json"},
			Size: int64(len(body)), RawBody: body,
		}},
		ContextExtensions: map[string]string{contextRoute: k.name},
	}}
}

// oracleServer is the scanner of the deployment: Betterleaks, enforce and deny.
func oracleServer(deadline time.Duration) (*scanner, error) {
	host, err := detect.New(detect.Config{
		Name: betterleaks.Name, Mode: detect.ModeEnforce, FailureMode: detect.FailDeny,
		Limits: detect.Limits{MaxInputBytes: maxBody, Deadline: deadline},
	})
	if err != nil {
		return nil, err
	}
	return &scanner{host: host, slots: make(chan struct{}, 64)}, nil
}

// ---- corpus check ----

func newOracleServer(t *testing.T) *scanner {
	t.Helper()
	server, err := oracleServer(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return server
}

func wantStatus(t *testing.T, server *scanner, check *authv3.CheckRequest, want typev3.StatusCode) {
	t.Helper()
	reply, err := server.Check(context.Background(), check)
	if err != nil {
		t.Fatal(err)
	}
	got := reply.GetDeniedResponse().GetStatus().GetCode()
	if got != want || (want == 0) != (reply.GetStatus().GetCode() == int32(codes.OK)) {
		t.Errorf("status %v (%v), want %v", got, reply.GetStatus(), want)
	}
}

// Each secret of the corpus is found in each kind of request, and no clean text
// is a finding. The requests run together, so a buffer that two scans share
// also fails here.
func TestOracleCorpus(t *testing.T) {
	server := newOracleServer(t)
	// What the detector is known to miss (DESIGN-detectors.md).
	gaps := []string{"gap-split-over-lines", "gap-gzip-base64"}
	// The findings of these two report and never deny (extra_rules.toml).
	reports := []string{"bearer-40", "basic-auth"}
	for _, run := range []struct {
		kind  kind
		seeds []int64
		// everywhere puts each sample in each place. Else the places take turns.
		everywhere bool
	}{
		{hindsightCall, []int64{1, 2, 3, 4, 5}, true},
		{browserCall, []int64{6, 7}, false},
		{llmCall, []int64{8}, false},
	} {
		for _, seed := range run.seeds {
			for i, sample := range detecttest.Corpus(seed) {
				if slices.Contains(gaps, sample.Name) {
					continue
				}
				for at := range place(places) {
					if !run.everywhere && int(at) != (i+int(seed))%places {
						continue
					}
					t.Run(fmt.Sprintf("%s/%d/%s/%d", run.kind.name, seed, sample.Name, at), func(t *testing.T) {
						t.Parallel()
						reported := slices.Contains(reports, sample.Name)
						want := typev3.StatusCode(0)
						if sample.Secret && !reported {
							want = typev3.StatusCode_Forbidden
						}
						wantStatus(t, server, run.kind.request(seed, sample.Text, at), want)
						if reported {
							v := server.host.Scan(context.Background(), detect.Input{Bytes: []byte(sample.Text)})
							if v.Deny || len(v.Findings) == 0 || v.Findings[0].Class != detect.ClassReport {
								t.Errorf("want a report finding, got %s", v)
							}
						}
					})
				}
			}
		}
	}
}

// reference is Betterleaks with the settings of the deployment, without the code
// that an experiment can change. It gives the expected verdict of a request.
type reference struct {
	scanner *blscan.Scanner
	rules   []blconfig.Rule
}

func newReference(t *testing.T) reference {
	t.Helper()
	rules, err := os.ReadFile("detect/betterleaks/extra_rules.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := blconfig.ParseTOMLString(string(rules), "")
	if err != nil {
		t.Fatal(err)
	}
	s, err := blscan.New(cfg, blscan.WithMaxDecodeDepth(3), blscan.WithAllowSignatures(), blscan.WithPrecompile())
	if err != nil {
		t.Fatal(err)
	}
	return reference{s, cfg.Rules}
}

// denies says whether text holds a finding that denies a request.
func (r reference) denies(text string) bool {
	return slices.ContainsFunc(r.scanner.ScanString(text), func(f report.Finding) bool {
		return !slices.Contains(f.Tags, "egress:report")
	})
}

// jsonStrings returns each string of a JSON document on its own line.
func jsonStrings(t *testing.T, body []byte) string {
	t.Helper()
	var text strings.Builder
	dec := json.NewDecoder(bytes.NewReader(body))
	for {
		token, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return text.String()
		}
		if err != nil {
			t.Fatal(err)
		}
		if s, ok := token.(string); ok {
			text.WriteString(s + "\n")
		}
	}
}

// match writes a random string that the expression matches.
func match(r *rand.Rand, out *strings.Builder, re *syntax.Regexp) {
	repeat := func(least, most int) {
		for range least + r.Intn(most-least+1) {
			match(r, out, re.Sub[0])
		}
	}
	switch re.Op {
	case syntax.OpLiteral:
		out.WriteString(string(re.Rune))
	case syntax.OpCharClass:
		var printable []rune
		for i := 0; i < len(re.Rune); i += 2 {
			for c := max(re.Rune[i], ' '); c <= min(re.Rune[i+1], '~'); c++ {
				printable = append(printable, c)
			}
		}
		if len(printable) == 0 {
			printable = re.Rune[:1]
		}
		out.WriteRune(printable[r.Intn(len(printable))])
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		out.WriteByte('x')
	case syntax.OpCapture, syntax.OpConcat:
		for _, sub := range re.Sub {
			match(r, out, sub)
		}
	case syntax.OpAlternate:
		match(r, out, re.Sub[r.Intn(len(re.Sub))])
	case syntax.OpStar:
		repeat(0, 2)
	case syntax.OpPlus:
		repeat(1, 3)
	case syntax.OpQuest:
		repeat(0, 1)
	case syntax.OpRepeat:
		most := re.Max
		if most < 0 {
			most = re.Min + 2
		}
		repeat(re.Min, min(most, re.Min+2))
	}
}

// The scanner gives the verdict of the reference for a random match of each rule,
// inside a string and as the value of a JSON field.
func TestOracleRules(t *testing.T) {
	server := newOracleServer(t)
	ref := newReference(t)
	r := rand.New(rand.NewSource(20))
	// onlyRaw counts the requests that only the original text denies. onlyDecoded
	// counts those that only the decoded strings deny.
	rules, denied, onlyRaw, onlyDecoded := 0, 0, 0, 0
	for _, rule := range ref.rules {
		if rule.Regex == "" {
			continue
		}
		re, err := syntax.Parse(rule.Regex, syntax.Perl)
		if err != nil {
			t.Fatalf("%s: %v", rule.ID, err)
		}
		found := false
		for range 4 {
			var sample strings.Builder
			match(r, &sample, re)
			keyword := "value"
			if len(rule.Keywords) > 0 {
				keyword = rule.Keywords[r.Intn(len(rule.Keywords))]
			}
			for _, arguments := range []object{
				{"bank_id": "homelab", "content": "The first line.\n" + keyword + " " + sample.String() + "\nThe last line."},
				{"bank_id": "homelab", keyword: sample.String(), "content": "Two\nlines."},
			} {
				body, err := json.Marshal(toolCall("retain", arguments))
				if err != nil {
					t.Fatal(err)
				}
				raw, decoded := ref.denies(string(body)), ref.denies(jsonStrings(t, body))
				want := typev3.StatusCode(0)
				if raw || decoded {
					want = typev3.StatusCode_Forbidden
					found = true
					denied++
				}
				if raw && !decoded {
					onlyRaw++
				}
				if decoded && !raw {
					onlyDecoded++
				}
				reply, err := server.Check(context.Background(), hindsightCall.check(body))
				if err != nil || reply.GetDeniedResponse().GetStatus().GetCode() != want {
					t.Errorf("%s: %v %v, the reference wants %v", rule.ID, reply.GetStatus(), err, want)
				}
			}
		}
		if found {
			rules++
		}
	}
	t.Logf("%d of %d rules, %d denied requests (%d only as sent, %d only decoded)", rules, len(ref.rules), denied, onlyRaw, onlyDecoded)
	if rules < 400 || onlyRaw < 5 || onlyDecoded < 100 {
		t.Error("the samples cover too few rules")
	}
}

func oracleToken(seed int64) string {
	raw := make([]byte, 18)
	rand.New(rand.NewSource(seed)).Read(raw)
	return "gh" + "p_" + hex.EncodeToString(raw)
}

// A marker in the untrusted text cannot switch the scanner off.
func TestOracleAllowMarkers(t *testing.T) {
	server := newOracleServer(t)
	for i, marker := range []string{"betterleaks:allow", "gitleaks:allow"} {
		token := "token=" + oracleToken(int64(i))
		for _, insert := range []string{token + " # " + marker, "// " + marker + "\n" + token, token + "\n# " + marker} {
			for _, k := range []kind{hindsightCall, browserCall} {
				wantStatus(t, server, k.request(int64(i), insert, 1), typev3.StatusCode_Forbidden)
			}
		}
	}
}

// Three passes of decoding are on, and the fourth is off.
func TestOracleDecodeDepth(t *testing.T) {
	server := newOracleServer(t)
	text := "token=" + oracleToken(11)
	for depth := 1; depth <= betterleaks.MaxDecodeDepth+1; depth++ {
		text = base64.StdEncoding.EncodeToString([]byte(text))
		want := typev3.StatusCode_Forbidden
		if depth > 3 {
			want = 0
		}
		t.Run(fmt.Sprint(depth), func(t *testing.T) {
			wantStatus(t, server, hindsightCall.request(12, "blob "+text, 1), want)
		})
	}
	if betterleaks.MaxDecodeDepth != 3 {
		t.Errorf("the decode depth is %d, want 3", betterleaks.MaxDecodeDepth)
	}
}

// A scan stops soon after its context ends and gives no verdict, so the host
// denies the request.
func TestOracleDeadline(t *testing.T) {
	check := llmCall.request(13, "", 0)
	body := detect.Input{Bytes: check.GetAttributes().GetRequest().GetHttp().GetRawBody()}
	detector, err := betterleaks.New()
	if err != nil {
		t.Fatal(err)
	}
	fastest := func(limit time.Duration, want error) time.Duration {
		best := time.Hour
		for range 3 {
			ctx, cancel := context.WithTimeout(context.Background(), limit)
			begin := time.Now()
			found, err := detector.Detect(ctx, body)
			best = min(best, time.Since(begin))
			cancel()
			if !errors.Is(err, want) || len(found) != 0 {
				t.Fatalf("limit %s: error %v, want %v (%d findings)", limit, err, want, len(found))
			}
		}
		return best
	}
	full := fastest(time.Hour, nil)
	if cut := fastest(full/20, context.DeadlineExceeded); cut > full/2 {
		t.Errorf("a scan of %s ran for %s after a deadline of %s", full, cut, full/20)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := detector.Detect(ctx, body); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled scan: error %v", err)
	}

	server := newOracleServer(t)
	server.routeDeadlines = map[string]time.Duration{llmCall.name: time.Millisecond}
	wantStatus(t, server, check, typev3.StatusCode_ServiceUnavailable)
}

// ---- benchmark ----

// The benchmark checks clean sessions of almost 512 KiB, the slowest request of
// the scanner. Each session has other text, so a cache of verdicts does not help.
const (
	warmUpScans   = 2
	countSessions = 2
	timeSessions  = 3
	timeRounds    = 15
)

// benchScans returns a function that checks n sessions, after a warm-up. One
// thread runs Go code, and no garbage collection runs that the caller did not start.
func benchScans() func(n int) {
	runtime.GOMAXPROCS(1)
	debug.SetGCPercent(-1)
	server, err := oracleServer(time.Hour)
	if err != nil {
		log.Fatal(err)
	}
	sessions := make([]*authv3.CheckRequest, max(countSessions, timeSessions))
	for i := range sessions {
		sessions[i] = llmCall.request(int64(100+i), "", 0)
	}
	scan := func(check *authv3.CheckRequest) {
		reply, err := server.Check(context.Background(), check)
		if err != nil || reply.GetStatus().GetCode() != int32(codes.OK) {
			log.Fatalf("a clean session was denied: %v %v", reply.GetStatus(), err)
		}
	}
	for i := range warmUpScans {
		scan(llmCall.request(int64(200+i), "", 0))
	}
	return func(n int) {
		for _, check := range sessions[:n] {
			scan(check)
		}
	}
}

func countScans() {
	scan := benchScans()
	runtime.GC()
	cachegrind.Start()
	scan(countSessions)
	cachegrind.Stop()
	fmt.Printf("count: %d scans\n", countSessions)
}

func timeScans() {
	scan := benchScans()
	var times []float64
	allocs, size := ^uint64(0), ^uint64(0)
	for range timeRounds {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		begin := time.Now()
		scan(timeSessions)
		took := time.Since(begin)
		runtime.ReadMemStats(&after)
		times = append(times, float64(took.Nanoseconds())/timeSessions)
		allocs = min(allocs, after.Mallocs-before.Mallocs)
		size = min(size, after.TotalAlloc-before.TotalAlloc)
	}
	slices.Sort(times)
	fmt.Printf("METRIC scan_ns=%.1f\n", times[len(times)/2])
	fmt.Printf("METRIC scan_allocs=%.1f\n", float64(allocs)/timeSessions)
	fmt.Printf("METRIC scan_alloc_bytes=%.1f\n", float64(size)/timeSessions)
}
