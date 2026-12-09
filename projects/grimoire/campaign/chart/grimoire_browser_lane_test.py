"""The friends lane serves the client-only UI at the root of its host, and
only its listed API paths.

The edge chart owns the lane's routes and login policy
(projects/home-cluster/platform/edge/chart/templates/grimoire-route.yaml),
because only the edge namespace may hold a SecurityPolicy. This chart sets
the one browser origin the API accepts the session cookie from.
"""

import os
import subprocess
from pathlib import Path

import pytest
import yaml

from grimoire.browser_lane import BROWSER_API_PREFIXES

CHART = Path(__file__).resolve().parent
REPO = CHART.parents[3]
EDGE = REPO / "projects/home-cluster/platform/edge/chart"
APPLICATION = REPO / "projects/grimoire/campaign/deploy/application.yaml"
DIGEST = "sha256:" + "0" * 64
HOST = "grimoire.jomcgi.dev"
LEGACY_HOST = "friends.jomcgi.dev"

# BROWSER_API_PREFIXES in grimoire/browser_lane.py, where
# grimoire/browser_lane_test.py proves every routed path enforces the Grimoire
# identity. The edge chart's grimoire.apiPrefixes must equal it.
API_PREFIXES = list(BROWSER_API_PREFIXES)


def helm(name, chart, namespace, *settings):
    command = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        name,
        str(chart),
        "--namespace",
        namespace,
    ]
    for value in settings:
        command += ["--set", value]
    result = subprocess.run(
        command, capture_output=True, text=True, timeout=120, check=False
    )
    assert result.returncode == 0, result.stderr
    return [doc for doc in yaml.safe_load_all(result.stdout) if doc]


def edge(*settings):
    return helm("edge", EDGE, "edge", *settings)


def campaign(*settings):
    return helm(
        "grimoire-campaign",
        CHART,
        "grimoire",
        f"image.digest={DIGEST}",
        *settings,
    )


def find(docs, kind, name):
    (doc,) = [
        doc for doc in docs if doc["kind"] == kind and doc["metadata"]["name"] == name
    ]
    return doc


def rules_by_path(route):
    return {
        match["path"]["value"]: rule
        for rule in route["spec"]["rules"]
        for match in rule["matches"]
    }


def backend_env(docs):
    return {
        entry["name"]: entry.get("value")
        for doc in docs
        if doc["kind"] == "Deployment"
        for container in doc["spec"]["template"]["spec"]["containers"]
        if container["name"] == "api"
        for entry in container.get("env", [])
    }


def api_port(docs):
    return next(
        port["port"]
        for doc in docs
        if doc["kind"] == "Service" and doc["metadata"]["name"] == "grimoire-campaign"
        for port in doc["spec"]["ports"]
        if port["name"] == "http"
    )


BACKEND = {
    "group": "",
    "kind": "Service",
    "name": "grimoire-campaign",
    "namespace": "grimoire",
    "port": 8080,
    "weight": 1,
}


def test_the_values_list_equals_browser_api_prefixes():
    values = yaml.safe_load((EDGE / "values.yaml").read_text())
    assert values["grimoire"]["apiPrefixes"] == API_PREFIXES


def test_the_backend_is_the_campaign_api_port():
    assert BACKEND["port"] == api_port(campaign())


def test_a_disabled_lane_routes_nothing():
    docs = edge("grimoire.enabled=false")
    assert not [doc for doc in docs if "grimoire" in doc["metadata"]["name"]]
    assert "GRIMOIRE_BROWSER_ORIGIN" not in backend_env(campaign())


def test_the_campaign_chart_routes_nothing_itself():
    docs = campaign(f"browser.origin=https://{HOST}", "api.replicas=1")
    assert not {
        "HTTPRoute",
        "SecurityPolicy",
        "BackendTrafficPolicy",
        "OnePasswordItem",
    } & {
        doc["kind"]
        for doc in docs
        if doc["metadata"]["name"] != "ghcr-imagepull-secret"
    }


