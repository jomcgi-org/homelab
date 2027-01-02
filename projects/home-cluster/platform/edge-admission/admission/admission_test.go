// Package admission_test sends objects to an API server that runs the edge
// admission policies. The deployed edge objects must pass, and each rule must
// refuse an object that breaks it.
package admission_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

const (
	argocd        = "system:serviceaccount:argocd:argocd-application-controller"
	deployments   = "system:serviceaccount:kube-system:deployment-controller"
	replicasets   = "system:serviceaccount:kube-system:replicaset-controller"
	garbage       = "system:serviceaccount:kube-system:generic-garbage-collector"
	onTunnel      = "parentRefs: [{namespace: cfgate-system, name: cloudflare-tunnel}]"
	toEdgeProxy   = "rules: [{backendRefs: [{name: edge-proxy, port: 80}]}]"
	t3Parent      = "parentRefs: [{name: edge, sectionName: http}]"
	t3Relay       = "rules: [{backendRefs: [{name: t3-relay, namespace: t3, port: 8080}]}]"
	envoyClass    = "controllerName: gateway.envoyproxy.io/gatewayclass-controller"
	tunnelClass   = "controllerName: cfgate.io/cloudflare-tunnel-controller"
	issuer        = "https://factory-auth.jomcgi.dev/application/o/any/"
	viaProxy      = "backendRefs: [{name: edge-proxy, port: 443}]"
	signIn        = "oidc: {provider: {issuer: " + issuer + ", " + viaProxy + "}, clientID: any, clientSecret: {name: any}}"
	keys          = "remoteJWKS: {uri: " + issuer + "jwks/, " + viaProxy + "}"
	token         = "jwt: {providers: [{name: any, issuer: " + issuer + ", " + keys + "}]}"
	allowAll      = "authorization: {defaultAction: Allow}"
	scotland      = "scotland-connector-rate-limit-capacity"
	scotlandPatch = `{type: type.googleapis.com/envoy.config.route.v3.RouteConfiguration, name: edge/edge/http, operation: {op: add, jsonPath: '..routes[?(@.name=~"^httproute/edge/scotland-connector/")]', path: typed_per_filter_config/envoy.filters.http.local_ratelimit/max_dynamic_descriptors, value: 10000}},
		{type: type.googleapis.com/envoy.config.route.v3.RouteConfiguration, name: edge/edge/http, operation: {op: add, jsonPath: '..routes[?(@.name=~"^httproute/edge/scotland-connector/")].typed_per_filter_config[''envoy.filters.http.local_ratelimit''].rate_limits[*]', path: actions/-, value: {extension: {name: envoy.rate_limit_descriptors.expr, typed_config: {"@type": type.googleapis.com/envoy.extensions.rate_limit_descriptors.expr.v3.Descriptor, descriptor_key: single_cf_identity, text: '("cf-connecting-ip" in request.headers && !request.headers["cf-connecting-ip"].contains(",")) ? "true" : "false"', skip_if_error: false}}}}},
		{type: type.googleapis.com/envoy.config.route.v3.RouteConfiguration, name: edge/edge/http, operation: {op: add, jsonPath: '..routes[?(@.name=~"^httproute/edge/scotland-connector/")].typed_per_filter_config[''envoy.filters.http.local_ratelimit''].descriptors[*]', path: entries/-, value: {key: single_cf_identity, value: "true"}}}`

	tunnelRule    = "Only an HTTPRoute in edge may attach to the tunnel Gateway, with the edge-proxy Service as its only backend and no filters."
	classRule     = "The only GatewayClasses are `edge` (Envoy Gateway, EnvoyProxy edge/edge) and `cfgate`."
	edgeGateway   = "Gateways of class edge belong in the edge namespace (edge/edge only)."
	tunnelGateway = "Gateways of class cfgate belong in cfgate-system (cloudflare-tunnel only)."
	envoyRule     = "EnvoyProxy, SecurityPolicy, EnvoyPatchPolicy, EnvoyExtensionPolicy, ClientTrafficPolicy and Backend objects belong in the edge namespace."
	publicRule    = "A SecurityPolicy must ask Authentik for a sign-in. Only the routes named in factory-edge-public-routes are public."
	groupRule     = "A sign-in admits every user of its Authentik application. Add an authorization that denies by default and names who may enter."
	patchRule     = "The only EnvoyPatchPolicy is scotland-connector-rate-limit-capacity, and each patch must be one of the Scotland route's rate-limit patches (projects/scotland-connector/factory/resources/rate-limit-patch.yaml), exactly."
	cfgateRule    = "CloudflareDNS and CloudflareTunnel objects belong in cfgate-system."
	t3Host        = "Only edge/t3 and the edge tunnel may route t3.jomcgi.dev."
	t3Backend     = "Only the T3 HTTPS route may use the relay as a backend."
	ateBackend    = "No route may use the T3-to-ATE bridge namespace as a backend."
	edgeHosts     = "Routes in edge must name only its assigned hostnames."
	t3Socket      = "Only the t3 relay may mount the node's T3 socket directory."
	ateSocket     = "Only the t3-ate bridge may mount the node's T3-to-ATE socket directory."
	eitherSocket  = t3Socket + "|" + ateSocket
	t3Owners      = "Argo CD and the Deployment controller own the T3 relay workloads."
	ateOwners     = "Argo CD and the Deployment controller own the T3-to-ATE bridge workloads."

	byArgoCD = `annotations: {as: "` + argocd + `"}`
)

type row struct{ message, object string }

