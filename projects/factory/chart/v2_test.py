"""Tests for Factory v2 Helm templates, isolation boundaries, and FACT-6/FACT-12 broker wiring."""

from __future__ import annotations

import os
import subprocess
from pathlib import Path
from typing import Any

import pytest
import yaml

from projects.factory.chart.render_helper import render

_CHART = Path(__file__).resolve().parent
_DEPLOY = Path(os.environ.get("DEPLOY_VALUES", _CHART.parent / "deploy/values.yaml"))
_HELM = os.environ.get("HELM_BIN", "helm")
_FORBIDDEN_CLUSTER_SUFFIX = ".svc." + "cluster.local"

_V2_ROLES = (
    "author-runner",
    "reviewer-runner",
    "intsec-runner",
    "author-apply",
    "review-apply",
    "intsec-apply",
)
_V2_RUNNERS = {"author-runner", "reviewer-runner", "intsec-runner"}
_V2_INTSEC_ROLES = {"intsec-runner", "intsec-apply"}
_V2_NON_INTSEC_ROLES = {
    "author-runner",
    "reviewer-runner",
    "author-apply",
    "review-apply",
}
_V2_NAMES = {
    "temporal-server",
    "temporal-server-config",
    "factory-artifacts",
    "factory-artifacts-intsec",
    "factory-artifacts-tokenreview",
    "factory-artifacts-release",
    "factory-ci-attester",
    "factory-ci-attester-tokenreview",
    *_V2_ROLES,
    *(f"{r}-config" for r in _V2_ROLES),
}


def _render(*overrides: str, use_deploy: bool = True) -> list[dict[str, Any]]:
    argv = [
        _HELM,
        "template",
        "factory",
        str(_CHART),
        "-n",
        "factory",
    ]
    if use_deploy:
        argv += ["-f", str(_DEPLOY)]
    for ov in overrides:
        argv += ["--set", ov]
    return render(argv)


def _one(docs: list[dict[str, Any]], kind: str, name: str) -> dict[str, Any]:
    found = [d for d in docs if d["kind"] == kind and d["metadata"]["name"] == name]
    assert len(found) == 1, f"expected 1 {kind}/{name}, found {len(found)}"
    return found[0]


def test_v2_disabled_by_default_renders_zero_v2_objects() -> None:
    chart_defaults = yaml.safe_load((_CHART / "values.yaml").read_text())
    assert chart_defaults["v2"]["enabled"] is False
    assert chart_defaults["broker"]["v2Grants"]["enabled"] is False

    docs = _render(
        "v2.enabled=false",
        "broker.v2Grants.enabled=false",
        "broker.meshMeter.enabled=false",
    )
    v2_docs = [
        (d["kind"], d["metadata"]["name"])
        for d in docs
        if d["metadata"]["name"] in _V2_NAMES
    ]
    assert v2_docs == []

    broker_deploy = _one(docs, "Deployment", "factory-broker")
    env_names = {
        e["name"]
        for e in broker_deploy["spec"]["template"]["spec"]["containers"][0]["env"]
    }
    assert "FACTORY_V2_DB_URL" not in env_names

    broker_cfg = yaml.safe_load(
        _one(docs, "ConfigMap", "factory-broker")["data"]["config.yaml"]
    )
    assert "v2Grants" not in broker_cfg
    assert "system:serviceaccount:factory:author-apply" not in broker_cfg[
        "tokenReview"
    ].get("connectorSubjects", [])
    assert "system:serviceaccount:factory:review-apply" not in broker_cfg[
        "tokenReview"
    ].get("reviewerSubjects", [])
    assert "pilot-systrap" not in broker_cfg["actorJwt"]["allowedAtespaces"]


def test_v2_temporal_server_resources_and_policies() -> None:
    docs = _render("v2.enabled=true")

    sa = _one(docs, "ServiceAccount", "temporal-server")
    assert sa["metadata"]["namespace"] == "factory"
    assert sa["automountServiceAccountToken"] is False

    svc = _one(docs, "Service", "temporal-server")
    assert {(p["name"], p["port"]) for p in svc["spec"]["ports"]} == {
        ("grpc", 7233),
        ("metrics", 9090),
    }

    cm = _one(docs, "ConfigMap", "temporal-server-config")
    raw_cfg = cm["data"]["config.yaml"]
    assert raw_cfg.splitlines()[0].strip() == "# enable-template"
    assert _FORBIDDEN_CLUSTER_SUFFIX not in raw_cfg
    assert "temporal-db-rw.temporal-db.svc" in raw_cfg
    assert "pluginName: postgres12" in raw_cfg
    assert "requireClientAuth: true" in raw_cfg
    assert "/run/servicedns.podcert.ate.dev/credential-bundle.pem" in raw_cfg
    assert "/run/podidentity.podcert.ate.dev/trust-bundle.pem" in raw_cfg
    assert "internal-frontend:" in raw_cfg
    assert 'listenAddress: "0.0.0.0:9090"' in raw_cfg

    deploy = _one(docs, "Deployment", "temporal-server")
    pod = deploy["spec"]["template"]["spec"]
    assert pod["priorityClassName"] == "factory-control"
    assert pod["serviceAccountName"] == "temporal-server"
    assert pod["automountServiceAccountToken"] is False
    assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]
    assert pod["securityContext"]["runAsNonRoot"] is True
    assert pod["securityContext"]["runAsUser"] == 65532

    (init_c,) = pod["initContainers"]
    assert init_c["name"] == "schema-setup"
    assert "--setup-schema-only" in init_c["args"]
    assert init_c["envFrom"] == [{"secretRef": {"name": "temporal-db-credentials"}}]
    assert init_c["securityContext"]["readOnlyRootFilesystem"] is True
    assert init_c["securityContext"]["allowPrivilegeEscalation"] is False
    assert init_c["securityContext"]["capabilities"] == {"drop": ["ALL"]}

    (main_c,) = pod["containers"]
    assert "--bootstrap-namespaces=factory,factory-intsec" in main_c["args"]
    assert "--namespace-retention=168h" in main_c["args"]
    assert main_c["envFrom"] == [{"secretRef": {"name": "temporal-db-credentials"}}]
    assert main_c["securityContext"]["readOnlyRootFilesystem"] is True
    assert main_c["securityContext"]["allowPrivilegeEscalation"] is False

    volumes = {v["name"]: v for v in pod["volumes"]}
    (sd_src,) = volumes["servicedns"]["projected"]["sources"]
    assert (
        sd_src["podCertificate"]["signerName"] == "servicedns.podcert.ate.dev/identity"
    )
    assert sd_src["podCertificate"]["keyType"] == "ECDSAP384"
    (pi_src,) = volumes["podidentity"]["projected"]["sources"]
    assert (
        pi_src["clusterTrustBundle"]["signerName"]
        == "podidentity.podcert.ate.dev/identity"
    )

    cm = _one(docs, "ConfigMap", "temporal-server-config")
    cfg_raw = cm["data"]["config.yaml"]
    assert '\\"' not in cfg_raw
    assert "'{{ env \"POSTGRES_PASSWORD\" }}'" in cfg_raw

    cnp = _one(docs, "CiliumNetworkPolicy", "temporal-server")
    (ing,) = cnp["spec"]["ingress"]
    ing_peers = {frozenset(p["matchLabels"].items()) for p in ing["fromEndpoints"]}
    assert ing_peers == {
        frozenset(
            {
                "k8s:io.kubernetes.pod.namespace": "factory",
                "app.kubernetes.io/name": "factory-github-receiver",
            }.items()
        ),
        frozenset(
            {
                "k8s:io.kubernetes.pod.namespace": "factory",
                "app.kubernetes.io/name": "factory-v2-worker",
            }.items()
        ),
        frozenset(
            {
                "k8s:io.kubernetes.pod.namespace": "t3-ate",
                "app.kubernetes.io/name": "t3-ate-bridge",
            }.items()
        ),
        frozenset(
            {
                "k8s:io.kubernetes.pod.namespace": "factory-discord",
                "app.kubernetes.io/name": "factory-discord-bridge",
            }.items()
        ),
    }
    assert ing["toPorts"] == [{"ports": [{"port": "7233", "protocol": "TCP"}]}]

    (egr,) = cnp["spec"]["egress"]
    assert egr["toEndpoints"] == [
        {
            "matchLabels": {
                "k8s:io.kubernetes.pod.namespace": "temporal-db",
                "cnpg.io/cluster": "temporal-db",
            }
        }
    ]
    assert egr["toPorts"] == [{"ports": [{"port": "5432", "protocol": "TCP"}]}]


def test_v2_temporal_admits_the_bosun_bridge_only_when_enabled() -> None:
    bridge = {
        "k8s:io.kubernetes.pod.namespace": "factory-discord",
        "app.kubernetes.io/name": "factory-discord-bridge",
    }
    peers = {}
    for enabled in ("false", "true"):
        docs = _render(
            "v2.enabled=true", f"networkPolicy.bosunBridge.enabled={enabled}"
        )
        cnp = _one(docs, "CiliumNetworkPolicy", "temporal-server")
        (ing,) = cnp["spec"]["ingress"]
        assert ing["toPorts"] == [{"ports": [{"port": "7233", "protocol": "TCP"}]}]
        peers[enabled] = [p["matchLabels"] for p in ing["fromEndpoints"]]
    assert bridge not in peers["false"]
    assert peers["true"] == [*peers["false"], bridge]


def test_v2_only_standard_artifacts_can_read_factory_release() -> None:
    name = "factory-artifacts-release"
    docs = _render("v2.enabled=true")
    role = _one(docs, "Role", name)
    binding = _one(docs, "RoleBinding", name)
    assert role["metadata"]["namespace"] == binding["metadata"]["namespace"] == "argocd"
    assert role["rules"] == [
        {
            "apiGroups": ["argoproj.io"],
            "resources": ["applications"],
            "resourceNames": ["software-factory"],
            "verbs": ["get"],
        }
    ]
    assert binding["roleRef"] == {
        "apiGroup": "rbac.authorization.k8s.io",
        "kind": "Role",
        "name": name,
    }
    assert binding["subjects"] == [
        {"kind": "ServiceAccount", "name": "factory-artifacts", "namespace": "factory"}
    ]
    intsec = _render(
        "v2.enabled=true",
        "v2.artifacts.enabled=false",
        "v2.artifactsIntsec.enabled=true",
        "v2.ciAttester.enabled=false",
    )
    assert not any(d["metadata"]["name"] == name for d in intsec)


