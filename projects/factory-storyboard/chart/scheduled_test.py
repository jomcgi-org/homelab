import os
from pathlib import Path
import subprocess

import yaml

WORKLOADS = {"Pod", "Deployment", "StatefulSet", "DaemonSet", "Job", "CronJob"}


STATE_KEY = {
    "prefix": "STATE_",
    "secretRef": {"name": "factory-storyboard-storyboard-state-s3"},
}
T3_USAGE_KEY = {
    "prefix": "T3_USAGE_",
    "secretRef": {"name": "factory-storyboard-storyboard-t3-usage-s3"},
}
EXPERIMENTS_KEY = {
    "prefix": "EXPERIMENTS_",
    "secretRef": {"name": "factory-storyboard-factory-experiments-s3"},
}


def buckets(docs):
    return sorted(claim["bucket"] for claim in claims(docs))


def render(*options):
    manifests = subprocess.check_output(
        [
            os.getenv("HELM_BIN", "helm"),
            "template",
            "factory-storyboard",
            str(Path(__file__).parent),
            "-n",
            "factory",
            "--set",
            "image.digest=sha256:" + "0" * 64,
            *options,
        ]
    )
    return [d for d in yaml.safe_load_all(manifests) if d]


def claims(docs):
    label = "factory.jomcgi.dev/garage-claim"
    return [
        d["data"]
        for d in docs
        if d["kind"] == "ConfigMap" and label in d["metadata"].get("labels", {})
    ]


def container_of(docs):
    (job,) = [d for d in docs if d["kind"] == "CronJob"]
    (container,) = job["spec"]["jobTemplate"]["spec"]["template"]["spec"]["containers"]
    return container


def outside(docs):
    """Return each egress rule of the publisher that leaves the cluster."""
    (policy,) = [
        d["spec"]
        for d in docs
        if d["kind"] == "CiliumNetworkPolicy"
        and d["metadata"]["name"] == "factory-storyboard"
    ]
    return [rule for rule in policy["egress"] if "toEndpoints" not in rule]


def test_scheduled_writer():
    docs = render()
    assert sorted(
        d["kind"]
        for d in docs
        if d
        and d["metadata"].get("namespace") == "factory"
        and d["kind"] in {"ResourceQuota", "LimitRange"}
    ) == ["LimitRange", "ResourceQuota"]
    jobs = [d for d in docs if d["kind"] == "CronJob"]
    assert len(jobs) == 1
    job = jobs[0]["spec"]
    assert job["schedule"] == "17 5 * * *"
    assert job["concurrencyPolicy"] == "Forbid"
    # A run that hangs must not hold back the next ones for an hour.
    assert job["jobTemplate"]["spec"]["activeDeadlineSeconds"] == 900
    pod = job["jobTemplate"]["spec"]["template"]["spec"]
    assert pod["serviceAccountName"] == "factory-storyboard"
    assert pod["automountServiceAccountToken"] is False
    assert any(
        d["kind"] == "ServiceAccount"
        and d["metadata"]["name"] == pod["serviceAccountName"]
        for d in docs
    )
    refs = [
        v["valueFrom"]["secretKeyRef"]
        for v in pod["containers"][0]["env"]
        if "valueFrom" in v
    ]
    assert {ref["name"] for ref in refs} == {
        "factory-storyboard-factory-public-s3",
        "factory-itsaplan-agent-factory-storyboard",
        "factory-storyboard-db",
    }
    assert sorted(claims(docs), key=lambda claim: claim["secretName"]) == [
        {
            "access": access,
            "bucket": bucket,
            "namespace": "factory",
            "secretName": f"factory-storyboard-{name}-s3",
        }
        for name, bucket, access in (
            ("factory-experiments", "factory-experiments", "readwrite"),
            ("factory-public", "factory-public", "readwrite"),
            ("storyboard-state", "storyboard-state", "readwrite"),
            # The ingest pod only writes the T3 usage, and the publisher only
            # reads it.
            ("storyboard-t3-usage-ingest", "storyboard-t3-usage", "write"),
            ("storyboard-t3-usage", "storyboard-t3-usage", "read"),
        )
    ]
    # The root filesystem stays read-only; the secret scan writes to /tmp.
    (container,) = pod["containers"]
    assert container["securityContext"]["readOnlyRootFilesystem"] is True
    assert container["volumeMounts"] == [
        {"name": "tmp", "mountPath": "/tmp"},
        {
            "name": "artifacts",
            "mountPath": "/var/run/factory-artifacts",
            "readOnly": True,
        },
    ]
    token = {
        "audience": "factory-artifacts",
        "expirationSeconds": 1800,
        "path": "token",
    }
    assert pod["volumes"] == [
        {"name": "tmp", "emptyDir": {"sizeLimit": "256Mi"}},
        {
            "name": "artifacts",
            "projected": {"sources": [{"serviceAccountToken": token}]},
        },
    ]