// refused lists objects and the rule that must refuse each one. Every rule
// must have a row. An object with no namespace goes to `elsewhere`. The
// annotation `as` names the user that sends it.
var refused = slices.Concat([]row{
	{"Only the edge namespace may carry the factory.jomcgi.dev/edge label.", `{kind: Namespace, metadata: {labels: {factory.jomcgi.dev/edge: "true"}}}`},

	{classRule, class("second", envoyClass, "kind: EnvoyProxy, name: edge, namespace: edge")},
	{classRule, class("edge", envoyClass, "")},
	{classRule, class("edge", envoyClass, "kind: EnvoyProxy, name: other, namespace: edge")},
	{classRule, class("edge", envoyClass, "kind: EnvoyProxy, name: edge, namespace: elsewhere")},
	{classRule, class("edge", envoyClass, "kind: Other, name: edge, namespace: edge")},
	{classRule, class("second-tunnel", tunnelClass, "")},
	{classRule, class("cfgate", tunnelClass, "kind: EnvoyProxy, name: edge, namespace: edge")},

	{edgeGateway, gateway("", "edge", "edge")},
	{edgeGateway, gateway("edge", "second", "edge")},
	{tunnelGateway, gateway("", "cloudflare-tunnel", "cfgate")},
	{tunnelGateway, gateway("cfgate-system", "second", "cfgate")},
	{"A Gateway may not override its class's EnvoyProxy.", gateway("edge", "edge", "edge, infrastructure: {parametersRef: {group: gateway.envoyproxy.io, kind: EnvoyProxy, name: other}}")},
	{"ListenerSets may not attach to Gateways on this cluster.", gateway("edge", "edge", "edge, allowedListeners: {namespaces: {from: All}}")},

	{envoyRule, `{kind: EnvoyProxy, spec: {}}`},
	{envoyRule, security("elsewhere", httpRoutes("authentik"), allowAll)},
	{envoyRule, `{kind: EnvoyExtensionPolicy, spec: {targetRefs: [{group: gateway.networking.k8s.io, kind: HTTPRoute, name: any}]}}`},
	{envoyRule, `{kind: ClientTrafficPolicy, spec: {targetRefs: [{group: gateway.networking.k8s.io, kind: Gateway, name: edge}]}}`},
	{envoyRule, `{kind: Backend, spec: {endpoints: [{fqdn: {hostname: example.org, port: 443}}]}}`},
	{envoyRule, patches("elsewhere", scotland, scotlandPatch)},
	{envoyRule, security("kube-system", httpRoutes("authentik"), allowAll)},
	{patchRule, patches("edge", "second", scotlandPatch)},

	{tunnelRule, route("elsewhere", "", onTunnel+", "+toEdgeProxy)},
	{tunnelRule, route("elsewhere", "", "parentRefs: [{name: other}, {namespace: cfgate-system, name: cloudflare-tunnel}], "+toEdgeProxy)},
	{tunnelRule, route("cfgate-system", "", "parentRefs: [{name: cloudflare-tunnel}], "+toEdgeProxy)},
	{tunnelRule, route("edge", "factory.jomcgi.dev", onTunnel+", rules: [{backendRefs: [{name: other, port: 80}]}]")},
	{tunnelRule, route("edge", "factory.jomcgi.dev", onTunnel+", rules: [{backendRefs: [{name: edge-proxy, port: 80}, {name: other, port: 80}]}]")},
	{tunnelRule, route("edge", "factory.jomcgi.dev", onTunnel+", rules: [{backendRefs: [{name: edge-proxy, namespace: elsewhere, port: 80}]}]")},
	{tunnelRule, route("edge", "factory.jomcgi.dev", onTunnel+", rules: [{backendRefs: [{name: edge-proxy, port: 80}]}, {backendRefs: [{name: other, port: 80}]}]")},
	{tunnelRule, route("edge", "factory.jomcgi.dev", onTunnel+", rules: [{backendRefs: [{kind: Backend, name: edge-proxy, port: 80}]}]")},
	{tunnelRule, route("edge", "factory.jomcgi.dev", onTunnel+", rules: [{backendRefs: [{group: gateway.envoyproxy.io, name: edge-proxy, port: 80}]}]")},
	{tunnelRule, route("edge", "factory.jomcgi.dev", onTunnel+", rules: [{filters: [{type: RequestMirror, requestMirror: {backendRef: {name: other, port: 80}}}]}]")},
	{tunnelRule, route("edge", "factory.jomcgi.dev", onTunnel+", rules: [{backendRefs: [{name: edge-proxy, port: 80, filters: [{type: RequestHeaderModifier, requestHeaderModifier: {remove: [Cookie]}}]}]}]")},
	{tunnelRule, `{kind: GRPCRoute, metadata: {namespace: edge}, spec: {hostnames: [factory.jomcgi.dev], ` + onTunnel + `}}`},
	{tunnelRule, `{kind: TCPRoute, spec: {` + onTunnel + `, rules: [{backendRefs: [{name: other, port: 80}]}]}}`},
	{tunnelRule, `{kind: UDPRoute, spec: {` + onTunnel + `, rules: [{backendRefs: [{name: other, port: 80}]}]}}`},
	{tunnelRule, `{kind: TLSRoute, spec: {hostnames: [example.org], ` + onTunnel + `, rules: [{backendRefs: [{name: other, port: 443}]}]}}`},

	{t3Host, route("elsewhere", "example.org, t3.jomcgi.dev", t3Parent)},
	{t3Host, route("elsewhere, name: t3", "t3.jomcgi.dev", "parentRefs: [{namespace: edge, name: edge, sectionName: http}]")},
	{t3Host, route("edge", "t3.jomcgi.dev", t3Parent)},
	{t3Host, route("edge, name: t3", "t3.jomcgi.dev, factory.jomcgi.dev", t3Parent)},
	{t3Host, route("edge, name: t3", "t3.jomcgi.dev", "parentRefs: [{name: edge, sectionName: other}]")},
	{t3Host, route("edge, name: t3", "t3.jomcgi.dev", "parentRefs: [{name: other, sectionName: http}]")},
	{t3Host, route("edge, name: t3", "t3.jomcgi.dev", "parentRefs: [{name: edge, sectionName: http, namespace: elsewhere}]")},
	{t3Host, route("edge, name: t3", "t3.jomcgi.dev", "parentRefs: [{name: edge, sectionName: http, group: example.org}]")},
	{t3Host, route("edge, name: t3", "t3.jomcgi.dev", "parentRefs: [{name: edge, sectionName: http, kind: ListenerSet}]")},
	{t3Host, route("edge, name: t3", "t3.jomcgi.dev", "parentRefs: [{name: edge, sectionName: http}, {name: edge, sectionName: http, namespace: edge}]")},
	{t3Host, route("edge, name: tunnel", "t3.jomcgi.dev", t3Parent)},
	{t3Host, route("edge", "t3.jomcgi.dev", onTunnel+", "+toEdgeProxy)},
	{t3Host, `{kind: GRPCRoute, metadata: {namespace: edge, name: t3}, spec: {hostnames: [t3.jomcgi.dev], ` + t3Parent + `}}`},
	{"The T3 relay namespace may not create routes.", route("t3", "", "")},
	{"The T3-to-ATE bridge namespace may not create routes.", route("t3-ate", "", "")},
	{"The session-mesh namespace may not create routes.", route("session-mesh", "example.org", "")},
	{"Only the edge namespace may route jomcgi.app.", route("elsewhere", "example.org, jomcgi.app", "")},
	{"Only the edge namespace may route *.jomcgi.app.", route("elsewhere", "example.org, '*.jomcgi.app'", "")},
	{"The roam namespace may not create routes.", route("roam", "", "")},
	{"The roam-broker namespace may not create routes.", route("roam-broker", "", "")},
	{"The home-manager namespace may not create routes.", route("home-manager", "", "")},
	{t3Backend, route("edge", "factory.jomcgi.dev", t3Relay)},
	{t3Backend, route("edge, name: t3", "factory.jomcgi.dev", t3Relay)},
	{t3Backend, route("edge, name: t3", "t3.jomcgi.dev", t3Parent+", "+strings.Replace(t3Relay, "8080", "80", 1))},
	{t3Backend, route("edge, name: t3", "t3.jomcgi.dev", t3Parent+", "+strings.Replace(t3Relay, "t3-relay", "other", 1))},
	{t3Backend, route("edge, name: t3", "t3.jomcgi.dev", t3Parent+", "+strings.Replace(t3Relay, "name:", "kind: Backend, name:", 1))},
	{t3Backend, route("edge, name: t3", "t3.jomcgi.dev", t3Parent+", "+strings.Replace(t3Relay, "name:", "group: gateway.envoyproxy.io, name:", 1))},
	{t3Backend, route("edge, name: t3", "t3.jomcgi.dev", t3Parent+", "+strings.Replace(t3Relay, "rules: [{", "rules: [{filters: [{type: RequestHeaderModifier, requestHeaderModifier: {remove: [Cookie]}}], ", 1))},
	{t3Backend, route("edge, name: t3", "t3.jomcgi.dev", t3Parent+", "+strings.Replace(t3Relay, "port: 8080", "port: 8080, filters: [{type: RequestHeaderModifier, requestHeaderModifier: {remove: [Cookie]}}]", 1))},
	{edgeHosts, route("edge, annotations: {as: '"+garbage+"'}", "unassigned.jomcgi.dev", "")},

	{cfgateRule, `{kind: CloudflareDNS}`},
	{cfgateRule, `{kind: CloudflareTunnel}`},
	{ateSocket, pod("elsewhere", "default", "any-1", "/run/t3-ate-client/any.sock", "", "admin")},
},
	hostnames(),
	publicRoutes(),
	otherPatches(),
	perNamespace("t3", "t3-relay", "/run/t3-cluster", t3Backend, t3Socket, t3Owners),
	perNamespace("t3-ate", "t3-ate-bridge", "/run/t3-ate-bridge", ateBackend, ateSocket, ateOwners))