def test_the_lane_routes_the_ui_and_exactly_the_listed_api_prefixes():
    route = find(edge(), "HTTPRoute", "grimoire-campaign")
    rules = rules_by_path(route)
    assert sorted(rules) == sorted([*API_PREFIXES, "/api", "/internal", "/"])
    # One rule for each prefix, one 404 rule, one app rule.
    assert len(route["spec"]["rules"]) == len(API_PREFIXES) + 2
    # Never the whole API, and never the unguarded library reads.
    assert "/api/grimoire" not in rules
    # Nor the account API whole: its enrollment routes check no identity.
    assert "/api/auth/platform" not in rules
    assert not any("enrollment" in path for path in rules)
    assert not any("books" in path or "chunks" in path for path in rules)
    # Nor the operator routes, which stay behind Cloudflare Access.
    assert not any("alias" in path for path in rules)
    for path in [*API_PREFIXES, "/"]:
        assert rules[path]["backendRefs"] == [BACKEND], path
    for path in API_PREFIXES:
        headers = {
            header["name"]: header["value"]
            for item in rules[path]["filters"]
            for header in item["responseHeaderModifier"]["set"]
        }
        assert headers == {
            "Cloudflare-CDN-Cache-Control": "no-store",
            "Cache-Control": "private, no-store",
        }


def test_every_other_api_path_is_answered_at_the_edge():
    """The app's / rule would reach every API route. The edge answers the
    unlisted ones itself, so library reads and operator routes stay closed."""
    docs = edge()
    rules = rules_by_path(find(docs, "HTTPRoute", "grimoire-campaign"))
    for path in ["/api", "/internal"]:
        assert "backendRefs" not in rules[path]
        assert rules[path]["filters"] == [
            {
                "type": "ExtensionRef",
                "extensionRef": {
                    "group": "gateway.envoyproxy.io",
                    "kind": "HTTPRouteFilter",
                    "name": "grimoire-not-found",
                },
            }
        ]
    response = find(docs, "HTTPRouteFilter", "grimoire-not-found")["spec"]
    assert response["directResponse"]["statusCode"] == 404
    # /library stays free for the public library's route.
    assert not any(path.startswith("/library") for path in rules)


def test_every_rule_stays_behind_the_grimoire_login():
    docs = edge()
    route = find(docs, "HTTPRoute", "grimoire-campaign")
    policy = find(docs, "SecurityPolicy", "grimoire-campaign")
    assert policy["metadata"]["namespace"] == "edge"
    assert policy["spec"]["targetRefs"] == [
        {
            "group": "gateway.networking.k8s.io",
            "kind": "HTTPRoute",
            "name": route["metadata"]["name"],
        }
    ]
    assert policy["spec"]["oidc"]["clientID"] == "grimoire-friends"
    assert policy["spec"]["oidc"]["redirectURL"] == (f"https://{HOST}/oauth2/callback")
    assert policy["spec"]["oidc"]["logoutPath"] == "/oauth2/logout"
    assert policy["spec"]["oidc"]["cookieDomain"] == HOST
    # No other route on the hostname may answer for the API or the app.
    for doc in docs:
        if doc["kind"] != "HTTPRoute" or doc is route:
            continue
        if HOST not in doc["spec"].get("hostnames", []):
            continue
        for rule in doc["spec"].get("rules", []):
            for match in rule.get("matches", []):
                path = match.get("path", {})
                # The one anonymous path: the invitation landing, exactly.
                assert path == {"type": "Exact", "value": "/join"}


def test_only_the_exact_invitation_landing_is_anonymous():
    docs = edge()
    landing = find(docs, "HTTPRoute", "grimoire-campaign-invitation")
    assert [
        (match["path"], rule["backendRefs"])
        for rule in landing["spec"]["rules"]
        for match in rule["matches"]
    ] == [({"type": "Exact", "value": "/join"}, [BACKEND])]
    name = landing["metadata"]["name"]
    # Only an allow-all policy replaces the gateway's operator sign-in, and
    # it targets the landing alone.
    policies = [
        doc
        for doc in docs
        if doc["kind"] == "SecurityPolicy"
        and any(ref["name"] == name for ref in doc["spec"]["targetRefs"])
    ]
    assert [doc["spec"] for doc in policies] == [
        {
            "targetRefs": [
                {
                    "group": "gateway.networking.k8s.io",
                    "kind": "HTTPRoute",
                    "name": name,
                }
            ],
            "authorization": {"defaultAction": "Allow"},
        }
    ]
    assert [
        doc
        for doc in docs
        if doc["kind"] == "BackendTrafficPolicy"
        and any(ref["name"] == name for ref in doc["spec"]["targetRefs"])
        and doc["spec"]["rateLimit"]["local"]["rules"]
    ]


