package chart_test

import (
	"os"
	"strings"
	"testing"

	"github.com/google/cel-go/cel"
	"gopkg.in/yaml.v3"
)

// Sync in Argo CD v3.3.18 copies source, strategy and Infos from its
// resolved Application and request into SetAppOperation (server/application/application.go:2094).
func TestHealerOperation(t *testing.T) {
	policy, err := os.Open("templates/healer-admission.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer policy.Close()
	type rule struct{ Expression string }
	var doc struct {
		Spec struct {
			MatchConditions []rule `yaml:"matchConditions"`
			Validations     []rule
		}
	}
	if err := yaml.NewDecoder(policy).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	env, err := cel.NewEnv(cel.Variable("object", cel.DynType), cel.Variable("oldObject", cel.DynType), cel.Variable("request", cel.DynType))
	if err != nil {
		t.Fatal(err)
	}
	type obj = map[string]any
	spec := obj{"project": "default", "source": obj{"targetRevision": "HEAD"}}
	old := obj{"metadata": obj{"resourceVersion": "43"}, "spec": spec, "status": obj{"sync": obj{"revision": "abc"}}}
	for _, tc := range []struct {
		name, version  string
		prune, allowed bool
	}{{"ordinary", "43", false, true}, {"stale", "42", false, false}, {"prune", "43", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			sync := obj{"source": spec["source"], "revision": "abc", "syncStrategy": obj{"apply": obj{}}}
			if tc.prune {
				sync["prune"] = true
			}
			op := obj{"initiatedBy": obj{"username": "sync-healer:apiKey"}, "sync": sync, "info": []any{obj{"name": "healer-resource-version", "value": tc.version}}}
			vars := obj{"request": obj{"namespace": "argocd", "name": "grafana"}, "oldObject": old, "object": obj{"spec": spec, "operation": op}}
			eval := func(r rule) bool {
				ast, issues := env.Compile(strings.TrimSpace(r.Expression))
				if issues.Err() != nil {
					t.Fatal(issues.Err())
				}
				prog, err := env.Program(ast)
				if err != nil {
					t.Fatal(err)
				}
				val, _, err := prog.Eval(vars)
				if err != nil {
					t.Fatal(err)
				}
				return val.Value() == true
			}
			if len(doc.Spec.MatchConditions) == 0 || len(doc.Spec.Validations) == 0 {
				t.Fatal("missing admission rules")
			}
			for _, r := range doc.Spec.MatchConditions {
				if !eval(r) {
					t.Fatal("operation skipped admission")
				}
			}
			allowed := true
			for _, r := range doc.Spec.Validations {
				if !eval(r) {
					allowed = false
				}
			}
			if allowed != tc.allowed {
				t.Fatalf("admitted=%v", allowed)
			}
		})
	}
}
