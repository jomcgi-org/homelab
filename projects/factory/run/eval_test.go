package run

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	authenticationv1 "k8s.io/api/authentication/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/jomcgi/homelab/projects/factory/broker/auth"
	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
	"github.com/jomcgi/homelab/projects/factory/run/evalapi"
)

const (
	evalAudience = "factory-run-eval"
	evalCaller   = "system:serviceaccount:factory-discord:factory-discord-bridge"
	evalToken    = "sa-token-secret"
)

// evalControl is the fake control plane with egress policies. It keeps the
// order of the calls.
type evalControl struct {
	fakeControlServer
	callMu    sync.Mutex
	calls     []string
	policies  []*ateapi.CreateActorEgressPolicyRequest
	policyErr error
	// storedRules are the rules of the policy that the server says it stored.
	storedRules []*ateapi.EgressRule
	// taken is how many creates find another actor with the name.
	taken int
}

func (s *evalControl) called(name string) {
	s.callMu.Lock()
	defer s.callMu.Unlock()
	s.calls = append(s.calls, name)
}

func (s *evalControl) CreateActor(ctx context.Context, req *ateapi.CreateActorRequest) (*ateapi.Actor, error) {
	s.called("create")
	actor, err := s.fakeControlServer.CreateActor(ctx, req)
	s.callMu.Lock()
	defer s.callMu.Unlock()
	if s.taken > 0 {
		s.taken--
		return nil, status.Error(codes.AlreadyExists, "exists")
	}
	return actor, err
}

func (s *evalControl) CreateActorEgressPolicy(_ context.Context, req *ateapi.CreateActorEgressPolicyRequest) (*ateapi.EgressPolicy, error) {
	s.called("policy")
	s.callMu.Lock()
	defer s.callMu.Unlock()
	s.policies = append(s.policies, req)
	if s.policyErr != nil {
		return nil, s.policyErr
	}
	return &ateapi.EgressPolicy{Metadata: req.GetEgressPolicy().GetMetadata(), Rules: s.storedRules}, nil
}

func (s *evalControl) ResumeActor(ctx context.Context, req *ateapi.ResumeActorRequest) (*ateapi.ResumeActorResponse, error) {
	s.called("resume")
	return s.fakeControlServer.ResumeActor(ctx, req)
}

func (s *evalControl) DeleteActor(ctx context.Context, req *ateapi.DeleteActorRequest) (*ateapi.Actor, error) {
	s.called("delete")
	return s.fakeControlServer.DeleteActor(ctx, req)
}

func (s *evalControl) order() []string {
	s.callMu.Lock()
	defer s.callMu.Unlock()
	return slices.Clone(s.calls)
}

// kubeReviewer is the real TokenReview client against a fake API server, which
// knows one token for each user.
func kubeReviewer(t *testing.T, users map[string]string) *auth.Reviewer {
	t.Helper()
	client := fake.NewClientset()
	client.PrependReactor("create", "tokenreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		review := action.(k8stesting.CreateAction).GetObject().(*authenticationv1.TokenReview)
		if review.Spec.Token == "api-down" {
			return true, nil, errors.New("dial https://192.0.2.1:6443 refused")
		}
		if !slices.Equal(review.Spec.Audiences, []string{evalAudience}) {
			t.Errorf("audiences %q", review.Spec.Audiences)
		}
		out := review.DeepCopy()
		if user, ok := users[review.Spec.Token]; ok {
			out.Status = authenticationv1.TokenReviewStatus{
				Authenticated: true, Audiences: review.Spec.Audiences, User: authenticationv1.UserInfo{Username: user},
			}
		}
		return true, out, nil
	})
	return &auth.Reviewer{Client: client, Audience: evalAudience, Logger: slog.New(slog.DiscardHandler)}
}

type evalFixture struct {
	h       *EvalHandler
	control *evalControl
	router  *fakeRouter
	metrics *Metrics
	log     *bytes.Buffer
}

