"""Pins for the factory chart's itsaplan: upstream images by digest, generated
secrets kept and never rendered, restricted pods, the edge route's path mode,
least-privilege Job roles and policies that select the pods they guard."""

from __future__ import annotations

import base64
import copy
import importlib.util
import json
import os
from pathlib import Path
from typing import Any
from urllib.parse import parse_qs, urlsplit

import pytest
import yaml

from projects.factory.chart.render_helper import render as render_chart

_CHART_DIR = Path(__file__).resolve().parent
_DEPLOY_VALUES = Path(
    os.environ.get("DEPLOY_VALUES", _CHART_DIR.parent / "deploy" / "values.yaml")
)
_APPLICATION = Path(
    os.environ.get("APPLICATION", _CHART_DIR.parent / "deploy" / "application.yaml")
)
_NS = "factory"
# The factory's deploy values, with itsaplan enabled as the follow-up
# enablement will set it.
_ENABLE = [
    "--set",
    "itsaplan.enabled=true",
    "--set-json",
    'itsaplan.database.endpoints=[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":'
    '"factory-db","cnpg.io/cluster":"factory-db"}}]',
    "--set-json",
    'itsaplan.s3.endpoints=[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":'
    '"garage","app.kubernetes.io/name":"garage"}}]',
]
_KEEP = {
    "argocd.argoproj.io/sync-options": "Prune=false,Delete=false",
    "argocd.argoproj.io/compare-options": "IgnoreExtraneous",
    "helm.sh/resource-policy": "keep",
}


def test_deferred_adapter_is_mounted_only_in_api_with_rollout_checksum():
    docs = _render()
    config = _one(docs, "ConfigMap", "factory-itsaplan-deferred")
    pod = _one(docs, "Deployment", "factory-itsaplan-api")["spec"]["template"]
    api = pod["spec"]["containers"][0]
    assert api["command"] == ["bun", "run", "apps/api/src/factory-index.ts"]
    mounts = {
        m["subPath"]: m["mountPath"]
        for m in api["volumeMounts"]
        if m["name"] == "deferred" and m["readOnly"]
    }
    assert mounts == {
        "client.ts": "/app/packages/db/src/client.ts",
        "transaction.ts": "/app/packages/db/src/factory-transaction.ts",
        "deferred.ts": "/app/apps/api/src/factory-deferred.ts",
        "factory.ts": "/app/apps/api/src/factory.ts",
        "reader.ts": "/app/apps/api/src/factory-reader.ts",
        "index.ts": "/app/apps/api/src/factory-index.ts",
    }
    assert set(config["data"]) == set(mounts)
    assert len(pod["metadata"]["annotations"]["checksum/deferred"]) == 64
    for component in ("web", "worker"):
        other = _one(docs, "Deployment", f"factory-itsaplan-{component}")
        for container in other["spec"]["template"]["spec"]["containers"]:
            assert not any(
                m["name"] == "deferred" for m in container.get("volumeMounts", [])
            )
    assert not any(
        m["name"] == "deferred"
        for container in pod["spec"]["initContainers"]
        for m in container["volumeMounts"]
    )


def _render(overrides: list[str] | None = None) -> list[dict[str, Any]]:
    argv = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "factory",
        str(_CHART_DIR),
        "--namespace",
        "factory",
        "--values",
        str(_DEPLOY_VALUES),
        *_ENABLE,
        "--set",
        "broker.claude.enabled=false",
        "--set",
        "factoryRun.enabled=false",
        "--set",
        "v2.factoryRun.enabled=false",
    ]
    for override in overrides or []:
        argv += ["--set", override]
    return render_chart(argv)


def _ours(docs: list[dict[str, Any]]) -> list[dict[str, Any]]:
    """itsaplan's objects; the broker shares the namespace."""
    return [
        d
        for d in docs
        if d["metadata"].get("namespace") == _NS
        and d["metadata"]["name"].startswith("factory-itsaplan")
    ]


def _one(
    docs: list[dict[str, Any]], kind: str, name: str, namespace: str | None = None
) -> dict[str, Any]:
    found = [
        d
        for d in docs
        if d["kind"] == kind
        and d["metadata"]["name"] == name
        and (namespace is None or d["metadata"].get("namespace") == namespace)
    ]
    assert len(found) == 1, f"expected one {kind}/{name}, found {len(found)}"
    return found[0]


def _pods(docs: list[dict[str, Any]]) -> dict[str, dict[str, Any]]:
    return {
        d["metadata"]["name"]: d["spec"]["template"]
        for d in _ours(docs)
        if d["kind"] in ("Deployment", "Job")
    }


def test_disabled_renders_nothing_in_factory() -> None:
    assert not _ours(_render(["itsaplan.enabled=false"]))


def test_no_namespace_of_its_own() -> None:
    # The broker's template declares the factory namespace; itsaplan adds none.
    namespaces = [
        d
        for d in _render()
        if d["kind"] == "Namespace" and d["metadata"]["name"] == _NS
    ]
    assert len(namespaces) <= 1


def test_images_are_upstream_by_digest() -> None:
    for name, pod in _pods(_render()).items():
        spec = pod["spec"]
        for c in spec.get("initContainers", []) + spec["containers"]:
            assert "@sha256:" in c["image"], f"{name}/{c['name']} is not pinned"
    docs = _render()
    for component in ("api", "web", "worker"):
        image = _one(docs, "Deployment", f"factory-itsaplan-{component}")["spec"][
            "template"
        ]["spec"]["containers"][0]["image"]
        assert image.startswith(f"ghcr.io/croffasia/itsaplan-{component}:1.13.0@")


@pytest.mark.parametrize("broker_enabled", [True, False])
def test_rebuilt_web_has_pull_credentials(broker_enabled: bool) -> None:
    overrides = ["itsaplan.webImage.digest=sha256:" + "c" * 64]
    if not broker_enabled:
        overrides += [
            "broker.enabled=false",
            "v2.enabled=false",
            "repositories=null",
            "pushGuard.enabled=false",
        ]
    docs = _render(overrides)
    web = _one(docs, "Deployment", "factory-itsaplan-web")
    assert web["spec"]["template"]["spec"]["imagePullSecrets"] == [
        {"name": "ghcr-imagepull-secret"}
    ]
    items = [
        doc
        for doc in docs
        if doc["kind"] == "OnePasswordItem"
        and doc["metadata"]["name"] == "ghcr-imagepull-secret"
        and doc["metadata"]["namespace"] == web["metadata"]["namespace"]
    ]
    assert len(items) == 1


def test_generated_secrets_are_kept_and_never_rendered() -> None:
    # The chart declares each Secret empty; Jobs and other namespaces fill it,
    # and nothing about it may change across upgrades (ARCHITECTURE.md).
    secrets = [d for d in _ours(_render()) if d["kind"] == "Secret"]
    assert {s["metadata"]["name"] for s in secrets} == {
        "factory-itsaplan",
        "factory-itsaplan-admin",
        "factory-itsaplan-joe-sessions",
        "factory-itsaplan-bootstrap",
        "factory-itsaplan-agent-factory-coordinator",
        "factory-itsaplan-agent-factory-storyboard",
        "factory-itsaplan-agent-factory-reviewer",
        "factory-itsaplan-agent-intsec-sync",
        "factory-itsaplan-agent-homelab-intsec",
        "factory-itsaplan-agent-homelab-intsec-fix",
        "factory-itsaplan-agent-grimoire-feedback",
        "factory-itsaplan-agent-bosun-requests",
        "factory-itsaplan-agent-bosun-operator",
    }
    for s in secrets:
        assert "data" not in s and "stringData" not in s
        assert _KEEP.items() <= s["metadata"]["annotations"].items()


def test_intsec_sync_key_secret_is_declared_once_either_way() -> None:
    for enabled in ("true", "false"):
        docs = _render([f"v2.intsec.enabled={enabled}"])
        _one(docs, "Secret", "factory-itsaplan-agent-intsec-sync", _NS)


def test_pods_are_restricted() -> None:
    for name, pod in _pods(_render()).items():
        spec = pod["spec"]
        assert spec["securityContext"]["runAsNonRoot"] is True, name
        for c in spec.get("initContainers", []) + spec["containers"]:
            sc = c["securityContext"]
            assert sc["readOnlyRootFilesystem"] is True, f"{name}/{c['name']}"
            assert sc["allowPrivilegeEscalation"] is False
            assert sc["capabilities"]["drop"] == ["ALL"]
        if not name.endswith(("-secret-init", "-bootstrap")):
            # The workloads never call the Kubernetes API.
            assert spec["automountServiceAccountToken"] is False, name


