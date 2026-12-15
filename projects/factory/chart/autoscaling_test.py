"""Worker pool autoscaling in the factory chart: off renders nothing, on renders
one HorizontalPodAutoscaler per pool that scales the WorkerPool to and from zero
on an external metric, and every pool an HPA owns is one Argo CD ignores."""

from __future__ import annotations

import copy
import os
import subprocess
import tempfile
from pathlib import Path
from typing import Any

import pytest
import yaml

from projects.factory.chart.render_helper import render as render_chart

_CHART = Path(__file__).resolve().parent
_DEPLOY_VALUES = Path(
    os.environ.get("DEPLOY_VALUES", _CHART.parent / "deploy" / "values.yaml")
)
_APPLICATION = Path(
    os.environ.get("APPLICATION", _CHART.parent / "deploy" / "application.yaml")
)
_CODER = ("factory-r-homelab", "homelab-codex")
_REVIEW = ("factory-r-homelab-review", "homelab-reviewer")


def _without_autoscaling() -> Path:
    """The deploy values with both pools' autoscaling removed, so a test
    of the chart's behavior starts from the chart's own defaults, whatever the
    deploy values enable. The one test of the deploy values themselves renders
    them as they are."""
    values = yaml.safe_load(_DEPLOY_VALUES.read_text())
    values.pop("paused", None)
    # Chart-behavior tests cover both the coder and v1 reviewer pools.
    values["reviewer"]["enabled"] = True
    # Scale-to-zero scenarios use the chart's single control arm.
    binding = values["connector"]["bindings"]["homelab"]
    binding.pop("arms", None)
    values["factoryRun"]["callers"]["coderArms"].pop("homelab")
    binding.pop("complexityMap", None)
    for agent in ("codex", "reviewer"):
        values["agents"][agent].pop("autoscaling", None)
    path = Path(tempfile.mkdtemp()) / "values.yaml"
    path.write_text(yaml.safe_dump(values))
    return path


_BASE_VALUES = _without_autoscaling()


def _render(
    sets: list[str] | None = None, defaults: bool = True
) -> list[dict[str, Any]]:
    argv = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "factory",
        str(_CHART),
        "--namespace",
        "kagent",
        "--values",
        str(_BASE_VALUES if defaults else _DEPLOY_VALUES),
    ]
    if not defaults and not any(s.startswith("paused=") for s in sets or []):
        argv += ["--set", "paused=false"]
    for s in sets or []:
        argv += ["--set", s]
    return render_chart(argv)


def _one(docs, kind, ns, name):
    found = [
        d
        for d in docs
        if d["kind"] == kind
        and d["metadata"]["name"] == name
        and d["metadata"].get("namespace") == ns
    ]
    assert len(found) == 1, f"expected one {kind} {ns}/{name}, found {len(found)}"
    return found[0]


def _hpas(docs):
    """Worker pool HPAs. The webhook receiver's own CPU HPA is not one
    (chart_test.py covers it)."""
    return [
        d
        for d in docs
        if d["kind"] == "HorizontalPodAutoscaler"
        and d["metadata"]["name"] != "factory-github-receiver"
    ]


def _reaper_env(docs, name: str) -> str | None:
    reaper = _one(docs, "Deployment", "factory", "factory-reaper")
    (c,) = reaper["spec"]["template"]["spec"]["containers"]
    env = {e["name"]: e.get("value") for e in c["env"]}
    return env.get(name)


def _reaper_pools(docs) -> str | None:
    return _reaper_env(docs, "FACTORY_REAPER_POOLS")


def _reaper_unbound(docs) -> str | None:
    return _reaper_env(docs, "FACTORY_REAPER_UNBOUND_POOLS")


def test_off_by_default_renders_no_autoscaler_and_no_reaper_pools():
    docs = _render()
    assert _hpas(docs) == []
    assert _reaper_pools(docs) is None
    for ns, name in (_CODER, _REVIEW):
        pool = _one(docs, "WorkerPool", ns, name)
        assert isinstance(pool["spec"]["replicas"], int)


