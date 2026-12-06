"""The friends lane serves the client-only UI and only its listed API paths."""

import os
import subprocess
from pathlib import Path

import pytest
import yaml

from grimoire.browser_lane import BROWSER_API_PREFIXES

CHART = Path(__file__).resolve().parent
REPO = CHART.parents[3]
DIGEST = "sha256:" + "0" * 64

# BROWSER_API_PREFIXES in grimoire/browser_lane.py, where
# grimoire/browser_lane_test.py proves every routed path enforces the Grimoire
# identity. The chart's route.apiPrefixes must equal it.
API_PREFIXES = list(BROWSER_API_PREFIXES)


def render(*settings, lane=True):
    command = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "grimoire-campaign",
        str(CHART),
        "--namespace",
        "grimoire",
        "--set",
        f"image.digest={DIGEST}",
    ]
    if lane:
        command += ["--set", "route.enabled=true"]
    for value in settings:
        command += ["--set", value]
    result = subprocess.run(
        command, capture_output=True, text=True, timeout=120, check=False
    )
    assert result.returncode == 0, result.stderr
    return [doc for doc in yaml.safe_load_all(result.stdout) if doc]


def grimoire_route(docs):
    return next(
        doc
        for doc in docs
        if doc["kind"] == "HTTPRoute" and doc["metadata"]["name"] == "grimoire-campaign"
    )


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


def test_the_values_list_equals_browser_api_prefixes():
    values = yaml.safe_load((CHART / "values.yaml").read_text())
    assert values["route"]["apiPrefixes"] == API_PREFIXES


def test_a_disabled_lane_routes_nothing_and_sets_no_origin():
    for docs in (render(lane=False), render("route.enabled=false")):
        assert not [
            doc
            for doc in docs
            if doc["kind"]
            in (
                "HTTPRoute",
                "SecurityPolicy",
                "BackendTrafficPolicy",
            )
        ]
        # The chart's only item is the GHCR pull Secret.
        assert [
            doc["metadata"]["name"] for doc in docs if doc["kind"] == "OnePasswordItem"
        ] == ["ghcr-imagepull-secret"]
        assert "GRIMOIRE_BROWSER_ORIGIN" not in backend_env(docs)


def test_the_lane_routes_the_ui_and_exactly_the_listed_api_prefixes():
    docs = render()
    rules = rules_by_path(grimoire_route(docs))
    assert sorted(rules) == sorted([*API_PREFIXES, "/grimoire"])
    # One rule for each prefix.
    assert len(grimoire_route(docs)["spec"]["rules"]) == len(API_PREFIXES) + 1
    # Never the whole API, and never the unguarded library reads.
    assert "/api/grimoire" not in rules
    # Nor the account API whole: its enrollment routes check no identity.
    assert "/api/auth/platform" not in rules
    assert not any("enrollment" in path for path in rules)
    assert not any("books" in path or "chunks" in path for path in rules)
    # Nor the operator routes, which stay behind Cloudflare Access.
    assert not any("alias" in path for path in rules)
    # Everything is served by the API port.
    for path, rule in rules.items():
        assert [ref["port"] for ref in rule["backendRefs"]] == [api_port(docs)], path
        assert [ref["name"] for ref in rule["backendRefs"]] == ["grimoire-campaign"]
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


def test_every_rule_stays_behind_the_one_security_policy():
    docs = render()
    route = grimoire_route(docs)
    policy = next(
        doc
        for doc in docs
        if doc["kind"] == "SecurityPolicy"
        and doc["metadata"]["name"] == "grimoire-campaign"
    )
    assert policy["spec"]["targetRefs"] == [
        {
            "group": "gateway.networking.k8s.io",
            "kind": "HTTPRoute",
            "name": route["metadata"]["name"],
        }
    ]
    # No other route on the hostname may answer for the API or the app.
    for doc in docs:
        if doc["kind"] != "HTTPRoute" or doc is route:
            continue
        for rule in doc["spec"].get("rules", []):
            for match in rule.get("matches", []):
                path = match.get("path", {})
                value = path.get("value", "")
                assert not any(value.startswith(prefix) for prefix in API_PREFIXES)
                if value.startswith("/grimoire"):
                    # The one anonymous path: the invitation landing, exactly.
                    assert path == {"type": "Exact", "value": "/grimoire/join"}


def test_only_the_exact_invitation_landing_is_anonymous():
    docs = render()
    landing = next(
        doc
        for doc in docs
        if doc["kind"] == "HTTPRoute"
        and doc["metadata"]["name"] == "grimoire-campaign-invitation"
    )
    assert [
        (match["path"], [ref["port"] for ref in rule["backendRefs"]])
        for rule in landing["spec"]["rules"]
        for match in rule["matches"]
    ] == [({"type": "Exact", "value": "/grimoire/join"}, [api_port(docs)])]
    # No login policy targets it, and it is rate limited.
    name = landing["metadata"]["name"]
    assert not [
        doc
        for doc in docs
        if doc["kind"] == "SecurityPolicy"
        and any(ref["name"] == name for ref in doc["spec"]["targetRefs"])
    ]
    assert [
        doc
        for doc in docs
        if doc["kind"] == "BackendTrafficPolicy"
        and any(ref["name"] == name for ref in doc["spec"]["targetRefs"])
        and doc["spec"]["rateLimit"]["local"]["rules"]
    ]


@pytest.mark.parametrize("name", ["grimoire-campaign", "grimoire-campaign-invitation"])
def test_both_routes_attach_to_the_edge_gateway_on_the_friends_host(name):
    route = next(
        doc
        for doc in render()
        if doc["kind"] == "HTTPRoute" and doc["metadata"]["name"] == name
    )
    assert route["spec"]["parentRefs"] == [{"name": "edge", "namespace": "edge"}]
    assert route["spec"]["hostnames"] == ["friends.jomcgi.dev"]


def test_backend_accepts_the_cookie_from_the_friends_origin_only():
    assert backend_env(render())["GRIMOIRE_BROWSER_ORIGIN"] == (
        "https://friends.jomcgi.dev"
    )


def test_the_client_item_is_allowed_in_the_namespace():
    docs = render()
    # The chart also renders the GHCR pull Secret item; this is the client's.
    (item,) = [
        doc
        for doc in docs
        if doc["kind"] == "OnePasswordItem"
        and doc["metadata"]["name"] == "grimoire-oidc-client"
    ]
    admission = next(
        doc
        for doc in yaml.safe_load_all(
            (
                REPO / "projects/home-cluster/platform/onepassword/admission.yaml"
            ).read_text()
        )
        if doc["kind"] == "ConfigMap"
    )
    assert item["spec"]["itemPath"] == "/".join(
        ["vaults", "k8s-homelab", "items", "grimoire-oidc"]
    )
    assert item["spec"]["itemPath"] in admission["data"]["grimoire"].split()
