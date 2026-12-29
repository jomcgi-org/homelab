"""Loopback-only on-demand trigger for Bazel seedRefresh and tagRefresh CronJobs.

Listens solely on 127.0.0.1:8080 inside pod bazel-refresh-trigger-0 (reached
only via kubectl port-forward by factory-node1-sessions). Accepts zero user
parameters: copies the fixed CronJob spec.jobTemplate verbatim and enforces
single-flight against active Jobs for that component.

`trigger.py weekly-rebase` is the one-shot mode of CronJob bazel-weekly-rebase.
It runs the tag-refresh jobTemplate once with --force-rebase, so the weekly
rebase has no copy of the image, arguments or volumes that can drift.
"""

from __future__ import annotations

import copy
import http.server
import json
import os
import re
import ssl
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

NAMESPACE = os.environ.get("POD_NAMESPACE", "ate-system")
API_SERVER = os.environ.get("KUBE_API_URL", "https://kubernetes.default.svc")
TOKEN_PATH = os.environ.get(
    "KUBE_TOKEN_PATH", "/var/run/secrets/kubernetes.io/serviceaccount/token"
)
CA_PATH = os.environ.get(
    "KUBE_CA_PATH", "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
)

ALLOWED_TRIGGERS: dict[str, tuple[str, str]] = {
    "/trigger/tag-refresh": (
        "bazel-scaleset-ate-ci-runner-tag-refresh",
        "tag-refresh",
    ),
    "/trigger/seed-refresh": (
        "bazel-scaleset-ate-ci-runner-refresh",
        "seed-refresh",
    ),
}

# Longer than activeDeadlineSeconds of a tag refresh (4500), and shorter than
# that of CronJob bazel-weekly-rebase (6000).
REBASE_WAIT_SECONDS = 5400
REBASE_POLL_SECONDS = 10


def build_manual_job(cronjob: dict, cronjob_name: str) -> dict:
    """Build a batch/v1 Job from a CronJob's spec.jobTemplate verbatim."""
    cj_meta = cronjob.get("metadata", {})
    tpl = cronjob["spec"]["jobTemplate"]
    tpl_meta = tpl.get("metadata", {})
    annotations = dict(tpl_meta.get("annotations") or {})
    annotations["cronjob.kubernetes.io/instantiate"] = "manual"
    labels = dict(tpl_meta.get("labels") or {})
    return {
        "apiVersion": "batch/v1",
        "kind": "Job",
        "metadata": {
            "generateName": f"{cronjob_name}-manual-",
            "namespace": NAMESPACE,
            "labels": labels,
            "annotations": annotations,
            "ownerReferences": [
                {
                    "apiVersion": "batch/v1",
                    "kind": "CronJob",
                    "name": cronjob_name,
                    "uid": cj_meta["uid"],
                    "controller": True,
                    "blockOwnerDeletion": True,
                }
            ],
        },
        "spec": tpl["spec"],
    }