def test_enabled_pool_gets_an_hpa_that_scales_the_workerpool_to_zero():
    docs = _render(["agents.codex.autoscaling.enabled=true"])
    (hpa,) = _hpas(docs)
    ns, name = _CODER
    pool = _one(docs, "WorkerPool", ns, name)
    assert hpa["apiVersion"] == "autoscaling/v2"
    assert hpa["metadata"]["namespace"] == ns and hpa["metadata"]["name"] == name
    spec = hpa["spec"]
    assert spec["scaleTargetRef"] == {
        "apiVersion": "ate.dev/v1",
        "kind": "WorkerPool",
        "name": name,
    }
    assert spec["minReplicas"] == 0
    # concurrency + the default spare of 2.
    assert spec["maxReplicas"] == pool["spec"]["replicas"] + 2
    # Kubernetes rejects minReplicas 0 without an Object or External metric.
    assert spec["metrics"] == [
        {
            "type": "External",
            "external": {
                "metric": {
                    "name": "factory_worker_pool_workers_wanted",
                    "selector": {"matchLabels": {"pool_namespace": ns, "pool": name}},
                },
                "target": {"type": "AverageValue", "averageValue": "1"},
            },
        }
    ]
    up = spec["behavior"]["scaleUp"]
    # The HPA's default 10% tolerance would hide a one-worker gap above about
    # 10 replicas at AverageValue 1.
    assert up["tolerance"] == "0" and spec["behavior"]["scaleDown"]["tolerance"] == "0"
    assert up["stabilizationWindowSeconds"] == 0
    assert up["policies"] == [
        {"type": "Pods", "value": spec["maxReplicas"], "periodSeconds": 15}
    ]
    down = spec["behavior"]["scaleDown"]
    assert down["stabilizationWindowSeconds"] == 1800
    assert down["policies"] == [{"type": "Pods", "value": 1, "periodSeconds": 300}]
    # The other pool is untouched.
    assert [h["metadata"]["name"] for h in _hpas(docs)] == [name]
    assert _reaper_pools(docs) == f"{ns}/{name}=2"


def test_overrides():
    docs = _render(
        [
            "agents.codex.autoscaling.enabled=true",
            "agents.codex.autoscaling.minReplicas=1",
            "agents.codex.autoscaling.spare=0",
            "agents.codex.autoscaling.scaleDown.stabilizationSeconds=600",
        ]
    )
    (hpa,) = _hpas(docs)
    coder = hpa["spec"]
    assert coder["minReplicas"] == 1
    pool = _one(docs, "WorkerPool", *_CODER)
    assert coder["maxReplicas"] == pool["spec"]["replicas"]
    assert coder["behavior"]["scaleDown"]["stabilizationWindowSeconds"] == 600
    assert _reaper_pools(docs) == f"{_CODER[0]}/{_CODER[1]}=0"


def _reaper_verbs(docs, ns):
    role = _one(docs, "Role", ns, "factory-reaper")
    (rule,) = role["rules"]
    return rule["verbs"]


def test_reaper_may_patch_pods_only_where_a_pool_autoscales():
    # The deletion cost makes a scale-down remove idle workers first.
    off = _render()
    assert _reaper_verbs(off, _CODER[0]) == ["get", "list", "watch", "delete"]
    assert _reaper_verbs(off, _REVIEW[0]) == ["get", "list", "watch", "delete"]
    on = _render(["agents.codex.autoscaling.enabled=true"])
    assert _reaper_verbs(on, _CODER[0]) == ["get", "list", "watch", "delete", "patch"]
    assert _reaper_verbs(on, _REVIEW[0]) == ["get", "list", "watch", "delete"]


_REVIEWER_ON = [
    "agents.reviewer.autoscaling.enabled=true",
    "agents.reviewer.autoscaling.minReplicas=3",
    "agents.reviewer.autoscaling.spare=2",
    "agents.reviewer.autoscaling.maxReplicas=5",
]


