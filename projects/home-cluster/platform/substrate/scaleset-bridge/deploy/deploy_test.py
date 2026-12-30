# invariant: PLAT-1
# invariant: PLAT-11
"""Validate the ate-ci-runner ArgoCD Application, values, and 1Password binding."""

from __future__ import annotations

import asyncio
import functools
import importlib.util
import os
import re
import signal
import socket
import subprocess
import sys
import urllib.error
from pathlib import Path

import pytest
import yaml

_HERE = Path(__file__).resolve().parent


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

    paths = [s["path"] for s in app["spec"]["sources"] if "path" in s]
    assert paths == [
        "projects/home-cluster/platform/substrate/scaleset-bridge/deploy/onepassword",
        "projects/home-cluster/platform/substrate/scaleset-bridge/deploy/trigger",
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
    assert values["seedRefresh"]["imageRepo"] == "jomcgi-org/homelab/bazel-seed"
    assert values["seedRefresh"]["goldenTemplatePrefix"] == "bazel-rbe-gs-"
    assert values["seedRefresh"]["registryPullSecret"] == "ghcr-imagepull-secret"
    assert values["seedRefresh"]["warmEnv"] == {
        "BAZEL_WARM_WORKSPACE": "/ws",
        "BAZEL_INSTALL_BASE": "/bazel-install",
        "BAZEL_OUTPUT_USER_ROOT": "/bazel-out",
        "LANG": "C.UTF-8",
        "USER": "root",
    }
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
    # CronJob bazel-weekly-rebase does the rebase. These are safety nets.
    assert values["tagRefresh"]["maxChainDepth"] == 500
    assert values["tagRefresh"]["maxBaseAge"] == "168h"
    # tagRefresh is an ordinary NativeLink client: the workers write the cache.
    assert values["tagRefresh"]["extraEnv"] == values["runners"]["extraEnv"]
    assert values["tagRefresh"]["egress"]["httpRules"] == values["egress"]["httpRules"]
    assert "rbe" not in values["tagRefresh"]
    assert values["tagRefresh"]["coldQueue"] == {
        "enabled": True,
        "maxIdleRunners": 5,
        # The sessions of bazel-remote run in the same atespace.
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


def test_reaper_uses_only_the_scaleset_identity_and_runner_prefix() -> None:
    reaper = _HERE.parent / "reaper"
    app = _values("../reaper/deploy/application.yaml")["spec"]
    scaleset = _values("application.yaml")["spec"]
    assert app["destination"] == scaleset["destination"]
    chart, source = app["sources"]
    assert chart["chart"] == "bazel-runner-reaper"
    assert source == scaleset["sources"][1]
    assert chart["helm"]["valueFiles"] == scaleset["sources"][0]["helm"]["valueFiles"]
    digest = "sha256:" + "a" * 64
    rendered = subprocess.check_output(
        [
            os.environ["HELM_BIN"],
            "template",
            chart["helm"]["releaseName"],
            str(reaper / "chart"),
            "--namespace",
            app["destination"]["namespace"],
            "-f",
            str(_HERE / "values.yaml"),
            "--set-string",
            f"image.digest={digest}",
        ],
        text=True,
    )
    docs = [doc for doc in yaml.safe_load_all(rendered) if doc]
    deployment = _one(docs, "Deployment", "bazel-runner-reaper")
    pod = deployment["spec"]["template"]["spec"]
    values = _values("values.yaml")
    assert pod["serviceAccountName"] == values["serviceAccount"]["name"]
    assert pod["automountServiceAccountToken"] is False
    (volume,) = pod["volumes"]
    token, bundle = volume["projected"]["sources"]
    api = values["substrate"]
    assert token["serviceAccountToken"]["audience"] == api["ateApiTokenAudience"]
    assert (
        bundle["clusterTrustBundle"]["signerName"]
        == "servicedns.podcert.ate.dev/identity"
    )
    (container,) = pod["containers"]
    assert container["image"].endswith("@" + digest)
    assert container["args"] == [
        f"--endpoint={api['ateApiEndpoint']}",
        f"--server-name={api['ateApiServerName']}",
        f"--atespace={api['atespace']}",
        f"--prefix={api['actorPrefix']}",
        f"--interval={values['runners']['reapInterval']}",
    ]
    policy = _one(docs, "NetworkPolicy", "bazel-runner-reaper")["spec"]
    assert (
        policy["podSelector"]["matchLabels"]
        == deployment["spec"]["selector"]["matchLabels"]
    )
    assert policy["egress"] == [
        {
            "to": [{"podSelector": {"matchLabels": {"app": "ate-api-server"}}}],
            "ports": [{"port": 443, "protocol": "TCP"}],
        }
    ]
    ingress = _one(docs, "NetworkPolicy", "ate-api-server-bazel-runner-reaper")["spec"]
    assert ingress["ingress"][0]["from"] == [{"podSelector": policy["podSelector"]}]


def test_remote_application_matches_the_scaleset_release() -> None:
    kustomization = _values("kustomization.yaml")
    assert kustomization["resources"] == [
        "application.yaml",
        "factory-remote-application.yaml",
        "remote-application.yaml",
    ]

    scaleset, remote = (
        _values(name) for name in ("application.yaml", "remote-application.yaml")
    )
    assert remote["kind"] == "Application"
    assert remote["metadata"]["name"] == "bazel-remote"
    for key in ("namespace", "annotations", "finalizers"):
        assert remote["metadata"][key] == scaleset["metadata"][key]
    for key in ("project", "destination", "syncPolicy"):
        assert remote["spec"][key] == scaleset["spec"][key]

    deploy = "projects/home-cluster/platform/substrate/scaleset-bridge/deploy"
    chart, values, forward = remote["spec"]["sources"]
    # One chart version: both releases work on the same tags and atespace.
    assert {k: chart[k] for k in ("repoURL", "chart", "targetRevision")} == {
        k: scaleset["spec"]["sources"][0][k]
        for k in ("repoURL", "chart", "targetRevision")
    }
    assert chart["helm"] == {
        "releaseName": "bazel-remote",
        "valueFiles": [f"$values/{deploy}/remote-values.yaml"],
        "ignoreMissingValueFiles": False,
    }
    assert values["ref"] == "values"
    assert forward["path"] == f"{deploy}/remote-forward"


def test_remote_values_give_a_session_the_reach_of_a_pr_runner() -> None:
    scaleset, remote = _values("values.yaml"), _values("remote-values.yaml")

    # The identity of the scaleset release, without its GitHub App Secret.
    assert remote["serviceAccount"] == {
        "create": False,
        "name": scaleset["serviceAccount"]["name"],
    }
    assert "existingSecret" not in remote["provider"]
    assert "github" not in remote["provider"]

    assert remote["egress"] == scaleset["egress"]
    # `git fetch` of a base commit needs github.com, which this preset holds.
    assert "github-actions" in remote["egress"]["presets"]
    ports = {p for rule in remote["egress"]["httpRules"] for p in rule["ports"]}
    assert ports == {50051, 8981, 5000, 3000}
    assert remote["runners"]["extraEnv"] == scaleset["runners"]["extraEnv"]

    # A controller deletes the actors with its prefix that it does not know.
    prefixes = {
        scaleset["substrate"].pop("actorPrefix"),
        remote["substrate"].pop("actorPrefix"),
        scaleset["tagRefresh"]["maintActorPrefix"],
    }
    assert prefixes == {"gh-bazel-", "dev-bazel-", "bazel-tag-refresh-"}
    assert remote["substrate"] == scaleset["substrate"]
    assert remote["workerPool"] == scaleset["workerPool"]
    for key in ("cpu", "memory", "perWorker", "workDir"):
        assert remote["runners"][key] == scaleset["runners"][key]
    assert remote["runners"]["max"] == 3

    # The scaleset release owns the templates, the tags and the pool.
    for component in ("hpa", "seedRefresh", "tagRefresh"):
        assert remote[component] == {"enabled": False}


def test_remote_server_admits_the_session_forwarder_only() -> None:
    values = _values("remote-values.yaml")
    assert values["provider"] == {
        "type": "remote",
        "remote": {
            "port": 8080,
            "allowUnauthenticated": True,
            "idleSuspend": "3m",
            "sessionTTL": "30m",
            "staleSuspendedTTL": "10m",
            "maxSuspended": 4,
            "invalidateOnNewTag": "always",
            "maxBodyMB": 128,
        },
    }
    # Without credentials, this policy is the access control. The equality also
    # refuses extraIngress.
    assert values["networkPolicy"] == {
        "mode": "cilium",
        "substrateNamespace": "ate-system",
        "allowSubstrateApiIngress": True,
        "metricsIngress": _values("values.yaml")["networkPolicy"]["metricsIngress"],
        "remoteIngress": {
            "namespaceSelector": {
                "matchLabels": {"kubernetes.io/metadata.name": "ate-system"}
            },
            "podSelector": {
                "matchLabels": {
                    "app.kubernetes.io/name": "bazel-remote-session-forward"
                }
            },
        },
    }


def test_factory_remote_application_matches_the_remote_release() -> None:
    remote, factory = (
        _values(name)
        for name in ("remote-application.yaml", "factory-remote-application.yaml")
    )
    deploy = "projects/home-cluster/platform/substrate/scaleset-bridge/deploy"
    # The same Application, except for its names, its values file and the session
    # forwarder: no pod of an operator session may reach this release.
    remote["metadata"]["name"] = "factory-bazel-remote"
    chart, values, _forward = remote["spec"]["sources"]
    chart["helm"] |= {
        "releaseName": "factory-bazel-remote",
        "valueFiles": [f"$values/{deploy}/factory-remote-values.yaml"],
    }
    remote["spec"]["sources"] = [chart, values]
    assert factory == remote


def test_all_releases_name_the_pinned_chart_version_in_their_values() -> None:
    for app, values in (
        ("application.yaml", "values.yaml"),
        ("remote-application.yaml", "remote-values.yaml"),
        ("factory-remote-application.yaml", "factory-remote-values.yaml"),
    ):
        version = _values(app)["spec"]["sources"][0]["targetRevision"]
        assert f"charts/ate-ci-runner:{version}" in (_HERE / values).read_text()


def test_factory_remote_values_differ_from_the_remote_release_only_in_access() -> None:
    remote, factory = (
        _values("remote-values.yaml"),
        _values("factory-remote-values.yaml"),
    )
    scaleset = _values("values.yaml")

    # A controller deletes the actors with its prefix that it does not know, so
    # no prefix may start with another one.
    prefixes = [
        scaleset["substrate"]["actorPrefix"],
        scaleset["tagRefresh"]["maintActorPrefix"],
        remote["substrate"].pop("actorPrefix"),
        factory["substrate"].pop("actorPrefix"),
    ]
    assert prefixes[-1] == "factory-bazel-"
    for i, prefix in enumerate(prefixes):
        others = prefixes[:i] + prefixes[i + 1 :]
        assert not any(other.startswith(prefix) for other in others), prefix

    # provider and remoteIngress have their own test below.
    for values in (remote, factory):
        del values["provider"]
        del values["networkPolicy"]["remoteIngress"]
    assert factory == remote

    # The read-only Action Cache only, never the writable port 50052.
    nativelink = [
        rule
        for rule in factory["egress"]["httpRules"]
        if "nativelink.nativelink.svc" in rule["hostnames"]
    ]
    assert nativelink == [
        {"hostnames": ["nativelink.nativelink.svc"], "ports": [50051]}
    ]
    assert factory["workerPool"]["protectBusyPods"] is True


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


def test_refresh_trigger_renders_restricted_loopback_manifests() -> None:
    out = subprocess.check_output(
        [
            os.environ.get("KUSTOMIZE_BIN", "kustomize"),
            "build",
            str(_HERE / "trigger"),
        ],
        text=True,
    )
    docs = [d for d in yaml.safe_load_all(out) if d]
    sts = _one(docs, "StatefulSet", "bazel-refresh-trigger")
    assert sts["metadata"]["namespace"] == "ate-system"
    assert sts["metadata"]["annotations"]["argocd.argoproj.io/sync-options"] == (
        "Replace=true,Force=true"
    )
    assert sts["spec"]["replicas"] == 1
    pod_spec = sts["spec"]["template"]["spec"]
    assert pod_spec["automountServiceAccountToken"] is False
    assert pod_spec["securityContext"]["runAsNonRoot"] is True
    assert pod_spec["securityContext"]["seccompProfile"]["type"] == "RuntimeDefault"
    (container,) = pod_spec["containers"]
    assert "@sha256:" in container["image"]
    for probe_name in ("readinessProbe", "livenessProbe"):
        cmd = container[probe_name]["exec"]["command"]
        assert cmd[0] == "wget", f"{probe_name} should use lightweight wget, got {cmd}"
    assert container["securityContext"]["allowPrivilegeEscalation"] is False
    assert container["securityContext"]["readOnlyRootFilesystem"] is True
    assert container["securityContext"]["capabilities"]["drop"] == ["ALL"]

    role = _one(docs, "Role", "bazel-refresh-trigger")
    assert role["rules"] == [
        {
            "apiGroups": ["batch"],
            "resources": ["cronjobs"],
            "resourceNames": [
                "bazel-scaleset-ate-ci-runner-tag-refresh",
                "bazel-scaleset-ate-ci-runner-refresh",
            ],
            "verbs": ["get"],
        },
        {
            "apiGroups": ["batch"],
            "resources": ["jobs"],
            "verbs": ["list", "create"],
        },
    ]

    np = _one(docs, "CiliumNetworkPolicy", "bazel-refresh-trigger")
    assert np["spec"]["ingress"] == []
    assert np["spec"]["egress"] == [
        {
            "toEntities": ["kube-apiserver"],
            "toPorts": [{"ports": [{"port": "6443", "protocol": "TCP"}]}],
        }
    ]


def test_weekly_rebase_renders_a_hardened_off_peak_cronjob() -> None:
    out = subprocess.check_output(
        [
            os.environ.get("KUSTOMIZE_BIN", "kustomize"),
            "build",
            str(_HERE / "trigger"),
        ],
        text=True,
    )
    docs = [d for d in yaml.safe_load_all(out) if d]
    name = "bazel-weekly-rebase"
    labels = {"app.kubernetes.io/name": name}
    cronjob = _one(docs, "CronJob", name)
    assert cronjob["metadata"]["namespace"] == "ate-system"
    assert cronjob["spec"]["schedule"] == "0 3 * * 0"
    assert cronjob["spec"]["timeZone"] == "Etc/UTC"
    assert cronjob["spec"]["concurrencyPolicy"] == "Forbid"

    job = cronjob["spec"]["jobTemplate"]["spec"]
    module = _trigger_module()
    refresh_deadline = _values("values.yaml")["tagRefresh"]["activeDeadlineSeconds"]
    assert refresh_deadline < module.REBASE_WAIT_SECONDS < job["activeDeadlineSeconds"]
    assert job["template"]["metadata"]["labels"] == labels

    # The pod differs from the trigger pod only in its command and its probes.
    pod = job["template"]["spec"]
    assert pod.pop("restartPolicy") == "Never"
    (container,) = pod["containers"]
    assert container["command"] == [
        "python3",
        "/opt/trigger/trigger.py",
        "weekly-rebase",
    ]
    trigger = _one(docs, "StatefulSet", "bazel-refresh-trigger")
    trigger_pod = trigger["spec"]["template"]["spec"]
    (trigger_container,) = trigger_pod["containers"]
    for key in ("ports", "readinessProbe", "livenessProbe"):
        del trigger_container[key]
    trigger_container |= {"name": container["name"], "command": container["command"]}
    assert pod == trigger_pod

    # The Service of the trigger must not select this pod.
    service = _one(docs, "Service", "bazel-refresh-trigger")
    assert service["spec"]["selector"] != labels
    policy = _one(docs, "CiliumNetworkPolicy", name)["spec"]
    trigger_policy = _one(docs, "CiliumNetworkPolicy", "bazel-refresh-trigger")["spec"]
    assert policy == trigger_policy | {"endpointSelector": {"matchLabels": labels}}


class _RebaseKube:
    """The API server, with a refresh that is active for some of the polls."""

    def __init__(self, active_polls: int = 0, conflicts: int = 0) -> None:
        self.active_polls = active_polls
        self.conflicts = conflicts
        self.created: list[dict] = []
        self.now = 1_798_945_202.0  # Sunday 2027-01-03 03:00:02 UTC
        self.cronjob = {
            "metadata": {"name": "tag-refresh", "uid": "cj-uid-123"},
            "spec": {
                "schedule": _values("values.yaml")["tagRefresh"]["schedule"],
                "jobTemplate": {
                    "spec": {
                        "backoffLimit": 0,
                        "template": {
                            "spec": {
                                "containers": [
                                    {
                                        "image": "runner@sha256:1",
                                        "args": ["refresh-tag", "--keep-tags=1"],
                                    }
                                ]
                            }
                        },
                    }
                },
            },
        }

    def clock(self) -> float:
        return self.now

    def sleep(self, seconds: float) -> None:
        self.now += seconds

    def list_jobs(self, component: str) -> dict:
        assert component == "tag-refresh"
        self.active_polls -= 1
        active = int(self.active_polls >= 0)
        return {"items": [{"metadata": {"name": "busy"}, "status": {"active": active}}]}

    def get_cronjob(self, name: str) -> dict:
        assert name == "bazel-scaleset-ate-ci-runner-tag-refresh"
        return self.cronjob

    def create_job(self, job: dict) -> dict:
        self.conflicts -= 1
        if self.conflicts >= 0:
            raise urllib.error.HTTPError("", 409, "AlreadyExists", None, None)
        self.created.append(job)
        return job

    def rebase(self) -> str:
        return _trigger_module().weekly_rebase(self, self.clock, self.sleep)


def test_weekly_rebase_runs_the_refresh_job_as_its_next_scheduled_run() -> None:
    kube = _RebaseKube()
    # The CronJob controller gives its 03:10 run this name: minutes since epoch.
    # It then adopts the Job, and starts no other refresh until the Job ends.
    name = f"bazel-scaleset-ate-ci-runner-tag-refresh-{1_798_945_800 // 60}"
    assert kube.rebase() == name
    (job,) = kube.created
    assert job["metadata"]["name"] == name
    assert "generateName" not in job["metadata"]
    (owner,) = job["metadata"]["ownerReferences"]
    assert (owner["uid"], owner["controller"]) == ("cj-uid-123", True)

    (container,) = job["spec"]["template"]["spec"]["containers"]
    assert container["args"] == ["refresh-tag", "--keep-tags=1", "--force-rebase"]
    # Nothing else differs from the CronJob, which stays as it was.
    container["args"].remove("--force-rebase")
    assert job["spec"] == kube.cronjob["spec"]["jobTemplate"]["spec"]

    kube.cronjob["spec"]["jobTemplate"]["spec"]["template"]["spec"]["containers"][0][
        "args"
    ].append("--force-rebase")
    kube.rebase()
    (container,) = kube.created[1]["spec"]["template"]["spec"]["containers"]
    assert container["args"].count("--force-rebase") == 1


def test_weekly_rebase_waits_for_an_active_refresh() -> None:
    kube = _RebaseKube(active_polls=70, conflicts=1)
    kube.rebase()
    (job,) = kube.created
    # 71 waits of 10 seconds end at 03:11:52, so the next run is at 03:20.
    assert job["metadata"]["name"].endswith(f"-{1_798_946_400 // 60}")

    stuck = _RebaseKube(active_polls=10**6)
    with pytest.raises(TimeoutError, match="busy is still active"):
        stuck.rebase()
    assert stuck.created == []


def test_weekly_rebase_refuses_what_it_does_not_know() -> None:
    kube = _RebaseKube()
    kube.cronjob["spec"]["schedule"] = "5 3 * * *"
    with pytest.raises(ValueError, match="schedule"):
        kube.rebase()

    kube = _RebaseKube()
    spec = kube.cronjob["spec"]["jobTemplate"]["spec"]["template"]["spec"]
    spec["containers"][0]["args"][0] = "serve"
    with pytest.raises(ValueError, match="serve"):
        kube.rebase()
    assert kube.created == []


def _trigger_module():
    spec = importlib.util.spec_from_file_location(
        "bazel_refresh_trigger", _HERE / "trigger/trigger.py"
    )
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def test_refresh_trigger_logic_enforces_allowlist_and_single_flight() -> None:
    mod = _trigger_module()

    class FakeKube:
        def __init__(self, active: int = 0) -> None:
            self.active = active
            self.created: list[dict] = []

        def list_jobs(self, component: str) -> dict:
            if self.active:
                return {
                    "items": [
                        {
                            "metadata": {"name": f"{component}-existing"},
                            "status": {"active": self.active},
                        }
                    ]
                }
            return {"items": []}

        def get_cronjob(self, name: str) -> dict:
            return {
                "metadata": {"name": name, "uid": "cj-uid-123"},
                "spec": {
                    "jobTemplate": {
                        "metadata": {
                            "labels": {"app.kubernetes.io/component": "tag-refresh"}
                        },
                        "spec": {
                            "backoffLimit": 0,
                            "template": {"spec": {"containers": []}},
                        },
                    }
                },
            }

        def create_job(self, job: dict) -> dict:
            self.created.append(job)
            return {"metadata": {"name": job["metadata"]["generateName"] + "abc"}}

    # Unknown path is rejected.
    code, body = mod.trigger_cronjob(FakeKube(), "/trigger/other")
    assert code == 404
    assert "unknown" in body["error"]

    # Active job returns 409 Conflict without creating a duplicate.
    busy = FakeKube(active=1)
    code, body = mod.trigger_cronjob(busy, "/trigger/tag-refresh")
    assert code == 409
    assert body["active_job"] == "tag-refresh-existing"
    assert busy.created == []

    # Idle CronJob creates a manual Job copying jobTemplate verbatim.
    idle = FakeKube(active=0)
    code, body = mod.trigger_cronjob(idle, "/trigger/tag-refresh")
    assert code == 201
    assert body["cronjob"] == "bazel-scaleset-ate-ci-runner-tag-refresh"
    assert body["job"] == "bazel-scaleset-ate-ci-runner-tag-refresh-manual-abc"
    assert len(idle.created) == 1
    meta = idle.created[0]["metadata"]
    assert meta["annotations"]["cronjob.kubernetes.io/instantiate"] == "manual"
    assert meta["ownerReferences"][0]["uid"] == "cj-uid-123"


def _forward_module():
    spec = importlib.util.spec_from_file_location(
        "bazel_remote_session_forward", _HERE / "remote-forward/forward.py"
    )
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def test_remote_forward_is_loopback_only_with_a_fixed_upstream() -> None:
    out = subprocess.check_output(
        [
            os.environ.get("KUSTOMIZE_BIN", "kustomize"),
            "build",
            str(_HERE / "remote-forward"),
        ],
        text=True,
    )
    docs = [d for d in yaml.safe_load_all(out) if d]
    assert {d["metadata"]["namespace"] for d in docs} == {"ate-system"}
    # No Role: the pod needs no Kubernetes API access.
    assert sorted(d["kind"] for d in docs) == [
        "CiliumNetworkPolicy",
        "ConfigMap",
        "Service",
        "ServiceAccount",
        "StatefulSet",
    ]
    name = "bazel-remote-session-forward"
    labels = {"app.kubernetes.io/name": name}

    # RBAC names bazel-remote-session-forward-0
    # (kube-access/resources/sessions.yaml).
    sts = _one(docs, "StatefulSet", name)["spec"]
    assert sts["replicas"] == 1
    assert sts["serviceName"] == name
    assert sts["podManagementPolicy"] == "Parallel"
    assert "volumeClaimTemplates" not in sts
    assert sts["selector"] == {"matchLabels": labels}
    assert sts["template"]["metadata"]["labels"] == labels
    assert _one(docs, "ServiceAccount", name)["automountServiceAccountToken"] is False
    service = _one(docs, "Service", name)["spec"]
    assert service["clusterIP"] == "None"
    assert service["selector"] == labels
    assert [p["port"] for p in service["ports"]] == [8080]

    pod = sts["template"]["spec"]
    assert pod["serviceAccountName"] == name
    assert pod["automountServiceAccountToken"] is False
    assert pod["securityContext"] == {
        "runAsNonRoot": True,
        "runAsUser": 1000,
        "runAsGroup": 1000,
        "seccompProfile": {"type": "RuntimeDefault"},
    }
    assert "initContainers" not in pod
    (container,) = pod["containers"]
    assert re.search(r"@sha256:[0-9a-f]{64}$", container["image"])
    assert container["command"] == ["python3", "/opt/session-forward/forward.py"]
    assert "args" not in container
    assert container["securityContext"] == {
        "allowPrivilegeEscalation": False,
        "readOnlyRootFilesystem": True,
        "capabilities": {"drop": ["ALL"]},
    }
    # The kubelet cannot reach the pod's loopback with a tcpSocket probe.
    for probe in ("readinessProbe", "livenessProbe"):
        assert container[probe]["exec"]["command"] == [
            "nc",
            "-z",
            "-w",
            "2",
            "127.0.0.1",
            "8080",
        ]
    (volume,) = pod["volumes"]
    assert set(volume) == {"name", "configMap"}
    config_map = _one(docs, "ConfigMap", volume["configMap"]["name"])
    assert set(config_map["data"]) == {"forward.py"}

    # The chart names its Service <releaseName>-ate-ci-runner.
    release = _values("remote-application.yaml")["spec"]["sources"][0]["helm"][
        "releaseName"
    ]
    upstream = f"{release}-ate-ci-runner"
    env = {e["name"]: e["value"] for e in container["env"]}
    assert env["UPSTREAM_HOST"] == upstream
    port = _values("remote-values.yaml")["provider"]["remote"]["port"]
    module = _forward_module()
    assert module.PORT == port
    assert module.LISTEN == ("127.0.0.1", port)

    assert _one(docs, "CiliumNetworkPolicy", name)["spec"] == {
        "endpointSelector": {"matchLabels": labels},
        "ingress": [],
        "egress": [
            {
                "toEndpoints": [
                    {
                        "matchLabels": {
                            "app.kubernetes.io/name": "ate-ci-runner",
                            "app.kubernetes.io/instance": release,
                            "app.kubernetes.io/component": "controller",
                        }
                    }
                ],
                "toPorts": [{"ports": [{"port": str(port), "protocol": "TCP"}]}],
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
                        "rules": {
                            "dns": [
                                {"matchPattern": f"{upstream}.ate-system.svc.cluster.*"}
                            ]
                        },
                    }
                ],
            },
        ],
    }


