"""Validate the serving code-runner provisioning: the template satisfies
fork-c75f96feaba2 validation (including Gap A systemInfo.trustBundle), its image
digest matches the Bazel image build, provision.py is idempotent and grants
editor to factory/factory-run, and the Job and network policies are locked down."""

from __future__ import annotations

import copy
import importlib.util
import json
import os
import re
import subprocess
from pathlib import Path

import pytest
import yaml

_HERE = Path(__file__).resolve().parent
_CODE_RUNNER_IMAGE = (
    "ghcr.io/jomcgi/homelab/projects/home-cluster/platform/substrate/gvisor-fork/"
    "code-runner"
)
_LEGACY_CLI_IMAGE = (
    "ghcr.io/jomcgi-org/homelab/substrate-fork/kubectl-ate:fork-c75f96feaba2"
    "@sha256:706cedd0fea68dd77abe859c39e07e8890e0e03a75a247829c23d20400dc0b20"
)
_V3_CLI_IMAGE = (
    "ghcr.io/jomcgi-org/homelab/substrate-fork/kubectl-ate:fork-92de8c14ecc2"
    "@sha256:9e6fb4c314596aeabc380f5c27bbe3d022f1786fcb7f1bc5c1443b83c2933316"
)
_CLI_IMAGE = (
    "ghcr.io/jomcgi-org/homelab/substrate-fork/kubectl-ate:fork-d2077e5332da"
    "@sha256:735263772a150509ff31bfbe805d337c764ef860eaf416efec6782946aa93b75"
)
_EDITOR = "user:system:serviceaccount:factory:factory-run"
_TEMPLATE = (_HERE / "template.yaml").read_text()
_TEMPLATE_JSON = (_HERE / "template.json").read_text()
_PROVISION_JOB = "code-runner-provision-10"


def _load():
    spec = importlib.util.spec_from_file_location("provision", _HERE / "provision.py")
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    mod.POLL = 0
    return mod


def _docs() -> list[dict]:
    out = subprocess.run(
        [os.environ["KUSTOMIZE_BIN"], "build", str(_HERE)],
        capture_output=True,
        text=True,
        check=True,
    ).stdout
    return [d for d in yaml.safe_load_all(out) if d]


def _one(kind: str, name: str) -> dict:
    (found,) = [
        d for d in _docs() if d["kind"] == kind and d["metadata"]["name"] == name
    ]
    return found


# --- template & digest parity -----------------------------------------------


def test_template_yaml_and_json_match_and_pin_the_built_image_digest() -> None:
    yaml_doc = yaml.safe_load(_TEMPLATE)
    json_doc = json.loads(_TEMPLATE_JSON)
    assert yaml_doc == json_doc
    (container,) = yaml_doc["containers"]
    digest = Path(os.environ["CODE_RUNNER_DIGEST"]).read_text().strip()
    assert container["image"] == f"{_CODE_RUNNER_IMAGE}@{digest}"
    assert yaml_doc["metadata"] == {"atespace": "code-runner", "name": "code-runner-v5"}


def test_template_configures_trust_bundle_and_gateway_egress() -> None:
    t = yaml.safe_load(_TEMPLATE)
    (c,) = t["containers"]
    assert c["command"] == ["/bin/sh", "/runner/start.sh"]
    assert c["wakeupProbe"]["httpGet"] == {"path": "/healthz", "port": 80}
    assert c["env"] == [
        {"name": "NODE_EXTRA_CA_CERTS", "value": "/etc/substrate/ca/egress-mitm.crt"}
    ]
    assert c["volumeMounts"] == [
        {"name": "egress-mitm-ca", "mountPath": "/etc/substrate/ca"}
    ]
    assert t["volumes"] == [
        {
            "name": "egress-mitm-ca",
            "systemInfo": {
                "dataSources": [
                    {
                        "trustBundle": {
                            "names": ["egress-mitm.ate.dev"],
                            "path": "egress-mitm.crt",
                        }
                    }
                ]
            },
        }
    ]
    fork = t["forkConfig"]
    assert fork["mode"] == "FORK_MODE_SEED_AND_FORK"
    assert fork["singleUse"] is True
    assert fork["egress"] == "FORK_EGRESS_GATEWAY"
    assert fork["maxLifetimeSeconds"] == 120
    assert fork["seedResources"]["limits"] == {
        "cpuMillicores": 1000,
        "memoryBytes": 768 << 20,
    }
    assert t["resources"]["limits"] == {"cpuMillicores": 1000, "memoryBytes": 512 << 20}
    assert t["workerSelector"] == {"matchLabels": {"workload": "code-runner"}}