def test_the_reviewer_pool_autoscales_between_its_concurrency_and_its_workers():
    # The reviewer sends to kagent itself, so the connector publishes no
    # pending demand for its pool: the reaper publishes pending 0 for it
    # (FACTORY_REAPER_UNBOUND_POOLS) and the pool never starts below the
    # reviews it runs at once.
    docs = _render(["reviewer.concurrency=3", *_REVIEWER_ON])
    (hpa,) = _hpas(docs)
    ns, name = _REVIEW
    assert hpa["metadata"]["namespace"] == ns and hpa["metadata"]["name"] == name
    assert hpa["spec"]["minReplicas"] == 3
    assert hpa["spec"]["maxReplicas"] == 5
    assert hpa["spec"]["scaleTargetRef"]["name"] == name
    assert _reaper_pools(docs) == f"{ns}/{name}=2"
    assert _reaper_unbound(docs) == f"{ns}/{name}"
    # The reaper patches pods only in the namespace of an autoscaled pool.
    assert _reaper_verbs(docs, ns) == ["get", "list", "watch", "delete", "patch"]
    assert _reaper_verbs(docs, _CODER[0]) == ["get", "list", "watch", "delete"]


def test_only_the_reviewer_pool_is_unbound():
    # The connector publishes pending for the coder pool, and a second 0 from
    # the reaper would hide a failed connector read.
    docs = _render(
        [
            "agents.codex.autoscaling.enabled=true",
            "reviewer.concurrency=3",
            *_REVIEWER_ON,
        ]
    )
    assert _reaper_pools(docs) == (
        f"{_CODER[0]}/{_CODER[1]}=2,{_REVIEW[0]}/{_REVIEW[1]}=2"
    )
    assert _reaper_unbound(docs) == f"{_REVIEW[0]}/{_REVIEW[1]}"
    coder_only = _render(["agents.codex.autoscaling.enabled=true"])
    assert _reaper_unbound(coder_only) is None


def test_the_reviewer_pool_minimum_covers_its_concurrency():
    # A burst of reviews cannot wait for a scale-up the reviewer cannot ask for.
    for min_replicas in ("0", "2"):
        with pytest.raises(RuntimeError, match="at least reviewer.concurrency"):
            _render(
                [
                    "reviewer.concurrency=3",
                    "agents.reviewer.autoscaling.enabled=true",
                    f"agents.reviewer.autoscaling.minReplicas={min_replicas}",
                ]
            )
    # Without a minimum the chart's default is 0: refused.
    with pytest.raises(RuntimeError, match="at least reviewer.concurrency"):
        _render(["agents.reviewer.autoscaling.enabled=true"])
    _render(["reviewer.concurrency=3", *_REVIEWER_ON])
    # A larger reviewer concurrency raises the floor.
    with pytest.raises(RuntimeError, match=r"concurrency \(4\), got 3"):
        _render(["reviewer.concurrency=4", *_REVIEWER_ON])


def test_the_reviewer_pool_needs_a_spare():
    # With no spare the pool never exceeds its actors, so the goal check
    # session that follows a review would find no free worker.
    with pytest.raises(RuntimeError, match="spare of at least 1"):
        _render(
            [
                "reviewer.concurrency=3",
                "agents.reviewer.autoscaling.enabled=true",
                "agents.reviewer.autoscaling.minReplicas=3",
                "agents.reviewer.autoscaling.spare=0",
            ]
        )


def test_reviewer_autoscaling_off_changes_nothing():
    off = _render(["agents.reviewer.autoscaling.minReplicas=0"])
    assert _hpas(off) == []
    assert _reaper_pools(off) is None and _reaper_unbound(off) is None


