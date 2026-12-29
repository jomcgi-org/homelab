"""Check the portable alert rules and Grafana queries against the mesh exporter."""

import json
import os
from pathlib import Path
import re
import subprocess

import yaml

HERE = Path(__file__).absolute().parent
ALERTS = HERE / "alerts.yaml"
DASHBOARD = HERE / "dashboard.json"
EXPORTER = HERE.parent / "control/lib/mesh/metrics.ex"
METRIC = re.compile(r"\bsession_mesh_[a-zA-Z0-9_]+\b")


def check_rules(path):
    subprocess.run([os.environ["PROMTOOL"], "check", "rules", path], check=True)


def test_alert_rules():
    check_rules(ALERTS)
    (group,) = yaml.safe_load(ALERTS.read_text())["groups"]
    assert group["name"] == "session-mesh"
    assert {rule["alert"] for rule in group["rules"]} == {
        "SessionMeshAuditOutage",
        "SessionMeshRevocationCutSlow",
        "SessionMeshEnvoyLeaseDown",
        "SessionMeshIdpLagHigh",
        "SessionMeshWakeCircuitOpen",
        "SessionMeshMeterLedgerOutage",
        "SessionMeshOverloadHigh",
    }


def test_envoy_lease():
    (group,) = yaml.safe_load(ALERTS.read_text())["groups"]
    (rule,) = [r for r in group["rules"] if r["alert"] == "SessionMeshEnvoyLeaseDown"]
    assert rule["expr"] == "session_mesh_envoy_lease_valid == 0"
    assert rule["for"] == "1m"


def test_first_outage():
    (group,) = yaml.safe_load(ALERTS.read_text())["groups"]
    expressions = {rule["alert"]: rule["expr"] for rule in group["rules"]}
    init = EXPORTER.read_text().split("def init(opts)", 1)[1].split("@impl", 1)[0]
    for alert, metric in (
        ("SessionMeshAuditOutage", "session_mesh_audit_events_total"),
        ("SessionMeshMeterLedgerOutage", "session_mesh_meter_reserve_total"),
    ):
        assert (
            expressions[alert] == f'increase({metric}{{result="unavailable"}}[5m]) > 0'
        )
        assert re.search(
            rf"inc\(:{metric},\s*%{{[^}}]*result: :unavailable}},\s*0,", init
        )
    assert "[:policy_reload, :explain, :admin]" in init
    assert "kind <- @values.unit_kind" in init


def test_dashboard(tmp_path):
    dashboard = json.loads(DASHBOARD.read_text())
    assert dashboard["uid"] == "session-mesh"
    assert dashboard["title"] == "Session Mesh"
    assert dashboard["schemaVersion"] == 39
    assert dashboard["editable"] is False
    panels = dashboard["panels"]
    assert len({panel["id"] for panel in panels}) == len(panels)
    rows = {}
    row = None
    cells = set()
    rules = []
    for panel in panels:
        title = panel["title"]
        assert title.strip()
        grid = panel["gridPos"]
        x, y, w, h = (grid[key] for key in ("x", "y", "w", "h"))
        assert 0 <= x < x + w <= 24 and 0 <= y < y + h, title
        area = {(i, j) for i in range(x, x + w) for j in range(y, y + h)}
        assert cells.isdisjoint(area), title
        cells.update(area)
        if panel["type"] == "row":
            assert not panel["collapsed"] and not panel["panels"]
            assert title not in rows
            row = title
            rows[row] = 0
            continue

        assert panel["type"] == "timeseries" and row is not None, title
        rows[row] += 1
        targets = panel["targets"]
        refs = {target["refId"] for target in targets}
        assert targets and all(refs) and len(refs) == len(targets), title
        for target in targets:
            assert target["datasource"]["type"] == "prometheus", title
            expr = target["expr"].replace("$__rate_interval", "5m")
            assert METRIC.search(expr), title
            # Let Prometheus parse each expanded Grafana query as a recording rule.
            record = f"panel_{panel['id']}_{target['refId']}"
            rules.append({"record": record, "expr": expr})

    assert list(rows.items()) == [
        ("Coordination & Policy", 4),
        ("Ingress & Revocation", 4),
        ("Wake & Rate Leases", 3),
        ("Spend Metering", 3),
    ]
    path = tmp_path / "dashboard-rules.yaml"
    group = {"name": "dashboard", "rules": rules}
    path.write_text(yaml.safe_dump({"groups": [group]}))
    check_rules(path)


def test_metric_references():
    exported = set(METRIC.findall(EXPORTER.read_text()))
    for path in (ALERTS, DASHBOARD):
        referenced = {
            re.sub(r"_(bucket|sum|count)$", "", name)
            for name in METRIC.findall(path.read_text())
        }
        assert referenced and referenced <= exported, (path.name, referenced - exported)