_SECRET_MARKERS = ("TOKEN", "KEY", "SECRET", "PASSWORD")
_SHORT_NAME = re.compile(r"^[a-z0-9]([-a-z0-9]*[a-z0-9])?$")


def fork_rule_violations(t: dict) -> list[str]:
    """Every rule fork-c75f96feaba2's apivalidation/fork.go enforces on a fork
    template (including Gap A read-only systemInfo trustBundle volumes)."""
    bad = []
    fork = t.get("forkConfig")
    if not fork:
        return ["no forkConfig"]
    if fork.get("mode") != "FORK_MODE_SEED_AND_FORK":
        bad.append("forkConfig.mode must be FORK_MODE_SEED_AND_FORK")
    seed = (fork.get("seedResources") or {}).get("limits") or {}
    if not seed.get("cpuMillicores") or not seed.get("memoryBytes"):
        bad.append("forkConfig.seedResources.limits needs cpu and memory")
    if fork.get("singleUse") is not True:
        bad.append("forkConfig.singleUse must be true")
    if not 1 <= fork.get("maxLifetimeSeconds", 0) <= 3600:
        bad.append("forkConfig.maxLifetimeSeconds must be 1 to 3600")
    if not 32 <= fork.get("pidsLimit", 0) <= 4096:
        bad.append("forkConfig.pidsLimit must be 32 to 4096")
    if not 1024 <= int(fork.get("logBytesLimit", 0)) <= 1 << 30:
        bad.append("forkConfig.logBytesLimit must be 1024 to 1 GiB")
    if fork.get("egress") != "FORK_EGRESS_GATEWAY":
        bad.append("forkConfig.egress must be FORK_EGRESS_GATEWAY")
    containers = t.get("containers") or []
    if len(containers) != 1:
        bad.append("exactly one container")
    volume_names = {v.get("name") for v in t.get("volumes") or []}
    for c in containers:
        if not _SHORT_NAME.match(c.get("name", "")):
            bad.append("container name is not a short name")
        if not re.search(r"@sha256:[0-9a-f]{64}$", c.get("image", "")):
            bad.append("container image must be pinned by digest")
        if not (c.get("wakeupProbe") or {}).get("httpGet"):
            bad.append("a wakeup probe with httpGet")
        if not 1 <= (c.get("wakeupProbe") or {}).get("timeoutSeconds", 0) <= 3600:
            bad.append("wakeupProbe.timeoutSeconds must be 1 to 3600")
        if ((c.get("securityContext") or {}).get("capabilities") or {}).get("add"):
            bad.append("no capabilities to add")
        for env in c.get("env") or []:
            if any(m in env.get("name", "").upper() for m in _SECRET_MARKERS):
                bad.append(f"env {env['name']} is named like a secret")
        for mount in c.get("volumeMounts") or []:
            if mount.get("name") not in volume_names:
                bad.append(f"mount {mount.get('name')} names no volume")
    for vol in t.get("volumes") or []:
        si = vol.get("systemInfo")
        if not si:
            bad.append("only systemInfo volumes are allowed")
            continue
        for ds in si.get("dataSources") or []:
            if not ds.get("trustBundle") or ds.get("actorMetadata"):
                bad.append("only trustBundle systemInfo dataSources are allowed")
    golden = ((t.get("snapshotConfig") or {}).get("goldenSnapshotConfig") or {}).get(
        "mode"
    )
    if golden != "GOLDEN_SNAPSHOT_MODE_DISABLED":
        bad.append("golden snapshots must be disabled")
    limits = (t.get("resources") or {}).get("limits") or {}
    if not limits.get("cpuMillicores") or not limits.get("memoryBytes"):
        bad.append("resources.limits needs cpu and memory")
    return bad


def test_template_satisfies_every_fork_validation_rule() -> None:
    assert fork_rule_violations(yaml.safe_load(_TEMPLATE)) == []


