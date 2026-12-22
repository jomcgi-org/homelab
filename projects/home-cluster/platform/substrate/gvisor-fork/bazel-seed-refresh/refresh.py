"""Refresh the warm Bazel RBE ActorTemplate when main's seed digest changes.

Runs every 15 minutes in CronJob/bazel-seed-refresh as ate-system/ate-client
with the fork kubectl-ate CLI (fork-78f4530f5f4b, ATE_FORK_ALLOW_LOOPBACK=1).

Flow:
  1. Resolve ghcr.io/jomcgi-org/homelab/bazel-seed:main to its sha256 digest
     via GHCR's OCI registry API (using the mounted read-only dockerconfigjson
     credential or anonymous token exchange).
  2. Ensure atespace `bazel-rbe` exists (idempotent).
  3. Desired template name is `bazel-rbe-<digest[:12]>`.
     If that template already exists, has a RUNNING seed on WorkerPool/bazel-rbe,
     and no stale `bazel-rbe-*` templates remain, exit 0 immediately (~1s no-op).
  4. Wait for an ACTIVE worker on WorkerPool/bazel-rbe.
  5. Prune any excess stale `bazel-rbe-*` templates before warming the new one,
     keeping at most one currently-running stale template for blue/green
     rollover so piled-up templates from an outage cannot fill worker capacity
     and deadlock seed creation.
  6. Create `bazel-rbe-<digest[:12]>` (blue/green alongside the kept seed;
     2 CPU / 2 GiB seed limits fit two seeds plus an active child inside each
     6 CPU / 10 GiB worker pod across the 2-replica pool).
  7. Wait for every ACTIVE worker in `bazel-rbe` to report ACTOR_STATE_RUNNING.
  8. Retire (delete) any remaining older `bazel-rbe-*` ActorTemplate in `bazel-rbe`.
"""

from __future__ import annotations

import base64
import hashlib
import json
import os
import re
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from datetime import UTC, datetime
from pathlib import Path

ATE_BIN = Path(os.environ.get("ATE_BIN", "/cli/ko-app/kubectl-ate"))
ENDPOINT = os.environ.get("ATE_ENDPOINT", "api.ate-system.svc:443")
TOKEN_FILE = os.environ.get("ATE_TOKEN_FILE", "/var/run/ate/token")
DOCKER_CONFIG = Path(
    os.environ.get("DOCKER_CONFIG_FILE", "/var/run/ghcr/.dockerconfigjson")
)
WORK_DIR = Path(os.environ.get("WORK_DIR", "/tmp"))

IMAGE_REPO = os.environ.get("SEED_IMAGE_REPO", "jomcgi-org/homelab/bazel-seed")
IMAGE_TAG = os.environ.get("SEED_IMAGE_TAG", "main")
REGISTRY_HOST = os.environ.get("SEED_REGISTRY_HOST", "ghcr.io")
ATESPACE = "bazel-rbe"
WORKLOAD = "bazel-rbe"
TEMPLATE_PREFIX = "bazel-rbe-"
BRIDGE_EDITOR = "user:system:serviceaccount:ate-system:bazel-scaleset-bridge"

WARM_TARGETS = os.environ.get(
    "BAZEL_WARM_TARGETS",
    "//projects/home-cluster/platform/nativelink/resources:nativelink_test",
)
ROOT_OVERLAY_BYTES = os.environ.get("SEED_ROOT_OVERLAY_BYTES", "4294967296")
REQUIRE_IMAGE = os.environ.get("REQUIRE_IMAGE", "0") == "1"

WORKER_WAIT = float(os.environ.get("WORKER_WAIT_SECONDS", "300"))
SEED_WAIT = float(os.environ.get("SEED_WAIT_SECONDS", "420"))
POLL = float(os.environ.get("POLL_SECONDS", "3"))
CALL_TIMEOUT = float(os.environ.get("CALL_TIMEOUT_SECONDS", "120"))
HTTP_TIMEOUT = float(os.environ.get("HTTP_TIMEOUT_SECONDS", "30"))