def test_api_runs_migrations_first_and_web_holds_no_secret() -> None:
    docs = _render()
    api = _one(docs, "Deployment", "factory-itsaplan-api")["spec"]["template"]
    assert api["spec"]["initContainers"][0]["command"][-1] == (
        "packages/db/src/migrate.ts"
    )
    env = {e["name"]: e for e in api["spec"]["containers"][0]["env"]}
    assert env["DATABASE_URL"]["valueFrom"]["secretKeyRef"] == {
        "name": "factory-itsaplan-db",
        "key": "DATABASE_URL",
    }
    assert env["S3_SECRET_ACCESS_KEY"]["valueFrom"]["secretKeyRef"] == {
        "name": "factory-itsaplan-s3",
        "key": "AWS_SECRET_ACCESS_KEY",
    }
    web = _one(docs, "Deployment", "factory-itsaplan-web")["spec"]["template"]
    assert "env" not in web["spec"]["containers"][0]
    config = _one(docs, "ConfigMap", "factory-itsaplan")["data"]
    assert config["API_URL"] == "https://factory-plan.jomcgi.dev/backend"
    assert config["APP_URL"] == "https://factory-plan.jomcgi.dev"
    assert config["SERVICE_URL_API"] == "http://factory-itsaplan-api.factory.svc:3000"


def test_route_strips_the_api_prefix() -> None:
    route = _one(_render(), "HTTPRoute", "factory-itsaplan")
    assert route["metadata"]["namespace"] == _NS
    assert route["spec"]["parentRefs"][0]["name"] == "edge"
    assert route["spec"]["parentRefs"][0]["namespace"] == "edge"
    assert route["spec"]["hostnames"] == ["factory-plan.jomcgi.dev"]
    blocked, api, web = route["spec"]["rules"]
    assert [m["path"]["value"] for m in blocked["matches"]] == [
        "/backend/mcp",
        "/backend/agent-runs/claim",
        "/backend/agent-chats/claim",
        "^/backend/agent-(runs|chats)/[^/]+/(heartbeat|events|result)/?$",
    ]
    assert "backendRefs" not in blocked
    assert blocked["filters"][0]["extensionRef"]["name"] == (
        "factory-itsaplan-not-public"
    )
    not_public = _one(_render(), "HTTPRouteFilter", "factory-itsaplan-not-public")
    assert not_public["spec"]["directResponse"]["statusCode"] == 404
    assert api["matches"][0]["path"] == {"type": "PathPrefix", "value": "/backend"}
    assert api["filters"][0]["urlRewrite"]["path"] == {
        "type": "ReplacePrefixMatch",
        "replacePrefixMatch": "/",
    }
    assert api["backendRefs"][0]["name"] == "factory-itsaplan-api"
    assert web["matches"][0]["path"] == {"type": "PathPrefix", "value": "/"}
    assert web["backendRefs"][0]["name"] == "factory-itsaplan-web"


def test_job_roles_name_only_their_secrets() -> None:
    docs = _render()
    secret_init = _one(docs, "Role", "factory-itsaplan-secret-init")["rules"]
    assert secret_init == [
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": ["factory-itsaplan", "factory-itsaplan-admin"],
            "verbs": ["get", "update"],
        },
        {
            "apiGroups": ["apps"],
            "resources": ["deployments"],
            "resourceNames": ["factory-itsaplan-api", "factory-itsaplan-worker"],
            "verbs": ["patch"],
        },
    ]
    bootstrap = _one(docs, "Role", "factory-itsaplan-bootstrap")["rules"]
    assert bootstrap[0]["resourceNames"] == [
        "factory-itsaplan-admin",
        "factory-itsaplan-oidc",
    ]
    assert bootstrap[0]["verbs"] == ["get"]
    assert bootstrap[1]["resourceNames"] == [
        "factory-itsaplan-bootstrap",
        "factory-itsaplan-joe-sessions",
        "factory-itsaplan-agent-factory-coordinator",
        "factory-itsaplan-agent-factory-storyboard",
        "factory-itsaplan-agent-factory-reviewer",
        "factory-itsaplan-agent-intsec-sync",
        "factory-itsaplan-agent-homelab-intsec",
        "factory-itsaplan-agent-homelab-intsec-fix",
        "factory-itsaplan-agent-grimoire-feedback",
        "factory-itsaplan-agent-bosun-requests",
        "factory-itsaplan-agent-bosun-operator",
    ]
    assert bootstrap[1]["verbs"] == ["get", "update"]


def test_sessions_secret_is_read_only_by_bootstrap() -> None:
    docs = _render()
    name = "factory-itsaplan-joe-sessions"
    secret = _one(docs, "Secret", name)
    assert secret["metadata"]["namespace"] == _NS
    assert "substrate.ate.dev/injectable" not in secret["metadata"]["labels"]
    readers = []
    for binding in docs:
        kind = binding["kind"]
        if kind not in ("RoleBinding", "ClusterRoleBinding"):
            continue
        if kind == "RoleBinding" and binding["metadata"].get("namespace") != _NS:
            continue
        ref = binding["roleRef"]
        role = _one(
            docs,
            ref["kind"],
            ref["name"],
            binding["metadata"]["namespace"] if ref["kind"] == "Role" else None,
        )
        for rule in role.get("rules", []):
            if (
                set(rule.get("apiGroups", [])) & {"", "*"}
                and set(rule.get("resources", [])) & {"secrets", "*"}
                and set(rule.get("verbs", [])) & {"get", "list", "watch", "*"}
                and (not rule.get("resourceNames") or name in rule["resourceNames"])
            ):
                readers.append(binding["metadata"]["name"])
                assert binding["subjects"] == [
                    {
                        "kind": "ServiceAccount",
                        "name": "factory-itsaplan-bootstrap",
                        "namespace": _NS,
                    }
                ]
    assert readers == ["factory-itsaplan-bootstrap"]
    assert {
        d["metadata"]["name"] for d in _ours(docs) if d["kind"] == "RoleBinding"
    } == {"factory-itsaplan-bootstrap", "factory-itsaplan-secret-init"}
    bootstrap = _one(docs, "Job", "factory-itsaplan-bootstrap")
    pod = bootstrap["spec"]["template"]["spec"]
    env = pod["containers"][0]["env"]
    assert {e["name"]: e.get("value") for e in env}["SESSIONS_SECRET"] == name
    for doc in docs:
        if doc["kind"] in ("Secret", "Role", "ConfigMap") or doc is bootstrap:
            continue
        assert name not in json.dumps(doc), doc["metadata"]["name"]


def test_bootstrap_config_lists_the_agents() -> None:
    config = json.loads(
        _one(_render(), "ConfigMap", "factory-itsaplan-scripts")["data"]["config.json"]
    )
    assert [a["username"] for a in config["agents"]] == [
        "task-agent",
        "factory-coordinator",
        "factory-storyboard",
        "factory-reviewer",
        "intsec-sync",
        "homelab-intsec",
        "homelab-intsec-fix",
        "grimoire-feedback",
        "bosun-requests",
        "bosun-operator",
    ]
    read_only = [a for a in config["agents"] if a.get("readOnly") is True]
    assert {a["username"] for a in read_only} == set(_READ_ONLY)
    for agent in read_only:
        assert not agent.get("triggerOnAssign") and not agent.get("triggerOnMention")
    assert config["project"]["key"] == "HOME"
    assert config["coordinator"] == "factory-coordinator"
    assert config["oidc"]["clientId"] == "factory-itsaplan"


_READ_ONLY = ("factory-storyboard", "factory-reviewer")


@pytest.fixture
def bootstrap(tmp_path, monkeypatch):
    (tmp_path / "token").write_text("test-token")
    (tmp_path / "ca.crt").write_text("")
    config = {
        "project": {"key": "HOME"},
        "agents": [
            {
                "username": "factory-reviewer",
                "name": "Factory reviewer",
                "readOnly": True,
            }
        ],
    }
    (tmp_path / "config.json").write_text(json.dumps(config))
    prefix = "factory-itsaplan-agent-"
    for key, value in {
        "SA_DIR": str(tmp_path),
        "KUBERNETES_SERVICE_HOST": "kubernetes",
        "KUBERNETES_SERVICE_PORT": "443",
        "NAMESPACE": "factory",
        "API_INTERNAL_URL": "http://api:3000",
        "APP_URL": "https://example.invalid",
        "CONFIG": str(tmp_path / "config.json"),
        "AGENT_SECRET_PREFIX": prefix,
    }.items():
        monkeypatch.setenv(key, value)
    monkeypatch.setattr("ssl.create_default_context", lambda **_: None)
    spec = importlib.util.spec_from_file_location(
        "bootstrap", _CHART_DIR / "files" / "itsaplan" / "bootstrap.py"
    )
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    # Each agent's Secret holds the key that the fake api issued to it.
    monkeypatch.setattr(module, "k8s", lambda _method, name, *_: {"name": name})
    monkeypatch.setattr(
        module,
        "secret_data",
        lambda secret: {"apiKey": "test-key-" + secret["name"].removeprefix(prefix)},
    )
    monkeypatch.setattr(module, "key_works", lambda *_: True)
    return module


