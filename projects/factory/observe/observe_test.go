package observe

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha512"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
)

func TestRedactSecretShapes(t *testing.T) {
	secrets := []string{
		"eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJhY3RvciJ9.c2lnbmF0dXJlLXZhbHVl",
		"Authorization: Bearer abcDEF123456789xyz",
		"ghp_" + strings.Repeat("A1b2", 9),
		"github_pat_" + strings.Repeat("Ab1_", 10),
		"sk-ant-api03-" + strings.Repeat("xY9", 10),
		"AKIA" + "IOSFODNN7EXAMPLE",
		"-----BEGIN RSA " + "PRIVATE KEY-----\nMIIEowIBAAKCAQEA\n-----END RSA " + "PRIVATE KEY-----",
		"-----BEGIN " + "PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASC",
		// Split so that Semgrep Secrets does not report the fake password.
		"postgres://user:" + "hunter2pass@factory-db:5432/x",
		"password=correct-horse-battery",
		`"api_key": "k3y-value-here"`,
		"xoxb-123456789012-abcdefghij",
		"token " + "Zx8Qp2Lm7Rt4Vb9Nc1Kd6Hs3Jf5Gw0Ye",
	}
	for _, s := range secrets {
		got := Redact("before " + s + " after")
		if !strings.Contains(got, Redacted) {
			t.Errorf("Redact(%q) = %q, want a redaction", s, got)
		}
		for _, part := range []string{"hunter2pass", "correct-horse", "k3y-value", "MIIE", "A1b2A1b2", "xY9xY9", "IOSFODNN7"} {
			if strings.Contains(s, part) && strings.Contains(got, part) {
				t.Errorf("Redact(%q) = %q, still holds %q", s, got, part)
			}
		}
	}
	// Digests, commit SHAs, UUIDs, names, counts and paths stay.
	plain := []string{
		"image ghcr.io/jomcgi/homelab/projects/factory/connector@sha256:" + strings.Repeat("0a1b2c3d", 8),
		"revision 8ef6486320a1b2c3d4e5f60718293a4b5c6d7e8f",
		"uid 3ebed5f6-4906-481a-ae04-3bfa7624cad1",
		"input_tokens=1234 output_tokens=56",
		"pod discord-bridge-7c9d8f6b5-x2k4p restarted",
		"/var/run/secrets/kubernetes.io/serviceaccount/token",
		"token_refresh=true",
		"projects/factory/discord/cmd/bosun-history/main.go",
		"failed to set cookie: invalid domain example.com",
		"--password-stdin given; reading from stdin",
		"GET http://argocd-server:8080/api/v1/applications@latest",
		`{"key":"HOME-1","input_tokens":"1234"}`,
		"run --max-tokens 4096 --token true",
		`output "token=" does not contain "expected"`,
		`msg='bad token:' err='no such key'`,
		`{"body":"\"bad token:\" and \"more\""}`,
		"github_token=set gitlab_token=unset",
		// An error text behind the name of a flag, or behind a quote that closes.
		"error: --token not set",
		"error: --password cannot be empty",
		"error: the --token flag must be set",
		`error: --token "" is empty`,
		"set --token or --secret and --credentials ",
		"--token is unset; --token can expire; --token must not",
		`strings.Contains(out, "token=") = false, want true`,
		`got "token=", want "token=": no match in "token="; stop`,
		`{"errors":["invalid token:"]} (HTTP 401) after 3 attempts`,
	}
	for _, s := range plain {
		if got := Redact(s); got != s {
			t.Errorf("Redact(%q) = %q, want it unchanged", s, got)
		}
	}
}

// Fake values are split or repeated, so that no secret scanner reports them.
func TestRedactHidesOnlyTheValue(t *testing.T) {
	x := strings.Repeat("x", 24)
	cases := map[string]string{
		// Values that hold spaces or quotes.
		`password="correct horse battery" user=joe`:                                 `password="` + Redacted + `" user=joe`,
		`password='correct horse battery' user=joe`:                                 `password='` + Redacted + `' user=joe`,
		`{"password":"pa\"ss tail","user":"joe"}`:                                   `{"password":"` + Redacted + `","user":"joe"}`,
		`{"body":"{\"password\":\"pa\\\"ss tail\",\"user\":\"joe\"}","status":401}`: `{"body":"{\"password\":\"` + Redacted + `\",\"user\":\"joe\"}","status":401}`,
		`"{\\\"password\\\":\\\"battery\\\"}"`:                                      `"{\\\"password\\\":\\\"` + Redacted + `"`,
		`{"Authorization":["Digest ab cd"],"Accept":["*/*"]}`:                       `{"Authorization":["` + Redacted + `"],"Accept":["*/*"]}`,
		`{'Authorization': ['Digest ab cd']}`:                                       `{'Authorization': ['` + Redacted + `']}`,
		`"{\"tokens\":[\"battery\"]}"`:                                              `"{\"tokens\":[\"` + Redacted + `\"]}"`,
		"ALTER ROLE app PASSWORD 'it''s quoted' VALID UNTIL 'infinity'":             "ALTER ROLE app PASSWORD '" + Redacted + "' VALID UNTIL 'infinity'",
		// URLs without a user, or with @ in the password.
		"redis://:" + "battery@cache:6379/0":           "redis://:" + Redacted + "@cache:6379/0",
		"postgres://app:" + "bat@tery@db:5432/app?a=b": "postgres://app:" + Redacted + "@db:5432/app?a=b",
		// Flags.
		"psql --password battery -h db":        "psql --password " + Redacted + " -h db",
		"psql --password  a,b;c -h db":         "psql --password  " + Redacted + " -h db",
		`"psql --password \"battery\" -h db"`:  `"psql --password ` + Redacted + ` -h db"`,
		`run --db-token="two words" -v`:        "run --db-token=" + Redacted + " -v",
		"run --signing-key 'two words' -v":     "run --signing-key " + Redacted + " -v",
		"Set-Cookie: id=a3fWa; Path=/":         "Set-Cookie: " + Redacted,
		"run --my-db-token battery":            "run --my-db-token " + Redacted,
		"run --credentials orbit":              "run --credentials " + Redacted,
		`{"Cookie":["id=a3; b=c"],"Host":"h"}`: `{"Cookie":["` + Redacted + `"],"Host":"h"}`,
		`Cookie: a="b"; session=battery`:       "Cookie: " + Redacted,
		`"Cookie: a=b; c=\"d\"; id=battery"`:   `"Cookie: ` + Redacted + `"`,
		`{"Cookie":"a=","Host":"h"}`:           `{"Cookie":"` + Redacted + `","Host":"h"}`,
		`"{\"Cookie\":\"id=a3\"}"`:             `"{\"Cookie\":\"` + Redacted + `"}"`,
		"map[Cookie:[id=a3] Status:[500 bad]]": "map[Cookie:[" + Redacted + "] Status:[500 bad]]",
		"Cookie: id=a3; token=battery; b=c":    "Cookie: " + Redacted,
		// Authorization schemes.
		"Basic dXNlcjpwYXNz": "Basic " + Redacted,
		"header map[Authorization:[Bot " + x + "] Accept:[*/*]]": "header map[Authorization:" + Redacted + " " + Redacted + "] Accept:[*/*]]",
		"authorization: Token " + x + " sent":                    "authorization: " + Redacted + " " + Redacted + " sent",
		"authorization: digest " + x[:16] + " sent":              "authorization: " + Redacted + " " + Redacted + " sent",
		"authorization: digest " + x[:15] + " sent":              "authorization: " + Redacted + " " + x[:15] + " sent",
		// A count is no secret, but a password can be digits only.
		"password=20481024 max_tokens=20481024": "password=" + Redacted + " max_tokens=20481024",
		"PGPASSWORD:     20481024":              "PGPASSWORD:     " + Redacted,
		// (?i) also matches the long s.
		"paſſword=battery": "paſſword=" + Redacted,
		// A value can hold the next name.
		`msg="refresh token:" password="battery"`:  `msg="refresh token:" password="` + Redacted + `"`,
		`"bad credentials: password=\"battery\""`:  `"bad credentials: ` + Redacted + `"` + Redacted + `\""`,
		`credentials: password=["battery"]`:        "credentials: " + Redacted + `"` + Redacted + `"]`,
		"migrate --password = battery":             "migrate --password = " + Redacted,
		`{"token":"battery[cut] password="staple"`: `{"token":"` + Redacted + `"` + Redacted + `"`,
		"db://app:" + "bat@h?token=tery@staple":    "db://app:" + Redacted,
		"signing_key = secret = battery":           "signing_key = " + Redacted + " = " + Redacted,
		"run --token --password battery":           "run --token " + Redacted + " " + Redacted,
		"token=secret=battery ok":                  "token=" + Redacted + " ok",
	}
	// Formats with a known prefix.
	cases["ghp_"+x] = Redacted
	for _, prefix := range []string{
		"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "glpat-", "sk-", "xoxb-",
		"hcaik_", "hcxic_", "hcalk_", "hcxmk_",
	} {
		cases["use "+prefix+x+" now"] = "use " + Redacted + " now"
	}
	cases["use ASIA"+strings.Repeat("X", 16)+" now"] = "use " + Redacted + " now"
	cases["use AIza"+strings.Repeat("x", 35)+" now"] = "use " + Redacted + " now"
	// Names of a secret.
	for _, name := range []string{
		"password", "passwd", "passphrase", "AUTHENTIK_SECRET_KEY", "client_secret", "tokens", "credentials",
		"Authorization", "X-Honeycomb-Team", "api_key", "x-api-key", "apikey", "accessKey", "access_key",
		"privateKey", "signingKey", "signing_key", "encryptionKey", "encryption-key",
	} {
		cases[name+"=ab-cd-ef ok"] = name + "=" + Redacted + " ok"
	}
	for in, want := range cases {
		got := Redact(in)
		if got != want {
			t.Errorf("Redact(%q)\n got %q\nwant %q", in, got, want)
		}
		if again := Redact(got); again != got {
			t.Errorf("Redact(%q) = %q, want no change the second time", got, again)
		}
	}
}