def test_scale_down_period_stays_within_the_hpa_maximum():
    # autoscaling/v2 allows a policy period of at most 1800 s.
    _render(["agents.codex.autoscaling.scaleDown.periodSeconds=1800"])
    with pytest.raises(RuntimeError, match="periodSeconds"):
        _render(["agents.codex.autoscaling.scaleDown.periodSeconds=1801"])


def test_minimum_above_maximum_is_refused():
    with pytest.raises(RuntimeError, match="minReplicas 5 is above maxReplicas 3"):
        _render(
            [
                "agents.codex.autoscaling.enabled=true",
                "agents.codex.autoscaling.minReplicas=5",
                "agents.codex.autoscaling.maxReplicas=3",
            ]
        )


def test_schema_refuses_unknown_autoscaling_keys():
    with pytest.raises(RuntimeError, match="autoscaling"):
        _render(["agents.codex.autoscaling.surprise=1"])


def test_worker_wait_is_a_connector_interval():
    # --set-string keeps "5m" a string; the schema must accept the key.
    argv = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "factory",
        str(_CHART),
        "--namespace",
        "kagent",
        "--values",
        str(_DEPLOY_VALUES),
        "--set-string",
        "connector.intervals.workerWait=5m",
    ]
    run = subprocess.run(argv, capture_output=True, text=True)
    assert run.returncode == 0, run.stderr


def _unignored(docs, app):
    """The pools an HPA scales that Argo CD does not ignore."""
    ignored = {
        (d.get("namespace"), d.get("name"))
        for d in app["spec"].get("ignoreDifferences", [])
        if d.get("group") == "ate.dev"
        and d.get("kind") == "WorkerPool"
        and "/spec/replicas" in d.get("jsonPointers", [])
    }
    scaled = {
        (h["metadata"]["namespace"], h["spec"]["scaleTargetRef"]["name"])
        for h in _hpas(docs)
        if h["spec"]["scaleTargetRef"]["kind"] == "WorkerPool"
    }
    return scaled - ignored


def test_every_pool_an_hpa_scales_is_ignored_by_argo():
    # An HPA changes spec.replicas, and a sync with selfHeal would put it back
    # (ServerSideApply forces the field). RespectIgnoreDifferences leaves it.
    # The check runs on the real render, so a chart default counts too.
    app = yaml.safe_load(_APPLICATION.read_text())
    assert "RespectIgnoreDifferences=true" in app["spec"]["syncPolicy"]["syncOptions"]
    assert _unignored(_render(defaults=False), app) == set()


def test_the_ignore_check_catches_a_pool_with_no_entry():
    app = yaml.safe_load(_APPLICATION.read_text())
    # The deploy values' own entry would hide the gap: start without entries.
    app["spec"]["ignoreDifferences"] = [
        d for d in app["spec"]["ignoreDifferences"] if d.get("group") != "ate.dev"
    ]
    on = _render(["agents.codex.autoscaling.enabled=true"])
    assert _unignored(on, app) == {_CODER}
    # An entry for another kind or group is not enough.
    app["spec"]["ignoreDifferences"] = [
        {
            "group": "apps",
            "kind": "WorkerPool",
            "namespace": _CODER[0],
            "name": _CODER[1],
            "jsonPointers": ["/spec/replicas"],
        }
    ]
    assert _unignored(on, app) == {_CODER}
    app["spec"]["ignoreDifferences"][0]["group"] = "ate.dev"
    assert _unignored(on, app) == set()


def _connector_binding(docs, name: str) -> dict[str, Any]:
    cm = _one(docs, "ConfigMap", "factory", "factory-connector")
    (binding,) = [
        b
        for b in yaml.safe_load(cm["data"]["config.yaml"])["bindings"]
        if b["name"] == name
    ]
    return binding


