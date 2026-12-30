# invariant: PLAT-1
# invariant: PLAT-11
"""Validate the ate-ci-runner ArgoCD Application, values, and 1Password binding."""

from __future__ import annotations

import os
import re
import subprocess
from pathlib import Path

import pytest
import yaml

_HERE = Path(__file__).resolve().parent
_DEPLOY = "projects/home-cluster/platform/substrate/scaleset-bridge/deploy"

_ARTIFACTS_URL = "http://factory-artifacts.factory.svc:8080"
_ARTIFACTS_RULE = {
    "hostnames": ["factory-artifacts.factory.svc"],
    "ports": [8080],
    "effects": {
        "replaceHeaders": [
            {
                "header": "Authorization",
                "prefix": "Bearer ",
                "actorJwt": {
                    "audiences": ["factory-artifacts"],
                    "expirationSeconds": 900,
                },
            }
        ]
    },
}


def _one(docs: list[dict], kind: str, name: str) -> dict:
    (found,) = [d for d in docs if d["kind"] == kind and d["metadata"]["name"] == name]
    return found


def _values(name: str) -> dict:
    return yaml.safe_load((_HERE / name).read_text())


def test_application_pins_public_ate_ci_runner_oci_chart() -> None:
    app = yaml.safe_load((_HERE / "application.yaml").read_text())
    assert app["kind"] == "Application"
    assert app["metadata"]["name"] == "bazel-scaleset"
    assert (
        app["metadata"]["annotations"]["argocd.argoproj.io/compare-options"]
        == "ServerSideDiff=true"
    )
    assert app["spec"]["destination"]["namespace"] == "ate-system"

    chart_src = app["spec"]["sources"][0]
    assert chart_src["repoURL"] == "ghcr.io/jomcgi-org/charts"
    assert chart_src["chart"] == "ate-ci-runner"
    assert re.fullmatch(r"\d+\.\d+\.\d+", chart_src["targetRevision"]), (
        f"chart targetRevision must be exact semver, got {chart_src['targetRevision']!r}"
    )
    assert chart_src["helm"]["releaseName"] == "bazel-scaleset"
    assert chart_src["helm"]["ignoreMissingValueFiles"] is False

    assert chart_src["helm"]["valueFiles"] == [
        f"$values/{_DEPLOY}/values.yaml",
        f"$values/{_DEPLOY}/remote-values.yaml",
    ]

    # One release holds the controller, the sessions of the session host and the
    # refresh trigger.
    paths = [s["path"] for s in app["spec"]["sources"] if "path" in s]
    assert paths == [f"{_DEPLOY}/onepassword"]
    assert _values("kustomization.yaml")["resources"] == [
        "application.yaml",
        "attest-remote-application.yaml",
        "factory-remote-application.yaml",
    ]


