package clusterop

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

const gib = 1 << 30

const newDeployment = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: app
spec:
  replicas: 3
  template:
    spec:
      priorityClassName: factory-elastic
      containers:
        - name: app
          resources:
            requests:
              cpu: 500m
              memory: 2Gi
            limits:
              memory: 4Gi
`

// edit is a file with one text replaced.
func edit(t *testing.T, path, text, old, now string) File {
	t.Helper()
	if strings.Count(text, old) != 1 {
		t.Fatalf("%q is there %d times", old, strings.Count(text, old))
	}
	return File{Path: path, Before: text, After: strings.Replace(text, old, now, 1)}
}

func TestDetect(t *testing.T) {
	values := "image:\n  tag: a\nweb:\n  replicas: 2\n  resources:\n    requests:\n      cpu: 10m\n      memory: 1Gi\n    limits:\n      memory: 4Gi\n"
	for _, tc := range []struct {
		name           string
		file           File
		kinds          []string
		memory         float64
		grows, unknown bool
	}{
		{name: "Go code", file: File{Path: "a/main.go", Before: "replicas: 1", After: "replicas: 9"}},
		{name: "test data", file: File{Path: "a/testdata/d.yaml", After: newDeployment}},
		{name: "another key", file: edit(t, "a/values.yaml", values, "tag: a", "tag: b")},
		{name: "the order of the keys", file: edit(t, "a/values.yaml", values, "cpu: 10m\n      memory: 1Gi", "memory: 1Gi\n      cpu: 10m")},
		{name: "a schema", file: File{Path: "a/values.yaml", Before: "replicas: {type: integer}\n", After: "replicas: {type: number}\n"}},
		{name: "a new workload", file: File{Path: "a/d.yaml", After: newDeployment}, kinds: []string{"new_workload", "priority", "replicas", "resources"}, memory: 6 * gib, grows: true},
		{name: "a removed workload", file: File{Path: "a/d.yaml", Before: newDeployment}, kinds: []string{"priority", "replicas", "resources"}, memory: -6 * gib},
		{name: "less memory", file: edit(t, "a/values.yaml", values, "memory: 1Gi", "memory: 512Mi"), kinds: []string{"resources"}, memory: -gib},
		{name: "more memory", file: edit(t, "a/values.yaml", values, "memory: 1Gi", "memory: 2Gi"), kinds: []string{"resources"}, memory: 2 * gib, grows: true},
		{name: "a limit only", file: edit(t, "a/values.yaml", values, "memory: 4Gi", "memory: 8Gi"), kinds: []string{"resources"}},
		{name: "a limit becomes the request", file: edit(t, "a/values.yaml", values, "\n      memory: 1Gi", ""), kinds: []string{"resources"}, memory: 6 * gib, grows: true},
		{name: "a Helm value", file: edit(t, "a/d.yaml", newDeployment, "memory: 2Gi", "memory: {{ .Values.memory }}"), kinds: []string{"resources"}, memory: -6 * gib, grows: true, unknown: true},
		{name: "another Helm output", file: edit(t, "a/d.yaml", newDeployment, "name: app\nspec", "name: {{ .Release.Name }}\nspec"), kinds: []string{"new_workload", "priority", "replicas", "resources"}, grows: true},
		{name: "replicas without the size of a pod", file: File{Path: "a/values.yaml", Before: "replicas: 1\n", After: "replicas: 2\n"}, kinds: []string{"replicas"}, grows: true, unknown: true},
		{name: "fewer replicas without the size of a pod", file: File{Path: "a/values.yaml", Before: "replicas: 2\n", After: "replicas: 1\n"}, kinds: []string{"replicas"}},
		{name: "a memory size without the number of pods", file: File{Path: "a/values.yaml", Before: "resources: {requests: {memory: 1Gi}}\n", After: "resources: {requests: {memory: 2Gi}}\n"}, kinds: []string{"resources"}, memory: gib, grows: true, unknown: true},
		{name: "a claim", file: edit(t, "a/c.yaml", "kind: PersistentVolumeClaim\nmetadata: {name: c}\nspec: {resources: {requests: {storage: 1Gi}}}\n", "1Gi", "2Gi"), kinds: []string{"storage"}, grows: true},
		{name: "YAML that does not parse", file: File{Path: "a/d.yaml", Before: "a: [\nreplicas: 1\n", After: "a: [\nreplicas: 9\n"}, kinds: []string{"replicas"}, grows: true, unknown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Detect([]File{tc.file})
			if !slices.Equal(got.Kinds(), tc.kinds) || got.Memory != tc.memory || got.Grows != tc.grows || (len(got.Unknown) > 0) != tc.unknown || got.Triggered() != (len(tc.kinds) > 0) {
				t.Errorf("got %+v of kinds %v", got, got.Kinds())
			}
		})
	}
}

// The next tests use the text of real files of this repository.

const priorityClasses = `# invariant: HOME-581-1
apiVersion: scheduling.k8s.io/v1
kind: PriorityClass
metadata:
  name: factory-platform
  annotations:
    argocd.argoproj.io/sync-wave: "-10"
    # Admission refuses a new pod whose class is missing, so a prune must keep this
    # object. To retire it, remove its name from every workload, then remove this
    # annotation. Delete the file after both are live, because a prune reads the
    # annotation of the live object.
    argocd.argoproj.io/sync-options: Prune=false,Delete=false
