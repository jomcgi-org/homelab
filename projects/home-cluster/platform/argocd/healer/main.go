// Command healer recovers Argo CD Applications that stay stuck after a Git
// fix. It uses the stock Argo CD API with an account that holds only
// applications get and sync. Per stuck revision it tries a hard refresh,
// then terminate and sync, at most three times. The single writer reserves
// each attempt on its volume before it sends an API request.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

const (
	stateFile = "/state/budgets.json"
	api       = "http://argocd-server/api/v1/applications/"
)

var (
	client  = http.Client{Timeout: 45 * time.Second}
	metrics atomic.Value
)

type (
	source struct{ TargetRevision string }
	budget struct {
		Tries int
		Next  time.Time
	}
	history struct {
		Budgets                     map[string]budget
		Accepted, Failed, Recovered int
		Pending                     bool
		GaveUp                      bool
	}
	database    map[string]*history
	application struct {
		Metadata struct{ Name, ResourceVersion string }
		Spec     struct {
			Project    string
			Source     source
			Sources    []source
			SyncPolicy struct {
				SyncOptions []string
				Automated   *struct{ Enabled *bool }
			}
		}
		Operation *json.RawMessage
		Status    struct {
			Sync struct {
				Revision  string
				Revisions []string
				Status    string
			}
			Health         struct{ Status string }
			OperationState struct {
				Phase      string
				StartedAt  time.Time
				SyncResult struct {
					Resources []struct{ HookType, HookPhase string }
				}
			}
		}
	}
)

func request(method, address, body string, dest any) error {
	req, err := http.NewRequest(method, address, bytes.NewBufferString(body))
	if err != nil {
		return err
	}
	if strings.HasPrefix(address, api) || strings.HasPrefix(address, strings.TrimSuffix(api, "/")+"?") {
		req.Header.Set("Authorization", "Bearer "+os.Getenv("ARGO_TOKEN"))
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("HTTP %d", res.StatusCode)
	}
	if dest != nil {
		return json.NewDecoder(res.Body).Decode(dest)
	}
	return nil
}

// List and GetManifests both use the deployed server's Application informer.
// A direct Get can be newer than the snapshot available to the renderer.
func readSnapshot(path string, a *application) error {
	var list struct{ Items []application }
	address := strings.TrimSuffix(api, "/") + "?appNamespace=argocd&name=" + strings.TrimPrefix(path, api)
	if err := request("GET", address, "", &list); err != nil {
		return err
	}
	if len(list.Items) != 1 {
		return fmt.Errorf("expected one application snapshot")
	}
	*a = list.Items[0]
	return nil
}