func newEval(t *testing.T, change func(*EvalConfig, *evalControl)) *evalFixture {
	t.Helper()
	f := &evalFixture{control: &evalControl{}, router: &fakeRouter{}, metrics: NewMetrics(), log: &bytes.Buffer{}}
	cfg := EvalConfig{
		Reviewer:        kubeReviewer(t, map[string]string{evalToken: evalCaller, "other": "system:serviceaccount:factory-discord:other"}),
		AllowedSubjects: []string{evalCaller},
		Router:          f.router,
		Metrics:         f.metrics,
		Log:             slog.New(slog.NewJSONHandler(f.log, nil)),
		MaxConcurrent:   2,
		Timeout:         5 * time.Second,
		NewRunID:        func() string { return "0000-RUN-1" },
	}
	if change != nil {
		change(&cfg, f.control)
	}
	cfg.Actors = startFakeATEAPI(t, f.control)
	h, err := NewEvalHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.h = h
	return f
}

func evalRequest(token, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/eval", strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return r
}

func (f *evalFixture) send(r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, r)
	return rec
}

func scriptBody(script string) string {
	b, _ := json.Marshal(map[string]string{"script": script})
	return string(b)
}

func (f *evalFixture) count(outcome string) float64 {
	return testutil.ToFloat64(f.metrics.Requests.WithLabelValues("eval", outcome))
}

// invariant: HOME-928-2
func TestEvalRunsAChildWithoutParentEgressOrEndpoints(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	before := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	t.Cleanup(func() { otel.SetTracerProvider(before) })

	f := newEval(t, nil)
	f.router.fn = func(context.Context, string, RunPayload) (string, error) { return "<heron> & 42\n", nil }
	const script = `print("private words")`
	rec := f.send(evalRequest(evalToken, scriptBody(script)))
	if want := `{"run_id":"0000-RUN-1","output":"<heron> & 42\n","truncated":false}` + "\n"; rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Fatalf("%d %s, want %s", rec.Code, rec.Body, want)
	}
	if got := f.control.order(); !slices.Equal(got, []string{"create", "policy", "resume", "delete"}) {
		t.Fatalf("calls %q", got)
	}
	const child = "eval-0000run1"
	create := f.control.creates[0]
	if create.GetParentActor() != nil || create.GetParentActorJwt() != "" {
		t.Errorf("the child has a parent: %v", create)
	}
	if m := create.GetActor(); m.GetMetadata().GetAtespace() != "code-runner" || m.GetMetadata().GetName() != child || m.GetActorTemplate().GetName() != "code-runner" {
		t.Errorf("actor %v", m)
	}
	policy := f.control.policies[0]
	if policy.GetActor().GetName() != child || policy.GetActor().GetAtespace() != "code-runner" ||
		policy.GetEgressPolicy().GetMetadata().GetName() != "default" || len(policy.GetEgressPolicy().GetRules()) != 0 {
		t.Errorf("policy %v", policy)
	}
	if f.control.resumes[0] != child || f.control.deletes[0] != child || f.router.targets[0] != "code-runner/"+child {
		t.Errorf("resumed %q, deleted %q, routed %q", f.control.resumes, f.control.deletes, f.router.targets)
	}
	if p := f.router.payload[0]; !strings.HasSuffix(p.Script, ";\n"+script) || p.Endpoints == nil || len(p.Endpoints) != 0 {
		t.Errorf("payload %+v", p)
	}
	if wire, _ := json.Marshal(f.router.payload[0]); !strings.Contains(string(wire), `"endpoints":[]`) {
		t.Errorf("payload on the wire %s", wire)
	}

	spans := recorder.Ended()
	if len(spans) != 1 || spans[0].Name() != "factory.eval" {
		t.Fatalf("%d spans", len(spans))
	}
	seen := f.log.String()
	for _, a := range spans[0].Attributes() {
		seen += " " + string(a.Key) + "=" + a.Value.Emit()
	}
	for _, private := range []string{evalToken, "private words", "heron"} {
		if strings.Contains(seen, private) {
			t.Errorf("the log or the span holds %q: %s", private, seen)
		}
	}
	for _, want := range []string{`"run_id":"0000-RUN-1"`, `"subject":"` + evalCaller + `"`, `"script_bytes":22`, `"script_sha256":"`, `"duration_ms":`, `"outcome":"ok"`, "run.outcome=ok"} {
		if !strings.Contains(seen, want) {
			t.Errorf("no %s in %s", want, seen)
		}
	}
	if f.count("ok") != 1 || testutil.ToFloat64(f.metrics.ChildrenActive) != 0 {
		t.Error("metrics")
	}
}

