"""Hold the operator upgrade that removes the in-tree backups.

CloudNativePG 1.32 has no barmanObjectStore. A cluster that still uses it would
lose its base backups and its WAL archive.
https://cloudnative-pg.io/plugin-barman-cloud/docs/migration/
"""

from pathlib import Path
import re

REPO = Path(__file__).resolve().parents[5]
OPERATOR = (
    REPO
    / "projects/home-cluster/platform/cloudnative-pg/resources/upstream/operator.yaml"
)
CLUSTERS = (
    "projects/grimoire/data/resources/database.yaml",
    "projects/home-manager/data/resources/database.yaml",
    "projects/home-cluster/platform/authentik/chart/templates/cnpg-cluster.yaml",
)


def test_operator_supports_the_backups_of_each_cluster():
    versions = {
        (int(major), int(minor))
        for major, minor in re.findall(
            r"/cloudnative-pg:(\d+)\.(\d+)\.", OPERATOR.read_text()
        )
    }
    assert versions
    in_tree = [
        path for path in CLUSTERS if "barmanObjectStore:" in (REPO / path).read_text()
    ]
    assert not in_tree or max(versions) < (1, 32), (
        f"Move to the barman-cloud plugin before this upgrade: {in_tree}"
    )
