"""Pin the campaign chart: every workload off, one identity for each role."""

import os
from pathlib import Path
import subprocess

import pytest
import yaml

from grimoire.jobs_main import COMMANDS

CHART = Path(__file__).resolve().parent
REPO = CHART.parents[3]
DIGEST = "sha256:" + "0" * 64
API = "grimoire-campaign"
PULL_ITEM = "ghcr-imagepull-secret"
VAULT = "k8s-homelab"
WORKERS = {
    "grimoire-embed-play",
    "grimoire-redact-transcripts",
    "grimoire-load-chunks",
    "grimoire-extract-facts",
    "grimoire-extract-entities",
    "grimoire-verify-entities",
    "grimoire-backfill-hierarchy",
}


def peer(labels, port):
    return frozenset(labels.items()), port


EDGE_LABELS = {
    "k8s:io.kubernetes.pod.namespace": "edge",
    "gateway.envoyproxy.io/owning-gateway-name": "edge",
    "gateway.envoyproxy.io/owning-gateway-namespace": "edge",
}
EDGE = peer(EDGE_LABELS, "8080")
EDGE_HTTPS = peer(EDGE_LABELS, "10443")
DATABASE = peer(
    {"k8s:io.kubernetes.pod.namespace": "grimoire", "cnpg.io/cluster": "grimoire"},
    "5432",
)
GARAGE = peer(
    {"k8s:io.kubernetes.pod.namespace": "garage", "app.kubernetes.io/name": "garage"},
    "3900",
)
ITSAPLAN = peer(
    {
        "k8s:io.kubernetes.pod.namespace": "factory",
        "app.kubernetes.io/name": "factory-itsaplan",
        "app.kubernetes.io/instance": "factory",
        "app.kubernetes.io/component": "api",
    },
    "3000",
)
# The issuer's host. CoreDNS rewrites it to edge-proxy; the API reaches it
# through the edge Gateway's internal HTTPS listener and has no direct path to
# the Authentik pods or the internet.
ISSUER_HOST = "factory-auth.jomcgi.dev"
# The switches the Application sets (HOME-1841). Each worker that calls the
# embedder or a model stays suspended, and so does fact extraction.
RESUMED = {"grimoire-redact-transcripts"}


def helm(*values):
    command = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "grimoire-campaign",
        str(CHART),
        "--namespace",
        "grimoire",
        "--set",
        f"image.digest={DIGEST}",
    ]
    for value in values:
        command += ["--set", value]
    return subprocess.run(command, capture_output=True, text=True, timeout=120)


def render(*values):
    result = helm(*values)
    assert result.returncode == 0, result.stderr
    return [doc for doc in yaml.safe_load_all(result.stdout) if doc]


def by_kind(docs, kind):
    return {doc["metadata"]["name"]: doc for doc in docs if doc["kind"] == kind}


def kinds(docs):
    return sorted((doc["kind"], doc["metadata"]["name"]) for doc in docs)


def peers(rules, selectors):
    reached = set()
    for rule in rules:
        assert set(rule) == {selectors, "toPorts"}, rule
        ports = [port for entry in rule["toPorts"] for port in entry["ports"]]
        assert len(ports) == 1, rule
        assert ports[0]["protocol"] == "TCP", rule
        reached |= {
            peer(selector["matchLabels"], ports[0]["port"])
            for selector in rule[selectors]
        }
    return reached


def test_the_default_render_starts_no_pod_and_routes_nothing():
    docs = render()
    assert kinds(docs) == sorted(
        [("Deployment", API), ("Service", API), ("CiliumNetworkPolicy", API)]
        + [("CronJob", name) for name in WORKERS]
        + [("CiliumNetworkPolicy", name) for name in WORKERS]
        + [("OnePasswordItem", PULL_ITEM)]
    )
    assert by_kind(docs, "Deployment")[API]["spec"]["replicas"] == 0
    for name, cronjob in by_kind(docs, "CronJob").items():
        assert cronjob["spec"]["suspend"] is True, name
    # No other secret item, no ServiceAccount and no route of its own.
    assert not {"Secret", "ServiceAccount", "HTTPRoute"} & {doc["kind"] for doc in docs}