def test_remote_forward_streams_a_response_and_ends_with_the_client() -> None:
    module = _forward_module()

    async def scenario() -> None:
        connections = 0
        gone = asyncio.Event()

        async def server(reader, writer):
            nonlocal connections
            connections += 1
            size = int.from_bytes(await reader.readexactly(4))
            body = await reader.readexactly(size)
            # The output of a command arrives in pieces, long before its end.
            writer.write(b"first")
            await writer.drain()
            assert await reader.readexactly(3) == b"ack"
            writer.write(body)
            await writer.drain()
            # The end of the client must reach the server, which then cancels
            # the command.
            assert await reader.read() == b""
            gone.set()
            writer.close()

        upstream = await asyncio.start_server(server, "127.0.0.1", 0)
        target = upstream.sockets[0].getsockname()
        proxy = await asyncio.start_server(
            functools.partial(module.handle, target), "127.0.0.1", 0
        )
        port = proxy.sockets[0].getsockname()[1]

        # A probe connects and sends nothing, so it opens no upstream connection.
        reader, writer = await asyncio.open_connection("127.0.0.1", port)
        writer.write_eof()
        assert await reader.read() == b""
        writer.close()
        assert connections == 0

        reader, writer = await asyncio.open_connection("127.0.0.1", port)
        # Larger than the socket buffers, as the changes of a worktree can be.
        body = os.urandom(4 * 1024**2)
        writer.write(len(body).to_bytes(4) + body)
        assert await reader.readexactly(5) == b"first"
        writer.write(b"ack")
        assert await reader.readexactly(len(body)) == body
        writer.close()
        await gone.wait()
        assert connections == 1

        # A refused upstream closes the client and leaves the listener open.
        upstream.close()
        for _ in range(2):
            reader, writer = await asyncio.open_connection("127.0.0.1", port)
            writer.write(b"x")
            with pytest.raises((ConnectionError, asyncio.IncompleteReadError)):
                await reader.readexactly(1)
            writer.close()
        proxy.close()

    async def bounded() -> None:
        async with asyncio.timeout(60):
            await scenario()

    asyncio.run(bounded())


