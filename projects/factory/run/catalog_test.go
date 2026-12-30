package run

import (
	"reflect"
	"strings"
	"testing"
)

const flavorCatalog = `
flavors:
  docs:
    description: Public documentation search
    workers_ai: true
    endpoints:
      - name: docs
        url: https://docs.example.com/mcp
        tools_allowlist: [search_docs]
        tools: [{name: search_docs, input_schema: {type: object}}, {name: delete_docs}]
  weather:
    endpoints:
      - {name: weather, url: https://weather.example.com/mcp, tools_allowlist: [forecast]}
callers:
  mixed:
    flavors: [weather, docs]
    endpoints:
      - {name: observe, url: http://observe:8080/mcp, tools_allowlist: [metrics], auth: forward_bearer}
  standalone:
    flavors: [weather]
  direct:
    workers_ai: true
    endpoints:
      - {name: observe, url: http://observe:8080/mcp}
`

func endpointNames(p *CallerPolicy) []string {
	var names []string
	for _, ep := range p.Endpoints {
		names = append(names, ep.Name)
	}
	return names
}

// invariant: HOME-928-1
func TestFlavorsComposeIntoCallers(t *testing.T) {
	cat, err := ParseCatalog([]byte(flavorCatalog))
	if err != nil {
		t.Fatal(err)
	}
	// A second validation must not add the flavor endpoints again.
	for range 2 {
		for _, tc := range []struct {
			atespace  string
			workersAI bool
			names     []string
		}{
			{"mixed", true, []string{"weather", "docs", "observe"}},
			{"standalone", false, []string{"weather"}},
			{"direct", true, []string{"observe"}},
		} {
			p, ok := cat.Caller(tc.atespace)
			if !ok || p.WorkersAI != tc.workersAI || !reflect.DeepEqual(endpointNames(p), tc.names) {
				t.Errorf("%s = workers_ai %v, endpoints %v; want %v, %v", tc.atespace, p.WorkersAI, endpointNames(p), tc.workersAI, tc.names)
			}
		}
		if err := cat.Validate(); err != nil {
			t.Fatalf("second Validate: %v", err)
		}
	}

	mixed := cat.Callers["mixed"]
	want := []RunEndpoint{
		{URL: "https://weather.example.com/mcp", ToolsAllowlist: []string{"forecast"}},
		{URL: "https://docs.example.com/mcp", ToolsAllowlist: []string{"search_docs"}},
		{URL: "http://observe:8080/mcp", ToolsAllowlist: []string{"metrics"}},
	}
	if got := mixed.RunEndpoints(); !reflect.DeepEqual(got, want) {
		t.Errorf("RunEndpoints = %v, want %v", got, want)
	}
	if !mixed.HasEndpoint("docs") || cat.Callers["direct"].HasEndpoint("docs") {
		t.Error("only the caller that names the flavor may have its endpoint")
	}
	docs := mixed.Endpoints[1]
	if docs.Auth != AuthNone || !docs.AllowsTool("search_docs") || docs.AllowsTool("delete_docs") {
		t.Errorf("flavor endpoint lost its auth default or allowlist: %+v", docs)
	}
}

func TestFlavorEndpointsAreCopiedPerCaller(t *testing.T) {
	cat, err := ParseCatalog([]byte(flavorCatalog))
	if err != nil {
		t.Fatal(err)
	}
	ep := &cat.Callers["mixed"].Endpoints[1]
	ep.ToolsAllowlist[0] = "changed"
	ep.StaticTools[0].Name = "changed"
	ep.StaticTools[0].InputSchema[0] = 'X'
	ep.allowSet["changed"] = true

	source := cat.Flavors["docs"].Endpoints[0]
	if source.ToolsAllowlist[0] != "search_docs" || source.StaticTools[0].Name != "search_docs" ||
		source.StaticTools[0].InputSchema[0] != '{' || source.AllowsTool("changed") {
		t.Errorf("a caller's endpoint shares state with its flavor: %+v", source)
	}
}

