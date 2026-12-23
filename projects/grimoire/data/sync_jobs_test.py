"""Argo CD can finish each sync of Grimoire's private data."""

from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parent
# The kustomization of resources/ also lists files of the deploy directory.
FOLDERS = (ROOT / "resources", ROOT.parent / "deploy")


def test_a_stuck_job_ends():
    """A sync waits for its Jobs. If a pod cannot start and its Job has no
    deadline, that sync never ends, and no later commit reaches the cluster."""
    jobs = {
        doc["metadata"]["name"]: doc["spec"]
        for folder in FOLDERS
        for path in folder.glob("*.yaml")
        for doc in yaml.safe_load_all(path.read_text())
        if doc and doc["kind"] == "Job"
    }
    deadlines = {name: job.get("activeDeadlineSeconds") for name, job in jobs.items()}
    assert deadlines == {
        "grimoire-db-grants": 900,
        # It waits for the backup key, which garage-init writes.
        "grimoire-db-init": 1800,
        "grimoire-issuer-rewrite": 900,
    }
    for name, job in jobs.items():
        # The kubelet starts a failed container again at once, then after 10, 20
        # and 40 seconds, and so on up to 300. The deadline leaves time for each.
        waits = sum(min(10 * 2**n, 300) for n in range(job["backoffLimit"] - 1))
        assert waits < deadlines[name], name


def test_a_failed_sync_starts_again():
    application = yaml.safe_load((ROOT / "application.yaml").read_text())
    assert application["spec"]["syncPolicy"]["retry"]["limit"] == -1
