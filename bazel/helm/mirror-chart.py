#!/usr/bin/env python3
"""Mirror a pinned upstream Helm chart archive into GHCR as an OCI chart.

Usage: mirror-chart.py {digest|check|push} <lock.json>...

A lock file pins one upstream archive and the OCI manifest we publish for it:

    {"source": "https://.../cilium-1.20.4.tgz", "sha256": "<archive sha256>",
     "repository": "ghcr.io/jomcgi/homelab/upstream-charts",
     "chart": "cilium", "version": "1.20.4", "digest": "sha256:<manifest>"}

The manifest is built here, not by `helm push`: helm stamps the archive's
ctime into an annotation, so each download would publish a new digest. These
bytes depend only on the archive, so the lock can name the digest before
the first push, and a second push of the same version changes nothing.

- digest: download, verify sha256, print the manifest digest and fail if
  it differs from the lock. No registry.
- check: verify the registry tag, if present, serves the locked digest. With
  --source, also download and rebuild the manifest. Never writes.
- push: when the tag is absent, download, verify, rebuild and push. Then
  read the tag back and require the locked digest. A present tag needs no
  download, so an upstream outage cannot block a re-run.

GHCR_TOKEN (with GHCR_USER, default jomcgi) authenticates registry calls.
"""

import argparse
import base64
import hashlib
import http.client
import io
import json
import os
import re
import sys
import tarfile
import time
import urllib.error
import urllib.parse
import urllib.request

MANIFEST_TYPE = "application/vnd.oci.image.manifest.v1+json"
CONFIG_TYPE = "application/vnd.cncf.helm.config.v1+json"
LAYER_TYPE = "application/vnd.cncf.helm.chart.content.v1.tar+gzip"
LOCK_KEYS = {"source", "sha256", "repository", "chart", "version", "digest"}
# Seconds before each retry of a 5xx or a connection error (ghcr.io answered
# EOF during the GitHub incident of 2026-12-02). Tests set this to zeros.
RETRY_DELAYS = (2, 5, 15)


class MirrorError(Exception):
    pass


def sha256(data):
    return "sha256:" + hashlib.sha256(data).hexdigest()


def load_lock(path):
    with open(path, encoding="utf-8") as f:
        lock = json.load(f)
    if set(lock) != LOCK_KEYS:
        raise MirrorError(f"{path}: keys must be exactly {sorted(LOCK_KEYS)}")
    if not re.fullmatch(r"[0-9a-f]{64}", lock["sha256"]):
        raise MirrorError(f"{path}: sha256 must be 64 lowercase hex digits")
    if not re.fullmatch(r"sha256:[0-9a-f]{64}", lock["digest"]):
        raise MirrorError(f"{path}: digest must be sha256:<64 hex>")
    if not lock["source"].startswith("https://"):
        raise MirrorError(f"{path}: source must be an https URL")
    return lock


def chart_metadata(archive, lock):
    """Read the top-level scalars of <chart>/Chart.yaml from the archive."""
    member = f"{lock['chart']}/Chart.yaml"
    with tarfile.open(fileobj=io.BytesIO(archive), mode="r:gz") as tar:
        try:
            text = tar.extractfile(member).read().decode("utf-8")
        except (KeyError, AttributeError):
            raise MirrorError(f"archive has no {member}") from None
    meta = {}
    for key in ("apiVersion", "name", "version"):
        match = re.search(rf"^{key}:\s*['\"]?([^'\"\s#]+)", text, re.M)
        if not match:
            raise MirrorError(f"{member} has no {key}")
        meta[key] = match.group(1)
    if meta["name"] != lock["chart"] or meta["version"] != lock["version"]:
        raise MirrorError(
            f"archive is {meta['name']} {meta['version']}, "
            f"lock says {lock['chart']} {lock['version']}"
        )
    return meta


def encode(obj):
    return json.dumps(obj, sort_keys=True, separators=(",", ":")).encode()