func (d database) save(path string) {
	b, err := json.Marshal(d)
	if err == nil {
		err = os.WriteFile(path+".tmp", b, 0o600)
	}
	if err == nil {
		err = os.Rename(path+".tmp", path)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func (a application) revision() string {
	if len(a.Status.Sync.Revisions) > 0 {
		return strings.Join(a.Status.Sync.Revisions, ",")
	}
	return a.Status.Sync.Revision
}

func (a application) stuck() bool {
	p := a.Status.OperationState.Phase
	h := a.Status.Health.Status
	return p == "Running" || p == "Terminating" || ((p == "Failed" || p == "Error") && a.Status.Sync.Status != "Synced") || h == "Missing" || h == "Degraded"
}

// activeHook reports a sync hook that has not finished. Argo CD deletes
// running hooks when it terminates an operation, and the healer never deletes
// resources, so such an operation stays with a person.
func (a application) activeHook() bool {
	for _, r := range a.Status.OperationState.SyncResult.Resources {
		switch r.HookPhase {
		case "Succeeded", "Failed", "Error":
		default:
			if r.HookType != "" {
				return true
			}
		}
	}
	return false
}

// Joe accepted that the get + sync token can terminate an operation on the
// enrolled apps; the healer itself enforces the termination guard
// (https://factory-plan.jomcgi.dev/factory/issue/HOME-1595#comment-29387).
const (
	terminateAfter = time.Hour
	project        = "default"
)

// sameOperation compares the requested operation in two reads of an app.
func sameOperation(a, b application) bool {
	if a.Operation == nil || b.Operation == nil || !a.Status.OperationState.StartedAt.Equal(b.Status.OperationState.StartedAt) {
		return false
	}
	var x, y any
	if json.Unmarshal(*a.Operation, &x) != nil || json.Unmarshal(*b.Operation, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

// terminable checks a fresh read of the app just before a termination
// request. It refuses unless the read shows the same operation the healer
// chose, still Running, started at least an hour ago, with no running sync
// hook, in the expected project.
func terminable(chosen, fresh application, now time.Time) error {
	switch {
	case fresh.Spec.Project != project:
		return fmt.Errorf("application project changed")
	case chosen.revision() != fresh.revision():
		return fmt.Errorf("target revision changed")
	case !sameOperation(chosen, fresh):
		return fmt.Errorf("operation changed")
	case fresh.Status.OperationState.Phase != "Running":
		return fmt.Errorf("operation not running")
	case fresh.Status.OperationState.StartedAt.IsZero() || now.Sub(fresh.Status.OperationState.StartedAt) < terminateAfter:
		return fmt.Errorf("operation younger than %s", terminateAfter)
	case fresh.activeHook():
		return fmt.Errorf("sync hook still running")
	}
	return nil
}

func reserve(b budget, now time.Time) (budget, bool) {
	if b.Tries >= 3 || now.Before(b.Next) {
		return b, false
	}
	b.Next = now.Add((5 * time.Minute) << b.Tries)
	b.Tries++
	return b, true
}

// Render and sync the same reserved revision at every source position.
func checkedSync(path, rev string, a application) (string, error) {
	if rev == "" || a.revision() != rev || len(a.Spec.Sources) != len(a.Status.Sync.Revisions) {
		return "", fmt.Errorf("incomplete source revisions")
	}
	if a.Metadata.ResourceVersion == "" {
		return "", fmt.Errorf("missing application resource version")
	}
	for _, option := range a.Spec.SyncPolicy.SyncOptions {
		if option == "Force=true" || option == "Replace=true" {
			return "", fmt.Errorf("destructive sync option configured")
		}
	}
	q := url.Values{}
	payload := map[string]any{"prune": false, "retryStrategy": map[string]int{"limit": 0}, "strategy": map[string]any{"apply": map[string]bool{"force": false}}}
	if len(a.Spec.Sources) > 0 {
		return "", fmt.Errorf("multi-source render requires an isolated source copy")
	}
	q.Set("revision", rev)
	payload["revision"] = rev
	// The server resolves the configured targets for automated applications.
	// Admission checks the resulting operation before the controller can see it.
	auto := a.Spec.SyncPolicy.Automated
	if auto != nil && (auto.Enabled == nil || *auto.Enabled) {
		delete(payload, "revision")
	}
	payload["infos"] = []map[string]string{{"name": "healer-resource-version", "value": a.Metadata.ResourceVersion}}
	var render struct{ Manifests []string }
	if err := request("GET", path+"/manifests?"+q.Encode(), "", &render); err != nil {
		return "", err
	}
	if len(render.Manifests) == 0 {
		return "", fmt.Errorf("empty manifest set")
	}
	for _, raw := range render.Manifests {
		var resource struct {
			Kind     string
			Metadata struct{ Annotations map[string]string }
		}
		if err := json.Unmarshal([]byte(raw), &resource); err != nil {
			return "", err
		}
		if resource.Kind == "" || strings.HasSuffix(resource.Kind, "List") {
			return "", fmt.Errorf("unsupported manifest kind")
		}
		for _, option := range strings.Split(resource.Metadata.Annotations["argocd.argoproj.io/sync-options"], ",") {
			switch strings.TrimSpace(option) {
			case "Force=true", "Replace=true":
				return "", fmt.Errorf("destructive resource sync option")
			}
		}
	}
	body, err := json.Marshal(payload)
	return string(body), err
}

func heal(path, rev string, a application, attempt int) error {
	if attempt == 1 {
		return request("GET", path+"?refresh=hard", "", nil)
	}
	body, err := checkedSync(path, rev, a)
	if err != nil {
		return err
	}
	if a.Operation != nil {
		if a.Status.OperationState.Phase != "Terminating" {
			// Read again on every attempt, so a retry never acts on an
			// earlier attempt's view of the app.
			var fresh application
			if err := request("GET", path+"?appNamespace=argocd", "", &fresh); err != nil {
				return err
			}
			if err := terminable(a, fresh, time.Now()); err != nil {
				return err
			}
			if err := request("DELETE", path+"/operation", "", nil); err != nil {
				return err
			}
		}
		for i := 0; i < 12; i++ {
			if i > 0 {
				time.Sleep(5 * time.Second)
			}
			a = application{}
			if err := readSnapshot(path, &a); err != nil {
				return err
			}
			if a.Operation == nil {
				break
			}
		}
		if a.Operation != nil || a.revision() != rev {
			return fmt.Errorf("operation or revision changed")
		}
		body, err = checkedSync(path, rev, a)
		if err != nil {
			return err
		}
	}
	return request("POST", path+"/sync", body, nil)
}

// cycle heals each enrolled Application whose ArgoCDAppStuck alert fires.
// The account sees only enrolled Applications, so the list is the enrollment.
func cycle(d database, pathOnDisk string) error {
	var response struct {
		Status string
		Data   struct {
			Result []struct{ Metric struct{ Name string } }
		}
	}
	query := url.QueryEscape(`ALERTS{alertname="ArgoCDAppStuck",alertstate="firing"}`)
	if err := request("GET", "http://prometheus.prometheus:9090/api/v1/query?query="+query, "", &response); err != nil {
		return err
	}
	if response.Status != "success" {
		return fmt.Errorf("alert query failed")
	}
	active := map[string]bool{}
	for _, row := range response.Data.Result {
		active[row.Metric.Name] = true
	}
	var list struct{ Items []application }
	if err := request("GET", strings.TrimSuffix(api, "/")+"?appNamespace=argocd", "", &list); err != nil {
		return err
	}
	sort.Slice(list.Items, func(i, j int) bool { return list.Items[i].Metadata.Name < list.Items[j].Metadata.Name })
	var out strings.Builder
	for _, a := range list.Items {
		name := a.Metadata.Name
		if d[name] == nil {
			d[name] = &history{Budgets: map[string]budget{}}
		}
		h := d[name]
		switch {
		case !active[name]:
			h.GaveUp = false
			if h.Pending && !a.stuck() {
				h.Pending = false
				h.Recovered++
			}
		case !a.stuck():
		case a.revision() == "":
			h.GaveUp = true
		default:
			rev := a.revision()
			old := h.Budgets[rev]
			h.GaveUp = old.Tries >= 3
			b, ok := reserve(old, time.Now())
			if !ok {
				break
			}
			h.Budgets[rev] = b
			h.GaveUp = b.Tries >= 3
			d.save(pathOnDisk)
			if err := heal(api+url.PathEscape(name), rev, a, b.Tries); err != nil {
				log.Printf("%s attempt %d: %v", name, b.Tries, err)
				h.Failed++
			} else {
				h.Pending = true
				h.Accepted++
			}
			d.save(pathOnDisk)
		}
		tries := 0
		for _, b := range h.Budgets {
			tries += b.Tries
		}
		gaveUp := 0
		if h.GaveUp {
			gaveUp = 1
		}
		// covering holds ArgoCDAppStuck back while the healer still has
		// attempts for this app. When it gives up, ArgoCDHealFailed pages.
		fmt.Fprintf(&out, "argocd_healer_attempts_total{name=%q} %d\nargocd_healer_gave_up{name=%q} %d\nargocd_healer_covering{name=%q} %d\n", name, tries, name, gaveUp, name, 1-gaveUp)
		for _, label := range []string{"accepted", "failed", "recovered"} {
			count := map[string]int{"accepted": h.Accepted, "failed": h.Failed, "recovered": h.Recovered}[label]
			fmt.Fprintf(&out, "argocd_healer_outcomes_total{name=%q,outcome=%q} %d\n", name, label, count)
		}
	}
	d.save(pathOnDisk)
	fmt.Fprintf(&out, "argocd_healer_last_poll_seconds %d\n", time.Now().Unix())
	metrics.Store(out.String())
	return nil
}

func main() {
	d := database{}
	b, err := os.ReadFile(stateFile)
	if err == nil {
		if err = json.Unmarshal(b, &d); err != nil {
			log.Fatal(err)
		}
	} else if !os.IsNotExist(err) {
		log.Fatal(err)
	}
	metrics.Store("")
	http.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		fmt.Fprint(w, metrics.Load())
	})
	go func() { log.Fatal(http.ListenAndServe(":9091", nil)) }()
	for {
		if err := cycle(d, stateFile); err != nil {
			log.Print(err)
		}
		time.Sleep(time.Minute)
	}
}
