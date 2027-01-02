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
            "https://ha.jomcgi.dev/oauth2/callback",
            "https://artifact.jomcgi.dev/oauth2/callback",
            "https://hindsight.jomcgi.dev/oauth2/callback",
            "https://gallery.jomcgi.dev/oauth2/callback",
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
        [
            "https://home.jomcgi.dev/auth/oidc/callback",
            "https://ha.jomcgi.dev/auth/oidc/callback",
        ],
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


@pytest.mark.parametrize(
    ("groups", "zone"),
    [
        (["factory-operators"], "human_operator"),
        (["authentik Admins"], "human_operator"),
        (["discord-1501965852042330302", "factory-operators"], "human_operator"),
        (["discord-1501965852042330302"], "discord_member"),
        (["bosun-member", "discord-185442367703220224"], "discord_member"),
        # A name that only looks like an operator group gives no operator zone.
        (["factory-operators-x", "Authentik Admins"], "discord_member"),
        ([], "discord_member"),
        # Only the mesh may say that a caller is a service.
        (["mesh-zone:bosun_bridge", "discord-185442367703220224"], "discord_member"),
        (["mesh-zone:", "factory-operators", "mesh-zone:x"], "human_operator"),
    ],
)
def test_mesh_claims_use_openid_and_keep_members_out_of_the_operator_zone(
    entries, groups, zone
):
    assert (
        clients(entries)["factory-session-mesh"]["include_claims_in_id_token"] is True
    )
    (claims,) = [
        e["attrs"] for e in of(entries, MAPPING) if e.get("id") == "mesh-claims"
    ]
    assert claims["scope_name"] == "openid"
    user = SimpleNamespace(groups=Mock())
    user.groups.all.return_value = [SimpleNamespace(name=name) for name in groups]
    context = {"request": SimpleNamespace(user=user)}
    exec("def evaluate():\n" + indent(claims["expression"], "    "), context)
    assert context["evaluate"]() == {
        "tenant_id": "homelab",
        "zone": zone,
        "groups": [name for name in groups if not name.startswith("mesh-zone:")],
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
        "factory-passkey-validate",
    }
    for name in ("default-authentication-mfa-validation", "factory-social-mfa"):
        attrs = stages[name]
        # Authentik's own default is `skip`, which lets an account with no
        # device through. Another key, such as last_auth_threshold, can skip
        # it too.
        assert set(attrs) == {"not_configured_action", "configuration_stages"}
        assert attrs["not_configured_action"] == "configure"
    # Passkey sign-in requires a registered WebAuthn credential with user
    # verification (possession + biometric/PIN) and never skips or enrols.
    assert stages["factory-passkey-validate"] == {
        "device_classes": ["webauthn"],
        "not_configured_action": "deny",
        "webauthn_user_verification": "required",
    }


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
    assert set(stage["attrs"]) == {
        "sources",
        "show_source_labels",
        "passwordless_flow",
    }
    flow_ref = stage["attrs"]["passwordless_flow"]
    assert flow_ref.tag == "!Find"
    model, lookup = flow_ref.value
    assert (model.value, [part.value for part in lookup.value]) == (
        "authentik_flows.flow",
        ["slug", "factory-passkey-authentication"],
    )


def test_passkey_flow_requires_uv_and_blocks_discord_server_groups(entries):
    by_id = {e["id"]: e for e in entries if "id" in e}
    flow = by_id["passkey-authentication"]
    assert flow["identifiers"] == {"slug": "factory-passkey-authentication"}
    assert flow["attrs"]["designation"] == "authentication"
    assert flow["attrs"]["authentication"] == "require_unauthenticated"

    stage_bindings = sorted(
        (
            e
            for e in of(entries, "authentik_flows.flowstagebinding")
            if e["identifiers"]["target"].value == "passkey-authentication"
        ),
        key=lambda e: int(e["identifiers"]["order"]),
    )
    assert [b["identifiers"]["stage"].value for b in stage_bindings] == [
        "passkey-validate",
        "passkey-deny-discord-sync",
        "passkey-login",
    ]
    deny_binding = by_id["passkey-deny-discord-sync-binding"]
    assert deny_binding["attrs"] == {
        "evaluate_on_plan": False,
        "re_evaluate_policies": True,
    }
    (policy_binding,) = [
        e
        for e in of(entries, "authentik_policies.policybinding")
        if e["identifiers"]["target"].value == "passkey-deny-discord-sync-binding"
    ]
    assert policy_binding["identifiers"]["policy"].value == (
        "passkey-requires-discord-sync"
    )
    assert policy_binding["attrs"]["enabled"] is True
    assert policy_binding["attrs"]["negate"] is False
    # Fail closed if the policy raises.
    assert policy_binding["attrs"]["failure_result"] is True
    assert by_id["passkey-login"]["attrs"] == {"session_duration": "seconds=0"}

    expression = by_id["passkey-requires-discord-sync"]["attrs"]["expression"]

    def denied(user):
        context = {"request": SimpleNamespace(context={"pending_user": user})}
        exec("def evaluate():\n" + indent(expression, "    "), context)
        return context["evaluate"]()

    assert denied(None) is True
    assert denied(SimpleNamespace(pk=None)) is True
    discord_user = Mock(pk=5)
    discord_user.groups.filter.return_value.exists.return_value = True
    assert denied(discord_user) is True
    discord_user.groups.filter.assert_called_with(
        attributes__has_key="discord_server_id"
    )
    household_user = Mock(pk=6)
    household_user.groups.filter.return_value.exists.return_value = False
    assert denied(household_user) is False
