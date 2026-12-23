"""Run bootstrap-gitops.sh with the real helm against a model of the cluster."""

import base64
import functools
import json
import os
from pathlib import Path
import re
import socketserver
import subprocess
import sys
import threading

import pytest
import yaml

HERE = Path(__file__).parent
CREDENTIALS = "example-connect-credentials-" * 5  # base64 breaks long lines
TOKEN = "example-connect-token"
CONNECT = ("Secret", "onepassword", "op-credentials")
OPERATOR = ("Secret", "onepassword", "onepassword-token")
PARENT = ("Application", "argocd", "factory-root")

# Both tools are this program: it gives its arguments and its input to the model.
# It connects after it has all its input, so calls arrive in the order of a pipe.
CLIENT = """
import json, socket, sys
port, *call = sys.argv[1:]
message = json.dumps([call, open(0, encoding="utf-8").read()])
with socket.create_connection(("127.0.0.1", int(port))) as model:
    model.sendall(message.encode() + b"\\n")
    code, out, err = json.load(model.makefile())
sys.stdout.write(out)
sys.stderr.write(err)
sys.exit(code)
"""

# The flags of kubectl that the script can use, and the values that kubectl takes.
FLAGS = {
    "--all": "",
    "--all-namespaces": "",
    "--dry-run": "client",
    "--field-manager": "[a-z-]+",
    "--for": "create|condition=[A-Z][A-Za-z]+",
    "--force-conflicts": "",
    "--from-file": "[^=]+=/dev/stdin",
    "--from-literal": "[^=]+=.*",
    "--ignore-not-found": "",
    "--no-headers": "",
    "--server-side": "",
    "--timeout": "[0-9]+[smh]",
    "-f": "-",
    "-n": "[a-z-]+",
    "-o": "name|yaml",
}
BUILT_IN = {
    "v1",
    "admissionregistration.k8s.io/v1",
    "apiextensions.k8s.io/v1",
    "apps/v1",
    "batch/v1",
    "policy/v1",
    "rbac.authorization.k8s.io/v1",
}
CLUSTER_SCOPED = {
    "ClusterRole",
    "ClusterRoleBinding",
    "CustomResourceDefinition",
    "Namespace",
    "PriorityClass",
    "ValidatingAdmissionPolicy",
    "ValidatingAdmissionPolicyBinding",
}
NOT_FROM_THE_SCRIPT = "the cluster itself"


def encoded(value):
    return base64.b64encode(value.encode()).decode()


def crd(group, kind):
    return {
        "apiVersion": "apiextensions.k8s.io/v1",
        "kind": "CustomResourceDefinition",
        "metadata": {"name": f"{kind.lower()}s.{group}"},
        "spec": {
            "group": group,
            "names": {"kind": kind},
            "versions": [{"name": "v1", "served": True}],
        },
    }


def named(kind, name, namespace=None, **fields):
    metadata = {"name": name} | ({"namespace": namespace} if namespace else {})
    return {"apiVersion": "v1", "kind": kind, "metadata": metadata, **fields}


# This chart comes from the network, so the model has the one object that counts.
CILIUM = named("DaemonSet", "cilium", "kube-system", spec={"template": {"spec": {}}})


@functools.lru_cache(maxsize=None)
def helm(args):
    if args[:2] == ("template", "cilium"):
        return json.dumps(CILIUM)
    command = [os.environ.get("HELM_BIN", "helm"), *args]
    result = subprocess.run(command, capture_output=True, text=True)
    if result.returncode:
        raise Refused(result.stderr)
    return result.stdout


@functools.lru_cache(maxsize=None)
def parse(text):
    loader = getattr(yaml, "CSafeLoader", yaml.SafeLoader)
    return [doc for doc in yaml.load_all(text, Loader=loader) if doc]