def test_the_deployed_application_turns_on_the_api_the_lane_and_retention():
    application = yaml.safe_load(
        (REPO / "projects/grimoire/campaign/deploy/application.yaml").read_text()
    )
    source = application["spec"]["source"]
    assert source["chart"] == "grimoire-campaign"
    assert source["helm"] == {
        "releaseName": "grimoire-campaign",
        "valuesObject": {
            "api": {"replicas": 1},
            "workers": {"resume": sorted(RESUMED)},
            "browser": {"origin": "https://grimoire.jomcgi.dev"},
            # Joe's decision (HOME-1859): operators file feedback as HOME
            # issues in itsaplan.
            "grimoire": {"feedbackFiling": {"enabled": True}},
        },
    }
    assert application["spec"]["destination"]["namespace"] == "grimoire"
    # The grimoire Application owns the namespace object.
    policy = application["spec"]["syncPolicy"]
    assert "managedNamespaceMetadata" not in policy
    assert "CreateNamespace=true" not in policy["syncOptions"]
    # The chart's own defaults stay off.
    values = yaml.safe_load((CHART / "values.yaml").read_text())
    assert values["api"]["replicas"] == 0
    assert values["workers"]["suspend"] is True
    assert values["workers"]["resume"] == []
    assert values["browser"]["origin"] == ""
    docs = render(
        "api.replicas=1",
        "browser.origin=https://grimoire.jomcgi.dev",
        *(f"workers.resume[{i}]={name}" for i, name in enumerate(sorted(RESUMED))),
    )
    assert by_kind(docs, "Deployment")[API]["spec"]["replicas"] == 1
    assert {
        name
        for name, job in by_kind(docs, "CronJob").items()
        if not job["spec"]["suspend"]
    } == RESUMED
    (container,) = by_kind(docs, "Deployment")[API]["spec"]["template"]["spec"][
        "containers"
    ]
    env = {item["name"]: item.get("value") for item in container["env"]}
    # Joe's decision (HOME-1841): chat and fact extraction stay off.
    assert env["GRIMOIRE_CHAT_ENABLED"] == "false"
    assert env["GRIMOIRE_FACT_EXTRACTION_ENABLED"] == "false"


def test_the_switches_turn_the_workloads_on():
    docs = render("api.replicas=2", "workers.suspend=false")
    assert by_kind(docs, "Deployment")[API]["spec"]["replicas"] == 2
    assert {
        cronjob["spec"]["suspend"] for cronjob in by_kind(docs, "CronJob").values()
    } == {False}


def test_resume_names_only_worker_cronjobs():
    for name in (API, "grimoire-unknown"):
        result = helm(f"workers.resume[0]={name}")
        assert result.returncode != 0
        assert "not a worker CronJob" in result.stderr


def test_suspend_must_be_a_boolean():
    result = helm("workers.suspend=yes")
    assert result.returncode != 0
    assert "workers.suspend must be a boolean" in result.stderr


def test_the_feature_switches_are_off():
    (container,) = by_kind(render(), "Deployment")[API]["spec"]["template"]["spec"][
        "containers"
    ]
    env = {item["name"]: item.get("value") for item in container["env"]}
    for name in (
        "GRIMOIRE_CHAT_ENABLED",
        "GRIMOIRE_FACT_EXTRACTION_ENABLED",
        "GRIMOIRE_TRANSCRIPT_ENABLED",
        "GRIMOIRE_INVITATION_ENROLLMENT_ENABLED",
        "GRIMOIRE_CREATION_RESTRICTION_ENABLED",
        "GRIMOIRE_FEEDBACK_FILING_ENABLED",
        "PLATFORM_AUTH_ENFORCEMENT_ENABLED",
    ):
        assert env[name] == "false", name
    # Off, the API has no itsaplan setting, key or volume.
    assert not {name for name in env if name.startswith("ITSAPLAN_")}
    assert "itsaplan" not in {m["name"] for m in container["volumeMounts"]}
    # The factory Authentik issues Grimoire tokens (HOME-1841).
    assert env["GRIMOIRE_AUTH_ISSUER"] == (
        f"https://{ISSUER_HOST}/application/o/grimoire/"
    )
    assert env["GRIMOIRE_AUTH_JWKS_URL"] == (
        f"https://{ISSUER_HOST}/application/o/grimoire/jwks/"
    )
    assert env["GRIMOIRE_AUTH_ORIGIN"] == f"https://{ISSUER_HOST}"