value: 100000
globalDefault: false
preemptionPolicy: PreemptLowerPriority
---
apiVersion: scheduling.k8s.io/v1
kind: PriorityClass
metadata:
  name: factory-elastic
  annotations:
    argocd.argoproj.io/sync-wave: "-10"
value: 1000
globalDefault: false
`

// priority-class.yaml: the kind is more than three lines above the value.
func TestDetectPriorityClass(t *testing.T) {
	const path = "projects/home-cluster/platform/priority/priority-class.yaml"
	for old, now := range map[string]string{
		"value: 100000": "value: 1", "value: 1000\n": "value: 60000\n", "preemptionPolicy: PreemptLowerPriority": "preemptionPolicy: Never",
		"value: 1000\nglobalDefault: false": "value: 1000\nglobalDefault: true",
	} {
		if got := Detect([]File{edit(t, path, priorityClasses, old, now)}); !slices.Equal(got.Kinds(), []string{TriggerPriority}) {
			t.Errorf("%s: got %+v", now, got)
		}
	}
	if got := Detect([]File{edit(t, path, priorityClasses, "# object.", "# class.")}); got.Triggered() {
		t.Errorf("a comment: got %+v", got)
	}
}

// deploy/values.yaml: the volume of push-guard has no "storage" key.
func TestDetectStorageSize(t *testing.T) {
	const deploy = `pushGuard:
  enabled: true
  image:
    digest: sha256:849e5716e514481dda29d2c9fb64069f913202f2d9e987e100dce5584c8f21e5
  storageSize: 2Gi
itsaplan:
  enabled: true
`
	got := Detect([]File{edit(t, "projects/factory/deploy/values.yaml", deploy, "storageSize: 2Gi", "storageSize: 200Gi")})
	if want := []Claim{{Count: 1, Bytes: 198 * gib, Existing: true}}; !slices.Equal(got.Kinds(), []string{TriggerStorage}) ||
		!slices.Equal(got.Claims, want) || got.Storage != 198*gib || !got.Grows || !got.AddsDisk || len(got.Unknown) != 0 {
		t.Errorf("got %+v", got)
	}
	// Another class makes a new volume of the whole size.
	const chart = "pushGuard:\n  storageClass: local-path\n  storageSize: 5Gi\n"
	got = Detect([]File{edit(t, "projects/factory/chart/values.yaml", chart, "local-path", "fast")})
	if want := []Claim{{Count: 1, Bytes: 5 * gib}}; !slices.Equal(got.Kinds(), []string{TriggerStorage}) || !slices.Equal(got.Claims, want) || !got.Grows {
		t.Errorf("another class: got %+v", got)
	}
	const claim = "kind: PersistentVolumeClaim\nmetadata:\n  name: data\nspec:\n  storageClassName: local-path\n  resources:\n    requests:\n      storage: 1Gi\n"
	if got = Detect([]File{edit(t, "a/pvc.yaml", claim, "local-path", "fast")}); !slices.Equal(got.Kinds(), []string{TriggerStorage}) || len(got.Claims) != 1 {
		t.Errorf("storageClassName: got %+v", got)
	}
	// A StatefulSet has the volume once for each replica.
	sts := "kind: StatefulSet\nmetadata: {name: s}\nspec:\n  replicas: 3\n  template: {spec: {containers: [{name: a, resources: {requests: {cpu: 1, memory: 1Gi}}}]}}\n" +
		"  volumeClaimTemplates:\n    - spec: {resources: {requests: {storage: 10Gi}}}\n"
	got = Detect([]File{edit(t, "a/s.yaml", sts, "replicas: 3", "replicas: 5")})
	if want := []Claim{{Count: 2, Bytes: 10 * gib}}; !slices.Equal(got.Claims, want) || got.Memory != 2*gib {
		t.Errorf("a StatefulSet: got %+v", got)
	}
}

const githubReceiver = `{{- if .Values.githubReceiver.enabled }}
{{- $cfg := .Values.githubReceiver }}
apiVersion: apps/v1
kind: Deployment
metadata:
  name: factory-github-receiver
  namespace: factory
