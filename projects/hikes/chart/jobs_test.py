import os
from pathlib import Path
import subprocess

import yaml


def render(*values, values_file=None):
    args = ["--values", str(values_file)] if values_file else []
    for value in ("image.digest=sha256:" + "a" * 64, *values):
        args += ["--set", value]
    result = subprocess.check_output(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            "hikes",
            str(Path(__file__).parent),
            "--namespace",
            "hikes",
            *args,
        ],
        text=True,
    )
    return result, [doc for doc in yaml.safe_load_all(result) if doc]


def pod_of(doc):
    spec = doc["spec"]
    if doc["kind"] == "CronJob":
        spec = spec["jobTemplate"]["spec"]
    assert spec["template"]["spec"]["priorityClassName"] == "workload-standard"
    return spec["template"]["spec"]


def assert_no_r2(result, documents):
    """No R2 credential, R2 endpoint or R2 egress renders in namespace hikes."""
    for marker in (
        "R2_BUCKET",
        "factory-r2-public-mirror",
        "r2-s3",
        "r2.cloudflarestorage.com",
    ):
        assert marker not in result
    assert {
        d["metadata"]["name"]: d["spec"]["itemPath"]
        for d in documents
        if d["kind"] == "OnePasswordItem"
    } == {"ghcr-imagepull-secret": "vaults/k8s-homelab/items/ghcr-read-permissions"}
    assert sorted(
        d["metadata"]["name"] for d in documents if d["kind"] == "Secret"
    ) == [
        "hikes-hikes-s3",
        "hikes-hikes-state-s3",
        "hikes-roadworks-s3",
        "hikes-sepa-s3",
        "hikes-ukv-summits-s3",
        "hikes-ukv-walks-s3",
    ]
    for policy in (d for d in documents if d["kind"] == "CiliumNetworkPolicy"):
        for rule in policy["spec"].get("egress", []):
            assert "toCIDR" not in rule and "toEntities" not in rule


def test_writer_schedules_and_credentials():
    result, documents = render()
    assert sorted(
        d["kind"]
        for d in documents
        if d
        and d["metadata"].get("namespace") == "hikes"
        and d["kind"] in {"ResourceQuota", "LimitRange"}
    ) == ["LimitRange", "ResourceQuota"]
    claims = {
        doc["data"]["secretName"]: (doc["data"]["bucket"], doc["data"]["access"])
        for doc in documents
        if doc["kind"] == "ConfigMap"
        and doc["metadata"].get("labels", {}).get("factory.jomcgi.dev/garage-claim")
        == "true"
    }
    # The factory-public release mirrors the bucket (HOME-492). This
    # namespace holds no R2 credential and runs no mirror.
    assert claims == {
        "hikes-hikes-s3": ("hikes", "readwrite"),
        "hikes-hikes-state-s3": ("hikes-state", "readwrite"),
        "hikes-sepa-s3": ("sepa", "readwrite"),
        "hikes-roadworks-s3": ("roadworks", "readwrite"),
        "hikes-ukv-summits-s3": ("ukv-summits", "readwrite"),
        # hikes-ukv decodes files from another party. It cannot change the walks.
        "hikes-ukv-walks-s3": ("hikes", "read"),
    }
    assert_no_r2(result, documents)
    crons = {d["metadata"]["name"]: d for d in documents if d["kind"] == "CronJob"}
    # HOME-477 turned the writers on. They sync in wave 1, after the bootstrap.
    assert {name: d["spec"]["suspend"] for name, d in crons.items()} == {
        "hikes-catalogue": False,
        "hikes-refresh": False,
        "hikes-prune": False,
        "hikes-roadworks": False,
        "hikes-ukv": False,
    }
    assert all(
        d["metadata"]["annotations"]["argocd.argoproj.io/sync-wave"] == "1"
        for d in crons.values()
    )
    # met.no budget: odd hours at minute 40, clear of the hub's even-hour
    # refresh and both three-hourly Stars refreshes.
    assert crons["hikes-refresh"]["spec"]["schedule"] == "40 1-23/2 * * *"
    # Stars can start at minute 50 and needs the limit, so the Job ends by then.
    refresh = crons["hikes-refresh"]["spec"]["jobTemplate"]["spec"]
    assert (refresh["activeDeadlineSeconds"], refresh["backoffLimit"]) == (600, 1)
    assert crons["hikes-prune"]["spec"]["schedule"] == "10 * * * *"
    assert crons["hikes-catalogue"]["spec"]["schedule"] == "45 5 1 * *"
    # A crawl that WalkHighlands refused must not repeat three times.
    assert crons["hikes-catalogue"]["spec"]["jobTemplate"]["spec"]["backoffLimit"] == 1
    for mode in ("catalogue", "refresh", "prune"):
        container = pod_of(crons[f"hikes-{mode}"])["containers"][0]
        assert any(
            m["mountPath"] == "/var/lock/hikes" for m in container["volumeMounts"]
        )
        assert container["args"] == [mode]
        assert {
            e["valueFrom"]["secretKeyRef"]["name"]
            for e in container["env"]
            if "valueFrom" in e
        } == {"hikes-hikes-s3", "hikes-hikes-state-s3"}