def next_slot(schedule: str, now: float) -> int:
    """Return the next run of a `*/N * * * *` schedule, in minutes since epoch."""
    match = re.fullmatch(r"\*/(\d+) \* \* \* \*", schedule)
    if match is None or 60 % int(match[1]):
        raise ValueError(f"cannot compute the next run of schedule {schedule!r}")
    step = int(match[1])
    return (int(now // 60) // step + 1) * step


def build_rebase_job(cronjob: dict, cronjob_name: str, now: float) -> dict:
    """Build the tag-refresh Job with --force-rebase, as the next scheduled run.

    The CronJob controller names each Job after its scheduled minute. At that
    minute it finds this Job, puts it in status.active, and starts no other
    refresh until it ends (concurrencyPolicy: Forbid). A refresh of the old
    chain that ends after the rebase would otherwise replace the new tag.
    """
    job = copy.deepcopy(build_manual_job(cronjob, cronjob_name))
    del job["metadata"]["generateName"]
    slot = next_slot(cronjob["spec"]["schedule"], now)
    job["metadata"]["name"] = f"{cronjob_name}-{slot}"
    (container,) = job["spec"]["template"]["spec"]["containers"]
    if container["args"][0] != "refresh-tag":
        raise ValueError(f"unexpected command {container['args'][0]!r}")
    if "--force-rebase" not in container["args"]:
        container["args"].append("--force-rebase")
    return job


def has_active_job(job_list: dict) -> str | None:
    """Return the name of any currently active Job in a JobList."""
    for item in job_list.get("items", []):
        status = item.get("status") or {}
        if status.get("active", 0) > 0:
            return item.get("metadata", {}).get("name", "unknown")
    return None


class KubeClient:
    def __init__(
        self,
        api_server: str = API_SERVER,
        token_path: str = TOKEN_PATH,
        ca_path: str = CA_PATH,
    ) -> None:
        self.api_server = api_server.rstrip("/")
        self.token_path = token_path
        self.ca_path = ca_path

    def _request(self, method: str, path: str, body: dict | None = None) -> dict:
        with open(self.token_path, encoding="utf-8") as fh:
            token = fh.read().strip()
        data = json.dumps(body).encode("utf-8") if body is not None else None
        headers = {
            "Authorization": f"Bearer {token}",
            "Accept": "application/json",
        }
        if data is not None:
            headers["Content-Type"] = "application/json"
        req = urllib.request.Request(
            f"{self.api_server}{path}", data=data, headers=headers, method=method
        )
        ctx = ssl.create_default_context(cafile=self.ca_path)
        with urllib.request.urlopen(req, context=ctx, timeout=15) as resp:
            return json.loads(resp.read().decode("utf-8"))

    def list_jobs(self, component: str) -> dict:
        selector = urllib.parse.quote(f"app.kubernetes.io/component={component}")
        return self._request(
            "GET",
            f"/apis/batch/v1/namespaces/{NAMESPACE}/jobs?labelSelector={selector}",
        )

    def get_cronjob(self, name: str) -> dict:
        return self._request(
            "GET",
            f"/apis/batch/v1/namespaces/{NAMESPACE}/cronjobs/{name}",
        )

    def create_job(self, job: dict) -> dict:
        return self._request(
            "POST",
            f"/apis/batch/v1/namespaces/{NAMESPACE}/jobs",
            body=job,
        )


def trigger_cronjob(client: KubeClient, path: str) -> tuple[int, dict]:
    target = ALLOWED_TRIGGERS.get(path)
    if target is None:
        return 404, {"error": "unknown trigger"}
    cronjob_name, component = target
    active = has_active_job(client.list_jobs(component))
    if active is not None:
        return 409, {
            "error": "job already active",
            "cronjob": cronjob_name,
            "active_job": active,
        }
    cronjob = client.get_cronjob(cronjob_name)
    created = client.create_job(build_manual_job(cronjob, cronjob_name))
    return 201, {
        "cronjob": cronjob_name,
        "job": created.get("metadata", {}).get("name", ""),
    }


def weekly_rebase(client: KubeClient, clock=time.time, sleep=time.sleep) -> str:
    """Create the rebase Job when no tag refresh is active. Return its name."""
    cronjob_name, component = ALLOWED_TRIGGERS["/trigger/tag-refresh"]
    deadline = clock() + REBASE_WAIT_SECONDS
    while True:
        blocker = has_active_job(client.list_jobs(component))
        if blocker is None:
            job = build_rebase_job(
                client.get_cronjob(cronjob_name), cronjob_name, clock()
            )
            try:
                return client.create_job(job)["metadata"]["name"]
            except urllib.error.HTTPError as exc:
                if exc.code != 409:
                    raise
                # The scheduled run took this slot first.
                blocker = job["metadata"]["name"]
        if clock() >= deadline:
            raise TimeoutError(f"tag refresh {blocker} is still active")
        print(f"waiting for {blocker}", flush=True)
        sleep(REBASE_POLL_SECONDS)


def make_handler(client: KubeClient):
    class TriggerHandler(http.server.BaseHTTPRequestHandler):
        def _send(self, code: int, payload: dict) -> None:
            raw = (json.dumps(payload) + "\n").encode("utf-8")
            self.send_response(code)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

        def do_GET(self) -> None:  # noqa: N802
            if self.path == "/healthz":
                self._send(200, {"status": "ok"})
                return
            self._send(404, {"error": "not found"})

        def do_POST(self) -> None:  # noqa: N802
            # Drain and ignore any request body: zero user inputs are accepted.
            length = int(self.headers.get("Content-Length") or "0")
            if length > 0:
                self.rfile.read(min(length, 65536))
            try:
                code, payload = trigger_cronjob(client, self.path)
            except urllib.error.HTTPError as exc:
                self._send(502, {"error": f"kube api HTTP {exc.code}"})
                return
            except Exception as exc:  # noqa: BLE001
                self._send(500, {"error": str(exc)})
                return
            self._send(code, payload)

        def log_message(self, format: str, *args) -> None:  # noqa: A002
            return

    return TriggerHandler


def main() -> None:
    bind_host = "127.0.0.1"
    bind_port = int(os.environ.get("TRIGGER_PORT", "8080"))
    server = http.server.ThreadingHTTPServer(
        (bind_host, bind_port), make_handler(KubeClient())
    )
    server.serve_forever()


if __name__ == "__main__":
    if sys.argv[1:] == ["weekly-rebase"]:
        print(f"created {weekly_rebase(KubeClient())}")
    else:
        main()