def test_the_api_runs_as_grimoire_api_with_its_login():
    deployment = by_kind(render(), "Deployment")[API]
    pod = deployment["spec"]["template"]["spec"]
    assert pod["serviceAccountName"] == "grimoire-api"
    assert pod["automountServiceAccountToken"] is False
    (container,) = pod["containers"]
    assert container["image"] == (
        f"ghcr.io/jomcgi/homelab/projects/grimoire/campaign@{DIGEST}"
    )
    assert "args" not in container and "command" not in container
    env = {item["name"]: item for item in container["env"]}
    assert env["DATABASE_PASSWORD"]["valueFrom"]["secretKeyRef"] == {
        "name": "grimoire-api-login",
        "key": "password",
    }
    assert env["DATABASE_URL"]["value"].startswith("postgresql+psycopg://grimoire_api:")
    names = list(env)
    assert names.index("DATABASE_PASSWORD") < names.index("DATABASE_URL")
    # The corpus explorer reads as the SELECT-only login.
    assert env["CORPUS_DATABASE_PASSWORD"]["valueFrom"]["secretKeyRef"] == {
        "name": "grimoire-corpus-login",
        "key": "password",
    }
    assert env["CORPUS_DATABASE_URL"]["value"].startswith(
        "postgresql+psycopg://grimoire_corpus:"
    )
    assert names.index("CORPUS_DATABASE_PASSWORD") < names.index("CORPUS_DATABASE_URL")
    assert container["envFrom"] == [
        {"secretRef": {"name": "grimoire-campaign-s3"}},
        {"prefix": "DERIVATIVES_", "secretRef": {"name": "grimoire-derivatives-s3"}},
    ]
    rendered = yaml.safe_dump(deployment)
    for name in ("grimoire-worker-login", "grimoire-worker-s3", "grimoire-api-s3"):
        assert name not in rendered


def storage():
    return [
        doc
        for doc in yaml.safe_load_all(
            (REPO / "projects/grimoire/data/resources/storage.yaml").read_text()
        )
        if doc
    ]


def test_the_api_key_writes_the_handout_bucket():
    deployment = by_kind(render(), "Deployment")[API]
    (container,) = deployment["spec"]["template"]["spec"]["containers"]
    env = {item["name"]: item.get("value") for item in container["env"]}
    # handouts.handout_bucket() reads GRIMOIRE_S3_BUCKET, and the upload route
    # writes there with the AWS_* keys of the imported Secret.
    bucket = env["GRIMOIRE_S3_BUCKET"]
    (source, _) = container["envFrom"]
    name = source["secretRef"]["name"]
    assert "prefix" not in source
    docs = storage()
    claims = [
        doc["data"]
        for doc in docs
        if doc["kind"] == "ConfigMap" and doc["data"]["secretName"] == name
    ]
    assert claims == [
        {
            "namespace": "grimoire",
            "secretName": name,
            "bucket": bucket,
            "access": "readwrite",
        }
    ]
    # The grimoire Application creates the placeholder, and garage-init may
    # fill it.
    assert by_kind(docs, "Secret")[name]["metadata"]["namespace"] == "grimoire"
    (role,) = [doc for doc in docs if doc["kind"] == "Role"]
    assert name in role["rules"][0]["resourceNames"]
    # The workers keep their own key.
    for cronjob in by_kind(render(), "CronJob").values():
        assert name not in yaml.safe_dump(cronjob)


def test_the_chart_owns_the_pull_secret_its_pods_name():
    docs = render()
    pods = [by_kind(docs, "Deployment")[API]["spec"]["template"]["spec"]] + [
        cronjob["spec"]["jobTemplate"]["spec"]["template"]["spec"]
        for cronjob in by_kind(docs, "CronJob").values()
    ]
    for pod in pods:
        assert pod["imagePullSecrets"] == [{"name": PULL_ITEM}]
    item = by_kind(docs, "OnePasswordItem")[PULL_ITEM]
    path = f"vaults/{VAULT}/items/ghcr-read-permissions"
    assert item["metadata"]["namespace"] == "grimoire"
    assert item["type"] == "kubernetes.io/dockerconfigjson"
    assert item["spec"] == {"itemPath": path}
    admission = next(
        doc
        for doc in yaml.safe_load_all(
            (
                REPO / "projects/home-cluster/platform/onepassword/admission.yaml"
            ).read_text()
        )
        if doc["kind"] == "ConfigMap"
    )
    assert path in admission["data"]["grimoire"].split()
    # corpus_chart_test checks that the corpus chart renders no such item.