def needs(pod):
    """What the kubelet waits for before it starts the pod: kind, name and key."""
    for volume in pod.get("volumes", []):
        for source in [volume, *volume.get("projected", {}).get("sources", [])]:
            for field, kind in (
                ("secret", "Secret"),
                ("configMap", "ConfigMap"),
                ("clusterTrustBundle", "ClusterTrustBundle"),
            ):
                wanted = source.get(field, {"optional": True})
                if not wanted.get("optional"):
                    yield kind, wanted.get("secretName", wanted.get("name")), None
    for container in pod.get("initContainers", []) + pod.get("containers", []):
        for source in container.get("envFrom", []):
            for field, kind in (("secretRef", "Secret"), ("configMapRef", "ConfigMap")):
                wanted = source.get(field, {"optional": True})
                if not wanted.get("optional"):
                    yield kind, wanted["name"], None
        for variable in container.get("env", []):
            for field, kind in (
                ("secretKeyRef", "Secret"),
                ("configMapKeyRef", "ConfigMap"),
            ):
                wanted = variable.get("valueFrom", {}).get(field, {"optional": True})
                if not wanted.get("optional"):
                    yield kind, wanted["name"], wanted["key"]
    if "priorityClassName" in pod:
        yield "PriorityClass", pod["priorityClassName"], None
    if pod.get("serviceAccountName", "default") != "default":
        yield "ServiceAccount", pod["serviceAccountName"], None


class Refused(Exception):
    """The reason that kubectl or helm gives when it fails."""