def test_itsaplan_key_comes_from_the_bootstrap_secret():
    # The factory chart's itsaplan bootstrap creates the read-only agent
    # factory-storyboard and writes its key to this Secret under apiKey
    # (projects/factory/chart/files/itsaplan/bootstrap.py).
    docs = render()
    (job,) = [d for d in docs if d["kind"] == "CronJob"]
    pod = job["spec"]["jobTemplate"]["spec"]["template"]["spec"]
    env = {v["name"]: v for v in pod["containers"][0]["env"]}
    assert set(env) == {
        "AWS_ACCESS_KEY_ID",
        "AWS_ENDPOINT_URL",
        "AWS_REGION",
        "AWS_SECRET_ACCESS_KEY",
        "BUCKET",
        "DATABASE_URL",
        "EXPERIMENTS_API_URL",
        "GITHUB_AUTHORS",
        "GITHUB_REPOSITORY",
        "GITHUB_SINCE",
        "GITHUB_SOURCE",
        "ITSAPLAN_KEY",
        "ITSAPLAN_URL",
        "PUBLIC_PROJECT",
        "PUBLISH_ISSUE_INDEX",
        "PUBLISH_REVIEW_DETAIL",
        "PUBLISH_USAGE_STATS",
        "T3_USAGE_SINCE",
        "T3_USAGE_SOURCE",
    }
    assert (
        env["EXPERIMENTS_API_URL"]["value"]
        == "http://factory-artifacts.factory.svc:8080"
    )
    assert env["PUBLISH_ISSUE_INDEX"]["value"] == "true"
    assert env["PUBLISH_USAGE_STATS"]["value"] == "true"
    # The CronJob can run before that PostSync bootstrap. An optional
    # reference lets the pod start, and the cycle then fails at once.
    assert env["ITSAPLAN_KEY"]["valueFrom"] == {
        "secretKeyRef": {
            "name": "factory-itsaplan-agent-factory-storyboard",
            "key": "apiKey",
            "optional": True,
        }
    }
    # No other Secret reference is optional.
    assert [
        name
        for name, var in env.items()
        if var.get("valueFrom", {}).get("secretKeyRef", {}).get("optional")
    ] == ["ITSAPLAN_KEY"]
    # The chart owns no copy of that Secret and no 1Password item.
    kinds = {(d["kind"], d["metadata"]["name"]) for d in docs}
    assert not any(kind == "OnePasswordItem" for kind, _ in kinds)
    assert not any(name.startswith("factory-itsaplan") for _, name in kinds)


def test_no_pod_reaches_the_kagent_controller():
    # kagent's trusted-proxy listener (:8083) trusts unverified bearer JWTs
    # (projects/factory/ARCHITECTURE.md finding 5). Task history comes from
    # the connector's journal in factory-db, so the publisher's default-deny
    # egress allows only factory-db, itsaplan, artifacts, Garage and api.github.com, and
    # name lookups at CoreDNS. test_usage_ingest_pod checks the only other pod.
    docs = render()
    workloads = [(d["kind"], d["metadata"]["name"]) for d in docs]
    assert [w for w in workloads if w[0] in WORKLOADS] == [
        ("StatefulSet", "storyboard-usage-ingest"),
        ("CronJob", "factory-storyboard"),
    ]
    assert not [w for w in workloads if w[0] == "Service"]
    policies = {
        d["metadata"]["name"]: d["spec"]
        for d in docs
        if d["kind"] == "CiliumNetworkPolicy"
    }
    assert set(policies) == {"factory-storyboard", "storyboard-usage-ingest"}
    policy = policies["factory-storyboard"]
    assert policy["endpointSelector"] == {
        "matchLabels": {"app.kubernetes.io/name": "factory-storyboard"}
    }
    assert policy["enableDefaultDeny"] == {"egress": True, "ingress": True}
    assert "ingress" not in policy
    peers = set()
    inside = [rule for rule in policy["egress"] if "toEndpoints" in rule]
    assert len(policy["egress"]) == len(inside) + len(outside(docs))
    for rule in inside:
        assert set(rule) == {"toEndpoints", "toPorts"}
        ports = [p["port"] for r in rule["toPorts"] for p in r["ports"]]
        for endpoint in rule["toEndpoints"]:
            labels = endpoint["matchLabels"]
            peers.update(
                (labels["k8s:io.kubernetes.pod.namespace"], port) for port in ports
            )
    (artifacts,) = [r for r in inside if "factory-artifacts" in yaml.safe_dump(r)]
    assert artifacts["toEndpoints"] == [
        {
            "matchLabels": {
                "k8s:io.kubernetes.pod.namespace": "factory",
                "app.kubernetes.io/name": "factory-artifacts",
            }
        }
    ]
    assert artifacts["toPorts"] == [{"ports": [{"port": "8080", "protocol": "TCP"}]}]
    assert peers == {
        ("factory", "8080"),
        ("factory-db", "5432"),
        ("factory", "3000"),
        ("garage", "3900"),
        ("kube-system", "53"),
    }


