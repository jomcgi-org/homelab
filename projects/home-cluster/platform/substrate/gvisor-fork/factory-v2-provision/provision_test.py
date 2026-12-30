"""Validate Factory v2 Agent Substrate provisioning (Slice 1 + Slice 2):
- all five v2 ActorTemplates match their JSON copies and pin published v2 seed digests
- the four KVM fork templates satisfy fork-d2077e5332da validation rules
- pilot-systrap-v2 is a non-fork Systrap template
- pool capacity fits every provisioned seed plus one active child
- provision.py is idempotent, preserves coexisting v1 objects, waits for KVM
  seeds to report ACTOR_STATE_RUNNING, and skips seed waits on pilot-systrap
- the Job and CiliumNetworkPolicies are locked down
"""

from __future__ import annotations

import copy
import dataclasses
import importlib.util
import json
import os
import re
import subprocess
import sys
from pathlib import Path

import pytest
import yaml

_HERE = Path(__file__).resolve().parent
_GVISOR_FORK = _HERE.parent
_CODEX_SEED_IMAGE = (
    "ghcr.io/jomcgi/homelab/projects/factory/v2/seeds/codex:"
    "2026.12.28.22.50.53-fdf38516d"
    "@sha256:89ebaae47bdfd4dfd7191572b4c84dbf8f95ded954d681cb5602945abbf89caf"
)
_CLAUDE_SEED_IMAGE = (
    "ghcr.io/jomcgi/homelab/projects/factory/v2/seeds/claude:"
    "2026.12.28.22.50.53-fdf38516d"
    "@sha256:6796ad21bc862c950d8e348a201266d6a88aaaa2286a02d938487ce0ccf1d4c2"
)
_CODEX_KVM_SEED_IMAGE = (
    "ghcr.io/jomcgi/homelab/projects/factory/v2/seeds/codex:"
    "2026.12.30.10.00.54-2679babca"
    "@sha256:dc4cd1243c891bb0fed14cf452c399501ff1f6cada16342c83a8e3da0e4ac2ab"
)
_CLAUDE_KVM_SEED_IMAGE = (
    "ghcr.io/jomcgi/homelab/projects/factory/v2/seeds/claude:"
    "2026.12.30.10.00.54-2679babca"
    "@sha256:655a0b4d659cedc7582279a54f53edd5f568b5972b4792149aaff85fb58c2262"
)
_CODEX_REVIEWER_SEED_IMAGE = (
    "ghcr.io/jomcgi/homelab/projects/factory/v2/seeds/codex:"
    "2026.12.30.12.34.17-a3cef96ff"
    "@sha256:f900bdbf8d3ef88849d77bfed4d34abfb87bdd2954afee8c3828074fc285924f"
)
_CLAUDE_REVIEWER_SEED_IMAGE = (
    "ghcr.io/jomcgi/homelab/projects/factory/v2/seeds/claude:"
    "2026.12.30.12.34.17-a3cef96ff"
    "@sha256:f5e6ed9e1fdc7266f25dc31413915b1f7a4c5aef68747201219b98c4893f93a0"
)
_CODEX_RESIDENT_SEED_IMAGE = (
    "ghcr.io/jomcgi/homelab/projects/factory/v2/seeds/codex:"
    "2026.12.29.21.27.17-f26e559be"
    "@sha256:ac7511aa598aad8e2447a062cf58843166846d46ef20de5b6f7251249e3d17a2"
)
_CLAUDE_RESIDENT_SEED_IMAGE = (
    "ghcr.io/jomcgi/homelab/projects/factory/v2/seeds/claude:"
    "2026.12.29.21.27.17-f26e559be"
    "@sha256:7b0d0a53e3d77a111147fe95f18938fa4515c1ffab72f6fcf9236773bc2ae60d"
)
_EVALUATOR_SEED_IMAGE = (
    "ghcr.io/jomcgi/homelab/projects/factory/v2/seeds/evaluator:"
    "2026.12.30.13.23.52-e03a3aebc"
    "@sha256:2b52901d4d7d6a22543b3f202bbe89c1c4963d92b513dc8a70fae8890af68550"
)
_T3_OPERATOR_SEED_IMAGE = (
    "ghcr.io/jomcgi/homelab/projects/factory/v2/seeds/claude:"
    "2026.12.29.11.23.05-cce4e282f"
    "@sha256:fb042b143cb6cfb31bf9b8c7ba5563756e703e1d07108885163c60c427145fa7"
)
_LIVE_APP_IMAGE = (
    "ghcr.io/jomcgi/homelab/projects/live-app:"
    "2026.12.27.21.21.34-5cb4aedce"
    "@sha256:6106ec2c94e6b90b93dd2642d3e66ad2f9c31f1af87a6b9dc418fdfccbec7d93"
)
_CLI_IMAGE = (
    "ghcr.io/jomcgi-org/homelab/substrate-fork/kubectl-ate:fork-d2077e5332da"
    "@sha256:735263772a150509ff31bfbe805d337c764ef860eaf416efec6782946aa93b75"
)
_PROVISION_JOB = "factory-v2-fork-provision-41"
_TEMPLATE_NAMES = (
    "coder-v2",
    "coder-v2-claude",
    "reviewer-v2",
    "reviewer-v2-claude",
    "pilot-systrap-v2",
    "planner-v2",
    "fable-v2",
    "arbiter-v2",
    "memory-audit-v2",
    "storyboard-agent-v2",
    "intsec-v2",
    "coder-v2-systrap",
    "coder-v2-systrap-claude",
    "reviewer-v2-systrap",
    "reviewer-v2-systrap-claude",
    "orchestrator-v2",
    "factory-orchestrator-v2",
    "evaluator-v2",
    "t3-operator",
    "live-app",
    "bosun-app",
    "bosun",
    "bosun-operator",
    "homelab",
    "explorer",
    "unsafe",
)
_FORK_TEMPLATE_NAMES = (
    "coder-v2",
    "coder-v2-claude",
    "reviewer-v2",
    "reviewer-v2-claude",
)
_TRUST_BUNDLE_VOLUME = {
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


def _load():
    spec = importlib.util.spec_from_file_location(
        "factory_v2_provision", _HERE / "provision.py"
    )
    mod = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = mod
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


def _pool(filename: str, pool_name: str) -> dict:
    docs = [d for d in yaml.safe_load_all((_GVISOR_FORK / filename).read_text()) if d]
    (pool,) = [
        d
        for d in docs
        if d["kind"] == "WorkerPool" and d["metadata"]["name"] == pool_name
    ]
    return pool


# --- template parity & specification ----------------------------------------


@pytest.mark.parametrize(
    ("filename", "atespace", "expected_name", "workload", "image"),
    [
        (
            "coder-v2",
            "factory-r-homelab",
            "coder-v2-r13",
            "coder-v2",
            _CODEX_KVM_SEED_IMAGE,
        ),
        (
            "coder-v2-claude",
            "factory-r-homelab",
            "coder-v2-claude-r13",
            "coder-v2",
            _CLAUDE_KVM_SEED_IMAGE,
        ),
        (
            "reviewer-v2",
            "factory-r-homelab-review",
            "reviewer-v2-r13",
            "reviewer-v2",
            _CODEX_KVM_SEED_IMAGE,
        ),
        (
            "reviewer-v2-claude",
            "factory-r-homelab-review",
            "reviewer-v2-claude-r14",
            "reviewer-v2",
            _CLAUDE_KVM_SEED_IMAGE,
        ),
        (
            "pilot-systrap-v2",
            "pilot-systrap",
            "pilot-systrap-v2-r12",
            "pilot-systrap",
            _CODEX_SEED_IMAGE,
        ),
        (
            "planner-v2",
            "factory-r-homelab-planner",
            "planner-v2-r3",
            "planner-v2",
            _CODEX_SEED_IMAGE,
        ),
        (
            "fable-v2",
            "factory-fable",
            "fable-v2-r3",
            "fable-v2",
            _CODEX_SEED_IMAGE,
        ),
        (
            "arbiter-v2",
            "factory-arbiter",
            "arbiter-v2-r3",
            "arbiter-v2",
            _CODEX_SEED_IMAGE,
        ),
        (
            "memory-audit-v2",
            "factory-memory-audit",
            "memory-audit-v2-r3",
            "memory-audit-v2",
            _CODEX_SEED_IMAGE,
        ),
        (
            "storyboard-agent-v2",
            "storyboard-agent",
            "storyboard-agent-v2-r3",
            "storyboard-agent-v2",
            _CODEX_SEED_IMAGE,
        ),
        (
            "intsec-v2",
            "factory-intsec",
            "intsec-v2-r3",
            "intsec-v2",
            _CLAUDE_SEED_IMAGE,
        ),
        (
            "coder-v2-systrap",
            "factory-r-homelab",
            "coder-v2-systrap-r4",
            "coder-v2-systrap",
            _CODEX_RESIDENT_SEED_IMAGE,
        ),
        (
            "coder-v2-systrap-claude",
            "factory-r-homelab",
            "coder-v2-systrap-claude-r4",
            "coder-v2-systrap",
            _CLAUDE_RESIDENT_SEED_IMAGE,
        ),
        (
            "reviewer-v2-systrap",
            "factory-r-homelab-review",
            "reviewer-v2-systrap-r4",
            "reviewer-v2-systrap",
            _CODEX_REVIEWER_SEED_IMAGE,
        ),
        (
            "reviewer-v2-systrap-claude",
            "factory-r-homelab-review",
            "reviewer-v2-systrap-claude-r4",
            "reviewer-v2-systrap",
            _CLAUDE_REVIEWER_SEED_IMAGE,
        ),
        (
            "orchestrator-v2",
            "factory-r-homelab-orchestrator",
            "orchestrator-v2-r5",
            "orchestrator-v2",
            _CLAUDE_RESIDENT_SEED_IMAGE,
        ),
        (
            "factory-orchestrator-v2",
            "factory-r-homelab-factory-orchestrator",
            "factory-orchestrator-v2-r5",
            "orchestrator-v2",
            _CLAUDE_RESIDENT_SEED_IMAGE,
        ),
        (
            "evaluator-v2",
            "factory-r-homelab-evaluator",
            "evaluator-v2-r4",
            "evaluator-v2",
            _EVALUATOR_SEED_IMAGE,
        ),
    ],
)
def test_template_yaml_and_json_match_and_pin_published_v2_seed(
    filename: str, atespace: str, expected_name: str, workload: str, image: str
) -> None:
    yaml_doc = yaml.safe_load((_HERE / f"{filename}.yaml").read_text())
    json_doc = json.loads((_HERE / f"{filename}.json").read_text())
    assert yaml_doc == json_doc
    assert yaml_doc["metadata"] == {"atespace": atespace, "name": expected_name}
    assert yaml_doc["workerSelector"] == {"matchLabels": {"workload": workload}}
    (container,) = yaml_doc["containers"]
    assert container["image"] == image
    assert container["volumeMounts"] == [
        {"name": "egress-mitm-ca", "mountPath": "/etc/substrate/ca"}
    ]
    assert yaml_doc["volumes"] == [_TRUST_BUNDLE_VOLUME]
    assert yaml_doc["snapshotConfig"] == {
        "goldenSnapshotConfig": {"mode": "GOLDEN_SNAPSHOT_MODE_DISABLED"}
    }


def test_coder_v2_templates_match_slice_1_spec() -> None:
    for filename, cli in (("coder-v2", "codex"), ("coder-v2-claude", "claude")):
        t = yaml.safe_load((_HERE / f"{filename}.yaml").read_text())
        (c,) = t["containers"]
        assert c["command"] == ["/usr/local/bin/turn-agent", "--mode=seed"]
        assert c["wakeupProbe"] == {
            "httpGet": {"path": "/healthz", "port": 80},
            "timeoutSeconds": 20,
        }
        env = {e["name"]: e["value"] for e in c["env"]}
        expected_env = {
            "ATE_FORK_ROOT_OVERLAY_BYTES": "8589934592",
            "TURN_AGENT_WORKSPACE": "/workspace",
            "TURN_AGENT_WORK": "/work",
            "TURN_AGENT_CLI": cli,
            "FACTORY_ARTIFACTS_URL": "http://factory-artifacts.factory.svc.${CLUSTER_DOMAIN}:8080",
            "NODE_EXTRA_CA_CERTS": "/etc/substrate/ca/egress-mitm.crt",
        }
        if cli == "codex":
            expected_env["OPENAI_BASE_URL"] = (
                "http://factory-broker.factory.svc.${CLUSTER_DOMAIN}/v1"
            )
        else:
            expected_env["ANTHROPIC_BASE_URL"] = (
                "http://factory-broker.factory.svc.${CLUSTER_DOMAIN}/anthropic"
            )
        assert env == expected_env
        assert t["resources"]["limits"] == {
            "cpuMillicores": 2000,
            "memoryBytes": 4 * (1 << 30),
        }
        assert t["forkConfig"] == {
            "mode": "FORK_MODE_SEED_AND_FORK",
            "seedResources": {
                "limits": {"cpuMillicores": 1000, "memoryBytes": 1 << 30}
            },
            "singleUse": True,
            "maxLifetimeSeconds": 1800,
            "pidsLimit": 2048,
            "logBytesLimit": 64 * (1 << 20),
            "egress": "FORK_EGRESS_GATEWAY",
        }


def test_reviewer_v2_templates_match_spec() -> None:
    for filename, cli in (("reviewer-v2", "codex"), ("reviewer-v2-claude", "claude")):
        t = yaml.safe_load((_HERE / f"{filename}.yaml").read_text())
        (c,) = t["containers"]
        assert c["command"] == ["/usr/local/bin/turn-agent", "--mode=seed"]
        assert c["wakeupProbe"] == {
            "httpGet": {"path": "/healthz", "port": 80},
            "timeoutSeconds": 20,
        }
        env = {e["name"]: e["value"] for e in c["env"]}
        expected_env = {
            "ATE_FORK_ROOT_OVERLAY_BYTES": "4294967296",
            "TURN_AGENT_WORKSPACE": "/workspace",
            "TURN_AGENT_WORK": "/work",
            "TURN_AGENT_CLI": cli,
            "FACTORY_ARTIFACTS_URL": "http://factory-artifacts.factory.svc.${CLUSTER_DOMAIN}:8080",
            "NODE_EXTRA_CA_CERTS": "/etc/substrate/ca/egress-mitm.crt",
        }
        if cli == "codex":
            expected_env["OPENAI_BASE_URL"] = (
                "http://factory-broker.factory.svc.${CLUSTER_DOMAIN}/v1"
            )
        else:
            expected_env["ANTHROPIC_BASE_URL"] = (
                "http://factory-broker.factory.svc.${CLUSTER_DOMAIN}/anthropic"
            )
        assert env == expected_env
        assert t["resources"]["limits"] == {
            "cpuMillicores": 2000,
            "memoryBytes": 3 * (1 << 30),
        }
        assert t["forkConfig"] == {
            "mode": "FORK_MODE_SEED_AND_FORK",
            "seedResources": {
                "limits": {"cpuMillicores": 1000, "memoryBytes": 1 << 30}
            },
            "singleUse": True,
            "maxLifetimeSeconds": 1200,
            "pidsLimit": 1024,
            "logBytesLimit": 32 * (1 << 20),
            "egress": "FORK_EGRESS_GATEWAY",
        }


@pytest.mark.parametrize("filename", ["orchestrator-v2", "factory-orchestrator-v2"])
def test_orchestrator_uses_claude_broker(filename: str) -> None:
    template = yaml.safe_load((_HERE / f"{filename}.yaml").read_text())
    (container,) = template["containers"]
    env = {entry["name"]: entry["value"] for entry in container["env"]}
    assert env["TURN_AGENT_CLI"] == "claude"
    assert env["ANTHROPIC_BASE_URL"] == (
        "http://factory-broker.factory.svc.${CLUSTER_DOMAIN}/anthropic"
    )
    assert "OPENAI_BASE_URL" not in env
    assert template["resources"]["limits"]["memoryBytes"] == 2 * (1 << 30)


def test_pilot_systrap_v2_template_is_non_fork_direct_mode() -> None:
    t = yaml.safe_load((_HERE / "pilot-systrap-v2.yaml").read_text())
    assert "forkConfig" not in t
    (c,) = t["containers"]
    assert c["command"] == ["/usr/local/bin/turn-agent", "--mode=direct"]
    assert c["wakeupProbe"] == {
        "httpGet": {"path": "/healthz", "port": 80},
        "timeoutSeconds": 30,
    }
    env = {e["name"]: e["value"] for e in c["env"]}
    assert env == {
        "TURN_AGENT_WORKSPACE": "/workspace",
        "TURN_AGENT_WORK": "/work",
        "TURN_AGENT_CLI": "codex",
        "FACTORY_ARTIFACTS_URL": "http://factory-artifacts.factory.svc.${CLUSTER_DOMAIN}:8080",
        "OPENAI_BASE_URL": "http://factory-broker.factory.svc.${CLUSTER_DOMAIN}/v1",
        "NODE_EXTRA_CA_CERTS": "/etc/substrate/ca/egress-mitm.crt",
    }
    assert "ATE_FORK_ROOT_OVERLAY_BYTES" not in env
    assert t["resources"]["limits"] == {
        "cpuMillicores": 2000,
        "memoryBytes": 2 * (1 << 30),
    }


def test_t3_operator_template_uses_the_seed_with_working_tools() -> None:
    t = yaml.safe_load((_HERE / "t3-operator.yaml").read_text())
    assert t == json.loads((_HERE / "t3-operator.json").read_text())
    assert t["metadata"] == {"atespace": "t3-operator", "name": "t3-operator-r5"}
    assert t["workerSelector"] == {
        "matchLabels": {
            "ate.dev/worker-pool-name": "t3-operator",
            "ate.dev/worker-pool-namespace": "t3-operator",
        }
    }
    assert "forkConfig" not in t
    (c,) = t["containers"]
    # No person answers a permission question in the sandbox. The turn agent of
    # the older seed starts Claude without `--dangerously-skip-permissions`, so
    # Claude refuses each Bash and Write call.
    assert c["image"] == _T3_OPERATOR_SEED_IMAGE
    assert c["command"] == ["/usr/local/bin/turn-agent", "--mode=direct"]


def test_live_app_template_runs_the_server_behind_the_mesh() -> None:
    t = yaml.safe_load((_HERE / "live-app.yaml").read_text())
    assert t == json.loads((_HERE / "live-app.json").read_text())
    assert t["metadata"] == {"atespace": "live-apps", "name": "live-app-r4"}
    assert t["workerSelector"] == {
        "matchLabels": {
            "ate.dev/worker-pool-name": "live-apps",
            "ate.dev/worker-pool-namespace": "live-apps",
        }
    }
    assert "forkConfig" not in t
    (c,) = t["containers"]
    assert c["image"] == _LIVE_APP_IMAGE
    assert c["command"] == [
        "/usr/bin/node",
        "/app/projects/live-app/server.runfiles/_main/projects/live-app/server.mjs",
    ]
    env = {e["name"]: e["value"] for e in c["env"]}
    assert env == {
        "LIVE_APP_PORT": "80",
        "LIVE_APP_DIR": "/data/app",
        "LIVE_APP_DATA_DIR": "/data/state",
        "LIVE_APP_REQUIRE_MESH_HEADERS": "true",
        "LIVE_APP_ALLOW_ALL_ADMIN": "true",
        "LIVE_APP_LLM_URL": "http://roam-broker.roam-broker.svc.${CLUSTER_DOMAIN}:8081/api/v1/v1/messages",
        "LIVE_APP_MESH_URL": "http://session-mesh-session-mesh.session-mesh.svc.${CLUSTER_DOMAIN}:4000/mcp",
        "LIVE_APP_EGRESS_AUTH_PLACEHOLDER": "true",
        "NODE_EXTRA_CA_CERTS": "/etc/substrate/ca/egress-mitm.crt",
    }
    # The ATE API refuses these names.
    assert not [n for n in env if any(m in n for m in _SECRET_MARKERS)]
    assert c["volumeMounts"] == [
        {"name": "egress-mitm-ca", "mountPath": "/etc/substrate/ca"}
    ]
    assert t["volumes"] == [_TRUST_BUNDLE_VOLUME]
    assert c["wakeupProbe"] == {
        "httpGet": {"path": "/healthz", "port": 80},
        "timeoutSeconds": 30,
    }
    assert t["resources"]["limits"] == {
        "cpuMillicores": 1000,
        "memoryBytes": 512 * (1 << 20),
    }
    assert t["snapshotConfig"] == {
        "goldenSnapshotConfig": {"mode": "GOLDEN_SNAPSHOT_MODE_DISABLED"}
    }


def test_bosun_app_template_is_the_live_app_without_urls_or_open_admin() -> None:
    t = yaml.safe_load((_HERE / "bosun-app.yaml").read_text())
    assert t == json.loads((_HERE / "bosun-app.json").read_text())
    env = {e["name"]: e["value"] for e in t["containers"][0]["env"]}
    # The actor has no egress, so it gets no LLM, no mesh and no credential
    # placeholder. A member of the Discord server is not an admin.
    assert env == {
        "LIVE_APP_PORT": "80",
        "LIVE_APP_DIR": "/data/app",
        "LIVE_APP_DATA_DIR": "/data/state",
        "LIVE_APP_REQUIRE_MESH_HEADERS": "true",
        "LIVE_APP_ALLOW_ALL_ADMIN": "false",
        "LIVE_APP_ADMIN_GROUPS": "authentik Admins,mesh-zone:bosun_bridge",
        "LIVE_APP_ALLOW_MEMBER_LLM": "false",
        "NODE_EXTRA_CA_CERTS": "/etc/substrate/ca/egress-mitm.crt",
    }
    # All other parts are the ones of the live app: image, command, probe, limits.
    live = yaml.safe_load((_HERE / "live-app.yaml").read_text())
    live["metadata"] = {"atespace": "bosun-apps", "name": "bosun-app-r1"}
    live["workerSelector"]["matchLabels"] = {
        "ate.dev/worker-pool-name": "bosun-apps",
        "ate.dev/worker-pool-namespace": "bosun-apps",
    }
    live["containers"][0]["env"] = t["containers"][0]["env"]
    assert t == live


# --- fork validation rules --------------------------------------------------

_SECRET_MARKERS = ("TOKEN", "KEY", "SECRET", "PASSWORD")
_SHORT_NAME = re.compile(r"^[a-z0-9]([-a-z0-9]*[a-z0-9])?$")


def fork_rule_violations(t: dict) -> list[str]:
    """Every rule fork-d2077e5332da's apivalidation/fork.go enforces on a fork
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


@pytest.mark.parametrize("filename", _FORK_TEMPLATE_NAMES)
def test_fork_templates_satisfy_every_fork_validation_rule(filename: str) -> None:
    assert (
        fork_rule_violations(yaml.safe_load((_HERE / f"{filename}.yaml").read_text()))
        == []
    )


def test_rule_check_rejects_disallowed_volumes_and_secret_env() -> None:
    good = yaml.safe_load((_HERE / "coder-v2.yaml").read_text())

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
        "lifetime too high": lambda t: t["forkConfig"].update(maxLifetimeSeconds=3601),
    }
    for name, edit in edits.items():
        assert fork_rule_violations(mutated(edit)), name


def test_template_checks_pass_and_catch_edits() -> None:
    mod = _load()
    loaded = mod.load_and_validate_templates(_HERE)
    assert len(loaded) == len(mod.TEMPLATES) == 26

    coder_spec = next(s for s in mod.TEMPLATES if s.name == "coder-v2-r13")
    coder_text = (_HERE / "coder-v2.yaml").read_text()
    for old, new in (
        ("egress: FORK_EGRESS_GATEWAY", "egress: FORK_EGRESS_NONE"),
        ("- egress-mitm.ate.dev", "- other.ate.dev"),
        ("    workload: coder-v2", "    workload: gvisor-fork"),
        ("value: codex", "value: claude"),
    ):
        assert old in coder_text
        assert mod.template_checks(coder_spec, coder_text.replace(old, new, 1))

    systrap_spec = next(s for s in mod.TEMPLATES if s.name == "pilot-systrap-v2-r12")
    systrap_text = (_HERE / "pilot-systrap-v2.yaml").read_text()
    assert mod.template_checks(
        systrap_spec, systrap_text + "\nforkConfig:\n  mode: FORK_MODE_SEED_AND_FORK\n"
    )


def test_evaluator_runs_without_model_or_mesh_access() -> None:
    mod = _load()
    spec = next(s for s in mod.TEMPLATES if s.filename == "evaluator-v2")
    assert not spec.wait_seed
    text = mod.render_template_text((_HERE / "evaluator-v2.yaml").read_text())
    assert mod.template_checks(spec, text) == []
    (container,) = yaml.safe_load(text)["containers"]
    assert container["command"] == ["/usr/local/bin/turn-agent", "--mode=direct"]
    assert {e["name"]: e["value"] for e in container["env"]} == {
        "TURN_AGENT_WORKSPACE": "/workspace",
        "TURN_AGENT_WORK": "/work",
        "FACTORY_ARTIFACTS_URL": f"http://factory-artifacts.factory.svc.{mod.CLUSTER_DOMAIN}:8080",
        "NODE_EXTRA_CA_CERTS": "/etc/substrate/ca/egress-mitm.crt",
    }
    for name in (
        "TURN_AGENT_CLI",
        "OPENAI_BASE_URL",
        "ANTHROPIC_BASE_URL",
        "SESSION_MESH_URL",
    ):
        extra = f"      - name: {name}\n        value: unexpected\n"
        assert mod.template_checks(
            spec, text.replace("    env:\n", "    env:\n" + extra)
        )


def test_server_template_checks_catch_edits_and_keep_the_cli_checks() -> None:
    mod = _load()
    assert [s.name for s in mod.TEMPLATES if s.expected_cli is None] == [
        "evaluator-v2-r4",
        "live-app-r4",
        "bosun-app-r1",
    ]
    spec = next(s for s in mod.TEMPLATES if s.name == "live-app-r4")
    text = (_HERE / "live-app.yaml").read_text()
    assert mod.template_checks(spec, text) == []
    for old, new in (
        ("- /usr/bin/node", "- /bin/sh"),
        ("live-app/server.mjs\n", "live-app/server.mjs\n      - --inspect\n"),
        (
            'LIVE_APP_REQUIRE_MESH_HEADERS\n        value: "true"',
            'LIVE_APP_REQUIRE_MESH_HEADERS\n        value: "false"',
        ),
        ("value: /data/state", "value: /tmp/state"),
        ("- name: LIVE_APP_PORT", "- name: TURN_AGENT_CLI"),
        ("- egress-mitm.ate.dev", "- other.ate.dev"),
        ("path: /healthz", "path: /"),
        ("worker-pool-name: live-apps", "worker-pool-name: other"),
    ):
        assert old in text
        assert mod.template_checks(spec, text.replace(old, new, 1)), new
    # The checks of a Bosun app keep each member from the admin role.
    bosun = next(s for s in mod.TEMPLATES if s.name == "bosun-app-r1")
    text = (_HERE / "bosun-app.yaml").read_text()
    assert mod.template_checks(bosun, text) == []
    for old, new in (
        ('ALL_ADMIN\n        value: "false"', 'ALL_ADMIN\n        value: "true"'),
        ('MEMBER_LLM\n        value: "false"', 'MEMBER_LLM\n        value: "true"'),
        ("mesh-zone:bosun_bridge", "mesh-zone:bosun_bridge,everyone"),
        ("worker-pool-name: bosun-apps", "worker-pool-name: live-apps"),
    ):
        assert old in text
        assert mod.template_checks(bosun, text.replace(old, new, 1)), new
    # A template without a CLI must name what it runs.
    bare = dataclasses.replace(bosun, expected_command=())
    assert mod.template_checks(bare, text)
    # A turn-agent template keeps its checks.
    cli_spec = next(s for s in mod.TEMPLATES if s.name == "t3-operator-r5")
    cli_text = (_HERE / "t3-operator.yaml").read_text()
    assert mod.template_checks(cli_spec, cli_text) == []
    for old in ("/usr/local/bin/turn-agent", "--mode=direct", "TURN_AGENT_CLI"):
        assert mod.template_checks(cli_spec, cli_text.replace(old, "other"))


# --- pool capacity & selector parity ----------------------------------------


def test_worker_pools_fit_provisioned_seeds_and_children() -> None:
    coder_pool = _pool("coder-v2-pool.yaml", "coder-v2")
    reviewer_pool = _pool("reviewer-v2-pool.yaml", "reviewer-v2")
    pilot_pool = _pool("pilot-systrap-pool.yaml", "pilot-systrap")

    coder_templates = [
        json.loads((_HERE / f"{name}.json").read_text())
        for name in ("coder-v2", "coder-v2-claude")
    ]
    for tmpl in coder_templates:
        assert tmpl["workerSelector"]["matchLabels"] == coder_pool["metadata"]["labels"]
    coder_seeds_mem = sum(
        t["forkConfig"]["seedResources"]["limits"]["memoryBytes"]
        for t in coder_templates
    )
    coder_seeds_cpu = sum(
        t["forkConfig"]["seedResources"]["limits"]["cpuMillicores"]
        for t in coder_templates
    )
    coder_child_mem = max(
        t["resources"]["limits"]["memoryBytes"] for t in coder_templates
    )
    coder_child_cpu = max(
        t["resources"]["limits"]["cpuMillicores"] for t in coder_templates
    )
    coder_limits = coder_pool["spec"]["template"]["resources"]["limits"]
    assert coder_seeds_mem + coder_child_mem + (16 << 20) <= (
        int(coder_limits["memory"].removesuffix("Gi")) * (1 << 30)
    )
    assert coder_seeds_cpu + coder_child_cpu <= int(coder_limits["cpu"]) * 1000

    reviewer_templates = [
        json.loads((_HERE / f"{name}.json").read_text())
        for name in ("reviewer-v2", "reviewer-v2-claude")
    ]
    for tmpl in reviewer_templates:
        assert (
            tmpl["workerSelector"]["matchLabels"] == reviewer_pool["metadata"]["labels"]
        )
    rev_seeds_mem = sum(
        t["forkConfig"]["seedResources"]["limits"]["memoryBytes"]
        for t in reviewer_templates
    )
    rev_seeds_cpu = sum(
        t["forkConfig"]["seedResources"]["limits"]["cpuMillicores"]
        for t in reviewer_templates
    )
    rev_child_mem = max(
        t["resources"]["limits"]["memoryBytes"] for t in reviewer_templates
    )
    rev_child_cpu = max(
        t["resources"]["limits"]["cpuMillicores"] for t in reviewer_templates
    )
    rev_limits = reviewer_pool["spec"]["template"]["resources"]["limits"]
    assert rev_seeds_mem + rev_child_mem + (16 << 20) <= (
        int(rev_limits["memory"].removesuffix("Gi")) * (1 << 30)
    )
    assert rev_seeds_cpu + rev_child_cpu <= int(rev_limits["cpu"]) * 1000

    pilot_tmpl = json.loads((_HERE / "pilot-systrap-v2.json").read_text())
    assert (
        pilot_tmpl["workerSelector"]["matchLabels"] == pilot_pool["metadata"]["labels"]
    )
    pilot_limits = pilot_pool["spec"]["template"]["resources"]["limits"]
    assert pilot_tmpl["resources"]["limits"]["memoryBytes"] <= (
        int(pilot_limits["memory"].removesuffix("Gi")) * (1 << 30)
    )
    assert pilot_tmpl["resources"]["limits"]["cpuMillicores"] <= (
        int(pilot_limits["cpu"]) * 1000
    )

    for name in (
        "planner-v2",
        "fable-v2",
        "arbiter-v2",
        "memory-audit-v2",
        "storyboard-agent-v2",
        "intsec-v2",
    ):
        pool = _pool(f"{name}-pool.yaml", name)
        tmpl = json.loads((_HERE / f"{name}.json").read_text())
        assert tmpl["workerSelector"]["matchLabels"] == pool["metadata"]["labels"]
        assert "forkConfig" not in tmpl
        limits = pool["spec"]["template"]["resources"]["limits"]
        assert tmpl["resources"]["limits"]["memoryBytes"] <= (
            int(limits["memory"].removesuffix("Gi")) * (1 << 30)
        )
        assert tmpl["resources"]["limits"]["cpuMillicores"] <= (
            int(limits["cpu"]) * 1000
        )

    for name, pool_name in (
        ("coder-v2-systrap", "coder-v2-systrap"),
        ("coder-v2-systrap-claude", "coder-v2-systrap"),
        ("reviewer-v2-systrap", "reviewer-v2-systrap"),
        ("reviewer-v2-systrap-claude", "reviewer-v2-systrap"),
        ("orchestrator-v2", "orchestrator-v2"),
        ("factory-orchestrator-v2", "orchestrator-v2"),
        ("evaluator-v2", "evaluator-v2"),
    ):
        pool = _pool(f"{pool_name}-pool.yaml", pool_name)
        tmpl = json.loads((_HERE / f"{name}.json").read_text())
        assert tmpl["workerSelector"]["matchLabels"] == pool["metadata"]["labels"]
        # Only a standard Systrap actor can suspend and resume (WAKE-1).
        assert "forkConfig" not in tmpl
        assert tmpl["containers"][0]["command"][1:] == ["--mode=direct"]
        limits = pool["spec"]["template"]["resources"]["limits"]
        assert tmpl["resources"]["limits"]["memoryBytes"] <= (
            int(limits["memory"].removesuffix("Gi")) * (1 << 30)
        )
        assert tmpl["resources"]["limits"]["cpuMillicores"] <= (
            int(limits["cpu"]) * 1000
        )

    intsec_tmpl = json.loads((_HERE / "intsec-v2.json").read_text())
    intsec_env = {e["name"]: e["value"] for e in intsec_tmpl["containers"][0]["env"]}
    assert (
        intsec_env["FACTORY_ARTIFACTS_URL"]
        == "http://factory-artifacts-intsec.factory.svc.${CLUSTER_DOMAIN}:8080"
    )
    assert intsec_env["TURN_AGENT_CLI"] == "claude"


# --- Job & NetworkPolicy ----------------------------------------------------


def test_job_is_locked_down_and_uses_the_pinned_fork_cli() -> None:
    job = _one("Job", _PROVISION_JOB)
    assert job["metadata"]["namespace"] == "ate-system"
    annotations = job["metadata"]["annotations"]
    assert annotations["argocd.argoproj.io/sync-wave"] == "5"
    assert annotations["argocd.argoproj.io/ignore-healthcheck"] == "true"
    assert job["spec"]["suspend"] is False
    assert job["spec"]["backoffLimit"] == 0
    assert job["spec"]["activeDeadlineSeconds"] <= 3600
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
    assert volumes["cli"]["image"]["reference"] == _CLI_IMAGE
    (token_src,) = volumes["ate-token"]["projected"]["sources"]
    assert token_src["serviceAccountToken"]["audience"] == "api.ate-system.svc"
    config = _one("ConfigMap", volumes["config"]["configMap"]["name"])
    expected_keys = {"provision.py"} | {
        f"{name}.{ext}" for name in _TEMPLATE_NAMES for ext in ("yaml", "json")
    }
    assert set(config["data"]) == expected_keys
    for name, content in config["data"].items():
        assert content == (_HERE / name).read_text()


def test_network_policies_restrict_job_to_kube_6443_and_ate_api_443() -> None:
    egress = _one("CiliumNetworkPolicy", "factory-v2-fork-provision")["spec"]
    assert egress["endpointSelector"]["matchLabels"] == {
        "app": "factory-v2-fork-provision"
    }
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
    ingress = _one("CiliumNetworkPolicy", "ate-api-server-factory-v2-fork-provision")[
        "spec"
    ]
    assert ingress["endpointSelector"]["matchLabels"] == {"app": "ate-api-server"}
    assert ingress["ingress"] == [
        {
            "fromEndpoints": [{"matchLabels": {"app": "factory-v2-fork-provision"}}],
            "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}],
        }
    ]


# --- provision.py behavior --------------------------------------------------


def test_atespaces_and_editors_match_slice_1_contract() -> None:
    mod = _load()
    assert mod.ATESPACES == (
        ("factory-r-homelab", "user:system:serviceaccount:factory:author-runner"),
        (
            "factory-r-homelab-review",
            "user:system:serviceaccount:factory:reviewer-runner",
        ),
        (
            "factory-r-homelab-planner",
            "user:system:serviceaccount:factory:author-runner",
        ),
        ("factory-fable", "user:system:serviceaccount:factory:author-runner"),
        ("factory-arbiter", "user:system:serviceaccount:factory:author-runner"),
        ("factory-memory-audit", "user:system:serviceaccount:factory:author-runner"),
        ("storyboard-agent", "user:system:serviceaccount:factory:author-runner"),
        ("factory-intsec", "user:system:serviceaccount:factory:intsec-runner"),
        ("pilot-systrap", "user:system:serviceaccount:factory:author-runner"),
        ("t3-operator", "user:system:serviceaccount:factory:author-runner"),
        (
            "factory-r-homelab-orchestrator",
            "user:system:serviceaccount:factory:author-runner",
        ),
        (
            "factory-r-homelab-factory-orchestrator",
            "user:system:serviceaccount:factory:author-runner",
        ),
        (
            "factory-r-homelab-evaluator",
            "user:system:serviceaccount:factory:author-runner",
        ),
        (
            "factory-r-homelab-replay-evaluator",
            "user:system:serviceaccount:factory:author-runner",
        ),
        ("live-apps", "user:system:serviceaccount:session-mesh:ate-bridge"),
        ("bosun-apps", "user:system:serviceaccount:session-mesh:ate-bridge"),
        (
            "factory-discord-agent",
            "user:system:serviceaccount:factory-discord:factory-discord-bridge",
        ),
        (
            "factory-discord-operator",
            "user:system:serviceaccount:factory-discord:factory-discord-bridge",
        ),
        (
            "discord-1501965852042330302",
            "user:system:serviceaccount:factory-discord:factory-discord-bridge",
        ),
        (
            "discord-explorer",
            "user:system:serviceaccount:factory-discord:factory-discord-bridge",
        ),
        (
            "discord-unsafe",
            "user:system:serviceaccount:factory-discord:factory-discord-bridge",
        ),
    )
    assert mod.EXTRA_ROLE_BINDINGS == (
        ("t3-operator", "editor", "user:system:serviceaccount:t3-ate:t3-ate-bridge"),
        ("live-apps", "viewer", "user:system:serviceaccount:factory:author-runner"),
        ("bosun-apps", "viewer", "user:system:serviceaccount:factory:author-runner"),
        (
            "factory-discord-agent",
            "viewer",
            "user:system:serviceaccount:factory:author-runner",
        ),
        (
            "factory-discord-operator",
            "viewer",
            "user:system:serviceaccount:factory:author-runner",
        ),
        (
            "discord-1501965852042330302",
            "viewer",
            "user:system:serviceaccount:factory:author-runner",
        ),
        (
            "discord-explorer",
            "viewer",
            "user:system:serviceaccount:factory:author-runner",
        ),
        (
            "discord-unsafe",
            "viewer",
            "user:system:serviceaccount:factory:author-runner",
        ),
        (
            "factory-r-homelab",
            "editor",
            "user:system:serviceaccount:session-mesh:ate-bridge",
        ),
        (
            "factory-r-homelab-review",
            "editor",
            "user:system:serviceaccount:session-mesh:ate-bridge",
        ),
        (
            "factory-r-homelab-orchestrator",
            "editor",
            "user:system:serviceaccount:session-mesh:ate-bridge",
        ),
        (
            "factory-r-homelab-factory-orchestrator",
            "editor",
            "user:system:serviceaccount:session-mesh:ate-bridge",
        ),
        (
            "factory-r-homelab-planner",
            "viewer",
            "user:system:serviceaccount:session-mesh:ate-bridge",
        ),
        (
            "factory-discord-operator",
            "viewer",
            "user:system:serviceaccount:session-mesh:ate-bridge",
        ),
        (
            "factory-discord-agent",
            "viewer",
            "user:system:serviceaccount:session-mesh:ate-bridge",
        ),
        (
            "discord-explorer",
            "viewer",
            "user:system:serviceaccount:session-mesh:ate-bridge",
        ),
        (
            "factory-intsec",
            "viewer",
            "user:system:serviceaccount:session-mesh:ate-bridge",
        ),
        ("t3-operator", "viewer", "user:system:serviceaccount:session-mesh:ate-bridge"),
    )
    assert mod.KVM_POOLS == ("coder-v2", "reviewer-v2")


def test_policy_with_editor_is_idempotent_and_preserves_v1_members() -> None:
    mod = _load()
    author = "user:system:serviceaccount:factory:author-runner"
    v1_member = "user:system:serviceaccount:kagent:kagent-controller"

    manifest, changed = mod.policy_with_editor(None, author)
    assert changed is True
    assert manifest == {"bindings": [{"role": "editor", "members": [author]}]}

    existing = {
        "metadata": {"uid": "u1", "version": "7"},
        "bindings": [
            {"role": "viewer", "members": ["user:observer"]},
            {"role": "editor", "members": [v1_member]},
        ],
    }
    merged, changed2 = mod.policy_with_editor(existing, author)
    assert changed2 is True
    assert merged["metadata"] == {"uid": "u1", "version": "7"}
    assert merged["bindings"] == [
        {"role": "viewer", "members": ["user:observer"]},
        {"role": "editor", "members": [v1_member, author]},
    ]

    merged_again, changed3 = mod.policy_with_editor(merged, author)
    assert changed3 is False
    assert merged_again == merged


def test_apply_preserves_v1_is_idempotent_waits_for_kvm_seeds_and_skips_systrap(
    tmp_path: Path,
) -> None:
    mod = _load()
    v1_member = "user:system:serviceaccount:kagent:kagent-controller"
    v1_template = {
        "metadata": {
            "atespace": "factory-r-homelab",
            "name": "coder-v1",
            "uid": "u-v1",
        },
        "containers": [{"name": "v1", "image": "example/v1@sha256:" + "a" * 64}],
    }
    state: dict = {
        # Pre-existing v1 atespaces, policies, and v1 template must stay intact.
        "atespaces": {
            "factory-r-homelab",
            "factory-r-homelab-review",
            "factory-intsec",
        },
        "policies": {
            "factory-r-homelab": {
                "metadata": {"uid": "pol-coder", "version": "2"},
                "bindings": [{"role": "editor", "members": [v1_member]}],
            },
        },
        "templates": {
            ("factory-r-homelab", "coder-v1"): v1_template,
        },
        "seed_polls": {},
        "next_uid": 1,
    }
    calls: list[tuple[str, ...]] = []

    def fake_ate(*args: str) -> subprocess.CompletedProcess:
        calls.append(args)
        cmd = list(args)
        if cmd[:4] == ["get", "workers", "--sandbox-class", "gvisor"]:
            # pilot-systrap has ZERO workers (scale-to-zero).
            workers = []
            for pool in ("coder-v2", "reviewer-v2"):
                seeds = []
                for (ns, name), tmpl in state["templates"].items():
                    if (
                        tmpl.get("forkConfig")
                        and (
                            (tmpl.get("workerSelector") or {}).get("matchLabels") or {}
                        ).get("workload")
                        == pool
                    ):
                        seeds.append(
                            {
                                "seedActor": {"atespace": ns, "name": f"seed-{name}"},
                                "templateUid": tmpl["metadata"]["uid"],
                            }
                        )
                workers.append(
                    {
                        "workerPool": pool,
                        "status": {"state": "WORKER_STATE_ACTIVE", "seeds": seeds},
                    }
                )
            return subprocess.CompletedProcess(
                cmd, 0, json.dumps({"workers": workers}), ""
            )

        if cmd[:2] == ["get", "atespace"]:
            ns = cmd[2]
            if ns not in state["atespaces"]:
                return subprocess.CompletedProcess(cmd, 1, "", "not found")
            return subprocess.CompletedProcess(
                cmd, 0, json.dumps({"metadata": {"name": ns}}), ""
            )
        if cmd[:2] == ["create", "atespace"]:
            state["atespaces"].add(cmd[2])
            return subprocess.CompletedProcess(cmd, 0, "created", "")

        if cmd[:3] == ["get", "access-policy", "-a"]:
            ns = cmd[3]
            pol = state["policies"].get(ns)
            if not pol:
                return subprocess.CompletedProcess(cmd, 0, "", "has no access policy")
            return subprocess.CompletedProcess(cmd, 0, json.dumps(pol), "")
        if cmd[:3] in (
            ["create", "access-policy", "-a"],
            ["update", "access-policy", "-a"],
        ):
            ns = cmd[3]
            body = json.loads(Path(cmd[cmd.index("-f") + 1]).read_text())
            version = str(int((body.get("metadata") or {}).get("version", "0")) + 1)
            body["metadata"] = {
                "uid": (body.get("metadata") or {}).get("uid", f"pol-{ns}"),
                "version": version,
            }
            state["policies"][ns] = body
            return subprocess.CompletedProcess(cmd, 0, "ok", "")

        if cmd[:2] == ["get", "actor-template"] and "-a" in cmd:
            name = cmd[2]
            ns = cmd[cmd.index("-a") + 1]
            tmpl = state["templates"].get((ns, name))
            if not tmpl:
                return subprocess.CompletedProcess(cmd, 1, "", "not found")
            return subprocess.CompletedProcess(cmd, 0, json.dumps(tmpl), "")
        if cmd[:3] == ["create", "actor-template", "-f"]:
            tmpl = yaml.safe_load(Path(cmd[3]).read_text())
            uid = f"tmpl-uid-{state['next_uid']}"
            state["next_uid"] += 1
            tmpl["metadata"]["uid"] = uid
            state["templates"][
                (tmpl["metadata"]["atespace"], tmpl["metadata"]["name"])
            ] = tmpl
            return subprocess.CompletedProcess(cmd, 0, "created", "")

        if cmd[:2] == ["delete", "actor-template"] and "-a" in cmd:
            name = cmd[2]
            ns = cmd[cmd.index("-a") + 1]
            state["templates"].pop((ns, name), None)
            return subprocess.CompletedProcess(cmd, 0, "deleted", "")

        if cmd[:2] == ["get", "actor"] and "-a" in cmd:
            actor_name = cmd[2]
            ns = cmd[cmd.index("-a") + 1]
            # First poll reports STARTING; second poll reports RUNNING.
            count = state["seed_polls"].get((ns, actor_name), 0) + 1
            state["seed_polls"][(ns, actor_name)] = count
            actor_state = (
                "ACTOR_STATE_STARTING" if count == 1 else "ACTOR_STATE_RUNNING"
            )
            return subprocess.CompletedProcess(
                cmd,
                0,
                json.dumps(
                    {
                        "metadata": {"atespace": ns, "name": actor_name},
                        "status": {"state": actor_state},
                    }
                ),
                "",
            )

        raise AssertionError(f"unexpected kubectl-ate call: {cmd}")

    mod.ate = fake_ate
    mod.apply(_HERE, tmp_path)

    # The KVM pools have no room for the warm seeds of two revisions.
    assert {
        ("factory-r-homelab", "coder-v2-r12"),
        ("factory-r-homelab", "coder-v2-claude-r12"),
        ("factory-r-homelab-review", "reviewer-v2-r12"),
        ("factory-r-homelab-review", "reviewer-v2-claude-r12"),
        ("factory-r-homelab-review", "reviewer-v2-claude-r13"),
    } <= set(mod.RETIRED_TEMPLATES)
    assert all(
        (c[c.index("-a") + 1], c[2]) in mod.RETIRED_TEMPLATES
        for c in calls
        if c[0] == "delete"
    )
    # All v2 atespaces exist, including newly created scale-to-zero Systrap atespaces.
    assert state["atespaces"] == {
        "factory-r-homelab",
        "factory-r-homelab-review",
        "factory-r-homelab-planner",
        "factory-fable",
        "factory-arbiter",
        "factory-memory-audit",
        "storyboard-agent",
        "factory-intsec",
        "pilot-systrap",
        "factory-r-homelab-orchestrator",
        "factory-r-homelab-factory-orchestrator",
        "factory-r-homelab-evaluator",
        "factory-r-homelab-replay-evaluator",
        "t3-operator",
        "live-apps",
        "bosun-apps",
        "factory-discord-agent",
        "factory-discord-operator",
        "discord-1501965852042330302",
        "discord-explorer",
        "discord-unsafe",
    }
    # Existing v1 editor member and v1 template were preserved. The ate-bridge of
    # session-mesh is an editor, so it can resume and suspend the actors.
    assert state["policies"]["factory-r-homelab"]["bindings"] == [
        {
            "role": "editor",
            "members": [
                v1_member,
                "user:system:serviceaccount:factory:author-runner",
                "user:system:serviceaccount:session-mesh:ate-bridge",
            ],
        },
    ]
    assert state["templates"][("factory-r-homelab", "coder-v1")] == v1_template
    # session-mesh starts the live apps; the census only reads them.
    for atespace in ("live-apps", "bosun-apps"):
        assert state["policies"][atespace]["bindings"] == [
            {
                "role": "editor",
                "members": ["user:system:serviceaccount:session-mesh:ate-bridge"],
            },
            {
                "role": "viewer",
                "members": ["user:system:serviceaccount:factory:author-runner"],
            },
        ]
    # All v2 templates were created with CLUSTER_DOMAIN expanded.
    for spec in mod.TEMPLATES:
        created = state["templates"][(spec.atespace, spec.name)]
        env_vals = {e["name"]: e["value"] for e in created["containers"][0]["env"]}
        assert not [v for v in env_vals.values() if "${CLUSTER_DOMAIN}" in v]
        if spec.atespace == "bosun-apps":
            assert not [n for n in env_vals if n.endswith("_URL")]
            continue
        if spec.filename == "live-app":
            assert f".{mod.CLUSTER_DOMAIN}:8081/" in env_vals["LIVE_APP_LLM_URL"]
            continue
        assert env_vals["FACTORY_ARTIFACTS_URL"].endswith(f".{mod.CLUSTER_DOMAIN}:8080")
    # All 4 KVM fork seeds were polled until ACTOR_STATE_RUNNING; pilot-systrap was NOT.
    assert set(state["seed_polls"]) == {
        ("factory-r-homelab", "seed-coder-v2-r13"),
        ("factory-r-homelab", "seed-coder-v2-claude-r13"),
        ("factory-r-homelab-review", "seed-reviewer-v2-r13"),
        ("factory-r-homelab-review", "seed-reviewer-v2-claude-r14"),
    }
    assert all(count == 2 for count in state["seed_polls"].values())

    # Second run is a complete no-op (no create, update, or delete calls).
    calls.clear()
    mod.apply(_HERE, tmp_path)
    assert not any(c[0] in ("create", "update", "delete") for c in calls)

    # Stored fork template drift fails closed.
    state["templates"][("factory-r-homelab", "coder-v2-r13")]["containers"][0][
        "image"
    ] = "ghcr.io/other@sha256:" + "1" * 64
    with pytest.raises(mod.Failed, match="differs at"):
        mod.apply(_HERE, tmp_path)

    # Restore coder-v2-r13; adding forkConfig to pilot-systrap-v2-r12 also fails closed.
    state["templates"][("factory-r-homelab", "coder-v2-r13")]["containers"][0][
        "image"
    ] = _CODEX_KVM_SEED_IMAGE
    state["templates"][("pilot-systrap", "pilot-systrap-v2-r12")]["forkConfig"] = {
        "mode": "FORK_MODE_SEED_AND_FORK"
    }
    with pytest.raises(mod.Failed, match=r"\.forkConfig"):
        mod.apply(_HERE, tmp_path)


def test_delete_retired_template_retries_aborted_and_accepts_not_found(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    mod = _load()
    monkeypatch.setattr(mod.time, "sleep", lambda _: None)

    attempts = [
        subprocess.CompletedProcess(
            ["kubectl-ate"],
            1,
            stdout="",
            stderr="Error: failed to delete actor template: rpc error: code = Aborted desc = another operation is in progress for this actor",
        ),
        subprocess.CompletedProcess(["kubectl-ate"], 0, stdout="", stderr=""),
    ]
    seen: list[tuple[str, ...]] = []

    def fake_ate(*args: str) -> subprocess.CompletedProcess:
        seen.append(args)
        return attempts.pop(0)

    monkeypatch.setattr(mod, "ate", fake_ate)
    mod.delete_retired_template(
        "factory-r-homelab", "coder-v2-r7", limit=30.0, poll=0.0
    )
    assert len(seen) == 2

    # Already-gone template (NotFound) succeeds idempotently.
    monkeypatch.setattr(
        mod,
        "ate",
        lambda *args: subprocess.CompletedProcess(
            ["kubectl-ate"],
            1,
            stdout="",
            stderr="Error: rpc error: code = NotFound desc = template not found",
        ),
    )
    mod.delete_retired_template(
        "factory-r-homelab", "coder-v2-r7", limit=30.0, poll=0.0
    )

    # Non-transient error fails immediately.
    monkeypatch.setattr(
        mod,
        "ate",
        lambda *args: subprocess.CompletedProcess(
            ["kubectl-ate"],
            1,
            stdout="",
            stderr="Error: rpc error: code = PermissionDenied",
        ),
    )
    with pytest.raises(mod.Failed, match="delete actor-template coder-v2-r7"):
        mod.delete_retired_template(
            "factory-r-homelab", "coder-v2-r7", limit=30.0, poll=0.0
        )


def test_bosun_operator_uses_factory_claude_seed() -> None:
    template = yaml.safe_load((_HERE / "bosun-operator.yaml").read_text())
    factory = yaml.safe_load((_HERE / "factory-orchestrator-v2.yaml").read_text())
    assert template["metadata"]["name"] == "bosun-operator-r4"
    assert template["containers"][0]["image"] == factory["containers"][0]["image"]
    assert template["containers"][0]["env"] == factory["containers"][0]["env"]
