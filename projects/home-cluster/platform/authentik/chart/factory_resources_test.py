"""Factory Authentik server and worker CPU limits render and apply (HOME-131).

A `cpu: null` limit in values-factory.yaml dropped the key in a local
`helm template`, but Argo CD rendered it as a zero limit, which the API
rejects when the request is above it. These tests require an explicit
positive limit at or above the request, and no nulls in the overlay's
resources.
"""

import os
import subprocess
from pathlib import Path

import pytest
import yaml

CHART = Path(__file__).resolve().parent


def render():
    command = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "authentik",
        str(CHART),
        "--namespace",
        "authentik",
        "-f",
        str(CHART / "values.yaml"),
        "-f",
        str(CHART / "values-factory.yaml"),
    ]
    return subprocess.run(command, capture_output=True, check=True, timeout=120).stdout


def cores(quantity):
    text = str(quantity)
    if text.endswith("m"):
        return int(text[:-1]) / 1000
    return float(text)


@pytest.mark.parametrize("name", ["authentik-server", "authentik-worker"])
def test_factory_cpu_limit_is_positive_and_covers_the_request(name):
    deployments = {
        doc["metadata"]["name"]: doc
        for doc in yaml.safe_load_all(render())
        if doc and doc["kind"] == "Deployment"
    }
    resources = deployments[name]["spec"]["template"]["spec"]["containers"][0][
        "resources"
    ]
    limit = resources.get("limits", {}).get("cpu")
    assert limit not in (None, ""), f"{name} has no CPU limit"
    assert cores(limit) > 0
    assert cores(limit) >= cores(resources["requests"]["cpu"])


def test_authentik_pods_hold_no_kubernetes_rights():
    docs = [doc for doc in yaml.safe_load_all(render()) if doc]
    # serviceAccount.create adds a Role that reads and changes every Secret in
    # the namespace, for outposts that this cluster does not use.
    assert not {
        doc["kind"]
        for doc in docs
        if "Role" in doc["kind"] or doc["kind"] == "ServiceAccount"
    }
    pods = [
        doc["spec"]["template"]["spec"] for doc in docs if doc["kind"] == "Deployment"
    ]
    assert len(pods) == 2
    # The account authentik-secret-init can change the client secrets.
    assert not any("serviceAccountName" in pod for pod in pods)


def test_factory_overlay_resources_have_no_nulls():
    overlay = yaml.safe_load((CHART / "values-factory.yaml").read_text())

    def nulls(node, path):
        if isinstance(node, dict):
            for key, value in node.items():
                if value is None and "resources" in path:
                    yield ".".join(path + [key])
                yield from nulls(value, path + [key])

    assert list(nulls(overlay, [])) == []