def test_v2_artifacts_and_intsec_isolation() -> None:
    docs = _render(
        "v2.enabled=true",
        "v2.artifacts.otlpEndpoint=http://otel-collector.otel-collector.svc:4318/v1/traces",
    )

    cr = _one(docs, "ClusterRole", "factory-artifacts-tokenreview")
    assert cr["rules"] == [
        {
            "apiGroups": ["authentication.k8s.io"],
            "resources": ["tokenreviews"],
            "verbs": ["create"],
        }
    ]
    crb = _one(docs, "ClusterRoleBinding", "factory-artifacts-tokenreview")
    assert {(s["namespace"], s["name"]) for s in crb["subjects"]} == {
        ("factory", "factory-artifacts"),
        ("factory", "factory-artifacts-intsec"),
    }

    # Standard factory-artifacts checks
    std_deploy = _one(docs, "Deployment", "factory-artifacts")
    std_pod = std_deploy["spec"]["template"]["spec"]
    assert std_pod["serviceAccountName"] == "factory-artifacts"
    assert std_pod["automountServiceAccountToken"] is True
    (mig,) = std_pod["initContainers"]
    assert mig["name"] == "migrate"
    assert "--migrate" in mig["args"]
    assert mig["env"] == [
        {
            "name": "ARTIFACTS_DATABASE_URL",
            "valueFrom": {
                "secretKeyRef": {"name": "factory-db-v2-owner", "key": "DATABASE_URL"}
            },
        }
    ]
    (std_c,) = std_pod["containers"]
    assert "--mode=standard" in std_c["args"]
    owned_pools_arg = next(a for a in std_c["args"] if a.startswith("--owned-pools="))
    owned_pools = set(owned_pools_arg.removeprefix("--owned-pools=").split(","))
    assert owned_pools == {
        "substrate-orchestrator-v2/orchestrator-v2",
        "substrate-evaluator-v2/evaluator-v2",
        "substrate-replay-evaluator-v2/replay-evaluator-v2",
        "substrate-coder-v2-systrap/coder-v2-systrap",
        "substrate-reviewer-v2-systrap/reviewer-v2-systrap",
        "substrate-pilot-systrap/pilot-systrap",
        "substrate-planner-v2/planner-v2",
        "substrate-fable-v2/fable-v2",
        "substrate-arbiter-v2/arbiter-v2",
        "substrate-memory-audit-v2/memory-audit-v2",
        "substrate-storyboard-agent-v2/storyboard-agent-v2",
        "factory-discord-agent/bosun",
        "factory-discord-operator/bosun-operator",
        "discord-1501965852042330302/homelab",
        "discord-explorer/explorer",
        "discord-unsafe/unsafe",
        "t3-operator/t3-operator",
    }
    internal_subjects_arg = next(
        a for a in std_c["args"] if a.startswith("--allowed-internal-subjects=")
    )
    internal_subjects = set(
        internal_subjects_arg.removeprefix("--allowed-internal-subjects=").split(",")
    )
    assert "system:serviceaccount:t3-ate:t3-ate-bridge" in internal_subjects
    assert (
        "system:serviceaccount:factory-discord:factory-discord-bridge"
        in internal_subjects
    )
    assert (
        "--otlp-endpoint=http://otel-collector.otel-collector.svc:4318/v1/traces"
        in std_c["args"]
    )
    assert std_c["env"] == [
        {
            "name": "ARTIFACTS_DATABASE_URL",
            "valueFrom": {
                "secretKeyRef": {
                    "name": "factory-db-v2-artifacts",
                    "key": "DATABASE_URL",
                }
            },
        }
    ]
    std_vols = {v["name"]: v for v in std_pod["volumes"]}
    assert std_vols["s3-creds"]["secret"]["secretName"] == "factory-bundles-s3"

    std_cnp = _one(docs, "CiliumNetworkPolicy", "factory-artifacts")
    # OTLP egress allowed on standard factory-artifacts when otlpEndpoint is set
    otlp_egress = [
        e
        for e in std_cnp["spec"]["egress"]
        if any(
            ep.get("matchLabels", {}).get("k8s:io.kubernetes.pod.namespace")
            == "otel-collector"
            for ep in e.get("toEndpoints", [])
        )
    ]
    assert len(otlp_egress) == 1
    otlp_ports = {p["port"] for tp in otlp_egress[0]["toPorts"] for p in tp["ports"]}
    assert "4318" in otlp_ports

    # INTSEC factory-artifacts-intsec checks
    intsec_deploy = _one(docs, "Deployment", "factory-artifacts-intsec")
    intsec_pod = intsec_deploy["spec"]["template"]["spec"]
    assert intsec_pod["serviceAccountName"] == "factory-artifacts-intsec"
    assert "initContainers" not in intsec_pod
    (intsec_c,) = intsec_pod["containers"]
    assert "--mode=intsec" in intsec_c["args"]
    assert "--owned-pools=substrate-intsec-v2/intsec-v2" in intsec_c["args"]
    assert all("otlp" not in a.lower() for a in intsec_c["args"])
    assert all("otel" not in e["name"].lower() for e in intsec_c["env"])
    assert intsec_c["env"] == [
        {
            "name": "ARTIFACTS_DATABASE_URL",
            "valueFrom": {
                "secretKeyRef": {"name": "factory-db-v2-intsec", "key": "DATABASE_URL"}
            },
        }
    ]
    intsec_vols = {v["name"]: v for v in intsec_pod["volumes"]}
    assert (
        intsec_vols["s3-creds"]["secret"]["secretName"] == "factory-intsec-bundles-s3"
    )
    assert "factory-bundles-s3" not in yaml.safe_dump(intsec_deploy)

    intsec_cnp = _one(docs, "CiliumNetworkPolicy", "factory-artifacts-intsec")
    assert "otel-collector" not in yaml.safe_dump(intsec_cnp)
    (intsec_ing,) = intsec_cnp["spec"]["ingress"]
    assert len(intsec_ing["fromEndpoints"]) == 2
    worker_ing = [
        p
        for p in intsec_ing["fromEndpoints"]
        if p.get("matchLabels", {}).get("app.kubernetes.io/name") == "factory-v2-worker"
    ]
    assert len(worker_ing) == 1
    assert worker_ing[0]["matchExpressions"] == [
        {
            "key": "factory.jomcgi.dev/v2-role",
            "operator": "In",
            "values": ["intsec-runner", "intsec-apply"],
        }
    ]


def test_v2_artifacts_standard_has_no_otlp_egress_when_endpoint_empty() -> None:
    docs = _render("v2.enabled=true", "v2.artifacts.otlpEndpoint=")
    std_cnp = _one(docs, "CiliumNetworkPolicy", "factory-artifacts")
    assert "otel-collector" not in yaml.safe_dump(std_cnp)


def test_storyboard_can_only_read_standard_experiments():
    docs = _render("v2.enabled=true")
    name = "factory-artifacts"
    pod = _one(docs, "Deployment", name)["spec"]["template"]["spec"]
    args = pod["containers"][0]["args"]
    assert (
        "--storyboard-reader-subjects=system:serviceaccount:factory:factory-storyboard"
        in args
    )
    assert len([arg for arg in args if "factory-storyboard" in arg]) == 1
    rules = _one(docs, "CiliumNetworkPolicy", name)["spec"]["ingress"]
    (reader,) = [r for r in rules if "factory-storyboard" in yaml.safe_dump(r)]
    assert reader["toPorts"] == [{"ports": [{"port": "8080", "protocol": "TCP"}]}]
    for kind in ("Deployment", "CiliumNetworkPolicy"):
        assert "storyboard" not in yaml.safe_dump(_one(docs, kind, name + "-intsec"))


_ATTESTER = "system:serviceaccount:factory:factory-ci-attester"


def test_v2_artifacts_ci_attestations_have_named_callers() -> None:
    """RFC 5 REV-1: nobody can write candidate_ci_v1 until values name the attester."""
    defaults = yaml.safe_load((_CHART / "values.yaml").read_text())["v2"]
    for key in ("ciAttesterSubjects", "ciReaderSubjects", "ciReaderAtespaces"):
        assert defaults["artifacts"][key] == []
    assert defaults["ciAttester"]["enabled"] is False

    def args(docs: list[dict[str, Any]], name: str) -> list[str]:
        pod = _one(docs, "Deployment", name)["spec"]["template"]["spec"]
        (container,) = pod["containers"]
        return [a for a in container["args"] if a.startswith("--ci-")]

    docs = _render("v2.enabled=true")
    assert args(docs, "factory-artifacts") == [
        f"--ci-attester-subjects={_ATTESTER}",
        f"--ci-reader-subjects={_ATTESTER}",
        "--ci-reader-atespaces=bazel-rbe",
    ]
    assert args(docs, "factory-artifacts-intsec") == []

    docs = _render(
        "v2.enabled=true",
        "v2.ciAttester.enabled=false",
        "v2.artifacts.ciAttesterSubjects=null",
        "v2.artifacts.ciReaderSubjects=null",
        "v2.artifacts.ciReaderAtespaces=null",
    )
    assert args(docs, "factory-artifacts") == []
    assert not [d for d in docs if "factory-ci-attester" in yaml.safe_dump(d)]


def test_v2_ci_attester_is_the_only_writer_and_keeps_its_tokens() -> None:
    docs = _render("v2.enabled=true")
    stateful = _one(docs, "StatefulSet", "factory-ci-attester")
    # kube-access names the pod factory-ci-attester-0.
    assert stateful["spec"]["replicas"] == 1
    pod = stateful["spec"]["template"]["spec"]
    assert pod["serviceAccountName"] == "factory-ci-attester"
    (container,) = pod["containers"]
    args = dict(a.removeprefix("--").split("=", 1) for a in container["args"])
    assert args == {
        "listen": ":8080",
        "session-listen": "127.0.0.1:8081",
        "allowed-subjects": "system:serviceaccount:factory:author-apply",
        "token-review-audience": "factory-ci-attester",
        "repository": "jomcgi-org/homelab",
        "remote-url": "http://attest-bazel-remote-ate-ci-runner.ate-system.svc:8080",
        "artifacts-url": "http://factory-artifacts.factory.svc:8080",
        "artifacts-token-file": "/var/run/artifacts/token",
        "seed-image": "ghcr.io/jomcgi-org/homelab/bazel-seed:main",
        "work-dir": "/work",
    }
    assert [p["containerPort"] for p in container["ports"]] == [8080]
    tokens = [
        source["serviceAccountToken"]["audience"]
        for volume in pod["volumes"]
        for source in volume.get("projected", {}).get("sources", [])
    ]
    assert tokens == ["factory-artifacts"]
    assert "secret" not in yaml.safe_dump(pod["volumes"]).lower()

    # No other pod runs as the attester, and no worker of PR code can call it.
    users = [
        d["metadata"]["name"]
        for d in docs
        if d["kind"] in ("Deployment", "StatefulSet", "DaemonSet")
        and d["spec"]["template"]["spec"].get("serviceAccountName")
        == "factory-ci-attester"
    ]
    assert users == ["factory-ci-attester"]
    binding = _one(docs, "ClusterRoleBinding", "factory-ci-attester-tokenreview")
    assert binding["roleRef"]["name"] == "factory-artifacts-tokenreview"

    spec = _one(docs, "CiliumNetworkPolicy", "factory-ci-attester")["spec"]
    (ingress,) = spec["ingress"]
    (peer,) = ingress["fromEndpoints"]
    assert peer["matchExpressions"][0]["values"] == ["author-apply"]
    assert ingress["toPorts"] == [{"ports": [{"port": "8080", "protocol": "TCP"}]}]
    names = {
        name["matchName"] for rule in spec["egress"] for name in rule.get("toFQDNs", [])
    }
    assert names == {"github.com", "ghcr.io"}
    assert {
        endpoint["matchLabels"].get("app.kubernetes.io/instance")
        or endpoint["matchLabels"].get("app.kubernetes.io/name")
        for rule in spec["egress"]
        for endpoint in rule.get("toEndpoints", [])
    } == {"attest-bazel-remote", "factory-artifacts", None}
    artifacts = _one(docs, "CiliumNetworkPolicy", "factory-artifacts")["spec"]
    assert "factory-ci-attester" in yaml.safe_dump(artifacts["ingress"])
    intsec = _one(docs, "CiliumNetworkPolicy", "factory-artifacts-intsec")
    assert "factory-ci-attester" not in yaml.safe_dump(intsec)