def test_bootstrap_seeds_before_the_writers():
    _, documents = render()
    jobs = [d for d in documents if d["kind"] == "Job"]
    assert [d["metadata"]["name"] for d in jobs] == ["hikes-bootstrap"]
    job = jobs[0]
    assert job["metadata"]["annotations"]["argocd.argoproj.io/hook"] == "Sync"
    # The lock claim and the network policy sync in wave 0 with the hook.
    assert job["metadata"]["annotations"]["argocd.argoproj.io/sync-wave"] == "0"
    pod = pod_of(job)
    container = pod["containers"][0]
    assert container["args"] == ["bootstrap"]
    assert {
        "name": "writer-lock",
        "mountPath": "/var/lock/hikes",
        "readOnly": True,
    } in (container["volumeMounts"])
    assert {
        "name": "writer-lock",
        "persistentVolumeClaim": {"claimName": "hikes-writer-lock"},
    } in pod["volumes"]
    # The seed is the public jomcgi.dev copy of the last generation, so the
    # hook holds only the writer's Garage credential.
    env = {e["name"]: e for e in container["env"]}
    assert env["SEED_URL"]["value"] == "https://jomcgi.dev/data/hikes/latest.json"
    assert {
        e["valueFrom"]["secretKeyRef"]["name"]
        for e in container["env"]
        if "valueFrom" in e
    } == {"hikes-hikes-s3", "hikes-hikes-state-s3"}
    policy = next(
        d
        for d in documents
        if d["kind"] == "CiliumNetworkPolicy"
        and d["metadata"]["name"] == "hikes-bootstrap"
    )
    fqdns = {
        f["matchName"]: [p["port"] for to in rule["toPorts"] for p in to["ports"]]
        for rule in policy["spec"]["egress"]
        for f in rule.get("toFQDNs", [])
    }
    # Without WalkHighlands: a sync must not start a crawl.
    assert fqdns == {
        "jomcgi.dev": ["443"],
        "www.hill-bagging.co.uk": ["443"],
    }


def test_the_pause_switch_covers_every_deployed_publisher(tmp_path):
    """The deployed values with the switch in each position.

    Neither position is pinned, so an operator can pause the writers without a
    change to this test.
    """
    application = Path(__file__).parents[1] / "deploy" / "application.yaml"
    source = yaml.safe_load(application.read_text())["spec"]["source"]
    values_file = tmp_path / "values.yaml"
    values_file.write_text(yaml.safe_dump(source["helm"].get("valuesObject", {})))

    result, documents = render("suspendWriters=false", values_file=values_file)
    crons = {d["metadata"]["name"]: d for d in documents if d["kind"] == "CronJob"}
    assert {name: d["spec"]["suspend"] for name, d in crons.items()} == {
        "hikes-catalogue": False,
        "hikes-prune": False,
        "hikes-refresh": False,
        "hikes-roadworks": False,
        "hikes-transport": False,
        "hikes-ukv": False,
    }
    assert [d["metadata"]["name"] for d in documents if d["kind"] == "Job"] == [
        "hikes-bootstrap"
    ]
    assert_no_r2(result, documents)

    result, documents = render("suspendWriters=true", values_file=values_file)
    crons = [d for d in documents if d["kind"] == "CronJob"]
    assert len(crons) == 3 and all(d["spec"]["suspend"] for d in crons)
    assert not [d for d in documents if d["kind"] == "Job"]
    assert "SEED_URL" not in result
    assert_no_r2(result, documents)