// Whatever goes wrong with the policy, the child never starts.
// invariant: HOME-928-2
func TestEvalNeverResumesAChildWithoutItsPolicy(t *testing.T) {
	for name, change := range map[string]func(*EvalConfig, *evalControl){
		"exists":      func(_ *EvalConfig, c *evalControl) { c.policyErr = status.Error(codes.AlreadyExists, "SECRET") },
		"unavailable": func(_ *EvalConfig, c *evalControl) { c.policyErr = status.Error(codes.Unavailable, "SECRET") },
		"denied":      func(_ *EvalConfig, c *evalControl) { c.policyErr = status.Error(codes.PermissionDenied, "SECRET") },
		"has rules": func(_ *EvalConfig, c *evalControl) {
			c.storedRules = []*ateapi.EgressRule{{Http: &ateapi.HttpRule{Hostnames: []string{"example.test"}}}}
		},
	} {
		f := newEval(t, change)
		rec := f.send(evalRequest(evalToken, scriptBody("1")))
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "sandbox unavailable") {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
		if got := f.control.order(); !slices.Equal(got, []string{"create", "policy", "delete"}) || len(f.router.targets) != 0 {
			t.Errorf("%s: calls %q, routed %q", name, got, f.router.targets)
		}
		if strings.Contains(rec.Body.String()+f.log.String(), "SECRET") {
			t.Errorf("%s: server text leaked", name)
		}
		if f.count("egress_error") != 1 || testutil.ToFloat64(f.metrics.ATEErrors.WithLabelValues("egress_policy")) != 1 {
			t.Errorf("%s: metrics", name)
		}
	}
}

func TestEvalCreateErrors(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*EvalConfig, *evalControl)
		status int
		calls  []string
	}{
		"name taken once": {func(_ *EvalConfig, c *evalControl) { c.taken = 1 }, 200, []string{"create", "create", "policy", "resume", "delete"}},
		// Those actors belong to other runs, so none is deleted.
		"name always taken": {func(_ *EvalConfig, c *evalControl) { c.taken = 9 }, 503, []string{"create", "create", "create"}},
		// Ambiguous create failures never delete without ownership proof.
		"no answer": {func(cfg *EvalConfig, c *evalControl) {
			c.loseCreateReply, cfg.Timeout = true, 100*time.Millisecond
		}, 503, []string{"create"}},
		"ambiguous collision": {func(_ *EvalConfig, c *evalControl) {
			c.createErr = status.Error(codes.Unavailable, "connection reset after collision")
		}, 503, []string{"create"}},
		"resume fails": {func(_ *EvalConfig, c *evalControl) {
			c.resumeErr = status.Error(codes.ResourceExhausted, "full")
		}, 503, []string{"create", "policy", "resume", "delete"}},
	} {
		f := newEval(t, c.change)
		rec := f.send(evalRequest(evalToken, scriptBody("1")))
		if got := f.control.order(); rec.Code != c.status || !slices.Equal(got, c.calls) {
			t.Errorf("%s: %d after %q, want %d after %q", name, rec.Code, got, c.status, c.calls)
		}
		if name == "name taken once" {
			first, second := f.control.creates[0].GetActor().GetMetadata().GetName(), f.control.creates[1].GetActor().GetMetadata().GetName()
			if first == second || !reflect.DeepEqual(f.control.deletes, []string{second}) {
				t.Errorf("created %q and %q, deleted %q", first, second, f.control.deletes)
			}
		}
	}
	if name := childActorName("eval", "x"); !strings.HasPrefix(name, "fr-") {
		t.Errorf("an MCP child can have the name %q", name)
	}
}

