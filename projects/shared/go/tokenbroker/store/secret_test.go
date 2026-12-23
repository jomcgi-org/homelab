package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func TestSecretStorePerGrant(t *testing.T) {
	s := &SecretStore{Client: fake.NewSimpleClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: SecretName("one"), Namespace: "embervm"}}, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: SecretName("two"), Namespace: "embervm"}}), Namespace: "embervm"}
	first := Grant{Name: "one", ProviderName: "provider", LastRefresh: time.Unix(10, 0).UTC(), TokenBundle: TokenBundle{AccessToken: "access", RefreshToken: "refresh"}}
	if err := s.SaveGrant(first); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveGrant(Grant{Name: "two", ProviderName: "provider", LastRefresh: time.Unix(11, 0).UTC(), TokenBundle: TokenBundle{AccessToken: "other"}}); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadGrant("one")
	if err != nil || got.TokenBundle.AccessToken != "access" || got.ProviderName != "" {
		t.Fatalf("LoadGrant() = %+v, %v", got, err)
	}
	if err = s.SaveGrantIfNewer(Grant{Name: "one", LastRefresh: time.Unix(9, 0).UTC(), TokenBundle: TokenBundle{AccessToken: "stale"}}); !errors.Is(err, ErrGrantNotNewer) {
		t.Fatalf("stale SaveGrantIfNewer error = %v, want ErrGrantNotNewer", err)
	}
	got, err = s.LoadGrant("one")
	if err != nil || got.TokenBundle.AccessToken != "access" {
		t.Fatalf("stale SaveGrantIfNewer overwrote grant: %+v, %v", got, err)
	}
}

func TestSecretStoreNamePrefix(t *testing.T) {
	if got := (&SecretStore{}).SecretName("g"); got != "embervm-oauth-grant-g" {
		t.Fatalf("default SecretName = %q", got)
	}
	client := fake.NewSimpleClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "factory-grant-g", Namespace: "factory"}})
	s := &SecretStore{Client: client, Namespace: "factory", NamePrefix: "factory-grant-"}
	if err := s.SaveGrant(Grant{Name: "g", LastRefresh: time.Unix(10, 0).UTC(), TokenBundle: TokenBundle{AccessToken: "a"}}); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadGrant("g")
	if err != nil || got.TokenBundle.AccessToken != "a" {
		t.Fatalf("LoadGrant() = %+v, %v", got, err)
	}
	if _, err := (&SecretStore{Client: client, Namespace: "factory"}).LoadGrant("g"); err == nil || !strings.Contains(err.Error(), `"embervm-oauth-grant-g" not found`) {
		t.Fatalf("default prefix: error = %v, want the name of the missing Secret", err)
	}
}

func TestSecretStoreOrdersLoginBeforeRotation(t *testing.T) {
	st := &SecretStore{Client: fake.NewSimpleClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: SecretName("one"), Namespace: "test"}}), Namespace: "test"}
	now := time.Now().UTC()
	old := Grant{Name: "one", LoginID: "old-login", LoginGeneration: 7, LoginAt: now.Add(time.Hour), LastRefresh: now.Add(time.Hour), TokenBundle: TokenBundle{RefreshToken: "old-refresh"}}
	if err := st.SaveGrant(old); err != nil {
		t.Fatal(err)
	}
	login := Grant{Name: "one", LoginID: "new-login", LoginGeneration: 8, LoginAt: now, LastRefresh: now, TokenBundle: TokenBundle{RefreshToken: "new-refresh"}}
	if err := st.SaveGrantIfNewer(login); err != nil {
		t.Fatal("an older authorization with a later refresh timestamp blocked the login")
	}
	loaded, err := st.LoadGrant("one")
	if err != nil || loaded.LoginID != login.LoginID || loaded.LoginGeneration != 8 || !loaded.LoginAt.Equal(login.LoginAt) {
		t.Fatal("Secret did not retain the login identity")
	}
	old.LastRefresh = now.Add(2 * time.Hour)
	if err := st.SaveGrantIfNewer(old); !errors.Is(err, ErrGrantNotNewer) {
		t.Fatal("late old-login rotation replaced the new authorization")
	}
	rotated := loaded
	rotated.LastRefresh = now.Add(time.Second)
	rotated.TokenBundle.RefreshToken = "rotated-new-refresh"
	if err := st.SaveGrantIfNewer(rotated); err != nil {
		t.Fatal("rotation within the new login was rejected")
	}
	if err := st.SaveGrantIfNewer(login); !errors.Is(err, ErrGrantNotNewer) {
		t.Fatal("exchanged credentials replaced an already-rotated login")
	}
}