def test_seed_url_must_be_https():
    try:
        render("seed.url=http://jomcgi.dev/data/hikes/latest.json")
    except subprocess.CalledProcessError:
        return
    raise AssertionError("an http seed URL rendered")


def test_roadworks_collects_the_nightly_export():
    _, documents = render()
    cron = next(
        d
        for d in documents
        if d["kind"] == "CronJob" and d["metadata"]["name"] == "hikes-roadworks"
    )
    assert cron["spec"]["schedule"] == "15 3,15 * * *"
    pod = pod_of(cron)
    container = pod["containers"][0]
    assert container["args"] == ["roadworks"]
    # Only the roadworks bucket key; no hikes key and no writer lock.
    assert {e["valueFrom"]["secretKeyRef"]["name"] for e in container["env"]} == {
        "hikes-roadworks-s3"
    }
    assert all(v["name"] != "writer-lock" for v in pod["volumes"])
    policy = next(
        d
        for d in documents
        if d["kind"] == "CiliumNetworkPolicy"
        and "hikes-roadworks" in d["metadata"]["name"]
    )
    fqdns = {
        name["matchName"]
        for rule in policy["spec"]["egress"]
        for name in rule.get("toFQDNs", [])
    }
    assert fqdns == {"downloads.srwr.scot", "srwrexport.blob.core.windows.net"}
    _, off = render("roadworks.enabled=false")
    assert all(d["metadata"]["name"] != "hikes-roadworks" for d in off)


def test_ukv_samples_walk_starts_from_the_hikes_generation():
    _, documents = render()
    cron = next(
        d
        for d in documents
        if d["kind"] == "CronJob" and d["metadata"]["name"] == "hikes-ukv"
    )
    assert cron["spec"]["schedule"] == "50 * * * *"
    pod = pod_of(cron)
    container = pod["containers"][0]
    assert container["args"] == ["ukv"]
    # It writes ukv-summits and reads the walk generation from hikes.
    refs = {e["name"]: e["valueFrom"]["secretKeyRef"]["name"] for e in container["env"]}
    assert refs == {
        "AWS_ENDPOINT_URL": "hikes-ukv-summits-s3",
        "AWS_REGION": "hikes-ukv-summits-s3",
        "AWS_ACCESS_KEY_ID": "hikes-ukv-summits-s3",
        "AWS_SECRET_ACCESS_KEY": "hikes-ukv-summits-s3",
        "BUCKET": "hikes-ukv-summits-s3",
        "WALKS_AWS_ACCESS_KEY_ID": "hikes-ukv-walks-s3",
        "WALKS_AWS_SECRET_ACCESS_KEY": "hikes-ukv-walks-s3",
        "WALKS_BUCKET": "hikes-ukv-walks-s3",
    }
    assert all(v["name"] != "writer-lock" for v in pod["volumes"])
    policy = next(
        d
        for d in documents
        if d["kind"] == "CiliumNetworkPolicy" and d["metadata"]["name"] == "hikes-ukv"
    )
    fqdns = {
        name["matchName"]
        for rule in policy["spec"]["egress"]
        for name in rule.get("toFQDNs", [])
    }
    assert fqdns == {"met-office-atmospheric-model-data.s3.amazonaws.com"}
    _, off = render("ukv.enabled=false")
    names = {(d["kind"], d["metadata"]["name"]) for d in off}
    assert not {name for name in names if name[1] == "hikes-ukv"}
    # Argo CD never prunes a bucket Secret, so the claim stays for the next start.
    assert ("Secret", "hikes-ukv-walks-s3") in names