DIGEST_RE = re.compile(r"^sha256:([0-9a-f]{64})$")
MANIFEST_ACCEPT = ", ".join(
    [
        "application/vnd.oci.image.manifest.v1+json",
        "application/vnd.docker.distribution.manifest.v2+json",
        "application/vnd.oci.image.index.v1+json",
        "application/vnd.docker.distribution.manifest.list.v2+json",
    ]
)


def log(**fields: object) -> None:
    stamp = datetime.now(UTC).strftime("%Y-%m-%dT%H:%M:%SZ")
    parts = [f"ts={stamp}"] + [f"{k}={v}" for k, v in fields.items()]
    print("REFRESH " + " ".join(parts), flush=True)


class Failed(Exception):
    pass


class ImageNotPublished(Exception):
    pass


def read_ghcr_basic_auth(path: Path) -> str | None:
    """Return 'Basic <b64>' for ghcr.io from a Kubernetes dockerconfigjson file."""
    if not path.exists():
        return None
    try:
        cfg = json.loads(path.read_text())
    except (OSError, ValueError):
        return None
    auths = cfg.get("auths") or {}
    for host in (
        REGISTRY_HOST,
        f"https://{REGISTRY_HOST}",
        f"https://{REGISTRY_HOST}/v2/",
    ):
        entry = auths.get(host)
        if not isinstance(entry, dict):
            continue
        if entry.get("auth"):
            return f"Basic {entry['auth']}"
        if entry.get("username") and entry.get("password"):
            raw = f"{entry['username']}:{entry['password']}".encode("utf-8")
            return f"Basic {base64.b64encode(raw).decode('ascii')}"
    return None


def fetch_registry_token(repo: str, basic_auth: str | None) -> str:
    query = urllib.parse.urlencode({"scope": f"repository:{repo}:pull"})
    url = f"https://{REGISTRY_HOST}/token?{query}"
    headers = {"Accept": "application/json"}
    if basic_auth:
        headers["Authorization"] = basic_auth
    req = urllib.request.Request(url, headers=headers)
    try:
        with urllib.request.urlopen(req, timeout=HTTP_TIMEOUT) as resp:
            data = json.loads(resp.read().decode("utf-8"))
    except urllib.error.HTTPError as err:
        raise Failed(f"registry token HTTP {err.code}") from err
    except (OSError, ValueError) as err:
        raise Failed(f"registry token error: {err}") from err
    token = data.get("token") or data.get("access_token")
    if not token:
        raise Failed("registry token response omitted token")
    return str(token)


def resolve_image_digest(
    repo: str = IMAGE_REPO,
    tag: str = IMAGE_TAG,
    docker_config: Path = DOCKER_CONFIG,
) -> str:
    """Resolve ghcr.io/<repo>:<tag> to its immutable 'sha256:<64-hex>' digest."""
    basic_auth = read_ghcr_basic_auth(docker_config)
    token = fetch_registry_token(repo, basic_auth)
    url = f"https://{REGISTRY_HOST}/v2/{repo}/manifests/{tag}"
    req = urllib.request.Request(
        url,
        headers={
            "Authorization": f"Bearer {token}",
            "Accept": MANIFEST_ACCEPT,
        },
        method="GET",
    )
    try:
        with urllib.request.urlopen(req, timeout=HTTP_TIMEOUT) as resp:
            header_digest = (resp.headers.get("Docker-Content-Digest") or "").strip()
            body = resp.read()
    except urllib.error.HTTPError as err:
        if err.code == 404:
            raise ImageNotPublished(
                f"{REGISTRY_HOST}/{repo}:{tag} not found (404)"
            ) from err
        raise Failed(f"manifest fetch HTTP {err.code} for {repo}:{tag}") from err
    except OSError as err:
        raise Failed(f"manifest fetch error for {repo}:{tag}: {err}") from err

    digest = header_digest or ("sha256:" + hashlib.sha256(body).hexdigest())
    if not DIGEST_RE.match(digest):
        raise Failed(f"invalid digest from registry: {digest!r}")
    return digest