@pytest.mark.parametrize(
    ("override", "error"),
    [
        ("v2.artifacts.ciAttesterSubjects=null", "requires system:serviceaccount"),
        ("v2.artifacts.ciReaderSubjects=null", "requires system:serviceaccount"),
        ("v2.artifacts.ciReaderAtespaces={factory-intsec}", "ciReaderAtespaces"),
        ("v2.ciAttester.callerRoles={author-runner}", "callerRoles"),
    ],
)
def test_v2_ci_attester_refuses_unsafe_values(override: str, error: str) -> None:
    with pytest.raises(Exception, match=error):
        _render("v2.enabled=true", override)


def test_v2_author_apply_asks_for_ci_before_the_push() -> None:
    """RFC 5 slice 4: only author-apply gets the URL, the token and the route."""
    defaults = yaml.safe_load((_CHART / "values.yaml").read_text())["v2"]
    assert defaults["author"]["prePushCIEnabled"] is False

    def config(docs: list[dict[str, Any]], role: str) -> dict[str, Any]:
        return yaml.safe_load(
            _one(docs, "ConfigMap", f"{role}-config")["data"]["config.yaml"]
        )

    def users(docs: list[dict[str, Any]]) -> set[tuple[str, str]]:
        return {
            (d["kind"], d["metadata"]["name"])
            for d in docs
            if "ci-attester" in yaml.safe_dump(d)
            and "ci-attester" not in d["metadata"]["name"]
            and "artifacts" not in d["metadata"]["name"]
        }

    docs = _render("v2.enabled=true")
    cfg = config(docs, "author-apply")
    assert cfg["ciAttesterUrl"] == "http://factory-ci-attester.factory.svc:8080"
    assert cfg["ciAttesterTokenFile"] == "/var/run/ci-attester/token"
    assert users(docs) == {
        ("ConfigMap", "author-apply-config"),
        ("Deployment", "author-apply"),
        ("CiliumNetworkPolicy", "author-apply"),
    }
    # One basis_hash needs the same comments on both sides of the push, and
    # delivery reads the same required checks and review check name.
    reviewer = config(docs, "review-apply")
    for key in ("trustedCommenters", "humanApprovers"):
        assert cfg[key] == reviewer[key] == ["jomcgi"]
    assert cfg["requiredChecks"] == reviewer["requiredChecks"] == ["pr-checks"]
    assert cfg["reviewCheckName"] == reviewer["reviewCheckName"] == "factory review"

    pod = _one(docs, "Deployment", "author-apply")["spec"]["template"]["spec"]
    (volume,) = [v for v in pod["volumes"] if v["name"] == "ci-attester-token"]
    assert volume["projected"]["sources"] == [
        {
            "serviceAccountToken": {
                "audience": "factory-ci-attester",
                "expirationSeconds": 3600,
                "path": "token",
            }
        }
    ]
    mounts = {m["name"]: m for m in pod["containers"][0]["volumeMounts"]}
    assert mounts["ci-attester-token"] == {
        "name": "ci-attester-token",
        "mountPath": "/var/run/ci-attester",
        "readOnly": True,
    }
    egress = _one(docs, "CiliumNetworkPolicy", "author-apply")["spec"]["egress"]
    (rule,) = [r for r in egress if "ci-attester" in yaml.safe_dump(r)]
    assert rule == {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "factory",
                    "app.kubernetes.io/name": "factory-ci-attester",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "8080", "protocol": "TCP"}]}],
    }

    off = _render("v2.enabled=true", "v2.author.prePushCIEnabled=false")
    assert users(off) == set()
    assert "ciAttesterUrl" not in config(off, "author-apply")
    assert config(off, "author-apply")["trustedCommenters"] == ["jomcgi"]
    with pytest.raises(Exception, match="requires author-apply"):
        _render("v2.enabled=true", "v2.ciAttester.callerRoles=null")


def test_v2_artifacts_intsec_schema_rejects_otlp_endpoint() -> None:
    res = subprocess.run(
        [
            _HELM,
            "template",
            "factory",
            str(_CHART),
            "-n",
            "factory",
            "-f",
            str(_DEPLOY),
            "--set",
            "v2.enabled=true",
            "--set",
            "v2.artifactsIntsec.otlpEndpoint=http://otel-collector.otel-collector.svc:4318",
        ],
        capture_output=True,
        text=True,
        check=False,
    )
    assert res.returncode != 0


def test_v2_workers_distinct_identities_and_trust_boundaries() -> None:
    docs = _render(
        "v2.enabled=true", "factoryRun.enabled=false", "v2.factoryRun.enabled=false"
    )

    # Namespace factory gets ate.dev/api-access=true even with factoryRun disabled
    factory_ns = _one(docs, "Namespace", "factory")
    assert factory_ns["metadata"]["labels"]["ate.dev/api-access"] == "true"
    for mode in ("audit", "warn"):
        label = f"pod-security.kubernetes.io/{mode}"
        assert factory_ns["metadata"]["labels"][label] == "restricted"

    for role in _V2_ROLES:
        sa = _one(docs, "ServiceAccount", role)
        assert sa["metadata"]["namespace"] == "factory"
        assert sa["automountServiceAccountToken"] is False

        deploy = _one(docs, "Deployment", role)
        labels = deploy["spec"]["template"]["metadata"]["labels"]
        assert labels["app.kubernetes.io/name"] == "factory-v2-worker"
        assert labels["factory.jomcgi.dev/v2-role"] == role

        pod = deploy["spec"]["template"]["spec"]
        assert pod["serviceAccountName"] == role
        assert pod["automountServiceAccountToken"] is False
        vols = {v["name"]: v for v in pod["volumes"]}
        (pi_src,) = vols["podidentity"]["projected"]["sources"]
        assert (
            pi_src["podCertificate"]["signerName"]
            == "podidentity.podcert.ate.dev/identity"
        )
        assert pi_src["podCertificate"]["keyType"] == "ECDSAP384"
        (sd_src,) = vols["servicedns"]["projected"]["sources"]
        assert (
            sd_src["clusterTrustBundle"]["signerName"]
            == "servicedns.podcert.ate.dev/identity"
        )

        (art_src,) = vols["artifacts-token"]["projected"]["sources"]
        expected_aud = (
            "factory-artifacts-intsec"
            if role in _V2_INTSEC_ROLES
            else "factory-artifacts"
        )
        assert art_src["serviceAccountToken"]["audience"] == expected_aud

        if role in _V2_RUNNERS:
            (ate_src,) = vols["ate-token"]["projected"]["sources"]
            assert ate_src["serviceAccountToken"]["audience"] == "api.ate-system.svc"
        else:
            assert "ate-token" not in vols

        if role in {"author-apply", "review-apply"}:
            (brk_src,) = vols["broker-token"]["projected"]["sources"]
            assert brk_src["serviceAccountToken"]["audience"] == "factory-broker"
        else:
            assert "broker-token" not in vols

        if role == "review-apply":
            (rb_src,) = vols["review-broker-token"]["projected"]["sources"]
            assert rb_src["serviceAccountToken"]["audience"] == "factory-review-broker"
            assert rb_src["serviceAccountToken"]["expirationSeconds"] == 3600
            assert rb_src["serviceAccountToken"]["path"] == "token"
        else:
            assert "review-broker-token" not in vols

        cm = _one(docs, "ConfigMap", f"{role}-config")
        raw_cfg = cm["data"]["config.yaml"]
        cfg = yaml.safe_load(raw_cfg)
        assert cfg["role"] == role
        assert cfg["taskQueue"] == role
        assert cfg["namespace"] == (
            "factory-intsec" if role in _V2_INTSEC_ROLES else "factory"
        )
        assert cfg["temporalAddress"] == "temporal-server.factory.svc:7233"
        assert _FORBIDDEN_CLUSTER_SUFFIX not in cfg["temporalAddress"]
        assert _FORBIDDEN_CLUSTER_SUFFIX not in cfg["temporalServerName"]
        assert _FORBIDDEN_CLUSTER_SUFFIX not in cfg["artifactsUrl"]
        if role in _V2_RUNNERS:
            assert "itsaplan" not in raw_cfg.lower()
            assert "factory-itsaplan-agent-" not in str(pod)
            expected_artifacts_svc = (
                "factory-artifacts-intsec"
                if role in _V2_INTSEC_ROLES
                else "factory-artifacts"
            )
            assert _FORBIDDEN_CLUSTER_SUFFIX not in cfg["ateEndpoint"]
            assert _FORBIDDEN_CLUSTER_SUFFIX not in cfg["ateServerName"]
            assert (
                cfg["artifactsActorHost"]
                == f"{expected_artifacts_svc}.factory{_FORBIDDEN_CLUSTER_SUFFIX}"
            )
            assert cfg["artifactsAudience"] == expected_artifacts_svc
            assert (
                cfg["brokerActorHost"]
                == f"factory-broker.factory{_FORBIDDEN_CLUSTER_SUFFIX}"
            )
        else:
            assert _FORBIDDEN_CLUSTER_SUFFIX not in raw_cfg
            assert "artifactsActorHost" not in cfg
            assert "brokerActorHost" not in cfg
        if role == "author-runner":
            assert {
                (t["atespace"], t["poolNamespace"], t["pool"], t["spare"])
                for t in cfg["censusTargets"]
            } == {
                (
                    "factory-r-homelab",
                    "substrate-coder-v2-systrap",
                    "coder-v2-systrap",
                    0,
                ),
                (
                    "factory-r-homelab-orchestrator",
                    "substrate-orchestrator-v2",
                    "orchestrator-v2",
                    0,
                ),
                (
                    "factory-r-homelab-factory-orchestrator",
                    "substrate-orchestrator-v2",
                    "orchestrator-v2",
                    0,
                ),
                (
                    "factory-r-homelab-evaluator",
                    "substrate-evaluator-v2",
                    "evaluator-v2",
                    0,
                ),
                (
                    "factory-r-homelab-replay-evaluator",
                    "substrate-replay-evaluator-v2",
                    "replay-evaluator-v2",
                    0,
                ),
                ("pilot-systrap", "substrate-pilot-systrap", "pilot-systrap", 0),
                (
                    "factory-r-homelab-planner",
                    "substrate-planner-v2",
                    "planner-v2",
                    0,
                ),
                ("factory-fable", "substrate-fable-v2", "fable-v2", 0),
                ("factory-arbiter", "substrate-arbiter-v2", "arbiter-v2", 0),
                (
                    "factory-memory-audit",
                    "substrate-memory-audit-v2",
                    "memory-audit-v2",
                    0,
                ),
                (
                    "storyboard-agent",
                    "substrate-storyboard-agent-v2",
                    "storyboard-agent-v2",
                    0,
                ),
                ("factory-discord-agent", "factory-discord-agent", "bosun", 0),
                (
                    "factory-discord-operator",
                    "factory-discord-operator",
                    "bosun-operator",
                    0,
                ),
                (
                    "discord-1501965852042330302",
                    "discord-1501965852042330302",
                    "homelab",
                    0,
                ),
                ("discord-explorer", "discord-explorer", "explorer", 0),
                ("discord-unsafe", "discord-unsafe", "unsafe", 0),
                ("t3-operator", "t3-operator", "t3-operator", 0),
                ("live-apps", "live-apps", "live-apps", 0),
                ("bosun-apps", "bosun-apps", "bosun-apps", 0),
            }
        if role == "reviewer-runner":
            assert cfg["censusTargets"] == [
                {
                    "atespace": "factory-r-homelab-review",
                    "poolNamespace": "substrate-reviewer-v2-systrap",
                    "pool": "reviewer-v2-systrap",
                    "spare": 0,
                }
            ]
        if role == "intsec-runner":
            assert cfg["censusTargets"] == [
                {
                    "atespace": "factory-intsec",
                    "poolNamespace": "substrate-intsec-v2",
                    "pool": "intsec-v2",
                    "spare": 0,
                }
            ]

        cnp = _one(docs, "CiliumNetworkPolicy", role)
        assert cnp["spec"]["endpointSelector"] == deploy["spec"]["selector"]
        egress_apps = {
            ep["matchLabels"].get("app.kubernetes.io/name")
            or ep["matchLabels"].get("app")
            for rule in cnp["spec"]["egress"]
            for ep in rule.get("toEndpoints", [])
        }
        assert "temporal-server" in egress_apps
        if role in _V2_INTSEC_ROLES:
            assert "factory-artifacts-intsec" in egress_apps
            assert "factory-artifacts" not in egress_apps
        else:
            assert "factory-artifacts" in egress_apps
            assert "factory-artifacts-intsec" not in egress_apps
        if role in _V2_RUNNERS:
            assert "ate-api-server" in egress_apps
            assert "factory-broker" not in egress_apps
            assert "factory-itsaplan" not in egress_apps
        else:
            assert "ate-api-server" not in egress_apps