def test_the_coder_pool_name_is_a_value_every_consumer_follows():
    # HOME-1388 moves the coder Agent and WorkerPool from homelab-codex to
    # factory-agents in stages. repositories[].pool names both; the deploy
    # values leave it unset, and the old name set explicitly changes nothing.
    assert _render(defaults=False) == _render(
        ["repositories[0].pool=homelab-codex"], defaults=False
    )
    docs = _render(
        ["repositories[0].pool=factory-agents", "reviewer.enabled=true"], defaults=False
    )
    ns, name = _CODER[0], "factory-agents"
    pool = _one(docs, "WorkerPool", ns, name)
    assert pool["metadata"]["labels"]["kagent.dev/worker-pool-name"] == name
    assert pool["spec"]["template"]["serviceAccountName"] == f"{name}-worker"
    _one(docs, "ServiceAccount", ns, f"{name}-worker")
    assert _one(docs, "Agent", ns, name)["spec"]["harnessRef"] == {"name": "codex"}
    assert _one(docs, "Harness", ns, "codex")["spec"]["substrate"]["workerPoolRef"] == {
        "name": name
    }
    hpa = _one(docs, "HorizontalPodAutoscaler", ns, name)
    assert hpa["spec"]["scaleTargetRef"]["name"] == name
    (metric,) = hpa["spec"]["metrics"]
    assert metric["external"]["metric"]["selector"]["matchLabels"]["pool"] == name
    assert f"{ns}/{name}=2" in _reaper_pools(docs).split(",")
    assert _connector_binding(docs, "homelab")["kagentAgent"] == name
    # Argo CD ignores the replicas of the new name too.
    assert _unignored(docs, yaml.safe_load(_APPLICATION.read_text())) == set()
    # Nothing keeps the old name, and the review and planner bindings, which
    # copy the repository entry, keep theirs.
    names = {
        (d["kind"], d["metadata"].get("namespace"), d["metadata"]["name"]) for d in docs
    }
    assert not {n for n in names if n[2].startswith(_CODER[1])}
    assert ("WorkerPool", *_REVIEW) in names
    assert ("Agent", *_REVIEW) in names
    assert ("Agent", "factory-r-homelab-planner", "homelab-planner") in names


def test_deploy_values_keep_a_coder_ready_for_arm_sends():
    docs = _render(defaults=False)
    hpas = {h["metadata"]["name"]: h for h in _hpas(docs)}
    assert set(hpas) == {_CODER[1]}
    hpa = hpas[_CODER[1]]
    assert hpa["spec"]["minReplicas"] == 1
    assert hpa["spec"]["maxReplicas"] == 32
    assert _one(docs, "WorkerPool", *_CODER)["spec"]["replicas"] == 16
    assert _reaper_pools(docs) == f"{_CODER[0]}/{_CODER[1]}=2"
    cm = _one(docs, "ConfigMap", "factory", "factory-connector")
    wait = yaml.safe_load(cm["data"]["config.yaml"])["intervals"]["workerWait"]
    assert wait == "5m"
    # A held send is not issued, so no task lease runs on it. A bound above
    # 5 min would only delay the failure of a pool that cannot start.
    assert 3 * 60 <= _seconds(wait) <= 5 * 60


def test_deploy_values_let_the_reviewer_pool_follow_its_reviews():
    # When v1 reviewer is enabled, the deploy values' reviewer pool holds its
    # concurrency (12) at least and never more than its 14 workers. Only it is
    # "unbound": the connector publishes the coder pool's pending series, and a
    # second 0 from the reaper would hide a failed connector read.
    docs = _render(["reviewer.enabled=true"], defaults=False)
    hpa = _one(docs, "HorizontalPodAutoscaler", *_REVIEW)["spec"]
    pool = _one(docs, "WorkerPool", *_REVIEW)
    assert hpa["minReplicas"] == 12
    assert hpa["maxReplicas"] == 14 == pool["spec"]["replicas"]
    assert _reaper_unbound(docs) == f"{_REVIEW[0]}/{_REVIEW[1]}"
    # The reaper may patch pods (the deletion cost) in the review namespace.
    assert _reaper_verbs(docs, _REVIEW[0]) == [
        "get",
        "list",
        "watch",
        "delete",
        "patch",
    ]
    # The values and the chart's concurrency floor agree.
    values = yaml.safe_load(_DEPLOY_VALUES.read_text())
    assert hpa["minReplicas"] >= values["reviewer"]["concurrency"]