def test_rule_check_rejects_disallowed_volumes_and_secret_env() -> None:
    good = yaml.safe_load(_TEMPLATE)

    def mutated(edit) -> dict:
        t = copy.deepcopy(good)
        edit(t)
        return t

    edits = {
        "durableDir volume": lambda t: t["volumes"].append(
            {"name": "scratch", "durableDir": {}}
        ),
        "actorMetadata source": lambda t: t["volumes"][0]["systemInfo"][
            "dataSources"
        ].append({"actorMetadata": {"items": [{"field": "NAME", "path": "name"}]}}),
        "secret-named env": lambda t: t["containers"][0]["env"].append(
            {"name": "API_TOKEN", "value": "x"}
        ),
        "golden snapshots on": lambda t: t["snapshotConfig"][
            "goldenSnapshotConfig"
        ].update(mode="GOLDEN_SNAPSHOT_MODE_ENABLED"),
        "egress none": lambda t: t["forkConfig"].update(egress="FORK_EGRESS_NONE"),
    }
    for name, edit in edits.items():
        assert fork_rule_violations(mutated(edit)), name


def test_template_checks_pass_and_catch_edits() -> None:
    mod = _load()
    desired = json.loads(_TEMPLATE_JSON)
    assert mod.template_checks(_TEMPLATE) == []
    assert mod.template_json_problems(_TEMPLATE, desired) == []
    for old, new in (
        ("egress: FORK_EGRESS_GATEWAY", "egress: FORK_EGRESS_NONE"),
        ("- egress-mitm.ate.dev", "- other.ate.dev"),
        ("- name: NODE_EXTRA_CA_CERTS", "- name: OTHER_VAR"),
        ("workload: code-runner", "workload: gvisor-fork"),
    ):
        assert old in _TEMPLATE
        assert mod.template_checks(_TEMPLATE.replace(old, new, 1))


# --- Job & NetworkPolicy ----------------------------------------------------


@pytest.mark.parametrize(
    ("job_name", "wave", "prefix", "cli_image"),
    [
        ("code-runner-provision-1", "2", "legacy-", _LEGACY_CLI_IMAGE),
        ("code-runner-provision-4", "3", "v3-", _V3_CLI_IMAGE),
        (_PROVISION_JOB, "5", "", _CLI_IMAGE),
    ],
)
def test_job_is_locked_down_and_uses_fork_cli(
    job_name, wave, prefix, cli_image
) -> None:
    job = _one("Job", job_name)
    assert job["metadata"]["namespace"] == "ate-system"
    annotations = job["metadata"]["annotations"]
    assert annotations["argocd.argoproj.io/sync-wave"] == wave
    assert annotations["argocd.argoproj.io/ignore-healthcheck"] == "true"
    assert job["spec"]["suspend"] is False
    assert job["spec"]["backoffLimit"] == 0
    pod = job["spec"]["template"]["spec"]
    assert pod["serviceAccountName"] == "ate-client"
    assert pod["restartPolicy"] == "Never"
    assert pod["securityContext"]["runAsNonRoot"] is True
    assert pod["securityContext"]["seccompProfile"] == {"type": "RuntimeDefault"}
    (container,) = pod["containers"]
    assert "@sha256:" in container["image"]
    sc = container["securityContext"]
    assert sc["allowPrivilegeEscalation"] is False
    assert sc["readOnlyRootFilesystem"] is True
    assert sc["capabilities"] == {"drop": ["ALL"]}
    volumes = {v["name"]: v for v in pod["volumes"]}
    assert volumes["cli"]["image"]["reference"] == cli_image
    (token_src,) = volumes["ate-token"]["projected"]["sources"]
    assert token_src["serviceAccountToken"]["audience"] == "api.ate-system.svc"
    config = _one("ConfigMap", volumes["config"]["configMap"]["name"])
    assert set(config["data"]) == {"provision.py", "template.yaml", "template.json"}
    for name, content in config["data"].items():
        assert content == (_HERE / f"{prefix}{name}").read_text()


def test_network_policies_restrict_job_to_kube_6443_and_ate_api_443() -> None:
    egress = _one("CiliumNetworkPolicy", "code-runner-provision")["spec"]
    assert egress["endpointSelector"]["matchLabels"] == {"app": "code-runner-provision"}
    assert "ingress" not in egress
    kube, api = egress["egress"]
    assert kube == {
        "toEntities": ["kube-apiserver"],
        "toPorts": [{"ports": [{"port": "6443", "protocol": "TCP"}]}],
    }
    assert api == {
        "toEndpoints": [{"matchLabels": {"app": "ate-api-server"}}],
        "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}],
    }
    ingress = _one("CiliumNetworkPolicy", "ate-api-server-code-runner-provision")[
        "spec"
    ]
    assert ingress["endpointSelector"]["matchLabels"] == {"app": "ate-api-server"}
    assert ingress["ingress"] == [
        {
            "fromEndpoints": [{"matchLabels": {"app": "code-runner-provision"}}],
            "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}],
        }
    ]