func TestRedactValueSecretKeys(t *testing.T) {
	v := RedactValue(map[string]any{
		"clientSecret": "plain-looking",
		"accessKey":    "plain-looking",
		"nested":       []any{map[string]any{"msg": "Bearer abcdefghijklmnop"}},
		"count":        3.0,
	}).(map[string]any)
	if v["clientSecret"] != Redacted || v["accessKey"] != Redacted {
		t.Errorf("clientSecret = %v, accessKey = %v", v["clientSecret"], v["accessKey"])
	}
	msg := v["nested"].([]any)[0].(map[string]any)["msg"]
	if msg != "Bearer "+Redacted {
		t.Errorf("msg = %v", msg)
	}
	if v["count"] != 3.0 {
		t.Errorf("count = %v", v["count"])
	}
}

func TestKindsNeverIncludeSecrets(t *testing.T) {
	if len(Kinds) != len(KindNames) {
		t.Fatalf("Kinds has %d entries, KindNames %d", len(Kinds), len(KindNames))
	}
	for _, name := range KindNames {
		if _, ok := Kinds[name]; !ok {
			t.Errorf("KindNames lists %s, Kinds does not", name)
		}
	}
	for name, k := range Kinds {
		if k.Group == "api.kagent.dev" {
			t.Errorf("kind %s still reads retired api.kagent.dev", name)
		}
		for _, bad := range []string{"secrets", "configmaps", "serviceaccounts", "tokenreviews"} {
			if k.Resource == bad || name == bad {
				t.Errorf("kind %s reads %s", name, bad)
			}
		}
	}
	if wp, ok := Kinds["workerpools"]; !ok || wp.Group != "ate.dev" || wp.Version != "v1" || wp.Resource != "workerpools" {
		t.Errorf("workerpools kind = %+v, want ate.dev/v1 workerpools", wp)
	}
	if _, ok := Kinds["agents"]; ok {
		t.Error("retired kagent kind 'agents' is still allowlisted")
	}
}

func TestSanitizeStripsEnvAndAnnotations(t *testing.T) {
	var obj map[string]any
	_ = json.Unmarshal([]byte(`{
	  "metadata": {"name": "x", "managedFields": [{"manager": "kubectl"}],
	    "annotations": {"kubectl.kubernetes.io/last-applied-configuration": "{\"token\":\"t\"}",
	      "argocd.argoproj.io/sync-wave": "-1", "example.com/token": "abc"}},
	  "spec": {"template": {"spec": {"containers": [{"name": "c", "image": "i",
	    "env": [{"name": "A", "value": "literal-secret"}, {"name": "B", "valueFrom": {"secretKeyRef": {"name": "s", "key": "k"}}}],
	    "envFrom": [{"secretRef": {"name": "all"}}]}]}},
	    "source": {"helm": {"values": "password: x", "valuesObject": {"a": 1}, "releaseName": "r"}}}
	}`), &obj)
	out := Sanitize(obj).(map[string]any)
	b, _ := json.Marshal(out)
	s := string(b)
	for _, gone := range []string{"literal-secret", "envFrom", "managedFields", "last-applied", "example.com/token", "valuesObject", "password: x"} {
		if strings.Contains(s, gone) {
			t.Errorf("sanitized object still holds %q: %s", gone, s)
		}
	}
	for _, kept := range []string{`"name":"A"`, `"secretKeyRef"`, `"argocd.argoproj.io/sync-wave":"-1"`, `"releaseName":"r"`, `"image":"i"`} {
		if !strings.Contains(s, kept) {
			t.Errorf("sanitized object lost %q: %s", kept, s)
		}
	}
}