func TestEvalRefusesBeforeItCreatesAChild(t *testing.T) {
	ok := scriptBody("print(1)")
	for name, c := range map[string]struct {
		method, token, body string
		status              int
		outcome             string
	}{
		"GET":            {http.MethodGet, evalToken, ok, 405, "invalid"},
		"no token":       {http.MethodPost, "", ok, 401, "unauthenticated"},
		"unknown token":  {http.MethodPost, "actor-jwt", ok, 401, "unauthenticated"},
		"other subject":  {http.MethodPost, "other", ok, 403, "forbidden"},
		"API down":       {http.MethodPost, "api-down", ok, 503, "review_error"},
		"no JSON":        {http.MethodPost, evalToken, "SECRET", 400, "invalid"},
		"empty body":     {http.MethodPost, evalToken, "", 400, "invalid"},
		"unknown field":  {http.MethodPost, evalToken, `{"script":"1","SECRET":[]}`, 400, "invalid"},
		"endpoints":      {http.MethodPost, evalToken, `{"script":"1","endpoints":["http://SECRET"]}`, 400, "invalid"},
		"second object":  {http.MethodPost, evalToken, ok + ok, 400, "invalid"},
		"trailing brace": {http.MethodPost, evalToken, ok + "}", 400, "invalid"},
		"null":           {http.MethodPost, evalToken, "null", 400, "invalid"},
		"blank script":   {http.MethodPost, evalToken, scriptBody(" \n\t"), 400, "invalid"},
		"long script":    {http.MethodPost, evalToken, scriptBody(strings.Repeat("a", 32<<10+1)), 400, "invalid"},
		"long body":      {http.MethodPost, evalToken, `{"script":"` + strings.Repeat("a", 64<<10) + `"}`, 400, "invalid"},
		"long tail":      {http.MethodPost, evalToken, ok + strings.Repeat(" ", 64<<10), 400, "invalid"},
	} {
		f := newEval(t, nil)
		r := evalRequest(c.token, c.body)
		r.Method = c.method
		rec := f.send(r)
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] == "" || rec.Code != c.status {
			t.Errorf("%s: %d %s, want %d", name, rec.Code, rec.Body, c.status)
		}
		if strings.Contains(rec.Body.String(), "SECRET") || strings.Contains(rec.Body.String(), "192.0.2.1") || strings.Contains(f.log.String(), "SECRET") || strings.Contains(f.log.String(), "192.0.2.1") {
			t.Errorf("%s: leak: %s %s", name, rec.Body, f.log)
		}
		if got := f.control.order(); len(got) != 0 || f.count(c.outcome) != 1 {
			t.Errorf("%s: calls %q, outcome %v", name, got, f.count(c.outcome))
		}
	}
	f := newEval(t, nil)
	if rec := f.send(evalRequest(evalToken, scriptBody(strings.Repeat("a", 32<<10)))); rec.Code != 200 {
		t.Errorf("a script of 32 KiB: %d %s", rec.Code, rec.Body)
	}
}

func TestEvalAnswers(t *testing.T) {
	run := func(out string, err error) *httptest.ResponseRecorder {
		f := newEval(t, nil)
		f.router.fn = func(context.Context, string, RunPayload) (string, error) { return out, err }
		rec := f.send(evalRequest(evalToken, scriptBody("1")))
		if got := f.control.order(); got[len(got)-1] != "delete" {
			t.Errorf("calls %q", got)
		}
		return rec
	}
	for name, c := range map[string]struct {
		err    error
		status int
		want   string
	}{
		"script error": {&RouterError{Kind: "script_error", Status: 400, Message: "x is not defined"}, 200, "x is not defined"},
		"timeout":      {&RouterError{Kind: "timeout"}, 200, "Script execution timed out."},
		"router":       {&RouterError{Kind: "transport", Message: "https://SECRET refused"}, 502, "sandbox execution failed"},
		"other":        {errors.New("SECRET"), 502, "sandbox execution failed"},
	} {
		rec := run("", c.err)
		if want := `{"run_id":"0000-RUN-1","error":"` + c.want + `"}` + "\n"; rec.Code != c.status || rec.Body.String() != want {
			t.Errorf("%s: %d %s, want %d %s", name, rec.Code, rec.Body, c.status, want)
		}
	}
	var failed evalFailure
	_ = json.Unmarshal(run("", &RouterError{Kind: "script_error", Message: strings.Repeat("é", 1024)}).Body.Bytes(), &failed)
	if len(failed.Error) != 1024 || !utf8.ValidString(failed.Error) {
		t.Errorf("error of %d bytes", len(failed.Error))
	}
	for name, c := range map[string]struct {
		out       string
		size      int
		truncated bool
	}{
		"at the limit": {strings.Repeat("a", 16384), 16384, false},
		"over":         {strings.Repeat("a", 16385), 16384, true},
		"inside é":     {"a" + strings.Repeat("é", 9000), 16383, true},
		"no UTF-8":     {"a\xffb", 5, false},
		"nothing":      {"", 0, false},
	} {
		var got evalResult
		if err := json.Unmarshal(run(c.out, nil).Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Output) != c.size || got.Truncated != c.truncated || !utf8.ValidString(got.Output) {
			t.Errorf("%s: %d bytes, truncated %t", name, len(got.Output), got.Truncated)
		}
	}
}