// hostnames breaks the rules that give each hostname and each namespace to the
// other. A route with no hostnames would take every hostname of the listener.
func hostnames() (rows []row) {
	for _, host := range []string{"factory-auth", "factory-kube", "home", "ha", "scotland-mcp", "github-hooks", "artifact", "hindsight", "gallery", "grimoire", "roam", "mesh-auth"} {
		rows = append(rows, row{"Only the edge namespace may route " + host + ".jomcgi.dev.", route("elsewhere", "example.org, "+host+".jomcgi.dev", "")})
	}
	for _, rule := range []struct{ namespace, host, message string }{
		{"edge", "factory.jomcgi.dev", edgeHosts},
		{"grimoire", "factory-plan.jomcgi.dev", "Routes in grimoire must name only its assigned hostnames."},
		{"factory", "factory-plan.jomcgi.dev", "Routes in the factory namespace must name only factory-plan.jomcgi.dev."},
		{"grafana", "factory-grafana.jomcgi.dev", "Routes in the grafana namespace must name only factory-grafana.jomcgi.dev or factory-runbooks.jomcgi.dev."},
		{"factory-landing", "factory.jomcgi.dev", "Routes in factory-landing must name only factory.jomcgi.dev."},
		{"argocd", "factory-argocd.jomcgi.dev", "Routes in argocd must name only factory-argocd.jomcgi.dev."},
	} {
		rows = append(rows,
			row{rule.message, route(rule.namespace, rule.host+", unassigned.jomcgi.dev", "")},
			row{rule.message, route(rule.namespace, "", "")},
			row{rule.message, route(rule.namespace, "", "hostnames: []")})
	}
	return append(rows, row{"Only edge and factory-landing may route factory.jomcgi.dev.", route("elsewhere", "example.org, factory.jomcgi.dev", "")})
}