def test_github_source():
    docs = render()
    container = container_of(docs)
    env = {v["name"]: v.get("value") for v in container["env"]}
    assert {name: env[name] for name in env if name.startswith("GITHUB_")} == {
        "GITHUB_SOURCE": "true",
        "GITHUB_REPOSITORY": "jomcgi-org/homelab",
        "GITHUB_AUTHORS": "jomcgi,jomcgi-factory[bot]",
        "GITHUB_SINCE": "2026-12-01",
    }
    # The pod gets the key of the private bucket under its own names, and no
    # credential of GitHub.
    assert container["envFrom"] == [EXPERIMENTS_KEY, STATE_KEY, T3_USAGE_KEY]
    assert {d["metadata"]["name"] for d in docs if d["kind"] == "Secret"} == {
        claim["secretName"] for claim in claims(docs)
    }
    # One host and one port leave the cluster.
    assert outside(docs) == [
        {
            "toFQDNs": [{"matchName": "api.github.com"}],
            "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}],
        }
    ]
    # The narrative stays off: no agent URL, no invocation token, no policy.
    assert "STORYBOARD_AGENT_URL" not in env
    assert "factory-storyboard-narrative" not in yaml.safe_dump_all(docs)
    assert not [d for d in docs if "invoke" in d["metadata"]["name"]]


def test_argo_cd_leaves_the_garage_keys_alone():
    # garage-init fills each Secret that Argo CD creates empty.
    default = Path(__file__).parent.parent / "deploy/application.yaml"
    app = yaml.safe_load(Path(os.getenv("APPLICATION_YAML", default)).read_text())
    assert app["spec"]["ignoreDifferences"] == [
        {"kind": "Secret", "name": name, "jsonPointers": ["/data"]}
        for name in sorted(claim["secretName"] for claim in claims(render()))
    ]


# invariant: HOME-2750-2
def test_usage_ingest_pod():
    docs = render()
    (workload,) = [d for d in docs if d["kind"] == "StatefulSet"]
    # RBAC names the pod storyboard-usage-ingest-0 in namespace factory.
    assert workload["metadata"]["name"] == "storyboard-usage-ingest"
    assert workload["metadata"].get("namespace", "factory") == "factory"
    assert workload["spec"]["replicas"] == 1
    template = workload["spec"]["template"]
    name = {"app.kubernetes.io/name": "storyboard-usage-ingest"}
    assert workload["spec"]["selector"] == {"matchLabels": name}
    # Garage admits only pods with the second label.
    assert template["metadata"]["labels"] == {
        **name,
        "factory.jomcgi.dev/garage-client": "true",
    }
    pod = template["spec"]
    assert pod["automountServiceAccountToken"] is False
    assert "serviceAccountName" not in pod
    (job,) = [d for d in docs if d["kind"] == "CronJob"]
    publisher = job["spec"]["jobTemplate"]["spec"]["template"]["spec"]
    assert pod["imagePullSecrets"] == publisher["imagePullSecrets"]
    assert pod["securityContext"]["runAsNonRoot"] is True
    assert pod["securityContext"]["seccompProfile"] == {"type": "RuntimeDefault"}
    assert pod["volumes"] == [{"name": "tmp", "emptyDir": {"sizeLimit": "16Mi"}}]
    assert "initContainers" not in pod
    (container,) = pod["containers"]
    assert container["image"] == publisher["containers"][0]["image"]
    assert container["args"] == ["--mode", "ingest"]
    assert container["securityContext"] == {
        "allowPrivilegeEscalation": False,
        "readOnlyRootFilesystem": True,
        "capabilities": {"drop": ["ALL"]},
    }
    # The only credential is a key that writes the bucket of the T3 usage. The
    # pod has no key of the state bucket, of the public bucket, of the database
    # or of the tracker, and no other pod has its key.
    secret = "factory-storyboard-storyboard-t3-usage-ingest-s3"
    assert container["envFrom"] == [
        {"prefix": "T3_USAGE_", "secretRef": {"name": secret}}
    ]
    (claim,) = [c for c in claims(docs) if c["secretName"] == secret]
    assert (claim["bucket"], claim["access"]) == ("storyboard-t3-usage", "write")
    assert secret not in yaml.safe_dump(job)
    assert "env" not in container
    assert "ports" not in container
    dump = yaml.safe_dump(workload)
    assert dump.count("secretRef") == 1 and "secretKeyRef" not in dump