class ReviewerBootstrapAPI:
    """Agents, roles and memberships as the admin sees them, and effective
    project access under each agent's own key (bootstrap.request)."""

    def __init__(self):
        self.agents = {}
        self.members = {}
        self.role = None
        self.writes = []
        self.fail_role = False
        self.ignore_role = False
        self.wrong_identity = False
        self.effective_reads = []
        self.labels = ["Grimoire", "deferred"]

    @property
    def agent(self):
        (agent,) = self.agents.values()
        return agent

    @property
    def member(self):
        (member,) = self.members.values()
        return member

    def _agent(self, **match):
        return next(
            a for a in self.agents.values() if all(a[k] == v for k, v in match.items())
        )

    def call(self, method, path, body=None):
        if method != "GET":
            self.writes.append((method, path, copy.deepcopy(body)))
        if path == "/permission-catalog":
            return {
                "resources": [
                    {"key": k} for k in ("work_items", "ai_agents", "states")
                ],
                "actions": ["create", "read", "edit", "delete"],
            }
        if path.endswith("/roles/options"):
            return [self.role] if self.role else []
        if path.endswith("/roles") or path.endswith("/roles/7"):
            if self.fail_role:
                raise RuntimeError("role read/write failed")
            self.role = {"id": 7, "system": False, **(self.role or {}), **body}
            return self.role
        if path == "/teams/1/ai-agents":
            if method == "GET":
                return copy.deepcopy(list(self.agents.values()))
            username = body["username"]
            assert body["projectIds"] == ([3] if username == "task-agent" else [])
            agent = {
                "id": 9 + len(self.agents),
                "userId": f"{username}-id",
                "projects": [{"id": p} for p in body["projectIds"]],
                **body,
            }
            self.agents[username] = agent
            return {"agent": copy.deepcopy(agent), "apiKey": f"test-key-{username}"}
        if path.startswith("/teams/1/ai-agents/"):
            agent = self._agent(id=int(path.split("/")[4]))
            if path.endswith("/projects"):
                agent["projects"] = [{"id": p} for p in body["projectIds"]]
            else:
                agent.update(body)
            return copy.deepcopy(agent)
        if path.startswith("/projects/HOME/members?"):
            query = parse_qs(urlsplit(path).query)
            assert query["pageSize"] == ["100"] and query["kind"] == ["agent"]
            user_id = self.agents[query["search"][0]]["userId"]
            return {
                "items": [m for m in self.members.values() if m["userId"] == user_id]
            }
        if path.startswith("/projects/HOME/members/"):
            assert method == "PATCH"
            self.members[path.rsplit("/", 1)[1]].update(body)
            return None
        if path == "/projects/HOME/members":
            assert method == "POST"
            self.members[body["userId"]] = copy.deepcopy(body)
            self._agent(userId=body["userId"])["projects"] = [{"id": 3}]
            return None
        if path == "/projects/1.HOME":
            assert method == "GET"
            return {"labels": [{"name": name} for name in self.labels]}
        if path == "/projects/1.HOME/labels":
            assert method == "POST"
            self.labels.append(body["name"])
            return {"id": len(self.labels), **body}
        raise AssertionError((method, path))

    def request(self, method, url, body=None, headers=None, ctx=None):
        # Only verify_read_only calls the api directly, with the agent's key.
        assert method == "GET" and body is None and "Cookie" not in headers
        agent = self.agents[headers["x-api-key"].removeprefix("test-key-")]
        path = urlsplit(url).path
        if path == "/me":
            user = "someone-else" if self.wrong_identity else agent["userId"]
            return 200, None, {"authenticated": True, "user": {"id": user}}
        assert path == "/projects/1.HOME"
        self.effective_reads.append(agent["username"])
        member = self.members[agent["userId"]]
        if member.get("roleId") == self.role["id"] and not self.ignore_role:
            permissions = copy.deepcopy(self.role["permissions"])
        else:
            # itsaplan's default member role, which can write.
            permissions = {"work_items": {"read": True, "create": True, "edit": True}}
        return 200, None, {"permissions": permissions}


def _granted(permissions):
    return {
        (resource, action)
        for resource, actions in permissions.items()
        for action, allowed in actions.items()
        if allowed
    }


@pytest.mark.parametrize("username", _READ_ONLY)
def test_read_only_bootstrap_is_read_only_before_key_publication(
    bootstrap, monkeypatch, username, capsys
):
    bootstrap.CONFIG["agents"] = [
        {"username": username, "name": username, "readOnly": True}
    ]
    api = ReviewerBootstrapAPI()
    monkeypatch.setattr(bootstrap, "request", api.request)
    published = []

    def publish(name, data):
        assert api.agent["projects"] == [{"id": 3}]
        assert api.member["role"] == "member" and api.member["roleId"] == 7
        assert api.role["name"] == "Factory reviewer"
        assert _granted(api.role["permissions"]) == {("work_items", "read")}
        assert not api.agent["triggerOnAssign"]
        assert not api.agent["triggerOnMention"]
        assert not api.agent["chatEnabled"]
        assert api.agent["fieldTriggers"] == []
        assert api.agent["kind"] == "external"
        assert name == f"factory-itsaplan-agent-{username}"
        assert data["apiKey"] == f"test-key-{username}"
        assert data["projectKey"] == "HOME"
        # The key proved its own access just before it was written.
        assert api.effective_reads[-1] == username
        published.append(data)

    monkeypatch.setattr(bootstrap, "write_secret", publish)
    bootstrap.ensure_agents(api, 1, 3)
    writes = len(api.writes)
    bootstrap.ensure_agents(api, 1, 3)
    assert len(api.writes) == writes  # no duplicate role, agent or membership
    assert published[0] == published[1]
    api.role["permissions"]["work_items"]["edit"] = True
    api.member["roleId"] = 99
    api.agent["projects"].append({"id": 4})
    api.agent["triggerOnMention"] = True
    bootstrap.ensure_agents(api, 1, 3)
    assert len(published) == 3  # publish() checks every repaired boundary
    output = capsys.readouterr().out
    assert f"verified {username} on HOME: work_items read only" in output
    assert "test-key" not in output


def test_read_only_agents_share_one_role(bootstrap, monkeypatch):
    readers = (*_READ_ONLY, "another-reader")
    bootstrap.CONFIG["agents"] = [
        {"username": u, "name": u, "readOnly": True} for u in readers
    ]
    api = ReviewerBootstrapAPI()
    monkeypatch.setattr(bootstrap, "request", api.request)
    published = {}
    monkeypatch.setattr(
        bootstrap, "write_secret", lambda name, data: published.update({name: data})
    )
    bootstrap.ensure_agents(api, 1, 3)
    roles = [w for w in api.writes if w[1] == "/teams/1/roles"]
    assert len(roles) == 1 and roles[0][2]["name"] == "Factory reviewer"
    assert {m["roleId"] for m in api.members.values()} == {7}
    assert sorted(api.effective_reads) == sorted(readers)
    assert sorted(published) == sorted(f"factory-itsaplan-agent-{u}" for u in readers)


@pytest.mark.parametrize("failure", ["wrong identity", "role ignored"])
@pytest.mark.parametrize("existing", [False, True])
def test_read_only_key_is_not_written_without_effective_proof(
    bootstrap, monkeypatch, failure, existing, capsys
):
    bootstrap.CONFIG["agents"] = [
        {
            "username": "factory-storyboard",
            "name": "Factory storyboard",
            "readOnly": True,
        }
    ]
    api = ReviewerBootstrapAPI()
    monkeypatch.setattr(bootstrap, "request", api.request)
    published = []
    monkeypatch.setattr(
        bootstrap, "write_secret", lambda name, data: published.append(name)
    )
    if existing:
        bootstrap.ensure_agents(api, 1, 3)
        published.clear()
        capsys.readouterr()
    if failure == "wrong identity":
        api.wrong_identity = True
    else:
        api.ignore_role = True
    with pytest.raises(SystemExit):
        bootstrap.ensure_agents(api, 1, 3)
    assert published == []
    output = capsys.readouterr().out
    assert "verified factory-storyboard" not in output
    assert "test-key" not in output


def test_read_only_agent_cannot_be_the_coordinator(bootstrap, monkeypatch):
    bootstrap.CONFIG.update(
        coordinator="factory-storyboard",
        agents=[
            {
                "username": "factory-storyboard",
                "name": "Factory storyboard",
                "readOnly": True,
            }
        ],
    )
    api = ReviewerBootstrapAPI()
    with pytest.raises(SystemExit, match="cannot be a readOnly agent"):
        bootstrap.ensure_agents(api, 1, 3)
    assert api.writes == []


def test_read_only_agent_cannot_have_triggers() -> None:
    # --set replaces the whole list, so give a complete entry, and turn off
    # the connector, which needs its own agents in that list.
    with pytest.raises(
        RuntimeError, match="readOnly agent reader cannot have triggers"
    ):
        _render(
            [
                "itsaplan.bootstrap.agents[0].username=reader",
                "itsaplan.bootstrap.agents[0].name=Reader",
                "itsaplan.bootstrap.agents[0].readOnly=true",
                "itsaplan.bootstrap.agents[0].triggerOnMention=true",
            ]
        )