spec:
  {{- /* The HorizontalPodAutoscaler below owns the replica count. */}}
  template:
    spec:
      {{- if .Values.v2.enabled }}
      {{- /* When only the node of the first pod has room, the second one can take
      the room of an agent worker on another node. */}}
      priorityClassName: factory-control
      {{- end }}
      {{- include "factory.imagePullSecrets" . | nindent 6 }}
      initContainers:
        - name: migrate
          image: {{ $image | quote }}
          resources:
            requests: {cpu: 50m, memory: 64Mi}
            limits: {memory: 256Mi}
      containers:
        - name: receiver
          resources:
            requests: {cpu: 50m, memory: 128Mi}
            limits: {memory: 512Mi}
---
apiVersion: autoscaling/v2
kind: HorizontalPodAutoscaler
metadata:
  name: factory-github-receiver
  namespace: factory
spec:
  scaleTargetRef: {apiVersion: apps/v1, kind: Deployment, name: factory-github-receiver}
  minReplicas: 2
  # factory_webhook allows 18 connections: 3 per pod (main.go).
  maxReplicas: 6
  metrics:
    - type: Resource
      resource:
        name: cpu
        target: {type: Utilization, averageUtilization: 70}
{{- end }}
`

// github-receiver.yaml: the autoscaler owns the number of pods.
func TestDetectAutoscaler(t *testing.T) {
	const path, mib = "projects/factory/chart/templates/github-receiver.yaml", 1 << 20
	pods := func(n int) []Pods { return []Pods{{Count: n, CPU: .05, Memory: 128 * mib}} }
	for _, tc := range []struct {
		old, now string
		added    []Pods
	}{
		{"averageUtilization: 70", "averageUtilization: 35", pods(4)}, // the same load can take all the pods
		{"averageUtilization: 70", "averageUtilization: 90", nil},
		{"maxReplicas: 6", "maxReplicas: 16", pods(10)},
		{"maxReplicas: 6", "maxReplicas: 3", nil},
		{"minReplicas: 2", "minReplicas: 5", pods(3)},
		{"memory: 128Mi", "memory: 192Mi", []Pods{{Count: 6, Memory: 64 * mib}}},
	} {
		got := Detect([]File{edit(t, path, githubReceiver, tc.old, tc.now)})
		if !got.Triggered() || !reflect.DeepEqual(got.Added, tc.added) || got.Grows != (tc.added != nil) || len(got.Unknown) != 0 {
			t.Errorf("%s: got %+v", tc.now, got)
		}
	}
	// The scaler alone does not say how large the pods are.
	_, scaler, _ := strings.Cut(githubReceiver, "---\n")
	if got := Detect([]File{edit(t, "a/hpa.yaml", scaler, "maxReplicas: 6", "maxReplicas: 16")}); !got.Grows || len(got.Unknown) == 0 {
		t.Errorf("without the workload: got %+v", got)
	}
}

func TestDetectWorkerPool(t *testing.T) {
	const pool = `apiVersion: ate.dev/v1
kind: WorkerPool
metadata:
  name: coder-v2-systrap
spec:
  replicas: 1
  template:
    priorityClassName: factory-delivery
    resources:
      limits:
        memory: 6Gi
      requests:
        cpu: 100m
        memory: 512Mi
---
apiVersion: autoscaling/v2
kind: HorizontalPodAutoscaler
metadata:
  name: coder-v2-systrap
spec:
  scaleTargetRef:
    kind: WorkerPool
    name: coder-v2-systrap
  minReplicas: 0
  maxReplicas: 6
  metrics:
    - type: External
      external:
        target:
          type: AverageValue
          averageValue: "1"