def build_template(digest: str) -> dict:
    """Build the protojson ActorTemplate for a digest-pinned warm Bazel seed."""
    match = DIGEST_RE.match(digest)
    if not match:
        raise Failed(f"invalid digest {digest!r}")
    short = match.group(1)[:12]
    name = f"{TEMPLATE_PREFIX}{short}"
    image = f"{REGISTRY_HOST}/{IMAGE_REPO}@{digest}"
    return {
        "metadata": {
            "atespace": ATESPACE,
            "name": name,
        },
        "workerSelector": {
            "matchLabels": {
                "workload": WORKLOAD,
            }
        },
        "containers": [
            {
                "name": "bazel",
                "image": image,
                "command": ["/usr/bin/python3", "-I", "/seed-entrypoint.py"],
                "env": [
                    {"name": "ATE_FORK_ALLOW_LOOPBACK", "value": "1"},
                    {
                        "name": "ATE_FORK_ROOT_OVERLAY_BYTES",
                        "value": ROOT_OVERLAY_BYTES,
                    },
                    {"name": "BAZEL_WARM_TARGETS", "value": WARM_TARGETS},
                    {"name": "HOME", "value": "/tmp"},
                    {
                        "name": "NODE_EXTRA_CA_CERTS",
                        "value": "/etc/substrate/ca/egress-mitm.crt",
                    },
                ],
                "volumeMounts": [
                    {
                        "name": "egress-mitm-ca",
                        "mountPath": "/etc/substrate/ca",
                    }
                ],
                "wakeupProbe": {
                    "httpGet": {"path": "/healthz", "port": 80},
                    "timeoutSeconds": 30,
                },
            }
        ],
        "volumes": [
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
        ],
        "resources": {
            "limits": {
                "cpuMillicores": 2000,
                "memoryBytes": 4294967296,
            }
        },
        "snapshotConfig": {
            "goldenSnapshotConfig": {
                "mode": "GOLDEN_SNAPSHOT_MODE_DISABLED",
            }
        },
        "forkConfig": {
            "mode": "FORK_MODE_SEED_AND_FORK",
            "seedResources": {
                "limits": {
                    "cpuMillicores": 2000,
                    "memoryBytes": 2147483648,
                }
            },
            "singleUse": True,
            "maxLifetimeSeconds": 1800,
            "pidsLimit": 2048,
            "logBytesLimit": 67108864,
            "egress": "FORK_EGRESS_GATEWAY",
        },
    }


def ate(*args: str) -> subprocess.CompletedProcess:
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
        raise Failed(f"{' '.join(args)}: timed out after {CALL_TIMEOUT}s") from err
    except OSError as err:
        raise Failed(f"{ATE_BIN}: {err}") from err


def ate_ok(*args: str) -> subprocess.CompletedProcess:
    done = ate(*args)
    if done.returncode != 0:
        log(event="call_failed", args=repr(" ".join(args)), code=done.returncode)
        for line in (done.stderr or done.stdout).strip().splitlines()[-8:]:
            log(event="call_output", line=repr(line))
        raise Failed(f"{' '.join(args)}: exit {done.returncode}")
    return done


def get_json(*args: str) -> dict:
    done = ate_ok(*args, "-o", "json")
    try:
        parsed = json.loads(done.stdout)
    except ValueError as err:
        raise Failed(f"{' '.join(args)}: invalid JSON") from err
    if not isinstance(parsed, dict):
        raise Failed(f"{' '.join(args)}: expected JSON object")
    return parsed


def ensure_atespace() -> None:
    got = ate("get", "atespace", ATESPACE, "-o", "json")
    if got.returncode == 0:
        return
    ate_ok("create", "atespace", ATESPACE)
    log(step="create_atespace", atespace=ATESPACE)