// Model the API server's resourceVersion check; the client-go fake tracker
// does not reject stale Secret updates. Both initial GETs read revision 1.
type concurrentSecretTransport struct {
	mu       sync.Mutex
	secret   *corev1.Secret
	reads    int
	readBoth chan struct{}
}

func (s *concurrentSecretTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	status := http.StatusOK
	if r.Method == http.MethodGet {
		s.mu.Lock()
		body, _ = json.Marshal(s.secret)
		s.reads++
		wait := s.reads <= 2
		if s.reads == 2 {
			close(s.readBoth)
		}
		s.mu.Unlock()
		if wait {
			select {
			case <-s.readBoth:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
	} else {
		var proposed corev1.Secret
		if err := json.NewDecoder(r.Body).Decode(&proposed); err != nil {
			return nil, err
		}
		s.mu.Lock()
		if proposed.ResourceVersion != s.secret.ResourceVersion {
			status = http.StatusConflict
			body = []byte(`{"apiVersion":"v1","kind":"Status","status":"Failure","reason":"Conflict","code":409}`)
		} else {
			proposed.ResourceVersion = "2"
			s.secret = &proposed
			body, _ = json.Marshal(s.secret)
		}
		s.mu.Unlock()
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
}

func TestConcurrentLoginGenerationUsesSecretCAS(t *testing.T) {
	now := time.Now().UTC()
	transport := &concurrentSecretTransport{
		secret: &corev1.Secret{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
			ObjectMeta: metav1.ObjectMeta{Name: SecretName("one"), Namespace: "test", ResourceVersion: "1"},
			Data:       data(Grant{LoginID: "old", LoginGeneration: 7, LoginAt: now.Add(time.Hour), LastRefresh: now}),
		},
		readBoth: make(chan struct{}),
	}
	client, err := kubernetes.NewForConfig(&rest.Config{
		Host:          "https://kube.invalid",
		Transport:     transport,
		ContentConfig: rest.ContentConfig{ContentType: "application/json", AcceptContentTypes: "application/json"},
	})
	if err != nil {
		t.Fatal(err)
	}
	st := &SecretStore{Client: client, Namespace: "test"}
	first := Grant{Name: "one", LoginID: "first", LoginGeneration: 8, LoginAt: now, LastRefresh: now}
	second := first
	second.LoginID, second.LoginAt = "second", now.Add(-time.Hour)
	result := make(chan error, 2)
	go func() { result <- st.SaveGrantIfNewer(first) }()
	go func() { result <- st.SaveGrantIfNewer(second) }()
	successes, conflicts := 0, 0
	for range 2 {
		switch err := <-result; {
		case err == nil:
			successes++
		case apierrors.IsConflict(err):
			conflicts++
		default:
			t.Fatal("unexpected persistence result")
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatal("concurrent logins both installed the same generation")
	}
	saved, err := st.LoadGrant("one")
	if err != nil || saved.LoginGeneration != 8 {
		t.Fatal("winning generation was not durable")
	}
	loser := first
	if saved.LoginID == first.LoginID {
		loser = second
	}
	loser.LastRefresh = now.Add(24 * time.Hour)
	if err := st.SaveGrantIfNewer(loser); !errors.Is(err, ErrGrantNotNewer) {
		t.Fatal("a losing identity replaced the durable winner of its generation")
	}
}

// Without a readable version the store cannot tell which grant is newer.
func TestUnreadableVersionFailsClosed(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for name, stored := range map[string]map[string]string{
		"negative generation":      {"login_id": "a", "login_at": now, "login_generation": "-1"},
		"generation above 64 bits": {"login_id": "a", "login_at": now, "login_generation": "18446744073709551616"},
		"generation is text":       {"login_id": "a", "login_at": now, "login_generation": "invalid"},
		"login time is text":       {"login_id": "a", "login_at": "invalid", "login_generation": "1"},
		"refresh time is text":     {"last_refresh": "invalid"},
		"login without a time":     {"login_id": "a", "login_generation": "1"},
		"time without a login":     {"login_at": now},
		"generation without login": {"login_generation": "1"},
	} {
		t.Run(name, func(t *testing.T) {
			raw := map[string][]byte{"refresh_token": []byte("stored")}
			for key, value := range stored {
				raw[key] = []byte(value)
			}
			st := storeWith(raw)
			if got, err := st.LoadGrant("one"); err == nil {
				t.Fatalf("LoadGrant() = %+v, want an error", got)
			}
			login := Grant{Name: "one", LoginID: "b", LoginGeneration: math.MaxUint64, LoginAt: time.Now(), LastRefresh: time.Now()}
			if err := st.SaveGrantIfNewer(login); err == nil || errors.Is(err, ErrGrantNotNewer) {
				t.Fatalf("SaveGrantIfNewer() = %v, want the read error", err)
			}
			secret, err := st.Client.CoreV1().Secrets("test").Get(t.Context(), SecretName("one"), metav1.GetOptions{})
			if err != nil || string(secret.Data["refresh_token"]) != "stored" {
				t.Fatal("a grant with an unreadable version was replaced")
			}
		})
	}
}

func TestCompareGrantVersion(t *testing.T) {
	now := time.Now()
	grant := func(id string, generation uint64, refreshed time.Duration) Grant {
		return Grant{LoginID: id, LoginGeneration: generation, LastRefresh: now.Add(refreshed)}
	}
	for _, tc := range []struct {
		name string
		a, b Grant
		want int
	}{
		{"the same grant", grant("a", 1, 0), grant("a", 1, 0), 0},
		{"a later rotation of one login", grant("a", 1, 1), grant("a", 1, 0), 1},
		{"a later login with an earlier refresh", grant("b", 2, 0), grant("a", 1, 1), 1},
		{"two logins of one generation", grant("b", 2, 1), grant("a", 2, 0), 0},
	} {
		if ab, ba := CompareGrantVersion(tc.a, tc.b), CompareGrantVersion(tc.b, tc.a); ab != tc.want || ba != -tc.want {
			t.Errorf("%s: compared to %d and %d in reverse, want %d", tc.name, ab, ba, tc.want)
		}
	}
}

type stalledTransport struct{ operation string }

func (s stalledTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodGet && s.operation != "load" {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"apiVersion":"v1","kind":"Secret","metadata":{"name":"embervm-oauth-grant-one","namespace":"test"},"data":{}}`)),
		}, nil
	}
	<-r.Context().Done()
	return nil, r.Context().Err()
}

func TestSecretRequestsHaveDeadlines(t *testing.T) {
	for _, operation := range []string{"load", "save", "save-if-newer"} {
		t.Run(operation, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client, err := kubernetes.NewForConfig(&rest.Config{Host: "https://kube.invalid", Transport: stalledTransport{operation: operation}})
				if err != nil {
					t.Fatal(err)
				}
				st := &SecretStore{Client: client, Namespace: "test"}
				start := time.Now()
				switch operation {
				case "load":
					_, err = st.LoadGrant("one")
				case "save":
					err = st.SaveGrant(Grant{Name: "one"})
				case "save-if-newer":
					err = st.SaveGrantIfNewer(Grant{Name: "one"})
				}
				if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != RequestTimeout {
					t.Fatal("Secret request did not stop at its deadline")
				}
			})
		})
	}
}

// A refusal can quote the Secret, for example an admission policy or a proxy
// that repeats the request. The credential must not reach a log line.
func TestRefusalsHideTheServerMessage(t *testing.T) {
	const quoted = "denied object with refresh_token live-refresh"
	status := func(code int, reason string) string {
		return fmt.Sprintf(`{"apiVersion":"v1","kind":"Status","status":"Failure","reason":%q,"code":%d,"message":%q}`, reason, code, quoted)
	}
	for _, tc := range []struct {
		name, contentType, body string
		code                    int
		is                      func(error) bool
		want                    string
	}{
		{"conflict", "application/json", status(409, "Conflict"), 409, apierrors.IsConflict, "409 Conflict"},
		{"admission", "application/json", status(422, "Invalid"), 422, apierrors.IsInvalid, "422 Unprocessable Entity"},
		{"admission with its own reason", "application/json", status(403, quoted), 403, apierrors.IsForbidden, "403 Forbidden"},
		{"proxy", "text/plain", quoted, 502, apierrors.IsInternalError, "502 Bad Gateway"},
	} {
		for _, method := range []string{http.MethodGet, http.MethodPut} {
			t.Run(tc.name+" "+method, func(t *testing.T) {
				st := storeOver(t, func(r *http.Request) (*http.Response, error) {
					if r.Method != method {
						return answer(http.StatusOK, "application/json", `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"embervm-oauth-grant-one","namespace":"test"}}`), nil
					}
					return answer(tc.code, tc.contentType, tc.body), nil
				})
				errs := map[string]error{"save": st.SaveGrant(Grant{Name: "one"}), "save if newer": st.SaveGrantIfNewer(Grant{Name: "one"})}
				if method == http.MethodGet {
					_, errs["load"] = st.LoadGrant("one")
				}
				for operation, err := range errs {
					if !tc.is(err) {
						t.Fatalf("%s: the reason is lost: %v", operation, err)
					}
					if text := fmt.Sprintf("%v %#v", err, err); strings.Contains(text, "live-refresh") || !strings.Contains(text, tc.want) {
						t.Fatalf("%s error = %q, want the status code only", operation, text)
					}
				}
			})
		}
	}

	st := storeOver(t, func(*http.Request) (*http.Response, error) { return nil, errors.New("connection refused") })
	if _, err := st.LoadGrant("one"); err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("error of a request without an answer = %v, want its text", err)
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func storeOver(t *testing.T, transport transportFunc) *SecretStore {
	t.Helper()
	client, err := kubernetes.NewForConfig(&rest.Config{Host: "https://kube.invalid", Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	return &SecretStore{Client: client, Namespace: "test"}
}

func answer(code int, contentType, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": []string{contentType}}, Body: io.NopCloser(strings.NewReader(body))}
}

func storeWith(data map[string][]byte) *SecretStore {
	return &SecretStore{Namespace: "test", Client: fake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: SecretName("one"), Namespace: "test"}, Data: data,
	})}
}

// An expiry that RFC 3339 cannot hold must not make the grant unreadable: every
// refresh and every new login reads it first.
func TestGrantSurvivesTheSecret(t *testing.T) {
	now := time.Now().UTC().Round(0)
	grant := Grant{Name: "one", LoginID: "login", LoginGeneration: 12, LoginAt: now, LastRefresh: now, TokenBundle: TokenBundle{
		IDToken: "id", AccessToken: "access", RefreshToken: "refresh", AccountID: "account", LastRefresh: now,
	}}
	for name, tc := range map[string]struct{ saved, loaded time.Time }{
		"expiry":                  {now.Add(time.Hour), now.Add(time.Hour)},
		"no expiry":               {},
		"expiry after year 9999":  {now.AddDate(30000, 0, 0), time.Time{}},
		"expiry before year zero": {now.AddDate(-30000, 0, 0), time.Time{}},
	} {
		t.Run(name, func(t *testing.T) {
			st := storeWith(nil)
			grant.TokenBundle.ExpiresAt = tc.saved
			if err := st.SaveGrantIfNewer(grant); err != nil {
				t.Fatal(err)
			}
			grant.TokenBundle.ExpiresAt = tc.loaded
			if got, err := st.LoadGrant("one"); err != nil || got != grant {
				t.Fatalf("LoadGrant() = %+v, %v; want %+v", got, err, grant)
			}
		})
	}
}

// The store reads each Secret with a readable version. It can write that grant
// and read it back.
func FuzzGrantSecret(f *testing.F) {
	f.Add("login", "7", "2026-12-23T10:00:00Z", "2026-12-23T10:00:00.5Z", "2027-01-02T10:00:00Z", "access")
	f.Add("", "", "", "", "", "")
	f.Add("", "", "0001-01-01T00:00:00Z", "2026-12-23T10:00:00+14:00", "31996-01-01T00:00:00Z", "\x00\xff")
	f.Fuzz(func(t *testing.T, loginID, generation, loginAt, lastRefresh, expiresAt, token string) {
		raw := map[string][]byte{
			"login_id": []byte(loginID), "login_generation": []byte(generation), "login_at": []byte(loginAt),
			"last_refresh": []byte(lastRefresh), "expires_at": []byte(expiresAt),
			"id_token": []byte(token), "access_token": []byte(token), "refresh_token": []byte(token), "account_id": []byte(token),
		}
		_, unreadable := grantVersion(raw)
		st := storeWith(raw)
		loaded, err := st.LoadGrant("one")
		if (err == nil) != (unreadable == nil) {
			t.Fatalf("LoadGrant() error = %v, want %v", err, unreadable)
		}
		if err != nil {
			return
		}
		expiry, _ := time.Parse(time.RFC3339Nano, expiresAt)
		if loaded.LoginID != loginID || loaded.TokenBundle.AccessToken != token || loaded.TokenBundle.RefreshToken != token || !loaded.TokenBundle.ExpiresAt.Equal(expiry) {
			t.Fatalf("LoadGrant() = %+v, want the stored values", loaded)
		}
		if loginID != "" || !loaded.LastRefresh.IsZero() {
			if err := st.SaveGrantIfNewer(loaded); !errors.Is(err, ErrGrantNotNewer) {
				t.Fatalf("a save of the stored version = %v, want ErrGrantNotNewer", err)
			}
		}
		next := loaded
		next.LastRefresh = loaded.LastRefresh.Add(time.Second)
		next.TokenBundle.RefreshToken = "next"
		// RFC 3339 holds years 0 to 9999. The broker's clock stays inside.
		readable := func(stamp time.Time) bool { return stamp.UTC().Year() >= 0 && stamp.UTC().Year() <= 9999 }
		if !readable(next.LastRefresh) || !readable(next.LoginAt) {
			return
		}
		if err := st.SaveGrantIfNewer(next); err != nil {
			t.Fatalf("save of a newer rotation: %v", err)
		}
		got, err := st.LoadGrant("one")
		if err != nil {
			t.Fatalf("the store cannot read the grant that it wrote: %v", err)
		}
		if CompareGrantVersion(got, next) != 0 || got.TokenBundle.RefreshToken != "next" {
			t.Fatalf("LoadGrant() after the save = %+v, want %+v", got, next)
		}
		if want := next.TokenBundle.ExpiresAt; readable(want) && !got.TokenBundle.ExpiresAt.Equal(want) {
			t.Fatalf("expiry after the save = %v, want %v", got.TokenBundle.ExpiresAt, want)
		}
	})
}