def test_values_preserve_spiffe_identity_egress_and_seed_refresh() -> None:
    values = yaml.safe_load((_HERE / "values.yaml").read_text())

    # Preserve SPIFFE ID admitted by atenet-router and bazel-rbe AccessPolicy.
    assert values["serviceAccount"] == {
        "create": True,
        "name": "bazel-scaleset-bridge",
    }

    assert values["provider"]["type"] == "github"
    assert values["provider"]["existingSecret"] == "bazel-runners-github-app"
    assert values["provider"]["github"]["registrationUrl"] == (
        "https://github.com/jomcgi-org/homelab"
    )
    assert values["provider"]["github"]["scaleSetName"] == "homelab-bazel-fork"

    assert values["runners"]["cpu"] == "4"
    assert values["runners"]["memory"] == "10Gi"
    assert values["runners"]["max"] == 7
    assert values["runners"]["min"] == 2
    assert values["runners"]["perWorker"] == 1
    assert values["runners"]["warmWorkers"] == 4
    assert values["runners"]["extraEnv"] == {
        "NATIVELINK_ENDPOINT": "grpc://nativelink.nativelink.svc:50051",
        "FACTORY_ARTIFACTS_URL": _ARTIFACTS_URL,
    }

    assert values["substrate"]["atespace"] == "bazel-rbe"
    assert values["substrate"]["tagPrefix"] == "bazel-rbe-t-"
    assert "dispatchMode" not in values["substrate"]
    assert values["substrate"]["clusterDomain"] == "cluster.local"
    assert values["workerPool"]["enabled"] is False
    assert values["workerPool"]["protectBusyPods"] is True
    assert values["workerPool"]["namespace"] == "substrate-bazel-rbe"
    assert values["workerPool"]["name"] == "bazel-rbe"
    assert values["hpa"]["enabled"] is False

    assert values["seedRefresh"]["enabled"] is True
    assert values["seedRefresh"]["serviceAccountName"] == "ate-client"
    assert values["seedRefresh"]["image"] == (
        "ghcr.io/jomcgi-org/homelab/bazel-seed:main"
    )
    assert values["seedRefresh"]["goldenTemplatePrefix"] == "bazel-rbe-gs-"
    assert values["seedRefresh"]["registryPullSecret"] == "ghcr-imagepull-secret"
    assert values["seedRefresh"]["warmEnv"] == {
        "BAZEL_WARM_WORKSPACE": "/ws",
        "BAZEL_INSTALL_BASE": "/bazel-install",
        "BAZEL_OUTPUT_USER_ROOT": "/bazel-out",
        "LANG": "C.UTF-8",
        "USER": "root",
    }
    assert values["seedRefresh"]["allowFileRoots"] == ["/bazel-out"]
    assert values["seedRefresh"]["imageVolumes"] == [
        {
            "name": "bazel-deps",
            "mountPath": "/bazel-deps",
            "reference": "ghcr.io/jomcgi-org/homelab/bazel-deps:main",
        }
    ]

    assert values["tagRefresh"]["enabled"] is True
    assert values["tagRefresh"]["schedule"] == "*/10 * * * *"
    assert values["tagRefresh"]["serviceAccountName"] == "ate-client"
    assert values["tagRefresh"]["tagPrefix"] == "bazel-rbe-t-"
    assert values["tagRefresh"]["keepTags"] == 1
    # rebaseSchedule does the rebase. The limits are safety nets, so maxBaseAge
    # must exceed the seven days between two slots.
    assert values["tagRefresh"]["rebaseSchedule"] == "0 3 * * 0"
    assert values["tagRefresh"]["rebaseTimezone"] == "UTC"
    assert values["tagRefresh"]["maxChainDepth"] == 500
    assert values["tagRefresh"]["maxBaseAge"] == "192h"
    # tagRefresh is an ordinary NativeLink client: the workers write the cache.
    assert values["tagRefresh"]["extraEnv"] == {
        "NATIVELINK_ENDPOINT": values["runners"]["extraEnv"]["NATIVELINK_ENDPOINT"]
    }
    # The chart gives it the egress of a PR runner (egress.inherit), and no more.
    assert "egress" not in values["tagRefresh"]
    assert "rbe" not in values["tagRefresh"]
    assert values["tagRefresh"]["coldQueue"] == {
        "enabled": True,
        "maxIdleRunners": 5,
        # Remote sessions run in the same atespace.
        "countAllActors": True,
        "maxTagAge": "15m",
    }
    preflight = values["tagRefresh"]["preflight"]
    assert preflight["prometheusUrl"] == "http://prometheus.prometheus.svc:9090"
    checks = {c["name"]: c for c in preflight["checks"]}
    assert set(checks) == {
        "ate-free-bytes",
        "node-root-free-ratio",
        "node-io-headroom",
    }
    assert checks["ate-free-bytes"]["minValue"] >= 32 * 1024**3
    assert checks["node-root-free-ratio"]["minValue"] >= 0.25
    assert "/dev/nvme0n1p2" in checks["node-root-free-ratio"]["query"]
    assert checks["node-io-headroom"]["minValue"] >= 0.15
    assert "rbe" not in values

    assert values["networkPolicy"]["mode"] == "cilium"
    assert values["networkPolicy"]["allowSubstrateApiIngress"] is True
    assert (
        "prometheus.prometheus.svc*"
        in (values["networkPolicy"]["cilium"]["tagRefreshDnsPatterns"])
    )