def test_remote_forward_stops_on_sigterm_with_an_open_connection() -> None:
    # Run main() on a free port, with an upstream that never answers.
    with socket.create_server(("127.0.0.1", 0)) as upstream:
        with socket.create_server(("127.0.0.1", 0)) as free:
            port = free.getsockname()[1]
        code = (
            "import asyncio, runpy, sys\n"
            "main = runpy.run_path(sys.argv[1])['main']\n"
            "ports = map(int, sys.argv[2:])\n"
            "asyncio.run(main(*(('127.0.0.1', port) for port in ports)))\n"
        )
        script = _HERE / "remote-forward/forward.py"
        ports = (str(upstream.getsockname()[1]), str(port))
        process = subprocess.Popen(
            [sys.executable, "-c", code, script, *ports],
            stderr=subprocess.PIPE,
            text=True,
        )
        try:
            assert process.stderr.readline().startswith("forwarding ")
            with socket.create_connection(("127.0.0.1", port), timeout=10) as client:
                client.sendall(b"x")
                upstream.settimeout(10)
                accepted, _ = upstream.accept()
                with accepted:
                    process.send_signal(signal.SIGTERM)
                    _, stderr = process.communicate(timeout=10)
            assert process.returncode == 0, stderr
            assert "Traceback" not in stderr
        finally:
            process.kill()
            process.wait()