// A third request gets 429 at once. A slot is free again after its child is deleted.
func TestEvalLimitsTheChildrenInFlight(t *testing.T) {
	f := newEval(t, nil)
	started, release := make(chan struct{}), make(chan struct{})
	f.router.fn = func(context.Context, string, RunPayload) (string, error) {
		started <- struct{}{}
		<-release
		return "done", nil
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if rec := f.send(evalRequest(evalToken, scriptBody("1"))); rec.Code != 200 {
				t.Errorf("%d %s", rec.Code, rec.Body)
			}
		})
	}
	<-started
	<-started
	rec := f.send(evalRequest(evalToken, scriptBody("1")))
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "5" || rec.Body.String() != `{"error":"sandbox busy; try again shortly"}`+"\n" {
		t.Errorf("%d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	if got := len(f.control.creates); got != 2 {
		t.Errorf("%d children", got)
	}
	close(release)
	wg.Wait()
	go func() { <-started }()
	if rec := f.send(evalRequest(evalToken, scriptBody("1"))); rec.Code != 200 || f.count("busy") != 1 {
		t.Errorf("after the first two: %d %s", rec.Code, rec.Body)
	}
}

// The child is deleted when its caller goes away or its time is over.
func TestEvalDeletesTheChildOfARequestThatEnds(t *testing.T) {
	for name, outcome := range map[string]string{"caller gone": "canceled", "timeout": "timeout"} {
		f := newEval(t, func(cfg *EvalConfig, _ *evalControl) {
			if name == "timeout" {
				cfg.Timeout = 300 * time.Millisecond
			}
		})
		ctx, cancel := context.WithCancel(t.Context())
		f.router.fn = func(ctx context.Context, _ string, _ RunPayload) (string, error) {
			if name == "caller gone" {
				cancel()
			}
			<-ctx.Done()
			return "", &RouterError{Kind: "timeout"}
		}
		f.send(evalRequest(evalToken, scriptBody("for(;;);")).WithContext(ctx))
		cancel()
		if got := f.control.order(); !slices.Equal(got, []string{"create", "policy", "resume", "delete"}) || f.count(outcome) != 1 {
			t.Errorf("%s: calls %q, log %s", name, got, f.log)
		}
	}
}

// slowDelete is a control plane whose delete waits.
type slowDelete struct {
	ActorAPI
	release chan struct{}
}

func (s slowDelete) Delete(ctx context.Context, child string) error {
	<-s.release
	return s.ActorAPI.Delete(ctx, child)
}

func TestEvalAnswersBeforeTheDelete(t *testing.T) {
	f := newEval(t, nil)
	release := make(chan struct{})
	f.h.cfg.Actors = slowDelete{f.h.cfg.Actors, release}
	server := httptest.NewServer(f.h)
	defer server.Close()
	defer close(release)
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/eval", strings.NewReader(scriptBody("1")))
	req.Header.Set("Authorization", "Bearer "+evalToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if body, err := io.ReadAll(resp.Body); err != nil || !strings.Contains(string(body), "default-output") {
		t.Errorf("%s, %v", body, err)
	}
}

func TestNewEvalHandlerRefusesAnOpenConfiguration(t *testing.T) {
	good := EvalConfig{
		Reviewer: kubeReviewer(t, nil), AllowedSubjects: []string{evalCaller}, Actors: &GRPCActorAPI{}, Router: &fakeRouter{},
		MaxConcurrent: 1, Timeout: time.Second,
	}
	if _, err := NewEvalHandler(good); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*EvalConfig){
		"reviewer":      func(c *EvalConfig) { c.Reviewer = nil },
		"actors":        func(c *EvalConfig) { c.Actors = nil },
		"router":        func(c *EvalConfig) { c.Router = nil },
		"subjects":      func(c *EvalConfig) { c.AllowedSubjects = nil },
		"empty subject": func(c *EvalConfig) { c.AllowedSubjects = []string{evalCaller, ""} },
		"concurrency":   func(c *EvalConfig) { c.MaxConcurrent = 0 },
		"timeout":       func(c *EvalConfig) { c.Timeout = 0 },
	} {
		cfg := good
		change(&cfg)
		if _, err := NewEvalHandler(cfg); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func evalFilesBody(t *testing.T, script string, files []evalapi.File) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"script": script, "files": files})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// invariant: HOME-928-2