// fakeAPI serves canned API answers by path and records requests.
type fakeAPI struct {
	routes map[string]string
	paths  []string
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.paths = append(f.paths, r.URL.Path+"?"+r.URL.RawQuery)
	body, ok := f.routes[r.URL.Path]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"not found"}`)
		return
	}
	_, _ = io.WriteString(w, body)
}

func newReader(t *testing.T, routes map[string]string) (*Reader, *fakeAPI) {
	t.Helper()
	api := &fakeAPI{routes: routes}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	return &Reader{
		Kube:       &Kube{Host: srv.URL, Client: srv.Client()},
		Prom:       &Prom{URL: srv.URL, Client: srv.Client()},
		Namespaces: NewNamespaces([]string{"factory", "argocd", "kargo-demo"}),
		ArgoCDNS:   "argocd",
	}, api
}

func TestNamespaceAllowlist(t *testing.T) {
	r, api := newReader(t, nil)
	ctx := context.Background()
	var pe *ParamError
	if _, err := r.K8sGet(ctx, GetArgs{Kind: "pods", Namespace: "kube-system"}); !errors.As(err, &pe) || pe.Param != "namespace" {
		t.Errorf("k8s_get kube-system: %v", err)
	}
	if _, err := r.K8sGet(ctx, GetArgs{Kind: "secrets", Namespace: "factory"}); !errors.As(err, &pe) || pe.Param != "kind" {
		t.Errorf("k8s_get secrets: %v", err)
	}
	if _, err := r.K8sGet(ctx, GetArgs{Kind: "pods"}); !errors.As(err, &pe) || pe.Param != "namespace" {
		t.Errorf("k8s_get without namespace: %v", err)
	}
	if _, err := r.K8sGet(ctx, GetArgs{Kind: "nodes", Namespace: "factory"}); !errors.As(err, &pe) {
		t.Errorf("k8s_get nodes in a namespace: %v", err)
	}
	if _, err := r.Logs(ctx, LogsArgs{Namespace: "kube-system", Pod: "x"}); !errors.As(err, &pe) || pe.Param != "namespace" {
		t.Errorf("logs kube-system: %v", err)
	}
	if _, err := r.K8sGet(ctx, GetArgs{Kind: "pods", Namespace: "factory", Name: "../secrets/x"}); !errors.As(err, &pe) || pe.Param != "name" {
		t.Errorf("k8s_get path name: %v", err)
	}
	if _, err := r.Logs(ctx, LogsArgs{Namespace: "factory", Selector: "a=b&watch=1"}); !errors.As(err, &pe) {
		t.Errorf("logs selector injection: %v", err)
	}
	if len(api.paths) != 0 {
		t.Errorf("refused calls reached the API: %v", api.paths)
	}
}

func TestK8sGetListAndObject(t *testing.T) {
	r, api := newReader(t, map[string]string{
		"/api/v1/namespaces/factory/pods": `{"metadata":{},"items":[
		  {"metadata":{"name":"a","namespace":"factory"},"spec":{"nodeName":"worker-a"},
		   "status":{"phase":"Running","containerStatuses":[{"name":"c","ready":false,"restartCount":4,
		     "state":{"waiting":{"reason":"CrashLoopBackOff"}}}]}}]}`,
		"/apis/apps/v1/namespaces/factory/deployments/connector": `{"metadata":{"name":"connector",
		  "annotations":{"kubectl.kubernetes.io/last-applied-configuration":"{}"}},
		  "spec":{"template":{"spec":{"containers":[{"name":"c","env":[{"name":"T","value":"ghp_` + strings.Repeat("x", 36) + `"}]}]}}}}`,
	})
	ctx := context.Background()
	list, err := r.K8sGet(ctx, GetArgs{Kind: "pods", Namespace: "factory", Selector: "app.kubernetes.io/name=x"})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || list.Items[0]["ready"] != "0/1" || list.Items[0]["restarts"] != 4.0 {
		t.Errorf("pod summary = %v", list.Items)
	}
	if !strings.Contains(api.paths[0], "labelSelector=app.kubernetes.io%2Fname%3Dx") {
		t.Errorf("list query = %s", api.paths[0])
	}
	obj, err := r.K8sGet(ctx, GetArgs{Kind: "deployments", Namespace: "factory", Name: "connector"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(obj)
	if strings.Contains(string(b), "ghp_") || strings.Contains(string(b), "last-applied") {
		t.Errorf("object = %s", b)
	}
}

func TestLogsGrepTailAndRedact(t *testing.T) {
	r, api := newReader(t, map[string]string{
		"/api/v1/namespaces/factory/pods/p/log": "t1 turn ok\nt2 ERROR turn failed Bearer abcdefghijklmnopqrst\nt3 turn ok\nt4 error again\n",
	})
	out, err := r.Logs(context.Background(), LogsArgs{Namespace: "factory", Pod: "p", Grep: "error", Tail: 1, Since: "2h"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Pods) != 1 || len(out.Pods[0].Lines) != 1 || out.Pods[0].Lines[0] != "t4 error again" || !out.Pods[0].Truncated {
		t.Errorf("logs = %+v", out)
	}
	if !strings.Contains(api.paths[0], "sinceSeconds=7200") || !strings.Contains(api.paths[0], "tailLines=5000") {
		t.Errorf("log query = %s", api.paths[0])
	}
	out, err = r.Logs(context.Background(), LogsArgs{Namespace: "factory", Pod: "p", Grep: "failed", Previous: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(api.paths[0], "previous=") || !strings.Contains(api.paths[1], "previous=true") {
		t.Errorf("log queries = %q", api.paths)
	}
	if got := out.Pods[0].Lines[0]; strings.Contains(got, "abcdefghij") {
		t.Errorf("line not redacted: %q", got)
	}
	if !strings.Contains(out.Note, "untrusted") {
		t.Errorf("note = %q", out.Note)
	}
	var pe *ParamError
	if _, err := r.Logs(context.Background(), LogsArgs{Namespace: "factory", Pod: "p", Since: "48h"}); !errors.As(err, &pe) {
		t.Errorf("since 48h: %v", err)
	}
}

// logReader serves a pod log as the kubelet does: the newest tailLines records,
// and of those at most limitBytes from the oldest one. Line i is from second i.
// A line over 16 KiB has several records.
func logReader(t *testing.T, lines []string) *Reader {
	t.Helper()
	type record struct{ at, text string }
	var records []record
	for i, l := range lines {
		at := logLine(i, "")
		for l += "\n"; len(l) > 16<<10; l = l[16<<10:] {
			records = append(records, record{at, l[:16<<10]})
		}
		records = append(records, record{at, l})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tail, _ := strconv.Atoi(r.URL.Query().Get("tailLines"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limitBytes"))
		var body strings.Builder
		newLine := true
		for _, rec := range records[max(0, len(records)-tail):] {
			if newLine {
				body.WriteString(rec.at)
			}
			body.WriteString(rec.text)
			newLine = strings.HasSuffix(rec.text, "\n")
		}
		_, _ = io.WriteString(w, body.String()[:min(body.Len(), limit)])
	}))
	t.Cleanup(srv.Close)
	return &Reader{Kube: &Kube{Host: srv.URL, Client: srv.Client()}, Namespaces: NewNamespaces([]string{"factory"})}
}

// logLine is line i of a log, one per second.
func logLine(i int, text string) string {
	return time.Unix(int64(i), 0).UTC().Format(time.RFC3339) + " " + text
}

func TestLogsSayWhatTheyRead(t *testing.T) {
	const panics = "PANIC lost the lease"
	ok := func(n int) []string { return slices.Repeat([]string{"ok"}, n) }
	long, huge := strings.Repeat("a b ", 2560), strings.Repeat("z", 5<<20)
	for _, tc := range []struct {
		name string
		log  []string
		grep string
		tail int
		// The first line of the answer, the number of its lines, and whether
		// older lines are missing. With grep, the time of the first line read.
		first     int
		lines     int
		truncated bool
		from      int
	}{
		{name: "all lines", log: ok(5), tail: 5, lines: 5},
		{name: "the newest lines", log: ok(9), tail: 5, first: 4, lines: 5},
		{name: "a search of all lines", log: append([]string{panics}, ok(grepLines-1)...), grep: "panic", lines: 1},
		{name: "a search of the newest lines", log: append([]string{panics}, ok(grepLines)...), grep: "panic", from: 1},
		// 500 lines of 10 KiB are over the limit of one read.
		{name: "long lines", log: slices.Repeat([]string{long}, 600), tail: 500, first: 350, lines: 250, truncated: true},
		{name: "a search of long lines", log: append(slices.Repeat([]string{long}, 600), panics), grep: "panic", first: 600, lines: 1, from: 601 - grepLines/16},
		// The huge line has 321 records. The second read has the last 50 of them.
		{name: "short lines after a huge one", log: append([]string{huge}, ok(200)...), tail: 500, lines: 201, truncated: true},
		{name: "a search of short lines after a huge one", log: append(append([]string{huge}, ok(4000)...), panics), grep: "panic", first: 4001, lines: 1, from: 4002 - grepLines/2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := logReader(t, tc.log)
			r.MaxResponse = 16 << 20
			out, err := r.Logs(t.Context(), LogsArgs{Namespace: "factory", Pod: "p", Tail: tc.tail, Grep: tc.grep})
			if err != nil {
				t.Fatal(err)
			}
			got := out.Pods[0]
			if len(got.Lines) != tc.lines || got.Truncated != tc.truncated {
				t.Fatalf("%d lines, truncated %v", len(got.Lines), got.Truncated)
			}
			if tc.lines > 0 && !strings.HasPrefix(got.Lines[0], logLine(tc.first, tc.log[tc.first])[:22]) {
				t.Errorf("the first line is %.40q, want line %d", got.Lines[0], tc.first)
			}
			from := ""
			if tc.grep != "" {
				from = strings.TrimSpace(logLine(tc.from, ""))
			}
			if got.SearchedFrom != from {
				t.Errorf("searched from %q, want %q", got.SearchedFrom, from)
			}
		})
	}
	out, err := logReader(t, nil).Logs(t.Context(), LogsArgs{Namespace: "factory", Pod: "p", Grep: "panic"})
	if err != nil || len(out.Pods[0].Lines) != 0 || out.Pods[0].SearchedFrom != "" {
		t.Errorf("a search of an empty log = %+v, %v", out, err)
	}
	r, _ := newReader(t, map[string]string{"/api/v1/namespaces/factory/pods/p/log": "unable to retrieve container logs"})
	out, err = r.Logs(t.Context(), LogsArgs{Namespace: "factory", Pod: "p", Grep: "unable"})
	if err != nil || len(out.Pods[0].Lines) != 1 || out.Pods[0].SearchedFrom != "" {
		t.Errorf("a search of an error of the kubelet = %+v, %v", out, err)
	}
}

// answer calls a tool as an agent does. The structured form is nil when the
// answer was too long and lost its end.
func answer(t *testing.T, r *Reader, tool, args string) (string, map[string]any) {
	t.Helper()
	h := &Handler{Reader: r, Verifier: fakeVerifier{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	_, out := call(t, h, "Bearer x", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`","arguments":`+args+`}}`)
	res := out["result"].(map[string]any)
	structured, _ := res["structuredContent"].(map[string]any)
	return res["content"].([]any)[0].(map[string]any)["text"].(string), structured
}