def build(archive, lock):
    """Return (config, manifest) bytes for a verified archive."""
    if sha256(archive) != "sha256:" + lock["sha256"]:
        raise MirrorError(
            f"{lock['source']} has {sha256(archive)}, lock pins sha256:{lock['sha256']}"
        )
    meta = chart_metadata(archive, lock)
    config = encode(meta)
    manifest = encode(
        {
            "schemaVersion": 2,
            "mediaType": MANIFEST_TYPE,
            "config": {
                "mediaType": CONFIG_TYPE,
                "digest": sha256(config),
                "size": len(config),
            },
            "layers": [
                {
                    "mediaType": LAYER_TYPE,
                    "digest": sha256(archive),
                    "size": len(archive),
                }
            ],
            "annotations": {
                "org.opencontainers.image.title": meta["name"],
                "org.opencontainers.image.version": meta["version"],
                "org.opencontainers.image.source": lock["source"],
            },
        }
    )
    return config, manifest


def with_retries(fn):
    """Run fn, retrying connection errors and 5xx responses.

    urllib raises a dropped connection (EOF before the status line) as
    http.client.RemoteDisconnected, an OSError but not a URLError, so this
    catches OSError. HTTPError is also an OSError and must come first.
    """
    for delay in (*RETRY_DELAYS, None):
        try:
            return fn()
        except urllib.error.HTTPError as err:
            if err.code < 500 or delay is None:
                raise
            err.close()
        except (OSError, http.client.HTTPException):
            if delay is None:
                raise
        time.sleep(delay)


def download(url):
    def get():
        with urllib.request.urlopen(url, timeout=60) as resp:
            return resp.read()

    return with_retries(get)


class Registry:
    """Minimal OCI distribution client for one repository."""

    def __init__(self, repository, actions="pull"):
        host, _, self.path = repository.partition("/")
        self.base = f"https://{host}/v2/{self.path}"
        self.host = host
        self.actions = actions
        self.token = None

    def _authenticate(self, challenge):
        params = dict(re.findall(r'(\w+)="([^"]*)"', challenge))
        query = {"service": params.get("service", self.host)}
        query["scope"] = f"repository:{self.path}:{self.actions}"
        req = urllib.request.Request(
            params["realm"] + "?" + urllib.parse.urlencode(query)
        )
        secret = os.environ.get("GHCR_TOKEN")
        if secret:
            user = os.environ.get("GHCR_USER", "jomcgi")
            basic = base64.b64encode(f"{user}:{secret}".encode()).decode()
            req.add_header("Authorization", "Basic " + basic)

        def get():
            with urllib.request.urlopen(req, timeout=60) as resp:
                return json.load(resp)["token"]

        self.token = with_retries(get)

    def request(self, method, url, data=None, headers=None, retry=True):
        req = urllib.request.Request(url, data=data, method=method)
        for k, v in (headers or {}).items():
            req.add_header(k, v)
        if self.token:
            req.add_header("Authorization", "Bearer " + self.token)

        def send():
            with urllib.request.urlopen(req, timeout=120) as resp:
                return resp.status, dict(resp.headers), resp.read()

        try:
            return with_retries(send)
        except urllib.error.HTTPError as err:
            if err.code == 401 and retry:
                self._authenticate(err.headers.get("WWW-Authenticate", ""))
                return self.request(method, url, data, headers, retry=False)
            return err.code, dict(err.headers), err.read()

    def get_manifest(self, tag):
        status, _, body = self.request(
            "GET", f"{self.base}/manifests/{tag}", headers={"Accept": MANIFEST_TYPE}
        )
        if status == 404:
            return None
        if status != 200:
            raise MirrorError(f"GET manifest {tag}: HTTP {status}")
        return body

    def put_blob(self, data):
        digest = sha256(data)
        status, _, _ = self.request("HEAD", f"{self.base}/blobs/{digest}")
        if status == 200:
            return
        # A failed PUT can end its upload session, so start a new one.
        for _ in range(2):
            status, headers, _ = self.request("POST", f"{self.base}/blobs/uploads/")
            if status != 202:
                raise MirrorError(f"start blob upload: HTTP {status}")
            location = urllib.parse.urljoin(self.base, headers["Location"])
            sep = "&" if "?" in location else "?"
            status, _, _ = self.request(
                "PUT",
                f"{location}{sep}digest={digest}",
                data=data,
                headers={"Content-Type": "application/octet-stream"},
            )
            if status == 201:
                return
        raise MirrorError(f"upload blob {digest}: HTTP {status}")

    def put_manifest(self, tag, manifest):
        status, _, _ = self.request(
            "PUT",
            f"{self.base}/manifests/{tag}",
            data=manifest,
            headers={"Content-Type": MANIFEST_TYPE},
        )
        if status != 201:
            raise MirrorError(f"put manifest {tag}: HTTP {status}")


