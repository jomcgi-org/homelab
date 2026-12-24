"""Every sign-in client that Authentik loads keeps its contract.

Authentik sends a sign-in code only to a registered redirect, and a public
client needs no secret to redeem it. The mappings decide what a token says
about the person. So the settings of each client decide who can get a token
and what it permits. A new client fails here until it has a row in CLIENTS.
"""

import os
import subprocess
from pathlib import Path
from textwrap import indent
from types import SimpleNamespace
from unittest.mock import Mock

import pytest
import yaml

CHART = Path(__file__).resolve().parent
PROVIDER = "authentik_providers_oauth2.oauth2provider"
MAPPING = "authentik_providers_oauth2.scopemapping"
MFA = "authentik_stages_authenticator_validate.authenticatorvalidatestage"
CODE = ["authorization_code"]
CODE_AND_REFRESH = ["authorization_code", "refresh_token"]
PROFILE = ["openid", "email", "profile"]

# client ID: (the variable that holds its secret, or None for a public client;
# its grants; its mappings; the settings that only it has; its redirects)
CLIENTS = {
    "factory-edge": (
        "EDGE_OIDC_CLIENT_SECRET",
        CODE_AND_REFRESH,
        ["openid", "email", "edge-profile"],
        {"access_token_validity"},
        [
            "https://factory.jomcgi.dev/oauth2/callback",
            "https://factory.jomcgi.dev/admin/codex/oauth2/callback",
            "https://factory-argocd.jomcgi.dev/oauth2/callback",
            "https://factory-plan.jomcgi.dev/oauth2/callback",
            "https://factory-grafana.jomcgi.dev/oauth2/callback",
            "https://factory-runbooks.jomcgi.dev/oauth2/callback",
            "https://t3.jomcgi.dev/oauth2/callback",
            "https://home.jomcgi.dev/oauth2/callback",
            "https://artifact.jomcgi.dev/oauth2/callback",
            "https://hindsight.jomcgi.dev/oauth2/callback",
            "https://grimoire.jomcgi.dev/library/oauth2/callback",
            "https://roam.jomcgi.dev/oauth2/callback",
        ],
    ),
    "factory-argocd": (
        "ARGOCD_OIDC_CLIENT_SECRET",
        CODE_AND_REFRESH,
        PROFILE,
        set(),
        ["https://factory-argocd.jomcgi.dev/auth/callback"],
    ),
    "factory-grafana": (
        "GRAFANA_OIDC_CLIENT_SECRET",
        CODE_AND_REFRESH,
        PROFILE,
        set(),
        ["https://factory-grafana.jomcgi.dev/login/generic_oauth"],
    ),
    "factory-session-mesh": (
        "SESSION_MESH_OIDC_CLIENT_SECRET",
        CODE,
        ["openid", "mesh-claims"],
        {"include_claims_in_id_token"},
        ["https://mesh-auth.jomcgi.dev/.mesh/oauth/callback"],
    ),
    "factory-itsaplan": (
        "ITSAPLAN_OIDC_CLIENT_SECRET",
        CODE_AND_REFRESH,
        PROFILE,
        set(),
        ["https://factory-plan.jomcgi.dev/backend/api/auth/oauth2/callback/oidc"],
    ),
    "grimoire-friends": (
        "GRIMOIRE_OIDC_CLIENT_SECRET",
        CODE_AND_REFRESH,
        ["openid", "grimoire-email", "profile", "offline_access"],
        {"refresh_token_threshold", "sub_mode"},
        ["https://grimoire.jomcgi.dev/oauth2/callback"],
    ),
    "factory-home-assistant": (
        None,
        CODE,
        ["openid", "profile"],
        set(),
        ["https://home.jomcgi.dev/auth/oidc/callback"],
    ),
    # kubelogin listens on the person's own machine.
    "factory-kubectl": (
        None,
        CODE_AND_REFRESH,
        [*PROFILE, "offline_access"],
        {
            "access_token_validity",
            "include_claims_in_id_token",
            "refresh_token_validity",
        },
        ["http://localhost:8000", "http://localhost:18000"],
    ),
}


class BlueprintLoader(yaml.SafeLoader):
    """Keep Authentik references as tagged nodes without evaluating them."""


BlueprintLoader.add_multi_constructor("!", lambda loader, tag, node: node)


@pytest.fixture(scope="module")
def entries():
    """Return each entry that the worker applies."""
    values = [f"--values={CHART / f}" for f in ("values.yaml", "values-factory.yaml")]
    helm = os.environ.get("HELM_BIN", "helm")
    command = [helm, "template", "authentik", str(CHART), "-n", "authentik", *values]
    docs = {
        (doc["kind"], doc["metadata"]["name"]): doc
        for doc in yaml.safe_load_all(subprocess.check_output(command))
        if doc
    }
    pod = docs["Deployment", "authentik-worker"]["spec"]["template"]["spec"]
    (container,) = pod["containers"]
    volumes = {volume["name"]: volume for volume in pod["volumes"]}
    # Authentik applies every file in this directory.
    (mounted,) = [
        volumes[mount["name"]]["configMap"]["name"]
        for mount in container["volumeMounts"]
        if mount["mountPath"].startswith("/blueprints")
    ]
    return [
        entry
        for text in docs["ConfigMap", mounted]["data"].values()
        for entry in yaml.load(text, Loader=BlueprintLoader)["entries"]
    ]


def of(entries, model):
    return [entry for entry in entries if entry["model"] == model]


def clients(entries):
    found = [entry["attrs"] for entry in of(entries, PROVIDER)]
    by_id = {attrs["client_id"]: attrs for attrs in found}
    assert len(by_id) == len(found), "two providers share a client ID"
    return by_id