// JSON log lines grow when they are quoted in the answer, so a budget of plain
// bytes lost the newest lines.
func TestLogsAnswerKeepsTheNewestLines(t *testing.T) {
	line := func(pod string, i int) string {
		return logLine(i, `{"level":"INFO","pod":"`+pod+`","n":"`+strconv.Itoa(i)+`","result":"ok","took":"1ms"}`)
	}
	routes := map[string]string{"/api/v1/namespaces/factory/pods": `{"items":[{"metadata":{"name":"a"}},{"metadata":{"name":"b"}},{"metadata":{"name":"c"}}]}`}
	for _, pod := range []string{"a", "b"} {
		var log strings.Builder
		for i := range MaxLogLines {
			log.WriteString(line(pod, i) + "\n")
		}
		routes["/api/v1/namespaces/factory/pods/"+pod+"/log"] = log.String()
	}
	r, _ := newReader(t, routes)
	text, got := answer(t, r, "logs", `{"namespace":"factory","selector":"app=x","tail":500}`)
	if got == nil || len(text) > DefaultMaxResponse || len(text) < DefaultMaxResponse*6/10 {
		t.Fatalf("answer of %d bytes, structured %v", len(text), got != nil)
	}
	for i, pod := range []string{"a", "b"} {
		p := got["pods"].([]any)[i].(map[string]any)
		lines := p["lines"].([]any)
		if lines[len(lines)-1] != line(pod, MaxLogLines-1) || p["truncated"] != true {
			t.Errorf("pod %s: newest line %q, truncated %v", pod, lines[len(lines)-1], p["truncated"])
		}
	}
	if c := got["pods"].([]any)[2].(map[string]any); c["error"] == nil || c["truncated"] != nil {
		t.Errorf("pod without a log = %v", c)
	}
}

// Whatever the size of the answer, render does not have to cut it.
func TestLogsFitAnswerOfAnySize(t *testing.T) {
	// The line cut left a part of a marker, and render writes a whole one.
	line := strings.Repeat(".", 100) + " password=" + Redacted[:3] + "…"
	uncut := func(l LogsResult, size int) bool {
		_, structured := (&Handler{Reader: &Reader{MaxResponse: size}}).render(l)
		return structured != nil
	}
	for size := 400; size < 1400; size++ {
		for pods := 1; pods <= maxLogPods; pods++ {
			var out LogsResult
			for range pods {
				out.Pods = append(out.Pods, PodLogs{Pod: "a", Lines: slices.Repeat([]string{line}, 20)})
			}
			out.fit(size)
			if !out.Pods[0].Truncated || !uncut(out, size) {
				t.Fatalf("%d pods do not fit in %d bytes: %+v", pods, size, out)
			}
			for i := range out.Pods {
				out.Pods[i].Lines = append(out.Pods[i].Lines, line)
			}
			if uncut(out, size-10) {
				t.Fatalf("%d pods leave room for more lines in %d bytes", pods, size)
			}
		}
	}
}

