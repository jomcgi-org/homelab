"""Provision Factory v2 atespaces, AccessPolicies, and ActorTemplates.

Runs in the factory-v2-fork-provision Job as the ate-system/ate-client
ServiceAccount, with the fork's kubectl-ate (an OCI image volume of the
fork-d2077e5332da build). ate-client is a global owner of the ate API
(--authz-bootstrap-owners in resources/kustomization.yaml). Creating an
atespace and a fork template requires global owner rights
(can_create_fork_template).

This script is strictly additive and idempotent so coexisting v1 atespaces,
AccessPolicies, and Systrap ActorTemplates are never deleted or clobbered:

  1. Wait for ACTIVE workers on WorkerPool/coder-v2 and WorkerPool/reviewer-v2
     (does NOT wait for scale-to-zero WorkerPool/pilot-systrap).
  2. Ensure atespaces exist:
       - factory-r-homelab
       - factory-r-homelab-review
       - factory-intsec
       - pilot-systrap
  3. Ensure each atespace's AccessPolicy grants editor to its v2 runner
     ServiceAccount while keeping all existing bindings and members:
       - factory-r-homelab        -> factory:author-runner
       - factory-r-homelab-review -> factory:reviewer-runner
       - factory-intsec           -> factory:intsec-runner
       - pilot-systrap            -> factory:author-runner
  4. Create distinct v2 ActorTemplates (or confirm an existing one matches
     without drift; templates are replaced blue/green, never edited in place):
       - factory-r-homelab/coder-v2           (Codex 0.169.1 KVM fork)
       - factory-r-homelab/coder-v2-claude    (Claude 2.1.329 KVM fork)
       - factory-r-homelab-review/reviewer-v2        (Codex 0.169.1 KVM fork)
       - factory-r-homelab-review/reviewer-v2-claude (Claude 2.1.329 KVM fork)
       - pilot-systrap/pilot-systrap-v2              (Systrap direct-ATE, no fork)
  5. Wait for coder-v2, coder-v2-claude, reviewer-v2, and reviewer-v2-claude
     seeds to report ACTOR_STATE_RUNNING on WorkerPool/coder-v2 and
     WorkerPool/reviewer-v2. Skips seed waiting for pilot-systrap-v2
     (scale-to-zero Systrap).

Every result line starts with "PROVISION " and holds key=value pairs, so
`kubectl -n ate-system logs job/<name> | grep '^PROVISION '` reads the run.
A line never holds template text or a token.
"""

from __future__ import annotations

import json
import os
import re
import signal
import subprocess
import sys
import time
from dataclasses import dataclass
from datetime import UTC, datetime
from pathlib import Path

ATE_BIN = Path(os.environ.get("ATE_BIN", "/cli/ko-app/kubectl-ate"))
ENDPOINT = os.environ.get("ATE_ENDPOINT", "api.ate-system.svc:443")
TOKEN_FILE = os.environ.get("ATE_TOKEN_FILE", "/var/run/ate/token")
CONFIG_DIR = Path(os.environ.get("CONFIG_DIR", "/config"))
WORKER_WAIT = float(os.environ.get("WORKER_WAIT_SECONDS", "900"))
SEED_WAIT = float(os.environ.get("SEED_WAIT_SECONDS", "600"))
POLL = float(os.environ.get("POLL_SECONDS", "3"))
CALL_TIMEOUT = float(os.environ.get("CALL_TIMEOUT_SECONDS", "300"))
CLUSTER_DOMAIN = os.environ.get("CLUSTER_DOMAIN", "cluster.local")
IMAGE_DIGEST = re.compile(r"@sha256:([0-9a-f]{64})\b")
_SECRET_MARKERS = ("TOKEN", "KEY", "SECRET", "PASSWORD")


@dataclass(frozen=True)
class TemplateSpec:
    atespace: str
    name: str
    workload: str
    filename: str
    fork: bool
    wait_seed: bool
    # Templates without a model CLI specify their command and environment.
    expected_cli: str | None
    expected_overlay_bytes: str | None
    expected_max_lifetime: int | None
    expected_probe_timeout: int
    pool_namespace: str | None = None
    expected_command: tuple[str, ...] = ()
    expected_env: tuple[tuple[str, str], ...] = ()


