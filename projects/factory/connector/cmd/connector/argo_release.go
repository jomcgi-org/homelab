package main

import (
	"context"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/jomcgi/homelab/projects/factory/connector/config"
	"github.com/jomcgi/homelab/projects/factory/connector/dispatch"
	"github.com/jomcgi/homelab/projects/factory/connector/planner"
)

// argoRelease reads one Argo CD Application with the connector's
// ServiceAccount. The chart's Role grants get on that Application only
// (templates/connector.yaml, HOME-1522).
type argoRelease struct {
	client          rest.Interface
	namespace, name string
}

func newArgoRelease(namespace, name string) (*argoRelease, error) {
	rc, err := rest.InClusterConfig()
	if err != nil {
		return nil, err
	}
	rc.Timeout = 30 * time.Second
	kube, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return nil, err
	}
	return &argoRelease{client: kube.Discovery().RESTClient(), namespace: namespace, name: name}, nil
}

func (a *argoRelease) Release(ctx context.Context) (*dispatch.Release, error) {
	raw, err := a.client.Get().AbsPath("/apis/argoproj.io/v1alpha1/namespaces", a.namespace, "applications", a.name).DoRaw(ctx)
	if err != nil {
		return nil, err
	}
	return dispatch.ParseArgoRelease(raw)
}

// fixVerdicts maps the config. Absent, the verdict step is off.
func fixVerdicts(f *config.FixVerdicts) *dispatch.FixVerdicts {
	if f == nil {
		return nil
	}
	return &dispatch.FixVerdicts{Policy: planner.DefaultFixPolicy, Chart: f.Chart, NotMerged: 14 * 24 * time.Hour}
}