func TestLogsRedactBeforeSelection(t *testing.T) {
	prefix := strings.Repeat(".", maxLogLine-6)
	for _, tc := range []struct {
		name, raw, grep string
		want            []string
	}{
		{"empty field", "2026-12-01T12:00:00Z password=\n2026-12-01T12:00:01Z ready", "ready", []string{"2026-12-01T12:00:01Z ready"}},
		{"hidden marker", "retry password=synthetic-marker", "marker", nil},
		{"adjacent word", "retry password=synthetic-marker", "RETRY", []string{"retry password=" + Redacted}},
		{"multiline key", "before\n-----BEGIN " + "PRIVATE KEY-----\nsynthetic-body\n-----END " + "PRIVATE KEY-----\nafter", "", []string{"before", Redacted, "after"}},
		{"clipped token", prefix + "ghp_" + strings.Repeat("x", 24), "", []string{prefix + Redacted[:6] + "…"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := newReader(t, map[string]string{"/api/v1/namespaces/factory/pods/p/log": tc.raw})
			out, err := r.Logs(context.Background(), LogsArgs{Namespace: "factory", Pod: "p", Grep: tc.grep})
			if err != nil {
				t.Fatal(err)
			}
			if got := out.Pods[0].Lines; !slices.Equal(got, tc.want) {
				t.Errorf("lines = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMetricsRangeBoundsPoints(t *testing.T) {
	r, api := newReader(t, map[string]string{
		"/api/v1/query_range": `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"job":"x"},"values":[[1,"1"],[2,"2"]]}]}}`,
		"/api/v1/query":       `{"status":"error","errorType":"bad_data","error":"parse error"}`,
	})
	now := time.Unix(1_000_000, 0)
	out, err := r.Metrics(context.Background(), MetricsArgs{Query: "up", Range: "2h", Step: "1s"}, now)
	if err != nil {
		t.Fatal(err)
	}
	// 2h over at most 120 points is a 60 s step.
	if out.Step != "1m0s" || len(out.Series) != 1 || !strings.Contains(api.paths[0], "step=60") {
		t.Errorf("out = %+v, query = %s", out, api.paths[0])
	}
	var qe *QueryError
	if _, err := r.Metrics(context.Background(), MetricsArgs{Query: "up{"}, now); !errors.As(err, &qe) {
		t.Errorf("bad query: %v", err)
	}
	var pe *ParamError
	if _, err := r.Metrics(context.Background(), MetricsArgs{Query: "up", Range: "30d"}, now); !errors.As(err, &pe) {
		t.Errorf("30d range: %v", err)
	}
}

func TestMetricsBoundsSeries(t *testing.T) {
	labels := map[string]string{"pod": "a"}
	for _, tc := range []struct {
		rng, path, resultType, series string
		want                          Series
		hidden                        string
	}{
		// Without range the answer counts every series, and decodes only those it shows.
		{"", "/api/v1/query", "vector", `{"metric":{"pod":"a"},"value":[1,"2"]}`, Series{Labels: labels, Value: "2"}, `,7,7`},
		{"1h", "/api/v1/query_range", "matrix", `{"metric":{"pod":"a"},"values":[[1,"2"]]}`, Series{Labels: labels, Points: [][2]any{{1.0, "2"}}}, `,{}`},
	} {
		shown := strings.Repeat(","+tc.series, MaxSeries)[1:]
		for _, hidden := range []string{"", tc.hidden} {
			r, api := newReader(t, map[string]string{
				tc.path: `{"status":"success","data":{"resultType":"` + tc.resultType + `","result":[` + shown + hidden + `]}}`,
			})
			out, err := r.Metrics(t.Context(), MetricsArgs{Query: "up", Range: tc.rng}, time.Now())
			if err != nil {
				t.Errorf("%s: %v", tc.path, err)
				continue
			}
			if len(out.Series) != 50 || !reflect.DeepEqual(out.Series[49], tc.want) {
				t.Errorf("%s: %d series: %+v", tc.path, len(out.Series), out.Series)
			}
			if more := strings.Count(hidden, ","); out.Count != 50+more || out.Truncated != (more > 0) {
				t.Errorf("%s with %d more: count %d, truncated %v", tc.path, more, out.Count, out.Truncated)
			}
			if limited := strings.Contains(api.paths[0], "limit=51&"); limited != (tc.rng != "") {
				t.Errorf("query %s", api.paths[0])
			}
		}
	}
}

func TestMetricsRefusesARangeSelector(t *testing.T) {
	r, _ := newReader(t, map[string]string{
		"/api/v1/query": `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{},"values":[[1,"1"]]}]}}`,
	})
	var pe *ParamError
	if out, err := r.Metrics(t.Context(), MetricsArgs{Query: "up[5m]"}, time.Now()); !errors.As(err, &pe) || pe.Param != "query" {
		t.Errorf("%+v, %v", out, err)
	}
}

func TestRolloutWithKargoStage(t *testing.T) {
	r, _ := newReader(t, map[string]string{
		"/apis/argoproj.io/v1alpha1/namespaces/argocd/applications/demo": `{
		  "metadata":{"name":"demo","annotations":{"kargo.akuity.io/authorized-stage":"kargo-demo:prod"}},
		  "spec":{"source":{"repoURL":"ghcr.io/x","chart":"demo","targetRevision":"1.2.3","helm":{"values":"x"}}},
		  "status":{"sync":{"status":"OutOfSync","revision":"1.2.3"},"health":{"status":"Degraded"},
		    "operationState":{"phase":"Failed","message":"one or more objects failed"},
		    "resources":[{"kind":"Deployment","name":"ok","status":"Synced","health":{"status":"Healthy"}},
		      {"kind":"Deployment","name":"bad","status":"Synced","health":{"status":"Degraded","message":"crash"}}]}}`,
		"/apis/kargo.akuity.io/v1alpha1/namespaces/kargo-demo/stages/prod": `{"status":{"health":{"status":"Healthy"},
		  "freightHistory":[{"items":{"Warehouse/w":{"name":"f1"}}}],"lastPromotion":{"name":"p1","status":{"phase":"Succeeded"}}}}`,
		"/apis/kargo.akuity.io/v1alpha1/namespaces/kargo-demo/freights/f1": `{"alias":"calm-fox","origin":{"name":"w"},
		  "images":[{"repoURL":"ghcr.io/x","tag":"1"}],"status":{"verifiedIn":{"prod":{}}}}`,
	})
	out, err := r.Rollout(context.Background(), RolloutArgs{App: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if out.App["sync"] != "OutOfSync" || out.App["health"] != "Degraded" || out.App["resources"] != 2 {
		t.Errorf("app = %v", out.App)
	}
	if bad := out.App["notReady"].([]map[string]any); len(bad) != 1 || bad[0]["name"] != "bad" {
		t.Errorf("notReady = %v", out.App["notReady"])
	}
	f, _ := out.Kargo["freight"].(map[string]any)
	if out.Kargo["health"] != "Healthy" || f["alias"] != "calm-fox" {
		t.Errorf("kargo = %v", out.Kargo)
	}
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), `"values"`) {
		t.Errorf("rollout carries Helm values: %s", b)
	}
	var pe *ParamError
	if _, err := r.Rollout(context.Background(), RolloutArgs{App: "missing"}); !errors.As(err, &pe) {
		t.Errorf("missing app: %v", err)
	}
}

type fakeVerifier struct {
	actor    string
	err      error
	atespace string
}

func (f fakeVerifier) Verify(context.Context, string) (actorjwt.Identity, error) {
	return actorjwt.Identity{Subject: "actor", ActorName: f.actor, Atespace: f.atespace}, f.err
}

func call(t *testing.T, h *Handler, auth, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestHandlerAuthAndTools(t *testing.T) {
	r, _ := newReader(t, map[string]string{
		"/api/v1/alerts": `{"status":"success","data":{"alerts":[{"labels":{"alertname":"Down","job":"x"},"state":"firing",
		  "annotations":{"summary":"token=abcdef123456"}}]}}`,
	})
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := &Handler{Reader: r, Verifier: fakeVerifier{}, Log: log}
	if code, _ := call(t, h, "", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); code != http.StatusUnauthorized {
		t.Errorf("no token: %d", code)
	}
	bad := &Handler{Reader: r, Verifier: fakeVerifier{err: errors.New("no")}, Log: log}
	if code, _ := call(t, bad, "Bearer x", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); code != http.StatusUnauthorized {
		t.Errorf("bad token: %d", code)
	}
	_, out := call(t, h, "Bearer x", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	tools := out["result"].(map[string]any)["tools"].([]any)
	var names []string
	for _, tool := range tools {
		m := tool.(map[string]any)
		names = append(names, m["name"].(string))
		if m["annotations"].(map[string]any)["readOnlyHint"] != true {
			t.Errorf("%s is not read-only", m["name"])
		}
	}
	// Without databases, BuildBuddy or Honeycomb keys, triage, factory_schema,
	// factory_sql, ci_log, traces, trace and k8s_audit, last, are left out.
	if want := ToolNames[:len(ToolNames)-7]; strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("tools = %v, want %v", names, want)
	}
	_, out = call(t, h, "Bearer x", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"alerts","arguments":{}}}`)
	text := out["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, `"name":"Down"`) || strings.Contains(text, "abcdef123456") {
		t.Errorf("alerts text = %s", text)
	}
	_, out = call(t, h, "Bearer x", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"alerts","arguments":{"typo":1}}}`)
	if out["result"].(map[string]any)["isError"] != true {
		t.Errorf("unknown argument accepted: %v", out)
	}
}

func TestLimitedAtespaceUsesOnlyItsTools(t *testing.T) {
	r, _ := newReader(t, map[string]string{
		"/api/v1/alerts": `{"status":"success","data":{"alerts":[]}}`,
	})
	r.CI = &CI{APIURL: "https://bb.invalid", KeyFile: "/nonexistent"}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	limits := map[string][]string{"factory-r-homelab": {"ci_log"}}
	coder := &Handler{Reader: r, Verifier: fakeVerifier{atespace: "factory-r-homelab"}, Log: log, Limits: limits}
	_, out := call(t, coder, "Bearer x", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	tools := out["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["name"] != "ci_log" {
		t.Errorf("coder tools = %v, want only ci_log", tools)
	}
	_, out = call(t, coder, "Bearer x", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"alerts","arguments":{}}}`)
	res := out["result"].(map[string]any)
	if res["isError"] != true || !strings.Contains(res["content"].([]any)[0].(map[string]any)["text"].(string), "Unknown tool") {
		t.Errorf("coder called alerts: %v", res)
	}
	// ci_log itself is allowed; the missing key fails it at the backend.
	_, out = call(t, coder, "Bearer x", `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"ci_log","arguments":{"invocation":"7bcf60b5-f6f4-413c-9f42-ba57cbd8fe95"}}}`)
	if text := out["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string); strings.Contains(text, "Unknown tool") {
		t.Errorf("coder refused ci_log: %s", text)
	}
	// Another atespace is not limited: every tool but triage, factory_schema,
	// factory_sql and Honeycomb tools, which need databases or a Honeycomb key.
	bosun := &Handler{Reader: r, Verifier: fakeVerifier{atespace: "discord-x"}, Log: log, Limits: limits}
	_, out = call(t, bosun, "Bearer x", `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
	if n := len(out["result"].(map[string]any)["tools"].([]any)); n != len(ToolNames)-6 {
		t.Errorf("unlimited tools = %d, want %d", n, len(ToolNames)-6)
	}
}

func TestSQLToolsNameTheConfiguredDatabases(t *testing.T) {
	for _, databases := range [][]string{{"factory_connector"}, {"factory_connector", FactoryV2Database}} {
		h := &Handler{Reader: &Reader{SQL: &FactorySQL{Normal: &FactoryDB{}, Databases: databases}}}
		found := 0
		for _, tool := range h.tools("discord-x") {
			if !sqlTool(tool.Name) {
				continue
			}
			found++
			var schema struct {
				Properties struct {
					Database struct {
						Enum []string `json:"enum"`
					} `json:"database"`
				} `json:"properties"`
			}
			if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
				t.Fatal(err)
			}
			if got := schema.Properties.Database.Enum; !slices.Equal(got, databases) {
				t.Errorf("%s accepts databases %v, want %v", tool.Name, got, databases)
			}
			v2 := contains(databases, FactoryV2Database)
			if !strings.Contains(tool.Description, "Databases: "+strings.Join(databases, ", ")+".") ||
				strings.Contains(tool.Description, FactoryV2Database) != v2 ||
				strings.Contains(tool.Description, "turn_grant") != v2 ||
				strings.Contains(tool.Description, "in its schema factory_v2") != v2 ||
				!strings.Contains(tool.Description, "factory_schema") && tool.Name == "factory_sql" {
				t.Errorf("%s with %v: %s", tool.Name, databases, tool.Description)
			}
		}
		if found != 2 {
			t.Errorf("%d SQL tools with %v, want 2", found, databases)
		}
	}
	if strings.Contains(instructions, FactoryV2Database) {
		t.Error("the instructions name a database that a server can lack")
	}
}

func TestRenderCapsText(t *testing.T) {
	h := &Handler{Reader: &Reader{MaxResponse: 100}}
	text, structured := h.render(map[string]any{"lines": strings.Repeat("é", 200)})
	if structured != nil || !strings.Contains(text, "[truncated at 100 bytes") || len(text) > 200 {
		t.Errorf("render = %q", text)
	}
	if !strings.HasPrefix(text, `{"lines":"`) || strings.ContainsRune(text, '�') {
		t.Errorf("render cut badly: %q", text)
	}
}

func TestRepositoryNamespaceLimits(t *testing.T) {
	r, _ := newReader(t, nil)
	for _, ns := range []string{"factory-r-homelab", "factory-r-homelab-review"} {
		r.Namespaces[ns] = true
		r.Namespaces["factory-discord"] = true
		reads, namespaces := RepositoryReads(ns)
		r.FactoryAtespaces = []string{ns}
		r.SQL = &FactorySQL{Factory: &FactoryDB{}}
		r.CI = &CI{}
		want := slices.Clone(ToolNames[:5])
		if ns == "factory-r-homelab" {
			reads = append(reads, "ci_log")
			want = append(want, "ci_log")
		}
		if !slices.Equal(namespaces.List(), []string{"argocd", "factory", ns, "kargo"}) {
			t.Fatal(namespaces)
		}
		h := &Handler{
			Reader: r, Verifier: fakeVerifier{atespace: ns}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			Limits: map[string][]string{ns: reads}, NamespaceLimits: map[string]Namespaces{ns: namespaces},
		}
		_, out := call(t, h, "Bearer x", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
		var names []string
		for _, tool := range out["result"].(map[string]any)["tools"].([]any) {
			names = append(names, tool.(map[string]any)["name"].(string))
		}
		if !slices.Equal(names, want) {
			t.Fatal(names)
		}
		for _, target := range []string{"factory-discord", "kargo-demo"} {
			_, out = call(t, h, "Bearer x", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"k8s_get","arguments":{"kind":"pods","namespace":"`+target+`"}}}`)
			msg := out["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
			if !strings.Contains(msg, "not in the allowlist") {
				t.Fatal(msg)
			}
		}
	}
}

func TestRepositoryNodeReads(t *testing.T) {
	r, _ := newReader(t, nil)
	r.restricted = true
	for _, name := range []string{"", "worker"} {
		_, err := r.K8sGet(context.Background(), GetArgs{Kind: "nodes", Name: name})
		var pe *ParamError
		if !errors.As(err, &pe) {
			t.Fatalf("nodes %q: %v", name, err)
		}
	}
}

func TestRepositoryApplicationReads(t *testing.T) {
	const body = `{"spec":{"destination":{"namespace":"kagent"}},"status":{"sync":{"status":"Synced","revision":"abc"},"health":{"status":"Healthy","message":"private"},"summary":{"images":["private"]},"operationState":{"message":"private"},"conditions":[{"message":"private"}],"resources":[{"namespace":"factory","name":"allowed"},{"namespace":"factory-r-homelab-review","name":"excluded"},{"name":"cluster-wide"},{"kind":"Application","namespace":"argocd","name":"factory-db","status":"OutOfSync","health":{"status":"Degraded","message":"private"}}]}}`
	apps := Kinds["applications"]
	r, api := newReader(t, map[string]string{
		apps.Path("argocd", "software-factory"): body,
		apps.Path("argocd", "other"):            body,
	})
	r.restricted = true
	ctx := context.Background()
	out, err := r.Rollout(ctx, RolloutArgs{App: "software-factory"})
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"images", "lastOperation", "conditions", "healthDetail", "sources"} {
		if _, found := out.App[field]; found {
			t.Fatalf("unexpected aggregate field %s", field)
		}
	}
	if out.App["revision"] != "abc" || out.App["health"] != "Healthy" {
		t.Fatal(out)
	}
	bad := out.App["notReady"].([]map[string]any)
	if out.App["resources"] != 1 || len(bad) != 1 || bad[0]["name"] != "allowed" {
		t.Fatal(out)
	}
	if _, err := r.Rollout(ctx, RolloutArgs{App: "other"}); err == nil {
		t.Fatal("unexpected access to other kagent application")
	}
	for _, query := range []string{"argocd_application_sync_status", "argocd_application_health_status", "argocd_application_operation_phase"} {
		var denied *ParamError
		if _, err := r.Metrics(ctx, MetricsArgs{Query: query}, time.Now()); !errors.As(err, &denied) {
			t.Fatalf("Application metric %s: %v", query, err)
		}
	}
	for _, name := range []string{"", "other"} {
		if _, err := r.K8sGet(ctx, GetArgs{Kind: "applications", Namespace: "argocd", Name: name}); err == nil {
			t.Fatal("generic application read allowed")
		}
	}
	if len(api.paths) != 2 {
		t.Fatal(api.paths)
	}
}

func TestRepositoryRolloutDenials(t *testing.T) {
	r, _ := newReader(t, map[string]string{Kinds["applications"].Path("argocd", "factory-db"): `{"spec":{"destination":{"namespace":"private-db"}}}`})
	for _, ns := range []string{"factory-r-homelab", "factory-r-homelab-review"} {
		reads, namespaces := RepositoryReads(ns)
		h := &Handler{Reader: r, Verifier: fakeVerifier{atespace: ns}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Limits: map[string][]string{ns: reads}, NamespaceLimits: map[string]Namespaces{ns: namespaces}}
		var first map[string]any
		for _, name := range []string{"factory-db", "absent"} {
			code, response := call(t, h, "Bearer x", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"rollout_status","arguments":{"app":"`+name+`"}}}`)
			result := response["result"].(map[string]any)
			msg := result["content"].([]any)[0].(map[string]any)["text"]
			if code != http.StatusOK || result["isError"] != true || msg != "Not found." {
				t.Fatalf("%s %s: %d %v", ns, name, code, response)
			}
			if first != nil && !reflect.DeepEqual(first, response) {
				t.Fatalf("%s: responses differ: %v vs %v", ns, first, response)
			}
			first = response
		}
	}
}