def policy_with_editor(current: dict | None, member: str) -> tuple[dict, bool]:
    """Return an AccessPolicy holding `member` in role `editor`, and whether it changed."""
    meta = (current.get("metadata") or {}) if isinstance(current, dict) else {}
    bindings: list[dict] = []
    for binding in (current.get("bindings") or []) if isinstance(current, dict) else []:
        if isinstance(binding, dict) and "role" in binding:
            bindings.append(
                {"role": binding["role"], "members": list(binding.get("members") or [])}
            )
    changed = True
    for binding in bindings:
        if binding["role"] == "editor" and member in binding["members"]:
            changed = False
            break
    else:
        for binding in bindings:
            if binding["role"] == "editor":
                binding["members"].append(member)
                break
        else:
            bindings.append({"role": "editor", "members": [member]})
    manifest: dict = {"bindings": bindings}
    if isinstance(meta, dict) and meta.get("uid"):
        manifest["metadata"] = {
            "uid": meta["uid"],
            "version": meta.get("version", "0"),
        }
    return manifest, changed


def ensure_access_policy(member: str = BRIDGE_EDITOR) -> None:
    """Grant the bazel-scaleset-bridge ServiceAccount editor access on bazel-rbe."""
    got = ate("get", "access-policy", "-a", ATESPACE, "-o", "json")
    current: dict | None = None
    if got.returncode == 0 and got.stdout.strip():
        try:
            parsed = json.loads(got.stdout)
        except ValueError as err:
            raise Failed("get access-policy: invalid JSON") from err
        if isinstance(parsed, dict):
            current = parsed
    else:
        combined = f"{got.stderr or ''}\n{got.stdout or ''}"
        lower = combined.lower()
        if (
            "not found" not in lower
            and "notfound" not in lower
            and "has no access policy" not in lower
        ):
            raise Failed(f"get access-policy: {combined.strip()[-200:]}")
    manifest, changed = policy_with_editor(current, member)
    if not changed:
        return
    policy_path = WORK_DIR / f"access-policy-{ATESPACE}.json"
    policy_path.write_text(json.dumps(manifest, indent=2) + "\n")
    verb = "update" if current else "create"
    ate_ok(verb, "access-policy", "-a", ATESPACE, "-f", str(policy_path))
    log(step="access_policy", action=f"{verb}d", atespace=ATESPACE, editor=member)


def list_templates() -> list[dict]:
    data = get_json("get", "actor-templates", "-a", ATESPACE)
    for key in ("actorTemplates", "items", "templates"):
        val = data.get(key)
        if isinstance(val, list):
            return [x for x in val if isinstance(x, dict)]
    return []


def pool_workers() -> list[dict]:
    data = get_json("get", "workers", "--sandbox-class", "gvisor")
    workers = data.get("workers") or []
    return [
        w for w in workers if isinstance(w, dict) and w.get("workerPool") == WORKLOAD
    ]


def _worker_has_running_seed(worker: dict, template_uid: str) -> bool:
    seeds = (worker.get("status") or {}).get("seeds") or []
    for seed in seeds:
        if not isinstance(seed, dict):
            continue
        actor = seed.get("seedActor") or {}
        if (
            actor.get("atespace") == ATESPACE
            and seed.get("templateUid") == template_uid
        ):
            state = seed.get("state") or ""
            if not state or state == "ACTOR_STATE_RUNNING":
                return True
    return False


def _active_pool_workers(workers: list[dict]) -> list[dict]:
    active = [
        w
        for w in workers
        if (w.get("status") or {}).get("state") == "WORKER_STATE_ACTIVE"
    ]
    return active or workers


def seed_is_running(template_uid: str) -> bool:
    target_workers = _active_pool_workers(pool_workers())
    if not target_workers:
        return False
    return all(_worker_has_running_seed(w, template_uid) for w in target_workers)


def select_blue_green_keeper(
    stale: list[str],
    by_name: dict[str, dict],
    workers: list[dict],
) -> str | None:
    """Pick at most one currently-running stale template to keep during rollover.

    Keeping only one running fallback prevents failed refreshes across multiple
    digests from filling worker capacity (3 x 2 CPU = 6 CPU) and deadlocking
    future seed placement.
    """
    target_workers = _active_pool_workers(workers)
    if not target_workers or not stale:
        return None
    best_name: str | None = None
    best_key: tuple[bool, int, str] = (False, 0, "")
    for name in stale:
        uid = str((by_name.get(name, {}).get("metadata") or {}).get("uid") or "")
        if not uid:
            continue
        running_on = sum(1 for w in target_workers if _worker_has_running_seed(w, uid))
        if running_on == 0:
            continue
        key = (running_on == len(target_workers), running_on, name)
        if key > best_key:
            best_key = key
            best_name = name
    return best_name