def egress_fqdns(documents, name):
    policy = next(
        d
        for d in documents
        if d["kind"] == "CiliumNetworkPolicy" and d["metadata"]["name"] == name
    )
    return {
        f["matchName"]
        for rule in policy["spec"]["egress"]
        for f in rule.get("toFQDNs", [])
    }


def test_hill_download_reaches_catalogue_and_bootstrap_only():
    result, documents = render()
    assert "/input/dobih.csv" not in result
    hill_jobs = set()
    for doc in documents:
        if doc["kind"] not in {"Job", "CronJob"}:
            continue
        name = doc["metadata"]["name"]
        container = pod_of(doc)["containers"][0]
        env = {e["name"]: e.get("value") for e in container["env"]}
        fqdns = egress_fqdns(documents, name)
        if "HIKES_HILLS_ENABLED" not in env:
            assert "www.hill-bagging.co.uk" not in fqdns
            continue
        hill_jobs.add(name)
        assert env["HIKES_HILLS_ENABLED"] == "true"
        assert env["HIKES_DOBIH_VERSION"] == "18.6"
        assert (
            env["HIKES_DOBIH_URL"]
            == "https://www.hill-bagging.co.uk/dobih-downloads/hillcsv.zip"
        )
        assert len(env["HIKES_DOBIH_SHA256"]) == 64
        assert "www.hill-bagging.co.uk" in fqdns
    assert hill_jobs == {"hikes-catalogue", "hikes-bootstrap"}
    assert_no_r2(result, documents)


def test_hills_off_removes_the_download():
    result, documents = render("hills.enabled=false")
    assert "HIKES_HILLS_ENABLED" not in result
    assert "hill-bagging" not in result


def test_hill_source_must_be_https_and_pinned():
    for value in (
        "hills.url=http://www.hill-bagging.co.uk/dobih-downloads/hillcsv.zip",
        "hills.sha256=abc",
    ):
        try:
            render(value)
        except subprocess.CalledProcessError:
            continue
        raise AssertionError(f"{value} rendered")


def test_camping_membership_flag():
    for values, enabled in [((), False), (("campingMembership.enabled=true",), True)]:
        workload = render(*values)[0]
        assert ("CAMPING_MEMBERSHIP_ENABLED" in workload) == enabled


def test_sepa_opt_in():
    _, documents = render("sepa.enabled=true")
    jobs = [
        d
        for d in documents
        if d["kind"] == "CronJob" and d["metadata"]["name"] == "hikes-sepa"
    ]
    assert len(jobs) == 1
    assert pod_of(jobs[0])["containers"][0]["args"] == ["sepa"]
    policy = next(
        d
        for d in documents
        if d["kind"] == "CiliumNetworkPolicy" and "hikes-sepa" in d["metadata"]["name"]
    )
    assert [
        fqdn for rule in policy["spec"]["egress"] for fqdn in rule.get("toFQDNs", [])
    ] == [{"matchName": "timeseries.sepa.org.uk"}]


def test_transport_opt_in():
    for values, expected in [
        ([], False),
        (["transport.enabled=true"], True),
        (["transport.enabled=true", "suspendWriters=true"], False),
    ]:
        _, docs = render("campingMembership.enabled=true", *values)
        jobs = {d["metadata"]["name"]: d for d in docs if d["kind"] == "CronJob"}
        assert ("hikes-transport" in jobs) == expected
        if not expected:
            continue
        # One object beside the walks: no key for the state of the generations.
        env = pod_of(jobs["hikes-transport"])["containers"][0]["env"]
        assert {e["name"]: e["valueFrom"]["secretKeyRef"]["name"] for e in env} == {
            name: "hikes-hikes-s3"
            for name in (
                "AWS_ENDPOINT_URL",
                "AWS_REGION",
                "AWS_ACCESS_KEY_ID",
                "AWS_SECRET_ACCESS_KEY",
                "BUCKET",
            )
        }