def test_sync_bootstrap_grants_only_read_and_create_in_intsec(bootstrap, monkeypatch):
    api = ReviewerBootstrapAPI()
    original_call = api.call

    def call(method, path, body=None):
        if path == "/projects/INTSEC":
            return {"project": {"id": 4, "teamId": 1}, "labels": [{"name": "semgrep"}]}
        if path == "/projects/INTSEC/members":
            assert method == "POST" and body["roleId"] == api.role["id"]
            api.agent["projects"] = [{"id": 4}]
            return
        return original_call(method, path, body)

    bootstrap.CONFIG["agents"] = [
        {"username": "intsec-sync", "name": "factory-semgrep-sync"}
    ]
    monkeypatch.setattr(api, "call", call)
    published = []
    monkeypatch.setattr(
        bootstrap, "write_secret", lambda name, data: published.append(data)
    )
    bootstrap.ensure_agents(api, 1, 3)
    assert published[0]["projectKey"] == "INTSEC"
    assert api.agent["projects"] == [{"id": 4}]
    assert {
        (r, a)
        for r, actions in api.role["permissions"].items()
        for a, allowed in actions.items()
        if allowed
    } == {("work_items", "read")}


def test_audit_bootstrap_grants_create_and_comment_in_intsec_only(
    bootstrap, monkeypatch
):
    api = ReviewerBootstrapAPI()
    original_call = api.call
    labels = [{"name": "semgrep"}]

    def call(method, path, body=None):
        if path == "/projects/INTSEC":
            return {"project": {"id": 4, "teamId": 1}, "labels": labels}
        if path == "/projects/INTSEC/labels":
            assert method == "POST"
            labels.append(body)
            return body
        if path == "/projects/INTSEC/members":
            assert method == "POST" and body["roleId"] == api.role["id"]
            api.agent["projects"] = [{"id": 4}]
            return
        return original_call(method, path, body)

    bootstrap.CONFIG["agents"] = [
        {
            "username": "homelab-intsec",
            "name": "Weekly INTSEC audit",
            "labels": ["needs-dismissal"],
        }
    ]
    monkeypatch.setattr(api, "call", call)
    published = []
    monkeypatch.setattr(
        bootstrap, "write_secret", lambda name, data: published.append(data)
    )
    bootstrap.ensure_agents(api, 1, 3)
    assert published[0]["projectKey"] == "INTSEC"
    # INTSEC only: no HOME (project 3) membership.
    assert api.agent["projects"] == [{"id": 4}]
    assert api.agent["triggerOnAssign"] is False
    assert api.agent["triggerOnMention"] is False
    assert api.role["name"] == "INTSEC audit"
    # itsaplan checks work_items edit for a comment.
    assert {
        (r, a)
        for r, actions in api.role["permissions"].items()
        for a, allowed in actions.items()
        if allowed
    } == {("work_items", "read"), ("work_items", "create"), ("work_items", "edit")}
    assert {"name": "intsec"} in labels
    # The chart passes the daily triage's (HOME-86) dismiss label.
    assert {"name": "needs-dismissal"} in labels


def test_disabled_audit_agent_drops_to_read(bootstrap):
    api = ReviewerBootstrapAPI()
    api.agents["homelab-intsec"] = {"id": 9, "username": "homelab-intsec"}
    bootstrap.CONFIG["agents"] = []
    bootstrap.ensure_agents(api, 1, 3)
    assert api.role["name"] == "INTSEC audit"
    assert {
        (r, a)
        for r, actions in api.role["permissions"].items()
        for a, allowed in actions.items()
        if allowed
    } == {("work_items", "read")}


def test_triage_fix_agent_gets_home_read_and_create_only(bootstrap, monkeypatch):
    api = ReviewerBootstrapAPI()
    bootstrap.CONFIG["agents"] = [
        {"username": "homelab-intsec-fix", "name": "Daily INTSEC triage"}
    ]
    published = []
    monkeypatch.setattr(
        bootstrap, "write_secret", lambda name, data: published.append(data)
    )
    bootstrap.ensure_agents(api, 1, 3)
    assert published[0]["projectKey"] == "HOME"
    assert api.agent["projects"] == [{"id": 3}]
    assert api.agent["triggerOnAssign"] is False
    assert api.agent["triggerOnMention"] is False
    assert api.role["name"] == "INTSEC fix tickets"
    assert api.member["roleId"] == api.role["id"]
    # No edit: the job never changes or comments on a HOME issue.
    assert {
        (r, a)
        for r, actions in api.role["permissions"].items()
        for a, allowed in actions.items()
        if allowed
    } == {("work_items", "read"), ("work_items", "create")}


def test_disabled_triage_fix_agent_drops_to_read(bootstrap):
    api = ReviewerBootstrapAPI()
    api.agents["homelab-intsec-fix"] = {"id": 9, "username": "homelab-intsec-fix"}
    bootstrap.CONFIG["agents"] = []
    bootstrap.ensure_agents(api, 1, 3)
    assert api.role["name"] == "INTSEC fix tickets"
    assert {
        (r, a)
        for r, actions in api.role["permissions"].items()
        for a, allowed in actions.items()
        if allowed
    } == {("work_items", "read")}


def test_tla_agent_gets_home_read_create_and_comment_only(bootstrap, monkeypatch):
    api = ReviewerBootstrapAPI()
    bootstrap.CONFIG["agents"] = [
        {"username": "factory-tla", "name": "Scheduled TLA+ check"}
    ]
    published = []
    monkeypatch.setattr(
        bootstrap, "write_secret", lambda name, data: published.append((name, data))
    )
    bootstrap.ensure_agents(api, 1, 3)
    name, data = published[0]
    assert name.endswith("factory-tla")
    assert data["projectKey"] == "HOME"
    assert api.agent["projects"] == [{"id": 3}]
    assert api.agent["triggerOnAssign"] is False
    assert api.agent["triggerOnMention"] is False
    assert api.role["name"] == "TLA check tickets"
    assert api.member["roleId"] == api.role["id"]
    # itsaplan checks work_items edit for a comment on a repeat failure.
    assert {
        (r, a)
        for r, actions in api.role["permissions"].items()
        for a, allowed in actions.items()
        if allowed
    } == {("work_items", "read"), ("work_items", "create"), ("work_items", "edit")}


def test_disabled_tla_agent_drops_to_read(bootstrap):
    api = ReviewerBootstrapAPI()
    api.agents["factory-tla"] = {"id": 9, "username": "factory-tla"}
    bootstrap.CONFIG["agents"] = []
    bootstrap.ensure_agents(api, 1, 3)
    assert api.role["name"] == "TLA check tickets"
    assert {
        (r, a)
        for r, actions in api.role["permissions"].items()
        for a, allowed in actions.items()
        if allowed
    } == {("work_items", "read")}


def test_tla_agent_cannot_be_read_only(bootstrap):
    api = ReviewerBootstrapAPI()
    bootstrap.CONFIG["agents"] = [
        {"username": "factory-tla", "name": "x", "readOnly": True}
    ]
    with pytest.raises(SystemExit, match="cannot be a readOnly agent"):
        bootstrap.ensure_agents(api, 1, 3)


def test_grimoire_agent_gets_home_read_and_create_and_its_key_copy(
    bootstrap, monkeypatch
):
    # HOME-1859: the Grimoire API files feedback with this key.
    api = ReviewerBootstrapAPI()
    bootstrap.CONFIG["agents"] = [
        {
            "username": "grimoire-feedback",
            "name": "Grimoire feedback",
            "labels": ["feedback"],
            "copyTo": {"namespace": "grimoire", "name": "grimoire-feedback-itsaplan"},
        }
    ]
    published, copies = [], []
    monkeypatch.setattr(
        bootstrap, "write_secret", lambda name, data: published.append((name, data))
    )

    def k8s(method, name, body=None, namespace="factory"):
        if namespace == "grimoire":
            copies.append((method, name, copy.deepcopy(body)))
            return {"metadata": {"name": name}}
        return {"name": name}

    monkeypatch.setattr(bootstrap, "k8s", k8s)
    bootstrap.ensure_agents(api, 1, 3)
    name, data = published[0]
    assert name.endswith("grimoire-feedback")
    assert data["projectKey"] == "HOME"
    assert api.agent["projects"] == [{"id": 3}]
    assert api.agent["triggerOnAssign"] is False
    assert api.agent["triggerOnMention"] is False
    assert api.role["name"] == "Grimoire feedback tickets"
    assert api.member["roleId"] == api.role["id"]
    assert _granted(api.role["permissions"]) == {
        ("work_items", "read"),
        ("work_items", "create"),
    }
    # The area label Grimoire exists; only feedback is created.
    assert ("POST", "/projects/1.HOME/labels", {"name": "feedback"}) in api.writes
    assert api.labels == ["Grimoire", "deferred", "feedback"]
    key = base64.b64encode(data["apiKey"].encode()).decode()
    assert copies == [
        ("GET", "grimoire-feedback-itsaplan", None),
        (
            "PUT",
            "grimoire-feedback-itsaplan",
            {
                "metadata": {"name": "grimoire-feedback-itsaplan"},
                "data": {"apiKey": key},
            },
        ),
    ]


