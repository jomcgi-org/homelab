package observe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// maxAPIBody bounds one answer of Kubernetes or Prometheus. A log read asks for
// at most 4 MiB.
const maxAPIBody = 5 << 20

// errTooLarge is an answer over maxAPIBody. A retry cannot help.
var errTooLarge = errors.New("answer too large")

func readAnswer(body io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(body, maxAPIBody+1))
	if len(b) > maxAPIBody {
		return nil, errTooLarge
	}
	return b, err
}

// Kind is one resource kind k8s_get may read.
type Kind struct {
	// Group and Version name the API; Group "" is the core API.
	Group, Version, Resource string
	Namespaced               bool
}

// Kinds is the allowlist of kinds k8s_get reads. Secrets, ConfigMaps and
// service account tokens are never here, and the ClusterRole grants none
// of them.
var Kinds = map[string]Kind{
	"pods":         {"", "v1", "pods", true},
	"events":       {"", "v1", "events", true},
	"nodes":        {"", "v1", "nodes", false},
	"deployments":  {"apps", "v1", "deployments", true},
	"statefulsets": {"apps", "v1", "statefulsets", true},
	"daemonsets":   {"apps", "v1", "daemonsets", true},
	"jobs":         {"batch", "v1", "jobs", true},
	"cronjobs":     {"batch", "v1", "cronjobs", true},
	"applications": {"argoproj.io", "v1alpha1", "applications", true},
	"workerpools":  {"ate.dev", "v1", "workerpools", true},
	"stages":       {"kargo.akuity.io", "v1alpha1", "stages", true},
	"freight":      {"kargo.akuity.io", "v1alpha1", "freights", true},
	"promotions":   {"kargo.akuity.io", "v1alpha1", "promotions", true},
	"warehouses":   {"kargo.akuity.io", "v1alpha1", "warehouses", true},
}

// KindNames is the sorted list of Kinds keys, for the tool schema.
var KindNames = []string{
	"applications", "cronjobs", "daemonsets", "deployments", "events", "freight",
	"jobs", "nodes", "pods", "promotions", "stages", "statefulsets", "warehouses", "workerpools",
}

// Kube reads the Kubernetes API with the server's service account.
type Kube struct {
	// Host is the API server URL; Client carries its TLS and token.
	Host   string
	Client *http.Client
}

// ErrNotFound is a 404 from the API.
var ErrNotFound = errors.New("not found")

// Get reads path (from the API root) with query q into out.
func (k *Kube) Get(ctx context.Context, path string, q url.Values, out any) error {
	b, err := k.raw(ctx, path, q)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func (k *Kube) raw(ctx context.Context, path string, q url.Values) ([]byte, error) {
	u := strings.TrimRight(k.Host, "/") + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := k.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := readAnswer(resp.Body)
	if err != nil {
		return nil, err
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, ErrNotFound
	case resp.StatusCode != http.StatusOK:
		var st struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(b, &st)
		return nil, &APIError{Status: resp.StatusCode, Message: st.Message}
	}
	return b, nil
}

// APIError is a non-OK API answer. Its message is the API's, for the model.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return fmt.Sprintf("kubernetes API %d: %s", e.Status, e.Message) }

// Path is the API path of kind k, in namespace ns, of the object name ("" lists).
func (k Kind) Path(ns, name string) string {
	var b strings.Builder
	if k.Group == "" {
		b.WriteString("/api/" + k.Version)
	} else {
		b.WriteString("/apis/" + k.Group + "/" + k.Version)
	}
	if k.Namespaced {
		b.WriteString("/namespaces/" + url.PathEscape(ns))
	}
	b.WriteString("/" + k.Resource)
	if name != "" {
		b.WriteString("/" + url.PathEscape(name))
	}
	return b.String()
}

var (
	dnsName  = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
	selector = regexp.MustCompile(`^[A-Za-z0-9._/=,!-]{1,200}$`)
)

// ValidName reports whether s is a Kubernetes object or namespace name.
func ValidName(s string) bool { return dnsName.MatchString(s) }

// ValidSelector reports whether s is a simple label selector: key=value,
// key!=value, key and !key terms joined by commas.
func ValidSelector(s string) bool { return selector.MatchString(s) }

// Namespaces is the namespace allowlist.
type Namespaces map[string]bool

// NewNamespaces builds the allowlist from names.
func NewNamespaces(names []string) Namespaces {
	n := Namespaces{}
	for _, s := range names {
		if s = strings.TrimSpace(s); s != "" {
			n[s] = true
		}
	}
	return n
}

// Check refuses a namespace outside the allowlist.
func (n Namespaces) Check(ns string) error {
	if ns == "" {
		return &ParamError{"namespace", "is required"}
	}
	if !n[ns] {
		return &ParamError{"namespace", fmt.Sprintf("%q is not in the allowlist: %s", ns, strings.Join(n.List(), ", "))}
	}
	return nil
}

// List is the sorted allowlist.
func (n Namespaces) List() []string {
	out := make([]string, 0, len(n))
	for s := range n {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// ParamError is an argument the model can fix.
type ParamError struct{ Param, Message string }

func (e *ParamError) Error() string { return e.Param + ": " + e.Message }
