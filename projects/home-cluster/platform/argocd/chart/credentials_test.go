package chart_test

import (
	"bytes"
	"strings"
	"testing"
	"text/template"

	"gopkg.in/yaml.v3"
)

func TestRepoCredentialsReleaseNamespace(t *testing.T) {
	tmpl, err := template.ParseFiles("templates/ghcr-repo-creds.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, namespace := range []string{"a", strings.Repeat("n", 63)} {
		t.Run(namespace, func(t *testing.T) {
			var rendered bytes.Buffer
			release := map[string]string{"Namespace": namespace}
			if err := tmpl.Execute(&rendered, map[string]any{"Release": release}); err != nil {
				t.Fatal(err)
			}
			var item struct {
				Kind     string
				Metadata struct {
					Namespace string
					Labels    map[string]string
				}
			}
			if err := yaml.Unmarshal(rendered.Bytes(), &item); err != nil {
				t.Fatal(err)
			}
			if item.Kind != "OnePasswordItem" || item.Metadata.Namespace != namespace || item.Metadata.Labels["argocd.argoproj.io/secret-type"] != "repo-creds" {
				t.Errorf("unexpected credential resource: %+v", item)
			}
		})
	}
}