class Cluster:
    """What decides whether the script gets to its end on a cluster of k3s."""

    def __init__(self):
        self.objects = {}  # (kind, namespace, name): (field manager, object)
        self.served = set()  # (apiVersion, kind) of each CRD that is Established
        self.calls = []
        self.fails = lambda index, call: False
        self.stuck = None  # a workload whose pods do not start
        for name in ("default", "kube-system"):
            self.put(named("Namespace", name))
        for name in ("system-cluster-critical", "system-node-critical"):
            self.put(named("PriorityClass", name))

    def put(self, doc, manager=NOT_FROM_THE_SCRIPT):
        self.objects[self.key(doc)] = (manager, doc)

    def key(self, doc):
        kind, metadata = doc["kind"], doc["metadata"]
        scope = None if kind in CLUSTER_SCOPED else metadata.get("namespace", "default")
        return kind, scope, metadata["name"]

    def call(self, call, stdin):
        fails = self.fails(len(self.calls), call)
        self.calls.append(call)
        tool, *args = call
        try:
            out = helm(tuple(args)) if tool == "helm" else self.kubectl(args, stdin)
        except Refused as reason:
            return 1, "", f"{reason}\n"
        if fails:
            # It did its work. Only helm prints before it fails.
            return 1, out if tool == "helm" else "", "the connection was lost\n"
        return 0, out, ""

    def kubectl(self, args, stdin):
        flags, words, args = {}, [], iter(args)
        for arg in args:
            if arg in ("-f", "-n", "-o"):
                flags[arg] = next(args)
            elif arg.startswith("-"):
                name, _, value = arg.partition("=")
                flags[name] = value
            else:
                words.append(arg)
        for name, value in flags.items():
            if name not in FLAGS or not re.fullmatch(FLAGS[name], value):
                raise Refused(f"error: unknown flag or bad value: {name}={value}")
        return getattr(self, words[0])(words[1:], flags, stdin)

    def config(self, words, flags, stdin):
        self.time_passes()  # since the run before this one
        return "example\n"

    def get(self, words, flags, stdin):
        if words == ["nodes"]:
            return "server-a\nserver-b\nserver-c\n"
        if words[0] == "crd":
            if ("CustomResourceDefinition", None, words[1]) in self.objects:
                return f"customresourcedefinition.apiextensions.k8s.io/{words[1]}\n"
            if "--ignore-not-found" in flags:
                return ""
            raise Refused(f'customresourcedefinitions "{words[1]}" not found')
        assert words == ["applications.argoproj.io"]
        if "Application" not in {kind for _, kind in self.served}:
            raise Refused("the server doesn't have a resource type")
        return "".join(
            f"application.argoproj.io/{name}\n"
            for kind, namespace, name in self.objects
            if kind == "Application"
            and ("--all-namespaces" in flags or namespace == flags.get("-n"))
        )

    def create(self, words, flags, stdin):
        kind, name = words[0].capitalize(), words[-1]
        doc = named(kind, name, flags.get("-n"))
        if kind == "Secret":
            source = flags.get("--from-file") or flags["--from-literal"]
            key, _, value = source.partition("=")
            value = stdin if value == "/dev/stdin" else value
            doc["data"] = {key: encoded(value)}
        if flags.get("--dry-run") == "client":
            return json.dumps(doc)
        self.put(doc, "kubectl-create Update")
        return f"{kind}/{name} created\n"

    def apply(self, words, flags, stdin):
        operation = "Apply" if "--server-side" in flags else "Update"
        manager = f"{flags.get('--field-manager', 'kubectl')} {operation}"
        docs, errors = parse(stdin) if "-f" in flags else [], []
        if not docs:
            raise Refused("no objects passed to apply")
        for doc in docs:
            if not isinstance(doc, dict):
                raise Refused("error validating data")
            kind, namespace, name = key = self.key(doc)
            version = doc["apiVersion"]
            owner, old = self.objects.get(key, (manager, doc))
            if version not in BUILT_IN and (version, kind) not in self.served:
                errors.append(f'no matches for kind "{kind}" in version "{version}"')
            elif namespace and ("Namespace", None, namespace) not in self.objects:
                errors.append(f'namespaces "{namespace}" not found')
            elif owner != manager and old != doc and "--force-conflicts" not in flags:
                errors.append(f'{kind} "{name}": conflict with "{owner}"')
            elif kind == "Job" and old["spec"] != doc["spec"]:
                errors.append(f'Job "{name}": field is immutable')
            else:
                self.objects[key] = (manager, doc)
        if errors:
            raise Refused("\n".join(errors))
        return ""

    def serve(self, name):
        spec = self.objects[("CustomResourceDefinition", None, name)][1]["spec"]
        for version in spec["versions"]:
            if version["served"]:
                api = f"{spec['group']}/{version['name']}"
                self.served.add((api, spec["names"]["kind"]))

    def time_passes(self):
        for kind, _, name in self.objects:
            if kind == "CustomResourceDefinition":
                self.serve(name)
        # A Job in Argo CD's chart makes the password of its Redis.
        redis = named("Secret", "argocd-redis", "argocd", data={"auth": "example"})
        if ("Job", "argocd", "argocd-redis-secret-init") in self.objects:
            self.objects.setdefault(self.key(redis), (NOT_FROM_THE_SCRIPT, redis))

    def wait(self, words, flags, stdin):
        pods_run = self.key(CILIUM) in self.objects
        if words == ["nodes"]:
            if "--all" not in flags:
                raise Refused("resource(s) were provided, but no name was specified")
            if not pods_run or flags["--for"] != "condition=Ready":
                raise Refused("timed out waiting for the condition on nodes")
            return ""
        name = words[0].removeprefix("crd/")
        if flags["--for"] == "create":
            # The Job of k3s that installs the Gateway API ends some time after
            # the nodes run pods. Only a script that waits for it can use them.
            route = crd("gateway.networking.k8s.io", "HTTPRoute")
            if pods_run and name == route["metadata"]["name"]:
                self.put(route)
        if ("CustomResourceDefinition", None, name) not in self.objects:
            raise Refused(f'customresourcedefinitions "{name}" not found')
        if flags["--for"] == "condition=Established":
            self.serve(name)
        elif flags["--for"] != "create":
            raise Refused(f"timed out waiting for the condition on {words[0]}")
        return ""

    def rollout(self, words, flags, stdin):
        short, _, name = words[1].partition("/")
        kind = {"ds": "DaemonSet", "deploy": "Deployment"}.get(short, "StatefulSet")
        namespace = flags.get("-n", "default")
        if (kind, namespace, name) not in self.objects:
            raise Refused(f'{kind} "{name}" not found')
        self.time_passes()
        pod = self.objects[(kind, namespace, name)][1]["spec"]["template"]["spec"]
        missing = [
            f"{kind} {name}"
            for kind, name, key in needs(pod)
            if not self.has(kind, namespace, name, key)
        ]
        if self.key(CILIUM) not in self.objects:
            missing.append("a pod network")
        if name == self.stuck:
            missing.append("its image")
        if missing:
            raise Refused(f"timed out: {name} waits for {', '.join(missing)}")
        return ""

    def has(self, kind, namespace, name, key):
        scope = None if kind in CLUSTER_SCOPED else namespace
        _, doc = self.objects.get((kind, scope, name), (None, None))
        return doc is not None and (key is None or key in doc.get("data", {}))