func TestFailedValidateLeavesTheCallerUnresolved(t *testing.T) {
	cat := &Catalog{
		Flavors: map[string]*Flavor{"a": {WorkersAI: true, Endpoints: []Endpoint{{Name: "a", URL: "http://a"}}}},
		Callers: map[string]*CallerPolicy{"one": {Flavors: []string{"a", "b"}}},
	}
	if err := cat.Validate(); err == nil {
		t.Fatal("unknown flavor accepted")
	}
	if p := cat.Callers["one"]; p.WorkersAI || len(p.Endpoints) != 0 {
		t.Fatalf("failed resolution changed the policy: %+v", p)
	}
	cat.Flavors["b"] = &Flavor{Endpoints: []Endpoint{{Name: "b", URL: "http://b"}}}
	if err := cat.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := endpointNames(cat.Callers["one"]); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("endpoints = %v", got)
	}
}

func TestCatalogRejectsInvalidFlavors(t *testing.T) {
	const caller = "\ncallers: {one: {}}"
	flavor := func(endpoints string) string {
		return "flavors: {f: {endpoints: [" + endpoints + "]}}" + caller
	}
	for name, tc := range map[string]struct{ catalog, want string }{
		"unknown flavor":     {"callers: {one: {flavors: [missing]}}", `unknown flavor "missing"`},
		"empty reference":    {"callers: {one: {flavors: ['']}}", "flavor 0 has empty name"},
		"empty flavor name":  {"flavors: {'': {}}" + caller, "empty flavor name"},
		"nil flavor":         {"flavors: {f: null}" + caller, "nil definition"},
		"endpoint name":      {flavor("{url: 'http://a'}"), "has empty name"},
		"duplicate endpoint": {flavor("{name: a, url: 'http://a'}, {name: a, url: 'http://b'}"), "duplicates endpoint name"},
		"URL scheme":         {flavor("{name: a, url: 'ftp://a'}"), "invalid URL"},
		"URL userinfo":       {flavor("{name: a, url: 'http://u:p@a'}"), "invalid URL"},
		"auth mode":          {flavor("{name: a, url: 'http://a', auth: basic}"), "unsupported auth mode"},
		"no bearer file":     {flavor("{name: a, url: 'http://a', auth: bearer_file}"), "requires bearer_file"},
		"stray bearer file":  {flavor("{name: a, url: 'http://a', bearer_file: /t}"), "without auth: bearer_file"},
		"forwarded and file": {flavor("{name: a, url: 'http://a', auth: forward_bearer, bearer_file: /t}"), "with auth: forward_bearer"},
		"allowlist entry":    {flavor("{name: a, url: 'http://a', tools_allowlist: ['']}"), "empty tool name"},
		"static tool name":   {flavor("{name: a, url: 'http://a', tools: [{name: ''}]}"), "static tool 0 has empty name"},
		"same endpoint in two flavors": {`
flavors:
  f: {endpoints: [{name: a, url: 'http://a'}]}
  g: {endpoints: [{name: a, url: 'http://b'}]}
callers: {one: {flavors: [f, g]}}`, `caller "one" duplicates endpoint name "a"`},
		"same flavor twice": {`
flavors: {f: {endpoints: [{name: a, url: 'http://a'}]}}
callers: {one: {flavors: [f, f]}}`, `caller "one" duplicates endpoint name "a"`},
		"same endpoint in flavor and caller": {`
flavors: {f: {endpoints: [{name: a, url: 'http://a'}]}}
callers: {one: {flavors: [f], endpoints: [{name: a, url: 'http://b'}]}}`, `caller "one" duplicates endpoint name "a"`},
		"same tool in flavor and caller": {`
flavors: {f: {endpoints: [{name: a, url: 'http://a', tools: [{name: search}]}]}}
callers: {one: {flavors: [f], endpoints: [{name: b, url: 'http://b', tools: [{name: search}]}]}}`, `ambiguous tool name "search"`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseCatalog([]byte(tc.catalog))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

// The code-runner worker skips a tool outside the allowlist before it checks
// for an ambiguous name, so the catalog must accept the same case.
func TestAllowlistResolvesASharedStaticToolName(t *testing.T) {
	_, err := ParseCatalog([]byte(`
flavors: {f: {endpoints: [{name: a, url: 'http://a', tools_allowlist: [read], tools: [{name: read}, {name: search}]}]}}
callers: {one: {flavors: [f], endpoints: [{name: b, url: 'http://b', tools: [{name: search}]}]}}`))
	if err != nil {
		t.Fatal(err)
	}
}