func TestRepositoryApplicationEvents(t *testing.T) {
	r, _ := newReader(t, map[string]string{Kinds["events"].Path("argocd", ""): `{"items":[{"involvedObject":{"kind":"Application","name":"factory-db"},"message":"excluded destination"},{"involvedObject":{"kind":"Pod","name":"controller"}}]}`})
	r.restricted = true
	out, err := r.K8sGet(context.Background(), GetArgs{Kind: "events", Namespace: "argocd"})
	if err != nil || out.Count != 1 || len(out.Items) != 1 || strings.Contains(fmt.Sprint(out.Items), "factory-db") {
		t.Fatalf("events: %+v %v", out, err)
	}
}

// The API pages events by name, and a repeating event can count itself only in
// its series.
func TestEventsAreTheNewestOfEveryPage(t *testing.T) {
	pages := []string{
		`{"metadata":{"name":"a"},"reason":"Old","count":2,"lastTimestamp":"2026-12-23T01:00:00Z"}`,
		`{"metadata":{"name":"b"},"reason":"Repeats","eventTime":"2026-12-22T10:00:00.000000Z","series":{"count":345,"lastObservedTime":"2026-12-23T08:00:00.000000Z"}}`,
		`{"metadata":{"name":"c"},"reason":"Newer","count":1,"lastTimestamp":"2026-12-23T03:00:00Z","series":{"count":9}}`,
	}
	requests, expired := 0, -1
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requests++
		if got := req.URL.Query().Get("limit"); got != "500" {
			t.Errorf("a page of %s events", got)
		}
		page, _ := strconv.Atoi(req.URL.Query().Get("continue"))
		if page == expired {
			w.WriteHeader(http.StatusGone)
			return
		}
		meta := "{}"
		if page+1 != len(pages) {
			meta = fmt.Sprintf(`{"continue":"%d"}`, page+1)
		}
		_, _ = io.WriteString(w, `{"metadata":`+meta+`,"items":[`+pages[page]+`]}`)
	}))
	defer srv.Close()
	r := &Reader{Kube: &Kube{Host: srv.URL, Client: srv.Client()}, Namespaces: NewNamespaces([]string{"factory"})}
	get := func(limit int) GetResult {
		t.Helper()
		requests = 0
		out, err := r.K8sGet(t.Context(), GetArgs{Kind: "events", Namespace: "factory", Limit: limit})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	out := get(2)
	if len(out.Items) != 2 || out.Items[0]["reason"] != "Repeats" || out.Items[1]["reason"] != "Newer" || out.Count != 3 || !out.Truncated {
		t.Errorf("newest 2 of 3 = %+v", out)
	}
	if e := out.Items[0]; e["count"] != 345.0 || e["lastTimestamp"] != "2026-12-23T08:00:00.000000Z" {
		t.Errorf("repeating event = %v", e)
	}
	if e := out.Items[1]; e["count"] != 1.0 || e["lastTimestamp"] != "2026-12-23T03:00:00Z" {
		t.Errorf("event with a series that has no time = %v", e)
	}
	if out = get(3); len(out.Items) != 3 || out.Items[2]["count"] != 2.0 || out.Truncated {
		t.Errorf("all 3 = %+v", out)
	}
	// The page token expired during the read.
	expired = 1
	if out, err := r.K8sGet(t.Context(), GetArgs{Kind: "events", Namespace: "factory"}); err == nil {
		t.Errorf("a read without its second page = %+v", out)
	}
	expired = -1
	pages = pages[:0:0]
	for range maxEventPages + 5 {
		pages = append(pages, `{"metadata":{"name":"x"}}`)
	}
	if out = get(50); requests != maxEventPages || out.Count != maxEventPages || !out.Truncated {
		t.Errorf("%d requests, count %d, truncated %v", requests, out.Count, out.Truncated)
	}
}