def test_disabled_grimoire_agent_drops_to_read(bootstrap):
    api = ReviewerBootstrapAPI()
    api.agents["grimoire-feedback"] = {"id": 9, "username": "grimoire-feedback"}
    bootstrap.CONFIG["agents"] = []
    bootstrap.ensure_agents(api, 1, 3)
    assert api.role["name"] == "Grimoire feedback tickets"
    assert _granted(api.role["permissions"]) == {("work_items", "read")}


def test_grimoire_feedback_renders_its_key_secret_and_one_grant() -> None:
    off = _render(["grimoireFeedback.enabled=false"])
    config = json.loads(
        _one(off, "ConfigMap", "factory-itsaplan-scripts")["data"]["config.json"]
    )
    assert "grimoire-feedback" not in [a["username"] for a in config["agents"]]
    assert not [d for d in off if d["metadata"].get("namespace") == "grimoire"]
    docs = _render()
    config = json.loads(
        _one(docs, "ConfigMap", "factory-itsaplan-scripts")["data"]["config.json"]
    )
    (agent,) = [a for a in config["agents"] if a["username"] == "grimoire-feedback"]
    assert agent == {
        "username": "grimoire-feedback",
        "name": "Grimoire feedback",
        "labels": ["feedback"],
        "copyTo": {"namespace": "grimoire", "name": "grimoire-feedback-itsaplan"},
    }
    grimoire = {
        (d["kind"], d["metadata"]["name"])
        for d in docs
        if d["metadata"].get("namespace") == "grimoire"
    }
    assert grimoire == {
        ("Secret", "grimoire-feedback-itsaplan"),
        ("Role", "grimoire-feedback-bootstrap"),
        ("RoleBinding", "grimoire-feedback-bootstrap"),
    }
    secret = _one(docs, "Secret", "grimoire-feedback-itsaplan", "grimoire")
    assert "data" not in secret and "stringData" not in secret
    assert _KEEP.items() <= secret["metadata"]["annotations"].items()
    role = _one(docs, "Role", "grimoire-feedback-bootstrap", "grimoire")
    assert role["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": ["grimoire-feedback-itsaplan"],
            "verbs": ["get", "update"],
        }
    ]
    binding = _one(docs, "RoleBinding", "grimoire-feedback-bootstrap", "grimoire")
    assert binding["subjects"] == [
        {
            "kind": "ServiceAccount",
            "name": "factory-itsaplan-bootstrap",
            "namespace": _NS,
        }
    ]
    # The itsaplan api admits the Grimoire API's pods.
    policy = _one(docs, "CiliumNetworkPolicy", "factory-itsaplan-api")
    (rule,) = [
        r
        for r in policy["spec"]["ingress"]
        if any(
            e["matchLabels"].get("k8s:io.kubernetes.pod.namespace") == "grimoire"
            for e in r["fromEndpoints"]
        )
    ]
    assert {
        "k8s:io.kubernetes.pod.namespace": "grimoire",
        "io.cilium.k8s.policy.serviceaccount": "grimoire-api",
    } in [e["matchLabels"] for e in rule["fromEndpoints"]]
    assert rule["toPorts"] == [{"ports": [{"port": "3000", "protocol": "TCP"}]}]


def test_grimoire_agent_name_is_reserved() -> None:
    with pytest.raises(RuntimeError, match="reserved for Grimoire"):
        _render(
            [
                "itsaplan.bootstrap.agents[0].username=grimoire-feedback",
                "itsaplan.bootstrap.agents[0].name=x",
            ]
        )


_BOSUN = {
    "bosun-requests": (
        "Bosun feature requests",
        ("read", "create", "edit"),
        {"labels": ["bosun-fr"]},
    ),
    "bosun-operator": ("Bosun operator sessions", ("read", "create", "edit"), {}),
}


def _bosun_agent(username: str) -> dict[str, Any]:
    return {
        "username": username,
        "name": _BOSUN[username][0],
        "copyTo": {"namespace": "factory-discord", "name": f"{username}-itsaplan"},
        **_BOSUN[username][2],
    }


@pytest.mark.parametrize("username", sorted(_BOSUN))
def test_bosun_agent_gets_its_home_grant_and_its_key_copy(
    bootstrap, monkeypatch, username
):
    # HOME-2825: one key for the requests of any person, and one for Joe.
    api = ReviewerBootstrapAPI()
    bootstrap.CONFIG["agents"] = [_bosun_agent(username)]
    published, copies = [], []
    monkeypatch.setattr(
        bootstrap, "write_secret", lambda name, data: published.append((name, data))
    )

    def k8s(method, name, body=None, namespace="factory"):
        if namespace == "factory-discord":
            copies.append((method, name, copy.deepcopy(body)))
            return {"metadata": {"name": name}}
        return {"name": name}

    monkeypatch.setattr(bootstrap, "k8s", k8s)
    bootstrap.ensure_agents(api, 1, 3)
    ((name, data),) = published
    assert name.endswith(username)
    assert data["projectKey"] == "HOME"
    assert api.agent["projects"] == [{"id": 3}]
    assert api.agent["triggerOnAssign"] is False
    assert api.agent["triggerOnMention"] is False
    role, actions, _ = _BOSUN[username]
    assert api.role["name"] == role
    assert api.member["roleId"] == api.role["id"]
    assert _granted(api.role["permissions"]) == {("work_items", a) for a in actions}
    label = ("POST", "/projects/1.HOME/labels", {"name": "bosun-fr"})
    assert (label in api.writes) == (username == "bosun-requests")
    key = base64.b64encode(data["apiKey"].encode()).decode()
    secret = f"{username}-itsaplan"
    assert copies == [
        ("GET", secret, None),
        ("PUT", secret, {"metadata": {"name": secret}, "data": {"apiKey": key}}),
    ]


def test_bosun_requests_role_gains_edit_in_place(bootstrap):
    # HOME-2838: the live role had only read and create.
    api = ReviewerBootstrapAPI()
    name, actions = bootstrap.BOSUN_REQUESTS_ROLE
    bootstrap.ensure_scoped_role(api, 1, name, ("read", "create"))
    api.writes.clear()
    assert bootstrap.ensure_scoped_role(api, 1, name, actions) == 7
    ((method, path, body),) = api.writes
    assert (method, path, set(body)) == ("PATCH", "/teams/1/roles/7", {"permissions"})
    assert _granted(api.role["permissions"]) == {
        ("work_items", a) for a in ("read", "create", "edit")
    }
    # A role that is right gets no write.
    api.writes.clear()
    bootstrap.ensure_scoped_role(api, 1, name, actions)
    assert api.writes == []


@pytest.mark.parametrize("username", sorted(_BOSUN))
def test_disabled_bosun_agent_drops_to_read(bootstrap, username):
    api = ReviewerBootstrapAPI()
    api.agents[username] = {"id": 9, "username": username}
    bootstrap.CONFIG["agents"] = []
    bootstrap.ensure_agents(api, 1, 3)
    assert api.role["name"] == _BOSUN[username][0]
    assert _granted(api.role["permissions"]) == {("work_items", "read")}


@pytest.mark.parametrize(
    "on", [(), ("bosun-requests",), ("bosun-operator",), tuple(_BOSUN)]
)
def test_bosun_agents_render_only_when_enabled(on: tuple[str, ...]) -> None:
    values = {"bosun-requests": "bosunRequests", "bosun-operator": "bosunOperator"}
    docs = _render([f"{values[u]}.enabled={str(u in on).lower()}" for u in values])
    config = json.loads(
        _one(docs, "ConfigMap", "factory-itsaplan-scripts")["data"]["config.json"]
    )
    agents = [a for a in config["agents"] if a["username"] in _BOSUN]
    assert agents == [_bosun_agent(u) for u in on]
    declared = {
        d["metadata"]["name"]
        for d in docs
        if d["kind"] == "Secret" and d["metadata"].get("namespace") == _NS
    }
    bootstrap_role = _one(docs, "Role", "factory-itsaplan-bootstrap")["rules"][1]
    for username in _BOSUN:
        name = f"{username}-itsaplan"
        found = {
            d["kind"]: d
            for d in docs
            if d["metadata"].get("namespace") == "factory-discord"
            and d["metadata"]["name"] in (name, f"{name}-bootstrap")
        }
        agent_secret = f"factory-itsaplan-agent-{username}"
        assert (agent_secret in declared) == (username in on)
        assert (agent_secret in bootstrap_role["resourceNames"]) == (username in on)
        if username not in on:
            assert not found
            continue
        assert set(found) == {"Secret", "Role", "RoleBinding"}
        secret = found["Secret"]
        assert "data" not in secret and "stringData" not in secret
        assert _KEEP.items() <= secret["metadata"]["annotations"].items()
        assert found["Role"]["rules"] == [
            {
                "apiGroups": [""],
                "resources": ["secrets"],
                "resourceNames": [name],
                "verbs": ["get", "update"],
            }
        ]
        assert found["RoleBinding"]["roleRef"]["name"] == f"{name}-bootstrap"
        assert found["RoleBinding"]["subjects"] == [
            {
                "kind": "ServiceAccount",
                "name": "factory-itsaplan-bootstrap",
                "namespace": _NS,
            }
        ]
    # One rule admits the pods of the bridge, also when it holds both keys.
    policy = _one(docs, "CiliumNetworkPolicy", "factory-itsaplan-api")
    peers = [
        (e["matchLabels"], rule["toPorts"])
        for rule in policy["spec"]["ingress"]
        for e in rule["fromEndpoints"]
        if e["matchLabels"].get("k8s:io.kubernetes.pod.namespace") == "factory-discord"
    ]
    bridge = {
        "k8s:io.kubernetes.pod.namespace": "factory-discord",
        "io.cilium.k8s.policy.serviceaccount": "factory-discord-bridge",
    }
    ports = [{"ports": [{"port": "3000", "protocol": "TCP"}]}]
    assert peers == ([(bridge, ports)] if on else [])