def test_sessions_share_the_release_without_its_github_secret() -> None:
    values = _values("values.yaml")

    # Without credentials, the loopback listener is the access control: only
    # `kubectl port-forward` to the pod that statefulSet names reaches it
    # (kube-access/resources/sessions.yaml). The equality also refuses
    # existingSecret and any key outside `remote`, which would override values.yaml.
    remote = _values("remote-values.yaml")
    assert "remote" not in values
    assert remote == {
        "remote": {
            "enabled": True,
            "actorPrefix": "sess-bazel-",
            "max": 3,
            "statefulSet": True,
            "host": "127.0.0.1",
            "port": 8080,
            "allowUnauthenticated": True,
            "idleSuspend": "3m",
            "sessionTTL": "30m",
            "staleSuspendedTTL": "10m",
            "maxSuspended": 4,
            "invalidateOnNewTag": "always",
            "maxBodyMB": 128,
        }
    }
    assert "remoteIngress" not in values["networkPolicy"]
    assert "extraIngress" not in values["networkPolicy"]["cilium"]

    # `git fetch` of a base commit needs github.com, which this preset holds.
    assert "github-actions" in values["egress"]["presets"]
    # Untrusted actors never reach the writable Action Cache (:50052, :50062).
    ports = {p for rule in values["egress"]["httpRules"] for p in rule["ports"]}
    assert ports == {50051, 8981, 5000, 3000, 8080}

    # A controller deletes the actors with its prefix that it does not know, so
    # no prefix may start with another one.
    prefixes = [
        values["substrate"]["actorPrefix"],
        remote["remote"]["actorPrefix"],
        values["tagRefresh"]["maintActorPrefix"],
        _values("factory-remote-values.yaml")["substrate"]["actorPrefix"],
        _values("attest-remote-values.yaml")["substrate"]["actorPrefix"],
    ]
    assert prefixes == [
        "gh-bazel-",
        "sess-bazel-",
        "bazel-tag-refresh-",
        "factory-bazel-",
        "attest-bazel-",
    ]


def test_refresh_trigger_runs_outside_the_scaleset_controller() -> None:
    # The default address is the loopback 127.0.0.1:8080, and the pod refuses
    # any other. standalone keeps `batch/jobs: create` away from the pod that
    # holds the GitHub App key.
    assert _values("values.yaml")["trigger"] == {"enabled": True, "standalone": True}


def test_a_runner_reads_attestations_with_the_jwt_of_the_gateway() -> None:
    values = _values("values.yaml")
    *caches, artifacts = values["egress"]["httpRules"]
    assert artifacts == _ARTIFACTS_RULE
    # No other rule gives a sandbox an identity, and no value here holds a token.
    assert not any("effects" in rule for rule in caches)
    assert "httpsRules" not in values["egress"]
    # factory-artifacts must give the atespace of the runners the read route.
    assert values["substrate"]["atespace"] == "bazel-rbe"


@pytest.mark.parametrize("name", ["factory", "attest"])
def test_remote_applications_match_the_scaleset_release(name: str) -> None:
    scaleset, remote = (
        _values(file)
        for file in ("application.yaml", f"{name}-remote-application.yaml")
    )
    # The same Application and chart version, because both releases work on the
    # same tags and atespace. It differs in its names and its values file, and
    # has no 1Password item.
    scaleset["metadata"]["name"] = f"{name}-bazel-remote"
    chart, values, _onepassword = scaleset["spec"]["sources"]
    chart["helm"] |= {
        "releaseName": f"{name}-bazel-remote",
        "valueFiles": [f"$values/{_DEPLOY}/{name}-remote-values.yaml"],
    }
    scaleset["spec"]["sources"] = [chart, values]
    assert remote == scaleset


def test_all_releases_name_the_pinned_chart_version_in_their_values() -> None:
    for app, values in (
        ("application.yaml", "values.yaml"),
        ("factory-remote-application.yaml", "factory-remote-values.yaml"),
        ("attest-remote-application.yaml", "attest-remote-values.yaml"),
    ):
        version = _values(app)["spec"]["sources"][0]["targetRevision"]
        assert f"charts/ate-ci-runner:{version}" in (_HERE / values).read_text()


@pytest.mark.parametrize(("name", "sessions"), [("factory", 3), ("attest", 1)])
def test_remote_values_give_a_session_the_reach_of_a_pr_runner(
    name: str, sessions: int
) -> None:
    scaleset, factory = _values("values.yaml"), _values(f"{name}-remote-values.yaml")

    # The identity of the scaleset release, without its GitHub App Secret.
    assert factory["serviceAccount"] == {
        "create": False,
        "name": scaleset["serviceAccount"]["name"],
    }
    # Only a PR runner has a use for the attestations.
    scaleset["egress"]["httpRules"].remove(_ARTIFACTS_RULE)
    del scaleset["runners"]["extraEnv"]["FACTORY_ARTIFACTS_URL"]
    assert factory["egress"] == scaleset["egress"]
    del scaleset["substrate"]["actorPrefix"], factory["substrate"]["actorPrefix"]
    assert factory["substrate"] == scaleset["substrate"]
    assert factory["workerPool"] == scaleset["workerPool"]
    # A session has the size and the limits of a session of the session host.
    assert factory["runners"].pop("max") == sessions
    assert factory["runners"].items() <= scaleset["runners"].items()

    # The scaleset release owns the templates, the tags and the pool.
    for component in ("hpa", "seedRefresh", "tagRefresh"):
        assert factory[component] == {"enabled": False}

    # remoteIngress has its own tests below.
    del factory["networkPolicy"]["remoteIngress"], scaleset["networkPolicy"]["cilium"]
    assert factory["networkPolicy"] == scaleset["networkPolicy"]