func TestEvalAttachmentsAreFrozenDataInQuickJS(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	before := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	t.Cleanup(func() { otel.SetTracerProvider(before) })

	f := newEval(t, nil)
	f.router.fn = func(ctx context.Context, _ string, p RunPayload) (string, error) {
		return runQuickJS(ctx, p)
	}
	hostile := "private-name\"'}]);print('oops');//`${print(1)}\u2028\u2029</script>"
	csv, doc := "private-text,2\n"+hostile, `{"total":42}`
	files := []evalapi.File{
		{Name: hostile, MediaType: "text/csv", Text: &csv, Bytes: len(csv), Truncated: true},
		{Name: "data.json", MediaType: "application/json", Text: &doc, Bytes: len(doc)},
		{Name: "photo.png", MediaType: "image/png", Width: 2, Height: 3, Bytes: 3, Base64: "YWJj"},
		{Name: "large.jpg", MediaType: "image/jpeg", Width: 7, Height: 8, Bytes: 90000},
	}
	const script = `
const files = globalThis.ATTACHMENTS;
const [csv, doc, photo, large] = files;
const d = Object.getOwnPropertyDescriptor(globalThis, "ATTACHMENTS");
print(Object.isFrozen(files), files.every(Object.isFrozen), d.writable, d.configurable);
print(JSON.parse(doc.text).total, csv.mediaType, csv.truncated, photo.width, photo.height, large.bytes, typeof large.base64);
print([csv.name, csv.text, photo.base64]);`
	rec := f.send(evalRequest(evalToken, evalFilesBody(t, script, files)))
	var result evalResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != 200 {
		t.Fatalf("eval: %d %s", rec.Code, rec.Body)
	}
	lines := strings.Split(strings.TrimSpace(result.Output), "\n")
	if len(lines) != 3 || lines[0] != "true true false false" || lines[1] != "42 text/csv true 2 3 90000 undefined" {
		t.Fatalf("unexpected output: %q", result.Output)
	}
	var values []string
	if err := json.Unmarshal([]byte(lines[2]), &values); err != nil || !slices.Equal(values, []string{hostile, csv, "YWJj"}) {
		t.Errorf("attachment data changed: %v %q", err, values)
	}
	p := f.router.payload[0]
	if len(p.Endpoints) != 0 || strings.ContainsAny(p.Script, "\u2028\u2029") || strings.Contains(p.Script, "</script>") {
		t.Error("expected escaped JSON and no endpoints")
	}
	f.router.fn = func(context.Context, string, RunPayload) (string, error) {
		return "", &RouterError{Kind: "script_error", Message: hostile + csv + "YWJj"}
	}
	failed := f.send(evalRequest(evalToken, evalFilesBody(t, script, files)))
	seen := f.log.String() + failed.Body.String()
	for _, span := range recorder.Ended() {
		for _, a := range span.Attributes() {
			seen += " " + string(a.Key) + "=" + a.Value.Emit()
		}
	}
	for _, private := range []string{"private-name", "private-text", "YWJj", "photo.png"} {
		if strings.Contains(seen, private) {
			t.Errorf("attachment leaked in telemetry or error: %q", private)
		}
	}
	for _, want := range []string{`"file_count":4`, `"file_bytes":`, "files.count=4", "files.bytes=", "Script execution failed."} {
		if !strings.Contains(seen, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestEvalRejectsInvalidFilesBeforeCreatingAChild(t *testing.T) {
	text := func(n int) evalapi.File {
		value := strings.Repeat("x", n)
		return evalapi.File{Name: "SECRET", MediaType: "text/plain", Bytes: n, Text: &value}
	}
	image := evalapi.File{Name: "SECRET", MediaType: "image/png", Bytes: 3, Base64: "YWJj"}
	body := func(files ...evalapi.File) string { return evalFilesBody(t, "1", files) }
	const prefix = `{"script":"1","files":`
	for name, bad := range map[string]string{
		"object":           prefix + `{}}`,
		"null":             prefix + `null}`,
		"unknown field":    prefix + `[{"name":"x","media_type":"text/plain","bytes":0,"text":"","SECRET":1}]}`,
		"missing bytes":    prefix + `[{"name":"SECRET","media_type":"text/plain","text":""}]}`,
		"mismatch":         prefix + `[{"name":"SECRET","media_type":"text/plain","bytes":0,"text":"abc"}]}`,
		"nine files":       body(text(0), text(0), text(0), text(0), image, image, image, image, image),
		"five texts":       body(text(1), text(1), text(1), text(1), text(1)),
		"five images":      body(image, image, image, image, image),
		"long text":        body(text(32<<10 + 1)),
		"text total":       body(text(32<<10), text(32<<10), text(1)),
		"image total":      body(evalapi.File{Name: "SECRET", MediaType: "image/png", Bytes: 3_000_000}, evalapi.File{Name: "y", MediaType: "image/png", Bytes: 3_000_000}),
		"both":             prefix + `[{"name":"SECRET","media_type":"image/png","bytes":3,"base64":"YWJj","text":"abc"}]}`,
		"base64":           prefix + `[{"name":"SECRET","media_type":"image/png","bytes":3,"base64":"****"}]}`,
		"image size":       prefix + `[{"name":"SECRET","media_type":"image/png","bytes":2,"base64":"YWJj"}]}`,
		"large image data": body(evalapi.File{Name: "SECRET", MediaType: "image/png", Bytes: 65537, Base64: base64.StdEncoding.EncodeToString(make([]byte, 65537))}),
		"negative width":   prefix + `[{"name":"SECRET","media_type":"image/png","bytes":3,"width":-1,"height":2}]}`,
		"script":           evalFilesBody(t, strings.Repeat("a", maxEvalScriptBytes+1), []evalapi.File{image}),
		"body":             body(image) + strings.Repeat(" ", maxEvalBodyBytes),
	} {
		t.Run(name, func(t *testing.T) {
			f := newEval(t, nil)
			rec := f.send(evalRequest(evalToken, bad))
			if rec.Code != 400 || len(f.control.order()) != 0 || strings.Contains(rec.Body.String()+f.log.String(), "SECRET") {
				t.Errorf("status %d, body %s, calls %v", rec.Code, rec.Body, f.control.order())
			}
		})
	}
}

// The router encodes the script as JSON a second time. Exercise the largest
// escape expansion, including the script, file names and four inline images.
func TestEvalFullTurnFitsChildRequest(t *testing.T) {
	text := strings.Repeat("<", 32<<10)
	empty := ""
	file := evalapi.File{Name: strings.Repeat("&", 324), MediaType: "text/plain", Text: &text, Bytes: len(text)}
	small := file
	small.Text, small.Bytes = &empty, 0
	image := evalapi.File{Name: file.Name, MediaType: "image/png", Bytes: evalapi.MaxImageBytes, Base64: base64.StdEncoding.EncodeToString(make([]byte, evalapi.MaxImageBytes))}
	const printCount = "print(ATTACHMENTS.length); //"
	body := evalFilesBody(t, printCount+strings.Repeat(">", maxEvalScriptBytes-len(printCount)), []evalapi.File{file, file, small, small, image, image, image, image})
	f := newEval(t, nil)
	if rec := f.send(evalRequest(evalToken, body)); rec.Code != 200 {
		t.Fatalf("full turn (%d bytes): %d %s", len(body), rec.Code, rec.Body)
	}
	wire, err := json.Marshal(f.router.payload[0])
	if err != nil || len(wire) > 1<<20 {
		t.Fatalf("child request: %d bytes, %v", len(wire), err)
	}
	if output, err := runQuickJS(t.Context(), f.router.payload[0]); err != nil || output != "8\n" {
		t.Errorf("full turn in QuickJS: %q, %v", output, err)
	}
}