// publicRoutes breaks the rules that give every other route a sign-in: with a
// policy that asks for none, or a weak one, on other targets, or for everyone.
func publicRoutes() (rows []row) {
	for _, spec := range []string{
		"cors: {allowOrigins: ['*']}",
		"authorization: {defaultAction: Deny, rules: [{action: Allow, principal: {clientCIDRs: [192.0.2.0/24]}}]}",
		"basicAuth: {users: {name: any}}",
		"apiKeyAuth: {credentialRefs: [{name: any}], extractFrom: [{headers: [any]}]}",
		"extAuth: {http: {backendRefs: [{name: any, port: 80}]}}",
		"mergeType: JSONMerge, " + allowAll,
		strings.Replace(signIn, "factory-auth.jomcgi.dev", "factory-auth.jomcgi.dev.example.org", 1),
		strings.Replace(signIn, "provider: {", "provider: {tokenEndpoint: https://example.org/, ", 1),
		strings.Replace(signIn, "edge-proxy", "any", 1),
		strings.Replace(signIn, "edge-proxy", "edge-proxy, namespace: any", 1),
		strings.Replace(signIn, "oidc: {", "oidc: {passThroughAuthHeader: true, ", 1),
		strings.Replace(token, "jwt: {", "jwt: {optional: true, ", 1),
		strings.Replace(token, "jwt: {", "jwt: {failOpen: true, ", 1),
		strings.Replace(token, "issuer: "+issuer+", ", "", 1),
		strings.Replace(token, "issuer: "+issuer, "issuer: https://example.org/", 1),
		strings.Replace(token, "uri: "+issuer, "uri: https://example.org/", 1),
		strings.Replace(token, "edge-proxy", "any", 1),
		strings.Replace(token, "edge-proxy", "edge-proxy, namespace: any", 1),
		strings.Replace(token, keys, "localJWKS: {type: Inline, inline: any}", 1),
		strings.Replace(token, "providers: [", "providers: [{name: other, issuer: https://example.org/, remoteJWKS: {uri: https://example.org/}}, ", 1),
	} {
		rows = append(rows, row{publicRule, security("edge", httpRoutes("any"), spec)})
	}
	for _, targets := range []string{
		httpRoutes("authentik", "any"),
		strings.Replace(httpRoutes("authentik"), "HTTPRoute", "GRPCRoute", 1),
		"targetRef: {group: gateway.networking.k8s.io, kind: HTTPRoute, name: authentik}",
		httpRoutes("authentik") + ", targetSelectors: [{kind: HTTPRoute, matchLabels: {any: any}}]",
	} {
		rows = append(rows, row{publicRule, security("edge", targets, allowAll)})
	}
	for _, name := range []string{"any", "artifact", "codex-admin", "gallery", "grimoire-campaign", "grimoire-corpus", "hindsight", "home-assistant", "home-manager", "kube-api", "oidc-sentinel", "roam", "session-mesh", "t3"} {
		rows = append(rows, row{publicRule, security("edge", httpRoutes(name), allowAll)})
	}
	// PLAT-2 delegates authentication only on the whole session-mesh route (373e007d50).
	for _, targets := range []string{
		httpRoutes("any"),
		httpRoutes("session-mesh", "authentik"),
		strings.Replace(httpRoutes("session-mesh"), "HTTPRoute", "GRPCRoute", 1),
		strings.Replace(httpRoutes("session-mesh"), "name:", "sectionName: any, name:", 1),
		httpRoutes("session-mesh") + ", targetSelectors: [{kind: HTTPRoute, matchLabels: {any: any}}]",
	} {
		rows = append(rows, row{publicRule, security("edge, name: session-mesh-own-oidc", targets, allowAll)})
	}
	rows = append(rows, row{groupRule, security("edge, name: grimoire-campaign", httpRoutes("any"), signIn)})
	for _, metadata := range []string{byArgoCD, "labels: {any: any}"} {
		rows = append(rows, row{publicRule, security("edge, "+metadata, httpRoutes("any"), allowAll)})
	}
	for _, spec := range []string{signIn, token, signIn + ", " + allowAll} {
		rows = append(rows, row{groupRule, security("edge", httpRoutes("any"), spec)})
	}
	return rows
}

// otherPatches changes one part of the Scotland patch policy at a time.
// Another patch could remove the sign-in filter from a route.
func otherPatches() (rows []row) {
	for _, change := range [][2]string{
		{"group: gateway.networking.k8s.io", "group: example.org"},
		{"kind: Gateway,", "kind: GatewayClass,"},
		{"name: edge}", "name: other}"},
		{"route.v3.RouteConfiguration", "listener.v3.Listener"},
		{"edge/edge/http", "edge/edge/other"},
		{"op: add", "op: replace"},
		{"/scotland-connector/\")]'", "/t3/\")]'"},
		{"max_dynamic_descriptors", "status_code"},
		{"value: 10000", "value: 0"},
		{"/scotland-connector/\")].typed_per_filter_config[''envoy.filters.http.local_ratelimit''].rate_limits", "/t3/\")].typed_per_filter_config[''envoy.filters.http.local_ratelimit''].rate_limits"},
		{"actions/-", "stage"},
		{"{extension:", "{other: any, extension:"},
		{"{name: envoy.rate_limit_descriptors", "{other: any, name: envoy.rate_limit_descriptors"},
		{"name: envoy.rate_limit_descriptors.expr", "name: other"},
		{`{"@type"`, `{other: any, "@type"`},
		{"v3.Descriptor", "v3.Other"},
		{"descriptor_key: single_cf_identity", "descriptor_key: other"},
		{`("cf-connecting-ip" in request.headers`, `(true`},
		{"skip_if_error: false", "skip_if_error: true"},
		{"/scotland-connector/\")].typed_per_filter_config[''envoy.filters.http.local_ratelimit''].descriptors", "/t3/\")].typed_per_filter_config[''envoy.filters.http.local_ratelimit''].descriptors"},
		{"entries/-", "token_bucket"},
		{"{key:", "{other: any, key:"},
		{"key: single_cf_identity, value", "key: other, value"},
		{`value: "true"`, `value: "false"`},
	} {
		rows = append(rows, row{patchRule, strings.Replace(patches("edge", scotland, scotlandPatch), change[0], change[1], 1)})
	}
	return rows
}