class Model(socketserver.StreamRequestHandler):
    def handle(self):
        call, stdin = json.loads(self.rfile.readline())
        self.wfile.write(json.dumps(self.server.cluster.call(call, stdin)).encode())


@pytest.fixture(scope="module")
def bootstrap(tmp_path_factory):
    tmp = tmp_path_factory.mktemp("bootstrap")
    (tmp / "client.py").write_text(CLIENT)
    (tmp / "credentials.json").write_text(CREDENTIALS)
    with socketserver.TCPServer(("127.0.0.1", 0), Model) as server:
        threading.Thread(target=server.serve_forever, daemon=True).start()
        client = f'"{sys.executable}" -IS "{tmp}/client.py" {server.server_address[1]}'
        for name in ("kubectl", "helm"):
            (tmp / name).write_text(f'#!/bin/sh\nexec {client} {name} "$@"\n')
            (tmp / name).chmod(0o755)

        def run(cluster, *args, credentials=tmp / "credentials.json"):
            server.cluster = cluster
            return subprocess.run(
                ["bash", HERE / "bootstrap-gitops.sh", *args],
                env={
                    **os.environ,
                    "PATH": f"{tmp}:{os.environ['PATH']}",
                    "KUBECONFIG": str(tmp / "none"),
                    "OP_CREDENTIALS_FILE": str(credentials),
                    "OP_CONNECT_TOKEN": TOKEN,
                },
                stdin=subprocess.DEVNULL,
                capture_output=True,
                text=True,
            )

        yield run
        server.shutdown()


@pytest.fixture(scope="module")
def new(bootstrap):
    """A new cluster after one run without a fault."""
    cluster = Cluster()
    cluster.result = bootstrap(cluster)
    assert cluster.result.returncode == 0, cluster.result.stderr
    return cluster


@pytest.fixture
def running(new):
    """The same cluster later: Argo CD marked each object and added Applications."""
    cluster = Cluster()
    cluster.served = set(new.served)
    for manager, doc in new.objects.values():
        mark = {"argocd.argoproj.io/tracking-id": "example"}
        cluster.put(
            {**doc, "metadata": {**doc["metadata"], "annotations": mark}}, manager
        )
    cluster.put(named("Application", "cilium", "argocd"))
    return cluster


def test_argo_cd_owns_what_the_bootstrap_installs(new):
    assert PARENT in new.objects
    # Argo CD removes a field only when its own field manager has it alone.
    assert {manager for manager, _ in new.objects.values()} == {
        NOT_FROM_THE_SCRIPT,
        "argocd-controller Apply",
    }
    assert {namespace for _, namespace, _ in new.objects} == {
        None,
        "argocd",
        "kube-system",
        "onepassword",
    }


def test_argo_cd_can_sync_the_parent(new):
    # argocd-server would make this project. But it waits for the bundle of the
    # edge Application, and that Application waits for the parent.
    project = new.objects[PARENT][1]["spec"]["project"]
    _, made = new.objects[("AppProject", "argocd", project)]
    assert made["spec"] == {
        "sourceRepos": ["*"],
        "destinations": [{"server": "*", "namespace": "*"}],
        "clusterResourceWhitelist": [{"group": "*", "kind": "*"}],
    }