@pytest.mark.parametrize("name", ["grimoire-campaign", "grimoire-campaign-invitation"])
def test_both_routes_attach_to_the_edge_gateway_on_the_grimoire_host(name):
    route = find(edge(), "HTTPRoute", name)
    assert route["metadata"]["namespace"] == "edge"
    assert route["spec"]["parentRefs"] == [
        {"group": "gateway.networking.k8s.io", "kind": "Gateway", "name": "edge"}
    ]
    assert route["spec"]["hostnames"] == [HOST]


def test_old_links_redirect_to_the_same_path_on_the_new_host():
    """friends.jomcgi.dev/grimoire/<path>?<query> goes to /<path>?<query> on
    the new host. Envoy keeps the query string, and the Location has no
    fragment, so the browser keeps a join link's #<token>."""
    docs = edge()
    route = find(docs, "HTTPRoute", "grimoire-legacy")
    assert route["metadata"]["namespace"] == "edge"
    assert route["spec"]["hostnames"] == [LEGACY_HOST]
    (rule,) = route["spec"]["rules"]
    assert rule["matches"] == [{"path": {"type": "PathPrefix", "value": "/grimoire"}}]
    assert "backendRefs" not in rule
    assert rule["filters"] == [
        {
            "type": "RequestRedirect",
            "requestRedirect": {
                "scheme": "https",
                "hostname": HOST,
                "path": {"type": "ReplacePrefixMatch", "replacePrefixMatch": "/"},
                "statusCode": 301,
            },
        }
    ]
    # The redirect forwards nothing, so it alone may skip the sign-in.
    (policy,) = [
        doc
        for doc in docs
        if doc["kind"] == "SecurityPolicy"
        and any(ref["name"] == "grimoire-legacy" for ref in doc["spec"]["targetRefs"])
    ]
    assert policy["spec"]["authorization"] == {"defaultAction": "Allow"}
    # No other route answers on the old host.
    assert [
        doc["metadata"]["name"]
        for doc in docs
        if doc["kind"] == "HTTPRoute"
        and LEGACY_HOST in doc["spec"].get("hostnames", [])
    ] == ["grimoire-legacy"]


def test_the_edge_reaches_only_campaign_and_corpus_on_tcp_8080():
    docs = edge()
    grant = find(docs, "ReferenceGrant", "edge-grimoire-campaign")
    assert grant["metadata"]["namespace"] == "grimoire"
    assert grant["spec"] == {
        "from": [
            {
                "group": "gateway.networking.k8s.io",
                "kind": "HTTPRoute",
                "namespace": "edge",
            }
        ],
        "to": [{"group": "", "kind": "Service", "name": "grimoire-campaign"}],
    }
    egress = find(docs, "CiliumNetworkPolicy", "proxy")["spec"]["egress"]
    grimoire = [
        rule
        for rule in egress
        if any(
            endpoint.get("matchLabels", {}).get("k8s:io.kubernetes.pod.namespace")
            == "grimoire"
            for endpoint in rule.get("toEndpoints", [])
        )
    ]
    assert grimoire == [
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "grimoire",
                        "app.kubernetes.io/name": service,
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "8080", "protocol": "TCP"}]}],
        }
        for service in ("grimoire-campaign", "grimoire-corpus")
    ]


def test_the_client_secret_is_generated_in_the_cluster():
    docs = edge()
    secret = find(docs, "Secret", "grimoire-oidc-client")
    assert secret["metadata"]["namespace"] == "edge"
    policy = find(docs, "SecurityPolicy", "grimoire-campaign")
    assert policy["spec"]["oidc"]["clientSecret"] == {"name": "grimoire-oidc-client"}
    # The edge Application keeps the value authentik-secret-init writes.
    application = yaml.safe_load(
        (REPO / "projects/home-cluster/platform/edge/application.yaml").read_text()
    )
    assert {
        "kind": "Secret",
        "name": "grimoire-oidc-client",
        "jsonPointers": ["/data"],
    } in application["spec"]["ignoreDifferences"]


def test_backend_accepts_the_cookie_from_the_grimoire_origin_only():
    env = backend_env(campaign(f"browser.origin=https://{HOST}"))
    assert env["GRIMOIRE_BROWSER_ORIGIN"] == f"https://{HOST}"


def test_the_deployed_lane_and_origin_name_the_same_host():
    values = yaml.safe_load(APPLICATION.read_text())["spec"]["source"]["helm"][
        "valuesObject"
    ]
    assert values["browser"]["origin"] == f"https://{HOST}"
    lane = yaml.safe_load((EDGE / "values.yaml").read_text())["grimoire"]
    assert lane["enabled"] is True
    assert lane["hostname"] == HOST
    assert lane["legacyHostname"] == LEGACY_HOST