def test_factory_remote_server_gives_each_actor_its_own_session() -> None:
    values = _values("factory-remote-values.yaml")
    allowed = [
        "factory-r-homelab",
        "factory-r-homelab-review",
        "factory-r-homelab-orchestrator",
    ]
    admins = ["factory-r-homelab-factory-orchestrator"]
    # The equality also refuses allowedUsers, adminUsers and existingSecret.
    assert values["provider"] == {
        "type": "remote",
        "remote": {
            "port": 8080,
            "allowUnauthenticated": False,
            "idleSuspend": "3m",
            "sessionTTL": "30m",
            "staleSuspendedTTL": "10m",
            "maxSuspended": 4,
            "maxActivePerUser": 1,
            "maxSuspendedPerUser": 1,
            "invalidateOnNewTag": "always",
            "maxBodyMB": 128,
            "auth": {
                "oidc": {
                    "issuer": "https://idp.ate-system.svc",
                    "audience": "factory-bazel-remote",
                    "useSubstrateCA": True,
                    # actor/<atespace>/<actorName>
                    "userClaim": "sub",
                    # Absent in a worker-for-actor token.
                    "groupsClaim": "/actor.ate.dev/atespace",
                },
                "allowedGroups": allowed,
                "adminGroups": admins,
            },
        },
    }
    for atespace in allowed + admins:
        assert atespace != "factory-intsec"
        assert "evaluator" not in atespace

    assert values["networkPolicy"]["remoteIngress"] == {
        "namespaceSelector": {
            "matchLabels": {"kubernetes.io/metadata.name": "ate-system"}
        },
        "podSelector": {"matchLabels": {"app": "atenet-egress"}},
    }
    # No second way in.
    assert "extraIngress" not in values["networkPolicy"]
    assert "cilium" not in values["networkPolicy"]


def test_attest_remote_server_has_one_client() -> None:
    values = _values("attest-remote-values.yaml")
    # The equality also refuses auth, existingSecret and a loopback host.
    assert values["provider"] == {
        "type": "remote",
        "remote": {
            "port": 8080,
            "allowUnauthenticated": True,
            "idleSuspend": "3m",
            "sessionTTL": "60m",
            "staleSuspendedTTL": "1m",
            "maxSuspended": 0,
            "invalidateOnNewTag": "always",
            "maxBodyMB": 128,
        },
    }
    # The policy is the access control. An empty selector would admit more pods.
    assert values["networkPolicy"]["remoteIngress"] == {
        "namespaceSelector": {
            "matchLabels": {"kubernetes.io/metadata.name": "factory"}
        },
        "podSelector": {
            "matchLabels": {"app.kubernetes.io/name": "factory-ci-attester"}
        },
    }
    assert "extraIngress" not in values["networkPolicy"]
    assert "cilium" not in values["networkPolicy"]


def test_onepassword_item_is_admitted_for_ate_system() -> None:
    out = subprocess.check_output(
        [
            os.environ["HELM_BIN"],
            "template",
            "bazel-scaleset-onepassword",
            str(_HERE / "onepassword"),
            "--namespace",
            "ate-system",
        ],
        text=True,
    )
    docs = [d for d in yaml.safe_load_all(out) if d]
    item = _one(docs, "OnePasswordItem", "bazel-runners-github-app")
    assert item["metadata"]["namespace"] == "ate-system"

    admission_docs = [
        d
        for d in yaml.safe_load_all(
            Path(os.environ["ONEPASSWORD_ADMISSION"]).read_text()
        )
        if d
    ]
    allow_cm = _one(admission_docs, "ConfigMap", "onepassword-allowed-items")
    allowed = [
        line.strip()
        for line in allow_cm["data"]["ate-system"].splitlines()
        if line.strip()
    ]
    assert item["spec"]["itemPath"] in allowed