@pytest.mark.parametrize("name", sorted(WORKERS))
def test_each_worker_runs_one_job_as_grimoire_worker(name):
    cronjob = by_kind(render(), "CronJob")[name]
    pod = cronjob["spec"]["jobTemplate"]["spec"]["template"]["spec"]
    assert pod["serviceAccountName"] == "grimoire-worker"
    assert pod["automountServiceAccountToken"] is False
    (container,) = pod["containers"]
    assert container["image"] == (
        f"ghcr.io/jomcgi/homelab/projects/grimoire/campaign@{DIGEST}"
    )
    # serve.py hands "jobs <command>" to grimoire.jobs_main.
    assert container["args"][:2] == ["jobs", name]
    assert name in COMMANDS
    env = {item["name"]: item for item in container["env"]}
    assert env["DATABASE_PASSWORD"]["valueFrom"]["secretKeyRef"] == {
        "name": "grimoire-worker-login",
        "key": "password",
    }
    assert env["DATABASE_URL"]["value"].startswith(
        "postgresql+psycopg://grimoire_worker:"
    )
    assert container["envFrom"] == [{"secretRef": {"name": "grimoire-worker-s3"}}]
    # No model credential, inference or embedding endpoint (HOME-1836).
    assert not {"EMBEDDING_URL", "OPENROUTER_API_KEY"} & set(env)
    assert not [key for key in env if key.endswith("_API_KEY")]
    rendered = yaml.safe_dump(cronjob)
    for secret in ("grimoire-api-login", "grimoire-api-s3"):
        assert secret not in rendered


def test_fact_extraction_claims_nothing():
    cronjob = by_kind(render(), "CronJob")["grimoire-extract-facts"]
    (container,) = cronjob["spec"]["jobTemplate"]["spec"]["template"]["spec"][
        "containers"
    ]
    env = {item["name"]: item.get("value") for item in container["env"]}
    assert env["GRIMOIRE_FACT_LIMIT"] == "0"


def test_the_verifier_only_reports():
    cronjob = by_kind(render(), "CronJob")["grimoire-verify-entities"]
    (container,) = cronjob["spec"]["jobTemplate"]["spec"]["template"]["spec"][
        "containers"
    ]
    assert container["args"] == ["jobs", "grimoire-verify-entities", "--dry-run"]


def test_the_api_trusts_the_internal_auth_ca_bundle():
    docs = render()
    pod = by_kind(docs, "Deployment")[API]["spec"]["template"]["spec"]
    (container,) = pod["containers"]
    env = {item["name"]: item.get("value") for item in container["env"]}
    assert env["SSL_CERT_FILE"] == "/run/factory-auth-ca/ca.crt"
    (volume,) = [v for v in pod["volumes"] if v["name"] == "factory-auth-ca"]
    assert volume == {
        "name": "factory-auth-ca",
        "projected": {
            "sources": [
                {
                    "clusterTrustBundle": {
                        "name": "factory-auth-internal",
                        "path": "ca.crt",
                    }
                }
            ]
        },
    }
    (mount,) = [m for m in container["volumeMounts"] if m["name"] == "factory-auth-ca"]
    assert mount == {
        "name": "factory-auth-ca",
        "mountPath": "/run/factory-auth-ca",
        "readOnly": True,
    }
    # Workers do not contact factory-auth and do not mount its CA.
    for name in WORKERS:
        cronjob = by_kind(docs, "CronJob")[name]
        assert "factory-auth-internal" not in yaml.safe_dump(cronjob)
        assert "SSL_CERT_FILE" not in yaml.safe_dump(cronjob)


def test_the_api_policy_admits_the_edge_and_reaches_only_its_peers():
    docs = render()
    policy = by_kind(docs, "CiliumNetworkPolicy")[API]["spec"]
    assert policy["endpointSelector"] == {
        "matchLabels": {"app.kubernetes.io/name": API}
    }
    assert policy["enableDefaultDeny"] == {"ingress": True, "egress": True}
    assert peers(policy["ingress"], "fromEndpoints") == {EDGE}
    assert peers(policy["egress"], "toEndpoints") == {DATABASE, GARAGE, EDGE_HTTPS}