def test_chart_defaults_leave_bosun_off() -> None:
    values = yaml.safe_load((_CHART_DIR / "values.yaml").read_text())
    assert values["bosunRequests"]["enabled"] is False
    assert values["bosunOperator"]["enabled"] is False
    assert values["networkPolicy"]["bosunBridge"]["enabled"] is False


@pytest.mark.parametrize("username", sorted(_BOSUN))
def test_bosun_agent_names_are_reserved(username) -> None:
    with pytest.raises(RuntimeError, match="reserved for the Discord bridge"):
        _render(
            [
                f"itsaplan.bootstrap.agents[0].username={username}",
                "itsaplan.bootstrap.agents[0].name=x",
            ]
        )


@pytest.mark.parametrize("v2", ["true", "false"])
def test_retired_keys_are_disabled_after_bootstrap(v2):
    docs = _render([f"v2.enabled={v2}"])
    scripts = _one(docs, "ConfigMap", "factory-itsaplan-scripts")["data"]
    agents = {a["username"]: a for a in json.loads(scripts["config.json"])["agents"]}
    assert agents["task-agent"]["triggerOnAssign"]
    retired = {
        "factory-tla",
        "homelab-codex",
        "homelab-codex-reader",
        "homelab-planner",
        "task-agent",
    }
    assert set(agents) & retired == {"task-agent"}
    for name in retired:
        assert f"'{name}'" in scripts["revoke_keys.sql"]
        assert not any(
            doc["metadata"]["name"] == f"factory-itsaplan-agent-{name}" for doc in docs
        )
    job = _one(docs, "Job", "factory-itsaplan-revoke-keys")
    bootstrap = _one(docs, "Job", "factory-itsaplan-bootstrap")
    wave = "argocd.argoproj.io/sync-wave"
    assert int(job["metadata"]["annotations"][wave]) > int(
        bootstrap["metadata"]["annotations"][wave]
    )
    spec = job["spec"]["template"]["spec"]
    assert spec["automountServiceAccountToken"] is False
    (container,) = spec["containers"]
    assert container["command"] == [
        "psql",
        "$(DATABASE_URL)",
        "-X",
        "--single-transaction",
        "--set=ON_ERROR_STOP=1",
        "--set=team_slug=factory",
        "--set=project_key=HOME",
        "--set=retire_reader=true",
        "-f",
        "/scripts/revoke_keys.sql",
    ]
    policy = _one(docs, "CiliumNetworkPolicy", "factory-itsaplan-revoke-keys")
    assert policy["spec"]["egress"] == [
        _one(docs, "CiliumNetworkPolicy", "factory-itsaplan-api")["spec"]["egress"][0]
    ]


@pytest.mark.parametrize(
    "username", ["factory-tla", "homelab-codex", "homelab-planner"]
)
def test_retired_agent_names_are_reserved(username):
    with pytest.raises(RuntimeError, match="retired tracker agent"):
        _render(
            [
                f"itsaplan.bootstrap.agents[0].username={username}",
                "itsaplan.bootstrap.agents[0].name=x",
            ]
        )


def test_delegate_keeps_its_account_without_a_key_secret(bootstrap, monkeypatch):
    bootstrap.CONFIG["agents"] = [
        {"username": "task-agent", "name": "Task agent", "triggerOnAssign": True}
    ]
    api = ReviewerBootstrapAPI()
    monkeypatch.setattr(bootstrap, "k8s", lambda *_: pytest.fail("key Secret access"))
    first = bootstrap.ensure_agents(api, 1, 3)
    assert first["task-agent"]["triggerOnAssign"]
    assert first["task-agent"]["kind"] == "external"
    assert api.writes[0][2]["projectIds"] == [3]
    api.writes.clear()
    api.agents["homelab-planner"] = {"username": "homelab-planner", "id": 42}
    again = bootstrap.ensure_agents(api, 1, 3)
    assert again["task-agent"]["id"] == first["task-agent"]["id"]
    assert again["homelab-planner"]["id"] == 42
    assert api.writes == []


def test_reviewer_bootstrap_does_not_publish_when_role_fails(bootstrap, monkeypatch):
    api = ReviewerBootstrapAPI()
    api.fail_role = True
    published = []
    monkeypatch.setattr(bootstrap, "write_secret", lambda *args: published.append(args))
    with pytest.raises(RuntimeError, match="role read/write failed"):
        bootstrap.ensure_agents(api, 1, 3)
    assert not published


def test_reviewer_agent_name_is_reserved() -> None:
    with pytest.raises(RuntimeError, match="factory-reviewer is reserved"):
        _render(
            [
                "itsaplan.bootstrap.agents[0].username=Factory-Reviewer",
                "itsaplan.bootstrap.agents[0].name=x",
            ]
        )


def test_v2_disabled_omits_coordinator_grant_and_reviewer_agent() -> None:
    config = json.loads(
        _one(
            _render(["v2.enabled=false"]),
            "ConfigMap",
            "factory-itsaplan-scripts",
        )["data"]["config.json"]
    )
    assert config["coordinator"] == ""
    assert "factory-reviewer" not in [a["username"] for a in config["agents"]]


def test_policies_select_their_pods() -> None:
    docs = _render()
    pods = _pods(docs)
    for policy, workload in (
        ("factory-itsaplan-api", "factory-itsaplan-api"),
        ("factory-itsaplan-web", "factory-itsaplan-web"),
        ("factory-itsaplan-worker", "factory-itsaplan-worker"),
        ("factory-itsaplan-secret-init", "factory-itsaplan-secret-init"),
        ("factory-itsaplan-bootstrap", "factory-itsaplan-bootstrap"),
        ("factory-itsaplan-revoke-keys", "factory-itsaplan-revoke-keys"),
    ):
        selector = _one(docs, "CiliumNetworkPolicy", policy)["spec"][
            "endpointSelector"
        ]["matchLabels"]
        assert selector.items() <= pods[workload]["metadata"]["labels"].items()


def test_api_admits_only_apply_workers_from_v2() -> None:
    spec = _one(_render(), "CiliumNetworkPolicy", "factory-itsaplan-api")["spec"]
    (rule,) = spec["ingress"]
    workers = [
        ep["matchLabels"]
        for ep in rule["fromEndpoints"]
        if ep["matchLabels"].get("app.kubernetes.io/name") == "factory-v2-worker"
    ]
    assert workers == [
        {
            "k8s:io.kubernetes.pod.namespace": _NS,
            "app.kubernetes.io/name": "factory-v2-worker",
            "factory.jomcgi.dev/v2-role": role,
        }
        for role in ("author-apply", "review-apply", "intsec-apply")
    ]
    assert rule["toPorts"] == [{"ports": [{"port": "3000", "protocol": "TCP"}]}]


def test_api_egress_is_database_s3_and_issuer() -> None:
    spec = _one(_render(), "CiliumNetworkPolicy", "factory-itsaplan-api")["spec"]
    ports = [r["toPorts"][0]["ports"][0]["port"] for r in spec["egress"]]
    assert ports == ["5432", "3900", "10443"]
    assert "toFQDNs" not in spec["egress"][2]
    assert spec["egress"][2]["toEndpoints"] == [
        {
            "matchLabels": {
                "k8s:io.kubernetes.pod.namespace": "edge",
                "gateway.envoyproxy.io/owning-gateway-name": "edge",
                "gateway.envoyproxy.io/owning-gateway-namespace": "edge",
            }
        }
    ]
    assert spec["egress"][0]["toEndpoints"] == [
        {
            "matchLabels": {
                "k8s:io.kubernetes.pod.namespace": "factory-db",
                "cnpg.io/cluster": "factory-db",
            }
        }
    ]


