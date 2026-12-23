"""Publish the internal factory-auth CA certificate to ConfigMap and ClusterTrustBundle.

cert-manager writes the self-signed internal CA to Secret/factory-auth-internal-ca
in the edge namespace. This job waits for that Secret's ca.crt entry and adds
the CA that signed the served certificate, if it is another one. Then it:
  1. Updates ConfigMap/factory-auth-internal-ca in edge (for BackendTLSPolicy).
  2. Creates or updates the certificates.k8s.io/v1 ClusterTrustBundle
     factory-auth-internal (for projected volumes in every other namespace).

Uses only the Python standard library and the pod's ServiceAccount credentials.
"""

import base64
import json
import os
import ssl
import time
import urllib.error
import urllib.request

SA_DIR = "/var/run/secrets/kubernetes.io/serviceaccount"
SECRET_NAME = "factory-auth-internal-ca"
SERVED_SECRET_NAME = "factory-auth-internal-tls"
CONFIGMAP_NAME = "factory-auth-internal-ca"
TRUST_BUNDLE_NAME = "factory-auth-internal"
DEFAULT_TIMEOUT_SECONDS = 300.0
DEFAULT_POLL_INTERVAL_SECONDS = 5.0


class KubeClient:
    """Minimal Kubernetes JSON REST client backed by urllib."""

    def __init__(self, api_url, token, ssl_context, timeout=30):
        self.api_url = api_url.rstrip("/")
        self.token = token
        self.ssl_context = ssl_context
        self.timeout = timeout

    @classmethod
    def in_cluster(cls, sa_dir=SA_DIR):
        host = os.environ["KUBERNETES_SERVICE_HOST"]
        port = os.environ["KUBERNETES_SERVICE_PORT"]
        if ":" in host and not host.startswith("["):
            host = f"[{host}]"
        with open(f"{sa_dir}/token", encoding="utf-8") as f:
            token = f.read().strip()
        ctx = ssl.create_default_context(cafile=f"{sa_dir}/ca.crt")
        return cls(f"https://{host}:{port}", token, ctx)

    def request(self, method, path, body=None, allow_statuses=()):
        headers = {
            "Authorization": f"Bearer {self.token}",
            "Accept": "application/json",
        }
        data = None
        if body is not None:
            headers["Content-Type"] = "application/json"
            data = json.dumps(body).encode("utf-8")
        req = urllib.request.Request(
            self.api_url + path,
            method=method,
            data=data,
            headers=headers,
        )
        try:
            with urllib.request.urlopen(
                req, context=self.ssl_context, timeout=self.timeout
            ) as resp:
                return resp.status, json.load(resp)
        except urllib.error.HTTPError as e:
            if e.code in allow_statuses:
                return e.code, None
            detail = e.read().decode("utf-8", errors="replace")
            raise SystemExit(f"{method} {path}: {e.code} {detail}")


def wait_for_ca_cert(
    client,
    namespace,
    secret_name=SECRET_NAME,
    timeout=DEFAULT_TIMEOUT_SECONDS,
    poll_interval=DEFAULT_POLL_INTERVAL_SECONDS,
    monotonic=time.monotonic,
    sleep=time.sleep,
):
    """Poll until Secret/<secret_name> contains a valid ca.crt PEM certificate."""
    path = f"/api/v1/namespaces/{namespace}/secrets/{secret_name}"
    deadline = monotonic() + timeout
    while True:
        status, secret = client.request("GET", path, allow_statuses=(404,))
        if status == 200 and secret is not None:
            raw = (secret.get("data") or {}).get("ca.crt", "")
            if raw:
                ca_crt = base64.b64decode(raw).decode("utf-8")
                if "-----BEGIN CERTIFICATE-----" in ca_crt:
                    return ca_crt
                why = "ca.crt does not contain a PEM certificate yet"
            else:
                why = "ca.crt key not populated yet"
        else:
            why = "Secret not found yet"

        if monotonic() >= deadline:
            raise SystemExit(
                f"timed out waiting for {namespace}/{secret_name} ca.crt: {why}"
            )
        print(f"waiting for {namespace}/{secret_name}: {why}")
        sleep(poll_interval)