`
	got := Detect([]File{edit(t, "a/coder-v2-systrap-pool.yaml", pool, "maxReplicas: 6", "maxReplicas: 10")})
	if want := []Pods{{Count: 4, CPU: .1, Memory: gib / 2}}; !reflect.DeepEqual(got.Added, want) || len(got.Unknown) != 0 {
		t.Errorf("got %+v", got)
	}
}

// The requests of the pod are far from the changed line.
func TestDetectReplicasWithoutTheRequestsInTheHunk(t *testing.T) {
	text := strings.Replace(newDeployment, "replicas: 3", "replicas: 1", 1)
	got := Detect([]File{edit(t, "a/d.yaml", text, "replicas: 1", "replicas: 100")})
	if want := []Pods{{Count: 99, CPU: .5, Memory: 2 * gib}}; !reflect.DeepEqual(got.Added, want) || got.Memory != 198*gib || got.CPU != 49.5 || len(got.Unknown) != 0 {
		t.Errorf("got %+v", got)
	}
	// Kubernetes copies a limit without a request.
	text = strings.Replace(text, "              memory: 2Gi\n", "", 1)
	if got = Detect([]File{edit(t, "a/d.yaml", text, "replicas: 1", "replicas: 100")}); got.Memory != 99*4*gib {
		t.Errorf("a limit as the request: got %+v", got)
	}
	// Without both, a pod can take any amount.
	text = strings.Replace(text, "            limits:\n              memory: 4Gi\n", "", 1)
	if got = Detect([]File{edit(t, "a/d.yaml", text, "replicas: 1", "replicas: 100")}); !got.Grows || len(got.Unknown) == 0 {
		t.Errorf("no memory size: got %+v", got)
	}
}

func TestDetectUnreadFile(t *testing.T) {
	got := Detect([]File{{Path: "a/values.yaml", Unread: "GitHub gave no text"}})
	if !slices.Equal(got.Kinds(), []string{TriggerUnread}) || !got.Grows || len(got.Unknown) != 1 {
		t.Errorf("got %+v", got)
	}
	if got = Detect([]File{{Path: "a/main.go", Unread: "GitHub gave no text"}}); got.Triggered() {
		t.Errorf("Go code: got %+v", got)
	}
}

func TestDetectWorkloadKinds(t *testing.T) {
	for kind, added := range map[string]bool{
		"Deployment": true, "StatefulSet": true, "DaemonSet": true, "Job": true, "CronJob": true, "Pod": true, "WorkerPool": true, "Cluster": true,
		"Service": false, "ConfigMap": false,
	} {
		got := Detect([]File{{Path: "a/w.yaml", After: "kind: " + kind + "\nmetadata: {name: w}\n"}})
		if slices.Contains(got.Kinds(), TriggerNewWorkload) != added || got.Grows != added || (len(got.Unknown) > 0) != added {
			t.Errorf("%s: got %+v", kind, got)
		}
	}
	if got := Detect([]File{{Path: "a/w.yaml", After: "apiVersion: cluster.x-k8s.io/v1\nkind: Cluster\nmetadata: {name: w}\n"}}); got.Triggered() {
		t.Errorf("a Cluster of another API: got %+v", got)
	}
	if got := Detect([]File{{Path: "a/d.yaml", After: strings.Replace(newDeployment, "Deployment", "DaemonSet", 1)}}); len(got.Added) != 1 || !got.Added[0].EveryNode {
		t.Errorf("a DaemonSet: got %+v", got.Added)
	}
	// A file that moves has the same workload.
	moved := Detect([]File{{Path: "a/d.yaml", Before: newDeployment}, {Path: "b/d.yaml", After: newDeployment}})
	if moved.Triggered() {
		t.Errorf("a move: got %+v", moved)
	}
	// One deleted file explains only one new file.
	twice := Detect([]File{{Path: "a/d.yaml", Before: newDeployment}, {Path: "b/d.yaml", After: newDeployment}, {Path: "c/d.yaml", After: strings.Replace(newDeployment, "name: app", "name: other", 1)}})
	if len(twice.Added) != 1 || !twice.Grows {
		t.Errorf("a move and a copy: got %+v", twice)
	}
}

func TestDetectKustomize(t *testing.T) {
	const text = "kind: Kustomization\nreplicas:\n  - name: web\n    count: 1\npatches:\n  - patch: |\n      - op: replace\n        path: /spec/template/spec/containers/0/resources/requests/memory\n        value: 1Gi\n"
	for old, now := range map[string]string{"count: 1": "count: 9", "value: 1Gi": "value: 9Gi"} {
		if got := Detect([]File{edit(t, "a/kustomization.yaml", text, old, now)}); !got.Grows || len(got.Unknown) == 0 {
			t.Errorf("%s: got %+v", now, got)
		}
	}
}

func TestQuiet(t *testing.T) {
	file := func(path, patch string, added, deleted int) review.PullRequestFile {
		return review.PullRequestFile{Path: path, Status: "modified", Patch: patch, Additions: added, Deletions: deleted}
	}
	for name, tc := range map[string]struct {
		file  review.PullRequestFile
		quiet bool
	}{
		"another key":                {file("a/values.yaml", "@@ -1 +1 @@\n-tag: a\n+tag: b\n", 1, 1), true},
		"a diff without its end":     {file("a/values.yaml", "@@ -1 +1 @@\n-tag: a\n+tag: b\n", 9, 1), false},
		"no diff of a large file":    {file("a/values.yaml", "", 5000, 0), false},
		"the value of a class":       {file("a/p.yaml", "@@ -9 +9 @@\n-value: 1\n+value: 2\n", 1, 1), false},
		"the target of a scaler":     {file("a/h.yaml", "@@ -9 +9 @@\n-  averageUtilization: 70\n+  averageUtilization: 20\n", 1, 1), false},
		"the size of a volume":       {file("a/values.yaml", "@@ -9 +9 @@\n-  storageSize: 2Gi\n+  storageSize: 9Gi\n", 1, 1), false},
		"a move without a change":    {review.PullRequestFile{Path: "b/v.yaml", PreviousPath: "a/v.yaml", Status: "renamed"}, true},
		"a move out of the test":     {review.PullRequestFile{Path: "b/v.yaml", PreviousPath: "testdata/v.yaml", Status: "renamed"}, false},
		"a new file":                 {review.PullRequestFile{Path: "b/v.yaml", Status: "added"}, false},
		"a limit of a Garage bucket": {file("x/garage_init.py", "@@ -1 +1 @@\n-a\n+b\n", 1, 1), false},
	} {
		if got := Quiet(tc.file); got != tc.quiet {
			t.Errorf("%s: got %v", name, got)
		}
	}
}

const garageInit = `DEFAULT_LIMIT = (10 * 2**30, 1_000_000)
LIMITS = {
    # The bundles of the factory.
    "factory-bundles": (80 * 2**30, 1_000_000),
    "mirror": None,
}
`

func TestDetectGarageLimits(t *testing.T) {
	for _, tc := range []struct {
		old, now       string
		grows, unknown bool
	}{
		{"80 * 2**30", "90 * 2**30", true, false},
		{"80 * 2**30", "70 * 2**30", false, false},
		{"(80 * 2**30, 1_000_000)", "None", true, false},
		{"None", "(80 * 2**30, 1_000_000)", false, false},
		{"(10 * 2**30, 1_000_000)", "(10 * 2**30, 2_000_000)", true, false},
		{"(80 * 2**30, 1_000_000)", "limit(80)", false, true},
	} {
		got := Detect([]File{edit(t, "x/garage_init.py", garageInit, tc.old, tc.now)})
		if !slices.Equal(got.Kinds(), []string{TriggerGarageQuota}) || got.Grows != (tc.grows || tc.unknown) || (len(got.Unknown) > 0) != tc.unknown {
			t.Errorf("%s to %s: got %+v", tc.old, tc.now, got)
		}
	}
	if got := Detect([]File{edit(t, "x/garage_init.py", garageInit, "# The bundles", "# Bundles")}); got.Triggered() {
		t.Errorf("a comment: got %+v", got)
	}
	got := Detect([]File{{Path: "x/bucket-owners.json", Before: `{"a": {}}`, After: `{"a": {}, "b": {}}`}})
	if !slices.Equal(got.Kinds(), []string{TriggerGarageQuota}) || !got.Grows {
		t.Errorf("a new bucket: got %+v", got)
	}
}

func TestQuantity(t *testing.T) {
	for in, want := range map[string]float64{"250m": .25, "2": 2, `"1.5"`: 1.5, "1Gi": gib, "64Mi": 64 << 20, "1G": 1e9, "1Ti": 1 << 40, "1e3": 1000} {
		if got, ok := quantity(in); !ok || got != want {
			t.Errorf("%s: got %v, %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "x", "-1", "{{ .Values.a }}", "1Zi"} {
		if _, ok := quantity(in); ok {
			t.Errorf("%q is no quantity", in)
		}
	}
}
