import os
from pathlib import Path
import subprocess

import yaml


def test_writer_without_mirror():
    cmd = [
        os.environ["HELM_BIN"],
        "template",
        "stars-forecast",
        str(Path(__file__).parent),
        "--namespace",
        "stars-forecast",
        "--set",
        "image.digest=sha256:" + "a" * 64,
    ]
    for enabled in [False, True]:
        docs = list(
            yaml.safe_load_all(
                subprocess.check_output(
                    cmd + ["--set", f"refreshEnabled={str(enabled).lower()}"]
                )
            )
        )
        assert sorted(
            d["kind"]
            for d in docs
            if d
            and d["metadata"].get("namespace") == "stars-forecast"
            and d["kind"] in {"ResourceQuota", "LimitRange"}
        ) == ["LimitRange", "ResourceQuota"]
        pull = next(
            d
            for d in docs
            if d
            and d["kind"] == "OnePasswordItem"
            and d["metadata"]["name"] == "ghcr-imagepull-secret"
        )
        assert pull["type"] == "kubernetes.io/dockerconfigjson"
        jobs = {
            d["metadata"]["name"]: d["spec"]
            for d in docs
            if d and d["kind"] == "CronJob"
        }
        assert jobs["grid"]["schedule"] == "0 */6 * * *"
        assert ("refresh" in jobs) == enabled
        assert "prune" not in jobs
        hooks = {d["metadata"]["name"]: d for d in docs if d and d["kind"] == "Job"}
        assert ("inputs" in hooks) == enabled
        for job in [spec["jobTemplate"] for spec in jobs.values()] + list(
            hooks.values()
        ):
            assert (
                job["spec"]["template"]["spec"]["priorityClassName"]
                == "workload-standard"
            )
        if enabled:
            # met.no budget: 50 minutes after the hub's stars-refresh.
            assert jobs["refresh"]["schedule"] == "50 */3 * * *"
            assert jobs["refresh"]["concurrencyPolicy"] == "Forbid"
            # The inputs hook imports grid and climatology in wave 0; the
            # refresh CronJob syncs after it, in wave 1.
            refresh = next(
                d
                for d in docs
                if d and d["kind"] == "CronJob" and d["metadata"]["name"] == "refresh"
            )
            assert (
                refresh["metadata"]["annotations"]["argocd.argoproj.io/sync-wave"]
                == "1"
            )
            meta = hooks["inputs"]["metadata"]["annotations"]
            assert meta["argocd.argoproj.io/hook"] == "Sync"
            assert meta["argocd.argoproj.io/sync-wave"] == "0"
            container = hooks["inputs"]["spec"]["template"]["spec"]["containers"][0]
            assert container["args"] == ["inputs"]
        # The factory-public release mirrors the bucket (HOME-492). This
        # namespace holds no R2 write credential and runs no mirror.
        assert "stars-forecast-stars-forecast-mirror" not in jobs
        rendered = yaml.safe_dump_all(docs)
        assert "R2_BUCKET" not in rendered
        assert "factory-r2-public-mirror" not in rendered


def render(*values):
    cmd = [
        os.environ["HELM_BIN"],
        "template",
        "stars-forecast",
        str(Path(__file__).parent),
        "--namespace",
        "stars-forecast",
        "--set",
        "image.digest=sha256:" + "a" * 64,
    ]
    for value in values:
        cmd += ["--set", value]
    return [d for d in yaml.safe_load_all(subprocess.check_output(cmd)) if d]


def cronjob(docs, name):
    return next(
        d for d in docs if d["kind"] == "CronJob" and d["metadata"]["name"] == name
    )


def test_refresh_publishes_every_clear_hour():
    refresh = cronjob(render(), "refresh")
    writer = refresh["spec"]["jobTemplate"]["spec"]["template"]["spec"]["containers"][0]
    assert {"name": "STARS_PUBLISH_CONNECTOR_SITES", "value": "true"} in writer["env"]


def test_places_job_imports_open_names():
    docs = render()
    places = cronjob(docs, "places")
    assert places["spec"]["schedule"] == "25 */6 * * *"
    assert places["spec"]["concurrencyPolicy"] == "Forbid"
    container = places["spec"]["jobTemplate"]["spec"]["template"]["spec"]["containers"][
        0
    ]
    assert container["args"] == ["places"]
    env = {e["name"]: e for e in container["env"]}
    assert (
        env["OS_OPEN_NAMES_LISTING"]["value"]
        == "https://api.os.uk/downloads/v1/products/OpenNames/downloads"
    )
    # Only the private state bucket: no R2 and no public bucket credential.
    assert {
        e["valueFrom"]["secretKeyRef"]["name"]
        for e in container["env"]
        if "valueFrom" in e
    } == {"stars-forecast-stars-state-s3"}
    policy = next(
        d
        for d in docs
        if d["kind"] == "CiliumNetworkPolicy" and d["metadata"]["name"] == "places"
    )
    fqdns = {
        f["matchName"]
        for rule in policy["spec"]["egress"]
        for f in rule.get("toFQDNs", [])
    }
    assert fqdns == {
        "api.os.uk",
        "omseprd1stdstordownload.blob.core.windows.net",
    }
    refresh = cronjob(docs, "refresh")
    writer = refresh["spec"]["jobTemplate"]["spec"]["template"]["spec"]["containers"][0]
    assert {"name": "OS_OPEN_NAMES_STATE", "value": "true"} in writer["env"]


def test_open_names_off_removes_the_job_and_the_read():
    docs = render("openNames.enabled=false")
    assert not [d for d in docs if d["metadata"].get("name") == "places"]
    assert "OS_OPEN_NAMES" not in yaml.safe_dump_all(docs)


def test_camping_membership_flag():
    for values, enabled in [((), False), (("campingMembership.enabled=true",), True)]:
        workload = str(cronjob(render("refreshEnabled=true", *values), "refresh"))
        assert ("CAMPING_MEMBERSHIP_ENABLED" in workload) == enabled