def mapping(node):
    """Return the name of one mapping, such as `openid` or `edge-profile`."""
    if node.tag == "!KeyOf":
        return node.value
    model, find = node.value
    field, name = [part.value for part in find.value]
    assert (node.tag, model.value, field) == ("!Find", MAPPING, "managed")
    return name.removeprefix("goauthentik.io/providers/oauth2/scope-")


def test_every_client_has_a_row(entries):
    assert sorted(clients(entries)) == sorted(CLIENTS)
    # Any other provider kind, or dynamic client registration, needs its own
    # contract.
    kinds = {e["model"] for e in entries if e["model"].startswith("authentik_provider")}
    assert kinds == {PROVIDER, MAPPING}


@pytest.mark.parametrize("client_id", CLIENTS)
def test_client_contract(entries, client_id):
    attrs = clients(entries)[client_id]
    secret, grants, mappings, own, redirects = CLIENTS[client_id]
    # Any other setting needs a decision. For example, `authentication_flow`
    # replaces the default sign-in and its second factor.
    assert set(attrs) - {"client_secret"} == own | {
        "authorization_flow",
        "client_id",
        "client_type",
        "grant_types",
        "invalidation_flow",
        "property_mappings",
        "redirect_uris",
        "signing_key",
    }
    if secret is None:
        assert attrs["client_type"] == "public"
        assert "client_secret" not in attrs
    else:
        assert attrs["client_type"] == "confidential"
        # The repository is public, so the value comes from the environment.
        assert isinstance(attrs["client_secret"], yaml.ScalarNode)
        assert (attrs["client_secret"].tag, attrs["client_secret"].value) == (
            "!Env",
            secret,
        )
    # `implicit` and `hybrid` put a token in the redirect itself. The other
    # grants need no redirect.
    assert attrs["grant_types"] == grants
    assert [mapping(node) for node in attrs["property_mappings"]] == mappings
    # A regex redirect can match another host.
    assert attrs["redirect_uris"] == [
        {"matching_mode": "strict", "url": url} for url in redirects
    ]


def test_mesh_operator_claims_use_openid(entries):
    assert clients(entries)["factory-session-mesh"]["include_claims_in_id_token"] is True
    (claims,) = [e["attrs"] for e in of(entries, MAPPING) if e.get("id") == "mesh-claims"]
    assert claims["scope_name"] == "openid"
    user = SimpleNamespace(groups=Mock())
    user.groups.all.return_value = [SimpleNamespace(name="factory-operators")]
    context = {"request": SimpleNamespace(user=user)}
    exec("def evaluate():\n" + indent(claims["expression"], "    "), context)
    assert context["evaluate"]() == {
        "tenant_id": "homelab",
        "zone": "human_operator",
        "groups": ["factory-operators"],
    }

    factory = yaml.safe_load((CHART / "values-factory.yaml").read_text())
    annotations = factory["authentik"]["global"]["podAnnotations"]
    assert "SESSION_MESH_OIDC_CLIENT_SECRET" in annotations[
        "factory.jomcgi.dev/generated-secrets"
    ].split(",")


def test_operator_tokens_end_soon(entries):
    # A person who leaves a group keeps access until the token ends.
    for client_id in ("factory-edge", "factory-kubectl"):
        attrs = clients(entries)[client_id]
        assert attrs["access_token_validity"] == "minutes=10"


def test_kubectl_tokens_name_the_groups(entries):
    attrs = clients(entries)["factory-kubectl"]
    assert attrs["refresh_token_validity"] == "days=7"
    # The API server reads the groups from the ID token.
    assert attrs["include_claims_in_id_token"] is True


def test_each_sign_in_asks_for_a_second_factor(entries):
    stages = {e["identifiers"]["name"]: e["attrs"] for e in of(entries, MFA)}
    assert set(stages) == {
        "default-authentication-mfa-validation",
        "factory-social-mfa",
    }
    for attrs in stages.values():
        # Authentik's own default is `skip`, which lets an account with no
        # device through. Another key, such as last_auth_threshold, can skip
        # it too.
        assert set(attrs) == {"not_configured_action", "configuration_stages"}
        assert attrs["not_configured_action"] == "configure"


def test_the_blueprints_leave_the_defaults_of_authentik_alone(entries):
    """Authentik's own flows and mappings apply to every client."""
    # `state: absent` deletes an object, and `conditions` can skip an entry.
    for entry in entries:
        assert set(entry) <= {"model", "id", "identifiers", "attrs"}
    names = [
        value
        for entry in entries
        for value in entry["identifiers"].values()
        if isinstance(value, str) and value.startswith("default-")
    ]
    assert sorted(names) == [
        "default-authentication-identification",
        "default-authentication-mfa-validation",
    ]
    # Another identifier could select one of Authentik's own mappings.
    assert [entry["identifiers"] for entry in of(entries, MAPPING)] == [
        {"name": "factory-edge-profile"},
        {"name": "factory-session-mesh-claims"},
        {"name": "grimoire-email"},
    ]
    # A binding to a flow of another file could skip a stage there.
    targets = [
        entry["identifiers"]["target"]
        for entry in entries
        if entry["model"].endswith("binding")
    ]
    assert {target.tag for target in targets} == {"!KeyOf"}
    # The brand names the default flows.
    assert not of(entries, "authentik_brands.brand")


def test_a_password_or_a_known_source_starts_each_sign_in(entries):
    sources = {
        entry["identifiers"]["slug"]
        for entry in entries
        if entry["model"].startswith("authentik_sources_")
        and not entry["model"].endswith("propertymapping")
    }
    assert sources == {"github", "google", "discord"}
    (stage,) = of(entries, "authentik_stages_identification.identificationstage")
    # Another key, such as passwordless_flow, adds a way around the password.
    assert set(stage["attrs"]) == {"sources", "show_source_labels"}