def add_served_ca(client, namespace, ca_crt, secret_name=SERVED_SECRET_NAME):
    """Append the CA that signed the served certificate, if it is another one.

    cert-manager does not issue that certificate again for a new CA. It keeps
    its old signature until it renews.
    """
    path = f"/api/v1/namespaces/{namespace}/secrets/{secret_name}"
    _, secret = client.request("GET", path, allow_statuses=(404,))
    raw = ((secret or {}).get("data") or {}).get("ca.crt", "")
    served = base64.b64decode(raw).decode("utf-8")
    if served.strip() in ca_crt:
        return ca_crt
    return f"{ca_crt.strip()}\n{served}"


def sync_configmap(client, namespace, ca_crt, name=CONFIGMAP_NAME):
    """Ensure ConfigMap/<name> in <namespace> holds ca.crt."""
    path = f"/api/v1/namespaces/{namespace}/configmaps/{name}"
    _, current = client.request("GET", path)
    if (current.get("data") or {}).get("ca.crt") == ca_crt:
        print(f"ConfigMap {namespace}/{name} current")
        return False
    current["data"] = {"ca.crt": ca_crt}
    client.request("PUT", path, current)
    print(f"updated ConfigMap {namespace}/{name}")
    return True


def sync_cluster_trust_bundle(client, ca_crt, name=TRUST_BUNDLE_NAME):
    """Ensure ClusterTrustBundle/<name> exists with empty signerName and ca_crt."""
    collection_path = "/apis/certificates.k8s.io/v1/clustertrustbundles"
    item_path = f"{collection_path}/{name}"
    status, current = client.request("GET", item_path, allow_statuses=(404,))
    if status == 404 or current is None:
        manifest = {
            "apiVersion": "certificates.k8s.io/v1",
            "kind": "ClusterTrustBundle",
            "metadata": {"name": name},
            "spec": {"trustBundle": ca_crt},
        }
        post_status, _ = client.request(
            "POST", collection_path, manifest, allow_statuses=(409,)
        )
        if post_status != 409:
            print(f"created ClusterTrustBundle {name}")
            return True
        _, current = client.request("GET", item_path)

    spec = dict(current.get("spec") or {})
    if spec.get("trustBundle") == ca_crt and not spec.get("signerName"):
        print(f"ClusterTrustBundle {name} current")
        return False
    spec["trustBundle"] = ca_crt
    spec.pop("signerName", None)
    current["spec"] = spec
    client.request("PUT", item_path, current)
    print(f"updated ClusterTrustBundle {name}")
    return True


def sync_trust(
    client,
    namespace,
    secret_name=SECRET_NAME,
    configmap_name=CONFIGMAP_NAME,
    trust_bundle_name=TRUST_BUNDLE_NAME,
    timeout=DEFAULT_TIMEOUT_SECONDS,
    poll_interval=DEFAULT_POLL_INTERVAL_SECONDS,
    monotonic=time.monotonic,
    sleep=time.sleep,
):
    ca_crt = wait_for_ca_cert(
        client,
        namespace,
        secret_name=secret_name,
        timeout=timeout,
        poll_interval=poll_interval,
        monotonic=monotonic,
        sleep=sleep,
    )
    ca_crt = add_served_ca(client, namespace, ca_crt)
    sync_configmap(client, namespace, ca_crt, name=configmap_name)
    sync_cluster_trust_bundle(client, ca_crt, name=trust_bundle_name)
    return ca_crt


def main():
    namespace = os.environ.get("POD_NAMESPACE", "edge")
    client = KubeClient.in_cluster()
    sync_trust(client, namespace)


if __name__ == "__main__":
    main()