def test_v2_broker_fact6_and_fact12_plumbing() -> None:
    docs = _render("v2.enabled=true", "broker.v2Grants.enabled=true")

    broker_deploy = _one(docs, "Deployment", "factory-broker")
    envs = {
        e["name"]: e
        for e in broker_deploy["spec"]["template"]["spec"]["containers"][0]["env"]
    }
    assert envs["FACTORY_V2_DB_URL"] == {
        "name": "FACTORY_V2_DB_URL",
        "valueFrom": {
            "secretKeyRef": {
                "name": "factory-db-v2-broker-accounting",
                "key": "DATABASE_URL",
            }
        },
    }

    broker_cfg = yaml.safe_load(
        _one(docs, "ConfigMap", "factory-broker")["data"]["config.yaml"]
    )
    assert broker_cfg["v2Grants"] == {"defaultEstimateMicros": 50000}
    assert (
        "system:serviceaccount:factory:author-apply"
        in broker_cfg["tokenReview"]["connectorSubjects"]
    )
    assert (
        "system:serviceaccount:factory:review-apply"
        in broker_cfg["tokenReview"]["reviewerSubjects"]
    )
    assert "pilot-systrap" in broker_cfg["actorJwt"]["allowedAtespaces"]

    broker_cnp = _one(docs, "CiliumNetworkPolicy", "factory-broker")
    admin_rule = next(
        r
        for r in broker_cnp["spec"]["ingress"]
        if any(p["port"] == "8081" for tp in r["toPorts"] for p in tp["ports"])
    )
    for peer in admin_rule["fromEndpoints"]:
        assert set(peer) == {"matchLabels"}
    admin_peers = {
        frozenset(p["matchLabels"].items()) for p in admin_rule["fromEndpoints"]
    }
    for role in ("author-apply", "review-apply"):
        assert (
            frozenset(
                {
                    "k8s:io.kubernetes.pod.namespace": "factory",
                    "app.kubernetes.io/name": "factory-v2-worker",
                    "factory.jomcgi.dev/v2-role": role,
                }.items()
            )
            in admin_peers
        )


def test_broker_v2grants_allows_factory_db_egress_without_connector() -> None:
    docs = _render(
        "broker.enabled=true",
        "broker.v2Grants.enabled=true",
        use_deploy=False,
    )
    broker_cnp = _one(docs, "CiliumNetworkPolicy", "factory-broker")
    db_egress = [
        e
        for e in broker_cnp["spec"]["egress"]
        if any(
            ep.get("matchLabels", {}).get("cnpg.io/cluster") == "factory-db"
            for ep in e.get("toEndpoints", [])
        )
    ]
    assert len(db_egress) == 1
    assert db_egress[0]["toPorts"] == [{"ports": [{"port": "5432", "protocol": "TCP"}]}]


def test_broker_mesh_meter_is_opt_in() -> None:
    # invariant: FACT-12
    defaults = yaml.safe_load((_CHART / "values.yaml").read_text())
    assert defaults["broker"]["meshMeter"]["enabled"] is False
    deploy = yaml.safe_load(_DEPLOY.read_text())
    assert deploy["broker"]["meshMeter"]["enabled"] is True
    grants = ("v2.enabled=true", "broker.v2Grants.enabled=true")
    off = _render(*grants, "broker.meshMeter.enabled=false")
    on = _render(*grants, "broker.meshMeter.enabled=true")

    def pod(docs: list[dict[str, Any]]) -> dict[str, Any]:
        return _one(docs, "Deployment", "factory-broker")["spec"]["template"]["spec"]

    def egress(docs: list[dict[str, Any]]) -> list[dict[str, Any]]:
        return _one(docs, "CiliumNetworkPolicy", "factory-broker")["spec"]["egress"]

    def env(docs: list[dict[str, Any]]) -> dict[str, Any]:
        return {e["name"]: e for e in pod(docs)["containers"][0]["env"]}

    # The switch adds to the pod and the policy and changes nothing else.
    added = {k: v for k, v in env(on).items() if k not in env(off)}
    assert env(off).items() <= env(on).items()
    assert {k: v["value"] for k, v in added.items()} == {
        "MESH_METER_URL": "http://session-mesh-session-mesh.session-mesh.svc:4000/.mesh/meter",
        "MESH_METER_TENANT": "homelab",
        "MESH_CHARGE_TOKEN_AUTH_FILE": "/run/mesh-meter/mesh-token",
    }
    (volume,) = [v for v in pod(on)["volumes"] if v not in pod(off)["volumes"]]
    assert volume["projected"]["sources"] == [
        {
            "serviceAccountToken": {
                "audience": "session-mesh-service",
                "expirationSeconds": 3600,
                "path": "mesh-token",
            }
        }
    ]
    assert {
        "name": volume["name"],
        "mountPath": "/run/mesh-meter",
        "readOnly": True,
    } in pod(on)["containers"][0]["volumeMounts"]
    assert [r for r in egress(on) if r not in egress(off)] == [
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "session-mesh",
                        "app.kubernetes.io/name": "session-mesh",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "4000", "protocol": "TCP"}]}],
        }
    ]
    assert (
        _one(on, "ConfigMap", "factory-broker")["data"]
        == _one(off, "ConfigMap", "factory-broker")["data"]
    )


def test_broker_mesh_meter_needs_the_grants() -> None:
    with pytest.raises(Exception, match="requires broker.v2Grants.enabled"):
        _render("broker.meshMeter.enabled=true", "broker.v2Grants.enabled=false")


def test_v2_no_full_cluster_domain_suffix_in_any_v2_manifest() -> None:
    docs = _render("v2.enabled=true", "broker.v2Grants.enabled=true")
    runner_configmaps = {f"{r}-config" for r in _V2_RUNNERS}
    for doc in docs:
        name = doc["metadata"]["name"]
        if name not in _V2_NAMES:
            continue
        if doc["kind"] == "ConfigMap" and name in runner_configmaps:
            cfg = yaml.safe_load(doc["data"]["config.yaml"])
            # Pod-to-pod URLs MUST stay short .svc names without clusterDomain.
            for key in (
                "temporalAddress",
                "temporalServerName",
                "artifactsUrl",
                "ateEndpoint",
                "ateServerName",
                "otlpEndpoint",
            ):
                if key in cfg:
                    assert _FORBIDDEN_CLUSTER_SUFFIX not in str(cfg[key]), (
                        f"{name} pod-to-pod field {key}={cfg[key]!r} must not include {_FORBIDDEN_CLUSTER_SUFFIX}"
                    )
            # Substrate actor-facing egress hosts MUST be FQDN with clusterDomain.
            assert cfg["artifactsActorHost"].endswith(_FORBIDDEN_CLUSTER_SUFFIX)
            assert (
                cfg["brokerActorHost"]
                == f"factory-broker.factory{_FORBIDDEN_CLUSTER_SUFFIX}"
            )
            # No other field in runner config.yaml may contain the suffix.
            scrubbed = {
                k: v
                for k, v in cfg.items()
                if k
                not in {
                    "artifactsActorHost",
                    "brokerActorHost",
                    "sessionMeshActorHost",
                    "remoteExecActorHost",
                    "factoryRunActorHost",
                    "factoryObserveActorHost",
                }
            }
            assert _FORBIDDEN_CLUSTER_SUFFIX not in yaml.safe_dump(scrubbed), (
                f"{name} contains {_FORBIDDEN_CLUSTER_SUFFIX} outside actor egress hosts"
            )
            continue
        assert _FORBIDDEN_CLUSTER_SUFFIX not in yaml.safe_dump(doc), (
            f"{doc['kind']}/{name} contains {_FORBIDDEN_CLUSTER_SUFFIX}"
        )

    # Verify actor egress hosts honor custom clusterDomain (never hardcoded).
    custom_docs = _render("v2.enabled=true", "clusterDomain=homelab.local")
    author_cfg = yaml.safe_load(
        _one(custom_docs, "ConfigMap", "author-runner-config")["data"]["config.yaml"]
    )
    assert (
        author_cfg["artifactsActorHost"]
        == "factory-artifacts.factory.svc.homelab.local"
    )
    assert author_cfg["brokerActorHost"] == "factory-broker.factory.svc.homelab.local"
    assert author_cfg["artifactsUrl"] == "http://factory-artifacts.factory.svc:8080"
    assert author_cfg["temporalAddress"] == "temporal-server.factory.svc:7233"


def test_v2_requires_broker_enabled() -> None:
    res = subprocess.run(
        [
            _HELM,
            "template",
            "factory",
            str(_CHART),
            "-n",
            "factory",
            "--set",
            "v2.enabled=true",
            "--set",
            "broker.enabled=false",
        ],
        capture_output=True,
        text=True,
        check=False,
    )
    assert res.returncode != 0
    assert "v2.enabled requires broker.enabled" in res.stderr