func TestRepositoryEventPagination(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		if q.Get("fieldSelector") != "involvedObject.kind!=Application,involvedObject.name=controller" {
			http.Error(w, "missing event scope", http.StatusBadRequest)
			return
		}
		if q.Get("continue") == "" {
			io.WriteString(w, `{"items":[],"metadata":{"continue":"next"}}`)
			return
		}
		io.WriteString(w, `{"items":[{"involvedObject":{"kind":"Pod","name":"controller"}}]}`)
	}))
	defer srv.Close()
	r := &Reader{Kube: &Kube{Host: srv.URL, Client: srv.Client()}, Namespaces: NewNamespaces([]string{"argocd"}), restricted: true}
	out, err := r.K8sGet(context.Background(), GetArgs{Kind: "events", Namespace: "argocd", Name: "controller", Limit: 1})
	if err != nil || out.Count != 1 || len(out.Items) != 1 || out.Truncated {
		t.Fatalf("events: %+v %v", out, err)
	}
}

func TestRepositoryLogSummary(t *testing.T) {
	r, _ := newReader(t, map[string]string{"/api/v1/namespaces/factory/pods/p/log": `2026-01-01T00:00:00Z {"msg":"writer acquired","error":"private github text"}
2026-01-01T00:00:00Z {"msg":"migrations failed; retrying","err":"private database details"}
2026-01-01T00:00:01Z {"msg":"private github text"}`})
	r.restricted = true
	args := LogsArgs{Namespace: "factory", Pod: "p"}
	out, err := r.Logs(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	pod := out.Pods[0]
	if len(pod.Lines) != 0 || pod.LineCount == nil || *pod.LineCount != 3 {
		t.Fatal(pod)
	}
	args.Container = "connector"
	out, err = r.Logs(context.Background(), args)
	if err != nil || !slices.Equal(out.Pods[0].Lines, []string{"writer acquired", "migrations failed; retrying"}) {
		t.Fatalf("connector messages: %v %v", out, err)
	}
	rV2, _ := newReader(t, map[string]string{"/api/v1/namespaces/factory/pods/w/log": `2026-12-14T00:00:00Z {"msg":"worker started","secret":"private"}
2026-12-14T00:00:01Z {"msg":"turn committed","turn_id":"t1"}
2026-12-14T00:00:02Z {"msg":"unrecognized private error"}`})
	rV2.restricted = true
	out, err = rV2.Logs(context.Background(), LogsArgs{Namespace: "factory", Pod: "w", Container: "worker"})
	if err != nil || !slices.Equal(out.Pods[0].Lines, []string{"worker started", "turn committed"}) {
		t.Fatalf("v2 worker messages: %v %v", out, err)
	}
	args.Grep = "private"
	if _, err := r.Logs(context.Background(), args); err == nil {
		t.Fatal("text search allowed")
	}
}

func TestRepositoryLogSummaryKeepsTheNewestMessages(t *testing.T) {
	log := strings.Repeat(logLine(0, `{"msg":"waiting for itsaplan API keys"}`)+"\n", MaxLogLines-1) + logLine(1, `{"msg":"connector stopped"}`)
	routes := map[string]string{"/api/v1/namespaces/factory/pods": `{"items":[{"metadata":{"name":"a"}},{"metadata":{"name":"b"}},{"metadata":{"name":"c"}}]}`}
	for _, pod := range []string{"a", "b", "c"} {
		routes["/api/v1/namespaces/factory/pods/"+pod+"/log"] = log
	}
	r, _ := newReader(t, routes)
	r.restricted, r.MaxResponse = true, 8<<10
	out, err := r.Logs(t.Context(), LogsArgs{Namespace: "factory", Selector: "app=x", Container: "connector", Tail: MaxLogLines})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range out.Pods {
		if p.Lines[len(p.Lines)-1] != "connector stopped" || !p.Truncated {
			t.Errorf("pod %s: %d lines, the newest is %q, truncated %v", p.Pod, len(p.Lines), p.Lines[len(p.Lines)-1], p.Truncated)
		}
	}
}

func TestWeeklyUsageMetricsBoundary(t *testing.T) {
	r, api := newReader(t, map[string]string{
		"/api/v1/query": `{"status":"success","data":{"resultType":"vector","result":[]}}`,
	})
	r.restricted = true
	args := MetricsArgs{Query: "factory_mandoline_calls_total"}
	if _, err := r.Metrics(context.Background(), args, time.Now()); err == nil {
		t.Fatal("ordinary repository reader queried usage")
	}
	r.mandolineUsage = true
	for _, query := range []string{args.Query, "factory_mandoline_scoped_calls_total", "factory_mandoline_empty_results_total"} {
		if _, err := r.Metrics(context.Background(), MetricsArgs{Query: query}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	for _, query := range []string{"up", args.Query + " or up"} {
		if _, err := r.Metrics(context.Background(), MetricsArgs{Query: query}, time.Now()); err == nil {
			t.Fatalf("accepted arbitrary query %q", query)
		}
	}
	if _, err := r.Metrics(context.Background(), MetricsArgs{Query: args.Query, Time: "2026-01-01T00:00:00Z"}, time.Now()); err == nil {
		t.Fatal("accepted historical usage query")
	}
	if len(api.paths) != 3 {
		t.Fatal(api.paths)
	}
	for i, want := range []string{
		"sum by (subcommand, outcome) (increase(factory_mandoline_calls_total[7d])) > 0",
		"sum by (subcommand) (increase(factory_mandoline_scoped_calls_total[7d])) > 0",
		"sum by (subcommand) (increase(factory_mandoline_empty_results_total[7d])) > 0",
	} {
		u, err := url.ParseRequestURI(api.paths[i])
		if err != nil {
			t.Fatal(err)
		}
		if got := u.Query().Get("query"); got != want {
			t.Errorf("upstream query = %q, want %q", got, want)
		}
	}
}

func TestUsageRequiresActiveGuidanceSession(t *testing.T) {
	owner, observer := triageDB(t)
	_, err := owner.Exec(`INSERT INTO planner_schedule(name,namespace,ceiling,min_interval,cooldown,per_run)
 VALUES ('tool-guidance','ns','backlog','160h','168h',1);
 INSERT INTO planner_run(run_id,schedule,context_id) VALUES ('guide','tool-guidance','ABC')`)
	if err != nil {
		t.Fatal(err)
	}
	r, api := newReader(t, map[string]string{"/api/v1/query": `{"status":"success","data":{"resultType":"vector","result":[]}}`})
	r.DB = observer
	const ns = "factory-r-homelab-review"
	const body = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"metrics","arguments":{"query":"factory_mandoline_calls_total"}}}`
	h := &Handler{Reader: r, Log: slog.Default(), GuidanceOnly: true, Verifier: fakeVerifier{actor: "session-ordinary", atespace: ns}}
	if code, _ := call(t, h, "Bearer x", body); code != http.StatusForbidden {
		t.Fatalf("ordinary session: %d", code)
	}
	h.Verifier = fakeVerifier{actor: "session-abc", atespace: ns}
	if code, _ := call(t, h, "Bearer x", body); code != http.StatusOK || len(api.paths) != 1 {
		t.Fatal(code, api.paths)
	}
	repo := &Handler{Reader: r, Log: slog.Default(), Verifier: h.Verifier, NamespaceLimits: map[string]Namespaces{ns: NewNamespaces([]string{"factory"})}}
	_, reply := call(t, repo, "Bearer x", body)
	if reply["result"].(map[string]any)["isError"] != true {
		t.Fatal("repository route admitted aggregate")
	}
	if _, err := owner.Exec(`UPDATE planner_run SET finished_at=now() WHERE run_id='guide'`); err != nil {
		t.Fatal(err)
	}
	if code, _ := call(t, h, "Bearer x", body); code != http.StatusForbidden || len(api.paths) != 1 {
		t.Fatal(code, api.paths)
	}
}

func TestGuidanceAdmissionLookupFailure(t *testing.T) {
	owner, observer := triageDB(t)
	if _, err := owner.Exec("DROP FUNCTION public.active_tool_guidance_session(text)"); err != nil {
		t.Fatal(err)
	}
	r, api := newReader(t, nil)
	var logs strings.Builder
	h := &Handler{Reader: r, Log: slog.New(slog.NewTextHandler(&logs, nil)), GuidanceOnly: true, Verifier: fakeVerifier{actor: "session-private", atespace: "factory-r-homelab-review"}}
	for _, db := range []*sql.DB{nil, observer} {
		r.DB = db
		logs.Reset()
		status, _ := call(t, h, "Bearer private-token", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"metrics","arguments":{"query":"factory_mandoline_calls_total"}}}`)
		if status != http.StatusServiceUnavailable || len(api.paths) != 0 {
			t.Fatal(status, api.paths)
		}
		if !strings.Contains(logs.String(), "guidance admission lookup failed") || strings.Contains(logs.String(), "private") || strings.Contains(logs.String(), "active_tool_guidance_session") {
			t.Fatal("expected a sanitized admission error")
		}
	}
}

