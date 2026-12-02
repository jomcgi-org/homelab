"""The fallback pr-checks trigger: files/ci_kick.py and templates/ci-kick.yaml."""

from __future__ import annotations

import os
import runpy
import subprocess
from datetime import datetime, timedelta, timezone
from pathlib import Path
from urllib.error import HTTPError

import yaml

_CHART = Path(__file__).resolve().parent
_DEPLOY = Path(os.environ.get("DEPLOY_VALUES", _CHART.parent / "deploy/values.yaml"))
module = runpy.run_path(os.getenv("CI_KICK_SCRIPT", _CHART / "files/ci_kick.py"))

REPO = "jomcgi-org/homelab"
NOW = datetime(2026, 12, 2, 18, 0, tzinfo=timezone.utc)
ENV = {
    "BUILDBUDDY_URL": "https://bb.example/",
    "BUILDBUDDY_API_KEY": "key\n",
    "QUIET_MINUTES": "15",
    "MAX_AGE_HOURS": "24",
    "MAX_KICKS": "5",
}


def pr(number, sha, minutes_ago, repo=REPO, base="main"):
    updated = NOW - timedelta(minutes=minutes_ago)
    return {
        "number": number,
        "updated_at": updated.strftime("%Y-%m-%dT%H:%M:%SZ"),
        "head": {"ref": f"feat/{number}", "sha": sha, "repo": {"full_name": repo}},
        "base": {"ref": base},
    }


RUN = {"command": "workflow run", "pattern": "pr-checks"}
BB = "buildbuddy-io[bot]"


class Fake:
    """GitHub and BuildBuddy, keyed by commit SHA."""

    def __init__(
        self, pulls, runs=(), statuses=(), fail=(), creator=BB, start=None, lists=True
    ):
        self.pulls = pulls
        self.runs = set(runs)
        self.statuses = set(statuses)
        self.fail = set(fail)
        self.creator = creator
        self.start = start or {}
        self.lists = lists
        self.kicks = []
        self.calls = []

    def __call__(self, method, url, headers, body=None):
        self.calls.append((method, url, headers, body))
        if url.startswith("https://api.github.com/"):
            assert "Authorization" not in headers
            if "/pulls?" in url:
                if not self.lists:
                    raise HTTPError(url, 403, "rate limit exceeded", None, None)
                return self.pulls if url.endswith("page=1") else []
            sha = url.split("/commits/")[1].split("/")[0]
            if sha in self.fail:
                raise HTTPError(url, 403, "rate limit exceeded", None, None)
            status = {"context": "pr-checks", "creator": {"login": self.creator}}
            return [status] if sha in self.statuses else []
        assert headers["x-buildbuddy-api-key"] == "key"
        if url == "https://bb.example/api/v1/GetInvocation":
            sha = body["selector"]["commit_sha"]
            inner = {"command": "test", "pattern": "//..."}
            return {"invocation": [inner, RUN] if sha in self.runs else [inner]}
        assert url == "https://bb.example/api/v1/ExecuteWorkflow"
        self.kicks.append(body)
        started = {"actionName": "pr-checks", "invocationId": "i-1", **self.start}
        return {"actionStatuses": [started]}


def run(fake, **env):
    return module["Kicker"](fake, {**ENV, **env}).run(NOW)


def test_kicks_quiet_head_without_run_or_status():
    fake = Fake([pr(9098, "a" * 40, 20, base="feat/base")])
    assert run(fake) == 0
    assert fake.kicks == [
        {
            "repo_url": "https://github.com/jomcgi-org/homelab",
            "branch": "feat/9098",
            "commit_sha": "a" * 40,
            "action_names": ["pr-checks"],
            "async": True,
            # Without these, buildbuddy.yaml skips the PR content scan.
            "env": {"GIT_PR_NUMBER": "9098", "GIT_BASE_BRANCH": "feat/base"},
        }
    ]


def test_skips_heads_with_a_run_or_a_status():
    fake = Fake(
        [pr(1, "b" * 40, 20), pr(2, "c" * 40, 20)],
        runs=["b" * 40],
        statuses=["c" * 40],
    )
    assert run(fake) == 0
    assert fake.kicks == []


def test_a_status_from_another_login_does_not_count():
    fake = Fake([pr(1, "c" * 40, 20)], statuses=["c" * 40], creator="someone")
    assert run(fake) == 0
    assert [k["commit_sha"] for k in fake.kicks] == ["c" * 40]


def test_an_action_that_did_not_start_fails_the_job():
    fake = Fake([pr(1, "a" * 40, 20)], start={"status": {"code": 9, "message": "x"}})
    assert run(fake) == 1
    assert len(fake.kicks) == 1


def test_a_failed_pr_list_fails_the_job_without_a_trace():
    fake = Fake([pr(1, "a" * 40, 20)], lists=False)
    assert run(fake) == 1
    assert fake.kicks == []


def test_default_quiet_window_outlasts_the_incident_delays():
    env = {k: v for k, v in ENV.items() if k != "QUIET_MINUTES"}
    fake = Fake([pr(1, "a" * 40, 44), pr(2, "b" * 40, 46)])
    assert module["Kicker"](fake, env).run(NOW) == 0
    assert [k["commit_sha"] for k in fake.kicks] == ["b" * 40]