def test_v2_digest_pinning() -> None:
    d_temporal = "sha256:" + "1" * 64
    d_artifacts = "sha256:" + "2" * 64
    d_worker = "sha256:" + "3" * 64
    d_attester = "sha256:" + "4" * 64
    docs = _render(
        "v2.enabled=true",
        f"v2.temporal.image.digest={d_temporal}",
        f"v2.artifacts.image.digest={d_artifacts}",
        f"v2.worker.image.digest={d_worker}",
        f"v2.ciAttester.image.digest={d_attester}",
    )
    attester = _one(docs, "StatefulSet", "factory-ci-attester")["spec"]["template"]
    assert attester["spec"]["containers"][0]["image"].endswith(f"@{d_attester}")
    temporal = _one(docs, "Deployment", "temporal-server")["spec"]["template"]["spec"]
    assert temporal["initContainers"][0]["image"].endswith(f"@{d_temporal}")
    assert temporal["containers"][0]["image"].endswith(f"@{d_temporal}")

    artifacts = _one(docs, "Deployment", "factory-artifacts")["spec"]["template"][
        "spec"
    ]
    assert artifacts["initContainers"][0]["image"].endswith(f"@{d_artifacts}")
    assert artifacts["containers"][0]["image"].endswith(f"@{d_artifacts}")

    artifacts_intsec = _one(docs, "Deployment", "factory-artifacts-intsec")["spec"][
        "template"
    ]["spec"]
    assert artifacts_intsec["containers"][0]["image"].endswith(f"@{d_artifacts}")

    for role in _V2_ROLES:
        w = _one(docs, "Deployment", role)["spec"]["template"]["spec"]
        assert w["containers"][0]["image"].endswith(f"@{d_worker}")


def test_v2_github_receiver_temporal_bridge() -> None:
    base = (
        "githubReceiver.enabled=true",
        "githubReceiver.webhookItem=example",
        "githubReceiver.repositoryIds[0]=123",
    )

    off_docs = _render("v2.enabled=false", *base)
    assert not any(
        d["kind"] == "ServiceAccount"
        and d["metadata"]["name"] == "factory-github-receiver"
        for d in off_docs
    )
    off_pod = _one(off_docs, "Deployment", "factory-github-receiver")["spec"][
        "template"
    ]["spec"]
    assert "serviceAccountName" not in off_pod
    assert off_pod["automountServiceAccountToken"] is False
    off_envs = {e["name"] for e in off_pod["containers"][0]["env"]}
    assert not any(n.startswith("TEMPORAL_") for n in off_envs)
    assert {v["name"] for v in off_pod["volumes"]} == {"webhook"}
    assert [m["mountPath"] for m in off_pod["containers"][0]["volumeMounts"]] == [
        "/etc/factory-github-webhook"
    ]
    off_cnp = _one(off_docs, "CiliumNetworkPolicy", "factory-github-receiver")
    assert len(off_cnp["spec"]["egress"]) == 1

    on_docs = _render("v2.enabled=true", *base)
    sa = _one(on_docs, "ServiceAccount", "factory-github-receiver")
    assert sa["metadata"]["namespace"] == "factory"
    assert sa["automountServiceAccountToken"] is False

    on_deploy = _one(on_docs, "Deployment", "factory-github-receiver")
    assert _FORBIDDEN_CLUSTER_SUFFIX not in yaml.safe_dump(on_deploy)
    on_pod = on_deploy["spec"]["template"]["spec"]
    assert on_pod["serviceAccountName"] == "factory-github-receiver"
    assert on_pod["automountServiceAccountToken"] is False

    vols = {v["name"]: v for v in on_pod["volumes"]}
    (pi_src,) = vols["podidentity"]["projected"]["sources"]
    assert (
        pi_src["podCertificate"]["signerName"] == "podidentity.podcert.ate.dev/identity"
    )
    assert pi_src["podCertificate"]["keyType"] == "ECDSAP384"
    assert pi_src["podCertificate"]["credentialBundlePath"] == "credential-bundle.pem"
    (sd_src,) = vols["servicedns"]["projected"]["sources"]
    assert (
        sd_src["clusterTrustBundle"]["signerName"]
        == "servicedns.podcert.ate.dev/identity"
    )
    assert sd_src["clusterTrustBundle"]["path"] == "trust-bundle.pem"

    mounts = {
        m["name"]: m["mountPath"] for m in on_pod["containers"][0]["volumeMounts"]
    }
    assert mounts["podidentity"] == "/run/podidentity.podcert.ate.dev"
    assert mounts["servicedns"] == "/run/servicedns.podcert.ate.dev"

    envs = {e["name"]: e.get("value") for e in on_pod["containers"][0]["env"]}
    assert envs["TEMPORAL_ADDRESS"] == "temporal-server.factory.svc:7233"
    assert envs["TEMPORAL_NAMESPACE"] == "factory"
    assert envs["TEMPORAL_SERVER_NAME"] == "temporal-server.factory.svc"
    assert (
        envs["TEMPORAL_TLS_CERT"]
        == "/run/podidentity.podcert.ate.dev/credential-bundle.pem"
    )
    assert envs["TEMPORAL_TLS_CA"] == "/run/servicedns.podcert.ate.dev/trust-bundle.pem"
    assert envs["TEMPORAL_REVIEW_TASK_QUEUE"] == "reviewer-runner"

    on_cnp = _one(on_docs, "CiliumNetworkPolicy", "factory-github-receiver")
    temporal_egress = [
        r
        for r in on_cnp["spec"]["egress"]
        if any(
            ep.get("matchLabels", {}).get("app.kubernetes.io/name") == "temporal-server"
            for ep in r.get("toEndpoints", [])
        )
    ]
    assert temporal_egress == [
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "factory",
                        "app.kubernetes.io/name": "temporal-server",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "7233", "protocol": "TCP"}]}],
        }
    ]


def test_v2_review_apply_shadow_config_and_egress() -> None:
    docs = _render("v2.enabled=true", "v2.review.modelChecks=false")
    cm = _one(docs, "ConfigMap", "review-apply-config")
    raw_cfg = cm["data"]["config.yaml"]
    assert _FORBIDDEN_CLUSTER_SUFFIX not in raw_cfg
    cfg = yaml.safe_load(raw_cfg)

    assert (
        cfg["reviewBrokerUrl"]
        == "http://factory-review-broker.factory-review-broker.svc:8081"
    )
    assert cfg["reviewBrokerTokenFile"] == "/var/run/review-broker/token"
    assert cfg["brokerUrl"] == "http://factory-broker.factory.svc:8081"
    assert cfg["brokerTokenFile"] == "/var/run/broker/token"
    assert cfg["githubApiBaseUrl"] == "https://api.github.com"
    assert cfg["reviewShadowMode"] is False
    chart_defaults = yaml.safe_load((_CHART / "values.yaml").read_text())
    assert chart_defaults["v2"]["review"]["shadowMode"] is True
    # HOME-2778 stage 2: deploy/values.yaml turns on quota pause while the chart default stays false.
    assert chart_defaults["v2"]["review"]["quotaPauseEnabled"] is False
    assert cfg["reviewQuotaPauseEnabled"] is True
    off = _render("v2.enabled=true", "v2.review.quotaPauseEnabled=false")
    off_cfg = _one(off, "ConfigMap", "review-apply-config")["data"]["config.yaml"]
    assert yaml.safe_load(off_cfg)["reviewQuotaPauseEnabled"] is False
    assert chart_defaults["v2"]["review"]["fullCheckout"] is False
    assert cfg["reviewFullCheckout"] is True
    off = _render("v2.enabled=true", "v2.review.fullCheckout=false")
    off_cfg = _one(off, "ConfigMap", "review-apply-config")["data"]["config.yaml"]
    assert yaml.safe_load(off_cfg)["reviewFullCheckout"] is False
    assert chart_defaults["v2"]["review"]["residentEnabled"] is False
    assert cfg["reviewResidentEnabled"] is True
    assert cfg["reviewResidentPool"] == "reviewer-v2-systrap"
    assert cfg["reviewResidentTemplate"] == "reviewer-v2-systrap-claude-r4"
    off_res = _render("v2.enabled=true", "v2.review.residentEnabled=false")
    off_res_cfg = _one(off_res, "ConfigMap", "review-apply-config")["data"][
        "config.yaml"
    ]
    assert yaml.safe_load(off_res_cfg)["reviewResidentEnabled"] is False
    # RFC 5 slice 3b: on in deploy/values.yaml, together with the attester.
    assert chart_defaults["v2"]["review"]["candidateCIEnabled"] is False
    assert cfg["reviewCandidateCIEnabled"] is True
    off = _render("v2.enabled=true", "v2.review.candidateCIEnabled=false")
    off_cfg = _one(off, "ConfigMap", "review-apply-config")["data"]["config.yaml"]
    assert yaml.safe_load(off_cfg)["reviewCandidateCIEnabled"] is False
    assert cfg["reviewCheckName"] == "factory review"
    assert cfg["reviewerTemplate"] == "reviewer-v2-systrap-claude-r4"
    assert cfg["reviewerAtespace"] == "factory-r-homelab-review"
    assert cfg["reviewerPool"] == "reviewer-v2-systrap"
    assert cfg["reviewerModel"] == "claude-sonnet-5-6"
    assert cfg["reviewerCli"] == "claude"
    assert cfg["semgrepCheckName"] == "semgrep-cloud-platform/scan"
    assert cfg["semgrepAppId"] == 0
    assert chart_defaults["v2"]["review"]["authorApproved"] is False
    assert cfg["authorApproved"] is False
    on_aa = _render("v2.enabled=true", "v2.review.authorApproved=true")
    on_aa_cfg = _one(on_aa, "ConfigMap", "review-apply-config")["data"]["config.yaml"]
    assert yaml.safe_load(on_aa_cfg)["authorApproved"] is True
    assert cfg["humanApprovers"] == ["jomcgi"]
    assert cfg["humanGatePaths"] == []
    assert cfg["humanGateLabels"] == ["human", "needs-human", "hold"]
    assert cfg["trustedCommenters"] == ["jomcgi"]
    assert cfg["requiredChecks"] == ["pr-checks"]
    assert "modelVerifierUrl" not in cfg

    deploy = _one(docs, "Deployment", "review-apply")
    pod = deploy["spec"]["template"]["spec"]
    assert [c["name"] for c in pod["containers"]] == ["worker"]
    mounts = {m["name"]: m for m in pod["containers"][0]["volumeMounts"]}
    assert mounts["review-broker-token"] == {
        "name": "review-broker-token",
        "mountPath": "/var/run/review-broker",
        "readOnly": True,
    }
    vols = {v["name"]: v for v in pod["volumes"]}
    assert "model-work" not in vols
    # The root is read-only, and git builds the bundles for the reviewer in /tmp.
    assert pod["containers"][0]["securityContext"]["readOnlyRootFilesystem"] is True
    assert mounts["review-tmp"] == {"name": "review-tmp", "mountPath": "/tmp"}
    assert vols["review-tmp"] == {
        "name": "review-tmp",
        "emptyDir": {"sizeLimit": "2Gi"},
    }
    assert vols["review-broker-token"] == {
        "name": "review-broker-token",
        "projected": {
            "sources": [
                {
                    "serviceAccountToken": {
                        "audience": "factory-review-broker",
                        "expirationSeconds": 3600,
                        "path": "token",
                    }
                }
            ]
        },
    }

    cnp = _one(docs, "CiliumNetworkPolicy", "review-apply")
    fqdn_rules = [r for r in cnp["spec"]["egress"] if "toFQDNs" in r]
    assert fqdn_rules == [
        {
            "toFQDNs": [
                {"matchName": "api.github.com"},
                {"matchName": "github.com"},
            ],
            "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}],
        }
    ]

    semgrep_docs = _render("v2.enabled=true", "v2.review.semgrepAppId=12345")
    semgrep_cfg = yaml.safe_load(
        _one(semgrep_docs, "ConfigMap", "review-apply-config")["data"]["config.yaml"]
    )
    assert semgrep_cfg["semgrepAppId"] == 12345
    semgrep_cnp = _one(semgrep_docs, "CiliumNetworkPolicy", "review-apply")
    semgrep_fqdn_rules = [r for r in semgrep_cnp["spec"]["egress"] if "toFQDNs" in r]
    assert semgrep_fqdn_rules == [
        {
            "toFQDNs": [
                {"matchName": "api.github.com"},
                {"matchName": "github.com"},
                {"matchName": "semgrep.dev"},
            ],
            "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}],
        }
    ]


