// Package podhostaccess_test sends pods through the shipped pod policies on a
// private API server.
package podhostaccess_test

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

const (
	hostNetwork = "Pod requests host networking."
	hostPID     = "Pod requests the host PID namespace."
	hostIPC     = "Pod requests the host IPC namespace."
	hostPaths   = "Pod requests hostPath volumes that its namespace does not allow: "
	privileged  = "Pod requests privileged containers: "
	noDigest    = "Pod names images without a digest: "

	digest = "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	zigbee = "/dev/serial/by-id/usb-SONOFF_SONOFF_Dongle_Max_MG24_f41dd446367cf111baf8047b9507fdd7-if00-port0"
)

// The namespaces of the cases. workers has the label that git sets on each
// namespace with a WorkerPool.
var namespaces = []string{
	"application", "ate-system", "home-assistant", "kube-system", "otel-collector", "t3", "t3-ate", "workers",
}

// Each spec is a pod spec in YAML. PINNED is an image with a digest. A spec
// without containers gets one that passes.
var cases = []struct {
	name, namespace, worker, spec string
	want                          []string
}{
	{name: "plain", namespace: "application", spec: `{}`},
	{name: "host fields set to false", namespace: "application", spec: `
hostNetwork: false
hostPID: false
hostIPC: false
containers: [{name: app, image: PINNED, securityContext: {privileged: false}}]
volumes: [{name: data, emptyDir: {}}]`},
	{name: "host network", namespace: "application", spec: `hostNetwork: true`, want: []string{hostNetwork}},
	{name: "host PID", namespace: "application", spec: `hostPID: true`, want: []string{hostPID}},
	{name: "host IPC", namespace: "application", spec: `hostIPC: true`, want: []string{hostIPC}},
	{
		name: "host path", namespace: "application", spec: `
volumes: [{name: a, emptyDir: {}}, {name: b, hostPath: {path: /run/t3-cluster}}, {name: c, hostPath: {path: /etc}}]`,
		want: []string{hostPaths + "/run/t3-cluster, /etc"},
	},
	{
		name: "privileged container", namespace: "application", spec: `
containers: [{name: app, image: PINNED}, {name: sidecar, image: PINNED, securityContext: {privileged: true}}]`,
		want: []string{privileged + "sidecar"},
	},
	{
		name: "privileged init container", namespace: "application", spec: `
initContainers: [{name: setup, image: PINNED, securityContext: {privileged: true}}]`,
		want: []string{privileged + "setup"},
	},
	{
		name: "every host field", namespace: "application", spec: `
hostNetwork: true
hostPID: true
hostIPC: true
containers: [{name: app, image: PINNED, securityContext: {privileged: true}}]
volumes: [{name: root, hostPath: {path: /}}]`,
		want: []string{hostNetwork, hostPID, hostIPC, hostPaths + "/", privileged + "app"},
	},

	// The workloads that need host access, with what their manifests ask for.
	{name: "atelet", namespace: "ate-system", spec: `
volumes:
  - {name: ate-base, hostPath: {path: /var/lib/ate}}
  - {name: kubelet-plugins, hostPath: {path: /var/lib/kubelet/plugins}}
  - {name: device-plugins, hostPath: {path: /var/lib/kubelet/device-plugins}}
  - {name: host-dev, hostPath: {path: /dev}}`},
	{name: "ate-exporter", namespace: "ate-system", spec: `
volumes:
  - {name: ate, hostPath: {path: /var/lib/ate}}
  - {name: cgroup, hostPath: {path: /sys/fs/cgroup}}
  - {name: cleanup, hostPath: {path: /var/lib/claude-scratch-gc}}`},
	{name: "drive-exporter", namespace: "ate-system", spec: `volumes: [{name: dbus, hostPath: {path: /run/dbus}}]`},
	{name: "zigbee2mqtt", namespace: "home-assistant", spec: `
containers: [{name: zigbee2mqtt, image: PINNED, securityContext: {privileged: true}}]
volumes: [{name: zigbee, hostPath: {path: ` + zigbee + `}}]`},
	{name: "log agent", namespace: "otel-collector", spec: `
volumes:
  - {name: varlogpods, hostPath: {path: /var/log/pods}}
  - {name: audit, hostPath: {path: /var/log/k3s-audit}}
  - {name: state, hostPath: {path: /var/lib/otel-collector-logs}}`},
	{name: "t3 relay", namespace: "t3", spec: `volumes: [{name: socket, hostPath: {path: /run/t3-cluster}}]`},
	{name: "t3-ate bridge", namespace: "t3-ate", spec: `volumes: [{name: socket, hostPath: {path: /run/t3-ate-bridge}}]`},
	{name: "gVisor worker", namespace: "workers", worker: "pool", spec: `
volumes: [{name: ate-base, hostPath: {path: /var/lib/ate}}]`},
	{name: "microVM worker", namespace: "workers", worker: "pool", spec: `
volumes: [{name: ate-base, hostPath: {path: /var/lib/ate}}, {name: tun, hostPath: {path: /dev/net/tun}}]`},

	// Their namespaces allow nothing else.
	{
		name: "path of another namespace", namespace: "otel-collector", spec: `
volumes: [{name: logs, hostPath: {path: /var/log/pods}}, {name: ate, hostPath: {path: /var/lib/ate}}]`,
		want: []string{hostPaths + "/var/lib/ate"},
	},
	{
		name: "parent of a listed path", namespace: "t3", spec: `volumes: [{name: run, hostPath: {path: /run}}]`,
		want: []string{hostPaths + "/run"},
	},
	{
		name: "child of a listed path", namespace: "ate-system", spec: `volumes: [{name: mem, hostPath: {path: /dev/mem}}]`,
		want: []string{hostPaths + "/dev/mem"},
	},
	{
		name: "host namespaces beside a listed path", namespace: "ate-system", spec: `
hostNetwork: true
hostPID: true
hostIPC: true
volumes: [{name: ate, hostPath: {path: /var/lib/ate}}]`,
		want: []string{hostNetwork, hostPID, hostIPC},
	},
	{
		name: "privileged beside a listed path", namespace: "t3-ate", spec: `
containers: [{name: zigbee2mqtt, image: PINNED, securityContext: {privileged: true}}]
volumes: [{name: socket, hostPath: {path: /run/t3-ate-bridge}}]`,
		want: []string{privileged + "zigbee2mqtt"},
	},
	{
		name: "peer of zigbee2mqtt", namespace: "home-assistant", spec: `
containers: [{name: zigbee2mqtt, image: PINNED}, {name: other, image: PINNED, securityContext: {privileged: true}}]`,
		want: []string{privileged + "other"},
	},
	{
		name: "worker with another path", namespace: "workers", worker: "pool", spec: `
hostNetwork: true
containers: [{name: worker, image: PINNED, securityContext: {privileged: true}}]
volumes: [{name: ate-base, hostPath: {path: /var/lib/ate}}, {name: kubelet, hostPath: {path: /var/lib/kubelet}}]`,
		want: []string{hostNetwork, hostPaths + "/var/lib/kubelet", privileged + "worker"},
	},
	{
		name: "peer of a worker", namespace: "workers", spec: `volumes: [{name: ate, hostPath: {path: /var/lib/ate}}]`,
		want: []string{hostPaths + "/var/lib/ate"},
	},
	{
		name: "worker label in another namespace", namespace: "application", worker: "pool", spec: `
volumes: [{name: ate, hostPath: {path: /var/lib/ate}}]`,
		want: []string{hostPaths + "/var/lib/ate"},
	},
	{name: "node software", namespace: "kube-system", spec: `
hostNetwork: true
hostPID: true
hostIPC: true
containers: [{name: cilium-agent, image: PINNED, securityContext: {privileged: true}}]
volumes: [{name: modules, hostPath: {path: /lib/modules}}]`},

	{name: "tag and digest", namespace: "application", spec: `
containers: [{name: app, image: ghcr.io/example/app:1.2` + digest + `}]`},
	{
		name: "tag in each place", namespace: "application", spec: `
initContainers: [{name: init, image: init:1}]
containers: [{name: app, image: PINNED}, {name: sidecar, image: "registry.example:5000/sidecar:2"}]
volumes: [{name: a, image: {reference: PINNED}}, {name: b, image: {reference: "ghcr.io/example/model:3"}}]`,
		want: []string{noDigest + "registry.example:5000/sidecar:2, init:1, ghcr.io/example/model:3"},
	},
	{
		name: "no tag", namespace: "application", spec: `containers: [{name: app, image: busybox}]`,
		want: []string{noDigest + "busybox"},
	},
	{
		name: "digest of another length", namespace: "application", spec: `
containers: [{name: short, image: "app@sha256:0123456789abcdef"}, {name: long, image: app` + digest + `0}]`,
		want: []string{noDigest + "app@sha256:0123456789abcdef, app" + digest + "0"},
	},
	{name: "k3s images", namespace: "kube-system", spec: `
containers:
  - {name: coredns, image: "rancher/mirrored-coredns-coredns:1.14.7"}
  - {name: local-path, image: "rancher/local-path-provisioner:v0.0.37"}
  - {name: helper, image: "rancher/mirrored-library-busybox:1.37.0"}
  - {name: metrics-server, image: "rancher/mirrored-metrics-server:v0.9.0"}
  - {name: helm, image: "rancher/klipper-helm:v0.13.3-build20261021"}`},
	{
		name: "k3s image in another namespace", namespace: "application", spec: `
containers: [{name: app, image: "rancher/mirrored-library-busybox:1.37.0"}]`,
		want: []string{noDigest + "rancher/mirrored-library-busybox:1.37.0"},
	},
	{
		name: "another image in kube-system", namespace: "kube-system", spec: `
containers:
  - {name: a, image: "rancher/klipper-lb:v0.4.13"}
  - {name: b, image: "registry.example/rancher/mirrored-coredns-coredns:1.14.7"}`,
		want: []string{noDigest + "rancher/klipper-lb:v0.4.13, registry.example/rancher/mirrored-coredns-coredns:1.14.7"},
	},
}

