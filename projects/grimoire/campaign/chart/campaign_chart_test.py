"""Pin the campaign chart: every workload off, one identity for each role."""

import math
import os
import re
import subprocess
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

import pytest
import yaml

from grimoire import inference
from grimoire.jobs_main import COMMANDS

CHART = Path(__file__).resolve().parent
REPO = CHART.parents[3]
APPLICATION = REPO / "projects/grimoire/campaign/deploy/application.yaml"
DIGEST = "sha256:" + "0" * 64
API = "grimoire-campaign"
PULL_ITEM = "ghcr-imagepull-secret"
VAULT = "k8s-homelab"
# An operator starts these workers. A CronJob needs a schedule all the same.
BY_HAND = "0 0 1 1 *"
# The schedule of each worker and the seconds after which its run is stopped.
SCHEDULES = {
    "grimoire-embed-play": ("*/5 * * * *", 1800),
    "grimoire-extract-facts": ("*/10 * * * *", 540),
    "grimoire-load-chunks": ("0 2 * * *", 1800),
    "grimoire-redact-transcripts": ("32 3 * * *", 600),
    "grimoire-extract-entities": (BY_HAND, 1500),
    "grimoire-verify-entities": (BY_HAND, 1500),
    "grimoire-backfill-hierarchy": (BY_HAND, 1800),
}
WORKERS = set(SCHEDULES)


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
# The names of the other peers are cluster names, which the baseline allows.
ISSUER_LOOKUP = {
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
            "rules": {"dns": [{"matchName": ISSUER_HOST}]},
        }
    ],
}
# The switches the Application sets (HOME-1841). Each worker that calls the
# embedder or a model stays suspended, and so does fact extraction.
RESUMED = {"grimoire-redact-transcripts"}


def helm(*values, application=None):
    command = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "grimoire-campaign",
        str(CHART),
        "--namespace",
        "grimoire",
        "--values",
        "-",
        "--set",
        f"image.digest={DIGEST}",
    ]
    for value in values:
        command += ["--set", value]
    return subprocess.run(
        command,
        input=yaml.safe_dump(application or {}),
        capture_output=True,
        text=True,
        timeout=120,
    )


def render(*values, application=None):
    result = helm(*values, application=application)
    assert result.returncode == 0, result.stderr
    return [doc for doc in yaml.safe_load_all(result.stdout) if doc]


def deployed():
    """The chart with the values that the Application sets."""
    source = yaml.safe_load(APPLICATION.read_text())["spec"]["source"]
    return render(application=source["helm"]["valuesObject"])


def by_kind(docs, kind):
    return {doc["metadata"]["name"]: doc for doc in docs if doc["kind"] == kind}


def kinds(docs):
    return sorted((doc["kind"], doc["metadata"]["name"]) for doc in docs)


def pods(docs):
    """The pod spec of each workload, by name."""
    found = {API: by_kind(docs, "Deployment")[API]["spec"]["template"]["spec"]}
    for name, job in by_kind(docs, "CronJob").items():
        found[name] = job["spec"]["jobTemplate"]["spec"]["template"]["spec"]
    for name, pod in found.items():
        # The tests look at one container.
        assert "initContainers" not in pod and len(pod["containers"]) == 1, name
    return found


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
    application = yaml.safe_load(APPLICATION.read_text())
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
    docs = deployed()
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
    assert env["GRIMOIRE_AUTH_AUDIENCE"] == "grimoire-friends"


def test_account_logins_need_the_audience_of_the_friends_client():
    (container,) = pods(render("platformAuth.enforcementEnabled=true"))[API][
        "containers"
    ]
    env = {item["name"]: item.get("value") for item in container["env"]}
    assert env["PLATFORM_AUTH_LOGIN_AUDIENCE"] == "grimoire-friends"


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


def data_resources(name):
    path = REPO / "projects/grimoire/data/resources" / name
    return [doc for doc in yaml.safe_load_all(path.read_text()) if doc]


def test_every_database_connection_uses_tls():
    for name, pod in pods(deployed()).items():
        (container,) = pod["containers"]
        values = [str(item.get("value")) for item in container["env"]]
        urls = [value for value in values if value.startswith("postgres")]
        assert urls, name
        for url in urls:
            mode = parse_qs(urlsplit(url).query).get("sslmode")
            assert mode in (["require"], ["verify-ca"], ["verify-full"]), (name, url)


def test_every_scratch_folder_has_a_limit():
    for name, pod in pods(deployed()).items():
        limits = [
            volume["emptyDir"].get("sizeLimit")
            for volume in pod["volumes"]
            if "emptyDir" in volume
        ]
        # The kubelet applies no limit for an empty value or for 0.
        assert limits and not {None, "", 0, "0"} & set(limits), (name, limits)


def test_a_rollout_waits_for_the_new_api():
    # Without a strategy, the old pod stops when the new one is ready.
    assert "strategy" not in by_kind(deployed(), "Deployment")[API]["spec"]
    (container,) = pods(deployed())[API]["containers"]
    assert container["ports"] == [{"name": "http", "containerPort": 8080}]
    for probe in ("readinessProbe", "livenessProbe"):
        check = container[probe].get("tcpSocket") or container[probe].get("httpGet")
        assert check and check["port"] == "http", probe


def amount(quantity):
    number, unit = re.fullmatch(r"([\d.]+)([A-Za-z]*)", str(quantity)).groups()
    return float(number) * {"": 1, "m": 0.001, "Mi": 2**20, "Gi": 2**30}[unit]