def test_factory_social_flows_and_application_grants():
    from textwrap import indent
    from types import SimpleNamespace
    from unittest.mock import Mock, patch

    config = next(
        doc["data"]
        for doc in yaml.safe_load_all(render())
        if doc
        and doc["kind"] == "ConfigMap"
        and "factory-social.yaml" in doc.get("data", {})
    )

    def entries(file):
        return yaml.load(config[file], Loader=yaml.BaseLoader)["entries"]

    social = entries("factory-social.yaml")
    by_id = {entry["id"]: entry.get("attrs", {}) for entry in social if "id" in entry}
    bindings = [
        entry["identifiers"]
        for entry in social
        if entry["model"].endswith(".flowstagebinding")
        and entry.get("state") != "absent"
    ]

    def stages(flow):
        return [
            b["stage"]
            for b in sorted(bindings, key=lambda b: int(b["order"]))
            if b["target"] == flow
        ]

    for slug in ("github", "google", "discord"):
        source = by_id[slug]
        assert source["user_matching_mode"] == "identifier"
        assert stages(source["enrollment_flow"]) == [
            "duplicate-email-deny",
            "social-write",
            "duplicate-email-deny",
        ]
        assert stages(source["authentication_flow"]) == ["validate", "social-login"]
    assert by_id["social-write"]["user_creation_mode"] == "never_create"
    assert by_id["reserve-email-binding"]["evaluate_on_plan"] == "false"
    assert by_id["reserve-email-binding"]["re_evaluate_policies"] == "true"
    assert by_id["validate"]["not_configured_action"] == "configure"
    assert by_id["social-write"]["create_users_group"] == "null"
    assert any(
        e["identifiers"].get("policy") == "social-enrollment-gate"
        and e["identifiers"]["target"] == "social-enrollment"
        for e in social
    )

    def expression(entry, **context):
        exec("def evaluate():\n" + indent(by_id[entry]["expression"], "    "), context)
        return context["evaluate"]()

    client = Mock()
    request = SimpleNamespace(
        context={"source": SimpleNamespace(slug="github"), "oauth_userinfo": {"id": 12}}
    )
    users = Mock()
    users.objects.filter.return_value.exists.return_value = False
    with patch.dict(
        "sys.modules", {"authentik.core.models": SimpleNamespace(User=users)}
    ):
        for verified in (False, True):
            client.get_github_emails.return_value = [
                {"email": "friend@example.org", "primary": True, "verified": verified}
            ]
            profile = expression(
                "github-properties", info={"id": 12}, client=client, token={}
            )
            assert profile["username"] == "github-12"
            request.context["prompt_data"] = profile
            assert (
                expression("social-enrollment-gate", request=request, ak_message=Mock())
                is verified
            )
        users.objects.filter.return_value.exists.return_value = True
        assert not expression(
            "social-enrollment-gate", request=request, ak_message=Mock()
        )
        users.objects.filter.assert_called_with(email__iexact="friend@example.org")

        # Discord users may enroll without a verified email; discord-properties
        # clears unverified addresses so they never collide with existing emails.
        discord_req = SimpleNamespace(
            context={
                "source": SimpleNamespace(slug="discord"),
                "oauth_userinfo": {
                    "id": 13,
                    "email": "friend@example.org",
                    "verified": False,
                },
                "prompt_data": {"username": "discord-13", "email": ""},
            }
        )
        assert expression(
            "social-enrollment-gate", request=discord_req, ak_message=Mock()
        )
        # Verified Discord email still rejects duplicates.
        discord_req.context["oauth_userinfo"]["verified"] = True
        discord_req.context["prompt_data"]["email"] = "friend@example.org"
        assert not expression(
            "social-enrollment-gate", request=discord_req, ak_message=Mock()
        )

        user = Mock(pk=2, email="friend@example.org")
        request.context["pending_user"] = user
        for duplicate in (False, True):
            users.objects.filter.return_value.exists.return_value = duplicate
            assert expression("duplicate-email-check", request=request) is duplicate
            users.objects.filter.assert_called_with(email__iexact=user.email, pk__lt=2)
            assert user.delete.call_count == int(duplicate)

        blank_user = Mock(pk=3, email="")
        request.context["pending_user"] = blank_user
        users.objects.filter.return_value.exists.return_value = True
        assert not expression("duplicate-email-check", request=request)
        assert blank_user.delete.call_count == 0

    admins = ["authentik_core.group", ["name", "authentik Admins"]]
    operators = ["authentik_core.group", ["name", "factory-operators"]]
    household = ["authentik_core.group", ["name", "household"]]
    (group,) = (
        e
        for e in entries("factory-auth.yaml")
        if e["model"] == "authentik_core.group"
        and e["identifiers"]["name"] == "factory-operators"
    )
    assert group["attrs"]["is_superuser"] == "false"
    for file, app, allowed in [
        (
            "factory-auth.yaml",
            "edge-app",
            [admins, operators, household]
            + [
                ["authentik_core.group", ["name", "discord-" + server]]
                for server in (
                    "185442367703220224",
                    "1290668195249917964",
                    "1501965852042330302",
                    "1512814732392927463",
                    "1579434484175208529",
                )
            ],
        ),
        ("factory-auth.yaml", "argocd-app", [admins, operators]),
        (
            "factory-session-mesh.yaml",
            "mesh-app",
            [admins, operators]
            + [
                ["authentik_core.group", ["name", "discord-" + server]]
                for server in (
                    "1501965852042330302",
                    "185442367703220224",
                    "1290668195249917964",
                    "1512814732392927463",
                )
            ],
        ),
        ("factory-grafana.yaml", "grafana-app", [admins, operators]),
        ("factory-itsaplan.yaml", "itsaplan-app", [admins, operators]),
        (
            "factory-kubectl.yaml",
            "kubectl-app",
            [admins, operators, "kube-viewers", "kube-sessions"],
        ),
        (
            "factory-home-assistant.yaml",
            "home-assistant-app",
            [admins, household],
        ),
    ]:
        grants = [e for e in entries(file) if e["identifiers"].get("target") == app]
        assert [e["identifiers"]["group"] for e in grants] == allowed
        assert all(
            e["attrs"]["enabled"] == "true" and e["attrs"]["negate"] == "false"
            for e in grants
        )


def test_factory_social_credentials_are_optional_worker_files():
    deployments = {
        doc["metadata"]["name"]: doc["spec"]["template"]["spec"]
        for doc in yaml.safe_load_all(render())
        if doc and doc["kind"] == "Deployment"
    }
    worker = deployments["authentik-worker"]
    volume = next(v for v in worker["volumes"] if v["name"] == "social-credentials")
    assert {
        "name": "social-credentials",
        "mountPath": "/run/factory-social",
        "readOnly": True,
    } in worker["containers"][0]["volumeMounts"]
    sources = [s["secret"] for s in volume["projected"]["sources"]]
    assert {s["name"] for s in sources} == {
        f"factory-authentik-{slug}" for slug in ("github", "google", "discord")
    }
    for secret in sources:
        assert secret["optional"] is True
        slug = secret["name"].removeprefix("factory-authentik-")
        assert secret["items"] == [
            {"key": k, "path": f"{slug}/{k}"} for k in ("client-id", "client-secret")
        ]
    for pod in deployments.values():
        assert not any(
            e["name"].startswith("FACTORY_") for e in pod["containers"][0]["env"]
        )
    assert not any(
        v["name"] == "social-credentials"
        for v in deployments["authentik-server"].get("volumes", [])
    )


def test_factory_server_availability():
    resources = {
        doc["kind"]: doc["spec"]
        for doc in yaml.safe_load_all(render())
        if doc and doc["metadata"]["name"] == "authentik-server"
    }
    server = resources["Deployment"]
    assert server["replicas"] == 2
    (spread,) = server["template"]["spec"]["topologySpreadConstraints"]
    assert spread == {
        "topologyKey": "kubernetes.io/hostname",
        "maxSkew": 1,
        "minDomains": 2,
        "whenUnsatisfiable": "DoNotSchedule",
        "labelSelector": server["selector"],
    }
    budget = resources["PodDisruptionBudget"]
    assert budget["minAvailable"] == 1
    assert budget["selector"] == server["selector"]
