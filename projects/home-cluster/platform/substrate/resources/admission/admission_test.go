package admission_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/tools/clientcmd"
	api "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

func input(name string) string {
	return filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), os.Getenv(name))
}

// TestPodAdmission covers direct Pod creates. The guard exempts controller
// identities without checking whether Argo CD manages their parent workload.
// HOME-1865 tracks that provenance check; PLAT-5 remains unproven.
func TestPodAdmission(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	assets := filepath.Dir(input("TEST_APISERVER"))
	for _, binary := range []string{"kube-apiserver", "etcd", "kubectl"} {
		t.Setenv("TEST_ASSET_"+strings.ToUpper(strings.ReplaceAll(binary, "-", "_")), filepath.Join(assets, binary))
	}
	useExisting := false
	server := &envtest.Environment{UseExistingCluster: &useExisting, BinaryAssetsDirectory: assets}
	server.ControlPlane.GetAPIServer().Configure().
		Set("advertise-address", "127.0.0.1").
		Set("endpoint-reconciler-type", "none")
	config, err := server.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := server.Stop(); err != nil {
			t.Error(err)
		}
	})
	kubeconfig := filepath.Join(t.TempDir(), "config")
	err = clientcmd.WriteToFile(api.Config{
		Clusters:       map[string]*api.Cluster{"local": {Server: config.Host, CertificateAuthorityData: config.CAData}},
		AuthInfos:      map[string]*api.AuthInfo{"admin": {ClientCertificateData: config.CertData, ClientKeyData: config.KeyData}},
		Contexts:       map[string]*api.Context{"local": {Cluster: "local", AuthInfo: "admin"}},
		CurrentContext: "local",
	}, kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		cmd := exec.Command(filepath.Join(assets, "kubectl"), append([]string{"--kubeconfig", kubeconfig, "--request-timeout=10s"}, args...)...)
		output, err := cmd.CombinedOutput()
		return string(output), err
	}
	const argo = "system:serviceaccount:argocd:argocd-application-controller"
	for _, args := range [][]string{
		{"create", "namespace", "kagent"},
		{"create", "namespace", "argocd"},
		{"-n", "argocd", "create", "serviceaccount", "argocd-application-controller"},
		{"-n", "kagent", "create", "serviceaccount", "kagent-controller"},
		{"-n", "kagent", "create", "serviceaccount", "ordinary"},
		{"-n", "kagent", "create", "role", "pod-writer", "--verb=create", "--resource=pods"},
		{"-n", "kagent", "create", "rolebinding", "pod-writers", "--role=pod-writer", "--user=writer", "--user=" + argo},
		{"apply", "-f", input("GUARD")},
	} {
		if stderr, err := run(args...); err != nil {
			t.Fatalf("%v: %v: %s", args, err, stderr)
		}
	}
	create := func(user, account string) (string, error) {
		return run("--as="+user, "-n", "kagent", "run", "probe", "--image=example.invalid/probe",
			"--restart=Never", "--dry-run=server", "--overrides="+`{"spec":{"serviceAccountName":"`+account+`"}}`)
	}
	// Wait for the admission plugin to observe the policy and binding.
	deadline := time.Now().Add(30 * time.Second)
	for {
		message, err := create("writer", "kagent-controller")
		if err != nil && strings.Contains(message, "kagent-controller-pods") && strings.Contains(message, "denied request") && strings.Contains(message, "Only ArgoCD") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected Pod policy denial: %v %s", err, message)
		}
		time.Sleep(250 * time.Millisecond)
	}
	for _, tc := range []struct{ user, account string }{{argo, "kagent-controller"}, {"writer", "ordinary"}} {
		if message, err := create(tc.user, tc.account); err != nil {
			t.Fatalf("allow %s using %s: %v %s", tc.user, tc.account, err, message)
		}
	}
}