def verify_published(lock, served):
    """Require the served manifest to be the locked one, layer included."""
    ref = f"{lock['repository']}/{lock['chart']}:{lock['version']}"
    if sha256(served) != lock["digest"]:
        raise MirrorError(f"{ref} serves {sha256(served)}, lock pins {lock['digest']}")
    layers = json.loads(served)["layers"]
    if [layer["digest"] for layer in layers] != ["sha256:" + lock["sha256"]]:
        raise MirrorError(f"{ref} layer is not the pinned archive")
    return ref


def rebuild(path, lock, show=False):
    """Download, verify and rebuild; the result must carry the locked digest."""
    archive = download(lock["source"])
    config, manifest = build(archive, lock)
    if show:
        print(
            f"{lock['repository']}/{lock['chart']}:{lock['version']}@{sha256(manifest)}"
        )
    if sha256(manifest) != lock["digest"]:
        raise MirrorError(
            f"{path}: built manifest is {sha256(manifest)}, lock pins {lock['digest']}"
        )
    return archive, config, manifest


def run(mode, path, source):
    lock = load_lock(path)
    ref = f"{lock['repository']}/{lock['chart']}:{lock['version']}"
    if mode == "digest" or source:
        rebuild(path, lock, show=mode == "digest")
        if mode == "digest":
            return
    actions = "pull,push" if mode == "push" else "pull"
    registry = Registry(lock["repository"] + "/" + lock["chart"], actions)
    served = registry.get_manifest(lock["version"])
    if served is None:
        if mode == "check":
            print(f"{ref} is not published yet; main publishes it.")
            return
        archive, config, manifest = rebuild(path, lock)
        registry.put_blob(config)
        registry.put_blob(archive)
        registry.put_manifest(lock["version"], manifest)
        served = registry.get_manifest(lock["version"])
        if served is None:
            raise MirrorError(f"{ref} is absent after the push")
        print(f"Pushed {ref}")
    verify_published(lock, served)
    print(f"{ref}@{lock['digest']} verified")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("mode", choices=("digest", "check", "push"))
    parser.add_argument("locks", nargs="+")
    parser.add_argument(
        "--source", action="store_true", help="check: also rebuild from upstream"
    )
    parser.add_argument(
        "--archive-out", help="digest: save the verified upstream chart"
    )
    args = parser.parse_args(argv)
    if args.archive_out and (args.mode != "digest" or len(args.locks) != 1):
        parser.error("--archive-out requires digest and a single lock")
    try:
        for path in args.locks:
            if args.archive_out:
                archive, _, _ = rebuild(path, load_lock(path), show=True)
                with open(args.archive_out, "wb") as output:
                    output.write(archive)
            else:
                run(args.mode, path, args.source)
    except (MirrorError, urllib.error.URLError, OSError) as err:
        print(f"mirror-chart: {err}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