def test_the_reviewer_pool_needs_room_to_grow():
    # With maxReplicas at minReplicas the spare never starts.
    for max_replicas in ("3", "2"):
        with pytest.raises(RuntimeError, match="maxReplicas above minReplicas"):
            _render(
                [
                    "reviewer.concurrency=3",
                    "agents.reviewer.autoscaling.enabled=true",
                    "agents.reviewer.autoscaling.minReplicas=3",
                    f"agents.reviewer.autoscaling.maxReplicas={max_replicas}",
                ]
            )
    _render(
        [
            "reviewer.concurrency=3",
            "agents.reviewer.autoscaling.enabled=true",
            "agents.reviewer.autoscaling.minReplicas=3",
            "agents.reviewer.autoscaling.maxReplicas=4",
        ]
    )


def _render_with_trial(sets: list[str]) -> subprocess.CompletedProcess:
    """The deploy values with the coder trial's arms."""
    argv = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "factory",
        str(_CHART),
        "--namespace",
        "kagent",
        "--values",
        str(_DEPLOY_VALUES),
        "--values",
        str(_CHART / "files" / "coder-trial-values.yaml"),
        "--set",
        "paused=false",
    ]
    for s in sets:
        argv += ["--set", s]
    return subprocess.run(argv, capture_output=True, text=True, check=False)


def test_a_binding_with_a_non_control_arm_cannot_scale_to_zero():
    # A non-control arm stores its sends under the Agent homelab-codex-<arm>.
    # The send wait reads the capacity row of that pool (none: it sends at
    # once) and the pending series names it, while the HPA scales
    # homelab-codex only. At zero such a send has no wake signal and no hold.
    run = _render_with_trial(["agents.codex.autoscaling.minReplicas=0"])
    assert run.returncode != 0
    # The message names the binding and the arm's Agent, not "<nil>".
    assert "binding homelab has the arm" in run.stderr, run.stderr
    assert "Agent homelab-codex-sol-medium" in run.stderr, run.stderr
    assert "cannot scale to zero" in run.stderr
    # One worker or more is safe: the pool is never empty.
    ok = _render_with_trial(["agents.codex.autoscaling.minReplicas=1"])
    assert ok.returncode == 0, ok.stderr


def _seconds(duration: str) -> int:
    """A Go duration of whole minutes or seconds, in seconds."""
    unit = {"s": 1, "m": 60}[duration[-1]]
    return int(duration[:-1]) * unit


def test_retirement_waits_for_activation():
    docs = _render(defaults=False)
    assert _hpas(docs)
    for doc in docs:
        assert not doc["metadata"]["name"].startswith(
            (
                "protect-workers.",
                "attest-drained-",
                "worker-drain-marker.",
                "limit-drain-write.",
            )
        )
        if doc["kind"] == "WorkerPool":
            assert "factory.jomcgi.dev/drain-before-scale-down" not in doc[
                "metadata"
            ].get("annotations", {})


def test_replica_reduction_requires_explicit_idle_cost():
    docs = _render(["workers.drainBeforeScaleDown=true"], defaults=False)
    for hpa in _hpas(docs):
        namespace = hpa["metadata"]["namespace"]
        pool = hpa["spec"]["scaleTargetRef"]["name"]
        worker_pool = _one(docs, "WorkerPool", namespace, pool)
        assert (
            worker_pool["metadata"]["annotations"][
                "factory.jomcgi.dev/drain-before-scale-down"
            ]
            == "true"
        )
        name = f"protect-workers.{namespace}.{pool}"
        policy = _one(docs, "ValidatingAdmissionPolicy", None, name)["spec"]
        binding = _one(docs, "ValidatingAdmissionPolicyBinding", None, name)["spec"]
        assert binding == {"policyName": name, "validationActions": ["Deny"]}
        match = policy["matchConstraints"]
        assert match["objectSelector"]["matchLabels"] == {"ate.dev/worker-pool": pool}
        assert match["resourceRules"][0]["operations"] == ["DELETE"]
        assert policy["validations"][0]["expression"].endswith(
            "oldObject.metadata.annotations['controller.kubernetes.io/pod-deletion-cost'] == '0'"
        )