// perNamespace breaks the backend, socket and owner rules of one bridge.
func perNamespace(namespace, name, socket, backend, mount, owners string) []row {
	other := "{name: " + name + ", namespace: " + namespace + ", port: 8080}"
	mirror := "filters: [{type: RequestMirror, requestMirror: {backendRef: " + other + "}}]"
	deployed := pod(namespace, name, name+"-1", socket, "Directory", replicasets)
	rows := []row{
		{backend, route("elsewhere", "", "rules: [{backendRefs: ["+other+"]}]")},
		{backend, route("elsewhere", "", "rules: [{"+mirror+"}]")},
		{backend, route("elsewhere", "", "rules: [{backendRefs: [{name: own, port: 80, "+mirror+"}]}]")},

		{mount, pod(namespace, name, name+"-1", socket, "Directory", "admin")},
		{mount, pod("elsewhere", name, name+"-1", socket, "Directory", replicasets)},
		{mount, pod(namespace, "default", name+"-1", socket, "Directory", replicasets)},
		{mount, pod(namespace, name, "other-1", socket, "Directory", replicasets)},
		{mount, pod(namespace, name, name+"-1", socket, "DirectoryOrCreate", replicasets)},
		{mount, pod(namespace, name, name+"-1", socket+"/", "Directory", replicasets)},
		{mount, pod("kube-system", "default", "any-1", socket, "Directory", "admin")},
		{mount, strings.Replace(deployed, "kind: ReplicaSet", "kind: Other", 1)},
		{mount, strings.Replace(deployed, "controller: true", "controller: false", 1)},
		{mount, strings.Replace(deployed, "volumes: [", "volumes: [{name: second, hostPath: {path: "+socket+"/any}}, ", 1)},

		{owners, workload("Deployment", namespace, "other", "admin")},
	}
	for _, path := range []string{socket + "/any.sock", "/var" + socket, "/" + strings.ReplaceAll(socket, "/", "//")} {
		rows = append(rows, row{mount, pod("elsewhere", "default", "any-1", path, "", "admin")})
	}
	for _, path := range []string{"/", "/var", "/run", "/run/", "/var/run", "/./run", "/tmp/."} {
		rows = append(rows, row{eitherSocket, pod(namespace, name, name+"-1", path, "Directory", replicasets)})
	}
	for _, as := range []string{"admin", deployments, replicasets, garbage} {
		rows = append(rows, row{owners, workload("Deployment", namespace, name, as)})
	}
	for _, as := range []string{"admin", argocd, replicasets, garbage} {
		rows = append(rows, row{owners, workload("ReplicaSet", namespace, name+"-1", as)})
	}
	for _, object := range []string{"kind: ConfigMap", "kind: ServiceAccount", "kind: Service, spec: {ports: [{port: 80}]}"} {
		rows = append(rows, row{owners, fmt.Sprintf("{%s, metadata: {namespace: %s, name: %s-any}}", object, namespace, name)})
	}
	return rows
}

// admitted holds the objects that a controller or another chart sends. The
// test adds the rendered edge chart and the tunnel manifests.
var admitted = []string{
	`{kind: Namespace, metadata: {name: edge, labels: {factory.jomcgi.dev/edge: "true"}}}`,
	`{kind: Namespace, metadata: {name: ordinary}}`,
	patches("edge", scotland, scotlandPatch),
	route("edge, name: session-mesh", "mesh-auth.jomcgi.dev, jomcgi.app, '*.jomcgi.app'", t3Parent),
	security("edge", httpRoutes("scotland-connector"), allowAll),
	security("edge", httpRoutes("codex-admin"), signIn+", authorization: {defaultAction: Deny}"),
	route("argocd", "factory-argocd.jomcgi.dev", ""),
	route("factory", "factory-plan.jomcgi.dev", ""),
	route("factory-landing", "factory.jomcgi.dev", ""),
	route("grafana", "factory-grafana.jomcgi.dev", ""),
	route("grafana", "factory-runbooks.jomcgi.dev", ""),
	pod("t3", "t3-relay", "t3-relay-1", "/run/t3-cluster", "Directory", replicasets),
	pod("t3-ate", "t3-ate-bridge", "t3-ate-bridge-1", "/run/t3-ate-bridge", "Directory", replicasets),
	pod("elsewhere", "default", "any-1", "/run/containerd", "", "admin"),
	`{kind: Pod, spec: {containers: [{name: any, image: any}]}}`,
	`{kind: Pod, spec: {containers: [{name: any, image: any}], volumes: [{name: any, emptyDir: {}}]}}`,
	workload("Deployment", "elsewhere", "any", "admin"),
	workload("Deployment", "t3", "t3-relay", argocd),
	workload("ReplicaSet", "t3", "t3-relay-1", deployments),
	`{kind: ServiceAccount, metadata: {namespace: t3, name: t3-relay, ` + byArgoCD + `}}`,
	`{kind: Service, metadata: {namespace: t3, name: t3-relay, ` + byArgoCD + `}, spec: {ports: [{port: 8080}]}}`,
	workload("Deployment", "t3-ate", "t3-ate-bridge", argocd),
	workload("ReplicaSet", "t3-ate", "t3-ate-bridge-1", deployments),
	`{kind: ServiceAccount, metadata: {namespace: t3-ate, name: t3-ate-bridge, ` + byArgoCD + `}}`,
	`{kind: ConfigMap, metadata: {namespace: t3-ate, name: t3-ate-bridge, ` + byArgoCD + `}}`,
	`{kind: ConfigMap, metadata: {namespace: t3, name: kube-root-ca.crt}}`,
	`{kind: ConfigMap, metadata: {namespace: t3-ate, name: kube-root-ca.crt}}`,
}

func class(name, controller, parameters string) string {
	if parameters != "" {
		parameters = ", parametersRef: {group: gateway.envoyproxy.io, " + parameters + "}"
	}
	return fmt.Sprintf("{kind: GatewayClass, metadata: {name: %s}, spec: {%s%s}}", name, controller, parameters)
}

func gateway(namespace, name, class string) string {
	return fmt.Sprintf("{kind: Gateway, metadata: {namespace: %s, name: %s}, spec: {listeners: [{name: http, protocol: HTTP, port: 80}], gatewayClassName: %s}}", namespace, name, class)
}

func route(namespace, hostnames, spec string) string {
	if hostnames != "" {
		hostnames = "hostnames: [" + hostnames + "], "
	}
	return fmt.Sprintf("{kind: HTTPRoute, metadata: {namespace: %s}, spec: {%s%s}}", namespace, hostnames, spec)
}