def test_skips_recent_old_and_fork_heads():
    fake = Fake(
        [
            pr(1, "d" * 40, 5),  # the webhook may still arrive
            pr(2, "e" * 40, 25 * 60),  # older than maxAgeHours
            pr(3, "f" * 40, 20, repo="someone/homelab"),  # a fork
        ]
    )
    assert run(fake) == 0
    assert fake.kicks == []
    assert not [c for c in fake.calls if "bb.example" in c[1]]


def test_stops_at_max_kicks():
    fake = Fake([pr(n, f"{n:040d}", 20) for n in range(1, 8)])
    assert run(fake, MAX_KICKS="2") == 0
    assert [k["env"]["GIT_PR_NUMBER"] for k in fake.kicks] == ["1", "2"]


def test_dry_run_starts_nothing():
    fake = Fake([pr(1, "a" * 40, 20)])
    assert run(fake, DRY_RUN="true") == 0
    assert fake.kicks == []


def test_one_failure_does_not_stop_the_rest_and_fails_the_job():
    fake = Fake([pr(1, "a" * 40, 20), pr(2, "b" * 40, 20)], fail=["a" * 40])
    assert run(fake) == 1
    assert [k["commit_sha"] for k in fake.kicks] == ["b" * 40]


def _helm(*sets: str) -> str:
    args = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "factory",
        str(_CHART),
        "-n",
        "kagent",
        "-f",
        str(_DEPLOY),
    ]
    for s in sets:
        args += ["--set", s]
    out = subprocess.run(args, check=False, capture_output=True, text=True)
    assert out.returncode == 0, out.stderr
    return out.stdout


def _docs(*sets: str) -> list[dict]:
    return [d for d in yaml.safe_load_all(_helm(*sets)) if d]


def _named(docs, name):
    return [d for d in docs if d["metadata"]["name"].startswith(name)]


def test_off_in_chart_defaults_and_on_in_deploy_values():
    values = yaml.safe_load((_CHART / "values.yaml").read_text())
    assert values["ciKick"]["enabled"] is False
    assert _named(_docs("ciKick.enabled=false"), "factory-ci-kick") == []
    kinds = sorted(d["kind"] for d in _named(_docs(), "factory-ci-kick"))
    assert kinds == ["CiliumNetworkPolicy", "ConfigMap", "CronJob", "OnePasswordItem"]


def test_job_alone_holds_the_key_and_reaches_two_hosts():
    docs = _docs("ciKick.enabled=true", "connector.buildbuddy.enabled=true")
    kinds = {d["kind"]: d for d in _named(docs, "factory-ci-kick")}
    assert set(kinds) == {
        "OnePasswordItem",
        "ConfigMap",
        "CronJob",
        "CiliumNetworkPolicy",
    }
    item = kinds["OnePasswordItem"]
    values = yaml.safe_load((_CHART / "values.yaml").read_text())
    assert item["spec"]["itemPath"] == values["connector"]["buildbuddy"]["itemPath"]
    job = kinds["CronJob"]["spec"]
    assert job["concurrencyPolicy"] == "Forbid"
    pod = job["jobTemplate"]["spec"]["template"]["spec"]
    assert pod["automountServiceAccountToken"] is False
    [container] = pod["containers"]
    env = {e["name"]: e for e in container["env"]}
    assert env["STATUS_CREATOR"]["value"] == "buildbuddy-io[bot]"
    assert env["QUIET_MINUTES"]["value"] == "45"
    assert env["BUILDBUDDY_URL"]["value"] == "https://jomcgi.buildbuddy.io"
    assert env["BUILDBUDDY_API_KEY"]["valueFrom"]["secretKeyRef"] == {
        "name": "factory-ci-kick-buildbuddy",
        "key": "API_KEY",
    }
    script = kinds["ConfigMap"]["data"]["ci_kick.py"]
    assert script == (_CHART / "files/ci_kick.py").read_text()
    [rule] = kinds["CiliumNetworkPolicy"]["spec"]["egress"]
    assert rule["toFQDNs"] == [
        {"matchName": "api.github.com"},
        {"matchName": "jomcgi.buildbuddy.io"},
    ]
    # No other workload mounts the job's copy of the key.
    for d in docs:
        if not d["metadata"]["name"].startswith("factory-ci-kick"):
            assert "factory-ci-kick-buildbuddy" not in yaml.safe_dump(d)


def test_needs_a_buildbuddy_item():
    args = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "factory",
        str(_CHART),
        "-n",
        "kagent",
        "-f",
        str(_DEPLOY),
        "--set",
        "ciKick.enabled=true",
        "--set",
        "connector.buildbuddy.enabled=false",
        "--set",
        "observe.buildbuddy.enabled=false",
        "--set",
        "connector.buildbuddy.host=",
    ]
    out = subprocess.run(args, check=False, capture_output=True, text=True)
    assert out.returncode != 0
    assert "ciKick.enabled needs connector.buildbuddy" in out.stderr