def test_api_mounts_factory_auth_internal_ca() -> None:
    docs = _render()
    pod = _one(docs, "Deployment", "factory-itsaplan-api")["spec"]["template"]["spec"]
    api = pod["containers"][0]
    env = {e["name"]: e.get("value") for e in api["env"]}
    assert env["NODE_EXTRA_CA_CERTS"] == "/run/factory-auth-ca/ca.crt"
    assert {
        "name": "factory-auth-ca",
        "mountPath": "/run/factory-auth-ca",
        "readOnly": True,
    } in api["volumeMounts"]
    ca_volume = next(v for v in pod["volumes"] if v["name"] == "factory-auth-ca")
    assert ca_volume["projected"]["sources"] == [
        {
            "clusterTrustBundle": {
                "name": "factory-auth-internal",
                "path": "ca.crt",
            }
        }
    ]
    config = json.loads(
        _one(docs, "ConfigMap", "factory-itsaplan-scripts")["data"]["config.json"]
    )
    assert (
        config["oidc"]["discoveryUrl"]
        == "https://factory-auth.jomcgi.dev/application/o/factory-itsaplan/.well-known/openid-configuration"
    )


def test_non_broker_namespace_is_refused() -> None:
    with pytest.raises(RuntimeError, match="must be broker.namespace"):
        _render(["itsaplan.namespace=other"])


def test_application_ignores_every_generated_secret() -> None:
    # The Jobs write these Secrets' data. Without an ignoreDifferences entry
    # self-heal would reset each to the chart's empty Secret. Checked only
    # once the deploy values enable itsaplan.
    deploy = yaml.safe_load(_DEPLOY_VALUES.read_text()) or {}
    if not (deploy.get("itsaplan") or {}).get("enabled"):
        pytest.skip("itsaplan is not enabled in the deploy values yet")
    # The Bosun agents are on here, so their entries exist before the deploy
    # values enable them. A copyTo Secret is in the namespace of its reader.
    docs = _render(["bosunRequests.enabled=true", "bosunOperator.enabled=true"])
    config = json.loads(
        _one(docs, "ConfigMap", "factory-itsaplan-scripts")["data"]["config.json"]
    )
    copies = {
        (a["copyTo"]["namespace"], a["copyTo"]["name"])
        for a in config["agents"]
        if a.get("copyTo")
    }
    declared = copies | {
        (_NS, d["metadata"]["name"]) for d in _ours(docs) if d["kind"] == "Secret"
    }
    bosun = {
        ("factory", "factory-itsaplan-agent-bosun-requests"),
        ("factory", "factory-itsaplan-agent-bosun-operator"),
        ("factory-discord", "bosun-requests-itsaplan"),
        ("factory-discord", "bosun-operator-itsaplan"),
    }
    assert bosun <= declared
    app = yaml.safe_load(_APPLICATION.read_text())
    ignored = {
        (e.get("namespace"), e["name"])
        for e in app["spec"].get("ignoreDifferences", [])
        if e.get("kind") == "Secret" and "/data" in e.get("jsonPointers", [])
    }
    assert declared <= ignored, f"not ignored: {sorted(declared - ignored)}"


def test_every_job_is_a_sync_hook() -> None:
    # Argo CD compares each resource that is no hook with a server-side dry
    # run. It fails for a Job with a changed pod template, and then the
    # Application syncs nothing.
    jobs = {d["metadata"]["name"]: d for d in _render() if d["kind"] == "Job"}
    assert {"factory-itsaplan-secret-init", "factory-itsaplan-bootstrap"} <= set(jobs)
    for name, job in jobs.items():
        annotations = job["metadata"]["annotations"]
        assert annotations["argocd.argoproj.io/hook"] == "Sync", name
        assert (
            annotations["argocd.argoproj.io/hook-delete-policy"] == "BeforeHookCreation"
        ), name
    wave = "argocd.argoproj.io/sync-wave"
    assert jobs["factory-itsaplan-secret-init"]["metadata"]["annotations"][wave] == "-1"


def test_secret_init_counts_plans_and_purges_before_it_writes() -> None:
    docs = _render()
    job = _one(docs, "Job", "factory-itsaplan-secret-init")
    assert job["spec"]["activeDeadlineSeconds"] >= 1800
    pod = job["spec"]["template"]["spec"]
    steps = [c["name"] for c in pod["initContainers"]] + [
        c["name"] for c in pod["containers"]
    ]
    assert steps == ["db-state", "plan", "purge", "apply"]
    db_state, plan, purge = pod["initContainers"]
    assert db_state["image"].startswith("ghcr.io/croffasia/itsaplan-api:")
    assert "/scripts/db_state.sql > /state/rows" in db_state["command"][-1]
    assert plan["command"][-1] == "plan"
    assert '"$(cat /state/plan)" = purge' in purge["command"][-1]
    assert pod["containers"][0]["command"][-1] == "apply"
    scripts = _one(docs, "ConfigMap", "factory-itsaplan-scripts")["data"]
    assert "app_secret" in scripts["db_state.sql"]
    assert "delete from app_secret;" in scripts["purge.sql"]
    env = {e["name"]: e.get("value") for e in pod["containers"][0]["env"]}
    assert env["ROLL"] == "factory-itsaplan-api factory-itsaplan-worker"


def test_bootstrap_defers_work_in_each_bound_project():
    docs = _render()
    configs = [
        d
        for d in docs
        if d["kind"] == "ConfigMap"
        and "config.json" in d.get("data", {})
        and "bootstrap.py" in d.get("data", {})
    ]
    assert len(configs) == 1
    config = json.loads(configs[0]["data"]["config.json"])
    assert config["deferredProjects"] == ["HOME"]


def test_bootstrap_declares_home_areas_and_factory_page():
    config = json.loads(
        _one(_render(), "ConfigMap", "factory-itsaplan-scripts")["data"]["config.json"]
    )
    assert config["areaLabels"] == {
        "group": "Area",
        "labels": [
            "Factory",
            "Sandboxes",
            "Cluster",
            "Site",
            "Build",
            "Docs",
            "Hindsight",
            "Home Assistant",
            "Grimoire",
            "Scotland",
            "Forecasts",
            "Trips",
            "Alerts",
            "Retired",
        ],
    }
    assert config["factoryPageField"] == "Factory page"


def test_session_forward_has_one_fixed_upstream():
    docs = _render()
    name = "factory-itsaplan-session-forward"
    relay = _one(docs, "StatefulSet", name)
    assert relay["metadata"]["namespace"] == "factory"
    assert relay["spec"]["replicas"] == 1
    pod = relay["spec"]["template"]["spec"]
    assert not pod["automountServiceAccountToken"]
    (container,) = pod["containers"]
    (script,) = container["args"]
    assert 'net.connect(3000, "factory-itsaplan-api")' in script
    assert '.listen(3000, "127.0.0.1")' in script
    policy = _one(docs, "CiliumNetworkPolicy", name)["spec"]
    assert (
        policy["endpointSelector"]["matchLabels"]
        == relay["spec"]["selector"]["matchLabels"]
    )
    (rule,) = policy["egress"]
    (target,) = rule["toEndpoints"]
    assert (
        target["matchLabels"]
        == _one(docs, "Deployment", "factory-itsaplan-api")["spec"]["selector"][
            "matchLabels"
        ]
    )
    assert rule["toPorts"] == [{"ports": [{"port": "3000", "protocol": "TCP"}]}]


_DEPENDABOT_ON = [
    "v2.intsec.dependabot.enabled=true",
    "v2.intsec.dependabot.triageEnabled=false",
    "v2.intsec.dependabot.appId=1234567",
    "v2.intsec.dependabot.installationId=7654321",
]
_DEPENDABOT_KINDS = {
    "OnePasswordItem",
    "GithubAccessToken",
    "ExternalSecret",
    "SecretStore",
    "ServiceAccount",
    "Role",
    "RoleBinding",
    "CiliumNetworkPolicy",
}


def test_v2_intsec_dependabot_flag_adds_eso_token_minting():
    cases = (
        ([], False),
        (["v2.intsec.dependabot.enabled=true"], False),
        (_DEPENDABOT_ON[:3], False),
        (_DEPENDABOT_ON, True),
    )
    for flag, on in cases:
        off = [
            "v2.intsec.dependabot.enabled=false",
            "v2.intsec.dependabot.triageEnabled=false",
            "v2.intsec.dependabot.appId=",
            "v2.intsec.dependabot.installationId=",
        ]
        docs = _render(["v2.intsec.enabled=true", *off, *flag])
        minting = [
            d
            for d in docs
            if d["metadata"]["name"].startswith("factory-dependabot-sync")
            or d["metadata"]["name"] == "external-secrets-github"
        ]
        if on:
            assert {d["kind"] for d in minting} == _DEPENDABOT_KINDS
        else:
            assert minting == []


def test_deploy_values_turn_dependabot_on():
    deploy = yaml.safe_load(
        (Path(__file__).parents[1] / "deploy" / "values.yaml").read_text()
    )
    dependabot = deploy["v2"]["intsec"]["dependabot"]
    assert dependabot["enabled"] is True
    assert dependabot["appId"].isdigit() and dependabot["installationId"].isdigit()


