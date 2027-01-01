package priority_test

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

// Exercise the scope and the patch against a private API server.
func TestControllerPriority(t *testing.T) {
	server := os.Getenv("TEST_APISERVER")
	if !filepath.IsAbs(server) {
		server = filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), server)
	}
	assets := filepath.Dir(server)
	for _, binary := range []string{"kube-apiserver", "etcd", "kubectl"} {
		t.Setenv("TEST_ASSET_"+strings.ToUpper(strings.ReplaceAll(binary, "-", "_")), filepath.Join(assets, binary))
	}
	useExisting := false
	env := &envtest.Environment{UseExistingCluster: &useExisting, BinaryAssetsDirectory: assets, ControlPlaneStartTimeout: time.Minute}
	env.ControlPlane.GetAPIServer().Configure().Set("advertise-address", "127.0.0.1").Set("endpoint-reconciler-type", "none")
	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Error(err)
		}
	})
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	client, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	ns := "session-mesh"
	for _, ns := range []string{ns, "ate-system", "cfgate-system", "edge"} {
		_, err = client.Resource(schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}).Create(ctx, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": ns},
		}}, metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
	}
	controller := func(kind, namespace, name, priority string) *unstructured.Unstructured {
		t.Helper()
		doc := &unstructured.Unstructured{}
		if err := yaml.Unmarshal([]byte(fmt.Sprintf(`
apiVersion: apps/v1
kind: %s
metadata: {name: %s, namespace: %s}
spec:
  selector: {matchLabels: {app: test}}
  template:
    metadata: {labels: {app: test}}
    spec:
      containers: [{name: app, image: test}]
`, kind, name, namespace)), doc); err != nil {
			t.Fatal(err)
		}
		if kind == "StatefulSet" {
			doc.Object["spec"].(map[string]any)["serviceName"] = "mesh"
		}
		if kind == "Job" {
			doc.SetAPIVersion("batch/v1")
			unstructured.RemoveNestedField(doc.Object, "spec", "selector")
			if err := unstructured.SetNestedField(doc.Object, "Never", "spec", "template", "spec", "restartPolicy"); err != nil {
				t.Fatal(err)
			}
		}
		if priority != "" {
			if err := unstructured.SetNestedField(doc.Object, priority, "spec", "template", "spec", "priorityClassName"); err != nil {
				t.Fatal(err)
			}
		}
		return doc
	}
	resourceFor := func(doc *unstructured.Unstructured) dynamic.ResourceInterface {
		return client.Resource(doc.GroupVersionKind().GroupVersion().WithResource(strings.ToLower(doc.GetKind()) + "s")).Namespace(doc.GetNamespace())
	}
	// The first sync after installing the policy updates an existing StatefulSet.
	mesh := controller("StatefulSet", ns, "session-mesh-session-mesh", "")
	mesh, err = resourceFor(mesh).Create(ctx, mesh, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	file, err := os.Open("session-mesh.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	decoder := yaml.NewYAMLOrJSONDecoder(file, 4096)
	for {
		doc := &unstructured.Unstructured{}
		if err := decoder.Decode(doc); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		plural := map[string]string{"MutatingAdmissionPolicy": "mutatingadmissionpolicies", "MutatingAdmissionPolicyBinding": "mutatingadmissionpolicybindings"}[doc.GetKind()]
		resource := client.Resource(doc.GroupVersionKind().GroupVersion().WithResource(plural))
		if _, err := resource.Create(ctx, doc, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	check := func(kind, namespace, name, priority string) string {
		t.Helper()
		doc := controller(kind, namespace, name, priority)
		resource := resourceFor(doc)
		got, err := resource.Create(ctx, doc, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
		if err != nil {
			t.Fatal(err)
		}
		value, _, err := unstructured.NestedString(got.Object, "spec", "template", "spec", "priorityClassName")
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	// Policy informers start asynchronously.
	deadline := time.Now().Add(20 * time.Second)
	for check("Deployment", ns, "ate-bridge", "") != "factory-platform" || check("Job", "ate-system", "code-runner-provision-14", "") != "factory-elastic" {
		if time.Now().After(deadline) {
			t.Fatal("priority policies did not apply")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := unstructured.SetNestedField(mesh.Object, int64(75), "spec", "template", "spec", "terminationGracePeriodSeconds"); err != nil {
		t.Fatal(err)
	}
	updated, err := resourceFor(mesh).Update(ctx, mesh, metav1.UpdateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if value, _, err := unstructured.NestedString(updated.Object, "spec", "template", "spec", "priorityClassName"); err != nil || value != "factory-platform" {
		t.Fatalf("mesh upgrade got priority %q, err %v", value, err)
	}
	for _, tc := range []struct{ kind, namespace, name, initial, want string }{
		{"Deployment", ns, "ate-bridge", "", "factory-platform"},
		{"DaemonSet", "ate-system", "session-mesh-cgroup-collector", "", "factory-platform"},
		{"DaemonSet", ns, "session-mesh-cgroup-collector", "", ""},
		{"Deployment", "cfgate-system", "factory-cloudflared", "", "factory-platform"},
		{"Deployment", ns, "factory-cloudflared", "", ""},
		{"Deployment", "cfgate-system", "ate-bridge", "", ""},
		{"Job", "edge", "edge-gateway-helm-certgen", "", "factory-platform"},
		{"Job", "ate-system", "factory-v2-fork-provision-49", "", "factory-elastic"},
		{"Job", "ate-system", "code-runner-provision-1", "", "factory-elastic"},
		{"Job", "ate-system", "code-runner-provision-13", "", "factory-elastic"},
		{"Job", "ate-system", "gvisor-fork-conformance-9", "", "factory-elastic"},
		{"Job", "ate-system", "gvisor-fork-x5-6", "", "factory-elastic"},
		{"Job", "default", "factory-v2-fork-provision-49", "", ""},
		{"Job", "ate-system", "other", "", ""},
		{"Job", "ate-system", "code-runner-provision-14", "factory-control", "factory-control"},
		{"Deployment", ns, "ate-bridge", "workload-standard", "workload-standard"},
		{"Deployment", "default", "ate-bridge", "", ""},
		{"Deployment", ns, "session-mesh-session-mesh", "", ""},
		{"StatefulSet", ns, "other", "", ""},
	} {
		if got := check(tc.kind, tc.namespace, tc.name, tc.initial); got != tc.want {
			t.Errorf("%+v: got %q", tc, got)
		}
	}
}