# --- provision.py behavior --------------------------------------------------


def test_editor_is_factory_run_service_account() -> None:
    mod = _load()
    assert mod.ATESPACE == "code-runner"
    assert mod.TEMPLATE == "code-runner-v5"
    assert mod.POOL == "code-runner"
    assert mod.EDITOR == _EDITOR


def test_policy_with_editor_is_idempotent() -> None:
    mod = _load()
    manifest, changed = mod.policy_with_editor(None, _EDITOR)
    assert changed is True
    assert manifest == {"bindings": [{"role": "editor", "members": [_EDITOR]}]}

    existing = {
        "metadata": {"uid": "u1", "version": "3"},
        "bindings": [{"role": "editor", "members": [_EDITOR]}],
    }
    manifest2, changed2 = mod.policy_with_editor(existing, _EDITOR)
    assert changed2 is False
    assert manifest2["metadata"] == {"uid": "u1", "version": "3"}


def test_apply_is_idempotent_and_refuses_template_drift(tmp_path: Path) -> None:
    mod = _load()
    desired = json.loads(_TEMPLATE_JSON)
    stored = copy.deepcopy(desired)
    stored["metadata"]["uid"] = "tmpl-uid-1"

    state = {"atespace": False, "policy": None, "template": None, "seeded": False}
    calls: list[tuple[str, ...]] = []

    def fake_ate(*args: str) -> subprocess.CompletedProcess:
        calls.append(args)
        cmd = list(args)
        if cmd[:4] == ["get", "workers", "--sandbox-class", "gvisor"]:
            seeds = (
                [
                    {
                        "seedActor": {"atespace": "code-runner"},
                        "templateUid": "tmpl-uid-1",
                    }
                ]
                if state["seeded"]
                else []
            )
            payload = {
                "workers": [
                    {
                        "workerPool": "code-runner",
                        "status": {"state": "WORKER_STATE_ACTIVE", "seeds": seeds},
                    }
                ]
            }
            return subprocess.CompletedProcess(cmd, 0, json.dumps(payload), "")
        if cmd[:3] == ["get", "atespace", "code-runner"]:
            if not state["atespace"]:
                return subprocess.CompletedProcess(cmd, 1, "", "not found")
            return subprocess.CompletedProcess(
                cmd, 0, '{"metadata":{"name":"code-runner"}}', ""
            )
        if cmd[:3] == ["create", "atespace", "code-runner"]:
            state["atespace"] = True
            return subprocess.CompletedProcess(cmd, 0, "created", "")
        if cmd[:4] == ["get", "access-policy", "-a", "code-runner"]:
            if not state["policy"]:
                return subprocess.CompletedProcess(cmd, 0, "", "has no access policy")
            return subprocess.CompletedProcess(cmd, 0, json.dumps(state["policy"]), "")
        if cmd[:4] == ["create", "access-policy", "-a", "code-runner"]:
            body = json.loads(Path(cmd[cmd.index("-f") + 1]).read_text())
            body["metadata"] = {"uid": "pol-1", "version": "1"}
            state["policy"] = body
            return subprocess.CompletedProcess(cmd, 0, "created", "")
        if cmd[:5] == ["get", "actor-template", "code-runner-v5", "-a", "code-runner"]:
            if not state["template"]:
                return subprocess.CompletedProcess(cmd, 1, "", "not found")
            return subprocess.CompletedProcess(
                cmd, 0, json.dumps(state["template"]), ""
            )
        if cmd[:3] == ["create", "actor-template", "-f"]:
            state["template"] = copy.deepcopy(stored)
            state["seeded"] = True
            return subprocess.CompletedProcess(cmd, 0, "created", "")
        raise AssertionError(f"unexpected kubectl-ate call: {cmd}")

    mod.ate = fake_ate
    mod.apply(tmp_path, _TEMPLATE, desired)
    assert state["atespace"] is True
    assert state["policy"]["bindings"] == [{"role": "editor", "members": [_EDITOR]}]
    assert state["template"]["metadata"]["uid"] == "tmpl-uid-1"

    # Re-run is a no-op (no create/update calls).
    calls.clear()
    mod.apply(tmp_path, _TEMPLATE, desired)
    assert not any(c[0] in ("create", "update") for c in calls)

    # Stored template drift fails closed instead of editing in place.
    state["template"]["containers"][0]["image"] = "ghcr.io/other@sha256:" + "1" * 64
    with pytest.raises(mod.Failed, match="differs at"):
        mod.apply(tmp_path, _TEMPLATE, desired)