def test_coder_cutover_and_routing_rollback_preserve_session_resources():
    old, new = _CODER[1], "factory-agents"

    def objects(docs):
        return {
            (d["kind"], d["metadata"].get("namespace"), d["metadata"]["name"]): d
            for d in docs
        }

    baseline = objects(_render(defaults=False))
    previous = baseline

    def original_pool_yaml(argv):
        rendered = subprocess.run(
            argv, check=True, capture_output=True, text=True
        ).stdout
        result = {}
        for raw in rendered.split("\n---\n"):
            doc = yaml.safe_load(raw)
            if not doc:
                continue
            meta = doc["metadata"]
            name = meta["name"]
            if meta.get("namespace") == _CODER[0] and (
                name == old
                or name.startswith(old + "-")
                or (doc["kind"], name) == ("Harness", "codex")
            ):
                result[doc["kind"], name] = raw
        return result

    command = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "factory",
        str(_CHART),
        "--namespace",
        "kagent",
        "-f",
        str(_DEPLOY_VALUES),
        "--set",
        "paused=false",
    ]
    original = original_pool_yaml(command)
    assert ("Harness", "codex") in original
    for active, draining in ((old, new), (new, old), (old, new)):
        # Helm replaces arrays on --set. Load the whole repository binding.
        values = yaml.safe_load(_DEPLOY_VALUES.read_text())
        values["repositories"][0].update(pool=active, drainPools=[draining])
        with tempfile.TemporaryDirectory() as directory:
            overlay = Path(directory) / "repositories.yaml"
            overlay.write_text(yaml.safe_dump({"repositories": values["repositories"]}))
            argv = [*command, "-f", str(overlay)]
            docs = render_chart(argv)
            assert original_pool_yaml(argv) == original
        current = objects(docs)
        assert _connector_binding(docs, "homelab")["kagentAgent"] == active
        assert f"{_CODER[0]}/{draining}" in _reaper_unbound(docs).split(",")
        assert set(_reaper_pools(docs).split(",")) == {
            f"{namespace}/{name}=2"
            for namespace, name in ((_CODER[0], active), (_CODER[0], draining))
        }
        assert current.keys() - baseline.keys() == {
            (kind, _CODER[0], name)
            for kind, name in (
                ("Agent", new),
                *(
                    ("Agent", agent.replace(old, new, 1))
                    for kind, ns, agent in baseline
                    if kind == "Agent"
                    and ns == _CODER[0]
                    and agent.startswith(f"{old}-")
                ),
                ("WorkerPool", new),
                ("Harness", new),
                ("HorizontalPodAutoscaler", new),
                ("ServiceAccount", f"{new}-worker"),
            )
        }
        for key in current.keys() - baseline.keys():
            options = current[key]["metadata"]["annotations"][
                "argocd.argoproj.io/sync-options"
            ]
            assert "Prune=false" in options.split(","), key
        reaper_key = ("Deployment", "factory", "factory-reaper")
        expected_reaper = copy.deepcopy(baseline[reaper_key])
        reaper_env = expected_reaper["spec"]["template"]["spec"]["containers"][0]["env"]
        for entry in reaper_env:
            if entry["name"] in (
                "FACTORY_REAPER_POOLS",
                "FACTORY_REAPER_UNBOUND_POOLS",
            ):
                entry["value"] = _reaper_env(docs, entry["name"])
        if not any(e["name"] == "FACTORY_REAPER_UNBOUND_POOLS" for e in reaper_env):
            idx = next(
                i
                for i, e in enumerate(reaper_env)
                if e["name"] == "FACTORY_REAPER_POOLS"
            )
            reaper_env.insert(
                idx + 1,
                {
                    "name": "FACTORY_REAPER_UNBOUND_POOLS",
                    "value": _reaper_env(docs, "FACTORY_REAPER_UNBOUND_POOLS"),
                },
            )
        assert current[reaper_key] == expected_reaper

        config_key = ("ConfigMap", "factory", "factory-connector")
        expected_config = copy.deepcopy(baseline[config_key])
        expected_config["data"]["config.yaml"] = expected_config["data"][
            "config.yaml"
        ].replace(f"kagentAgent: {old}\n", f"kagentAgent: {active}\n")
        wave = "argocd.argoproj.io/sync-wave"
        route_wave = int(current[config_key]["metadata"]["annotations"][wave])
        for (kind, ns, name), obj in current.items():
            if ns == _CODER[0] and kind in {
                "Agent",
                "Harness",
                "WorkerPool",
                "HorizontalPodAutoscaler",
            }:
                assert int(obj["metadata"]["annotations"][wave]) < route_wave, name
        expected_config["metadata"]["annotations"][wave] = str(route_wave)
        connector = ("Deployment", "factory", "factory-connector")
        assert current[connector] == baseline[connector]
        assert current[config_key] == expected_config
        assert previous.keys() <= current.keys()
        changed = {key for key in previous if current[key] != previous[key]}
        expected_changes = {config_key, reaper_key}
        assert changed == expected_changes
        assert _one(docs, "Agent", _CODER[0], new)["spec"]["harnessRef"]["name"] == new
        previous = current