def test_feedback_filing_adds_the_itsaplan_api_and_its_key_only():
    # HOME-1859: the scoped agent key, mounted and read on each call, and one
    # more peer: the itsaplan api on 3000.
    docs = render("grimoire.feedbackFiling.enabled=true")
    pod = by_kind(docs, "Deployment")[API]["spec"]["template"]["spec"]
    (container,) = pod["containers"]
    env = {item["name"]: item for item in container["env"]}
    assert env["GRIMOIRE_FEEDBACK_FILING_ENABLED"]["value"] == "true"
    assert env["ITSAPLAN_URL"]["value"] == (
        "http://factory-itsaplan-api.factory.svc:3000"
    )
    assert env["ITSAPLAN_WEB_URL"]["value"] == "https://factory-plan.jomcgi.dev/factory"
    assert env["GRIMOIRE_FEEDBACK_PROJECT"]["value"] == "HOME"
    assert env["ITSAPLAN_KEY_FILE"]["value"] == "/var/run/secrets/itsaplan/apiKey"
    assert "ITSAPLAN_KEY" not in env
    (volume,) = [v for v in pod["volumes"] if v["name"] == "itsaplan"]
    assert volume["secret"] == {
        "secretName": "grimoire-feedback-itsaplan",
        "optional": True,
        "items": [{"key": "apiKey", "path": "apiKey"}],
    }
    (mount,) = [m for m in container["volumeMounts"] if m["name"] == "itsaplan"]
    assert mount == {
        "name": "itsaplan",
        "mountPath": "/var/run/secrets/itsaplan",
        "readOnly": True,
    }
    policy = by_kind(docs, "CiliumNetworkPolicy")[API]["spec"]
    assert peers(policy["egress"], "toEndpoints") == {
        DATABASE,
        GARAGE,
        EDGE_HTTPS,
        ITSAPLAN,
    }
    # The workers never reach itsaplan.
    for name in WORKERS:
        worker = by_kind(docs, "CiliumNetworkPolicy")[name]["spec"]
        assert peers(worker["egress"], "toEndpoints") == {DATABASE, GARAGE}


@pytest.mark.parametrize("name", sorted(WORKERS))
def test_each_worker_policy_admits_nothing_and_reaches_only_storage(name):
    policy = by_kind(render(), "CiliumNetworkPolicy")[name]["spec"]
    assert policy["endpointSelector"] == {
        "matchLabels": {"app.kubernetes.io/name": name}
    }
    assert policy["enableDefaultDeny"] == {"ingress": True, "egress": True}
    assert "ingress" not in policy
    assert peers(policy["egress"], "toEndpoints") == {DATABASE, GARAGE}


def test_no_policy_widens_to_the_world():
    for name, policy in by_kind(render(), "CiliumNetworkPolicy").items():
        assert "annotations" not in policy["metadata"], name
        text = yaml.safe_dump(policy["spec"])
        for word in ("world", "toCIDR", "toEntities", "toFQDNs", "0.0.0.0"):
            assert word not in text, name


def test_the_service_account_policies_exist_and_separate_the_roles():
    shared = by_kind(
        [
            doc
            for doc in yaml.safe_load_all(
                (REPO / "projects/grimoire/data/resources/policy.yaml").read_text()
            )
            if doc
        ],
        "CiliumNetworkPolicy",
    )
    for account in ("grimoire-api", "grimoire-worker"):
        assert shared[account]["spec"]["endpointSelector"] == {
            "matchLabels": {"io.cilium.k8s.policy.serviceaccount": account}
        }
    pod = by_kind(render(), "Deployment")[API]["spec"]["template"]
    assert shared["grimoire-api-embeddings"]["spec"]["endpointSelector"] == {
        "matchLabels": {
            "io.cilium.k8s.policy.serviceaccount": pod["spec"]["serviceAccountName"],
            "app.kubernetes.io/name": pod["metadata"]["labels"][
                "app.kubernetes.io/name"
            ],
        }
    }
    accounts = [
        doc["metadata"]["name"]
        for doc in yaml.safe_load_all(
            (REPO / "projects/grimoire/data/resources/runtime.yaml").read_text()
        )
        if doc and doc["kind"] == "ServiceAccount"
    ]
    assert {"grimoire-api", "grimoire-worker"} <= set(accounts)


@pytest.mark.parametrize("digest", ["", "latest", "sha256:abc"])
def test_a_render_needs_a_built_digest(digest):
    result = helm(f"image.digest={digest}")
    assert result.returncode != 0
    assert "image.digest" in result.stderr