func httpRoutes(names ...string) string {
	return "targetRefs: [{group: gateway.networking.k8s.io, kind: HTTPRoute, name: " + strings.Join(names, "}, {group: gateway.networking.k8s.io, kind: HTTPRoute, name: ") + "}]"
}

func security(namespace, targets, spec string) string {
	return fmt.Sprintf("{kind: SecurityPolicy, metadata: {namespace: %s}, spec: {%s, %s}}", namespace, targets, spec)
}

func patches(namespace, name, list string) string {
	return fmt.Sprintf("{kind: EnvoyPatchPolicy, metadata: {namespace: %s, name: %s}, spec: {type: JSONPatch, targetRef: {group: gateway.networking.k8s.io, kind: Gateway, name: edge}, jsonPatches: [%s]}}", namespace, name, list)
}

func pod(namespace, account, owner, path, volumeType, as string) string {
	return fmt.Sprintf(`{kind: Pod, metadata: {namespace: %s, annotations: {as: "%s"}, ownerReferences: [{apiVersion: apps/v1, kind: ReplicaSet, name: %s, uid: any, controller: true}]}, spec: {serviceAccountName: %s, containers: [{name: any, image: any}], volumes: [{name: any, hostPath: {path: "%s", type: "%s"}}]}}`, namespace, as, owner, account, path, volumeType)
}

func workload(kind, namespace, name, as string) string {
	return fmt.Sprintf(`{kind: %s, metadata: {namespace: %s, name: %s, annotations: {as: "%s"}}, spec: {selector: {matchLabels: {app: any}}, template: {metadata: {labels: {app: any}}, spec: {containers: [{name: any, image: any}]}}}}`, kind, namespace, name, as)
}

var apiVersions = map[string]string{
	"Pod": "v1", "Namespace": "v1", "ConfigMap": "v1", "Service": "v1", "ServiceAccount": "v1",
	"Deployment": "apps/v1", "ReplicaSet": "apps/v1",
	"CloudflareDNS": "cfgate.io/v1alpha1", "CloudflareTunnel": "cfgate.io/v1alpha1",
	"Gateway": "gateway.networking.k8s.io/v1", "GatewayClass": "gateway.networking.k8s.io/v1",
	"HTTPRoute": "gateway.networking.k8s.io/v1", "GRPCRoute": "gateway.networking.k8s.io/v1",
	"TCPRoute": "gateway.networking.k8s.io/v1", "TLSRoute": "gateway.networking.k8s.io/v1",
	"UDPRoute": "gateway.networking.k8s.io/v1", "Backend": "gateway.envoyproxy.io/v1alpha1",
	"EnvoyProxy": "gateway.envoyproxy.io/v1alpha1", "SecurityPolicy": "gateway.envoyproxy.io/v1alpha1",
	"EnvoyPatchPolicy": "gateway.envoyproxy.io/v1alpha1", "ClientTrafficPolicy": "gateway.envoyproxy.io/v1alpha1",
	"EnvoyExtensionPolicy": "gateway.envoyproxy.io/v1alpha1",
}

func input(t *testing.T, key string) string {
	t.Helper()
	path := os.Getenv(key)
	if path == "" {
		t.Fatalf("missing %s; run the admission_test Bazel target", key)
	}
	if !filepath.IsAbs(path) && os.Getenv("TEST_SRCDIR") != "" {
		path = filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), path)
	}
	return path
}

func parse(t *testing.T, data []byte) (objects []*unstructured.Unstructured) {
	t.Helper()
	decoder := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), 4096)
	for {
		object := &unstructured.Unstructured{}
		err := decoder.Decode(&object.Object)
		if errors.Is(err, io.EOF) {
			return objects
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(object.Object) != 0 {
			objects = append(objects, object)
		}
	}
}

func run(t *testing.T, tool string, args ...string) []byte {
	t.Helper()
	command := exec.CommandContext(t.Context(), input(t, tool), args...)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", tool, args, err, stderr.String())
	}
	return output
}

// build renders the directory of a kustomization, as Argo CD does.
func build(t *testing.T, key string) []*unstructured.Unstructured {
	t.Helper()
	return parse(t, run(t, "KUSTOMIZE_BIN", "build", filepath.Dir(input(t, key))))
}

// inline completes a one-line object. number keeps the generated names apart.
func inline(t *testing.T, text string, number int) *unstructured.Unstructured {
	t.Helper()
	objects := parse(t, []byte(text))
	if len(objects) != 1 {
		t.Fatalf("want one object in %s", text)
	}
	object := objects[0]
	object.SetAPIVersion(apiVersions[object.GetKind()])
	if object.GetName() == "" {
		object.SetName(fmt.Sprintf("case-%d", number))
	}
	if object.GetNamespace() == "" && object.GetKind() != "Namespace" && object.GetKind() != "GatewayClass" {
		object.SetNamespace("elsewhere")
	}
	return object
}

// crds writes the released Gateway API and Envoy Gateway schemas, and open
// schemas for the two cfgate kinds. Their guard reads only the namespace.
func crds(t *testing.T) string {
	t.Helper()
	archives, err := filepath.Glob(filepath.Join(filepath.Dir(input(t, "EDGE_CHART")), "charts/gateway-crds-helm-*.tgz"))
	if err != nil || len(archives) != 1 {
		t.Fatalf("want one CRD archive, got %v: %v", archives, err)
	}
	released := run(t, "HELM_BIN", "template", archives[0], "--set", "crds.gatewayAPI.enabled=true,crds.envoyGateway.enabled=true")
	for plural, kind := range map[string]string{"cloudflarednses": "CloudflareDNS", "cloudflaretunnels": "CloudflareTunnel"} {
		released = fmt.Appendf(released, "\n---\n{apiVersion: apiextensions.k8s.io/v1, kind: CustomResourceDefinition, metadata: {name: %[1]s.cfgate.io}, spec: {group: cfgate.io, scope: Namespaced, names: {kind: %[2]s, plural: %[1]s}, versions: [{name: v1alpha1, served: true, storage: true, schema: {openAPIV3Schema: {type: object, x-kubernetes-preserve-unknown-fields: true}}}]}}\n", plural, kind)
	}
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "crds.yaml"), released, 0o600); err != nil {
		t.Fatal(err)
	}
	return directory
}