def test_v2_review_apply_tracker_access() -> None:
    docs = _render("v2.enabled=true")
    cfg = yaml.safe_load(
        _one(docs, "ConfigMap", "review-apply-config")["data"]["config.yaml"]
    )
    assert cfg["itsaplanUrl"] == "http://factory-itsaplan-api.factory.svc:3000"
    assert cfg["itsaplanKeyFile"] == "/var/run/secrets/itsaplan/apiKey"

    secret_name = "factory-itsaplan-agent-factory-reviewer"
    secret = _one(docs, "Secret", secret_name)
    assert "substrate.ate.dev/injectable" not in secret["metadata"]["labels"]
    pod = _one(docs, "Deployment", "review-apply")["spec"]["template"]["spec"]
    worker = next(c for c in pod["containers"] if c["name"] == "worker")
    assert {
        "name": "itsaplan-key",
        "mountPath": "/var/run/secrets/itsaplan",
        "readOnly": True,
    } in worker["volumeMounts"]
    assert [v for v in pod["volumes"] if "secret" in v] == [
        {
            "name": "itsaplan-key",
            "secret": {
                "secretName": secret_name,
                "optional": True,
                "items": [{"key": "apiKey", "path": "apiKey"}],
            },
        }
    ]

    policy = _one(docs, "CiliumNetworkPolicy", "review-apply")["spec"]
    assert {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "factory",
                    "app.kubernetes.io/name": "factory-itsaplan",
                    "app.kubernetes.io/instance": "factory",
                    "app.kubernetes.io/component": "api",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "3000", "protocol": "TCP"}]}],
    } in policy["egress"]


def test_v2_review_apply_without_tracker() -> None:
    docs = _render("v2.enabled=true", "itsaplan.enabled=false")
    config = _one(docs, "ConfigMap", "review-apply-config")
    assert "itsaplan" not in config["data"]["config.yaml"]
    pod = _one(docs, "Deployment", "review-apply")["spec"]["template"]["spec"]
    assert "itsaplan" not in str(pod)
    policy = _one(docs, "CiliumNetworkPolicy", "review-apply")
    assert "factory-itsaplan" not in str(policy["spec"]["egress"])


def test_v2_review_apply_model_verifier_sidecar() -> None:
    digest = "sha256:" + "a" * 64
    image = f"ghcr.io/jomcgi/homelab/projects/factory/harness/model@{digest}"
    docs = _render(
        "v2.enabled=true",
        "v2.review.modelChecks=true",
        f"v2.review.modelVerifierImage={image}",
    )

    cfg = yaml.safe_load(
        _one(docs, "ConfigMap", "review-apply-config")["data"]["config.yaml"]
    )
    assert cfg["modelVerifierUrl"] == "http://127.0.0.1:8085"

    pod = _one(docs, "Deployment", "review-apply")["spec"]["template"]["spec"]
    containers = {c["name"]: c for c in pod["containers"]}
    assert set(containers) == {"worker", "model-verifier"}
    mv = containers["model-verifier"]
    assert mv["image"] == image
    assert mv["command"] == ["/usr/local/bin/model-server"]
    assert mv["args"] == ["8085"]
    assert mv["securityContext"] == {
        "allowPrivilegeEscalation": False,
        "readOnlyRootFilesystem": True,
        "capabilities": {"drop": ["ALL"]},
    }
    assert mv["volumeMounts"] == [{"name": "model-work", "mountPath": "/tmp"}]
    vols = {v["name"]: v for v in pod["volumes"]}
    assert vols["model-work"] == {
        "name": "model-work",
        "emptyDir": {"sizeLimit": "64Mi"},
    }

    # Fails closed when modelChecks is true and no verifier image is configured.
    res = subprocess.run(
        [
            _HELM,
            "template",
            "factory",
            str(_CHART),
            "-n",
            "factory",
            "-f",
            str(_DEPLOY),
            "--set",
            "v2.enabled=true",
            "--set",
            "v2.review.modelChecks=true",
            "--set",
            "v2.review.modelVerifierImage=",
        ],
        capture_output=True,
        text=True,
        check=False,
    )
    assert res.returncode != 0
    assert "v2.review.modelChecks requires" in res.stderr


def test_v2_review_broker_renders_only_when_v2_enabled() -> None:
    common_off = ("factoryRun.enabled=false", "v2.factoryRun.enabled=false")

    on_docs = _render("v2.enabled=true", *common_off)
    assert _one(on_docs, "Namespace", "factory-review-broker")
    assert _one(on_docs, "Deployment", "factory-review-broker")
    rb_cfg = yaml.safe_load(
        _one(on_docs, "ConfigMap", "factory-review-broker")["data"]["config.yaml"]
    )
    assert rb_cfg["tokenReview"]["audience"] == "factory-review-broker"
    assert rb_cfg["tokenReview"]["reviewerSubjects"] == [
        "system:serviceaccount:factory:review-apply"
    ]

    rb_cnp = _one(on_docs, "CiliumNetworkPolicy", "factory-review-broker")
    assert rb_cnp["spec"]["ingress"] == [
        {
            "fromEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "factory",
                        "app.kubernetes.io/name": "factory-v2-worker",
                        "factory.jomcgi.dev/v2-role": "review-apply",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "8081", "protocol": "TCP"}]}],
        }
    ]

    tr_crb = _one(on_docs, "ClusterRoleBinding", "factory-broker-tokenreview")
    assert {
        "kind": "ServiceAccount",
        "name": "factory-review-broker",
        "namespace": "factory-review-broker",
    } in tr_crb["subjects"]

    ra_cnp = _one(on_docs, "CiliumNetworkPolicy", "review-apply")
    assert any(
        ep.get("matchLabels", {}).get("k8s:io.kubernetes.pod.namespace")
        == "factory-review-broker"
        for r in ra_cnp["spec"]["egress"]
        for ep in r.get("toEndpoints", [])
    )

    off_docs = _render("v2.enabled=false", *common_off)
    assert not any(d["metadata"]["name"] == "factory-review-broker" for d in off_docs)
    off_tr_crb = _one(off_docs, "ClusterRoleBinding", "factory-broker-tokenreview")
    assert all(s["name"] != "factory-review-broker" for s in off_tr_crb["subjects"])


def test_v2_review_live_cutover_renders_zero_v1_or_kagent_resources() -> None:
    docs = _render(
        "v2.enabled=true",
        "v2.review.shadowMode=false",
    )

    # Zero v1 workloads or kagent resources render anywhere.
    assert not any(
        d["kind"] == "Deployment"
        and d["metadata"]["name"]
        in {
            "factory-reviewer",
            "factory-reviewer-runbook",
            "factory-connector",
            "factory-reaper",
            "factory-discord-bridge",
        }
        for d in docs
    )
    assert not any("kagent.dev" in d.get("apiVersion", "") for d in docs)
    assert not any(d["kind"] == "Agent" for d in docs)

    # v2 review workloads and factory-review-broker stay rendered and live.
    assert _one(docs, "Deployment", "factory-review-broker")
    assert _one(docs, "Deployment", "reviewer-runner")
    assert _one(docs, "Deployment", "review-apply")
    ra_cfg = yaml.safe_load(
        _one(docs, "ConfigMap", "review-apply-config")["data"]["config.yaml"]
    )
    assert ra_cfg["reviewShadowMode"] is False

    # factory-review-broker authorizes review-apply and binds the review namespace.
    rb_cfg = yaml.safe_load(
        _one(docs, "ConfigMap", "factory-review-broker")["data"]["config.yaml"]
    )
    assert rb_cfg["tokenReview"]["audience"] == "factory-review-broker"
    assert rb_cfg["tokenReview"]["reviewerSubjects"] == [
        "system:serviceaccount:factory:review-apply"
    ]
    assert rb_cfg["githubReview"]["installationIdFile"] == (
        "/etc/factory-review-github-app/installation-id"
    )
    assert rb_cfg["githubReview"]["privateKeyFile"] == (
        "/etc/factory-review-github-app/private-key"
    )
    assert [b["namespace"] for b in rb_cfg["reviewBindings"]] == [
        "factory-r-homelab-review"
    ]

    rb_cnp = _one(docs, "CiliumNetworkPolicy", "factory-review-broker")
    assert rb_cnp["spec"]["ingress"] == [
        {
            "fromEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "factory",
                        "app.kubernetes.io/name": "factory-v2-worker",
                        "factory.jomcgi.dev/v2-role": "review-apply",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "8081", "protocol": "TCP"}]}],
        }
    ]
    assert rb_cnp["spec"]["egress"] == [
        {
            "toEntities": ["kube-apiserver"],
            "toPorts": [{"ports": [{"port": "6443", "protocol": "TCP"}]}],
        },
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "kube-system",
                        "k8s:k8s-app": "kube-dns",
                    }
                }
            ],
            "toPorts": [
                {
                    "ports": [{"port": "53", "protocol": "ANY"}],
                    "rules": {"dns": [{"matchName": "api.github.com"}]},
                }
            ],
        },
        {
            "toFQDNs": [{"matchName": "api.github.com"}],
            "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}],
        },
    ]

    # factory-broker preserves TokenReview for factory-review-broker, review-apply subject,
    # and allowedAtespaces for v2 reviewer, planner, and memory-audit.
    broker_cfg = yaml.safe_load(
        _one(docs, "ConfigMap", "factory-broker")["data"]["config.yaml"]
    )
    assert broker_cfg["tokenReview"]["reviewerSubjects"] == [
        "system:serviceaccount:factory:review-apply"
    ]
    allowed_atespaces = set(broker_cfg["actorJwt"]["allowedAtespaces"])
    assert {
        "factory-r-homelab-review",
        "factory-r-homelab-planner",
        "factory-memory-audit",
    } <= allowed_atespaces

    tr_crb = _one(docs, "ClusterRoleBinding", "factory-broker-tokenreview")
    assert {
        "kind": "ServiceAccount",
        "name": "factory-review-broker",
        "namespace": "factory-review-broker",
    } in tr_crb["subjects"]

    # Both brokers serve tokens on demand. Neither needs a RoleBinding
    # in a repository namespace. Only the author broker updates a grant.
    for kind in ("RoleBinding", "Role"):
        assert [
            d["metadata"]["namespace"]
            for d in docs
            if d["kind"] == kind and d["metadata"]["name"] == "factory-broker"
        ] == ["factory"]
    assert not any(
        subject.get("name") == "factory-review-broker"
        for doc in docs
        if doc["kind"] == "RoleBinding"
        for subject in doc["subjects"]
    )

    # review-apply retains egress to factory-review-broker and factory-broker.
    ra_cnp = _one(docs, "CiliumNetworkPolicy", "review-apply")
    assert any(
        ep.get("matchLabels", {}).get("k8s:io.kubernetes.pod.namespace")
        == "factory-review-broker"
        for r in ra_cnp["spec"]["egress"]
        for ep in r.get("toEndpoints", [])
    )