def test_dependabot_token_is_minted_in_factory_credentials_and_granted_by_name():
    docs = _render(["v2.intsec.enabled=true", *_DEPENDABOT_ON])
    roots = "factory-credentials"
    minted = "factory-dependabot-sync-token"
    reader = "factory-dependabot-sync-reader"

    item = _one(docs, "OnePasswordItem", "factory-dependabot-sync", roots)
    assert item["spec"]["itemPath"].split("/") == [
        "vaults",
        "k8s-homelab",
        "items",
        "factory-dependabot-sync",
    ]
    # The admission guards require explicit, non-empty scope.
    generator = _one(docs, "GithubAccessToken", "factory-dependabot-sync", roots)
    assert generator["spec"] == {
        "appID": "1234567",
        "installID": "7654321",
        "repositories": ["homelab"],
        "permissions": {"vulnerability_alerts": "read"},
        "auth": {
            "privateKey": {
                "secretRef": {"name": "factory-dependabot-sync", "key": "private-key"}
            }
        },
    }
    mint = _one(docs, "ExternalSecret", minted, roots)["spec"]
    assert mint["target"]["name"] == minted
    assert mint["dataFrom"] == [
        {
            "sourceRef": {
                "generatorRef": {
                    "apiVersion": "generators.external-secrets.io/v1alpha1",
                    "kind": "GithubAccessToken",
                    "name": "factory-dependabot-sync",
                }
            }
        }
    ]

    # The reader may get only the minted Secret, never the private key.
    assert _one(docs, "Role", reader, roots)["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": [minted],
            "verbs": ["get"],
        }
    ]
    binding = _one(docs, "RoleBinding", reader, roots)
    assert binding["roleRef"]["name"] == reader
    assert binding["subjects"] == [
        {"kind": "ServiceAccount", "name": reader, "namespace": _NS}
    ]
    account = _one(docs, "ServiceAccount", reader, _NS)
    assert account["automountServiceAccountToken"] is False
    assert _one(docs, "Role", f"{reader}-token", _NS)["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["serviceaccounts/token"],
            "resourceNames": [reader],
            "verbs": ["create"],
        }
    ]
    assert _one(docs, "RoleBinding", f"{reader}-token", _NS)["subjects"] == [
        {
            "kind": "ServiceAccount",
            "name": "external-secrets",
            "namespace": "external-secrets",
        }
    ]
    store = _one(docs, "SecretStore", "factory-dependabot-sync", _NS)
    assert store["spec"]["provider"]["kubernetes"] == {
        "remoteNamespace": roots,
        "server": {
            "caProvider": {
                "type": "ConfigMap",
                "name": "kube-root-ca.crt",
                "key": "ca.crt",
            }
        },
        "auth": {"serviceAccount": {"name": reader}},
    }
    copy = _one(docs, "ExternalSecret", minted, _NS)["spec"]
    assert copy["secretStoreRef"] == {
        "kind": "SecretStore",
        "name": "factory-dependabot-sync",
    }
    assert copy["target"]["name"] == minted
    assert copy["data"] == [
        {"secretKey": "token", "remoteRef": {"key": minted, "property": "token"}}
    ]
    assert "dataFrom" not in copy

    minutes = {"5m": 5, "20m": 20}
    worst = minutes[mint["refreshInterval"]] + minutes[copy["refreshInterval"]]
    assert worst < 60

    # Only the ESO controller can look up GitHub and reach it, on 443.
    egress = _one(docs, "CiliumNetworkPolicy", "external-secrets-github")
    assert egress["metadata"]["namespace"] == "external-secrets"
    assert egress["spec"] == {
        "endpointSelector": {
            "matchLabels": {
                "app.kubernetes.io/instance": "external-secrets",
                "app.kubernetes.io/name": "external-secrets",
            }
        },
        "egress": [
            {
                "toEndpoints": [
                    {
                        "matchLabels": {
                            "k8s:io.kubernetes.pod.namespace": "kube-system",
                            "k8s:k8s-app": "kube-dns",
                        }
                    }
                ],
                "toPorts": [
                    {
                        "ports": [{"port": "53", "protocol": "ANY"}],
                        "rules": {"dns": [{"matchName": "api.github.com"}]},
                    }
                ],
            },
            {
                "toFQDNs": [{"matchName": "api.github.com"}],
                "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}],
            },
        ],
    }


def test_bootstrap_has_no_database_access():
    """The bootstrap works through the API. Only secret-init reads the database."""
    docs = _render(["v2.intsec.enabled=true"])
    pod = _one(docs, "Job", "factory-itsaplan-bootstrap")["spec"]["template"]["spec"]
    assert "initContainers" not in pod
    assert [c["name"] for c in pod["containers"]] == ["bootstrap"]
    assert "DATABASE_URL" not in str(pod)
    policy = _one(docs, "CiliumNetworkPolicy", "factory-itsaplan-bootstrap")["spec"]
    assert [
        port["port"]
        for rule in policy["egress"]
        for to in rule["toPorts"]
        for port in to["ports"]
    ] == ["6443", "3000"]


def test_coder_tracker_reader_is_opt_in_and_read_only():
    ns = "factory-r-homelab"
    reader = "homelab-codex-reader"
    for enabled in (False, True):
        docs = _render(
            [
                "clusterDomain=example.test",
                "repositories[0].mcpServers[0].name=tracker",
                f"repositories[0].mcpServers[0].secret={reader}",
                "repositories[0].mcpServers[0].tools={get_issue,list_issue_activity}",
            ]
            if enabled
            else []
        )
        scripts = _one(docs, "ConfigMap", "factory-itsaplan-scripts")
        agents = json.loads(scripts["data"]["config.json"])["agents"]
        readers = [a for a in agents if a["username"] == reader]
        assert bool(readers) == enabled
        job = _one(docs, "Job", "factory-itsaplan-revoke-keys")
        command = job["spec"]["template"]["spec"]["containers"][0]["command"]
        assert f"--set=retire_reader={str(not enabled).lower()}" in command
        for kind, name in (
            ("Secret", f"factory-itsaplan-agent-{reader}"),
            ("Secret", reader),
            ("Role", "tracker-reader-bootstrap"),
            ("RoleBinding", "tracker-reader-bootstrap"),
            ("CiliumNetworkPolicy", "tracker-reader"),
        ):
            assert (
                any(d["kind"] == kind and d["metadata"]["name"] == name for d in docs)
                == enabled
            )
        if enabled:
            grant = "tracker-reader-bootstrap"
            role = _one(docs, "Role", grant, ns)
            assert role["rules"] == [
                dict(
                    apiGroups=[""],
                    resources=["secrets"],
                    resourceNames=[reader],
                    verbs=["get", "update"],
                )
            ]
            binding = _one(docs, "RoleBinding", grant, ns)
            assert binding["roleRef"] == dict(
                apiGroup="rbac.authorization.k8s.io", kind="Role", name=grant
            )
            assert binding["subjects"] == [
                dict(
                    kind="ServiceAccount",
                    name="factory-itsaplan-bootstrap",
                    namespace=_NS,
                )
            ]
            assert readers[0]["readOnly"]
            assert (
                not readers[0]["triggerOnAssign"] and not readers[0]["triggerOnMention"]
            )
            policy = _one(docs, "CiliumNetworkPolicy", "tracker-reader")["spec"]
            assert policy["endpointSelector"]["matchLabels"] == {"app": "atenet-egress"}
            (route,) = policy["egress"]
            (endpoint,) = route["toEndpoints"]
            assert endpoint["matchLabels"]["app.kubernetes.io/component"] == "api"
            assert endpoint["matchLabels"]["k8s:io.kubernetes.pod.namespace"] == _NS
            assert route["toPorts"] == [
                {"ports": [{"port": "3000", "protocol": "TCP"}]}
            ]
            secret = _one(docs, "Secret", reader, ns)
            assert (
                secret["metadata"]["labels"]["substrate.ate.dev/injectable"] == "true"
            )


def test_reader_bootstrap_publishes_verified_bearer(bootstrap, monkeypatch):
    reader = "homelab-codex-reader"
    bootstrap.CONFIG["agents"] = [dict(username=reader, name=reader, readOnly=True)]
    api = ReviewerBootstrapAPI()
    monkeypatch.setattr(bootstrap, "request", api.request)
    original = bootstrap.k8s
    writes = []

    def k8s(method, name, *args, namespace=None):
        if namespace is None:
            return original(method, name, *args)
        assert (namespace, name) == ("factory-r-homelab", reader)
        assert api.effective_reads[-1] == reader
        if method == "GET":
            return {}
        assert method == "PUT"
        writes.append(args[0]["data"])

    monkeypatch.setattr(bootstrap, "k8s", k8s)
    bootstrap.ensure_agents(api, 1, 3)
    assert writes == [
        {"token": base64.b64encode(f"Bearer test-key-{reader}".encode()).decode()}
    ]