def wait_for(what: str, limit: float, check) -> float:
    start = time.monotonic()
    while True:
        if check():
            return round(time.monotonic() - start, 2)
        if time.monotonic() - start > limit:
            raise Failed(f"{what}: timed out after {limit:.0f}s")
        time.sleep(POLL)


def delete_template(name: str, limit: float = 120.0) -> None:
    start = time.monotonic()
    while True:
        done = ate("delete", "actor-template", name, "-a", ATESPACE)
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
            time.sleep(POLL)
            continue
        raise Failed(f"delete actor-template {name}: {combined.strip()[-200:]}")


def run() -> int:
    start = time.monotonic()
    try:
        digest = resolve_image_digest()
    except ImageNotPublished as err:
        log(event="image_not_found", detail=repr(str(err)), result="skip")
        return 1 if REQUIRE_IMAGE else 0

    desired = build_template(digest)
    desired_name = desired["metadata"]["name"]
    log(
        event="resolved", image=desired["containers"][0]["image"], template=desired_name
    )

    ensure_atespace()
    ensure_access_policy()
    existing = list_templates()
    by_name = {
        (t.get("metadata") or {}).get("name", ""): t
        for t in existing
        if isinstance(t.get("metadata"), dict)
    }
    stale = sorted(
        n for n in by_name if n.startswith(TEMPLATE_PREFIX) and n != desired_name
    )

    if desired_name in by_name:
        uid = str((by_name[desired_name].get("metadata") or {}).get("uid") or "")
        if uid and seed_is_running(uid):
            if not stale:
                log(
                    event="noop",
                    template=desired_name,
                    uid=uid,
                    seconds=f"{time.monotonic() - start:.2f}",
                    result="ok",
                )
                return 0
            for old_name in stale:
                delete_template(old_name)
                log(step="retire_template", template=old_name)
            log(
                event="summary",
                result="ok",
                template=desired_name,
                retired=len(stale),
                seconds=f"{time.monotonic() - start:.2f}",
            )
            return 0

    worker_sec = wait_for(
        f"ACTIVE worker in {WORKLOAD}",
        WORKER_WAIT,
        lambda: any(
            (w.get("status") or {}).get("state") == "WORKER_STATE_ACTIVE"
            for w in pool_workers()
        ),
    )
    log(step="worker_ready", pool=WORKLOAD, seconds=worker_sec)

    retired_count = 0
    remaining_stale = list(stale)
    if stale:
        keeper = select_blue_green_keeper(stale, by_name, pool_workers())
        excess = [n for n in stale if n != keeper]
        for old_name in excess:
            delete_template(old_name)
            log(step="prune_excess_template", template=old_name)
            retired_count += 1
        remaining_stale = [keeper] if keeper else []

    if desired_name not in by_name:
        manifest_path = WORK_DIR / f"{desired_name}.json"
        manifest_path.write_text(json.dumps(desired, indent=2) + "\n")
        ate_ok("create", "actor-template", "-f", str(manifest_path))
        log(step="create_template", template=desired_name)

    stored = get_json("get", "actor-template", desired_name, "-a", ATESPACE)
    uid = str((stored.get("metadata") or {}).get("uid") or "")
    if not uid:
        raise Failed(f"template {desired_name} has no uid")

    seed_sec = wait_for(
        f"warm seed {desired_name}",
        SEED_WAIT,
        lambda: seed_is_running(uid),
    )
    log(step="seed_ready", template=desired_name, uid=uid, seconds=seed_sec)

    for old_name in remaining_stale:
        delete_template(old_name)
        log(step="retire_template", template=old_name)
        retired_count += 1

    log(
        event="summary",
        result="ok",
        template=desired_name,
        retired=retired_count,
        seconds=f"{time.monotonic() - start:.2f}",
    )
    return 0


def main() -> int:
    try:
        return run()
    except Failed as err:
        log(event="error", message=repr(str(err)), result="fail")
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