func startAPIServer(t *testing.T) *rest.Config {
	t.Helper()
	assets := filepath.Dir(input(t, "TEST_APISERVER"))
	for _, binary := range []string{"kube-apiserver", "etcd", "kubectl"} {
		t.Setenv("TEST_ASSET_"+strings.ToUpper(strings.ReplaceAll(binary, "-", "_")), filepath.Join(assets, binary))
	}
	useExisting := false
	environment := &envtest.Environment{
		UseExistingCluster:    &useExisting,
		BinaryAssetsDirectory: assets,
		CRDDirectoryPaths:     []string{crds(t)},
		ErrorIfCRDPathMissing: true,
		CRDInstallOptions:     envtest.CRDInstallOptions{MaxTime: time.Minute},
		// A busy machine can need more than the default 20 s.
		ControlPlaneStartTimeout: time.Minute,
		ControlPlaneStopTimeout:  time.Minute,
	}
	// The sandbox has only loopback, and the API server cannot derive an
	// advertise address from it.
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
	config.QPS = -1
	return config
}

type server struct {
	t       *testing.T
	config  *rest.Config
	clients map[string]client.Client
}

// as returns a client for the user in the object's annotation.
func (s *server) as(user string) client.Client {
	s.t.Helper()
	if s.clients[user] == nil {
		config := rest.CopyConfig(s.config)
		if user != "" {
			config.Impersonate = rest.ImpersonationConfig{UserName: user, Groups: []string{"system:masters"}}
		}
		created, err := client.New(config, client.Options{})
		if err != nil {
			s.t.Fatal(err)
		}
		s.clients[user] = created
	}
	return s.clients[user]
}

func (s *server) stored(object *unstructured.Unstructured) *unstructured.Unstructured {
	s.t.Helper()
	stored := &unstructured.Unstructured{}
	stored.SetGroupVersionKind(object.GroupVersionKind())
	if err := s.as("").Get(s.t.Context(), client.ObjectKeyFromObject(object), stored); err != nil {
		s.t.Fatal(err)
	}
	return stored
}

// send creates the object, or gives its content to the object of that name.
func (s *server) send(object *unstructured.Unstructured, update bool, dryRun bool) error {
	ctx := s.t.Context()
	object = object.DeepCopy()
	sender := s.as(object.GetAnnotations()["as"])
	if !update {
		options := []client.CreateOption{client.FieldValidation("Strict")}
		if dryRun {
			options = append(options, client.DryRunAll)
		}
		return sender.Create(ctx, object, options...)
	}
	stored := s.stored(object)
	object.SetResourceVersion(stored.GetResourceVersion())
	// A Pod or Service keeps the fields that the server filled in.
	if kind := object.GetKind(); kind == "Pod" || kind == "Service" {
		object.Object["spec"] = stored.Object["spec"]
	}
	annotations := map[string]string{"changed": "true"}
	for key, value := range object.GetAnnotations() {
		annotations[key] = value
	}
	object.SetAnnotations(annotations)
	options := []client.UpdateOption{client.FieldValidation("Strict")}
	if dryRun {
		options = append(options, client.DryRunAll)
	}
	return sender.Update(ctx, object, options...)
}

func denied(err error, message string) bool {
	if err == nil {
		return false
	}
	for _, text := range strings.Split(message, "|") {
		if strings.Contains(err.Error(), "denied request: "+text) {
			return true
		}
	}
	return false
}