def test_usage_ingest_reaches_only_garage():
    (policy,) = [
        d["spec"]
        for d in render()
        if d["kind"] == "CiliumNetworkPolicy"
        and d["metadata"]["name"] == "storyboard-usage-ingest"
    ]
    # No ingress rule: kubectl port-forward enters through the kubelet.
    assert policy == {
        "endpointSelector": {
            "matchLabels": {"app.kubernetes.io/name": "storyboard-usage-ingest"}
        },
        "enableDefaultDeny": {"ingress": True, "egress": True},
        "egress": [
            {
                "toEndpoints": [
                    {
                        "matchLabels": {
                            "k8s:io.kubernetes.pod.namespace": "garage",
                            "app.kubernetes.io/name": "garage",
                        }
                    }
                ],
                "toPorts": [{"ports": [{"port": "3900", "protocol": "TCP"}]}],
            }
        ],
    }


def test_publisher_reads_the_t3_usage():
    container = container_of(render())
    env = {v["name"]: v.get("value") for v in container["env"]}
    assert T3_USAGE_KEY in container["envFrom"]
    assert env["T3_USAGE_SOURCE"] == "true"
    # The upload command refuses a summary that starts after this day.
    assert env["T3_USAGE_SINCE"] == "2026-12-15"


def test_t3_usage_off_leaves_no_trace():
    docs = render("--set", "t3Usage.enabled=false")
    assert "ingest" not in yaml.safe_dump_all(docs)
    assert "t3-usage" not in yaml.safe_dump_all(docs)
    container = container_of(docs)
    assert not [v for v in container["env"] if v["name"].startswith("T3_")]
    # The GitHub source and experiments ledger keep their buckets.
    assert container["envFrom"] == [EXPERIMENTS_KEY, STATE_KEY]
    assert buckets(docs) == [
        "factory-experiments",
        "factory-public",
        "storyboard-state",
    ]


def test_t3_usage_alone_needs_no_state_bucket():
    docs = render("--set", "githubSource.enabled=false")
    assert container_of(docs)["envFrom"] == [EXPERIMENTS_KEY, T3_USAGE_KEY]
    assert buckets(docs) == [
        "factory-experiments",
        "factory-public",
        "storyboard-t3-usage",
        "storyboard-t3-usage",
    ]
    assert outside(docs) == []


def test_both_sources_off_leave_no_trace():
    docs = render(
        "--set", "githubSource.enabled=false", "--set", "t3Usage.enabled=false"
    )
    container = container_of(docs)
    assert not [v for v in container["env"] if v["name"].startswith("GITHUB_")]
    assert container["envFrom"] == [EXPERIMENTS_KEY]
    assert sorted(claim["bucket"] for claim in claims(docs)) == [
        "factory-experiments",
        "factory-public",
    ]
    assert outside(docs) == []
    assert "api.github.com" not in yaml.safe_dump_all(docs)


def test_narrative_and_github_share_one_bucket():
    for github in ("true", "false"):
        docs = render(
            "--set",
            "narrative.enabled=true",
            "--set",
            f"githubSource.enabled={github}",
        )
        assert buckets(docs) == [
            "factory-experiments",
            "factory-public",
            "storyboard-state",
            "storyboard-t3-usage",
            "storyboard-t3-usage",
        ]
        assert container_of(docs)["envFrom"] == [
            EXPERIMENTS_KEY,
            STATE_KEY,
            T3_USAGE_KEY,
        ]
        assert len(outside(docs)) == (github == "true")


