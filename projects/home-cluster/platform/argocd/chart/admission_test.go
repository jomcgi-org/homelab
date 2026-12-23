package chart_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/cel-go/cel"
	"gopkg.in/yaml.v3"
)

type obj = map[string]any

// admit returns the verdict of the admission policy in a template: "skipped"
// when the policy does not cover the request, else "allowed" or "denied".
func admit(t *testing.T, path, verb string, vars obj) string {
	t.Helper()
	type rule struct{ Expression string }
	type doc struct {
		Metadata struct{ Name string }
		Spec     struct {
			FailurePolicy    string `yaml:"failurePolicy"`
			MatchConstraints struct {
				ResourceRules []struct{ Operations, Resources []string } `yaml:"resourceRules"`
			} `yaml:"matchConstraints"`
			MatchConditions   []rule   `yaml:"matchConditions"`
			PolicyName        string   `yaml:"policyName"`
			ValidationActions []string `yaml:"validationActions"`
			Validations       []rule
		}
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var policy, binding doc
	docs := yaml.NewDecoder(file)
	for _, d := range []*doc{&policy, &binding} {
		if err := docs.Decode(d); err != nil {
			t.Fatal(err)
		}
	}
	if policy.Spec.FailurePolicy != "Fail" || binding.Spec.PolicyName != policy.Metadata.Name ||
		!slices.Equal(binding.Spec.ValidationActions, []string{"Deny"}) {
		t.Fatalf("%s does not deny", path)
	}
	rules := policy.Spec.MatchConstraints.ResourceRules
	if len(rules) != 1 || !slices.Equal(rules[0].Resources, []string{"applications"}) ||
		len(policy.Spec.MatchConditions) == 0 || len(policy.Spec.Validations) == 0 {
		t.Fatal("missing admission rules")
	}
	if !slices.Contains(rules[0].Operations, verb) {
		return "skipped"
	}
	env, err := cel.NewEnv(cel.Variable("object", cel.DynType), cel.Variable("oldObject", cel.DynType), cel.Variable("request", cel.DynType))
	if err != nil {
		t.Fatal(err)
	}
	holds := func(r rule) bool {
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
	for _, r := range policy.Spec.MatchConditions {
		if !holds(r) {
			return "skipped"
		}
	}
	for _, r := range policy.Spec.Validations {
		if !holds(r) {
			return "denied"
		}
	}
	return "allowed"
}

// Sync in Argo CD v3.6.7 copies source, strategy and Infos from its
// resolved Application and request into SetAppOperation (server/application/application.go:2175).
func TestHealerOperation(t *testing.T) {
	spec := obj{"project": "default", "source": obj{"targetRevision": "HEAD"}}
	old := obj{"metadata": obj{"resourceVersion": "43"}, "spec": spec, "status": obj{"sync": obj{"revision": "abc"}}}
	for _, tc := range []struct {
		name, version string
		fields        obj
		retry         obj
		want          string
	}{
		{"ordinary", "43", nil, nil, "allowed"},
		{"stale", "42", nil, nil, "denied"},
		{"prune", "43", obj{"prune": true}, nil, "denied"},
		{"empty resource selection", "43", obj{"resources": []any{}}, nil, "denied"},
		{"empty manifest override", "43", obj{"manifests": []any{}}, nil, "denied"},
		{"revision mismatch", "43", obj{"revision": "def"}, nil, "denied"},
		{"allowed options", "43", obj{"syncOptions": []any{"CreateNamespace=true", "RespectIgnoreDifferences=true"}}, nil, "allowed"},
		{"mixed options", "43", obj{"syncOptions": []any{"CreateNamespace=true", "Force=true"}}, nil, "denied"},
		{"zero retries", "43", nil, obj{"limit": 0}, "allowed"},
		{"one retry", "43", nil, obj{"limit": 1}, "denied"},
		{"unlimited retries", "43", nil, obj{"limit": -1}, "denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sync := obj{"source": spec["source"], "revision": "abc", "syncStrategy": obj{"apply": obj{}}}
			for k, v := range tc.fields {
				sync[k] = v
			}
			op := obj{"initiatedBy": obj{"username": "sync-healer:apiKey"}, "sync": sync, "info": []any{obj{"name": "healer-resource-version", "value": tc.version}}}
			if tc.retry != nil {
				op["retry"] = tc.retry
			}
			vars := obj{"request": obj{"namespace": "argocd", "name": "grafana"}, "oldObject": old, "object": obj{"spec": spec, "operation": op}}
			if got := admit(t, "templates/healer-admission.yaml", "UPDATE", vars); got != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}

// Argo CD v3.6.7 and Kargo 1.12.9 copy the whole option list of the Application
// into each operation. A raw patch has no list, and one named option replaces it.
func TestSyncKeepsOptions(t *testing.T) {
	const namespace, apply, respect = "CreateNamespace=true", "ServerSideApply=true", "RespectIgnoreDifferences=true"
	options := func(names ...any) obj { return obj{"syncOptions": names} }
	sync := func(names ...any) obj { return obj{"sync": options(names...)} }
	raw := obj{"sync": obj{}}
	full := options(namespace, apply, respect)
	for _, tc := range []struct {
		name              string
		policy, old, next obj
		want              string
	}{
		{"auto-sync", full, nil, obj{"sync": full}, "allowed"},
		{"extra option", full, nil, sync(apply, respect, "PruneLast=true"), "allowed"},
		{"raw patch", full, nil, raw, "denied"},
		{"raw patch during a sync", full, obj{"sync": full}, raw, "denied"},
		{"one other option", full, nil, sync("ApplyOutOfSyncOnly=true"), "denied"},
		{"no server-side apply", full, nil, sync(namespace, respect), "denied"},
		{"no ignored differences", full, nil, sync(namespace, apply), "denied"},
		{"option set to false", full, nil, sync("ServerSideApply=false", respect), "denied"},
		{"Application with one of the options", options(apply), nil, sync(apply), "allowed"},
		{"Application with neither option", options(namespace), nil, raw, "allowed"},
		{"Application without options", obj{"automated": obj{}}, nil, raw, "allowed"},
		{"Application without a sync policy", nil, nil, raw, "allowed"},
		{"status written during a sync", full, raw, raw, "skipped"},
		{"end of a sync", full, raw, nil, "skipped"},
		{"no sync in the operation", full, nil, obj{"info": []any{}}, "skipped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := func(operation obj) obj {
				spec := obj{"project": "default"}
				if tc.policy != nil {
					spec["syncPolicy"] = tc.policy
				}
				if operation == nil {
					return obj{"spec": spec}
				}
				return obj{"spec": spec, "operation": operation}
			}
			requests := obj{"UPDATE": app(tc.old)}
			if tc.old == nil {
				requests["CREATE"] = nil
			}
			for verb, old := range requests {
				vars := obj{"oldObject": old, "object": app(tc.next)}
				if got := admit(t, "templates/sync-options-admission.yaml", verb, vars); got != tc.want {
					t.Errorf("%s: got %s, want %s", verb, got, tc.want)
				}
			}
		})
	}
}