def test_only_author_apply_can_move_work_item_budget() -> None:
    for enabled in (False, True):
        docs = _render(f"v2.brokerMeter.enabled={str(enabled).lower()}")
        for role in _V2_ROLES:
            pod = _one(docs, "Deployment", role)["spec"]["template"]["spec"]
            worker = pod["containers"][0]
            env = {
                e["name"]: e["value"]
                for e in worker.get("env", [])
                if e["name"].startswith("BROKER_METER_")
            }
            volumes = [v for v in pod["volumes"] if v["name"] == "broker-meter"]
            mounts = [m for m in worker["volumeMounts"] if m["name"] == "broker-meter"]
            rules = [
                rule
                for rule in _one(docs, "CiliumNetworkPolicy", role)["spec"]["egress"]
                if any(
                    ep["matchLabels"].get("app.kubernetes.io/name") == "broker-meter"
                    for ep in rule.get("toEndpoints", [])
                )
            ]
            if not enabled or role != "author-apply":
                assert not (env or volumes or mounts or rules)
                continue
            assert env == {
                "BROKER_METER_ENDPOINT": "broker-meter.session-mesh.svc:50052",
                "BROKER_METER_TOKEN_FILE": "/var/run/broker-meter/token",
                "BROKER_METER_CA_FILE": "/var/run/broker-meter/ca.crt",
            }
            assert mounts == [
                {
                    "name": "broker-meter",
                    "mountPath": "/var/run/broker-meter",
                    "readOnly": True,
                }
            ]
            assert volumes[0]["projected"]["sources"] == [
                {
                    "serviceAccountToken": {
                        "audience": "session-mesh-meter",
                        "expirationSeconds": 3600,
                        "path": "token",
                    }
                },
                {
                    "clusterTrustBundle": {
                        "name": "session-mesh-bridge-ca",
                        "path": "ca.crt",
                    }
                },
            ]
            assert rules == [
                {
                    "toEndpoints": [
                        {
                            "matchLabels": {
                                "k8s:io.kubernetes.pod.namespace": "session-mesh",
                                "app.kubernetes.io/name": "broker-meter",
                            }
                        }
                    ],
                    "toPorts": [{"ports": [{"port": "50052", "protocol": "TCP"}]}],
                }
            ]


def test_v2_author_apply_config_mounts_and_egress() -> None:
    docs = _render("v2.enabled=true")

    cm = _one(docs, "ConfigMap", "author-apply-config")
    raw_cfg = cm["data"]["config.yaml"]
    assert _FORBIDDEN_CLUSTER_SUFFIX not in raw_cfg
    cfg = yaml.safe_load(raw_cfg)
    assert (
        cfg["pushGuardUrl"]
        == "https://factory-push-guard.factory-r-homelab.svc/jomcgi-org/homelab.git"
    )
    assert (
        cfg["pushGuardTlsCert"]
        == "/run/podidentity.podcert.ate.dev/credential-bundle.pem"
    )
    assert (
        cfg["pushGuardTlsKey"]
        == "/run/podidentity.podcert.ate.dev/credential-bundle.pem"
    )
    assert cfg["pushGuardTlsCa"] == "/run/servicedns.podcert.ate.dev/trust-bundle.pem"
    assert cfg["brokerUrl"] == "http://factory-broker.factory.svc:8081"
    assert cfg["brokerTokenFile"] == "/var/run/broker/token"
    assert cfg["githubApiBaseUrl"] == "https://api.github.com"
    assert cfg["itsaplanUrl"] == "http://factory-itsaplan-api.factory.svc:3000"
    assert cfg["itsaplanKeyFile"] == "/var/run/secrets/itsaplan/apiKey"

    deploy = _one(docs, "Deployment", "author-apply")
    pod = deploy["spec"]["template"]["spec"]
    mounts = {m["name"]: m for m in pod["containers"][0]["volumeMounts"]}
    assert mounts["podidentity"]["mountPath"] == "/run/podidentity.podcert.ate.dev"
    assert mounts["servicedns"]["mountPath"] == "/run/servicedns.podcert.ate.dev"
    assert mounts["broker-token"]["mountPath"] == "/var/run/broker"
    assert mounts["itsaplan-key"] == {
        "name": "itsaplan-key",
        "mountPath": "/var/run/secrets/itsaplan",
        "readOnly": True,
    }
    vols = {v["name"]: v for v in pod["volumes"]}
    assert vols["itsaplan-key"]["secret"] == {
        "secretName": "factory-itsaplan-agent-factory-coordinator",
        "optional": True,
        "items": [{"key": "apiKey", "path": "apiKey"}],
    }

    cnp = _one(docs, "CiliumNetworkPolicy", "author-apply")
    endpoint_targets = {
        (
            ep["matchLabels"].get("k8s:io.kubernetes.pod.namespace"),
            ep["matchLabels"].get("app.kubernetes.io/name"),
            tuple(p["port"] for tp in r["toPorts"] for p in tp["ports"]),
        )
        for r in cnp["spec"]["egress"]
        for ep in r.get("toEndpoints", [])
    }
    assert ("factory", "temporal-server", ("7233",)) in endpoint_targets
    assert ("factory", "factory-artifacts", ("8080",)) in endpoint_targets
    assert ("factory", "factory-broker", ("8081",)) in endpoint_targets
    assert ("factory", "factory-itsaplan", ("3000",)) in endpoint_targets
    assert ("factory-r-homelab", "factory-push-guard", ("8443",)) in endpoint_targets

    fqdn_rules = [r for r in cnp["spec"]["egress"] if "toFQDNs" in r]
    assert fqdn_rules == [
        {
            "toFQDNs": [
                {"matchName": "api.github.com"},
                {"matchName": "github.com"},
            ],
            "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}],
        }
    ]


def test_v2_intsec_apply_and_runner_strict_isolation() -> None:
    docs = _render("v2.enabled=true")

    # Runner schedule fields match deploy/values.yaml v2.schedules.paused
    deploy_paused = bool(
        yaml.safe_load(_DEPLOY.read_text())["v2"]["schedules"]["paused"]
    )
    ar_cfg = yaml.safe_load(
        _one(docs, "ConfigMap", "author-runner-config")["data"]["config.yaml"]
    )
    assert ar_cfg["reconcileSchedules"] is True
    assert ar_cfg["schedulesPaused"] is deploy_paused

    ir_cfg = yaml.safe_load(
        _one(docs, "ConfigMap", "intsec-runner-config")["data"]["config.yaml"]
    )
    assert ir_cfg["namespace"] == "factory-intsec"
    assert ir_cfg["reconcileSchedules"] is True
    assert ir_cfg["schedulesPaused"] is deploy_paused
    assert ir_cfg["intsecBundleBucket"] == "factory-intsec-bundles"

    # intsec-apply config and dual itsaplan key mounts
    ia_cm = _one(docs, "ConfigMap", "intsec-apply-config")
    assert _FORBIDDEN_CLUSTER_SUFFIX not in ia_cm["data"]["config.yaml"]
    ia_cfg = yaml.safe_load(ia_cm["data"]["config.yaml"])
    assert ia_cfg["namespace"] == "factory-intsec"
    assert ia_cfg["intsecBundleBucket"] == "factory-intsec-bundles"
    assert ia_cfg["intsecProject"] == "INTSEC"
    assert ia_cfg["homeFixProject"] == "HOME"
    assert ia_cfg["intsecAgentKey"] == "homelab-intsec"
    assert ia_cfg["homeFixAgentKey"] == "homelab-intsec-fix"
    assert ia_cfg["itsaplanUrl"] == "http://factory-itsaplan-api.factory.svc:3000"
    assert ia_cfg["intsecItsaplanKeyFile"] == "/var/run/secrets/itsaplan/apiKey"
    assert ia_cfg["homeFixItsaplanKeyFile"] == "/var/run/secrets/itsaplan-fix/apiKey"
    assert "brokerUrl" not in ia_cfg
    assert "pushGuardUrl" not in ia_cfg

    ia_pod = _one(docs, "Deployment", "intsec-apply")["spec"]["template"]["spec"]
    ia_mounts = {
        m["name"]: m["mountPath"] for m in ia_pod["containers"][0]["volumeMounts"]
    }
    assert ia_mounts["itsaplan-key"] == "/var/run/secrets/itsaplan"
    assert ia_mounts["itsaplan-fix-key"] == "/var/run/secrets/itsaplan-fix"
    assert "broker-token" not in ia_mounts
    ia_vols = {v["name"]: v for v in ia_pod["volumes"]}
    assert (
        ia_vols["itsaplan-key"]["secret"]["secretName"]
        == "factory-itsaplan-agent-homelab-intsec"
    )
    assert (
        ia_vols["itsaplan-fix-key"]["secret"]["secretName"]
        == "factory-itsaplan-agent-homelab-intsec-fix"
    )

    # intsec-apply egress MUST ONLY reach temporal-server:7233,
    # factory-artifacts-intsec:8080, and factory-itsaplan-api:3000.
    ia_cnp = _one(docs, "CiliumNetworkPolicy", "intsec-apply")
    assert not any("toFQDNs" in r for r in ia_cnp["spec"]["egress"])
    egress_dump = yaml.safe_dump(ia_cnp)
    for forbidden in (
        "api.github.com",
        "factory-broker",
        "factory-push-guard",
        "otel-collector",
    ):
        assert forbidden not in egress_dump
    endpoint_targets = {
        (
            ep["matchLabels"].get("k8s:io.kubernetes.pod.namespace"),
            ep["matchLabels"].get("app.kubernetes.io/name"),
            tuple(p["port"] for tp in r["toPorts"] for p in tp["ports"]),
        )
        for r in ia_cnp["spec"]["egress"]
        for ep in r.get("toEndpoints", [])
    }
    assert endpoint_targets == {
        ("factory", "temporal-server", ("7233",)),
        ("factory", "factory-artifacts-intsec", ("8080",)),
        ("factory", "factory-itsaplan", ("3000",)),
    }


