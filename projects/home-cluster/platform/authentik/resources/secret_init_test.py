"""Run secret_init.py against Secrets in memory, and check its manifest."""

import base64
import importlib.util
import io
import json
from pathlib import Path
from types import SimpleNamespace
from unittest import mock
import urllib.error

import pytest
import yaml


RESOURCES = Path(__file__).parent
SOURCE = ("authentik", "authentik-secrets")
COPIES = {
    ("edge", "edge-oidc-client"): "EDGE_OIDC_CLIENT_SECRET",
    ("argocd", "argocd-authentik-oidc"): "ARGOCD_OIDC_CLIENT_SECRET",
    ("factory", "factory-itsaplan-oidc"): "ITSAPLAN_OIDC_CLIENT_SECRET",
    ("grafana", "grafana-oidc"): "GRAFANA_OIDC_CLIENT_SECRET",
    ("edge", "grimoire-oidc-client"): "GRIMOIRE_OIDC_CLIENT_SECRET",
    ("session-mesh", "mesh-oidc-client"): "SESSION_MESH_OIDC_CLIENT_SECRET",
}
# These can come from an Application that syncs after this one.
LATE = list(COPIES)[2:]


class Api:
    """The Secrets as Argo CD creates them. The script can get and update."""

    def __init__(self):
        self.data = {name: {} for name in (SOURCE, *COPIES)}
        for name in self.data:
            if name[0] == "edge":
                self.data[name] = {"client-secret": "cGxhY2Vob2xkZXI="}
        self.versions = dict.fromkeys(self.data, 1)
        self.values = set()
        self.context = object()
        self.errors = {}
        self.fixed_at = float("inf")
        self.other_writer = None
        self.now = 0

    def write(self, name, data):
        self.data[name] = data
        self.versions[name] += 1

    def urlopen(self, request, context, timeout):
        assert context is self.context and timeout == 30
        path = request.full_url.removeprefix("https://api:443/api/v1/namespaces/")
        namespace, _, secret = path.split("/")
        name = (namespace, secret)
        error = self.errors.get(name) if self.now < self.fixed_at else None
        if request.get_method() == "PUT":
            body = json.loads(request.data)
            self.values.update(body["data"].values())
            assert body["metadata"]["labels"] == {"kept": "yes"}
            if body["metadata"]["resourceVersion"] != self.versions[name]:
                error = 409
            if not error:
                self.write(name, body["data"])
        if error:
            raise urllib.error.HTTPError(path, error, "", {}, io.BytesIO(b"refused"))
        self.values.update(self.data[name].values())
        metadata = {"labels": {"kept": "yes"}, "resourceVersion": self.versions[name]}
        # The API server sends no `data` for an empty Secret.
        data = {"data": self.data[name]} if self.data[name] else {}
        answer = json.dumps({"metadata": metadata, **data})
        if self.other_writer and name == SOURCE:
            self.write(name, self.other_writer)
            self.other_writer = None
        return io.BytesIO(answer.encode())

    def sleep(self, seconds):
        self.now += seconds


@pytest.fixture
def api():
    return Api()


@pytest.fixture
def run(api, monkeypatch, capsys):
    """Run the script and return the text of its exit. No output has a secret."""
    monkeypatch.setenv("KUBERNETES_SERVICE_HOST", "api")
    monkeypatch.setenv("KUBERNETES_SERVICE_PORT", "443")
    spec = importlib.util.spec_from_file_location(
        "secret_init", RESOURCES / "secret_init.py"
    )
    module = importlib.util.module_from_spec(spec)
    with (
        mock.patch("builtins.open", mock.mock_open(read_data="account-token")),
        mock.patch("ssl.create_default_context", return_value=api.context) as tls,
    ):
        spec.loader.exec_module(module)
    account = "/var/run/secrets/kubernetes.io/serviceaccount"
    tls.assert_called_once_with(cafile=f"{account}/ca.crt")
    monkeypatch.setattr(module.urllib.request, "urlopen", api.urlopen)
    clock = SimpleNamespace(monotonic=lambda: api.now, sleep=api.sleep)
    monkeypatch.setattr(module, "time", clock)

    def main():
        text = ""
        try:
            module.main()
        except SystemExit as stop:
            text = str(stop)
        output = "".join(capsys.readouterr()) + text
        plain = {base64.b64decode(value).decode() for value in api.values}
        assert not any(v in output for v in api.values | plain | {"account-token"})
        return text

    return main


def assert_copies(api):
    for name, key in COPIES.items():
        assert api.data[name] == {"client-secret": api.data[SOURCE][key]}


def test_first_run_fills_each_secret(run, api):
    assert run() == ""
    source = api.data[SOURCE]
    assert set(source) == {"AUTHENTIK_SECRET_KEY", *COPIES.values()}
    values = {base64.b64decode(value).decode() for value in source.values()}
    assert len(values) == len(source)
    assert all(len(value) >= 64 for value in values)
    assert_copies(api)