// warnings records the warnings that the API server sends with an answer.
type warnings []string

func (w *warnings) HandleWarningHeader(_ int, _, text string) {
	// "Validation failed for ValidatingAdmissionPolicy 'x' with binding 'y': message"
	_, message, _ := strings.Cut(text, "': ")
	*w = append(*w, message)
}

// invariant: HOME-2126-1
// invariant: HOME-2136-1
func TestPodPolicies(t *testing.T) {
	config := startAPIServer(t)
	var seen warnings
	config.WarningHandler = &seen
	client, err := dynamic.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	for _, namespace := range namespaces {
		labels := map[string]any{}
		if namespace == "workers" {
			labels["factory.jomcgi.dev/substrate-workers"] = "true"
		}
		apply(ctx, t, client, "namespaces", &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Namespace",
			"metadata": map[string]any{"name": namespace, "labels": labels},
		}})
	}
	files, err := filepath.Glob("resources/*.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no policy files: %v", err)
	}
	plurals := map[string]string{
		"ValidatingAdmissionPolicy":        "validatingadmissionpolicies",
		"ValidatingAdmissionPolicyBinding": "validatingadmissionpolicybindings",
	}
	for _, file := range files {
		for _, manifest := range readManifests(t, file) {
			if plural := plurals[manifest.GetKind()]; plural != "" {
				apply(ctx, t, client, plural, manifest)
			}
		}
	}

	pods := client.Resource(schema.GroupVersionResource{Version: "v1", Resource: "pods"})
	dryRun := []string{metav1.DryRunAll}
	// difference compares what the policies report about an admitted request
	// with want. It returns "" when the two are equal.
	difference := func(err error, want ...string) string {
		got := slices.Sorted(slices.Values(seen))
		seen = nil
		slices.Sort(want)
		if err != nil || !slices.Equal(got, want) {
			return fmt.Sprintf("error %v with reports %q, want %q", err, got, want)
		}
		return ""
	}
	check := func(t *testing.T, err error, want ...string) {
		t.Helper()
		if text := difference(err, want...); text != "" {
			t.Error(text)
		}
	}

	// The API server loads a policy asynchronously. This pod fails each policy.
	probe := pod(t, "application", "", `{hostNetwork: true, containers: [{name: app, image: probe}]}`)
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		_, err := pods.Namespace("application").Create(ctx, probe, metav1.CreateOptions{DryRun: dryRun})
		text := difference(err, hostNetwork, noDigest+"probe")
		if text == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the policies are not in effect: %s", text)
		}
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := pods.Namespace(c.namespace).Create(ctx, pod(t, c.namespace, c.worker, c.spec), metav1.CreateOptions{DryRun: dryRun})
			check(t, err, c.want...)
		})
	}

	// A stored pod can still get another image or a debug container.
	stored, err := pods.Namespace("application").Create(ctx, pod(t, "application", "", `{}`), metav1.CreateOptions{})
	if check(t, err); err != nil {
		t.FailNow()
	}
	t.Run("update to a tag", func(t *testing.T) {
		update := stored.DeepCopy()
		containers := update.Object["spec"].(map[string]any)["containers"].([]any)
		containers[0].(map[string]any)["image"] = "app:2"
		_, err := pods.Namespace("application").Update(ctx, update, metav1.UpdateOptions{DryRun: dryRun})
		check(t, err, noDigest+"app:2")
	})
	t.Run("debug container", func(t *testing.T) {
		update := stored.DeepCopy()
		update.Object["spec"].(map[string]any)["ephemeralContainers"] = []any{map[string]any{
			"name": "debug", "image": "debug:1", "securityContext": map[string]any{"privileged": true},
		}}
		_, err := pods.Namespace("application").Update(ctx, update, metav1.UpdateOptions{DryRun: dryRun}, "ephemeralcontainers")
		check(t, err, noDigest+"debug:1", privileged+"debug")
	})
}

