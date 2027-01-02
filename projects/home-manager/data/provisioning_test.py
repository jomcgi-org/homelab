"""The database archives WAL to its own bucket via barman-cloud without exposing the key."""

import hashlib
import json
from pathlib import Path
from urllib.parse import urlunsplit

import yaml

HERE = Path(__file__).absolute().parent
RESOURCES = HERE / "resources"
GARAGE = HERE.parents[1] / "home-cluster/platform/garage/resources"
SECRET = "home-manager-backup-s3"
KEEP = "Prune=false,Delete=false"


def resources():
    files = yaml.safe_load((RESOURCES / "kustomization.yaml").read_text())["resources"]
    docs = {}
    for path in files:
        for doc in yaml.safe_load_all((RESOURCES / path).read_text()):
            if doc:
                docs[(doc["kind"], doc["metadata"]["name"])] = doc
    return docs


def test_state_and_generated_credentials_survive_sync():
    docs = resources()
    for key in [("Cluster", "home-manager"), ("Secret", SECRET)]:
        meta = docs[key]["metadata"]
        assert meta["namespace"] == "home-manager"
        assert meta["annotations"]["argocd.argoproj.io/sync-options"] == KEEP
    app = yaml.safe_load((HERE / "application.yaml").read_text())
    assert app["metadata"]["annotations"]["argocd.argoproj.io/sync-wave"] == "3"
    spec = app["spec"]
    assert spec["destination"]["namespace"] == "home-manager"
    assert spec["source"]["path"] == "projects/home-manager/data/resources"
    assert spec["ignoreDifferences"] == [
        {
            "kind": "Secret",
            "name": SECRET,
            "namespace": "home-manager",
            "jsonPointers": ["/data"],
        }
    ]
    assert spec["project"] == "default"
    assert "CreateNamespace=true" in spec["syncPolicy"]["syncOptions"]
    assert "RespectIgnoreDifferences=true" in spec["syncPolicy"]["syncOptions"]
    assert (
        spec["syncPolicy"]["managedNamespaceMetadata"]["labels"][
            "pod-security.kubernetes.io/enforce"
        ]
        == "restricted"
    )


def test_archive_and_daily_backup():
    docs = resources()
    cluster = docs[("Cluster", "home-manager")]
    db = cluster["spec"]
    assert db["instances"] == 1
    assert db["enablePDB"] is db["enableSuperuserAccess"] is False
    assert db["imageName"].startswith("ghcr.io/cloudnative-pg/postgresql:18.")
    assert db["storage"] == {"size": "4Gi", "storageClass": "local-path"}
    assert db["bootstrap"]["initdb"] == {
        "database": "home_manager",
        "owner": "home_manager",
    }
    assert "backup" not in db
    assert db["plugins"] == [
        {
            "name": "barman-cloud.cloudnative-pg.io",
            "enabled": True,
            "isWALArchiver": True,
            "parameters": {
                "barmanObjectName": "home-manager-backups",
                "serverName": "home-manager-v1",
            },
        }
    ]
    store = json.loads((RESOURCES / "store.json").read_text())
    assert store["kind"] == "ObjectStore"
    assert store["metadata"] == {
        "name": "home-manager-backups",
        "namespace": "home-manager",
    }
    assert store["spec"]["retentionPolicy"] == "3d"
    cfg = store["spec"]["configuration"]
    assert cfg["endpointURL"] == "http://garage.garage.svc:3900"
    assert cfg["wal"] == cfg["data"] == {"compression": "gzip"}
    assert cfg["s3Credentials"] == {
        name: {"name": SECRET, "key": key}
        for name, key in [
            ("accessKeyId", "AWS_ACCESS_KEY_ID"),
            ("secretAccessKey", "AWS_SECRET_ACCESS_KEY"),
            ("region", "AWS_REGION"),
        ]
    }
    assert (
        'urlunsplit(\n        ("s3", bucket, "/", "", "")\n    )'
        in (RESOURCES / "store_init.py").read_text()
    )
    assert urlunsplit(("s3", "home-manager-backups", "/", "", "")).endswith(
        "home-manager-backups/"
    )
    scheduled = docs[("ScheduledBackup", "home-manager-daily")]["spec"]
    assert scheduled["cluster"]["name"] == "home-manager"
    assert scheduled["schedule"] == "0 30 3 * * *"
    assert scheduled["immediate"]
    assert scheduled["method"] == "plugin"
    assert scheduled["pluginConfiguration"] == {
        "name": "barman-cloud.cloudnative-pg.io"
    }
    barman_role = docs[("Role", "barman-cloud-reconcile")]
    assert barman_role["metadata"]["namespace"] == "home-manager"
    assert docs[("RoleBinding", "barman-cloud-reconcile")]["subjects"] == [
        {
            "kind": "ServiceAccount",
            "namespace": "cnpg-system",
            "name": "plugin-barman-cloud",
        }
    ]