# Fixed in code, never read from the environment: the Job names the objects it
# creates and the principals it grants editor to, so a stray variable cannot
# redirect them.
ATESPACES: tuple[tuple[str, str], ...] = (
    ("factory-r-homelab", "user:system:serviceaccount:factory:author-runner"),
    ("factory-r-homelab-review", "user:system:serviceaccount:factory:reviewer-runner"),
    ("factory-r-homelab-planner", "user:system:serviceaccount:factory:author-runner"),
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
    ("factory-r-homelab-evaluator", "user:system:serviceaccount:factory:author-runner"),
    (
        "factory-r-homelab-replay-evaluator",
        "user:system:serviceaccount:factory:author-runner",
    ),
    # session-mesh creates, wakes and suspends the live-app actors.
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

# Additional role bindings for the scale-to-zero HPA actor census (read-only
# viewer for author-runner on Bosun atespaces and the live apps), interactive
# direct-ATE bridges, and the ate-bridge of session-mesh. The bridge is editor of
# the wakeable factory atespaces, because ResumeActor and SuspendActor need it
# (RFC 2 section 4.4). It is viewer of the other atespaces in
# projects/session-mesh/homelab/ate-bridge/chart/values.yaml.
EXTRA_ROLE_BINDINGS: tuple[tuple[str, str, str], ...] = (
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

TEMPLATES: tuple[TemplateSpec, ...] = (
    TemplateSpec(
        atespace="factory-r-homelab",
        name="coder-v2-r13",
        workload="coder-v2",
        filename="coder-v2",
        fork=True,
        wait_seed=True,
        expected_cli="codex",
        expected_overlay_bytes="8589934592",
        expected_max_lifetime=1800,
        expected_probe_timeout=20,
    ),
    TemplateSpec(
        atespace="factory-r-homelab",
        name="coder-v2-claude-r13",
        workload="coder-v2",
        filename="coder-v2-claude",
        fork=True,
        wait_seed=True,
        expected_cli="claude",
        expected_overlay_bytes="8589934592",
        expected_max_lifetime=1800,
        expected_probe_timeout=20,
    ),
    TemplateSpec(
        atespace="factory-r-homelab-review",
        name="reviewer-v2-r13",
        workload="reviewer-v2",
        filename="reviewer-v2",
        fork=True,
        wait_seed=True,
        expected_cli="codex",
        expected_overlay_bytes="4294967296",
        expected_max_lifetime=1200,
        expected_probe_timeout=20,
    ),
    TemplateSpec(
        atespace="factory-r-homelab-review",
        name="reviewer-v2-claude-r14",
        workload="reviewer-v2",
        filename="reviewer-v2-claude",
        fork=True,
        wait_seed=True,
        expected_cli="claude",
        expected_overlay_bytes="4294967296",
        expected_max_lifetime=1200,
        expected_probe_timeout=20,
    ),
    TemplateSpec(
        atespace="pilot-systrap",
        name="pilot-systrap-v2-r12",
        workload="pilot-systrap",
        filename="pilot-systrap-v2",
        fork=False,
        wait_seed=False,
        expected_cli="codex",
        expected_overlay_bytes=None,
        expected_max_lifetime=None,
        expected_probe_timeout=30,
    ),
    TemplateSpec(
        atespace="factory-r-homelab-planner",
        name="planner-v2-r3",
        workload="planner-v2",
        filename="planner-v2",
        fork=False,
        wait_seed=False,
        expected_cli="codex",
        expected_overlay_bytes=None,
        expected_max_lifetime=None,
        expected_probe_timeout=30,
    ),
    TemplateSpec(
        atespace="factory-fable",
        name="fable-v2-r3",
        workload="fable-v2",
        filename="fable-v2",
        fork=False,
        wait_seed=False,
        expected_cli="codex",
        expected_overlay_bytes=None,
        expected_max_lifetime=None,
        expected_probe_timeout=30,
    ),
    TemplateSpec(
        atespace="factory-arbiter",
        name="arbiter-v2-r3",
        workload="arbiter-v2",
        filename="arbiter-v2",
        fork=False,
        wait_seed=False,
        expected_cli="codex",
        expected_overlay_bytes=None,
        expected_max_lifetime=None,
        expected_probe_timeout=30,
    ),
    TemplateSpec(
        atespace="factory-memory-audit",
        name="memory-audit-v2-r3",
        workload="memory-audit-v2",
        filename="memory-audit-v2",
        fork=False,
        wait_seed=False,
        expected_cli="codex",
        expected_overlay_bytes=None,
        expected_max_lifetime=None,
        expected_probe_timeout=30,
    ),
    TemplateSpec(
        atespace="storyboard-agent",
        name="storyboard-agent-v2-r3",
        workload="storyboard-agent-v2",
        filename="storyboard-agent-v2",
        fork=False,
        wait_seed=False,
        expected_cli="codex",
        expected_overlay_bytes=None,
        expected_max_lifetime=None,
        expected_probe_timeout=30,
    ),
    TemplateSpec(
        atespace="factory-intsec",
        name="intsec-v2-r3",
        workload="intsec-v2",
        filename="intsec-v2",
        fork=False,
        wait_seed=False,
        expected_cli="claude",
        expected_overlay_bytes=None,
        expected_max_lifetime=None,
        expected_probe_timeout=30,
    ),
    TemplateSpec(
        atespace="factory-r-homelab",
        name="coder-v2-systrap-r4",
        workload="coder-v2-systrap",
        filename="coder-v2-systrap",
        fork=False,
        wait_seed=False,
        expected_cli="codex",
        expected_overlay_bytes=None,
        expected_max_lifetime=None,
        expected_probe_timeout=30,
    ),
    TemplateSpec(
        atespace="factory-r-homelab",
        name="coder-v2-systrap-claude-r4",
        workload="coder-v2-systrap",
        filename="coder-v2-systrap-claude",
        fork=False,
        wait_seed=False,
        expected_cli="claude",
        expected_overlay_bytes=None,
        expected_max_lifetime=None,
        expected_probe_timeout=30,
    ),
    TemplateSpec(
        atespace="factory-r-homelab-review",
        name="reviewer-v2-systrap-r4",
        workload="reviewer-v2-systrap",
        filename="reviewer-v2-systrap",
        fork=False,
        wait_seed=False,
        expected_cli="codex",
        expected_overlay_bytes=None,
        expected_max_lifetime=None,
        expected_probe_timeout=30,
    ),
    TemplateSpec(
        atespace="factory-r-homelab-review",
        name="reviewer-v2-systrap-claude-r4",
        workload="reviewer-v2-systrap",
        filename="reviewer-v2-systrap-claude",
        fork=False,
        wait_seed=False,
        expected_cli="claude",
        expected_overlay_bytes=None,
        expected_max_lifetime=None,
        expected_probe_timeout=30,
    ),
    TemplateSpec(
        atespace="factory-r-homelab-orchestrator",
        name="orchestrator-v2-r5",
        workload="orchestrator-v2",
        filename="orchestrator-v2",
        fork=False,
        wait_seed=False,
        expected_cli="claude",
        expected_overlay_bytes=None,
        expected_max_lifetime=None,
        expected_probe_timeout=30,
    ),
    TemplateSpec(
        atespace="factory-r-homelab-factory-orchestrator",
        name="factory-orchestrator-v2-r5",
        workload="orchestrator-v2",
        filename="factory-orchestrator-v2",
        fork=False,
        wait_seed=False,
        expected_cli="claude",
        expected_overlay_bytes=None,
        expected_max_lifetime=None,
        expected_probe_timeout=30,
    ),
    TemplateSpec(
        atespace="factory-r-homelab-evaluator",
        name="evaluator-v2-r4",
        workload="evaluator-v2",
        filename="evaluator-v2",
        fork=False,
        wait_seed=False,
        expected_cli=None,
        expected_overlay_bytes=None,
        expected_max_lifetime=None,
        expected_probe_timeout=30,
        expected_command=("/usr/local/bin/turn-agent", "--mode=direct"),
        expected_env=(
            ("TURN_AGENT_WORKSPACE", "/workspace"),
            ("TURN_AGENT_WORK", "/work"),
            (
                "FACTORY_ARTIFACTS_URL",
                f"http://factory-artifacts.factory.svc.{CLUSTER_DOMAIN}:8080",
            ),
            ("NODE_EXTRA_CA_CERTS", "/etc/substrate/ca/egress-mitm.crt"),
        ),
    ),
    TemplateSpec(
        atespace="t3-operator",
        name="t3-operator-r5",
        workload="t3-operator",
        filename="t3-operator",
        fork=False,
        wait_seed=False,
        expected_cli="claude",
        expected_overlay_bytes=None,
        expected_max_lifetime=None,
        expected_probe_timeout=30,
        pool_namespace="t3-operator",
    ),
    TemplateSpec(
        atespace="live-apps",
        name="live-app-r4",
        workload="live-apps",
        filename="live-app",
        fork=False,
        wait_seed=False,
        expected_cli=None,
        expected_overlay_bytes=None,
        expected_max_lifetime=None,
        expected_probe_timeout=30,
        pool_namespace="live-apps",
        expected_command=(
            "/usr/bin/node",
            "/app/projects/live-app/server.runfiles/_main/projects/live-app/server.mjs",
        ),
        expected_env=(
            ("LIVE_APP_PORT", "80"),
            ("LIVE_APP_DIR", "/data/app"),
            ("LIVE_APP_DATA_DIR", "/data/state"),
            ("LIVE_APP_REQUIRE_MESH_HEADERS", "true"),
            ("LIVE_APP_ALLOW_ALL_ADMIN", "true"),
            ("LIVE_APP_EGRESS_AUTH_PLACEHOLDER", "true"),
        ),
    ),
    TemplateSpec(
        atespace="bosun-apps",
        name="bosun-app-r1",
        workload="bosun-apps",
        filename="bosun-app",
        fork=False,
        wait_seed=False,
        expected_cli=None,
        expected_overlay_bytes=None,
        expected_max_lifetime=None,
        expected_probe_timeout=30,
        pool_namespace="bosun-apps",
        expected_command=(
            "/usr/bin/node",
            "/app/projects/live-app/server.runfiles/_main/projects/live-app/server.mjs",
        ),
        expected_env=(
            ("LIVE_APP_PORT", "80"),
            ("LIVE_APP_DIR", "/data/app"),
            ("LIVE_APP_DATA_DIR", "/data/state"),
            ("LIVE_APP_REQUIRE_MESH_HEADERS", "true"),
            ("LIVE_APP_ALLOW_ALL_ADMIN", "false"),
            ("LIVE_APP_ADMIN_GROUPS", "authentik Admins,mesh-zone:bosun_bridge"),
            ("LIVE_APP_ALLOW_MEMBER_LLM", "false"),
        ),
    ),
    TemplateSpec(
        atespace="factory-discord-agent",
        name="bosun-r3",
        workload="bosun",
        filename="bosun",
        fork=False,
        wait_seed=False,
        expected_cli="claude",
        expected_overlay_bytes=None,
        expected_max_lifetime=None,
        expected_probe_timeout=30,
        pool_namespace="factory-discord-agent",
    ),
    TemplateSpec(
        atespace="factory-discord-operator",
        name="bosun-operator-r4",
        workload="bosun-operator",
        filename="bosun-operator",
        fork=False,
        wait_seed=False,
        expected_cli="claude",
        expected_overlay_bytes=None,
        expected_max_lifetime=None,
        expected_probe_timeout=30,
        pool_namespace="factory-discord-operator",
    ),
    TemplateSpec(
        atespace="discord-1501965852042330302",
        name="homelab-r3",
        workload="homelab",
        filename="homelab",
        fork=False,
        wait_seed=False,
        expected_cli="claude",
        expected_overlay_bytes=None,
        expected_max_lifetime=None,
        expected_probe_timeout=30,
        pool_namespace="discord-1501965852042330302",
    ),
    TemplateSpec(
        atespace="discord-explorer",
        name="explorer-r3",
        workload="explorer",
        filename="explorer",
        fork=False,
        wait_seed=False,
        expected_cli="claude",
        expected_overlay_bytes=None,
        expected_max_lifetime=None,
        expected_probe_timeout=30,
        pool_namespace="discord-explorer",
    ),
    TemplateSpec(
        atespace="discord-unsafe",
        name="unsafe-r3",
        workload="unsafe",
        filename="unsafe",
        fork=False,
        wait_seed=False,
        expected_cli="claude",
        expected_overlay_bytes=None,
        expected_max_lifetime=None,
        expected_probe_timeout=30,
        pool_namespace="discord-unsafe",
    ),
)

# Superseded v2 templates. Each one is retired before its replacement is created,
# so old seeds stop consuming worker slots. Never names any v1 template.
# A template without a seed uses no worker slot, so its old revision stays: runs in
# flight and the consumers that did not roll out yet still name it.
RETIRED_TEMPLATES: tuple[tuple[str, str], ...] = (
    ("factory-r-homelab", "coder-v2"),
    ("factory-r-homelab", "coder-v2-claude"),
    ("factory-r-homelab-review", "reviewer-v2"),
    ("pilot-systrap", "pilot-systrap-v2"),
    ("factory-r-homelab", "coder-v2-r2"),
    ("factory-r-homelab", "coder-v2-claude-r2"),
    ("factory-r-homelab-review", "reviewer-v2-r2"),
    ("pilot-systrap", "pilot-systrap-v2-r2"),
    ("factory-r-homelab", "coder-v2-r3"),
    ("factory-r-homelab", "coder-v2-claude-r3"),
    ("factory-r-homelab-review", "reviewer-v2-r3"),
    ("pilot-systrap", "pilot-systrap-v2-r3"),
    ("factory-r-homelab", "coder-v2-r4"),
    ("factory-r-homelab", "coder-v2-claude-r4"),
    ("factory-r-homelab-review", "reviewer-v2-r4"),
    ("pilot-systrap", "pilot-systrap-v2-r4"),
    ("factory-r-homelab", "coder-v2-r5"),
    ("factory-r-homelab", "coder-v2-claude-r5"),
    ("factory-r-homelab-review", "reviewer-v2-r5"),
    ("factory-r-homelab-review", "reviewer-v2-claude-r5"),
    ("pilot-systrap", "pilot-systrap-v2-r5"),
    ("factory-r-homelab", "coder-v2-r6"),
    ("factory-r-homelab", "coder-v2-claude-r6"),
    ("factory-r-homelab-review", "reviewer-v2-r6"),
    ("factory-r-homelab-review", "reviewer-v2-claude-r6"),
    ("pilot-systrap", "pilot-systrap-v2-r6"),
    ("factory-r-homelab", "coder-v2-r7"),
    ("factory-r-homelab", "coder-v2-claude-r7"),
    ("factory-r-homelab-review", "reviewer-v2-r7"),
    ("factory-r-homelab-review", "reviewer-v2-claude-r7"),
    ("pilot-systrap", "pilot-systrap-v2-r7"),
    ("factory-r-homelab", "coder-v2-r8"),
    ("factory-r-homelab", "coder-v2-claude-r8"),
    ("factory-r-homelab-review", "reviewer-v2-r8"),
    ("factory-r-homelab-review", "reviewer-v2-claude-r8"),
    ("pilot-systrap", "pilot-systrap-v2-r8"),
    ("factory-r-homelab", "coder-v2-r9"),
    ("factory-r-homelab", "coder-v2-claude-r9"),
    ("factory-r-homelab-review", "reviewer-v2-r9"),
    ("factory-r-homelab-review", "reviewer-v2-claude-r9"),
    ("pilot-systrap", "pilot-systrap-v2-r9"),
    ("factory-r-homelab", "coder-v2-r10"),
    ("factory-r-homelab", "coder-v2-claude-r10"),
    ("factory-r-homelab-review", "reviewer-v2-r10"),
    ("factory-r-homelab-review", "reviewer-v2-claude-r10"),
    ("pilot-systrap", "pilot-systrap-v2-r10"),
    ("factory-r-homelab", "coder-v2-r11"),
    ("factory-r-homelab", "coder-v2-claude-r11"),
    ("factory-r-homelab-review", "reviewer-v2-r11"),
    ("factory-r-homelab-review", "reviewer-v2-claude-r11"),
    ("pilot-systrap", "pilot-systrap-v2-r11"),
    ("factory-r-homelab-review", "reviewer-v2-claude-r12"),
    ("factory-r-homelab", "coder-v2-r12"),
    ("factory-r-homelab", "coder-v2-claude-r12"),
    ("factory-r-homelab-review", "reviewer-v2-r12"),
    ("factory-r-homelab-review", "reviewer-v2-claude-r13"),
    ("factory-r-homelab-planner", "planner-v2"),
    ("factory-intsec", "intsec-v2"),
    ("live-apps", "live-app-r1"),
    ("live-apps", "live-app-r2"),
    ("live-apps", "live-app-r3"),
)

# Only the warm KVM pools must have ACTIVE workers before provisioning;
# pilot-systrap is scale-to-zero Systrap.
KVM_POOLS: tuple[str, ...] = ("coder-v2", "reviewer-v2")


def log(**fields: object) -> None:
    stamp = datetime.now(UTC).strftime("%Y-%m-%dT%H:%M:%SZ")
    parts = [f"ts={stamp}"] + [f"{k}={v}" for k, v in fields.items()]
    print("PROVISION " + " ".join(parts), flush=True)


class Failed(Exception):
    pass


def ate(*args: str) -> subprocess.CompletedProcess:
    # --preview sends the Ate-Preview-Allowed header, which fork templates need.
    cmd = [
        str(ATE_BIN),
        "--endpoint",
        ENDPOINT,
        "--token-file",
        TOKEN_FILE,
        "--preview",
        *args,
    ]
    try:
        return subprocess.run(
            cmd, capture_output=True, text=True, timeout=CALL_TIMEOUT, check=False
        )
    except subprocess.TimeoutExpired as err:
        raise Failed(f"{' '.join(args)}: no answer in {CALL_TIMEOUT}s") from err
    except OSError as err:
        raise Failed(f"{ATE_BIN}: {err}") from err


def delete_retired_template(
    atespace: str, name: str, limit: float = 180.0, poll: float = POLL
) -> None:
    """Delete a retired ActorTemplate, retrying transient Aborted seed races."""
    start = time.monotonic()
    while True:
        done = ate("delete", "actor-template", name, "-a", atespace)
        if done.returncode == 0:
            return
        combined = f"{done.stderr or ''}\n{done.stdout or ''}"
        if "NotFound" in combined or "not found" in combined.lower():
            return
        transient = (
            "another operation is in progress" in combined
            or "code = Aborted" in combined
        )
        if transient and (time.monotonic() - start) <= limit:
            log(
                step="retire_template",
                result="retry_aborted",
                atespace=atespace,
                template=name,
                elapsed=f"{time.monotonic() - start:.0f}",
            )
            time.sleep(poll)
            continue
        log(
            event="call_failed",
            args=repr(f"delete actor-template {name} -a {atespace}"),
            code=done.returncode,
        )
        for line in (done.stderr or done.stdout).strip().splitlines()[-8:]:
            log(event="call_output", line=repr(line))
        raise Failed(
            f"delete actor-template {name} -a {atespace}: exit {done.returncode}"
        )


def ate_ok(*args: str) -> subprocess.CompletedProcess:
    done = ate(*args)
    if done.returncode != 0:
        log(event="call_failed", args=repr(" ".join(args)), code=done.returncode)
        for line in (done.stderr or done.stdout).strip().splitlines()[-8:]:
            log(event="call_output", line=repr(line))
        raise Failed(f"{' '.join(args)}: exit {done.returncode}")
    return done


def walk(node: object):
    """Yield every dict in a JSON value."""
    if isinstance(node, dict):
        yield node
        for value in node.values():
            yield from walk(value)
    elif isinstance(node, list):
        for item in node:
            yield from walk(item)


def first(node: object, key: str) -> object:
    for item in walk(node):
        if key in item:
            return item[key]
    return None


def read_file(path: Path) -> str:
    try:
        return path.read_text()
    except OSError as err:
        raise Failed(f"{path}: {err.strerror or err}") from err


def parse_json(text: str, what: str) -> object:
    """JSON from a kubectl-ate answer or config file."""
    try:
        return json.loads(text)
    except ValueError as err:
        raise Failed(f"{what}: not JSON: {text[:200]!r}") from err


# A read that fails is tried again: one blip of the API must not fail a Job
# that runs once. Writes are never retried blind.
GET_TRIES = 3


def get_json(*args: str) -> object:
    last = Failed(f"{' '.join(args)}: no attempt was made")
    for attempt in range(GET_TRIES):
        if attempt:
            time.sleep(POLL)
        try:
            done = ate_ok(*args, "-o", "json")
            return parse_json(done.stdout, " ".join(args))
        except Failed as err:
            last = err
            log(event="get_retry", args=repr(" ".join(args)), attempt=attempt + 1)
    raise last


def wait_for(what: str, limit: float, ready, detail=None) -> float:
    """Poll `ready` until it is true or `limit` seconds pass."""
    start = time.monotonic()
    next_note = start + 60
    last_error = ""
    while True:
        try:
            if ready():
                return time.monotonic() - start
        except Failed as err:
            last_error = str(err)
        now = time.monotonic()
        if now - start > limit:
            tail = f" (last error: {last_error})" if last_error else ""
            raise Failed(f"{what}: not ready after {limit:.0f}s{tail}")
        if now >= next_note:
            next_note = now + 60
            try:
                seen = repr(detail() if detail else "")
            except Failed as err:
                seen = repr(f"unreadable: {err}")
            log(
                event="waiting",
                what=repr(what),
                elapsed=f"{now - start:.0f}",
                seen=seen,
                last_error=repr(last_error),
            )
        time.sleep(POLL)


# --- pure helpers (tested without a cluster) -------------------------------


def image_digests(text: str) -> set[str]:
    return set(IMAGE_DIGEST.findall(text))


def template_is_pinned(text: str) -> bool:
    """The template names its image by a real digest, not all zeros."""
    found = image_digests(text)
    return bool(found) and all(set(d) != {"0"} for d in found)


def fixed_command_checks(spec: TemplateSpec, text: str) -> list[str]:
    """Validate the command and environment of a template without a model CLI."""
    if not spec.expected_command or not spec.expected_env:
        return [f"{spec.name}: a template without a CLI needs a command and env"]
    problems: list[str] = []
    if spec.workload == "evaluator-v2":
        env = "".join(
            f"      - name: {name}\n        value: {value}\n"
            for name, value in spec.expected_env
        )
        if f"    env:\n{env}    volumeMounts:" not in text:
            problems.append(f"{spec.name}: unexpected evaluator environment")
    elif "turn-agent" in text or "TURN_AGENT_" in text:
        problems.append(f"{spec.name}: a server template must not run turn-agent")
    command = "".join(rf"\s+- {re.escape(arg)}\n" for arg in spec.expected_command)
    if not re.search(rf"(?m)^    command:\n{command}    env:$", text):
        problems.append(
            f"{spec.name}: command is not {' '.join(spec.expected_command)}"
        )
    for name, value in spec.expected_env:
        if not re.search(
            rf'(?m)^\s+- name: {re.escape(name)}\n\s+value: "?{re.escape(value)}"?$',
            text,
        ):
            problems.append(f"{spec.name}: env {name} is not {value}")
    return problems


def template_checks(spec: TemplateSpec, text: str) -> list[str]:
    """Validate required fields on a template YAML before calling the API."""
    problems: list[str] = []
    if not template_is_pinned(text):
        problems.append(f"{spec.name}: the image has no real sha256 digest")
    if not re.search(rf"(?m)^  atespace: {re.escape(spec.atespace)}$", text):
        problems.append(f"{spec.name}: metadata.atespace is not {spec.atespace}")
    if not re.search(rf"(?m)^  name: {re.escape(spec.name)}$", text):
        problems.append(f"{spec.name}: metadata.name is not {spec.name}")

    required: list[tuple[str, str]] = []
    if spec.pool_namespace is not None:
        required.extend(
            [
                (
                    rf"(?m)^\s+ate\.dev/worker-pool-name: {re.escape(spec.workload)}$",
                    f"workerSelector ate.dev/worker-pool-name is not {spec.workload}",
                ),
                (
                    rf"(?m)^\s+ate\.dev/worker-pool-namespace: {re.escape(spec.pool_namespace)}$",
                    f"workerSelector ate.dev/worker-pool-namespace is not {spec.pool_namespace}",
                ),
            ]
        )
    else:
        required.append(
            (
                rf"(?m)^\s+workload: {re.escape(spec.workload)}$",
                f"workerSelector workload is not {spec.workload}",
            )
        )
    if spec.expected_cli is not None:
        mode_arg = "--mode=seed" if spec.fork else "--mode=direct"
        required.extend(
            [
                (
                    r"(?m)^\s+- /usr/local/bin/turn-agent$",
                    "command is not /usr/local/bin/turn-agent",
                ),
                (
                    rf"(?m)^\s+- {re.escape(mode_arg)}$",
                    f"command does not pass {mode_arg}",
                ),
                (
                    r"(?m)^\s+- name: TURN_AGENT_WORKSPACE$",
                    "TURN_AGENT_WORKSPACE env is missing",
                ),
                (r"(?m)^\s+- name: TURN_AGENT_WORK$", "TURN_AGENT_WORK env is missing"),
                (r"(?m)^\s+- name: TURN_AGENT_CLI$", "TURN_AGENT_CLI env is missing"),
                (
                    rf"(?m)^\s+value: {re.escape(spec.expected_cli)}$",
                    f"TURN_AGENT_CLI value is not {spec.expected_cli}",
                ),
                (
                    r"(?m)^\s+- name: FACTORY_ARTIFACTS_URL$",
                    "FACTORY_ARTIFACTS_URL env is missing",
                ),
            ]
        )
    else:
        problems.extend(fixed_command_checks(spec, text))
    required.extend(
        [
            (
                r"(?m)^\s+- name: NODE_EXTRA_CA_CERTS$",
                "NODE_EXTRA_CA_CERTS env is missing",
            ),
            (
                r"(?m)^\s+value: /etc/substrate/ca/egress-mitm\.crt$",
                "NODE_EXTRA_CA_CERTS does not point at /etc/substrate/ca/egress-mitm.crt",
            ),
            (
                r"(?m)^\s+mountPath: /etc/substrate/ca$",
                "trustBundle volume is not mounted at /etc/substrate/ca",
            ),
            (
                r"(?m)^\s+- egress-mitm\.ate\.dev$",
                "egress-mitm.ate.dev trust bundle is missing",
            ),
            (
                r"(?m)^\s+path: egress-mitm\.crt$",
                "trustBundle path is not egress-mitm.crt",
            ),
            (r"(?m)^\s+path: /healthz$", "wakeupProbe path is not /healthz"),
            (r"(?m)^\s+port: 80$", "wakeupProbe port is not 80"),
            (
                rf"(?m)^\s+timeoutSeconds: {spec.expected_probe_timeout}$",
                f"wakeupProbe timeoutSeconds is not {spec.expected_probe_timeout}",
            ),
            (
                r"(?m)^\s+mode: GOLDEN_SNAPSHOT_MODE_DISABLED$",
                "golden snapshots are not disabled",
            ),
        ]
    )
    if spec.fork:
        required.extend(
            [
                (
                    r"(?m)^\s+mode: FORK_MODE_SEED_AND_FORK$",
                    "forkConfig.mode is not FORK_MODE_SEED_AND_FORK",
                ),
                (r"(?m)^\s+singleUse: true$", "singleUse is not true"),
                (
                    r"(?m)^\s+egress: FORK_EGRESS_GATEWAY$",
                    "egress is not FORK_EGRESS_GATEWAY",
                ),
                (
                    rf"(?m)^\s+maxLifetimeSeconds: {spec.expected_max_lifetime}$",
                    f"maxLifetimeSeconds is not {spec.expected_max_lifetime}",
                ),
                (
                    r"(?m)^\s+- name: ATE_FORK_ROOT_OVERLAY_BYTES$",
                    "ATE_FORK_ROOT_OVERLAY_BYTES env is missing",
                ),
                (
                    rf'(?m)^\s+value: "{re.escape(str(spec.expected_overlay_bytes))}"$',
                    f"ATE_FORK_ROOT_OVERLAY_BYTES is not {spec.expected_overlay_bytes}",
                ),
            ]
        )
    else:
        if re.search(r"(?m)^forkConfig:", text):
            problems.append(f"{spec.name}: Systrap template must not set forkConfig")
        if "ATE_FORK_ROOT_OVERLAY_BYTES" in text:
            problems.append(
                f"{spec.name}: Systrap template must not set ATE_FORK_ROOT_OVERLAY_BYTES"
            )

    for pattern, why in required:
        if not re.search(pattern, text):
            problems.append(f"{spec.name}: {why}")
    return problems


def template_json_problems(spec: TemplateSpec, text: str, desired: dict) -> list[str]:
    """Ensure the JSON comparison copy agrees with the YAML create copy."""
    problems: list[str] = []
    containers = desired.get("containers") or []
    images = {c.get("image", "") for c in containers}
    if image_digests(" ".join(images)) != image_digests(text):
        problems.append(f"{spec.name}: json and yaml name different images")
    meta = desired.get("metadata") or {}
    if meta.get("name") != spec.name:
        problems.append(f"{spec.name}: json metadata.name is not {spec.name}")
    if meta.get("atespace") != spec.atespace:
        problems.append(f"{spec.name}: json metadata.atespace is not {spec.atespace}")
    selector = (desired.get("workerSelector") or {}).get("matchLabels") or {}
    if spec.pool_namespace is not None:
        if selector.get("ate.dev/worker-pool-name") != spec.workload:
            problems.append(
                f"{spec.name}: json workerSelector ate.dev/worker-pool-name is not {spec.workload}"
            )
        if selector.get("ate.dev/worker-pool-namespace") != spec.pool_namespace:
            problems.append(
                f"{spec.name}: json workerSelector ate.dev/worker-pool-namespace is not {spec.pool_namespace}"
            )
    elif selector.get("workload") != spec.workload:
        problems.append(
            f"{spec.name}: json workerSelector workload is not {spec.workload}"
        )
    has_fork = "forkConfig" in desired and desired["forkConfig"] is not None
    if has_fork != spec.fork:
        problems.append(f"{spec.name}: json forkConfig presence mismatch")
    for container in containers:
        for env in container.get("env") or []:
            name = str(env.get("name") or "")
            if any(marker in name.upper() for marker in _SECRET_MARKERS):
                problems.append(f"{spec.name}: env {name} is named like a secret")
    return problems


def policy_with_role(current: object, role: str, member: str) -> tuple[dict, bool]:
    """Return the policy manifest holding `member` in `role`, and whether it changed."""
    meta = (first(current, "metadata") or {}) if current else {}
    bindings = []
    for b in (first(current, "bindings") or []) if current else []:
        if isinstance(b, dict) and "role" in b:
            bindings.append(
                {"role": b["role"], "members": list(b.get("members") or [])}
            )
    changed = True
    for b in bindings:
        if b["role"] == role and member in b["members"]:
            changed = False
            break
    else:
        for b in bindings:
            if b["role"] == role:
                b["members"].append(member)
                break
        else:
            bindings.append({"role": role, "members": [member]})
    manifest: dict = {"bindings": bindings}
    if current and meta.get("uid"):
        manifest["metadata"] = {
            "uid": meta["uid"],
            "version": meta.get("version", "0"),
        }
    return manifest, changed


def policy_with_editor(current: object, member: str) -> tuple[dict, bool]:
    """Return the policy manifest holding `member` as editor, and whether it changed."""
    return policy_with_role(current, "editor", member)


def template_diff(existing: object, desired: object, path: str = "") -> list[str]:
    """Paths where the stored template differs from the desired one."""
    here = path or "."
    if isinstance(desired, dict):
        if not isinstance(existing, dict):
            return [here]
        out: list[str] = []
        for key, want in desired.items():
            if key not in existing:
                out.append(f"{path}.{key}")
            else:
                out += template_diff(existing[key], want, f"{path}.{key}")
        if path == "" and "forkConfig" not in desired and existing.get("forkConfig"):
            out.append(".forkConfig")
        return out
    if isinstance(desired, list):
        if not isinstance(existing, list) or len(existing) != len(desired):
            return [here]
        out = []
        for i, (have, want) in enumerate(zip(existing, desired)):
            out += template_diff(have, want, f"{path}[{i}]")
        return out
    return [] if str(existing) == str(desired) else [here]


# --- cluster steps ----------------------------------------------------------

_NOT_FOUND = re.compile(r"not ?found|does not exist|no such", re.IGNORECASE)


def read_object(*args: str) -> object | None:
    """One object from `kubectl ate get ... -o json`, or None when absent."""
    last = Failed(f"{' '.join(args)}: no attempt was made")
    for attempt in range(GET_TRIES):
        if attempt:
            time.sleep(POLL)
        done = ate(*args, "-o", "json")
        if done.returncode == 0:
            if not done.stdout.strip():
                return None
            try:
                return parse_json(done.stdout, " ".join(args))
            except Failed as err:
                last = err
        else:
            text = (done.stderr or done.stdout).strip()
            if _NOT_FOUND.search(text):
                return None
            last = Failed(f"{' '.join(args)}: exit {done.returncode}: {text[-200:]}")
        log(event="get_retry", args=repr(" ".join(args)), attempt=attempt + 1)
    raise last


def atespace_exists(atespace: str) -> bool:
    return read_object("get", "atespace", atespace) is not None


def policy_json(atespace: str) -> object | None:
    return read_object("get", "access-policy", "-a", atespace)


def template_json(atespace: str, name: str) -> object | None:
    return read_object("get", "actor-template", name, "-a", atespace)


def pool_workers(pool: str) -> list[dict]:
    data = get_json("get", "workers", "--sandbox-class", "gvisor")
    return [
        w for w in walk(data) if pool in (w.get("workerPool"), w.get("worker_pool"))
    ]


def seed_running(pool: str, atespace: str, uid: str) -> bool:
    """True when an ACTIVE worker in `pool` reports a RUNNING seed for `uid`."""
    for worker in pool_workers(pool):
        if str(first(worker, "state")) != "WORKER_STATE_ACTIVE":
            continue
        for seed in first(worker, "seeds") or []:
            actor = seed.get("seedActor") or {}
            if actor.get("atespace") != atespace or seed.get("templateUid") != uid:
                continue
            seed_name = str(actor.get("name") or "")
            if not seed_name:
                return True
            actor_obj = read_object("get", "actor", seed_name, "-a", atespace)
            if (
                actor_obj is not None
                and str(first(actor_obj, "state")) == "ACTOR_STATE_RUNNING"
            ):
                return True
    return False


def seed_state(pool: str, atespace: str) -> list[str]:
    """Progress summary: each pool worker's state and its seeds in `atespace`."""
    return [
        f"{first(w, 'state')} seeds={len([x for x in first(w, 'seeds') or [] if (x.get('seedActor') or {}).get('atespace') == atespace])}"
        for w in pool_workers(pool)
    ]


def render_template_text(text: str) -> str:
    """Expand ${CLUSTER_DOMAIN} to the configured cluster DNS suffix."""
    return text.replace("${CLUSTER_DOMAIN}", CLUSTER_DOMAIN)


def load_and_validate_templates(
    config_dir: Path,
) -> list[tuple[TemplateSpec, str, dict]]:
    loaded: list[tuple[TemplateSpec, str, dict]] = []
    problems: list[str] = []
    for spec in TEMPLATES:
        yaml_path = config_dir / f"{spec.filename}.yaml"
        json_path = config_dir / f"{spec.filename}.json"
        text = render_template_text(read_file(yaml_path))
        desired = parse_json(render_template_text(read_file(json_path)), json_path.name)
        if not isinstance(desired, dict) or not isinstance(
            desired.get("metadata"), dict
        ):
            raise Failed(f"{json_path.name}: no metadata")
        problems.extend(template_checks(spec, text))
        problems.extend(template_json_problems(spec, text, desired))
        loaded.append((spec, text, desired))
    if problems:
        for p in problems:
            log(event="error", message=repr(p))
        raise Failed(f"template validation failed ({len(problems)} error(s))")
    return loaded


def apply(config_dir: Path, workdir: Path) -> None:
    loaded = load_and_validate_templates(config_dir)

    for pool in KVM_POOLS:
        waited = wait_for(
            f"an ACTIVE {pool} worker",
            WORKER_WAIT,
            lambda p=pool: (
                "WORKER_STATE_ACTIVE"
                in [str(first(w, "state")) for w in pool_workers(p)]
            ),
        )
        log(step="worker", pool=pool, result="active", seconds=f"{waited:.1f}")

    for atespace, editor in ATESPACES:
        if atespace_exists(atespace):
            log(step="atespace", result="exists", atespace=atespace)
        else:
            ate_ok("create", "atespace", atespace)
            log(step="atespace", result="created", atespace=atespace)

        current = policy_json(atespace)
        manifest, changed = policy_with_editor(current, editor)
        if not changed:
            log(step="access_policy", result="exists", atespace=atespace, editor=editor)
        else:
            path = workdir / f"policy-{atespace}.json"
            path.write_text(json.dumps(manifest))
            verb = "update" if current else "create"
            ate_ok(verb, "access-policy", "-a", atespace, "-f", str(path))
            log(
                step="access_policy",
                result=f"{verb}d",
                atespace=atespace,
                editor=editor,
            )

    for atespace, role, member in EXTRA_ROLE_BINDINGS:
        current = policy_json(atespace)
        manifest, changed = policy_with_role(current, role, member)
        if not changed:
            log(
                step="access_policy",
                result="exists",
                atespace=atespace,
                role=role,
                member=member,
            )
        else:
            path = workdir / f"policy-{atespace}-{role}.json"
            path.write_text(json.dumps(manifest))
            verb = "update" if current else "create"
            ate_ok(verb, "access-policy", "-a", atespace, "-f", str(path))
            log(
                step="access_policy",
                result=f"{verb}d",
                atespace=atespace,
                role=role,
                member=member,
            )

    for retired_ns, retired_name in RETIRED_TEMPLATES:
        if template_json(retired_ns, retired_name) is not None:
            delete_retired_template(retired_ns, retired_name)
            log(
                step="retire_template",
                result="deleted",
                atespace=retired_ns,
                template=retired_name,
            )

    template_uids: list[tuple[TemplateSpec, str]] = []
    for spec, yaml_text, desired in loaded:
        existing = template_json(spec.atespace, spec.name)
        if existing is None:
            rendered_path = workdir / f"{spec.filename}.yaml"
            rendered_path.write_text(yaml_text)
            ate_ok("create", "actor-template", "-f", str(rendered_path))
            log(
                step="template",
                result="created",
                atespace=spec.atespace,
                template=spec.name,
            )
            existing = template_json(spec.atespace, spec.name)
        else:
            differs = template_diff(existing, desired)
            if differs:
                raise Failed(
                    f"template {spec.atespace}/{spec.name} exists and differs at "
                    f"{', '.join(differs[:8])}: replace it blue/green with a new "
                    "template name, never in place"
                )
            log(
                step="template",
                result="exists",
                atespace=spec.atespace,
                template=spec.name,
            )
        uid = str(first(first(existing or {}, "metadata") or {}, "uid") or "")
        if not uid:
            raise Failed(f"actor-template {spec.atespace}/{spec.name}: no metadata.uid")
        template_uids.append((spec, uid))

    for spec, uid in template_uids:
        if not spec.wait_seed:
            log(
                step="seed",
                result="skipped",
                reason="systrap_scale_to_zero",
                atespace=spec.atespace,
                template=spec.name,
            )
            continue
        seconds = wait_for(
            f"a RUNNING {spec.atespace}/{spec.name} seed on {spec.workload}",
            SEED_WAIT,
            lambda p=spec.workload, a=spec.atespace, u=uid: seed_running(p, a, u),
            lambda p=spec.workload, a=spec.atespace: seed_state(p, a),
        )
        log(
            step="seed",
            result="ready",
            atespace=spec.atespace,
            template=spec.name,
            pool=spec.workload,
            seconds=f"{seconds:.1f}",
            template_uid=uid,
        )


def main() -> int:
    log(
        event="start",
        endpoint=ENDPOINT,
        atespaces=",".join(ns for ns, _ in ATESPACES),
        templates=",".join(f"{t.atespace}/{t.name}" for t in TEMPLATES),
        kvm_pools=",".join(KVM_POOLS),
    )
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(143))
    status = "fail"
    try:
        apply(CONFIG_DIR, Path(os.environ.get("WORK_DIR", "/work")))
        status = "ok"
    except Failed as err:
        log(event="error", message=repr(str(err)))
    log(event="summary", result=status)
    return 0 if status == "ok" else 1


if __name__ == "__main__":
    sys.exit(main())