@pytest.mark.parametrize(
    "resource", ["limits.memory", "requests.memory", "requests.cpu"]
)
def test_a_rollout_fits_the_quota(resource):
    """The new API pod starts beside the old one, and waits without room for it.

    So the quota has room for both, the database and the scheduled workers. The
    setup jobs and the corpus API are not in the sum.
    """
    docs = deployed()
    replicas = by_kind(docs, "Deployment")[API]["spec"]["replicas"]
    (database,) = [
        doc["spec"]
        for doc in data_resources("database.yaml")
        if doc["kind"] == "Cluster"
    ]
    (quota,) = [
        doc["spec"]["hard"]
        for doc in data_resources("namespace-policy.yaml")
        if doc["kind"] == "ResourceQuota"
    ]
    kind, name = resource.split(".")
    used = {
        "database": database["instances"] * amount(database["resources"][kind][name])
    }
    for workload, pod in pods(docs).items():
        # Kubernetes starts a quarter of the replicas more, rounded up.
        count = replicas + math.ceil(replicas / 4) if workload == API else 1
        if SCHEDULES.get(workload, [""])[0] != BY_HAND:
            (container,) = pod["containers"]
            used[workload] = count * amount(container["resources"][kind][name])
    assert sum(used.values()) <= amount(quota[resource]), used


def test_a_worker_has_one_run_at_a_time():
    for name, job in by_kind(deployed(), "CronJob").items():
        limit = job["spec"]["jobTemplate"]["spec"]["activeDeadlineSeconds"]
        assert (job["spec"]["schedule"], limit) == SCHEDULES[name], name
        # The play embedder can need longer than its five minutes.
        assert job["spec"]["concurrencyPolicy"] == "Forbid", name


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
    docs = data_resources("storage.yaml")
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
    for name, pod in pods(docs).items():
        assert pod["imagePullSecrets"] == [{"name": PULL_ITEM}], name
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
    # serve.py hands "jobs <command>" to grimoire.jobs_main. Only the verifier knows
    # --dry-run, and it does not start without it.
    dry_run = ["--dry-run"] if name == "grimoire-verify-entities" else []
    assert container["args"] == ["jobs", name, *dry_run]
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


@pytest.mark.parametrize("name", ["grimoire-embed-play", "grimoire-load-chunks"])
def test_a_slow_text_does_not_use_up_the_time_of_a_job(name):
    """The client halves a request until the slow text is alone. Each try can time out."""
    tries = 1 + math.ceil(math.log2(inference.EMBED_MAX_TEXTS))
    job = by_kind(render(), "CronJob")[name]["spec"]["jobTemplate"]["spec"]
    slowest = tries * inference.EmbeddingClient().read_timeout
    assert slowest < job["activeDeadlineSeconds"]


def test_fact_extraction_claims_nothing():
    cronjob = by_kind(render(), "CronJob")["grimoire-extract-facts"]
    (container,) = cronjob["spec"]["jobTemplate"]["spec"]["template"]["spec"][
        "containers"
    ]
    env = {item["name"]: item.get("value") for item in container["env"]}
    assert env["GRIMOIRE_FACT_LIMIT"] == "0"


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


def api_peers(docs):
    """The egress peers of the API. Its lookup rule holds the issuer's host only."""
    egress = by_kind(docs, "CiliumNetworkPolicy")[API]["spec"]["egress"]
    assert egress.count(ISSUER_LOOKUP) == 1
    others = [rule for rule in egress if rule != ISSUER_LOOKUP]
    return peers(others, "toEndpoints")


def test_the_api_policy_admits_the_edge_and_reaches_only_its_peers():
    docs = render()
    policy = by_kind(docs, "CiliumNetworkPolicy")[API]["spec"]
    assert policy["endpointSelector"] == {
        "matchLabels": {"app.kubernetes.io/name": API}
    }
    assert policy["enableDefaultDeny"] == {"ingress": True, "egress": True}
    assert peers(policy["ingress"], "fromEndpoints") == {EDGE}
    assert api_peers(docs) == {DATABASE, GARAGE, EDGE_HTTPS}


def test_the_deployed_api_reaches_only_its_peers():
    assert api_peers(deployed()) == {DATABASE, GARAGE, EDGE_HTTPS, ITSAPLAN}


@pytest.mark.parametrize("url", ["", "factory-auth.jomcgi.dev/jwks/"])
def test_the_url_of_the_signing_keys_needs_a_host(url):
    # An empty name is not valid in a policy, so the sync would fail.
    result = helm(f"auth.jwksUri={url}")
    assert result.returncode != 0
    assert "auth.jwksUri needs a host" in result.stderr


def test_the_api_looks_up_the_host_of_the_signing_keys():
    docs = render("auth.jwksUri=https://keys.example.test:8443/jwks/")
    policy = by_kind(docs, "CiliumNetworkPolicy")[API]["spec"]
    (rule,) = [rule for rule in policy["egress"] if "rules" in rule["toPorts"][0]]
    names = rule["toPorts"][0]["rules"]["dns"]
    assert names == [{"matchName": "keys.example.test"}]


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
    assert api_peers(docs) == {DATABASE, GARAGE, EDGE_HTTPS, ITSAPLAN}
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
        for word in ("world", "toCIDR", "toEntities", "toFQDNs", "0.0.0.0", "Pattern"):
            assert word not in text, name


def test_the_service_account_policies_exist_and_separate_the_roles():
    shared = by_kind(data_resources("policy.yaml"), "CiliumNetworkPolicy")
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
    accounts = by_kind(data_resources("runtime.yaml"), "ServiceAccount")
    assert {"grimoire-api", "grimoire-worker"} <= set(accounts)


@pytest.mark.parametrize("digest", ["", "latest", "sha256:abc"])
def test_a_render_needs_a_built_digest(digest):
    result = helm(f"image.digest={digest}")
    assert result.returncode != 0
    assert "image.digest" in result.stderr