def test_only_garage_init_fills_the_backup_secret():
    docs = resources()
    secret = docs[("Secret", SECRET)]
    assert not ({"data", "stringData"} & secret.keys())
    role = docs[("Role", "garage-init")]
    assert role["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": [SECRET],
            "verbs": ["get", "update"],
        }
    ]
    binding = docs[("RoleBinding", "garage-init")]
    assert binding["roleRef"]["name"] == role["metadata"]["name"]
    assert binding["subjects"] == [
        {"kind": "ServiceAccount", "namespace": "garage", "name": "garage-init"}
    ]
    claim_name = (
        "garage-claim-" + hashlib.sha256(f"home-manager/{SECRET}".encode()).hexdigest()
    )
    claim = docs[("ConfigMap", claim_name)]
    assert claim["metadata"]["namespace"] == "garage"
    assert claim["metadata"]["labels"] == {"factory.jomcgi.dev/garage-claim": "true"}
    assert claim["data"] == {
        "namespace": "home-manager",
        "secretName": SECRET,
        "bucket": "home-manager-backups",
        "access": "readwrite",
    }
    owners = json.loads((GARAGE / "bucket-owners.json").read_text())
    assert owners[claim["data"]["bucket"]] == {"home-manager": "readwrite"}


def test_database_peers_and_archive_path():
    docs = resources()
    spec = docs[("CiliumNetworkPolicy", "home-manager-db")]["spec"]
    namespace = "k8s:io.kubernetes.pod.namespace"
    cluster = {"cnpg.io/cluster": "home-manager"}
    assert spec["endpointSelector"] == {"matchLabels": cluster}
    sql, manager = spec["ingress"]
    assert sql["fromEndpoints"] == [
        {
            "matchLabels": {
                namespace: "home-manager",
                "io.cilium.k8s.policy.serviceaccount": "home-manager-app",
            }
        },
        {"matchLabels": cluster},
    ]
    assert manager["fromEndpoints"] == [
        {
            "matchLabels": {
                namespace: "cnpg-system",
                "app.kubernetes.io/name": "cloudnative-pg",
            }
        },
        {"matchLabels": cluster},
    ]
    api, peer, archive = spec["egress"]
    assert api["toEntities"] == ["kube-apiserver"]
    assert peer["toEndpoints"] == [{"matchLabels": cluster}]
    assert archive["toEndpoints"] == [
        {"matchLabels": {namespace: "garage", "app.kubernetes.io/name": "garage"}}
    ]
    for rule, ports in [
        (sql, ["5432"]),
        (manager, ["8000"]),
        (api, ["6443"]),
        (peer, ["5432", "8000"]),
        (archive, ["3900"]),
    ]:
        assert rule["toPorts"] == [
            {"ports": [{"port": port, "protocol": "TCP"} for port in ports]}
        ]
    setup_spec = docs[("CiliumNetworkPolicy", "home-manager-db-setup")]["spec"]
    assert setup_spec["endpointSelector"] == {
        "matchLabels": {"app.kubernetes.io/name": "home-manager-db-setup"}
    }
    assert setup_spec["egress"] == [api]
    garage = next(yaml.safe_load_all((GARAGE / "network-policy.yaml").read_text()))
    assert [
        r["toPorts"]
        for r in garage["spec"]["ingress"]
        if {"matchLabels": {namespace: "home-manager", **cluster}}
        in r.get("fromEndpoints", [])
    ] == [archive["toPorts"]]