def test_narrative_agent():
    kagent_kinds = {"Agent", "ModelConfig", "Harness", "EgressPolicy"}
    ate_kinds = {"WorkerPool", "HorizontalPodAutoscaler"}
    assert not any(doc["kind"] in kagent_kinds | ate_kinds for doc in render())
    enabled = render("--set", "narrative.enabled=true")
    state_secret = "factory-storyboard-storyboard-state-s3"
    assert any(
        d["kind"] == "ConfigMap"
        and d.get("data", {}).get("bucket") == "storyboard-state"
        and d["data"]["secretName"] == state_secret
        and d["data"]["access"] == "readwrite"
        for d in enabled
    )
    (job,) = [d for d in enabled if d["kind"] == "CronJob"]
    container = job["spec"]["jobTemplate"]["spec"]["template"]["spec"]["containers"][0]
    assert {"prefix": "STATE_", "secretRef": {"name": state_secret}} in container[
        "envFrom"
    ]
    env = {v["name"]: v.get("value") for v in container["env"]}
    assert (
        env["STORYBOARD_AGENT_URL"]
        == "http://factory-artifacts.factory.svc:8080/v1/storyboard/narrative"
    )
    policies = {
        d["metadata"]["name"]: d["spec"]
        for d in enabled
        if d["kind"] == "CiliumNetworkPolicy"
    }
    for direction in ("ingress", "egress"):
        (rule,) = policies["storyboard-invoke-" + direction][direction]
        assert rule["toPorts"] == [
            {
                "ports": [{"port": "8080", "protocol": "TCP"}],
                "rules": {
                    "http": [{"method": "POST", "path": "^/v1/storyboard/narrative$"}]
                },
            }
        ]
    assert (
        policies["storyboard-invoke-egress"]["egress"][0]["toEndpoints"][0][
            "matchLabels"
        ]["app.kubernetes.io/name"]
        == "factory-artifacts"
    )
    # Zero api.kagent.dev CRs are rendered; storyboard-agent runs on direct-ATE Systrap.
    assert not any(
        doc["kind"] in kagent_kinds
        or str(doc.get("apiVersion", "")).startswith("api.kagent.dev/")
        for doc in enabled
    )
    docs = {doc["kind"]: doc for doc in enabled if doc["kind"] in ate_kinds}
    assert set(docs) == ate_kinds
    assert not any(
        d["kind"] == "Namespace" and d["metadata"]["name"] == "storyboard-agent"
        for d in enabled
    )
    pool = docs["WorkerPool"]
    assert pool["metadata"]["labels"] == {
        "factory.jomcgi.dev/worker-pool-name": "storyboard",
        "factory.jomcgi.dev/worker-pool-namespace": "storyboard-agent",
    }
    assert pool["spec"]["replicas"] == 0
    affinity = pool["spec"]["template"]["nodeAffinity"]
    assert affinity["requiredDuringSchedulingIgnoredDuringExecution"][
        "nodeSelectorTerms"
    ] == [
        {
            "matchExpressions": [
                {
                    "key": "factory.jomcgi.dev/agents",
                    "operator": "In",
                    "values": ["true"],
                }
            ]
        }
    ]
    hpa = docs["HorizontalPodAutoscaler"]["spec"]
    assert hpa["scaleTargetRef"] == {
        "apiVersion": "ate.dev/v1",
        "kind": "WorkerPool",
        "name": "storyboard",
    }
    assert hpa["minReplicas"] == 0 and hpa["maxReplicas"] == 1
    assert (
        hpa["metrics"][0]["external"]["metric"]["name"]
        == "factory_worker_pool_workers_wanted"
    )
    (policy,) = [
        d["spec"] for d in enabled if d["metadata"]["name"] == "storyboard-workers"
    ]
    assert policy["egress"] == [
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "ate-system",
                        "app": "atenet-egress",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "8443", "protocol": "TCP"}]}],
        }
    ]
    assert not any(
        d["metadata"].get("namespace") == "storyboard-agent"
        or d["metadata"]["name"] in {"storyboard-invoke", "storyboard-agent"}
        for d in render()
    )