def test_v2_push_guard_admits_only_author_apply_mtls_and_ingress() -> None:
    pg_overrides = (
        "pushGuard.enabled=true",
        "pushGuard.image.digest=sha256:" + "a" * 64,
        "pushGuard.indexSHA256=" + "b" * 64,
    )

    on_docs = _render("v2.enabled=true", *pg_overrides)
    on_deploy = _one(on_docs, "Deployment", "factory-push-guard")
    on_receiver = on_deploy["spec"]["template"]["spec"]["containers"][0]
    envs = {e["name"]: e["value"] for e in on_receiver.get("env", [])}
    assert envs["PUSH_GUARD_ALLOWED_SPIFFE_IDS"] == (
        "spiffe://cluster.local/ns/factory/sa/author-apply"
    )
    assert "atenet-egress" not in envs["PUSH_GUARD_ALLOWED_SPIFFE_IDS"]
    on_cnp = _one(on_docs, "CiliumNetworkPolicy", "factory-push-guard")
    assert on_cnp["spec"]["ingress"] == [
        {
            "fromEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "factory",
                        "app.kubernetes.io/name": "factory-v2-worker",
                        "factory.jomcgi.dev/v2-role": "author-apply",
                    }
                },
            ],
            "toPorts": [{"ports": [{"port": "8443", "protocol": "TCP"}]}],
        }
    ]


def test_v2_subscription_quota_guardrails_wired_in_deploy_values() -> None:
    docs = _render("v2.enabled=true")
    aa_cfg = yaml.safe_load(
        _one(docs, "ConfigMap", "author-apply-config")["data"]["config.yaml"]
    )
    assert aa_cfg["codexScheduledMaxUsedPercent"] == 60
    assert aa_cfg["codexCoderMaxUsedPercent"] == 90
    assert aa_cfg["claudeShedOnWarning"] is True

    broker_cfg = yaml.safe_load(
        _one(docs, "ConfigMap", "factory-broker")["data"]["config.yaml"]
    )
    assert broker_cfg["claude"]["shedOnWarningAtespaces"] == [
        "factory-r-homelab-review",
        "factory-r-homelab-replay-evaluator",
        "factory-intsec",
    ]


# invariant: HOME-2829-1
def test_only_the_replay_evaluator_reaches_the_broker() -> None:
    offline, replay = (
        "factory-r-homelab-evaluator",
        "factory-r-homelab-replay-evaluator",
    )
    docs = _render("v2.enabled=true", "broker.enabled=true", use_deploy=True)
    broker_cfg = yaml.safe_load(
        _one(docs, "ConfigMap", "factory-broker")["data"]["config.yaml"]
    )
    allowed = broker_cfg["actorJwt"]["allowedAtespaces"]
    assert replay in allowed
    assert offline not in allowed
    for role, cfg in _worker_configs(docs).items():
        for key, atespaces in cfg.items():
            if key.endswith("Atespaces"):
                assert not {offline, replay} & set(atespaces), (role, key)


def test_v2_session_mesh_pilot_wiring_and_intsec_isolation() -> None:
    # Chart default keeps session-mesh off.
    off_docs = _render("v2.enabled=true", "broker.enabled=true", use_deploy=False)
    for role in _V2_ROLES:
        cfg = yaml.safe_load(
            _one(off_docs, "ConfigMap", f"{role}-config")["data"]["config.yaml"]
        )
        assert "sessionMeshActorHost" not in cfg
        assert "sessionMeshAtespaces" not in cfg

    # Homelab deploy enables session-mesh on author-runner and reviewer-runner only.
    docs = _render("v2.enabled=true")
    expected_host = f"session-mesh-session-mesh.session-mesh{_FORBIDDEN_CLUSTER_SUFFIX}"
    expected_spaces = [
        "factory-r-homelab",
        "factory-r-homelab-review",
        "factory-r-homelab-planner",
        "factory-r-homelab-orchestrator",
        "factory-r-homelab-factory-orchestrator",
    ]
    for role in ("author-runner", "reviewer-runner"):
        cfg = yaml.safe_load(
            _one(docs, "ConfigMap", f"{role}-config")["data"]["config.yaml"]
        )
        assert cfg["sessionMeshActorHost"] == expected_host
        assert cfg["sessionMeshAtespaces"] == expected_spaces

    # Homelab deploy enables intsec-runner one-way security-audit write-down
    # scoped strictly to factory-intsec; apply roles never receive sessionMesh.
    intsec_cfg = yaml.safe_load(
        _one(docs, "ConfigMap", "intsec-runner-config")["data"]["config.yaml"]
    )
    assert intsec_cfg["sessionMeshActorHost"] == expected_host
    assert intsec_cfg["sessionMeshAtespaces"] == ["factory-intsec"]

    for role in ("author-apply", "review-apply", "intsec-apply"):
        cfg = yaml.safe_load(
            _one(docs, "ConfigMap", f"{role}-config")["data"]["config.yaml"]
        )
        assert "sessionMeshActorHost" not in cfg
        assert "sessionMeshAtespaces" not in cfg

    # With intsecEnabled=false, intsec-runner receives no sessionMesh config.
    no_intsec_docs = _render("v2.enabled=true", "v2.sessionMesh.intsecEnabled=false")
    no_intsec_cfg = yaml.safe_load(
        _one(no_intsec_docs, "ConfigMap", "intsec-runner-config")["data"]["config.yaml"]
    )
    assert "sessionMeshActorHost" not in no_intsec_cfg
    assert "sessionMeshAtespaces" not in no_intsec_cfg

    # Custom clusterDomain is honored for sessionMeshActorHost.
    custom_docs = _render("v2.enabled=true", "clusterDomain=homelab.local")
    ar_cfg = yaml.safe_load(
        _one(custom_docs, "ConfigMap", "author-runner-config")["data"]["config.yaml"]
    )
    assert (
        ar_cfg["sessionMeshActorHost"]
        == "session-mesh-session-mesh.session-mesh.svc.homelab.local"
    )


def _worker_configs(docs: list[dict[str, Any]]) -> dict[str, dict[str, Any]]:
    return {
        role: yaml.safe_load(
            _one(docs, "ConfigMap", f"{role}-config")["data"]["config.yaml"]
        )
        for role in _V2_ROLES
    }


def test_v2_remote_exec_reaches_only_the_allowed_runners() -> None:
    def remote_exec(cfg: dict[str, Any]) -> dict[str, Any]:
        return {k: v for k, v in cfg.items() if k.startswith("remoteExec")}

    # Chart default keeps the Bazel session server closed.
    off = _render("v2.enabled=true", "broker.enabled=true", use_deploy=False)
    for role, cfg in _worker_configs(off).items():
        assert remote_exec(cfg) == {}, role

    # Homelab deploy enables remoteExec for author-runner and reviewer-runner only;
    # intsec-runner and the apply roles never get it.
    for role, cfg in _worker_configs(_render("v2.enabled=true")).items():
        if role not in ("author-runner", "reviewer-runner"):
            assert remote_exec(cfg) == {}, role
            continue
        assert remote_exec(cfg) == {
            "remoteExecActorHost": "factory-bazel-remote-ate-ci-runner.ate-system"
            + _FORBIDDEN_CLUSTER_SUFFIX,
            "remoteExecPort": 8080,
            "remoteExecAudience": "factory-bazel-remote",
            "remoteExecAtespaces": [
                "factory-r-homelab",
                "factory-r-homelab-review",
                "factory-r-homelab-orchestrator",
                "factory-r-homelab-factory-orchestrator",
            ],
        }, role

    custom = _worker_configs(_render("v2.enabled=true", "clusterDomain=homelab.local"))
    assert (
        custom["author-runner"]["remoteExecActorHost"]
        == "factory-bazel-remote-ate-ci-runner.ate-system.svc.homelab.local"
    )


@pytest.mark.parametrize(
    "atespace",
    [
        "factory-intsec",
        "factory-r-homelab-evaluator",
        "factory-r-homelab-replay-evaluator",
    ],
)
def test_v2_remote_exec_schema_refuses_isolated_atespaces(atespace: str) -> None:
    with pytest.raises(RuntimeError, match="allowedAtespaces"):
        _render(
            "v2.enabled=true",
            "v2.remoteExec.enabled=true",
            f"v2.remoteExec.allowedAtespaces={{{atespace}}}",
        )


@pytest.mark.parametrize("use_deploy", [False, True])
def test_v2_factory_orchestrator_is_on_for_both_author_roles_in_homelab_only(
    use_deploy: bool,
) -> None:
    docs = _render("v2.enabled=true", "broker.enabled=true", use_deploy=use_deploy)
    enabled = {
        role
        for role in _V2_ROLES
        if yaml.safe_load(
            _one(docs, "ConfigMap", f"{role}-config")["data"]["config.yaml"]
        ).get("factoryOrchestratorEnabled")
    }
    # The runner starts the singleton, and author-apply stops itsaplan-reconcile.
    assert enabled == ({"author-runner", "author-apply"} if use_deploy else set())


def test_only_the_apply_roles_query_prometheus():
    docs = _render()
    for role in _V2_ROLES:
        pod = _one(docs, "Deployment", role)["spec"]["template"]["spec"]
        urls = [
            e["value"]
            for e in pod["containers"][0].get("env", [])
            if e["name"] == "PROMETHEUS_URL"
        ]
        rules = [
            rule
            for rule in _one(docs, "CiliumNetworkPolicy", role)["spec"]["egress"]
            if "app.kubernetes.io/name: prometheus" in yaml.safe_dump(rule)
        ]
        if role not in ("author-apply", "review-apply"):
            assert not urls and not rules
            continue
        assert urls == ["http://prometheus.prometheus.svc:9090"]
        assert rules == [
            {
                "toEndpoints": [
                    {
                        "matchLabels": {
                            "k8s:io.kubernetes.pod.namespace": "prometheus",
                            "app.kubernetes.io/name": "prometheus",
                        }
                    }
                ],
                "toPorts": [
                    {
                        "ports": [{"port": "9090", "protocol": "TCP"}],
                        "rules": {
                            "http": [
                                {"method": "GET", "path": "^/api/v1/query([?].*)?$"}
                            ]
                        },
                    }
                ],
            }
        ]


def test_capacity_review_blocks_only_when_enforced():
    for extra, want in (
        ((), "true"),
        (("v2.review.clusterOperatorEnforce=false",), "false"),
    ):
        docs = _render(*extra)
        for role in _V2_ROLES:
            pod = _one(docs, "Deployment", role)["spec"]["template"]["spec"]
            values = [
                e["value"]
                for e in pod["containers"][0].get("env", [])
                if e["name"] == "CLUSTER_OPERATOR_ENFORCE"
            ]
            assert values == ([want] if role == "review-apply" else [])