def test_argo_cd_starts_with_the_values_of_its_application(new):
    (call,) = [c for c in new.calls if c[:3] == ["helm", "template", "argocd"]]
    used = {Path(arg).name for arg in call if arg.endswith(".yaml")}
    chart = HERE / "platform/argocd/chart"
    assert used == {path.name for path in chart.glob("values*.yaml")}


def test_the_secrets_have_what_connect_reads(new):
    # OP_SESSION is the credentials file in base64, and a Secret encodes it again.
    assert new.objects[CONNECT][1]["data"] == {
        "1password-credentials.json": encoded(encoded(CREDENTIALS))
    }
    assert new.objects[OPERATOR][1]["data"] == {"token": encoded(TOKEN)}


def test_the_two_values_are_not_in_the_process_list(new):
    seen = json.dumps(new.calls) + new.result.stdout + new.result.stderr
    for value in (CREDENTIALS, TOKEN):
        assert value not in seen
        assert encoded(value) not in seen


def test_a_run_that_fails_can_start_again(bootstrap, new):
    for index, call in enumerate(new.calls):
        cluster = Cluster()
        cluster.fails = lambda number, _: number == index
        first = bootstrap(cluster)
        cluster.fails = lambda number, _: False
        if call == ["kubectl", "get", "nodes", "--no-headers"]:
            assert first.returncode == 0  # the script only prints the number
            continue
        assert first.returncode != 0, call
        assert "factory-root applied" not in first.stdout, call
        second = bootstrap(cluster)
        # After its last call, a run has nothing left to do.
        last = index == len(new.calls) - 1
        assert (second.returncode == 0) != last, (call, second.stderr)
        assert cluster.objects == new.objects, call


@pytest.mark.parametrize(
    "stuck",
    [
        "cilium",
        "onepassword-connect",
        "argocd-repo-server",
        "argocd-application-controller",
    ],
)
def test_the_handover_waits_for_the_pods_that_it_needs(bootstrap, stuck):
    cluster = Cluster()
    cluster.stuck = stuck
    assert bootstrap(cluster).returncode != 0
    assert PARENT not in cluster.objects


@pytest.mark.parametrize("without", [None, PARENT])
def test_a_cluster_that_argo_cd_runs_does_not_change(bootstrap, running, without):
    running.objects.pop(without, None)
    before = dict(running.objects)
    result = bootstrap(running)
    assert result.returncode == 1
    assert "ArgoCD runs example" in result.stderr
    assert running.objects == before


@pytest.mark.parametrize("lookup", ["crd", "applications.argoproj.io"])
def test_a_failed_lookup_does_not_mean_a_new_cluster(bootstrap, running, lookup):
    before = dict(running.objects)
    running.fails = lambda _, call: call[1:3] == ["get", lookup]
    assert bootstrap(running).returncode != 0
    assert running.objects == before


def test_secrets_only_replaces_the_two_secrets(bootstrap, new, running):
    del running.objects[CONNECT]
    old = named("Secret", "onepassword-token", "onepassword", data={"token": "old"})
    running.put(old, "kubectl Apply")
    before = dict(running.objects)
    result = bootstrap(running, "--secrets-only")
    assert result.returncode == 0, result.stderr
    for secret in (CONNECT, OPERATOR):
        assert running.objects[secret] == new.objects[secret]
        before[secret] = new.objects[secret]
    assert running.objects == before


@pytest.mark.parametrize("args", [(), ("--secrets-only",)])
@pytest.mark.parametrize(
    "value, reason", [("/dev/null", "is empty"), (CREDENTIALS, "cannot read")]
)
def test_bad_credentials_change_nothing(bootstrap, args, value, reason):
    cluster = Cluster()
    # In the second case, the variable has the credentials and not their path.
    result = bootstrap(cluster, *args, credentials=value)
    assert result.returncode != 0
    assert reason in result.stderr
    assert CREDENTIALS not in result.stderr
    assert cluster.calls == []


def test_an_unknown_option_changes_nothing(bootstrap):
    cluster = Cluster()
    assert bootstrap(cluster, "--secret-only").returncode == 2
    assert cluster.calls == []