func pod(t *testing.T, namespace, pool, spec string) *unstructured.Unstructured {
	t.Helper()
	fields := map[string]any{}
	if err := yaml.Unmarshal([]byte(strings.ReplaceAll(spec, "PINNED", "ghcr.io/example/app"+digest)), &fields); err != nil {
		t.Fatal(err)
	}
	if fields["containers"] == nil {
		fields["containers"] = []any{map[string]any{"name": "app", "image": "ghcr.io/example/app" + digest}}
	}
	object := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Pod",
		"metadata": map[string]any{"name": "example", "namespace": namespace},
		"spec":     fields,
	}}
	if pool != "" {
		object.SetLabels(map[string]string{"ate.dev/worker-pool": pool})
	}
	return object
}

func startAPIServer(t *testing.T) *rest.Config {
	t.Helper()
	server := os.Getenv("TEST_APISERVER")
	if server == "" {
		t.Fatal("missing TEST_APISERVER; run the pod-host-access_test Bazel target")
	}
	if !filepath.IsAbs(server) {
		server = filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), server)
	}
	assets := filepath.Dir(server)
	t.Setenv("KUBEBUILDER_ASSETS", assets)
	for _, binary := range []string{"kube-apiserver", "etcd", "kubectl"} {
		// Set the path of each binary too, so that no ambient one is used.
		t.Setenv("TEST_ASSET_"+strings.ToUpper(strings.ReplaceAll(binary, "-", "_")), filepath.Join(assets, binary))
	}
	useExisting := false
	environment := &envtest.Environment{
		UseExistingCluster:       &useExisting,
		BinaryAssetsDirectory:    assets,
		ControlPlaneStartTimeout: time.Minute,
		ControlPlaneStopTimeout:  30 * time.Second,
	}
	// The Bazel sandbox has loopback only, and the API server takes its default
	// address from the default route.
	environment.ControlPlane.GetAPIServer().Configure().
		Set("advertise-address", "127.0.0.1").
		Set("endpoint-reconciler-type", "none")
	t.Cleanup(func() {
		if err := environment.Stop(); err != nil {
			t.Errorf("stop the API server: %v", err)
		}
	})
	config, err := environment.Start()
	if err != nil {
		t.Fatalf("start the API server: %v", err)
	}
	return config
}

func readManifests(t *testing.T, name string) []*unstructured.Unstructured {
	t.Helper()
	file, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var manifests []*unstructured.Unstructured
	decoder := yaml.NewYAMLOrJSONDecoder(file, 4096)
	for {
		manifest := &unstructured.Unstructured{}
		if err := decoder.Decode(manifest); err == io.EOF {
			return manifests
		} else if err != nil {
			t.Fatal(err)
		}
		manifests = append(manifests, manifest)
	}
}

func apply(ctx context.Context, t *testing.T, client dynamic.Interface, plural string, object *unstructured.Unstructured) {
	t.Helper()
	resource := client.Resource(object.GroupVersionKind().GroupVersion().WithResource(plural))
	if _, err := resource.Apply(ctx, object.GetName(), object, metav1.ApplyOptions{FieldManager: "test"}); err != nil {
		t.Fatalf("apply %s %s: %v", object.GetKind(), object.GetName(), err)
	}
}
