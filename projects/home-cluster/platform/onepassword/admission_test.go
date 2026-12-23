// Package onepassword_test sends 1Password item requests through the shipped
// allow list on a private API server.
package onepassword_test

import (
	"context"
	"fmt"
	"io"
	"maps"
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
	admitted = "admitted"
	warned   = "warned"
	denied   = "denied"
)

// warnings records the warnings that the API server sends with an answer.
type warnings []string

func (w *warnings) HandleWarningHeader(_ int, _, text string) { *w = append(*w, text) }

func TestNamespaceItems(t *testing.T) {
	config := startAPIServer(t)
	var seen warnings
	config.WarningHandler = &seen
	client, err := dynamic.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	shipped := readManifests(t, "admission.yaml")
	lists, _, err := unstructured.NestedStringMap(shipped["ConfigMap"].Object, "data")
	if err != nil {
		t.Fatal(err)
	}
	assigned := map[string][]string{"not-on-the-list": nil}
	var paths []string
	for namespace, list := range lists {
		assigned[namespace] = strings.Split(list, "\n")
		paths = append(paths, assigned[namespace]...)
	}
	slices.Sort(paths)
	paths = slices.Compact(paths)
	for namespace := range assigned {
		create(ctx, t, client, "namespaces", &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": namespace},
		}})
	}
	create(ctx, t, client, "configmaps", shipped["ConfigMap"])
	create(ctx, t, client, "validatingadmissionpolicies", shipped["ValidatingAdmissionPolicy"])
	binding := create(ctx, t, client, "validatingadmissionpolicybindings", shipped["ValidatingAdmissionPolicyBinding"])

	items := client.Resource(schema.GroupVersionResource{Group: "onepassword.com", Version: "v1", Resource: "onepassworditems"})
	// answer names what the API server did with a request.
	answer := func(err error) string {
		defer func() { seen = nil }()
		const refusal = "OnePasswordItem itemPath is not assigned to this namespace"
		switch {
		case err == nil && len(seen) == 0:
			return admitted
		case err == nil && len(seen) == 1 && strings.Contains(seen[0], refusal):
			return warned
		case err != nil && strings.Contains(err.Error(), "denied request: "+refusal):
			return denied
		}
		return fmt.Sprintf("error %v with warnings %q", err, seen)
	}
	dryRun := []string{metav1.DryRunAll}
	createItem := func(namespace, path string) string {
		_, err := items.Namespace(namespace).Create(ctx, item(namespace, "new", path), metav1.CreateOptions{DryRun: dryRun})
		return answer(err)
	}

	stored := map[string]*unstructured.Unstructured{}
	for namespace, own := range assigned {
		if len(own) == 0 {
			continue
		}
		stored[namespace], err = items.Namespace(namespace).Create(ctx, item(namespace, "stored", own[0]), metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
	}
	updateItem := func(namespace, path string) string {
		update := stored[namespace].DeepCopy()
		update.Object["spec"] = map[string]any{"itemPath": path}
		update.SetLabels(map[string]string{"changed": "true"})
		_, err := items.Namespace(namespace).Update(ctx, update, metav1.UpdateOptions{DryRun: dryRun})
		return answer(err)
	}

	for _, mode := range []struct {
		name, refused string
		actions       []any
	}{
		{name: "shipped binding", refused: warned},
		// HOME-624 makes this the shipped binding.
		{name: "deny", refused: denied, actions: []any{"Deny"}},
	} {
		t.Run(mode.name, func(t *testing.T) {
			if mode.actions != nil {
				binding.Object["spec"].(map[string]any)["validationActions"] = mode.actions
				if _, err := resource(client, "validatingadmissionpolicybindings", binding).Update(ctx, binding, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			// The API server loads a policy change asynchronously.
			seen = nil
			for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
				got := createItem("not-on-the-list", paths[0])
				if got == mode.refused {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("the policy is not in effect: %s", got)
				}
			}
			for namespace, own := range assigned {
				for _, path := range paths {
					want := mode.refused
					if slices.Contains(own, path) {
						want = admitted
					}
					if got := createItem(namespace, path); got != want {
						t.Errorf("create %s in %s: %s, want %s", path, namespace, got, want)
					}
					if len(own) == 0 {
						continue
					}
					if got := updateItem(namespace, path); got != want {
						t.Errorf("update to %s in %s: %s, want %s", path, namespace, got, want)
					}
				}
			}
			// Part of an assigned path is not an assignment.
			namespace := slices.Sorted(maps.Keys(stored))[0]
			own := assigned[namespace][0]
			for _, path := range []string{"", own[:len(own)-1], own + "-2"} {
				if got := createItem(namespace, path); got != mode.refused {
					t.Errorf("create %q in %s: %s, want %s", path, namespace, got, mode.refused)
				}
			}
		})
	}
}

// startAPIServer starts a private API server that knows the OnePasswordItem
// type. It has no 1Password operator and no credentials.
func startAPIServer(t *testing.T) *rest.Config {
	t.Helper()
	server := os.Getenv("TEST_APISERVER")
	if server == "" {
		t.Fatal("missing TEST_APISERVER; run the onepassword_test Bazel target")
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
		CRDDirectoryPaths:        []string{"chart/charts/connect/crds/onepassworditem-crd.yaml"},
		ErrorIfCRDPathMissing:    true,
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

func readManifests(t *testing.T, name string) map[string]*unstructured.Unstructured {
	t.Helper()
	file, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	manifests := map[string]*unstructured.Unstructured{}
	decoder := yaml.NewYAMLOrJSONDecoder(file, 4096)
	for {
		manifest := &unstructured.Unstructured{}
		if err := decoder.Decode(manifest); err == io.EOF {
			return manifests
		} else if err != nil {
			t.Fatal(err)
		}
		manifests[manifest.GetKind()] = manifest
	}
}

func item(namespace, name, path string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "onepassword.com/v1", "kind": "OnePasswordItem",
		"metadata": map[string]any{"name": name, "namespace": namespace},
		"spec":     map[string]any{"itemPath": path},
	}}
}

func resource(client dynamic.Interface, plural string, object *unstructured.Unstructured) dynamic.ResourceInterface {
	r := client.Resource(object.GroupVersionKind().GroupVersion().WithResource(plural))
	if namespace := object.GetNamespace(); namespace != "" {
		return r.Namespace(namespace)
	}
	return r
}

func create(ctx context.Context, t *testing.T, client dynamic.Interface, plural string, object *unstructured.Unstructured) *unstructured.Unstructured {
	t.Helper()
	created, err := resource(client, plural, object).Create(ctx, object, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("create %s %s: %v", object.GetKind(), object.GetName(), err)
	}
	return created
}
