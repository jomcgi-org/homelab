// Command healer recovers Argo CD Applications that stay stuck after a Git
// fix. It uses the stock Argo CD API with an account that holds only
// applications get and sync. Per stuck revision it tries a hard refresh,
// then terminate eligible operations and sync without pruning, at most three times. The single writer reserves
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
	"slices"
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
		Budgets                         map[string]budget
		Accepted, Failed, Recovered     int
		PendingVersion, PendingRevision string
		ObserveUntil                    time.Time
		GaveUp                          bool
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
				Operation struct {
					Info  []struct{ Name, Value string }
					Retry struct{ Refresh bool }
				}
				Phase      string
				StartedAt  time.Time
				FinishedAt *time.Time
				SyncResult struct {
					Source    source
					Revision  string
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

// stuck names the states of the ArgoCDAppStuck rule.
func (a application) stuck() bool {
	p := a.Status.OperationState.Phase
	h := a.Status.Health.Status
	s := a.Status.Sync.Status
	return p == "Running" || p == "Terminating" || ((p == "Failed" || p == "Error") && s != "Synced") || h == "Missing" || h == "Degraded" || s == "Unknown"
}

func (h *history) matches(a application) bool {
	if h.PendingVersion == "" || a.revision() != h.PendingRevision {
		return false
	}
	for _, i := range a.Status.OperationState.Operation.Info {
		if i.Name == "healer-resource-version" && i.Value == h.PendingVersion {
			return true
		}
	}
	return false
}

func reserve(b budget, now time.Time) (budget, bool) {
	if b.Tries >= 3 || now.Before(b.Next) {
		return b, false
	}
	b.Next = now.Add((5 * time.Minute) << b.Tries)
	b.Tries++
	return b, true
}

func render(path, rev string) ([]string, error) {
	var set struct{ Manifests []string }
	err := request("GET", path+"/manifests?revision="+url.QueryEscape(rev), "", &set)
	return set.Manifests, err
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
	payload := map[string]any{"prune": false, "retryStrategy": map[string]int{"limit": 0}, "strategy": map[string]any{"apply": map[string]bool{"force": false}}}
	if len(a.Spec.Sources) > 0 {
		return "", fmt.Errorf("multi-source render requires an isolated source copy")
	}
	payload["revision"] = rev
	// The server resolves the configured targets for automated applications.
	// Admission checks the resulting operation before the controller can see it.
	auto := a.Spec.SyncPolicy.Automated
	if auto != nil && (auto.Enabled == nil || *auto.Enabled) {
		delete(payload, "revision")
	}
	payload["infos"] = []map[string]string{{"name": "healer-resource-version", "value": a.Metadata.ResourceVersion}}
	manifests, err := render(path, rev)
	if err != nil {
		return "", err
	}
	if len(manifests) == 0 {
		return "", fmt.Errorf("empty manifest set")
	}
	for _, raw := range manifests {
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
		if resource.Metadata.Annotations["argocd.argoproj.io/hook"]+resource.Metadata.Annotations["helm.sh/hook"] != "" {
			return "", fmt.Errorf("the apply strategy skips hooks")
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

// staleRunning tells if the operation cannot reach rev. A running attempt
// applies the revision in its result. FinishedAt is set while the operation
// waits for its next retry. With refresh, that retry resolves the target again,
// but it is the target that the operation started with. With sync status Unknown,
// Argo CD could not compare the target, and rev can be the text HEAD.
func (a application) staleRunning(rev string) bool {
	st := a.Status.OperationState
	if a.Operation == nil || rev == "" || a.Status.Sync.Status == "Unknown" || st.Phase != "Running" || st.SyncResult.Revision == "" || st.SyncResult.Revision == rev {
		return false
	}
	return st.FinishedAt == nil || !st.Operation.Retry.Refresh || st.SyncResult.Source.TargetRevision != a.Spec.Source.TargetRevision
}

func eligible(a application, rev string) bool {
	state := a.Status.OperationState
	if a.Spec.Project != "default" || len(a.Spec.Sources) != 0 || a.revision() != rev || !a.staleRunning(rev) || state.StartedAt.IsZero() || time.Since(state.StartedAt) < time.Hour {
		return false
	}
	for _, r := range state.SyncResult.Resources {
		if r.HookType != "" && r.HookPhase != "Succeeded" && r.HookPhase != "Failed" && r.HookPhase != "Error" {
			return false
		}
	}
	return true
}

func stopRunning(path, rev string, a *application) error {
	// The answer comes after Argo CD resolved the target again.
	var current application
	if err := request("GET", path+"?refresh=normal", "", &current); err != nil {
		return err
	}
	*a = current
	if !eligible(*a, rev) {
		return fmt.Errorf("operation ineligible for termination")
	}
	// Check the replacement before interrupting the current sync. The version
	// check below guards the Application snapshot used for this render.
	if _, err := checkedSync(path, rev, *a); err != nil {
		return err
	}
	// Most commits do not change the app. The running sync then already applies
	// the manifests of rev, so it is not stale.
	was, err := render(path, a.Status.OperationState.SyncResult.Revision)
	if err != nil {
		return err
	}
	want, err := render(path, rev)
	if err != nil {
		return err
	}
	if slices.Equal(was, want) {
		return fmt.Errorf("the running sync applies the manifests of the target")
	}
	var fresh application
	if err := request("GET", path, "", &fresh); err != nil {
		return err
	}
	if a.Metadata.ResourceVersion == "" || fresh.Metadata.ResourceVersion != a.Metadata.ResourceVersion || !eligible(fresh, rev) || !fresh.Status.OperationState.StartedAt.Equal(a.Status.OperationState.StartedAt) || !bytes.Equal(*fresh.Operation, *a.Operation) {
		return fmt.Errorf("operation changed before termination")
	}
	if err := request("DELETE", path+"/operation", "", nil); err != nil {
		return err
	}
	for i := 0; i < 10; i++ {
		var after application
		if err := request("GET", path, "", &after); err != nil {
			return err
		}
		st := after.Status.OperationState
		if after.Spec.Project != "default" || after.revision() != rev || !st.StartedAt.Equal(fresh.Status.OperationState.StartedAt) {
			return fmt.Errorf("operation changed after termination")
		}
		if after.Operation == nil && (st.Phase == "Failed" || st.Phase == "Error") {
			*a = after
			return nil
		}
		if st.Phase != "Running" && st.Phase != "Terminating" {
			break
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("termination did not complete")
}

func heal(path, rev string, a *application, attempt int) error {
	if attempt == 1 {
		return request("GET", path+"?refresh=hard", "", nil)
	}
	if a.Operation != nil || a.Status.OperationState.Phase == "Running" || a.Status.OperationState.Phase == "Terminating" {
		if err := stopRunning(path, rev, a); err != nil {
			return err
		}
	}
	body, err := checkedSync(path, rev, *a)
	if err != nil {
		return err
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
			if !a.stuck() {
				if h.matches(a) && a.Status.OperationState.Phase == "Succeeded" {
					h.Recovered++
				}
				h.PendingVersion = ""
			}
		case !a.stuck():
			h.GaveUp = false
		case a.revision() == "":
			h.GaveUp = true
		default:
			rev := a.revision()
			old := h.Budgets[rev]
			h.GaveUp = old.Tries >= 3 && !(rev == h.PendingRevision && time.Now().Before(h.ObserveUntil))
			if old.Tries > 0 && a.staleRunning(rev) && !eligible(a, rev) {
				break
			}
			b, ok := reserve(old, time.Now())
			if !ok {
				break
			}
			h.ObserveUntil = time.Time{}
			h.Budgets[rev] = b
			h.GaveUp = b.Tries >= 3
			d.save(pathOnDisk)
			if err := heal(api+url.PathEscape(name), rev, &a, b.Tries); err != nil {
				log.Printf("%s attempt %d: %v", name, b.Tries, err)
				h.Failed++
			} else {
				if b.Tries > 1 {
					h.PendingVersion, h.PendingRevision = a.Metadata.ResourceVersion, rev
					h.ObserveUntil = time.Now().Add(5 * time.Minute)
					h.GaveUp = false
				}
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
		covering := 1 - gaveUp
		observing := a.revision() == h.PendingRevision && time.Now().Before(h.ObserveUntil)
		if h.Budgets[a.revision()].Tries >= 3 && !observing {
			covering = 0
		}
		fmt.Fprintf(&out, "argocd_healer_attempts_total{name=%q} %d\nargocd_healer_gave_up{name=%q} %d\nargocd_healer_covering{name=%q} %d\n", name, tries, name, gaveUp, name, covering)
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
