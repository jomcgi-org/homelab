"""Publish the session-mesh-bridge-ca certificate as a ClusterTrustBundle.

Callers of broker-meter in other namespaces mount the bundle to verify its
certificate. cert-manager writes the CA certificate next to the leaf in
Secret/broker-meter-tls. The Job mounts only that one public entry, so it needs
no access to a Secret through the API.

Uses only the Python standard library and the pod's ServiceAccount credentials.
"""

import json
import os
import ssl
import urllib.error
import urllib.request

SA_DIR = "/var/run/secrets/kubernetes.io/serviceaccount"
CA_FILE = "/etc/bridge-ca/ca.crt"
BUNDLE = "session-mesh-bridge-ca"
COLLECTION = "/apis/certificates.k8s.io/v1/clustertrustbundles"


def in_cluster_request(sa_dir=SA_DIR):
    """Return request(method, path, body) -> (status, object) for the API server."""
    host = os.environ["KUBERNETES_SERVICE_HOST"]
    port = os.environ["KUBERNETES_SERVICE_PORT"]
    if ":" in host:
        host = f"[{host}]"
    with open(f"{sa_dir}/token", encoding="utf-8") as f:
        token = f.read().strip()
    context = ssl.create_default_context(cafile=f"{sa_dir}/ca.crt")

    def request(method, path, body=None):
        req = urllib.request.Request(
            f"https://{host}:{port}{path}",
            method=method,
            data=None if body is None else json.dumps(body).encode(),
            headers={
                "Authorization": f"Bearer {token}",
                "Accept": "application/json",
                "Content-Type": "application/json",
            },
        )
        try:
            with urllib.request.urlopen(req, context=context, timeout=30) as resp:
                return resp.status, json.load(resp)
        except urllib.error.HTTPError as e:
            if e.code == 404:
                return 404, None
            detail = e.read().decode("utf-8", errors="replace")
            raise SystemExit(f"{method} {path}: {e.code} {detail}") from e

    return request


def sync(request, ca_crt):
    """Create or correct the bundle. Return what was done."""
    if "-----BEGIN CERTIFICATE-----" not in ca_crt or "PRIVATE KEY" in ca_crt:
        raise SystemExit("ca.crt must hold certificates only")
    status, current = request("GET", f"{COLLECTION}/{BUNDLE}")
    if status == 404:
        request(
            "POST",
            COLLECTION,
            {
                "apiVersion": "certificates.k8s.io/v1",
                "kind": "ClusterTrustBundle",
                "metadata": {"name": BUNDLE},
                "spec": {"trustBundle": ca_crt},
            },
        )
        return "created"
    if current["spec"].get("trustBundle") == ca_crt:
        return "current"
    current["spec"]["trustBundle"] = ca_crt
    request("PUT", f"{COLLECTION}/{BUNDLE}", current)
    return "updated"


def main():
    with open(CA_FILE, encoding="utf-8") as f:
        ca_crt = f.read()
    print(f"ClusterTrustBundle {BUNDLE} {sync(in_cluster_request(), ca_crt)}")


if __name__ == "__main__":
    main()