def test_active_pool_cannot_drain_itself(tmp_path):
    values = yaml.safe_load(_DEPLOY_VALUES.read_text())
    repo = values["repositories"][0]
    repo.update(pool="factory-agents", drainPools=["factory-agents"])
    overlay = tmp_path / "repositories.yaml"
    overlay.write_text(yaml.safe_dump({"repositories": values["repositories"]}))
    with pytest.raises(RuntimeError, match="active pool cannot also be a drain pool"):
        render_chart(
            [
                os.environ.get("HELM_BIN", "helm"),
                "template",
                "factory",
                str(_CHART),
                "-f",
                str(_DEPLOY_VALUES),
                "-f",
                str(overlay),
                "--set",
                "paused=false",
            ]
        )


def test_paused_deploy_values_scale_all_workers_and_loops_to_zero():
    docs = render_chart(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            "factory",
            str(_CHART),
            "--namespace",
            "kagent",
            "--values",
            str(_DEPLOY_VALUES),
        ]
    )
    pools = [d for d in docs if d.get("kind") == "WorkerPool"]
    assert len(pools) >= 12
    assert all(p["spec"]["replicas"] == 0 for p in pools)
    for pool in (_CODER,):
        hpa = _one(docs, "HorizontalPodAutoscaler", *pool)["spec"]
        assert hpa["minReplicas"] == 0
        assert hpa["maxReplicas"] == 1
        assert hpa["behavior"]["scaleDown"]["stabilizationWindowSeconds"] == 0
    assert _reaper_pools(docs) == f"{_CODER[0]}/{_CODER[1]}=0"
    assert _reaper_unbound(docs) == f"{_CODER[0]}/{_CODER[1]}"
    assert (
        _one(docs, "Deployment", "factory", "factory-connector")["spec"]["replicas"]
        == 0
    )
    assert (
        _one(docs, "Deployment", "factory-discord", "discord-bridge")["spec"][
            "replicas"
        ]
        == 0
    )
    assert not any(d["metadata"]["name"] == "factory-reviewer" for d in docs)
    cronjobs = [d for d in docs if d.get("kind") == "CronJob"]
    assert cronjobs and all(cj["spec"].get("suspend") is True for cj in cronjobs)
