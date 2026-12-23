package store

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

type TokenBundle struct {
	IDToken      string    `json:"id_token"`
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	AccountID    string    `json:"account_id"`
	LastRefresh  time.Time `json:"last_refresh"`
	ExpiresAt    time.Time `json:"expires_at"`
}
type Grant struct {
	Name         string
	ProviderName string
	// LoginGeneration is allocated from the stored grant, with the Secret's
	// resourceVersion fencing concurrent writes. LoginAt is diagnostic only.
	LoginID         string
	LoginGeneration uint64
	LoginAt         time.Time
	TokenBundle     TokenBundle
	LastRefresh     time.Time
}
type Store interface {
	LoadGrant(string) (Grant, error)
	SaveGrant(Grant) error
	SaveGrantIfNewer(Grant) error
}

type SecretStore struct {
	Client    kubernetes.Interface
	Namespace string
	Context   context.Context
	// NamePrefix names each grant's Secret as NamePrefix+grant. Empty keeps
	// DefaultSecretPrefix.
	NamePrefix string
}

// DefaultSecretPrefix is the grant Secret name prefix of the retired EmberVM
// broker. The factory broker sets its own NamePrefix.
const DefaultSecretPrefix = "embervm-oauth-grant-"

// RequestTimeout bounds each read or read/update operation on a grant Secret or
// the quota ConfigMap.
const RequestTimeout = 10 * time.Second

// CompareGrantVersion orders logins first, then rotations within a login.
// A late refresh from an older login cannot replace a newer authorization.
func CompareGrantVersion(a, b Grant) int {
	if a.LoginGeneration < b.LoginGeneration {
		return -1
	}
	if a.LoginGeneration > b.LoginGeneration {
		return 1
	}
	// Concurrent logins may propose the same next generation. Only the first
	// Secret update can win; a different identity cannot rotate that winner.
	if a.LoginID != b.LoginID {
		return 0
	}
	return a.LastRefresh.Compare(b.LastRefresh)
}

func grantVersion(data map[string][]byte) (Grant, error) {
	g := Grant{LoginID: string(data["login_id"])}
	if raw := string(data["login_generation"]); raw != "" {
		generation, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return Grant{}, errors.New("invalid stored login generation")
		}
		g.LoginGeneration = generation
	}
	for key, dest := range map[string]*time.Time{"login_at": &g.LoginAt, "last_refresh": &g.LastRefresh} {
		if len(data[key]) == 0 {
			continue
		}
		stamp, err := time.Parse(time.RFC3339Nano, string(data[key]))
		if err != nil {
			return Grant{}, errors.New("invalid stored grant version")
		}
		*dest = stamp
	}
	if (g.LoginID == "") != g.LoginAt.IsZero() || (g.LoginGeneration != 0 && g.LoginID == "") {
		return Grant{}, errors.New("incomplete stored login version")
	}
	return g, nil
}

func (s *SecretStore) ctx() context.Context {
	if s.Context != nil {
		return s.Context
	}
	return context.Background()
}

// SecretName is the grant Secret name under DefaultSecretPrefix.
func SecretName(name string) string { return DefaultSecretPrefix + name }

// SecretName is the grant Secret name under this store's prefix.
func (s *SecretStore) SecretName(name string) string {
	if s.NamePrefix == "" {
		return SecretName(name)
	}
	return s.NamePrefix + name
}

// refusedError is a refusal by the API server without the server's text, which
// can quote the Secret in its message and in its reason. errors.Is and the
// apierrors predicates still see the cause.
type refusedError struct {
	cause error
	code  int
}

func (e *refusedError) Error() string {
	return fmt.Sprintf("API server refused the grant Secret request: %d %s", e.code, http.StatusText(e.code))
}

func (e *refusedError) Unwrap() error { return e.cause }

func hideRefusal(err error) error {
	var refusal apierrors.APIStatus
	if !errors.As(err, &refusal) {
		return err
	}
	return &refusedError{cause: err, code: int(refusal.Status().Code)}
}

func (s *SecretStore) get(ctx context.Context, name string) (*corev1.Secret, error) {
	secret, err := s.Client.CoreV1().Secrets(s.Namespace).Get(ctx, s.SecretName(name), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("chart-managed OAuth Secret %q not found", s.SecretName(name))
	}
	return secret, hideRefusal(err)
}

// put writes the grant over the Secret that get returned. The API server
// refuses it when another writer changed the Secret since.
func (s *SecretStore) put(ctx context.Context, secret *corev1.Secret, g Grant) error {
	secret.Data = data(g)
	_, err := s.Client.CoreV1().Secrets(s.Namespace).Update(ctx, secret, metav1.UpdateOptions{})
	return hideRefusal(err)
}

func (s *SecretStore) LoadGrant(name string) (Grant, error) {
	return s.LoadGrantContext(s.ctx(), name)
}

func (s *SecretStore) LoadGrantContext(ctx context.Context, name string) (Grant, error) {
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	secret, err := s.get(ctx, name)
	if err != nil {
		return Grant{}, err
	}
	g, err := grantVersion(secret.Data)
	if err != nil {
		return Grant{}, err
	}
	g.Name = name
	g.TokenBundle = TokenBundle{
		IDToken:      string(secret.Data["id_token"]),
		AccessToken:  string(secret.Data["access_token"]),
		RefreshToken: string(secret.Data["refresh_token"]),
		AccountID:    string(secret.Data["account_id"]),
		LastRefresh:  g.LastRefresh,
	}
	// An unreadable expiry counts as unknown: the next refresh replaces it. An
	// error here would also stop a new device login, which reads the grant first.
	g.TokenBundle.ExpiresAt, _ = time.Parse(time.RFC3339Nano, string(secret.Data["expires_at"]))
	return g, nil
}

func data(g Grant) map[string][]byte {
	b := g.TokenBundle
	return map[string][]byte{
		"id_token":         []byte(b.IDToken),
		"access_token":     []byte(b.AccessToken),
		"refresh_token":    []byte(b.RefreshToken),
		"account_id":       []byte(b.AccountID),
		"last_refresh":     []byte(g.LastRefresh.UTC().Format(time.RFC3339Nano)),
		"expires_at":       []byte(b.ExpiresAt.UTC().Format(time.RFC3339Nano)),
		"login_id":         []byte(g.LoginID),
		"login_generation": []byte(strconv.FormatUint(g.LoginGeneration, 10)),
		"login_at":         []byte(g.LoginAt.UTC().Format(time.RFC3339Nano)),
	}
}

func (s *SecretStore) SaveGrant(g Grant) error {
	ctx, cancel := context.WithTimeout(s.ctx(), RequestTimeout)
	defer cancel()
	current, err := s.get(ctx, g.Name)
	if err != nil {
		return err
	}
	return s.put(ctx, current, g)
}

var ErrGrantNotNewer = errors.New("grant_not_newer")

func (s *SecretStore) SaveGrantIfNewer(g Grant) error {
	return s.SaveGrantIfNewerContext(s.ctx(), g)
}

// SaveGrantIfNewerContext bounds both API requests for a persistence attempt.
func (s *SecretStore) SaveGrantIfNewerContext(ctx context.Context, g Grant) error {
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	current, err := s.get(ctx, g.Name)
	if err != nil {
		return err
	}
	previous, err := grantVersion(current.Data)
	if err != nil {
		return err
	}
	if (previous.LoginID != "" || !previous.LastRefresh.IsZero()) && CompareGrantVersion(g, previous) <= 0 {
		return ErrGrantNotNewer
	}
	return s.put(ctx, current, g)
}