def test_next_run_writes_nothing(run, api):
    run()
    versions = dict(api.versions)
    assert run() == ""
    assert api.versions == versions


def test_new_key_keeps_the_others(run, api):
    run()
    before = {**api.data[SOURCE], "ADDED_BY_HAND": "b2xk"}
    api.data[SOURCE] = dict(before)
    del api.data[SOURCE]["GRIMOIRE_OIDC_CLIENT_SECRET"]
    assert run() == ""
    assert set(api.data[SOURCE]) == set(before)
    changed = {key for key, value in api.data[SOURCE].items() if before[key] != value}
    assert changed == {"GRIMOIRE_OIDC_CLIENT_SECRET"}
    assert_copies(api)


def test_wrong_copy_follows_the_source(run, api):
    run()
    before = dict(api.data[SOURCE])
    api.data["argocd", "argocd-authentik-oidc"] = {"client-secret": "b2xk"}
    assert run() == ""
    assert api.data[SOURCE] == before
    assert_copies(api)


def test_run_beside_another_keeps_its_keys(run, api):
    keys = dict.fromkeys(["AUTHENTIK_SECRET_KEY", *COPIES.values()], "b3RoZXI=")
    api.other_writer = dict(keys)
    assert "409" in run()
    assert api.data[SOURCE] == keys


@pytest.mark.parametrize("name", LATE)
def test_waits_for_a_later_application(run, api, name):
    api.errors[name] = 404
    api.fixed_at = 600
    assert run() == ""
    assert_copies(api)


@pytest.mark.parametrize("error,why", [(404, "missing"), (403, "forbidden")])
@pytest.mark.parametrize("name", [SOURCE, *COPIES])
def test_unreadable_secret_stops_the_sync(run, api, name, error, why):
    run()
    versions = dict(api.versions)
    api.errors[name] = error
    assert run().startswith(f"{'/'.join(name)} is {why}")
    assert api.versions == versions
    assert api.now == (900 if name in LATE else 0)


def manifest(kind):
    docs = list(yaml.safe_load_all((RESOURCES / "secret-init.yaml").read_text()))
    # A new kind, such as a ClusterRole, needs a new test.
    kinds = {"Secret", "ServiceAccount", "Role", "RoleBinding", "Job"}
    assert {doc["kind"] for doc in docs} == kinds
    return [doc for doc in docs if doc["kind"] == kind]


# Other Applications hold the Roles in `factory`, `grafana` and `session-mesh`.
@pytest.mark.parametrize("namespace", ["authentik", "edge", "argocd"])
def test_the_job_can_change_only_these_secrets(namespace):
    (role,) = [r for r in manifest("Role") if r["metadata"]["namespace"] == namespace]
    names = [secret for place, secret in (SOURCE, *COPIES) if place == namespace]
    assert role["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": names,
            "verbs": ["get", "update"],
        }
    ]
    bindings = manifest("RoleBinding")
    (binding,) = [b for b in bindings if b["metadata"]["namespace"] == namespace]
    assert (binding["roleRef"]["kind"], binding["roleRef"]["name"]) == (
        "Role",
        role["metadata"]["name"],
    )
    account = {"name": "authentik-secret-init", "namespace": "authentik"}
    assert binding["subjects"] == [{"kind": "ServiceAccount", **account}]
    (job,) = manifest("Job")
    assert job["spec"]["template"]["spec"]["serviceAccountName"] == account["name"]


def test_the_job_runs_the_script_before_authentik_starts():
    (job,) = manifest("Job")
    assert job["metadata"]["annotations"]["argocd.argoproj.io/sync-wave"] == "-1"
    pod = job["spec"]["template"]["spec"]
    assert pod["containers"][0]["command"][-1] == "/scripts/secret_init.py"
    assert pod["volumes"] == [
        {"name": "scripts", "configMap": {"name": "authentik-secret-init"}}
    ]


def test_the_secrets_start_empty_and_keep_their_metadata():
    secrets = {doc["metadata"]["name"]: doc for doc in manifest("Secret")}
    assert set(secrets) == {"authentik-secrets", "argocd-authentik-oidc"}
    # The script keeps a value that exists. A placeholder in this public file
    # would stay as the signing key.
    assert not any({"data", "stringData"} & set(doc) for doc in secrets.values())
    annotations = secrets["authentik-secrets"]["metadata"]["annotations"]
    # `Delete=false` covers only the deletion of the Application.
    options = annotations["argocd.argoproj.io/sync-options"]
    assert options == "Prune=false,Delete=false"
    # Argo CD reads a Secret for its own settings only with this label.
    labels = secrets["argocd-authentik-oidc"]["metadata"]["labels"]
    assert labels == {"app.kubernetes.io/part-of": "argocd"}