func TestHandlerChecksSignedActorAudienceList(t *testing.T) {
	const issuer = "https://issuer.example"
	const audience = "factory-observe"
	now := time.Unix(1800000000, 0)
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	jwks := fmt.Sprintf(`{"keys":[{"kid":"test","kty":"EC","alg":"ES384","crv":"P-384","x":"%s","y":"%s"}]}`, b64(key.X.FillBytes(make([]byte, 48))), b64(key.Y.FillBytes(make([]byte, 48))))
	client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		var body string
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			body = `{"issuer":"https://issuer.example","jwks_uri":"https://issuer.example/keys"}`
		case "/keys":
			body = jwks
		default:
			return nil, fmt.Errorf("unexpected path %s", r.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	v, err := actorjwt.New(actorjwt.Options{Issuer: issuer, Audience: audience, Now: func() time.Time { return now }, HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{Reader: &Reader{}, Verifier: v, Log: slog.Default()}
	for _, tc := range []struct {
		aud    []string
		status int
	}{
		{[]string{"other", audience}, http.StatusOK},
		{[]string{"other", audience + "-repository"}, http.StatusUnauthorized},
	} {
		claims, err := json.Marshal(map[string]any{"iss": issuer, "aud": tc.aud, "exp": now.Add(time.Hour).Unix(), "sub": "actor/test/session", "actor.ate.dev": map[string]string{"atespace": "test", "actorName": "session"}})
		if err != nil {
			t.Fatal(err)
		}
		input := b64([]byte(`{"alg":"ES384","kid":"test"}`)) + "." + b64(claims)
		hash := sha512.Sum384([]byte(input))
		r, s, err := ecdsa.Sign(rand.Reader, key, hash[:])
		if err != nil {
			t.Fatal(err)
		}
		sig := make([]byte, 96)
		r.FillBytes(sig[:48])
		s.FillBytes(sig[48:])
		status, _ := call(t, h, "Bearer "+input+"."+b64(sig), `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
		if status != tc.status {
			t.Errorf("aud %q: status %d, want %d", tc.aud, status, tc.status)
		}
	}
}

// callTool calls one tool and returns the text of its answer.
func callTool(t *testing.T, h *Handler, params string) (text string, isError bool) {
	t.Helper()
	_, out := call(t, h, "Bearer x", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":`+params+`}`)
	res := out["result"].(map[string]any)
	return res["content"].([]any)[0].(map[string]any)["text"].(string), res["isError"].(bool)
}

func TestAnswerOverTheLimitSaysSo(t *testing.T) {
	for _, tc := range []struct{ params, path, body string }{
		{`{"name":"k8s_get","arguments":{"kind":"pods","namespace":"factory"}}`, "/api/v1/namespaces/factory/pods", `{"metadata":{},"items":[]}`},
		{`{"name":"metrics","arguments":{"query":"up"}}`, "/api/v1/query", `{"status":"success","data":{"resultType":"vector","result":[]}}`},
	} {
		fill := strings.Repeat(" ", maxAPIBody-len(tc.body))
		r, api := newReader(t, map[string]string{tc.path: tc.body + fill})
		h := &Handler{Reader: r, Verifier: fakeVerifier{}, Log: slog.New(slog.DiscardHandler)}
		if text, isError := callTool(t, h, tc.params); isError {
			t.Errorf("%s: an answer of exactly the limit: %s", tc.path, text)
		}
		api.routes[tc.path] += " "
		if text, isError := callTool(t, h, tc.params); !isError || !strings.Contains(text, "over 5 MiB") {
			t.Errorf("%s: an answer over the limit: %s", tc.path, text)
		}
	}
	r, api := newReader(t, map[string]string{"/api/v1/namespaces/factory/pods/p/log": "line\n"})
	if _, err := r.Logs(t.Context(), LogsArgs{Namespace: "factory", Pod: "p"}); err != nil {
		t.Fatal(err)
	}
	_, query, _ := strings.Cut(api.paths[0], "?")
	asked, _ := url.ParseQuery(query)
	if n, err := strconv.Atoi(asked.Get("limitBytes")); err != nil || n >= maxAPIBody {
		t.Errorf("a log read asks for %d bytes, and the limit is %d", n, maxAPIBody)
	}
}

func TestReadAnswer(t *testing.T) {
	long := strings.NewReader(strings.Repeat(" ", 2*maxAPIBody))
	if _, err := readAnswer(long); !errors.Is(err, errTooLarge) || long.Len() != maxAPIBody-1 {
		t.Errorf("an answer over the limit: %v, and %d bytes not read", err, long.Len())
	}
	broken := io.MultiReader(strings.NewReader(`{"items":[]}`), iotest.ErrReader(io.ErrUnexpectedEOF))
	if _, err := readAnswer(broken); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("an answer that breaks off: %v", err)
	}
}