func TestEdgeAdmission(t *testing.T) {
	policies := build(t, "EDGE_ADMISSION")
	s := &server{t: t, config: startAPIServer(t), clients: map[string]client.Client{}}
	for _, name := range []string{"elsewhere", "cfgate-system", "argocd", "factory", "factory-landing", "grafana", "grimoire", "roam", "roam-broker", "home-manager", "session-mesh", "t3", "t3-ate"} {
		if err := s.send(inline(t, "{kind: Namespace, metadata: {name: "+name+"}}", 0), false, false); err != nil {
			t.Fatal(err)
		}
	}

	var allowed, broken []*unstructured.Unstructured
	for number, text := range admitted {
		allowed = append(allowed, inline(t, text, number))
	}
	deployed := parse(t, run(t, "HELM_BIN", "template", "edge", filepath.Dir(input(t, "EDGE_CHART")), "--namespace", "edge"))
	// Exercise the staged routes against the released CRDs and the admission guards.
	cutover := parse(t, run(t, "HELM_BIN", "template", "edge", filepath.Dir(input(t, "EDGE_CHART")), "--namespace", "edge", "--set", "homeManager.enabled=true,homeAssistant.hostname=ha.jomcgi.dev"))
	for _, object := range cutover {
		if strings.HasPrefix(object.GetName(), "home-manager") || object.GetName() == "home-assistant" {
			deployed = append(deployed, object)
		}
	}
	deployed = append(append(deployed, build(t, "EDGE_TUNNEL")...), build(t, "FACTORY_EDGE")...)
	for _, object := range deployed {
		if group := object.GroupVersionKind().Group; strings.HasPrefix(group, "gateway.") || group == "cfgate.io" {
			allowed = append(allowed, object)
		}
	}
	// The factory chart and the Scotland connector also install policies in edge.
	for _, key := range []string{"FACTORY_RENDER", "SCOTLAND_ROUTE"} {
		data, err := os.ReadFile(input(t, key))
		if err != nil {
			t.Fatal(err)
		}
		before := len(allowed)
		for _, object := range parse(t, data) {
			if object.GetKind() == "SecurityPolicy" {
				allowed = append(allowed, object)
			}
		}
		if len(allowed) == before {
			t.Fatalf("%s contains no SecurityPolicy", key)
		}
	}
	for number, r := range refused {
		broken = append(broken, inline(t, r.object, 100+number))
	}

	// Without the policies, the server must take every object. Only a policy can
	// then refuse one, and each object has a stored version to update.
	for _, object := range append(append([]*unstructured.Unstructured{}, allowed...), broken...) {
		err := s.send(object, false, false)
		if apierrors.IsAlreadyExists(err) {
			err = s.send(object, true, false)
		}
		if err != nil {
			t.Errorf("%s %s/%s fails without policies: %v", object.GetKind(), object.GetNamespace(), object.GetName(), err)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	terminating := []*unstructured.Unstructured{
		inline(t, "{kind: HTTPRoute, metadata: {name: ending, namespace: argocd, finalizers: [test/hold]}, spec: {hostnames: [retired.jomcgi.dev]}}", 0),
		inline(t, "{kind: SecurityPolicy, metadata: {name: ending, namespace: edge, finalizers: [test/hold]}, spec: {"+httpRoutes("retired")+"}}", 0),
		inline(t, "{kind: ConfigMap, metadata: {name: t3-relay-ending, namespace: t3, finalizers: [test/hold]}}", 0),
		inline(t, "{kind: ConfigMap, metadata: {name: t3-ate-bridge-ending, namespace: t3-ate, finalizers: [test/hold]}}", 0),
	}
	for _, object := range terminating {
		if err := s.send(object, false, false); err != nil {
			t.Fatal(err)
		}
		if err := s.as("").Delete(t.Context(), object); err != nil {
			t.Fatal(err)
		}
	}

	owner := map[string]string{}
	for _, object := range policies {
		if err := s.send(object, false, false); err != nil {
			t.Fatal(err)
		}
		// The API server admits what a removed guard refused.
		if options := object.GetAnnotations()["argocd.argoproj.io/sync-options"]; options != "Prune=false,Delete=false" {
			t.Errorf("Argo CD can remove %s %s: sync options %q", object.GetKind(), object.GetName(), options)
		}
		// An object that makes a rule fail to evaluate must not pass.
		if failure, found, _ := unstructured.NestedString(object.Object, "spec", "failurePolicy"); found && failure != "Fail" {
			t.Errorf("%s has failurePolicy %s", object.GetName(), failure)
		}
		// A selector can exempt a namespace that no row here uses.
		selectors, _, _ := unstructured.NestedMap(object.Object, "spec", "matchConstraints")
		delete(selectors, "resourceRules")
		if _, found, _ := unstructured.NestedMap(object.Object, "spec", "matchResources"); found || len(selectors) != 0 {
			t.Errorf("%s does not apply to every object of its kinds", object.GetName())
		}
		validations, _, _ := unstructured.NestedSlice(object.Object, "spec", "validations")
		for _, validation := range validations {
			owner[validation.(map[string]any)["message"].(string)] = object.GetName()
		}
	}
	untested, ready := map[string]bool{}, map[string]bool{"": true}
	for message := range owner {
		untested[message] = true
	}
	for number, r := range refused {
		delete(untested, r.message)
		// The server enforces a new policy a moment after it stores it.
		for deadline := time.Now().Add(30 * time.Second); !ready[owner[r.message]]; time.Sleep(100 * time.Millisecond) {
			ready[owner[r.message]] = denied(s.send(broken[number], false, true), r.message) || time.Now().After(deadline)
		}
	}
	for message := range untested {
		t.Errorf("no object breaks the rule %q of %s", message, owner[message])
	}

	for number, r := range refused {
		for _, update := range []bool{false, true} {
			if err := s.send(broken[number], update, true); !denied(err, r.message) {
				t.Errorf("update=%t of %s\nwant denial %q\ngot %v", update, r.object, r.message, err)
			}
		}
	}
	// The schema keeps the controller of a stored class, so only a create can
	// break this part of the rule.
	for _, object := range []string{
		class("edge", "controllerName: example.org/other", "kind: EnvoyProxy, name: edge, namespace: edge"),
		class("cfgate", "controllerName: example.org/other", ""),
	} {
		if err := s.send(inline(t, object, 0), false, true); !denied(err, classRule) {
			t.Errorf("create of %s\nwant denial %q\ngot %v", object, classRule, err)
		}
	}
	for _, object := range allowed {
		for _, update := range []bool{false, true} {
			if err := s.send(object, update, true); err != nil && !apierrors.IsAlreadyExists(err) {
				t.Errorf("update=%t of deployed %s %s/%s: %v", update, object.GetKind(), object.GetNamespace(), object.GetName(), err)
			}
		}
		// The relay and the bridge hold a socket, so no user may add a debug container.
		if object.GetKind() != "Pod" || object.GetNamespace() == "elsewhere" {
			continue
		}
		pod := s.stored(object)
		pod.Object["spec"].(map[string]any)["ephemeralContainers"] = []any{map[string]any{"name": "debug", "image": "any"}}
		if err := s.as(replicasets).SubResource("ephemeralcontainers").Update(t.Context(), pod, client.DryRunAll); !denied(err, eitherSocket) {
			t.Errorf("debug container in %s: %v", object.GetNamespace(), err)
		}
	}

	// The garbage collector may finish the deletion of an object that breaks a
	// rule, but an administrator may not. The collector may not change a route
	// or its sign-in while it does.
	changes := map[string]map[string]any{
		"HTTPRoute":      {"hostnames": []any{"other.jomcgi.dev"}},
		"SecurityPolicy": {"authorization": map[string]any{"defaultAction": "Allow"}},
	}
	for _, object := range terminating {
		ending := s.stored(object)
		ending.SetFinalizers(nil)
		if err := s.as(garbage).Update(t.Context(), ending.DeepCopy(), client.DryRunAll); err != nil {
			t.Errorf("garbage collection of %s: %v", object.GetName(), err)
		}
		if err := s.as("").Update(t.Context(), ending.DeepCopy(), client.DryRunAll); !denied(err, "") {
			t.Errorf("deletion of %s by another user: %v", object.GetName(), err)
		}
		if change := changes[ending.GetKind()]; change != nil {
			maps.Copy(ending.Object["spec"].(map[string]any), change)
			if err := s.as(garbage).Update(t.Context(), ending, client.DryRunAll); !denied(err, "") {
				t.Errorf("changed spec of %s: %v", object.GetName(), err)
			}
		}
	}
}
